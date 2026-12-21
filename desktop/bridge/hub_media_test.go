package main

// Hub 时间线媒体卡片（P3，2026-12-16）：run 媒体收集 → 回复消息 Media 字段。

import (
	"context"
	"strings"
	"testing"

	"github.com/seven7628/hai-harness/agenthub"
	"github.com/seven7628/hai-harness/core"
	"github.com/seven7628/hai-harness/events"
)

func testHubMedia(t *testing.T, fill, alt string) core.MediaRef {
	t.Helper()
	ref, err := core.NewMediaRef(strings.Repeat(fill, 32), "image/png", 4321, alt)
	if err != nil {
		t.Fatalf("NewMediaRef: %v", err)
	}
	ref.Width, ref.Height = 64, 64
	ref.Origin = &core.MediaOrigin{Source: "generated", Tool: "image_gen", Model: "gpt-image-1", Prompt: alt}
	return ref
}

// TestHubRunMediaCollectDedupe 收集槽：按 sha 去重、忽略空 sha、take 后清空。
func TestHubRunMediaCollectDedupe(t *testing.T) {
	bs := &bridgeSession{}
	ref := testHubMedia(t, "ab", "一只灰猫")
	bs.addHubRunMedia(ref, ref)
	bs.addHubRunMedia(core.MediaRef{})
	got := bs.takeHubRunMedia()
	if len(got) != 1 || got[0].SHA256 != ref.SHA256 {
		t.Fatalf("collect = %+v, want 1 deduped ref", got)
	}
	if again := bs.takeHubRunMedia(); again != nil {
		t.Fatalf("take must clear: %+v", again)
	}
}

// TestHubDMReplyAttachesMedia DM 回复把本轮媒体挂在最后一条消息上；纯媒体回复
// （无正文）也落一条带 Media 的消息（不沉默消失）；hub_message 事件带 media 字段。
func TestHubDMReplyAttachesMedia(t *testing.T) {
	m, buf := testManager(t)
	a := createDispatchAgent(t, m, buf, 1, "画家", false)
	bs, err := m.hubDMSession(string(a.ID))
	if err != nil {
		t.Fatalf("hubDMSession: %v", err)
	}
	p, _, err := m.hubLoadAgent(string(a.ID))
	if err != nil || p == nil {
		t.Fatalf("hubLoadAgent: %v", err)
	}
	ws := m.hubRuntime(string(a.ID))
	if ws == nil {
		t.Fatal("no hub runtime")
	}
	spec := m.hubSpecFor(p, agenthub.Scope{Kind: agenthub.ScopeDM}, ws.path)

	ref := testHubMedia(t, "cd", "一只蓝猫")
	bs.addHubRunMedia(ref)
	m.finishHubReply(bs, spec, &events.AgentEnd{Content: "画好了", FinishReason: core.FinishReasonStop}, nil)
	if len(bs.hubRunMedia) != 0 {
		t.Fatalf("media not consumed after finish: %+v", bs.hubRunMedia)
	}

	st, err := m.hubStore()
	if err != nil {
		t.Fatalf("hubStore: %v", err)
	}
	msgs, err := st.ReadDirectMessages(context.Background(), a.ID, 0, 20)
	if err != nil {
		t.Fatalf("ReadDirectMessages: %v", err)
	}
	if len(msgs) == 0 {
		t.Fatal("no DM message written")
	}
	last := msgs[len(msgs)-1]
	if last.Text != "画好了" || len(last.Media) != 1 || last.Media[0].ID != ref.ID || last.Media[0].Alt != "一只蓝猫" {
		t.Fatalf("last DM message = %+v", last)
	}
	// hub_message 事件里带 media（前端时间线据此渲染卡片）。
	var sawEventMedia bool
	for _, ev := range readAllLines(buf) {
		if ev["event_type"] != "hub_message" {
			continue
		}
		msg, _ := ev["message"].(map[string]any)
		if media, ok := msg["media"].([]any); ok && len(media) == 1 {
			if mm, _ := media[0].(map[string]any); mm["id"] == ref.ID {
				sawEventMedia = true
			}
		}
	}
	if !sawEventMedia {
		t.Fatal("hub_message event missing media field")
	}

	// 纯媒体回复：正文为空也必须落一条带 Media 的消息（否则图在 Hub 时间线里消失）。
	ref2 := testHubMedia(t, "ef", "一只绿猫")
	bs.addHubRunMedia(ref2)
	m.finishHubReply(bs, spec, &events.AgentEnd{Content: "   ", FinishReason: core.FinishReasonStop}, nil)
	msgs, err = st.ReadDirectMessages(context.Background(), a.ID, 0, 20)
	if err != nil {
		t.Fatal(err)
	}
	last = msgs[len(msgs)-1]
	if strings.TrimSpace(last.Text) != "" || len(last.Media) != 1 || last.Media[0].ID != ref2.ID {
		t.Fatalf("media-only reply = %+v", last)
	}
}

// TestHubGroupFinalAttachesMedia 群 final（含纯媒体回复）把 Media 写进群消息；
// group_say 重复的收尾段不重复正文、但媒体另落一张卡（不丢）。
func TestHubGroupFinalAttachesMedia(t *testing.T) {
	m, buf := testManager(t)
	a := createDispatchAgent(t, m, buf, 1, "画家", false)
	g := assignGroup(t, m, buf, 2, "画图群", map[agenthub.AgentID]string{a.ID: "owner"})
	spec := p3bGroupSpec(t, m, g, a.ID)

	ref := testHubMedia(t, "ab", "一只灰猫")
	wake := &agenthub.GroupWakeHeader{GroupID: g.ID, AgentID: a.ID, MessageID: "msg_prealloc", TriggerSeq: 0}
	m.finishHubRound(spec, wake, "画好了", nil, ref)
	bubbles := gwAgentBubbles(p3bMessages(t, m, g.ID), a.ID)
	if len(bubbles) != 1 {
		t.Fatalf("group bubbles = %d, want 1: %+v", len(bubbles), bubbles)
	}
	if bubbles[0].Text != "画好了" || len(bubbles[0].Media) != 1 || bubbles[0].Media[0].ID != ref.ID {
		t.Fatalf("group final message = %+v", bubbles[0])
	}

	// 纯媒体回复（无正文）：仍落一条带 Media 的气泡。
	ref2 := testHubMedia(t, "cd", "一只蓝猫")
	wake2 := &agenthub.GroupWakeHeader{GroupID: g.ID, AgentID: a.ID, TriggerSeq: 0}
	m.finishHubRound(spec, wake2, "", nil, ref2)
	bubbles = gwAgentBubbles(p3bMessages(t, m, g.ID), a.ID)
	if len(bubbles) != 2 {
		t.Fatalf("group bubbles after media-only = %d, want 2: %+v", len(bubbles), bubbles)
	}
	last := bubbles[1]
	if strings.TrimSpace(last.Text) != "" || len(last.Media) != 1 || last.Media[0].ID != ref2.ID {
		t.Fatalf("media-only group bubble = %+v", last)
	}
}
