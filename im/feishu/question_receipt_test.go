package feishu

import (
	"strings"
	"testing"

	"github.com/seven7628/hai-harness/events"
	"github.com/seven7628/hai-harness/im"
)

// S-11 答题回执的**平台侧**形态：已答卡片换成飞书卡片 JSON 后，必须真的是「零按钮 +
// 正文里看得见已选那一项」—— im 层说「没有按钮」是一回事，落到 `behaviors.callback`
// 还是不是另一回事（卡片是手写 JSON，多一个元素就多一个能点的地方）。
func TestAnsweredCardRendersWithoutButtons(t *testing.T) {
	q := events.QuestionItem{
		Id:       "q-700-1",
		Question: "用哪个方案？",
		Options: []events.QuestionOption{
			{Label: "方案 A"}, {Label: "方案 B"},
		},
	}
	// 前置对照：同一份素材的「活卡片」必须有按钮（否则下面的断言等于没测）
	live := msgToCard(im.QuestionCard(&events.AskUserQuestion{
		Id: "q-700", Questions: []events.QuestionItem{q}, EventType: events.AskUserQuestionType,
	}))
	if n := buttonElements(live); n != 3 {
		t.Fatalf("活卡片按钮数 = %d, want 3", n)
	}

	card := msgToCard(im.QuestionAnsweredCard("q-700", q, 1, "方案 B"))
	if n := buttonElements(card); n != 0 {
		t.Fatalf("已答卡片渲染出 %d 个按钮（还能点 = 会再被静默吞一次）", n)
	}
	body := cardBody(card)
	for _, want := range []string{"已选：方案 B", "用哪个方案？", "方案 A", "q-700"} {
		if !strings.Contains(body, want) {
			t.Fatalf("已答卡片正文缺 %q:\n%s", want, body)
		}
	}
	if title := cardHeaderTitle(card); !strings.Contains(title, "已作答") {
		t.Fatalf("卡片标题 = %q，应说明这题已作答", title)
	}
}

// buttonElements 数 body.elements 里 tag=button 的元素。
func buttonElements(card map[string]any) int {
	n := 0
	for _, el := range cardElements(card) {
		if m, ok := el.(map[string]any); ok && m["tag"] == "button" {
			n++
		}
	}
	return n
}

// cardBody 拼出 body.elements 里所有 markdown 元素的 content。
func cardBody(card map[string]any) string {
	var b strings.Builder
	for _, el := range cardElements(card) {
		if m, ok := el.(map[string]any); ok {
			if s, ok := m["content"].(string); ok {
				b.WriteString(s)
				b.WriteString("\n")
			}
		}
	}
	return b.String()
}

func cardElements(card map[string]any) []any {
	body, _ := card["body"].(map[string]any)
	if body == nil {
		return nil
	}
	els, _ := body["elements"].([]any)
	return els
}

func cardHeaderTitle(card map[string]any) string {
	header, _ := card["header"].(map[string]any)
	title, _ := header["title"].(map[string]any)
	s, _ := title["content"].(string)
	return s
}
