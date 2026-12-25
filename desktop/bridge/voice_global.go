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
	"strings"

	"github.com/seven7628/hai-harness/mcp"
	"github.com/seven7628/hai-harness/provider"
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
	// 语音助手专用 LLM（settings.voice.llm）：显式 provider/model/effort，不读全局 active。
	// 语音对话要低延迟（常关思考），跟聊天用的强模型不是同一个诉求（范式同 hubLoopOptions）。
	cfg := m.voiceLLMConfigFor()
	bs, err := m.createIn(ws, voiceGlobalSessionID, "", sessionOpts{voiceLLM: &cfg})
	if err != nil {
		return nil, err
	}
	return bs, nil
}

// voiceLLMConfigFor 读语音助手专用 LLM 配置（voice.llm）：内存热值（speech_config_set）优先，
// 否则读 settings.json；都没有 = 空（跟随全局）。
func (m *manager) voiceLLMConfigFor() voiceLLMConfig {
	if host := m.speechHostIfAny(); host != nil {
		if s, err := host.snapshotSettings(); err == nil {
			return s.LLM
		}
	}
	if s, err := loadSpeechSettings(); err == nil {
		return s.LLM
	}
	return voiceLLMConfig{}
}

// voiceBackgroundLLMConfigFor 读后台工作 Agent 的 LLM 配置（voice.background.llm）：
// 内存热值优先，其次 settings.json；空 = 跟随全局 active / 首选模型 / 低档。
func (m *manager) voiceBackgroundLLMConfigFor() voiceLLMConfig {
	if host := m.speechHostIfAny(); host != nil {
		if s, err := host.snapshotSettings(); err == nil {
			return s.Background
		}
	}
	if s, err := loadSpeechSettings(); err == nil {
		return s.Background
	}
	return voiceLLMConfig{}
}

// resolveVoiceLLM 把 voice.llm 解析成实际装配用的 provider/model/effort。
//
// 空字段跟随全局（globalProv/globalModel）；非法值**不静默忽略** —— 回落到能用的值，
// 并把原因放进 problems（调用方发 voice_event error，用户能看见是配置没生效而不是「没反应」）。
func (m *manager) resolveVoiceLLM(cfg voiceLLMConfig, globalProv, globalModel string) (prov, model, effort string, problems []string) {
	return m.resolveVoiceLLMWithLabel("voice.llm", cfg, globalProv, globalModel)
}

// resolveVoiceLLMWithLabel 同 resolveVoiceLLM，label 进告警文案（voice.llm / voice.background.llm）。
func (m *manager) resolveVoiceLLMWithLabel(label string, cfg voiceLLMConfig, globalProv, globalModel string) (prov, model, effort string, problems []string) {
	prov, model = globalProv, globalModel
	p := strings.TrimSpace(cfg.Provider)
	mm := strings.TrimSpace(cfg.Model)
	if p != "" {
		if m.provCfg.providerExists(p) {
			prov = p
		} else {
			problems = append(problems, fmt.Sprintf("%s.provider %q 未配置或已删除，已回退全局 provider %q", label, p, globalProv))
			p = ""
		}
	}
	switch {
	case mm != "" && (m.provCfg.hasModelIn(prov, mm) || m.provCfg.allowUnlistedModel(prov)):
		model = mm
	case mm != "" && p == "":
		// 没钉 provider 却给了不在当前 provider 表里的模型 → 按模型名找归属
		if owner := m.provCfg.providerForModel(mm); owner != "" {
			prov, model = owner, mm
		} else {
			problems = append(problems, fmt.Sprintf("%s.model %q 不属于 provider %q，已回退全局模型 %q", label, mm, prov, globalModel))
		}
	case mm != "":
		problems = append(problems, fmt.Sprintf("%s.model %q 不属于 provider %q，已改用该 provider 的默认模型", label, mm, prov))
		model = m.provCfg.defaultModelIn(prov)
	case p != "":
		// 只钉了 provider：用该 provider 的默认模型（不能把全局模型挂到别的 provider 名下）
		model = m.provCfg.defaultModelIn(prov)
	}
	if e := strings.TrimSpace(cfg.Effort); e != "" {
		if validReasoningEffort(e) {
			effort = e
		} else {
			problems = append(problems, fmt.Sprintf("%s.effort %q 非法（可选 none|minimal|low|medium|high|xhigh|max），已用默认档位", label, e))
		}
	}
	return prov, model, effort, problems
}

// applyVoiceLLMConfig 把 voice.llm 的改动热应用到已装配的全局语音会话（下一次 Run 生效）。
// 尚未装配时不用管 —— globalVoiceSession 首次装配会读最新配置。
func (m *manager) applyVoiceLLMConfig() {
	bs := m.globalVoiceSessionIfExists()
	if bs == nil {
		return
	}
	cfg := m.voiceLLMConfigFor()
	prov, model, effort, problems := m.resolveVoiceLLM(cfg, m.provCfg.providerName(), m.preferredModel())
	// 会话上显式 switch_effort 过的档位优先（那是用户对这个会话的直接选择）
	if st, ok := m.sessionConfigStore.get(bs.workspace, bs.id); ok && st.effort != "" {
		effort = st.effort
	}
	if effort == "" {
		effort = string(provider.ReasoningEffortLevelLow)
	}
	for _, p := range problems {
		bs.emitVoiceError("voice_llm_invalid", p)
	}
	curProv, curModel, curEffort := bs.modelCfg()
	// 后台模型（voice.background.llm）改了也要重建 loop（voice_background 工具在装配期
	// 构建后台 loop 并持有模型）。前端模型不变时不动 bs 的显式配置，只重建挂工具。
	bgChanged := bs.voiceFront && bs.voiceBgKey != voiceLLMKey(m.voiceBackgroundLLMConfigFor())
	if curProv == prov && curModel == model && curEffort == effort {
		if bgChanged {
			m.rebuildLoop(bs)
		}
		return
	}
	bs.editModelCfg(prov, model, effort)
	bs.setProviderExplicit(true)
	m.rebuildLoop(bs)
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
