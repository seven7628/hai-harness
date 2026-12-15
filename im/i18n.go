package im

import "strings"

// i18n 轻量国际化：IM 消息文案（命令结果通知/工具调用信息）。
// 默认中文；后续可扩展按 Gateway 配置/用户语言切换。
//
// 设计：集中文案表 + 简单插值（{name} 占位符）。新增文案在此登记，
// 保证 IM 侧与桌面端 UI 文案分离（桌面端用前端 i18n，这里独立）。

// Lang 语言。
type Lang string

const (
	LangZH Lang = "zh"
	LangEN Lang = "en"
)

// ToolMsg 工具调用通知文案模板（ToolResponse 呈现）。
type ToolMsg struct {
	OK      string // 成功（含工具名）
	Err     string // 出错（含工具名 + 错误码）
	Changed string // 变更统计（含路径 + 增删行）
	Dur     string // 耗时
	Running string // 执行中（ToolStart）
}

// ApprovalMsg 审批卡片文案。
type ApprovalMsg struct {
	Request string // "{name} 请求执行"
	Approve string // 批准按钮
	Reject  string // 拒绝按钮
	Later   string // 稍后按钮
	Title   string // 卡片标题 "待你批准 · {name}"
}

// toolMsgs 文案表。
var toolMsgs = map[Lang]ToolMsg{
	LangZH: {
		OK:      "{icon} **{name}** ✓",
		Err:     "{icon} **{name}** ⚠️ 出错",
		Changed: "变更 `{path}` +{add} −{del}",
		Dur:     "⏱ {dur}",
		Running: "{icon} **{name}** …",
	},
	LangEN: {
		OK:      "{icon} **{name}** ✓",
		Err:     "{icon} **{name}** ⚠️ failed",
		Changed: "changed `{path}` +{add} −{del}",
		Dur:     "⏱ {dur}",
		Running: "{icon} **{name}** …",
	},
}

// approvalMsgs 审批文案表。
var approvalMsgs = map[Lang]ApprovalMsg{
	LangZH: {
		Request: "**{name}** 请求执行",
		Approve: "✓ 批准",
		Reject:  "✗ 拒绝",
		Later:   "稍后",
		Title:   "待你批准 · {name}",
	},
	LangEN: {
		Request: "**{name}** requests execution",
		Approve: "✓ Approve",
		Reject:  "✗ Reject",
		Later:   "Later",
		Title:   "Approval needed · {name}",
	},
}

// QuestionMsg 提问卡文案（载体 A ask_user 的 IM 形态：交互卡片 + 明说的降级正文）。
//
// 降级文案（Why*/DesktopOnly）不是装饰：IM 答不了的形态必须说清「为什么这里答不了、
// 去哪儿答」，否则用户看到的是一张点了没反应的卡片（docs/agentic-ui/10-protocol.md §12
// 的「不能答就明说」；静默 no-op 是本仓反复出现的报障形态）。
type QuestionMsg struct {
	Title       string // 卡片标题
	Fallback    string // 降级正文首行（含 {n} = 题数）
	Hint        string // 卡片正文末行：怎么答
	Skip        string // 「先不答」按钮
	PreviewNote string // 有选项预览时的一句提示
	NoOptions   string // 该题没有选项
	Skipped     string // 点「先不答」后的回执
	Failed      string // 作答失败回执（含 {err}）
	Batch       string // 批次锚行（含 {id}）
	// 答题回执（S-11）：答完必须让读者看见「选了什么、这题收尾了」，
	// 重复点击更要说清「已经答过、当时选的是哪个」—— 静默 no-op 是本仓反复报障的形态。
	AnsweredTitle   string // 已答卡片的标题
	AnsweredLine    string // 已答卡片正文里被选中那一项（含 {label}）
	OptionIdle      string // 已答卡片里其余选项（含 {label}，不再是按钮）
	AnsweredNote    string // 已答卡片末行：其余选项已收起
	Answered        string // 平台不能改写卡片时的回执（一行，含 {label}）
	Duplicate       string // 重复点击的回执（含 {label} = 当时选的）
	DuplicateNoName string // 重复点击、但记不得选了哪项时的回执
	Closed          string // 卡片已失效（批次已结束/会话已关闭）的回执
	DesktopOnly     string // 降级结论：请在桌面端作答
	WhyMulti        string // 降级原因：多题（含 {n}）
	WhyMultiSel     string // 降级原因：多选题
	WhyKind         string // 降级原因：题型（含 {kind}）
	WhyOptions      string // 降级原因：选项过多（含 {n}）
	WhySpecOnly     string // 降级原因：选项在 spec 里
	WhyEmpty        string // 降级原因：没有题目
	WhyNoAnchor     string // 降级原因：缺少批次锚
	WhyNoLabel      string // 降级原因：选项缺文案
	WhyTooLong      string // 降级原因：回调载荷过长
}

// questionMsgs 提问卡文案表。
var questionMsgs = map[Lang]QuestionMsg{
	LangZH: {
		Title:       "❓ 待你回答",
		Fallback:    "❓ **需要你作答**（{n} 题）",
		Hint:        "点一个选项即可作答；需要自由输入时请在桌面端作答。",
		Skip:        "先不答（回到桌面）",
		PreviewNote: "部分选项带预览，完整内容请在桌面端查看。",
		NoOptions:   "（无选项）",
		Skipped:     "已忽略，请在桌面端作答。",
		Failed:      "作答未生效（{err}），请在桌面端作答。",
		Batch:       "batch: {id}",

		AnsweredTitle:   "✅ 已作答",
		AnsweredLine:    "✅ 已选：{label}",
		OptionIdle:      "· {label}",
		AnsweredNote:    "这一题已回答，其余选项已收起。",
		Answered:        "✅ 已收到你的回答：{label}",
		Duplicate:       "⚠️ 这一题已经回答过：{label}",
		DuplicateNoName: "⚠️ 这一题已经回答过（请在桌面端查看详情）。",
		Closed:          "⚠️ 这张提问卡已失效（批次结束或会话已关闭），请在桌面端作答。",
		DesktopOnly:     "请在桌面端作答",
		WhyMulti:        "共 {n} 题",
		WhyMultiSel:     "多选题",
		WhyKind:         "题型 {kind}",
		WhyOptions:      "{n} 个选项",
		WhySpecOnly:     "选项在 spec 里",
		WhyEmpty:        "没有待答题目",
		WhyNoAnchor:     "缺少批次锚",
		WhyNoLabel:      "选项缺文案",
		WhyTooLong:      "回调载荷过长",
	},
	LangEN: {
		Title:       "❓ Your answer",
		Fallback:    "❓ **Answer needed** ({n} question(s))",
		Hint:        "Tap an option to answer; use the desktop app for free-form input.",
		Skip:        "Skip for now (answer on desktop)",
		PreviewNote: "Some options have previews — see the desktop app for the full text.",
		NoOptions:   "(no options)",
		Skipped:     "Skipped — please answer in the desktop app.",
		Failed:      "Answer not applied ({err}) — please answer in the desktop app.",
		Batch:       "batch: {id}",

		AnsweredTitle:   "✅ Answered",
		AnsweredLine:    "✅ Selected: {label}",
		OptionIdle:      "· {label}",
		AnsweredNote:    "This question is answered — the other options are collapsed.",
		Answered:        "✅ Got your answer: {label}",
		Duplicate:       "⚠️ You already answered this one: {label}",
		DuplicateNoName: "⚠️ You already answered this one (see the desktop app for details).",
		Closed:          "⚠️ This question card is no longer active (batch finished or session closed) — please answer in the desktop app.",
		DesktopOnly:     "please answer in the desktop app",
		WhyMulti:        "{n} questions",
		WhyMultiSel:     "multi-select",
		WhyKind:         "kind {kind}",
		WhyOptions:      "{n} options",
		WhySpecOnly:     "options live in spec",
		WhyEmpty:        "no question to answer",
		WhyNoAnchor:     "missing batch anchor",
		WhyNoLabel:      "option has no label",
		WhyTooLong:      "callback payload too long",
	},
}

// runErrMsgs 运行错误文案。
var runErrMsgs = map[Lang]string{
	LangZH: "运行出错",
	LangEN: "run error",
}

// renderToolMsg 渲染文案模板（{key} 插值）。
func renderToolMsg(tmpl string, vars map[string]string) string {
	out := tmpl
	for k, v := range vars {
		out = strings.ReplaceAll(out, "{"+k+"}", v)
	}
	return out
}
