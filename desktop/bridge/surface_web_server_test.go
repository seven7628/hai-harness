// surface_web_server_test.go —— scope=global 工具「宿主直连插件服务」的回归钉子。
//
// 三条最容易退化的路径：
//  1. tool_api 的形状（必须相对 web.url，不能变成第二个可外发目的地）；
//  2. 全局工具在**没有 run、没有面板**的会话里真的能跑（这正是 2026-12 报障）；
//  3. 没声明 tool_api 的插件保持老行为（走事件通道，报 no active plugin run）——
//     不能因为新增了 HTTP 通道就把老插件的失败模式改掉。
package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/seven7628/hai-harness/tools"
)

// writeWebToolSurface 造一个带 web + tools 的插件目录（含 index.json）。
func writeWebToolSurface(t *testing.T, m *manager, id, url, toolAPI string, tools []map[string]any) {
	t.Helper()
	root := m.surfaces.Dir()
	dir := filepath.Join(root, id)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatalf("建 %s 失败: %v", dir, err)
	}
	web := map[string]any{"url": url}
	if toolAPI != "" {
		web["tool_api"] = toolAPI
	}
	mf := map[string]any{
		"id": id, "name": map[string]string{"zh": id}, "version": "1.0.0", "api": 1,
		"entry": "panel.js", "commands": []string{surfaceAgentToolResult},
		"data": []string{surfaceToolCallEvent}, "web": web, "tools": tools,
	}
	raw, err := json.Marshal(mf)
	if err != nil {
		t.Fatalf("marshal manifest: %v", err)
	}
	if err := os.WriteFile(filepath.Join(dir, "surface.json"), raw, 0o600); err != nil {
		t.Fatalf("写 surface.json: %v", err)
	}
	idx := map[string]any{"version": 1, "items": []map[string]any{{
		"id": id, "version": "1.0.0", "hash": strings.Repeat("b", 64),
		"source": "/tmp/src-" + id, "enabled": true, "installedAt": "2026-12-01T00:00:00Z",
	}}}
	raw, err = json.Marshal(idx)
	if err != nil {
		t.Fatalf("marshal index: %v", err)
	}
	if err := os.WriteFile(filepath.Join(root, "index.json"), raw, 0o600); err != nil {
		t.Fatalf("写 index.json: %v", err)
	}
}

// globalToolDecl 一条 scope=global 的只读工具声明（HTTP 通道的典型形状）。
func globalToolDecl(name string) map[string]any {
	return map[string]any{
		"name": name, "description": "查日志样本",
		"input":      map[string]any{"type": "object", "properties": map[string]any{"q": map[string]any{"type": "string"}}},
		"read_only":  true,
		"scope":      "global",
		"timeout_ms": 5000,
	}
}

// TestGlobalSurfaceToolCallsPluginService 全链：项目会话引擎里的 plugin__<id>__<tool>
// 直接打到插件服务的 /api/tool，不需要 run、不需要面板。
func TestGlobalSurfaceToolCallsPluginService(t *testing.T) {
	m, _ := pluginManager(t)
	on := true
	m.surfaceToolsForced = &on

	var gotTool string
	var gotArgs map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/" { // 探活（health 缺省 = /）
			_, _ = w.Write([]byte("ok"))
			return
		}
		if r.Method != http.MethodPost || r.URL.Path != "/api/tool" {
			t.Errorf("请求形状不对：%s %s", r.Method, r.URL.Path)
		}
		var body struct {
			Tool string         `json:"tool"`
			Args map[string]any `json:"args"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Errorf("请求体不是 JSON：%v", err)
		}
		gotTool, gotArgs = body.Tool, body.Args
		_, _ = w.Write([]byte(`{"ok":true,"result":"命中 3 条"}`))
	}))
	defer srv.Close()

	writeWebToolSurface(t, m, "lens", srv.URL, "/api/tool", []map[string]any{globalToolDecl("loglens_search")})

	eng := tools.NewToolEngine()
	m.registerGlobalSurfaceTools(eng, "sess-project")
	tool, err := eng.GetTool(context.Background(), "plugin__lens__loglens_search")
	if err != nil {
		t.Fatalf("项目会话引擎里没有全局插件工具：%v", err)
	}
	text, err := tool.Call(context.Background(), "plugin__lens__loglens_search", `{"q":"boom"}`)
	if err != nil {
		t.Fatalf("Call 失败：%v", err)
	}
	if text != "命中 3 条" {
		t.Fatalf("结果 = %q，want 命中 3 条", text)
	}
	if gotTool != "loglens_search" || gotArgs["q"] != "boom" {
		t.Fatalf("插件收到的载荷不对：tool=%q args=%v", gotTool, gotArgs)
	}
}

// TestGlobalSurfaceToolServiceErrors 插件回 ok:false / 非 200 → 都是**错误**（引擎标 IsError），
// 且文案带插件给的原文（不能吞成「工具失败」）。
func TestGlobalSurfaceToolServiceErrors(t *testing.T) {
	m, _ := pluginManager(t)
	on := true
	m.surfaceToolsForced = &on

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/" { // 探活
			_, _ = w.Write([]byte("ok"))
			return
		}
		var body struct {
			Tool string `json:"tool"`
		}
		_ = json.NewDecoder(r.Body).Decode(&body)
		if body.Tool == "boom" {
			_, _ = w.Write([]byte(`{"ok":false,"error":"profile 不存在：corp.yaml"}`))
			return
		}
		w.WriteHeader(http.StatusBadGateway)
		_, _ = w.Write([]byte("upstream down"))
	}))
	defer srv.Close()

	writeWebToolSurface(t, m, "lens", srv.URL, "/api/tool",
		[]map[string]any{globalToolDecl("boom"), globalToolDecl("bad_gateway")})
	eng := tools.NewToolEngine()
	m.registerGlobalSurfaceTools(eng, "sess-project")

	for _, c := range []struct{ name, want string }{
		{"plugin__lens__boom", "profile 不存在"},
		{"plugin__lens__bad_gateway", "HTTP 502"},
	} {
		tool, err := eng.GetTool(context.Background(), c.name)
		if err != nil {
			t.Fatalf("取不到 %s：%v", c.name, err)
		}
		_, callErr := tool.Call(context.Background(), c.name, `{}`)
		if callErr == nil {
			t.Fatalf("%s 应该失败", c.name)
		}
		if !strings.Contains(callErr.Error(), c.want) {
			t.Fatalf("%s 的错误 %q 不含 %q", c.name, callErr.Error(), c.want)
		}
	}
}

// TestGlobalSurfaceToolWithoutToolAPIKeepsOldBehavior 没声明 web.tool_api → 老通道
// （要求插件自己发起的 run）。这条钉子防的是「新增 HTTP 通道时顺手把老路径改了」。
func TestGlobalSurfaceToolWithoutToolAPIKeepsOldBehavior(t *testing.T) {
	m, _ := pluginManager(t)
	on := true
	m.surfaceToolsForced = &on
	writeWebToolSurface(t, m, "legacy", "http://127.0.0.1:1", "", []map[string]any{globalToolDecl("echo")})

	eng := tools.NewToolEngine()
	m.registerGlobalSurfaceTools(eng, "sess-project")
	tool, err := eng.GetTool(context.Background(), "plugin__legacy__echo")
	if err != nil {
		t.Fatalf("取不到全局工具：%v", err)
	}
	_, callErr := tool.Call(context.Background(), "plugin__legacy__echo", `{}`)
	// 老通道的失败点有两处（会话不在运行态 / 没有活动 run），两句都算「没走 HTTP」：
	// 这条钉子只钉「没声明 tool_api 就不能由宿主代发请求」。
	if callErr == nil || strings.Contains(callErr.Error(), "HTTP") || strings.Contains(callErr.Error(), "不可达") {
		t.Fatalf("未声明 tool_api 时应走事件通道，实得 %v", callErr)
	}
}

// TestSurfaceGlobalToolboxInstalls 17 个 scope=global 工具 + web.tool_api 的整份 manifest
// 必须能装（Lens 的真实形状：4 个 CLI 拆成 17 个动作）。这条钉的是**上限**与**声明**
// 的边界 —— 上限从 16 提到 24 之后，17 条是常态而不是异常。
func TestSurfaceGlobalToolboxInstalls(t *testing.T) {
	st, _ := testSurfaceStore(t)
	tools := make([]any, 0, 17)
	for i := 0; i < 17; i++ {
		d := globalToolDecl(fmt.Sprintf("tool_%02d", i))
		tools = append(tools, d)
	}
	src := surfaceFixture(t, "lens", "1.1.0", "", withManifest(func(m map[string]any) {
		m["web"] = map[string]any{"url": "http://127.0.0.1:5317", "tool_api": "/api/tool"}
	}), withTools(tools...))
	rec := st.Install(src, true)
	if rec.Status != surfaceApplied {
		t.Fatalf("17 个全局工具的插件应能安装：status=%q reason=%q", rec.Status, rec.Reason)
	}
	mf, err := st.Manifest("lens")
	if err != nil {
		t.Fatalf("Manifest: %v", err)
	}
	if mf.Web == nil || mf.Web.ToolAPI != "/api/tool" {
		t.Fatalf("web.tool_api 没读出来：%+v", mf.Web)
	}
	if got := len(pluginGlobalTools(mf)); got != 17 {
		t.Fatalf("全局工具数 = %d，want 17", got)
	}
}

// TestSurfaceToolAPIValidation web.tool_api 只能是相对 web.url 的路径。
func TestSurfaceToolAPIValidation(t *testing.T) {
	for _, c := range []struct {
		api string
		ok  bool
	}{
		{"/api/tool", true},
		{"/api/tool/v1", true},
		{"api/tool", false},          // 不是绝对路径
		{"https://evil/tool", false}, // 第二个 origin
		{"//evil/tool", false},       // protocol-relative 也不是路径
		{"/api/tool?x=1", false},     // 查询串
		{"/api/tool#f", false},       // 片段
		{"/api to ol", false},        // 空白
	} {
		err := validateSurfaceToolAPI("demo", c.api)
		if c.ok && err != nil {
			t.Fatalf("%q 应该通过：%v", c.api, err)
		}
		if !c.ok && err == nil {
			t.Fatalf("%q 应该被拒", c.api)
		}
	}
}

// TestSurfaceWebCwdEscapes start.cwd 相对路径不能借 .. 或软链逃出插件目录。
func TestSurfaceWebCwdEscapes(t *testing.T) {
	dir := t.TempDir()
	real, err := filepath.EvalSymlinks(dir)
	if err != nil {
		t.Fatal(err)
	}
	if got, err := surfaceWebCwd(dir, ""); err != nil || got != real {
		t.Fatalf("空 cwd 应回插件目录（realpath）：%q want %q %v", got, real, err)
	}
	if _, err := surfaceWebCwd(dir, "../other"); err == nil {
		t.Fatal("../other 应被拒")
	}
	if _, err := surfaceWebCwd(dir, "app"); err == nil {
		t.Fatal("不存在的子目录应被拒")
	}
	if err := os.MkdirAll(filepath.Join(dir, "app"), 0o700); err != nil {
		t.Fatal(err)
	}
	if got, err := surfaceWebCwd(dir, "app"); err != nil || got != filepath.Join(real, "app") {
		t.Fatalf("子目录应通过：%q %v", got, err)
	}
	// 软链逃逸：<dir>/link → /tmp/elsewhere
	outside := t.TempDir()
	if err := os.Symlink(outside, filepath.Join(dir, "link")); err != nil {
		t.Skipf("建软链失败（可能无权限）：%v", err)
	}
	if _, err := surfaceWebCwd(dir, "link"); err == nil {
		t.Fatal("软链逃出插件目录应被拒")
	}
}

// ---- exposure：defer 到 codemode ----

// TestSurfaceToolExposureMapping manifest 的声明值 → 引擎档（codemode 关掉时退回 direct）。
func TestSurfaceToolExposureMapping(t *testing.T) {
	for _, c := range []struct {
		decl     string
		codemode bool
		want     tools.ToolExposure
	}{
		{"", true, tools.ExposureCodemode}, // 缺省 = codemode（插件工具默认只在 CodeMode）
		{"direct", true, tools.ExposureDirect},
		{"deferred", true, tools.ExposureDeferred},
		{"codemode", true, tools.ExposureCodemode},
		{"DEFERRED", true, tools.ExposureDeferred}, // 大小写不敏感
		{"deferred", false, tools.ExposureDirect},  // codemode 关了 → 藏起来就等于不可达
		{"codemode", false, tools.ExposureDirect},
		{"nonsense", true, tools.ExposureCodemode}, // 未知值退到默认档，不退化成 hidden
	} {
		got := surfaceToolExposure(surfaceToolDecl{Exposure: c.decl}, c.codemode)
		if got != c.want {
			t.Errorf("surfaceToolExposure(%q, codemode=%v) = %q，want %q", c.decl, c.codemode, got, c.want)
		}
	}
}

// TestSurfaceToolDeferredNotDeclared deferred 档：不进 ToolParams，但引擎里仍可解析
// （模型知道名字就能直呼；codemode 里 searchTools 也找得到）。
func TestSurfaceToolDeferredNotDeclared(t *testing.T) {
	m, _ := pluginManager(t)
	on := true
	m.surfaceToolsForced = &on
	// codemode 开关走真实读取路径（settings.json），不另造测试钩子 —— 这条用例要钉的
	// 就是「设置文件怎么写 → 工具在不在表里」。
	writeCodemodeEnabled(t, true)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"ok":true,"result":"ok"}`))
	}))
	defer srv.Close()

	visible := globalToolDecl("visible_one")
	visible["exposure"] = "direct" // 显式 direct 才能进模型工具表（缺省已是 codemode）
	deferred := globalToolDecl("hidden_one")
	deferred["exposure"] = "deferred"
	writeWebToolSurface(t, m, "lens", srv.URL, "/api/tool", []map[string]any{visible, deferred})

	eng := tools.NewToolEngine()
	m.registerGlobalSurfaceTools(eng, "sess-project")

	schemas, err := eng.ToolParams(context.Background())
	if err != nil {
		t.Fatalf("ToolParams: %v", err)
	}
	names := map[string]bool{}
	for _, s := range schemas {
		names[s.Name] = true
	}
	if !names["plugin__lens__visible_one"] {
		t.Fatalf("direct 档应进工具表：%v", names)
	}
	if names["plugin__lens__hidden_one"] {
		t.Fatalf("deferred 档不该出现在工具表里：%v", names)
	}
	// 但引擎里仍然可解析（codemode 派发与「知道名字直呼」都靠这一条）。
	tool, err := eng.GetTool(context.Background(), "plugin__lens__hidden_one")
	if err != nil {
		t.Fatalf("deferred 档工具应仍可解析：%v", err)
	}
	if text, err := tool.Call(context.Background(), "plugin__lens__hidden_one", `{}`); err != nil || text != "ok" {
		t.Fatalf("deferred 档应仍可执行：%q %v", text, err)
	}
	// namespace：deferred 工具靠它出现在 codemode 描述的一行能力提示里。
	ns := tools.NamespaceOf(tool)
	if ns == nil || ns.Name != "lens" {
		t.Fatalf("插件工具必须有 namespace=lens（renderServerHints 的分组键）：%+v", ns)
	}
	// kind=plugin 决定 codemode 描述里那句用词（否则插件被写成「Connected MCP servers」）。
	if ns.Kind != "plugin" {
		t.Fatalf("namespace.Kind = %q，want plugin", ns.Kind)
	}
}

// writeCodemodeEnabled 把 codemode 开关写进（临时 HOME 的）settings.json。
func writeCodemodeEnabled(t *testing.T, enabled bool) {
	t.Helper()
	path := homeCfgPath("settings.json")
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	body := `{"codemode":{"enabled":false}}`
	if enabled {
		body = `{"codemode":{"enabled":true}}`
	}
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
}

// TestSurfaceToolExposureValidation 非法 exposure 在安装期判死（不能写进去再猜）。
func TestSurfaceToolExposureValidation(t *testing.T) {
	mf := surfaceManifest{ID: "demo", Commands: []string{surfaceAgentToolResult}, Data: []string{surfaceToolCallEvent},
		Tools: []surfaceToolDecl{{Name: "x", Description: "d", Exposure: "hidden",
			Input: json.RawMessage(`{"type":"object","properties":{}}`)}}}
	err := validateSurfaceTools(mf)
	if err == nil || !strings.Contains(err.Error(), "exposure") {
		t.Fatalf("exposure=hidden 应被拒：%v", err)
	}
	mf.Tools[0].Exposure = "deferred"
	if err := validateSurfaceTools(mf); err != nil {
		t.Fatalf("deferred 应通过：%v", err)
	}
}
