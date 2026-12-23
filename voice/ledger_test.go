package voice

import (
	"strings"
	"testing"
	"time"

	"github.com/seven7628/hai-harness/core"
)

func testLedger(t *testing.T) (*InteractionLedger, time.Time) {
	t.Helper()
	now := time.Date(2026, 12, 21, 10, 0, 0, 0, time.UTC)
	l := NewLedger("vs_test")
	l.EnsureResponse(ResponseRecord{ResponseID: "r1", TurnID: "t1", RunID: "run1", Generation: 1})
	return l, now
}

func addChunks(t *testing.T, l *InteractionLedger, now time.Time) {
	t.Helper()
	l.AddChunk("r1", ChunkRecord{ChunkID: "c1", Sequence: 1, Text: "第一句。", TotalMs: 1000, Status: ChunkPending}, now)
	l.AddChunk("r1", ChunkRecord{ChunkID: "c2", Sequence: 2, Text: "第二句。", TotalMs: 1000, Status: ChunkPending}, now)
}

func TestLedgerGeneratedAndDeliveredPrefix(t *testing.T) {
	l, now := testLedger(t)
	addChunks(t, l, now)
	l.AppendGenerated("r1", "第一", now)
	l.AppendGenerated("r1", "句。", now)
	l.SetGenerated("r1", "第一句。第二句。", true, now)
	r := l.Response("r1")
	if r.GeneratedText != "第一句。第二句。" || !r.GeneratedComplete {
		t.Fatalf("generated not recorded: %+v", r)
	}
	ref1, err := core.NewAudioRef(strings.Repeat("a", 64), "audio/wav", 100, 1000, "audio/wav")
	if err != nil {
		t.Fatal(err)
	}
	ref2, err := core.NewAudioRef(strings.Repeat("b", 64), "audio/wav", 100, 1000, "audio/wav")
	if err != nil {
		t.Fatal(err)
	}
	l.MarkChunkReady("r1", "c1", ref1, AudioFormat{Codec: "wav"}, 1000, nil, now)
	l.MarkChunkReady("r1", "c2", ref2, AudioFormat{Codec: "wav"}, 1000, nil, now)
	l.MarkChunkDelivered("r1", "c1", now, false)
	if r.DeliveredText != "第一句。" {
		t.Fatalf("DeliveredText = %q, want first chunk", r.DeliveredText)
	}
	if !r.Chunks[0].DeliveryUnconfirmed {
		t.Fatalf("delivered without ack must be marked unconfirmed")
	}
	l.MarkChunkDelivered("r1", "c2", now, true)
	if r.DeliveredText != "第一句。第二句。" {
		t.Fatalf("DeliveredText = %q, want both chunks", r.DeliveredText)
	}
	if r.Chunks[1].DeliveryUnconfirmed {
		t.Fatalf("acked chunk must not be unconfirmed")
	}
}

func TestLedgerPlaybackNoAlignmentNoGuessing(t *testing.T) {
	l, now := testLedger(t)
	addChunks(t, l, now)
	_ = l.SetDelivery("r1", DeliveryReceiving, now)
	_ = l.SetDelivery("r1", DeliveryDelivered, now)
	l.MarkChunkDelivered("r1", "c1", now, true)
	l.MarkChunkDelivered("r1", "c2", now, true)

	// Partial progress must not confirm any text without alignment.
	ok, err := l.ApplyPlayback(PlaybackProgress{ResponseID: "r1", Generation: 1, ChunkID: "c1", ChunkSeq: 1, Status: "started", PlaybackEpoch: 1}, now)
	if err != nil || !ok {
		t.Fatalf("started: ok=%v err=%v", ok, err)
	}
	ok, _ = l.ApplyPlayback(PlaybackProgress{ResponseID: "r1", Generation: 1, ChunkID: "c1", ChunkSeq: 1, Status: "progress", PlayedMs: 500, AudioPositionMs: 500, PlaybackEpoch: 1}, now)
	if !ok {
		t.Fatal("progress should apply")
	}
	r := l.Response("r1")
	if r.ConfirmedText != "" {
		t.Fatalf("partial progress must not guess text, got %q", r.ConfirmedText)
	}
	if r.ConfirmedPositionMs != 500 {
		t.Fatalf("ConfirmedPositionMs = %d, want 500", r.ConfirmedPositionMs)
	}
	if r.Playback != PlaybackPlaying {
		t.Fatalf("Playback = %s, want playing", r.Playback)
	}

	// Out-of-order lower progress must not regress.
	l.ApplyPlayback(PlaybackProgress{ResponseID: "r1", Generation: 1, ChunkID: "c1", ChunkSeq: 1, Status: "progress", PlayedMs: 200, AudioPositionMs: 200, PlaybackEpoch: 1}, now)
	if r.ConfirmedPositionMs != 500 || r.Chunks[0].PlayedMs != 500 {
		t.Fatalf("progress regressed: pos=%d played=%d", r.ConfirmedPositionMs, r.Chunks[0].PlayedMs)
	}

	// Completing c1 confirms only its full text.
	l.ApplyPlayback(PlaybackProgress{ResponseID: "r1", Generation: 1, ChunkID: "c1", ChunkSeq: 1, Status: "completed", PlayedMs: 1000, AudioPositionMs: 1000, PlaybackEpoch: 1}, now)
	if r.ConfirmedText != "第一句。" {
		t.Fatalf("ConfirmedText = %q, want first sentence only", r.ConfirmedText)
	}
	if r.Chunks[0].Status != ChunkPlayed {
		t.Fatalf("chunk status = %s, want played", r.Chunks[0].Status)
	}
	if r.Playback == PlaybackCompleted {
		t.Fatalf("response must not complete before all chunks played")
	}

	// Interrupting c2 keeps partial ms and does not invent half-sentence text.
	l.ApplyPlayback(PlaybackProgress{ResponseID: "r1", Generation: 1, ChunkID: "c2", ChunkSeq: 2, Status: "started", PlaybackEpoch: 1}, now)
	l.ApplyPlayback(PlaybackProgress{ResponseID: "r1", Generation: 1, ChunkID: "c2", ChunkSeq: 2, Status: "progress", PlayedMs: 400, AudioPositionMs: 1400, PlaybackEpoch: 1}, now)
	l.ApplyPlayback(PlaybackProgress{ResponseID: "r1", Generation: 1, ChunkID: "c2", ChunkSeq: 2, Status: "interrupted", PlayedMs: 400, AudioPositionMs: 1400, PlaybackEpoch: 1, Reason: "user_stop"}, now)
	if r.ConfirmedText != "第一句。" {
		t.Fatalf("ConfirmedText after partial c2 = %q, want no guess", r.ConfirmedText)
	}
	if r.Chunks[1].Status != ChunkInterrupted || r.Chunks[1].PlayedMs != 400 {
		t.Fatalf("c2 = %+v", r.Chunks[1])
	}
	if r.Playback != PlaybackInterrupted {
		t.Fatalf("Playback = %s, want interrupted", r.Playback)
	}
}

func TestLedgerPlaybackAlignment(t *testing.T) {
	l, now := testLedger(t)
	l.AddChunk("r1", ChunkRecord{
		ChunkID: "c1", Sequence: 1, Text: "你好世界", TotalMs: 1000, Status: ChunkReady,
		Alignment: []TextAudioAlignment{
			{TextStartRune: 0, TextEndRune: 2, AudioStartMs: 0, AudioEndMs: 400},
			{TextStartRune: 2, TextEndRune: 4, AudioStartMs: 400, AudioEndMs: 800},
		},
	}, now)
	_ = l.SetDelivery("r1", DeliveryReceiving, now)
	_ = l.SetDelivery("r1", DeliveryDelivered, now)
	l.MarkChunkDelivered("r1", "c1", now, true)
	l.ApplyPlayback(PlaybackProgress{ResponseID: "r1", Generation: 1, ChunkID: "c1", ChunkSeq: 1, Status: "started", PlaybackEpoch: 1}, now)
	l.ApplyPlayback(PlaybackProgress{ResponseID: "r1", Generation: 1, ChunkID: "c1", ChunkSeq: 1, Status: "progress", PlayedMs: 500, AudioPositionMs: 500, PlaybackEpoch: 1}, now)
	r := l.Response("r1")
	if r.ConfirmedText != "你好" {
		t.Fatalf("aligned ConfirmedText = %q, want 你好 (complete chars only)", r.ConfirmedText)
	}
	// Out-of-bounds position is clamped to delivered prefix.
	l.ApplyPlayback(PlaybackProgress{ResponseID: "r1", Generation: 1, ChunkID: "c1", ChunkSeq: 1, Status: "progress", PlayedMs: 99999, AudioPositionMs: 99999, PlaybackEpoch: 1}, now)
	if r.ConfirmedPositionMs != 1000 || r.Chunks[0].PlayedMs != 1000 {
		t.Fatalf("clamp failed: pos=%d played=%d", r.ConfirmedPositionMs, r.Chunks[0].PlayedMs)
	}
	if r.ConfirmedText != "你好世界" {
		t.Fatalf("ConfirmedText = %q, want full after 1000ms", r.ConfirmedText)
	}
}

func TestLedgerStaleGenerationEpochAndSeal(t *testing.T) {
	l, now := testLedger(t)
	addChunks(t, l, now)
	_ = l.SetDelivery("r1", DeliveryReceiving, now)
	_ = l.SetDelivery("r1", DeliveryDelivered, now)
	l.MarkChunkDelivered("r1", "c1", now, true)
	l.ApplyPlayback(PlaybackProgress{ResponseID: "r1", Generation: 1, ChunkID: "c1", ChunkSeq: 1, Status: "started", PlaybackEpoch: 2}, now)
	if ok, _ := l.ApplyPlayback(PlaybackProgress{ResponseID: "r1", Generation: 2, ChunkID: "c1", Status: "progress", PlayedMs: 800, PlaybackEpoch: 2}, now); ok {
		t.Fatalf("stale generation must be rejected")
	}
	if ok, _ := l.ApplyPlayback(PlaybackProgress{ResponseID: "r1", Generation: 1, ChunkID: "c1", Status: "progress", PlayedMs: 800, PlaybackEpoch: 1}, now); ok {
		t.Fatalf("stale epoch must be rejected")
	}

	// Interrupt without receipt -> Seal marks uncertain.
	rec := InterruptRecord{ID: "i1", ResponseID: "r1", Generation: 1, Reason: InterruptUserStop, ConfirmedPositionMs: 0}
	l.AttachInterrupt("r1", rec, now)
	l.Seal("r1", now.Add(500*time.Millisecond))
	r := l.Response("r1")
	if !r.Sealed || !r.SettlementUncertain {
		t.Fatalf("seal must mark uncertain when unsettled: %+v", r)
	}
	if ok, _ := l.ApplyPlayback(PlaybackProgress{ResponseID: "r1", Generation: 1, ChunkID: "c1", Status: "progress", PlayedMs: 800, PlaybackEpoch: 2}, now); ok {
		t.Fatalf("sealed ledger must reject late progress")
	}

	// Interrupt settled inside window -> Seal does not mark uncertain.
	l2, now2 := testLedger(t)
	addChunks(t, l2, now2)
	_ = l2.SetDelivery("r1", DeliveryReceiving, now2)
	_ = l2.SetDelivery("r1", DeliveryDelivered, now2)
	l2.MarkChunkDelivered("r1", "c1", now2, true)
	l2.AttachInterrupt("r1", InterruptRecord{ID: "i2", ResponseID: "r1", Generation: 1, Reason: InterruptUserStop}, now2)
	l2.ApplyPlayback(PlaybackProgress{ResponseID: "r1", Generation: 1, ChunkID: "c1", ChunkSeq: 1, Status: "interrupted", PlayedMs: 300, AudioPositionMs: 300, PlaybackEpoch: 1}, now2)
	l2.Seal("r1", now2.Add(500*time.Millisecond))
	r2 := l2.Response("r1")
	if !r2.Sealed || r2.SettlementUncertain {
		t.Fatalf("settled interrupt must not be uncertain: %+v", r2)
	}
	if r2.Interrupted == nil || !r2.Interrupted.Settled {
		t.Fatalf("interrupt should be settled: %+v", r2.Interrupted)
	}
}

func TestLedgerPlaybackCompletesOnlyWhenDeliveredAndAllPlayed(t *testing.T) {
	l, now := testLedger(t)
	addChunks(t, l, now)
	l.MarkChunkReady("r1", "c1", core.MediaRef{}, AudioFormat{Codec: "wav"}, 1000, nil, now)
	l.MarkChunkReady("r1", "c2", core.MediaRef{}, AudioFormat{Codec: "wav"}, 1000, nil, now)
	l.MarkChunkDelivered("r1", "c1", now, true)
	l.MarkChunkDelivered("r1", "c2", now, true)
	// Delivery still Receiving: playback completed cannot mark response completed.
	_ = l.SetDelivery("r1", DeliveryReceiving, now)
	l.ApplyPlayback(PlaybackProgress{ResponseID: "r1", Generation: 1, ChunkID: "c1", ChunkSeq: 1, Status: "completed", PlayedMs: 1000, AudioPositionMs: 1000, PlaybackEpoch: 1}, now)
	l.ApplyPlayback(PlaybackProgress{ResponseID: "r1", Generation: 1, ChunkID: "c2", ChunkSeq: 2, Status: "completed", PlayedMs: 1000, AudioPositionMs: 2000, PlaybackEpoch: 1}, now)
	r := l.Response("r1")
	if r.Playback == PlaybackCompleted {
		t.Fatalf("playback must not complete while delivery is receiving")
	}
	_ = l.SetDelivery("r1", DeliveryDelivered, now)
	l.ApplyPlayback(PlaybackProgress{ResponseID: "r1", Generation: 1, Status: "completed", AudioPositionMs: 2000, PlaybackEpoch: 1}, now)
	if r.Playback != PlaybackCompleted {
		t.Fatalf("Playback = %s, want completed", r.Playback)
	}
	if r.ConfirmedText != "第一句。第二句。" {
		t.Fatalf("ConfirmedText = %q", r.ConfirmedText)
	}
}

func TestLedgerSnapshotIsDeepCopy(t *testing.T) {
	l, now := testLedger(t)
	addChunks(t, l, now)
	snap := l.Snapshot()
	snap.Responses["r1"].GeneratedText = "mutated"
	if l.Response("r1").GeneratedText == "mutated" {
		t.Fatalf("snapshot must deep copy responses")
	}
}
