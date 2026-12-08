package im

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/seven7628/hai-harness/events"
)

// 载体 A（ask_user）的 IM 形态：单题 + 选项 → 交互卡片；其余形态 → 明说的降级文本。
// 依据 docs/agentic-ui/10-protocol.md §12「能答就答，不能答就明说」、
// docs/agentic-ui/05-audit.md §5 O1（卡片按钮，不是"让用户回个数字"）。

// questionEvent 构造一批提问（单题单选的常见形态）。
func questionEvent(id string, q events.QuestionItem) *events.AskUserQuestion {
	if q.Id == "" {
		q.Id = id + "-1"
	}
	return &events.AskUserQuestion{Id: id, Questions: []events.QuestionItem{q}, EventType: events.AskUserQuestionType}
}

func options(labels ...string) []events.QuestionOption {
	out := make([]events.QuestionOption, len(labels))
	for i, l := range labels {
		out[i] = events.QuestionOption{Label: l}
	}
	return out
}

// TestQuestionCardSingleChoice 单题 ≤4 选项 → 卡片：每个选项一个按钮 + 一个「先不答」，
// 按钮 Value 用 <batchID>|<questionID>|<index|skip> 编码，正文带题干与批次锚。
func TestQuestionCardSingleChoice(t *testing.T) {
	ev := questionEvent("q-100", events.QuestionItem{Question: "用哪个方案？", Options: options("方案 A", "方案 B")})
	msg := QuestionCard(ev)

	if msg.Kind != KindCard || msg.Card == nil {
		t.Fatalf("单题单选必须是卡片：kind=%s card=%+v", msg.Kind, msg.Card)
	}
	if got, want := len(msg.Card.Buttons), 3; got != want {
		t.Fatalf("按钮数 = %d, want %d（2 选项 + 先不答）: %+v", got, want, msg.Card.Buttons)
	}
	first := msg.Card.Buttons[0]
	if first.ID != "answer" || first.Label != "方案 A" {
		t.Fatalf("首个选项按钮 = %+v", first)
	}
	if want := "q-100|q-100-1|0"; first.Value != want {
		t.Fatalf("选项 Value = %q, want %q", first.Value, want)
	}
	if want := "q-100|q-100-1|1"; msg.Card.Buttons[1].Value != want {
		t.Fatalf("第二个选项 Value = %q, want %q", msg.Card.Buttons[1].Value, want)
	}
	skip := msg.Card.Buttons[2]
	if skip.ID != "answer" || skip.Value != "q-100|q-100-1|skip" || !strings.Contains(skip.Label, "先不答") {
		t.Fatalf("跳过按钮 = %+v", skip)
	}
	if !strings.Contains(msg.Card.Body, "用哪个方案？") {
		t.Fatalf("正文缺题干: %q", msg.Card.Body)
	}
	if !strings.Contains(msg.Card.Body, "q-100") {
		t.Fatalf("正文应带批次锚（排查用）: %q", msg.Card.Body)
	}
	// 平台按钮载荷上限（<200 字符）是硬约束：超了宁可降级，不让平台截断
	for _, b := range msg.Card.Buttons {
		if len(b.Value) >= maxQuestionValueLen {
			t.Fatalf("Value 过长（%d 字符）：%q", len(b.Value), b.Value)
		}
	}
}

// TestQuestionCardTooManyOptions >4 选项 → 文本，列出题目与选项，并明说去桌面端答。
func TestQuestionCardTooManyOptions(t *testing.T) {
	ev := questionEvent("q-200", events.QuestionItem{Question: "选一个数？", Options: options("一", "二", "三", "四", "五")})
	msg := QuestionCard(ev)

	if msg.Kind != KindMarkdown || msg.Card != nil {
		t.Fatalf("5 个选项必须降级为文本：kind=%s", msg.Kind)
	}
	for _, want := range []string{"选一个数？", "五", "5 个选项", "请在桌面端作答", "q-200"} {
		if !strings.Contains(msg.Text, want) {
			t.Fatalf("降级正文缺 %q:\n%s", want, msg.Text)
		}
	}
}

// TestQuestionCardMultiQuestion 多题 → 文本，逐题编号「题目 i/N + 选项」。
func TestQuestionCardMultiQuestion(t *testing.T) {
	ev := &events.AskUserQuestion{
		Id: "q-300",
		Questions: []events.QuestionItem{
			{Id: "q-300-1", Question: "第一问", Options: options("甲", "乙")},
			{Id: "q-300-2", Question: "第二问", Options: options("丙", "丁")},
		},
		EventType: events.AskUserQuestionType,
	}
	msg := QuestionCard(ev)

	if msg.Kind != KindMarkdown || msg.Card != nil {
		t.Fatalf("多题必须降级为文本：kind=%s", msg.Kind)
	}
	for _, want := range []string{"第一问", "第二问", "1/2", "2/2", "丁", "共 2 题", "请在桌面端作答", "q-300"} {
		if !strings.Contains(msg.Text, want) {
			t.Fatalf("降级正文缺 %q:\n%s", want, msg.Text)
		}
	}
}

// TestQuestionCardDegrades 其余「卡片表达不了」的形态都必须降级，且说清原因 —— 绝不静默。
func TestQuestionCardDegrades(t *testing.T) {
	cases := []struct {
		name string
		ev   *events.AskUserQuestion
		want string // 降级原因里应出现的关键词
	}{
		{"多选", questionEvent("q-400", events.QuestionItem{Question: "选几个？", Options: options("A", "B"), Multi: true}), "多选题"},
		{"kind 多选", questionEvent("q-401", events.QuestionItem{Question: "选几个？", Kind: events.QuestionKindMulti, Options: options("A", "B")}), "多选题"},
		{"无选项", questionEvent("q-402", events.QuestionItem{Question: "说说看？"}), "无选项"},
		{"只给 spec", questionEvent("q-403", events.QuestionItem{Question: "选一个", Spec: []byte(`{"options":[{"id":"a","label":"A"}]}`)}), "选项在 spec 里"},
		{"自由输入", questionEvent("q-404", events.QuestionItem{Question: "你的想法？", Kind: events.QuestionKindText}), "题型 text"},
		{"空选项文案", questionEvent("q-405", events.QuestionItem{Question: "选？", Options: options("A", " ")}), "选项缺文案"},
		{"缺批次锚", &events.AskUserQuestion{Questions: []events.QuestionItem{{Id: "x", Question: "选？", Options: options("A", "B")}}}, "缺少批次锚"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			msg := QuestionCard(c.ev)
			if msg.Kind != KindMarkdown || msg.Card != nil {
				t.Fatalf("应降级为文本：kind=%s", msg.Kind)
			}
			if !strings.Contains(msg.Text, c.want) {
				t.Fatalf("降级原因缺 %q:\n%s", c.want, msg.Text)
			}
			if !strings.Contains(msg.Text, "请在桌面端作答") {
				t.Fatalf("降级必须说「请在桌面端作答」:\n%s", msg.Text)
			}
		})
	}
}

// TestQuestionCardNil 空事件也不许 panic（IM 网关不能因为一条脏事件断开）。
func TestQuestionCardNil(t *testing.T) {
	msg := QuestionCard(nil)
	if msg.Kind != KindMarkdown || !strings.Contains(msg.Text, "请在桌面端作答") {
		t.Fatalf("nil 事件应降级为一句可读文本：%+v", msg)
	}
}

// TestQuestionValueRoundTrip 按钮载荷编解码：id 里的竖线/中文不影响解析（URL 转义后分隔）。
func TestQuestionValueRoundTrip(t *testing.T) {
	cases := []struct {
		batch, qid string
		idx        int
	}{
		{"q-123", "q-123-1", 0},
		{"q-123", "q-123-4", 3},
		{"带|竖线", "题|1", 2},
	}
	for _, c := range cases {
		ch, ok := ParseQuestionValue(QuestionValue(c.batch, c.qid, c.idx))
		if !ok || ch.Skip || ch.BatchID != c.batch || ch.QuestionID != c.qid || ch.OptionIndex != c.idx {
			t.Fatalf("往返失败 %+v → %+v ok=%v", c, ch, ok)
		}
	}
	skip, ok := ParseQuestionValue(QuestionSkipValue("q-1", "q-1-1"))
	if !ok || !skip.Skip || skip.BatchID != "q-1" || skip.QuestionID != "q-1-1" {
		t.Fatalf("skip 解析 = %+v ok=%v", skip, ok)
	}
	for _, bad := range []string{"", "a", "a|b", "a|b|c", "a|b|-1", "a|b|skipx"} {
		if _, ok := ParseQuestionValue(bad); ok {
			t.Fatalf("非法载荷 %q 不应通过解析", bad)
		}
	}
}

// TestAnswerForOption 回答同时填两个通道：Answer 是选项文本（v1 语义），Value 是结构化载荷
// {"option":"<id 或下标>","label":"<选项原文>"}（protocol §2：选项 id 可选、label 必填，
// 回答里两样都带；无 id 时用下标字符串 —— IM 与桌面端同一口径）。
func TestAnswerForOption(t *testing.T) {
	a := AnswerForOption("q-1-2", 2, "方案 C")
	if a.QuestionId != "q-1-2" || a.Answer != "方案 C" {
		t.Fatalf("回答 = %+v", a)
	}
	if string(a.Value) != `{"option":"2","label":"方案 C"}` {
		t.Fatalf("结构化载荷 = %s", a.Value)
	}

	// label 里的引号/换行必须被正确转义：机器行是模型唯一的结构化依据，
	// 半截 JSON 比没有更糟（模型会照着残片猜）。
	weird := AnswerForOption("q-9-1", 0, "他说的\"方案 A\"\n（带换行）")
	if !json.Valid(weird.Value) {
		t.Fatalf("label 含引号/换行时必须仍是合法 JSON: %s", weird.Value)
	}
	var got struct {
		Option string `json:"option"`
		Label  string `json:"label"`
	}
	if err := json.Unmarshal(weird.Value, &got); err != nil {
		t.Fatalf("结构化载荷解析失败: %v (%s)", err, weird.Value)
	}
	if got.Option != "0" || got.Label != "他说的\"方案 A\"\n（带换行）" {
		t.Fatalf("转义后内容 = %+v", got)
	}
}
