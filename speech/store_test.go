package speech

import (
	"bytes"
	"context"
	"testing"
	"time"
)

func TestProbeDurationWAV(t *testing.T) {
	sr := 24000
	ch := 1
	dur := 250 * time.Millisecond
	samples := int(sr) * 250 / 1000
	pcm := make([]byte, samples*ch*2)
	buf := make([]byte, 44+len(pcm))
	copy(buf[0:4], "RIFF")
	putLE32(buf[4:8], uint32(36+len(pcm)))
	copy(buf[8:12], "WAVE")
	copy(buf[12:16], "fmt ")
	putLE32(buf[16:20], 16)
	putLE16(buf[20:22], 1)
	putLE16(buf[22:24], uint16(ch))
	putLE32(buf[24:28], uint32(sr))
	putLE32(buf[28:32], uint32(sr*ch*2))
	putLE16(buf[32:34], uint16(ch*2))
	putLE16(buf[34:36], 16)
	copy(buf[36:40], "data")
	putLE32(buf[40:44], uint32(len(pcm)))
	copy(buf[44:], pcm)

	got, estimated := ProbeDuration(buf, AudioFormat{Codec: "wav", SampleRate: sr, Channels: ch})
	if estimated {
		t.Fatal("WAV 容器时长应为精确值，不是估算")
	}
	if got < 240*time.Millisecond || got > 260*time.Millisecond {
		t.Fatalf("wav duration = %v", got)
	}
	// PCM16 估算/精确按字节
	pcmDur, est := ProbeDuration(pcm, AudioFormat{Codec: "pcm_s16le", SampleRate: sr, Channels: ch})
	if est || pcmDur != dur {
		t.Fatalf("pcm duration = %v estimated=%v", pcmDur, est)
	}
	// opus 无容器头 → 估算且标记 estimated
	if d, est := ProbeDuration(make([]byte, 3000), AudioFormat{Codec: "opus"}); !est || d <= 0 {
		t.Fatalf("opus estimate = %v estimated=%v", d, est)
	}
}

func TestLocalAudioStorePutReadDelete(t *testing.T) {
	root := t.TempDir()
	st, err := NewLocalAudioStore(root)
	if err != nil {
		t.Fatal(err)
	}
	data := []byte("RIFF-fake-audio-bytes")
	ref, err := st.Put(context.Background(), data, AudioFormat{Codec: "wav", SampleRate: 24000, Channels: 1}, 1200)
	if err != nil {
		t.Fatalf("Put: %v", err)
	}
	if ref.Kind != "audio" || ref.Mime != "audio/wav" || ref.Bytes != int64(len(data)) || ref.DurationMs != 1200 {
		t.Fatalf("ref = %+v", ref)
	}
	got, err := st.Read(ref)
	if err != nil || !bytes.Equal(got, data) {
		t.Fatalf("Read = %x, err=%v", got, err)
	}
	path, err := st.Path(ref)
	if err != nil || path == "" {
		t.Fatalf("Path = %q err=%v", path, err)
	}
	// 同内容幂等命中（同 ref、无重复文件）
	ref2, err := st.Put(context.Background(), data, AudioFormat{Codec: "wav"}, 1200)
	if err != nil || ref2.ID != ref.ID {
		t.Fatalf("idempotent Put = %+v err=%v", ref2, err)
	}
	if err := st.Delete(context.Background(), ref); err != nil {
		t.Fatal(err)
	}
	if _, err := st.Read(ref); err == nil {
		t.Fatal("deleted audio still readable")
	}
	// 图像 ref 必须被音频存储拒绝
	if _, err := st.Put(context.Background(), data, AudioFormat{Codec: "png"}, 1); err == nil {
		t.Fatal("unsupported codec accepted")
	}
}

func TestLocalAudioStoreRejectsUnsupported(t *testing.T) {
	st, err := NewLocalAudioStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.Put(context.Background(), nil, AudioFormat{Codec: "wav"}, 0); err == nil {
		t.Fatal("empty audio accepted")
	}
}

func putLE16(b []byte, v uint16) {
	b[0] = byte(v)
	b[1] = byte(v >> 8)
}

func putLE32(b []byte, v uint32) {
	b[0] = byte(v)
	b[1] = byte(v >> 8)
	b[2] = byte(v >> 16)
	b[3] = byte(v >> 24)
}
