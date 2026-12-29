package acp

import (
	"strings"
	"testing"
	"time"

	"github.com/seven7628/hai-harness/events"
)

func TestAskUserQuestionWithoutElicitationAnswersFallback(t *testing.T) {
	c, fb, sid, _ := startSessionServer(t)

	_, respCh := c.callAsync("session/prompt", promptParams(sid, "ask me"))
	fb.waitCall(t, "ask_batch", 2*time.Second)
	fb.emit(sid, &events.AskUserQuestion{
		Id: "batch-1",
		Questions: []events.QuestionItem{
			{Id: "q1", Question: "Which option?", Options: []events.QuestionOption{{Label: "A"}, {Label: "B"}}},
			{Id: "q2", Question: "Any notes?"},
		},
		EventType: events.AskUserQuestionType,
	})

	payload := fb.waitCall(t, "answer_question", 2*time.Second)
	if payload["session_id"] != sid || payload["batch_id"] != "batch-1" {
		t.Fatalf("answer_question payload: %v", payload)
	}
	answers := mustSlice(t, payload["answers"], "answers")
	if len(answers) != 2 {
		t.Fatalf("answers len = %d, want 2", len(answers))
	}
	for i, wantID := range []string{"q1", "q2"} {
		a := mustMap(t, answers[i], "answer")
		if a["question_id"] != wantID {
			t.Fatalf("answers[%d].question_id = %v, want %s", i, a["question_id"], wantID)
		}
		if a["answer"] != elicitUnsupportedFallback {
			t.Fatalf("answers[%d].answer = %v, want fallback text", i, a["answer"])
		}
	}
	time.Sleep(40 * time.Millisecond)
	if c.srvReqs.has(func(m map[string]any) bool { return true }) {
		t.Fatal("must not send elicitation/create when the client did not advertise it")
	}

	fb.emit(sid, emitAgentEnd("r1", "stop", "", ""))
	if got := awaitResultField(t, awaitResponse(t, respCh, "prompt", 2*time.Second), "stopReason"); got != "end_turn" {
		t.Fatalf("stopReason = %q", got)
	}
}

func TestAskUserQuestionWithElicitation(t *testing.T) {
	fb := newFakeBridge()
	fb.setHandler(defaultNewSessionHandler)
	c := startTestServer(t, fb)
	c.initialize(map[string]any{"elicitation": map[string]any{"form": map[string]any{}}})
	sid := c.newSession(t.TempDir())

	_, respCh := c.callAsync("session/prompt", promptParams(sid, "ask me"))
	fb.waitCall(t, "ask_batch", 2*time.Second)
	fb.emit(sid, &events.AskUserQuestion{
		Id: "batch-2",
		Questions: []events.QuestionItem{
			{Id: "q1", Question: "Pick one", Options: []events.QuestionOption{{Label: "A"}, {Label: "B"}}},
			{Id: "q2", Question: "Pick many", Multi: true, Options: []events.QuestionOption{{Label: "X"}, {Label: "Y"}}},
		},
		EventType: events.AskUserQuestionType,
	})

	req := c.nextServerRequest("elicitation/create", 2*time.Second)
	params := mustMap(t, req["params"], "elicitation params")
	if params["sessionId"] != sid {
		t.Fatalf("sessionId = %v, want %s", params["sessionId"], sid)
	}
	if params["mode"] != "form" {
		t.Fatalf("mode = %v, want form", params["mode"])
	}
	msg := mustString(t, params["message"], "message")
	if !strings.Contains(msg, "Pick one") || !strings.Contains(msg, "Pick many") {
		t.Fatalf("message should include question texts: %q", msg)
	}
	schema := mustMap(t, params["requestedSchema"], "requestedSchema")
	if schema["type"] != "object" {
		t.Fatalf("schema.type = %v", schema["type"])
	}
	props := mustMap(t, schema["properties"], "properties")
	q1 := mustMap(t, props["q1"], "q1")
	if q1["type"] != "string" || q1["title"] != "Pick one" {
		t.Fatalf("q1 schema = %v", q1)
	}
	q1Enum := mustSlice(t, q1["enum"], "q1.enum")
	if len(q1Enum) != 2 || q1Enum[0] != "A" || q1Enum[1] != "B" {
		t.Fatalf("q1.enum = %v", q1Enum)
	}
	q2 := mustMap(t, props["q2"], "q2")
	if q2["type"] != "array" {
		t.Fatalf("q2.type = %v, want array", q2["type"])
	}
	items := mustMap(t, q2["items"], "q2.items")
	if items["type"] != "string" {
		t.Fatalf("q2.items.type = %v", items["type"])
	}
	if enum := mustSlice(t, items["enum"], "q2.items.enum"); len(enum) != 2 || enum[0] != "X" || enum[1] != "Y" {
		t.Fatalf("q2.items.enum = %v", enum)
	}
	if required := mustSlice(t, schema["required"], "required"); len(required) != 2 {
		t.Fatalf("required = %v", required)
	}

	c.respond(req["id"], map[string]any{
		"action":  "accept",
		"content": map[string]any{"q1": "B", "q2": []any{"X", "Y"}},
	})
	payload := fb.waitCall(t, "answer_question", 2*time.Second)
	if payload["batch_id"] != "batch-2" {
		t.Fatalf("batch_id = %v", payload["batch_id"])
	}
	answers := mustSlice(t, payload["answers"], "answers")
	if len(answers) != 2 {
		t.Fatalf("answers len = %d, want 2", len(answers))
	}
	a1 := mustMap(t, answers[0], "answers[0]")
	if a1["question_id"] != "q1" || a1["answer"] != "B" {
		t.Fatalf("answer q1 = %v", a1)
	}
	a2 := mustMap(t, answers[1], "answers[1]")
	if a2["question_id"] != "q2" || a2["answer"] != "X；Y" {
		t.Fatalf("answer q2 = %v", a2)
	}

	fb.emit(sid, emitAgentEnd("r1", "stop", "", ""))
	if got := awaitResultField(t, awaitResponse(t, respCh, "prompt", 2*time.Second), "stopReason"); got != "end_turn" {
		t.Fatalf("stopReason = %q", got)
	}
}

func TestAskUserQuestionElicitationDeclineAndErrorFallback(t *testing.T) {
	cases := []struct {
		name   string
		answer func(c *testClient, id any)
	}{
		{"decline", func(c *testClient, id any) {
			c.respond(id, map[string]any{"action": "decline"})
		}},
		{"cancel", func(c *testClient, id any) {
			c.respond(id, map[string]any{"action": "cancel"})
		}},
		{"unknown action", func(c *testClient, id any) {
			c.respond(id, map[string]any{"action": "whatever"})
		}},
		{"client error", func(c *testClient, id any) {
			c.respondError(id, -32603, "boom")
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			fb := newFakeBridge()
			fb.setHandler(defaultNewSessionHandler)
			c := startTestServer(t, fb)
			c.initialize(map[string]any{"elicitation": map[string]any{"form": map[string]any{}}})
			sid := c.newSession(t.TempDir())

			_, respCh := c.callAsync("session/prompt", promptParams(sid, "ask me"))
			fb.waitCall(t, "ask_batch", 2*time.Second)
			fb.emit(sid, &events.AskUserQuestion{
				Id:        "batch-3",
				Questions: []events.QuestionItem{{Id: "q1", Question: "Which?"}},
				EventType: events.AskUserQuestionType,
			})
			req := c.nextServerRequest("elicitation/create", 2*time.Second)
			tc.answer(c, req["id"])
			payload := fb.waitCall(t, "answer_question", 2*time.Second)
			answers := mustSlice(t, payload["answers"], "answers")
			if len(answers) != 1 {
				t.Fatalf("answers len = %d", len(answers))
			}
			a := mustMap(t, answers[0], "answer")
			if a["answer"] != elicitDeclinedFallback {
				t.Fatalf("fallback answer = %v, want %q", a["answer"], elicitDeclinedFallback)
			}
			fb.emit(sid, emitAgentEnd("r1", "stop", "", ""))
			awaitResponse(t, respCh, "prompt", 2*time.Second)
		})
	}
}

func TestAskUserQuestionZeroQuestionsStillAnswers(t *testing.T) {
	c, fb, sid, _ := startSessionServer(t)
	_, respCh := c.callAsync("session/prompt", promptParams(sid, "ask me"))
	fb.waitCall(t, "ask_batch", 2*time.Second)
	fb.emit(sid, &events.AskUserQuestion{Id: "batch-empty", Questions: nil, EventType: events.AskUserQuestionType})
	payload := fb.waitCall(t, "answer_question", 2*time.Second)
	if payload["batch_id"] != "batch-empty" {
		t.Fatalf("batch_id = %v", payload["batch_id"])
	}
	answers, ok := payload["answers"].([]any)
	if !ok {
		t.Fatalf("answers must be a JSON array (non-nil), got %T (%v)", payload["answers"], payload["answers"])
	}
	if len(answers) != 0 {
		t.Fatalf("answers = %v, want empty", answers)
	}
	fb.emit(sid, emitAgentEnd("r1", "stop", "", ""))
	awaitResponse(t, respCh, "prompt", 2*time.Second)
}
