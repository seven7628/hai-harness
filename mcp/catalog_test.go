package mcp

import (
	"context"
	"reflect"
	"testing"
)

// TestServerToolNames 单台服务器的工具名清单（/mcp:<server> 引用要拿它给模型一个抓手）。
//
// 钉三件事：
//  1. 名字是**引擎名** mcp__<server>__<tool>（不是裸 tool 名 —— 模型直呼时用的就是这个）；
//  2. 只列**这一台**：多服务器在册时另一台的工具绝不能混进来（混进来等于把 A 的能力
//     说成 B 的，模型据此直呼另一台的工具还以为是这一台的）；
//  3. 排序稳定（提示文本每轮都进请求，顺序抖动会击穿 provider 前缀缓存）。
func TestServerToolNames(t *testing.T) {
	m := newTestManager(map[string]ServerConfig{
		"srv":   {Type: "stdio", Command: "npx", Args: []string{"-y", "@x/y"}},
		"other": {Type: "stdio", Command: "npx", Args: []string{"-y", "@x/z"}},
	})
	got := m.ServerToolNames(context.Background(), "srv")
	want := []string{"mcp__srv__add", "mcp__srv__boom", "mcp__srv__echo"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("ServerToolNames(srv) = %v, want %v", got, want)
	}
	// 不存在的服务器：nil（调用方按「名字未知」渲染，不以此判定服务器不存在）
	if names := m.ServerToolNames(context.Background(), "nope"); names != nil {
		t.Errorf("不存在的服务器应返回 nil，实际 %v", names)
	}
	// 禁用服务器不建连、不列名（与 Tools() 的启用过滤同口径）
	m2 := newTestManager(map[string]ServerConfig{
		"off": {Type: "stdio", Command: "npx", Enabled: boolPtr(false)},
	})
	if names := m2.ServerToolNames(context.Background(), "off"); names != nil {
		t.Errorf("禁用服务器应返回 nil，实际 %v", names)
	}
}

func boolPtr(b bool) *bool { return &b }
