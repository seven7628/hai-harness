package main

// 全局实时语音智能体（桌宠语音对话）：
// 与项目工作区解绑，拥有自己的固定会话（voice.global）与持久历史。
//   - 运行时 kind = runtimeGlobal：只吃全局层（全局 skills / subagents / 用户级 MCP / 全局插件），
//     不读任何工作区的 .go-code / .agents 项目层，也不进 m.workspaces / session mesh；
//   - home / sessions / events 固定在 ~/.go-code/voice-agent/ 下（跨重启冷恢复）；
//   - 会话装配复用 createIn（record/checkpoint/run loop 同一套生命周期），不造第二套。
// 项目会话仍可通过显式 workspace/session_id 使用实时语音（向后兼容）。

import (
	"fmt"
	"os"
	"path/filepath"

	"github.com/seven7628/hai-harness/mcp"
)

const (
	// voiceGlobalSessionID 全局语音智能体的固定会话 id；前端 voiceRpc 用它作为本地 store key，
	// 必须与 bridge 的 voice_event session_id 完全一致。
	voiceGlobalSessionID = "voice.global"
	// voiceGlobalRecordKey session record 的维度键（与 workspace 路径解耦）。
	voiceGlobalRecordKey = "voice-agent"
)

func voiceAgentRoot() string {
	return filepath.Join(appDataDir(), "voice-agent")
}

func voiceAgentHome() string {
	return filepath.Join(voiceAgentRoot(), "home")
}

func isVoiceAgentHomePath(p string) bool {
	if p == "" {
		return false
	}
	clean := filepath.Clean(p)
	root := filepath.Clean(voiceAgentRoot())
	return clean == root || clean == filepath.Join(root, "home") ||
		len(clean) > len(root) && clean[:len(root)+1] == root+string(filepath.Separator)
}

// globalVoiceRuntime 取（或首次装配）全局语音智能体运行时。
func (m *manager) globalVoiceRuntime() *workspaceRuntime {
	if m == nil {
		return nil
	}
	m.mu.Lock()
	if ws := m.globalVoiceRT; ws != nil {
		m.mu.Unlock()
		return ws
	}
	m.mu.Unlock()

	home := voiceAgentHome()
	skillsReg := buildGlobalSkillsRegistry()
	subagentsReg := buildGlobalSubagentRegistry()
	mcpLoader := &mcp.Loader{}
	mcpRes := mcpLoader.Load(mcp.Layer{Path: homeCfgPath("settings.json"), Source: mcpLayerUser})
	mcpm := mcp.NewManagerWithSource(mcpRes.Config, mcpRes.Source)
	applyMCPDefaultExposure(mcpm)
	ws := &workspaceRuntime{
		kind:       runtimeGlobal,
		path:       home,
		storeDir:   filepath.Join(voiceAgentRoot(), "sessions"),
		eventsDir:  filepath.Join(voiceAgentRoot(), "events"),
		skills:     skillsReg,
		subagents:  subagentsReg,
		mcp:        mcpm,
		mcpCfg:     mcpLoader,
		mcpLayers:  mcpRes.Layers,
		mcpApplied: mcpRes.Config,
		plugins:    buildPlugins(m.imPlugin),
		sessions:   map[string]*bridgeSession{},
	}
	_ = os.MkdirAll(home, 0o700)
	_ = os.MkdirAll(ws.storeDir, 0o700)
	_ = os.MkdirAll(ws.eventsDir, 0o700)
	m.startMCPHealth(ws)

	m.mu.Lock()
	if old := m.globalVoiceRT; old != nil {
		m.mu.Unlock()
		// 并发装配的失败者：不能把已启动的 MCP 探活 goroutine/连接泄漏在无主
		// runtime 上（double-checked lock 必须清理 loser）。
		ws.stopMCPWatch()
		ws.stopMCPHealth()
		if ws.mcp != nil {
			ws.mcp.Close()
		}
		return old
	}
	m.globalVoiceRT = ws
	m.mu.Unlock()
	return ws
}

// globalVoiceSession 取或首次装配全局语音会话（固定 id，进程内复用，重启冷恢复）。
func (m *manager) globalVoiceSession() (*bridgeSession, error) {
	ws := m.globalVoiceRuntime()
	if ws == nil {
		return nil, fmt.Errorf("全局语音运行时不可用")
	}
	m.voiceGlobalMu.Lock()
	defer m.voiceGlobalMu.Unlock()
	ws.mu.Lock()
	existing := ws.sessions[voiceGlobalSessionID]
	ws.mu.Unlock()
	if existing != nil {
		return existing, nil
	}
	bs, err := m.createIn(ws, voiceGlobalSessionID, "", sessionOpts{})
	if err != nil {
		return nil, err
	}
	return bs, nil
}

// globalVoiceSessionIfExists 只查已装配的全局语音会话（不创建运行时）。
func (m *manager) globalVoiceSessionIfExists() *bridgeSession {
	if m == nil {
		return nil
	}
	m.mu.Lock()
	ws := m.globalVoiceRT
	m.mu.Unlock()
	if ws == nil {
		return nil
	}
	ws.mu.Lock()
	defer ws.mu.Unlock()
	return ws.sessions[voiceGlobalSessionID]
}

// shutdownGlobalVoiceRuntime 进程/测试关停：停会话、关 MCP 连接。
func (m *manager) shutdownGlobalVoiceRuntime() {
	if m == nil {
		return
	}
	m.mu.Lock()
	ws := m.globalVoiceRT
	m.globalVoiceRT = nil
	m.mu.Unlock()
	if ws == nil {
		return
	}
	ws.mu.Lock()
	items := make([]*bridgeSession, 0, len(ws.sessions))
	for _, bs := range ws.sessions {
		items = append(items, bs)
	}
	ws.sessions = map[string]*bridgeSession{}
	ws.mu.Unlock()
	for _, bs := range items {
		stopSession(bs)
		bs.runtime = nil
	}
	ws.stopMCPWatch()
	ws.stopMCPHealth()
	if ws.mcp != nil {
		ws.mcp.Close()
	}
}
