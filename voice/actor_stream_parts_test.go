package voice

import (
	"strings"
	"testing"
	"time"

	"github.com/seven7628/hai-harness/core"
	"github.com/seven7628/hai-harness/events/integration"
)

// 段内流式：段还没合成完，分片就能播 —— 每个 speech.segment.audio 立刻变成一个带
// OffsetMs 的二进制帧；segment.ready 之后才补一条 final 元数据（总时长）。
func TestSegmentPartsDeliveredProgressively(t *testing.T) {
	rt, agent, speech, out, _ := newTestRuntime(t, newFakeASR("你好。"))
	out.waitControl(t, "voice.session.ready", time.Second)
	_, responseID := setupActiveResponse(t, rt, out, agent, speech)
	now := time.Now()
	_ = rt.Send(MsgAgentEvent{Event: AgentEvent{Kind: AgentResponseDeltaEv, ResponseID: responseID, Text: "第一句话有点长。", Sequence: 1, Timestamp: now}})
	_ = rt.Send(MsgAgentEvent{Event: AgentEvent{Kind: AgentResponseCompletedEv, ResponseID: responseID, Text: "第一句话有点长。", Complete: true, Timestamp: now}})

	taskID, segmentID, gen, seq := "task_p1", "seg_p1", uint64(1), uint64(1)
	send := func(payload integration.Payload) {
		_ = rt.Send(MsgSpeechEvent{Event: speechEvent(t, taskID, segmentID, responseID, gen, seq, payload, time.Now())})
	}
	send(integration.SpeechTaskCreated{
		ResponseID: responseID, Generation: gen,
		Voice:  integration.VoiceSpecDTO{Provider: "mlx_audio", Model: "qwen3-tts", VoiceID: "Serena"},
		Policy: integration.SpeechPolicyDTO{FirstSegmentLength: 16, MaxWaitMs: 300, MaxConcurrent: 1, RetryCount: 1},
	})
	send(integration.SpeechSegmentCreated{SegmentID: segmentID, Sequence: seq, Text: "第一句话有点长。"})

	partRef := func(suffix string) core.MediaRef {
		ref, err := core.NewAudioRef(strings.Repeat(suffix, 64), "audio/wav", 15404, 320, "audio/wav")
		if err != nil {
			t.Fatal(err)
		}
		return ref
	}

	// 分片 0 到位：帧立刻发出（不等 segment.ready），元数据带 stream=true。
	send(integration.SpeechSegmentAudio{
		SegmentID: segmentID, Sequence: seq, PartIndex: 0, AudioRef: partRef("a"),
		AudioFormat: integration.AudioFormat{Codec: "wav", SampleRate: 24000, Channels: 1},
		OffsetMs:    0, DurationMs: 320,
	})
	frames := out.waitAudio(t, 1, 2*time.Second)
	if frames[0].OffsetMs != 0 {
		t.Fatalf("part 0 offset = %d, want 0", frames[0].OffsetMs)
	}
	var meta ControlEvent
	for _, ev := range out.eventsSnapshot() {
		if ev.Type == "voice.response.chunk" {
			meta = ev
			break
		}
	}
	if meta.Type == "" {
		t.Fatalf("missing voice.response.chunk metadata; events=%v", controlTypes(out.eventsSnapshot()))
	}
	if meta.Payload["stream"] != true || meta.Payload["final"] != nil {
		t.Fatalf("part 0 metadata stream=%v final=%v (want stream=true, no final yet)", meta.Payload["stream"], meta.Payload["final"])
	}

	// 分片 1 到位：第二帧，OffsetMs 前进。
	send(integration.SpeechSegmentAudio{
		SegmentID: segmentID, Sequence: seq, PartIndex: 1, AudioRef: partRef("b"),
		AudioFormat: integration.AudioFormat{Codec: "wav", SampleRate: 24000, Channels: 1},
		OffsetMs:    320, DurationMs: 300,
	})
	frames = out.waitAudio(t, 2, 2*time.Second)
	if frames[1].OffsetMs != 320 {
		t.Fatalf("part 1 offset = %d, want 320", frames[1].OffsetMs)
	}
	if frames[1].ChunkID != frames[0].ChunkID || frames[1].ChunkSeq != frames[0].ChunkSeq {
		t.Fatalf("parts must share one chunk: %+v vs %+v", frames[0], frames[1])
	}

	// 段收口：补 final 元数据（总时长 620ms），不额外发音频帧。
	send(integration.SpeechSegmentReady{
		SegmentID: segmentID, Sequence: seq, Text: "第一句话有点长。",
		AudioRef: partRef("c"), AudioFormat: integration.AudioFormat{Codec: "wav", SampleRate: 24000, Channels: 1},
		DurationMs: 620,
	})
	deadline := time.Now().Add(2 * time.Second)
	var finalMeta ControlEvent
	for time.Now().Before(deadline) && finalMeta.Type == "" {
		for _, ev := range out.eventsSnapshot() {
			if ev.Type == "voice.response.chunk" && ev.Payload["final"] == true {
				finalMeta = ev
				break
			}
		}
		time.Sleep(2 * time.Millisecond)
	}
	if finalMeta.Type == "" {
		t.Fatalf("missing final chunk metadata after segment.ready; events=%v", controlTypes(out.eventsSnapshot()))
	}
	if dur, _ := finalMeta.Payload["duration_ms"].(float64); dur <= 0 {
		if n, ok := finalMeta.Payload["duration_ms"].(int64); !ok || n <= 0 {
			t.Fatalf("final metadata duration_ms = %v", finalMeta.Payload["duration_ms"])
		}
	}
	if got := len(out.audioSnapshot()); got != 2 {
		t.Fatalf("audio frames = %d, want 2 (final metadata must not re-send audio)", got)
	}
}

// 段内流式：合成早已完成（task.completed 先于分片投递）时，末块的每个分片仍必须逐个发完；
// 首片把 chunk 置成 delivered 不等于响应投递完成（2026-12 实证：末块 10 片只发了 1 片，
// 剩下 9 片因为响应提前 delivered 被 deliverReadyChunks 的 Receiving 闸永远挡住）。
func TestStreamingPartsAllDeliveredWhenTaskCompletedEarly(t *testing.T) {
	rt, agent, speech, out, _ := newTestRuntime(t, newFakeASR("你好。"), func(cfg *SessionConfig) {
		cfg.DeliveryCreditTimeout = 150 * time.Millisecond
	})
	out.waitControl(t, "voice.session.ready", time.Second)
	_, responseID := setupActiveResponse(t, rt, out, agent, speech)
	now := time.Now()
	_ = rt.Send(MsgAgentEvent{Event: AgentEvent{Kind: AgentResponseDeltaEv, ResponseID: responseID, Text: "第一句话有点长。", Sequence: 1, Timestamp: now}})
	_ = rt.Send(MsgAgentEvent{Event: AgentEvent{Kind: AgentResponseCompletedEv, ResponseID: responseID, Text: "第一句话有点长。", Complete: true, Timestamp: now}})

	taskID, segmentID, gen, seq := "task_p2", "seg_p2", uint64(1), uint64(1)
	send := func(payload integration.Payload) {
		_ = rt.Send(MsgSpeechEvent{Event: speechEvent(t, taskID, segmentID, responseID, gen, seq, payload, time.Now())})
	}
	send(integration.SpeechTaskCreated{
		ResponseID: responseID, Generation: gen,
		Voice:  integration.VoiceSpecDTO{Provider: "mlx_audio", Model: "qwen3-tts", VoiceID: "Serena"},
		Policy: integration.SpeechPolicyDTO{FirstSegmentLength: 16, MaxWaitMs: 300, MaxConcurrent: 1},
	})
	send(integration.SpeechSegmentCreated{SegmentID: segmentID, Sequence: seq, Text: "第一句话有点长。"})
	sendTaskCompleted(t, rt, taskID, responseID, gen, time.Now())

	partRef := func(suffix string) core.MediaRef {
		ref, err := core.NewAudioRef(strings.Repeat(suffix, 64), "audio/wav", 15404, 320, "audio/wav")
		if err != nil {
			t.Fatal(err)
		}
		return ref
	}
	for i, suffix := range []string{"a", "b", "c"} {
		send(integration.SpeechSegmentAudio{
			SegmentID: segmentID, Sequence: seq, PartIndex: i, AudioRef: partRef(suffix),
			AudioFormat: integration.AudioFormat{Codec: "wav", SampleRate: 24000, Channels: 1},
			OffsetMs:    int64(i) * 320, DurationMs: 320,
		})
	}
	send(integration.SpeechSegmentReady{
		SegmentID: segmentID, Sequence: seq, Text: "第一句话有点长。",
		AudioRef: partRef("d"), AudioFormat: integration.AudioFormat{Codec: "wav", SampleRate: 24000, Channels: 1},
		DurationMs: 960,
	})
	frames := out.waitAudio(t, 3, 2*time.Second)
	if len(frames) != 3 || frames[0].OffsetMs != 0 || frames[1].OffsetMs != 320 || frames[2].OffsetMs != 640 {
		t.Fatalf("streaming parts = %+v, want 3 parts offset 0/320/640", frames)
	}
	waitControlMatching(t, out, "voice.response.chunk", func(ev ControlEvent) bool {
		return ev.Payload["response_id"] == responseID && ev.Payload["final"] == true
	}, 2*time.Second)

	// 客户端始终不回报播放：看门狗必须覆盖流式 chunk（响应不能永远占着 ActiveResponseID）。
	failed := waitControlMatching(t, out, "voice.response.failed", func(ev ControlEvent) bool {
		return ev.Payload["response_id"] == responseID
	}, 2*time.Second)
	if failed.Payload["code"] != "playback_timeout" {
		t.Fatalf("code = %v, want playback_timeout", failed.Payload["code"])
	}
}
