package platform

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/seven7628/hai-harness/core"
	"github.com/seven7628/hai-harness/events"
)

func testSpec(name string) ToolSpec {
	schema := `{"type":"object","additionalProperties":false,"required":["action"],"properties":{` +
		`"action":{"type":"string","enum":["list","read","open","publish","quickstart","delete","share"]},` +
		`"url":{"type":"string","description":"artifact key"},` +
		`"data":{"type":"object","additionalProperties":true}}}`
	return ToolSpec{
		Name:        name,
		Description: name + " platform tool",
		InputSchema: json.RawMessage(schema),
		Actions: map[string]string{
			"list": "read", "read": "read", "open": "read",
			"publish": "write", "quickstart": "write",
			"delete": "remove", "share": "person",
		},
	}
}

func normalizeJSON(t *testing.T, v any) string {
	t.Helper()
	raw, err := json.Marshal(v)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	var out any
	if err := json.Unmarshal(raw, &out); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	b, err := json.Marshal(out)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func TestCatalogRefreshFiltersPlatformTools(t *testing.T) {
	d := newTestDaemon(t)
	d.tools = []ToolSpec{
		testSpec("Artifact"),
		testSpec("ArtifactData"),
		testSpec("ArtifactComments"),
		{Name: "Bash", Description: "not ours"},
	}
	cl, _ := d.runTestClient(Options{})
	deadline := time.Now().Add(3 * time.Second)
	for cl.Catalog().Len() != 3 && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	if got := cl.Catalog().Len(); got != 3 {
		t.Fatalf("catalog size = %d, want 3 (Bash must be filtered out)", got)
	}
	names := cl.Catalog().Names()
	if strings.Join(names, ",") != "Artifact,ArtifactData,ArtifactComments" {
		t.Fatalf("catalog names = %v", names)
	}
	if spec, ok := cl.Catalog().Get("Artifact"); !ok || spec.Description == "" {
		t.Fatalf("Artifact spec = %+v ok=%v", spec, ok)
	}

	tools := NewTools(cl, func(context.Context) Caller { return Caller{Session: "s1"} })
	if len(tools) != 3 {
		t.Fatalf("NewTools = %d tools, want 3", len(tools))
	}
	for _, tool := range tools {
		if !isPlatformTool(tool.Name()) {
			t.Fatalf("registered unexpected tool %q", tool.Name())
		}
	}
}

func TestNewToolsWithoutCatalogIsEmpty(t *testing.T) {
	cl := newClient(t.TempDir(), Options{})
	if got := NewTools(cl, nil); len(got) != 0 {
		t.Fatalf("NewTools on empty catalog = %d, want 0 (caller falls back)", len(got))
	}
	if got := NewTools(nil, nil); got != nil {
		t.Fatalf("NewTools(nil) = %v", got)
	}
}

func TestToolParametersMatchPlatformSchema(t *testing.T) {
	spec := testSpec("Artifact")
	tool := NewTool(nil, spec, nil, nil)

	got := normalizeJSON(t, tool.Parameters())
	var want any
	if err := json.Unmarshal(spec.InputSchema, &want); err != nil {
		t.Fatal(err)
	}
	if wantStr := normalizeJSON(t, want); got != wantStr {
		t.Fatalf("Parameters() drifted from platform schema:\n got: %s\nwant: %s", got, wantStr)
	}
	if tool.Name() != "Artifact" || tool.Description() != spec.Description {
		t.Fatalf("tool metadata = %q/%q", tool.Name(), tool.Description())
	}
}

func TestToolParametersFallBackToClosedObject(t *testing.T) {
	tool := NewTool(nil, ToolSpec{Name: "ArtifactComments"}, nil, nil)
	got, ok := tool.Parameters().(map[string]any)
	if !ok {
		t.Fatalf("Parameters() = %T", tool.Parameters())
	}
	if got["type"] != "object" {
		t.Fatalf("fallback type = %v", got["type"])
	}
	if got["additionalProperties"] != false {
		t.Fatalf("fallback must be closed, got %v", got["additionalProperties"])
	}
	props, _ := got["properties"].(map[string]any)
	if len(props) != 0 {
		t.Fatalf("fallback invented properties: %v", props)
	}
}

func TestToolApprovalMatrix(t *testing.T) {
	tool := NewTool(nil, testSpec("Artifact"), nil, nil)
	cases := []struct {
		args      string
		requires  bool
		mandatory bool
		why       string
	}{
		{`{"action":"list"}`, false, false, "read"},
		{`{"action":"read"}`, false, false, "read"},
		{`{"action":"open"}`, false, false, "read"},
		{`{"action":"publish"}`, true, false, "write"},
		{`{"action":"quickstart"}`, true, false, "write"},
		{`{"action":"delete"}`, true, true, "remove"},
		{`{"action":"share"}`, true, true, "person"},
		{`{"action":"frobnicate"}`, true, false, "unknown action is write (fail-safe)"},
		{`{}`, true, false, "missing action is write (fail-safe)"},
		{`not json`, true, false, "unparsable args is write (fail-safe)"},
	}
	for _, c := range cases {
		call := core.ToolCall{Name: "Artifact", Arguments: c.args}
		if got := tool.RequiresApproval(context.Background(), call); got != c.requires {
			t.Errorf("RequiresApproval(%s) = %v, want %v (%s)", c.args, got, c.requires, c.why)
		}
		if got := tool.MandatoryApproval(context.Background(), call); got != c.mandatory {
			t.Errorf("MandatoryApproval(%s) = %v, want %v (%s)", c.args, got, c.mandatory, c.why)
		}
	}

	// 平台没给 actions 映射时不能静默放行：按 write 处理（弹审批）。
	blind := NewTool(nil, ToolSpec{Name: "ArtifactData"}, nil, nil)
	if !blind.RequiresApproval(context.Background(), core.ToolCall{Arguments: `{"action":"write"}`}) {
		t.Fatal("tool without actions map must still require approval")
	}
	// 兼容平台可能用的 "modify" 拼法。
	modify := NewTool(nil, ToolSpec{Name: "Artifact", Actions: map[string]string{"update": "modify"}}, nil, nil)
	if !modify.RequiresApproval(context.Background(), core.ToolCall{Arguments: `{"action":"update"}`}) {
		t.Fatal("modify must require approval")
	}
}

func TestToolValidParamsRejectsBadJSON(t *testing.T) {
	tool := NewTool(nil, testSpec("Artifact"), nil, nil)
	if err := tool.ValidParams(context.Background(), "Artifact", `{"action":"list"}`); err != nil {
		t.Fatalf("valid params rejected: %v", err)
	}
	if err := tool.ValidParams(context.Background(), "Artifact", `{broken`); err == nil {
		t.Fatal("broken JSON accepted")
	}
}

func TestToolCallForwardsCallerAndArguments(t *testing.T) {
	d := newTestDaemon(t)
	d.respond = func(_ context.Context, m rpcMessage) (any, *rpcError) {
		if m.Method != "tools.call" {
			return map[string]any{"ok": true}, nil
		}
		var p ToolCallParams
		if err := json.Unmarshal(m.Params, &p); err != nil {
			t.Errorf("tools.call params: %v", err)
		}
		if p.Name != "Artifact" {
			t.Errorf("tools.call name = %q", p.Name)
		}
		if p.Caller.Session != "s1" || p.Caller.Workspace != "/ws/one" {
			t.Errorf("tools.call caller = %+v", p.Caller)
		}
		if p.Arguments["action"] != "list" || p.Arguments["url"] != "open-artifact://artifact/art_1" {
			t.Errorf("tools.call arguments = %+v", p.Arguments)
		}
		return map[string]any{"items": []map[string]any{{"id": "art_1"}}}, nil
	}
	cl, _ := d.runTestClient(Options{})
	tool := NewTool(cl, testSpec("Artifact"), func(context.Context) Caller {
		return Caller{Session: "s1", Workspace: "/ws/one"}
	}, cl.Produced())

	out, err := tool.Call(context.Background(), "Artifact", `{"action":"list","url":"open-artifact://artifact/art_1"}`)
	if err != nil {
		t.Fatalf("Call: %v", err)
	}
	var res struct {
		Items []map[string]any `json:"items"`
	}
	if err := json.Unmarshal([]byte(out), &res); err != nil {
		t.Fatalf("tool result is not the platform JSON: %v (%s)", err, out)
	}
	if len(res.Items) != 1 || res.Items[0]["id"] != "art_1" {
		t.Fatalf("tool result = %s", out)
	}
}

func TestToolCallPassesPlatformErrorCode(t *testing.T) {
	d := newTestDaemon(t)
	d.respond = func(_ context.Context, m rpcMessage) (any, *rpcError) {
		return nil, &rpcError{
			Code: rpcAppError, Message: "artifact gone",
			Data: rpcErrorData{Code: string(CodeNotFound), Message: "artifact gone", Fix: "refresh the library"},
		}
	}
	cl, _ := d.runTestClient(Options{})
	tool := NewTool(cl, testSpec("Artifact"), nil, cl.Produced())

	_, err := tool.Call(context.Background(), "Artifact", `{"action":"read","url":"open-artifact://artifact/art_gone"}`)
	if !IsCode(err, CodeNotFound) {
		t.Fatalf("tool error = %v (%s), want NOT_FOUND", err, CodeOf(err))
	}
	if !strings.Contains(err.Error(), "refresh the library") {
		t.Fatalf("platform fix hint lost: %v", err)
	}
}

func TestToolProducedOnlyForPublish(t *testing.T) {
	d := newTestDaemon(t)
	d.respond = func(_ context.Context, m rpcMessage) (any, *rpcError) {
		var p ToolCallParams
		_ = json.Unmarshal(m.Params, &p)
		action, _ := p.Arguments["action"].(string)
		if action == "publish" || action == "quickstart" {
			return map[string]any{
				"url": "open-artifact://artifact/art_new", "title": "新产物", "type": "slides",
			}, nil
		}
		return map[string]any{"url": "open-artifact://artifact/art_read", "title": "旧产物"}, nil
	}
	producedPath := filepath.Join(t.TempDir(), "platform", "produced.jsonl")
	cl, _ := d.runTestClient(Options{ProducedPath: producedPath})
	tool := NewTool(cl, testSpec("Artifact"), func(context.Context) Caller {
		return Caller{Session: "s_prod", Workspace: "/ws"}
	}, cl.Produced())

	ctx := events.WithToolContextForRun(context.Background(), "run-42", "", 0, nil, nil, nil)

	if _, err := tool.Call(ctx, "Artifact", `{"action":"publish"}`); err != nil {
		t.Fatalf("publish: %v", err)
	}
	if _, err := tool.Call(ctx, "Artifact", `{"action":"read","url":"open-artifact://artifact/art_read"}`); err != nil {
		t.Fatalf("read: %v", err)
	}

	recs, err := cl.Produced().Read()
	if err != nil {
		t.Fatalf("read produced: %v", err)
	}
	if len(recs) != 1 {
		t.Fatalf("produced records = %d (%+v), want 1", len(recs), recs)
	}
	rec := recs[0]
	if rec.SessionID != "s_prod" || rec.RunID != "run-42" {
		t.Fatalf("produced identity = %+v", rec)
	}
	if rec.ArtifactID != "art_new" || rec.Key != "open-artifact://artifact/art_new" {
		t.Fatalf("produced artifact = %+v", rec)
	}
	if rec.Title != "新产物" || rec.Type != "slides" {
		t.Fatalf("produced metadata = %+v", rec)
	}
	// 落盘一份（jsonl），UI 重启后还能对账。
	if raw, err := os.ReadFile(producedPath); err != nil || !strings.Contains(string(raw), `"runId":"run-42"`) {
		t.Fatalf("produced.jsonl = %q err=%v", raw, err)
	}

	// ArtifactData 即使带 url 也不写 produced（它不是“发布产物”）。
	dataTool := NewTool(cl, testSpec("ArtifactData"), func(context.Context) Caller {
		return Caller{Session: "s_prod"}
	}, cl.Produced())
	if _, err := dataTool.Call(ctx, "ArtifactData", `{"action":"publish"}`); err != nil {
		t.Fatalf("ArtifactData publish: %v", err)
	}
	recs, _ = cl.Produced().Read()
	if len(recs) != 1 {
		t.Fatalf("ArtifactData polluted produced: %+v", recs)
	}
}
