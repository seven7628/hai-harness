package voice

import (
	"time"

	"github.com/seven7628/hai-harness/events/integration"
)

// LatencyStageKind 标记耗时阶段的来源，供 UI 区分实测 / 估算 / 设置参考。
type LatencyStageKind string

const (
	LatencyMeasured  LatencyStageKind = "measured"
	LatencyEstimated LatencyStageKind = "estimated"
	LatencySetting   LatencyStageKind = "setting"
)

// LatencyStage 是一段首声关键路径耗时。StartMs/EndMs 是相对
// “用户说完（服务端锚点）”的偏移，便于前端画瀑布条。
type LatencyStage struct {
	Key        string           `json:"key"`
	DurationMs int64            `json:"duration_ms"`
	StartMs    int64            `json:"start_ms"`
	EndMs      int64            `json:"end_ms"`
	Kind       LatencyStageKind `json:"kind"`
	Detail     string           `json:"detail,omitempty"`
}

// TurnLatency 是一轮实时语音从“用户说完”到“首声发出”的服务端耗时分解。
// 客户端会在收到 voice.latency 后补上 playback_wait / client_total（本机测量），
// 因此这里只承载服务端可观测的阶段。
type TurnLatency struct {
	TurnID         string            `json:"turn_id,omitempty"`
	InputID        string            `json:"input_id,omitempty"`
	ResponseID     string            `json:"response_id,omitempty"`
	Generation     uint64            `json:"generation,omitempty"`
	Status         string            `json:"status"`
	Anchor         string            `json:"anchor"`
	EndpointReason string            `json:"endpoint_reason,omitempty"`
	ServerTotalMs  int64             `json:"server_total_ms"`
	Stages         []LatencyStage    `json:"stages,omitempty"`
	Settings       map[string]int64  `json:"settings,omitempty"`
	Providers      map[string]string `json:"providers,omitempty"`
	UpdatedAt      time.Time         `json:"updated_at,omitempty"`
}

func cloneTurnLatency(in *TurnLatency) *TurnLatency {
	if in == nil {
		return nil
	}
	cp := *in
	cp.Stages = append([]LatencyStage(nil), in.Stages...)
	if in.Settings != nil {
		cp.Settings = make(map[string]int64, len(in.Settings))
		for k, v := range in.Settings {
			cp.Settings[k] = v
		}
	}
	if in.Providers != nil {
		cp.Providers = make(map[string]string, len(in.Providers))
		for k, v := range in.Providers {
			cp.Providers[k] = v
		}
	}
	return &cp
}

// latencyTrack 是 actor 单写者持有的本轮计时草稿；build 时才生成不可变快照。
type latencyTrack struct {
	turnID     string
	inputID    string
	responseID string
	generation uint64

	speechStartedAt   time.Time
	endpointAt        time.Time
	anchorAt          time.Time
	trailingSilenceMs int64
	endpointReason    EndpointReason

	transcriptFinalAt   time.Time
	responseStartedAt   time.Time
	firstTokenAt        time.Time
	firstSegmentCreated time.Time
	firstSegmentReady   time.Time
	firstAudioReady     time.Time
	firstAudioSent      time.Time

	status          string
	terminalEmitted bool
	asrReused       bool

	asrProvider string
	llmModel    string
	ttsProvider string
	ttsModel    string
	ttsVoiceID  string
	settings    map[string]int64
}

func newLatencyTrack(turn *VoiceTurn, ep EndpointingConfig, asrName string) *latencyTrack {
	ep = ep.Normalize()
	t := &latencyTrack{
		status:      "measuring",
		asrProvider: asrName,
		settings: map[string]int64{
			"frame_ms":         int64(ep.FrameMs),
			"speech_start_ms":  int64(ep.SpeechStartFrames * ep.FrameMs),
			"hangover_ms":      int64(ep.HangoverMs),
			"silence_ms":       int64(ep.SilenceMs),
			"min_speech_ms":    int64(ep.MinSpeechMs),
			"max_utterance_ms": int64(ep.MaxUtteranceMs),
			"cooldown_ms":      int64(ep.CooldownMs),
			"preroll_ms":       int64(ep.PrerollMs),
		},
	}
	if turn != nil {
		t.turnID = turn.ID
		t.inputID = turn.InputID
	}
	return t
}

func (t *latencyTrack) setPolicy(p integration.SpeechPolicyDTO) {
	if t == nil {
		return
	}
	if t.settings == nil {
		t.settings = map[string]int64{}
	}
	set := func(k string, v int64) {
		if v > 0 {
			t.settings[k] = v
		}
	}
	set("first_segment_length", int64(p.FirstSegmentLength))
	set("max_segment_length", int64(p.MaxSegmentLength))
	set("max_wait_ms", p.MaxWaitMs)
	set("max_concurrent", int64(p.MaxConcurrent))
	t.settings["retry_count"] = int64(p.RetryCount)
	if p.Streaming {
		t.settings["streaming"] = 1
	} else {
		t.settings["streaming"] = 0
	}
	set("first_audio_timeout_ms", p.FirstAudioTimeoutMs)
	set("stream_stall_timeout_ms", p.StreamStallMs)
}

func (t *latencyTrack) build(now time.Time) *TurnLatency {
	if t == nil {
		return nil
	}
	anchor := t.anchorAt
	if anchor.IsZero() {
		if !t.endpointAt.IsZero() {
			anchor = t.endpointAt
		} else {
			anchor = t.speechStartedAt
		}
	}
	trace := &TurnLatency{
		TurnID:         t.turnID,
		InputID:        t.inputID,
		ResponseID:     t.responseID,
		Generation:     t.generation,
		Status:         t.status,
		Anchor:         "speech_end",
		EndpointReason: string(t.endpointReason),
		Settings:       cloneInt64Map(t.settings),
		UpdatedAt:      now,
	}
	if t.asrProvider != "" {
		trace.Providers = map[string]string{"asr": t.asrProvider}
	}
	if t.llmModel != "" {
		if trace.Providers == nil {
			trace.Providers = map[string]string{}
		}
		trace.Providers["llm"] = t.llmModel
	}
	if t.ttsProvider != "" {
		if trace.Providers == nil {
			trace.Providers = map[string]string{}
		}
		tts := t.ttsProvider
		if t.ttsModel != "" {
			tts += "/" + t.ttsModel
		}
		trace.Providers["tts"] = tts
	}
	if anchor.IsZero() {
		return trace
	}
	cursor := anchor
	appendStage := func(key string, end time.Time, detail string) {
		if end.IsZero() {
			return
		}
		startMs := cursor.Sub(anchor).Milliseconds()
		if startMs < 0 {
			startMs = 0
		}
		endMs := end.Sub(anchor).Milliseconds()
		if endMs < startMs {
			endMs = startMs
		}
		if endMs < 0 {
			endMs = 0
		}
		trace.Stages = append(trace.Stages, LatencyStage{
			Key:        key,
			DurationMs: endMs - startMs,
			StartMs:    startMs,
			EndMs:      endMs,
			Kind:       LatencyMeasured,
			Detail:     detail,
		})
		cursor = anchor.Add(time.Duration(endMs) * time.Millisecond)
	}
	appendStage("silence_wait", t.endpointAt, string(t.endpointReason))
	asrDetail := t.asrProvider
	if t.asrReused {
		asrDetail += " reuse"
	}
	appendStage("asr", t.transcriptFinalAt, asrDetail)
	appendStage("llm_start", t.responseStartedAt, t.llmModel)
	appendStage("first_words", t.firstTokenAt, t.llmModel)
	appendStage("first_sentence", t.firstSegmentCreated, "")
	// first_sound = 首片音频就绪（段内流式时是第一个分片到达，不等整段合成完；
	// 整段 ready 只作为非流式/缺分片时的兜底）；delivery = 首片真正下发到 WS。
	firstSound := t.firstAudioReady
	if firstSound.IsZero() {
		firstSound = t.firstSegmentReady
	}
	appendStage("first_sound", firstSound, trace.Providers["tts"])
	appendStage("delivery", t.firstAudioSent, "")
	if !t.firstAudioSent.IsZero() {
		total := t.firstAudioSent.Sub(anchor).Milliseconds()
		if total < 0 {
			total = 0
		}
		if len(trace.Stages) > 0 && total < trace.Stages[len(trace.Stages)-1].EndMs {
			total = trace.Stages[len(trace.Stages)-1].EndMs
		}
		trace.ServerTotalMs = total
	} else if len(trace.Stages) > 0 {
		trace.ServerTotalMs = trace.Stages[len(trace.Stages)-1].EndMs
	}
	return trace
}

func cloneInt64Map(in map[string]int64) map[string]int64 {
	if in == nil {
		return nil
	}
	out := make(map[string]int64, len(in))
	for k, v := range in {
		out[k] = v
	}
	return out
}

func (r *Runtime) asrName() string {
	if r == nil || r.asr == nil {
		return ""
	}
	return r.asr.Name()
}

func (r *Runtime) ensureLatencyTrack(turn *VoiceTurn) *latencyTrack {
	if r == nil || turn == nil {
		return nil
	}
	if r.latency == nil {
		r.latency = map[string]*latencyTrack{}
	}
	tr := r.latency[turn.ID]
	if tr == nil {
		tr = newLatencyTrack(turn, r.cfg.Endpointing, r.asrName())
		if r.cfg.SemanticEndpoint {
			// 语义端点开着时把三个阈值一并记进 trace（silence_ms 仍是基础值，
			// 实际生效值看 endpoint_reason=semantic 与 semantic_*_ms）。
			tr.settings["semantic_complete_ms"] = int64(r.cfg.SemanticCompleteMs)
			tr.settings["semantic_strong_ms"] = int64(r.cfg.SemanticStrongMs)
			tr.settings["semantic_continue_ms"] = int64(r.cfg.SemanticContinueMs)
		}
		if r.cfg.SpeculativeASR {
			tr.settings["speculative_asr"] = 1
			tr.settings["speculative_probe_ms"] = int64(r.cfg.SpeculativeASRProbeMs)
		}
		r.latency[turn.ID] = tr
	}
	return tr
}

func timeOrNow(ts, now time.Time) time.Time {
	if ts.IsZero() {
		return now
	}
	return ts
}

func (r *Runtime) emitTurnLatency(turn *VoiceTurn, status string) {
	if r == nil || turn == nil {
		return
	}
	tr := r.latency[turn.ID]
	if tr == nil {
		return
	}
	if status != "" {
		tr.status = status
	}
	if tr.turnID == "" {
		tr.turnID = turn.ID
	}
	if tr.inputID == "" {
		tr.inputID = turn.InputID
	}
	trace := tr.build(r.now())
	turn.Latency = trace
	payload := map[string]any{
		"turn_id":     turn.ID,
		"input_id":    turn.InputID,
		"response_id": trace.ResponseID,
		"generation":  trace.Generation,
		"latency":     trace,
	}
	r.emitGen("voice.latency", trace.Generation, payload)
	if status == "first_audio" || status == "failed" || status == "cancelled" || status == "completed" {
		r.persist("turn", turn)
	}
}

func (r *Runtime) finishTurnLatency(turn *VoiceTurn) {
	if r == nil || turn == nil {
		return
	}
	tr := r.latency[turn.ID]
	if tr == nil {
		return
	}
	if !tr.terminalEmitted {
		tr.terminalEmitted = true
		if tr.firstAudioSent.IsZero() {
			status := "cancelled"
			switch turn.Status {
			case TurnFailed:
				status = "failed"
			case TurnCompleted:
				status = "completed"
			}
			r.emitTurnLatency(turn, status)
		} else if turn.Latency == nil {
			r.emitTurnLatency(turn, "first_audio")
		}
	}
	delete(r.latency, turn.ID)
}
