package main

// 语音/播报配置（settings.json 的 voice 段；04 §2.2）。
// 与 browser_engine/image_gen 同一模式：bridge 只读 settings.json，客户端负责落盘；
// reload_settings / speech_config_set 热更新内存。默认 text_only（零语音路径）。

import (
	"encoding/json"
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/seven7628/hai-harness/speech"
	"github.com/seven7628/hai-harness/speech/tts"
	"github.com/seven7628/hai-harness/voice"
	voiceasr "github.com/seven7628/hai-harness/voice/asr"
)

const (
	SpeechModeTextOnly      = "text_only"
	SpeechModeTextSpeech    = "text_speech"
	SpeechModeRealtimeVoice = "realtime_voice"
)

type speechPolicyConfig struct {
	Streaming            *bool  `json:"streaming"`
	FirstSegmentLength   int    `json:"first_segment_length"`
	MaxSegmentLength     int    `json:"max_segment_length"`
	MinSegmentLength     int    `json:"min_segment_length"`
	MaxWaitMs            int64  `json:"max_wait_ms"`
	MaxConcurrent        int    `json:"max_concurrent"`
	GlobalMaxConcurrent  int    `json:"global_max_concurrent"`
	RetryCount           *int   `json:"retry_count"`
	AllowPartialOutput   *bool  `json:"allow_partial_output"`
	SpeakIntermediate    *bool  `json:"speak_intermediate"`
	FailurePolicy        string `json:"failure_policy"`
	FirstAudioTimeoutMs  int64  `json:"first_audio_timeout_ms"`
	StreamStallTimeoutMs int64  `json:"stream_stall_timeout_ms"`
	SegmentTimeoutMs     int64  `json:"segment_timeout_ms"`
	URLPolicy            string `json:"url_policy"`
}

// voiceLLMConfig 语音助手专用 LLM（settings.voice.llm）：只作用于全局语音会话（voice.global）。
// 语音对话要低延迟（常关思考），跟聊天用的强模型不是同一个诉求，所以单独一层；
// 空字段 = 跟随全局（active provider / 最近选的模型 / 低档）。
type voiceLLMConfig struct {
	Provider string `json:"provider"`
	Model    string `json:"model"`
	Effort   string `json:"effort"`
}

// validReasoningEffort 思考档位合法值（与 provider.ReasoningEffortLevel 同一集合）。
func validReasoningEffort(e string) bool {
	switch e {
	case "none", "minimal", "low", "medium", "high", "xhigh", "max":
		return true
	}
	return false
}

type speechSettings struct {
	Enabled           bool
	Mode              string
	Provider          string
	Model             string
	VoiceID           string
	Language          string
	Instructions      string
	StorageFormat     string
	StorageSampleRate int
	StorageChannels   int
	Policy            speechPolicyConfig
	// LLM 语音助手专用 Provider+Model+Effort（voice.llm）；全局语音会话装配时用它，
	// 而不是全局 active / preferredModel。空 = 跟随全局。
	LLM voiceLLMConfig
	// Background 后台工作 Agent 的 LLM（voice.background.llm）：语音前台把长任务交给它
	// 异步执行（完整工具面）；空字段 = 跟随全局 active / 首选模型 / 低档。
	Background voiceLLMConfig
	// DashScope 等真实 provider 的端点/工作空间（非秘密；密钥仍只走宿主内存注入）。
	TTSBaseURL     string
	TTSWorkspaceID string

	// realtime_voice 配置；barge_in 缺省 = 开（播报期可被打断：默认关键字打断；
	// 打开 barge_in_vad 且客户端声明 AEC 才走 VAD 自动打断融合路，见 voice/actor_bargein.go）。
	BargeIn bool
	// BargeInVAD VAD 自动打断（直接开口就打断）的显式开关，默认关：外放 + 开放空间
	// 下话筒会把 TTS 回流与环境人声当人声，播报刚起就自打断（2026-12 报障）。
	BargeInVAD     bool
	Endpointing    voice.EndpointingConfig
	ASRProvider    string
	ASRModel       string
	ASRStreaming   bool
	ASRBaseURL     string
	ASRWorkspaceID string
	// ASRRealtimeModel 是 live-input 真流式（/v1/realtime）的流式模型（voice.asr.realtime_model）：
	// 空 = 不启用（停在伪流式/整段）；配了（如 x-asr-zh-en-480ms，或 mlx 的流式模型名）
	// 说话中的回显走模型级增量解码（append-only），终稿仍由 ASRModel（Qwen3-ASR）整段转写。
	ASRRealtimeModel string
	// ASRRealtimeBaseURL 是 /v1/realtime 服务地址（voice.asr.realtime_base_url）：
	// 本机流式后端 sidecar 跑在 8001（X-ASR sherpa-onnx sidecar）；空 = 与 ASRBaseURL 同址。
	ASRRealtimeBaseURL string

	// Gate 语音归属门（echo/low_conf/backchannel/ambient），见 voice/gate.go。
	Gate voiceGateSettings
}

// voiceGateSettings settings.json 的 voice.gate 段（规则默认保守：只开回声过滤）。
type voiceGateSettings struct {
	Echo            bool
	LowConfidence   float64
	BackchannelIdle bool
	Ambient         bool
}

// speechSettingsFile 只用于解析 settings.json；与 speechSettings 分开以保留
// “缺键 = 默认值”的语义（bool 指针/零值不覆盖默认）。
type speechSettingsFile struct {
	Voice *struct {
		Enabled     bool   `json:"enabled"`
		Mode        string `json:"mode"`
		BargeIn     *bool  `json:"barge_in"`
		BargeInVAD  *bool  `json:"barge_in_vad"`
		Endpointing *struct {
			Vad               string  `json:"vad"`
			FrameMs           int     `json:"frame_ms"`
			SpeechStartFrames int     `json:"speech_start_frames"`
			HangoverMs        int     `json:"hangover_ms"`
			SilenceMs         int     `json:"silence_ms"`
			MinSpeechMs       int     `json:"min_speech_ms"`
			MaxUtteranceMs    int     `json:"max_utterance_ms"`
			CooldownMs        int     `json:"cooldown_ms"`
			PrerollMs         int     `json:"preroll_ms"`
			EnergyThreshold   float64 `json:"energy_threshold"`
			Adaptive          bool    `json:"adaptive"`
		} `json:"endpointing"`
		ASR *struct {
			Provider        string `json:"provider"`
			Model           string `json:"model"`
			Streaming       bool   `json:"streaming"`
			RealtimeModel   string `json:"realtime_model"`
			RealtimeBaseURL string `json:"realtime_base_url"`
			BaseURL         string `json:"base_url"`
			WorkspaceID     string `json:"workspace_id"`
		} `json:"asr"`
		Speech *struct {
			Provider          string             `json:"provider"`
			Model             string             `json:"model"`
			VoiceID           string             `json:"voice_id"`
			Language          string             `json:"language"`
			Instructions      string             `json:"instructions"`
			StorageFormat     string             `json:"storage_format"`
			StorageSampleRate int                `json:"storage_sample_rate"`
			StorageChannels   int                `json:"storage_channels"`
			Policy            speechPolicyConfig `json:"policy"`
			BaseURL           string             `json:"base_url"`
			WorkspaceID       string             `json:"workspace_id"`
		} `json:"speech"`
		LLM *struct {
			Provider string `json:"provider"`
			Model    string `json:"model"`
			Effort   string `json:"effort"`
		} `json:"llm"`
		Background *struct {
			LLM *struct {
				Provider string `json:"provider"`
				Model    string `json:"model"`
				Effort   string `json:"effort"`
			} `json:"llm"`
		} `json:"background"`
		Gate *struct {
			Echo            *bool   `json:"echo"`
			LowConfidence   float64 `json:"low_confidence"`
			BackchannelIdle bool    `json:"backchannel_idle"`
			Ambient         bool    `json:"ambient"`
		} `json:"gate"`
	} `json:"voice"`
}

// loadSpeechSettings 读取 settings.json 的 voice 段。缺失/坏 JSON → 默认 text_only。
func loadSpeechSettings() (speechSettings, error) {
	out := speechSettings{Mode: SpeechModeTextOnly, Gate: voiceGateSettings{Echo: true}}
	raw, err := os.ReadFile(homeCfgPath("settings.json"))
	if err != nil {
		return out, nil
	}
	var outer speechSettingsFile
	if err := json.Unmarshal(raw, &outer); err != nil {
		return out, fmt.Errorf("settings.json 不是合法 JSON: %w", err)
	}
	if outer.Voice == nil {
		return out, nil
	}
	v := outer.Voice
	mode := strings.TrimSpace(v.Mode)
	switch mode {
	case "":
		if v.Enabled {
			mode = SpeechModeTextSpeech
		} else {
			mode = SpeechModeTextOnly
		}
	case SpeechModeTextOnly, SpeechModeTextSpeech, SpeechModeRealtimeVoice:
	default:
		return out, fmt.Errorf("voice.mode 非法: %q（可选 text_only|text_speech|realtime_voice）", v.Mode)
	}
	out.Mode = mode
	out.Enabled = v.Enabled || mode == SpeechModeTextSpeech || mode == SpeechModeRealtimeVoice
	// barge_in 缺省跟模式走：realtime_voice 默认开（全双工，播报期可直接打断），
	// 显式 false 仍然尊重 = 半双工（播报期丢麦）。
	if v.BargeIn != nil {
		out.BargeIn = *v.BargeIn
	} else {
		out.BargeIn = mode == SpeechModeRealtimeVoice
	}
	if v.BargeInVAD != nil {
		out.BargeInVAD = *v.BargeInVAD
	}
	if v.Endpointing != nil {
		ep := v.Endpointing
		out.Endpointing = voice.EndpointingConfig{
			Vad:     strings.TrimSpace(ep.Vad),
			FrameMs: ep.FrameMs, SpeechStartFrames: ep.SpeechStartFrames,
			HangoverMs: ep.HangoverMs, SilenceMs: ep.SilenceMs,
			MinSpeechMs: ep.MinSpeechMs, MaxUtteranceMs: ep.MaxUtteranceMs,
			CooldownMs: ep.CooldownMs, PrerollMs: ep.PrerollMs,
			EnergyThreshold: ep.EnergyThreshold, Adaptive: ep.Adaptive,
		}.Normalize()
	}
	if v.ASR != nil {
		out.ASRProvider = normalizeSpeechProviderName(v.ASR.Provider)
		out.ASRModel = strings.TrimSpace(v.ASR.Model)
		out.ASRStreaming = v.ASR.Streaming
		out.ASRBaseURL = strings.TrimSpace(v.ASR.BaseURL)
		out.ASRWorkspaceID = strings.TrimSpace(v.ASR.WorkspaceID)
		out.ASRRealtimeModel = strings.TrimSpace(v.ASR.RealtimeModel)
		out.ASRRealtimeBaseURL = strings.TrimSpace(v.ASR.RealtimeBaseURL)
	}
	if out.Endpointing.FrameMs == 0 {
		out.Endpointing = voice.EndpointingConfig{}.Normalize()
	}
	if v.Speech != nil {
		sp := v.Speech
		out.Provider = normalizeSpeechProviderName(sp.Provider)
		out.Model = strings.TrimSpace(sp.Model)
		out.VoiceID = strings.TrimSpace(sp.VoiceID)
		out.Language = strings.TrimSpace(sp.Language)
		out.Instructions = strings.TrimSpace(sp.Instructions)
		out.StorageFormat = strings.TrimSpace(sp.StorageFormat)
		out.StorageSampleRate = sp.StorageSampleRate
		out.StorageChannels = sp.StorageChannels
		out.Policy = sp.Policy
		out.TTSBaseURL = strings.TrimSpace(sp.BaseURL)
		out.TTSWorkspaceID = strings.TrimSpace(sp.WorkspaceID)
	}
	if v.LLM != nil {
		out.LLM = voiceLLMConfig{
			Provider: strings.TrimSpace(v.LLM.Provider),
			Model:    strings.TrimSpace(v.LLM.Model),
			Effort:   strings.TrimSpace(v.LLM.Effort),
		}
	}
	if v.Background != nil && v.Background.LLM != nil {
		out.Background = voiceLLMConfig{
			Provider: strings.TrimSpace(v.Background.LLM.Provider),
			Model:    strings.TrimSpace(v.Background.LLM.Model),
			Effort:   strings.TrimSpace(v.Background.LLM.Effort),
		}
	}
	// 归属门默认保守：只开回声过滤（其余显式配置才开）。
	out.Gate = voiceGateSettings{Echo: true}
	if v.Gate != nil {
		if v.Gate.Echo != nil {
			out.Gate.Echo = *v.Gate.Echo
		}
		out.Gate.LowConfidence = v.Gate.LowConfidence
		out.Gate.BackchannelIdle = v.Gate.BackchannelIdle
		out.Gate.Ambient = v.Gate.Ambient
	}
	return out, nil
}

// toSpeechPolicy 把 settings 配置映射为领域策略（缺省走 DefaultPolicy）。
func (s speechSettings) toSpeechPolicy() speech.SpeechPolicy {
	p := speech.DefaultPolicy()
	p.Enabled = s.Enabled
	c := s.Policy
	// realtime_voice 的首段策略：实测（2026-12-17，阿里云 qwen3-tts-flash）把
	// first=8 / min=4 / max_wait=150ms 相对默认 24/6/300ms 可将首声 1111ms→780ms
	//（中位数，-30%），两段并行合成同时完成。用户显式配置 policy 时以用户值为准。
	if s.Mode == SpeechModeRealtimeVoice {
		p.FirstSegmentLength = 8
		p.MinSegmentLength = 4
		p.MaxWaitDuration = 150 * time.Millisecond
	}
	// 本机 mlx_audio TTS（非流式、RTF≈0.55、单次合成 ~0.5s 固定开销 + ~0.1s/字）的默认 profile：
	//   - 首段更短（first=8 / min=2 / max=15）：强边界短句（「你好！」）能直接成为首段
	//     （实测首声 ~0.6s；min=4 要等第一个逗号 ~2.0s），后续段按逗号切小，串行合成也跟得上播放。
	//   - MaxConcurrent=1：mlx_audio.server 会把同一批到达的同音色请求合成一批生成，短段被长段
	//     拖慢（实测「你好！」单独 796ms，同毫秒并发 2398ms）；RTF<1，串行足够跟上播放。
	// 显式配置（settings.voice.speech.policy）仍然优先（在下方逐个覆盖）。
	if normalizeSpeechProviderName(s.Provider) == "mlx_audio" {
		if c.FirstSegmentLength <= 0 {
			p.FirstSegmentLength = 8
		}
		if c.MinSegmentLength <= 0 {
			p.MinSegmentLength = 2
		}
		if c.MaxSegmentLength <= 0 {
			p.MaxSegmentLength = 15
		}
		if c.MaxConcurrent <= 0 {
			p.MaxConcurrent = 1
		}
	}
	// 段内流式（每 ~0.32s 一片、首片就能出声）：本机 mlx_audio 起默认开；显式配置仍然优先。
	if c.Streaming != nil {
		p.Streaming = *c.Streaming
	} else if normalizeSpeechProviderName(s.Provider) == "mlx_audio" {
		p.Streaming = true
	}
	if c.FirstSegmentLength > 0 {
		p.FirstSegmentLength = c.FirstSegmentLength
	}
	if c.MaxSegmentLength > 0 {
		p.MaxSegmentLength = c.MaxSegmentLength
	}
	if c.MinSegmentLength > 0 {
		p.MinSegmentLength = c.MinSegmentLength
	}
	if c.MaxWaitMs > 0 {
		p.MaxWaitDuration = time.Duration(c.MaxWaitMs) * time.Millisecond
	}
	if c.MaxConcurrent > 0 {
		p.MaxConcurrent = c.MaxConcurrent
	}
	if c.GlobalMaxConcurrent > 0 {
		p.GlobalMaxConcurrent = c.GlobalMaxConcurrent
	}
	if c.RetryCount != nil && *c.RetryCount >= 0 {
		p.RetryCount = *c.RetryCount
	}
	if c.AllowPartialOutput != nil {
		p.AllowPartialOutput = *c.AllowPartialOutput
	}
	if c.SpeakIntermediate != nil {
		p.SpeakIntermediate = *c.SpeakIntermediate
	}
	if c.FailurePolicy != "" {
		p.FailurePolicy = speech.FailurePolicy(c.FailurePolicy)
	}
	if c.FirstAudioTimeoutMs > 0 {
		p.FirstAudioTimeout = time.Duration(c.FirstAudioTimeoutMs) * time.Millisecond
	}
	if c.StreamStallTimeoutMs > 0 {
		p.StreamStallTimeout = time.Duration(c.StreamStallTimeoutMs) * time.Millisecond
	}
	if c.SegmentTimeoutMs > 0 {
		p.SegmentTimeout = time.Duration(c.SegmentTimeoutMs) * time.Millisecond
	}
	if c.URLPolicy != "" {
		p.URLPolicy = c.URLPolicy
	}
	return p.Normalize()
}

func (s speechSettings) toVoiceSpec() speech.VoiceSpec {
	v := speech.VoiceSpec{
		Provider:     s.Provider,
		Model:        s.Model,
		VoiceID:      s.VoiceID,
		Language:     s.Language,
		Instructions: s.Instructions,
		Format:       s.StorageFormat,
		SampleRate:   s.StorageSampleRate,
		Channels:     s.StorageChannels,
	}
	if v.Provider == "" {
		v.Provider = "fake"
	}
	if v.Model == "" {
		switch v.Provider {
		case "aliyun_dashscope":
			v.Model = "qwen3-tts-flash"
		case "mlx_audio":
			// 本机模型没有通用路径，留空由构造器给出可执行的配置错误。
		default:
			v.Model = "fake-tts"
		}
	}
	if v.VoiceID == "" {
		if v.Provider == "mlx_audio" {
			v.VoiceID = "Vivian"
		} else {
			v.VoiceID = "Cherry"
		}
	}
	if v.Format == "" {
		// P1 尚未接入 Opus 编码器：默认 wav（Chromium 可播放）；存储格式仍按配置协商。
		v.Format = "wav"
	}
	return v.Normalize()
}

// normalizeSpeechProviderName 统一 provider 别名；未知值原样保留，交给构造器报错。
func normalizeSpeechProviderName(name string) string {
	switch strings.ToLower(strings.TrimSpace(name)) {
	case "aliyun", "dashscope", "aliyun_dashscope":
		return "aliyun_dashscope"
	case "mlx", "mlx-audio", "mlx_audio", "local_mlx":
		return "mlx_audio"
	default:
		return strings.ToLower(strings.TrimSpace(name))
	}
}

func validateSpeechProviderName(name string) error {
	switch normalizeSpeechProviderName(name) {
	case "", "fake", "aliyun_dashscope", "mlx_audio":
		return nil
	default:
		return fmt.Errorf("speech provider %q 尚未接入（支持 fake|aliyun_dashscope|mlx_audio）", name)
	}
}

// newSpeechProvider 根据配置构造 TTS 适配器：fake（离线）或阿里云百炼
// aliyun_dashscope（qwen3-tts-flash，native HTTP 生成音频 URL → 下载）。
// apiKey 只存在内存（由宿主命令注入），不落 settings/日志/事件。
func newSpeechProvider(s speechSettings, apiKey string) (speech.TTSProvider, error) {
	prov := normalizeSpeechProviderName(s.Provider)
	switch prov {
	case "", "fake":
		return tts.NewFakeProvider(tts.FakeConfig{Name: "fake"}), nil
	case "aliyun_dashscope":
		return tts.NewAliyunDashScopeProvider(tts.AliyunDashScopeConfig{
			APIKey:      apiKey,
			BaseURL:     s.TTSBaseURL,
			WorkspaceID: s.TTSWorkspaceID,
		}), nil
	case "mlx_audio":
		model := strings.TrimSpace(s.Model)
		if model == "" || model == "fake-tts" {
			return nil, fmt.Errorf("mlx_audio tts: 需要配置 model（本机 Qwen3-TTS 模型目录，例如 ~/workspace/local-speech/models/Qwen3-TTS-12Hz-0.6B-CustomVoice-8bit）")
		}
		return tts.NewMLXAudioProvider(tts.MLXAudioConfig{
			BaseURL: s.TTSBaseURL,
			Model:   model,
		}), nil
	default:
		return nil, fmt.Errorf("speech provider %q 尚未接入（支持 fake|aliyun_dashscope|mlx_audio）", prov)
	}
}

// newASRProvider 构造 ASR 适配器：fake（离线）或阿里云百炼 aliyun_dashscope
// （qwen3-asr-flash，OpenAI 兼容 chat/completions 的 Base64 input_audio）。
func newASRProvider(s speechSettings, apiKey string) (voice.ASRProvider, error) {
	prov := normalizeSpeechProviderName(s.ASRProvider)
	switch prov {
	case "", "fake":
		return voiceasr.NewFakeProvider(), nil
	case "aliyun_dashscope":
		model := strings.TrimSpace(s.ASRModel)
		if model == "" {
			model = "qwen3-asr-flash"
		}
		return voiceasr.NewAliyunDashScopeProvider(voiceasr.AliyunDashScopeConfig{
			APIKey:      apiKey,
			BaseURL:     s.ASRBaseURL,
			WorkspaceID: s.ASRWorkspaceID,
			Model:       model,
		}), nil
	case "mlx_audio":
		model := strings.TrimSpace(s.ASRModel)
		if model == "" || model == "fake-asr" {
			return nil, fmt.Errorf("mlx_audio asr: 需要配置 model（本机 Qwen3-ASR 模型目录，例如 ~/workspace/local-speech/models/Qwen3-ASR-0.6B-8bit）")
		}
		return voiceasr.NewMLXAudioProvider(voiceasr.MLXAudioConfig{
			BaseURL:         s.ASRBaseURL,
			Model:           model,
			RealtimeModel:   s.ASRRealtimeModel,
			RealtimeBaseURL: s.ASRRealtimeBaseURL,
		}), nil
	default:
		return nil, fmt.Errorf("asr provider %q 尚未接入（支持 fake|aliyun_dashscope|mlx_audio）", prov)
	}
}

// speechAudioRoot 音频资产目录（语音本地存储，不进 media.Store）。
func speechAudioRoot() string {
	return homeCfgPath("voice/speech")
}
