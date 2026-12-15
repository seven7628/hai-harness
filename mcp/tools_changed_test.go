package mcp

// tools_changed_test.go —— 运行时工具清单刷新（2026-12）。
//
// 三条路径：
//  ① server 主动发 notifications/tools/list_changed → 同一连接上重拉 + 通知宿主（重建 loop）；
//  ② 不发通知的 server → TTL / 显式 RefreshAllTools 兜底；
//  ③ 摘要稳定：同一工具集两次计算相同，只改 annotation（readOnly）也算变化。

import (
	"context"
	"testing"
	"time"

	"github.com/mark3labs/mcp-go/client/transport"
	gomcp "github.com/mark3labs/mcp-go/mcp"
	"github.com/mark3labs/mcp-go/server"
)

func newManagerWithServer(srv *server.MCPServer, cfg map[string]ServerConfig) *Manager {
	m := &Manager{servers: map[string]*Server{}}
	m.transportFor = func(ServerConfig) (transport.Interface, error) {
		return transport.NewInProcessTransport(srv), nil
	}
	m.SetConfig(cfg)
	return m
}

// TestToolsListChangedRefreshesAndNotifies：server 运行中新增工具 → 客户端收到
// list_changed → 重拉清单（不重连）→ 回调宿主，下一次 Tools() 就能看到新工具。
func TestToolsListChangedRefreshesAndNotifies(t *testing.T) {
	srv := newTestMCPServer()
	m := newManagerWithServer(srv, map[string]ServerConfig{
		"srv": {Type: "stdio", Command: "npx"},
	})
	ctx := context.Background()
	if got := m.Tools(ctx); len(got) != 3 {
		t.Fatalf("初始工具数 = %d，want 3", len(got))
	}
	before := m.Status()[0].ToolsDigest
	if before == "" {
		t.Fatal("Status().ToolsDigest 为空（观测字段没接线）")
	}

	changed := make(chan string, 4)
	m.SetToolsChangedHook(func(server string) { changed <- server })

	srv.AddTool(gomcp.NewTool("late", gomcp.WithDescription("运行中新增")),
		func(context.Context, gomcp.CallToolRequest) (*gomcp.CallToolResult, error) {
			return &gomcp.CallToolResult{Content: []gomcp.Content{gomcp.NewTextContent("late ok")}}, nil
		})

	select {
	case name := <-changed:
		if name != "srv" {
			t.Fatalf("回调 server = %q，want srv", name)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("list_changed 后 5s 内没有触发宿主回调")
	}

	got := m.Tools(ctx)
	if len(got) != 4 {
		t.Fatalf("list_changed 后工具数 = %d（%v），新工具没进缓存", len(got), names(got))
	}
	after := m.Status()[0].ToolsDigest
	if after == before {
		t.Fatalf("工具清单变了但 ToolsDigest 没变（%s）", after)
	}
}

// TestRefreshAllToolsPicksUpChangesWithoutNotification：server 不声明 listChanged 时
// 客户端收不到通知，RefreshAllTools（mcp_reload force）必须在同一连接上重拉。
func TestRefreshAllToolsPicksUpChangesWithoutNotification(t *testing.T) {
	// listChanged=false：AddTool 不发通知（模拟大多数只读 server）。
	srv := server.NewMCPServer("quiet", "1.0.0", server.WithToolCapabilities(false))
	srv.AddTool(gomcp.NewTool("echo", gomcp.WithDescription("v1")),
		func(context.Context, gomcp.CallToolRequest) (*gomcp.CallToolResult, error) {
			return &gomcp.CallToolResult{Content: []gomcp.Content{gomcp.NewTextContent("ok")}}, nil
		})
	m := newManagerWithServer(srv, map[string]ServerConfig{
		"quiet": {Type: "stdio", Command: "npx"},
	})
	ctx := context.Background()
	if got := m.Tools(ctx); len(got) != 1 {
		t.Fatalf("初始工具数 = %d，want 1", len(got))
	}

	srv.AddTool(gomcp.NewTool("late", gomcp.WithDescription("v2")),
		func(context.Context, gomcp.CallToolRequest) (*gomcp.CallToolResult, error) {
			return &gomcp.CallToolResult{Content: []gomcp.Content{gomcp.NewTextContent("ok")}}, nil
		})
	// 没有通知：缓存仍是 1 个（TTL 未到，不自动重拉）。
	if got := m.Tools(ctx); len(got) != 1 {
		t.Fatalf("未到 TTL 且无通知时工具数 = %d，want 1（不该每次调用都重拉）", len(got))
	}
	if n := m.RefreshAllTools(ctx); n != 1 {
		t.Fatalf("RefreshAllTools 刷新数 = %d，want 1", n)
	}
	if got := m.Tools(ctx); len(got) != 2 {
		t.Fatalf("force 刷新后工具数 = %d（%v），want 2", len(got), names(got))
	}
}

// TestStaleTTLRefreshesInBackground：超过 TTL 的清单在**后台**重拉（不阻塞 Tools），
// 摘要变化后走 onToolsChanged —— 这正是「不发 list_changed 的 server」的兜底路径。
func TestStaleTTLRefreshesInBackground(t *testing.T) {
	srv := server.NewMCPServer("quiet", "1.0.0", server.WithToolCapabilities(false))
	srv.AddTool(gomcp.NewTool("echo", gomcp.WithDescription("v1")),
		func(context.Context, gomcp.CallToolRequest) (*gomcp.CallToolResult, error) {
			return &gomcp.CallToolResult{Content: []gomcp.Content{gomcp.NewTextContent("ok")}}, nil
		})
	m := newManagerWithServer(srv, map[string]ServerConfig{
		"quiet": {Type: "stdio", Command: "npx"},
	})
	ctx := context.Background()
	m.Tools(ctx) // 建连 + 首次清单

	srv.AddTool(gomcp.NewTool("late", gomcp.WithDescription("v2")),
		func(context.Context, gomcp.CallToolRequest) (*gomcp.CallToolResult, error) {
			return &gomcp.CallToolResult{Content: []gomcp.Content{gomcp.NewTextContent("ok")}}, nil
		})
	changed := make(chan string, 1)
	m.SetToolsChangedHook(func(server string) { changed <- server })
	// 把 lastListAt 拨回 TTL 之前（同包测试直接改内部状态，避免真等 60s）。
	m.mu.Lock()
	s := m.servers["quiet"]
	m.mu.Unlock()
	if s == nil {
		t.Fatal("缺少 quiet server")
	}
	s.mu.Lock()
	s.lastListAt = time.Now().Add(-2 * mcpToolListTTL)
	s.mu.Unlock()

	if got := m.Tools(ctx); len(got) != 1 {
		t.Fatalf("后台刷新不应阻塞本次装配：工具数 = %d，want 1（旧表）", len(got))
	}
	select {
	case <-changed:
	case <-time.After(5 * time.Second):
		t.Fatal("TTL 后台刷新后 5s 内没有触发宿主回调")
	}
	if got := m.Tools(ctx); len(got) != 2 {
		t.Fatalf("后台刷新后工具数 = %d（%v），want 2", len(got), names(got))
	}
}

func TestDigestToolsStableAndSensitive(t *testing.T) {
	base := []Tool{
		{name: "b", description: "B", schema: map[string]any{"type": "object"}},
		{name: "a", description: "A", schema: map[string]any{"type": "object"}},
	}
	clone := []Tool{
		{name: "a", description: "A", schema: map[string]any{"type": "object"}},
		{name: "b", description: "B", schema: map[string]any{"type": "object"}},
	}
	if digestTools(base) != digestTools(clone) {
		t.Fatal("工具顺序不同但内容相同，摘要应稳定")
	}
	// readOnly 只改 annotation 不改 schema：工具面同样变了（审批/并行桶不同）。
	changed := append([]Tool(nil), clone...)
	changed[0].readOnly = true
	if digestTools(changed) == digestTools(clone) {
		t.Fatal("readOnly 变化未反映到摘要")
	}
}
