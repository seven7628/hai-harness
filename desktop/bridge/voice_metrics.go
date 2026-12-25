package main

import (
	"strings"
	"sync/atomic"

	"github.com/seven7628/hai-harness/events/integration"
	"github.com/seven7628/hai-harness/voice"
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
	// M2/M3 指标：语义端点、投机终稿复用、归属门忽略、后台汇报轮。
	semanticEndpointTotal atomic.Int64
	specASRReuseTotal     atomic.Int64
	ignoredTotal          atomic.Int64
	ignoredEchoTotal      atomic.Int64
	ignoredBackchannel    atomic.Int64
	ignoredLowConfidence  atomic.Int64
	ignoredAmbient        atomic.Int64
	bgReportTotal         atomic.Int64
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
	case "voice.turn.ignored":
		m.ignoredTotal.Add(1)
		reason, _ := payload["reason"].(string)
		switch reason {
		case "echo":
			m.ignoredEchoTotal.Add(1)
		case "backchannel":
			m.ignoredBackchannel.Add(1)
		case "low_confidence":
			m.ignoredLowConfidence.Add(1)
		case "ambient":
			m.ignoredAmbient.Add(1)
		}
	case "voice.background.task":
		if phase, _ := payload["phase"].(string); phase == "submitting" {
			m.bgReportTotal.Add(1)
		}
	case "voice.latency":
		if tr, ok := payload["latency"].(*voice.TurnLatency); ok && tr != nil && tr.Status != "measuring" {
			for _, st := range tr.Stages {
				if st.Key == "silence_wait" && st.Detail == string(voice.EndpointSemantic) {
					m.semanticEndpointTotal.Add(1)
				}
				if st.Key == "asr" && strings.Contains(st.Detail, "reuse") {
					m.specASRReuseTotal.Add(1)
				}
			}
		}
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
		"voice_turns_total":               m.turnsTotal.Load(),
		"voice_barge_in_total":            m.bargeInTotal.Load(),
		"voice_resync_total":              m.resyncTotal.Load(),
		"voice_persist_error_total":       m.persistErrorTotal.Load(),
		"voice_tts_fail_total":            m.speechFailTotal.Load(),
		"voice_backpressure_total":        m.backpressureTotal.Load(),
		"voice_queue_full_total":          m.queueFullTotal.Load(),
		"voice_semantic_endpoint_total":   m.semanticEndpointTotal.Load(),
		"voice_spec_asr_reuse_total":      m.specASRReuseTotal.Load(),
		"voice_ignored_total":             m.ignoredTotal.Load(),
		"voice_ignored_echo_total":        m.ignoredEchoTotal.Load(),
		"voice_ignored_backchannel_total": m.ignoredBackchannel.Load(),
		"voice_ignored_low_conf_total":    m.ignoredLowConfidence.Load(),
		"voice_ignored_ambient_total":     m.ignoredAmbient.Load(),
		"voice_background_report_total":   m.bgReportTotal.Load(),
	}
}
