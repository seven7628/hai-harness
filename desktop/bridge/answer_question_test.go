package main

import (
	"context"
	"encoding/json"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/seven7628/hai-harness/events"
)

// answer_question 的结构化回答通道（docs/agentic-ui/10-protocol.md §3.3）：
// `answer`（纯文本 ≤4 KB）与 `value`（对象，序列化 ≤2 KB）一起收，超限**明确报错**。
//
// 为什么要有这条用例：超限若走「截断/静默丢弃」，模型会收到一段谁也没写过的答案，
// 而用户以为自己答过了 —— 这正是协议里「硬拒不是截断」要挡的那类状态。
func TestAnswerQuestionValueAndLimits(t *testing.T) {
	ws := t.TempDir()
	m, buf := testManager(t)
	bs, err := m.create(ws, "s1", "")
	if err != nil {
		t.Fatal(err)
	}
	answer := func(batch string, answers []any) map[string]any {
		m.dispatch(cmd(0, "answer_question", map[string]any{
			"workspace": ws, "session_id": "s1", "batch_id": batch, "answers": answers,
		}))
		return firstCommandResponse(readLines(buf))
	}

	// value 原样落到 QuestionAnswer（工具侧据此写机器行，不重新解析文本）
	wait := bs.questions.Begin("q1")
	resp := answer("q1", []any{map[string]any{
		"question_id": "q1-1", "answer": "方案 B", "value": map[string]any{"option": "b"},
	}})
	if resp == nil || resp["ok"] != true {
		t.Fatalf("应成功: %v", resp)
	}
	ans, err := wait(context.Background())
	if err != nil || len(ans) != 1 {
		t.Fatalf("等待器应收到 1 条回答: %+v, err=%v", ans, err)
	}
	if ans[0].Answer != "方案 B" || len(ans[0].Value) == 0 {
		t.Fatalf("answer 与 value 都要保留: %+v", ans[0])
	}
	var v struct {
		Option string `json:"option"`
	}
	if err := json.Unmarshal(ans[0].Value, &v); err != nil || v.Option != "b" {
		t.Fatalf("value 应原样透传: %s", ans[0].Value)
	}

	// 超限/坏形状：逐条给出稳定错误码，且**不**投递到等待器（批次仍挂起 → 用超时 ctx 收尾）
	cases := []struct {
		name   string
		answer map[string]any
		code   string
	}{
		{"answer 超 4KB", map[string]any{"question_id": "q-1", "answer": strings.Repeat("a", events.MaxQuestionAnswerBytes+1)}, "answer_too_large"},
		{"value 超 2KB", map[string]any{"question_id": "q-1", "value": map[string]any{"text": strings.Repeat("b", events.MaxQuestionValueBytes+1)}}, "value_too_large"},
		{"value 不是对象", map[string]any{"question_id": "q-1", "value": []any{"b"}}, "value_invalid"},
	}
	for i, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			batch := "q-bad-" + strconv.Itoa(i)
			wait := bs.questions.Begin(batch)
			resp := answer(batch, []any{c.answer})
			if resp == nil || resp["ok"] != false {
				t.Fatalf("应拒绝: %v", resp)
			}
			if resp["code"] != c.code {
				t.Fatalf("错误码应为 %q（前端据此说清怎么办）: %v", c.code, resp)
			}
			ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
			defer cancel()
			if got, err := wait(ctx); err == nil {
				t.Fatalf("被拒绝的回答不得投递给等待器: %+v", got)
			}
		})
	}

	// 边界值本身合法（>上限才拒，不是 >=）：answer 恰好 4 KB。
	edgeWait := bs.questions.Begin("q-edge")
	if resp := answer("q-edge", []any{map[string]any{
		"question_id": "q-1", "answer": strings.Repeat("a", events.MaxQuestionAnswerBytes),
		"value": map[string]any{"text": strings.Repeat("b", events.MaxQuestionValueBytes-len(`{"text":""}`))},
	}}); resp == nil || resp["ok"] != true {
		t.Fatalf("恰好等于上限应接受: %v", resp)
	}
	if ans, err := edgeWait(context.Background()); err != nil || len(ans) != 1 || len(ans[0].Value) != events.MaxQuestionValueBytes {
		t.Fatalf("value 恰好 2 KB 应原样透传（len=%d, err=%v）", len(ans[0].Value), err)
	}
}

// 待答批次是 checkpoint 投影（刷新后 UI 只能看到这份），所以 kind/spec 必须显式赋值：
// 漏一个字段的表现是「事件流对、刷新后组件退化成纯选项列表」——最难查的那种漂移。
func TestPendingQuestionKeepsKindAndSpec(t *testing.T) {
	r := NewViewReducer()
	spec := json.RawMessage(`{"options":[{"id":"a","label":"A"},{"id":"b","label":"B"}]}`)
	if err := r.ApplyPlain(&events.AskUserQuestion{
		RunId: "r1", Id: "batch-1", Timestamp: time.Now(), EventType: events.AskUserQuestionType,
		Questions: []events.QuestionItem{{
			Id: "q1", Question: "用哪个？", Kind: events.QuestionKindChoice, Spec: spec,
			Options: []events.QuestionOption{{Label: "A"}, {Label: "B"}},
		}},
	}); err != nil {
		t.Fatal(err)
	}
	cp := r.Snapshot()
	if len(cp.PendingQuestions) != 1 || len(cp.PendingQuestions[0].Items) != 1 {
		t.Fatalf("投影缺项: %+v", cp.PendingQuestions)
	}
	it := cp.PendingQuestions[0].Items[0]
	if it.Kind != events.QuestionKindChoice {
		t.Fatalf("kind 丢了（刷新后组件会退化）: %+v", it)
	}
	if string(it.Spec) != string(spec) {
		t.Fatalf("spec 丢了或变了: %s", it.Spec)
	}
	if len(it.Options) != 2 {
		t.Fatalf("v1 options 仍须保留（旧读者只认它）: %+v", it.Options)
	}

	// JSON 线上形状：omitempty 生效（旧事件重放不会多出空字段）
	if err := r.ApplyPlain(&events.AskUserQuestion{
		RunId: "r2", Id: "batch-2", Timestamp: time.Now(), EventType: events.AskUserQuestionType,
		Questions: []events.QuestionItem{{Id: "q2", Question: "还有吗？"}},
	}); err != nil {
		t.Fatal(err)
	}
	var legacy []PendingQuestionItem
	for _, q := range r.Snapshot().PendingQuestions {
		if q.ID == "batch-2" {
			legacy = q.Items
		}
	}
	b, err := json.Marshal(legacy)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(b), `"kind"`) || strings.Contains(string(b), `"spec"`) {
		t.Fatalf("旧形状事件的投影不得凭空长出 kind/spec: %s", b)
	}
}
