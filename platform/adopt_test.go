package platform

// adopt_test.go —— 「owner 投不进去时，为产物**开一个专属会话**承接这次唤醒」（P0）。
//
// 现状（用户报：「Ask HAI / 评论点了没反应，一次都没成功过」）：
//   · daemon 的 wake.deliver 只投给产物 record 的 **owner**（创建它的会话）；
//   · owner 不可达（会话删了 / 别的机器 / 别的工作区没登记）时，Service.Deliver 只会
//     Enqueue → 应答 queued → daemon 把它放进 owner 的 inbox，**没有任何人读**；
//   · daemon 其实留了出口：wake.deliver 的应答里带 `session`，它就把 owner 迁到那个会话
//     （vendor open-artifact: ownership.ts / handOver），我们从来没填过。
//
// 这里钉住 P0 的两条：
//   ① owner 投不进去 + bridge 提供「开专属会话」能力 → 应答带 session（daemon 据此 handover）；
//   ② 开不出来也不能丢消息：仍旧回 queued，并把失败原因作为事件发出去。

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
)

// adoptSessions 在 stubSessions 之上实现 ArtifactSessionAdopter：
// 只有被开出来的那个会话在线，owner 永远不可达（模拟「会话已删/别的工作区」）。
type adoptSessions struct {
	*stubSessions
	adoptID   string
	adoptErr  error
	adopted   int
	adoptArgs []string
}

func newAdoptSessions() *adoptSessions {
	return &adoptSessions{stubSessions: newStubSessions()}
}

// Deliver 覆盖：只有专属会话在线，其它（owner）一律 queued。
func (s *adoptSessions) Deliver(ctx context.Context, id string, turn UserTurn, allowResume bool) (string, error) {
	s.mu.Lock()
	_, live := s.handles[id]
	s.mu.Unlock()
	if !live {
		s.Enqueue(id, turn)
		return WakeQueued, nil
	}
	return s.stubSessions.Deliver(ctx, id, turn, allowResume)
}

func (s *adoptSessions) AdoptArtifactSession(_ context.Context, artifactID, originSession, title string) (SessionHandle, error) {
	s.adopted++
	s.adoptArgs = []string{artifactID, originSession, title}
	if s.adoptErr != nil {
		return SessionHandle{}, s.adoptErr
	}
	h := SessionHandle{ID: s.adoptID, PlatformWorkspace: "/tmp/oa/" + artifactID, CWD: "/tmp/oa/" + artifactID, Title: title, Key: ArtifactKeyOf(artifactID)}
	_ = s.Track(h)
	return h, nil
}

func wakePayloadFor(artifactID, ownerSession string) json.RawMessage {
	raw, _ := json.Marshal(WakeParams{
		Session:    ownerSession,
		ArtifactID: artifactID,
		Artifact:   &WakeArtifact{ID: artifactID, Key: ArtifactKeyOf(artifactID), Title: "Q4 路演"},
		Source:     WakeSource{ID: "w_" + artifactID, From: WakeFrom{Kind: WakeFromOwner, Name: "me"}},
		Text:       "[Artifact edit request sent to agent]\n\n```text\n把封面字改大\n```",
		Title:      "Q4 路演",
	})
	return raw
}

func TestWakeAdoptsArtifactSessionWhenOwnerIsGone(t *testing.T) {
	sessions := newAdoptSessions()
	sessions.adoptID = "s-adopted-1"
	a := NewAdapter(AdapterOptions{Sessions: sessions})

	res, err := a.Wake(context.Background(), wakePayloadFor("art_q4", "s-owner-gone"))
	if err != nil {
		t.Fatalf("Wake: %v", err)
	}
	got := res.(WakeResult)
	if got.Status != WakeDelivered {
		t.Fatalf("status = %q, want delivered（owner 不可达时必须由专属会话承接，而不是 queued）", got.Status)
	}
	if got.Session != "s-adopted-1" {
		t.Fatalf("session = %q, want s-adopted-1（不带 session，daemon 不会把 owner 迁过去，下次照样投丢）", got.Session)
	}
	if sessions.adopted != 1 {
		t.Fatalf("adopted = %d, want 1", sessions.adopted)
	}
	if len(sessions.adoptArgs) == 3 {
		if sessions.adoptArgs[0] != "art_q4" {
			t.Fatalf("adopt artifactID = %q", sessions.adoptArgs[0])
		}
		if sessions.adoptArgs[1] != "s-owner-gone" {
			t.Fatalf("adopt originSession = %q（诊断用：谁原来拥有它）", sessions.adoptArgs[1])
		}
	}
	if turns := sessions.delivered(); len(turns) != 1 {
		t.Fatalf("delivered turns = %d, want 1（消息必须落到专属会话里）", len(turns))
	}
}

// 专属会话**开不出来**时不能假装成功：仍旧 queued（消息不丢），原因可见。
func TestWakeStaysQueuedWhenAdoptFails(t *testing.T) {
	sessions := newAdoptSessions()
	sessions.adoptErr = errors.New("artifact record has no root")
	sink := &eventSink{}
	a := NewAdapter(AdapterOptions{Sessions: sessions, Emit: sink.emit})

	res, err := a.Wake(context.Background(), wakePayloadFor("art_q4", "s-owner-gone"))
	if err != nil {
		t.Fatalf("Wake: %v", err)
	}
	got := res.(WakeResult)
	if got.Status != WakeQueued {
		t.Fatalf("status = %q, want queued（开不出会话时消息必须留在队列里）", got.Status)
	}
	if got.Session != "" {
		t.Fatalf("session = %q, want empty（没承接就不该回报 handover）", got.Session)
	}
	ev := sink.wait(t, "wake queued 事件", func(e PlatformEvent) bool {
		return e.Type == EventError && strings.Contains(e.Message, "wake queued")
	})
	if !strings.Contains(ev.Message, "no root") {
		t.Fatalf("事件里丢了失败原因: %+v", ev)
	}
	if sessions.Pending("s-owner-gone") != 1 {
		t.Fatalf("pending = %d, want 1", sessions.Pending("s-owner-gone"))
	}
}

// 线上形状里没有 artifactId 时无从开专属会话：保持旧行为（queued），不能 panic。
func TestWakeWithoutArtifactIDDoesNotAdopt(t *testing.T) {
	sessions := newAdoptSessions()
	sessions.adoptID = "s-adopted-2"
	a := NewAdapter(AdapterOptions{Sessions: sessions})
	raw, _ := json.Marshal(WakeParams{
		Session: "s-owner-gone",
		Source:  WakeSource{ID: "w_1", From: WakeFrom{Kind: WakeFromOwner}},
		Text:    "[Artifact comment sent to agent]\n\n```text\n你好\n```",
	})
	res, err := a.Wake(context.Background(), raw)
	if err != nil {
		t.Fatalf("Wake: %v", err)
	}
	if got := res.(WakeResult); got.Status != WakeQueued || got.Session != "" {
		t.Fatalf("result = %+v, want queued without session", got)
	}
	if sessions.adopted != 0 {
		t.Fatalf("adopted = %d, want 0（没有产物 id 就无从开专属会话）", sessions.adopted)
	}
}

// WakeResult 的线上形状：session 有值才出现在 JSON 里（daemon 读 answer.session）。
func TestWakeResultMarshalsSessionOnlyWhenAdopted(t *testing.T) {
	plain, _ := json.Marshal(WakeResult{Status: WakeDelivered})
	if strings.Contains(string(plain), "session") {
		t.Fatalf("plain result = %s, want no session key", plain)
	}
	adopted, _ := json.Marshal(WakeResult{Status: WakeDelivered, Session: "s-1"})
	if !strings.Contains(string(adopted), `"session":"s-1"`) {
		t.Fatalf("adopted result = %s, want session key", adopted)
	}
}
