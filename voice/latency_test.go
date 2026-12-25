package voice

import (
	"testing"
	"time"
)

func TestLatencyTrackBuildStagesAreContiguousAndSumToServerTotal(t *testing.T) {
	anchor := time.Date(2026, 12, 22, 10, 0, 0, 0, time.UTC)
	tr := &latencyTrack{
		turnID:              "turn_1",
		inputID:             "in_1",
		responseID:          "resp_1",
		generation:          3,
		anchorAt:            anchor,
		endpointAt:          anchor.Add(600 * time.Millisecond),
		endpointReason:      EndpointSilence,
		transcriptFinalAt:   anchor.Add(750 * time.Millisecond),
		responseStartedAt:   anchor.Add(800 * time.Millisecond),
		firstTokenAt:        anchor.Add(900 * time.Millisecond),
		firstSegmentCreated: anchor.Add(920 * time.Millisecond),
		firstSegmentReady:   anchor.Add(1100 * time.Millisecond),
		firstAudioSent:      anchor.Add(1110 * time.Millisecond),
		status:              "first_audio",
		asrProvider:         "fake-asr",
		llmModel:            "test-model",
		ttsProvider:         "fake",
		ttsModel:            "fake-tts",
		settings: map[string]int64{
			"silence_ms": 600, "speech_start_ms": 60, "first_segment_length": 24,
		},
	}
	got := tr.build(anchor.Add(2 * time.Second))
	if got.TurnID != "turn_1" || got.ResponseID != "resp_1" || got.Generation != 3 {
		t.Fatalf("identity = %+v", got)
	}
	if got.Status != "first_audio" || got.Anchor != "speech_end" || got.EndpointReason != "silence" {
		t.Fatalf("meta = %+v", got)
	}
	want := []struct {
		key string
		ms  int64
	}{
		{"silence_wait", 600},
		{"asr", 150},
		{"llm_start", 50},
		{"first_words", 100},
		{"first_sentence", 20},
		{"first_sound", 180},
		{"delivery", 10},
	}
	if len(got.Stages) != len(want) {
		t.Fatalf("stages = %+v", got.Stages)
	}
	cursor := int64(0)
	for i, w := range want {
		s := got.Stages[i]
		if s.Key != w.key || s.DurationMs != w.ms || s.StartMs != cursor || s.EndMs != cursor+w.ms || s.Kind != LatencyMeasured {
			t.Fatalf("stage[%d] = %+v, want key=%s dur=%d start=%d", i, s, w.key, w.ms, cursor)
		}
		cursor += w.ms
	}
	if got.ServerTotalMs != 1110 {
		t.Fatalf("server_total_ms = %d, want 1110", got.ServerTotalMs)
	}
	if got.Providers["asr"] != "fake-asr" || got.Providers["llm"] != "test-model" || got.Providers["tts"] != "fake/fake-tts" {
		t.Fatalf("providers = %+v", got.Providers)
	}
	if got.Settings["silence_ms"] != 600 || got.Settings["first_segment_length"] != 24 {
		t.Fatalf("settings = %+v", got.Settings)
	}
}

func TestLatencyTrackBuildPartialBeforeFirstAudio(t *testing.T) {
	anchor := time.Date(2026, 12, 22, 10, 0, 0, 0, time.UTC)
	tr := &latencyTrack{
		turnID:            "turn_2",
		anchorAt:          anchor,
		endpointAt:        anchor.Add(20 * time.Millisecond),
		transcriptFinalAt: anchor.Add(120 * time.Millisecond),
		status:            "measuring",
	}
	got := tr.build(anchor.Add(time.Second))
	if got.ServerTotalMs != 120 {
		t.Fatalf("server_total_ms = %d, want 120", got.ServerTotalMs)
	}
	if len(got.Stages) != 2 || got.Stages[0].Key != "silence_wait" || got.Stages[1].Key != "asr" {
		t.Fatalf("stages = %+v", got.Stages)
	}
}

func TestCloneTurnLatencyDeepCopiesMapsAndStages(t *testing.T) {
	in := &TurnLatency{
		TurnID:    "t1",
		Status:    "measuring",
		Anchor:    "speech_end",
		Stages:    []LatencyStage{{Key: "asr", DurationMs: 10}},
		Settings:  map[string]int64{"silence_ms": 600},
		Providers: map[string]string{"asr": "fake"},
	}
	out := cloneTurnLatency(in)
	out.Stages[0].DurationMs = 99
	out.Settings["silence_ms"] = 1
	out.Providers["asr"] = "changed"
	if in.Stages[0].DurationMs != 10 || in.Settings["silence_ms"] != 600 || in.Providers["asr"] != "fake" {
		t.Fatalf("clone mutated original: %+v", in)
	}
}

func TestVADReportsDetectAndTrailingSilence(t *testing.T) {
	v := NewEnergyVAD(EndpointingConfig{}, 16000, 1)
	var started *VADEvent
	for _, ev := range v.Feed(loudFrames(10)) {
		if ev.Type == VADSpeechStarted {
			e := ev
			started = &e
		}
	}
	if started == nil || started.DetectMs != 60 {
		t.Fatalf("speech_started detect_ms = %+v, want 60", started)
	}
	var ended *VADEvent
	for _, ev := range v.Feed(silenceFrames(30)) {
		if ev.Type == VADSpeechEnded {
			e := ev
			ended = &e
		}
	}
	if ended == nil || ended.TrailingSilenceMs != 400 {
		t.Fatalf("speech_ended trailing silence = %+v, want 400 (default endpointing.silence_ms)", ended)
	}
}

// 段内流式：first_sound 是首片音频就绪（早于整段 segment.ready），delivery 是从首片就绪到下发。
func TestLatencyTrackFirstSoundUsesFirstAudioPart(t *testing.T) {
	anchor := time.Date(2026, 12, 22, 10, 0, 0, 0, time.UTC)
	tr := &latencyTrack{
		turnID:              "turn_3",
		anchorAt:            anchor,
		endpointAt:          anchor.Add(300 * time.Millisecond),
		transcriptFinalAt:   anchor.Add(500 * time.Millisecond),
		responseStartedAt:   anchor.Add(520 * time.Millisecond),
		firstTokenAt:        anchor.Add(900 * time.Millisecond),
		firstSegmentCreated: anchor.Add(950 * time.Millisecond),
		firstAudioReady:     anchor.Add(1150 * time.Millisecond),
		firstSegmentReady:   anchor.Add(1700 * time.Millisecond),
		firstAudioSent:      anchor.Add(1170 * time.Millisecond),
		status:              "first_audio",
	}
	got := tr.build(anchor.Add(2 * time.Second))
	want := map[string]int64{"first_sentence": 50, "first_sound": 200, "delivery": 20}
	for _, s := range got.Stages {
		if ms, ok := want[s.Key]; ok {
			if s.DurationMs != ms {
				t.Fatalf("stage %s = %dms, want %dms (stages=%+v)", s.Key, s.DurationMs, ms, got.Stages)
			}
			delete(want, s.Key)
		}
	}
	if len(want) != 0 {
		t.Fatalf("missing stages %v; got %+v", want, got.Stages)
	}
	if got.ServerTotalMs != 1170 {
		t.Fatalf("server_total_ms = %d, want 1170 (first audio sent, not segment ready)", got.ServerTotalMs)
	}
}
