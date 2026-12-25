package main

// 语音/播报宿主装配（P1 text_speech）：
//   - manager 级 speechHost：settings + TTS provider + AudioStore + 全局信号量（懒创建）；
//   - 会话级 speechSession：speech.Runtime + Generation 分配 + 稳定事件映射；
//   - bridgeSession.emit 旁路观察者（O(1) 入队，绝不阻塞 Agent）；
//   - Speech 集成事件 → 唯一 wire 类型 voice_event（不落盘、不进 checkpoint）。
// text_only 模式不创建任何 speech 对象/文件/goroutine（零开销）。

import (
	"context"
	"encoding/json"
	"fmt"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/seven7628/hai-harness/core"
	"github.com/seven7628/hai-harness/events"
	"github.com/seven7628/hai-harness/events/integration"
	"github.com/seven7628/hai-harness/session"
	"github.com/seven7628/hai-harness/speech"
	"github.com/seven7628/hai-harness/voice"
)

type speechHost struct {
	mu       sync.Mutex
	settings speechSettings
	loadErr  error
	apiKey   string // 仅内存（keys.json 由宿主命令注入）；不落盘/日志/事件
	provider speech.TTSProvider
	store    speech.AudioStore
	stores   map[string]speech.AudioStore
	limiter  *speech.Limiter

	// 本机模型预热（mlx_audio lazy load）：单飞 + 冷却。
	warmMu       sync.Mutex
	warmInFlight bool
	warmLastAt   time.Time
}

// speechWarmCooldown 预热冷却：模型在服务端进程内常驻，只在长时间闲置被换出后需要重载；
// 冷却避免每次建会话/读配置都往服务端串行推理 worker 里塞一个预热请求。
const speechWarmCooldown = 5 * time.Minute

// resetWarm 清掉预热冷却（配置/模型变了要按新模型重热）。
func (h *speechHost) resetWarm() {
	if h == nil {
		return
	}
	h.warmMu.Lock()
	h.warmLastAt = time.Time{}
	h.warmMu.Unlock()
}

// warmLocalSpeech 后台预热本机语音模型（ASR 先、TTS 后）：mlx_audio.server 是 lazy load，
// 首个请求要把模型载入内存（冷启 ~2–4s）。不预热时这段等待正好落在用户第一句上：
// 2026-12-24 18:10 实证首轮 ASR 2225ms + 首段 TTS 1800ms（后续轮 160–290ms / 180ms）。
// 只对实现了 ASRPrewarmer/TTSPrewarmer 的 provider 生效 —— 云端 provider 不会多打收费请求。
// 失败静默：预热只是把首请求的载入挪到空闲时，不改变任何状态/事件。
func (h *speechHost) warmLocalSpeech() {
	if h == nil {
		return
	}
	h.warmMu.Lock()
	if h.warmInFlight || (!h.warmLastAt.IsZero() && time.Since(h.warmLastAt) < speechWarmCooldown) {
		h.warmMu.Unlock()
		return
	}
	h.warmInFlight = true
	h.warmMu.Unlock()
	go func() {
		defer func() {
			h.warmMu.Lock()
			h.warmInFlight = false
			h.warmLastAt = time.Now()
			h.warmMu.Unlock()
		}()
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		settings, err := h.snapshotSettings()
		if err != nil {
			return
		}
		if settings.Mode != SpeechModeRealtimeVoice && settings.Mode != SpeechModeTextSpeech {
			return
		}
		apiKey := h.apiKeySnapshot()
		if settings.Mode == SpeechModeRealtimeVoice {
			if asr, aerr := newASRProvider(settings, apiKey); aerr == nil {
				if pr, ok := asr.(voice.ASRPrewarmer); ok {
					_ = pr.Prewarm(ctx)
				}
			}
		}
		if provider, _, perr := h.ensureRuntimeDeps(); perr == nil && provider != nil {
			if pr, ok := provider.(speech.TTSPrewarmer); ok {
				_ = pr.Prewarm(ctx)
			}
		}
	}()
}

func (m *manager) speechHostIfAny() *speechHost {
	m.speechMu.Lock()
	defer m.speechMu.Unlock()
	return m.speech
}

func (m *manager) speechHostState() *speechHost {
	m.speechMu.Lock()
	defer m.speechMu.Unlock()
	if m.speech == nil {
		settings, err := loadSpeechSettings()
		m.speech = &speechHost{settings: settings, loadErr: err}
	}
	return m.speech
}

func (h *speechHost) ensureDeps() (speech.TTSProvider, speech.AudioStore, *speech.Limiter, error) {
	return h.ensureDepsFor("", "")
}

// ensureRuntimeDeps creates provider/limiter without creating an audio store
// directory (text_speech uses an in-memory store by default).
func (h *speechHost) ensureRuntimeDeps() (speech.TTSProvider, *speech.Limiter, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.loadErr != nil {
		return nil, nil, h.loadErr
	}
	if h.settings.Mode != SpeechModeTextSpeech && h.settings.Mode != SpeechModeRealtimeVoice {
		return nil, nil, fmt.Errorf("speech mode %q 未启用", h.settings.Mode)
	}
	if h.provider == nil {
		p, err := newSpeechProvider(h.settings, h.apiKey)
		if err != nil {
			return nil, nil, err
		}
		h.provider = p
	}
	if h.limiter == nil {
		h.limiter = speech.NewLimiter(h.settings.toSpeechPolicy().GlobalMaxConcurrent)
	}
	return h.provider, h.limiter, nil
}

// ensureDepsFor returns the shared provider/limiter and a per-workspace/session
// content-addressed audio store (07 §3.1: voice/speech/<wsKey>/<agentSessionID>).
// Empty workspace/session falls back to the default store root.
func (h *speechHost) ensureDepsFor(workspace, agentSessionID string) (speech.TTSProvider, speech.AudioStore, *speech.Limiter, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.loadErr != nil {
		return nil, nil, nil, h.loadErr
	}
	if h.settings.Mode != SpeechModeTextSpeech && h.settings.Mode != SpeechModeRealtimeVoice {
		return nil, nil, nil, fmt.Errorf("speech mode %q 未启用", h.settings.Mode)
	}
	if h.provider == nil {
		p, err := newSpeechProvider(h.settings, h.apiKey)
		if err != nil {
			return nil, nil, nil, err
		}
		h.provider = p
	}
	store, err := h.storeForLocked(workspace, agentSessionID)
	if err != nil {
		return nil, nil, nil, err
	}
	if h.limiter == nil {
		h.limiter = speech.NewLimiter(h.settings.toSpeechPolicy().GlobalMaxConcurrent)
	}
	return h.provider, store, h.limiter, nil
}

func (h *speechHost) storeForLocked(workspace, agentSessionID string) (speech.AudioStore, error) {
	// session_id 来自渲染层/命令 payload：进入路径前必须按 record 同规则校验，
	// 否则 ../../ 会逃出 speechAudioRoot（与 main.go 删除路径同一口径）。
	if strings.TrimSpace(agentSessionID) != "" {
		if err := session.ValidateSessionID(agentSessionID); err != nil {
			return nil, err
		}
	}
	root := speechAudioRoot()
	if workspace != "" && agentSessionID != "" {
		root = filepath.Join(root, workspaceKey(workspace), agentSessionID)
	}
	if h.stores == nil {
		h.stores = map[string]speech.AudioStore{}
	}
	if st, ok := h.stores[root]; ok {
		return st, nil
	}
	st, err := speech.NewLocalAudioStore(root)
	if err != nil {
		return nil, err
	}
	h.stores[root] = st
	if h.store == nil {
		h.store = st
	}
	return st, nil
}

// storeFor resolves (creating if needed) the audio store for a workspace/session.
func (h *speechHost) storeFor(workspace, agentSessionID string) (speech.AudioStore, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.loadErr != nil {
		return nil, h.loadErr
	}
	return h.storeForLocked(workspace, agentSessionID)
}

func (h *speechHost) snapshotSettings() (speechSettings, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.settings, h.loadErr
}

// apiKeySnapshot 读取宿主注入的语音密钥（只读、仅内存）。
func (h *speechHost) apiKeySnapshot() string {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.apiKey
}

// reloadSpeechSettings 重读 settings.json 的 voice 段（启动/reload_settings 调用）。
func (m *manager) reloadSpeechSettings() {
	settings, err := loadSpeechSettings()
	host := m.speechHostState()
	host.mu.Lock()
	host.settings = settings
	host.loadErr = err
	host.provider = nil // 配置可能换 provider/model；新会话按新配置建，旧会话保留旧 provider
	host.limiter = nil  // global_max_concurrent 变化对新会话生效（旧 limiter 自然排空）
	host.mu.Unlock()
	host.resetWarm()        // 配置/模型可能变了，重新预热
	m.applyVoiceLLMConfig() // voice.llm 改动热应用到全局语音会话（reload_settings 路径）
	if err == nil && (settings.Mode == SpeechModeTextSpeech || settings.Mode == SpeechModeRealtimeVoice) {
		if settings.Mode == SpeechModeTextSpeech {
			if _, _, derr := host.ensureRuntimeDeps(); derr == nil {
				m.updateSpeechSessions(settings.toVoiceSpec(), settings.toSpeechPolicy())
			}
		} else if _, _, _, derr := host.ensureDeps(); derr == nil {
			m.updateSpeechSessions(settings.toVoiceSpec(), settings.toSpeechPolicy())
		}
		host.warmLocalSpeech()
	}
}

// updateSpeechSessions 把新 Voice/Policy 热应用到现有会话的 Runtime（下一次 Task 生效）。
func (m *manager) updateSpeechSessions(voice speech.VoiceSpec, policy speech.SpeechPolicy) {
	m.mu.Lock()
	wss := make([]*workspaceRuntime, 0, len(m.workspaces))
	for _, ws := range m.workspaces {
		wss = append(wss, ws)
	}
	m.mu.Unlock()
	for _, ws := range wss {
		ws.mu.Lock()
		sessions := make([]*bridgeSession, 0, len(ws.sessions))
		for _, bs := range ws.sessions {
			sessions = append(sessions, bs)
		}
		ws.mu.Unlock()
		for _, bs := range sessions {
			if bs.speech != nil && !bs.speech.closed.Load() {
				bs.speech.rt.UpdateDefaults(voice, policy)
			}
		}
	}
}

// attachSpeech 在会话创建末尾装配 text_speech 运行时（失败只发可观测 voice_event error，
// 不阻塞纯文本会话创建；text_only 直接返回，不创建任何对象）。
func (m *manager) attachSpeech(bs *bridgeSession, ws *workspaceRuntime, opts sessionOpts) {
	if bs == nil || ws == nil || (ws.kind != runtimeProject && ws.kind != runtimeGlobal) || opts.hub != nil || opts.noRecord {
		return // Hub/插件/定时/Dream 不自动播报；text_only 零开销（全局语音智能体显式装配）
	}
	var settings speechSettings
	var err error
	if existing := m.speechHostIfAny(); existing != nil {
		settings, err = existing.snapshotSettings()
	} else {
		settings, err = loadSpeechSettings()
	}
	if err != nil {
		bs.emitVoiceError("speech_config_invalid", err.Error())
		return
	}
	switch settings.Mode {
	case SpeechModeTextOnly, "":
		return // text_only 零对象：连 speechHost 都不分配
	case SpeechModeRealtimeVoice, SpeechModeTextSpeech:
	default:
		bs.emitVoiceError("speech_config_invalid", fmt.Sprintf("未知 voice.mode %q", settings.Mode))
		return
	}
	host := m.speechHostState()
	var provider speech.TTSProvider
	var store speech.AudioStore
	var limiter *speech.Limiter
	if settings.Mode == SpeechModeTextSpeech {
		provider, limiter, err = host.ensureRuntimeDeps()
		if err == nil {
			store = speech.NewMemoryAudioStore()
		}
	} else {
		provider, store, limiter, err = host.ensureDepsFor(bs.workspace, bs.id)
	}
	if err != nil {
		bs.emitVoiceError("speech_config_invalid", err.Error())
		return
	}
	rt, err := speech.NewRuntime(speech.RuntimeConfig{
		AgentSessionID: bs.id,
		Workspace:      bs.workspace,
		Voice:          settings.toVoiceSpec(),
		Policy:         settings.toSpeechPolicy(),
		Provider:       provider,
		Store:          store,
		Limiter:        limiter,
		Sink:           func(ev integration.Event) { bs.emitSpeechEvent(ev) },
	})
	if err != nil {
		bs.emitVoiceError("speech_config_invalid", err.Error())
		return
	}
	bs.speech = newSpeechSession(rt)
	bs.speech.store = store
}

// speechSession 会话级语音状态：Generation 分配 + 稳定事件映射 + 子运行过滤。
type speechSession struct {
	rt        *speech.Runtime
	store     speech.AudioStore
	gen       atomic.Uint64
	mu        sync.Mutex
	genByResp map[string]uint64
	doneResp  map[string]bool
	doneOrder []string
	subRuns   map[string]bool
	closed    atomic.Bool
	dropNote  atomic.Bool
}

func newSpeechSession(rt *speech.Runtime) *speechSession {
	return &speechSession{
		rt: rt, genByResp: map[string]uint64{}, doneResp: map[string]bool{}, subRuns: map[string]bool{},
	}
}

func (bs *bridgeSession) closeSpeech() {
	if bs == nil || bs.speech == nil {
		return
	}
	s := bs.speech
	if s.closed.Swap(true) {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	_ = s.rt.Close(ctx)
}

// observeSpeech 在 bridgeSession.emit 的 dispatchMu 内调用：只做 O(1) 非阻塞映射入队。
func (bs *bridgeSession) observeSpeech(e events.Event) {
	if bs == nil || bs.speech == nil {
		return
	}
	if _, ok := e.(*events.VoiceEvent); ok {
		return // 自己的输出不再回流
	}
	if bs.currentVoice() != nil {
		return // realtime_voice：Speech 由 Voice actor 经 SpeechBridge 驱动，避免双喂
	}
	bs.speech.observe(e)
}

func (s *speechSession) observe(e events.Event) {
	if s == nil || s.closed.Load() || e == nil {
		return
	}
	if agentTaskIDOf(e) != "" {
		return // 子智能体内部运行不自动播报（05 §1.1）
	}
	runID := runIDOf(e)
	switch ev := e.(type) {
	case *events.AgentStart:
		if ev.ParentRunId != "" || ev.Depth > 0 {
			s.mu.Lock()
			s.subRuns[ev.RunId] = true
			s.mu.Unlock()
		}
		return
	case *events.AgentEnd:
		if ev.ParentRunId != "" || ev.Depth > 0 {
			return
		}
		s.mu.Lock()
		sub := s.subRuns[ev.RunId]
		if sub {
			delete(s.subRuns, ev.RunId)
		}
		s.mu.Unlock()
		if sub {
			return
		}
		if ev.FinishReason == core.FinishReasonAbort {
			reason := ev.CancelReason
			if reason == "" {
				reason = "agent_end_abort"
			}
			s.rt.PublishResponse(speech.ResponseEvent{
				Type: speech.RunCancelled, SessionID: "", RunID: ev.RunId,
				Reason: reason, Timestamp: ev.Timestamp,
			})
		}
		return
	}
	if s.isSubRun(runID) {
		return
	}
	now := time.Now()
	switch ev := e.(type) {
	case *events.LLMStart:
		respID := speechResponseID(ev.ResponseId, ev.RequestId, ev.RunId)
		gen := s.gen.Add(1)
		s.mu.Lock()
		s.genByResp[respID] = gen
		delete(s.doneResp, respID)
		s.mu.Unlock()
		s.rt.PublishResponse(speech.ResponseEvent{
			Type: speech.ResponseStarted, RunID: ev.RunId, ResponseID: respID,
			Generation: gen, Timestamp: eventTimeOrNow(ev.Timestamp, now),
		})
	case *events.ContentChunk:
		respID := speechResponseID(ev.ResponseId, ev.RequestId, ev.RunId)
		if s.isDone(respID) {
			return
		}
		gen := s.generationOf(respID)
		seq := ev.Sequence
		if seq == 0 {
			seq = uint64(ev.Index) + 1
		}
		s.rt.PublishResponse(speech.ResponseEvent{
			Type: speech.ResponseContentDelta, RunID: ev.RunId, ResponseID: respID,
			Generation: gen, Sequence: seq, Content: ev.Content,
			Timestamp: eventTimeOrNow(ev.Timestamp, now),
		})
	case *events.LLMEnd:
		respID := speechResponseID(ev.ResponseId, ev.RequestId, ev.RunId)
		if s.isDone(respID) {
			return
		}
		gen := s.generationOf(respID)
		ts := eventTimeOrNow(ev.Timestamp, now)
		s.rt.PublishResponse(speech.ResponseEvent{
			Type: speech.ResponseContentCompleted, RunID: ev.RunId, ResponseID: respID,
			Generation: gen, Content: ev.Content, Partial: false, Timestamp: ts,
		})
		s.rt.PublishResponse(speech.ResponseEvent{
			Type: speech.ResponseCompleted, RunID: ev.RunId, ResponseID: respID,
			Generation: gen, Reason: string(ev.FinishReason), Timestamp: ts,
		})
		s.markDone(respID)
	case *events.LLMCancelled:
		respID := speechResponseID(ev.ResponseId, ev.RequestId, ev.RunId)
		if s.isDone(respID) {
			return
		}
		gen := s.generationOf(respID)
		ts := eventTimeOrNow(ev.Timestamp, now)
		s.rt.PublishResponse(speech.ResponseEvent{
			Type: speech.ResponseContentCompleted, RunID: ev.RunId, ResponseID: respID,
			Generation: gen, Content: ev.Content, Partial: true, Timestamp: ts,
		})
		s.rt.PublishResponse(speech.ResponseEvent{
			Type: speech.ResponseCancelled, RunID: ev.RunId, ResponseID: respID,
			Generation: gen, Reason: ev.Reason, Timestamp: ts,
		})
		s.markDone(respID)
		// Generation fence: next response is strictly greater than the cancelled one.
		s.gen.Add(1)
	case *events.LLMError:
		if ev.WillRetry {
			return
		}
		if ev.ErrorKind == "aborted" || ev.ErrorKind == "canceled" {
			return // Response 级取消终态由 LLMCancelled 表达（P0）
		}
		respID := speechResponseID(ev.ResponseId, ev.RequestId, ev.RunId)
		if s.isDone(respID) {
			return
		}
		gen := s.generationOf(respID)
		s.rt.PublishResponse(speech.ResponseEvent{
			Type: speech.ResponseFailed, RunID: ev.RunId, ResponseID: respID,
			Generation: gen, Reason: ev.ErrorKind, ErrorKind: ev.ErrorKind,
			Message: ev.Message, Timestamp: eventTimeOrNow(ev.Timestamp, now),
		})
		s.markDone(respID)
	}
}

func (s *speechSession) isSubRun(runID string) bool {
	if runID == "" {
		return false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.subRuns[runID]
}

func (s *speechSession) isDone(respID string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.doneResp[respID]
}

func (s *speechSession) markDone(respID string) {
	s.mu.Lock()
	s.doneResp[respID] = true
	s.doneOrder = append(s.doneOrder, respID)
	if len(s.doneOrder) > 512 {
		old := s.doneOrder[0]
		s.doneOrder = s.doneOrder[1:]
		delete(s.doneResp, old)
	}
	delete(s.genByResp, respID)
	s.mu.Unlock()
}

func (s *speechSession) generationOf(respID string) uint64 {
	s.mu.Lock()
	if g, ok := s.genByResp[respID]; ok {
		s.mu.Unlock()
		return g
	}
	s.mu.Unlock()
	// 旧日志缺 LLMStart：补一个 generation 并记住（同 Response 后续事件一致）。
	g := s.gen.Add(1)
	s.mu.Lock()
	if cur, ok := s.genByResp[respID]; ok {
		g = cur
	} else {
		s.genByResp[respID] = g
	}
	s.mu.Unlock()
	return g
}

// speakText 手动「朗读」入口：把一段文本伪装成一个合成 Response 走同一 Speech 流水线。
func (s *speechSession) speakText(text string) string {
	text = strings.TrimSpace(text)
	if s == nil || s.closed.Load() || text == "" {
		return ""
	}
	gen := s.gen.Add(1)
	respID := "manual_" + strconv.FormatUint(gen, 10)
	now := time.Now()
	s.rt.PublishResponse(speech.ResponseEvent{
		Type: speech.ResponseStarted, RunID: "manual", ResponseID: respID, Generation: gen, Timestamp: now,
	})
	s.rt.PublishResponse(speech.ResponseEvent{
		Type: speech.ResponseContentDelta, RunID: "manual", ResponseID: respID, Generation: gen,
		Sequence: 1, Content: text, Timestamp: now,
	})
	s.rt.PublishResponse(speech.ResponseEvent{
		Type: speech.ResponseContentCompleted, RunID: "manual", ResponseID: respID, Generation: gen,
		Content: text, Timestamp: now,
	})
	s.rt.PublishResponse(speech.ResponseEvent{
		Type: speech.ResponseCompleted, RunID: "manual", ResponseID: respID, Generation: gen,
		Reason: "stop", Timestamp: now,
	})
	return respID
}

// emitSpeechEvent 把 Speech 集成事件包装成唯一 wire 类型 voice_event（不落盘）。
func (bs *bridgeSession) emitSpeechEvent(ev integration.Event) {
	if bs == nil || bs.closedSpeech() {
		return
	}
	if bs.m != nil {
		bs.m.voiceMetrics.observeSpeech(ev.Type)
	}
	// realtime_voice 活跃会话：音频由 Voice actor 经 WS 下发，Speech 事件只喂 Voice，
	// 不能再向 UI 发一份可播放的 speech 事件（否则 P1 播放器与 WS 播放器双播）。
	vs := bs.currentVoice()
	vsRT := (*voice.Runtime)(nil)
	if vs != nil && !vs.closed.Load() {
		vsRT = vs.runtime()
	}
	voiceOwnsPlayback := vsRT != nil
	if !voiceOwnsPlayback {
		raw, err := json.Marshal(ev)
		if err != nil {
			return
		}
		ts := ev.Timestamp
		if ts.IsZero() {
			ts = time.Now()
		}
		bs.emit(&events.VoiceEvent{
			Kind: events.VoiceEventKindSpeech, RunId: ev.RunID, ResponseID: ev.ResponseID,
			Generation: ev.Generation,
			Payload:    raw, Timestamp: ts, EventType: events.VoiceEventType,
		})
	}
	if vsRT != nil {
		if err := vsRT.Send(voice.MsgSpeechEvent{Event: ev}); err != nil {
			// 不在 emit 的 dispatchMu 内（Speech Sink 独立 goroutine），但同样异步上报，
			// 避免与 emit 路径互相等待。背压期间合并为至多一条待发诊断，防止每事件一个 goroutine。
			bs.emitSpeechBackpressure()
		}
	}
}

func (bs *bridgeSession) emitSpeechBackpressure() {
	if bs == nil {
		return
	}
	s := bs.speech
	if s == nil {
		go bs.emitVoiceError("voice_queue_full", "语音事件队列已满，可能丢失进度事件")
		return
	}
	if !s.dropNote.CompareAndSwap(false, true) {
		return
	}
	go func() {
		defer s.dropNote.Store(false)
		bs.emitVoiceError("voice_queue_full", "语音事件队列已满，可能丢失进度事件")
	}()
}

func (bs *bridgeSession) emitVoiceError(code, message string) {
	if bs == nil {
		return
	}
	if bs.m != nil {
		bs.m.voiceMetrics.observeError(code)
	}
	raw, _ := json.Marshal(map[string]any{"code": code, "message": message})
	bs.emit(&events.VoiceEvent{
		Kind: events.VoiceEventKindError, Payload: raw, Timestamp: time.Now(),
		EventType: events.VoiceEventType,
	})
}

func (bs *bridgeSession) closedSpeech() bool {
	if bs.ctx != nil && bs.ctx.Err() != nil {
		return true
	}
	return bs.speech != nil && bs.speech.closed.Load()
}

func speechResponseID(responseID, requestID, runID string) string {
	if responseID != "" {
		return responseID
	}
	if requestID != "" {
		return requestID
	}
	return runID
}

func eventTimeOrNow(ts, now time.Time) time.Time {
	if ts.IsZero() {
		return now
	}
	return ts
}

func agentTaskIDOf(e events.Event) string {
	switch ev := e.(type) {
	case *events.LLMStart:
		return ev.AgentTaskId
	case *events.ContentChunk:
		return ev.AgentTaskId
	case *events.LLMEnd:
		return ev.AgentTaskId
	case *events.LLMCancelled:
		return ev.AgentTaskId
	case *events.LLMError:
		return ev.AgentTaskId
	}
	return ""
}

func runIDOf(e events.Event) string {
	switch ev := e.(type) {
	case *events.AgentStart:
		return ev.RunId
	case *events.AgentEnd:
		return ev.RunId
	case *events.LLMStart:
		return ev.RunId
	case *events.ContentChunk:
		return ev.RunId
	case *events.LLMEnd:
		return ev.RunId
	case *events.LLMCancelled:
		return ev.RunId
	case *events.LLMError:
		return ev.RunId
	}
	return ""
}
