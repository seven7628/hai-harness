package main

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/seven7628/hai-harness/core"
	"github.com/seven7628/hai-harness/events"
	"github.com/seven7628/hai-harness/voice"
)

// 语音前台（voice.global）新增 voice_background 工具与语音提示词；普通会话不受影响。
func TestVoiceBackgroundToolRegisteredOnlyInVoiceFront(t *testing.T) {
	m, _ := testManager(t)
	m.provCfg.setBaseURL("deepseek", "https://api.deepseek.com/v1")
	_ = m.provCfg.setActive("deepseek")
	writeVoiceSettings(t, `{"voice":{"mode":"realtime_voice","llm":{"provider":"deepseek","model":"deepseek-v4-flash-vision-exp","effort":"none"},"background":{"llm":{"provider":"deepseek","model":"deepseek-v4-flash-vision-exp","effort":"low"}},"speech":{"provider":"fake","model":"fake-tts"},"asr":{"provider":"fake","model":"fake-asr"}}}`)

	bs, err := m.globalVoiceSession()
	if err != nil {
		t.Fatal(err)
	}
	if !bs.voiceFront || bs.persona != "voice" {
		t.Fatalf("voice global session persona=%q voiceFront=%v, want voice/true", bs.persona, bs.voiceFront)
	}
	ctx := context.Background()
	schemas, err := bs.eng.ToolParams(ctx)
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, s := range schemas {
		if s.Name == "voice_background" {
			found = true
		}
	}
	if !found {
		t.Fatalf("voice session missing voice_background tool")
	}
	prompt := bs.loop.SystemPromptText()
	if !strings.Contains(prompt, "Voice conversation") || !strings.Contains(prompt, "voice_background") {
		t.Fatalf("voice prompt missing front/back instructions")
	}
	tool, err := bs.eng.GetTool(ctx, "voice_background")
	if err != nil {
		t.Fatal(err)
	}
	rawParams, _ := json.Marshal(tool.Parameters())
	if !strings.Contains(string(rawParams), `"task"`) || strings.Contains(string(rawParams), "maxLength") && !strings.Contains(string(rawParams), `"name"`) {
		t.Fatalf("voice_background schema unexpected: %s", rawParams)
	}
	if err := tool.ValidParams(ctx, "voice_background", `{"task":"   "}`); err == nil {
		t.Fatalf("empty task must be rejected")
	}
	if err := tool.ValidParams(ctx, "voice_background", `{"task":"查天气","name":"weather"}`); err != nil {
		t.Fatalf("valid params rejected: %v", err)
	}

	// 普通项目会话不该拿到 voice_background，也不该有语音提示词。
	plain, err := m.create(t.TempDir(), "s-plain", "")
	if err != nil {
		t.Fatal(err)
	}
	plainSchemas, err := plain.eng.ToolParams(ctx)
	if err != nil {
		t.Fatal(err)
	}
	for _, s := range plainSchemas {
		if s.Name == "voice_background" {
			t.Fatalf("plain session must not register voice_background")
		}
	}
	if strings.Contains(plain.loop.SystemPromptText(), "Voice conversation") {
		t.Fatalf("plain session must not include voice prompt")
	}
}

// voice.background.llm 配置改动热应用（重建 loop 重挂工具）；配错不静默（事件可见）。
func TestVoiceBackgroundLLMConfigHotApplyAndInvalid(t *testing.T) {
	m, buf := testManager(t)
	m.provCfg.setBaseURL("deepseek", "https://api.deepseek.com/v1")
	_ = m.provCfg.setActive("deepseek")
	writeVoiceSettings(t, `{"voice":{"mode":"realtime_voice","llm":{"provider":"deepseek","model":"deepseek-v4-flash-vision-exp"},"background":{"llm":{"provider":"deepseek","model":"deepseek-v4-flash-vision-exp","effort":"low"}},"speech":{"provider":"fake","model":"fake-tts"},"asr":{"provider":"fake","model":"fake-asr"}}}`)
	bs, err := m.globalVoiceSession()
	if err != nil {
		t.Fatal(err)
	}
	oldKey := bs.voiceBgKey
	if oldKey != "deepseek|deepseek-v4-flash-vision-exp|low" {
		t.Fatalf("voiceBgKey = %q, want configured background.llm", oldKey)
	}
	m.dispatch(command{Id: 411, Type: CmdSpeechConfigSet, Payload: map[string]any{
		"background": map[string]any{"llm": map[string]any{"effort": "high"}},
	}})
	resp := waitCommandResponse(t, buf, 411)
	if resp["ok"] != true {
		t.Fatalf("speech_config_set background failed: %+v", resp)
	}
	if bs.voiceBgKey == oldKey {
		t.Fatalf("voiceBgKey not refreshed after background.llm change: %q", bs.voiceBgKey)
	}
	// 非法 provider：回退全局，同时发 voice_background_llm_invalid。
	m.dispatch(command{Id: 412, Type: CmdSpeechConfigSet, Payload: map[string]any{
		"background": map[string]any{"llm": map[string]any{"provider": "ghost"}},
	}})
	resp = waitCommandResponse(t, buf, 412)
	if resp["ok"] != true {
		t.Fatalf("speech_config_set ghost provider should be accepted then reported: %+v", resp)
	}
	ev := waitVoiceEvent(t, buf, func(line map[string]any) bool {
		p := voicePayload(t, line)
		return p["code"] == "voice_background_llm_invalid" && strings.Contains(p["message"].(string), "ghost")
	})
	if ev == nil {
		t.Fatalf("missing voice_background_llm_invalid event")
	}
}

// 语音会话的「后台任务结果 → 汇报轮」桥接：SubmitBackgroundReport 走 PushVoiceReport，
// 带 TurnID 的 task_result 唤醒 run 且 AgentStart.TurnId 透出报告轮 id。
func TestVoiceBackgroundReportSubmitCarriesTurnIDAndWakes(t *testing.T) {
	m, buf := testManager(t)
	bs, err := m.create(t.TempDir(), "s-bg-report", "")
	if err != nil {
		t.Fatal(err)
	}
	b := &voiceAgentBridge{bs: bs}
	res, err := b.SubmitBackgroundReport(context.Background(), voice.SubmitBackgroundReportRequest{
		TurnID: "turn_report_x", TaskID: "voice-task-1", Name: "查天气",
		Result: "晴，25 度", Status: "completed",
	})
	if err != nil || res.Status != voice.SubmitAccepted {
		t.Fatalf("SubmitBackgroundReport = %+v err=%v", res, err)
	}
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		for _, line := range readAllLines(buf) {
			if line["event_type"] != string(events.AgentStartType) {
				continue
			}
			if tid, _ := line["turn_id"].(string); tid == "turn_report_x" {
				// TaskResultDelivered 事件也应已发出（全文）。
				var sawDelivered bool
				for _, l2 := range readAllLines(buf) {
					if l2["event_type"] != string(events.TaskResultDeliveredType) {
						continue
					}
					if l2["task_id"] == "voice-task-1" && l2["result"] == "晴，25 度" {
						sawDelivered = true
					}
				}
				if !sawDelivered {
					t.Fatalf("missing TaskResultDelivered with full result")
				}
				return
			}
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("agent_start with turn_id=turn_report_x not observed; events=%v", eventTypesOf(readAllLines(buf)))
}

// 端到端桥接：后台任务终态 → reportTaskResultToVoice → 语音 actor background_report 轮
// → voiceAgentBridge.SubmitBackgroundReport → 会话 task_result(TurnID) → agent_start 透出。
func TestReportTaskResultToVoiceRoutesThroughActor(t *testing.T) {
	m, buf := testManager(t)
	bs, err := m.create(t.TempDir(), "s-voice-route", "")
	if err != nil {
		t.Fatal(err)
	}
	if bs.reportTaskResultToVoice("task-none", "x", "y", "completed", core.Usage{}, nil) {
		t.Fatalf("reportTaskResultToVoice must return false without an active voice session")
	}
	vs := &bridgeVoiceSession{
		voiceSessionID: "vs_route", instanceEpoch: 1, agentSession: bs,
		runTurn: map[string]string{}, runResp: map[string]string{},
	}
	tr := newVoiceTransport(vs)
	vs.transport = tr
	cfg := voice.SessionConfig{
		VoiceSessionID: "vs_route", Workspace: bs.workspace, AgentSessionID: bs.id,
		Mode: "realtime_voice", InstanceEpoch: 1,
		Endpointing: voice.EndpointingConfig{Vad: voice.VadEnergy},
	}
	rt, err := voice.NewRuntime(cfg, &voiceAgentBridge{bs: bs, vs: vs}, &p2Speech{}, tr, nil, p2ASR{})
	if err != nil {
		t.Fatal(err)
	}
	vs.setRuntime(rt)
	bs.voiceMu.Lock()
	bs.voice = vs
	bs.voiceMu.Unlock()
	t.Cleanup(func() {
		bs.voiceMu.Lock()
		if bs.voice == vs {
			bs.voice = nil
		}
		bs.voiceMu.Unlock()
		_ = rt.Close(context.Background())
		tr.close()
	})

	if !bs.reportTaskResultToVoice("voice-task-route", "查天气", "晴，25 度", "completed", core.Usage{}, nil) {
		t.Fatalf("reportTaskResultToVoice returned false with active voice session")
	}
	startedEv := waitVoiceEvent(t, buf, func(line map[string]any) bool {
		p := voicePayload(t, line)
		if p["type"] != "voice.turn.started" {
			return false
		}
		pl, _ := p["payload"].(map[string]any)
		return pl != nil && pl["kind"] == "background_report"
	})
	if startedEv == nil {
		t.Fatalf("background_report voice.turn.started not observed")
	}
	pl, _ := voicePayload(t, startedEv)["payload"].(map[string]any)
	reportTurnID, _ := pl["turn_id"].(string)
	if reportTurnID == "" {
		t.Fatalf("background_report turn_id missing: %+v", pl)
	}
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		for _, line := range readAllLines(buf) {
			if line["event_type"] == string(events.AgentStartType) && line["turn_id"] == reportTurnID {
				return
			}
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("agent_start with report turn %q not observed", reportTurnID)
}

// voice.gate 配置经 speech_config_set 写入、speech_config_get 读回；越界被拒。
func TestVoiceGateSettingsRoundTrip(t *testing.T) {
	m, buf := testManager(t)
	writeVoiceSettings(t, `{"voice":{"mode":"realtime_voice","speech":{"provider":"fake","model":"fake-tts"},"asr":{"provider":"fake","model":"fake-asr"}}}`)
	m.reloadSpeechSettings()
	m.dispatch(command{Id: 421, Type: CmdSpeechConfigSet, Payload: map[string]any{
		"gate": map[string]any{"echo": false, "low_confidence": 0.35, "backchannel_idle": true},
	}})
	resp := waitCommandResponse(t, buf, 421)
	if resp["ok"] != true {
		t.Fatalf("speech_config_set gate failed: %+v", resp)
	}
	m.dispatch(command{Id: 422, Type: CmdSpeechConfigGet})
	getResp := waitCommandResponse(t, buf, 422)
	getData, _ := getResp["data"].(map[string]any)
	gate, _ := getData["gate"].(map[string]any)
	if gate["echo"] != false || gate["backchannel_idle"] != true || gate["low_confidence"] != 0.35 {
		t.Fatalf("gate payload = %+v", gate)
	}
	m.dispatch(command{Id: 423, Type: CmdSpeechConfigSet, Payload: map[string]any{
		"gate": map[string]any{"low_confidence": 1.5},
	}})
	bad := waitCommandResponse(t, buf, 423)
	if bad["ok"] == true {
		t.Fatalf("out-of-range low_confidence must be rejected: %+v", bad)
	}
}

// M2/M3 指标快照：语义端点、投机终稿复用、归属门忽略、后台汇报轮都可观测。
func TestVoiceMetricsObserveNewSignals(t *testing.T) {
	var vm voiceMetricsState
	vm.observeControl("voice.turn.ignored", map[string]any{"reason": "echo"})
	vm.observeControl("voice.turn.ignored", map[string]any{"reason": "backchannel"})
	vm.observeControl("voice.background.task", map[string]any{"phase": "submitting"})
	vm.observeControl("voice.latency", map[string]any{"latency": &voice.TurnLatency{
		Status: "first_audio",
		Stages: []voice.LatencyStage{
			{Key: "silence_wait", Detail: string(voice.EndpointSemantic)},
			{Key: "asr", Detail: "mlx_audio reuse"},
		},
	}})
	// measuring 中间态不重复计数
	vm.observeControl("voice.latency", map[string]any{"latency": &voice.TurnLatency{
		Status: "measuring",
		Stages: []voice.LatencyStage{{Key: "silence_wait", Detail: string(voice.EndpointSemantic)}},
	}})
	snap := vm.snapshot()
	if snap["voice_ignored_total"] != 2 || snap["voice_ignored_echo_total"] != 1 || snap["voice_ignored_backchannel_total"] != 1 {
		t.Fatalf("ignored metrics = %+v", snap)
	}
	if snap["voice_background_report_total"] != 1 || snap["voice_semantic_endpoint_total"] != 1 || snap["voice_spec_asr_reuse_total"] != 1 {
		t.Fatalf("pipeline metrics = %+v", snap)
	}
}
