package asr

import (
	"encoding/binary"
	"testing"
)

// wavPCM 取 PCM WAV 的 data chunk 负载。不能假设 44 字节头：ffmpeg 会带 LIST 等块
// （我们的中文 fixtures data 从 70 开始），把头部字节当 PCM 喂进去会让流式模型开头失真
// （实测：26 字节头部噪声会把「讨论一下」识别成「讨论伊夏」）。
func wavPCM(t *testing.T, wav []byte, path string) []byte {
	t.Helper()
	if len(wav) < 12 || string(wav[0:4]) != "RIFF" || string(wav[8:12]) != "WAVE" {
		t.Fatalf("%s is not a PCM WAV", path)
	}
	for off := 12; off+8 <= len(wav); {
		id := string(wav[off : off+4])
		size := int(binary.LittleEndian.Uint32(wav[off+4 : off+8]))
		body := off + 8
		if id == "data" {
			end := body + size
			if size <= 0 || end > len(wav) {
				t.Fatalf("%s: bad data chunk (size %d)", path, size)
			}
			return wav[body:end]
		}
		off = body + size + size%2
	}
	t.Fatalf("%s: no data chunk", path)
	return nil
}
