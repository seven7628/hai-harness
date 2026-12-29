package main

// 语音/播报命令（P1）：配置读取/热更新、手动朗读、音频取字节。
// 密钥（api_key）只在内存中注入（仿 pushProviderKeys），不回显、不落盘、不进日志/事件。

import (
	"fmt"
	"net/url"
	"strings"
	"time"

	"github.com/seven7628/hai-harness/core"
	"github.com/seven7628/hai-harness/speech"
)

func (m *manager) dispatchSpeech(c command) bool {
	switch c.Type {
	case CmdSpeechConfigGet:
		host := m.speechHostState()
		settings, err := host.snapshotSettings()
		if err != nil {
			m.respCode(c, false, err.Error(), "speech_config_invalid", nil)
			return true
		}
		host.mu.Lock()
		hasKey := host.apiKey != ""
		host.mu.Unlock()
		m.resp(c, true, "", speechSettingsPayload(settings, hasKey))
		// 桌宠/主窗加载时都会读配置：语音模式已启用就顺手预热本机模型（冷却内无副作用）。
		host.warmLocalSpeech()
		return true

	case CmdSpeechConfigSet:
		host := m.speechHostState()
		host.mu.Lock()
		settings := host.settings
		apiKey := host.apiKey
		keyProvided := false
		if v, ok := c.Payload["api_key"]; ok {
			if s, ok := v.(string); ok {
				apiKey = s
				keyProvided = true
			}
		}
		host.mu.Unlock()
		next, err := applySpeechSettingsPayload(settings, c.Payload)
		if err != nil {
			m.respCode(c, false, err.Error(), "speech_config_invalid", nil)
			return true
		}
		if err := next.toSpeechPolicy().Validate(); err != nil {
			m.respCode(c, false, err.Error(), "speech_config_invalid", nil)
			return true
		}
		host.mu.Lock()
		host.settings = next
		host.loadErr = nil
		if keyProvided {
			host.apiKey = apiKey
		}
		host.provider = nil
		hasKey := host.apiKey != ""
		host.mu.Unlock()
		// voice.llm 改动热应用到已装配的全局语音会话（下一次 Run 生效；未装配时下次装配读最新值）。
		m.applyVoiceLLMConfig()
		if next.Mode == SpeechModeTextSpeech || next.Mode == SpeechModeRealtimeVoice {
			if next.Mode == SpeechModeTextSpeech {
				if _, _, err := host.ensureRuntimeDeps(); err != nil {
					m.respCode(c, false, err.Error(), "speech_config_invalid", nil)
					return true
				}
			} else if _, _, _, err := host.ensureDeps(); err != nil {
				m.respCode(c, false, err.Error(), "speech_config_invalid", nil)
				return true
			}
			m.updateSpeechSessions(next.toVoiceSpec(), next.toSpeechPolicy())
		}
		m.resp(c, true, "", speechSettingsPayload(next, hasKey))
		// 配置/模型可能换了：清冷却并按新配置预热。
		host.resetWarm()
		host.warmLocalSpeech()
		return true

	case CmdSpeechAudioGet:
		host := m.speechHostState()
		settings, err := host.snapshotSettings()
		if err != nil {
			m.respCode(c, false, err.Error(), "speech_config_invalid", nil)
			return true
		}
		if settings.Mode != SpeechModeTextSpeech && settings.Mode != SpeechModeRealtimeVoice {
			m.respCode(c, false, "语音播报未启用", "voice_not_enabled", nil)
			return true
		}
		ref, err := speechRefFromPayload(c.Payload)
		if err != nil {
			m.respCode(c, false, err.Error(), "speech_config_invalid", nil)
			return true
		}
		ws := str(c.Payload, "workspace")
		sid := str(c.Payload, "session_id")
		var store speech.AudioStore
		// 以 session_id 为主键解析实际装配的 store（text_speech 是每会话内存 store，
		// realtime_voice 是每会话磁盘 store）；不再猜 host.store/defaultStore。
		if bs := m.speechSessionFor(ws, sid); bs != nil && bs.speech != nil {
			store = bs.speech.store
		}
		if store == nil && sid != "" && ws == "" {
			ws = m.sessionWorkspace(sid)
		}
		if store == nil && ws != "" && sid != "" && settings.Mode != SpeechModeTextSpeech {
			if st, serr := host.storeFor(ws, sid); serr == nil {
				store = st
			}
		}
		if store == nil {
			m.respCode(c, false, "audio store 未装配", "speech_audio_missing", nil)
			return true
		}
		data, err := store.Read(ref)
		if err != nil {
			m.respCode(c, false, err.Error(), "speech_audio_missing", nil)
			return true
		}
		hostVoice := m.voiceHostState()
		srv, err := hostVoice.ensureServer()
		if err != nil {
			m.respCode(c, false, "音频服务不可用: "+err.Error(), "voice_server_error", nil)
			return true
		}
		ticket, err := hostVoice.issueSpeechAudioTicket(func() ([]byte, string, error) {
			return data, ref.Mime, nil
		})
		if err != nil {
			m.respCode(c, false, "音频票据生成失败: "+err.Error(), "voice_server_error", nil)
			return true
		}
		audioURL := "http://" + srv.addr + "/speech/audio?ticket=" + url.QueryEscape(ticket)
		m.resp(c, true, "", map[string]any{
			"sha256": ref.SHA256, "mime": ref.Mime, "duration_ms": ref.DurationMs,
			"url": audioURL, "expires_in": int(voiceTicketTTL / time.Second),
		})
		return true

	case CmdSpeechSpeak:
		ws := str(c.Payload, "workspace")
		sid := str(c.Payload, "session_id")
		text := str(c.Payload, "text")
		if strings.TrimSpace(text) == "" {
			m.respCode(c, false, "text 为空", "speech_config_invalid", nil)
			return true
		}
		bs := m.speechSessionFor(ws, sid)
		if bs == nil || bs.speech == nil || bs.speech.closed.Load() {
			m.respCode(c, false, "语音播报未启用", "voice_not_enabled", nil)
			return true
		}
		respID := bs.speech.speakText(text)
		if respID == "" {
			m.respCode(c, false, "语音播报未启用", "voice_not_enabled", nil)
			return true
		}
		m.resp(c, true, "", map[string]any{"response_id": respID})
		return true
	}
	return false
}

// speechSessionFor 解析播报/音频命令的目标会话：显式 workspace+session_id 优先，
// 否则按 session_id 全工作区（含全局语音）查找。空 workspace 不得落到 m.get("", sid)
// （那会把 bridge cwd 当成项目装配）。
func (m *manager) speechSessionFor(ws, sid string) *bridgeSession {
	if strings.TrimSpace(sid) == "" {
		return nil
	}
	if strings.TrimSpace(ws) != "" {
		if bs := m.get(ws, sid); bs != nil {
			return bs
		}
	}
	return m.sessionByID(sid)
}

// applySpeechSettingsPayload 把命令 payload 合并进当前配置（缺省字段保持原值）。
func applySpeechSettingsPayload(cur speechSettings, p map[string]any) (speechSettings, error) {
	out := cur
	enabledProvided := false
	enabledVal := false
	if v, ok := p["enabled"].(bool); ok {
		enabledProvided = true
		enabledVal = v
		out.Enabled = v
	}
	modeProvided := false
	if v, ok := p["mode"].(string); ok {
		modeProvided = true
		mode := strings.TrimSpace(v)
		switch mode {
		case "", SpeechModeTextOnly, SpeechModeTextSpeech, SpeechModeRealtimeVoice:
			out.Mode = mode
		default:
			return out, fmt.Errorf("voice.mode 非法: %q", v)
		}
	}
	if !modeProvided && enabledProvided {
		if enabledVal {
			out.Mode = SpeechModeTextSpeech
		} else {
			out.Mode = SpeechModeTextOnly
		}
	}
	if out.Mode == "" {
		if out.Enabled {
			out.Mode = SpeechModeTextSpeech
		} else {
			out.Mode = SpeechModeTextOnly
		}
	}
	if out.Mode == SpeechModeTextSpeech || out.Mode == SpeechModeRealtimeVoice {
		out.Enabled = true
	}
	if v, ok := p["provider"].(string); ok {
		out.Provider = normalizeSpeechProviderName(v)
		if err := validateSpeechProviderName(out.Provider); err != nil {
			return out, err
		}
	}
	if v, ok := p["base_url"].(string); ok {
		out.TTSBaseURL = strings.TrimSpace(v)
	}
	if v, ok := p["workspace_id"].(string); ok {
		out.TTSWorkspaceID = strings.TrimSpace(v)
	}
	if v, ok := p["model"].(string); ok {
		out.Model = strings.TrimSpace(v)
	}
	if v, ok := p["voice_id"].(string); ok {
		out.VoiceID = strings.TrimSpace(v)
	}
	if v, ok := p["language"].(string); ok {
		out.Language = strings.TrimSpace(v)
	}
	if v, ok := p["instructions"].(string); ok {
		out.Instructions = strings.TrimSpace(v)
	}
	for _, k := range []string{"storage_format", "format"} {
		if v, ok := p[k].(string); ok {
			out.StorageFormat = strings.TrimSpace(v)
		}
	}
	for _, k := range []string{"storage_sample_rate", "sample_rate"} {
		if v, ok := p[k].(float64); ok {
			out.StorageSampleRate = int(v)
		}
	}
	for _, k := range []string{"storage_channels", "channels"} {
		if v, ok := p[k].(float64); ok {
			out.StorageChannels = int(v)
		}
	}
	if pm, ok := p["policy"].(map[string]any); ok {
		out.Policy = mergeSpeechPolicyPayload(out.Policy, pm)
	}
	// barge_in 缺省跟模式走（同 loadSpeechSettings）：切到 realtime_voice 而 payload
	// 没给 barge_in 时默认开（全双工）；显式 true/false 以 payload 为准。
	if v, ok := p["barge_in"].(bool); ok {
		out.BargeIn = v
	} else if modeProvided && out.Mode == SpeechModeRealtimeVoice {
		out.BargeIn = true
	}
	if v, ok := p["barge_in_vad"].(bool); ok {
		out.BargeInVAD = v
	}
	if ep, ok := p["endpointing"].(map[string]any); ok {
		cur := out.Endpointing
		if v, ok := ep["frame_ms"].(float64); ok {
			cur.FrameMs = int(v)
		}
		if v, ok := ep["speech_start_frames"].(float64); ok {
			cur.SpeechStartFrames = int(v)
		}
		if v, ok := ep["hangover_ms"].(float64); ok {
			cur.HangoverMs = int(v)
		}
		if v, ok := ep["silence_ms"].(float64); ok {
			cur.SilenceMs = int(v)
		}
		if v, ok := ep["min_speech_ms"].(float64); ok {
			cur.MinSpeechMs = int(v)
		}
		if v, ok := ep["max_utterance_ms"].(float64); ok {
			cur.MaxUtteranceMs = int(v)
		}
		if v, ok := ep["cooldown_ms"].(float64); ok {
			cur.CooldownMs = int(v)
		}
		if v, ok := ep["preroll_ms"].(float64); ok {
			cur.PrerollMs = int(v)
		}
		if v, ok := ep["energy_threshold"].(float64); ok {
			cur.EnergyThreshold = v
		}
		if v, ok := ep["adaptive"].(bool); ok {
			cur.Adaptive = v
		}
		cur = cur.Normalize()
		if err := cur.Validate(); err != nil {
			return out, err
		}
		out.Endpointing = cur
	}
	if asr, ok := p["asr"].(map[string]any); ok {
		if v, ok := asr["provider"].(string); ok {
			out.ASRProvider = normalizeSpeechProviderName(v)
			if err := validateSpeechProviderName(out.ASRProvider); err != nil {
				return out, err
			}
		}
		if v, ok := asr["model"].(string); ok {
			out.ASRModel = strings.TrimSpace(v)
		}
		if v, ok := asr["streaming"].(bool); ok {
			out.ASRStreaming = v
		}
		if v, ok := asr["realtime_model"].(string); ok {
			out.ASRRealtimeModel = strings.TrimSpace(v)
		}
		if v, ok := asr["realtime_base_url"].(string); ok {
			out.ASRRealtimeBaseURL = strings.TrimSpace(v)
		}
		if v, ok := asr["base_url"].(string); ok {
			out.ASRBaseURL = strings.TrimSpace(v)
		}
		if v, ok := asr["workspace_id"].(string); ok {
			out.ASRWorkspaceID = strings.TrimSpace(v)
		}
	}
	if out.Endpointing.FrameMs == 0 {
		out.Endpointing = out.Endpointing.Normalize()
	}
	// 语音助手专用 LLM（voice.llm）：provider/model/effort 都是可选的（空 = 跟随全局）。
	if llm, ok := p["llm"].(map[string]any); ok {
		if v, ok := llm["provider"].(string); ok {
			out.LLM.Provider = strings.TrimSpace(v)
		}
		if v, ok := llm["model"].(string); ok {
			out.LLM.Model = strings.TrimSpace(v)
		}
		if v, ok := llm["effort"].(string); ok {
			out.LLM.Effort = strings.TrimSpace(v)
		}
		if out.LLM.Effort != "" && !validReasoningEffort(out.LLM.Effort) {
			return out, fmt.Errorf("voice.llm.effort 非法: %q（可选 none|minimal|low|medium|high|xhigh|max，或留空跟随全局）", out.LLM.Effort)
		}
	}
	// 后台工作 Agent 的 LLM（voice.background.llm）：语义同 voice.llm（空 = 跟随全局）。
	if bg, ok := p["background"].(map[string]any); ok {
		if llm, ok := bg["llm"].(map[string]any); ok {
			if v, ok := llm["provider"].(string); ok {
				out.Background.Provider = strings.TrimSpace(v)
			}
			if v, ok := llm["model"].(string); ok {
				out.Background.Model = strings.TrimSpace(v)
			}
			if v, ok := llm["effort"].(string); ok {
				out.Background.Effort = strings.TrimSpace(v)
			}
			if out.Background.Effort != "" && !validReasoningEffort(out.Background.Effort) {
				return out, fmt.Errorf("voice.background.llm.effort 非法: %q（可选 none|minimal|low|medium|high|xhigh|max，或留空跟随全局）", out.Background.Effort)
			}
		}
	}
	// 归属门（voice.gate）：默认只开回声过滤；显式字段覆盖。
	if gate, ok := p["gate"].(map[string]any); ok {
		if v, ok := gate["echo"].(bool); ok {
			out.Gate.Echo = v
		}
		if v, ok := gate["low_confidence"].(float64); ok {
			if v < 0 || v > 1 {
				return out, fmt.Errorf("voice.gate.low_confidence 必须在 0..1 之间，收到 %v", v)
			}
			out.Gate.LowConfidence = v
		} else if v, ok := gate["low_confidence"].(int); ok {
			if v < 0 || v > 1 {
				return out, fmt.Errorf("voice.gate.low_confidence 必须在 0..1 之间，收到 %d", v)
			}
			out.Gate.LowConfidence = float64(v)
		}
		if v, ok := gate["backchannel_idle"].(bool); ok {
			out.Gate.BackchannelIdle = v
		}
		if v, ok := gate["ambient"].(bool); ok {
			out.Gate.Ambient = v
		}
	}
	return out, nil
}

func mergeSpeechPolicyPayload(cur speechPolicyConfig, p map[string]any) speechPolicyConfig {
	out := cur
	if v, ok := p["streaming"].(bool); ok {
		out.Streaming = &v
	}
	if v, ok := p["first_segment_length"].(float64); ok {
		out.FirstSegmentLength = int(v)
	}
	if v, ok := p["max_segment_length"].(float64); ok {
		out.MaxSegmentLength = int(v)
	}
	if v, ok := p["min_segment_length"].(float64); ok {
		out.MinSegmentLength = int(v)
	}
	if v, ok := p["max_wait_ms"].(float64); ok {
		out.MaxWaitMs = int64(v)
	}
	if v, ok := p["max_concurrent"].(float64); ok {
		out.MaxConcurrent = int(v)
	}
	if v, ok := p["global_max_concurrent"].(float64); ok {
		out.GlobalMaxConcurrent = int(v)
	}
	if v, ok := p["retry_count"].(float64); ok {
		n := int(v)
		out.RetryCount = &n
	}
	if v, ok := p["allow_partial_output"].(bool); ok {
		out.AllowPartialOutput = &v
	}
	if v, ok := p["speak_intermediate"].(bool); ok {
		out.SpeakIntermediate = &v
	}
	if v, ok := p["failure_policy"].(string); ok {
		out.FailurePolicy = v
	}
	if v, ok := p["first_audio_timeout_ms"].(float64); ok {
		out.FirstAudioTimeoutMs = int64(v)
	}
	if v, ok := p["stream_stall_timeout_ms"].(float64); ok {
		out.StreamStallTimeoutMs = int64(v)
	}
	if v, ok := p["segment_timeout_ms"].(float64); ok {
		out.SegmentTimeoutMs = int64(v)
	}
	if v, ok := p["url_policy"].(string); ok {
		out.URLPolicy = v
	}
	return out
}

func speechSettingsPayload(s speechSettings, hasKey bool) map[string]any {
	p := s.toSpeechPolicy()
	return map[string]any{
		"enabled":             s.Enabled,
		"mode":                s.Mode,
		"provider":            s.Provider,
		"model":               s.Model,
		"voice_id":            s.VoiceID,
		"language":            s.Language,
		"instructions":        s.Instructions,
		"storage_format":      s.StorageFormat,
		"storage_sample_rate": s.StorageSampleRate,
		"storage_channels":    s.StorageChannels,
		"base_url":            s.TTSBaseURL,
		"workspace_id":        s.TTSWorkspaceID,
		"has_key":             hasKey,
		"barge_in":            s.BargeIn,
		"barge_in_vad":        s.BargeInVAD,
		"endpointing": map[string]any{
			"frame_ms": s.Endpointing.FrameMs, "speech_start_frames": s.Endpointing.SpeechStartFrames,
			"hangover_ms": s.Endpointing.HangoverMs, "silence_ms": s.Endpointing.SilenceMs,
			"min_speech_ms": s.Endpointing.MinSpeechMs, "max_utterance_ms": s.Endpointing.MaxUtteranceMs,
			"cooldown_ms": s.Endpointing.CooldownMs, "preroll_ms": s.Endpointing.PrerollMs,
			"energy_threshold": s.Endpointing.EnergyThreshold, "adaptive": s.Endpointing.Adaptive,
		},
		"asr": map[string]any{
			"provider": s.ASRProvider, "model": s.ASRModel, "streaming": s.ASRStreaming,
			"realtime_model":    s.ASRRealtimeModel,
			"realtime_base_url": s.ASRRealtimeBaseURL,
			"base_url":          s.ASRBaseURL, "workspace_id": s.ASRWorkspaceID,
		},
		"llm": map[string]any{
			"provider": s.LLM.Provider, "model": s.LLM.Model, "effort": s.LLM.Effort,
		},
		"background": map[string]any{
			"llm": map[string]any{
				"provider": s.Background.Provider, "model": s.Background.Model, "effort": s.Background.Effort,
			},
		},
		"gate": map[string]any{
			"echo": s.Gate.Echo, "low_confidence": s.Gate.LowConfidence,
			"backchannel_idle": s.Gate.BackchannelIdle, "ambient": s.Gate.Ambient,
		},
		"policy": map[string]any{
			"streaming":               p.Streaming,
			"first_segment_length":    p.FirstSegmentLength,
			"max_segment_length":      p.MaxSegmentLength,
			"min_segment_length":      p.MinSegmentLength,
			"max_wait_ms":             p.MaxWaitDuration.Milliseconds(),
			"max_concurrent":          p.MaxConcurrent,
			"global_max_concurrent":   p.GlobalMaxConcurrent,
			"retry_count":             p.RetryCount,
			"allow_partial_output":    p.AllowPartialOutput,
			"speak_intermediate":      p.SpeakIntermediate,
			"failure_policy":          string(p.FailurePolicy),
			"first_audio_timeout_ms":  p.FirstAudioTimeout.Milliseconds(),
			"stream_stall_timeout_ms": p.StreamStallTimeout.Milliseconds(),
			"segment_timeout_ms":      p.SegmentTimeout.Milliseconds(),
			"url_policy":              p.URLPolicy,
		},
	}
}

func speechRefFromPayload(p map[string]any) (core.MediaRef, error) {
	get := func(k string) any {
		if p == nil {
			return nil
		}
		if m, ok := p["ref"].(map[string]any); ok {
			if v, ok := m[k]; ok {
				return v
			}
		}
		return p[k]
	}
	sha, _ := get("sha256").(string)
	mime, _ := get("mime").(string)
	if sha == "" || mime == "" {
		return core.MediaRef{}, fmt.Errorf("缺少音频引用 sha256/mime")
	}
	bytes := int64(0)
	if v, ok := get("bytes").(float64); ok {
		bytes = int64(v)
	}
	dur := int64(0)
	if v, ok := get("duration_ms").(float64); ok {
		dur = int64(v)
	}
	alt, _ := get("alt").(string)
	if strings.TrimSpace(alt) == "" {
		alt = "语音合成片段"
	}
	return core.NewAudioRef(sha, mime, bytes, dur, alt)
}
