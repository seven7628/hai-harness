package voice

import (
	"encoding/binary"
	"os"
	"path/filepath"
	"testing"
)

// readWAVPCM16 读取 16-bit PCM WAV 的 data 块（跳过任意顺序的 RIFF 子块）。
func readWAVPCM16(t *testing.T, path string) ([]byte, int) {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}
	if len(raw) < 12 || string(raw[0:4]) != "RIFF" || string(raw[8:12]) != "WAVE" {
		t.Fatalf("%s: not a RIFF/WAVE file", path)
	}
	sampleRate := 16000
	for off := 12; off+8 <= len(raw); {
		id := string(raw[off : off+4])
		size := int(binary.LittleEndian.Uint32(raw[off+4 : off+8]))
		body := off + 8
		if body+size > len(raw) {
			size = len(raw) - body
		}
		switch id {
		case "fmt ":
			if size >= 8 {
				sampleRate = int(binary.LittleEndian.Uint32(raw[body+4 : body+8]))
			}
		case "data":
			return raw[body : body+size], sampleRate
		}
		off = body + size + (size & 1)
	}
	t.Fatalf("%s: no data chunk", path)
	return nil, 0
}

// utteranceSpans 把整段音频喂进一个 VAD，返回每个端点的 (startMs, durMs)。
func utteranceSpans(t *testing.T, v VAD, pcm []byte) (spans [][2]int64, speechStarts int) {
	t.Helper()
	const frameBytes = 640 // 20ms @16k mono pcm16（与协议帧长一致）
	for off := 0; off < len(pcm); off += frameBytes {
		end := off + frameBytes
		if end > len(pcm) {
			end = len(pcm)
		}
		for _, ev := range v.Feed(pcm[off:end]) {
			switch ev.Type {
			case VADSpeechStarted:
				speechStarts++
			case VADSpeechEnded:
				spans = append(spans, [2]int64{ev.StartMs, ev.DurationMs})
			}
		}
	}
	return spans, speechStarts
}

// TestVADFixtureSilenceAB 是 endpointing.silence_ms 的 A/B 判据：用真实录音
// （fixtures: short.wav 在 500ms 处有 340ms 句内停顿，medium.wav 在 4420ms 处有
// 320ms 停顿）验证默认 400ms 不会把一句话切成两段：600→400 每轮少等 200ms，
// 350 只剩 10ms 余量（一帧噪声就会切句）。
//
// 需要 VOICE_FIXTURE_DIR（或本机 ~/workspace/local-speech/fixtures）存在，否则 skip。
func fixtureDir() string {
	dir := os.Getenv("VOICE_FIXTURE_DIR")
	if dir == "" {
		dir = "/Users/admin/workspace/local-speech/fixtures"
	}
	return dir
}

func TestVADFixtureSilenceAB(t *testing.T) {
	dir := fixtureDir()
	if _, err := os.Stat(filepath.Join(dir, "short.wav")); err != nil {
		t.Skipf("fixtures not available at %s: %v", dir, err)
	}
	for _, name := range []string{"short.wav", "medium.wav"} {
		pcm, sr := readWAVPCM16(t, filepath.Join(dir, name))
		// 尾部补 1.5s 静音：录音文件结尾的静音不足一个端点窗口，不补就不会出 speech_ended。
		pcm = append(append([]byte(nil), pcm...), make([]byte, 16000*2*3/2)...)
		for _, silence := range []int{600, 400, 350} {
			cfg := EndpointingConfig{Vad: VadEnergy, SilenceMs: silence}
			spans, starts := utteranceSpans(t, NewEnergyVAD(cfg, sr, 1), pcm)
			t.Logf("%s silence_ms=%d -> utterances=%d speech_starts=%d spans=%v", name, silence, len(spans), starts, spans)
			if silence >= 400 && len(spans) != 1 {
				t.Errorf("%s silence_ms=%d split the utterance into %d pieces: %v", name, silence, len(spans), spans)
			}
		}
	}
	// 默认值跟判据走：energy 必须 400（600 太慢，350 会被 340ms 句内停顿切句）；
	// silero 350（帧长 32ms → 有效 352ms；300 会在 320ms 句内停顿处切句，实测
	// fixtures/zh2.wav「发布计划，」后 320ms 静音被拆成两次回复）。
	if got := (EndpointingConfig{Vad: VadEnergy}).Normalize().SilenceMs; got != 400 {
		t.Errorf("default energy silence_ms = %d, want 400", got)
	}
	if got := (EndpointingConfig{}).Normalize(); got.Vad != VadSilero || got.SilenceMs != 350 {
		t.Errorf("default endpointing = {%s %d}, want {silero 350}", got.Vad, got.SilenceMs)
	}
}

// TestSileroVADFixtureSilence 用同一对真实录音锁 Silero 的静音下限：300ms 不切句
// （200ms 会切）；默认已抬到 350ms 越过 320ms 级句内停顿（见 Normalize 注释）。
func TestSileroVADFixtureSilence(t *testing.T) {
	dir := fixtureDir()
	if _, err := os.Stat(filepath.Join(dir, "short.wav")); err != nil {
		t.Skipf("fixtures not available at %s: %v", dir, err)
	}
	for _, name := range []string{"short.wav", "medium.wav"} {
		pcm, sr := readWAVPCM16(t, filepath.Join(dir, name))
		pcm = append(append([]byte(nil), pcm...), make([]byte, 16000*2*3/2)...)
		for _, tc := range []struct {
			silence   int
			wantSplit bool
		}{{600, false}, {400, false}, {300, false}, {200, true}} {
			cfg := EndpointingConfig{SilenceMs: tc.silence}
			spans, starts := utteranceSpans(t, NewVAD(cfg, sr, 1), pcm)
			t.Logf("silero %s silence_ms=%d -> utterances=%d starts=%d spans=%v", name, tc.silence, len(spans), starts, spans)
			if tc.wantSplit && len(spans) < 2 {
				t.Errorf("silero %s silence_ms=%d: want split (below 300ms floor), got %d utterances", name, tc.silence, len(spans))
			}
			if !tc.wantSplit && len(spans) != 1 {
				t.Errorf("silero %s silence_ms=%d split the utterance into %d pieces: %v", name, tc.silence, len(spans), spans)
			}
		}
		// 小音量：-20 dB / -30 dB 的同一句话，Silero 必须仍然整句检出；EnergyVAD
		// 在 -20 dB 就整句漏检（这正是换判据的原因）。
		for _, gain := range []float64{0.1, 0.0316} {
			quiet := scalePCM16(pcm, gain)
			cfg := EndpointingConfig{SilenceMs: 300}
			sSpans, _ := utteranceSpans(t, NewVAD(cfg, sr, 1), quiet)
			eSpans, _ := utteranceSpans(t, NewEnergyVAD(EndpointingConfig{}, sr, 1), quiet)
			t.Logf("%s gain=%.4f -> silero utterances=%d energy utterances=%d", name, gain, len(sSpans), len(eSpans))
			if len(sSpans) != 1 {
				t.Errorf("silero %s gain=%.4f: want 1 utterance, got %d", name, gain, len(sSpans))
			}
		}
	}
}

// scalePCM16 按增益缩放 PCM16（小音量录音用）。
func scalePCM16(pcm []byte, gain float64) []byte {
	out := make([]byte, len(pcm))
	for i := 0; i+1 < len(pcm); i += 2 {
		s := int16(binary.LittleEndian.Uint16(pcm[i:]))
		v := int(float64(s) * gain)
		if v > 32767 {
			v = 32767
		} else if v < -32768 {
			v = -32768
		}
		binary.LittleEndian.PutUint16(out[i:], uint16(int16(v)))
	}
	return out
}
