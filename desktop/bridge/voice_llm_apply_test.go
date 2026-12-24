package main

import (
	"strings"
	"testing"
	"time"
)

// 语音助手专用 LLM（voice.llm）在全局语音会话上真的生效：
//   - 首次装配就读 settings.voice.llm，而不是全局 active / 首选模型；
//   - speech_config_set 调 applyVoiceLLMConfig 热应用（下一次 Run 生效），会话级 switch_effort 优先；
//   - 配错（provider 不存在）回退全局并落一条 voice_llm_invalid，不静默。
func TestGlobalVoiceSessionUsesVoiceLLM(t *testing.T) {
	m, buf := testManager(t)
	m.provCfg.setBaseURL("deepseek", "https://api.deepseek.com/v1")
	m.provCfg.setBaseURL("openai", "https://api.openai.com/v1")
	_ = m.provCfg.setActive("deepseek")
	writeVoiceSettings(t, `{"voice":{"mode":"realtime_voice","llm":{"provider":"openai","model":"gpt-4o","effort":"none"},"speech":{"provider":"fake","model":"fake-tts"},"asr":{"provider":"fake","model":"fake-asr"}}}`)

	bs, err := m.globalVoiceSession()
	if err != nil {
		t.Fatal(err)
	}
	prov, model, effort := bs.modelCfg()
	if prov != "openai" || model != "gpt-4o" || effort != "none" {
		t.Fatalf("assembly model cfg = (%q,%q,%q), want (openai,gpt-4o,none)", prov, model, effort)
	}
	if bs.loop == nil {
		t.Fatal("global voice session has no loop")
	}

	t.Run("热应用：改 voice.llm → 会话下一次 Run 换模型", func(t *testing.T) {
		m.dispatch(command{Id: 201, Type: CmdSpeechConfigSet, Payload: map[string]any{
			"llm": map[string]any{"provider": "deepseek", "model": "deepseek-v4-flash-vision-exp", "effort": "low"},
		}})
		resp := waitCommandResponse(t, buf, 201)
		if resp["ok"] != true {
			t.Fatalf("speech_config_set failed: %+v", resp)
		}
		prov, model, effort := bs.modelCfg()
		if prov != "deepseek" || model != "deepseek-v4-flash-vision-exp" || effort != "low" {
			t.Fatalf("after hot apply = (%q,%q,%q)", prov, model, effort)
		}
	})

	t.Run("会话级 switch_effort 优先于 voice.llm.effort", func(t *testing.T) {
		m.sessionConfigStore.set(bs.workspace, bs.id, func(c *sessionConfig) { c.effort = "high" })
		m.applyVoiceLLMConfig()
		if _, _, effort := bs.modelCfg(); effort != "high" {
			t.Fatalf("effort = %q, want session-level high", effort)
		}
		m.sessionConfigStore.forget(bs.workspace, bs.id)
	})

	t.Run("非法 effort 被拒绝（不静默降级）", func(t *testing.T) {
		m.dispatch(command{Id: 202, Type: CmdSpeechConfigSet, Payload: map[string]any{
			"llm": map[string]any{"effort": "turbo"},
		}})
		resp := waitCommandResponse(t, buf, 202)
		if resp["ok"] == true {
			t.Fatalf("非法 effort 应被拒绝: %+v", resp)
		}
	})

	t.Run("provider 不存在：回退全局并落 voice_llm_invalid 事件", func(t *testing.T) {
		writeVoiceSettings(t, `{"voice":{"mode":"realtime_voice","llm":{"provider":"ghost"},"speech":{"provider":"fake","model":"fake-tts"},"asr":{"provider":"fake","model":"fake-asr"}}}`)
		m.reloadSpeechSettings()
		m.applyVoiceLLMConfig()
		prov, model, _ := bs.modelCfg()
		if prov != "deepseek" || model == "" {
			t.Fatalf("回退后应落在全局 provider 上，got (%q,%q)", prov, model)
		}
		ev := waitVoiceEvent(t, buf, func(line map[string]any) bool {
			p := voicePayload(t, line)
			return p["code"] == "voice_llm_invalid" && strings.Contains(p["message"].(string), "ghost")
		})
		if ev == nil {
			t.Fatal("missing voice_llm_invalid event")
		}
	})
}

// 首次装配就把 voice.llm 的配置错误说出来（voice_llm_invalid），不静默回退。
func TestGlobalVoiceSessionReportsVoiceLLMProblems(t *testing.T) {
	m, buf := testManager(t)
	writeVoiceSettings(t, `{"voice":{"mode":"realtime_voice","llm":{"provider":"ghost","effort":"turbo"},"speech":{"provider":"fake","model":"fake-tts"},"asr":{"provider":"fake","model":"fake-asr"}}}`)

	bs, err := m.globalVoiceSession()
	if err != nil {
		t.Fatal(err)
	}
	if prov, model, effort := bs.modelCfg(); prov != m.provCfg.providerName() || model != m.preferredModel() || effort == "turbo" {
		t.Fatalf("回退后装配值 = (%q,%q,%q)", prov, model, effort)
	}
	var msgs []string
	until := time.Now().Add(4 * time.Second)
	for len(msgs) < 2 && time.Now().Before(until) {
		msgs = msgs[:0]
		for _, line := range readAllLines(buf) {
			if line["event_type"] != "voice_event" {
				continue
			}
			p := voicePayload(t, line)
			if p["code"] == "voice_llm_invalid" {
				if s, ok := p["message"].(string); ok {
					msgs = append(msgs, s)
				}
			}
		}
		if len(msgs) < 2 {
			time.Sleep(10 * time.Millisecond)
		}
	}
	if len(msgs) < 2 {
		t.Fatalf("期望 2 条 voice_llm_invalid（provider + effort），got %v", msgs)
	}
}
