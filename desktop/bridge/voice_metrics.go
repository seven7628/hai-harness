package main

import (
	"sync/atomic"

	"github.com/seven7628/hai-harness/events/integration"
)

// voiceMetricsState holds lightweight in-memory counters for the voice/speech
// pipeline (08 §7.3): no extra dependencies, no high-frequency events/logs.
type voiceMetricsState struct {
	turnsTotal        atomic.Int64
	bargeInTotal      atomic.Int64
	resyncTotal       atomic.Int64
	persistErrorTotal atomic.Int64
	speechFailTotal   atomic.Int64
	backpressureTotal atomic.Int64
	queueFullTotal    atomic.Int64
}

func (m *voiceMetricsState) observeControl(typ string, payload map[string]any) {
	if m == nil {
		return
	}
	switch typ {
	case "voice.turn.committed":
		m.turnsTotal.Add(1)
	case "voice.response.interrupted":
		if s, _ := payload["reason"].(string); s == "user_barge_in" {
			m.bargeInTotal.Add(1)
		}
	case "voice.session.resync_required":
		m.resyncTotal.Add(1)
	}
}

func (m *voiceMetricsState) observeError(code string) {
	if m == nil {
		return
	}
	switch code {
	case "ledger_persist_error":
		m.persistErrorTotal.Add(1)
	case "client_backpressure", "input_backpressure":
		m.backpressureTotal.Add(1)
	case "voice_queue_full":
		m.queueFullTotal.Add(1)
	}
}

func (m *voiceMetricsState) observeSpeech(typ integration.Type) {
	if m == nil {
		return
	}
	switch typ {
	case integration.TypeSpeechTaskFailed, integration.TypeSpeechSegmentFailed:
		m.speechFailTotal.Add(1)
	}
}

func (m *voiceMetricsState) snapshot() map[string]int64 {
	if m == nil {
		return nil
	}
	return map[string]int64{
		"voice_turns_total":         m.turnsTotal.Load(),
		"voice_barge_in_total":      m.bargeInTotal.Load(),
		"voice_resync_total":        m.resyncTotal.Load(),
		"voice_persist_error_total": m.persistErrorTotal.Load(),
		"voice_tts_fail_total":      m.speechFailTotal.Load(),
		"voice_backpressure_total":  m.backpressureTotal.Load(),
		"voice_queue_full_total":    m.queueFullTotal.Load(),
	}
}
