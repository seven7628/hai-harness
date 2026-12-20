// Package question 模型→用户提问工具（HITL 反方向：模型问，用户答）。
//
// 复用审批的「工具阻塞 + 宿主注入」模式：工具调用时经 ToolContext.Handler 发
// AskUserQuestion 批次事件（UI 一次性展示全部问题与选项），同步阻塞在
// QuestionWaiter 上；宿主经 Session.AnswerQuestions(batchId, answers) 一次性注入
// 整批回答 → 工具返回逐题回答文本给 LLM。信息不足时模型显式暂停询问（可一次问多条），
// 而非瞎猜继续。
//
// 组件协议（kind/spec）见 docs/agentic-ui/10-protocol.md §2/§3：入参可以有三种写法
// （spec / options / 都没有），normalizeItem 按**固定顺序**归一化成一种形状，
// ValidateComponent 只面对那一种形状 —— 校验逻辑不随写法分叉。
package question

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"os"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/seven7628/hai-harness/events"
	"github.com/seven7628/hai-harness/tools"
)

type questionTool struct {
	tools.BaseTool
	w *events.QuestionWaiter
}

// NewTool 创建 ask_user 提问工具（需注册到引擎；w = 会话共享的等待器，
// 产品侧接线 Session.AnswerQuestions 注入回答）。
// w = nil 时创建独立等待器兜底（不接线 UI 则按默认窗口等待、超时告知模型「用户未作答」，不 hang）。
func NewTool(w *events.QuestionWaiter) *questionTool {
	if w == nil {
		w = events.NewQuestionWaiter(0)
	}
	// 等待窗口写进工具描述：模型在**调用前**就知道「用户最多多久必须作答、超时会怎样」，
	// 而不是等超时才发现（描述与 QuestionWaiter 同源，不复制常量）。
	waitNote := "Waits until the user answers (no time limit)."
	if d := w.Timeout(); d > 0 {
		// 超时口径一句话说完：模型只要知道「没人答 ≠ 默认选了第一项」即可，细节留给工具结果。
		waitNote = fmt.Sprintf("Waits up to %s; on timeout the result says so — never assume a choice, just continue.",
			humanWait(d))
	}
	// 描述与 schema 必须**逐字节静态**（AGENTS.md：tools 是第一个缓存段，任何按会话/请求
	// 变化的内容都会让整段前缀失效）。kind 闭集不在这里重复列举（`kind` 参数已经列了），
	// 正文只留「各 kind 的 spec 形状」—— 与 spec schema 的 description 不重复。
	//
	// 体积硬上限 1000 字节（desktop/bridge/tool_schema_metrics_test.go 的 maxSingleDesc）：
	// tools 段是缓存前缀，单条描述撑大就是每轮都在付它的钱。改动后跑
	// `go test ./desktop/bridge -run TestToolSchemaMetrics`。
	return &questionTool{
		BaseTool: tools.BaseTool{
			Name_: "ask_user",
			Description_: "Ask the user questions and wait for answers — ask instead of guessing when the answer changes what you do next (trade-offs, risky or irreversible actions, unknown scope, missing inputs); not for facts you can verify or decide. " +
				"`questions`: 1-8 items of {question, kind?, spec?, options?, multi?}; kind defaults to choice with options, text otherwise. " +
				"spec: choice {options:[{id?,label,detail?,preview?}],default?} 2-8, default needs ids; multi {options,min?,max?}; " +
				"confirm {okLabel?,cancelLabel?,danger?,reason?}; form {fields:[{id,label,type:text|textarea|number|select,options?,placeholder?,required?,max?}]} 1-6; text {}. " +
				"Rejected, never truncated: question ≤60 (one short line), option label ≤80, spec ≤8 KB. " +
				"Legacy v1: options {label,preview?} or bare \"A\"; multi:true = kind multi; spec wins. preview: single-select only. " +
				"Returns answer text plus one JSON line of values; unanswered marked. " + waitNote,
			Params_: tools.Obj(map[string]any{
				"questions": tools.Map{"type": "array",
					"items": tools.Obj(map[string]any{
						"question": tools.Map{
							"type":        "string",
							"maxLength":   events.MaxQuestionChars,
							"description": "Question for the user (required; short question, ≤60 chars)",
						},
						"kind": tools.Str("Optional component kind: " + events.QuestionKindNames + ". Default: choice when options are given, text otherwise."),
						"spec": tools.Map{
							"type":                 "object",
							"description":          "Optional declaration for the chosen kind (shape per kind is in the tool description). When present, options/multi are ignored. Unknown fields are ignored; over-limit declarations are rejected, never truncated.",
							"additionalProperties": true,
						},
						"options": tools.Map{
							"type": "array",
							"items": tools.Obj(map[string]any{
								"label":   tools.Str("Choice text (required; becomes the answer)"),
								"preview": tools.Str("Optional short markdown preview (mockup/diff/table); single-select only"),
							}, "label"),
							"description": "Optional choices; a bare string \"A\" means {label:\"A\"}.",
						},
						"multi": tools.Bool("Optional bool: true = allow multiple selections (no previews); false = one choice."),
					}, "question"),
					"minItems":    1,
					"maxItems":    events.MaxQuestionsPerBatch,
					"description": fmt.Sprintf("1-%d questions, answered together", events.MaxQuestionsPerBatch)},
			}, "questions"),
			CanParallel_: false, // 一次一个批次（UI 聚焦；避免多问并存）
		},
		w: w,
	}
}

// askItem 单题入参。Options 用 events.QuestionOption：既能收纯字符串（兼容模型的
// 常见写法与前端的紧凑写法），也能收 {"label","preview"} 对象（见其 UnmarshalJSON）。
//
// Kind/Spec 是新增的组件声明（docs/agentic-ui/10-protocol.md §3.1）：两者都与 v1 的
// Options/Multi 并存，归一化规则见 normalizeItem。
type askItem struct {
	Question string                  `json:"question"`
	Kind     string                  `json:"kind,omitempty"`
	Spec     json.RawMessage         `json:"spec,omitempty"`
	Options  []events.QuestionOption `json:"options"`
	Multi    bool                    `json:"multi,omitempty"` // true = 可多选（选项可同时勾选多个）
}
type askArgs struct {
	Questions []askItem `json:"questions"`
}

// normalizeItem 把一题入参归一化成事件题项。**顺序固定**（docs/agentic-ui/10-protocol.md §3.1）：
//
//  1. 有 spec → 用 spec，options/multi 忽略（返回一条 warning，由调用方记日志）；
//  2. 无 spec 有 options → 按 multi 构造 choice/multi 的 spec；
//  3. 都没有 → text。
//
// 三种写法归一成一种形状之后，ValidateComponent 只校验一种形状 —— 这正是不漂移的原因。
// 返回值第二项是 warning 文案（空 = 无需提示）。
func normalizeItem(id string, q askItem) (events.QuestionItem, string) {
	it := events.QuestionItem{Id: id, Question: q.Question, Kind: strings.TrimSpace(q.Kind), Spec: compactJSON(q.Spec)}

	// 情形 1：spec 胜出。options/multi 被忽略，但**仍从 spec 回填** events 的 v1 字段
	// （见 legacyOptionsFromSpec）——事件是公开契约，旧客户端/IM 卡片只认 options，
	// 新写法必须能被旧读者降级渲染，否则「模型发了声明、旧面板上没有选项」。
	if len(it.Spec) > 0 {
		warn := ""
		if len(q.Options) > 0 || q.Multi {
			warn = fmt.Sprintf("question %s: both spec and options/multi given; spec wins, options/multi ignored", id)
		}
		if it.Kind == "" {
			it.Kind = events.QuestionKindChoice // §9 兼容矩阵：旧事件缺省 choice
		}
		it.Options, it.Multi = legacyOptionsFromSpec(it.Kind, it.Spec)
		return it, warn
	}

	// 情形 2：无 spec 有 options → 按 multi 构造 choice/multi。
	// 显式 kind 优先于 multi（kind 是新字段，multi 是它的 v1 别名）；两者都没有时
	// 才用 multi 推断 —— 这正是协议里「kind: multi?"multi":"choice"」的那条规则。
	if len(q.Options) > 0 {
		kind := it.Kind
		if kind == "" {
			kind = events.QuestionKindChoice
			if q.Multi {
				kind = events.QuestionKindMulti
			}
		}
		it.Kind = kind
		it.Spec = specFromOptions(q.Options)
		it.Options = q.Options
		// Multi 只跟 kind 走（旧读者据此禁用 preview 并允许多选）：kind 与 multi 冲突时
		// kind 胜出，否则同一个题项在两代客户端上会呈现两种选择语义。
		it.Multi = kind == events.QuestionKindMulti
		warn := ""
		if q.Multi && kind != events.QuestionKindMulti {
			warn = fmt.Sprintf("question %s: kind %q and multi:true disagree; kind wins (use kind %q for multi-select)", id, kind, events.QuestionKindMulti)
		}
		return it, warn
	}

	// 情形 3：都没有 → text；显式 kind（如 confirm/form）保留声明，交给校验按 kind 判形状。
	if it.Kind == "" {
		it.Kind = events.QuestionKindText
	}
	return it, ""
}

// compactJSON 压掉 JSON 里的空白（让 8 KB 上限与事件体积只算有效内容），
// null/空值归一为 nil（omitempty 之后不写进事件）。非法 JSON 原样返回，
// 让 ValidateComponent 去报那条真正的错。
func compactJSON(raw []byte) json.RawMessage {
	if len(raw) == 0 {
		return nil
	}
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return nil
	}
	var buf bytes.Buffer
	if err := json.Compact(&buf, trimmed); err != nil {
		return json.RawMessage(trimmed)
	}
	return json.RawMessage(buf.Bytes())
}

// specFromOptions 用 v1 的 options 构造选择类 spec：{"options":[{"label":…,"preview":…}]}。
//
// 只搬运 label/preview：不替模型生成 id —— id 是声明的一部分（回答值 {"option":"b"} 指向
// 它），凭空编号会让「模型以为用户选了 b」变成一条无出处的约定。
func specFromOptions(opts []events.QuestionOption) json.RawMessage {
	type opt struct {
		Label   string `json:"label"`
		Preview string `json:"preview,omitempty"`
	}
	sp := struct {
		Options []opt `json:"options"`
	}{Options: make([]opt, 0, len(opts))}
	for _, o := range opts {
		sp.Options = append(sp.Options, opt{Label: o.Label, Preview: o.Preview})
	}
	b, err := json.Marshal(sp)
	if err != nil {
		return nil // 不可能：只有字符串字段
	}
	return b
}

// legacyOptionsFromSpec 从声明回填 v1 的 options/multi（旧客户端与 IM 卡片只认这两个字段）。
// 声明坏到解不出来时返回空，让 ValidateComponent 报那条真正的错（这里只是展示镜像）。
func legacyOptionsFromSpec(kind string, spec json.RawMessage) ([]events.QuestionOption, bool) {
	multi := kind == events.QuestionKindMulti
	obj, err := specObject(spec)
	if err != nil {
		return nil, multi
	}
	sp, err := optionsOf(obj, nil)
	if err != nil {
		return nil, multi
	}
	opts := make([]events.QuestionOption, 0, len(sp))
	for _, o := range sp {
		opts = append(opts, events.QuestionOption{Label: o.Label, Preview: o.Preview})
	}
	return opts, multi
}

func (t *questionTool) ValidParams(_ context.Context, _, arguments string) error {
	var a askArgs
	if err := json.Unmarshal([]byte(arguments), &a); err != nil {
		// 结构漂移（问题十五）：options 元素嵌套对象等 → 附结构模板让模型自我修正
		return fmt.Errorf("ask_user: %w; expected shape: {\"questions\":[{\"question\":string,\"kind\":string,\"spec\":object,\"options\":[{\"label\":string,\"preview\":string}],\"multi\":bool}]} — each option is an object with a non-empty label (a bare string \"A\" means {\"label\":\"A\"}), never another nested object", err)
	}
	if len(a.Questions) == 0 {
		return errors.New("ask_user: questions is required (1-8)")
	}
	if len(a.Questions) > events.MaxQuestionsPerBatch {
		return fmt.Errorf("ask_user: too many questions (%d, max %d)", len(a.Questions), events.MaxQuestionsPerBatch)
	}
	for i, q := range a.Questions {
		// 校验面对的是归一化之后的题项（顺序固定，见 normalizeItem）：同一份声明只有
		// 一条校验路径。这里不记 warning（日志在同一次调用的 Call 里打，避免一题两条）。
		it, _ := normalizeItem(fmt.Sprintf("q%d", i+1), q)
		if err := ValidateComponent(it); err != nil {
			// 带 questions[i] 定位 + 归一化后的 kind，模型据此改**这一题**而不是整批。
			return fmt.Errorf("ask_user: questions[%d] (kind %s): %w", i, it.Kind, err)
		}
	}
	return nil
}

// ComponentError 是带**稳定错误码**的校验失败。
//
// 码表与前端 `desktop/app/src/lib/widgetSpec.ts` 的 `WidgetErrorCode` 逐字一致：同一批
// `testdata/widgets/*.json` 会被两端读，前端按码分流（决定显示什么、给模型什么建议），
// 所以「同一个输入在两端报同一个码」是协议的一部分，不是实现细节。
type ComponentError struct {
	Code string
	Msg  string
}

func (e *ComponentError) Error() string { return e.Msg }

// 校验错误码（闭集，与 widgetSpec.ts 的 WidgetErrorCode 逐字一致）。
//
// 不含 bad_json / bad_version / bad_id：那是围栏解析（载体 B）的码，与单份声明的校验无关。
const (
	CodeNotObject           = "not_object"            // 组件声明不是 JSON 对象（结构体入参不可达，保留码位对齐）
	CodeTooLarge            = "too_large"             // 整份声明 > 8 KB
	CodeUnknownKind         = "unknown_kind"          // kind 不在闭集
	CodeQuestionMissing     = "question_missing"      // question 空/纯空白
	CodeQuestionTooLong     = "question_too_long"     // question > 60 码点
	CodeDetailInvalid       = "detail_invalid"        // detail 不是字符串
	CodeDetailTooLong       = "detail_too_long"       // detail > 600 码点
	CodeSpecInvalid         = "spec_invalid"          // spec 不是对象 / 形状解不出来
	CodeOptionsInvalid      = "options_invalid"       // options 缺失或不是数组
	CodeOptionsCount        = "options_count"         // options 不是 2-8 项
	CodeOptionInvalid       = "option_invalid"        // 选项不是对象 / 缺 label
	CodeOptionIDDuplicate   = "option_id_duplicate"   // 选项 id 重复
	CodeOptionLabelTooLong  = "option_label_too_long" // 选项 label > 80 码点
	CodeOptionDetailInvalid = "option_detail_invalid"
	CodeOptionDetailTooLong = "option_detail_too_long"
	CodePreviewInvalid      = "preview_invalid"
	CodePreviewTooLarge     = "preview_too_large"   // preview > 2 KB
	CodePreviewNotAllowed   = "preview_not_allowed" // 多选带 preview
	CodeDefaultInvalid      = "default_invalid"     // default 不指向已有选项 id
	CodeBoundsInvalid       = "bounds_invalid"      // multi 的 min/max 越界
	CodeConfirmFieldInvalid = "confirm_field_invalid"
	CodeFormInvalid         = "form_invalid"
	CodeFormFieldCount      = "form_field_count" // form 字段数不在 1-6
	CodeFormFieldDuplicate  = "form_field_duplicate"
	CodeFormMaxInvalid      = "form_max_invalid" // 字段 max 非法/超 500
	CodeSubmitInvalid       = "submit_invalid"
	CodeSubmitLabelTooLong  = "submit_label_too_long" // submit.label > 20 码点
	CodeSubmitModeInvalid   = "submit_mode_invalid"   // mode ∉ draft|host
)

// ComponentErrorCode 取校验失败的错误码；不是校验错误返回 ""。
// 走 errors.As，所以 ValidParams 的包装（`ask_user: questions[0] (kind …): %w`）也能穿透。
func ComponentErrorCode(err error) string {
	var ce *ComponentError
	if errors.As(err, &ce) {
		return ce.Code
	}
	return ""
}

// fail 构造一条带码的校验错误（文案面向模型：说清哪里不对 + 怎么改）。
func fail(code, format string, args ...any) error {
	return &ComponentError{Code: code, Msg: fmt.Sprintf(format, args...)}
}

// specOption 选项声明（围栏与工具共用）。id/detail/preview 都是可选。
type specOption struct {
	ID      string
	Label   string
	Detail  string
	Preview string
}

// specObject 把 spec 解成字段表：未知字段留在表里（各 kind 自己决定读哪些，未知字段不报错）。
// 空 spec / null 等同 `{}`（与 TS 的 `raw === undefined ? {} : raw` 同一语义）。
func specObject(spec json.RawMessage) (map[string]json.RawMessage, error) {
	trimmed := bytes.TrimSpace(spec)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return map[string]json.RawMessage{}, nil
	}
	var obj map[string]json.RawMessage
	if err := json.Unmarshal(trimmed, &obj); err != nil {
		return nil, err
	}
	if obj == nil {
		obj = map[string]json.RawMessage{}
	}
	return obj, nil
}

func isJSONNull(raw json.RawMessage) bool {
	return bytes.Equal(bytes.TrimSpace(raw), []byte("null"))
}

func decodeString(raw json.RawMessage) (string, error) {
	var s string
	err := json.Unmarshal(raw, &s)
	return s, err
}

func decodeBool(raw json.RawMessage) (bool, error) {
	var b bool
	err := json.Unmarshal(raw, &b)
	return b, err
}

// decodeNumber 取数字。-0.0 与整数都接受；字符串 "3" 在这里是**类型错误**（不猜）。
func decodeNumber(raw json.RawMessage) (float64, error) {
	var f float64
	if err := json.Unmarshal(raw, &f); err != nil {
		return 0, err
	}
	return f, nil
}

// decodeInt 取整数（等价 TS 的 Number.isInteger：1.0 是整数，1.5 不是）。
func decodeInt(raw json.RawMessage) (int, error) {
	f, err := decodeNumber(raw)
	if err != nil {
		return 0, err
	}
	if f != math.Trunc(f) {
		return 0, fmt.Errorf("%v is not an integer", f)
	}
	return int(f), nil
}

// componentBytes 整份声明的字节数。
//
// 口径必须与 TS 的 `len(JSON.stringify(component))` 一致：无多余空白、**不转义 HTML**
// （默认 \u003c 会让同一份声明在两端量出不同大小），所以用 Encoder 并关掉 html 转义，
// 再去掉 Encoder 补的换行。
func componentBytes(it events.QuestionItem) int {
	decl := struct {
		Kind     string          `json:"kind"`
		Question string          `json:"question"`
		Spec     json.RawMessage `json:"spec,omitempty"`
	}{Kind: it.Kind, Question: it.Question, Spec: it.Spec}
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(decl); err != nil {
		// Spec 不是合法 JSON（只可能来自手写代码/测试）：按长度估，交给 spec_invalid 报错。
		return len(it.Spec) + len(it.Question)
	}
	return buf.Len() - 1
}

// ValidateComponent 按 docs/agentic-ui/10-protocol.md §2 校验单份组件声明（形状与上限，
// **不含业务语义**：语义错误由渲染层降级为 text，绝不静默丢弃整批问题）。
//
// 校验顺序固定（同一份输入必须报同一个码，两端才可能逐字一致）：
//
//	not_object → too_large → unknown_kind → question_missing/question_too_long
//	→ detail_invalid/detail_too_long → spec（按 kind）→ submit
//
// 兼容规则（只加字段不改语义）：Kind 为空按 choice 处理（§9：新客户端 + 旧事件），
// Spec 为空时把 v1 的 Options 当作 spec.options 校验 —— 两条历史写法走同一批上限。
//
// 与 `desktop/app/src/lib/widgetSpec.ts` 是**同一批规则的两份实现**，靠共享 fixture
// `testdata/widgets/*.json` 钉住（`go test ./tools/question -run WidgetFixtures` 与
// `npm run test:widget-spec`）。一处放宽/收紧都要让 fixture 说话，不许只改一边。
// 选项 id 口径（§2 补丁）见 validateChoiceOptions：id 可选、无 id 时禁止 default、
// 校验器不编 id。
//
// 错误文案面向**模型**：写清「哪里不对 + 怎么改」，因为它下一次调用就要照着改。
func ValidateComponent(it events.QuestionItem) error {
	// 1. 体积（整份声明，先于一切形状判断：超大声明连解析都不值得，模型该做的是删内容）。
	if size := componentBytes(it); size > events.MaxQuestionSpecBytes {
		return fail(CodeTooLarge, "declaration is too large (%d bytes, max %d) — drop long previews/text (previews are the usual culprit); a declaration is a prompt-side artifact, not a document", size, events.MaxQuestionSpecBytes)
	}
	// 2. kind 闭集（空 = 旧事件，按 choice，§9 兼容矩阵）。
	kind := strings.TrimSpace(it.Kind)
	if kind == "" {
		kind = events.QuestionKindChoice
	}
	if !events.IsQuestionKind(kind) {
		return fail(CodeUnknownKind, "unknown kind %q (allowed: %s); drop kind to get the default (choice with options, text without) — components are data, not code, so there is no other kind to invent", it.Kind, events.QuestionKindNames)
	}
	// 3. 题干。
	question := strings.TrimSpace(it.Question)
	if question == "" {
		return fail(CodeQuestionMissing, "question is required (non-empty string)")
	}
	if n := utf8.RuneCountInString(question); n > events.MaxQuestionChars {
		return fail(CodeQuestionTooLong, "question is too long (%d chars, max %d) — shorten it; move supporting context into detail or the conversation, not the question", n, events.MaxQuestionChars)
	}
	// 4. spec 必须是对象（空/null 等同 {}）。
	obj, err := specObject(it.Spec)
	if err != nil {
		return fail(CodeSpecInvalid, "spec must be a JSON object for kind %q (got %s) — wrap the fields in {}: e.g. {\"options\":[…]}", kind, firstJSONKind(it.Spec))
	}
	// 5. detail（围栏形状带、工具形状不带；出现即校验）。
	if raw, ok := obj["detail"]; ok && !isJSONNull(raw) {
		detail, err := decodeString(raw)
		if err != nil {
			return fail(CodeDetailInvalid, "detail must be a string (plain text, one line under the question)")
		}
		if n := utf8.RuneCountInString(strings.TrimSpace(detail)); n > events.MaxQuestionDetailChars {
			return fail(CodeDetailTooLong, "detail is too long (%d chars, max %d) — keep one short line under the question", n, events.MaxQuestionDetailChars)
		}
	}
	// 6. 按 kind。
	switch kind {
	case events.QuestionKindChoice, events.QuestionKindMulti:
		opts, err := optionsOf(obj, it.Options)
		if err != nil {
			return err
		}
		def := ""
		if raw, ok := obj["default"]; ok && !isJSONNull(raw) {
			if def, err = decodeString(raw); err != nil {
				return fail(CodeDefaultInvalid, "default must be one of the option ids as a string (got %s)", firstJSONKind(raw))
			}
			def = strings.TrimSpace(def)
		}
		if err := validateChoiceOptions(kind, opts, def); err != nil {
			return err
		}
		if kind == events.QuestionKindMulti {
			if err := validateMultiBounds(obj, len(opts)); err != nil {
				return err
			}
		}
	case events.QuestionKindConfirm:
		for _, k := range []string{"okLabel", "cancelLabel"} {
			if raw, ok := obj[k]; ok && !isJSONNull(raw) {
				if _, err := decodeString(raw); err != nil {
					return fail(CodeConfirmFieldInvalid, "%s must be a string (the button caption the reader sees)", k)
				}
			}
		}
		for _, k := range []string{"danger", "reason"} {
			if raw, ok := obj[k]; ok && !isJSONNull(raw) {
				if _, err := decodeBool(raw); err != nil {
					return fail(CodeConfirmFieldInvalid, "%s must be a boolean (true/false)", k)
				}
			}
		}
	case events.QuestionKindForm:
		if err := validateFormFields(obj); err != nil {
			return err
		}
	default:
		// text：spec 是 {}；其它字段按「未知字段忽略」处理。
	}
	// 7. submit（载体 A 的工具侧忽略它，但声明里出现就必须合法：坏声明不留在事件里）。
	return validateSubmit(obj)
}

// firstJSONKind 给错误文案用：说出实际收到的 JSON 类型（模型据此知道要改形状）。
func firstJSONKind(raw json.RawMessage) string {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 {
		return "empty"
	}
	switch trimmed[0] {
	case '{':
		return "an object"
	case '[':
		return "an array"
	case '"':
		return "a string"
	case 't', 'f':
		return "a boolean"
	case 'n':
		return "null"
	default:
		return "a number"
	}
}

// optionsOf 读 options：spec.options 优先，v1 的 Options 兜底（旧形状）。
// 缺失 → options_invalid（与 TS 同一码：那里 options 不是数组也是这个码）。
func optionsOf(obj map[string]json.RawMessage, legacy []events.QuestionOption) ([]specOption, error) {
	if raw, ok := obj["options"]; ok && !isJSONNull(raw) {
		var arr []json.RawMessage
		if err := json.Unmarshal(raw, &arr); err != nil {
			return nil, fail(CodeOptionsInvalid, "spec.options must be an array of {id,label,detail?,preview?} objects (got %s)", firstJSONKind(raw))
		}
		opts := make([]specOption, 0, len(arr))
		for j, el := range arr {
			var om map[string]json.RawMessage
			if err := json.Unmarshal(el, &om); err != nil {
				return nil, fail(CodeOptionInvalid, "options[%d] must be an object like {\"label\":\"A\"} (got %s)", j, firstJSONKind(el))
			}
			o := specOption{}
			if v, ok := om["id"]; ok && !isJSONNull(v) {
				id, err := decodeString(v)
				if err != nil {
					return nil, fail(CodeOptionInvalid, "options[%d].id must be a string (it keys the answer value)", j)
				}
				o.ID = strings.TrimSpace(id)
			}
			if v, ok := om["label"]; ok && !isJSONNull(v) {
				label, err := decodeString(v)
				if err != nil {
					return nil, fail(CodeOptionInvalid, "options[%d].label must be a string", j)
				}
				o.Label = label
			}
			if v, ok := om["detail"]; ok && !isJSONNull(v) {
				detail, err := decodeString(v)
				if err != nil {
					return nil, fail(CodeOptionDetailInvalid, "options[%d].detail must be a string (one grey line under the label)", j)
				}
				o.Detail = detail
			}
			if v, ok := om["preview"]; ok && !isJSONNull(v) {
				preview, err := decodeString(v)
				if err != nil {
					return nil, fail(CodePreviewInvalid, "options[%d].preview must be a string (short markdown)", j)
				}
				o.Preview = preview
			}
			opts = append(opts, o)
		}
		return opts, nil
	}
	if len(legacy) > 0 {
		opts := make([]specOption, 0, len(legacy))
		for _, o := range legacy {
			opts = append(opts, specOption{Label: o.Label, Preview: o.Preview})
		}
		return opts, nil
	}
	return nil, fail(CodeOptionsInvalid, "options are required for kind %q: 2-%d items like {\"label\":\"A\"} — for a free-text question use kind %q", events.QuestionKindChoice, events.MaxQuestionOptions, events.QuestionKindText)
}

// validateChoiceOptions 选择类 kind（choice/multi）的选项表：2-8 项、label ≤80、
// preview 仅单选且 ≤2 KB；**选项 id 可选**（§2 补丁口径）。
//
// id 的三条口径：
//   - id 可选、label 必填；id 不是字符串 → option_invalid；id 为空串/纯空白 → 等同没给；
//   - 唯一性只在**出现过 id 的选项之间**判（两个都没 id 不算重复）；
//   - **校验器不替模型编 id**（不写 opt1、不从 label 派生）：没有 id 时由渲染层用下标字符串
//     补 option，回答值也始终带 label —— 编 id 会让「模型以为回传的是 b、宿主回的是 0」错位。
//
// default 只有「选项带 id」时才有锚点：一个 id 都没有却给了 default → default_invalid
// （既指不到某个选项，也会与回传的下标 option 错位）。multi 同规则。
func validateChoiceOptions(kind string, opts []specOption, def string) error {
	if len(opts) < events.MinQuestionOptions || len(opts) > events.MaxQuestionOptions {
		hint := fmt.Sprintf("— for a free-text question use kind %q (no options)", events.QuestionKindText)
		if len(opts) == 1 {
			hint = fmt.Sprintf("— one option is not a choice: add at least one more, or use kind %q for a free-text answer", events.QuestionKindText)
		}
		return fail(CodeOptionsCount, "options has %d item(s), want %d-%d %s", len(opts), events.MinQuestionOptions, events.MaxQuestionOptions, hint)
	}
	ids := make([]string, 0, len(opts))
	seen := make(map[string]bool, len(opts))
	for j, o := range opts {
		label := strings.TrimSpace(o.Label)
		if label == "" {
			return fail(CodeOptionInvalid, "options[%d].label is required (non-empty choice text; the label becomes the answer — a bare string \"A\" means {\"label\":\"A\"})", j)
		}
		if o.ID != "" {
			if seen[o.ID] {
				return fail(CodeOptionIDDuplicate, "options[%d].id %q is duplicated — the id keys the answer value ({\"option\":\"b\"}), so it must be unique", j, o.ID)
			}
			seen[o.ID] = true
			ids = append(ids, o.ID)
		}
		if n := utf8.RuneCountInString(label); n > events.MaxQuestionOptionLabel {
			return fail(CodeOptionLabelTooLong, "options[%d].label is too long (%d chars, max %d) — move the explanation into detail", j, n, events.MaxQuestionOptionLabel)
		}
		if n := utf8.RuneCountInString(strings.TrimSpace(o.Detail)); n > events.MaxQuestionOptionLabel {
			return fail(CodeOptionDetailTooLong, "options[%d].detail is too long (%d chars, max %d) — it is one grey line under the label", j, n, events.MaxQuestionOptionLabel)
		}
		// 预览边界（描述里对模型讲，这里对模型兜底）：多选的勾选项无法并排预览。
		// 拒绝而非静默丢弃 preview —— 丢掉就等于「模型以为用户看见了，而用户没看见」。
		if strings.TrimSpace(o.Preview) == "" {
			continue
		}
		if kind != events.QuestionKindChoice {
			return fail(CodePreviewNotAllowed, "options[%d].preview is not allowed on a multi-select question (kind %q) — give that alternative its own single-select question, or drop the preview", j, kind)
		}
		if n := len(o.Preview); n > events.MaxQuestionPreviewBytes {
			return fail(CodePreviewTooLarge, "options[%d].preview is too large (%d bytes, max %d) — previews are for a mockup/diff/table, not for long text", j, n, events.MaxQuestionPreviewBytes)
		}
	}
	if def != "" {
		if len(ids) == 0 {
			return fail(CodeDefaultInvalid, "default %q is set but no option has an id — default needs an anchor: give the options ids, or drop default (the reader picks freely)", def)
		}
		if !seen[def] {
			return fail(CodeDefaultInvalid, "default %q is not one of the option ids (%s) — use an existing id, or drop default", def, strings.Join(ids, ", "))
		}
	}
	return nil
}

// validateMultiBounds 多选的 min/max：形状自洽才可用（1 ≤ min ≤ max ≤ 选项数），
// 否则渲染层要么无法满足、要么永远可提交 —— 两种都是「声明与界面不一致」。
func validateMultiBounds(obj map[string]json.RawMessage, n int) error {
	min, hasMin, err := intField(obj, "min")
	if err != nil {
		return fail(CodeBoundsInvalid, "min must be an integer (got %s)", firstJSONKind(obj["min"]))
	}
	max, hasMax, err := intField(obj, "max")
	if err != nil {
		return fail(CodeBoundsInvalid, "max must be an integer (got %s)", firstJSONKind(obj["max"]))
	}
	if hasMin && (min < 1 || min > n) {
		return fail(CodeBoundsInvalid, "min = %d is out of range (1-%d options) — drop min to let the reader pick freely", min, n)
	}
	if hasMax && (max < 1 || max > n) {
		return fail(CodeBoundsInvalid, "max = %d is out of range (1-%d options) — drop max to allow all options", max, n)
	}
	if hasMin && hasMax && min > max {
		return fail(CodeBoundsInvalid, "min (%d) is greater than max (%d) — swap them or drop one", min, max)
	}
	return nil
}

// intField 读一个可选整数字段（缺省/null = 未声明）。
func intField(obj map[string]json.RawMessage, key string) (int, bool, error) {
	raw, ok := obj[key]
	if !ok || isJSONNull(raw) {
		return 0, false, nil
	}
	v, err := decodeInt(raw)
	if err != nil {
		return 0, false, err
	}
	return v, true, nil
}

// validateFormFields 表单字段：1-6 个、id/label 必填且 id 不重复、type 闭集、
// select 必须给非空字符串选项、文本类字段的 max ≤500（数字类 max 是业务上界，不受此限）。
//
// 与 TS 同一批规则与顺序（id → label → 重复 → type → select options → placeholder →
// required → max）；非 select 字段多写了 options 不算错（未知字段忽略）。
func validateFormFields(obj map[string]json.RawMessage) error {
	raw, ok := obj["fields"]
	if !ok || isJSONNull(raw) {
		return fail(CodeFormInvalid, "spec.fields is required for kind \"form\": 1-%d fields like {\"id\":\"name\",\"label\":\"任务名\",\"type\":\"text\"} — use kind %q for a single free-text answer", events.MaxQuestionFormFields, events.QuestionKindText)
	}
	var arr []json.RawMessage
	if err := json.Unmarshal(raw, &arr); err != nil {
		return fail(CodeFormInvalid, "spec.fields must be an array of field objects (got %s)", firstJSONKind(raw))
	}
	if len(arr) < 1 || len(arr) > events.MaxQuestionFormFields {
		return fail(CodeFormFieldCount, "form needs 1-%d fields (got %d) — use kind %q for a single free-text answer", events.MaxQuestionFormFields, len(arr), events.QuestionKindText)
	}
	seen := make(map[string]bool, len(arr))
	for i, el := range arr {
		var fm map[string]json.RawMessage
		if err := json.Unmarshal(el, &fm); err != nil {
			return fail(CodeFormInvalid, "fields[%d] must be an object (got %s)", i, firstJSONKind(el))
		}
		id := ""
		if v, ok := fm["id"]; ok && !isJSONNull(v) {
			s, err := decodeString(v)
			if err != nil {
				return fail(CodeFormInvalid, "fields[%d].id must be a string", i)
			}
			id = strings.TrimSpace(s)
		}
		if id == "" {
			return fail(CodeFormInvalid, "fields[%d].id is required (the answer value is keyed by it, e.g. {\"name\":\"x\"})", i)
		}
		if seen[id] {
			return fail(CodeFormFieldDuplicate, "fields[%d].id %q is duplicated — each field id must be unique because it keys the answer value", i, id)
		}
		seen[id] = true
		label := ""
		if v, ok := fm["label"]; ok && !isJSONNull(v) {
			s, err := decodeString(v)
			if err != nil {
				return fail(CodeFormInvalid, "fields[%d].label must be a string", i)
			}
			label = strings.TrimSpace(s)
		}
		if label == "" {
			return fail(CodeFormInvalid, "fields[%d].label is required (the caption the reader sees)", i)
		}
		fieldType := ""
		if v, ok := fm["type"]; ok && !isJSONNull(v) {
			s, err := decodeString(v)
			if err != nil {
				return fail(CodeFormInvalid, "fields[%d].type must be a string (text | textarea | number | select)", i)
			}
			fieldType = strings.TrimSpace(s)
		}
		switch fieldType {
		case "text", "textarea", "number":
		case "select":
			opts, ok := fm["options"]
			if !ok || isJSONNull(opts) {
				return fail(CodeFormInvalid, "fields[%d] has type \"select\" but no options — give plain non-empty strings, e.g. \"options\":[\"Asia/Shanghai\",\"UTC\"]", i)
			}
			var alts []json.RawMessage
			if err := json.Unmarshal(opts, &alts); err != nil {
				return fail(CodeFormInvalid, "fields[%d].options must be an array of plain strings (got %s)", i, firstJSONKind(opts))
			}
			if len(alts) == 0 {
				return fail(CodeFormInvalid, "fields[%d] has type \"select\" but no options — give plain non-empty strings", i)
			}
			for j, a := range alts {
				s, err := decodeString(a)
				if err != nil || strings.TrimSpace(s) == "" {
					return fail(CodeFormInvalid, "fields[%d].options[%d] must be a non-empty string (select options are plain text, not objects)", i, j)
				}
			}
		default:
			return fail(CodeFormInvalid, "fields[%d].type is %q, want text | textarea | number | select", i, fieldType)
		}
		if v, ok := fm["placeholder"]; ok && !isJSONNull(v) {
			if _, err := decodeString(v); err != nil {
				return fail(CodeFormInvalid, "fields[%d].placeholder must be a string", i)
			}
		}
		if v, ok := fm["required"]; ok && !isJSONNull(v) {
			if _, err := decodeBool(v); err != nil {
				return fail(CodeFormInvalid, "fields[%d].required must be a boolean (true/false)", i)
			}
		}
		if v, ok := fm["max"]; ok && !isJSONNull(v) {
			m, err := decodeNumber(v)
			if err != nil || !(m > 0) {
				return fail(CodeFormMaxInvalid, "fields[%d].max must be a positive number (got %s)", i, firstJSONKind(v))
			}
			if fieldType != "number" {
				if m != math.Trunc(m) {
					return fail(CodeFormMaxInvalid, "fields[%d].max must be an integer for type %q (got %v)", i, fieldType, m)
				}
				if m > events.MaxQuestionFormValue {
					return fail(CodeFormMaxInvalid, "fields[%d].max = %v exceeds the value limit %d — text answers are capped there", i, m, events.MaxQuestionFormValue)
				}
			}
		}
	}
	return nil
}

// validateSubmit 校验 submit（label ≤20 码点、mode ∈ draft|host）。
//
// 载体 A（工具）**不消费** submit；但声明里既然出现就必须合法 —— 坏声明不该原样进事件，
// 那会让前端在围栏与工具两条路径上对同一份数据做两种解释。
func validateSubmit(obj map[string]json.RawMessage) error {
	raw, ok := obj["submit"]
	if !ok || isJSONNull(raw) {
		return nil
	}
	var sub map[string]json.RawMessage
	if err := json.Unmarshal(raw, &sub); err != nil {
		return fail(CodeSubmitInvalid, "submit must be an object like {\"label\":\"就选它\",\"mode\":\"draft\"} (got %s)", firstJSONKind(raw))
	}
	if v, ok := sub["label"]; ok && !isJSONNull(v) {
		label, err := decodeString(v)
		if err != nil {
			return fail(CodeSubmitInvalid, "submit.label must be a string (the button caption)")
		}
		if n := utf8.RuneCountInString(strings.TrimSpace(label)); n > events.MaxQuestionSubmitLabel {
			return fail(CodeSubmitLabelTooLong, "submit.label is too long (%d chars, max %d) — it is the button caption the reader sees", n, events.MaxQuestionSubmitLabel)
		}
	}
	if v, ok := sub["mode"]; ok && !isJSONNull(v) {
		mode, err := decodeString(v)
		if err != nil {
			return fail(CodeSubmitInvalid, "submit.mode must be a string (draft | host)")
		}
		switch strings.TrimSpace(mode) {
		case "draft", "host":
		default:
			return fail(CodeSubmitModeInvalid, "submit.mode %q is not supported (draft | host) — nav is not a submit mode: an action that only changes the view is nav, and nav never submits", mode)
		}
	}
	return nil
}

// ToolTimeout 实现 tools.ToolTimeoutProvider：显式不受限（<0）。
// 为什么：ask_user 的等待时长由 QuestionWaiter 控制（bridge 装配 -1 = 无时间限制；
// 独立兜底 NewQuestionWaiter(0) 默认 5 分钟），引擎默认工具超时（30s）若包裹 Call，
// 会在用户决策前截断等待 —— 弹窗 30s 就关、用户"还没来得及决策"（2026-08-17 修复）。
// 打断/abort 仍有效：ctx 取消沿父级级联，不依赖工具超时。
func (t *questionTool) ToolTimeout() time.Duration { return -1 }

func (t *questionTool) Call(ctx context.Context, _, arguments string) (string, error) {
	var a askArgs
	if err := json.Unmarshal([]byte(arguments), &a); err != nil {
		return "", err
	}
	// 事件转发通道：无 ToolContext（根直调/未注入）无法把问题发给宿主 → 直接失败
	tc := events.ToolContextFrom(ctx)
	if tc == nil || tc.Handler == nil {
		return "", errors.New("ask_user: no event handler available to surface the question")
	}
	// 批次 id + 单题锚：一次提问 = 一个批次（一次展示 / 一次回答注入）
	batchID := fmt.Sprintf("q-%d", time.Now().UnixNano())
	items := make([]events.QuestionItem, len(a.Questions))
	for i, q := range a.Questions {
		it, warn := normalizeItem(fmt.Sprintf("%s-%d", batchID, i+1), q)
		if warn != "" {
			// 归一化丢弃了模型的输入 → 必须留痕（绝不静默）：spec 胜出时 options/multi 被忽略，
			// 事后只有这条日志能解释「模型写的选项为什么没出现」。
			fmt.Fprintf(os.Stderr, "[ask_user] %s\n", warn)
		}
		items[i] = it
	}
	wait := t.w.Begin(batchID)
	// 注册先行（Begin 已注册通道）再发事件 —— 事件消费者收到即可 AnswerBatch，无竞态窗口。
	// RunId 取 tc.RunId（当前正在执行工具的运行）而非 tc.ParentRunId：与工具事件/审批
	// 事件的归属口径一致（events/toolctx.go:11）。用 ParentRunId 时根运行的提问
	// run_id 恒为空，trace 链路（docs/TRACE_CHAIN_REDESIGN.md）挂不上主 Agent。
	// TimeoutMs = 等待窗口：UI 据此显示「剩余决策时间」倒计时（<0 无时限 → 不带该字段）。
	tc.Handler(ctx, events.WithAgentTaskID(ctx, &events.AskUserQuestion{
		RunId:     tc.RunId,
		Id:        batchID,
		Questions: items,
		TimeoutMs: timeoutMsOf(t.w),
		Timestamp: time.Now(),
		EventType: events.AskUserQuestionType,
	}))
	answers, err := wait(ctx)
	if err != nil {
		return "", err // 打断（abort）：提问中止
	}
	if answers == nil {
		// 超时（整批未答）：**必须在工具结果里明确告知「用户没有填写」** —— 否则模型会
		// 以为拿到了回答/以为面板还开着而困惑（用户报障：「超时之后需要让 LLM 在上下文中
		// 知道用户未填写，否则模型会很疑惑」）。措辞同时钉死「没有任何选项被选中」。
		if d := t.w.Timeout(); d > 0 {
			return fmt.Sprintf("No answer from the user: this batch timed out after %s and none of the %d question(s) were answered. "+
				"The user selected no option and typed nothing — treat every question as unanswered (do not assume any implicit choice); "+
				"continue with your best judgment, and ask again later only if that answer is still blocking.", humanWait(d), len(items)), nil
		}
		return fmt.Sprintf("No answer from the user: none of the %d question(s) were answered. "+
			"The user selected no option and typed nothing — treat every question as unanswered (do not assume any implicit choice); continue with your best judgment.", len(items)), nil
	}
	byID := make(map[string]events.QuestionAnswer, len(answers))
	for _, an := range answers {
		byID[an.QuestionId] = an
	}
	return formatAnswers(items, byID), nil
}

// structuredAnswer / structuredPayload 是工具结果里那一行机器可读 JSON 的形状
// （docs/agentic-ui/10-protocol.md §3.2）：
//
//	{"answers":[{"question_id":"q1","kind":"choice","value":{"option":"b"}}]}
type structuredAnswer struct {
	QuestionID string          `json:"question_id"`
	Kind       string          `json:"kind,omitempty"`
	Value      json.RawMessage `json:"value,omitempty"`
}

type structuredPayload struct {
	Answers []structuredAnswer `json:"answers"`
}

// formatAnswers 把回答整理成模型可读文本：单问直接「用户回答：X」；
// 多问逐条「问题 → 回答」（缺答明确标「用户未作答」，不写含糊的「未回答」——
// 模型要能分清「用户说不知道」与「用户根本没填」）。
//
// 人类可读部分**逐字节不变**（既有会话、提示词、前端都依赖这段措辞），其后追加一行
// 机器可读 JSON（≤MaxQuestionPayloadBytes）。结构化答案只走这一个出口：它是模型区分
// 「点了方案 B」与「自己写了方案 B 两个字」的唯一依据。
func formatAnswers(qs []events.QuestionItem, byID map[string]events.QuestionAnswer) string {
	var human string
	if len(qs) == 1 {
		a := humanAnswer(byID[qs[0].Id])
		if a == "" {
			human = "(no answer from the user — no option selected, no text typed; continue with your best judgment)"
		} else {
			human = "User answer: " + a
		}
	} else {
		var b strings.Builder
		b.WriteString("User answers:\n")
		for _, q := range qs {
			a := humanAnswer(byID[q.Id])
			if a == "" {
				a = "(the user did not answer this question)"
			}
			fmt.Fprintf(&b, "- %s → %s\n", q.Question, a)
		}
		human = strings.TrimSuffix(b.String(), "\n")
	}
	return human + answersSuffix(qs, byID)
}

// humanAnswer 单题的人类可读回答：Answer 原样优先（v1 逐字节不变）；只有 Value 时
// 退化为紧凑 JSON —— 结构化作答也是作答，绝不能因为「没有 answer 字符串」就写成
// 「用户未作答」（那是在教模型忽略一次真实的回答）。
func humanAnswer(an events.QuestionAnswer) string {
	if an.Answer != "" {
		return an.Answer
	}
	if len(an.Value) == 0 {
		return ""
	}
	v := compactJSON(an.Value)
	if len(v) == 0 {
		return ""
	}
	return string(v)
}

// answersSuffix 生成人类可读部分之后的机器行（含换行前缀）；整批未作答或超限时
// 返回省略说明。
//
// 三条硬规则：
//   - 未作答的题**不带 value**（模型必须能分清「用户说不知道」与「没填」）；
//   - 整行 > MaxQuestionPayloadBytes 就不追加结构化内容，只写 omitted —— 不给一条被
//     截断的 JSON：截断的 JSON 比没有更糟，模型会照着残片猜；
//   - 有 Value 用 Value（UI 的声明形状最准），只有 Answer 时按 {"text":…} 兜底。
func answersSuffix(qs []events.QuestionItem, byID map[string]events.QuestionAnswer) string {
	payload := structuredPayload{Answers: make([]structuredAnswer, 0, len(qs))}
	answered := false
	for _, q := range qs {
		kind := strings.TrimSpace(q.Kind)
		if kind == "" {
			kind = events.QuestionKindChoice // §9：旧事件缺省 choice
		}
		an := byID[q.Id]
		e := structuredAnswer{QuestionID: q.Id, Kind: kind}
		if v := answerValue(an); len(v) > 0 {
			e.Value = v
			answered = true
		}
		payload.Answers = append(payload.Answers, e)
	}
	if !answered {
		// 整批未作答：人类可读部分已经说清了，不追加一条全无 value 的空壳 JSON
		// （那只会让模型以为「有结构化答案」）。
		return ""
	}
	b, err := json.Marshal(payload)
	if err != nil || len(b) > events.MaxQuestionPayloadBytes {
		// 超限（或 Value 里塞了非法 JSON —— compactJSON 已挡过，这里只是兜底）：
		// 说明一句就够，人类可读部分照旧。
		return "\n(structured payload omitted: too large)"
	}
	return "\n" + string(b)
}

// answerValue 取/构造一题的结构化回答：有 Value 就原样用，否则用 Answer 兜底成
// {"text": …}。
//
// 为什么不按 kind 猜结构（确认题猜 {"ok":true}、多选把 label 串拆回 options）：
// v1 的 answer 是一条**字符串**，拆它等于凭空造结构（分隔符是渲染层的实现细节），
// 模型据此判断「用户选了哪几项」就会错。{"text": …} 诚实，且任何 kind 都能用。
//
// **Go 侧不补 label**：回答值里的 label 由渲染层（W3）按声明带（§2 补丁：无 id 时用下标
// option + label）。校验器/工具只透传或兜底 —— 在这里按 spec 回填 label 等于替宿主编一份
// 它没看见过的回答，模型会把它当成用户选中的原文。
func answerValue(an events.QuestionAnswer) json.RawMessage {
	if v := compactJSON(an.Value); len(v) > 0 {
		if json.Valid(v) {
			return v
		}
		// Value 非法（只可能来自手写命令/测试）：不能把它塞进机器行，
		// 退回 Answer 兜底，让下面的 text 分支接手。
	}
	if an.Answer == "" {
		return nil
	}
	b, err := json.Marshal(struct {
		Text string `json:"text"`
	}{Text: an.Answer})
	if err != nil {
		return nil // 不可能：只有字符串字段
	}
	return b
}

// humanWait 等待窗口的人类可读写法（模型读的是描述与工具结果，写 "30 minutes" 比 "30m0s" 清楚）。
func humanWait(d time.Duration) string {
	if d >= time.Minute && d%time.Minute == 0 {
		return fmt.Sprintf("%d minutes", int(d.Minutes()))
	}
	return d.String()
}

// timeoutMsOf 等待窗口的毫秒表示（<=0 / nil = 无时间限制 → 0，事件里不带该字段，UI 无倒计时）。
func timeoutMsOf(w *events.QuestionWaiter) int64 {
	if w == nil {
		return 0
	}
	d := w.Timeout()
	if d <= 0 {
		return 0
	}
	return d.Milliseconds()
}

var _ tools.Tool = (*questionTool)(nil)
