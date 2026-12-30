package voice

import (
	"encoding/binary"
	"math"
	"math/rand"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// pcm16FromSamples 把 [-1,1] 浮点采样打成 PCM16 小端字节。
func pcm16FromSamples(samples []float64) []byte {
	out := make([]byte, len(samples)*2)
	for i, s := range samples {
		v := int(math.Round(s * 32767))
		if v > 32767 {
			v = 32767
		} else if v < -32768 {
			v = -32768
		}
		binary.LittleEndian.PutUint16(out[i*2:], uint16(int16(v)))
	}
	return out
}

// synthNoise 生成稳态白噪（RMS = rms），固定种子保证可复现。
func synthNoise(seconds float64, rms float64, seed int64) []byte {
	n := int(seconds * 16000)
	rng := rand.New(rand.NewSource(seed))
	s := make([]float64, n)
	for i := range s {
		s[i] = rng.NormFloat64() * rms
	}
	return pcm16FromSamples(s)
}

// synthSpeech 生成「像说话」的合成音：基频游走 + 11 个谐波 + 3Hz 音节包络（不是真录音，
// 只是让 Silero 的频谱特征与真实语音同量级；用来验证判据链路而不是音质）。
func synthSpeech(seconds float64) []byte {
	n := int(seconds * 16000)
	s := make([]float64, n)
	phase := 0.0
	for i := 0; i < n; i++ {
		tt := float64(i) / 16000
		env := 0.5 + 0.5*math.Sin(2*math.Pi*3.0*tt)
		f0 := 150 + 25*math.Sin(2*math.Pi*1.7*tt)
		phase += 2 * math.Pi * f0 / 16000
		v := 0.0
		for k := 1; k <= 11; k++ {
			v += (0.35 / float64(k)) * math.Sin(float64(k)*phase)
		}
		s[i] = env * v * 0.35
	}
	return pcm16FromSamples(s)
}

func countVADEvents(v VAD, pcm []byte) (starts, ends int) {
	const frameBytes = 640 // 20ms @16k mono pcm16
	for off := 0; off < len(pcm); off += frameBytes {
		end := off + frameBytes
		if end > len(pcm) {
			end = len(pcm)
		}
		for _, ev := range v.Feed(pcm[off:end]) {
			switch ev.Type {
			case VADSpeechStarted:
				starts++
			case VADSpeechEnded:
				ends++
			}
		}
	}
	return starts, ends
}

// 稳态噪声（RMS 0.02 / 0.05，含外放底噪量级）不能起一句话：这是 Silero 替换 EnergyVAD
// 的直接收益（EnergyVAD 在 RMS 0.05 上几乎每帧都判语音）。
func TestSileroIgnoresSteadyNoise(t *testing.T) {
	for _, rms := range []float64{0.005, 0.02, 0.05} {
		noise := synthNoise(3.0, rms, 42)
		starts, _ := countVADEvents(NewVAD(EndpointingConfig{}, 16000, 1), noise)
		if starts != 0 {
			t.Errorf("silero rms=%.3f: %d speech_starts, want 0", rms, starts)
		}
		eStarts, _ := countVADEvents(NewEnergyVAD(EndpointingConfig{}, 16000, 1), noise)
		t.Logf("rms=%.3f -> silero starts=%d, energy starts=%d", rms, starts, eStarts)
		if rms >= 0.05 && eStarts == 0 {
			t.Errorf("energy rms=%.3f: expected the old front-end to false-trigger (documents why we swapped)", rms)
		}
	}
}

// 合成语音必须被检出，并在静音尾部按默认 350ms 收口。
func TestSileroDetectsSpeechAndEndpoints(t *testing.T) {
	pcm := append(synthSpeech(1.2), make([]byte, 16000*2/2)...) // 后面接 0.5s 静音
	v := NewVAD(EndpointingConfig{}, 16000, 1)
	starts, ends := countVADEvents(v, pcm)
	if starts != 1 || ends != 1 {
		t.Fatalf("speech: starts=%d ends=%d, want 1/1", starts, ends)
	}
}

// 非 16k 单声道（Silero 不支持）必须退回能量判据，而不是 panic/静默失效。
func TestNewVADFallsBackToEnergyOnUnsupportedFormat(t *testing.T) {
	if _, ok := NewVAD(EndpointingConfig{}, 48000, 1).(*EnergyVAD); !ok {
		t.Errorf("48k: want EnergyVAD fallback")
	}
	if _, ok := NewVAD(EndpointingConfig{}, 16000, 2).(*EnergyVAD); !ok {
		t.Errorf("stereo: want EnergyVAD fallback")
	}
	if _, ok := NewVAD(EndpointingConfig{}, 16000, 1).(*SileroVAD); !ok {
		t.Errorf("16k mono default: want SileroVAD")
	}
	if _, ok := NewVAD(EndpointingConfig{Vad: VadEnergy}, 16000, 1).(*EnergyVAD); !ok {
		t.Errorf("vad=energy: want EnergyVAD")
	}
}

// 非法 vad 名必须被拒绝（和非法 mode 一样，不静默回落）。
func TestEndpointingValidateRejectsUnknownVad(t *testing.T) {
	if err := (EndpointingConfig{Vad: "webrtc"}).Normalize().Validate(); err == nil {
		t.Fatalf("unknown vad must fail validation")
	}
	for _, v := range []string{"", VadSilero, VadEnergy} {
		if err := (EndpointingConfig{Vad: v}).Normalize().Validate(); err != nil {
			t.Errorf("vad=%q should validate: %v", v, err)
		}
	}
}

// Silero 帧长是 32ms（512 样本）：静音阈值按帧累积，350ms 默认 → 第 11 帧（352ms）收口。
func TestSileroEndpointTimingGranularity(t *testing.T) {
	v := NewVAD(EndpointingConfig{}, 16000, 1)
	pcm := append(synthSpeech(0.8), make([]byte, 16000*2)...)
	var ended *VADEvent
	const frameBytes = 640
	for off := 0; off < len(pcm); off += frameBytes {
		end := off + frameBytes
		if end > len(pcm) {
			end = len(pcm)
		}
		for _, ev := range v.Feed(pcm[off:end]) {
			if ev.Type == VADSpeechEnded {
				e := ev
				ended = &e
			}
		}
	}
	if ended == nil {
		t.Fatalf("no speech_ended")
	}
	if ended.TrailingSilenceMs < 350 || ended.TrailingSilenceMs > 384 {
		t.Errorf("trailing silence = %dms, want 352..384 (32ms frames, 350ms threshold)", ended.TrailingSilenceMs)
	}
	if ended.DurationMs <= 0 {
		t.Errorf("utterance duration = %dms, want > 0", ended.DurationMs)
	}
	t.Logf("silero utterance: duration=%dms speech=%dms trailing_silence=%dms",
		ended.DurationMs, ended.SpeechMs, ended.TrailingSilenceMs)
}

// 端到端（真实录音 → 默认 Silero 前端 → 端点 → 假 ASR）：整套 runtime 必须认出
// 这句话、在默认 350ms 尾部静音后收口、并且送进 ASR 的 PCM 覆盖整句。
func TestActorSileroVADCommitsRealRecording(t *testing.T) {
	dir := fixtureDir()
	if _, err := os.Stat(filepath.Join(dir, "short.wav")); err != nil {
		t.Skipf("fixtures not available at %s: %v", dir, err)
	}
	pcm, _ := readWAVPCM16(t, filepath.Join(dir, "short.wav"))
	pcm = append(append([]byte(nil), pcm...), make([]byte, 16000*2/2)...) // 尾部 0.5s 静音

	asr := newFakeASR("你好世界。")
	rt, agent, _, out, _ := newTestRuntime(t, asr, func(c *SessionConfig) {
		c.Endpointing = EndpointingConfig{} // 默认 = Silero 前端 + 350ms
	})
	out.waitControl(t, "voice.session.ready", time.Second)
	sendInput(t, rt, "in_real")
	for off := 0; off+640 <= len(pcm); off += 640 {
		if err := rt.Send(MsgAudioFrame{InputID: "in_real", Data: pcm[off : off+640]}); err != nil {
			t.Fatalf("send frame: %v", err)
		}
	}
	out.waitControl(t, "voice.turn.committed", 2*time.Second)
	if got := agent.submitsSnapshot(); len(got) != 1 || got[0].Text != "你好世界。" {
		t.Fatalf("submit = %+v", got)
	}
	reqs := asr.Requests()
	if len(reqs) != 1 {
		t.Fatalf("ASR requests = %d, want 1", len(reqs))
	}
	durMs := len(reqs[0].PCM) / 32 // 16k mono pcm16 = 32 bytes/ms
	if durMs < 3000 || durMs > 4200 {
		t.Errorf("ASR audio = %dms, want the whole ~3.5s utterance", durMs)
	}
}

// 稳态噪声不能起回合（EnergyVAD 会误触发；默认前端换成 Silero 后必须一句都不起）。
func TestActorSileroVADIgnoresNoise(t *testing.T) {
	asr := newFakeASR("不应该出现")
	rt, _, _, out, _ := newTestRuntime(t, asr, func(c *SessionConfig) {
		c.Endpointing = EndpointingConfig{}
	})
	out.waitControl(t, "voice.session.ready", time.Second)
	sendInput(t, rt, "in_noise")
	noise := synthNoise(3.0, 0.05, 7)
	for off := 0; off+640 <= len(noise); off += 640 {
		if err := rt.Send(MsgAudioFrame{InputID: "in_noise", Data: noise[off : off+640]}); err != nil {
			t.Fatalf("send frame: %v", err)
		}
	}
	time.Sleep(300 * time.Millisecond)
	for _, ev := range out.eventsSnapshot() {
		if ev.Type == "voice.turn.committed" || ev.Type == "voice.speech.started" {
			t.Fatalf("noise triggered %q", ev.Type)
		}
	}
	if len(asr.Requests()) != 0 {
		t.Fatalf("noise reached ASR: %d requests", len(asr.Requests()))
	}
}
