package bargein

import (
	"encoding/binary"
	"math"
	"testing"
)

const (
	testRate  = 16000
	testFrame = 320 // 20ms
)

func pcmBytes(samples []float64) []byte {
	out := make([]byte, len(samples)*2)
	for i, v := range samples {
		if v > 0.999 {
			v = 0.999
		}
		if v < -0.999 {
			v = -0.999
		}
		binary.LittleEndian.PutUint16(out[i*2:], uint16(int16(math.Round(v*32767))))
	}
	return out
}

// speechSamples produces a deterministic speech-like signal: a few voiced
// harmonics with a syllable-like envelope plus a small amount of noise.
func speechSamples(n int, phase float64) []float64 {
	out := make([]float64, n)
	for i := 0; i < n; i++ {
		t := float64(i) / testRate
		env := 0.55 + 0.35*math.Sin(2*math.Pi*4*t+phase)
		v := 0.22*math.Sin(2*math.Pi*(180+40*phase)*t) +
			0.16*math.Sin(2*math.Pi*(420+30*phase)*t+0.4) +
			0.10*math.Sin(2*math.Pi*(880+50*phase)*t+1.1) +
			0.05*math.Sin(2*math.Pi*(1700)*t+phase)
		// deterministic pseudo-noise (LCG) so tests are reproducible
		noise := (math.Mod(math.Sin(float64(i*7919+int(phase*1000))*12.9898), 1.0)) * 0.025
		out[i] = v*env + noise
	}
	return out
}

func toneSamples(n int, freq, amp float64) []float64 {
	out := make([]float64, n)
	for i := range out {
		out[i] = amp * math.Sin(2*math.Pi*freq*float64(i)/testRate)
	}
	return out
}

func whiteNoiseSamples(n int, amp float64) []float64 {
	out := make([]float64, n)
	state := uint32(0x1234567)
	for i := range out {
		state = state*1664525 + 1013904223
		v := float64(state>>8)/float64(1<<24)*2 - 1
		out[i] = v * amp
	}
	return out
}

func testConfig() Config {
	return Config{
		FrameMs: 20, SampleRate: testRate, MinSpeechMs: 100,
		MinPlaybackMs: 1, CooldownMs: 100,
	}
}

func TestKeywordMatcher(t *testing.T) {
	d := NewKeywordDetector(DefaultKeywords)
	cases := []struct {
		text string
		want bool
		kw   string
	}{
		{"请停一下，谢谢", true, "停一下"},
		{"别说了，我知道了", true, "别说了"},
		{"停车场在哪", false, ""},
		{"please STOP now", true, "stop"},
		{"hold on a second", true, "hold on"},
		{"weight is 5kg", false, ""},
		{"wait", true, "wait"},
		{"停停停！", true, "停停停"},
		{"你别说话了，行吗？", true, "别说话"},
		{"闭嘴", true, "闭嘴"},
		{"不要说话", true, "不要说话"},
		{"stay quiet", true, "quiet"},
		{"quietly", false, ""},
		{"好的", false, ""},
	}
	for _, tc := range cases {
		sig := d.Evaluate(Input{Transcript: tc.text})
		if sig.Speech != tc.want {
			t.Errorf("transcript %q: speech=%v want %v (reason=%q)", tc.text, sig.Speech, tc.want, sig.Reason)
			continue
		}
		if tc.want && sig.Reason != tc.kw {
			t.Errorf("transcript %q: keyword=%q want %q", tc.text, sig.Reason, tc.kw)
		}
	}
}

func TestTokenize(t *testing.T) {
	got := Tokenize("你好，STOP now！停一下")
	want := []string{"你好", "stop", "now", "停一下"}
	if len(got) != len(want) {
		t.Fatalf("tokens=%v want=%v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("tokens=%v want=%v", got, want)
		}
	}
}

func TestFusedBargeInAfterSustainedSpeech(t *testing.T) {
	eng := New(testConfig())
	now := int64(1000)
	var triggered Decision
	for i := 0; i < 12; i++ {
		frame := pcmBytes(speechSamples(testFrame, float64(i)*0.7))
		dec := eng.Feed(Input{
			PCM: frame, PlaybackActive: true, PlaybackElapsedMs: 500, NowMs: now,
		})
		if i == 0 {
			if len(dec.Signals) != 4 {
				t.Fatalf("expected 4 parallel detectors, got %d", len(dec.Signals))
			}
			names := []string{dec.Signals[0].Detector, dec.Signals[1].Detector, dec.Signals[2].Detector, dec.Signals[3].Detector}
			for j, want := range []string{"energy", "spectral", "echo", "keyword"} {
				if names[j] != want {
					t.Fatalf("detector order=%v want[%d]=%s", names, j, want)
				}
			}
		}
		if dec.Trigger {
			triggered = dec
			break
		}
		now += 20
	}
	if !triggered.Trigger {
		t.Fatalf("expected fused barge-in after sustained speech; last=%+v", eng.Last())
	}
	if triggered.Reason != "fused" {
		t.Fatalf("reason=%q want fused", triggered.Reason)
	}
	if triggered.SpeechMs < 100 {
		t.Fatalf("SpeechMs=%d want >= 100", triggered.SpeechMs)
	}
	if triggered.LatencyMs < 80 || triggered.LatencyMs > 160 {
		t.Fatalf("LatencyMs=%d want ~100", triggered.LatencyMs)
	}
}

// 外接 VAD 概率（runtime 喂的是 Silero）接管「此刻是不是人声」：概率高 + 频谱
// 像语音 → 持续够久才打断；Signals 里多一路 "vad"。
func TestFusedBargeInUsesExternalVADProb(t *testing.T) {
	eng := New(testConfig())
	now := int64(1000)
	var triggered Decision
	for i := 0; i < 12; i++ {
		dec := eng.Feed(Input{
			PCM: pcmBytes(speechSamples(testFrame, float64(i)*0.7)), PlaybackActive: true,
			PlaybackElapsedMs: 500, NowMs: now, VADProb: 0.9, HasVAD: true,
		})
		if i == 0 {
			names := make([]string, 0, len(dec.Signals))
			for _, s := range dec.Signals {
				names = append(names, s.Detector)
			}
			want := []string{"energy", "spectral", "echo", "keyword", "vad"}
			if len(names) != len(want) {
				t.Fatalf("detectors=%v want=%v", names, want)
			}
			for j := range want {
				if names[j] != want[j] {
					t.Fatalf("detectors=%v want=%v", names, want)
				}
			}
		}
		if dec.Trigger {
			triggered = dec
			break
		}
		now += 20
	}
	if !triggered.Trigger || triggered.Reason != "fused" {
		t.Fatalf("expected fused trigger from VAD signal, got %+v", triggered)
	}
}

// 响但 VAD 说不是人声（键盘/click/回声尾巴/稳态噪声）：能量路会判它响，融合路
// 不能因此打断 —— 这正是把 Silero 接进打断检测的意义。
func TestVADProbRejectsLoudNonSpeech(t *testing.T) {
	eng := New(testConfig())
	now := int64(1000)
	for i := 0; i < 60; i++ {
		dec := eng.Feed(Input{
			PCM: pcmBytes(speechSamples(testFrame, float64(i)*0.4)), PlaybackActive: true,
			PlaybackElapsedMs: 500, NowMs: now, VADProb: 0.12, HasVAD: true,
		})
		if dec.Trigger {
			t.Fatalf("loud non-speech frame %d triggered: %+v", i, dec)
		}
		if dec.SpeechMs != 0 {
			t.Fatalf("frame %d SpeechMs=%d want 0", i, dec.SpeechMs)
		}
		now += 20
	}
}

func TestEchoGateSuppressesSelfAudio(t *testing.T) {
	eng := New(testConfig())
	now := int64(1000)
	for i := 0; i < 15; i++ {
		refSamples := speechSamples(testFrame, float64(i)*0.5)
		mic := make([]float64, len(refSamples))
		for j := range refSamples {
			// acoustic leakage: scaled reference + tiny noise
			mic[j] = 0.38*refSamples[j] + 0.004*math.Sin(float64(j)*0.3)
		}
		dec := eng.Feed(Input{
			PCM: pcmBytes(mic), Reference: pcmBytes(refSamples),
			PlaybackActive: true, PlaybackElapsedMs: 500, NowMs: now,
		})
		if dec.Trigger {
			t.Fatalf("echo must not trigger barge-in: %+v", dec)
		}
		if !dec.EchoSuppressed && i > 1 {
			// synthetic echo should be caught by the echo detector
			var echo Signal
			for _, s := range dec.Signals {
				if s.Detector == "echo" {
					echo = s
				}
			}
			t.Fatalf("frame %d: expected echo suppression, got %+v", i, echo)
		}
		now += 20
	}
}

func TestEchoGateAllowsRealUserOverSpeaker(t *testing.T) {
	eng := New(testConfig())
	now := int64(1000)
	triggered := false
	for i := 0; i < 12; i++ {
		ref := speechSamples(testFrame, float64(i)*0.5)
		user := speechSamples(testFrame, float64(i)*0.5+3.1)
		mic := make([]float64, len(ref))
		for j := range ref {
			// user speaks louder than the leaked TTS and with uncorrelated content
			mic[j] = user[j] + 0.15*ref[j]
		}
		dec := eng.Feed(Input{
			PCM: pcmBytes(mic), Reference: pcmBytes(ref),
			PlaybackActive: true, PlaybackElapsedMs: 500, NowMs: now,
		})
		if dec.Trigger {
			triggered = true
			break
		}
		now += 20
	}
	if !triggered {
		t.Fatal("real user speech over speaker should trigger barge-in")
	}
}

func TestKeywordTriggersImmediately(t *testing.T) {
	eng := New(testConfig())
	dec := eng.Feed(Input{
		PCM: pcmBytes(speechSamples(testFrame, 0)), Transcript: "停一下",
		PlaybackActive: true, PlaybackElapsedMs: 500, NowMs: 1000,
	})
	if !dec.Trigger || dec.Reason != "keyword" || dec.Keyword != "停一下" {
		t.Fatalf("keyword decision = %+v", dec)
	}
	// Cooldown prevents an immediate second trigger.
	again := eng.Feed(Input{
		PCM: pcmBytes(speechSamples(testFrame, 1)), Transcript: "停一下",
		PlaybackActive: true, PlaybackElapsedMs: 520, NowMs: 1020,
	})
	if again.Trigger {
		t.Fatalf("cooldown must suppress immediate re-trigger: %+v", again)
	}
}

func TestMinPlaybackAndInactivePlayback(t *testing.T) {
	eng := New(testConfig())
	for i := 0; i < 8; i++ {
		dec := eng.Feed(Input{
			PCM:            pcmBytes(speechSamples(testFrame, float64(i))),
			PlaybackActive: true, PlaybackElapsedMs: 0, NowMs: int64(1000 + i*20),
		})
		if dec.Trigger {
			t.Fatalf("must not trigger before MinPlaybackMs: %+v", dec)
		}
	}
	eng.Reset()
	for i := 0; i < 8; i++ {
		dec := eng.Feed(Input{
			PCM:            pcmBytes(speechSamples(testFrame, float64(i))),
			PlaybackActive: false, PlaybackElapsedMs: 0, NowMs: int64(1000 + i*20),
		})
		if dec.Trigger {
			t.Fatalf("must not trigger when playback is inactive: %+v", dec)
		}
	}
}

func TestSpectralRejectsSteadyToneAndHiss(t *testing.T) {
	d := NewSpectralDetector(testConfig())
	tone := d.Evaluate(Input{PCM: pcmBytes(toneSamples(testFrame, 440, 0.4))})
	if tone.Score >= 0.30 {
		t.Fatalf("steady tone spectral score=%v (want < 0.30)", tone.Score)
	}
	hiss := d.Evaluate(Input{PCM: pcmBytes(whiteNoiseSamples(testFrame, 0.2))})
	if hiss.Score >= 0.45 {
		t.Fatalf("white noise spectral score=%v (want < 0.45)", hiss.Score)
	}
	speech := d.Evaluate(Input{PCM: pcmBytes(speechSamples(testFrame, 1.2))})
	if speech.Score < 0.30 {
		t.Fatalf("speech spectral score=%v (want >= 0.30)", speech.Score)
	}
}

func TestDetectorsAreDeterministic(t *testing.T) {
	in := Input{PCM: pcmBytes(speechSamples(testFrame, 0.9)), PlaybackActive: true, PlaybackElapsedMs: 500, NowMs: 1000}
	a := New(testConfig()).Feed(in)
	b := New(testConfig()).Feed(in)
	if len(a.Signals) != len(b.Signals) {
		t.Fatalf("signal count mismatch: %d vs %d", len(a.Signals), len(b.Signals))
	}
	for i := range a.Signals {
		if a.Signals[i] != b.Signals[i] {
			t.Fatalf("signal[%d] nondeterministic: %+v vs %+v", i, a.Signals[i], b.Signals[i])
		}
	}
}
func BenchmarkEngineFeed(b *testing.B) {
	eng := New(testConfig())
	frame := pcmBytes(speechSamples(testFrame, 0.5))
	ref := pcmBytes(speechSamples(testFrame, 1.5))
	in := Input{PCM: frame, Reference: ref, PlaybackActive: true, PlaybackElapsedMs: 500, NowMs: 1000}
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		in.NowMs = int64(1000 + i*20)
		_ = eng.Feed(in)
	}
}

// 附和词（嗯/好的…）不是打断意图：SuppressSpeech 时 VAD/能量都不能累计 speechMs，
// 融合路不应被一声「嗯嗯」打断播报（M3 归属门在 barge-in 路径的闸门）。
func TestSuppressSpeechBlocksFusedAndEnergyTrigger(t *testing.T) {
	eng := New(testConfig())
	now := int64(1000)
	for i := 0; i < 30; i++ {
		dec := eng.Feed(Input{
			PCM: pcmBytes(speechSamples(testFrame, float64(i)*0.7)), PlaybackActive: true,
			PlaybackElapsedMs: 500, NowMs: now, VADProb: 0.95, HasVAD: true,
			SuppressSpeech: true,
		})
		if dec.Trigger {
			t.Fatalf("suppressed backchannel frame %d triggered: %+v", i, dec)
		}
		if dec.SpeechMs != 0 {
			t.Fatalf("suppressed frame %d SpeechMs=%d want 0", i, dec.SpeechMs)
		}
		now += 20
	}
	// 同一引擎上解除抑制后仍能正常触发（不是把引擎卡死）。
	triggered := false
	for i := 0; i < 20; i++ {
		dec := eng.Feed(Input{
			PCM: pcmBytes(speechSamples(testFrame, float64(i)*0.7)), PlaybackActive: true,
			PlaybackElapsedMs: 900 + int64(i*20), NowMs: now, VADProb: 0.95, HasVAD: true,
		})
		if dec.Trigger {
			triggered = true
			break
		}
		now += 20
	}
	if !triggered {
		t.Fatalf("engine stuck after suppressed frames")
	}
}
