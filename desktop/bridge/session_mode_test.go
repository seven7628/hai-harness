package main

// session_mode_test.go —— 「模式约束必须与 UI 芯片实时对齐」这条不变式的回归用例。
//
// 背景（2026-12 用户报障）：UI 显示「完全访问」，但桥里那个会话还是默认 auto ——
// 前端在会话**未物化**时发的 switch_mode 被 `session not found` 丢弃，回执又被前端忽略。
// 于是命令照旧进 Seatbelt：`ls ~/.go-code` 被拒 → 放行门等审批 → 工具行「运行中」，
// 120s 后被摘离成后台任务。用户看到的是「一个 3ms 的 ls 跑了好几十秒」。
//
// 四条不变量分别钉住：
//  1. 未知/空模式**不能**静默退化成 normal 语义（Approve=nil：审批全免 + 沙箱照旧）；
//  2. 未物化会话的模式/强度选择必须是物化时的初值（该会话的第一条命令就按它执行）；
//  3. 会话被淘汰重建后，模式仍是用户选的那个（否则「完全访问」会在某个时刻悄悄失效）；
//  4. 沙箱后端每次 Run 按会话模式重选：full-access 直通（`~/.go-code` 可读），其余仍拦截。

import (
	"context"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/seven7628/hai-harness/sandbox"
)

// lastResponse 取最近一条 command_response（ok/error/code 供断言）。
func lastResponse(t *testing.T, buf *syncBuf) map[string]any {
	t.Helper()
	lines := readLines(buf)
	for i := len(lines) - 1; i >= 0; i-- {
		if lines[i]["event_type"] == "command_response" {
			return lines[i]
		}
	}
	t.Fatal("没有 command_response")
	return nil
}

// TestSwitchModeRejectsUnknownMode 未知/空模式必须报错，且不能把会话带进 normal 语义。
func TestSwitchModeRejectsUnknownMode(t *testing.T) {
	m, buf := testManager(t)
	ws := t.TempDir()
	sid := newSessionID(t, m, buf, ws)

	for _, bad := range []string{"", "normal", "full_access", "bypassPermissions"} {
		m.dispatch(cmd(0, "switch_mode", map[string]any{"workspace": ws, "session_id": sid, "mode": bad}))
		resp := lastResponse(t, buf)
		if resp["ok"] == true {
			t.Fatalf("mode=%q 应被拒绝，实际成功: %v", bad, resp)
		}
		if resp["code"] != "invalid_mode" {
			t.Fatalf("mode=%q 错误码 = %v，期望 invalid_mode", bad, resp["code"])
		}
	}
	// 会话仍停在默认 auto：不能因为一次非法切换变成"审批全免 + 沙箱照旧"。
	bs := m.get(ws, sid)
	if bs == nil {
		t.Fatal("会话不该消失")
	}
	if got := modeName(bs.mode); got != "auto" {
		t.Fatalf("非法模式后会话模式 = %q，期望 auto", got)
	}
}

// TestSwitchModeBeforeMaterializationIsInitialValue 冷会话（桥里还没有）拨模式芯片：
// 不物化、不报错，且**物化时就是初值** —— 该会话的第一条命令就按新模式执行。
func TestSwitchModeBeforeMaterializationIsInitialValue(t *testing.T) {
	m, buf := testManager(t)
	ws := t.TempDir()
	const cold = "s-1790000000000000000-9"

	m.dispatch(cmd(0, "switch_mode", map[string]any{"workspace": ws, "session_id": cold, "mode": "full-access"}))
	if resp := lastResponse(t, buf); resp["ok"] != true {
		t.Fatalf("未物化会话的 switch_mode 应成功（记为会话初值），实际: %v", resp)
	}
	if m.get(ws, cold) != nil {
		t.Fatal("switch_mode 不应仅为记录偏好而物化会话（那是冷启动成本）")
	}

	m.dispatch(cmd(1, "new_session", map[string]any{"workspace": ws, "id": cold}))
	bs := m.get(ws, cold)
	if bs == nil {
		t.Fatal("new_session 未创建会话")
	}
	if got := modeName(bs.mode); got != "full-access" {
		t.Fatalf("物化后会话模式 = %q，期望 full-access", got)
	}
}

// TestSwitchEffortBeforeMaterializationIsInitialValue 强度同理（未物化 → 物化初值）。
func TestSwitchEffortBeforeMaterializationIsInitialValue(t *testing.T) {
	m, buf := testManager(t)
	ws := t.TempDir()
	const cold = "s-1790000000000000000-8"

	m.dispatch(cmd(0, "switch_effort", map[string]any{"workspace": ws, "session_id": cold, "effort": "high"}))
	if resp := lastResponse(t, buf); resp["ok"] != true {
		t.Fatalf("未物化会话的 switch_effort 应成功，实际: %v", resp)
	}
	m.dispatch(cmd(1, "new_session", map[string]any{"workspace": ws, "id": cold}))
	bs := m.get(ws, cold)
	if bs == nil {
		t.Fatal("new_session 未创建会话")
	}
	if bs.effort != "high" {
		t.Fatalf("物化后 effort = %q，期望 high", bs.effort)
	}
}

// TestModeSurvivesSessionEviction 会话被淘汰（执行器回收）后重建，模式不能退回 auto：
// 否则「完全访问」会在某个时刻悄悄失效，又变回"命令进沙箱 + 等审批"。
func TestModeSurvivesSessionEviction(t *testing.T) {
	m, buf := testManager(t)
	ws := t.TempDir()
	sid := newSessionID(t, m, buf, ws)
	m.dispatch(cmd(0, "switch_mode", map[string]any{"workspace": ws, "session_id": sid, "mode": "full-access"}))
	bs := m.get(ws, sid)
	if bs == nil {
		t.Fatal("会话未创建")
	}
	if got := modeName(bs.mode); got != "full-access" {
		t.Fatalf("切换后会话模式 = %q", got)
	}
	// 模拟执行器淘汰：会话从 runtime 表里消失（磁盘记录仍在），随后被重新物化。
	wr := m.runtime(ws)
	wr.mu.Lock()
	old := wr.sessions[sid]
	delete(wr.sessions, sid)
	wr.mu.Unlock()
	if old != nil {
		stopSession(old)
	}
	m.dispatch(cmd(1, "new_session", map[string]any{"workspace": ws, "id": sid}))
	rebuilt := m.get(ws, sid)
	if rebuilt == nil {
		t.Fatal("重建失败")
	}
	if got := modeName(rebuilt.mode); got != "full-access" {
		t.Fatalf("重建后模式 = %q，期望仍是 full-access", got)
	}
}

// TestExecSandboxFollowsSessionMode 沙箱后端每次 Run 按会话模式重选 —— 这是「完全访问」
// 真的不进沙箱（`~/.go-code` 因而可读）的唯一证据，也是用户报障的核心。
// 真跑 sandbox-exec，故仅在 macOS 且有后端时执行。
func TestExecSandboxFollowsSessionMode(t *testing.T) {
	if runtime.GOOS != "darwin" {
		t.Skip("Seatbelt 专有：Linux 走 bubblewrap，验收见 sandbox/bwrap_linux_test.go")
	}
	if !sandbox.Available() {
		t.Skip("sandbox-exec 不可用")
	}
	m, buf := testManager(t) // HOME 已隔离到临时目录
	ws := t.TempDir()
	home, err := os.UserHomeDir()
	if err != nil {
		t.Fatal(err)
	}
	// ~/.go-code：2026-12 决策后目录整体开放，只剩密钥文件受保护 —— 正好用同一对
	// 路径把「模式真的换了后端」和「密钥保护没被模式改动」两件事一起钉住。
	cfgDir := filepath.Join(home, ".go-code")
	if err := os.MkdirAll(cfgDir, 0o700); err != nil {
		t.Fatal(err)
	}
	secret := filepath.Join(cfgDir, "keys.json")
	if err := os.WriteFile(secret, []byte(`{"k":"SECRET"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	sid := newSessionID(t, m, buf, ws)
	sb := m.execSandbox(ws, sid, profiles["code"], nil, nil) // gate=nil：拦截只注释，不等审批
	if sb == nil {
		t.Skip("沙箱后端未启用（降级 NoSandbox）")
	}

	// 默认 auto：进沙箱 —— 目录可读，密钥文件读不到。
	// （Cwd 必须显式给工作区：否则 shell 在沙箱里连 getcwd 都失败，报的是 EPERM
	//   而与本用例要验证的路径策略无关。）
	out, _ := sb.Run(context.Background(), sandbox.ExecSpec{Command: "ls -d " + cfgDir, Cwd: ws})
	if sandbox.IsSeatbeltBlocked(out) {
		t.Fatalf("auto 模式下 ~/.go-code 已整体开放，不该再被拦: %q", out)
	}
	out, _ = sb.Run(context.Background(), sandbox.ExecSpec{Command: "cat " + secret, Cwd: ws})
	if !sandbox.IsSeatbeltBlocked(out) || strings.Contains(out, "SECRET") {
		t.Fatalf("auto 模式下密钥文件必须仍被拦，实际输出: %q", out)
	}

	// full-access：直通（不再有沙箱），命令能读到 `~/.go-code` 里的一切；
	// 注意文件工具侧的密钥保护不受模式影响（见 tools/builtin 的用例），这里只证明
	// 「完全访问 = 沙箱整体直通」这条语义。
	m.dispatch(cmd(0, "switch_mode", map[string]any{"workspace": ws, "session_id": sid, "mode": "full-access"}))
	out, err = sb.Run(context.Background(), sandbox.ExecSpec{Command: "ls -d " + cfgDir, Cwd: ws})
	if sandbox.IsSeatbeltBlocked(out) || err != nil {
		t.Fatalf("full-access 模式不应再被沙箱拦截，实际输出: %q err=%v", out, err)
	}
	if !strings.Contains(out, cfgDir) {
		t.Fatalf("full-access 下应能列出 %s，实际输出: %q", cfgDir, out)
	}
}
