package acp

import (
	"context"
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/seven7628/hai-harness/events"
)

// 无 elicitation 能力/用户拒绝时的固定回退文案（docs §5.2.8 / D7）：
// 立刻把答案送回 bridge，让模型改用文字继续，绝不让 turn 干等。
const (
	elicitUnsupportedFallback = "当前客户端不支持交互表单提问；请直接用文字回复，不要依赖交互表单。"
	elicitDeclinedFallback    = "用户未填写表单（拒绝或取消）；请直接用文字继续，不要依赖交互表单。"
	elicitDefaultTimeout      = 30 * time.Minute
)

type elicitField struct {
	key   string
	item  events.QuestionItem
	multi bool
}

// handleAskUserQuestion 处理 bridge 的 ask_user_question（在 bridge 读循环上触发）。
// 立刻起后台 goroutine：客户端请求要等待用户，绝不能阻塞 bridge 读循环。
func (s *Server) handleAskUserQuestion(sess *acpSession, e *events.AskUserQuestion) {
	s.background("elicit", func() {
		if len(e.Questions) == 0 {
			s.answerQuestions(sess, e.Id, []map[string]any{})
			return
		}
		if !sess.hasPending() {
			s.logf("session %s: ask_user_question batch %s arrived with no active prompt; answering with fallback", sess.id, e.Id)
			s.answerQuestions(sess, e.Id, fallbackAnswers(e.Questions, elicitDeclinedFallback))
			return
		}
		if !s.supportsElicitationForm() {
			s.logf("session %s: ask_user_question batch %s: client does not advertise elicitation; answering with fallback", sess.id, e.Id)
			s.answerQuestions(sess, e.Id, fallbackAnswers(e.Questions, elicitUnsupportedFallback))
			return
		}
		s.runElicitation(sess, e)
	})
}

func (s *Server) supportsElicitationForm() bool {
	s.capsMu.RLock()
	defer s.capsMu.RUnlock()
	return s.clientCaps.elicitationForm
}

func (s *Server) runElicitation(sess *acpSession, e *events.AskUserQuestion) {
	params, fields := buildElicitationParams(sess.id, e)
	timeout := elicitDefaultTimeout
	if e.TimeoutMs > 0 {
		timeout = time.Duration(e.TimeoutMs) * time.Millisecond
	}
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	stop := context.AfterFunc(s.lifeCtx, cancel)
	defer stop()
	regID := sess.registerElicitation(cancel)
	defer sess.unregisterElicitation(regID)

	raw, rerr := s.clientRequest(ctx, "elicitation/create", params)
	if rerr != nil {
		s.logf("session %s: elicitation for batch %s failed (%s); answering with fallback: %s",
			sess.id, e.Id, rerr.Message, codeOfRPCError(rerr))
		s.answerQuestions(sess, e.Id, fallbackAnswers(e.Questions, elicitDeclinedFallback))
		return
	}
	var resp struct {
		Action  string         `json:"action"`
		Content map[string]any `json:"content"`
	}
	if err := json.Unmarshal(raw, &resp); err != nil {
		s.logf("session %s: elicitation response for batch %s is invalid JSON (%v); answering with fallback", sess.id, e.Id, err)
		s.answerQuestions(sess, e.Id, fallbackAnswers(e.Questions, elicitDeclinedFallback))
		return
	}
	switch resp.Action {
	case "accept":
		answers := extractElicitAnswers(fields, resp.Content)
		s.answerQuestions(sess, e.Id, answers)
	case "decline", "cancel":
		s.answerQuestions(sess, e.Id, fallbackAnswers(e.Questions, elicitDeclinedFallback))
	default:
		s.logf("session %s: elicitation action %q for batch %s is unknown; answering with fallback", sess.id, resp.Action, e.Id)
		s.answerQuestions(sess, e.Id, fallbackAnswers(e.Questions, elicitDeclinedFallback))
	}
}

func codeOfRPCError(e *rpcError) string {
	if e == nil {
		return ""
	}
	if m, ok := e.Data.(map[string]any); ok {
		if code, ok := m["code"].(string); ok {
			return code
		}
	}
	return ""
}

// buildElicitationParams 把 HAI 的 Questions 转成 ACP elicitation/create（form 模式）。
// 每题一个 primitive 属性：单选用 string(+enum)，多选用 array<string>(+items.enum)。
func buildElicitationParams(sessionID string, e *events.AskUserQuestion) (map[string]any, []elicitField) {
	props := make(map[string]any, len(e.Questions))
	required := make([]string, 0, len(e.Questions))
	fields := make([]elicitField, 0, len(e.Questions))
	texts := make([]string, 0, len(e.Questions))
	used := map[string]bool{}

	for i, q := range e.Questions {
		key := q.Id
		if key == "" || used[key] {
			key = fmt.Sprintf("q%d", i)
			for used[key] {
				key += "_"
			}
		}
		used[key] = true
		multi := q.Multi || q.Kind == events.QuestionKindMulti
		title := q.Question
		if title == "" {
			title = q.Id
		}
		labels := make([]string, 0, len(q.Options))
		for _, opt := range q.Options {
			if opt.Label != "" {
				labels = append(labels, opt.Label)
			}
		}
		prop := map[string]any{"type": "string", "title": title}
		if multi {
			items := map[string]any{"type": "string"}
			if len(labels) > 0 {
				items["enum"] = labels
			}
			prop = map[string]any{"type": "array", "title": title, "items": items}
		} else if len(labels) > 0 {
			prop["enum"] = labels
		}
		props[key] = prop
		required = append(required, key)
		fields = append(fields, elicitField{key: key, item: q, multi: multi})
		if q.Question != "" {
			texts = append(texts, q.Question)
		}
	}

	message := strings.Join(texts, "\n")
	if message == "" {
		message = "Please answer the following questions"
	}
	schema := map[string]any{
		"type":       "object",
		"properties": props,
		"required":   required,
	}
	params := map[string]any{
		"sessionId":       sessionID,
		"mode":            "form",
		"message":         message,
		"requestedSchema": schema,
	}
	return params, fields
}

// extractElicitAnswers 从 elicitation 的 content 取出答案（缺失的题不编造答案：
// 让模型看到「未作答」而不是假的回答）。
func extractElicitAnswers(fields []elicitField, content map[string]any) []map[string]any {
	answers := make([]map[string]any, 0, len(fields))
	for _, f := range fields {
		if content == nil {
			continue
		}
		v, ok := content[f.key]
		if !ok || v == nil {
			continue
		}
		answer := elicitValueToString(v, f.multi)
		if strings.TrimSpace(answer) == "" {
			continue
		}
		answers = append(answers, map[string]any{
			"question_id": f.item.Id,
			"answer":      answer,
		})
	}
	return answers
}

// elicitValueToString 把表单值转成 QuestionAnswer.Answer 文本。
// 多选按 HAI 前端同口径用「；」拼接（desktop/app AskUserQuestionPanel.tsx）。
func elicitValueToString(v any, multi bool) string {
	switch x := v.(type) {
	case string:
		return x
	case []any:
		parts := make([]string, 0, len(x))
		for _, it := range x {
			s := elicitValueToString(it, false)
			if s != "" {
				parts = append(parts, s)
			}
		}
		return strings.Join(parts, "；")
	case []string:
		return strings.Join(x, "；")
	case bool:
		if x {
			return "yes"
		}
		return "no"
	case float64:
		return strconv.FormatFloat(x, 'f', -1, 64)
	default:
		b, err := json.Marshal(x)
		if err == nil {
			return string(b)
		}
		return fmt.Sprint(x)
	}
}

func fallbackAnswers(questions []events.QuestionItem, text string) []map[string]any {
	out := make([]map[string]any, 0, len(questions))
	for _, q := range questions {
		out = append(out, map[string]any{
			"question_id": q.Id,
			"answer":      text,
		})
	}
	return out
}

// answerQuestions 把整批答案送回 bridge（answer_question）。失败只记录：
// 常见原因是 bridge 侧等待窗口已超时/被中断，此时工具已经自行继续。
func (s *Server) answerQuestions(sess *acpSession, batchID string, answers []map[string]any) {
	if answers == nil {
		answers = []map[string]any{}
	}
	_, code, err := s.callBridge(context.Background(), "answer_question", map[string]any{
		"workspace":  sess.workspace,
		"session_id": sess.id,
		"batch_id":   batchID,
		"answers":    answers,
	})
	if err != nil {
		s.logf("session %s: answer_question batch %s failed: %v", sess.id, batchID, err)
		return
	}
	if code != "" {
		s.logf("session %s: answer_question batch %s returned code %q", sess.id, batchID, code)
	}
}
