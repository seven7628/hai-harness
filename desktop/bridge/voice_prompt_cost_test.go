package main

import (
	"context"
	"encoding/json"
	"testing"
	"unicode/utf8"
)

// 全局语音智能体每轮请求的前缀成本（system prompt + 工具 schema）离线基线。
// 2026-12-17 实测：prompt 6605 runes / 6651 bytes，22 个工具 / 20596 bytes schema；
// 2026-12-24 M1 前后台拆分后：prompt 7625 runes / 7693 bytes，23 个工具 / 21578 bytes
// （+ voice_background 工具与语音对话提示词）。任何显著膨胀都应先评估语音 TTFT 影响。
func TestGlobalVoicePromptAndToolCost(t *testing.T) {
	m, _ := testManager(t)
	writeVoiceSettings(t, `{"voice":{"mode":"realtime_voice","speech":{"provider":"fake","model":"fake-tts"},"asr":{"provider":"fake","model":"fake-asr"}}}`)
	bs, err := m.globalVoiceSession()
	if err != nil {
		t.Fatal(err)
	}
	prompt := bs.loop.SystemPromptText()
	schemas, err := bs.eng.ToolParams(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	raw, _ := json.Marshal(schemas)
	t.Logf("global voice cost: prompt_runes=%d prompt_bytes=%d tools=%d tool_schema_bytes=%d", utf8.RuneCountInString(prompt), len(prompt), len(schemas), len(raw))
	if len(schemas) > 30 {
		t.Fatalf("global voice tool surface grew to %d tools (budget <= 30)", len(schemas))
	}
	if len(prompt) > 12000 || len(raw) > 32000 {
		t.Fatalf("global voice prefix grew: prompt=%d bytes tools=%d bytes", len(prompt), len(raw))
	}
}
