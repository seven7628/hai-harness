package main

// platform_adopt_test.go —— P0：「owner 投不进去时，为产物开一个专属会话」的 bridge 侧契约。
//
// platform/adopt_test.go 钉住协议（应答带 session → daemon handover）；这里钉住 bridge
// 真的开出了能用的会话：
//   · 会话的运行时是 runtimeArtifact（cwd = 产物根、storeDir 在 platform/sessions/<id>）；
//   · registry 里有绑定（进程重启后 ResumeArtifactSession 能找回来）；
//   · 同一个产物反复唤醒只开一次（不刷会话）；
//   · 开出来的会话能真的收下这条 wake。

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/seven7628/hai-harness/platform"
)

// seedArtifactRecord 在平台 home 里落一份产物 record（daemon 的 artifacts/<id>.json 形状）。
func seedArtifactRecord(t *testing.T, home, id, root, title string) {
	t.Helper()
	dir := filepath.Join(home, "artifacts")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatalf("mkdir artifacts: %v", err)
	}
	rec := map[string]any{
		"id": id, "type": "slides", "title": title, "root": root,
		"owner": map[string]any{"harness": "hai-harness", "session": "s-owner-gone", "workspace": "/tmp/old-ws"},
	}
	raw, _ := json.Marshal(rec)
	if err := os.WriteFile(filepath.Join(dir, id+".json"), raw, 0o600); err != nil {
		t.Fatalf("write record: %v", err)
	}
}

func TestAdoptArtifactSessionCreatesBoundSession(t *testing.T) {
	m, _ := testManager(t)
	w := newPlatformTestWire(t, m)
	platformSessionRootProvider = func(sid string) string {
		w.mu.Lock()
		defer w.mu.Unlock()
		return w.sessionRoots[sid]
	}
	t.Cleanup(func() { platformSessionRootProvider = nil })
	root := t.TempDir()
	seedArtifactRecord(t, w.home, "art_adopt01", root, "Q4 路演")

	h, err := m.AdoptArtifactSession(context.Background(), "art_adopt01", "s-owner-gone", "Q4 路演")
	if err != nil {
		t.Fatalf("AdoptArtifactSession: %v", err)
	}
	if h.ID == "" {
		t.Fatal("adopted session has no id")
	}
	if h.CWD != root {
		t.Fatalf("cwd = %q, want the artifact root %q（产物会话在自己的根上干活）", h.CWD, root)
	}
	if bs := m.platformSessionByID(h.ID); bs == nil {
		t.Fatal("adopted session is not assembled（没有装配就没有 run loop，wake 进去也没人跑）")
	}
	it, ok := w.registry.ByArtifact("art_adopt01")
	if !ok || it.SessionID != h.ID {
		t.Fatalf("registry binding = %+v, want sessionId %q（不绑定，重启后 Resume 找不回来）", it, h.ID)
	}
	if got := platformSessionRoot(h.ID); got != root {
		t.Fatalf("platformSessionRoot = %q, want %q（沙箱/写入上报靠它）", got, root)
	}

	// 开出来的会话必须能收下这条 wake（否则 handover 之后照样丢）。
	turn := platform.UserTurn{Text: "[Open Artifact] Q4 路演 · wake\n\n```text\n把封面字改大\n```", Owner: true}
	if err := m.deliverPlatformTurn(context.Background(), h, turn); err != nil {
		t.Fatalf("deliverPlatformTurn: %v", err)
	}
	bs := m.platformSessionByID(h.ID)
	if hist := bs.s.History(); len(hist) == 0 {
		t.Fatal("wake did not land in the adopted session")
	}
}

func TestAdoptArtifactSessionReusesTheBinding(t *testing.T) {
	m, _ := testManager(t)
	w := newPlatformTestWire(t, m)
	root := t.TempDir()
	seedArtifactRecord(t, w.home, "art_adopt02", root, "重复唤醒")

	first, err := m.AdoptArtifactSession(context.Background(), "art_adopt02", "s-owner-gone", "重复唤醒")
	if err != nil {
		t.Fatalf("first adopt: %v", err)
	}
	second, err := m.AdoptArtifactSession(context.Background(), "art_adopt02", "s-owner-gone", "重复唤醒")
	if err != nil {
		t.Fatalf("second adopt: %v", err)
	}
	if second.ID != first.ID {
		t.Fatalf("second adopt created a new session %q (first %q) —— 每个产物只应有一个专属会话", second.ID, first.ID)
	}
}

// 没有 root 的 record 开不出会话：必须报错（而不是造一个 cwd 不存在的会话）。
func TestAdoptArtifactSessionRejectsRecordWithoutRoot(t *testing.T) {
	m, _ := testManager(t)
	w := newPlatformTestWire(t, m)
	seedArtifactRecord(t, w.home, "art_adopt03", "", "没有根")
	if _, err := m.AdoptArtifactSession(context.Background(), "art_adopt03", "s-owner-gone", "没有根"); err == nil {
		t.Fatal("record 没有 root 时必须报错")
	}
}

// platform_session_pick：把「这个产物的对话放哪」做成显式选择（P1）。
func TestPlatformSessionPickArtifactModeClaimsAnArtifactSession(t *testing.T) {
	m, buf := testManager(t)
	w := newPlatformTestWire(t, m)
	root := t.TempDir()
	seedArtifactRecord(t, w.home, "art_pick01", root, "选会话")

	m.dispatch(cmd(71, string(cmdPlatformSessionPick), map[string]any{"artifact_id": "art_pick01", "mode": "artifact"}))
	resp := firstCommandResponse(readLines(buf))
	if resp == nil || resp["ok"] != true {
		t.Fatalf("platform_session_pick(artifact) = %v", resp)
	}
	data, _ := resp["data"].(map[string]any)
	sid, _ := data["session_id"].(string)
	if sid == "" {
		t.Fatalf("session_id 为空: %v", data)
	}
	if bs := m.platformSessionByID(sid); bs == nil {
		t.Fatalf("会话没有装配: %s", sid)
	}
	it, ok := w.registry.ByArtifact("art_pick01")
	if !ok || it.SessionID != sid {
		t.Fatalf("registry binding = %+v, want %s", it, sid)
	}
}

// 没有产出会话的产物：「回到产出它的会话」必须说清楚做不到，而不是静默成功。
func TestPlatformSessionPickOwnerModeWithoutOwner(t *testing.T) {
	m, buf := testManager(t)
	w := newPlatformTestWire(t, m)
	root := t.TempDir()
	dir := filepath.Join(w.home, "artifacts")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	raw, _ := json.Marshal(map[string]any{"id": "art_pick02", "type": "slides", "title": "无主", "root": root})
	if err := os.WriteFile(filepath.Join(dir, "art_pick02.json"), raw, 0o600); err != nil {
		t.Fatal(err)
	}

	m.dispatch(cmd(72, string(cmdPlatformSessionPick), map[string]any{"artifact_id": "art_pick02", "mode": "owner"}))
	resp := firstCommandResponse(readLines(buf))
	if resp == nil || resp["ok"] == true {
		t.Fatalf("没有 owner 时必须失败: %v", resp)
	}
	if code, _ := resp["code"].(string); code != string(platform.CodeNotFound) {
		t.Fatalf("code = %q, want %q", code, platform.CodeNotFound)
	}
}

// 有产出会话时：owner 模式回到它（并把它冷恢复到内存）。
func TestPlatformSessionPickOwnerModeResumesProjectSession(t *testing.T) {
	m, buf := testManager(t)
	w := newPlatformTestWire(t, m)
	wsPath := t.TempDir()
	ws := m.runtime(wsPath)
	bs, err := m.createIn(ws, "s-pick-owner", "", sessionOpts{})
	if err != nil {
		t.Fatalf("createIn: %v", err)
	}
	root := t.TempDir()
	seedArtifactRecord(t, w.home, "art_pick03", root, "有主")
	// 把 record 的 owner 指到刚建的项目会话。
	recPath := filepath.Join(w.home, "artifacts", "art_pick03.json")
	raw, _ := os.ReadFile(recPath)
	var rec map[string]any
	if err := json.Unmarshal(raw, &rec); err != nil {
		t.Fatal(err)
	}
	rec["owner"] = map[string]any{"harness": "hai-harness", "session": bs.id, "workspace": wsPath}
	out, _ := json.Marshal(rec)
	if err := os.WriteFile(recPath, out, 0o600); err != nil {
		t.Fatal(err)
	}

	m.dispatch(cmd(73, string(cmdPlatformSessionPick), map[string]any{"artifact_id": "art_pick03", "mode": "owner"}))
	resp := firstCommandResponse(readLines(buf))
	if resp == nil || resp["ok"] != true {
		t.Fatalf("platform_session_pick(owner) = %v", resp)
	}
	data, _ := resp["data"].(map[string]any)
	if sid, _ := data["session_id"].(string); sid != bs.id {
		t.Fatalf("session_id = %v, want %s", data["session_id"], bs.id)
	}
}

// 产物会话必须能像普通会话一样被「打开」（P1.5 的地基）：
// 渲染层切会话走 new_session {id}，它以前只按 workspace 找 runtime —— 产物会话拿不到
// workspace 就会被当成"新建空会话"，或者干脆报「workspace 为空」。
func TestNewSessionResolvesArtifactSessionByID(t *testing.T) {
	m, buf := testManager(t)
	w := newPlatformTestWire(t, m)
	root := t.TempDir()
	seedArtifactRecord(t, w.home, "art_open01", root, "可打开的产物")
	h, err := m.AdoptArtifactSession(context.Background(), "art_open01", "s-owner-gone", "可打开的产物")
	if err != nil {
		t.Fatalf("AdoptArtifactSession: %v", err)
	}
	if err := m.deliverPlatformTurn(context.Background(), h, platform.UserTurn{Text: "[Open Artifact] wake\n\n```text\n你好\n```", Owner: true}); err != nil {
		t.Fatalf("deliverPlatformTurn: %v", err)
	}

	// 渲染层不知道产物根（也不该知道）：只带 id。
	m.dispatch(cmd(81, "new_session", map[string]any{"id": h.ID}))
	resp := firstCommandResponse(readLines(buf))
	if resp == nil || resp["ok"] != true {
		t.Fatalf("new_session(artifact session) = %v（产物会话必须能按 id 打开）", resp)
	}
	data, _ := resp["data"].(map[string]any)
	if got, _ := data["workspace"].(string); got != root {
		t.Fatalf("workspace = %q, want 产物根 %q（前端据此把 sid 钉在正确的归属上）", got, root)
	}
	if got, _ := data["session_id"].(string); got != h.ID {
		t.Fatalf("session_id = %q, want %q", got, h.ID)
	}
	if live, _ := data["live"].(bool); !live {
		t.Fatalf("live = false，内存里明明装配着（冷/热判定错了会让前端丢掉运行态）")
	}
}

// workspace 直接给产物根时也要落到产物运行时，而不是为它造一个新项目运行时
// （否则「打开产物会话」会凭空多出一个工作区，历史还是空的）。
func TestRuntimeResolvesArtifactRoot(t *testing.T) {
	m, _ := testManager(t)
	w := newPlatformTestWire(t, m)
	root := t.TempDir()
	seedArtifactRecord(t, w.home, "art_open02", root, "根即工作区")
	if _, err := m.AdoptArtifactSession(context.Background(), "art_open02", "s-owner-gone", "根即工作区"); err != nil {
		t.Fatalf("AdoptArtifactSession: %v", err)
	}
	ws := m.runtime(root)
	if ws == nil || ws.kind != runtimeArtifact {
		t.Fatalf("m.runtime(产物根) = %+v, want runtimeArtifact（否则会造出一个空的项目运行时）", ws)
	}
	if ws.path != root {
		t.Fatalf("runtime.path = %q, want %q", ws.path, root)
	}
}
