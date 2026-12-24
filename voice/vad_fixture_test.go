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

// utteranceSpans 把整段音频喂进 EnergyVAD，返回每个端点的 (startMs, durMs)。
func utteranceSpans(t *testing.T, pcm []byte, sampleRate int, cfg EndpointingConfig) (spans [][2]int64, speechStarts int) {
	t.Helper()
	v := NewEnergyVAD(cfg, sampleRate, 1)
	const frameBytes = 640 // 20ms @16k mono pcm16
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
func TestVADFixtureSilenceAB(t *testing.T) {
	dir := os.Getenv("VOICE_FIXTURE_DIR")
	if dir == "" {
		dir = "/Users/admin/workspace/local-speech/fixtures"
	}
	if _, err := os.Stat(filepath.Join(dir, "short.wav")); err != nil {
		t.Skipf("fixtures not available at %s: %v", dir, err)
	}
	for _, name := range []string{"short.wav", "medium.wav"} {
		pcm, sr := readWAVPCM16(t, filepath.Join(dir, name))
		// 尾部补 1.5s 静音：录音文件结尾的静音不足一个端点窗口，不补就不会出 speech_ended。
		pcm = append(append([]byte(nil), pcm...), make([]byte, 16000*2*3/2)...)
		for _, silence := range []int{600, 400, 350} {
			cfg := EndpointingConfig{SilenceMs: silence}.Normalize()
			spans, starts := utteranceSpans(t, pcm, sr, cfg)
			t.Logf("%s silence_ms=%d -> utterances=%d speech_starts=%d spans=%v", name, silence, len(spans), starts, spans)
			if silence >= 400 && len(spans) != 1 {
				t.Errorf("%s silence_ms=%d split the utterance into %d pieces: %v", name, silence, len(spans), spans)
			}
		}
	}
	// 默认值必须是 400：600 太慢（+200ms 静音等待），350 会被 340ms 句内停顿切句。
	if got := (EndpointingConfig{}).Normalize().SilenceMs; got != 400 {
		t.Errorf("default endpointing.silence_ms = %d, want 400", got)
	}
}
