package main

// 实时语音本地传输（P2 realtime_voice Phase 1；06 §2）：
//   - 回环 WS（127.0.0.1:0，/voice） + 一次性短 TTL ticket（仿 pty.go）；
//   - 文本帧 = JSON 控制信封（server_sequence 单调）；二进制帧 = 音频（带 16B 帧头）；
//   - 单写协程、control 优先、有界队列；控制事件环形缓冲（512）供 resume 补发；
//   - 连接层只做鉴权/帧编解码/队列/背压，所有领域决策交给 voice.Runtime actor。

import (
	"context"
	"crypto/rand"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"

	"nhooyr.io/websocket"

	"github.com/seven7628/hai-harness/voice"
)

const (
	voiceTicketTTL       = 30 * time.Second
	voiceControlQueueMax = 512
	voiceAudioQueueMax   = 64
	voiceControlRingMax  = 512
	voiceAudioHeaderLen  = 22
	voiceInputHeaderLen  = 8
)

type voiceTicket struct {
	voiceSessionID string
	expires        time.Time
}

type speechAudioTicket struct {
	read    func() ([]byte, string, error)
	expires time.Time
}

type voiceHost struct {
	mu            sync.Mutex
	instanceEpoch uint64
	srv           *voiceServer
	tickets       map[string]voiceTicket
	speechTickets map[string]speechAudioTicket
	sessions      map[string]*bridgeVoiceSession
}

func newVoiceHost() *voiceHost {
	var b [8]byte
	_, _ = rand.Read(b[:])
	// Keep InstanceEpoch within IEEE-754 exact integer range (<= 2^53-1):
	// the renderer speaks JSON numbers (JS Number) and must not lose precision.
	epoch := binary.LittleEndian.Uint64(b[:]) & ((1 << 53) - 1)
	if epoch == 0 {
		epoch = uint64(time.Now().UnixNano()) & ((1 << 53) - 1)
	}
	return &voiceHost{
		instanceEpoch: epoch,
		tickets:       map[string]voiceTicket{},
		speechTickets: map[string]speechAudioTicket{},
		sessions:      map[string]*bridgeVoiceSession{},
	}
}

func (m *manager) voiceHostState() *voiceHost {
	m.voiceMu.Lock()
	defer m.voiceMu.Unlock()
	if m.voice == nil {
		m.voice = newVoiceHost()
	}
	return m.voice
}

func (m *manager) voiceHostIfAny() *voiceHost {
	m.voiceMu.Lock()
	defer m.voiceMu.Unlock()
	return m.voice
}

func (h *voiceHost) addSession(vs *bridgeVoiceSession) {
	h.mu.Lock()
	h.sessions[vs.voiceSessionID] = vs
	h.mu.Unlock()
}

func (h *voiceHost) removeSession(id string) {
	h.mu.Lock()
	delete(h.sessions, id)
	h.mu.Unlock()
}

func (h *voiceHost) getSession(id string) *bridgeVoiceSession {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.sessions[id]
}

func (h *voiceHost) issueTicket(voiceSessionID string) (string, error) {
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	tk := hex.EncodeToString(b)
	now := time.Now()
	h.mu.Lock()
	h.tickets[tk] = voiceTicket{voiceSessionID: voiceSessionID, expires: now.Add(voiceTicketTTL)}
	for k, v := range h.tickets {
		if now.After(v.expires) {
			delete(h.tickets, k)
		}
	}
	h.mu.Unlock()
	return tk, nil
}

func (h *voiceHost) consumeTicket(tk string) (string, bool) {
	h.mu.Lock()
	t, ok := h.tickets[tk]
	if ok {
		delete(h.tickets, tk)
	}
	h.mu.Unlock()
	if !ok || time.Now().After(t.expires) {
		return "", false
	}
	return t.voiceSessionID, true
}

func (h *voiceHost) issueSpeechAudioTicket(read func() ([]byte, string, error)) (string, error) {
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	tk := hex.EncodeToString(b)
	now := time.Now()
	h.mu.Lock()
	h.speechTickets[tk] = speechAudioTicket{read: read, expires: now.Add(voiceTicketTTL)}
	for k, v := range h.speechTickets {
		if now.After(v.expires) {
			delete(h.speechTickets, k)
		}
	}
	h.mu.Unlock()
	return tk, nil
}

func (h *voiceHost) consumeSpeechAudioTicket(tk string) (func() ([]byte, string, error), bool) {
	h.mu.Lock()
	t, ok := h.speechTickets[tk]
	if ok {
		delete(h.speechTickets, tk)
	}
	h.mu.Unlock()
	if !ok || time.Now().After(t.expires) || t.read == nil {
		return nil, false
	}
	return t.read, true
}

func (h *voiceHost) ensureServer() (*voiceServer, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.srv != nil {
		return h.srv, nil
	}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return nil, err
	}
	srv := &voiceServer{host: h, ln: ln, addr: ln.Addr().String()}
	srv.http = &http.Server{Handler: srv.routes(), ReadHeaderTimeout: 10 * time.Second}
	h.srv = srv
	go func() {
		if err := srv.http.Serve(ln); err != nil && !errors.Is(err, http.ErrServerClosed) {
			fmt.Fprintln(os.Stderr, "voice server:", err)
		}
	}()
	return srv, nil
}

func (h *voiceHost) shutdown() {
	h.mu.Lock()
	sessions := make([]*bridgeVoiceSession, 0, len(h.sessions))
	for _, vs := range h.sessions {
		sessions = append(sessions, vs)
	}
	h.sessions = map[string]*bridgeVoiceSession{}
	srv := h.srv
	h.srv = nil
	h.tickets = map[string]voiceTicket{}
	h.speechTickets = map[string]speechAudioTicket{}
	h.mu.Unlock()
	for _, vs := range sessions {
		vs.close()
	}
	if srv != nil {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		_ = srv.http.Shutdown(ctx)
		cancel()
	}
}

type voiceServer struct {
	host *voiceHost
	ln   net.Listener
	http *http.Server
	addr string
}

func (s *voiceServer) routes() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("/voice", s.handleVoice)
	mux.HandleFunc("/speech/audio", s.handleSpeechAudio)
	return mux
}

// handleSpeechAudio serves one text_speech audio segment over loopback with a
// one-time ticket. Audio bytes never travel through stdout NDJSON (03 §7.4).
func (s *voiceServer) handleSpeechAudio(w http.ResponseWriter, r *http.Request) {
	read, ok := s.host.consumeSpeechAudioTicket(r.URL.Query().Get("ticket"))
	if !ok {
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return
	}
	data, mime, err := read()
	if err != nil {
		http.Error(w, "audio unavailable", http.StatusNotFound)
		return
	}
	if mime == "" {
		mime = "application/octet-stream"
	}
	w.Header().Set("Content-Type", mime)
	w.Header().Set("Content-Length", strconv.Itoa(len(data)))
	w.Header().Set("Cache-Control", "no-store")
	_, _ = w.Write(data)
}

func (s *voiceServer) handleVoice(w http.ResponseWriter, r *http.Request) {
	tk := r.URL.Query().Get("ticket")
	vsID, ok := s.host.consumeTicket(tk)
	if !ok {
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return
	}
	vs := s.host.getSession(vsID)
	if vs == nil || vs.closed.Load() {
		http.Error(w, "gone", http.StatusGone)
		return
	}
	c, err := websocket.Accept(w, r, &websocket.AcceptOptions{InsecureSkipVerify: true})
	if err != nil {
		return
	}
	c.SetReadLimit(1 << 20) // explicit 1 MiB budget; oversized frames get frame_too_large
	conn := newVoiceConn(c, vs)
	vs.transport.attachConn(conn)
	<-conn.done
}

// ─────────────────────────────── connection ───────────────────────────────

type voiceConn struct {
	c      *websocket.Conn
	vs     *bridgeVoiceSession
	ctx    context.Context
	cancel context.CancelFunc
	epoch  uint64

	controlCh chan []byte
	urgentCh  chan []byte
	audioCh   chan []byte
	done      chan struct{}
	closeOnce sync.Once

	inputMu        sync.Mutex
	inputID        string
	lastClientSeq  uint64
	lastInputSeq   uint32
	seenEventIDs   map[string]struct{}
	seenEventOrder []string
}

func newVoiceConn(c *websocket.Conn, vs *bridgeVoiceSession) *voiceConn {
	ctx, cancel := context.WithCancel(context.Background())
	conn := &voiceConn{
		c: c, vs: vs, ctx: ctx, cancel: cancel,
		controlCh:    make(chan []byte, voiceControlQueueMax),
		urgentCh:     make(chan []byte, 4),
		audioCh:      make(chan []byte, voiceAudioQueueMax),
		done:         make(chan struct{}),
		seenEventIDs: map[string]struct{}{},
	}
	go conn.writeLoop()
	go conn.readLoop()
	return conn
}

func (c *voiceConn) currentInput() string {
	c.inputMu.Lock()
	defer c.inputMu.Unlock()
	return c.inputID
}

func (c *voiceConn) setInput(id string) {
	c.inputMu.Lock()
	c.inputID = id
	c.lastInputSeq = 0
	c.inputMu.Unlock()
}

func (c *voiceConn) sendControl(raw []byte) bool {
	select {
	case <-c.done:
		return false
	default:
	}
	select {
	case c.controlCh <- raw:
		return true
	default:
		return false
	}
}

// sendUrgent 给控制队列溢出/背压关闭前的分类错误留一条优先通道。
func (c *voiceConn) sendUrgent(raw []byte) bool {
	select {
	case <-c.done:
		return false
	default:
	}
	select {
	case c.urgentCh <- raw:
		return true
	default:
		return false
	}
}

func (c *voiceConn) sendAudio(raw []byte) bool {
	select {
	case <-c.done:
		return false
	default:
	}
	select {
	case c.audioCh <- raw:
		return true
	default:
		return false
	}
}

func (c *voiceConn) close() {
	c.closeOnce.Do(func() {
		c.cancel()
		close(c.done)
		// 先通知 actor/transport 摘除连接，再非阻塞关闭底层 WS：nhooyr 的
		// Close() 会等待最多 5s 的关闭握手，不能放在 attach/reconnect/shutdown 的热路径上。
		if c.vs != nil && c.vs.transport != nil {
			c.vs.transport.onDisconnect(c)
		}
		_ = c.c.CloseNow()
	})
}

func (c *voiceConn) writeLoop() {
	ticker := time.NewTicker(25 * time.Second)
	defer ticker.Stop()
	write := func(typ websocket.MessageType, data []byte) bool {
		wctx, cancel := context.WithTimeout(c.ctx, 10*time.Second)
		defer cancel()
		if err := c.c.Write(wctx, typ, data); err != nil {
			return false
		}
		return true
	}
	for {
		// Control frames are drained first, but the second select is a normal
		// Go select: when both controlCh and audioCh are ready it may pick audio.
		// This is best-effort priority, not a strict preemption guarantee.
		select {
		case msg := <-c.urgentCh:
			if !write(websocket.MessageText, msg) {
				c.close()
				return
			}
			continue
		case msg := <-c.controlCh:
			if !write(websocket.MessageText, msg) {
				c.close()
				return
			}
			continue
		default:
		}
		select {
		case msg := <-c.urgentCh:
			if !write(websocket.MessageText, msg) {
				c.close()
				return
			}
		case msg := <-c.controlCh:
			if !write(websocket.MessageText, msg) {
				c.close()
				return
			}
		case frame := <-c.audioCh:
			if !write(websocket.MessageBinary, frame) {
				c.close()
				return
			}
		case <-ticker.C:
			pctx, cancel := context.WithTimeout(c.ctx, 5*time.Second)
			err := c.c.Ping(pctx)
			cancel()
			if err != nil {
				c.close()
				return
			}
		case <-c.done:
			return
		}
	}
}

func (c *voiceConn) readLoop() {
	for {
		typ, data, err := c.c.Read(c.ctx)
		if err != nil {
			if websocket.CloseStatus(err) == websocket.StatusMessageTooBig {
				c.protocolError("frame_too_large", "控制/音频帧超过读取上限")
			}
			c.close()
			return
		}
		switch typ {
		case websocket.MessageText:
			c.handleText(data)
		case websocket.MessageBinary:
			c.handleBinary(data)
		}
	}
}

func (c *voiceConn) protocolError(code, msg string) {
	if c.vs != nil && c.vs.transport != nil {
		c.vs.transport.EmitControl(voice.ControlEvent{
			Type: "voice.error", Timestamp: time.Now(),
			Payload: map[string]any{"code": code, "message": msg},
		})
	}
}

// controlEventResendable lists control-class events that may be retried with
// the same event_id (03 §4.2); they are deduped by event_id, not client_sequence.
func controlEventResendable(typ string) bool {
	switch typ {
	case "voice.playback.completed", "voice.playback.interrupted", "voice.session.resume":
		return true
	default:
		return false
	}
}

func (c *voiceConn) markEventSeen(eventID string) bool {
	c.inputMu.Lock()
	defer c.inputMu.Unlock()
	if _, ok := c.seenEventIDs[eventID]; ok {
		return true
	}
	c.seenEventIDs[eventID] = struct{}{}
	c.seenEventOrder = append(c.seenEventOrder, eventID)
	if len(c.seenEventOrder) > 512 {
		old := c.seenEventOrder[0]
		c.seenEventOrder = c.seenEventOrder[1:]
		delete(c.seenEventIDs, old)
	}
	return false
}

func (c *voiceConn) sendActor(msg any, typ string) bool {
	rt := (*voice.Runtime)(nil)
	if c.vs != nil {
		rt = c.vs.runtime()
	}
	if rt == nil {
		return false
	}
	if err := rt.Send(msg); err != nil {
		if errors.Is(err, voice.ErrQueueFull) {
			c.protocolError("input_backpressure", "语音事件队列已满，控制事件被丢弃: "+typ)
		}
		return false
	}
	return true
}

func (c *voiceConn) sendActorBlocking(msg any, typ string) bool {
	rt := (*voice.Runtime)(nil)
	if c.vs != nil {
		rt = c.vs.runtime()
	}
	if rt == nil {
		return false
	}
	ctx, cancel := context.WithTimeout(context.Background(), 500*time.Millisecond)
	defer cancel()
	if err := rt.SendBlocking(ctx, msg); err != nil {
		if errors.Is(err, voice.ErrQueueFull) || errors.Is(err, context.DeadlineExceeded) {
			c.protocolError("input_backpressure", "语音事件队列已满，终态控制事件未送达: "+typ)
		}
		return false
	}
	return true
}

func (c *voiceConn) handleText(data []byte) {
	var env map[string]any
	if err := json.Unmarshal(data, &env); err != nil {
		c.protocolError("bad_json", "控制帧不是合法 JSON")
		return
	}
	typ, _ := env["type"].(string)
	if typ == "" {
		c.protocolError("bad_envelope", "缺少 type")
		return
	}
	if vsid, _ := env["voice_session_id"].(string); vsid != "" && vsid != c.vs.voiceSessionID {
		c.protocolError("wrong_session", "voice_session_id 不匹配")
		return
	}
	if seq := uint64(numFromAny(env["client_sequence"])); seq > 0 {
		eventID, _ := env["event_id"].(string)
		if controlEventResendable(typ) && eventID != "" {
			if c.markEventSeen(eventID) {
				return // retried control event: idempotent by event_id
			}
			c.inputMu.Lock()
			if seq > c.lastClientSeq {
				c.lastClientSeq = seq
			}
			c.inputMu.Unlock()
		} else {
			c.inputMu.Lock()
			if seq <= c.lastClientSeq {
				c.inputMu.Unlock()
				return // duplicate/out-of-order client event (idempotent drop)
			}
			gap := c.lastClientSeq > 0 && seq > c.lastClientSeq+1
			c.lastClientSeq = seq
			c.inputMu.Unlock()
			if gap {
				c.protocolError("sequence_gap", fmt.Sprintf("客户端控制序号跳变到 %d", seq))
			}
		}
	}
	payload, _ := env["payload"].(map[string]any)
	if payload == nil {
		payload = map[string]any{}
	}
	rt := c.vs.runtime()
	if rt == nil {
		return
	}
	switch typ {
	case "voice.input.started":
		inputID := strFromAny(payload["input_id"])
		if inputID == "" {
			inputID = fmt.Sprintf("in_%d", time.Now().UnixNano())
		}
		format := voice.AudioFormat{Codec: "pcm16", SampleRate: 16000, Channels: 1, FrameMs: 20}
		if fm, ok := payload["format"].(map[string]any); ok {
			if v := strFromAny(fm["codec"]); v != "" {
				format.Codec = v
			}
			if v := int(numFromAny(fm["sample_rate"])); v > 0 {
				format.SampleRate = v
			}
			if v := int(numFromAny(fm["channels"])); v > 0 {
				format.Channels = v
			}
			if v := int(numFromAny(fm["frame_ms"])); v > 0 {
				format.FrameMs = v
			}
		}
		// echo_cancellation：客户端声明这次采集的系统 AEC 已生效（只有它为真，
		// 服务端才开打断融合路；缺字段/老客户端一律当 false = 只认关键字）。
		aec, _ := payload["echo_cancellation"].(bool)
		if c.sendActor(voice.MsgInputStarted{InputID: inputID, Format: format, PTT: true, AEC: aec}, typ) {
			c.setInput(inputID)
		}

	case "voice.input.stopped":
		inputID := strFromAny(payload["input_id"])
		if inputID == "" {
			inputID = c.currentInput()
		}
		c.sendActorBlocking(voice.MsgInputStopped{InputID: inputID, Reason: strFromAny(payload["reason"])}, typ)

	case "voice.input.cancelled":
		inputID := strFromAny(payload["input_id"])
		if inputID == "" {
			inputID = c.currentInput()
		}
		c.sendActorBlocking(voice.MsgInputCancelled{InputID: inputID, Reason: strFromAny(payload["reason"])}, typ)
		c.setInput("")

	case "voice.playback.started", "voice.playback.progress", "voice.playback.completed", "voice.playback.interrupted":
		status := strings.TrimPrefix(typ, "voice.playback.")
		reason := strFromAny(payload["reason"])
		if status == "interrupted" && reason == "playback_failed" {
			status = "failed"
		}
		played := int64(numFromAny(payload["played_duration_ms"]))
		if played == 0 {
			played = int64(numFromAny(payload["played_ms"]))
		}
		prog := voice.PlaybackProgress{
			VoiceSessionID:  c.vs.voiceSessionID,
			ResponseID:      strFromAny(payload["response_id"]),
			Generation:      uint64(numFromAny(payload["generation"])),
			ChunkID:         strFromAny(payload["chunk_id"]),
			ChunkSeq:        uint64(numFromAny(payload["chunk_seq"])),
			Status:          status,
			PlayedMs:        played,
			AudioPositionMs: int64(numFromAny(payload["audio_position_ms"])),
			PlaybackEpoch:   uint64(numFromAny(payload["playback_epoch"])),
			ClientTimeMs:    int64(numFromAny(payload["client_time_ms"])),
			Reason:          reason,
		}
		_ = rt
		c.sendActor(voice.MsgPlayback{Progress: prog}, typ)

	case "voice.chunk_ack":
		c.sendActor(voice.MsgChunkAck{
			ResponseID:    strFromAny(payload["response_id"]),
			ChunkID:       strFromAny(payload["chunk_id"]),
			ChunkSeq:      uint64(numFromAny(payload["chunk_seq"])),
			Generation:    uint64(numFromAny(payload["generation"])),
			PlaybackEpoch: uint64(numFromAny(payload["playback_epoch"])),
		}, typ)

	case "voice.response.stop":
		reason := voice.InterruptReason(strFromAny(payload["reason"]))
		if reason == "" {
			reason = voice.InterruptUserStop
		}
		c.sendActorBlocking(voice.MsgStop{Reason: reason, Generation: uint64(numFromAny(payload["generation"]))}, typ)

	case "voice.session.resume":
		lastSeq := int64(numFromAny(payload["last_server_sequence"]))
		gap, replay := c.vs.transport.prepareResume(lastSeq)
		c.sendActorBlocking(voice.MsgResume{
			LastServerSequence:  lastSeq,
			CurrentGeneration:   uint64(numFromAny(payload["current_generation"])),
			ActiveResponseID:    strFromAny(payload["active_response_id"]),
			PlaybackEpoch:       uint64(numFromAny(payload["playback_epoch"])),
			ConfirmedPositionMs: int64(numFromAny(payload["confirmed_position_ms"])),
			ConfirmedChunkSeq:   int64(numFromAny(payload["confirmed_chunk_seq"])),
			InstanceEpoch:       uint64(numFromAny(payload["instance_epoch"])),
			SequenceGap:         gap,
			ReplayCount:         replay,
			ConnEpoch:           c.epoch,
		}, typ)

	case "voice.session.close":
		c.sendActorBlocking(voice.MsgClose{Reason: "client_close"}, typ)

	case "voice.ping":
		c.sendActor(voice.MsgPing{TS: int64(numFromAny(payload["ts"]))}, typ)

	case "voice.media.status":
		// Device status is informational in P2; surface errors via UI.
		if errMsg := strFromAny(payload["error"]); errMsg != "" {
			c.protocolError("media_error", errMsg)
		}

	default:
		c.protocolError("unknown_event", "未知控制事件: "+typ)
	}
}

func (c *voiceConn) handleBinary(data []byte) {
	if len(data) < voiceInputHeaderLen {
		c.protocolError("bad_frame", "音频帧头不足 8 字节")
		return
	}
	ver := data[0]
	if ver != 1 {
		c.protocolError("bad_frame", fmt.Sprintf("不支持的音频帧版本 %d", ver))
		return
	}
	codec := data[1]
	if codec != 1 {
		c.protocolError("bad_frame", fmt.Sprintf("不支持的音频编码 %d", codec))
		return
	}
	flags := binary.LittleEndian.Uint16(data[2:4])
	inputSeq := binary.LittleEndian.Uint32(data[4:8])
	rt := c.vs.runtime()
	if rt == nil {
		return
	}
	if inputSeq > 0 {
		c.inputMu.Lock()
		gap := c.lastInputSeq > 0 && inputSeq > c.lastInputSeq+1
		if inputSeq > c.lastInputSeq {
			c.lastInputSeq = inputSeq
		}
		c.inputMu.Unlock()
		if gap {
			c.protocolError("input_sequence_gap", fmt.Sprintf("音频输入序号跳变到 %d", inputSeq))
			_ = rt.Send(voice.MsgInputDegraded{InputID: c.currentInput(), Reason: "input_sequence_gap"})
		}
	}
	if flags&0x0001 != 0 {
		c.protocolError("input_quality_degraded", "客户端标记音频输入质量降级")
		_ = rt.Send(voice.MsgInputDegraded{InputID: c.currentInput(), Reason: "client_flag"})
	}
	inputID := c.currentInput()
	if inputID == "" {
		c.protocolError("no_input", "二进制音频帧前缺少 voice.input.started")
		return
	}
	payload := append([]byte(nil), data[voiceInputHeaderLen:]...)
	if err := rt.Send(voice.MsgAudioFrame{InputID: inputID, Data: payload}); err != nil {
		if errors.Is(err, voice.ErrQueueFull) {
			c.protocolError("input_backpressure", "语音输入队列已满，已丢弃帧")
			c.protocolError("input_quality_degraded", "输入队列溢出丢帧，当前输入标记 quality_degraded")
			_ = rt.Send(voice.MsgInputDegraded{InputID: inputID, Reason: "queue_overflow"})
		}
	}
}

// ─────────────────────────────── transport (Outbound) ───────────────────────────────

type voiceOutEntry struct {
	seq int64
	typ string
	raw []byte
}

type voiceTransport struct {
	vs *bridgeVoiceSession

	mu            sync.Mutex
	seq           int64
	ring          []voiceOutEntry
	ringMin       int64
	readyRaw      []byte
	conn          *voiceConn
	pendingReplay *int64
	closed        bool

	uiCh      chan voice.ControlEvent
	uiDone    chan struct{}
	uiOnce    sync.Once
	closeOnce sync.Once
	connEpoch uint64
}

func newVoiceTransport(vs *bridgeVoiceSession) *voiceTransport {
	t := &voiceTransport{
		vs: vs, ringMin: 1,
		uiCh:   make(chan voice.ControlEvent, 256),
		uiDone: make(chan struct{}),
	}
	go t.uiLoop()
	return t
}

func (t *voiceTransport) uiLoop() {
	for {
		select {
		case ev := <-t.uiCh:
			if t.vs != nil {
				t.vs.emitVoiceControl(ev)
			}
		case <-t.uiDone:
			return
		}
	}
}

func (t *voiceTransport) EmitControl(ev voice.ControlEvent) {
	t.mu.Lock()
	if t.closed {
		t.mu.Unlock()
		return
	}
	t.seq++
	seq := t.seq
	ev.ServerSequence = seq
	ts := ev.Timestamp
	if ts.IsZero() {
		ts = time.Now()
	}
	env := map[string]any{
		"event_id":         fmt.Sprintf("srv_%s_%d", t.vs.voiceSessionID, seq),
		"type":             ev.Type,
		"voice_session_id": t.vs.voiceSessionID,
		"server_sequence":  seq,
		"timestamp":        ts.UTC().Format(time.RFC3339Nano),
		"payload":          ev.Payload,
	}
	if ev.Generation != 0 {
		env["generation"] = ev.Generation
	}
	raw, _ := json.Marshal(env)
	t.ring = append(t.ring, voiceOutEntry{seq: seq, typ: ev.Type, raw: raw})
	if len(t.ring) > voiceControlRingMax {
		drop := len(t.ring) - voiceControlRingMax
		t.ring = append([]voiceOutEntry(nil), t.ring[drop:]...)
		t.ringMin = t.ring[0].seq
	}
	if ev.Type == "voice.session.ready" {
		t.readyRaw = raw
	}
	var replay [][]byte
	if ev.Type == "voice.session.resumed" && t.pendingReplay != nil {
		last := *t.pendingReplay
		t.pendingReplay = nil
		for _, e := range t.ring {
			if e.seq <= last || e.seq >= seq {
				continue
			}
			// Lifecycle transitions from before resume must not override the
			// resumed state on the client (e.g. replaying "suspended" after
			// "resumed" would disconnect the UI).
			switch e.typ {
			case "voice.session.ready", "voice.session.suspended", "voice.session.resumed", "voice.session.resync_required":
				continue
			}
			replay = append(replay, e.raw)
		}
	}
	if ev.Type == "voice.session.resync_required" {
		t.pendingReplay = nil
	}
	conn := t.conn
	t.mu.Unlock()
	if rt := t.vs.runtime(); rt != nil {
		rt.SetLastServerSequence(seq)
	}

	if conn != nil {
		if !conn.sendControl(raw) {
			t.closeConnBackpressure(conn)
		} else {
			for _, r := range replay {
				if !conn.sendControl(r) {
					t.closeConnBackpressure(conn)
					break
				}
			}
		}
	}
	// UI fan-out is best-effort; WS/ring remains the source of truth.
	select {
	case t.uiCh <- ev:
	default:
	}
}

func (t *voiceTransport) EmitAudio(frame voice.AudioFrame) error {
	raw := encodeVoiceAudioFrame(frame)
	t.mu.Lock()
	conn := t.conn
	closed := t.closed
	t.mu.Unlock()
	if closed || conn == nil {
		return voice.ErrNoTransport
	}
	if !conn.sendAudio(raw) {
		t.closeConnBackpressure(conn)
		return voice.ErrTransportBackpressure
	}
	return nil
}

// closeConnBackpressure 在控制/音频队列溢出时先尽力投递一条分类错误，再延迟
// 关闭连接（给 writeLoop 时间把 urgent 帧写出去），不再静默断线。
func (t *voiceTransport) closeConnBackpressure(conn *voiceConn) {
	if conn == nil {
		return
	}
	vsID := ""
	if t.vs != nil {
		vsID = t.vs.voiceSessionID
	}
	raw, _ := json.Marshal(map[string]any{
		"event_id":         fmt.Sprintf("srv_%s_bp_%d", vsID, time.Now().UnixNano()),
		"type":             "voice.error",
		"voice_session_id": vsID,
		"timestamp":        time.Now().UTC().Format(time.RFC3339Nano),
		"payload": map[string]any{
			"code": "client_backpressure", "message": "客户端控制/音频队列已满，连接将关闭",
		},
	})
	if conn.sendUrgent(raw) {
		time.AfterFunc(150*time.Millisecond, conn.close)
		return
	}
	go conn.close()
}

func (t *voiceTransport) attachConn(conn *voiceConn) {
	t.mu.Lock()
	if t.closed {
		t.mu.Unlock()
		conn.close()
		return
	}
	old := t.conn
	t.connEpoch++
	conn.epoch = t.connEpoch
	t.conn = conn
	ready := t.readyRaw
	t.mu.Unlock()
	if old != nil {
		old.close()
	}
	if len(ready) > 0 {
		conn.sendControl(ready)
	}
}

func (t *voiceTransport) onDisconnect(conn *voiceConn) {
	t.mu.Lock()
	was := t.conn == conn
	if was {
		t.conn = nil
	}
	closed := t.closed
	newConnAttached := t.conn != nil
	t.mu.Unlock()
	if !was || closed || newConnAttached || t.vs == nil || t.vs.runtime() == nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	_ = t.vs.runtime().SendBlocking(ctx, voice.MsgSuspend{Reason: "ws_closed", ConnEpoch: conn.epoch})
}

func (t *voiceTransport) prepareResume(lastSeq int64) (gap bool, replay int) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if lastSeq < 0 {
		lastSeq = 0
	}
	if lastSeq > t.seq || lastSeq < t.ringMin-1 {
		return true, 0
	}
	if lastSeq < t.seq {
		n := 0
		for _, e := range t.ring {
			if e.seq > lastSeq {
				n++
			}
		}
		replay = n
	}
	cp := lastSeq
	t.pendingReplay = &cp
	return false, replay
}

func (t *voiceTransport) connected() bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.conn != nil
}

func (t *voiceTransport) close() {
	t.closeOnce.Do(func() {
		t.mu.Lock()
		t.closed = true
		conn := t.conn
		t.conn = nil
		t.mu.Unlock()
		t.uiOnce.Do(func() { close(t.uiDone) })
		if conn != nil {
			conn.close()
		}
	})
}

func encodeVoiceAudioFrame(frame voice.AudioFrame) []byte {
	out := make([]byte, voiceAudioHeaderLen+len(frame.Data))
	// magic(2) ver(1) codec(1) flags(1) reserved(1) generation(8) chunk_seq(4) offset_ms(4) = 22B.
	out[0] = 'H'
	out[1] = 'V'
	out[2] = 1
	out[3] = frame.Codec
	out[4] = frame.Flags
	out[5] = 0
	binary.LittleEndian.PutUint64(out[6:14], frame.Generation)
	binary.LittleEndian.PutUint32(out[14:18], frame.ChunkSeq)
	binary.LittleEndian.PutUint32(out[18:22], frame.OffsetMs)
	copy(out[voiceAudioHeaderLen:], frame.Data)
	return out
}

func numFromAny(v any) float64 {
	switch x := v.(type) {
	case float64:
		return x
	case int:
		return float64(x)
	case int64:
		return float64(x)
	case uint64:
		return float64(x)
	case json.Number:
		f, _ := x.Float64()
		return f
	case string:
		f, _ := strconv.ParseFloat(x, 64)
		return f
	default:
		return 0
	}
}

func strFromAny(v any) string {
	if s, ok := v.(string); ok {
		return s
	}
	return ""
}
