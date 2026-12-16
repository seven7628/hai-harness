package mcp

// name_test.go —— 服务器名与工具名唯一性（2026-12）。
//
// 背景：引擎名是 "mcp__<server>__<tool>" 的裸拼接。server 名含 "__" 时
// (a__b, c) 与 (a, b__c) 会拼出同一个名字，引擎后写覆盖 → 某个工具静默消失。
// 规则：新配置禁 "__"（ValidateServerName），存量只告警（nameWarning）；即使存量
// 撞名，Manager.Tools 也要把冲突留在 ToolConflicts 里，而不是静默丢一个。

import (
	"context"
	"fmt"
	"strings"
	"testing"

	"github.com/mark3labs/mcp-go/client/transport"
	gomcp "github.com/mark3labs/mcp-go/mcp"
	"github.com/mark3labs/mcp-go/server"
)

func TestValidateServerName(t *testing.T) {
	valid := []string{
		"a", "srv", "my-server_1.2", "A9", strings.Repeat("a", 64),
	}
	for _, name := range valid {
		if err := ValidateServerName(name); err != nil {
			t.Errorf("ValidateServerName(%q) = %v，应为合法", name, err)
		}
	}
	invalid := map[string]string{
		"":                      "空",
		"a__b":                  "双下划线（分隔符）",
		"__a":                   "双下划线开头",
		"a b":                   "空格",
		"a/b":                   "斜杠",
		"-a":                    "连字符开头",
		".a":                    "点开头",
		"_a":                    "下划线开头",
		"服务器":                   "非 ASCII",
		strings.Repeat("a", 65): "超长",
	}
	for name, why := range invalid {
		if err := ValidateServerName(name); err == nil {
			t.Errorf("ValidateServerName(%q) 应拒绝（%s）", name, why)
		}
	}
	// 存量告警与校验同一口径：不合规名字非空，合规为空。
	if got := NameWarning("a__b"); got == "" {
		t.Error("NameWarning(a__b) 应为非空（存量配置要可见）")
	}
	if got := NameWarning("srv"); got != "" {
		t.Errorf("NameWarning(srv) = %q，want 空", got)
	}
}

// oneToolServer 一台只带一个指定名字工具的测试服务器。
func oneToolServer(tool string) *server.MCPServer {
	srv := server.NewMCPServer("test-"+tool, "1.0.0", server.WithToolCapabilities(true))
	srv.AddTool(gomcp.NewTool(tool, gomcp.WithDescription("test")),
		func(context.Context, gomcp.CallToolRequest) (*gomcp.CallToolResult, error) {
			return &gomcp.CallToolResult{Content: []gomcp.Content{gomcp.NewTextContent("ok")}}, nil
		})
	return srv
}

// TestManagerToolNameConflictsAreVisible：两台存量 server（名字含 "__"）拼出同一个
// 引擎名时，只保留先到者，并把冲突记进 ToolConflicts（mcp_list 可见）。
func TestManagerToolNameConflictsAreVisible(t *testing.T) {
	const cfgTag = "conflict-test"
	m := &Manager{servers: map[string]*Server{}}
	// 用 command 区分两台 server（transportFor 只拿得到 config）。
	m.transportFor = func(c ServerConfig) (transport.Interface, error) {
		switch c.Command {
		case "first":
			return transport.NewInProcessTransport(oneToolServer("b__c")), nil // server "a" → mcp__a__b__c
		case "second":
			return transport.NewInProcessTransport(oneToolServer("c")), nil // server "a__b" → mcp__a__b__c
		}
		return nil, fmt.Errorf("unexpected command %q (%s)", c.Command, cfgTag)
	}
	m.SetConfig(map[string]ServerConfig{
		"a":    {Type: "stdio", Command: "first"},
		"a__b": {Type: "stdio", Command: "second"},
	})

	got := m.Tools(context.Background())
	if len(got) != 1 {
		t.Fatalf("Tools() = %d（%v），撞名应只保留一个", len(got), names(got))
	}
	if got[0].Name() != "mcp__a__b__c" {
		t.Fatalf("保留的工具 = %q", got[0].Name())
	}
	conflicts := m.ToolConflicts()
	if len(conflicts) != 1 {
		t.Fatalf("ToolConflicts() = %+v，want 1 条", conflicts)
	}
	if conflicts[0].Name != "mcp__a__b__c" || conflicts[0].KeptServer != "a" || conflicts[0].DroppedServer != "a__b" {
		t.Fatalf("冲突记录 = %+v（服务器顺序按名字排序：a 先到）", conflicts[0])
	}
	// 状态里存量名字必须可见（mcp_list 的 name_warning 来源）。
	var warned bool
	for _, st := range m.Status() {
		if st.Name == "a__b" && st.NameWarning != "" {
			warned = true
		}
	}
	if !warned {
		t.Fatal("a__b 的 Status().NameWarning 为空（存量名字不可见）")
	}
}
