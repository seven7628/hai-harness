package im

import (
	"encoding/json"
	"fmt"
	"net/url"
	"strconv"
	"strings"

	"github.com/seven7628/hai-harness/events"
)

// 提问卡（载体 A `ask_user` → IM 交互卡片）的载荷编码与降级判定。
//
// 卡片形状与审批卡同构（一条待决事项 + N 个按钮 + 一个决策锚），所以复用同一条回调通道
// （feishu `card.action.trigger` → im.GatewayAction → bridge.OnGatewayAction）；
// 但锚不在 ApprovalManager 里，而在 bridge 的 pendingQuestions 表里。依据与取舍见
// docs/agentic-ui/05-audit.md §5 O1、docs/agentic-ui/10-protocol.md §12。
//
// 降级纪律：IM 是「能答就答」的表面，答不了必须**明说**（「请在桌面端作答」+ 原因 + 批次锚）。
// 发一张点了没反应的卡片是反面教材 —— 用户以为点了，模型什么也没收到，只能卡满 30 分钟超时。

const (
	// maxQuestionCardOptions 单张卡片最多几个选项按钮：再多就不适合在聊天窗口里点选
	// （超出的部分降级为文本，把用户送回桌面端）。
	maxQuestionCardOptions = 4
	// maxQuestionValueLen 按钮 Value 的长度上限（飞书/Slack 的 value 是短字符串，超长会被
	// 平台截断 → 回调解析出错题）。超长**不截断**，直接降级为文本：宁可让人去桌面端答，
	// 也不能让一次点击落到错的批次上。
	maxQuestionValueLen = 200
	// questionSkipMark 「先不答」的第三种取值（不是选项下标）。
	questionSkipMark = "skip"
)

// QuestionChoice 一张提问卡按钮的载荷解析结果。
type QuestionChoice struct {
	BatchID     string // 批次 id（Session.AnswerQuestions 的锚）
	QuestionID  string // 单题 id（QuestionAnswer.QuestionId）
	OptionIndex int    // 选项下标（0 起）；Skip 时无意义
	Skip        bool   // 「先不答」：不调用 Session，把用户送回桌面端
}

// QuestionValue 选项按钮的 Value：<batchID>|<questionID>|<optionIndex>。
//
// 两个 id 先做 URL 转义：转义后 id 里不可能再出现 `|`，解析就是一次 SplitN(…, 3)，
// 不需要「从哪边切」的猜测（从左切/从右切都会在 id 含竖线时把一次点击落到错的题上）。
// 现行 id（q-<unixnano> / q-<unixnano>-<n>）转义前后完全相同，可读性不受影响。
func QuestionValue(batchID, questionID string, optIndex int) string {
	return url.QueryEscape(batchID) + "|" + url.QueryEscape(questionID) + "|" + strconv.Itoa(optIndex)
}

// QuestionSkipValue 「先不答」按钮的 Value：<batchID>|<questionID>|skip。
func QuestionSkipValue(batchID, questionID string) string {
	return url.QueryEscape(batchID) + "|" + url.QueryEscape(questionID) + "|" + questionSkipMark
}

// ParseQuestionValue 解析按钮 Value。格式不对一律 ok=false（由调用方审计，绝不猜）。
func ParseQuestionValue(v string) (QuestionChoice, bool) {
	parts := strings.SplitN(v, "|", 3)
	if len(parts) != 3 {
		return QuestionChoice{}, false
	}
	batchID, err := url.QueryUnescape(parts[0])
	if err != nil || batchID == "" {
		return QuestionChoice{}, false
	}
	questionID, err := url.QueryUnescape(parts[1])
	if err != nil || questionID == "" {
		return QuestionChoice{}, false
	}
	c := QuestionChoice{BatchID: batchID, QuestionID: questionID}
	if parts[2] == questionSkipMark {
		c.Skip = true
		return c, true
	}
	idx, err := strconv.Atoi(parts[2])
	if err != nil || idx < 0 {
		return QuestionChoice{}, false
	}
	c.OptionIndex = idx
	return c, true
}

// AnswerForOption 构造一条结构化回答（events.QuestionAnswer）：
// Answer 是选项文本原样（v1 语义 —— 模型不看结构化行也读得懂，与桌面端点选同一口径），
// Value 是 ComponentSpec v1 的 {"option":"<id 或下标>","label":"<选项原文>"}。
//
// 两条口径来自 docs/agentic-ui/10-protocol.md §2「选项 id 可选、label 必填，回答里两样都带」：
//   - option 用**下标字符串**：v1 的 options 只有 label（没有 id），IM 卡片本来就只拿得到
//     下标；协议把「没有 id 就用下标字符串当 id」定成了统一写法，桌面端同一个口径 ——
//     同一次点选在两条通道上给出同一种机器行，模型不必区分「IM 答的」还是「桌面答的」。
//   - label 一起带上：模型读 label 就知道人选了什么，不必反查 spec；而 label 是任何渲染层
//     都不会丢的那份原文（id 只是索引）。
func AnswerForOption(questionID string, optIndex int, label string) events.QuestionAnswer {
	// json.Marshal 负责转义（label 里可能有引号/换行）。两个 string 字段不会失败；
	// 万一 Marshal 出错也绝不能因此「没有回答」—— Answer 通道仍然完整（v1 语义）。
	value, err := json.Marshal(struct {
		Option string `json:"option"`
		Label  string `json:"label"`
	}{Option: strconv.Itoa(optIndex), Label: label})
	if err != nil {
		return events.QuestionAnswer{QuestionId: questionID, Answer: label}
	}
	return events.QuestionAnswer{QuestionId: questionID, Answer: label, Value: value}
}

// questionDegradeReason 这批提问为什么不能做成「单题 + 选项按钮」的卡片；空串 = 可以。
//
// 卡片形态与可答性是同一个事实，只在这里判定（QuestionCard 与 bridge 的注册都问它），
// 不允许两处各写一份 —— 一份说能答、一份不注册，就是「点了没反应」。
func questionDegradeReason(ev *events.AskUserQuestion) string {
	msgs := questionMsgs[LangZH]
	if ev == nil || len(ev.Questions) == 0 {
		return msgs.WhyEmpty
	}
	if len(ev.Questions) > 1 {
		return renderToolMsg(msgs.WhyMulti, map[string]string{"n": strconv.Itoa(len(ev.Questions))})
	}
	q := ev.Questions[0]
	switch {
	case ev.Id == "" || q.Id == "":
		return msgs.WhyNoAnchor
	case q.Multi || q.Kind == events.QuestionKindMulti:
		return msgs.WhyMultiSel
	case q.Kind != "" && q.Kind != events.QuestionKindChoice:
		// form / confirm / text：卡片按钮表达不了（自由输入、是否、字段值）。
		return renderToolMsg(msgs.WhyKind, map[string]string{"kind": q.Kind})
	case len(q.Options) == 0:
		// 选项只写在 spec 里（v1 兼容路径不保证补齐 Options）：本包不解析 spec
		// （那是 tools/question 的校验面），所以退回文本而不是猜一份选项表。
		if len(q.Spec) > 0 {
			return msgs.WhySpecOnly
		}
		return msgs.NoOptions
	case len(q.Options) > maxQuestionCardOptions:
		return renderToolMsg(msgs.WhyOptions, map[string]string{"n": strconv.Itoa(len(q.Options))})
	}
	for _, o := range q.Options {
		if strings.TrimSpace(o.Label) == "" {
			return msgs.WhyNoLabel // 空按钮点不下去，也没有可回传的回答文本
		}
	}
	// 平台 value 长度上限：编码后仍须 < 200 字符（否则平台截断 → 点到错的批次）
	if len(QuestionValue(ev.Id, q.Id, len(q.Options)-1)) >= maxQuestionValueLen ||
		len(QuestionSkipValue(ev.Id, q.Id)) >= maxQuestionValueLen {
		return msgs.WhyTooLong
	}
	return ""
}

// questionFallback 答不了的提问降级为一条**说清原因**的富文本：
// 题目 1/N + 选项 + 「为什么这里答不了」+ 批次锚（排查用）。
func questionFallback(ev *events.AskUserQuestion, reason string) OutMessage {
	msgs := questionMsgs[LangZH]
	if ev == nil {
		return OutMessage{Kind: KindMarkdown, Text: reason + " · " + msgs.DesktopOnly}
	}
	var b strings.Builder
	n := len(ev.Questions)
	b.WriteString(renderToolMsg(msgs.Fallback, map[string]string{"n": strconv.Itoa(n)}))
	for i, q := range ev.Questions {
		if n > 1 {
			fmt.Fprintf(&b, "\n\n**%d/%d** %s", i+1, n, q.Question)
		} else {
			b.WriteString("\n\n" + q.Question)
		}
		if len(q.Options) == 0 {
			b.WriteString("\n" + msgs.NoOptions)
			continue
		}
		for j, o := range q.Options {
			fmt.Fprintf(&b, "\n%d. %s", j+1, o.Label)
		}
	}
	// 绝不静默：原因 + 去哪儿答 + 批次锚
	b.WriteString("\n\n")
	if reason != "" {
		b.WriteString(reason + " · ")
	}
	b.WriteString(msgs.DesktopOnly)
	if ev.Id != "" {
		b.WriteString("\n" + renderToolMsg(msgs.Batch, map[string]string{"id": ev.Id}))
	}
	return OutMessage{Kind: KindMarkdown, Text: b.String()}
}

// QuestionResolvedCard 「这张卡已经收尾」的形态：同标题、无按钮的卡片。
//
// 用来原地改写提问卡（平台支持 Update 时）：留着按钮的旧卡片最坏的形态是「还能点、却不会
// 再被处理」—— 用户点了没反应，还以为是网络问题。收起按钮本身就是一次明确的答复。
func QuestionResolvedCard(text string) OutMessage {
	return OutMessage{Kind: KindCard, Card: &Card{Title: questionMsgs[LangZH].Title, Body: text}}
}

// QuestionSkipReply 点「先不答」后的回执（含批次锚，便于用户/日志对账）。
func QuestionSkipReply(batchID string) string {
	msgs := questionMsgs[LangZH]
	return msgs.Skipped + "\n" + renderToolMsg(msgs.Batch, map[string]string{"id": batchID})
}

// QuestionFailReply 作答没生效时的回执：说清原因 + 送回桌面端（绝不假装已答）。
func QuestionFailReply(batchID, errText string) string {
	msgs := questionMsgs[LangZH]
	return renderToolMsg(msgs.Failed, map[string]string{"err": errText}) +
		"\n" + renderToolMsg(msgs.Batch, map[string]string{"id": batchID})
}

// hasOptionPreview 任一选项带预览（卡片正文要多一句「完整内容见桌面端」——
// 卡片按不了「必须看见才能选」的预览，但绝不能假装用户看见了）。
func hasOptionPreview(opts []events.QuestionOption) bool {
	for _, o := range opts {
		if strings.TrimSpace(o.Preview) != "" {
			return true
		}
	}
	return false
}
