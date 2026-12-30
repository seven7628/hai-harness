package voice

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/seven7628/hai-harness/core"
)

// ─────────────────────────────── config ───────────────────────────────

// 前端判据名（EndpointingConfig.Vad）。
const (
	// VadSilero 是默认：内嵌 Silero VNN（16 kHz 单声道；噪声 0 帧误判、小音量不漏检）。
	VadSilero = "silero"
	// VadEnergy 是原有 RMS 能量阈值（其他采样率/声道数会强制退到它）。
	VadEnergy = "energy"
)

type EndpointingConfig struct {
	// Vad 选前端判据：""/"silero"（默认）或 "energy"。其它值 Validate 拒绝。
	// Silero 需要 16 kHz 单声道，别的格式由 NewVAD 退到 energy。
	Vad               string `json:"vad,omitempty"`
	FrameMs           int    `json:"frame_ms,omitempty"`
	SpeechStartFrames int    `json:"speech_start_frames,omitempty"`
	HangoverMs        int    `json:"hangover_ms,omitempty"`
	SilenceMs         int    `json:"silence_ms,omitempty"`
	MinSpeechMs       int    `json:"min_speech_ms,omitempty"`
	MaxUtteranceMs    int    `json:"max_utterance_ms,omitempty"`
	CooldownMs        int    `json:"cooldown_ms,omitempty"`
	PrerollMs         int    `json:"preroll_ms,omitempty"`
	// EnergyThreshold 是 RMS 阈值（PCM16 归一化到 [-1,1] 后）。0 = 归一化为默认 0.02。
	EnergyThreshold float64 `json:"energy_threshold,omitempty"`
	Adaptive        bool    `json:"adaptive,omitempty"`
}

func (c EndpointingConfig) Normalize() EndpointingConfig {
	if c.Vad == "" {
		c.Vad = VadSilero
	}
	if c.FrameMs <= 0 {
		c.FrameMs = 20
	}
	if c.SpeechStartFrames <= 0 {
		c.SpeechStartFrames = 3
	}
	if c.HangoverMs <= 0 {
		c.HangoverMs = 250
	}
	if c.SilenceMs <= 0 {
		// 静音下限取决于判据：
		//   - energy（RMS）：400ms —— 350 紧贴真实录音的句内停顿（fixtures/short.wav
		//     340ms、medium.wav 320ms），一帧噪声就会切句；
		//   - silero：350ms —— 帧长 32ms（11 帧 = 352ms）。2026-12 实测真实语句的
		//     句内停顿可达 320ms（fixtures/zh2.wav「…发布计划，」后 320ms 静音），
		//     300ms（10 帧 = 320ms）正好在句内停顿处切句（一句话被拆成两次回复）；
		//     350ms 只多等一帧（+32ms/轮）就越过这类停顿。200ms 会把短句切两段。
		if IsSileroVad(c.Vad) {
			c.SilenceMs = 350
		} else {
			c.SilenceMs = 400
		}
	}
	if c.MinSpeechMs <= 0 {
		c.MinSpeechMs = 200
	}
	if c.MaxUtteranceMs <= 0 {
		c.MaxUtteranceMs = 30000
	}
	if c.CooldownMs < 0 {
		c.CooldownMs = 0
	}
	if c.CooldownMs == 0 {
		c.CooldownMs = 300
	}
	if c.PrerollMs <= 0 {
		c.PrerollMs = 300
	}
	if c.EnergyThreshold <= 0 {
		c.EnergyThreshold = 0.02
	}
	return c
}

// IsSileroVad 报告该配置是否走 Silero 前端（空值 = 默认）。
func IsSileroVad(vad string) bool { return vad == "" || vad == VadSilero }

func (c EndpointingConfig) Validate() error {
	switch c.Vad {
	case "", VadSilero, VadEnergy:
	default:
		return fmt.Errorf("endpointing.vad must be %q or %q, got %q", VadSilero, VadEnergy, c.Vad)
	}
	if c.FrameMs <= 0 || c.FrameMs > 100 {
		return fmt.Errorf("endpointing.frame_ms must be 1..100, got %d", c.FrameMs)
	}
	if c.SilenceMs < 0 || c.SilenceMs > 5000 {
		return fmt.Errorf("endpointing.silence_ms must be 0..5000, got %d", c.SilenceMs)
	}
	if c.MinSpeechMs < 0 || c.MaxUtteranceMs <= 0 {
		return fmt.Errorf("invalid endpointing speech durations")
	}
	return nil
}

type SessionConfig struct {
	VoiceSessionID string
	Workspace      string
	AgentSessionID string
	Mode           string
	// BargeIn 允许播报期被用户打断（半双工关闭时播报期丢麦）。
	BargeIn bool
	// BargeInVAD 打开 VAD 自动打断（融合路：Silero 语音概率 + 频谱 + 回声门，
	// 播报时直接开口即可打断）。默认关 = 只认关键字：外放 + 开放空间下 Mac 话筒
	// 会收到自己的 TTS 回流和环境人声，Silero 判它们也是语音，播报刚起 200ms 就
	// 会自己把自己打断（2026-12 报障）。开了还必须客户端声明 AEC 才生效。
	BargeInVAD    bool
	Endpointing   EndpointingConfig
	InstanceEpoch uint64
	SealWindow    time.Duration
	ResumeGrace   time.Duration
	ASRTimeout    time.Duration
	// PartialASRInterval 说话过程中的增量转写间隔（0 = 关闭）。
	// 每过一个间隔就把当前 utterance 快照重转一次并发 voice.transcript.partial，
	// 只服务「边说话边出字」的回显：不提交回合、不落账本，最终文本仍走
	// speech.ended → ASR → voice.transcript.final。
	PartialASRInterval time.Duration
	// PartialASRMinAudio 增量转写的最小音频时长（默认 300ms：更短的重转没有意义）。
	PartialASRMinAudio time.Duration
	// PartialASRStreaming 打开结果侧流式增量转写（默认关 = 原有伪流式：每个间隔把快照
	// 整段重转一次）。开着也仍需 provider 协商通过（能力位 + ASRStreamProvider 接口），
	// 否则自动退回伪流式；流式失败/超时静默降级，不影响收音与最终文本。
	PartialASRStreaming bool
	// RealtimeASR 打开 live-input 真流式增量转写（/v1/realtime WebSocket）：一次说话
	// 一条会话，每帧 PCM 持续喂进去，模型增量解码出 append-only 文本（确认过的字不会
	// 被重转改写）。开着仍需 provider 协商通过（能力位 + ASRRealtimeProvider，例如
	// mlx_audio 配了 realtime_model）；协商不成立/会话失败自动回落伪流式/整段。
	// 只影响回显与语义端点提示；终稿仍走端点后的整段 ASR（Qwen3-ASR 更准）。
	RealtimeASR bool
	// SemanticEndpoint 打开语义端点：用增量转写文本的形态（句末标点/语气词 vs 逗号/连接词）
	// 改写本次端点的静音阈值——说完了提前收，话没说完多等一点（见 endpoint_semantic.go）。
	// 需要 PartialASRInterval>0 且有 ASR；ASR 不吐标点时自然退化成基础阈值。
	SemanticEndpoint bool
	// SemanticCompleteMs 弱完成（语气词：吗/呢/吧…）的静音阈值，默认 280ms。
	SemanticCompleteMs int
	// SemanticStrongMs 强句末（。？！!?…）的静音阈值，默认 180ms。
	SemanticStrongMs   int
	SemanticContinueMs int
	// SpeculativeASR 打开投机终稿：强/弱句末 + 静音达到 SpeculativeASRProbeMs 时，
	// 对当前 utterance 快照提前发一次整段 ASR；端点到来时若语音内容未变（期间没有
	// 新语音帧）直接复用结果，省掉端点后的整段 ASR 等待；变了就丢弃重跑。
	SpeculativeASR bool
	// SpeculativeASRProbeMs 触发投机终稿所需的静音时长（默认 120ms）。
	SpeculativeASRProbeMs int
	// Gate 语音归属门（echo / low_conf / backchannel / ambient），见 gate.go。
	Gate                  GateConfig
	MaxInFlightChunks     int
	DeliveryCreditTimeout time.Duration
	Mock                  bool
	InputQueueSize        int
	MaxAudioQueueFrames   int
	MaxControlRing        int
	Clock                 Clock
	IDs                   IDGenerator
	Persistence           bool
	// OnPersistError is called (from the persistence goroutine) when a snapshot
	// append fails or the persistence queue overflows. The host maps it to a
	// voice_event error + stderr; it must not block the actor.
	OnPersistError func(code, message string)
}

func (c SessionConfig) Normalize() SessionConfig {
	c.Endpointing = c.Endpointing.Normalize()
	if c.Mode == "" {
		c.Mode = "realtime_voice"
	}
	if c.SealWindow <= 0 {
		c.SealWindow = 500 * time.Millisecond
	}
	if c.ResumeGrace <= 0 {
		c.ResumeGrace = 45 * time.Second
	}
	if c.ASRTimeout <= 0 {
		c.ASRTimeout = 30 * time.Second
	}
	if c.PartialASRMinAudio <= 0 {
		c.PartialASRMinAudio = 300 * time.Millisecond
	}
	if c.SemanticCompleteMs <= 0 {
		c.SemanticCompleteMs = 280
	}
	if c.SemanticStrongMs <= 0 {
		c.SemanticStrongMs = 180
	}
	if c.SemanticContinueMs <= 0 {
		c.SemanticContinueMs = 600
	}
	if c.SpeculativeASRProbeMs <= 0 {
		c.SpeculativeASRProbeMs = 120
	}
	c.Gate = c.Gate.Normalize()
	if c.MaxInFlightChunks <= 0 {
		c.MaxInFlightChunks = 4
	}
	if c.DeliveryCreditTimeout <= 0 {
		c.DeliveryCreditTimeout = 15 * time.Second
	}
	if c.InputQueueSize <= 0 {
		c.InputQueueSize = 256
	}
	if c.MaxAudioQueueFrames <= 0 {
		c.MaxAudioQueueFrames = 64
	}
	if c.MaxControlRing <= 0 {
		c.MaxControlRing = 512
	}
	if c.Clock == nil {
		c.Clock = time.Now
	}
	if c.IDs == nil {
		c.IDs = defaultIDGenerator{}
	}
	return c
}

// ─────────────────────────────── agent bridge ───────────────────────────────

type SubmitTurnRequest struct {
	VoiceSessionID string
	TurnID         string
	InputID        string
	TranscriptID   string
	Text           string
	Language       string
	Confidence     *float64
	Timestamp      time.Time
}

type SubmitTurnResult struct {
	Status SubmitStatus
	RunID  string
	Error  string
}

// SubmitBackgroundReportRequest 把后台任务终态作为一次「汇报轮」投进语音所属的
// Agent 会话（task_result 消息 + 报告 TurnID），由模型生成一句口语汇报再走 TTS。
type SubmitBackgroundReportRequest struct {
	VoiceSessionID string
	TurnID         string
	TaskID         string
	Name           string
	Result         string
	Status         string // completed | failed | interrupted | abandoned
	Error          string
	Usage          core.Usage
}

type CancelRunRequest struct {
	VoiceSessionID string
	TurnID         string
	RunID          string
	ResponseID     string
	Generation     uint64
	Reason         InterruptReason
	Scope          string // llm_only | tool_and_llm | all
}

type ContextNote struct {
	ResponseID    string
	Generation    uint64
	ConfirmedText string
	Coverage      string // append_partial_and_note | note_only
	Note          string
}

// AgentBridge is the host adapter over Session (06 §1, §3.4). Implementations
// must be safe to call from a worker goroutine; the actor never blocks on them.
type AgentBridge interface {
	SubmitTurn(ctx context.Context, req SubmitTurnRequest) (SubmitTurnResult, error)
	// SubmitBackgroundReport 投递后台任务结果（task_result 消息，携带报告 TurnID），
	// 让 agent 会话下一条 AgentStart.TurnId == req.TurnID，语音 actor 据此把响应
	// 绑定到汇报轮。无活跃/已关闭会话时返回可分类的 SubmitStatus。
	SubmitBackgroundReport(ctx context.Context, req SubmitBackgroundReportRequest) (SubmitTurnResult, error)
	CancelRun(ctx context.Context, req CancelRunRequest) error
	InjectContext(ctx context.Context, note ContextNote) error
}

// ─────────────────────────────── speech bridge ───────────────────────────────

type AgentResponseEventType string

const (
	AgentResponseStarted          AgentResponseEventType = "agent.response.started"
	AgentResponseContentDelta     AgentResponseEventType = "agent.response.content.delta"
	AgentResponseContentCompleted AgentResponseEventType = "agent.response.content.completed"
	AgentResponseCompleted        AgentResponseEventType = "agent.response.completed"
	AgentResponseCancelled        AgentResponseEventType = "agent.response.cancelled"
	AgentResponseFailed           AgentResponseEventType = "agent.response.failed"
	AgentRunCancelled             AgentResponseEventType = "agent.run.cancelled"
)

type AgentResponseEvent struct {
	Type       AgentResponseEventType
	SessionID  string
	RunID      string
	ResponseID string
	Generation uint64
	Sequence   uint64
	Content    string
	Partial    bool
	Reason     string
	ErrorKind  string
	Message    string
	Timestamp  time.Time
}

// SpeechBridge is the host adapter over speech.Runtime. PublishResponse must be
// O(1) and never block the actor.
type SpeechBridge interface {
	PublishResponse(ev AgentResponseEvent)
	CancelResponse(responseID, reason string)
	CancelAll(reason string)
	ReadAudio(ctx context.Context, ref core.MediaRef) ([]byte, error)
}

// ─────────────────────────────── ASR ───────────────────────────────

type ASRRequest struct {
	InputID    string
	Format     AudioFormat
	PCM        []byte
	DurationMs int64
}

type ASRResult struct {
	Text       string
	Language   string
	Confidence *float64
	StartMs    int64
	EndMs      int64
}

type ASRCapabilities struct {
	Streaming bool
	// Realtime 标明 provider 实现了 ASRRealtimeProvider（live-input 真流式：
	// 持续喂 PCM、模型增量解码、文本 append-only），且当前配置确实可用
	// （例如 mlx_audio 配了 realtime_model 才为 true）。
	Realtime   bool
	MaxAudioMs int64
	Formats    []string
}

// ASRStreamProvider 是可选能力接口（结果侧流式）：一次请求的音频仍整段送达，
// 服务端边解码边吐结果，provider 把它累加成**累计文本**逐条回调。
// 实现方必须同时满足 ASRProvider 并把 Capabilities().Streaming 标为 true ——
// 调用方只经 ASRStreaming 协商，缺一个都退回整段 Transcribe。
//
// 约束：onPartial 必须在 StreamTranscribe 返回前同步回调（同一 goroutine）；
// 失败时返回错误，已回调的文本不回收；不做整段重试。
type ASRStreamProvider interface {
	StreamTranscribe(ctx context.Context, req ASRRequest, onPartial func(ASRPartial)) error
}

// ASRPartial 是流式回调里的一条结果：Text 是本次请求到目前为止的累计文本
// （服务端吐的是 token 增量，累加由 provider 负责），Final 表示这是本次请求的最后一条。
type ASRPartial struct {
	Text     string
	Language string
	Final    bool
}

// ASRStreaming 是 provider 能力协商的唯一入口：能力位与可选接口两者都要成立。
func ASRStreaming(p ASRProvider) (ASRStreamProvider, bool) {
	if p == nil || !p.Capabilities().Streaming {
		return nil, false
	}
	sp, ok := p.(ASRStreamProvider)
	if !ok {
		return nil, false
	}
	return sp, true
}

// ASRRealtimeProvider 是可选能力接口（live-input 真流式）：调用方把 PCM 帧**持续**写进
// 会话，模型边收边解码，provider 把 append-only 的**累计文本**回调出去（不是重转整段，
// 已经发出的前缀不会改写）。一次 input 一条会话（mlx_audio 的 WebSocket /v1/realtime，
// 模型必须有 create_streaming_session——Qwen3-ASR 没有）。
//
// 实现方必须同时满足 ASRProvider 并把 Capabilities().Realtime 标为 true；
// 调用方只经 ASRRealtime 协商，不成立就退回伪流式（快照重转）/整段。
//
// 约束：
//   - Feed 不阻塞（有界发送队列，满/会话已死返回错误），由调用方决定失败后回落；
//   - onPartial 在会话自己的 goroutine 里回调，调用方不得在回调里阻塞；
//   - Cancel 幂等，可在任何时机调用（含会话未就绪/已结束）。
type ASRRealtimeProvider interface {
	OpenRealtime(ctx context.Context, opts ASRRealtimeOptions) (ASRRealtimeSession, error)
}

// ASRRealtimeOptions 打开一条 live-input 流式会话的参数。
type ASRRealtimeOptions struct {
	InputID string
	// Format 是 Feed 里 PCM 的格式（pcm16 单声道；采样率/声道照此声明给服务端）。
	Format AudioFormat
	// Language 可选（空 = 模型自动识别）。
	Language string
	// OnPartial 收到 append-only 的累计文本（文本变化才回调；Final 恒 false——
	// 本接口只服务说话中的回显，终稿仍由调用方走整段 Transcribe）。
	OnPartial func(ASRPartial)
}

// ASRRealtimeSession 是一条已打开的 live-input 流式会话。
type ASRRealtimeSession interface {
	// Feed 把一段 PCM（opts.Format）排进发送队列。不阻塞；队列满或会话已死返回错误。
	Feed(pcm []byte) error
	// Cancel 关闭会话并释放连接（幂等；不产生终稿）。
	Cancel()
}

// ASRRealtime 是 live-input 能力协商的唯一入口：能力位与可选接口两者都要成立。
func ASRRealtime(p ASRProvider) (ASRRealtimeProvider, bool) {
	if p == nil || !p.Capabilities().Realtime {
		return nil, false
	}
	rp, ok := p.(ASRRealtimeProvider)
	if !ok {
		return nil, false
	}
	return rp, true
}

type ASRProvider interface {
	Name() string
	Capabilities() ASRCapabilities
	Transcribe(ctx context.Context, req ASRRequest) (ASRResult, error)
}

// ASRPrewarmer 可选接口：本机模型（mlx_audio lazy load）首个请求要载入模型，冷启 ~2–4s。
// 桥在语音模式启用 / 实时语音会话建立时后台调用一次，把这段载入挪出用户的第一句；
// 云端 provider 不实现它（预热不能产生额外计费请求）。失败无副作用。
type ASRPrewarmer interface {
	Prewarm(ctx context.Context) error
}

// ─────────────────────────────── outbound ───────────────────────────────

type ControlEvent struct {
	Type           string         `json:"type"`
	Payload        map[string]any `json:"payload,omitempty"`
	Generation     uint64         `json:"generation,omitempty"`
	ServerSequence int64          `json:"server_sequence,omitempty"`
	Timestamp      time.Time      `json:"timestamp"`
}

// AudioFrame is one server→client binary frame payload (06 §2.2 header is
// added by the transport). Audio bytes never enter control JSON or events.
type AudioFrame struct {
	ResponseID string
	ChunkID    string
	Generation uint64
	ChunkSeq   uint32
	OffsetMs   uint32
	Codec      uint8 // 1=pcm16, 2=wav, 3=opus, 4=mp3
	Flags      uint8
	Data       []byte
}

// Outbound receives ordered control events and audio frames from the actor.
// The transport owns server_sequence assignment, the resume ring, WS writing
// and UI voice_event fan-out; both methods must be non-blocking.
type Outbound interface {
	EmitControl(ev ControlEvent)
	// EmitAudio returns an error when the transport cannot accept the frame:
	// ErrNoTransport (no live connection / suspended) or ErrTransportBackpressure
	// (bounded audio queue full). The actor must not mark the chunk delivered
	// when this fails.
	EmitAudio(frame AudioFrame) error
}

// SessionSnapshot is the resync/resume payload (no audio bytes).
type SessionSnapshot struct {
	VoiceSessionID   string             `json:"voice_session_id"`
	Status           SessionStatus      `json:"status"`
	Generation       uint64             `json:"generation"`
	InstanceEpoch    uint64             `json:"instance_epoch"`
	ActiveTurnID     string             `json:"active_turn_id,omitempty"`
	ActiveResponseID string             `json:"active_response_id,omitempty"`
	Turns            []*VoiceTurn       `json:"turns,omitempty"`
	Responses        []*VoiceResponse   `json:"responses,omitempty"`
	Interrupts       []*InterruptRecord `json:"interrupts,omitempty"`
	Ledger           *InteractionLedger `json:"ledger,omitempty"`
	LastServerSeq    int64              `json:"last_server_sequence"`
}

// ─────────────────────────────── persistence ───────────────────────────────

type PersistedRecord struct {
	Type string          `json:"type"`
	At   time.Time       `json:"at"`
	Data json.RawMessage `json:"data,omitempty"`
}

// VoiceStore appends snapshots/milestones per VoiceSession. Implementations
// must tolerate a torn trailing line on Load (07 §3).
type VoiceStore interface {
	Append(ctx context.Context, sessionID string, rec PersistedRecord) error
	Load(ctx context.Context, sessionID string) ([]PersistedRecord, error)
	Close() error
}

// ─────────────────────────────── playback progress ───────────────────────────────

type PlaybackProgress struct {
	VoiceSessionID  string
	ResponseID      string
	Generation      uint64
	ChunkID         string
	ChunkSeq        uint64
	Status          string // started | progress | completed | interrupted | failed
	PlayedMs        int64
	AudioPositionMs int64
	PlaybackEpoch   uint64
	ClientTimeMs    int64
	Reason          string
}

// ─────────────────────────────── agent events into actor ───────────────────────────────

type AgentEventKind string

const (
	AgentTurnBound           AgentEventKind = "turn_bound" // UserInputsConsumed/AgentStart 绑定 Turn↔Run
	AgentResponseStartedEv   AgentEventKind = "response_started"
	AgentResponseDeltaEv     AgentEventKind = "response_delta"
	AgentResponseCompletedEv AgentEventKind = "response_completed"
	AgentResponseCancelledEv AgentEventKind = "response_cancelled"
	AgentResponseFailedEv    AgentEventKind = "response_failed"
	AgentRunEndedEv          AgentEventKind = "run_ended"
	AgentCancelSettledEv     AgentEventKind = "cancel_settled"
	AgentApprovalResolvedEv  AgentEventKind = "approval_resolved"
)

type AgentEvent struct {
	Kind         AgentEventKind
	TurnID       string
	InputID      string
	RunID        string
	ResponseID   string
	Generation   uint64
	Sequence     uint64
	Text         string
	Complete     bool
	Model        string // LLMStart 的模型名（耗时面板/诊断展示；空 = 未知）
	Status       string // completed | aborted | failed | cancelled
	CancelReason string
	ApprovalID   string
	Approved     bool
	Cancelled    bool
	Timestamp    time.Time
}

// ─────────────────────────────── small utilities ───────────────────────────────

type Clock func() time.Time

type IDGenerator interface {
	NewID(prefix string) string
}

type defaultIDGenerator struct{}

func (defaultIDGenerator) NewID(prefix string) string {
	if prefix == "" {
		prefix = "id"
	}
	return fmt.Sprintf("%s_%s", prefix, randHex(12))
}

func randHex(n int) string {
	if n <= 0 {
		n = 8
	}
	b := make([]byte, n)
	if _, err := rand.Read(b); err != nil {
		return fmt.Sprintf("%016x", time.Now().UnixNano())
	}
	return hex.EncodeToString(b)
}

// ErrSessionClosed is returned when Send is called after Close.
var ErrSessionClosed = errors.New("voice: session closed")

// ErrQueueFull is returned when the actor inbox is saturated.
var ErrQueueFull = errors.New("voice: actor queue full")

// ASRError is the classified ASR failure surface (mirrors speech.Error codes
// so the voice actor/UI can distinguish auth / rate_limit / timeout / invalid
// input / unavailable without parsing error strings).
type ASRError struct {
	Code      string
	Message   string
	Retryable bool
	Cause     error
}

func (e *ASRError) Error() string {
	if e == nil {
		return ""
	}
	if e.Message != "" {
		return e.Message
	}
	if e.Cause != nil {
		return e.Cause.Error()
	}
	return e.Code
}

func (e *ASRError) Unwrap() error {
	if e == nil {
		return nil
	}
	return e.Cause
}

// ASRErrorInfo extracts the classified code/retryability from an error chain.
func ASRErrorInfo(err error) (code string, retryable bool, ok bool) {
	var ae *ASRError
	if errors.As(err, &ae) && ae != nil {
		return ae.Code, ae.Retryable, true
	}
	return "", false, false
}

// ErrNoTransport is returned by Outbound.EmitAudio when no live WS connection
// is attached (e.g. the client is suspended). The chunk stays Ready and is
// retried after resume.
var ErrNoTransport = errors.New("voice: no transport connection")

// ErrTransportBackpressure is returned when the bounded audio queue is full.
// Per 06 §2.2 the response must fail with client_backpressure and seal.
var ErrTransportBackpressure = errors.New("voice: transport backpressure")

// ErrStaleRun is returned by AgentBridge.CancelRun when the requested RunID is
// not the session's active run (must not abort a newer run).
var ErrStaleRun = errors.New("voice: stale run")
