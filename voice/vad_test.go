package voice

import (
	"encoding/binary"
	"math"
	"testing"
)

func pcmFrame(samples int, amp float64, freq float64, sampleRate int, phase int) []byte {
	buf := make([]byte, samples*2)
	for i := 0; i < samples; i++ {
		v := amp * math.Sin(2*math.Pi*freq*float64(phase+i)/float64(sampleRate))
		s := int16(v * 32767)
		binary.LittleEndian.PutUint16(buf[i*2:], uint16(s))
	}
	return buf
}

func loudFrames(n int) []byte {
	var out []byte
	phase := 0
	for i := 0; i < n; i++ {
		out = append(out, pcmFrame(320, 0.5, 440, 16000, phase)...)
		phase += 320
	}
	return out
}

func silenceFrames(n int) []byte {
	return make([]byte, n*640)
}

func TestVADSpeechStartSilenceEndpoint(t *testing.T) {
	v := NewEnergyVAD(EndpointingConfig{}, 16000, 1)
	evs := v.Feed(loudFrames(10)) // 200ms speech
	var started bool
	for _, e := range evs {
		if e.Type == VADSpeechStarted {
			started = true
		}
	}
	if !started {
		t.Fatalf("expected speech_started, got %+v", evs)
	}
	evs = v.Feed(silenceFrames(30)) // 600ms silence
	var ended *VADEvent
	for i := range evs {
		if evs[i].Type == VADSpeechEnded {
			ended = &evs[i]
		}
	}
	if ended == nil {
		t.Fatalf("expected speech_ended after 600ms silence")
	}
	if ended.Reason != EndpointSilence {
		t.Fatalf("reason = %s, want silence", ended.Reason)
	}
	if len(ended.Audio) == 0 || ended.DurationMs < 200 {
		t.Fatalf("utterance audio missing: bytes=%d duration=%d", len(ended.Audio), ended.DurationMs)
	}
	if v.InSpeech() {
		t.Fatalf("should not be in speech after endpoint")
	}
}

func TestVADShortNoiseDropped(t *testing.T) {
	v := NewEnergyVAD(EndpointingConfig{MinSpeechMs: 200}, 16000, 1)
	v.Feed(loudFrames(3)) // 60ms loud (< 200ms)
	evs := v.Feed(silenceFrames(40))
	var ended *VADEvent
	for i := range evs {
		if evs[i].Type == VADSpeechEnded {
			ended = &evs[i]
		}
	}
	if ended == nil || !ended.TooShort {
		t.Fatalf("short noise must emit too_short endpoint: %+v", ended)
	}
	if len(ended.Audio) != 0 {
		t.Fatalf("too-short utterance must not carry audio: %d bytes", len(ended.Audio))
	}
}

func TestVADForceEndpointManual(t *testing.T) {
	v := NewEnergyVAD(EndpointingConfig{CooldownMs: 0}, 16000, 1)
	v.Feed(loudFrames(12))
	if !v.InSpeech() {
		t.Fatalf("expected in speech")
	}
	ev, ok := v.ForceEndpoint(EndpointManual)
	if !ok {
		t.Fatalf("expected forced endpoint")
	}
	if ev.Reason != EndpointManual || len(ev.Audio) == 0 {
		t.Fatalf("bad forced endpoint: %+v", ev)
	}
	if _, ok := v.ForceEndpoint(EndpointManual); ok {
		t.Fatalf("second force endpoint must return false")
	}
}

func TestVADMaxUtterance(t *testing.T) {
	v := NewEnergyVAD(EndpointingConfig{MaxUtteranceMs: 300, SilenceMs: 5000}, 16000, 1)
	evs := v.Feed(loudFrames(20)) // 400ms > max
	var ended *VADEvent
	for i := range evs {
		if evs[i].Type == VADSpeechEnded {
			ended = &evs[i]
		}
	}
	if ended == nil || ended.Reason != EndpointMaxDuration {
		t.Fatalf("expected max_duration endpoint, got %+v", ended)
	}
}

func TestVADPrerollIncluded(t *testing.T) {
	v := NewEnergyVAD(EndpointingConfig{PrerollMs: 100}, 16000, 1)
	// 5 silent frames (100ms preroll) then speech.
	v.Feed(silenceFrames(5))
	v.Feed(loudFrames(10))
	ev, ok := v.ForceEndpoint(EndpointManual)
	if !ok {
		t.Fatal("expected endpoint")
	}
	// 100ms preroll + ~200ms speech; audio must be longer than speech-only.
	if len(ev.Audio) <= 10*640 {
		t.Fatalf("preroll not included: bytes=%d", len(ev.Audio))
	}
}

func TestVADFeedSplitAcrossFrames(t *testing.T) {
	v := NewEnergyVAD(EndpointingConfig{}, 16000, 1)
	// Feed in odd-sized chunks; frame reassembly must still work.
	data := loudFrames(10)
	for len(data) > 0 {
		n := 137
		if n > len(data) {
			n = len(data)
		}
		v.Feed(data[:n])
		data = data[n:]
	}
	if !v.InSpeech() {
		t.Fatalf("expected speech after fragmented feed")
	}
}

func TestVADResetForNewPTTInput(t *testing.T) {
	v := NewEnergyVAD(EndpointingConfig{}, 16000, 1)
	v.Feed(loudFrames(10))
	v.ForceEndpoint(EndpointManual)
	v.Reset()
	if v.InSpeech() {
		t.Fatal("reset must clear speech")
	}
	v.Feed(loudFrames(10))
	if !v.InSpeech() {
		t.Fatal("reset must allow immediate new speech (PTT)")
	}
}
