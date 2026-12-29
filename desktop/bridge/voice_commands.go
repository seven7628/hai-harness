package main

// 实时语音控制命令（P2 realtime_voice）：
//   voice_session_create / close / status / resume_ticket / voice_state_get
// 控制面走既有 stdin NDJSON；音频/实时控制走本地回环 WS（ticket 一次性）。
// 默认 text_only 不创建任何对象；只有显式 voice_session_create 才装配 Voice runtime。

import (
	"context"
	"encoding/json"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"time"

	"github.com/seven7628/hai-harness/session"
	"github.com/seven7628/hai-harness/voice"
)

func (m *manager) dispatchVoice(c command) bool {
	switch c.Type {
	case CmdVoiceSessionCreate:
		m.voiceSessionCreateCmd(c)
	case CmdVoiceSessionClose:
		m.voiceSessionCloseCmd(c)
	case CmdVoiceSessionStatus:
		m.voiceSessionStatusCmd(c)
	case CmdVoiceSessionResumeTicket:
		m.voiceSessionResumeTicketCmd(c)
	case CmdVoiceStateGet:
		m.voiceStateGetCmd(c)
	case CmdVoiceCleanup:
		m.voiceCleanupCmd(c)
	default:
		return false
	}
	return true
}

// voiceGlobalRequest：实时语音是否走全局语音智能体（不绑工作区）。
// 显式 {global:true} 或 session_id=voice.global；其余仍按 workspace+session_id 绑定项目会话。
func voiceGlobalRequest(p map[string]any) bool {
	if g, ok := p["global"].(bool); ok && g {
		return true
	}
	return str(p, "session_id") == voiceGlobalSessionID
}

// voiceStoreRootFor 实时语音 JSONL/锁目录：全局语音固定在 voice/global，项目按 workspaceKey。
func voiceStoreRootFor(wsPath string) string {
	if isVoiceAgentHomePath(wsPath) {
		return filepath.Join(voiceBaseDir(), "global")
	}
	return filepath.Join(voiceBaseDir(), workspaceKey(wsPath))
}

// voiceResolveSession 统一解析语音命令的目标会话：
// 全局请求 → 固定全局语音会话（create=true 时懒装配）；否则按 workspace+session_id 查 m.get。
func (m *manager) voiceResolveSession(p map[string]any, create bool) (*bridgeSession, string, string, error) {
	if voiceGlobalRequest(p) {
		var bs *bridgeSession
		if create {
			var err error
			bs, err = m.globalVoiceSession()
			if err != nil {
				return nil, "", "", err
			}
		} else {
			bs = m.globalVoiceSessionIfExists()
		}
		if bs == nil {
			return nil, voiceAgentHome(), voiceGlobalSessionID, nil
		}
		return bs, bs.workspace, bs.id, nil
	}
	ws := str(p, "workspace")
	sid := str(p, "session_id")
	if ws == "" || sid == "" {
		return nil, ws, sid, fmt.Errorf("缺少 workspace/session_id")
	}
	bs := m.get(ws, sid)
	if bs == nil {
		return nil, ws, sid, fmt.Errorf("会话不存在")
	}
	return bs, ws, sid, nil
}

func (m *manager) voiceSessionCreateCmd(c command) {
	ws := str(c.Payload, "workspace")
	sid := str(c.Payload, "session_id")
	global := voiceGlobalRequest(c.Payload)
	var bs *bridgeSession
	if global {
		var err error
		bs, err = m.globalVoiceSession()
		if err != nil {
			m.respCode(c, false, "voice_session_create: "+err.Error(), "voice_session_create_failed", nil)
			return
		}
		ws, sid = bs.workspace, bs.id
	} else {
		if ws == "" || sid == "" {
			m.respCode(c, false, "voice_session_create: 缺少 workspace/session_id", "voice_config_invalid", nil)
			return
		}
		bs = m.get(ws, sid)
		if bs == nil {
			m.respCode(c, false, "voice_session_create: 会话不存在", "session_not_found", nil)
			return
		}
	}
	settings, err := m.speechHostState().snapshotSettings()
	if err != nil {
		m.respCode(c, false, err.Error(), "speech_config_invalid", nil)
		return
	}
	if settings.Mode != SpeechModeRealtimeVoice {
		m.respCode(c, false, "实时语音未启用（settings.json voice.mode 需为 realtime_voice）", "voice_not_enabled", nil)
		return
	}
	host := m.voiceHostState()
	if existing := bs.currentVoice(); existing != nil {
		if !existing.closed.Load() && !voiceSessionTerminal(existing) {
			m.respondVoiceSessionTicket(c, host, existing)
			return
		}
		bs.voiceMu.Lock()
		if bs.voice == existing {
			bs.voice = nil
		}
		bs.voiceMu.Unlock()
		host.removeSession(existing.voiceSessionID)
		existing.close()
	}
	// Ensure the Speech runtime exists (normally attached at session creation).
	if bs.speech == nil || bs.speech.closed.Load() {
		wsRT := bs.runtime
		if wsRT == nil {
			wsRT = m.runtime(ws)
		}
		m.attachSpeech(bs, wsRT, sessionOpts{})
	}
	if bs.speech == nil || bs.speech.closed.Load() {
		m.respCode(c, false, "语音播报运行时未装配（请检查 voice 配置）", "speech_config_invalid", nil)
		return
	}
	if _, _, _, err := m.speechHostState().ensureDepsFor(bs.workspace, bs.id); err != nil {
		m.respCode(c, false, err.Error(), "speech_config_invalid", nil)
		return
	}
	asrProvider, err := newASRProvider(settings, m.speechHostState().apiKeySnapshot())
	if err != nil {
		m.respCode(c, false, err.Error(), "voice_config_invalid", nil)
		return
	}
	srv, err := host.ensureServer()
	if err != nil {
		m.respCode(c, false, "voice_session_create: "+err.Error(), "voice_server_error", nil)
		return
	}
	root := voiceStoreRootFor(ws)
	store, err := voice.NewFileStore(root)
	if err != nil {
		m.respCode(c, false, "voice_session_create: "+err.Error(), "voice_store_error", nil)
		return
	}
	vsID := "vs_" + shortRandomToken()
	vs := &bridgeVoiceSession{
		voiceSessionID: vsID, instanceEpoch: host.instanceEpoch, agentSession: bs,
		runTurn: map[string]string{}, runResp: map[string]string{},
	}
	var persistDrop atomic.Bool
	tr := newVoiceTransport(vs)
	vs.transport = tr
	endpointing := settings.Endpointing
	if endpointing.FrameMs == 0 {
		endpointing = voice.EndpointingConfig{}.Normalize()
	}
	cfg := voice.SessionConfig{
		VoiceSessionID: vsID,
		Workspace:      ws,
		AgentSessionID: sid,
		Mode:           SpeechModeRealtimeVoice,
		BargeIn:        settings.BargeIn,    // 播报期可被打断（默认关键字）
		BargeInVAD:     settings.BargeInVAD, // VAD 自动打断（opt-in；还要客户端声明 AEC）
		Endpointing:    endpointing,
		InstanceEpoch:  host.instanceEpoch,
		SealWindow:     500 * time.Millisecond,
		ResumeGrace:    45 * time.Second,
		ASRTimeout:     30 * time.Second,
		// 说话过程中的增量转写（边说话边出字）：600ms 一次、至少 300ms 音频才重转。
		// 只影响回显；最终文本仍由整段 ASR 给出（本地 mlx_audio RTF≈0.55，600ms 够它跑完一发）。
		PartialASRInterval: 600 * time.Millisecond,
		// 首包最小音频 200ms（原 300ms）：短句在端点前就能拿到一句 partial，
		// 语义端点/投机终稿才有文本可用（本地 mlx 同一发仍受 interval 节流）。
		PartialASRMinAudio: 200 * time.Millisecond,
		// 结果侧流式（P4）：provider 协商通过（mlx_audio 支持，aliyun/fake 不支持）时，
		// 这一发改成 stream=true 逐 token 回调累计文本 —— 首个字比整段响应早（本机实测
		// 6.7s 音频 130ms vs 285ms）；不支持的 provider 自动留在上面的伪流式。
		PartialASRStreaming: true,
		// 真流式（live-input /v1/realtime）：provider 配了 realtime_model 时，说话中的
		// 回显改走模型级增量解码（append-only，确认过的字不再变）；协商不成立自动留在
		// 上面的伪流式/结果侧流式。
		RealtimeASR: true,
		// 语义端点（P2）：增量转写文本说完就提前收（强句末 180ms / 语气词 280ms）、
		// 没说完多等（600ms）。
		SemanticEndpoint:   true,
		SemanticCompleteMs: 280,
		SemanticStrongMs:   180,
		SemanticContinueMs: 600,
		// 投机终稿：语义提示说完了、静音满 120ms 就先跑整段 ASR，端点内容未变直接复用。
		SpeculativeASR:        true,
		SpeculativeASRProbeMs: 120,
		// 归属门（C）：默认只开回声过滤（settings.voice.gate 可覆盖）。
		Gate: voice.GateConfig{
			Echo: settings.Gate.Echo, LowConfidence: settings.Gate.LowConfidence,
			BackchannelIdle: settings.Gate.BackchannelIdle, Ambient: settings.Gate.Ambient,
		},
		MaxInFlightChunks: 4,
		// 投递额度/播放看门狗的时限：客户端收到 chunk 帧立刻回 chunk_ack、开始出声
		// 立刻回 playback.started，正常都在毫秒级；8s 没任何进展就是客户端丢帧/卡住，
		// 判该响应超时并推进到下一条排队响应（默认 15s 太长，用户体感就是「卡住」）。
		DeliveryCreditTimeout: 8 * time.Second,
		Mock:                  speechProvidersAreMock(settings),
		Persistence:           true,
		OnPersistError: func(code, message string) {
			fmt.Fprintf(os.Stderr, "voice persist error: %s: %s\n", code, message)
			// 持久化持续失败（磁盘满等）时每记录一次就会触发；合并为至多一条在途诊断，
			// 避免背压期间堆出成百上千个 goroutine / voice_event。
			if !persistDrop.CompareAndSwap(false, true) {
				return
			}
			go func() {
				defer persistDrop.Store(false)
				bs.emitVoiceError(code, message)
			}()
		},
	}
	rt, err := voice.NewRuntime(cfg, &voiceAgentBridge{bs: bs, vs: vs}, &voiceSpeechBridge{bs: bs}, tr, store, asrProvider)
	if err != nil {
		tr.close()
		m.respCode(c, false, "voice_session_create: "+err.Error(), "voice_config_invalid", nil)
		return
	}
	vs.setRuntime(rt)
	bs.voiceMu.Lock()
	bs.voice = vs
	bs.voiceMu.Unlock()
	host.addSession(vs)

	ticket, err := host.issueTicket(vsID)
	if err != nil {
		vs.close()
		bs.voiceMu.Lock()
		if bs.voice == vs {
			bs.voice = nil
		}
		bs.voiceMu.Unlock()
		host.removeSession(vsID)
		m.respCode(c, false, "voice_session_create: "+err.Error(), "voice_server_error", nil)
		return
	}
	m.resp(c, true, "", map[string]any{
		"voice_session_id": vsID,
		"agent_session_id": sid,
		"ws_url":           "ws://" + srv.addr + "/voice",
		"ticket":           ticket,
		"expires_in":       int(voiceTicketTTL / time.Second),
		"expires_at":       time.Now().Add(voiceTicketTTL).UTC().Format(time.RFC3339),
		"instance_epoch":   host.instanceEpoch,
		"mode":             settings.Mode,
		"barge_in":         settings.BargeIn,
		"endpointing":      endpointingPayload(endpointing),
		"features":         voiceFeaturesPayload(endpointing, speechProvidersAreMock(settings), settings.BargeIn),
		"audio": map[string]any{
			"input":  map[string]any{"codec": "pcm16", "sample_rate": 16000, "channels": 1, "frame_ms": 20},
			"output": map[string]any{"codec": "pcm16", "sample_rate": 24000, "channels": 1, "frame_ms": 20},
		},
	})
}

func voiceFeaturesPayload(ep voice.EndpointingConfig, mock, bargeIn bool) map[string]any {
	return map[string]any{
		"barge_in": bargeIn, "endpointing": true, "delivery_only": false, "mock": mock,
		"endpointing_config": endpointingPayload(ep),
	}
}

func speechProvidersAreMock(s speechSettings) bool {
	tts := normalizeSpeechProviderName(s.Provider)
	asr := normalizeSpeechProviderName(s.ASRProvider)
	return (tts == "" || tts == "fake") && (asr == "" || asr == "fake")
}

func (m *manager) respondVoiceSessionTicket(c command, host *voiceHost, vs *bridgeVoiceSession) {
	srv, err := host.ensureServer()
	if err != nil {
		m.respCode(c, false, err.Error(), "voice_server_error", nil)
		return
	}
	ticket, err := host.issueTicket(vs.voiceSessionID)
	if err != nil {
		m.respCode(c, false, err.Error(), "voice_server_error", nil)
		return
	}
	settings, _ := m.speechHostState().snapshotSettings()
	endpointing := settings.Endpointing
	if endpointing.FrameMs == 0 {
		endpointing = voice.EndpointingConfig{}.Normalize()
	}
	agentSID := ""
	if vs.agentSession != nil {
		agentSID = vs.agentSession.id
	}
	m.resp(c, true, "", map[string]any{
		"voice_session_id": vs.voiceSessionID,
		"agent_session_id": agentSID,
		"ws_url":           "ws://" + srv.addr + "/voice",
		"ticket":           ticket,
		"expires_in":       int(voiceTicketTTL / time.Second),
		"expires_at":       time.Now().Add(voiceTicketTTL).UTC().Format(time.RFC3339),
		"instance_epoch":   vs.instanceEpoch,
		"mode":             SpeechModeRealtimeVoice,
		"barge_in":         settings.BargeIn,
		"endpointing":      endpointingPayload(endpointing),
		"features":         voiceFeaturesPayload(endpointing, speechProvidersAreMock(settings), settings.BargeIn),
		"connected":        vs.transport != nil && vs.transport.connected(),
	})
	// 点击说话建会话时后台预热本机模型（冷却内 no-op；pet 启动时 speech_config_get 已热过）。
	m.speechHostState().warmLocalSpeech()
}

func (m *manager) voiceSessionCloseCmd(c command) {
	ws := str(c.Payload, "workspace")
	sid := str(c.Payload, "session_id")
	vsID := str(c.Payload, "voice_session_id")
	var vs *bridgeVoiceSession
	var bs *bridgeSession
	if voiceGlobalRequest(c.Payload) {
		bs = m.globalVoiceSessionIfExists()
		if bs != nil {
			vs = bs.currentVoice()
		}
	} else if ws != "" && sid != "" {
		bs = m.get(ws, sid)
		if bs != nil {
			vs = bs.currentVoice()
		}
	}
	if vs == nil && vsID != "" {
		if host := m.voiceHostIfAny(); host != nil {
			vs = host.getSession(vsID)
		}
	}
	if vs == nil {
		m.resp(c, true, "", map[string]any{"closed": false})
		return
	}
	if bs != nil {
		bs.voiceMu.Lock()
		if bs.voice == vs {
			bs.voice = nil
		}
		bs.voiceMu.Unlock()
	}
	if host := m.voiceHostIfAny(); host != nil {
		host.removeSession(vs.voiceSessionID)
	}
	vs.close()
	m.resp(c, true, "", map[string]any{"closed": true, "voice_session_id": vs.voiceSessionID})
}

func (m *manager) voiceSessionStatusCmd(c command) {
	bs, _, _, _ := m.voiceResolveSession(c.Payload, false)
	var vs *bridgeVoiceSession
	if bs != nil {
		vs = bs.currentVoice()
	}
	if vs == nil {
		m.resp(c, true, "", map[string]any{"active": false})
		return
	}
	rt := vs.runtime()
	if rt == nil {
		m.respCode(c, false, "语音运行时不可用", "voice_state_error", nil)
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	snap, err := rt.Snapshot(ctx)
	if err != nil {
		m.respCode(c, false, err.Error(), "voice_state_error", nil)
		return
	}
	m.resp(c, true, "", map[string]any{
		"active":           true,
		"voice_session_id": vs.voiceSessionID,
		"connected":        vs.transport != nil && vs.transport.connected(),
		"instance_epoch":   vs.instanceEpoch,
		"snapshot":         snap,
	})
}

func (m *manager) voiceSessionResumeTicketCmd(c command) {
	ws := str(c.Payload, "workspace")
	sid := str(c.Payload, "session_id")
	vsID := str(c.Payload, "voice_session_id")
	host := m.voiceHostIfAny()
	if host == nil {
		m.respCode(c, false, "语音会话尚未创建", "voice_not_enabled", nil)
		return
	}
	var vs *bridgeVoiceSession
	if vsID != "" {
		vs = host.getSession(vsID)
	}
	if vs == nil && voiceGlobalRequest(c.Payload) {
		if bs := m.globalVoiceSessionIfExists(); bs != nil {
			vs = bs.currentVoice()
		}
	}
	if vs == nil && ws != "" && sid != "" {
		if bs := m.get(ws, sid); bs != nil {
			vs = bs.currentVoice()
		}
	}
	if vs == nil || vs.closed.Load() || voiceSessionTerminal(vs) {
		m.respCode(c, false, "语音会话不存在或已关闭", "voice_session_not_found", nil)
		return
	}
	m.respondVoiceSessionTicket(c, host, vs)
}

func (m *manager) voiceStateGetCmd(c command) {
	ws := str(c.Payload, "workspace")
	vsID := str(c.Payload, "voice_session_id")
	if voiceGlobalRequest(c.Payload) {
		ws = voiceAgentHome()
	}
	if bs, _, _, _ := m.voiceResolveSession(c.Payload, false); bs != nil {
		if vs := bs.currentVoice(); vs != nil && !vs.closed.Load() {
			if rt := vs.runtime(); rt != nil {
				ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
				snap, err := rt.Snapshot(ctx)
				cancel()
				if err == nil {
					m.resp(c, true, "", map[string]any{"active": true, "snapshot": snap})
					return
				}
			}
		}
	}
	if ws != "" && vsID != "" {
		root := voiceStoreRootFor(ws)
		if store, err := voice.NewFileStore(root); err == nil {
			recs, lerr := store.Load(context.Background(), vsID)
			if lerr == nil && len(recs) > 0 {
				var session, ledger map[string]any
				for _, rec := range recs {
					switch rec.Type {
					case "voice_session":
						var v map[string]any
						if json.Unmarshal(rec.Data, &v) == nil {
							session = v
						}
					case "ledger_snapshot":
						var v map[string]any
						if json.Unmarshal(rec.Data, &v) == nil {
							ledger = v
						}
					}
				}
				m.resp(c, true, "", map[string]any{
					"active": false, "restored": true, "voice_session_id": vsID,
					"session": session, "ledger": ledger, "records": len(recs),
				})
				return
			}
		}
	}
	m.resp(c, true, "", map[string]any{"active": false})
}

func voiceSessionTerminal(vs *bridgeVoiceSession) bool {
	rt := (*voice.Runtime)(nil)
	if vs != nil {
		rt = vs.runtime()
	}
	if rt == nil {
		return true
	}
	ctx, cancel := context.WithTimeout(context.Background(), 500*time.Millisecond)
	defer cancel()
	snap, err := rt.Snapshot(ctx)
	if err != nil || snap == nil {
		return false
	}
	return snap.Status == voice.SessionClosed || snap.Status == voice.SessionFailed
}

func voiceBaseDir() string {
	return homeCfgPath("voice")
}

func voiceWorkspaceDir(wsPath string) string {
	return filepath.Join(voiceBaseDir(), workspaceKey(wsPath))
}

func voiceSpeechDir(wsPath string) string {
	return filepath.Join(speechAudioRoot(), workspaceKey(wsPath))
}

// removeVoiceSessionData 级联删除某 agent session 的语音 JSONL/锁/目录与
// text_speech 音频目录（07 §4.6；用户显式 delete_session 的意图）。
func removeVoiceSessionData(wsPath, agentSessionID string) {
	if strings.TrimSpace(agentSessionID) == "" {
		return
	}
	if err := session.ValidateSessionID(agentSessionID); err != nil {
		return
	}
	wsDir := voiceWorkspaceDir(wsPath)
	entries, err := os.ReadDir(wsDir)
	if err == nil {
		for _, e := range entries {
			if e.IsDir() || !strings.HasSuffix(e.Name(), ".jsonl") {
				continue
			}
			p := filepath.Join(wsDir, e.Name())
			if !jsonlHasAgentSession(p, agentSessionID) {
				continue
			}
			_ = os.Remove(p)
			base := strings.TrimSuffix(e.Name(), ".jsonl")
			_ = os.Remove(filepath.Join(wsDir, base+".lock"))
			_ = os.RemoveAll(filepath.Join(wsDir, base))
		}
	}
	_ = os.RemoveAll(filepath.Join(voiceSpeechDir(wsPath), agentSessionID))
}

func removeVoiceWorkspaceData(wsPath string) {
	_ = os.RemoveAll(voiceWorkspaceDir(wsPath))
	_ = os.RemoveAll(voiceSpeechDir(wsPath))
}

func (m *manager) voiceCleanupCmd(c command) {
	root := voiceBaseDir()
	confirm, _ := c.Payload["confirm"].(bool)
	all, _ := c.Payload["all"].(bool)
	audioOnly, _ := c.Payload["audio_only"].(bool)
	sid := str(c.Payload, "session_id")
	vsid := str(c.Payload, "voice_session_id")
	beforeStr := str(c.Payload, "before")
	var before time.Time
	if beforeStr != "" {
		if t, err := time.Parse(time.RFC3339, beforeStr); err == nil {
			before = t
		} else if t, err := time.Parse("2006-01-02", beforeStr); err == nil {
			before = t
		} else {
			m.respCode(c, false, "before 需为 RFC3339 或 YYYY-MM-DD", "voice_cleanup_invalid", nil)
			return
		}
	}
	scoped := all || audioOnly || sid != "" || vsid != "" || !before.IsZero()
	totalBytes, totalFiles := voiceDirUsage(root)
	if !scoped {
		m.resp(c, true, "", map[string]any{
			"dry_run": true, "bytes_to_free": int64(0), "files": 0,
			"total_bytes": totalBytes, "total_files": totalFiles,
			"root": root, "requires_scope": true,
		})
		return
	}
	var matched []string
	var bytesToFree int64
	_ = filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil || d == nil || d.IsDir() {
			return nil
		}
		if sid != "" && !voicePathMatchesAgentSession(path, sid) {
			return nil
		}
		if vsid != "" && !voicePathMatchesComponent(path, vsid) {
			return nil
		}
		if audioOnly && !isAudioFilePath(path) {
			return nil
		}
		info, ierr := d.Info()
		if ierr != nil {
			return nil
		}
		if !before.IsZero() && !info.ModTime().Before(before) {
			return nil
		}
		bytesToFree += info.Size()
		matched = append(matched, path)
		return nil
	})
	if !confirm {
		m.resp(c, true, "", map[string]any{
			"dry_run": true, "bytes_to_free": bytesToFree, "files": len(matched),
			"total_bytes": totalBytes, "total_files": totalFiles, "root": root,
		})
		return
	}
	var freed int64
	deleted := 0
	for _, p := range matched {
		if info, err := os.Stat(p); err == nil {
			freed += info.Size()
		}
		if err := os.Remove(p); err == nil {
			deleted++
		}
	}
	pruneEmptyDirs(root)
	afterBytes, afterFiles := voiceDirUsage(root)
	m.resp(c, true, "", map[string]any{
		"deleted": true, "bytes_freed": freed, "files_deleted": deleted,
		"total_bytes": afterBytes, "total_files": afterFiles, "root": root,
	})
}

func voiceDirUsage(root string) (int64, int) {
	var bytes int64
	files := 0
	_ = filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil || d == nil || d.IsDir() {
			return nil
		}
		if info, ierr := d.Info(); ierr == nil {
			bytes += info.Size()
			files++
		}
		return nil
	})
	return bytes, files
}

// voicePathMatchesComponent 精确匹配路径组件（文件名 stem 或目录名），
// 不再用 strings.Contains(path, ...)（短/部分 session_id 会误删别的会话）。
func voicePathMatchesComponent(path, component string) bool {
	if component == "" {
		return false
	}
	clean := filepath.Clean(path)
	for _, part := range strings.Split(clean, string(filepath.Separator)) {
		if part == component || strings.TrimSuffix(part, filepath.Ext(part)) == component {
			return true
		}
	}
	return false
}

// jsonlHasAgentSession 按 JSON 字段精确匹配 agent_session_id（voice_session 快照）。
func jsonlHasAgentSession(path, sid string) bool {
	if sid == "" {
		return false
	}
	info, err := os.Stat(path)
	if err != nil || info.Size() > 8*1024*1024 {
		return false
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return false
	}
	for _, line := range strings.Split(string(raw), "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		var rec struct {
			Data json.RawMessage `json:"data"`
		}
		if json.Unmarshal([]byte(line), &rec) != nil || len(rec.Data) == 0 {
			continue
		}
		var data struct {
			AgentSessionID string `json:"agent_session_id"`
		}
		if json.Unmarshal(rec.Data, &data) == nil && data.AgentSessionID == sid {
			return true
		}
	}
	return false
}

// voicePathMatchesAgentSession：音频文件按路径组件精确匹配（<ws>/<sid>/<sha>/<file>），
// JSONL 按 agent_session_id 字段精确匹配。
func voicePathMatchesAgentSession(path, sid string) bool {
	if sid == "" {
		return false
	}
	if isAudioFilePath(path) {
		return voicePathMatchesComponent(path, sid)
	}
	if strings.HasSuffix(path, ".jsonl") {
		return jsonlHasAgentSession(path, sid)
	}
	return voicePathMatchesComponent(path, sid)
}

func isAudioFilePath(path string) bool {
	switch strings.ToLower(filepath.Ext(path)) {
	case ".wav", ".pcm", ".opus", ".ogg", ".mp3", ".m4a", ".aac", ".flac":
		return true
	default:
		return false
	}
}

func pruneEmptyDirs(root string) {
	var dirs []string
	_ = filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err == nil && d != nil && d.IsDir() && path != root {
			dirs = append(dirs, path)
		}
		return nil
	})
	for i := len(dirs) - 1; i >= 0; i-- {
		_ = os.Remove(dirs[i])
	}
}

func endpointingPayload(e voice.EndpointingConfig) map[string]any {
	e = e.Normalize()
	return map[string]any{
		"vad":                 e.Vad,
		"frame_ms":            e.FrameMs,
		"speech_start_frames": e.SpeechStartFrames,
		"hangover_ms":         e.HangoverMs,
		"silence_ms":          e.SilenceMs,
		"min_speech_ms":       e.MinSpeechMs,
		"max_utterance_ms":    e.MaxUtteranceMs,
		"cooldown_ms":         e.CooldownMs,
		"preroll_ms":          e.PrerollMs,
		"energy_threshold":    e.EnergyThreshold,
		"adaptive":            e.Adaptive,
	}
}

func shortRandomToken() string {
	tk, err := randomToken()
	if err != nil || strings.TrimSpace(tk) == "" {
		return fmt.Sprintf("%x", time.Now().UnixNano())
	}
	if len(tk) > 16 {
		return tk[:16]
	}
	return tk
}
