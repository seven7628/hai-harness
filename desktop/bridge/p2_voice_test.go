package main

import (
	"context"
	"encoding/binary"
	"encoding/json"
	"io"
	"math"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"nhooyr.io/websocket"

	"github.com/seven7628/hai-harness/core"
	"github.com/seven7628/hai-harness/events"
	"github.com/seven7628/hai-harness/events/integration"
	"github.com/seven7628/hai-harness/speech"
	"github.com/seven7628/hai-harness/speech/tts"
	"github.com/seven7628/hai-harness/voice"
)

// ─────────────────────────────── test fakes ───────────────────────────────

type p2Agent struct {
	mu      sync.Mutex
	submits []voice.SubmitTurnRequest
	cancels []voice.CancelRunRequest
}

func (a *p2Agent) SubmitTurn(_ context.Context, req voice.SubmitTurnRequest) (voice.SubmitTurnResult, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.submits = append(a.submits, req)
	return voice.SubmitTurnResult{Status: voice.SubmitAccepted, RunID: "run_ws"}, nil
}

func (a *p2Agent) CancelRun(_ context.Context, req voice.CancelRunRequest) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.cancels = append(a.cancels, req)
	return nil
}

func (a *p2Agent) SubmitBackgroundReport(_ context.Context, req voice.SubmitBackgroundReportRequest) (voice.SubmitTurnResult, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.submits = append(a.submits, voice.SubmitTurnRequest{TurnID: req.TurnID, InputID: "task:" + req.TaskID, Text: req.Result})
	return voice.SubmitTurnResult{Status: voice.SubmitAccepted, RunID: "run_ws"}, nil
}

func (a *p2Agent) InjectContext(context.Context, voice.ContextNote) error { return nil }

type p2Speech struct {
	mu    sync.Mutex
	audio []byte
}

func (s *p2Speech) PublishResponse(voice.AgentResponseEvent) {}
func (s *p2Speech) CancelResponse(string, string)            {}
func (s *p2Speech) CancelAll(string)                         {}
func (s *p2Speech) ReadAudio(context.Context, core.MediaRef) ([]byte, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.audio) == 0 {
		return []byte("RIFFFAKE"), nil
	}
	return append([]byte(nil), s.audio...), nil
}

type p2ASR struct{}

func (p2ASR) Name() string { return "fake" }
func (p2ASR) Capabilities() voice.ASRCapabilities {
	return voice.ASRCapabilities{MaxAudioMs: 300000}
}
func (p2ASR) Transcribe(_ context.Context, req voice.ASRRequest) (voice.ASRResult, error) {
	if len(req.PCM) == 0 {
		return voice.ASRResult{}, nil
	}
	return voice.ASRResult{Text: "你好世界。", Language: "zh-CN"}, nil
}

func p2LoudFrames(n int) []byte {
	var out []byte
	for f := 0; f < n; f++ {
		frame := make([]byte, 640)
		for i := 0; i < 320; i++ {
			phase := float64(f*320+i) / 16000.0
			v := int16(0.5 * math.Sin(2*math.Pi*440*phase) * 32767)
			binary.LittleEndian.PutUint16(frame[i*2:], uint16(v))
		}
		out = append(out, frame...)
	}
	return out
}

func p2WriteText(t *testing.T, ctx context.Context, c *websocket.Conn, env map[string]any) {
	t.Helper()
	raw, err := json.Marshal(env)
	if err != nil {
		t.Fatal(err)
	}
	if err := c.Write(ctx, websocket.MessageText, raw); err != nil {
		t.Fatalf("write text: %v", err)
	}
}

func p2ReadJSON(t *testing.T, ctx context.Context, c *websocket.Conn) map[string]any {
	t.Helper()
	for {
		typ, data, err := c.Read(ctx)
		if err != nil {
			t.Fatalf("ws read: %v", err)
		}
		if typ != websocket.MessageText {
			continue
		}
		var env map[string]any
		if err := json.Unmarshal(data, &env); err != nil {
			t.Fatalf("bad server json: %v", err)
		}
		return env
	}
}

func p2ReadJSONType(t *testing.T, ctx context.Context, c *websocket.Conn, typ string) map[string]any {
	t.Helper()
	for {
		env := p2ReadJSON(t, ctx, c)
		if env["type"] == typ {
			return env
		}
	}
}

func p2ReadBinary(t *testing.T, ctx context.Context, c *websocket.Conn) []byte {
	t.Helper()
	for {
		typ, data, err := c.Read(ctx)
		if err != nil {
			t.Fatalf("ws read binary: %v", err)
		}
		if typ == websocket.MessageBinary {
			return data
		}
	}
}

func p2SpeechEvent(t *testing.T, taskID, segID, respID string, gen, seq uint64, payload integration.Payload, ts time.Time) integration.Event {
	t.Helper()
	var typ integration.Type
	switch payload.(type) {
	case integration.SpeechTaskCreated:
		typ = integration.TypeSpeechTaskCreated
	case integration.SpeechSegmentCreated:
		typ = integration.TypeSpeechSegmentCreated
	case integration.SpeechSegmentReady:
		typ = integration.TypeSpeechSegmentReady
	case integration.SpeechTaskCompleted:
		typ = integration.TypeSpeechTaskCompleted
	default:
		t.Fatalf("unsupported payload %T", payload)
	}
	ev := integration.Event{Envelope: integration.Envelope{Type: typ, SegmentID: segID}, Payload: payload}
	ev = integration.SpeechEnvelope(ev, taskID, "sess", "run_ws", respID, gen, seq, ts)
	if err := ev.Validate(); err != nil {
		t.Fatalf("bad speech event: %v", err)
	}
	return ev
}

func TestP2VoiceTransportWSMockFlow(t *testing.T) {
	host := newVoiceHost()
	agent := &p2Agent{}
	speech := &p2Speech{}
	vs := &bridgeVoiceSession{
		voiceSessionID: "vs_ws", instanceEpoch: host.instanceEpoch,
		runTurn: map[string]string{}, runResp: map[string]string{},
	}
	tr := newVoiceTransport(vs)
	vs.transport = tr
	cfg := voice.SessionConfig{
		VoiceSessionID: "vs_ws", Workspace: "/tmp/ws", AgentSessionID: "sess",
		Mode: "realtime_voice", InstanceEpoch: host.instanceEpoch,
		// p2LoudFrames 是正弦，只有能量判据会当语音（默认前端是 Silero）。
		Endpointing: voice.EndpointingConfig{
			Vad:     voice.VadEnergy,
			FrameMs: 20, SpeechStartFrames: 3, MinSpeechMs: 200, SilenceMs: 600,
			MaxUtteranceMs: 30000, CooldownMs: 0, PrerollMs: 100,
		},
		SealWindow: 80 * time.Millisecond, ResumeGrace: 5 * time.Second, ASRTimeout: 2 * time.Second,
	}
	rt, err := voice.NewRuntime(cfg, agent, speech, tr, nil, p2ASR{})
	if err != nil {
		t.Fatal(err)
	}
	vs.setRuntime(rt)
	host.addSession(vs)
	t.Cleanup(func() {
		vs.close()
		host.shutdown()
	})
	srv, err := host.ensureServer()
	if err != nil {
		t.Fatal(err)
	}
	ticket, err := host.issueTicket(vs.voiceSessionID)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
	defer cancel()
	c, _, err := websocket.Dial(ctx, "ws://"+srv.addr+"/voice?ticket="+ticket, nil)
	if err != nil {
		t.Fatalf("dial: %v", err)
	}
	defer c.Close(websocket.StatusNormalClosure, "")

	ready := p2ReadJSONType(t, ctx, c, "voice.session.ready")
	if ready["voice_session_id"] != "vs_ws" {
		t.Fatalf("ready = %+v", ready)
	}
	if _, ok := ready["server_sequence"]; !ok {
		t.Fatalf("ready missing server_sequence: %+v", ready)
	}

	// PTT input over WS: text control + binary 20ms frames.
	p2WriteText(t, ctx, c, map[string]any{
		"event_id": "c1", "type": "voice.input.started", "voice_session_id": "vs_ws", "client_sequence": 1,
		"payload": map[string]any{"input_id": "in_ws", "format": map[string]any{"codec": "pcm16", "sample_rate": 16000, "channels": 1, "frame_ms": 20}},
	})
	pcm := p2LoudFrames(12)
	header := make([]byte, voiceInputHeaderLen)
	header[0] = 1
	header[1] = 1
	for i := 0; i < len(pcm); i += 640 {
		frame := append(append([]byte(nil), header...), pcm[i:i+640]...)
		if err := c.Write(ctx, websocket.MessageBinary, frame); err != nil {
			t.Fatalf("write binary: %v", err)
		}
	}
	p2WriteText(t, ctx, c, map[string]any{
		"event_id": "c2", "type": "voice.input.stopped", "voice_session_id": "vs_ws", "client_sequence": 2,
		"payload": map[string]any{"input_id": "in_ws", "reason": "ptt"},
	})
	committed := p2ReadJSONType(t, ctx, c, "voice.turn.committed")
	payload := committed["payload"].(map[string]any)
	if payload["text"] != "你好世界。" {
		t.Fatalf("committed payload = %+v", payload)
	}
	turnID := payload["turn_id"].(string)
	agent.mu.Lock()
	if len(agent.submits) != 1 || agent.submits[0].Text != "你好世界。" {
		t.Fatalf("agent submits = %+v", agent.submits)
	}
	agent.mu.Unlock()

	// Agent response + speech events -> chunk control + binary frame.
	_ = rt.Send(voice.MsgAgentEvent{Event: voice.AgentEvent{
		Kind: voice.AgentResponseStartedEv, TurnID: turnID, RunID: "run_ws", ResponseID: "resp_ws",
	}})
	respStarted := p2ReadJSONType(t, ctx, c, "voice.response.started")
	respPayload := respStarted["payload"].(map[string]any)
	gen := uint64(respPayload["generation"].(float64))
	if gen == 0 {
		t.Fatalf("response generation missing: %+v", respStarted)
	}
	_ = rt.Send(voice.MsgAgentEvent{Event: voice.AgentEvent{
		Kind: voice.AgentResponseCompletedEv, TurnID: turnID, RunID: "run_ws", ResponseID: "resp_ws", Text: "你好世界。", Complete: true,
	}})
	now := time.Now()
	ref, err := core.NewAudioRef(strings.Repeat("d", 64), "audio/wav", int64(len("RIFFFAKE")), 1000, "audio/wav")
	if err != nil {
		t.Fatal(err)
	}
	_ = rt.Send(voice.MsgSpeechEvent{Event: p2SpeechEvent(t, "task_ws", "", "resp_ws", gen, 0, integration.SpeechTaskCreated{ResponseID: "resp_ws", Generation: gen}, now)})
	_ = rt.Send(voice.MsgSpeechEvent{Event: p2SpeechEvent(t, "task_ws", "seg_ws", "resp_ws", gen, 1, integration.SpeechSegmentCreated{SegmentID: "seg_ws", Sequence: 1, Text: "你好世界。", NormalizedText: "你好世界。"}, now)})
	_ = rt.Send(voice.MsgSpeechEvent{Event: p2SpeechEvent(t, "task_ws", "seg_ws", "resp_ws", gen, 1, integration.SpeechSegmentReady{SegmentID: "seg_ws", Sequence: 1, Text: "你好世界。", NormalizedText: "你好世界。", AudioRef: ref, AudioFormat: integration.AudioFormat{Codec: "wav"}, DurationMs: 1000}, now)})
	_ = rt.Send(voice.MsgSpeechEvent{Event: p2SpeechEvent(t, "task_ws", "", "resp_ws", gen, 0, integration.SpeechTaskCompleted{}, now)})

	chunk := p2ReadJSONType(t, ctx, c, "voice.response.chunk")
	cp := chunk["payload"].(map[string]any)
	if cp["chunk_id"] != "seg_ws" || cp["text"] != "你好世界。" {
		t.Fatalf("chunk payload = %+v", cp)
	}
	// The control writer is best-effort priority, so voice.latency (emitted
	// right after EmitAudio succeeds) may arrive before or after the binary
	// frame. Read until both are observed.
	var frame []byte
	var lat map[string]any
	for frame == nil || lat == nil {
		typ, data, err := c.Read(ctx)
		if err != nil {
			t.Fatalf("ws read waiting for binary+latency: %v", err)
		}
		if typ == websocket.MessageBinary {
			frame = data
			continue
		}
		var env map[string]any
		if err := json.Unmarshal(data, &env); err != nil {
			continue
		}
		if env["type"] == "voice.latency" {
			lat = env
		}
	}
	if len(frame) < voiceAudioHeaderLen || frame[0] != 'H' || frame[1] != 'V' {
		t.Fatalf("bad audio frame header: %v", frame)
	}
	if binary.LittleEndian.Uint64(frame[6:14]) != gen {
		t.Fatalf("audio generation = %d, want %d", binary.LittleEndian.Uint64(frame[6:14]), gen)
	}
	if string(frame[voiceAudioHeaderLen:]) != "RIFFFAKE" {
		t.Fatalf("audio payload = %q", frame[voiceAudioHeaderLen:])
	}
	lp := lat["payload"].(map[string]any)
	trace, _ := lp["latency"].(map[string]any)
	if trace == nil || trace["status"] != "first_audio" {
		t.Fatalf("latency payload = %+v", lat)
	}
	stages, _ := trace["stages"].([]any)
	if len(stages) == 0 {
		t.Fatalf("latency stages missing: %+v", trace)
	}

	// Playback confirmations -> response ended.
	p2WriteText(t, ctx, c, map[string]any{
		"event_id": "c3", "type": "voice.playback.started", "voice_session_id": "vs_ws", "client_sequence": 3,
		"payload": map[string]any{"response_id": "resp_ws", "generation": gen, "chunk_id": "seg_ws", "chunk_seq": 1, "playback_epoch": 1},
	})
	p2WriteText(t, ctx, c, map[string]any{
		"event_id": "c4", "type": "voice.playback.completed", "voice_session_id": "vs_ws", "client_sequence": 4,
		"payload": map[string]any{"response_id": "resp_ws", "generation": gen, "chunk_id": "seg_ws", "chunk_seq": 1, "played_duration_ms": 1000, "audio_position_ms": 1000, "playback_epoch": 1},
	})
	ended := p2ReadJSONType(t, ctx, c, "voice.response.ended")
	ep := ended["payload"].(map[string]any)
	if ep["reason"] != "completed" {
		t.Fatalf("ended payload = %+v", ep)
	}

	// Ticket is single-use.
	if _, _, err := websocket.Dial(ctx, "ws://"+srv.addr+"/voice?ticket="+ticket, nil); err == nil {
		t.Fatal("reused ticket must be rejected")
	}

	// Resume after disconnect: reconnect with a fresh ticket and replay/resync.
	lastSeq := int64(ended["server_sequence"].(float64))
	_ = c.Close(websocket.StatusNormalClosure, "")
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		snap, _ := rt.Snapshot(context.Background())
		if snap != nil && snap.Status == voice.SessionSuspended {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	ticket2, err := host.issueTicket(vs.voiceSessionID)
	if err != nil {
		t.Fatal(err)
	}
	c2, _, err := websocket.Dial(ctx, "ws://"+srv.addr+"/voice?ticket="+ticket2, nil)
	if err != nil {
		t.Fatalf("redial: %v", err)
	}
	defer c2.Close(websocket.StatusNormalClosure, "")
	_ = p2ReadJSONType(t, ctx, c2, "voice.session.ready")
	p2WriteText(t, ctx, c2, map[string]any{
		"event_id": "c5", "type": "voice.session.resume", "voice_session_id": "vs_ws", "client_sequence": 5,
		"payload": map[string]any{
			"last_server_sequence": lastSeq, "current_generation": gen,
			"active_response_id": "", "playback_epoch": 1,
			"confirmed_position_ms": 1000, "confirmed_chunk_seq": 1,
			"instance_epoch": host.instanceEpoch,
		},
	})
	resumed := p2ReadJSONType(t, ctx, c2, "voice.session.resumed")
	if resumed["payload"].(map[string]any)["last_server_sequence"].(float64) != float64(lastSeq) {
		t.Fatalf("resumed = %+v", resumed)
	}
	// Wrong instance epoch -> resync_required(server_restart).
	p2WriteText(t, ctx, c2, map[string]any{
		"event_id": "c6", "type": "voice.session.resume", "voice_session_id": "vs_ws", "client_sequence": 6,
		"payload": map[string]any{
			"last_server_sequence": lastSeq, "current_generation": gen,
			"instance_epoch": host.instanceEpoch + 1,
		},
	})
	resync := p2ReadJSONType(t, ctx, c2, "voice.session.resync_required")
	if resync["payload"].(map[string]any)["reason"] != "server_restart" {
		t.Fatalf("resync = %+v", resync)
	}
}

func TestP2VoiceSessionCreateTicketAndClose(t *testing.T) {
	m, buf := testManager(t)
	writeVoiceSettings(t, `{"voice":{"mode":"realtime_voice","barge_in":false,"endpointing":{"silence_ms":500,"min_speech_ms":180},"asr":{"provider":"fake","model":"fake-asr"},"speech":{"provider":"fake","model":"fake-tts","voice_id":"Cherry","storage_format":"wav"}}}`)
	ws := t.TempDir()
	if _, err := m.create(ws, "s-voice", ""); err != nil {
		t.Fatal(err)
	}
	m.dispatch(command{Id: 41, Type: CmdVoiceSessionCreate, Payload: map[string]any{"workspace": ws, "session_id": "s-voice"}})
	resp := waitCommandResponse(t, buf, 41)
	if resp["ok"] != true {
		t.Fatalf("voice_session_create failed: %+v; lines=%v", resp, readAllLines(buf))
	}
	data := resp["data"].(map[string]any)
	wsURL, _ := data["ws_url"].(string)
	ticket, _ := data["ticket"].(string)
	vsID, _ := data["voice_session_id"].(string)
	if wsURL == "" || ticket == "" || vsID == "" {
		t.Fatalf("create response missing fields: %+v", data)
	}
	if data["barge_in"] != false {
		t.Fatalf("P2 barge_in must be false: %+v", data)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	c, _, err := websocket.Dial(ctx, wsURL+"?ticket="+ticket, nil)
	if err != nil {
		t.Fatalf("dial: %v", err)
	}
	defer c.Close(websocket.StatusNormalClosure, "")
	ready := p2ReadJSONType(t, ctx, c, "voice.session.ready")
	if ready["voice_session_id"] != vsID {
		t.Fatalf("ready = %+v", ready)
	}

	m.dispatch(command{Id: 42, Type: CmdVoiceSessionStatus, Payload: map[string]any{"workspace": ws, "session_id": "s-voice"}})
	st := waitCommandResponse(t, buf, 42)
	if st["ok"] != true || st["data"].(map[string]any)["active"] != true {
		t.Fatalf("status = %+v", st)
	}

	m.dispatch(command{Id: 43, Type: CmdVoiceSessionClose, Payload: map[string]any{"workspace": ws, "session_id": "s-voice"}})
	closed := waitCommandResponse(t, buf, 43)
	if closed["ok"] != true || closed["data"].(map[string]any)["closed"] != true {
		t.Fatalf("close = %+v", closed)
	}
	// Ensure persisted Voice JSONL exists (append-only milestone).
	root := homeCfgPath("voice")
	if _, err := os.Stat(root); err != nil {
		t.Fatalf("voice store root missing: %v", err)
	}
}

func waitCommandResponse(t *testing.T, buf *syncBuf, id int) map[string]any {
	t.Helper()
	deadline := time.Now().Add(4 * time.Second)
	for time.Now().Before(deadline) {
		for _, line := range readAllLines(buf) {
			if line["event_type"] == "command_response" && int(numFromAny(line["id"])) == id {
				return line
			}
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("timeout waiting command_response id=%d; lines=%v", id, eventTypesOf(readAllLines(buf)))
	return nil
}

func TestP2VoiceCleanupDryRunAndConfirm(t *testing.T) {
	m, buf := testManager(t)
	root := voiceBaseDir()
	jsonl := filepath.Join(voiceWorkspaceDir("/tmp/ws1"), "vs1.jsonl")
	audio := filepath.Join(voiceSpeechDir("/tmp/ws1"), "s1", "ab", "abc.wav")
	for _, p := range []string{jsonl, audio} {
		if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(jsonl, []byte(strings.Repeat("j", 100)), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(audio, []byte(strings.Repeat("a", 200)), 0o600); err != nil {
		t.Fatal(err)
	}
	m.dispatch(command{Id: 9501, Type: CmdVoiceCleanup, Payload: map[string]any{"all": true}})
	var dry map[string]any
	for _, line := range readAllLines(buf) {
		if line["event_type"] == "command_response" && line["id"] == float64(9501) {
			dry = line
		}
	}
	if dry == nil || dry["ok"] != true {
		t.Fatalf("cleanup dry-run failed: %v", dry)
	}
	d := dry["data"].(map[string]any)
	if d["bytes_to_free"].(float64) < 300 || d["files"].(float64) < 2 {
		t.Fatalf("dry-run bytes/files = %v", d)
	}
	if _, err := os.Stat(audio); err != nil {
		t.Fatalf("dry-run must not delete audio: %v", err)
	}
	m.dispatch(command{Id: 9502, Type: CmdVoiceCleanup, Payload: map[string]any{"audio_only": true, "confirm": true}})
	if _, err := os.Stat(audio); !os.IsNotExist(err) {
		t.Fatalf("audio_only confirm should delete audio: %v", err)
	}
	if _, err := os.Stat(jsonl); err != nil {
		t.Fatalf("audio_only must keep ledger jsonl: %v", err)
	}
	m.dispatch(command{Id: 9503, Type: CmdVoiceCleanup, Payload: map[string]any{"all": true, "confirm": true}})
	if _, err := os.Stat(jsonl); !os.IsNotExist(err) {
		t.Fatalf("all confirm should delete ledger jsonl: %v", err)
	}
	if _, err := os.Stat(root); err == nil {
		// root may remain as an empty directory; it must contain no files.
		bytes, files := voiceDirUsage(root)
		if files != 0 || bytes != 0 {
			t.Fatalf("cleanup left files: bytes=%d files=%d", bytes, files)
		}
	}
}

func TestP2RealtimeSuppressesSpeechVoiceEventFanout(t *testing.T) {
	agent := &p2Agent{}
	speech := &p2Speech{}
	vs := &bridgeVoiceSession{
		voiceSessionID: "vs_fanout", instanceEpoch: 1,
		runTurn: map[string]string{}, runResp: map[string]string{},
	}
	tr := newVoiceTransport(vs)
	vs.transport = tr
	cfg := voice.SessionConfig{VoiceSessionID: "vs_fanout", Workspace: "/tmp/ws", AgentSessionID: "sess", Mode: "realtime_voice", InstanceEpoch: 1}
	rt, err := voice.NewRuntime(cfg, agent, speech, tr, nil, p2ASR{})
	if err != nil {
		t.Fatal(err)
	}
	vs.setRuntime(rt)
	t.Cleanup(func() { vs.close(); tr.close() })
	var buf syncBuf
	bs := &bridgeSession{id: "sess", workspace: "/tmp/ws", out: newOut(&buf), voice: vs, ctx: context.Background()}
	bs.emitSpeechEvent(integration.Event{
		Envelope: integration.Envelope{Type: integration.TypeSpeechTaskCreated, ResponseID: "r1"},
		Payload:  integration.SpeechTaskCreated{ResponseID: "r1", Generation: 1},
	})
	time.Sleep(30 * time.Millisecond)
	if strings.Contains(buf.String(), `"kind":"speech"`) {
		t.Fatalf("realtime_voice must not fan out playable speech voice_event: %s", buf.String())
	}
}

func TestP2VoiceAgentBridgeSubmitWakesRun(t *testing.T) {
	m, buf := testManager(t)
	ws := t.TempDir()
	bs, err := m.create(ws, "s-wake", "")
	if err != nil {
		t.Fatal(err)
	}
	b := &voiceAgentBridge{bs: bs}
	res, err := b.SubmitTurn(context.Background(), voice.SubmitTurnRequest{
		TurnID: "t-wake", InputID: "in-wake", Text: "你好", Timestamp: time.Now(),
	})
	if err != nil || res.Status != voice.SubmitAccepted {
		t.Fatalf("SubmitTurn = %+v err=%v", res, err)
	}
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		for _, line := range readAllLines(buf) {
			if line["event_type"] == string(events.AgentStartType) {
				return
			}
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("voice SubmitTurn did not wake runLoop (no agent_start); events=%v", eventTypesOf(readAllLines(buf)))
}

func TestP2ObserveVoiceErrorPathDoesNotReenterEmit(t *testing.T) {
	agent := &p2Agent{}
	speech := &p2Speech{}
	bs := &bridgeSession{id: "sess", workspace: "/tmp/ws", out: newOut(io.Discard), ctx: context.Background()}
	vs := &bridgeVoiceSession{
		voiceSessionID: "vs_deadlock", instanceEpoch: 1, agentSession: bs,
		runTurn: map[string]string{}, runResp: map[string]string{},
	}
	tr := newVoiceTransport(vs)
	vs.transport = tr
	cfg := voice.SessionConfig{
		VoiceSessionID: "vs_deadlock", Workspace: "/tmp/ws", AgentSessionID: "sess",
		Mode: "realtime_voice", InstanceEpoch: 1,
	}
	rt, err := voice.NewRuntime(cfg, agent, speech, tr, nil, p2ASR{})
	if err != nil {
		t.Fatal(err)
	}
	vs.setRuntime(rt)
	bs.voice = vs
	// Close the actor so rt.Send returns ErrSessionClosed, exercising the
	// observeVoice → emitVoiceError path while bs.emit holds dispatchMu.
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	_ = rt.Close(ctx)
	cancel()
	t.Cleanup(func() { tr.close() })

	done := make(chan struct{})
	go func() {
		bs.emit(&events.AgentStart{
			RunId: "r1", TurnId: "t1", EventType: events.AgentStartType, Timestamp: time.Now(),
		})
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("bs.emit deadlocked on observeVoice error path")
	}
	// Give the coalesced async error emit a chance to run and verify it returns.
	time.Sleep(30 * time.Millisecond)
}

func TestP2VoiceEventKindMapping(t *testing.T) {
	if got := voiceEventKindFor("voice.session.ready"); got != events.VoiceEventKindSession {
		t.Fatalf("session kind = %s", got)
	}
	if got := voiceEventKindFor("voice.response.chunk"); got != events.VoiceEventKindChunk {
		t.Fatalf("chunk kind = %s", got)
	}
	if got := voiceEventKindFor("voice.response.interrupted"); got != events.VoiceEventKindResponse {
		t.Fatalf("response kind = %s", got)
	}
	if got := voiceEventKindFor("voice.latency"); got != events.VoiceEventKindResponse {
		t.Fatalf("latency kind = %s", got)
	}
	if got := voiceEventKindFor("voice.error"); got != events.VoiceEventKindError {
		t.Fatalf("error kind = %s", got)
	}
}

func TestP2ObserveVoiceMapping(t *testing.T) {
	agent := &p2Agent{}
	speech := &p2Speech{}
	vs := &bridgeVoiceSession{
		voiceSessionID: "vs_map", instanceEpoch: 1,
		runTurn: map[string]string{}, runResp: map[string]string{},
	}
	tr := newVoiceTransport(vs)
	vs.transport = tr
	cfg := voice.SessionConfig{
		VoiceSessionID: "vs_map", Workspace: "/tmp/ws", AgentSessionID: "sess",
		Mode: "realtime_voice", InstanceEpoch: 1,
		// p2LoudFrames 是正弦，只有能量判据会当语音（默认前端是 Silero）。
		Endpointing: voice.EndpointingConfig{
			Vad:     voice.VadEnergy,
			FrameMs: 20, SpeechStartFrames: 3, MinSpeechMs: 200, SilenceMs: 600,
			MaxUtteranceMs: 30000, CooldownMs: 0, PrerollMs: 100,
		},
		ASRTimeout: 2 * time.Second,
	}
	rt, err := voice.NewRuntime(cfg, agent, speech, tr, nil, p2ASR{})
	if err != nil {
		t.Fatal(err)
	}
	vs.setRuntime(rt)
	t.Cleanup(func() { vs.close() })
	bs := &bridgeSession{id: "sess", voice: vs}

	// Drive a voice turn to Processing through the actor.
	_ = rt.Send(voice.MsgInputStarted{InputID: "in_map", Format: voice.AudioFormat{Codec: "pcm16", SampleRate: 16000, Channels: 1, FrameMs: 20}})
	pcm := p2LoudFrames(12)
	for i := 0; i < len(pcm); i += 640 {
		_ = rt.Send(voice.MsgAudioFrame{InputID: "in_map", Data: pcm[i : i+640]})
	}
	_ = rt.Send(voice.MsgInputStopped{InputID: "in_map", Reason: "ptt"})
	var turnID, inputID string
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		snap, _ := rt.Snapshot(context.Background())
		for _, tn := range snap.Turns {
			if tn.InputID == "in_map" && tn.Status == voice.TurnProcessing {
				turnID, inputID = tn.ID, tn.InputID
			}
		}
		if turnID != "" {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	if turnID == "" {
		t.Fatal("turn did not reach processing")
	}
	now := time.Now()
	bs.observeVoice(&events.AgentStart{
		RunId: "run_map", TurnId: turnID, InputIds: []string{inputID},
		Timestamp: now, EventType: events.AgentStartType,
	})
	bs.observeVoice(&events.LLMStart{
		RunId: "run_map", ResponseId: "resp_map", RequestId: "req_map", Model: "m",
		Timestamp: now, EventType: events.LLMStartType,
	})
	bs.observeVoice(&events.ContentChunk{
		RunId: "run_map", ResponseId: "resp_map", RequestId: "req_map", Sequence: 1,
		Content: "你好，语音。", Timestamp: now, EventType: events.ContentChunkType,
	})
	bs.observeVoice(&events.LLMEnd{
		RunId: "run_map", ResponseId: "resp_map", RequestId: "req_map", Model: "m",
		Content: "你好，语音。", FinishReason: core.FinishReasonStop,
		Timestamp: now, EventType: events.LLMEndType,
	})
	deadline = time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		snap, _ := rt.Snapshot(context.Background())
		if lr := snap.Ledger.Response("resp_map"); lr != nil && lr.GeneratedText == "你好，语音。" {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatal("observeVoice did not map LLM events into voice response ledger")
}
func TestP2VoiceSpeechBridgeFeedsSpeechRuntime(t *testing.T) {
	store, err := speech.NewLocalAudioStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	var mu sync.Mutex
	var events []integration.Event
	rt, err := speech.NewRuntime(speech.RuntimeConfig{
		AgentSessionID: "sess",
		Workspace:      "/tmp/ws",
		Voice:          speech.VoiceSpec{Provider: "fake", Model: "fake-tts", VoiceID: "Cherry", Format: "wav"},
		Policy: speech.SpeechPolicy{
			Enabled: true, Streaming: false, FirstSegmentLength: 8, MaxSegmentLength: 40,
			MinSegmentLength: 2, MaxWaitDuration: 50 * time.Millisecond, MaxConcurrent: 2,
			RetryCount: 0, AllowPartialOutput: true, FailurePolicy: speech.FailureBestEffortSkip,
			FirstAudioTimeout: 5 * time.Second, StreamStallTimeout: 5 * time.Second, SegmentTimeout: 10 * time.Second,
		},
		Provider: tts.NewFakeProvider(tts.FakeConfig{Name: "fake"}),
		Store:    store,
		Sink: func(ev integration.Event) {
			mu.Lock()
			events = append(events, ev)
			mu.Unlock()
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		_ = rt.Close(ctx)
	})
	bs := &bridgeSession{id: "sess", speech: newSpeechSession(rt)}
	bridge := &voiceSpeechBridge{bs: bs}
	now := time.Now()
	bridge.PublishResponse(voice.AgentResponseEvent{
		Type: voice.AgentResponseStarted, SessionID: "sess", RunID: "run1", ResponseID: "resp1", Generation: 1, Timestamp: now,
	})
	bridge.PublishResponse(voice.AgentResponseEvent{
		Type: voice.AgentResponseContentDelta, SessionID: "sess", RunID: "run1", ResponseID: "resp1", Generation: 1, Sequence: 1, Content: "你好世界。", Timestamp: now,
	})
	bridge.PublishResponse(voice.AgentResponseEvent{
		Type: voice.AgentResponseContentCompleted, SessionID: "sess", RunID: "run1", ResponseID: "resp1", Generation: 1, Content: "你好世界。", Timestamp: now,
	})
	bridge.PublishResponse(voice.AgentResponseEvent{
		Type: voice.AgentResponseCompleted, SessionID: "sess", RunID: "run1", ResponseID: "resp1", Generation: 1, Content: "你好世界。", Timestamp: now,
	})
	deadline := time.Now().Add(3 * time.Second)
	var ready, completed bool
	for time.Now().Before(deadline) {
		mu.Lock()
		for _, ev := range events {
			if ev.Type == integration.TypeSpeechSegmentReady && ev.ResponseID == "resp1" {
				ready = true
			}
			if ev.Type == integration.TypeSpeechTaskCompleted && ev.ResponseID == "resp1" {
				completed = true
			}
		}
		mu.Unlock()
		if ready && completed {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	mu.Lock()
	types := make([]string, len(events))
	for i, ev := range events {
		types[i] = string(ev.Type) + ":" + ev.ResponseID
	}
	mu.Unlock()
	t.Fatalf("speech runtime did not emit ready/completed: ready=%v completed=%v events=%v", ready, completed, types)
}
func TestP2VoiceSessionRequiresRealtimeMode(t *testing.T) {
	m, buf := testManager(t)
	ws := t.TempDir()
	bs, err := m.create(ws, "s-voice-off", "")
	if err != nil {
		t.Fatal(err)
	}
	m.dispatch(command{Id: 51, Type: CmdVoiceSessionCreate, Payload: map[string]any{"workspace": ws, "session_id": "s-voice-off"}})
	resp := waitCommandResponse(t, buf, 51)
	if resp["ok"] == true || resp["code"] != "voice_not_enabled" {
		t.Fatalf("expected voice_not_enabled, got %+v", resp)
	}
	if bs.currentVoice() != nil {
		t.Fatal("text_only must not attach a voice runtime")
	}
	if m.voiceHostIfAny() != nil {
		t.Fatal("text_only must not lazily create the voice host/WS server")
	}
}
