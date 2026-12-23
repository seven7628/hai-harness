package speech

import (
	"encoding/binary"
	"strings"
	"time"
)

// MimeOfFormat AudioFormat codec → mime（与 media 的图像白名单互不混用）。
func MimeOfFormat(f AudioFormat) string {
	switch strings.ToLower(strings.TrimSpace(f.Codec)) {
	case "wav", "audio/wav":
		return "audio/wav"
	case "mp3", "audio/mpeg":
		return "audio/mpeg"
	case "opus", "ogg", "ogg_opus", "audio/ogg":
		return "audio/ogg"
	case "pcm", "pcm_s16le", "pcm16", "audio/pcm":
		return "audio/pcm"
	case "aac":
		return "audio/aac"
	case "flac":
		return "audio/flac"
	case "webm":
		return "audio/webm"
	}
	return ""
}

// ExtOfMime 音频 mime → 落盘扩展名（仅音频；与 core.MediaExt 分离）。
func ExtOfMime(mime string) string {
	switch strings.ToLower(strings.TrimSpace(mime)) {
	case "audio/wav", "audio/x-wav":
		return "wav"
	case "audio/mpeg", "audio/mp3":
		return "mp3"
	case "audio/ogg", "audio/opus":
		return "ogg"
	case "audio/pcm":
		return "pcm"
	case "audio/aac":
		return "aac"
	case "audio/flac":
		return "flac"
	case "audio/webm":
		return "webm"
	}
	return ""
}

// ProbeDuration 探测音频时长：优先容器头（WAV），其次按格式估算。
// 返回 (duration, estimated)。估算值必须显式标 DurationEstimated=true，不伪造 exact。
func ProbeDuration(data []byte, format AudioFormat) (time.Duration, bool) {
	f := format.Normalize()
	codec := strings.ToLower(strings.TrimSpace(f.Codec))
	if codec == "wav" || codec == "audio/wav" {
		if d, ok := probeWAV(data); ok {
			return d, false
		}
	}
	switch codec {
	case "pcm", "pcm_s16le", "pcm16", "audio/pcm":
		// PCM16 小端单声道/多声道：bytes / (sampleRate * channels * 2)
		bytesPerSec := f.SampleRate * f.Channels * 2
		if bytesPerSec > 0 {
			return time.Duration(int64(len(data)) * int64(time.Second) / int64(bytesPerSec)), false
		}
	case "opus", "ogg", "ogg_opus", "audio/ogg":
		// 默认 24kbps（05 §5.1：3KB/s）；只是估算。
		const bps = 24000
		return time.Duration(int64(len(data)) * 8 * int64(time.Second) / bps), true
	case "mp3", "audio/mpeg":
		const bps = 128000
		return time.Duration(int64(len(data)) * 8 * int64(time.Second) / bps), true
	}
	if len(data) == 0 {
		return 0, false
	}
	return 0, true
}

// probeWAV 解析 RIFF/WAVE 的 fmt + data chunk（支持流式未知长度 data）。
func probeWAV(data []byte) (time.Duration, bool) {
	if len(data) < 12 || string(data[0:4]) != "RIFF" || string(data[8:12]) != "WAVE" {
		return 0, false
	}
	var byteRate uint32
	var dataBytes uint32
	hasFmt := false
	off := 12
	for off+8 <= len(data) {
		id := string(data[off : off+4])
		size := binary.LittleEndian.Uint32(data[off+4 : off+8])
		body := off + 8
		switch id {
		case "fmt ":
			if size >= 16 && body+16 <= len(data) {
				byteRate = binary.LittleEndian.Uint32(data[body+8 : body+12])
				hasFmt = true
			}
		case "data":
			// 流式 WAV 可能写 0 或 0xFFFFFFFF；按实际剩余字节兜底。
			if size == 0 || size == 0xFFFFFFFF || int(size) > len(data)-body {
				dataBytes = uint32(len(data) - body)
			} else {
				dataBytes = size
			}
		}
		advance := int64(8) + int64(size)
		if size == 0xFFFFFFFF || advance <= 0 {
			break
		}
		if int64(off)+advance > int64(len(data)) {
			// data chunk 到文件尾；继续循环没有意义。
			break
		}
		off += int(advance)
		if size%2 == 1 {
			off++
		}
	}
	if !hasFmt || byteRate == 0 {
		return 0, false
	}
	// 没找到 data chunk 时按整个文件估算 data（容器头之外）。
	if dataBytes == 0 {
		dataBytes = uint32(len(data) - 44)
		if int32(dataBytes) < 0 {
			dataBytes = 0
		}
	}
	ms := int64(dataBytes) * 1000 / int64(byteRate)
	return time.Duration(ms) * time.Millisecond, true
}
