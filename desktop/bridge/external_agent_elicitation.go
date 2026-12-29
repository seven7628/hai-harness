package main

// external_agent_elicitation.go — ACP `elicitation/create`（form 模式）↔ HAI 的
// AskUserQuestion / QuestionWaiter 双向映射。
//
// 桥接形状（docs/acp-schema.json）：
//   请求：{message, mode:"form", requestedSchema:{type:"object", properties:{...}, required:[...]}}
//   响应：{action:"accept", content:{<prop>: <string|integer|number|boolean|string[]>}}
//         | {action:"decline"} | {action:"cancel"}
//
// 转换口径：
//   · string + enum/oneOf → 单选 QuestionItem（Kind 留空 = v1 choices 兼容路径，
//     没有 2–8 个选项的组件校验上限；Options 只带 label，label→const 映射留在本文件）；
//   · array（items.enum / items.anyOf）→ 多选（Multi=true）；
//   · boolean → Kind=confirm（面板给「是/否」，结构化 value {ok:bool}）；
//   · string/number/integer → 自由输入（text）；
//   · 其余类型 → 整单 decline（不猜控件）。
//
// 超时/取消边界：等待窗口 = QuestionWaiter 自身超时（桥装配为 events.MaxQuestionTimeout
// = 30 分钟）+ prompt ctx（任务中断 / 会话关闭会立刻取消 wait）。任何失败路径都回
// decline 并写 stderr 日志——绝不让外部 agent 的 turn 永久挂起。

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/seven7628/hai-harness/desktop/externalagent"
	"github.com/seven7628/hai-harness/events"
)

const (
	elicitationMaxFields  = 32
	elicitationMaxOptions = 64
)

type elicitationOption struct {
	Label string
	Value string
}

type elicitationField struct {
	Name     string
	Type     string // string | number | integer | boolean | array
	Question string
	Options  []elicitationOption
}

type elicitationForm struct {
	Title       string
	Description string
	Fields      []elicitationField
	Required    map[string]bool
}

type rawElicitationEnumOption struct {
	Const       string `json:"const"`
	Title       string `json:"title"`
	Description string `json:"description"`
}

type rawElicitationItems struct {
	Type  string                     `json:"type"`
	Enum  []string                   `json:"enum"`
	AnyOf []rawElicitationEnumOption `json:"anyOf"`
}

type rawElicitationProperty struct {
	Type        string                     `json:"type"`
	Title       string                     `json:"title"`
	Description string                     `json:"description"`
	Enum        []string                   `json:"enum"`
	OneOf       []rawElicitationEnumOption `json:"oneOf"`
	Items       *rawElicitationItems       `json:"items"`
}

func logExternalAgent(format string, args ...any) {
	fmt.Fprintf(os.Stderr, "[external-agent] "+format+"\n", args...)
}

// parseElicitationSchema decodes the form schema, preserving property order
// (the JSON object order is the only ordering information the agent gives us;
// a Go map would randomize the form fields on every render).
func parseElicitationSchema(raw json.RawMessage) (*elicitationForm, error) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return nil, errors.New("empty schema")
	}
	var top struct {
		Title       string          `json:"title"`
		Description string          `json:"description"`
		Required    []string        `json:"required"`
		Properties  json.RawMessage `json:"properties"`
	}
	if err := json.Unmarshal(trimmed, &top); err != nil {
		return nil, fmt.Errorf("bad elicitation schema: %w", err)
	}
	form := &elicitationForm{
		Title:       strings.TrimSpace(top.Title),
		Description: strings.TrimSpace(top.Description),
		Required:    map[string]bool{},
	}
	for _, r := range top.Required {
		if r = strings.TrimSpace(r); r != "" {
			form.Required[r] = true
		}
	}
	propsRaw := bytes.TrimSpace(top.Properties)
	if len(propsRaw) == 0 || bytes.Equal(propsRaw, []byte("null")) {
		return form, nil
	}
	dec := json.NewDecoder(bytes.NewReader(propsRaw))
	tok, err := dec.Token()
	if err != nil {
		return nil, fmt.Errorf("properties: %w", err)
	}
	if delim, ok := tok.(json.Delim); !ok || delim != '{' {
		return nil, errors.New("properties must be a JSON object")
	}
	for dec.More() {
		keyTok, err := dec.Token()
		if err != nil {
			return nil, fmt.Errorf("properties key: %w", err)
		}
		name, ok := keyTok.(string)
		if !ok {
			return nil, errors.New("properties key must be a string")
		}
		name = strings.TrimSpace(name)
		var prop rawElicitationProperty
		if err := dec.Decode(&prop); err != nil {
			return nil, fmt.Errorf("property %q: %w", name, err)
		}
		if name == "" {
			return nil, errors.New("property name is empty")
		}
		field, err := buildElicitationField(name, prop)
		if err != nil {
			return nil, err
		}
		form.Fields = append(form.Fields, field)
		if len(form.Fields) > elicitationMaxFields {
			return nil, fmt.Errorf("too many properties (max %d)", elicitationMaxFields)
		}
	}
	if _, err := dec.Token(); err != nil { // closing '}'
		return nil, fmt.Errorf("properties: %w", err)
	}
	return form, nil
}

func buildElicitationField(name string, p rawElicitationProperty) (elicitationField, error) {
	typ := strings.ToLower(strings.TrimSpace(p.Type))
	if typ == "" {
		typ = "string" // be lenient: an omitted type with enum/oneOf is a string field
	}
	f := elicitationField{Name: name, Type: typ}
	title := strings.TrimSpace(p.Title)
	desc := strings.TrimSpace(p.Description)
	switch {
	case title != "" && desc != "" && desc != title:
		f.Question = title + " — " + desc
	case title != "":
		f.Question = title
	case desc != "":
		f.Question = desc
	default:
		f.Question = name
	}
	switch typ {
	case "string":
		f.Options = elicitationEnumOptions(p.Enum, p.OneOf)
	case "array":
		if p.Items != nil {
			f.Options = elicitationEnumOptions(p.Items.Enum, p.Items.AnyOf)
		}
	case "number", "integer", "boolean":
		// scalar inputs have no option list
	default:
		return f, fmt.Errorf("unsupported elicitation property type %q (%s)", p.Type, name)
	}
	if len(f.Options) > elicitationMaxOptions {
		return f, fmt.Errorf("property %q has too many options (%d)", name, len(f.Options))
	}
	return f, nil
}

func elicitationEnumOptions(enum []string, oneOf []rawElicitationEnumOption) []elicitationOption {
	out := make([]elicitationOption, 0, len(enum)+len(oneOf))
	for _, v := range enum {
		label := strings.TrimSpace(v)
		if label == "" {
			continue
		}
		out = append(out, elicitationOption{Label: label, Value: v})
	}
	for _, o := range oneOf {
		if strings.TrimSpace(o.Const) == "" {
			continue
		}
		label := strings.TrimSpace(o.Title)
		if label == "" {
			label = strings.TrimSpace(o.Const)
		}
		out = append(out, elicitationOption{Label: label, Value: o.Const})
	}
	return out
}

func questionOptionsOf(opts []elicitationOption) []events.QuestionOption {
	if len(opts) == 0 {
		return nil
	}
	out := make([]events.QuestionOption, 0, len(opts))
	for _, o := range opts {
		if o.Label == "" {
			continue
		}
		out = append(out, events.QuestionOption{Label: o.Label})
	}
	return out
}

// questionItems converts the form fields to the AskUserQuestion payload.
// choice/multi/int leave Kind empty on purpose: that is the v1 compatible path
// (options + multi) which has no 2–8 option cap and no 80-char label cap, so an
// arbitrary ACP enum cannot degrade into a free-text box.
func (f *elicitationForm) questionItems() []events.QuestionItem {
	items := make([]events.QuestionItem, 0, len(f.Fields))
	for _, field := range f.Fields {
		item := events.QuestionItem{Id: field.Name, Question: field.Question}
		switch field.Type {
		case "boolean":
			item.Kind = events.QuestionKindConfirm
		case "array":
			item.Multi = true
			item.Options = questionOptionsOf(field.Options)
		default:
			item.Options = questionOptionsOf(field.Options)
		}
		items = append(items, item)
	}
	return items
}

type elicitationAnswerValue struct {
	Option string   `json:"option"`
	Label  string   `json:"label"`
	Text   string   `json:"text"`
	Labels []string `json:"labels"`
	Ok     *bool    `json:"ok"`
}

func (f *elicitationForm) answersToContent(answers []events.QuestionAnswer) (map[string]any, error) {
	byID := make(map[string]events.QuestionAnswer, len(answers))
	for _, a := range answers {
		id := strings.TrimSpace(a.QuestionId)
		if id == "" {
			continue
		}
		byID[id] = a
	}
	content := make(map[string]any, len(f.Fields))
	for _, field := range f.Fields {
		ans, ok := byID[field.Name]
		if !ok {
			if f.Required[field.Name] {
				return nil, fmt.Errorf("missing required answer for %q", field.Name)
			}
			continue
		}
		text := strings.TrimSpace(ans.Answer)
		rawVal := bytes.TrimSpace(ans.Value)
		hasValue := len(rawVal) > 0 && !bytes.Equal(rawVal, []byte("null"))
		if text == "" && !hasValue {
			if f.Required[field.Name] {
				return nil, fmt.Errorf("empty required answer for %q", field.Name)
			}
			continue
		}
		var v elicitationAnswerValue
		if hasValue {
			if err := json.Unmarshal(rawVal, &v); err != nil {
				return nil, fmt.Errorf("bad answer value for %q: %w", field.Name, err)
			}
		}
		val, present, err := field.convertAnswer(text, v)
		if err != nil {
			return nil, fmt.Errorf("answer for %q: %w", field.Name, err)
		}
		if !present {
			if f.Required[field.Name] {
				return nil, fmt.Errorf("missing required answer for %q", field.Name)
			}
			continue
		}
		content[field.Name] = val
	}
	if len(content) == 0 {
		return nil, errors.New("no answers provided")
	}
	return content, nil
}

func (field elicitationField) convertAnswer(text string, v elicitationAnswerValue) (any, bool, error) {
	switch field.Type {
	case "boolean":
		if v.Ok != nil {
			return *v.Ok, true, nil
		}
		if b, ok := parseAnswerBool(text); ok {
			return b, true, nil
		}
		if b, ok := parseAnswerBool(v.Text); ok {
			return b, true, nil
		}
		return nil, false, fmt.Errorf("cannot read boolean from %q", text)
	case "integer":
		s := strings.TrimSpace(elicitationFirstNonEmpty(v.Text, text))
		if s == "" {
			return nil, false, nil
		}
		if n, err := strconv.ParseInt(s, 10, 64); err == nil {
			return n, true, nil
		}
		if fv, err := strconv.ParseFloat(s, 64); err == nil && math.Trunc(fv) == fv {
			return int64(fv), true, nil
		}
		return nil, false, fmt.Errorf("cannot read integer from %q", s)
	case "number":
		s := strings.TrimSpace(elicitationFirstNonEmpty(v.Text, text))
		if s == "" {
			return nil, false, nil
		}
		fv, err := strconv.ParseFloat(s, 64)
		if err != nil {
			return nil, false, fmt.Errorf("cannot read number from %q", s)
		}
		return fv, true, nil
	case "string":
		if len(field.Options) > 0 {
			if val, ok := field.matchOption(v.Label); ok {
				return val, true, nil
			}
			if v.Option != "" {
				if idx, err := strconv.Atoi(v.Option); err == nil && idx >= 0 && idx < len(field.Options) {
					return field.Options[idx].Value, true, nil
				}
			}
			if val, ok := field.matchOption(text); ok {
				return val, true, nil
			}
			// Free text (no option matched / user typed instead of picking).
			if s := strings.TrimSpace(v.Text); s != "" {
				return s, true, nil
			}
			if text != "" {
				return text, true, nil
			}
			return nil, false, nil
		}
		s := strings.TrimSpace(elicitationFirstNonEmpty(text, v.Text))
		if s == "" {
			return nil, false, nil
		}
		return s, true, nil
	case "array":
		labels := make([]string, 0, len(v.Labels))
		for _, l := range v.Labels {
			if s := strings.TrimSpace(l); s != "" {
				labels = append(labels, s)
			}
		}
		if len(labels) == 0 {
			if s := strings.TrimSpace(v.Text); s != "" {
				labels = append(labels, splitMultiText(s)...)
			}
		}
		if len(labels) == 0 && text != "" {
			labels = append(labels, splitMultiText(text)...)
		}
		if len(labels) == 0 {
			return nil, false, nil
		}
		out := make([]string, 0, len(labels))
		for _, l := range labels {
			if len(field.Options) > 0 {
				if val, ok := field.matchOption(l); ok {
					out = append(out, val)
					continue
				}
			}
			out = append(out, l)
		}
		if len(out) == 0 {
			return nil, false, nil
		}
		return out, true, nil
	}
	return nil, false, fmt.Errorf("unsupported property type %q", field.Type)
}

func (field elicitationField) matchOption(s string) (string, bool) {
	s = strings.TrimSpace(s)
	if s == "" {
		return "", false
	}
	for _, o := range field.Options {
		if o.Label == s {
			return o.Value, true
		}
	}
	for _, o := range field.Options {
		if o.Value == s {
			return o.Value, true
		}
	}
	return "", false
}

func splitMultiText(s string) []string {
	parts := strings.FieldsFunc(s, func(r rune) bool {
		return r == '；' || r == '\n'
	})
	out := make([]string, 0, len(parts))
	for _, p := range parts {
		if p = strings.TrimSpace(p); p != "" {
			out = append(out, p)
		}
	}
	return out
}

func parseAnswerBool(s string) (bool, bool) {
	switch strings.ToLower(strings.TrimSpace(s)) {
	case "true", "1", "yes", "y", "ok", "是", "好", "好的", "确定", "允许":
		return true, true
	case "false", "0", "no", "n", "否", "不", "取消", "拒绝":
		return false, true
	}
	return false, false
}

func elicitationFirstNonEmpty(vals ...string) string {
	for _, v := range vals {
		if strings.TrimSpace(v) != "" {
			return v
		}
	}
	return ""
}

// onElicitation implements externalagent.Handlers.OnElicitation: emit an
// AskUserQuestion (attributed to this external task/run) and wait for the
// answer via the session's QuestionWaiter. Every non-answer path declines.
func (r *externalTaskRun) onElicitation(ctx context.Context, req externalagent.ElicitationRequest) (externalagent.ElicitationResponse, error) {
	decline := externalagent.ElicitationResponse{Action: "decline"}
	if r == nil || r.bs == nil || r.bs.s == nil {
		return decline, nil
	}
	mode := strings.ToLower(strings.TrimSpace(req.Mode))
	if mode != "" && mode != "form" {
		logExternalAgent("task %s: elicitation mode %q unsupported; declining", r.taskID, mode)
		return decline, nil
	}
	form, err := parseElicitationSchema(req.Schema)
	if err != nil || form == nil || len(form.Fields) == 0 {
		logExternalAgent("task %s: elicitation schema unusable (%v); declining", r.taskID, err)
		return decline, nil
	}
	qw := r.bs.s.QuestionWaiter()
	if qw == nil {
		logExternalAgent("task %s: session has no question waiter; declining elicitation", r.taskID)
		return decline, nil
	}
	items := form.questionItems()
	r.mu.Lock()
	r.elicSeq++
	seq := r.elicSeq
	r.mu.Unlock()
	batchID := fmt.Sprintf("extq-%s-%d", r.taskID, seq)
	// Register first: the answer channel exists before AskUserQuestion is emitted.
	wait := qw.Begin(batchID)
	timeoutMs := int64(0)
	if d := qw.Timeout(); d > 0 {
		timeoutMs = d.Milliseconds()
	}
	r.emit(&events.AskUserQuestion{
		RunId:       r.runID,
		AgentTaskId: r.taskID,
		Id:          batchID,
		Questions:   items,
		TimeoutMs:   timeoutMs,
		Timestamp:   time.Now(),
		EventType:   events.AskUserQuestionType,
	})
	answers, werr := wait(ctx)
	if werr != nil {
		logExternalAgent("task %s: elicitation %s cancelled: %v; declining", r.taskID, batchID, werr)
		return decline, nil
	}
	if len(answers) == 0 {
		logExternalAgent("task %s: elicitation %s timed out or skipped; declining", r.taskID, batchID)
		return decline, nil
	}
	content, cerr := form.answersToContent(answers)
	if cerr != nil {
		logExternalAgent("task %s: elicitation %s answers unusable: %v; declining", r.taskID, batchID, cerr)
		return decline, nil
	}
	return externalagent.ElicitationResponse{Action: "accept", Content: content}, nil
}
