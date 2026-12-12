package mcp

// 2026-12 现场：远端 MCP 回 401 + `{"message":"MCP token 已被撤销"}`，而客户端只显示
// `transport error: authorization required` —— 用户以为「请求头没生效」，实际上头已经
// 送出、是 token 本身被撤销了。这组测试钉住「服务端说的是什么，就原样告诉用户」。
//
// 同时钉住安全边界：错误里只出现请求头**名字**，绝不出现值。

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestHTTP401BodySurfacesInConnectError(t *testing.T) {
	// 客户端拿的是一枚**已被撤销**的 token；服务端只认另一枚（模拟“头送到了、token 无效”）。
	secret := "Bearer revoked-token"
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer good-token" {
			w.Header().Set("Content-Type", "application/json; charset=utf-8")
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = io.WriteString(w, `{"message":"MCP token 已被撤销"}`)
			return
		}
		w.WriteHeader(http.StatusOK)
	}))
	defer ts.Close()

	m := NewManager(map[string]ServerConfig{
		"ai-deployment": {
			Type:    "http",
			URL:     ts.URL + "/mcp",
			Headers: map[string]string{"Authorization": secret},
		},
	})
	defer m.Close()

	if tools := m.Tools(context.Background()); len(tools) != 0 {
		t.Fatalf("401 不该拿到工具（got %d）", len(tools))
	}
	st := m.Status()
	if len(st) != 1 || st[0].State != "error" {
		t.Fatalf("状态应为 error: %+v", st)
	}
	errText := st[0].Error
	for _, want := range []string{"401", "MCP token 已被撤销", "Authorization"} {
		if !strings.Contains(errText, want) {
			t.Fatalf("连接错误缺少 %q：%s", want, errText)
		}
	}
	if strings.Contains(errText, "revoked-token") {
		t.Fatalf("错误里回显了请求头的值（泄密）：%s", errText)
	}
}

func TestHTTP401WithoutHeadersSaysWhatWasSent(t *testing.T) {
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusUnauthorized)
		_, _ = io.WriteString(w, `{"error":{"message":"未登录"}}`)
	}))
	defer ts.Close()

	m := NewManager(map[string]ServerConfig{
		"plain": {Type: "http", URL: ts.URL + "/mcp"},
	})
	defer m.Close()

	_ = m.Tools(context.Background())
	st := m.Status()
	if len(st) != 1 {
		t.Fatalf("状态条数 = %d", len(st))
	}
	errText := st[0].Error
	for _, want := range []string{"401", "未登录", "未附带任何请求头"} {
		if !strings.Contains(errText, want) {
			t.Fatalf("连接错误缺少 %q：%s", want, errText)
		}
	}
}

func TestHumanizeErrorBody(t *testing.T) {
	cases := []struct{ raw, want string }{
		{`{"message":"MCP token 已被撤销"}`, "MCP token 已被撤销"},
		{`{"error":{"message":"未登录"}}`, "未登录"},
		{`{"error":"rate limited","request_id":"x"}`, "rate limited"},
		{`{"detail":"quota exceeded"}`, "quota exceeded"},
		{"  gateway\nrejected  ", "gateway rejected"},
		{"", ""},
		{`{"unrelated":1}`, `{"unrelated":1}`},
	}
	for _, c := range cases {
		if got := humanizeErrorBody(c.raw); got != c.want {
			t.Errorf("humanizeErrorBody(%q) = %q, want %q", c.raw, got, c.want)
		}
	}
	long := strings.Repeat("错", 260)
	if got := []rune(humanizeErrorBody(long)); len(got) != 201 || got[200] != '…' {
		t.Errorf("超长响应体应裁到 200 字 + 省略号，got %d", len(got))
	}
}
