package codemode

// render_ui_outer_test.go：render_ui 必须是「声明给模型、脚本不可达」的外侧工具
// （2026-12 复核 B2 的棘轮）。
//
// 为什么这条要单独钉住：块树的上屏通道是 `render_ui` 的 **tool_use 事件**，而脚本里的
// 嵌套调用**刻意不发工具事件**（`tools.ExecuteOne` 的注释、`desktop/app/src/lib/
// codemodeBatch.ts`）。一旦 render_ui 变成可编排档：
//
//	模型写 codemode 脚本 → tools.render_ui(...) → 校验通过、回 "rendered N blocks"
//	→ 模型以为画了 → 读者屏幕上什么都没有。
//
// 与 ask_user 同类（HITL / 宿主交互），落点只能在外侧。本文件用**真工具**（不是 stub）
// 证明三件事：目录里没有它、脚本侧拿不到它、脚本里直呼它得到的是**指路错误**而不是
// 含糊的 unknown tool。

import (
	"strings"
	"testing"

	"github.com/seven7628/hai-harness/tools"
	renderui "github.com/seven7628/hai-harness/tools/render_ui"
)

func TestRenderUIIsOuterNotScriptable(t *testing.T) {
	t.Parallel()
	rt := renderui.NewTool()

	// 1) 档位：声明给模型 + 脚本不可达。
	if got := tools.ToolExposureOf(rt); got != tools.ExposureModelOnly {
		t.Fatalf("render_ui 暴露档位 = %q, want %q", got, tools.ExposureModelOnly)
	}
	if !tools.DeclaredToModel(rt) {
		t.Fatal("render_ui 必须声明给模型")
	}
	if tools.CallableFromScript(rt) {
		t.Fatal("render_ui 不得可被脚本编排（嵌套调用不发工具事件 ⇒ 块树永远不上屏）")
	}

	// 2) 真实目录：only 模式下它在外侧名单，脚本目录里**没有**它。
	tool := New(Options{
		Tools: func() []tools.Tool {
			return []tools.Tool{rt, newTierStub("read_file", tools.ExposureDirect)}
		},
		Mode:       func() Mode { return ModeOnly },
		OuterTools: []string{"render_ui"},
	})
	snap := tool.snapshot()
	cat, err := tool.catalog()
	if err != nil {
		t.Fatalf("catalog: %v", err)
	}
	if strings.Join(cat.DirectOnly, ",") != "render_ui" {
		t.Fatalf("DirectOnly = %v, want [render_ui]（外侧工具的唯一记号）", cat.DirectOnly)
	}
	if _, ok := cat.Names["render_ui"]; ok {
		t.Fatal("render_ui 进了 Names（脚本会调到它，块树不上屏）")
	}
	if _, ok := cat.RawNames["render_ui"]; ok {
		t.Fatal("render_ui 进了 RawNames（双键调用会调到它）")
	}
	if strings.Contains(cat.Description, "render_ui(") {
		t.Fatal("render_ui 出现在脚本目录正文里（模型会以为脚本能画界面）")
	}

	// 3) 脚本里直呼：必须是**指路**错误（「直接调它，别包进脚本」），不是 unknown tool。
	b := &bridge{cat: cat, byRaw: snap.byRaw, ns: snap.ns}
	_, err = b.resolve("render_ui")
	if err == nil {
		t.Fatal("脚本里 resolve(\"render_ui\") 居然成功了")
	}
	if !strings.Contains(err.Error(), "declared directly in this session") {
		t.Fatalf("脚本里调 render_ui 的错误不是指路错误（模型会反复试 name）：%v", err)
	}
	if !strings.Contains(err.Error(), "call it as a normal tool") {
		t.Fatalf("指路错误没有给出「直接调」的出口：%v", err)
	}
	t.Logf("direct-only: catalog=[%s]", strings.Join(cat.DirectOnly, ","))
	t.Logf("脚本内 tools.render_ui(...) → %v", err)
	// 反向：可编排档照旧可解析（否则这条测试会因为「全都不可解析」而假绿）。
	if raw, err := b.resolve("read_file"); err != nil || raw != "read_file" {
		t.Fatalf("read_file resolve = (%q, %v)，可编排档必须照旧可取（对照）", raw, err)
	}
}
