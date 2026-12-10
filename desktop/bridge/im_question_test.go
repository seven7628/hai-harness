package main

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/seven7628/hai-harness/events"
	"github.com/seven7628/hai-harness/im"
	implugin "github.com/seven7628/hai-harness/plugin/im"
)

// IM 提问卡（载体 A `ask_user` → 飞书卡片按钮 → Session.AnswerQuestions）。
// 依据 docs/agentic-ui/05-audit.md §5 O1：复用审批卡那条回调通道，不新造协议。

// questionTestBridge 一个带镜像的桥（事件侧能推到 c1）。
// u1 与 u2 是群里两个被授权的成员（重复点击回执按人幂等：第二个人也要被告知）。
func questionTestBridge(t *testing.T) (*imBridge, *testGateway) {
	t.Helper()
	cfg := im.DefaultConfig()
	cfg.Gateways = []im.GatewayConfig{{
		ID: "g1", Type: "testgw", Enabled: true, AllowUsers: []string{"u1", "u2"},
		Routes: []im.RouteConfig{{Chat: im.Chat{Gateway: "testgw", ChatID: "c1"}, Workspace: "/ws/a"}},
	}}
	cfg.Mirrors = []im.MirrorConfig{{
		SessionID: "im-testgw-c1",
		Chat:      im.Chat{Gateway: "testgw", ChatID: "c1"},
		Mode:      im.MirrorBidirectional,
	}}
	return newTestBridge(t, cfg)
}

// askQuestion 走真实的事件路径（OnSessionEvent → 渲染 → 发送 → 登记待答）。
func askQuestion(b *imBridge, ev *events.AskUserQuestion) {
	b.OnSessionEvent("/ws/a", "im-testgw-c1", ev)
}

func singleChoice(id string) *events.AskUserQuestion {
	return &events.AskUserQuestion{
		Id: id,
		Questions: []events.QuestionItem{{
			Id:       id + "-1",
			Question: "用哪个方案？",
			Options:  []events.QuestionOption{{Label: "方案 A"}, {Label: "方案 B"}},
		}},
		EventType: events.AskUserQuestionType,
	}
}

func pendingCount(b *imBridge) int {
	b.mu.Lock()
	defer b.mu.Unlock()
	return len(b.pendingQuestions)
}

// TestIMQuestionCardAnswers 点选项 → AnswerQuestions 恰好一次；重复点击不再调用；
// 未授权用户点同一张卡被拒（群里他人不能代答）。
func TestIMQuestionCardAnswers(t *testing.T) {
	b, tg := questionTestBridge(t)
	askQuestion(b, singleChoice("q-1"))

	if len(tg.sent) != 1 || tg.sent[0].Kind != im.KindCard || tg.sent[0].Card == nil {
		t.Fatalf("单题单选应发一张卡片: %+v", tg.sent)
	}
	card := tg.sent[0].Card
	if len(card.Buttons) != 3 {
		t.Fatalf("按钮数 = %d（2 选项 + 先不答）: %+v", len(card.Buttons), card.Buttons)
	}
	if pendingCount(b) != 1 {
		t.Fatalf("卡片发出后应登记一条待答，实际 %d", pendingCount(b))
	}

	var (
		calls     int
		gotBatch  string
		gotWS     string
		gotSID    string
		gotAnswer []events.QuestionAnswer
	)
	b.answerFn = func(ws, sessionID, batchID string, answers []events.QuestionAnswer) error {
		calls++
		gotWS, gotSID, gotBatch, gotAnswer = ws, sessionID, batchID, answers
		return nil
	}

	click := func(value, user string) {
		b.OnGatewayAction(im.GatewayAction{
			Chat:     im.Chat{Gateway: "testgw", ChatID: "c1"},
			ButtonID: "answer",
			Value:    value,
			UserID:   user,
		})
	}

	// 点第二个选项（方案 B）
	click(card.Buttons[1].Value, "u1")
	if calls != 1 {
		t.Fatalf("AnswerQuestions 应调用 1 次，实际 %d", calls)
	}
	if gotWS != "/ws/a" || gotSID != "im-testgw-c1" || gotBatch != "q-1" {
		t.Fatalf("回答路由错误: ws=%s sid=%s batch=%s", gotWS, gotSID, gotBatch)
	}
	if len(gotAnswer) != 1 {
		t.Fatalf("一次点选 = 一条回答，实际 %+v", gotAnswer)
	}
	// 回答值始终带 label（protocol §2：id 可选、label 必填）：IM 用下标字符串当 id
	if a := gotAnswer[0]; a.QuestionId != "q-1-1" || a.Answer != "方案 B" ||
		string(a.Value) != `{"option":"1","label":"方案 B"}` {
		t.Fatalf("回答内容 = %+v (value=%s)", a, a.Value)
	}

	// 幂等：同一 (batchID, questionID) 第二次点击不再调 Session
	click(card.Buttons[1].Value, "u1")
	if calls != 1 {
		t.Fatalf("重复点击不应再调用 AnswerQuestions，实际 %d", calls)
	}

	// 未授权用户（不在 AllowUsers）→ 拒绝，不代答
	click(card.Buttons[0].Value, "ou_stranger")
	if calls != 1 {
		t.Fatalf("未授权用户不应触发 AnswerQuestions，实际 %d", calls)
	}

	// 伪造下标（越界）→ 拒绝，不猜
	click(im.QuestionValue("q-1", "q-1-1", 9), "u1")
	if calls != 1 {
		t.Fatalf("越界下标不应触发 AnswerQuestions，实际 %d", calls)
	}
}

// TestIMQuestionSkipDoesNotAnswer 点「先不答」→ 不调 Session，回一条「已忽略」，条目摘掉。
func TestIMQuestionSkipDoesNotAnswer(t *testing.T) {
	b, tg := questionTestBridge(t)
	askQuestion(b, singleChoice("q-2"))

	called := false
	b.answerFn = func(ws, sessionID, batchID string, answers []events.QuestionAnswer) error {
		called = true
		return nil
	}
	skip := tg.sent[0].Card.Buttons[len(tg.sent[0].Card.Buttons)-1]
	if !strings.Contains(skip.Label, "先不答") {
		t.Fatalf("末位按钮应是「先不答」: %+v", skip)
	}
	before := len(tg.sent)
	b.OnGatewayAction(im.GatewayAction{
		Chat: im.Chat{Gateway: "testgw", ChatID: "c1"}, ButtonID: "answer", Value: skip.Value, UserID: "u1",
	})
	if called {
		t.Fatal("「先不答」不应调用 AnswerQuestions")
	}
	if pendingCount(b) != 0 {
		t.Fatalf("「先不答」应摘掉待答条目，剩余 %d", pendingCount(b))
	}
	if len(tg.sent) == before {
		t.Fatal("「先不答」必须回执（不能静默）")
	}
	if reply := tg.sent[len(tg.sent)-1].Text; !strings.Contains(reply, "已忽略") || !strings.Contains(reply, "q-2") {
		t.Fatalf("回执内容 = %q", reply)
	}
}

// TestIMQuestionDegradedBatchNotRegistered 多题（卡片表达不了）→ 只发文本、不登记待答；
// 此时任何按钮回调都不会答（不能把一批多题当成一题答掉）。
func TestIMQuestionDegradedBatchNotRegistered(t *testing.T) {
	b, tg := questionTestBridge(t)
	askQuestion(b, &events.AskUserQuestion{
		Id: "q-3",
		Questions: []events.QuestionItem{
			{Id: "q-3-1", Question: "第一问", Options: []events.QuestionOption{{Label: "甲"}, {Label: "乙"}}},
			{Id: "q-3-2", Question: "第二问", Options: []events.QuestionOption{{Label: "丙"}, {Label: "丁"}}},
		},
		EventType: events.AskUserQuestionType,
	})

	if len(tg.sent) != 1 || tg.sent[0].Kind != im.KindMarkdown {
		t.Fatalf("多题应降级为一条文本: %+v", tg.sent)
	}
	for _, want := range []string{"1/2", "2/2", "请在桌面端作答"} {
		if !strings.Contains(tg.sent[0].Text, want) {
			t.Fatalf("降级正文缺 %q:\n%s", want, tg.sent[0].Text)
		}
	}
	if pendingCount(b) != 0 {
		t.Fatalf("降级批次不应登记待答，实际 %d", pendingCount(b))
	}

	called := false
	b.answerFn = func(ws, sessionID, batchID string, answers []events.QuestionAnswer) error {
		called = true
		return nil
	}
	b.OnGatewayAction(im.GatewayAction{
		Chat: im.Chat{Gateway: "testgw", ChatID: "c1"}, ButtonID: "answer",
		Value: im.QuestionValue("q-3", "q-3-1", 0), UserID: "u1",
	})
	if called {
		t.Fatal("未登记的批次不应调用 AnswerQuestions")
	}
}

// TestIMQuestionAnswerFailureAllowsRetry 回答没生效（会话没了 / 等待器已关）→ 回执 + 回滚
// 幂等标记：用户重试还能答（否则这张卡会永久失效，且用户不知道为什么）。
func TestIMQuestionAnswerFailureAllowsRetry(t *testing.T) {
	b, tg := questionTestBridge(t)
	askQuestion(b, singleChoice("q-4"))

	calls := 0
	b.answerFn = func(ws, sessionID, batchID string, answers []events.QuestionAnswer) error {
		calls++
		if calls == 1 {
			return errors.New("no pending question batch for this id")
		}
		return nil
	}
	value := tg.sent[0].Card.Buttons[0].Value
	click := func() {
		b.OnGatewayAction(im.GatewayAction{
			Chat: im.Chat{Gateway: "testgw", ChatID: "c1"}, ButtonID: "answer", Value: value, UserID: "u1",
		})
	}
	before := len(tg.sent)
	click()
	if calls != 1 {
		t.Fatalf("首次点击应调用一次，实际 %d", calls)
	}
	if len(tg.sent) == before {
		t.Fatal("回答没生效必须回执（不能静默）")
	}
	if reply := tg.sent[len(tg.sent)-1].Text; !strings.Contains(reply, "请在桌面端作答") {
		t.Fatalf("失败回执 = %q", reply)
	}
	click() // 重试：幂等标记已回滚，应再次调用
	if calls != 2 {
		t.Fatalf("失败后重试应再次调用（幂等标记须回滚），实际 %d", calls)
	}
}

// TestIMQuestionSessionClosedDropsPending 会话关闭 → 摘掉待答（陈旧点击按 stale 处理，
// 不会落到一个已经没人等的会话上）。
func TestIMQuestionSessionClosedDropsPending(t *testing.T) {
	b, _ := questionTestBridge(t)
	askQuestion(b, singleChoice("q-5"))
	if pendingCount(b) != 1 {
		t.Fatalf("应登记 1 条待答，实际 %d", pendingCount(b))
	}
	b.OnSessionEvent("/ws/a", "im-testgw-c1", &events.SessionClosed{SessionId: "im-testgw-c1", EventType: events.SessionClosedType})
	if pendingCount(b) != 0 {
		t.Fatalf("会话关闭后应清空待答，剩余 %d", pendingCount(b))
	}
}

// questionTestBridgeAudit 与 questionTestBridge 相同，但审计写到临时文件（断言对外可观测面）。
func questionTestBridgeAudit(t *testing.T, auditPath string) (*imBridge, *testGateway) {
	t.Helper()
	cfg := im.DefaultConfig()
	cfg.Enabled = true
	cfg.Gateways = []im.GatewayConfig{{
		ID: "g1", Type: "testgw", Enabled: true, AllowUsers: []string{"u1"},
		Routes: []im.RouteConfig{{Chat: im.Chat{Gateway: "testgw", ChatID: "c1"}, Workspace: "/ws/a"}},
	}}
	cfg.Mirrors = []im.MirrorConfig{{
		SessionID: "im-testgw-c1",
		Chat:      im.Chat{Gateway: "testgw", ChatID: "c1"},
		Mode:      im.MirrorBidirectional,
	}}
	initTestGateway()
	gw, _ := im.New("testgw", nil)
	rt := &implugin.Runtime{Router: im.NewRouter(cfg), Security: im.NewSecurity(cfg, auditPath)}
	rt.SetConfig(cfg)
	rt.PutGateway("g1", gw)
	b := newIMBridge(rt)
	b.Attach()
	return b, gw.(*testGateway)
}

// auditActions 读出审计日志里的全部 action（按写入顺序）。
func auditActions(t *testing.T, path string) []string {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("读审计日志: %v", err)
	}
	var out []string
	for _, line := range strings.Split(strings.TrimSpace(string(raw)), "\n") {
		if strings.TrimSpace(line) == "" {
			continue
		}
		var e im.AuditEntry
		if err := json.Unmarshal([]byte(line), &e); err != nil {
			t.Fatalf("审计行不是合法 JSON（%v）：%s", err, line)
		}
		out = append(out, e.Action)
	}
	return out
}

// TestIMQuestionAuditTrail 答了 / 重复点 / 被拒 各留一条审计 —— 这是排查「为什么没答上」的唯一线索。
func TestIMQuestionAuditTrail(t *testing.T) {
	auditPath := filepath.Join(t.TempDir(), "im-audit.jsonl")
	b, tg := questionTestBridgeAudit(t, auditPath)
	askQuestion(b, singleChoice("q-6"))
	b.answerFn = func(ws, sessionID, batchID string, answers []events.QuestionAnswer) error { return nil }

	value := tg.sent[0].Card.Buttons[0].Value
	click := func(v, user string) {
		b.OnGatewayAction(im.GatewayAction{
			Chat: im.Chat{Gateway: "testgw", ChatID: "c1"}, ButtonID: "answer", Value: v, UserID: user,
		})
	}
	click(value, "u1")          // 正常作答
	click(value, "u1")          // 重复点击
	click(value, "ou_stranger") // 未授权

	counts := map[string]int{}
	for _, a := range auditActions(t, auditPath) {
		counts[a]++
	}
	if counts["question_answer"] != 1 {
		t.Fatalf("question_answer 审计 = %d, want 1（全部：%+v）", counts["question_answer"], counts)
	}
	if counts["question_answer_dup"] != 1 {
		t.Fatalf("question_answer_dup 审计 = %d, want 1（全部：%+v）", counts["question_answer_dup"], counts)
	}
	if counts["action_rejected"] < 1 {
		t.Fatalf("未授权点击必须留 action_rejected 审计（全部：%+v）", counts)
	}
}

// updateGateway 带 UpdateMessage 能力的网关（原地改写卡片，而不是补发一条新消息）。
type updateGateway struct {
	*testGateway
	updated []im.OutMessage
}

func (u *updateGateway) Capabilities() im.Capabilities {
	return im.Capabilities{CardButtons: true, Markdown: true, UpdateMessage: true}
}

func (u *updateGateway) Update(ctx context.Context, mid string, m im.OutMessage) error {
	u.updated = append(u.updated, m)
	return nil
}

// newUpdateBridge 与 questionTestBridge 同构，但网关声明可更新消息。
func newUpdateBridge(t *testing.T) (*imBridge, *updateGateway) {
	t.Helper()
	chat := im.Chat{Gateway: "testgw", ChatID: "c1"}
	cfg := im.DefaultConfig()
	cfg.Enabled = true
	cfg.Gateways = []im.GatewayConfig{{
		ID: "g1", Type: "testgw", Enabled: true, AllowUsers: []string{"u1"},
		Routes: []im.RouteConfig{{Chat: chat, Workspace: "/ws/a"}},
	}}
	cfg.Mirrors = []im.MirrorConfig{{SessionID: "im-testgw-c1", Chat: chat, Mode: im.MirrorBidirectional}}
	gw := &updateGateway{testGateway: &testGateway{typ: "testgw"}}
	rt := &implugin.Runtime{Router: im.NewRouter(cfg), Security: im.NewSecurity(cfg, "")}
	rt.SetConfig(cfg)
	rt.PutGateway("g1", gw)
	b := newIMBridge(rt)
	b.Attach()
	return b, gw
}

// TestIMQuestionSkipRewritesCard 平台支持改消息时，「先不答」原地改写这张卡
// （按钮消失、不补发新消息）—— 旧卡片留着按钮就是「还能点却不再处理」。
func TestIMQuestionSkipRewritesCard(t *testing.T) {
	b, gw := newUpdateBridge(t)
	askQuestion(b, singleChoice("q-7"))
	if len(gw.sent) != 1 || gw.sent[0].Card == nil {
		t.Fatalf("应发一张卡片: %+v", gw.sent)
	}
	skip := gw.sent[0].Card.Buttons[len(gw.sent[0].Card.Buttons)-1]
	b.OnGatewayAction(im.GatewayAction{
		Chat: im.Chat{Gateway: "testgw", ChatID: "c1"}, ButtonID: "answer", Value: skip.Value, UserID: "u1",
	})
	if len(gw.updated) != 1 {
		t.Fatalf("应原地改写卡片，实际 update %d 次", len(gw.updated))
	}
	if len(gw.sent) != 1 {
		t.Fatalf("原地改写不应补发新消息，实际发 %d 条", len(gw.sent))
	}
	u := gw.updated[0]
	if u.Kind != im.KindCard || u.Card == nil || len(u.Card.Buttons) != 0 {
		t.Fatalf("改写后的卡片不应再有按钮: %+v", u)
	}
	if !strings.Contains(u.Card.Body, "已忽略") {
		t.Fatalf("改写内容 = %q", u.Card.Body)
	}
}

// --- S-11 答题回执 ---

// TestIMQuestionAnswerRewritesCard 平台支持改消息（飞书 Patch）→ 答完**原地**把卡片改成
// 「已选：<label>」+ 零按钮（首选方案 a：读者一眼看到发生了什么，也不会再点）。
func TestIMQuestionAnswerRewritesCard(t *testing.T) {
	b, gw := newUpdateBridge(t)
	askQuestion(b, singleChoice("q-8"))
	if len(gw.sent) != 1 || gw.sent[0].Card == nil {
		t.Fatalf("应发一张卡片: %+v", gw.sent)
	}
	b.answerFn = func(ws, sessionID, batchID string, answers []events.QuestionAnswer) error { return nil }

	b.OnGatewayAction(im.GatewayAction{
		Chat: im.Chat{Gateway: "testgw", ChatID: "c1"}, ButtonID: "answer",
		Value: im.QuestionValue("q-8", "q-8-1", 1), UserID: "u1",
	})

	if len(gw.updated) != 1 {
		t.Fatalf("答完应原地改写提问卡，实际 update %d 次", len(gw.updated))
	}
	if len(gw.sent) != 1 {
		t.Fatalf("能改写时不应再补发消息（聊天窗口不刷屏），实际 %d 条", len(gw.sent))
	}
	u := gw.updated[0]
	if u.Kind != im.KindCard || u.Card == nil {
		t.Fatalf("改写应是卡片：%+v", u)
	}
	if len(u.Card.Buttons) != 0 {
		t.Fatalf("已答卡片不应再有按钮: %+v", u.Card.Buttons)
	}
	if !strings.Contains(u.Card.Body, "已选：方案 B") {
		t.Fatalf("回执正文 = %q（必须看得见选了哪一项）", u.Card.Body)
	}
}

// TestIMQuestionAnswerRepliesWhenNoUpdate 平台不能改消息 → 补一条 ≤1 行回执
// （方案 b）：答题绝不会无声无息地结束。
func TestIMQuestionAnswerRepliesWhenNoUpdate(t *testing.T) {
	b, tg := questionTestBridge(t)
	askQuestion(b, singleChoice("q-9"))
	b.answerFn = func(ws, sessionID, batchID string, answers []events.QuestionAnswer) error { return nil }

	before := len(tg.sent)
	b.OnGatewayAction(im.GatewayAction{
		Chat: im.Chat{Gateway: "testgw", ChatID: "c1"}, ButtonID: "answer",
		Value: im.QuestionValue("q-9", "q-9-1", 0), UserID: "u1",
	})
	if len(tg.sent) == before {
		t.Fatal("答完必须发回执（不能静默）")
	}
	reply := tg.sent[len(tg.sent)-1]
	if reply.Kind != im.KindMarkdown {
		t.Fatalf("无改写能力时回执应是文本：%+v", reply)
	}
	if !strings.Contains(reply.Text, "已收到") || !strings.Contains(reply.Text, "方案 A") || !strings.Contains(reply.Text, "q-9") {
		t.Fatalf("回执内容 = %q", reply.Text)
	}
	if strings.Contains(reply.Text, "\n") {
		t.Fatalf("回执必须 ≤1 行: %q", reply.Text)
	}
}

// TestIMQuestionDuplicateClickIsVisible 重复点击：**看得见**「这一题已经回答过：<label>」，
// 且绝不再调 AnswerQuestions；同一人连点只说一次（回执幂等，不刷屏）。
func TestIMQuestionDuplicateClickIsVisible(t *testing.T) {
	b, tg := questionTestBridge(t)
	askQuestion(b, singleChoice("q-10"))
	calls := 0
	b.answerFn = func(ws, sessionID, batchID string, answers []events.QuestionAnswer) error {
		calls++
		return nil
	}
	value := im.QuestionValue("q-10", "q-10-1", 1) // 方案 B
	click := func(user string) {
		b.OnGatewayAction(im.GatewayAction{
			Chat: im.Chat{Gateway: "testgw", ChatID: "c1"}, ButtonID: "answer", Value: value, UserID: user,
		})
	}

	click("u1") // 第一次：接受
	if calls != 1 {
		t.Fatalf("第一次点击应作答，实际 %d 次", calls)
	}
	after1 := len(tg.sent)

	click("u1") // 第二次：拒绝 + 回执
	if calls != 1 {
		t.Fatalf("重复点击不应再作答，实际 %d 次", calls)
	}
	if len(tg.sent) != after1+1 {
		t.Fatalf("重复点击必须**可见**（补一条回执），实际新增 %d 条", len(tg.sent)-after1)
	}
	dup := tg.sent[len(tg.sent)-1].Text
	if !strings.Contains(dup, "已经回答过") || !strings.Contains(dup, "方案 B") {
		t.Fatalf("重复回执 = %q（必须说清已答过 + 当时选的 label）", dup)
	}

	// 同一个人继续连点：不再刷屏（回执幂等）
	after2 := len(tg.sent)
	click("u1")
	click("u1")
	if len(tg.sent) != after2 {
		t.Fatalf("同一人的重复回执应幂等（不再补发），实际新增 %d 条", len(tg.sent)-after2)
	}
	if calls != 1 {
		t.Fatalf("连点不应再作答，实际 %d 次", calls)
	}

	// 另一个人点同一题：也要被告知（群聊里不能因为别人点过就静默）
	click("u2")
	if len(tg.sent) != after2+1 {
		t.Fatalf("另一位点击者也应看到「已答过」，实际新增 %d 条", len(tg.sent)-after2)
	}
}

// TestIMQuestionStaleClickIsVisible 批次已收尾（超时/会话关闭/桌面端已答）后点旧卡片：
// 不答是对的，但必须说一句「这卡已失效」，而不是让按钮永远不动。
func TestIMQuestionStaleClickIsVisible(t *testing.T) {
	b, tg := questionTestBridge(t)
	askQuestion(b, singleChoice("q-11"))
	b.OnSessionEvent("/ws/a", "im-testgw-c1", &events.SessionClosed{SessionId: "im-testgw-c1", EventType: events.SessionClosedType})
	before := len(tg.sent)
	b.OnGatewayAction(im.GatewayAction{
		Chat: im.Chat{Gateway: "testgw", ChatID: "c1"}, ButtonID: "answer",
		Value: im.QuestionValue("q-11", "q-11-1", 0), UserID: "u1",
	})
	if len(tg.sent) != before+1 {
		t.Fatalf("失效卡片上的点击必须回执，实际新增 %d 条", len(tg.sent)-before)
	}
	if got := tg.sent[len(tg.sent)-1].Text; !strings.Contains(got, "已失效") {
		t.Fatalf("失效回执 = %q", got)
	}
}

// TestIMQuestionDuplicateOnUpdatePlatformSendsNewMessage 能改卡片的平台，重复点击也必须是
// **一条新消息**：把同一张卡再改一遍，读者眼里等于什么都没发生（改了 = 静默）。
func TestIMQuestionDuplicateOnUpdatePlatformSendsNewMessage(t *testing.T) {
	b, gw := newUpdateBridge(t)
	askQuestion(b, singleChoice("q-12"))
	b.answerFn = func(ws, sessionID, batchID string, answers []events.QuestionAnswer) error { return nil }
	value := im.QuestionValue("q-12", "q-12-1", 1)
	click := func() {
		b.OnGatewayAction(im.GatewayAction{
			Chat: im.Chat{Gateway: "testgw", ChatID: "c1"}, ButtonID: "answer", Value: value, UserID: "u1",
		})
	}

	click() // 答：原地改写卡片
	if len(gw.updated) != 1 || len(gw.sent) != 1 {
		t.Fatalf("首次作答应改写卡片、不补发：update=%d sent=%d", len(gw.updated), len(gw.sent))
	}
	click() // 重复点击：新消息（而不是再改一次同一张卡）
	if len(gw.updated) != 1 {
		t.Fatalf("重复点击不应再改卡片（改了看不见），实际 update %d 次", len(gw.updated))
	}
	if len(gw.sent) != 2 {
		t.Fatalf("重复点击必须发一条新回执，实际 sent=%d", len(gw.sent))
	}
	if got := gw.sent[1].Text; !strings.Contains(got, "已经回答过：方案 B") {
		t.Fatalf("重复回执 = %q", got)
	}
}
