package main

// platform_wake_run_test.go —— 平台唤醒「投进去之后到底有没有跑起来」（2026-11-27 用户报）。
//
// 用户报的三件事其实是一条链：
//   ① 产物页点 Ask HAI / 评论：消息出现在会话里，但模型从没回 —— 界面表现「点了没反应」；
//   ② 会话里点过中断之后，再发起也永远不动；
//   ③ 一天下来一次都没成功过，消息就那样堆着。
//
// 已有的 platform_wire_test 只钉住「消息落进了会话历史」（deliverPlatformTurn 的入队），
// 没有钉住「run loop 真的消费了它」。入队成功而 run 不跑，正是用户看到的样子：
// 历史里有 `[Open Artifact] … · wake`，没有一条 assistant 回复。
//
// 判据用 UserInputsConsumed：Run 在取到批次后、调用模型**之前**发它，所以不需要真实
// provider 也能证明「这一批已经被 run 消费」。

import (
	"context"
	"testing"
	"time"

	"github.com/seven7628/hai-harness/core"
	"github.com/seven7628/hai-harness/events"
	"github.com/seven7628/hai-harness/platform"
)

// waitBridgeEvent 轮询 stdout 事件直到出现 typ（或超时）。非破坏性读：多条断言可看同一批。
func waitBridgeEvent(buf *syncBuf, typ events.EventType, timeout time.Duration) bool {
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		for _, l := range readAllLines(buf) {
			if l["event_type"] == string(typ) {
				return true
			}
		}
		time.Sleep(20 * time.Millisecond)
	}
	return false
}

func countEvent(buf *syncBuf, typ events.EventType) int {
	n := 0
	for _, l := range readAllLines(buf) {
		if l["event_type"] == string(typ) {
			n++
		}
	}
	return n
}

// 基线：一次 owner 唤醒必须让 run loop 真正跑起来（消费掉这批输入）。
func TestPlatformWakeStartsARun(t *testing.T) {
	m, buf := testManager(t)
	ws := m.runtime(t.TempDir())
	bs, err := m.createIn(ws, "s-wake-runs", "", sessionOpts{})
	if err != nil {
		t.Fatalf("createIn: %v", err)
	}
	h := platform.SessionHandle{ID: bs.id, PlatformWorkspace: ws.path, CWD: ws.path, Title: "Slides 示例"}
	if err := m.deliverPlatformTurn(context.Background(), h, platform.UserTurn{
		Text:  "[Open Artifact] Slides 示例 · wake\n\n```text\n泥是谁?\n```",
		Owner: true,
		Key:   platform.ArtifactKeyOf("art_wakerun00000001"),
	}); err != nil {
		t.Fatalf("deliverPlatformTurn: %v", err)
	}
	if !waitBridgeEvent(buf, events.UserInputsConsumedType, 3*time.Second) {
		t.Fatalf("wake 入队了但 run loop 没有消费它（界面上就是「点了没反应」）; events=%v", readAllLines(buf))
	}
}

// 中断之后再发起：必须还能跑起来。
//
// CmdInterrupt 的语义是「只 abort 当前 run」，run loop 必须回到等待状态、下一批输入照常
// 消费。这条用例按真实命令路径走（不是直接调 Session 方法），因为用户点的是 UI 的中断。
func TestPlatformWakeRunsAgainAfterInterrupt(t *testing.T) {
	m, buf := testManager(t)
	ws := m.runtime(t.TempDir())
	bs, err := m.createIn(ws, "s-wake-after-interrupt", "", sessionOpts{})
	if err != nil {
		t.Fatalf("createIn: %v", err)
	}
	h := platform.SessionHandle{ID: bs.id, PlatformWorkspace: ws.path, CWD: ws.path, Title: "Slides 示例"}
	deliver := func(text string) {
		t.Helper()
		if err := m.deliverPlatformTurn(context.Background(), h, platform.UserTurn{Text: text, Owner: true, Key: platform.ArtifactKeyOf("art_wakerun00000002")}); err != nil {
			t.Fatalf("deliverPlatformTurn(%q): %v", text, err)
		}
	}

	deliver("[Open Artifact] Slides 示例 · wake\n\n```text\n第一次\n```")
	if !waitBridgeEvent(buf, events.UserInputsConsumedType, 3*time.Second) {
		t.Fatalf("第一次唤醒没跑起来")
	}

	// 用户在会话里点「中断」——走真实命令路径（workspace + session_id 路由）。
	m.dispatch(cmd(91, string(CmdInterrupt), map[string]any{"session_id": bs.id, "workspace": ws.path}))
	waitBridgeEvent(buf, events.AgentEndType, 3*time.Second) // 等这一轮真的收尾
	time.Sleep(150 * time.Millisecond)                       // 让 run loop 回到等待

	before := countEvent(buf, events.UserInputsConsumedType)
	deliver("[Open Artifact] Slides 示例 · wake\n\n```text\n第二次\n```")
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if countEvent(buf, events.UserInputsConsumedType) > before {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatalf("中断之后再 wake 没有跑起来（用户看到的「中断过一次就再也发不出去」）; pending=%d events=%v",
		bs.s.PendingCount(), readAllLines(buf))
}

// 队列打满时的可见性：Ask 返回 ErrQueueFull 时，宿主必须让用户看见原因，
// 不能静默丢弃（用户视角同样是「点了没反应」，但根因是积压）。
func TestPlatformWakeQueueFullIsReported(t *testing.T) {
	m, _ := testManager(t)
	ws := m.runtime(t.TempDir())
	bs, err := m.createIn(ws, "s-wake-full", "", sessionOpts{})
	if err != nil {
		t.Fatalf("createIn: %v", err)
	}
	// 把队列灌满（容量 64），但不唤醒 run loop —— 模拟 run 卡住时用户一直点。
	for i := 0; i < 64; i++ {
		_ = bs.s.Ask(context.Background(), core.NewUserMessage(core.Content{Type: core.ContentTypeText, Content: "fill"}))
	}
	h := platform.SessionHandle{ID: bs.id, PlatformWorkspace: ws.path, CWD: ws.path, Title: "x"}
	err = m.deliverPlatformTurn(context.Background(), h, platform.UserTurn{Text: "再点一次", Owner: true})
	if err == nil {
		t.Fatal("队列满时必须返回错误（否则唤醒被静默吞掉）")
	}
}
