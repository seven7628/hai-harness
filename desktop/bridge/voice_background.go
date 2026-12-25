package main

// 语音前后台拆分（M1/A1）：
//   - 语音前台（voice.global，voice.llm）：快答 + 派活 + 汇报；
//   - 后台工作 Agent（voice_background 工具 → subagent 后台任务，voice.background.llm，
//     完整工具面）：工具立即返回 task_id，完成后 TaskResultDelivered 经语音 actor 的
//     background_report 轮回到前台播报（见 voice/actor.go onBackgroundReport）。
//
// 工具只在语音前台会话注册（profile "voice"）；后台 loop 共享同一 ToolEngine
// （能拿到本会话完整工具面）但用独立模型（默认跟全局 active）。schema 静态字节稳定。

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/seven7628/hai-harness/core"
	"github.com/seven7628/hai-harness/subagent"
	"github.com/seven7628/hai-harness/tools"
	"github.com/seven7628/hai-harness/voice"
)

// voiceFrontPrompt 追加在 profile "voice" 的 system prompt 末尾（只给实时语音会话）。
// 供应商前缀稳定性：内容静态、不含 cwd/计数/时间等会话状态。
const voiceFrontPrompt = `## Voice conversation (realtime speech)

You are speaking with the user in a live voice conversation. Spoken replies are synthesized to audio:
- Keep every reply short and spoken: 1–2 sentences, plain words, no markdown lists or tables.
- Quick chat, definitions, opinions, follow-ups on the conversation: answer directly.
- Anything that takes more than a moment, needs tools, files, shell, search, or multiple steps: in the SAME response, first say a brief acknowledgement (e.g. "好，我去处理一下"), then call voice_background with a complete, self-contained task brief. The tool returns immediately with a task_id — do not wait or repeat the task.
- When the background task finishes, its result arrives as a new message. Summarize the outcome for the user in 1–2 spoken sentences; do not read raw logs, file paths, or tool names aloud.
- Never call long-running tools synchronously in a voice turn when voice_background is available.
- If the user asks to cancel or check background work, use agent_interrupt / TaskList.`

// voiceProfile 语音前台 profile：基础仍是 code（完整工具面 + 同一份行为契约），
// 只在末尾追加语音对话规则并标记 voiceFront（触发 voice_background 注册）。
// 不进 profiles 表（普通会话不能 switch_persona 到 voice）。
var voiceProfile = func() personaProfile {
	p := profiles["code"]
	p.name = "voice"
	p.voiceFront = true
	p.systemPrompt = p.systemPrompt + "\n\n" + voiceFrontPrompt
	return p
}()

const voiceBackgroundToolDesc = `Hand a self-contained task to a background agent and return immediately (status "started" + task_id).
Use this in a live voice conversation for anything that takes more than a moment: multi-step work, shell/file operations, web or MCP tools, research.
Before/alongside the call, say one short spoken acknowledgement in the same response. When the task finishes, its result is delivered back to you as a new message; then summarize the outcome briefly for the user.
The task text must be self-contained: the background agent cannot see this conversation.`

type voiceBackgroundTool struct {
	inner *subagent.Tool
	slots *subagent.SlotPool
}

// voiceBackgroundMaxConcurrent 前台同时挂在后台的任务上限（超限直接报错让模型
// 告诉用户先等/取消，而不是阻塞工具调用把整轮语音挂住）。
const voiceBackgroundMaxConcurrent = 3

func newVoiceBackgroundTool(inner *subagent.Tool, slots *subagent.SlotPool) *voiceBackgroundTool {
	return &voiceBackgroundTool{inner: inner, slots: slots}
}

// SlotPool 暴露槽池供装配断言/诊断。
func (t *voiceBackgroundTool) SlotPool() *subagent.SlotPool { return t.slots }

func (t *voiceBackgroundTool) Name() string { return "voice_background" }

func (t *voiceBackgroundTool) Description() string { return voiceBackgroundToolDesc }

func (t *voiceBackgroundTool) Parameters() any {
	return tools.Obj(tools.Map{
		"task": tools.Str("Complete, self-contained task brief for the background agent (it cannot see this conversation)."),
		"name": tools.Map{
			"type": "string", "maxLength": 40,
			"description": "Optional short label (max 40 chars) for the task card; derived from the task when omitted.",
		},
	}, "task")
}

func (t *voiceBackgroundTool) CanParallel() bool { return false }

// ToolTimeout <0 = 不受引擎默认 30s 超时约束（与 subagent.Tool 一致；Call 本身立即返回，
// 实际工作在后台 goroutine）。
func (t *voiceBackgroundTool) ToolTimeout() time.Duration { return -1 }

type voiceBackgroundArgs struct {
	Task string `json:"task"`
	Name string `json:"name"`
}

func (t *voiceBackgroundTool) ValidParams(_ context.Context, _, arguments string) error {
	var a voiceBackgroundArgs
	if err := json.Unmarshal([]byte(arguments), &a); err != nil {
		return fmt.Errorf("voice_background: %w", err)
	}
	if strings.TrimSpace(a.Task) == "" {
		return fmt.Errorf("voice_background: task is required (complete, self-contained brief)")
	}
	if utf8.RuneCountInString(strings.TrimSpace(a.Name)) > 40 {
		return fmt.Errorf("voice_background: name too long (max 40 chars)")
	}
	return nil
}

func (t *voiceBackgroundTool) BeforeCall(context.Context, core.ToolCall) tools.BeforeToolCallResponse {
	return tools.BeforeToolCallResponse{}
}

func (t *voiceBackgroundTool) AfterCall(context.Context, core.ToolCall) {}

func (t *voiceBackgroundTool) Call(ctx context.Context, _, arguments string) (string, error) {
	var a voiceBackgroundArgs
	if err := json.Unmarshal([]byte(arguments), &a); err != nil {
		return "", err
	}
	task := strings.TrimSpace(a.Task)
	if task == "" {
		return "", fmt.Errorf("voice_background: task is required")
	}
	if t.slots != nil && t.slots.InFlight() >= t.slots.Capacity() {
		return "", fmt.Errorf("voice_background: 后台任务已满（最多 %d 个并行），请等一个完成后重试，或用 agent_interrupt 取消", t.slots.Capacity())
	}
	name := strings.TrimSpace(a.Name)
	if name == "" {
		name = voiceBackgroundLabel(task)
	}
	// subagent.Tool 的 schema 是 name+task；这里把可选的 name 补成短标签后复用它的
	// 后台派发链路（Registry 槽 / TaskStarted / TaskEnd / OnTaskDone 全部同一套）。
	innerArgs, err := json.Marshal(map[string]string{"name": name, "task": task})
	if err != nil {
		return "", err
	}
	return t.inner.Call(ctx, "voice_background", string(innerArgs))
}

// voiceBackgroundLabel 从任务文本派生 ≤40 字符的短标签（任务卡展示用）。
func voiceBackgroundLabel(task string) string {
	s := strings.TrimSpace(strings.ReplaceAll(task, "\n", " "))
	rs := []rune(s)
	if len(rs) > 24 {
		rs = rs[:24]
	}
	label := strings.TrimSpace(string(rs))
	if label == "" {
		return "background task"
	}
	return label
}

// attachVoiceBackgroundTool 为语音会话注册 voice_background 工具。
// 后台 loop 用 voice.background.llm（空 = 跟随全局 active）但共享本会话的 ToolEngine。
// 每次 buildLoop/rebuildLoop 都会调（引擎换代后工具必须重新注册）。
func (m *manager) attachVoiceBackgroundTool(bs *bridgeSession, eng *tools.Engine) {
	if m == nil || bs == nil || eng == nil || bs.s == nil {
		return
	}
	ws := bs.runtime
	if ws == nil {
		ws = m.runtime(bs.workspace)
	}
	if ws == nil {
		return
	}
	cfg := m.voiceBackgroundLLMConfigFor()
	prov, model, effort, problems := m.resolveVoiceLLMWithLabel("voice.background.llm", cfg,
		m.provCfg.providerName(), m.preferredModel())
	if effort == "" {
		effort = "low"
	}
	for _, p := range problems {
		bs.emitVoiceError("voice_background_llm_invalid", p)
	}
	bs.voiceBgKey = voiceLLMKey(cfg)
	bgLoop := buildSpawnLoop(eng, bs.workspace, bs.id, m.provCfg, prov, model, effort, ws.skills)
	sessionsRoot := ws.sessionsRoot()
	journalPath := func(taskID string) (string, error) {
		return journalPathFor(sessionsRoot, bs.id, taskID)
	}
	subStore := subagentStateStoreAt(sessionsRoot, bs.id)
	slots := subagent.NewSlotPool(voiceBackgroundMaxConcurrent)
	inner := subagent.NewBackgroundTool(subagent.Spec{
		Name:        "voice_background",
		Description: voiceBackgroundToolDesc,
		Loop:        bgLoop,
		Background:  true,
		MaxDepth:    1,
		Slots:       slots,
		JournalPath: journalPath,
		Store:       subStore,
	}, func() context.Context { return bs.s.Context() }, bs.s.Registry())
	eng.RegisterTool(context.Background(), newVoiceBackgroundTool(inner, slots))
}

// voiceLLMKey 配置指纹（判断 voice.background.llm 变化是否需要重建 loop）。
func voiceLLMKey(cfg voiceLLMConfig) string {
	return strings.TrimSpace(cfg.Provider) + "|" + strings.TrimSpace(cfg.Model) + "|" + strings.TrimSpace(cfg.Effort)
}

// reportTaskResultToVoice 后台任务终态 → 语音 actor 的 background_report 轮。
// 返回 true = 已接管（结果将口语播报；会话忙时 actor 会退避重试）；false =
// 无活跃语音会话 → 调用方回落默认 PushTaskResultUsage（结果进会话历史，不静默丢）。
// actor 侧排队满（maxPendingReports）或重试用尽时发 voice.background.task{phase:"dropped"}。
func (bs *bridgeSession) reportTaskResultToVoice(taskID, name, result, status string, usage core.Usage, err error) bool {
	if bs == nil {
		return false
	}
	vs := bs.currentVoice()
	if vs == nil || vs.closed.Load() {
		return false
	}
	rt := vs.runtime()
	if rt == nil || rt.Terminal() {
		return false
	}
	msg := voice.MsgBackgroundReport{
		TurnID: "turn_report_" + shortRandomToken(), TaskID: taskID, Name: name,
		Result: result, Status: status, Usage: usage,
	}
	if err != nil {
		msg.Error = err.Error()
	}
	if serr := rt.Send(msg); serr != nil {
		fmt.Fprintf(os.Stderr, "✗ voice background report enqueue: %v\n", serr)
		return false
	}
	return true
}
