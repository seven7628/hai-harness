package platform

import (
	"context"
	"encoding/json"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/seven7628/hai-harness/core"
	"github.com/seven7628/hai-harness/events"
	"github.com/seven7628/hai-harness/internal/atomicfile"
	"github.com/seven7628/hai-harness/tools"
)

// PlatformToolNames 是 P0 代理的三个平台工具。顺序即注册顺序（稳定，便于测试）。
var PlatformToolNames = []string{"Artifact", "ArtifactData", "ArtifactComments"}

// 审批类别（tools.list 的 actions 值）。
const (
	actionRead   = "read"
	actionWrite  = "write"  // 兼容平台可能用的 "modify"
	actionModify = "modify" // 同 write
	actionRemove = "remove"
	actionPerson = "person"
)

// ToolSpec 是 tools.list 的一项：schema/actions 由平台拥有，代码里不枚举类型。
type ToolSpec struct {
	Name        string            `json:"name"`
	Description string            `json:"description"`
	InputSchema json.RawMessage   `json:"inputSchema"`
	Actions     map[string]string `json:"actions,omitempty"`
	Remote      bool              `json:"remote,omitempty"`
}

// Catalog 是 tools.list 的缓存。刷新是全量替换：平台删掉的工具必须一起消失，
// 否则模型会看到不存在的工具。
type Catalog struct {
	mu    sync.RWMutex
	tools map[string]ToolSpec
}

// NewCatalog 建空缓存。
func NewCatalog() *Catalog { return &Catalog{tools: map[string]ToolSpec{}} }

// Refresh 拉一次 tools.list，只保留三个受管工具。
func (c *Catalog) Refresh(ctx context.Context, cl *Client) error {
	if cl == nil {
		return &Error{Code: CodeDown, Msg: "tools.list: client is nil"}
	}
	var out ToolsListResult
	if err := cl.Call(ctx, "tools.list", nil, &out); err != nil {
		return err
	}
	next := map[string]ToolSpec{}
	for _, t := range out.Tools {
		if isPlatformTool(t.Name) {
			next[t.Name] = t
		}
	}
	c.mu.Lock()
	c.tools = next
	c.mu.Unlock()
	return nil
}

// SetTools 直接替换缓存（测试/fixture 用；生产只应由 Refresh 写）。
func (c *Catalog) SetTools(specs []ToolSpec) {
	next := map[string]ToolSpec{}
	for _, t := range specs {
		if t.Name != "" {
			next[t.Name] = t
		}
	}
	c.mu.Lock()
	c.tools = next
	c.mu.Unlock()
}

// Get 取一个工具的 spec。
func (c *Catalog) Get(name string) (ToolSpec, bool) {
	c.mu.RLock()
	defer c.mu.RUnlock()
	t, ok := c.tools[name]
	return t, ok
}

// Names 返回缓存的工具名（按 PlatformToolNames 顺序）。
func (c *Catalog) Names() []string {
	c.mu.RLock()
	defer c.mu.RUnlock()
	var out []string
	for _, n := range PlatformToolNames {
		if _, ok := c.tools[n]; ok {
			out = append(out, n)
		}
	}
	return out
}

// Len 返回缓存数量。
func (c *Catalog) Len() int {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return len(c.tools)
}

func isPlatformTool(name string) bool {
	for _, n := range PlatformToolNames {
		if n == name {
			return true
		}
	}
	return false
}

// RefreshTools 是 Client 上的便捷入口（event types/changed 后调用）。
func (c *Client) RefreshTools(ctx context.Context) error { return c.catalog.Refresh(ctx, c) }

// ---------------- Tool ----------------

// Tool 是平台工具在 Harness 工具引擎里的代理。
//
// Parameters 原样返回平台 schema；Call 原样转发到 tools.call 并把结果原样返回
// —— 不改写字段、不改写平台错误文案（code/message/fix 全透传）。
type Tool struct {
	tools.BaseTool

	spec     ToolSpec
	client   *Client
	caller   func(ctx context.Context) Caller
	produced *ProducedLog
}

// NewTool 造一个代理工具。
func NewTool(cl *Client, spec ToolSpec, caller func(ctx context.Context) Caller, produced *ProducedLog) *Tool {
	if caller == nil {
		caller = func(context.Context) Caller { return Caller{} }
	}
	t := &Tool{spec: spec, client: cl, caller: caller, produced: produced}
	t.Name_ = spec.Name
	t.Description_ = spec.Description
	t.CanParallel_ = false
	// 平台工具都可能写（Artifact publish / Comments reply）→ 不能声明只读。
	// TODO(P1): 按 action 做调用级可见性（ReadOnly 接口没有参数，P0 做不到
	// 「读动作在 plan 模式可见」——见最终交付说明）。
	t.ReadOnly_ = false
	return t
}

// NewTools 用 Client 的 tools.list 缓存造三个代理工具。
// 平台没列出的工具不注册（返回 nil 由调用方回退旧路径）。
func NewTools(cl *Client, caller func(ctx context.Context) Caller) []tools.Tool {
	if cl == nil {
		return nil
	}
	cat := cl.Catalog()
	var out []tools.Tool
	for _, name := range PlatformToolNames {
		spec, ok := cat.Get(name)
		if !ok {
			continue
		}
		out = append(out, NewTool(cl, spec, caller, cl.Produced()))
	}
	return out
}

// Spec 返回平台给的原始 spec（测试/bridge 展示用）。
func (t *Tool) Spec() ToolSpec { return t.spec }

// Parameters 原样返回平台 inputSchema；拉不到时返回封闭空对象（不瞎造字段）。
func (t *Tool) Parameters() any {
	if len(t.spec.InputSchema) > 0 {
		var v any
		if err := json.Unmarshal(t.spec.InputSchema, &v); err == nil && v != nil {
			return v
		}
	}
	return map[string]any{
		"type":                 "object",
		"properties":           map[string]any{},
		"additionalProperties": false,
	}
}

// ValidParams 只做 JSON 语法校验：字段语义归平台（平台报 invalid_argument）。
func (t *Tool) ValidParams(_ context.Context, _ string, arguments string) error {
	if strings.TrimSpace(arguments) == "" {
		return nil
	}
	var v any
	return json.Unmarshal([]byte(arguments), &v)
}

// Call 转发到平台的 tools.call，结果原样返回。
func (t *Tool) Call(ctx context.Context, _ string, arguments string) (string, error) {
	in := map[string]any{}
	if strings.TrimSpace(arguments) != "" {
		if err := json.Unmarshal([]byte(arguments), &in); err != nil {
			return "", &Error{Code: CodeInvalidArg, Msg: "invalid tool arguments: " + err.Error(), Cause: err}
		}
	}
	if t.client == nil {
		return "", &Error{Code: CodeDown, Msg: "platform client is nil"}
	}
	params := ToolCallParams{Name: t.spec.Name, Arguments: in, Caller: t.caller(ctx)}
	var out json.RawMessage
	if err := t.client.CallWithTimeout(ctx, ToolCallTimeout, "tools.call", params, &out); err != nil {
		return "", err
	}
	t.recordProduced(ctx, arguments, out)
	return string(out), nil
}

// RequiresApproval：write/modify/remove/person 需要人工确认；read 不需要。
func (t *Tool) RequiresApproval(_ context.Context, call core.ToolCall) bool {
	switch t.actionKind(t.actionOf(call.Arguments)) {
	case actionRead:
		return false
	default:
		return true
	}
}

// MandatoryApproval：remove/person 是宿主级安全门，Auto/Full Access 也不能绕过。
func (t *Tool) MandatoryApproval(_ context.Context, call core.ToolCall) bool {
	switch t.actionKind(t.actionOf(call.Arguments)) {
	case actionRemove, actionPerson:
		return true
	default:
		return false
	}
}

func (t *Tool) actionOf(arguments string) string {
	var in struct {
		Action string `json:"action"`
	}
	if strings.TrimSpace(arguments) == "" {
		return ""
	}
	if err := json.Unmarshal([]byte(arguments), &in); err != nil {
		return ""
	}
	return strings.TrimSpace(in.Action)
}

// actionKind 把 action 映射到审批类别。
//
// 未知 action 一律按 write 处理（会弹审批）；**没有 actions 映射**时也按 write，
// 因为「平台没声明」不等于「只读」——静默放行写操作是更贵的错误。
func (t *Tool) actionKind(action string) string {
	if action == "" {
		return actionWrite
	}
	k, ok := t.spec.Actions[action]
	if !ok {
		return actionWrite
	}
	switch strings.ToLower(strings.TrimSpace(k)) {
	case actionRead:
		return actionRead
	case actionWrite, actionModify, "mutate":
		return actionWrite
	case actionRemove, "delete":
		return actionRemove
	case actionPerson, "share":
		return actionPerson
	default:
		return actionWrite
	}
}

// ---------------- produced ----------------

// Produced 是一条「Agent 发布了产物」的记录（produced.jsonl）。
// RunID 来自 events.ToolContextFrom(ctx).RunId：UI 用它把产物挂回那一轮工具卡。
type Produced struct {
	SessionID  string    `json:"sessionId"`
	RunID      string    `json:"runId"`
	ArtifactID string    `json:"artifactId"`
	Key        string    `json:"key"`
	Title      string    `json:"title,omitempty"`
	Type       string    `json:"type,omitempty"`
	At         time.Time `json:"at"`
}

// ProducedLog 是 append-only 的 produced 记录（path 空 = 只记内存）。
type ProducedLog struct {
	mu   sync.Mutex
	path string
	mem  []Produced
}

// NewProducedLog 见 ProducedLog。
func NewProducedLog(path string) *ProducedLog { return &ProducedLog{path: path} }

// Append 追加一条。写盘失败返回错误（调用方记日志，但不失败工具调用：
// produced 只是 UI 提示，不能让发布本身回滚）。
func (p *ProducedLog) Append(rec Produced) error {
	if p == nil {
		return nil
	}
	if rec.At.IsZero() {
		rec.At = time.Now().UTC()
	}
	line, err := json.Marshal(rec)
	if err != nil {
		return err
	}
	p.mu.Lock()
	p.mem = append(p.mem, rec)
	path := p.path
	p.mu.Unlock()
	if path == "" {
		return nil
	}
	if err := atomicfile.Append(path, string(line)+"\n"); err != nil {
		return WrapError(CodeDown, "append produced.jsonl", err)
	}
	return nil
}

// Read 返回已记录的全部条目（测试/UI 对账）。
// 有落盘时以文件为准（内存里的副本是同一批写入，不重复返回）。
func (p *ProducedLog) Read() ([]Produced, error) {
	if p == nil {
		return nil, nil
	}
	p.mu.Lock()
	mem := append([]Produced(nil), p.mem...)
	path := p.path
	p.mu.Unlock()
	if path == "" {
		return mem, nil
	}
	data, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			return mem, nil
		}
		return mem, err
	}
	out := make([]Produced, 0, len(mem))
	for _, line := range strings.Split(string(data), "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		var rec Produced
		if json.Unmarshal([]byte(line), &rec) == nil {
			out = append(out, rec)
		}
	}
	return out, nil
}

// recordProduced 只在 Artifact 的 publish/quickstart 且结果带新 url 时记录：
// read/open/list 产生的 url 也带 art_，但那不是新产物。
func (t *Tool) recordProduced(ctx context.Context, arguments string, res json.RawMessage) {
	if t.produced == nil || t.spec.Name != "Artifact" {
		return
	}
	switch t.actionOf(arguments) {
	case "publish", "quickstart":
	default:
		return
	}
	var out struct {
		URL   string `json:"url"`
		Title string `json:"title"`
		Type  string `json:"type"`
	}
	if err := json.Unmarshal(res, &out); err != nil || out.URL == "" {
		return
	}
	runID := ""
	if tc := events.ToolContextFrom(ctx); tc != nil {
		runID = tc.RunId
	}
	caller := Caller{}
	if t.caller != nil {
		caller = t.caller(ctx)
	}
	_ = t.produced.Append(Produced{
		SessionID:  caller.Session,
		RunID:      runID,
		ArtifactID: ArtifactIDOf(out.URL),
		Key:        out.URL,
		Title:      out.Title,
		Type:       out.Type,
		At:         time.Now().UTC(),
	})
}
