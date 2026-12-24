package speech

import (
	"context"
	"errors"
	"fmt"
	"io"
	"sync"
	"sync/atomic"
	"time"

	"github.com/seven7628/hai-harness/core"
	"github.com/seven7628/hai-harness/events/integration"
)

// Limiter 全局 TTS 并发信号量（进程级共享；nil = 每 Runtime 自建）。
type Limiter struct {
	ch chan struct{}
}

func NewLimiter(n int) *Limiter {
	if n <= 0 {
		n = 4
	}
	return &Limiter{ch: make(chan struct{}, n)}
}

func (l *Limiter) Acquire(ctx context.Context) error {
	if l == nil {
		return nil
	}
	select {
	case l.ch <- struct{}{}:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (l *Limiter) Release() {
	if l == nil {
		return
	}
	select {
	case <-l.ch:
	default:
	}
}

// RuntimeConfig 会话级 Speech 运行时装配参数（宿主注入）。
type RuntimeConfig struct {
	AgentSessionID string
	Workspace      string
	Voice          VoiceSpec
	Policy         SpeechPolicy
	Provider       TTSProvider
	Store          AudioStore
	Sink           EventSink
	Clock          Clock
	Limiter        *Limiter
	InputBuffer    int
}

// Runtime 会话级 Speech 编排器（05 §4）：非阻塞接收 ResponseEvent，
// 每 Response 懒创建 SpeechTask，分段→并发 TTS→按 Sequence 发布。
type Runtime struct {
	cfg     RuntimeConfig
	clock   Clock
	limiter *Limiter

	in          chan ResponseEvent
	urgent      chan ResponseEvent
	control     chan controlMsg
	controlDrop chan controlMsg
	results     chan workerResult
	retry       chan retryJob
	tick        chan time.Time

	ctx    context.Context
	cancel context.CancelFunc
	done   chan struct{}
	wg     sync.WaitGroup

	closeOnce sync.Once
	closeErr  error
	dropped   atomic.Int64

	// 以下仅 loop goroutine 读写。
	responses map[string]*responseState
	tasks     map[string]*taskState
}

type controlMsg struct {
	kind       string // cancel_response | cancel_run | cancel_all | update_config
	responseID string
	runID      string
	reason     string
	voice      VoiceSpec
	policy     SpeechPolicy
}

type responseState struct {
	responseID string
	runID      string
	generation uint64
	segmenter  *Segmenter
	lastSeq    uint64
	sawDelta   bool
	cancelled  bool
	task       *taskState
	policy     SpeechPolicy
	voice      VoiceSpec
	createdAt  time.Time
}

type taskState struct {
	task         *SpeechTask
	segmenter    *Segmenter
	ctx          context.Context
	cancel       context.CancelFunc
	inputDone    bool
	started      bool
	finalized    bool
	nextPublish  uint64
	results      map[uint64]workerResult
	pending      []*SpeechSegment
	inFlight     int
	retryPending int
	totalDurMs   int64
	failedIDs    []string
	lastErrCode  string
	lastErrMsg   string
	createdAt    time.Time
}

type workerJob struct {
	taskID     string
	segmentID  string
	seq        uint64
	attempt    int
	text       string
	voice      VoiceSpec
	policy     SpeechPolicy
	ctx        context.Context
	runID      string
	responseID string
	generation uint64
}

type workerResult struct {
	taskID        string
	segmentID     string
	seq           uint64
	attempt       int
	ok            bool
	ref           core.MediaRef
	format        AudioFormat
	duration      time.Duration
	estimated     bool
	alignment     []TextAudioAlignment
	err           error
	producedBytes bool
}

type retryJob struct {
	taskID    string
	segmentID string
	attempt   int
}

// NewRuntime 创建并启动会话级 Speech 运行时（仅 text_speech/realtime_voice 模式创建）。
func NewRuntime(cfg RuntimeConfig) (*Runtime, error) {
	if cfg.Provider == nil {
		return nil, NewError(ErrCodeConfig, "speech: tts provider is required", false, nil)
	}
	if cfg.Store == nil {
		return nil, NewError(ErrCodeConfig, "speech: audio store is required", false, nil)
	}
	policy := cfg.Policy.Normalize()
	if err := policy.Validate(); err != nil {
		return nil, NewError(ErrCodeConfig, err.Error(), false, err)
	}
	cfg.Policy = policy
	cfg.Voice = cfg.Voice.Normalize()
	if cfg.Clock == nil {
		cfg.Clock = time.Now
	}
	if cfg.InputBuffer <= 0 {
		cfg.InputBuffer = 512
	}
	limiter := cfg.Limiter
	if limiter == nil {
		limiter = NewLimiter(policy.GlobalMaxConcurrent)
	}
	ctx, cancel := context.WithCancel(context.Background())
	r := &Runtime{
		cfg:         cfg,
		clock:       cfg.Clock,
		limiter:     limiter,
		in:          make(chan ResponseEvent, cfg.InputBuffer),
		urgent:      make(chan ResponseEvent, 1),
		control:     make(chan controlMsg, 256),
		controlDrop: make(chan controlMsg, 1),
		results:     make(chan workerResult, 64),
		retry:       make(chan retryJob, 32),
		tick:        make(chan time.Time, 8),
		ctx:         ctx,
		cancel:      cancel,
		done:        make(chan struct{}),
		responses:   make(map[string]*responseState),
		tasks:       make(map[string]*taskState),
	}
	go r.loop()
	return r, nil
}

// PublishResponse 实现 ResponseSource：O(1) 非阻塞入队（绝不在 Agent emit 临界区做 I/O）。
func (r *Runtime) PublishResponse(ev ResponseEvent) {
	if r == nil {
		return
	}
	select {
	case <-r.ctx.Done():
		return
	default:
	}
	select {
	case r.in <- ev:
	default:
		// 队列满：不阻塞 Agent；尽力上报 event_backpressure（urgent 容量 1，合并）。
		r.dropped.Add(1)
		select {
		case r.urgent <- ev:
		default:
		}
	}
}

// Dropped 因输入队列满而丢弃的事件数（观测/测试）。
func (r *Runtime) Dropped() int64 {
	if r == nil {
		return 0
	}
	return r.dropped.Load()
}

// CancelResponse 取消某个 Response 的活跃 Task（非阻塞；按 reason 幂等）。
func (r *Runtime) CancelResponse(responseID, reason string) {
	r.sendControl(controlMsg{kind: "cancel_response", responseID: responseID, reason: reason})
}

// CancelRun 取消某个 Run 下所有活跃 Task。
func (r *Runtime) CancelRun(runID, reason string) {
	r.sendControl(controlMsg{kind: "cancel_run", runID: runID, reason: reason})
}

// CancelAll 取消本会话所有活跃 Task（会话关闭/宿主关闭）。
func (r *Runtime) CancelAll(reason string) {
	r.sendControl(controlMsg{kind: "cancel_all", reason: reason})
}

// UpdateDefaults 更新后续 Response/Task 使用的 Voice/Policy 快照（不重建运行时，
// 不影响已创建 Task；04 §2.3 热生效语义）。
func (r *Runtime) UpdateDefaults(voice VoiceSpec, policy SpeechPolicy) {
	if r == nil {
		return
	}
	r.sendControl(controlMsg{kind: "update_config", voice: voice.Normalize(), policy: policy.Normalize()})
}

func (r *Runtime) sendControl(m controlMsg) {
	if r == nil {
		return
	}
	// 非阻塞入队：CancelResponse/CancelAll/UpdateDefaults 会被 voice actor 在
	// interrupt/shutdown 路径同步调用，绝不能等待 200ms 或直接调用 Sink（那会把
	// stdout 写入/事件锁带进 voice 单写协程）。丢弃诊断由 loop goroutine 发出。
	select {
	case <-r.ctx.Done():
		return
	default:
	}
	select {
	case r.control <- m:
		return
	default:
		r.dropped.Add(1)
		select {
		case r.controlDrop <- m:
		default:
		}
	}
}

func (r *Runtime) emitControlDrop(m controlMsg) {
	if r == nil || r.cfg.Sink == nil {
		return
	}
	taskID := ""
	if m.responseID != "" {
		taskID = TaskIDFor(m.responseID, 0)
	}
	ev := integration.Event{
		Envelope: integration.Envelope{Type: integration.TypeSpeechTaskFailed},
		Payload: integration.SpeechTaskFailed{
			ErrorCode: string(ErrCodeEventBackpressure),
			Message:   "speech control queue full: " + m.kind,
		},
	}
	ev = integration.SpeechEnvelope(ev, taskID, r.cfg.AgentSessionID, "", m.responseID, 0, 0, r.clock())
	r.cfg.Sink(ev)
}

// Tick 手动驱动分段器等待超时（测试/确定性重放用；生产由 loop ticker 驱动）。
func (r *Runtime) Tick(now time.Time) {
	if r == nil {
		return
	}
	select {
	case r.tick <- now:
	default:
	}
}

// Close 停止运行时并取消所有 Task（幂等；有界等待）。
func (r *Runtime) Close(ctx context.Context) error {
	if r == nil {
		return nil
	}
	r.closeOnce.Do(func() {
		r.cancel()
	})
	if ctx == nil {
		ctx = context.Background()
	}
	select {
	case <-r.done:
	case <-ctx.Done():
		return ctx.Err()
	}
	wait := make(chan struct{})
	go func() {
		r.wg.Wait()
		close(wait)
	}()
	select {
	case <-wait:
		return r.closeErr
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (r *Runtime) loop() {
	defer close(r.done)
	ticker := time.NewTicker(50 * time.Millisecond)
	defer ticker.Stop()
	for {
		select {
		case <-r.ctx.Done():
			r.cancelAll("session_closed")
			return
		case ev := <-r.in:
			r.handleResponse(ev)
		case ev := <-r.urgent:
			r.handleBackpressure(ev)
		case c := <-r.control:
			r.handleControl(c)
		case c := <-r.controlDrop:
			r.emitControlDrop(c)
		case res := <-r.results:
			r.handleResult(res)
		case rj := <-r.retry:
			r.handleRetry(rj)
		case now := <-r.tick:
			r.tickTasks(now)
		case <-ticker.C:
			r.tickTasks(r.clock())
		}
	}
}

func (r *Runtime) handleBackpressure(ev ResponseEvent) {
	msg := "speech input queue full; skipping TTS for this response"
	if rs := r.responses[ev.ResponseID]; rs != nil && rs.task != nil {
		r.failTask(rs.task, ErrCodeEventBackpressure, msg)
		return
	}
	if rs := r.responses[ev.ResponseID]; rs != nil {
		delete(r.responses, ev.ResponseID)
	}
	taskID := TaskIDFor(ev.ResponseID, ev.Generation)
	env := integration.Event{
		Envelope: integration.Envelope{Type: integration.TypeSpeechTaskFailed},
		Payload: integration.SpeechTaskFailed{
			ErrorCode: string(ErrCodeEventBackpressure),
			Message:   msg,
		},
	}
	env = integration.SpeechEnvelope(env, taskID, r.cfg.AgentSessionID, ev.RunID, ev.ResponseID, ev.Generation, 0, r.clock())
	if r.cfg.Sink != nil {
		r.cfg.Sink(env)
	}
}

func (r *Runtime) handleControl(c controlMsg) {
	switch c.kind {
	case "cancel_response":
		if rs := r.responses[c.responseID]; rs != nil {
			if rs.task != nil {
				r.cancelTask(rs.task, c.reason)
			}
			delete(r.responses, c.responseID)
		}
	case "cancel_run":
		for id, rs := range r.responses {
			if rs.runID == c.runID {
				if rs.task != nil {
					r.cancelTask(rs.task, c.reason)
				}
				delete(r.responses, id)
			}
		}
	case "cancel_all":
		r.cancelAll(c.reason)
	case "update_config":
		r.cfg.Voice = c.voice.Normalize()
		r.cfg.Policy = c.policy.Normalize()
	}
}

func (r *Runtime) cancelAll(reason string) {
	for id, rs := range r.responses {
		if rs.task != nil {
			r.cancelTask(rs.task, reason)
		}
		delete(r.responses, id)
	}
	// 没有 responseState 但仍有 task（理论上不会）也一并取消。
	for _, ts := range r.tasks {
		r.cancelTask(ts, reason)
	}
}

func (r *Runtime) handleResponse(ev ResponseEvent) {
	now := ev.Timestamp
	if now.IsZero() {
		now = r.clock()
	}
	responseID := ev.ResponseID
	if responseID == "" {
		responseID = ev.RunID
	}
	if responseID == "" {
		return
	}
	rs := r.responses[responseID]
	switch ev.Type {
	case ResponseStarted:
		if rs == nil {
			rs = &responseState{
				responseID: responseID,
				runID:      ev.RunID,
				generation: ev.Generation,
				policy:     r.cfg.Policy,
				voice:      r.cfg.Voice,
				createdAt:  now,
			}
			rs.segmenter = NewSegmenter(rs.policy, r.clock)
			r.responses[responseID] = rs
		} else {
			if ev.RunID != "" {
				rs.runID = ev.RunID
			}
			if ev.Generation != 0 {
				rs.generation = ev.Generation
			}
		}
	case ResponseContentDelta:
		if rs != nil && rs.cancelled {
			return
		}
		if rs == nil {
			rs = r.newResponseState(responseID, ev.RunID, ev.Generation, now)
		}
		if ev.Sequence > 0 {
			if ev.Sequence <= rs.lastSeq {
				return // 重复/旧序列幂等
			}
			rs.lastSeq = ev.Sequence
		}
		rs.sawDelta = true
		drafts := rs.segmenter.FeedAt(ev.Content, now)
		r.addDrafts(rs, drafts, now)
		r.dispatchAll()
	case ResponseContentCompleted:
		if rs != nil && rs.cancelled {
			return
		}
		if rs == nil {
			if ev.Content == "" {
				return
			}
			rs = r.newResponseState(responseID, ev.RunID, ev.Generation, now)
		}
		if !rs.sawDelta && ev.Content != "" {
			// 旧日志/丢 chunk 兜底：用终态全文喂分段器。
			rs.sawDelta = true
			r.addDrafts(rs, rs.segmenter.FeedAt(ev.Content, now), now)
		}
		r.addDrafts(rs, rs.segmenter.Flush(), now)
		r.dispatchAll()
	case ResponseCompleted:
		if rs != nil && rs.cancelled {
			delete(r.responses, responseID)
			return
		}
		if rs == nil {
			return
		}
		r.addDrafts(rs, rs.segmenter.Flush(), now)
		r.dispatchAll()
		if rs.task != nil {
			rs.task.inputDone = true
			r.maybeFinalize(rs.task)
		} else {
			delete(r.responses, responseID)
		}
	case ResponseCancelled, ResponseFailed:
		reason := ev.Reason
		if reason == "" {
			if ev.Type == ResponseFailed {
				reason = "agent_response_failed"
			} else {
				reason = "agent_response_interrupted"
			}
		}
		if rs != nil {
			rs.cancelled = true
			if rs.task != nil {
				r.cancelTask(rs.task, reason)
			}
			delete(r.responses, responseID)
		}
	case RunCancelled:
		for id, st := range r.responses {
			if st.runID == ev.RunID {
				st.cancelled = true
				if st.task != nil {
					r.cancelTask(st.task, "agent_run_cancelled")
				}
				delete(r.responses, id)
			}
		}
	}
}

func (r *Runtime) newResponseState(responseID, runID string, generation uint64, now time.Time) *responseState {
	rs := &responseState{
		responseID: responseID,
		runID:      runID,
		generation: generation,
		policy:     r.cfg.Policy,
		voice:      r.cfg.Voice,
		createdAt:  now,
	}
	rs.segmenter = NewSegmenter(rs.policy, r.clock)
	r.responses[responseID] = rs
	return rs
}

func (r *Runtime) addDrafts(rs *responseState, drafts []SegmentDraft, now time.Time) {
	if len(drafts) == 0 {
		return
	}
	for _, d := range drafts {
		if rs.task == nil {
			r.createTask(rs, now)
		}
		ts := rs.task
		if ts.task.Status.Terminal() || ts.task.Status == TaskCancelling {
			return
		}
		queued := len(ts.pending) + ts.inFlight + ts.retryPending
		if queued >= ts.task.Policy.MaxQueue {
			r.failTask(ts, ErrCodeQueueFull, "speech segment queue full")
			return
		}
		seg := &SpeechSegment{
			ID:             SegmentIDFor(ts.task.ID, d.Sequence),
			TaskID:         ts.task.ID,
			ResponseID:     rs.responseID,
			Sequence:       d.Sequence,
			Text:           d.Text,
			NormalizedText: d.SpeakText,
			SourceRange:    d.SourceRange,
			Status:         SegmentPending,
			CreatedAt:      now,
		}
		ts.task.Segments = append(ts.task.Segments, seg)
		ts.task.SegmentCount++
		ts.pending = append(ts.pending, seg)
		r.emitSegment(ts, integration.TypeSpeechSegmentCreated, seg.ID, seg.Sequence, integration.SpeechSegmentCreated{
			SegmentID: seg.ID, Sequence: seg.Sequence, Text: seg.Text,
			NormalizedText: seg.NormalizedText, SourceRange: seg.SourceRange.DTO(),
		}, now)
	}
}

func (r *Runtime) createTask(rs *responseState, now time.Time) {
	task := &SpeechTask{
		ID:             TaskIDFor(rs.responseID, rs.generation),
		Workspace:      r.cfg.Workspace,
		AgentSessionID: r.cfg.AgentSessionID,
		RunID:          rs.runID,
		ResponseID:     rs.responseID,
		Generation:     rs.generation,
		Status:         TaskCreated,
		Voice:          rs.voice,
		Policy:         rs.policy,
		CreatedAt:      now,
	}
	ctx, cancel := context.WithCancel(r.ctx)
	ts := &taskState{
		task: task, segmenter: rs.segmenter, ctx: ctx, cancel: cancel,
		nextPublish: 1, results: make(map[uint64]workerResult), createdAt: now,
	}
	rs.task = ts
	r.tasks[task.ID] = ts
	r.emitTask(ts, integration.TypeSpeechTaskCreated, integration.SpeechTaskCreated{
		ResponseID: rs.responseID, Generation: rs.generation,
		Voice: rs.voice.DTO(), Policy: rs.policy.DTO(),
	}, now)
}

func (r *Runtime) dispatchAll() {
	for _, ts := range r.tasks {
		r.dispatch(ts)
	}
}

func (r *Runtime) dispatch(ts *taskState) {
	if ts == nil || ts.finalized || ts.task.Status.Terminal() || ts.task.Status == TaskCancelling {
		return
	}
	for len(ts.pending) > 0 && ts.inFlight+ts.retryPending < ts.task.Policy.MaxConcurrent {
		seg := ts.pending[0]
		ts.pending = ts.pending[1:]
		if seg.Status != SegmentPending {
			continue
		}
		if !ts.started {
			ts.started = true
			now := r.clock()
			ts.task.Status = TaskRunning
			ts.task.StartedAt = &now
			r.emitTask(ts, integration.TypeSpeechTaskStarted, integration.SpeechTaskStarted{SpeechTaskID: ts.task.ID}, now)
		}
		seg.Attempt = 1
		seg.Status = SegmentSynthesizing
		now := r.clock()
		r.emitSegment(ts, integration.TypeSpeechSegmentSynthesizing, seg.ID, seg.Sequence, integration.SpeechSegmentSynthesizing{
			SegmentID: seg.ID, Attempt: seg.Attempt,
		}, now)
		ts.inFlight++
		r.startWorker(ts, seg, seg.Attempt)
	}
}

func (r *Runtime) startWorker(ts *taskState, seg *SpeechSegment, attempt int) {
	job := workerJob{
		taskID: ts.task.ID, segmentID: seg.ID, seq: seg.Sequence, attempt: attempt,
		text: seg.NormalizedText, voice: ts.task.Voice, policy: ts.task.Policy, ctx: ts.ctx,
		runID: ts.task.RunID, responseID: ts.task.ResponseID, generation: ts.task.Generation,
	}
	r.wg.Add(1)
	go func() {
		defer r.wg.Done()
		res := r.runAttempt(job)
		res.taskID = job.taskID
		res.segmentID = job.segmentID
		res.seq = job.seq
		res.attempt = job.attempt
		select {
		case r.results <- res:
		case <-r.ctx.Done():
		}
	}()
}

func (r *Runtime) handleRetry(rj retryJob) {
	ts := r.tasks[rj.taskID]
	if ts == nil || ts.finalized || ts.task.Status.Terminal() || ts.task.Status == TaskCancelling {
		return
	}
	ts.retryPending--
	if ts.retryPending < 0 {
		ts.retryPending = 0
	}
	var seg *SpeechSegment
	for _, s := range ts.task.Segments {
		if s.ID == rj.segmentID {
			seg = s
			break
		}
	}
	if seg == nil || seg.Status != SegmentSynthesizing {
		return
	}
	seg.Attempt = rj.attempt
	now := r.clock()
	r.emitSegment(ts, integration.TypeSpeechSegmentSynthesizing, seg.ID, seg.Sequence, integration.SpeechSegmentSynthesizing{
		SegmentID: seg.ID, Attempt: seg.Attempt,
	}, now)
	ts.inFlight++
	r.startWorker(ts, seg, seg.Attempt)
	r.dispatch(ts)
}

func (r *Runtime) handleResult(res workerResult) {
	ts := r.tasks[res.taskID]
	if ts == nil || ts.finalized {
		return
	}
	var seg *SpeechSegment
	for _, s := range ts.task.Segments {
		if s.ID == res.segmentID {
			seg = s
			break
		}
	}
	if seg == nil || seg.Status != SegmentSynthesizing {
		return // 迟到/已取消结果丢弃
	}
	if ts.inFlight > 0 {
		ts.inFlight--
	}
	now := r.clock()
	if res.err != nil {
		code := ErrorCodeOf(res.err)
		msg := ErrorMessage(res.err)
		// 只有尚未产出任何音频字节、错误可重试、且还有重试额度时才重试。
		if !res.producedBytes && IsRetryable(res.err) && seg.Attempt <= ts.task.Policy.RetryCount &&
			ts.task.Status != TaskCancelling && ts.task.Status != TaskCancelled {
			ts.retryPending++
			next := seg.Attempt + 1
			backoff := ts.task.Policy.RetryBackoff
			r.wg.Add(1)
			go func() {
				defer r.wg.Done()
				if backoff > 0 {
					t := time.NewTimer(backoff)
					defer t.Stop()
					select {
					case <-t.C:
					case <-r.ctx.Done():
						return
					case <-ts.ctx.Done():
						return
					}
				}
				select {
				case r.retry <- retryJob{taskID: ts.task.ID, segmentID: seg.ID, attempt: next}:
				case <-r.ctx.Done():
				}
			}()
			return
		}
		seg.Status = SegmentFailed
		seg.ErrorCode = string(code)
		ts.task.FailedCount++
		ts.failedIDs = append(ts.failedIDs, seg.ID)
		if ts.lastErrCode == "" {
			ts.lastErrCode = string(code)
			ts.lastErrMsg = msg
		}
		ts.results[seg.Sequence] = workerResult{
			taskID: ts.task.ID, segmentID: seg.ID, seq: seg.Sequence, attempt: seg.Attempt,
			err: res.err, producedBytes: res.producedBytes,
		}
		r.publishReadyResults(ts)
		// stop_on_segment_fail：停止调度后续段（队列中未开始段 → Cancelled）。
		if ts.task.Policy.FailurePolicy == FailureStopOnSegmentFail {
			r.cancelPendingSegments(ts, "stop_on_segment_fail")
		}
		r.dispatch(ts)
		r.maybeFinalize(ts)
		return
	}
	// 成功：音频资产已由 worker 写入 AudioStore。
	seg.Status = SegmentReady
	ref := res.ref
	seg.AudioRef = &ref
	seg.AudioFormat = res.format.Normalize()
	seg.AudioDuration = res.duration
	seg.DurationEstimated = res.estimated
	seg.Alignment = res.alignment
	seg.ReadyAt = &now
	ts.task.ReadyCount++
	ts.totalDurMs += res.duration.Milliseconds()
	ts.results[seg.Sequence] = res
	r.publishReadyResults(ts)
	r.dispatch(ts)
	r.maybeFinalize(ts)
}

func (r *Runtime) publishReadyResults(ts *taskState) {
	for {
		res, ok := ts.results[ts.nextPublish]
		if !ok {
			return
		}
		var seg *SpeechSegment
		for _, s := range ts.task.Segments {
			if s.Sequence == ts.nextPublish {
				seg = s
				break
			}
		}
		now := r.clock()
		if seg != nil {
			switch seg.Status {
			case SegmentReady:
				var ref core.MediaRef
				if seg.AudioRef != nil {
					ref = *seg.AudioRef
				}
				al := make([]integration.TextAudioAlignment, 0, len(seg.Alignment))
				for _, a := range seg.Alignment {
					al = append(al, a.DTO())
				}
				r.emitSegment(ts, integration.TypeSpeechSegmentReady, seg.ID, seg.Sequence, integration.SpeechSegmentReady{
					SegmentID: seg.ID, Sequence: seg.Sequence, Text: seg.Text,
					NormalizedText: seg.NormalizedText, SourceRange: seg.SourceRange.DTO(),
					AudioRef: ref, AudioFormat: seg.AudioFormat.DTO(),
					DurationMs: seg.AudioDuration.Milliseconds(), Alignment: al,
					DurationEstimated: seg.DurationEstimated,
				}, now)
			case SegmentFailed:
				r.emitSegment(ts, integration.TypeSpeechSegmentFailed, seg.ID, seg.Sequence, integration.SpeechSegmentFailed{
					SegmentID: seg.ID, Sequence: seg.Sequence, Text: seg.Text,
					ErrorCode: seg.ErrorCode, Message: resErrorMessage(seg.ErrorCode),
					Retryable: IsRetryable(res.err),
					Skipped:   ts.task.Policy.FailurePolicy == FailureBestEffortSkip,
				}, now)
			case SegmentCancelled:
				reason := ts.task.CancelReason
				if reason == "" {
					reason = "cancelled"
				}
				r.emitSegment(ts, integration.TypeSpeechSegmentCancelled, seg.ID, seg.Sequence, integration.SpeechSegmentCancelled{
					SegmentID: seg.ID, Sequence: seg.Sequence, Reason: reason,
				}, now)
			}
		}
		delete(ts.results, ts.nextPublish)
		ts.nextPublish++
	}
}

func resErrorMessage(code string) string { return code }

func (r *Runtime) cancelPendingSegments(ts *taskState, reason string) {
	for _, seg := range ts.task.Segments {
		if seg.Status == SegmentPending {
			seg.Status = SegmentCancelled
			ts.results[seg.Sequence] = workerResult{taskID: ts.task.ID, segmentID: seg.ID, seq: seg.Sequence}
		}
	}
	ts.pending = nil
	r.publishReadyResults(ts)
}

func (r *Runtime) maybeFinalize(ts *taskState) {
	if ts == nil || ts.finalized || ts.task.Status.Terminal() || ts.task.Status == TaskCancelling {
		return
	}
	if !ts.inputDone || len(ts.pending) > 0 || ts.inFlight > 0 || ts.retryPending > 0 {
		return
	}
	for _, seg := range ts.task.Segments {
		if !seg.Status.Terminal() {
			return
		}
	}
	r.finalizeTask(ts)
}

func (r *Runtime) finalizeTask(ts *taskState) {
	if ts.finalized {
		return
	}
	r.publishReadyResults(ts)
	now := r.clock()
	ts.task.CompletedAt = &now
	ts.finalized = true
	switch {
	case ts.task.FailedCount == 0 && ts.task.ReadyCount == ts.task.SegmentCount && ts.task.SegmentCount > 0:
		ts.task.Status = TaskCompleted
		r.emitTask(ts, integration.TypeSpeechTaskCompleted, integration.SpeechTaskCompleted{
			SegmentCount: ts.task.SegmentCount, TotalDurationMs: ts.totalDurMs,
		}, now)
	case ts.task.FailedCount > 0 && ts.task.ReadyCount > 0 && ts.task.Policy.AllowPartialOutput:
		ts.task.Status = TaskPartialCompleted
		r.emitTask(ts, integration.TypeSpeechTaskPartialCompleted, integration.SpeechTaskPartialCompleted{
			ReadyCount: ts.task.ReadyCount, FailedCount: ts.task.FailedCount,
			FailedSegments: append([]string(nil), ts.failedIDs...),
		}, now)
	default:
		ts.task.Status = TaskFailed
		ts.task.ErrorCode = ts.lastErrCode
		if ts.task.ErrorCode == "" {
			ts.task.ErrorCode = string(ErrCodeUnavailable)
		}
		r.emitTask(ts, integration.TypeSpeechTaskFailed, integration.SpeechTaskFailed{
			ErrorCode: ts.task.ErrorCode, Message: ts.lastErrMsg,
			FailedSegments: append([]string(nil), ts.failedIDs...),
		}, now)
	}
	ts.cancel()
	delete(r.responses, ts.task.ResponseID)
	delete(r.tasks, ts.task.ID)
}

func (r *Runtime) cancelTask(ts *taskState, reason string) {
	if ts == nil || ts.finalized || ts.task.Status.Terminal() {
		return
	}
	now := r.clock()
	ts.task.CancelReason = reason
	ts.task.Status = TaskCancelled
	ts.task.CompletedAt = &now
	ts.inputDone = true
	ts.finalized = true
	ts.cancel()
	// 所有未终态段（Pending/Synthesizing）→ Cancelled；已 Ready 的保留资产与状态。
	for _, seg := range ts.task.Segments {
		if !seg.Status.Terminal() {
			seg.Status = SegmentCancelled
			ts.results[seg.Sequence] = workerResult{taskID: ts.task.ID, segmentID: seg.ID, seq: seg.Sequence}
		}
	}
	ts.pending = nil
	ts.inFlight = 0
	ts.retryPending = 0
	r.publishReadyResults(ts)
	r.emitTask(ts, integration.TypeSpeechTaskCancelled, integration.SpeechTaskCancelled{Reason: reason}, now)
	delete(r.responses, ts.task.ResponseID)
	delete(r.tasks, ts.task.ID)
}

func (r *Runtime) failTask(ts *taskState, code ErrorCode, msg string) {
	if ts == nil || ts.finalized || ts.task.Status.Terminal() {
		return
	}
	now := r.clock()
	ts.task.Status = TaskFailed
	ts.task.ErrorCode = string(code)
	ts.task.CompletedAt = &now
	ts.inputDone = true
	ts.finalized = true
	ts.cancel()
	for _, seg := range ts.task.Segments {
		if !seg.Status.Terminal() {
			seg.Status = SegmentCancelled
			ts.results[seg.Sequence] = workerResult{taskID: ts.task.ID, segmentID: seg.ID, seq: seg.Sequence}
		}
	}
	ts.pending = nil
	ts.inFlight = 0
	ts.retryPending = 0
	r.publishReadyResults(ts)
	r.emitTask(ts, integration.TypeSpeechTaskFailed, integration.SpeechTaskFailed{
		ErrorCode: string(code), Message: msg,
		FailedSegments: append([]string(nil), ts.failedIDs...),
	}, now)
	delete(r.responses, ts.task.ResponseID)
	delete(r.tasks, ts.task.ID)
}

func (r *Runtime) tickTasks(now time.Time) {
	for _, ts := range r.tasks {
		if ts.finalized || ts.task.Status.Terminal() || ts.task.Status == TaskCancelling {
			continue
		}
		// 把当前 task 的分段器与 responseState 对齐：task 的 segmenter 即 response 的 segmenter。
		drafts := ts.segmenter.Tick(now)
		if len(drafts) > 0 {
			if rs := r.responses[ts.task.ResponseID]; rs != nil {
				r.addDrafts(rs, drafts, now)
			}
		}
	}
	r.dispatchAll()
}

func (r *Runtime) emitTask(ts *taskState, typ integration.Type, payload integration.Payload, tsTime time.Time) {
	ev := integration.Event{Envelope: integration.Envelope{Type: typ}, Payload: payload}
	ev = integration.SpeechEnvelope(ev, ts.task.ID, r.cfg.AgentSessionID, ts.task.RunID, ts.task.ResponseID, ts.task.Generation, 0, tsTime)
	if r.cfg.Sink != nil {
		r.cfg.Sink(ev)
	}
}

// emitSegmentAudio 发出段内流式的一片音频事件（worker goroutine 调用；
// SpeechEnvelope 的所有权保证它先于本段的 segment.ready 到达 Sink）。
func (r *Runtime) emitSegmentAudio(job workerJob, partIndex int, ref core.MediaRef, format AudioFormat, offsetMs, durMs int64) {
	p := integration.SpeechSegmentAudio{
		SegmentID: job.segmentID, Sequence: job.seq, PartIndex: partIndex,
		AudioRef: ref,
		AudioFormat: integration.AudioFormat{
			Codec: format.Codec, SampleRate: format.SampleRate, Channels: format.Channels, FrameMs: format.FrameMs,
		},
		OffsetMs: offsetMs, DurationMs: durMs,
	}
	ev := integration.Event{
		Envelope: integration.Envelope{Type: integration.TypeSpeechSegmentAudio, SegmentID: job.segmentID},
		Payload:  p,
	}
	ev = integration.SpeechEnvelope(ev, job.taskID, r.cfg.AgentSessionID, job.runID, job.responseID, job.generation, job.seq, r.clock())
	// 同一段会有多片：EventID 带上片序号，保持每个事件 ID 唯一。
	ev.Envelope.EventID = fmt.Sprintf("%s:part%d", ev.Envelope.EventID, partIndex)
	if r.cfg.Sink != nil {
		r.cfg.Sink(ev)
	}
}

func (r *Runtime) emitSegment(ts *taskState, typ integration.Type, segmentID string, seq uint64, payload integration.Payload, tsTime time.Time) {
	ev := integration.Event{Envelope: integration.Envelope{Type: typ, SegmentID: segmentID}, Payload: payload}
	ev = integration.SpeechEnvelope(ev, ts.task.ID, r.cfg.AgentSessionID, ts.task.RunID, ts.task.ResponseID, ts.task.Generation, seq, tsTime)
	if r.cfg.Sink != nil {
		r.cfg.Sink(ev)
	}
}

// ---- Worker：单次尝试（合成 + 写 AudioStore）----

func (r *Runtime) runAttempt(job workerJob) workerResult {
	if err := r.limiter.Acquire(job.ctx); err != nil {
		return workerResult{err: NewError(ErrCodeCancelled, "canceled while waiting for tts slot", false, err)}
	}
	defer r.limiter.Release()
	caps := r.cfg.Provider.Capabilities()
	useStream := job.policy.Streaming && caps.Streaming
	if useStream {
		return r.runStreamAttempt(job)
	}
	return r.runOnceAttempt(job)
}

func (r *Runtime) runOnceAttempt(job workerJob) workerResult {
	timeout := job.policy.SegmentTimeout
	if job.policy.FirstAudioTimeout > 0 && job.policy.FirstAudioTimeout < timeout {
		timeout = job.policy.FirstAudioTimeout
	}
	ctx, cancel := context.WithTimeout(job.ctx, timeout)
	defer cancel()
	req := TTSSynthesizeRequest{
		RequestID: fmt.Sprintf("%s#%d", job.segmentID, job.attempt),
		Text:      job.text, Voice: job.voice,
		Format: job.voice.Format, SampleRate: job.voice.SampleRate, Channels: job.voice.Channels,
	}
	res, err := r.cfg.Provider.Synthesize(ctx, req)
	if err != nil {
		return workerResult{err: classifyAttemptErr(err, job.ctx, ctx)}
	}
	if res == nil || len(res.Audio) == 0 {
		return workerResult{err: NewError(ErrCodeInvalidInput, "tts returned empty audio", false, nil)}
	}
	format := AudioFormat{Codec: res.Format, SampleRate: job.voice.SampleRate, Channels: job.voice.Channels}
	if format.Codec == "" {
		format.Codec = job.voice.Format
	}
	format = format.Normalize()
	dur := res.Duration
	estimated := false
	if dur <= 0 {
		dur, estimated = ProbeDuration(res.Audio, format)
	}
	if ctx.Err() != nil {
		return workerResult{err: NewError(ErrCodeCancelled, "canceled before storing audio", false, ctx.Err()), producedBytes: false}
	}
	ref, err := r.cfg.Store.Put(ctx, res.Audio, format, dur.Milliseconds())
	if err != nil {
		return workerResult{err: err}
	}
	return workerResult{
		ok: true, ref: ref, format: format, duration: dur, estimated: estimated,
		alignment: res.Alignment,
	}
}

func (r *Runtime) runStreamAttempt(job workerJob) workerResult {
	ctx, cancel := context.WithCancel(job.ctx)
	defer cancel()
	req := TTSSynthesizeRequest{
		RequestID: fmt.Sprintf("%s#%d", job.segmentID, job.attempt),
		Text:      job.text, Voice: job.voice,
		Format: job.voice.Format, SampleRate: job.voice.SampleRate, Channels: job.voice.Channels,
	}
	stream, err := r.cfg.Provider.Stream(ctx, req)
	if err != nil {
		return workerResult{err: classifyAttemptErr(err, job.ctx, ctx)}
	}
	defer stream.Close()

	var audio []byte
	var alignment []TextAudioAlignment
	produced := false
	// 段内流式：provider 直接交付自包含音频片（Standalone）时，每片立刻落盘并
	// 发 speech.segment.audio，Voice 侧可边合成边播；整段的合并音频仍然在最后
	// 落一个完整 WAV（segment.ready 的 AudioRef，重投递/恢复时整段重放用）。
	var parts [][]byte
	var partPCM []byte
	partOffsetMs := int64(0)
	partSR, partCh := job.voice.SampleRate, job.voice.Channels
	unitFormat := AudioFormat{Codec: "wav", SampleRate: job.voice.SampleRate, Channels: job.voice.Channels}.Normalize()
	var timedOut atomic.Bool
	var timer *time.Timer
	stallTimeout := job.policy.StreamStallTimeout
	if stallTimeout <= 0 {
		stallTimeout = job.policy.FirstAudioTimeout
	}
	if job.policy.FirstAudioTimeout > 0 || stallTimeout > 0 {
		initial := job.policy.FirstAudioTimeout
		if initial <= 0 {
			initial = stallTimeout
		}
		timer = time.AfterFunc(initial, func() {
			// The timer is reset on every audio delta, so firing means the
			// stream stalled (before first audio or after a previous delta).
			timedOut.Store(true)
			cancel()
		})
	}
	defer func() {
		if timer != nil {
			timer.Stop()
		}
	}()
	segmentDeadline := time.Now().Add(job.policy.SegmentTimeout)
	for {
		if time.Now().After(segmentDeadline) {
			timedOut.Store(true)
			return workerResult{err: NewError(ErrCodeTimeout, "segment timeout", true, nil), producedBytes: produced}
		}
		ev, rerr := stream.Recv()
		if len(ev.AudioDelta) > 0 {
			produced = true
			if timer != nil {
				timer.Reset(stallTimeout)
			}
			if ev.Standalone {
				// 自包含音频片：立刻落盘 + 发事件，让 Voice 侧边合成边播。
				dur, _ := ProbeDuration(ev.AudioDelta, unitFormat)
				pcm, sr, ch, ok := WAVPCM(ev.AudioDelta)
				if !ok {
					return workerResult{err: NewError(ErrCodeUnavailable, "tts stream unit is not a decodable wav", false, nil), producedBytes: produced}
				}
				if partSR <= 0 {
					partSR = sr
				}
				if partCh <= 0 {
					partCh = ch
				}
				partPCM = append(partPCM, pcm...)
				ref, perr := r.cfg.Store.Put(ctx, ev.AudioDelta, unitFormat, dur.Milliseconds())
				if perr != nil {
					return workerResult{err: perr, producedBytes: produced}
				}
				idx := len(parts)
				parts = append(parts, ev.AudioDelta)
				r.emitSegmentAudio(job, idx, ref, unitFormat, partOffsetMs, dur.Milliseconds())
				partOffsetMs += dur.Milliseconds()
			} else {
				audio = append(audio, ev.AudioDelta...)
			}
		}
		if len(ev.Alignment) > 0 {
			alignment = append(alignment, ev.Alignment...)
		}
		if ev.Err != nil && rerr == nil {
			rerr = ev.Err
		}
		if rerr != nil {
			if errors.Is(rerr, io.EOF) {
				break
			}
			if timedOut.Load() {
				return workerResult{err: NewError(ErrCodeTimeout, "tts first-audio/stall timeout", true, nil), producedBytes: produced}
			}
			return workerResult{err: classifyAttemptErr(rerr, job.ctx, ctx), producedBytes: produced}
		}
		if ev.IsFinal {
			break
		}
	}
	if len(parts) > 0 {
		format := unitFormat
		dur := time.Duration(partOffsetMs) * time.Millisecond
		if ctx.Err() != nil {
			return workerResult{err: NewError(ErrCodeCancelled, "canceled before storing audio", false, ctx.Err()), producedBytes: produced}
		}
		ref, err := r.cfg.Store.Put(ctx, BuildWAV(partPCM, partSR, partCh), format, partOffsetMs)
		if err != nil {
			return workerResult{err: err, producedBytes: produced}
		}
		return workerResult{
			ok: true, ref: ref, format: format, duration: dur,
			alignment: alignment, producedBytes: produced,
		}
	}
	if len(audio) == 0 {
		return workerResult{err: NewError(ErrCodeInvalidInput, "tts stream ended with empty audio", false, nil)}
	}
	format := AudioFormat{Codec: job.voice.Format, SampleRate: job.voice.SampleRate, Channels: job.voice.Channels}.Normalize()
	dur, estimated := ProbeDuration(audio, format)
	if ctx.Err() != nil {
		return workerResult{err: NewError(ErrCodeCancelled, "canceled before storing audio", false, ctx.Err()), producedBytes: produced}
	}
	ref, err := r.cfg.Store.Put(ctx, audio, format, dur.Milliseconds())
	if err != nil {
		return workerResult{err: err, producedBytes: produced}
	}
	return workerResult{
		ok: true, ref: ref, format: format, duration: dur, estimated: estimated,
		alignment: alignment, producedBytes: produced,
	}
}

func classifyAttemptErr(err error, parent, attempt context.Context) error {
	if err == nil {
		return nil
	}
	if parent != nil && parent.Err() != nil {
		return NewError(ErrCodeCancelled, "canceled", false, parent.Err())
	}
	if attempt != nil && errors.Is(attempt.Err(), context.DeadlineExceeded) {
		return NewError(ErrCodeTimeout, "tts timeout", true, err)
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return NewError(ErrCodeTimeout, "tts timeout", true, err)
	}
	if errors.Is(err, context.Canceled) {
		return NewError(ErrCodeCancelled, "canceled", false, err)
	}
	var se *Error
	if errors.As(err, &se) {
		return err
	}
	return NewError(ErrCodeUnavailable, err.Error(), true, err)
}
