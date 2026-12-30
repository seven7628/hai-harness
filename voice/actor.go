package voice

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/seven7628/hai-harness/core"
	"github.com/seven7628/hai-harness/voice/bargein"

	"github.com/seven7628/hai-harness/events/integration"
)

// ─────────────────────────────── actor messages ───────────────────────────────

type MsgInputStarted struct {
	InputID string
	Format  AudioFormat
	PTT     bool
	// AEC 是客户端声明的「这次采集开了系统回声消除」（getUserMedia 的
	// echoCancellation 已生效）。只有它为真才开打断融合路（能量/频谱/VAD 触发），
	// 否则退回只认关键字 —— 没有 AEC 的外放回声会被判成人声，一播报就自打断。
	AEC bool
}

type MsgInputStopped struct {
	InputID string
	Reason  string
}

// MsgInputCancelled 取消当前输入段（静音/丢弃），不触发端点/ASR。
type MsgInputCancelled struct {
	InputID string
	Reason  string
}

type MsgInputDegraded struct {
	InputID string
	Reason  string
}

type MsgAudioFrame struct {
	InputID string
	Data    []byte
}

type MsgAgentEvent struct {
	Event AgentEvent
}

type MsgSpeechEvent struct {
	Event integration.Event
}

type MsgPlayback struct {
	Progress PlaybackProgress
}

type MsgChunkAck struct {
	ResponseID    string
	ChunkID       string
	ChunkSeq      uint64
	Generation    uint64
	PlaybackEpoch uint64
}

type MsgStop struct {
	Reason     InterruptReason
	Generation uint64
}

type MsgSuspend struct {
	Reason    string
	ConnEpoch uint64 // transport connection epoch; stale suspends after a newer resume are ignored
}

type MsgResume struct {
	LastServerSequence  int64
	CurrentGeneration   uint64
	ActiveResponseID    string
	PlaybackEpoch       uint64
	ConfirmedPositionMs int64
	ConfirmedChunkSeq   int64
	InstanceEpoch       uint64
	SequenceGap         bool
	Replay              []ControlEvent
	ReplayCount         int
	ConnEpoch           uint64
}

type MsgResumeTimeout struct{}

type MsgClose struct {
	Reason string
}

type MsgPing struct {
	TS int64
}

type MsgQuerySnapshot struct{}

type MsgASRResult struct {
	InputID string
	TurnID  string
	Result  ASRResult
	Err     error
	// Speculative = 复用了提前发出的投机终稿结果（只用于耗时口径标注）。
	Speculative bool
}

// MsgSpecASR 投机终稿 ASR 的结果：对「疑似说完」时拍的快照提前转写；
// 端点到来且内容没变时直接复用，否则丢弃重跑（见 maybeSpeculativeASR）。
type MsgSpecASR struct {
	ReqID   uint64
	InputID string
	TurnID  string
	Result  ASRResult
	Err     error
}

// specASR 一次投机终稿转写的 actor 侧状态（同一次 utterance 只跑一发）。
type specASR struct {
	reqID      uint64
	turnID     string
	inputID    string
	format     AudioFormat
	durationMs int64
	// speechMs 拍快照时的 VAD 语音时长；之后只要检测到更多语音帧就作废
	// （用户又说了 → 快照过期）。
	speechMs int

	valid  bool
	done   bool
	result ASRResult
	err    error

	// 端点先到、结果后到时等待用的上下文（此时 currentInput 可能已被 input.stopped 清空）。
	atEndpoint    bool
	endpointPCM   []byte
	endpointDurMs int64
}

// MsgASRPartial 说话过程中的增量转写结果：只用于回显（voice.transcript.partial），
// 不提交回合、不落账本；最终文本仍由 speech.ended 之后的整段 ASR 给出。
//
// ReqID 标识哪一发增量转写（新一发或新回合开始后，旧发的消息按 ReqID 丢弃）。
// Streaming 为 true 表示这条来自流式回调（请求仍在途，不清 partialInFlight）；
// 否则是这一发的收尾通知（成功/失败都清在途标记）。
type MsgASRPartial struct {
	ReqID     uint64
	InputID   string
	TurnID    string
	Text      string
	Err       error
	Streaming bool
}

// MsgRealtimeOpen 是 live-input 流式会话（/v1/realtime）打开的结果：成功带会话，
// 失败带 Err（打不开就本 input 回落伪流式/整段，见 actor_realtime.go）。
type MsgRealtimeOpen struct {
	ReqID   uint64
	InputID string
	TurnID  string
	Session ASRRealtimeSession
	Err     error
}

// MsgRealtimePartial 是 live-input 流式会话的 append-only 累计文本：
// 只用于说话中的回显（voice.transcript.partial）与语义端点提示，不提交回合、不落账本。
type MsgRealtimePartial struct {
	ReqID   uint64
	InputID string
	TurnID  string
	Text    string
}

// MsgBargeASR 是播报期增量转写的结果（只服务关键字打断检测）。
type MsgBargeASR struct {
	InputID string
	Text    string
	Err     error
}

type MsgSubmitResult struct {
	TurnID string
	Result SubmitTurnResult
	Err    error
}

// MsgBackgroundReport 后台任务终态（宿主在任务完成/失败时投给语音 actor）。
// actor 创建 background_report 轮；用户正在说话或上一轮还在处理时先排队，
// 空闲后经 AgentBridge.SubmitBackgroundReport 投进 agent 会话再播报。
type MsgBackgroundReport struct {
	TurnID string
	TaskID string
	Name   string
	Result string
	Status string // completed | failed | interrupted | abandoned
	Error  string
	Usage  core.Usage
}

// MsgReportRetry 后台汇报瞬态提交失败（会话忙）后的重试定时器到点。
type MsgReportRetry struct{}

// MsgSubmitRetry 用户轮提交遇会话忙（SubmitQueueFull）后退避重试的定时器到点。
type MsgSubmitRetry struct{}

type pendingReport struct {
	TurnID string
	TaskID string
	Name   string
	Result string
	Status string
	Error  string
	Usage  core.Usage
	// attempts 已尝试提交的次数；retryAfter 非零 = 等会话忙缓解后再试。
	attempts   int
	retryAfter time.Time
}

// maxReportSubmitAttempts 后台汇报在「会话忙」时的提交尝试上限（含首次）。
// 每次失败按 reportSubmitRetryBase 翻倍退避（200/400/800ms）；仍失败则可见失败。
const maxReportSubmitAttempts = 4

const reportSubmitRetryBase = 200 * time.Millisecond

// pendingSubmit 已转写提交、但在等上一轮（或报告轮）收尾的用户轮。
// 连续听下用户说完一句就开下一段，第二句提交时必须等第一轮 run 结束再进会话，
// 否则 Session.pollInputs 会把第二句当插话塞进第一轮，第二轮永远拿不到自己的响应。
type pendingSubmit struct {
	turnID     string
	req        SubmitTurnRequest
	retryAfter time.Time
}

const maxPendingSubmits = 4

// 用户轮提交遇会话忙（有别的 run 在跑：项目会话里用户同时在打字聊天等）时退避重试，
// 最多 ~30s 后可见失败 —— 不能把输入塞进正在跑的 run（pollInputs 会当插话吞掉，
// 语音轮永远拿不到自己的 AgentStart/响应），也不能直接丢弃用户这句话。
const (
	maxSubmitBusyAttempts = 30
	submitBusyRetryBase   = 200 * time.Millisecond
	submitBusyRetryMax    = 1 * time.Second
)

// inFlightSubmit 已发起（或忙退避中）的 SubmitTurn：保存请求载荷与已尝试次数。
type inFlightSubmit struct {
	req      SubmitTurnRequest
	attempts int
}

const maxPendingReports = 8

type MsgAudioLoaded struct {
	ResponseID string
	ChunkID    string
	Data       []byte
	Err        error
}

// MsgPartAudioLoaded 段内流式的一片音频读盘完成（PartIndex 是它在整段里的片序号）。
type MsgPartAudioLoaded struct {
	ResponseID string
	ChunkID    string
	PartIndex  int
	Data       []byte
	Err        error
}

type MsgSealTimer struct {
	ResponseID  string
	InterruptID string
}

// MsgCreditTimeout 回收丢失确认的投递额度（ack/playback 丢失不能永久卡住响应）。
type MsgCreditTimeout struct {
	ChunkID string
}

// MsgPlaybackTimeout 响应音频已经全部投递，但客户端在 DeliveryCreditTimeout 内
// 没有任何播放进展（playback.started / progress）：这条响应再等下去也不会结束，
// 会让排队的下一条响应永远得不到 ActiveResponseID（2026-12 卡死），由 actor
// 判失败并推进。
type MsgPlaybackTimeout struct {
	ResponseID string
}

type actorEnvelope struct {
	msg   any
	reply chan any
}

// Runtime is the single-writer VoiceSession actor (02 V5, 06 §0).
type Runtime struct {
	cfg     SessionConfig
	session *VoiceSession
	ledger  *InteractionLedger
	vad     VAD

	agent  AgentBridge
	speech SpeechBridge
	out    Outbound
	store  VoiceStore
	asr    ASRProvider
	// partialStream 非空 = 增量转写走结果侧流式（PartialASRStreaming 开 + 能力协商通过）。
	partialStream ASRStreamProvider
	// realtimeASR 非空 = 增量转写走 live-input 真流式（/v1/realtime；RealtimeASR 开 +
	// 能力协商通过）：一次 utterance 一条会话，append-only 文本只长不改。
	realtimeASR ASRRealtimeProvider

	in     chan actorEnvelope
	done   chan struct{}
	ctx    context.Context
	cancel context.CancelFunc

	closeOnce      sync.Once
	wg             sync.WaitGroup
	persistCh      chan PersistedRecord
	persistWG      sync.WaitGroup
	serverSeq      atomic.Int64
	terminal       atomic.Bool
	persistDropped atomic.Int64
	connEpoch      uint64 // actor-only: highest transport connection epoch seen via resume

	// spec 投机终稿 ASR（强/弱句末 + 静音 ≥ probe 时提前对快照转写，端点复用）。
	// actor-only：同一次 utterance 单飞；期间一旦有新语音帧就作废。
	spec       *specASR
	specReq    uint64
	specCancel context.CancelFunc
	// ── actor-only state (no mutex; only run goroutine touches) ──
	currentInput       *VoiceInput
	inputEndpointDone  bool
	micIgnoredNotified bool
	activeTurnID       string
	asrStarted         map[string]bool
	partialTurnID      string
	partialInFlight    bool
	partialLastAt      time.Time
	partialLastText    string
	partialReq         uint64             // 当前/最近一发增量转写的编号
	partialCancel      context.CancelFunc // 在途那一发的取消（端点/新输入时掐掉，别堵住最终整段 ASR）
	// ── live-input 真流式 ASR（actor_realtime.go）──
	rtReq          uint64
	rtOpenCancel   context.CancelFunc
	rtOpening      bool
	rtSess         ASRRealtimeSession
	rtInputID      string
	rtTurnID       string
	rtLastText     string
	rtFailed       bool
	rtPending      [][]byte
	rtPendingMs    int
	rtPreroll      [][]byte
	rtPrerollBytes int
	// 播报期打断检测（见 actor_bargein.go）。
	barge            *bargein.Engine
	bargeBuf         []byte
	bargeArmedAt     time.Time
	bargeLastAt      time.Time
	bargeTranscript  string
	bargeInFlight    bool
	bargeKeywordOnly bool          // 当前 r.barge 是按「只认关键字」建的
	bargeProber      *speechProber // 打断融合路的 Silero 判据（16k 单声道才建）
	bargeVADProb     float64       // 最近一帧的 Silero 语音概率（门控打断 ASR）
	bargeVoiceMs     int           // 关键字路：近期「像人声」帧的漏桶时长（门控打断 ASR）
	inputAEC         bool          // 本次 input 客户端声明开了 AEC
	// attentionUntil 注意力窗截止（手动 PTT/最近一次对助手说话后的一段窗口）。
	// 只有开启 Gate.Ambient 时才用于归属判定；当前产品默认关闭。
	attentionUntil time.Time
	// outputEndedAt 播报结束（正常）的时刻：之后 250ms 的麦克风帧当回声尾巴丢掉。
	outputEndedAt     time.Time
	taskToResponse    map[string]string
	segToChunk        map[string]string
	taskCompleted     map[string]bool
	loadingChunks     map[string]bool
	inFlight          map[string]bool
	inFlightCount     int
	responseEnded     map[string]bool
	turnRunEnded      map[string]bool
	turnCompletedSent map[string]bool
	turnByRun         map[string]string
	turnByResponse    map[string]string
	pendingCancel     map[string]InterruptReason
	sealTimers        map[string]*time.Timer
	creditTimers      map[string]*time.Timer
	playbackTimers    map[string]*time.Timer
	graceTimer        *time.Timer
	closedReason      string
	latency           map[string]*latencyTrack
	// pendingReports 待提交的后台任务汇报（宿主任务终态 → 语音汇报轮）。
	// 排队期间对应 VoiceTurn 已存在（TurnCommitted，Kind=background_report），
	// reportBlocked 会把「仍在队里的报告轮」排除在阻塞判据外。
	pendingReports []pendingReport
	// reportInFlight 已提交、等 SubmitBackgroundReport 结果的汇报载荷（会话忙退避重试用）。
	reportInFlight       map[string]pendingReport
	reportRetryScheduled bool
	// turnStartedSent 已发过 voice.turn.started 的轮（汇报轮重试时不重复发）。
	turnStartedSent map[string]bool
	// pendingSubmits 已提交但等上一轮收尾的用户轮（连续听/连说多句时的串行提交队列）。
	pendingSubmits       []pendingSubmit
	submitted            map[string]inFlightSubmit
	submitRetryScheduled bool
}

func NewRuntime(cfg SessionConfig, agent AgentBridge, speech SpeechBridge, out Outbound, store VoiceStore, asr ASRProvider) (*Runtime, error) {
	cfg = cfg.Normalize()
	if strings.TrimSpace(cfg.VoiceSessionID) == "" {
		return nil, errors.New("voice: VoiceSessionID is required")
	}
	if agent == nil {
		return nil, errors.New("voice: AgentBridge is required")
	}
	if speech == nil {
		return nil, errors.New("voice: SpeechBridge is required")
	}
	if out == nil {
		return nil, errors.New("voice: Outbound is required")
	}
	now := cfg.Clock()
	ctx, cancel := context.WithCancel(context.Background())
	r := &Runtime{
		cfg: cfg,
		session: &VoiceSession{
			ID:             cfg.VoiceSessionID,
			Workspace:      cfg.Workspace,
			AgentSessionID: cfg.AgentSessionID,
			Mode:           cfg.Mode,
			BargeIn:        cfg.BargeIn,
			Status:         SessionCreated,
			InstanceEpoch:  cfg.InstanceEpoch,
			CreatedAt:      now,
			UpdatedAt:      now,
			Turns:          map[string]*VoiceTurn{},
			Responses:      map[string]*VoiceResponse{},
			Interrupts:     map[string]*InterruptRecord{},
		},
		ledger:            NewLedger(cfg.VoiceSessionID),
		vad:               NewVAD(cfg.Endpointing, 16000, 1),
		agent:             agent,
		speech:            speech,
		out:               out,
		store:             store,
		asr:               asr,
		in:                make(chan actorEnvelope, cfg.InputQueueSize),
		done:              make(chan struct{}),
		ctx:               ctx,
		cancel:            cancel,
		asrStarted:        map[string]bool{},
		taskToResponse:    map[string]string{},
		segToChunk:        map[string]string{},
		taskCompleted:     map[string]bool{},
		loadingChunks:     map[string]bool{},
		inFlight:          map[string]bool{},
		responseEnded:     map[string]bool{},
		turnRunEnded:      map[string]bool{},
		turnCompletedSent: map[string]bool{},
		turnByRun:         map[string]string{},
		turnByResponse:    map[string]string{},
		pendingCancel:     map[string]InterruptReason{},
		reportInFlight:    map[string]pendingReport{},
		submitted:         map[string]inFlightSubmit{},
		turnStartedSent:   map[string]bool{},
		sealTimers:        map[string]*time.Timer{},
		creditTimers:      map[string]*time.Timer{},
		playbackTimers:    map[string]*time.Timer{},
		latency:           map[string]*latencyTrack{},
	}
	if cfg.PartialASRStreaming {
		// 能力协商：能力位 + 可选接口都成立才走流式，否则留在原有伪流式。
		r.partialStream, _ = ASRStreaming(asr)
	}
	if cfg.RealtimeASR {
		// live-input 真流式协商：不成立（未配 realtime_model / 云端 provider）就留在伪流式。
		r.realtimeASR, _ = ASRRealtime(asr)
	}
	if store != nil {
		r.persistCh = make(chan PersistedRecord, 512)
		r.persistWG.Add(1)
		go r.persistLoop()
	}
	go r.run()
	return r, nil
}

func (r *Runtime) SessionID() string { return r.cfg.VoiceSessionID }

// Terminal reports whether the VoiceSession actor has reached closed/failed or
// its run loop has exited. Cheap and safe for host LRU checks.
func (r *Runtime) Terminal() bool {
	if r == nil {
		return true
	}
	return r.terminal.Load()
}

// SetLastServerSequence is called by the transport after assigning a
// server_sequence; it is safe for concurrent use.
func (r *Runtime) SetLastServerSequence(n int64) {
	for {
		cur := r.serverSeq.Load()
		if n <= cur {
			return
		}
		if r.serverSeq.CompareAndSwap(cur, n) {
			return
		}
	}
}

// Send enqueues a message without blocking. Terminal/control callers should
// treat ErrQueueFull as an observable backpressure error.
func (r *Runtime) Send(msg any) error {
	select {
	case <-r.done:
		return ErrSessionClosed
	default:
	}
	select {
	case <-r.done:
		return ErrSessionClosed
	case r.in <- actorEnvelope{msg: msg}:
		return nil
	default:
		return ErrQueueFull
	}
}

// SendBlocking enqueues a message, waiting until the actor has room or ctx is
// done. Used for terminal facts that must not be dropped (e.g. close).
func (r *Runtime) SendBlocking(ctx context.Context, msg any) error {
	select {
	case <-r.done:
		return ErrSessionClosed
	case r.in <- actorEnvelope{msg: msg}:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (r *Runtime) Call(ctx context.Context, msg any) (any, error) {
	reply := make(chan any, 1)
	select {
	case <-r.done:
		return nil, ErrSessionClosed
	case r.in <- actorEnvelope{msg: msg, reply: reply}:
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	select {
	case v := <-reply:
		return v, nil
	case <-ctx.Done():
		return nil, ctx.Err()
	case <-r.done:
		return nil, ErrSessionClosed
	}
}

func (r *Runtime) Snapshot(ctx context.Context) (*SessionSnapshot, error) {
	v, err := r.Call(ctx, MsgQuerySnapshot{})
	if err != nil {
		return nil, err
	}
	s, _ := v.(*SessionSnapshot)
	return s, nil
}

// Close asks the actor to close the session and waits for all workers.
func (r *Runtime) Close(ctx context.Context) error {
	var err error
	r.closeOnce.Do(func() {
		if ctx == nil {
			ctx = context.Background()
		}
		if e := r.SendBlocking(ctx, MsgClose{Reason: "host_close"}); e != nil && !errors.Is(e, ErrSessionClosed) {
			err = e
		}
		select {
		case <-r.done:
		case <-ctx.Done():
			r.cancel()
			err = ctx.Err()
		}
	})
	return err
}

func (r *Runtime) deliver(msg any) {
	select {
	case <-r.done:
	case <-r.ctx.Done():
	case r.in <- actorEnvelope{msg: msg}:
	}
}

func (r *Runtime) spawn(fn func()) {
	r.wg.Add(1)
	go func() {
		defer r.wg.Done()
		fn()
	}()
}

func (r *Runtime) run() {
	r.onInit()
	defer func() {
		r.terminal.Store(true)
		r.cancel()
		if r.persistCh != nil {
			close(r.persistCh)
		}
		r.wg.Wait()
		r.persistWG.Wait()
		close(r.done)
	}()
	for {
		select {
		case env := <-r.in:
			r.handle(env.msg)
			if env.reply != nil {
				env.reply <- r.replyFor(env.msg)
			}
			if _, ok := env.msg.(MsgClose); ok {
				return
			}
		case <-r.ctx.Done():
			return
		}
	}
}

func (r *Runtime) replyFor(msg any) any {
	if _, ok := msg.(MsgQuerySnapshot); ok {
		return r.snapshotLocked()
	}
	return nil
}

func (r *Runtime) onInit() {
	r.setSessionStatus(SessionInitializing)
	r.setSessionStatus(SessionReady)
	r.persist("voice_session", r.session)
	r.emit("voice.session.ready", map[string]any{
		"voice_session_id":      r.session.ID,
		"instance_epoch":        r.session.InstanceEpoch,
		"generation":            r.session.Generation,
		"mode":                  r.session.Mode,
		"barge_in":              r.session.BargeIn,
		"endpointing":           endpointingPayload(r.cfg.Endpointing),
		"server_sequence_start": 1,
		"audio": map[string]any{
			"input":  map[string]any{"codec": "pcm16", "sample_rate": 16000, "channels": 1, "frame_ms": 20},
			"output": map[string]any{"codec": "pcm16", "sample_rate": 24000, "channels": 1, "frame_ms": 20},
		},
		"features": map[string]any{
			"barge_in":      r.session.BargeIn,
			"endpointing":   true,
			"delivery_only": false,
			"mock":          r.cfg.Mock,
		},
	})
}

func endpointingPayload(ep EndpointingConfig) map[string]any {
	return map[string]any{
		"frame_ms": ep.FrameMs, "speech_start_frames": ep.SpeechStartFrames,
		"hangover_ms": ep.HangoverMs, "silence_ms": ep.SilenceMs,
		"min_speech_ms": ep.MinSpeechMs, "max_utterance_ms": ep.MaxUtteranceMs,
		"cooldown_ms": ep.CooldownMs, "preroll_ms": ep.PrerollMs,
		"energy_threshold": ep.EnergyThreshold, "adaptive": ep.Adaptive,
	}
}

func (r *Runtime) handle(msg any) {
	switch m := msg.(type) {
	case MsgInputStarted:
		r.onInputStarted(m)
	case MsgAudioFrame:
		r.onAudioFrame(m)
	case MsgInputStopped:
		r.onInputStopped(m)
	case MsgInputCancelled:
		r.onInputCancelled(m)
	case MsgInputDegraded:
		r.onInputDegraded(m)
	case MsgASRResult:
		r.onASRResult(m)
	case MsgSpecASR:
		r.onSpecASR(m)
	case MsgASRPartial:
		r.onASRPartial(m)
	case MsgRealtimeOpen:
		r.onRealtimeOpen(m)
	case MsgRealtimePartial:
		r.onRealtimePartial(m)
	case MsgBargeASR:
		r.onBargeASR(m)
	case MsgSubmitResult:
		r.onSubmitResult(m)
	case MsgBackgroundReport:
		r.onBackgroundReport(m)
	case MsgReportRetry:
		r.reportRetryScheduled = false
		r.flushPendingReports()
	case MsgSubmitRetry:
		r.submitRetryScheduled = false
		r.flushPendingSubmits()
	case MsgAgentEvent:
		r.onAgentEvent(m.Event)
	case MsgSpeechEvent:
		r.onSpeechEvent(m.Event)
	case MsgPlayback:
		r.onPlayback(m.Progress)
	case MsgChunkAck:
		r.onChunkAck(m)
	case MsgStop:
		r.interruptActive(m.Reason)
	case MsgSuspend:
		r.onSuspend(m.Reason, m.ConnEpoch)
	case MsgResume:
		r.onResume(m)
	case MsgResumeTimeout:
		r.onResumeTimeout()
	case MsgAudioLoaded:
		r.onAudioLoaded(m)
	case MsgPartAudioLoaded:
		r.onPartAudioLoaded(m)
	case MsgSealTimer:
		r.onSealTimer(m)
	case MsgCreditTimeout:
		r.onCreditTimeout(m)
	case MsgPlaybackTimeout:
		r.onPlaybackTimeout(m.ResponseID)
	case MsgPing:
		r.emit("voice.pong", map[string]any{"ts": m.TS})
	case MsgClose:
		r.onClose(m.Reason)
	case MsgQuerySnapshot:
		// reply handled by replyFor
	}
}

func (r *Runtime) now() time.Time { return r.cfg.Clock() }

// setSessionStatus transitions and surfaces illegal transitions as a
// classified voice.error instead of silently ignoring them (V3).
func (r *Runtime) setSessionStatus(to SessionStatus) {
	if err := transitionSession(r.session, to); err != nil {
		r.emit("voice.error", map[string]any{"code": "invalid_transition", "message": err.Error()})
	}
}

func (r *Runtime) setTurnStatus(turn *VoiceTurn, to TurnStatus) {
	if turn == nil {
		return
	}
	if err := transitionTurn(turn, to); err != nil {
		r.emit("voice.error", map[string]any{"code": "invalid_transition", "message": err.Error()})
	}
}

func (r *Runtime) newID(prefix string) string { return r.cfg.IDs.NewID(prefix) }

func (r *Runtime) emit(typ string, payload map[string]any) {
	r.out.EmitControl(ControlEvent{Type: typ, Payload: payload, Timestamp: r.now()})
}

func (r *Runtime) emitGen(typ string, generation uint64, payload map[string]any) {
	r.out.EmitControl(ControlEvent{Type: typ, Generation: generation, Payload: payload, Timestamp: r.now()})
}

func (r *Runtime) persist(typ string, v any) {
	if r.persistCh == nil {
		return
	}
	data, err := json.Marshal(v)
	if err != nil {
		r.notifyPersistError("ledger_persist_error", "marshal snapshot: "+err.Error())
		return
	}
	rec := PersistedRecord{Type: typ, At: r.now(), Data: data}
	select {
	case r.persistCh <- rec:
	default:
		// Persistence is best-effort for high-frequency snapshots; terminal
		// milestones should fit in the 512 buffer under normal operation.
		// Never drop silently: surface a coalesced diagnostic.
		if r.persistDropped.Add(1) == 1 {
			r.notifyPersistError("ledger_persist_error", "persistence queue full; snapshot dropped (next snapshot will catch up)")
		}
	}
}

func (r *Runtime) persistLoop() {
	defer r.persistWG.Done()
	var lastErr time.Time
	for rec := range r.persistCh {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		err := r.store.Append(ctx, r.cfg.VoiceSessionID, rec)
		cancel()
		if err != nil {
			now := time.Now()
			if now.Sub(lastErr) >= 2*time.Second {
				lastErr = now
				r.notifyPersistError("ledger_persist_error", err.Error())
			}
		}
	}
}

func (r *Runtime) notifyPersistError(code, message string) {
	if r == nil || r.cfg.OnPersistError == nil {
		return
	}
	// Never let a host callback block the actor or persistence goroutine.
	go r.cfg.OnPersistError(code, message)
}

func (r *Runtime) outputActive() bool {
	resp := r.session.Responses[r.session.ActiveResponseID]
	if resp == nil {
		return false
	}
	if resp.Delivery == DeliveryInterrupted || resp.Delivery == DeliveryCancelled || resp.Delivery == DeliveryFailed {
		return false
	}
	if resp.DeliveryOnly {
		return false
	}
	if resp.Playback == PlaybackPlaying || resp.Playback == PlaybackBuffering {
		return true
	}
	return resp.Delivery == DeliveryDelivered && !resp.TerminalPlayback()
}

func (r *Runtime) ensureActive() bool {
	switch r.session.Status {
	case SessionReady:
		if err := transitionSession(r.session, SessionActive); err == nil {
			r.session.UpdatedAt = r.now()
			return true
		}
	case SessionActive:
		return true
	}
	return false
}

func (r *Runtime) onInputStarted(m MsgInputStarted) {
	if r.session.Terminal() || r.session.Status == SessionSuspended {
		r.emit("voice.error", map[string]any{"code": "session_not_active", "message": "voice session is not active"})
		return
	}
	if !r.ensureActive() {
		r.emit("voice.error", map[string]any{"code": "session_not_active", "message": fmt.Sprintf("voice session status %s", r.session.Status)})
		return
	}
	// 只取消「还在听」的旧轮。已在转写/识别/提交/处理中的轮次属于上一句，
	// 必须继续跑完 —— 连续听时下一段 input 会在 ASR/LLM 还没完成时就打开。
	if r.activeTurnID != "" {
		if t := r.session.Turns[r.activeTurnID]; t != nil && t.Status == TurnListening {
			r.cancelTurn(t, "superseded")
		}
		r.activeTurnID = ""
	}
	format := m.Format.Normalize()
	r.currentInput = &VoiceInput{ID: m.InputID, Format: format, StartedAt: r.now()}
	if m.InputID == "" {
		r.currentInput.ID = r.newID("input")
	}
	r.inputEndpointDone = false
	r.micIgnoredNotified = false
	r.inputAEC = m.AEC
	if m.PTT {
		r.extendAttention()
	}
	r.resetBargeIn()
	r.cancelPartialASR()
	r.clearSpec()
	r.resetRealtimeInputState()
	r.vad = NewVAD(r.cfg.Endpointing, format.SampleRate, format.Channels)
	r.emit("voice.input.accepted", map[string]any{"input_id": r.currentInput.ID, "format": format})
}

func (r *Runtime) onAudioFrame(m MsgAudioFrame) {
	if r.currentInput == nil || r.inputEndpointDone || m.InputID != r.currentInput.ID {
		return
	}
	if r.session.Status != SessionActive {
		return
	}
	// 播报期间：半双工（默认）丢麦；开 barge-in 时只做打断检测，不跑 VAD。
	// 例外：用户已经在说话（VAD 正在收音、有 Listening 轮）时助手才开始播报 —— 这是
	// 助手抢了用户的话头，先打断播报并保持现有输入/VAD 不动（见 actor_bargein.go）。
	if r.outputActive() {
		r.outputEndedAt = r.now()
		if r.interruptOverlappingSpeech() {
			// 已停播；这一帧属于用户未说完的那句话，继续往下喂 VAD。
		} else if !r.session.BargeIn {
			if !r.micIgnoredNotified {
				r.micIgnoredNotified = true
				r.emit("voice.error", map[string]any{
					"code":     "mic_ignored_during_playback",
					"message":  "当前为半双工模式：播报期间忽略麦克风，请先停止播报再说话",
					"input_id": r.currentInput.ID,
				})
			}
			return
		} else if !r.feedBargeIn(m.Data) {
			return
		} else {
			// 触发了打断：这一帧已经随 bargeBuf 作为 preroll 喂进新 VAD 了
			// （triggerBargeIn），不能再往下喂第二遍（重复 20ms 音频，端点后还会多起一轮）。
			return
		}
	} else if !r.outputEndedAt.IsZero() {
		if r.now().Sub(r.outputEndedAt) < bargeInEchoGrace {
			return // 播报刚结束的回声尾巴：不喂 VAD
		}
		// 不清 outputEndedAt：归属门 echo 用「播报结束后 2s 内」这个窗口
		//（见 gateTranscript / maybeEndResponse）。
	}
	r.currentInput.Bytes += len(m.Data)
	events := r.vad.Feed(m.Data)
	for _, ev := range events {
		r.handleVADEvent(ev)
	}
	// 真流式回显：开口前进预卷环，开口后（含刚触发 speech started 的这一帧）喂给
	// /v1/realtime 会话；会话失败时内部置 rtFailed，后续帧直接忽略（伪流式接手）。
	r.feedRealtimeAudio(m.Data)
	// 投机终稿期间又检测到新语音帧（SpeechMs 增长）→ 快照过期，作废并允许稍后重试。
	if !r.inputEndpointDone && r.spec != nil && r.spec.valid && r.vad.InSpeech() && r.vad.SpeechMs() > r.spec.speechMs {
		r.clearSpec()
	}
	r.maybePartialASR()
	r.maybeSpeculativeASR()
}

func (r *Runtime) onInputCancelled(m MsgInputCancelled) {
	if r.currentInput == nil {
		return
	}
	if m.InputID != "" && m.InputID != r.currentInput.ID {
		return
	}
	in := r.currentInput
	if !r.inputEndpointDone && r.activeTurnID != "" {
		if t := r.session.Turns[r.activeTurnID]; t != nil && !t.Terminal() && t.Status == TurnListening {
			r.cancelTurn(t, "cancelled")
		}
		r.activeTurnID = ""
	}
	r.emit("voice.input.cancelled", map[string]any{"input_id": in.ID, "reason": m.Reason})
	r.currentInput = nil
	r.inputEndpointDone = false
	r.partialTurnID = ""
	r.cancelPartialASR()
	r.clearSpec()
	r.resetRealtimeInputState()
	r.resetBargeIn()
	r.vad.Reset()
	r.flushPendingReports()
	r.flushPendingSubmits()
}

func (r *Runtime) onInputDegraded(m MsgInputDegraded) {
	if r.currentInput == nil {
		return
	}
	if m.InputID != "" && r.currentInput.ID != m.InputID {
		return
	}
	r.currentInput.QualityDegraded = true
	r.emit("voice.input.quality_degraded", map[string]any{
		"input_id": r.currentInput.ID, "reason": m.Reason,
	})
}

func (r *Runtime) onInputStopped(m MsgInputStopped) {
	if r.currentInput == nil || m.InputID != r.currentInput.ID {
		return
	}
	in := r.currentInput
	in.EndedAt = r.now()
	if !r.inputEndpointDone {
		// Flush residual bytes, then force manual endpoint for PTT.
		for _, ev := range r.vad.Flush() {
			r.handleVADEvent(ev)
		}
		if !r.inputEndpointDone {
			if ev, ok := r.vad.ForceEndpoint(EndpointManual); ok {
				r.handleVADEvent(ev)
			}
		}
	}
	if !r.inputEndpointDone {
		// No speech recognized at all.
		r.clearSpec() // 未端点的投机快照也作废（掐掉在途那一发）
		if t := r.session.Turns[r.activeTurnID]; t != nil && !t.Terminal() {
			r.cancelTurn(t, "no_speech")
			r.activeTurnID = ""
		} else {
			r.emit("voice.turn.cancelled", map[string]any{
				"turn_id": "", "input_id": in.ID, "reason": "no_speech",
			})
		}
	}
	r.currentInput = nil
	r.inputEndpointDone = false
	r.partialTurnID = ""
	r.cancelPartialASR()
	r.resetRealtimeInputState()
	r.flushPendingReports()
	r.flushPendingSubmits()
}

func (r *Runtime) handleVADEvent(ev VADEvent) {
	if r.currentInput == nil {
		return
	}
	in := r.currentInput
	switch ev.Type {
	case VADSpeechStarted:
		if r.activeTurnID != "" {
			if t := r.session.Turns[r.activeTurnID]; t != nil && t.Status == TurnListening {
				r.cancelTurn(t, "superseded")
			}
		}
		turn := &VoiceTurn{
			ID:        r.newID("turn"),
			SessionID: r.session.ID,
			InputID:   in.ID,
			Status:    TurnCreated,
			CreatedAt: r.now(),
			UpdatedAt: r.now(),
		}
		r.setTurnStatus(turn, TurnListening)
		r.session.Turns[turn.ID] = turn
		r.session.TurnOrder = append(r.session.TurnOrder, turn.ID)
		r.activeTurnID = turn.ID
		r.beginPartialASR(turn.ID)
		r.startRealtimeUtterance(turn.ID)
		tr := r.ensureLatencyTrack(turn)
		if tr != nil {
			tr.speechStartedAt = r.now()
		}
		r.emit("voice.speech.started", map[string]any{
			"input_id": in.ID, "turn_id": turn.ID, "timestamp": r.now().UTC().Format(time.RFC3339Nano),
		})
		r.emit("voice.turn.started", map[string]any{"turn_id": turn.ID, "input_id": in.ID})
	case VADSpeechEnded:
		if r.inputEndpointDone {
			return
		}
		r.inputEndpointDone = true
		// 端点之后不再有增量转写（在途结果由 onASRPartial 按 turn 状态丢弃）。
		// 同时掐掉在途那一发：本机 mlx 服务是串行推理，留着它会挡住最终整段 ASR。
		r.partialTurnID = ""
		r.cancelPartialASR()
		// 真流式回显会话也就到这里：关掉（不 commit），终稿走下面的整段 ASR。
		r.endRealtimeUtterance()
		in.EndpointReason = ev.Reason
		in.DurationMs = ev.DurationMs
		in.Bytes = len(ev.Audio)
		turn := r.session.Turns[r.activeTurnID]
		if ev.TooShort {
			// 端点事件契约：客户端只在收到 voice.speech.ended 时结束当前输入段
			//（发 input.stopped）并在 ready 后开新 input。TooShort 也要发 —— 否则浏览器
			// 继续往旧 input 发帧，而服务端 inputEndpointDone=true 后整段丢弃 → 麦克风
			// 永久失聪（连接还在、说什么都没反应）。
			turnID := ""
			if turn != nil {
				turnID = turn.ID
			}
			r.emit("voice.speech.ended", map[string]any{
				"input_id": in.ID, "turn_id": turnID, "reason": string(ev.Reason),
				"duration_ms": ev.DurationMs, "speech_ms": ev.SpeechMs, "too_short": true,
				"timestamp": r.now().UTC().Format(time.RFC3339Nano),
			})
			r.clearSpec()
			if turn != nil && !turn.Terminal() {
				r.cancelTurn(turn, "too_short")
				r.activeTurnID = ""
			} else {
				r.emit("voice.turn.cancelled", map[string]any{
					"turn_id": "", "input_id": in.ID, "reason": "too_short",
				})
			}
			return
		}
		if turn == nil {
			turn = &VoiceTurn{
				ID: r.newID("turn"), SessionID: r.session.ID, InputID: in.ID,
				Status: TurnCreated, CreatedAt: r.now(), UpdatedAt: r.now(),
			}
			r.setTurnStatus(turn, TurnListening)
			r.session.Turns[turn.ID] = turn
			r.session.TurnOrder = append(r.session.TurnOrder, turn.ID)
			r.activeTurnID = turn.ID
			r.emit("voice.turn.started", map[string]any{"turn_id": turn.ID, "input_id": in.ID})
		}
		if turn.Status == TurnListening {
			r.setTurnStatus(turn, TurnTranscribing)
			turn.UpdatedAt = r.now()
		}
		now := r.now()
		if tr := r.ensureLatencyTrack(turn); tr != nil {
			trailing := ev.TrailingSilenceMs
			if trailing < 0 {
				trailing = 0
			}
			if ev.DurationMs > 0 && trailing > ev.DurationMs {
				trailing = ev.DurationMs
			}
			tr.endpointAt = now
			tr.trailingSilenceMs = trailing
			tr.endpointReason = ev.Reason
			tr.anchorAt = now.Add(-time.Duration(trailing) * time.Millisecond)
			if !tr.speechStartedAt.IsZero() && tr.anchorAt.Before(tr.speechStartedAt) {
				tr.anchorAt = tr.speechStartedAt
			}
		}
		r.emit("voice.speech.ended", map[string]any{
			"input_id": in.ID, "turn_id": turn.ID, "reason": string(ev.Reason),
			"duration_ms": ev.DurationMs, "speech_ms": ev.SpeechMs,
			"timestamp": now.UTC().Format(time.RFC3339Nano),
		})
		r.emitTurnLatency(turn, "measuring")
		// 投机终稿复用：端点到时若快照期间没有新语音（valid），直接用提前发出的结果：
		//   - 已返回：立即推进（省掉整段 ASR 的 150–290ms）；
		//   - 在途：转 Transcribing 等 MsgSpecASR，结果回来再推进；
		//   - 出错/过期：清掉，走正常 startASR（不改变原有行为）。
		if spec := r.spec; spec != nil && spec.valid && spec.turnID == turn.ID {
			spec.atEndpoint = true
			spec.endpointPCM = append([]byte(nil), ev.Audio...)
			spec.endpointDurMs = ev.DurationMs
			if spec.done {
				result, specErr := spec.result, spec.err
				r.clearSpec()
				if specErr == nil && strings.TrimSpace(result.Text) != "" {
					r.onASRResult(MsgASRResult{InputID: spec.inputID, TurnID: turn.ID, Result: result, Speculative: true})
					return
				}
				r.startASR(turn, in, ev.Audio)
				return
			}
			return
		}
		r.clearSpec()
		r.startASR(turn, in, ev.Audio)
	}
}

func (r *Runtime) startASR(turn *VoiceTurn, in *VoiceInput, pcm []byte) {
	r.startASRWith(turn, in.ID, in.Format, in.DurationMs, pcm)
}

func (r *Runtime) startASRWith(turn *VoiceTurn, inputID string, format AudioFormat, durationMs int64, pcm []byte) {
	if turn == nil || r.asrStarted[turn.ID] {
		return
	}
	r.asrStarted[turn.ID] = true
	if r.asr == nil {
		r.spawn(func() {
			r.deliver(MsgASRResult{InputID: inputID, TurnID: turn.ID, Err: errors.New("asr provider unavailable")})
		})
		return
	}
	req := ASRRequest{InputID: inputID, Format: format, PCM: append([]byte(nil), pcm...), DurationMs: durationMs}
	r.spawn(func() {
		ctx, cancel := context.WithTimeout(r.ctx, r.cfg.ASRTimeout)
		defer cancel()
		res, err := r.asr.Transcribe(ctx, req)
		r.deliver(MsgASRResult{InputID: inputID, TurnID: turn.ID, Result: res, Err: err})
	})
}

// ─────────────────────── 投机终稿 ASR（B1） ───────────────────────
//
// 语义端点只知道「文本看着说完了」，还要等满静音阈值才端点；这期间先对当前
// utterance 快照提前跑一次整段 ASR（单飞）。端点到来时：
//   - 快照之后没有新语音帧（SpeechMs 未增长）→ 复用结果，省掉端点后的整段等待；
//   - 用户又说了 → 之前已经 clearSpec，重新走正常 ASR。
// 失败不放大：任何错误都退回正常 ASR。

func (r *Runtime) clearSpec() {
	spec := r.spec
	if r.specCancel != nil {
		r.specCancel()
		r.specCancel = nil
	}
	r.spec = nil
	// 端点已到、结果仍在途时被作废（新 input / 取消）：这一轮已经转 Transcribing
	// 且正常 ASR 还没发过 —— 必须回落整段 ASR，否则轮次永远卡在转写中。
	if spec != nil && spec.atEndpoint && !spec.done {
		if turn := r.session.Turns[spec.turnID]; turn != nil &&
			turn.Status == TurnTranscribing && !r.asrStarted[turn.ID] {
			r.startASRWith(turn, spec.inputID, spec.format, spec.endpointDurMs, spec.endpointPCM)
		}
	}
}

func (r *Runtime) maybeSpeculativeASR() {
	if !r.cfg.SpeculativeASR || r.vad == nil || r.asr == nil || r.inputEndpointDone || r.currentInput == nil || r.activeTurnID == "" {
		return
	}
	// 真流式会话正在回显：语义提示已经拿到，不再额外发整段快照（抢串行推理）。
	if r.realtimeUtteranceActive() {
		return
	}
	if r.spec != nil {
		return
	}
	// 增量转写仍在途时别并发再发一发（本机 mlx 串行推理，两发会互相排队拖慢端点）。
	if r.partialInFlight {
		return
	}
	turn := r.session.Turns[r.activeTurnID]
	if turn == nil || turn.Status != TurnListening {
		return
	}
	hint := semanticHintOf(r.partialLastText)
	if hint != semanticStrong && hint != semanticComplete {
		return
	}
	if r.vad.TrailingSilenceMs() < r.cfg.SpeculativeASRProbeMs {
		return
	}
	in := r.currentInput
	format := in.Format.Normalize()
	if r.vad.SpeechMs() == 0 {
		return
	}
	pcm := append([]byte(nil), r.vad.UtteranceSnapshot()...)
	if len(pcm) < r.partialMinBytes(format) {
		return
	}
	bytesPerMs := voiceBytesPerMs(format)
	if bytesPerMs < 1 {
		bytesPerMs = 1
	}
	r.specReq++
	spec := &specASR{
		reqID: r.specReq, turnID: turn.ID, inputID: in.ID, format: format,
		durationMs: int64(len(pcm) / bytesPerMs), speechMs: r.vad.SpeechMs(),
		valid: true,
	}
	r.spec = spec
	req := ASRRequest{InputID: in.ID, Format: format, PCM: pcm, DurationMs: spec.durationMs}
	ctx, cancel := context.WithTimeout(r.ctx, r.cfg.ASRTimeout)
	r.specCancel = cancel
	r.spawn(func() {
		defer cancel()
		res, err := r.asr.Transcribe(ctx, req)
		r.deliver(MsgSpecASR{ReqID: spec.reqID, InputID: in.ID, TurnID: turn.ID, Result: res, Err: err})
	})
}

func (r *Runtime) onSpecASR(m MsgSpecASR) {
	spec := r.spec
	if spec == nil || spec.reqID != m.ReqID {
		return // 旧发结果（快照已作废/新一次投机）
	}
	if r.specCancel != nil {
		r.specCancel()
		r.specCancel = nil
	}
	spec.done = true
	spec.result = m.Result
	spec.err = m.Err
	if !spec.atEndpoint {
		return // 端点还没到：先存着，端点时直接复用
	}
	turn := r.session.Turns[spec.turnID]
	endpointPCM := spec.endpointPCM
	endpointDurMs := spec.endpointDurMs
	format := spec.format
	inputID := spec.inputID
	result, specErr := spec.result, spec.err
	r.clearSpec()
	if turn == nil || turn.Status != TurnTranscribing {
		return
	}
	if specErr == nil && strings.TrimSpace(result.Text) != "" {
		r.onASRResult(MsgASRResult{InputID: inputID, TurnID: turn.ID, Result: result, Speculative: true})
		return
	}
	r.startASRWith(turn, inputID, format, endpointDurMs, endpointPCM)
}

// ─────────────────────── 增量转写（边说话边出字） ───────────────────────
//
// 只在「说话中」用当前 utterance 快照转写并发 voice.transcript.partial：
//   · 不提交回合、不落账本、不写错误态（失败就等最终文本，绝不打断收音）；
//   · 同一时刻只有一发在途（partialInFlight），结束通知回来前不重复发请求；
//   · 文本与上一次相同就不发（ASR 重转会反复给出同一句）；新文本是上一次的前缀
//     （快照重转从第一句重新解码）也不发——回显不能往回退；
//   · PartialASRStreaming 开且 provider 协商通过时走结果侧流式（一次请求里逐 token
//     回调累计文本）；否则仍是每个间隔整段重转一次；
//   · 端点 / 新输入 / 取消时掐掉在途那一发（本机服务串行推理，留着会挡住最终整段 ASR）。

func (r *Runtime) beginPartialASR(turnID string) {
	r.cancelPartialASR()
	r.partialReq++
	r.partialTurnID = turnID
	r.partialInFlight = false
	r.partialLastAt = time.Time{}
	r.partialLastText = ""
}

// cancelPartialASR 取消在途的增量转写（幂等）。在途结果仍会回到 actor，但按 ReqID 丢弃。
func (r *Runtime) cancelPartialASR() {
	if r.partialCancel != nil {
		r.partialCancel()
		r.partialCancel = nil
	}
}

func (r *Runtime) partialMinBytes(format AudioFormat) int {
	return int(r.cfg.PartialASRMinAudio.Milliseconds()) * voiceBytesPerMs(format)
}

func voiceBytesPerMs(format AudioFormat) int {
	f := format.Normalize()
	bytesPerMs := f.SampleRate * f.Channels * 2 / 1000
	if f.Codec == "pcm8" {
		bytesPerMs = f.SampleRate * f.Channels / 1000
	}
	if bytesPerMs < 1 {
		bytesPerMs = 1
	}
	return bytesPerMs
}

func (r *Runtime) maybePartialASR() {
	if r.cfg.PartialASRInterval <= 0 || r.asr == nil || r.partialInFlight || r.partialTurnID == "" {
		return
	}
	// 真流式会话正在回显这一句：不让快照重转再发一套（两套 partial 会互相打架、
	// 还会抢本机串行推理）。
	if r.realtimeUtteranceActive() {
		return
	}
	// 播报期不跑增量转写：本机 mlx 的 ASR 与 TTS 串行共享推理 worker，空转的
	// partial 会抢占 TTS 生成（打断关键字检测走 maybeBargeASR，另有一条节拍）。
	if r.outputActive() {
		return
	}
	in := r.currentInput
	if in == nil || r.inputEndpointDone || !r.vad.InSpeech() {
		return
	}
	now := r.now()
	if !r.partialLastAt.IsZero() && now.Sub(r.partialLastAt) < r.cfg.PartialASRInterval {
		return
	}
	pcm := r.vad.UtteranceSnapshot()
	if len(pcm) == 0 || len(pcm) < r.partialMinBytes(in.Format) {
		return
	}
	format := in.Format.Normalize()
	bytesPerMs := format.SampleRate * format.Channels * 2 / 1000
	if format.Codec == "pcm8" {
		bytesPerMs = format.SampleRate * format.Channels / 1000
	}
	if bytesPerMs < 1 {
		bytesPerMs = 1
	}
	req := ASRRequest{InputID: in.ID, Format: format, PCM: pcm, DurationMs: int64(len(pcm) / bytesPerMs)}
	turnID, inputID := r.partialTurnID, in.ID
	r.partialReq++
	reqID := r.partialReq
	r.partialInFlight = true
	r.partialLastAt = now
	// ctx 在 actor 侧创建，好让端点能掐掉这一发（在途 goroutine 里 defer cancel 释放）。
	ctx, cancel := context.WithTimeout(r.ctx, r.cfg.ASRTimeout)
	r.partialCancel = cancel
	if r.partialStream != nil {
		stream, asr := r.partialStream, r.asr
		r.spawn(func() {
			defer cancel()
			var emitted atomic.Bool
			err := stream.StreamTranscribe(ctx, req, func(part ASRPartial) {
				emitted.Store(true)
				r.deliver(MsgASRPartial{ReqID: reqID, InputID: inputID, TurnID: turnID, Text: part.Text, Streaming: true})
			})
			if err != nil && !emitted.Load() && ctx.Err() == nil {
				// 首字之前流式就不可用：这一发降级成原有的一次整段转写（失败照旧静默）。
				res, ferr := asr.Transcribe(ctx, req)
				r.deliver(MsgASRPartial{ReqID: reqID, InputID: inputID, TurnID: turnID, Text: res.Text, Err: ferr})
				return
			}
			r.deliver(MsgASRPartial{ReqID: reqID, InputID: inputID, TurnID: turnID, Err: err})
		})
		return
	}
	r.spawn(func() {
		defer cancel()
		res, err := r.asr.Transcribe(ctx, req)
		r.deliver(MsgASRPartial{ReqID: reqID, InputID: inputID, TurnID: turnID, Text: res.Text, Err: err})
	})
}

func (r *Runtime) onASRPartial(m MsgASRPartial) {
	if m.ReqID != r.partialReq {
		return // 旧发的在途结果（新一发/新回合已经开始）
	}
	if !m.Streaming {
		// 收尾通知：清在途标记，允许下一个间隔再发。
		r.partialInFlight = false
		r.partialCancel = nil
	}
	if m.TurnID == "" || m.TurnID != r.partialTurnID {
		return
	}
	turn := r.session.Turns[m.TurnID]
	if turn == nil || turn.Status != TurnListening {
		return
	}
	if m.Err != nil {
		return
	}
	text := strings.TrimSpace(m.Text)
	if text == "" || text == r.partialLastText {
		return
	}
	if strings.HasPrefix(r.partialLastText, text) {
		// 新文本只是已显示文本的前缀（快照重转从第一句重新解码）：不往回退。
		return
	}
	r.partialLastText = text
	r.applySemanticEndpoint(text)
	r.emit("voice.transcript.partial", map[string]any{
		"input_id": m.InputID, "turn_id": m.TurnID, "text": text, "final": false,
	})
}

// applySemanticEndpoint 用刚拿到的增量转写文本改写本次端点的静音阈值：
// 说完了（句末标点/语气词）提前收，话没说完（逗号/连接词）多等一点，其余回基础值。
// 只在说话中（turn 仍在 listening、尚未端点）生效；不提交回合、不发事件。
func (r *Runtime) applySemanticEndpoint(text string) {
	if !r.cfg.SemanticEndpoint || r.vad == nil || r.inputEndpointDone {
		return
	}
	switch semanticHintOf(text) {
	case semanticStrong:
		strong := r.cfg.SemanticStrongMs
		if strong <= 0 {
			strong = 180
		}
		r.vad.SetSemanticSilenceMs(strong)
	case semanticComplete:
		r.vad.SetSemanticSilenceMs(r.cfg.SemanticCompleteMs)
	case semanticContinuing:
		r.vad.SetSemanticSilenceMs(r.cfg.SemanticContinueMs)
	default:
		r.vad.SetSemanticSilenceMs(0)
	}
}

// 语音归属门（M3，见 gate.go）：在 ASR 终稿之后、提交 Agent 之前裁决。
// 只看能拿到的证据（本次文本 / 置信度 / 最近播报文本 / 输出状态），不做语义猜测。
func (r *Runtime) gateTranscript(text string, confidence *float64) GateDecision {
	cfg := r.cfg.Gate
	if !cfg.Enabled() {
		return GateAddress
	}
	var recent []string
	for i := len(r.session.ResponseOrder) - 1; i >= 0 && len(recent) < 3; i-- {
		if resp := r.session.Responses[r.session.ResponseOrder[i]]; resp != nil && strings.TrimSpace(resp.GeneratedText) != "" {
			recent = append(recent, resp.GeneratedText)
		}
	}
	attention := true
	if cfg.Normalize().Ambient {
		attention = !r.now().After(r.attentionUntil)
	}
	return cfg.Decide(GateInput{
		Text: text, Confidence: confidence,
		OutputActive: r.outputActive(), OutputEndedAt: r.outputEndedAt, Now: r.now(),
		RecentAssistantTexts: recent, AttentionActive: attention,
	})
}

func (r *Runtime) extendAttention() {
	window := time.Duration(r.cfg.Gate.Normalize().AmbientWindowMs) * time.Millisecond
	if window <= 0 {
		window = 30 * time.Second
	}
	r.attentionUntil = r.now().Add(window)
}

func (r *Runtime) onASRResult(m MsgASRResult) {
	turn := r.session.Turns[m.TurnID]
	if turn == nil {
		for _, t := range r.session.Turns {
			if t.InputID == m.InputID {
				turn = t
				break
			}
		}
	}
	if turn == nil || turn.Status != TurnTranscribing {
		return
	}
	if r.spec != nil && r.spec.turnID == turn.ID {
		r.clearSpec()
	}
	if m.Speculative {
		if tr := r.ensureLatencyTrack(turn); tr != nil {
			tr.asrReused = true
		}
	}
	if m.Err != nil {
		code := "asr_error"
		if c, _, ok := ASRErrorInfo(m.Err); ok && c != "" {
			code = c
		}
		r.failTurn(turn, "asr_error", m.Err.Error())
		r.emit("voice.error", map[string]any{"code": code, "message": m.Err.Error(), "input_id": m.InputID})
		return
	}
	text := strings.TrimSpace(m.Result.Text)
	if text == "" {
		r.cancelTurn(turn, "no_speech")
		return
	}
	if decision := r.gateTranscript(text, m.Result.Confidence); decision != GateAddress {
		r.emit("voice.turn.ignored", map[string]any{
			"turn_id": turn.ID, "input_id": m.InputID, "reason": string(decision), "text": text,
		})
		r.cancelTurn(turn, "ignored:"+string(decision))
		return
	}
	r.extendAttention()
	transcript := Transcript{
		ID:         r.newID("tr"),
		InputID:    m.InputID,
		TurnID:     turn.ID,
		Text:       text,
		Language:   m.Result.Language,
		Confidence: m.Result.Confidence,
		Final:      true,
		StartMs:    m.Result.StartMs,
		EndMs:      m.Result.EndMs,
	}
	turn.Transcript = transcript
	turn.UpdatedAt = r.now()
	if err := transitionTurn(turn, TurnRecognized); err != nil {
		r.failTurn(turn, "invalid_state", err.Error())
		return
	}
	r.emit("voice.transcript.final", map[string]any{
		"transcript_id": transcript.ID, "input_id": m.InputID, "turn_id": turn.ID,
		"text": transcript.Text, "language": transcript.Language,
		"confidence": transcript.Confidence, "start_ms": transcript.StartMs, "end_ms": transcript.EndMs,
	})
	if err := transitionTurn(turn, TurnCommitted); err != nil {
		r.failTurn(turn, "invalid_state", err.Error())
		return
	}
	now := r.now()
	turn.CommittedAt = &now
	turn.UpdatedAt = now
	if tr := r.ensureLatencyTrack(turn); tr != nil {
		tr.transcriptFinalAt = now
		tr.responseID = ""
		tr.generation = 0
	}
	r.ledger.RecordInput(InputRecord{
		InputID: m.InputID, TurnID: turn.ID, TranscriptID: transcript.ID,
		Text: transcript.Text, Language: transcript.Language, Final: true, Committed: true,
		StartedAt: turn.CreatedAt, EndedAt: now,
	})
	if r.activeTurnID == turn.ID {
		r.activeTurnID = ""
	}
	r.persist("turn", turn)
	r.emit("voice.turn.committed", map[string]any{
		"turn_id": turn.ID, "input_id": m.InputID, "transcript_id": transcript.ID,
		"text": transcript.Text, "language": transcript.Language, "confidence": transcript.Confidence,
	})
	r.emitTurnLatency(turn, "measuring")
	req := SubmitTurnRequest{
		VoiceSessionID: r.session.ID, TurnID: turn.ID, InputID: m.InputID,
		TranscriptID: transcript.ID, Text: transcript.Text, Language: transcript.Language,
		Confidence: transcript.Confidence, Timestamp: now,
	}
	r.enqueueTurnSubmit(turn, req)
}

func (r *Runtime) onSubmitResult(m MsgSubmitResult) {
	turn := r.session.Turns[m.TurnID]
	if turn == nil {
		return
	}
	if m.Err != nil || m.Result.Status != SubmitAccepted {
		code := string(m.Result.Status)
		msg := m.Result.Error
		if m.Err != nil {
			code = "submit_error"
			msg = m.Err.Error()
		}
		if code == "" {
			code = "submit_error"
		}
		if turn.Terminal() {
			delete(r.submitted, turn.ID)
			// 提交失败时轮已终止（提交在途时被停止打断等）：这次提交没有产生 agent run
			// → 记 runEnded，别让 submitBlocked 永久等一个不会结束的 run。
			r.turnRunEnded[turn.ID] = true
			p := r.reportInFlight[turn.ID]
			delete(r.reportInFlight, turn.ID)
			if turn.Kind == TurnKindBackgroundReport {
				name, status := p.Name, p.Status
				if name == "" {
					name = turn.TaskID
				}
				r.emit("voice.background.task", map[string]any{
					"phase": "dropped", "reason": code,
					"task_id": turn.TaskID, "task_name": name, "turn_id": turn.ID, "status": status,
				})
			}
			r.flushPendingReports()
			r.flushPendingSubmits()
			return
		}
		if turn.Kind == TurnKindBackgroundReport {
			r.onBackgroundReportSubmitFailure(turn, m, code, msg)
			return
		}
		if m.Err == nil && m.Result.Status == SubmitQueueFull {
			r.onUserSubmitBusy(turn)
			return
		}
		delete(r.submitted, turn.ID)
		r.failTurn(turn, code, msg)
		return
	}
	delete(r.submitted, turn.ID)
	if turn.Kind == TurnKindBackgroundReport {
		delete(r.reportInFlight, turn.ID)
	}
	if m.Result.RunID != "" {
		turn.AgentRunID = m.Result.RunID
		r.turnByRun[m.Result.RunID] = turn.ID
		if turn.Status == TurnCommitted {
			r.setTurnStatus(turn, TurnProcessing)
		}
	}
	turn.UpdatedAt = r.now()
	r.persist("turn", turn)
}

// ─────────────────────── 后台任务汇报轮（前后台拆分 A） ───────────────────────
//
// 宿主在后台任务完成/失败时把终态投成 MsgBackgroundReport：actor 建一条
// Kind=background_report 的 Turn（TurnCommitted），等用户没在说话、没有在途轮次
// 时再调 AgentBridge 把 task_result 投进 agent 会话（TurnID 同名）→ AgentStart/
// LLMStart/AgentEnd 经 TurnID 绑定回来，响应自然走 segmenter/TTS 播报。

func (r *Runtime) isPendingReport(turnID string) bool {
	for _, p := range r.pendingReports {
		if p.TurnID == turnID {
			return true
		}
	}
	return false
}

func (r *Runtime) isPendingSubmit(turnID string) bool {
	for _, p := range r.pendingSubmits {
		if p.turnID == turnID {
			return true
		}
	}
	return false
}

// hasPendingSubmitWork 队列里是否还有未终态的用户轮（无关的终态残留不阻塞报告/提交）。
func (r *Runtime) hasPendingSubmitWork() bool {
	for _, p := range r.pendingSubmits {
		if t := r.session.Turns[p.turnID]; t != nil && !t.Terminal() {
			return true
		}
	}
	return false
}

// isQueuedTurn 已建轮但还没提交给 agent（报告轮在 pendingReports / 用户轮在 pendingSubmits）。
// 排队轮从未有过 agent run：打断/阻塞判据不能把它当成在途 run（否则永远等不到 run 结束）。
func (r *Runtime) isQueuedTurn(turnID string) bool {
	return r.isPendingReport(turnID) || r.isPendingSubmit(turnID)
}

// reportBlocked 报告轮能否现在提交：用户正在说话（input 未端点）/ 有活跃未终态轮 /
// 有已提交但尚未完成的轮（含在途 report 轮）/ 有排队中的用户轮都等一等 —— 绝不把
// task_result 塞进正在跑的 run（Session.pollInputs 会把它当插话插进当前回答）。
func (r *Runtime) reportBlocked() bool {
	// 注意：不能按「currentInput != nil && !inputEndpointDone」判阻塞 —— 连续听下
	// 麦克风常开、idle 时也有一个未完端点的 input，那样报告会被永远卡住。
	// 真正「用户在说话」= 存在未终态的 Listening/Transcribing/... 轮。
	if r.hasPendingSubmitWork() {
		return true
	}
	for _, t := range r.session.Turns {
		if t == nil || t.Terminal() {
			continue
		}
		if t.Kind == TurnKindBackgroundReport {
			// 仍在排队的报告轮不算阻塞（它是待提交的），已提交的才算。
			if (t.Status == TurnCommitted || t.Status == TurnProcessing) && !r.isPendingReport(t.ID) {
				return true
			}
			continue
		}
		switch t.Status {
		case TurnListening, TurnTranscribing, TurnRecognized, TurnCommitted, TurnProcessing:
			return true
		}
	}
	return false
}

// ─────────────────────── 用户轮串行提交（连续听 B0） ───────────────────────
//
// 连续听下用户在上一轮 ASR/LLM 还没完成时继续说话：新一轮照常收音/转写/提交，
// 但不能在上一轮 run 还活跃时 SubmitTurn —— 否则会话的 pollInputs 会把新输入当
// 插话塞进上一轮的回答（新轮拿不到自己的 AgentStart/响应，永远停在 committed）。
// 所以已提交未收尾的轮（含报告轮）还在时，新一轮先进 pendingSubmits，等前者收尾再提交。

func (r *Runtime) submitBlocked(exceptTurnID string) bool {
	for _, t := range r.session.Turns {
		if t == nil || t.ID == exceptTurnID {
			continue
		}
		switch t.Status {
		case TurnCommitted, TurnProcessing:
			// 排队未提交的轮（pendingSubmits / pendingReports）没有 agent run：
			// 不能当成「在途轮」挡住队首提交 —— 否则 ≥2 条排队用户轮互相卡死。
			if r.isQueuedTurn(t.ID) {
				continue
			}
			return true
		case TurnInterrupted:
			if !r.turnRunEnded[t.ID] && !r.isQueuedTurn(t.ID) {
				return true
			}
		}
	}
	return false
}

func (r *Runtime) submitTurnAsync(turn *VoiceTurn, req SubmitTurnRequest) {
	if turn == nil {
		return
	}
	state := r.submitted[turn.ID]
	state.req = req
	r.submitted[turn.ID] = state
	r.spawn(func() {
		res, err := r.agent.SubmitTurn(r.ctx, req)
		r.deliver(MsgSubmitResult{TurnID: turn.ID, Result: res, Err: err})
	})
}

func (r *Runtime) enqueueTurnSubmit(turn *VoiceTurn, req SubmitTurnRequest) {
	if turn == nil {
		return
	}
	if len(r.pendingSubmits) > 0 || r.submitBlocked(turn.ID) {
		if len(r.pendingSubmits) >= maxPendingSubmits {
			r.failTurn(turn, "voice_queue_full", "too many queued voice turns")
			return
		}
		r.pendingSubmits = append(r.pendingSubmits, pendingSubmit{turnID: turn.ID, req: req})
		return
	}
	r.submitTurnAsync(turn, req)
}

func (r *Runtime) flushPendingSubmits() {
	for len(r.pendingSubmits) > 0 {
		next := r.pendingSubmits[0]
		turn := r.session.Turns[next.turnID]
		if turn == nil || turn.Terminal() {
			delete(r.submitted, next.turnID)
			r.pendingSubmits = r.pendingSubmits[1:]
			continue
		}
		if r.submitBlocked(turn.ID) {
			return
		}
		if wait := next.retryAfter.Sub(r.now()); wait > 0 {
			r.scheduleSubmitRetry(wait)
			return
		}
		r.pendingSubmits = r.pendingSubmits[1:]
		r.submitTurnAsync(turn, next.req)
		// 提交后它仍是 Committed（等 MsgSubmitResult/AgentTurnBound），下一条等它收尾。
		return
	}
}

func (r *Runtime) onBackgroundReport(m MsgBackgroundReport) {
	if r.session.Terminal() {
		return
	}
	turnID := strings.TrimSpace(m.TurnID)
	if turnID == "" {
		turnID = r.newID("turn")
	}
	if _, exists := r.session.Turns[turnID]; exists {
		return
	}
	if len(r.pendingReports) >= maxPendingReports {
		r.emit("voice.background.task", map[string]any{
			"phase": "dropped", "reason": "report_queue_full",
			"task_id": m.TaskID, "task_name": m.Name, "status": m.Status,
		})
		return
	}
	now := r.now()
	turn := &VoiceTurn{
		ID:        turnID,
		SessionID: r.session.ID,
		InputID:   "task:" + m.TaskID,
		Kind:      TurnKindBackgroundReport,
		TaskID:    m.TaskID,
		Status:    TurnCommitted,
		CreatedAt: now,
		UpdatedAt: now,
	}
	turn.CommittedAt = &now
	r.session.Turns[turn.ID] = turn
	r.session.TurnOrder = append(r.session.TurnOrder, turn.ID)
	r.persist("turn", turn)
	// 排队期只发 background.task（不动 UI 的 turn 状态：用户可能正在说话/听）；
	// voice.turn.started{kind:background_report} 在实际提交时才发（见 flushPendingReports）。
	r.emit("voice.background.task", map[string]any{
		"phase": "queued", "task_id": m.TaskID, "task_name": m.Name,
		"turn_id": turn.ID, "status": m.Status,
	})
	r.pendingReports = append(r.pendingReports, pendingReport{
		TurnID: turnID, TaskID: m.TaskID, Name: m.Name,
		Result: m.Result, Status: m.Status, Error: m.Error, Usage: m.Usage,
	})
	r.flushPendingReports()
	r.flushPendingSubmits()
}

func (r *Runtime) flushPendingReports() {
	if len(r.pendingReports) == 0 || r.reportBlocked() {
		return
	}
	p := r.pendingReports[0]
	if wait := p.retryAfter.Sub(r.now()); wait > 0 {
		r.scheduleReportRetry(wait)
		return
	}
	r.pendingReports = r.pendingReports[1:]
	turn := r.session.Turns[p.TurnID]
	if turn == nil || turn.Terminal() {
		r.flushPendingReports()
		return
	}
	if !r.turnStartedSent[turn.ID] {
		r.turnStartedSent[turn.ID] = true
		r.emit("voice.turn.started", map[string]any{
			"turn_id": turn.ID, "input_id": turn.InputID, "kind": string(turn.Kind),
			"task_id": p.TaskID, "task_name": p.Name, "status": p.Status,
		})
	}
	r.emit("voice.background.task", map[string]any{
		"phase": "submitting", "task_id": p.TaskID, "task_name": p.Name,
		"turn_id": p.TurnID, "status": p.Status,
	})
	p.attempts++
	r.reportInFlight[turn.ID] = p
	req := SubmitBackgroundReportRequest{
		VoiceSessionID: r.session.ID, TurnID: p.TurnID, TaskID: p.TaskID,
		Name: p.Name, Result: p.Result, Status: p.Status, Error: p.Error, Usage: p.Usage,
	}
	r.spawn(func() {
		res, err := r.agent.SubmitBackgroundReport(r.ctx, req)
		r.deliver(MsgSubmitResult{TurnID: p.TurnID, Result: res, Err: err})
	})
}

// scheduleReportRetry 单飞定时器：到点投 MsgReportRetry 重新 flush 报告队列。
func (r *Runtime) scheduleReportRetry(wait time.Duration) {
	if r.reportRetryScheduled {
		return
	}
	r.reportRetryScheduled = true
	r.spawn(func() {
		timer := time.NewTimer(wait)
		defer timer.Stop()
		select {
		case <-r.ctx.Done():
		case <-timer.C:
			r.deliver(MsgReportRetry{})
		}
	})
}

// onUserSubmitBusy 用户轮 SubmitTurn 遇会话忙（有别的 run 在跑，例如项目会话里用户
// 同时在打字聊天）：退避重排到 pendingSubmits 队首，等会话空闲再提交；超过上限则可见失败。
func (r *Runtime) onUserSubmitBusy(turn *VoiceTurn) {
	state, ok := r.submitted[turn.ID]
	if !ok || strings.TrimSpace(state.req.TurnID) == "" {
		delete(r.submitted, turn.ID)
		r.failTurn(turn, string(SubmitQueueFull), "语音会话正忙，请稍后再试")
		return
	}
	state.attempts++
	if state.attempts >= maxSubmitBusyAttempts {
		delete(r.submitted, turn.ID)
		r.failTurn(turn, string(SubmitQueueFull), "语音会话一直很忙（有其他任务在运行），请稍后再试")
		return
	}
	r.submitted[turn.ID] = state
	wait := submitBusyRetryBase
	for i := 1; i < state.attempts && wait < submitBusyRetryMax; i++ {
		wait *= 2
	}
	if wait > submitBusyRetryMax {
		wait = submitBusyRetryMax
	}
	entry := pendingSubmit{turnID: turn.ID, req: state.req, retryAfter: r.now().Add(wait)}
	r.pendingSubmits = append([]pendingSubmit{entry}, r.pendingSubmits...)
	r.scheduleSubmitRetry(wait)
}

// scheduleSubmitRetry 单飞定时器：到点投 MsgSubmitRetry 重新 flush 用户轮队列。
func (r *Runtime) scheduleSubmitRetry(wait time.Duration) {
	if r.submitRetryScheduled {
		return
	}
	if wait <= 0 {
		wait = time.Millisecond
	}
	r.submitRetryScheduled = true
	r.spawn(func() {
		timer := time.NewTimer(wait)
		defer timer.Stop()
		select {
		case <-r.ctx.Done():
		case <-timer.C:
			r.deliver(MsgSubmitRetry{})
		}
	})
}

// onBackgroundReportSubmitFailure 汇报轮提交失败：会话忙（SubmitQueueFull）是瞬态，
// 退避重试直到上限；永久失败/重试用尽必须可见（voice.background.task dropped +
// voice.turn.failed），绝不把后台任务结果静默吞掉。
func (r *Runtime) onBackgroundReportSubmitFailure(turn *VoiceTurn, m MsgSubmitResult, code, msg string) {
	p, tracked := r.reportInFlight[turn.ID]
	delete(r.reportInFlight, turn.ID)
	if tracked && !turn.Terminal() && m.Err == nil && m.Result.Status == SubmitQueueFull &&
		p.attempts < maxReportSubmitAttempts {
		shift := p.attempts - 1
		if shift < 0 {
			shift = 0
		}
		wait := reportSubmitRetryBase << shift
		if wait <= 0 {
			wait = reportSubmitRetryBase
		}
		p.retryAfter = r.now().Add(wait)
		r.pendingReports = append([]pendingReport{p}, r.pendingReports...)
		r.emit("voice.background.task", map[string]any{
			"phase": "queued", "reason": "session_busy",
			"task_id": p.TaskID, "task_name": p.Name, "turn_id": p.TurnID, "status": p.Status,
		})
		r.flushPendingReports()
		return
	}
	name, status := p.Name, p.Status
	if name == "" {
		name = turn.TaskID
	}
	r.emit("voice.background.task", map[string]any{
		"phase": "dropped", "reason": code,
		"task_id": turn.TaskID, "task_name": name, "turn_id": turn.ID, "status": status,
	})
	r.failTurn(turn, code, msg)
}

func (r *Runtime) cancelTurn(turn *VoiceTurn, reason string) {
	if turn == nil || turn.Terminal() {
		return
	}
	if turn.Status == TurnCommitted || turn.Status == TurnProcessing {
		if CanTransitionTurn(turn.Status, TurnInterrupted) {
			r.setTurnStatus(turn, TurnInterrupted)
		}
		turn.Reason = reason
		turn.UpdatedAt = r.now()
		r.emit("voice.turn.completed", map[string]any{"turn_id": turn.ID, "input_id": turn.InputID, "status": string(TurnInterrupted), "reason": reason})
		r.turnCompletedSent[turn.ID] = true
		r.finishTurnLatency(turn)
		r.persist("turn", turn)
		r.flushPendingReports()
		r.flushPendingSubmits()
		return
	}
	if CanTransitionTurn(turn.Status, TurnCancelled) {
		r.setTurnStatus(turn, TurnCancelled)
	}
	turn.Reason = reason
	turn.UpdatedAt = r.now()
	r.emit("voice.turn.cancelled", map[string]any{"turn_id": turn.ID, "input_id": turn.InputID, "reason": reason})
	r.finishTurnLatency(turn)
	r.persist("turn", turn)
	r.flushPendingReports()
	r.flushPendingSubmits()
}

func (r *Runtime) failTurn(turn *VoiceTurn, code, message string) {
	if turn == nil || turn.Terminal() {
		return
	}
	if CanTransitionTurn(turn.Status, TurnFailed) {
		r.setTurnStatus(turn, TurnFailed)
	}
	turn.Reason = code
	turn.UpdatedAt = r.now()
	r.emit("voice.turn.failed", map[string]any{"turn_id": turn.ID, "input_id": turn.InputID, "reason": code, "message": message})
	r.finishTurnLatency(turn)
	r.persist("turn", turn)
	r.pruneHistory()
	r.flushPendingReports()
	r.flushPendingSubmits()
}

func (r *Runtime) onAgentEvent(ev AgentEvent) {
	switch ev.Kind {
	case AgentTurnBound:
		r.bindTurn(ev)
	case AgentResponseStartedEv:
		r.onAgentResponseStarted(ev)
	case AgentResponseDeltaEv:
		r.onAgentResponseDelta(ev)
	case AgentResponseCompletedEv:
		r.onAgentResponseCompleted(ev)
	case AgentResponseCancelledEv:
		r.onAgentResponseCancelled(ev)
	case AgentResponseFailedEv:
		r.onAgentResponseFailed(ev)
	case AgentRunEndedEv:
		r.onAgentRunEnded(ev)
	case AgentCancelSettledEv:
		r.onAgentCancelSettled(ev)
	case AgentApprovalResolvedEv:
		r.onApprovalResolved(ev)
	}
}

func (r *Runtime) findTurnBy(ev AgentEvent) *VoiceTurn {
	if ev.TurnID != "" {
		if t := r.session.Turns[ev.TurnID]; t != nil {
			return t
		}
	}
	if ev.InputID != "" {
		for _, t := range r.session.Turns {
			if t.InputID == ev.InputID {
				return t
			}
		}
	}
	if ev.RunID != "" {
		if id := r.turnByRun[ev.RunID]; id != "" {
			return r.session.Turns[id]
		}
		for _, t := range r.session.Turns {
			if t.AgentRunID == ev.RunID {
				return t
			}
		}
	}
	if ev.ResponseID != "" {
		if id := r.turnByResponse[ev.ResponseID]; id != "" {
			return r.session.Turns[id]
		}
	}
	return nil
}

func (r *Runtime) bindTurn(ev AgentEvent) {
	turn := r.findTurnBy(ev)
	if turn == nil {
		return
	}
	if ev.RunID != "" {
		turn.AgentRunID = ev.RunID
		r.turnByRun[ev.RunID] = turn.ID
	}
	if turn.Status == TurnCommitted {
		r.setTurnStatus(turn, TurnProcessing)
	}
	turn.UpdatedAt = r.now()
	r.persist("turn", turn)
	if reason, ok := r.pendingCancel[turn.ID]; ok && ev.RunID != "" {
		delete(r.pendingCancel, turn.ID)
		r.cancelAgentRun(turn, reason)
	}
}

func (r *Runtime) onAgentResponseStarted(ev AgentEvent) {
	turn := r.findTurnBy(ev)
	if turn == nil {
		return
	}
	if turn.Status == TurnInterrupted {
		reason := InterruptUserStop
		if turn.Interrupt != nil && turn.Interrupt.Reason != "" {
			reason = turn.Interrupt.Reason
		}
		r.cancelAgentRun(turn, reason)
		// A late response started after the turn was interrupted is not played,
		// but its text still belongs in the ledger (never silently drop it).
		if ev.ResponseID != "" {
			if _, exists := r.session.Responses[ev.ResponseID]; !exists {
				now := r.now()
				resp := &VoiceResponse{
					ID: ev.ResponseID, TurnID: turn.ID, RunID: ev.RunID,
					AgentResponseID: ev.ResponseID, Generation: r.session.Generation,
					Delivery: DeliveryInterrupted, Playback: PlaybackInterrupted,
					CreatedAt: now, UpdatedAt: now, Sealed: true,
				}
				r.session.Responses[resp.ID] = resp
				r.session.ResponseOrder = append(r.session.ResponseOrder, resp.ID)
				turn.ResponseIDs = append(turn.ResponseIDs, resp.ID)
				r.turnByResponse[resp.ID] = turn.ID
				r.ledger.EnsureResponse(ResponseRecord{
					ResponseID: resp.ID, RunID: resp.RunID, TurnID: turn.ID,
					Generation: resp.Generation, Delivery: DeliveryInterrupted,
					Playback: PlaybackInterrupted, UpdatedAt: now,
				})
				r.ledger.Seal(resp.ID, now)
				r.persist("response", resp)
			}
		}
		return
	}
	responseID := ev.ResponseID
	if responseID == "" {
		responseID = r.newID("resp")
	}
	if _, exists := r.session.Responses[responseID]; exists {
		return
	}
	r.session.Generation++
	now := r.now()
	runID := ev.RunID
	if runID == "" {
		runID = turn.AgentRunID
	}
	if tr := r.ensureLatencyTrack(turn); tr != nil {
		if tr.responseStartedAt.IsZero() {
			tr.responseStartedAt = timeOrNow(ev.Timestamp, now)
		}
		if tr.responseID == "" {
			tr.responseID = responseID
			tr.generation = r.session.Generation
		}
		if ev.Model != "" && (tr.llmModel == "" || tr.firstTokenAt.IsZero()) {
			tr.llmModel = ev.Model
		}
	}
	resp := &VoiceResponse{
		ID: responseID, TurnID: turn.ID, RunID: runID, AgentResponseID: responseID,
		Generation: r.session.Generation, Delivery: DeliveryReceiving, Playback: PlaybackIdle,
		CreatedAt: now, UpdatedAt: now,
	}
	r.session.Responses[responseID] = resp
	r.session.ResponseOrder = append(r.session.ResponseOrder, responseID)
	turn.ResponseIDs = append(turn.ResponseIDs, responseID)
	r.turnByResponse[responseID] = turn.ID
	if turn.Status == TurnCommitted {
		r.setTurnStatus(turn, TurnProcessing)
	}
	r.ledger.EnsureResponse(ResponseRecord{
		ResponseID: responseID, RunID: runID, TurnID: turn.ID, Generation: resp.Generation,
		Delivery: DeliveryReceiving, Playback: PlaybackIdle, UpdatedAt: now,
	})
	r.persist("response", resp)
	r.emitGen("voice.response.started", resp.Generation, map[string]any{
		"response_id": responseID, "turn_id": turn.ID, "run_id": runID, "generation": resp.Generation,
	})
	r.emitTurnLatency(turn, "measuring")
	r.speech.PublishResponse(AgentResponseEvent{
		Type: AgentResponseStarted, SessionID: r.cfg.AgentSessionID, RunID: runID,
		ResponseID: responseID, Generation: resp.Generation, Timestamp: now,
	})
	r.advanceActiveResponse()
}

func (r *Runtime) onAgentResponseDelta(ev AgentEvent) {
	resp := r.session.Responses[ev.ResponseID]
	if resp == nil {
		return
	}
	now := r.now()
	r.ledger.AppendGenerated(resp.ID, ev.Text, now)
	r.syncResponseFromLedger(resp)
	if tr := r.latency[resp.TurnID]; tr != nil && tr.firstTokenAt.IsZero() && (ev.Text != "" || ev.Sequence > 0) {
		tr.firstTokenAt = timeOrNow(ev.Timestamp, now)
		if tr.responseID == "" {
			tr.responseID = resp.ID
			tr.generation = resp.Generation
		}
		if tr.responseStartedAt.IsZero() {
			tr.responseStartedAt = tr.transcriptFinalAt
			if tr.responseStartedAt.IsZero() {
				tr.responseStartedAt = tr.firstTokenAt
			}
		}
		if turn := r.session.Turns[resp.TurnID]; turn != nil {
			r.emitTurnLatency(turn, "measuring")
		}
	}
	if resp.Delivery != DeliveryReceiving {
		return // late/interrupted response: keep text in ledger, do not synthesize
	}
	r.speech.PublishResponse(AgentResponseEvent{
		Type: AgentResponseContentDelta, SessionID: r.cfg.AgentSessionID, RunID: resp.RunID,
		ResponseID: resp.ID, Generation: resp.Generation, Sequence: ev.Sequence, Content: ev.Text, Partial: true, Timestamp: now,
	})
}

func (r *Runtime) onAgentResponseCompleted(ev AgentEvent) {
	resp := r.session.Responses[ev.ResponseID]
	if resp == nil {
		return
	}
	now := r.now()
	r.ledger.SetGenerated(resp.ID, ev.Text, ev.Complete, now)
	r.syncResponseFromLedger(resp)
	if tr := r.latency[resp.TurnID]; tr != nil && tr.firstTokenAt.IsZero() && ev.Text != "" {
		tr.firstTokenAt = timeOrNow(ev.Timestamp, now)
		if tr.responseID == "" {
			tr.responseID = resp.ID
			tr.generation = resp.Generation
		}
		if tr.responseStartedAt.IsZero() {
			tr.responseStartedAt = tr.transcriptFinalAt
			if tr.responseStartedAt.IsZero() {
				tr.responseStartedAt = tr.firstTokenAt
			}
		}
		if turn := r.session.Turns[resp.TurnID]; turn != nil {
			r.emitTurnLatency(turn, "measuring")
		}
	}
	if resp.Delivery != DeliveryReceiving {
		return
	}
	if resp.SpeechTaskID == "" && strings.TrimSpace(resp.GeneratedText) == "" {
		// 没有可播报文本（纯工具调用轮 / 空回答）：speech 运行时不会建 task，也就不会
		// 回 SpeechTaskCompleted —— 不在这里收口的话响应永远停在 receiving 占着
		// ActiveResponseID，turn/队列全部卡死（2026-12 corner case）。
		r.finishEmptyResponse(resp, now)
		return
	}
	r.speech.PublishResponse(AgentResponseEvent{
		Type: AgentResponseContentCompleted, SessionID: r.cfg.AgentSessionID, RunID: resp.RunID,
		ResponseID: resp.ID, Generation: resp.Generation, Content: ev.Text, Partial: false, Timestamp: now,
	})
	r.speech.PublishResponse(AgentResponseEvent{
		Type: AgentResponseCompleted, SessionID: r.cfg.AgentSessionID, RunID: resp.RunID,
		ResponseID: resp.ID, Generation: resp.Generation, Content: ev.Text, Timestamp: now,
	})
}

// finishEmptyResponse 收口没有可播报文本的响应（DeliveryOnly）：标记 delivered 并
// 直接走 response.ended(reason=delivered)，让 ActiveResponseID 推进、turn 可完成。
func (r *Runtime) finishEmptyResponse(resp *VoiceResponse, now time.Time) {
	if resp == nil || resp.Delivery != DeliveryReceiving {
		return
	}
	r.ledger.MarkDeliveryOnly(resp.ID, now)
	if lr := r.ledger.Response(resp.ID); lr != nil && CanTransitionDelivery(lr.Delivery, DeliveryDelivered) {
		_ = r.ledger.SetDelivery(resp.ID, DeliveryDelivered, now)
	}
	r.syncResponseFromLedger(resp)
	r.persist("response", resp)
	r.maybeEndResponse(resp)
}

func (r *Runtime) onAgentResponseCancelled(ev AgentEvent) {
	resp := r.session.Responses[ev.ResponseID]
	if resp == nil {
		return
	}
	now := r.now()
	r.ledger.SetGenerated(resp.ID, ev.Text, false, now)
	lr := r.ledger.Response(resp.ID)
	if lr != nil && CanTransitionDelivery(lr.Delivery, DeliveryInterrupted) {
		_ = r.ledger.SetDelivery(resp.ID, DeliveryInterrupted, now)
	}
	r.syncResponseFromLedger(resp)
	r.speech.PublishResponse(AgentResponseEvent{
		Type: AgentResponseCancelled, SessionID: r.cfg.AgentSessionID, RunID: resp.RunID,
		ResponseID: resp.ID, Generation: resp.Generation, Content: ev.Text, Reason: ev.CancelReason, Timestamp: now,
	})
	// F3: if an interrupt is pending settlement, the seal window must stay open
	// for the client's old-generation playback.interrupted/completed receipt.
	// Only a cancellation without a pending interrupt seals immediately.
	if lr == nil || lr.Interrupted == nil {
		r.ledger.Seal(resp.ID, now)
		resp.Sealed = true
	}
	r.maybeEndResponse(resp)
	if t := r.session.Turns[resp.TurnID]; t != nil {
		if tr := r.latency[t.ID]; tr != nil && tr.firstAudioSent.IsZero() && !tr.terminalEmitted {
			r.emitTurnLatency(t, "cancelled")
		}
		r.checkTurnCompletion(t)
	}
}

func (r *Runtime) onAgentResponseFailed(ev AgentEvent) {
	resp := r.session.Responses[ev.ResponseID]
	if resp == nil {
		return
	}
	now := r.now()
	r.ledger.SetGenerated(resp.ID, ev.Text, false, now)
	if lr := r.ledger.Response(resp.ID); lr != nil {
		if CanTransitionDelivery(lr.Delivery, DeliveryFailed) {
			_ = r.ledger.SetDelivery(resp.ID, DeliveryFailed, now)
		}
	}
	resp.ErrorCode = ev.Status
	r.syncResponseFromLedger(resp)
	r.speech.PublishResponse(AgentResponseEvent{
		Type: AgentResponseFailed, SessionID: r.cfg.AgentSessionID, RunID: resp.RunID,
		ResponseID: resp.ID, Generation: resp.Generation, ErrorKind: ev.Status, Message: ev.Text, Timestamp: now,
	})
	r.emitGen("voice.response.failed", resp.Generation, map[string]any{
		"response_id": resp.ID, "generation": resp.Generation, "code": ev.Status, "error": ev.Text,
	})
	r.ledger.Seal(resp.ID, now)
	r.persist("response", resp)
	r.maybeEndResponse(resp)
	if t := r.session.Turns[resp.TurnID]; t != nil {
		if tr := r.latency[t.ID]; tr != nil && tr.firstAudioSent.IsZero() && !tr.terminalEmitted {
			r.emitTurnLatency(t, "failed")
		}
		r.checkTurnCompletion(t)
	}
}

func (r *Runtime) onAgentRunEnded(ev AgentEvent) {
	turn := r.findTurnBy(ev)
	if turn == nil {
		return
	}
	r.turnRunEnded[turn.ID] = true
	turn.UpdatedAt = r.now()
	switch ev.Status {
	case "failed":
		if turn.Terminal() {
			// 已被停止/打断的轮再收到 run failed：failTurn 对终态轮是 no-op，但这里
			// 必须走一次收尾把排队轮放行（否则 submitBlocked 永远等一个已结束的 run）。
			r.sendTurnCompleted(turn)
			return
		}
		r.failTurn(turn, "agent_failed", ev.CancelReason)
		return
	case "aborted", "cancelled":
		if turn.Interrupt != nil || ev.CancelReason != "" {
			if CanTransitionTurn(turn.Status, TurnInterrupted) {
				r.setTurnStatus(turn, TurnInterrupted)
			}
			turn.Reason = ev.CancelReason
			if turn.Reason == "" && turn.Interrupt != nil {
				turn.Reason = string(turn.Interrupt.Reason)
			}
			r.sendTurnCompleted(turn)
		} else {
			r.cancelTurn(turn, ev.CancelReason)
		}
		return
	}
	r.checkTurnCompletion(turn)
}

func (r *Runtime) onAgentCancelSettled(ev AgentEvent) {
	// Cancellation is asynchronous; nothing else to do besides a diagnostic.
	_ = ev
}

func (r *Runtime) onApprovalResolved(ev AgentEvent) {
	if ev.Cancelled {
		r.emit("voice.approval_resolved", map[string]any{
			"approval_id": ev.ApprovalID, "cancelled": true, "turn_id": ev.TurnID,
		})
	}
}

func (r *Runtime) checkTurnCompletion(turn *VoiceTurn) {
	if turn == nil || turn.Terminal() && turn.Status != TurnInterrupted {
		return
	}
	if turn.Status == TurnInterrupted {
		if r.turnRunEnded[turn.ID] {
			r.sendTurnCompleted(turn)
		}
		return
	}
	if !r.turnRunEnded[turn.ID] {
		return
	}
	for _, rid := range turn.ResponseIDs {
		resp := r.session.Responses[rid]
		if resp == nil {
			continue
		}
		if !resp.TerminalDelivery() {
			return
		}
		if !resp.DeliveryOnly && !resp.TerminalPlayback() {
			return
		}
	}
	if CanTransitionTurn(turn.Status, TurnCompleted) {
		r.setTurnStatus(turn, TurnCompleted)
	}
	turn.UpdatedAt = r.now()
	r.persist("turn", turn)
	r.sendTurnCompleted(turn)
}

func (r *Runtime) sendTurnCompleted(turn *VoiceTurn) {
	if r.turnCompletedSent[turn.ID] {
		// 打断路径（interruptActive）会在 run 结束前先发 completed；之后 run 收尾
		// 再次走到这里时仍必须 flush 队列，否则排队轮要等到下一次输入才提交。
		r.flushPendingReports()
		r.flushPendingSubmits()
		return
	}
	r.turnCompletedSent[turn.ID] = true
	payload := map[string]any{
		"turn_id": turn.ID, "input_id": turn.InputID, "status": string(turn.Status),
	}
	if turn.Reason != "" {
		payload["reason"] = turn.Reason
	}
	if turn.AgentRunID != "" {
		payload["run_id"] = turn.AgentRunID
	}
	r.emit("voice.turn.completed", payload)
	r.finishTurnLatency(turn)
	r.persist("turn", turn)
	r.pruneHistory()
	r.flushPendingReports()
	r.flushPendingSubmits()
}

func (r *Runtime) cancelAgentRun(turn *VoiceTurn, reason InterruptReason) {
	if turn == nil {
		return
	}
	if turn.AgentRunID == "" {
		r.pendingCancel[turn.ID] = reason
		return
	}
	respID := ""
	var gen uint64
	if len(turn.ResponseIDs) > 0 {
		respID = turn.ResponseIDs[len(turn.ResponseIDs)-1]
		if resp := r.session.Responses[respID]; resp != nil {
			gen = resp.Generation
		}
	}
	req := CancelRunRequest{
		VoiceSessionID: r.session.ID, TurnID: turn.ID, RunID: turn.AgentRunID,
		ResponseID: respID, Generation: gen, Reason: reason, Scope: "llm_only",
	}
	r.spawn(func() {
		// Terminal cancels may run while r.ctx is being cancelled by actor
		// shutdown; use an independent bounded context so the adapter still sees
		// a live ctx.
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		err := r.agent.CancelRun(ctx, req)
		status := "cancelled"
		if errors.Is(err, ErrStaleRun) {
			status = "stale_run"
		}
		r.deliver(MsgAgentEvent{Event: AgentEvent{Kind: AgentCancelSettledEv, TurnID: turn.ID, RunID: turn.AgentRunID, Status: status, CancelReason: string(reason), Timestamp: r.now()}})
	})
}

// Bounded history for long-lived sessions (voice.global is never recreated):
// keep the most recent terminal turns/responses/interrupts so ledger snapshots
// and resume payloads cannot grow without bound.
const (
	maxSessionTurns      = 32
	maxSessionResponses  = 32
	maxSessionInterrupts = 64
	maxLedgerInputs      = 64
	maxLedgerResponses   = 32
)

func (r *Runtime) pruneHistory() {
	if r == nil || r.session == nil {
		return
	}
	// Responses: drop oldest terminal response beyond the cap.
	for len(r.session.ResponseOrder) > maxSessionResponses {
		idx := -1
		for i, id := range r.session.ResponseOrder {
			resp := r.session.Responses[id]
			if resp == nil {
				idx = i
				break
			}
			if id != r.session.ActiveResponseID && responseActiveDone(resp) {
				idx = i
				break
			}
		}
		if idx < 0 {
			break
		}
		id := r.session.ResponseOrder[idx]
		r.session.ResponseOrder = append(r.session.ResponseOrder[:idx], r.session.ResponseOrder[idx+1:]...)
		resp := r.session.Responses[id]
		delete(r.session.Responses, id)
		delete(r.responseEnded, id)
		delete(r.turnByResponse, id)
		if lr := r.ledger.Response(id); lr != nil && lr.SpeechTaskID != "" {
			delete(r.taskCompleted, lr.SpeechTaskID)
		}
		if resp != nil {
			for _, c := range resp.Chunks {
				if c == nil {
					continue
				}
				r.releaseCredit(c.ID)
				delete(r.loadingChunks, c.ID)
				if c.SegmentID != "" {
					delete(r.segToChunk, c.SegmentID)
				}
			}
		}
		for taskID, respID := range r.taskToResponse {
			if respID == id {
				delete(r.taskToResponse, taskID)
				delete(r.taskCompleted, taskID)
			}
		}
		for _, turn := range r.session.Turns {
			if turn == nil || len(turn.ResponseIDs) == 0 {
				continue
			}
			kept := turn.ResponseIDs[:0]
			for _, rid := range turn.ResponseIDs {
				if rid != id {
					kept = append(kept, rid)
				}
			}
			turn.ResponseIDs = kept
		}
	}
	// Turns: drop oldest terminal turn beyond the cap.
	for len(r.session.TurnOrder) > maxSessionTurns {
		idx := -1
		for i, id := range r.session.TurnOrder {
			turn := r.session.Turns[id]
			if turn == nil {
				idx = i
				break
			}
			if id != r.activeTurnID && turn.Terminal() {
				idx = i
				break
			}
		}
		if idx < 0 {
			break
		}
		id := r.session.TurnOrder[idx]
		r.session.TurnOrder = append(r.session.TurnOrder[:idx], r.session.TurnOrder[idx+1:]...)
		delete(r.session.Turns, id)
		delete(r.turnRunEnded, id)
		delete(r.turnCompletedSent, id)
		delete(r.turnStartedSent, id)
		delete(r.reportInFlight, id)
		delete(r.pendingCancel, id)
		delete(r.asrStarted, id)
		delete(r.submitted, id)
		delete(r.latency, id)
		for runID, tid := range r.turnByRun {
			if tid == id {
				delete(r.turnByRun, runID)
			}
		}
		for respID, tid := range r.turnByResponse {
			if tid == id {
				delete(r.turnByResponse, respID)
			}
		}
	}
	// Interrupts: bounded ring.
	for len(r.session.InterruptOrder) > maxSessionInterrupts {
		id := r.session.InterruptOrder[0]
		r.session.InterruptOrder = r.session.InterruptOrder[1:]
		delete(r.session.Interrupts, id)
	}
	r.ledger.Prune(maxLedgerInputs, maxLedgerResponses)
}

func (r *Runtime) snapshotLocked() *SessionSnapshot {
	snap := &SessionSnapshot{
		VoiceSessionID:   r.session.ID,
		Status:           r.session.Status,
		Generation:       r.session.Generation,
		InstanceEpoch:    r.session.InstanceEpoch,
		ActiveTurnID:     r.activeTurnID,
		ActiveResponseID: r.session.ActiveResponseID,
		Ledger:           r.ledger.Snapshot(),
		LastServerSeq:    r.serverSeq.Load(),
	}
	for _, id := range r.session.TurnOrder {
		if t := r.session.Turns[id]; t != nil {
			cp := *t
			cp.ResponseIDs = append([]string(nil), t.ResponseIDs...)
			if t.Interrupt != nil {
				ir := *t.Interrupt
				cp.Interrupt = &ir
			}
			cp.Latency = cloneTurnLatency(t.Latency)
			snap.Turns = append(snap.Turns, &cp)
		}
	}
	for _, id := range r.session.ResponseOrder {
		if resp := r.session.Responses[id]; resp != nil {
			cp := *resp
			cp.Chunks = make([]*SpeechChunk, 0, len(resp.Chunks))
			for _, c := range resp.Chunks {
				if c == nil {
					continue
				}
				cc := *c
				cp.Chunks = append(cp.Chunks, &cc)
			}
			if resp.Interrupt != nil {
				ir := *resp.Interrupt
				cp.Interrupt = &ir
			}
			snap.Responses = append(snap.Responses, &cp)
		}
	}
	for _, id := range r.session.InterruptOrder {
		if ir := r.session.Interrupts[id]; ir != nil {
			cp := *ir
			snap.Interrupts = append(snap.Interrupts, &cp)
		}
	}
	return snap
}
