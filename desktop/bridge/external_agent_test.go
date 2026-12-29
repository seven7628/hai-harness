package main

// external_agent_test.go — 外部智能体（ACP）桥接层端到端单测。
//
// 假 ACP agent 是一个 Node 脚本（stdio JSON-RPC 2.0）；行为由 FAKE_ACP_MODE 环境变量控制。
// 测试覆盖：配置读写/校验、任务 happy path 事件与 reducer 投影、工具行 + 审批往返、
// 任务中断（自有 id 拦截 + 未知 id 回落主 switch）、失败路径（启动即退出 / prompt error）。

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/seven7628/hai-harness/tools"
)

const extFakeAgentScript = `'use strict';
const readline = require('readline');
const mode = process.env.FAKE_ACP_MODE || 'happy';
let currentSessionId = 'fake-session-1';
let resumed = false;
let promptCount = 0;
const send = (obj) => process.stdout.write(JSON.stringify(obj) + '\n');
const result = (id, r) => send({ jsonrpc: '2.0', id, result: r });
const errorResp = (id, code, message) => send({ jsonrpc: '2.0', id, error: { code, message } });
const update = (u) => send({ jsonrpc: '2.0', method: 'session/update', params: { sessionId: currentSessionId, update: u } });
const text = (t) => update({ sessionUpdate: 'agent_message_chunk', content: { type: 'text', text: t } });

let pendingPrompt = null;
let nextAgentReq = 100;
const pending = new Map();

const rl = readline.createInterface({ input: process.stdin, crlfDelay: Infinity });
rl.on('line', (line) => {
  if (!line.trim()) return;
  let msg;
  try { msg = JSON.parse(line); } catch (e) { return; }
  if (!msg.method) {
    const fn = pending.get(msg.id);
    if (fn) { pending.delete(msg.id); fn(msg); }
    return;
  }
  if (msg.method === 'initialize') {
    result(msg.id, { protocolVersion: 1, agentCapabilities: {} });
    return;
  }
  if (msg.method === 'session/new') {
    result(msg.id, { sessionId: currentSessionId });
    return;
  }
  if (msg.method === 'session/resume' || msg.method === 'session/load') {
    if (mode === 'resume_unsupported') {
      errorResp(msg.id, -32601, 'Method not found: ' + msg.method);
      return;
    }
    const p = msg.params || {};
    if (p.sessionId) currentSessionId = p.sessionId;
    resumed = true;
    result(msg.id, {});
    return;
  }
  if (msg.method === 'session/cancel') {
    if (pendingPrompt !== null) {
      result(pendingPrompt, { stopReason: 'cancelled' });
      pendingPrompt = null;
    }
    return;
  }
  if (msg.method !== 'session/prompt') return;
  promptCount++;
  if (mode === 'slow_turns') {
    if (promptCount === 1) {
      setTimeout(() => {
        text('turn1');
        if (pendingPrompt === msg.id) pendingPrompt = null;
        result(msg.id, { stopReason: 'end_turn' });
      }, 400);
      return;
    }
    text('turn2');
    result(msg.id, { stopReason: 'end_turn' });
    return;
  }
  if (mode === 'resume_echo') {
    text('resumed:' + (resumed ? 'yes' : 'no'));
    result(msg.id, { stopReason: 'end_turn' });
    return;
  }

  if (mode === 'slow_cancel') {
    pendingPrompt = msg.id;
    text('waiting');
    return;
  }
  if (mode === 'error') {
    errorResp(msg.id, -32000, 'boom');
    return;
  }
  if (mode === 'elicitation') {
    text('need input');
    const reqId = nextAgentReq++;
    send({
      jsonrpc: '2.0', id: reqId, method: 'elicitation/create',
      params: {
        sessionId: currentSessionId,
        message: 'configure',
        mode: 'form',
        requestedSchema: {
          type: 'object',
          required: ['choice'],
          properties: {
            choice: { type: 'string', title: 'Pick', oneOf: [{ const: 'a', title: 'Alpha' }, { const: 'b', title: 'Beta' }] },
            tags: { type: 'array', title: 'Tags', items: { type: 'string', enum: ['x', 'y'] } },
            note: { type: 'string', description: 'Note text' },
            count: { type: 'integer', title: 'Count' },
            flag: { type: 'boolean', title: 'Flag' }
          }
        }
      }
    });
    pending.set(reqId, (resp) => {
      const r = resp.result || {};
      text('elicit=' + JSON.stringify({ action: r.action, content: r.content === undefined ? null : r.content }));
      result(msg.id, { stopReason: 'end_turn' });
    });
    return;
  }
  if (mode === 'permission') {
    update({
      sessionUpdate: 'tool_call', toolCallId: 'call-1', title: 'bash: ls', name: 'bash',
      kind: 'execute', rawInput: { command: 'ls' }, status: 'pending'
    });
    const reqId = nextAgentReq++;
    send({
      jsonrpc: '2.0', id: reqId, method: 'session/request_permission',
      params: {
        sessionId: currentSessionId,
        toolCall: { toolCallId: 'call-1', title: 'bash: ls', kind: 'execute', rawInput: { command: 'ls' } },
        options: [
          { optionId: 'opt-allow-once', name: 'Allow once', kind: 'allow_once' },
          { optionId: 'opt-allow-always', name: 'Always allow', kind: 'allow_always' },
          { optionId: 'opt-reject-once', name: 'Reject', kind: 'reject_once' },
          { optionId: 'opt-reject-always', name: 'Always reject', kind: 'reject_always' }
        ]
      }
    });
    pending.set(reqId, (resp) => {
      const outcome = (resp.result && resp.result.outcome) || {};
      const opt = outcome.optionId || 'cancelled';
      const allowed = opt.indexOf('allow') >= 0;
      text('decision=' + opt);
      update({
        sessionUpdate: 'tool_call_update', toolCallId: 'call-1',
        status: allowed ? 'completed' : 'failed',
        content: [{ type: 'content', content: { type: 'text', text: 'decision=' + opt } }]
      });
      result(msg.id, { stopReason: 'end_turn' });
    });
    return;
  }
  // happy
  update({ sessionUpdate: 'agent_thought_chunk', content: { type: 'text', text: 'thinking' } });
  text('hello from fake');
  result(msg.id, { stopReason: 'end_turn' });
});

rl.on('close', () => { process.exit(0); });
`

var extCmdIDCounter atomic.Int64

func extNextCmdID() int { return int(extCmdIDCounter.Add(1)) }

func extDispatchCmd(t *testing.T, m *manager, buf *syncBuf, typ string, payload map[string]any) (bool, string, string, map[string]any) {
	t.Helper()
	id := extNextCmdID()
	m.dispatch(cmd(id, typ, payload))
	for _, line := range readAllLines(buf) {
		if line["event_type"] != "command_response" {
			continue
		}
		gotID, _ := line["id"].(float64)
		if int(gotID) != id {
			continue
		}
		ok, _ := line["ok"].(bool)
		errMsg, _ := line["error"].(string)
		code, _ := line["code"].(string)
		data, _ := line["data"].(map[string]any)
		return ok, errMsg, code, data
	}
	t.Fatalf("%s 没有 command_response（id=%d，输出:\n%s）", typ, id, buf.String())
	return false, "", "", nil
}

func extWaitFor(t *testing.T, what string, timeout time.Duration, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("等待超时: %s", what)
}

func extRequireNode(t *testing.T) string {
	t.Helper()
	node, err := exec.LookPath("node")
	if err != nil {
		if v := os.Getenv("GO_CODE_REQUIRE_NODE"); v != "" {
			t.Fatalf("本机没有可用 node，且 GO_CODE_REQUIRE_NODE=%q（CI 不允许静默跳过）: %v", v, err)
		}
		t.Skipf("跳过：本机没有可用 node（%v）", err)
	}
	return node
}

func extWriteFakeScript(t *testing.T) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "fake-acp-agent.js")
	if err := os.WriteFile(path, []byte(extFakeAgentScript), 0o644); err != nil {
		t.Fatalf("write fake agent script: %v", err)
	}
	return path
}

func extSetupFakeAgent(t *testing.T, m *manager, buf *syncBuf, id, mode string) string {
	t.Helper()
	node := extRequireNode(t)
	script := extWriteFakeScript(t)
	ok, errMsg, code, _ := extDispatchCmd(t, m, buf, "external_agents_set", map[string]any{
		"id":      id,
		"name":    "Fake Agent",
		"command": node,
		"args":    []any{script, "   "}, // 空白参数应被清洗掉
		"env":     map[string]any{"FAKE_ACP_MODE": mode},
		"enabled": true,
	})
	if !ok {
		t.Fatalf("external_agents_set 失败: %s (%s)", errMsg, code)
	}
	return script
}

func extFindLineIndex(lines []map[string]any, pred func(map[string]any) bool) int {
	for i, l := range lines {
		if pred(l) {
			return i
		}
	}
	return -1
}

func extStringSlice(v any) []string {
	arr, _ := v.([]any)
	out := make([]string, 0, len(arr))
	for _, item := range arr {
		if s, ok := item.(string); ok {
			out = append(out, s)
		}
	}
	return out
}

func extFindAgent(t *testing.T, data map[string]any, id string) map[string]any {
	t.Helper()
	agents, _ := data["agents"].([]any)
	for _, a := range agents {
		am, ok := a.(map[string]any)
		if ok && str(am, "id") == id {
			return am
		}
	}
	t.Fatalf("agent %q 不在列表里: %v", id, data["agents"])
	return nil
}

func extFindTask(t *testing.T, data map[string]any, taskID string) map[string]any {
	t.Helper()
	tasks, _ := data["tasks"].([]any)
	for _, tv := range tasks {
		tm, ok := tv.(map[string]any)
		if ok && str(tm, "task_id") == taskID {
			return tm
		}
	}
	t.Fatalf("task %q 不在列表里: %v", taskID, data["tasks"])
	return nil
}

func TestExternalAgentsSettingsListSetPersist(t *testing.T) {
	m, buf := testManager(t)

	// 预置无关顶层键 + 一条带未知字段的旧条目（保存后都必须保留）。
	settingsPath := homeCfgPath("settings.json")
	if err := os.MkdirAll(filepath.Dir(settingsPath), 0o700); err != nil {
		t.Fatalf("mkdir settings dir: %v", err)
	}
	initial := `{
  "lang": "zh-CN",
  "provider": {"active": "deepseek"},
  "externalAgents": {
    "custom-legacy": {"enabled": false, "name": "Legacy", "command": "legacy-cmd", "args": [], "future_field": "keep"}
  }
}`
	if err := os.WriteFile(settingsPath, []byte(initial), 0o600); err != nil {
		t.Fatalf("write initial settings: %v", err)
	}

	ok, errMsg, code, data := extDispatchCmd(t, m, buf, "external_agents_list", map[string]any{})
	if !ok {
		t.Fatalf("external_agents_list 失败: %s (%s)", errMsg, code)
	}
	claude := extFindAgent(t, data, "claude-code")
	if str(claude, "source") != "builtin" || str(claude, "icon") != "claude" || str(claude, "command") != "npx" {
		t.Fatalf("claude-code 条目 = %v", claude)
	}
	if boolVal(claude["enabled"]) || str(claude, "status") != "disabled" {
		t.Fatalf("内置条目默认应 disabled: %v", claude)
	}
	if args := extStringSlice(claude["args"]); len(args) != 2 || args[0] != "-y" {
		t.Fatalf("claude-code args = %v", args)
	}
	legacy := extFindAgent(t, data, "custom-legacy")
	if str(legacy, "source") != "custom" || boolVal(legacy["enabled"]) {
		t.Fatalf("legacy 条目 = %v", legacy)
	}

	// 用临时 shell 脚本作为「已安装」命令（不依赖 node）。
	binDir := t.TempDir()
	bin := filepath.Join(binDir, "fake-agent-bin")
	if err := os.WriteFile(bin, []byte("#!/bin/sh\necho 'fake 9.9.9'\n"), 0o755); err != nil {
		t.Fatalf("write fake bin: %v", err)
	}

	// 新建自定义 agent（id 省略 → custom-<slug>），并验证 args 清洗/env/自动批准落盘。
	ok, errMsg, code, data = extDispatchCmd(t, m, buf, "external_agents_set", map[string]any{
		"name":         "My Agent",
		"command":      bin,
		"args":         []any{"--flag", "  "},
		"env":          map[string]any{"FOO": "bar"},
		"enabled":      true,
		"auto_approve": true,
	})
	if !ok {
		t.Fatalf("创建自定义 agent 失败: %s (%s)", errMsg, code)
	}
	custom := extFindAgent(t, data, "custom-my-agent")
	if str(custom, "source") != "custom" || str(custom, "name") != "My Agent" {
		t.Fatalf("自定义 agent = %v", custom)
	}
	if !boolVal(custom["enabled"]) || !boolVal(custom["auto_approve"]) {
		t.Fatalf("enabled/auto_approve 未生效: %v", custom)
	}
	if !boolVal(custom["installed"]) || str(custom, "version") != "fake 9.9.9" || str(custom, "status") != "ready" {
		t.Fatalf("status 应为 ready + version: %v", custom)
	}
	if args := extStringSlice(custom["args"]); len(args) != 1 || args[0] != "--flag" {
		t.Fatalf("args 未清洗: %v", custom["args"])
	}
	env, _ := custom["env"].(map[string]any)
	if env["FOO"] != "bar" {
		t.Fatalf("env = %v", custom["env"])
	}

	// 落盘检查：无关键保留、未知字段保留、externalAgents 内容正确。
	raw, err := os.ReadFile(settingsPath)
	if err != nil {
		t.Fatalf("read settings after save: %v", err)
	}
	var saved struct {
		Lang           string                                `json:"lang"`
		Provider       map[string]any                        `json:"provider"`
		ExternalAgents map[string]map[string]json.RawMessage `json:"externalAgents"`
	}
	if err := json.Unmarshal(raw, &saved); err != nil {
		t.Fatalf("settings.json 坏: %v\n%s", err, raw)
	}
	if saved.Lang != "zh-CN" || saved.Provider["active"] != "deepseek" {
		t.Fatalf("无关顶层键被破坏: %s", raw)
	}
	if _, ok := saved.ExternalAgents["custom-legacy"]["future_field"]; !ok {
		t.Fatalf("旧条目未知字段丢失: %s", raw)
	}
	entry := saved.ExternalAgents["custom-my-agent"]
	if entry == nil {
		t.Fatalf("新条目未落盘: %s", raw)
	}
	var onDisk externalAgentSettings
	if err := json.Unmarshal(mustMarshalMap(t, entry), &onDisk); err != nil {
		t.Fatalf("解析落盘条目失败: %v", err)
	}
	if !onDisk.Enabled || !onDisk.AutoApprove || onDisk.Command != bin || onDisk.Name != "My Agent" {
		t.Fatalf("落盘条目 = %+v", onDisk)
	}
	if len(onDisk.Args) != 1 || onDisk.Args[0] != "--flag" || onDisk.Env["FOO"] != "bar" {
		t.Fatalf("落盘 args/env = %+v", onDisk)
	}

	// 局部更新：只关 enabled，其余字段保留。
	ok, errMsg, code, data = extDispatchCmd(t, m, buf, "external_agents_set", map[string]any{
		"id":      "custom-my-agent",
		"enabled": false,
	})
	if !ok {
		t.Fatalf("更新自定义 agent 失败: %s (%s)", errMsg, code)
	}
	custom = extFindAgent(t, data, "custom-my-agent")
	if boolVal(custom["enabled"]) || str(custom, "status") != "disabled" || str(custom, "command") != bin {
		t.Fatalf("局部更新结果 = %v", custom)
	}
	if !boolVal(custom["auto_approve"]) {
		t.Fatalf("未触碰的字段被重置: %v", custom)
	}

	// 内置条目启用（只传 id+enabled）：catalog 默认 command/args 保留。
	ok, errMsg, code, data = extDispatchCmd(t, m, buf, "external_agents_set", map[string]any{
		"id":      "claude-code",
		"enabled": true,
	})
	if !ok {
		t.Fatalf("更新内置条目失败: %s (%s)", errMsg, code)
	}
	claude = extFindAgent(t, data, "claude-code")
	if !boolVal(claude["enabled"]) || str(claude, "command") != "npx" {
		t.Fatalf("内置条目更新结果 = %v", claude)
	}
	if args := extStringSlice(claude["args"]); len(args) != 2 || args[0] != "-y" {
		t.Fatalf("内置条目 args 丢失: %v", claude["args"])
	}

	// 校验错误（不落盘、不破坏现有配置）。
	badCases := []struct {
		name    string
		payload map[string]any
	}{
		{"unknown id without name+command", map[string]any{"id": "nope"}},
		{"custom missing command", map[string]any{"id": "custom-x", "name": "X"}},
		{"enable builtin with empty command", map[string]any{"id": "gemini", "enabled": true, "command": ""}},
		{"args wrong type", map[string]any{"id": "custom-my-agent", "args": "not-an-array"}},
		{"env wrong value type", map[string]any{"id": "custom-my-agent", "env": map[string]any{"K": 1}}},
		{"enabled wrong type", map[string]any{"id": "custom-my-agent", "enabled": "yes"}},
	}
	for _, tc := range badCases {
		ok, errMsg, code, _ = extDispatchCmd(t, m, buf, "external_agents_set", tc.payload)
		if ok || code != "invalid_argument" || errMsg == "" {
			t.Fatalf("%s: ok=%v code=%q err=%q", tc.name, ok, code, errMsg)
		}
	}

	// refresh 与 list 同形状；失败校验未修改现有状态。
	ok, errMsg, code, data = extDispatchCmd(t, m, buf, "external_agents_refresh", map[string]any{})
	if !ok {
		t.Fatalf("external_agents_refresh 失败: %s (%s)", errMsg, code)
	}
	if _, ok := data["agents"]; !ok {
		t.Fatalf("refresh data 缺 agents: %v", data)
	}
	if _, ok := data["tasks"]; !ok {
		t.Fatalf("refresh data 缺 tasks: %v", data)
	}
	gemini := extFindAgent(t, data, "gemini")
	if boolVal(gemini["enabled"]) {
		t.Fatalf("校验失败却修改了 gemini: %v", gemini)
	}
	custom = extFindAgent(t, data, "custom-my-agent")
	if boolVal(custom["enabled"]) {
		t.Fatalf("校验失败却修改了 custom: %v", custom)
	}
}

func mustMarshalMap(t *testing.T, m map[string]json.RawMessage) []byte {
	t.Helper()
	b, err := json.Marshal(m)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	return b
}

func TestExternalAgentTaskHappyPath(t *testing.T) {
	m, buf := testManager(t)
	ws := t.TempDir()
	sid := newSessionID(t, m, buf, ws)
	extSetupFakeAgent(t, m, buf, "fake", "happy")

	ok, errMsg, code, data := extDispatchCmd(t, m, buf, "external_agent_task", map[string]any{
		"workspace": ws, "session_id": sid, "agent_id": "fake",
		"prompt": "say hi", "title": "greeting",
	})
	if !ok {
		t.Fatalf("external_agent_task 失败: %s (%s)", errMsg, code)
	}
	taskID := str(data, "task_id")
	if !strings.HasPrefix(taskID, "task-") || len(taskID) != len("task-")+8 {
		t.Fatalf("task_id = %q", taskID)
	}
	if str(data, "agent_id") != "fake" || !strings.Contains(str(data, "name"), "greeting") {
		t.Fatalf("task response = %v", data)
	}

	extWaitFor(t, "task_end", 5*time.Second, func() bool {
		for _, l := range readAllLines(buf) {
			if l["event_type"] == "task_end" && str(l, "task_id") == taskID {
				return true
			}
		}
		return false
	})

	lines := readAllLines(buf)
	runID := "extrun-" + taskID
	var taskStarted, agentStart, agentEnd, taskEnd map[string]any
	var contentTexts []string
	var firstChunk map[string]any
	var sawReasoning bool
	for _, l := range lines {
		switch l["event_type"] {
		case "task_started":
			if str(l, "task_id") == taskID {
				taskStarted = l
			}
		case "agent_start":
			if str(l, "task_id") == taskID {
				agentStart = l
			}
		case "content_chunk":
			if str(l, "agent_task_id") == taskID {
				if firstChunk == nil {
					firstChunk = l
				}
				contentTexts = append(contentTexts, str(l, "content"))
			}
		case "reasoning_chunk":
			if str(l, "agent_task_id") == taskID && str(l, "content") == "thinking" {
				sawReasoning = true
			}
		case "agent_end":
			if str(l, "task_id") == taskID {
				agentEnd = l
			}
		case "task_end":
			if str(l, "task_id") == taskID {
				taskEnd = l
			}
		}
	}
	if taskStarted == nil || agentStart == nil || agentEnd == nil || taskEnd == nil {
		t.Fatalf("缺少任务事件: task_started=%v agent_start=%v agent_end=%v task_end=%v\n%s",
			taskStarted != nil, agentStart != nil, agentEnd != nil, taskEnd != nil, buf.String())
	}
	if str(taskStarted, "tool_name") != "external_agent" || str(taskStarted, "status") != "running" || !boolVal(taskStarted["async"]) {
		t.Fatalf("task_started = %v", taskStarted)
	}
	if !strings.Contains(str(taskStarted, "name"), "Fake Agent") || !strings.Contains(str(taskStarted, "name"), "greeting") {
		t.Fatalf("task_started.name = %q", str(taskStarted, "name"))
	}
	if str(agentStart, "run_id") != runID || floatNum(agentStart, "depth", 0) != 1 ||
		str(agentStart, "model") != "Fake Agent" || str(agentStart, "content") != "say hi" {
		t.Fatalf("agent_start = %v", agentStart)
	}
	if strings.Join(contentTexts, "") != "hello from fake" {
		t.Fatalf("content chunks = %q", strings.Join(contentTexts, ""))
	}
	if firstChunk == nil || str(firstChunk, "run_id") != runID || floatNum(firstChunk, "sequence", 0) != 1 ||
		str(firstChunk, "request_id") != "ext-1" {
		t.Fatalf("first content_chunk = %v", firstChunk)
	}
	if !sawReasoning {
		t.Fatal("missing reasoning_chunk")
	}
	if str(agentEnd, "run_id") != runID || str(agentEnd, "finish_reason") != "stop" ||
		str(agentEnd, "content") != "hello from fake" || str(agentEnd, "error") != "" {
		t.Fatalf("agent_end = %v", agentEnd)
	}
	if str(taskEnd, "status") != "completed" || str(taskEnd, "result") != "hello from fake" || str(taskEnd, "error") != "" {
		t.Fatalf("task_end = %v", taskEnd)
	}

	// 事件顺序：task_started < agent_start < content_chunk < agent_end < task_end
	idxTaskStarted := extFindLineIndex(lines, func(l map[string]any) bool {
		return l["event_type"] == "task_started" && str(l, "task_id") == taskID
	})
	idxAgentStart := extFindLineIndex(lines, func(l map[string]any) bool {
		return l["event_type"] == "agent_start" && str(l, "task_id") == taskID
	})
	idxChunk := extFindLineIndex(lines, func(l map[string]any) bool {
		return l["event_type"] == "content_chunk" && str(l, "agent_task_id") == taskID
	})
	idxAgentEnd := extFindLineIndex(lines, func(l map[string]any) bool {
		return l["event_type"] == "agent_end" && str(l, "task_id") == taskID
	})
	idxTaskEnd := extFindLineIndex(lines, func(l map[string]any) bool {
		return l["event_type"] == "task_end" && str(l, "task_id") == taskID
	})
	if !(idxTaskStarted >= 0 && idxTaskStarted < idxAgentStart && idxAgentStart < idxChunk &&
		idxChunk < idxAgentEnd && idxAgentEnd < idxTaskEnd) {
		t.Fatalf("事件顺序不对: task_started=%d agent_start=%d chunk=%d agent_end=%d task_end=%d",
			idxTaskStarted, idxAgentStart, idxChunk, idxAgentEnd, idxTaskEnd)
	}

	// reducer 投影：agent 卡片带 task_id 且状态 completed。
	bs := m.get(ws, sid)
	if bs == nil || bs.reducer == nil {
		t.Fatal("session reducer unavailable")
	}
	snap := bs.reducer.Snapshot()
	foundCard := false
	for i := range snap.Blocks {
		b := snap.Blocks[i]
		if b.Kind == blockKindAgent && b.TaskID == taskID {
			foundCard = true
			if b.Status != statusCompleted {
				t.Fatalf("agent card status = %q, want completed", b.Status)
			}
			if !strings.Contains(b.Label, "Fake Agent") {
				t.Fatalf("agent card label = %q", b.Label)
			}
		}
	}
	if !foundCard {
		t.Fatalf("reducer snapshot 缺少 task_id=%s 的 agent 卡片", taskID)
	}

	// external_agents_list.tasks 包含已结束任务。
	ok, errMsg, code, data = extDispatchCmd(t, m, buf, "external_agents_list", map[string]any{})
	if !ok {
		t.Fatalf("external_agents_list 失败: %s (%s)", errMsg, code)
	}
	taskInfo := extFindTask(t, data, taskID)
	if str(taskInfo, "status") != "completed" || str(taskInfo, "agent_id") != "fake" {
		t.Fatalf("task info = %v", taskInfo)
	}
}

func TestExternalAgentTaskPermissionApprove(t *testing.T) {
	m, buf := testManager(t)
	ws := t.TempDir()
	sid := newSessionID(t, m, buf, ws)
	extSetupFakeAgent(t, m, buf, "fake", "permission")

	ok, errMsg, code, data := extDispatchCmd(t, m, buf, "external_agent_task", map[string]any{
		"workspace": ws, "session_id": sid, "agent_id": "fake", "prompt": "run ls",
	})
	if !ok {
		t.Fatalf("external_agent_task 失败: %s (%s)", errMsg, code)
	}
	taskID := str(data, "task_id")
	runID := "extrun-" + taskID

	var approvalReq map[string]any
	extWaitFor(t, "tool_approval_requested", 5*time.Second, func() bool {
		for _, l := range readAllLines(buf) {
			if l["event_type"] == "tool_approval_requested" && str(l, "agent_task_id") == taskID {
				approvalReq = l
				return true
			}
		}
		return false
	})
	callID := str(approvalReq, "id")
	if callID != "ext-"+taskID+"-call-1" {
		t.Fatalf("approval id = %q", callID)
	}
	if !strings.HasPrefix(str(approvalReq, "name"), "external.fake.") || str(approvalReq, "run_id") != runID {
		t.Fatalf("approval event = %v", approvalReq)
	}
	if str(approvalReq, "arguments") != `{"command":"ls"}` {
		t.Fatalf("approval arguments = %q", str(approvalReq, "arguments"))
	}

	ok, errMsg, code, _ = extDispatchCmd(t, m, buf, "approve", map[string]any{
		"workspace": ws, "session_id": sid, "id": callID, "approve": true,
	})
	if !ok {
		t.Fatalf("approve 命令失败: %s (%s)", errMsg, code)
	}

	extWaitFor(t, "task_end", 5*time.Second, func() bool {
		for _, l := range readAllLines(buf) {
			if l["event_type"] == "task_end" && str(l, "task_id") == taskID {
				return true
			}
		}
		return false
	})
	lines := readAllLines(buf)
	var toolStart, approvalResolved, toolResponse, taskEnd map[string]any
	var contentText string
	for _, l := range lines {
		switch l["event_type"] {
		case "tool_run_start":
			if str(l, "agent_task_id") == taskID {
				toolStart = l
			}
		case "tool_approval_resolved":
			if str(l, "id") == callID {
				approvalResolved = l
			}
		case "tool_run_end":
			if str(l, "agent_task_id") == taskID {
				toolResponse = l
			}
		case "task_end":
			if str(l, "task_id") == taskID {
				taskEnd = l
			}
		case "content_chunk":
			if str(l, "agent_task_id") == taskID {
				contentText += str(l, "content")
			}
		}
	}
	if toolStart == nil || toolStart["id"] != callID || str(toolStart, "name") != "bash" ||
		str(toolStart, "arguments") != `{"command":"ls"}` || str(toolStart, "run_id") != runID {
		t.Fatalf("tool_run_start = %v", toolStart)
	}
	if approvalResolved == nil || str(approvalResolved, "decision") != "approved" ||
		str(approvalResolved, "name") != str(approvalReq, "name") {
		t.Fatalf("tool_approval_resolved = %v", approvalResolved)
	}
	if toolResponse == nil || toolResponse["id"] != callID || boolVal(toolResponse["is_error"]) ||
		!strings.Contains(str(toolResponse, "result"), "decision=opt-allow-once") {
		t.Fatalf("tool_run_end = %v", toolResponse)
	}
	if !strings.Contains(contentText, "decision=opt-allow-once") {
		t.Fatalf("content chunks = %q", contentText)
	}
	if taskEnd == nil || str(taskEnd, "status") != "completed" {
		t.Fatalf("task_end = %v", taskEnd)
	}

	idxToolStart := extFindLineIndex(lines, func(l map[string]any) bool {
		return l["event_type"] == "tool_run_start" && str(l, "id") == callID
	})
	idxReq := extFindLineIndex(lines, func(l map[string]any) bool {
		return l["event_type"] == "tool_approval_requested" && str(l, "id") == callID
	})
	idxResolved := extFindLineIndex(lines, func(l map[string]any) bool {
		return l["event_type"] == "tool_approval_resolved" && str(l, "id") == callID
	})
	idxResp := extFindLineIndex(lines, func(l map[string]any) bool {
		return l["event_type"] == "tool_run_end" && str(l, "id") == callID
	})
	if !(idxToolStart >= 0 && idxToolStart < idxReq && idxReq < idxResolved && idxResolved < idxResp) {
		t.Fatalf("审批事件顺序不对: tool_start=%d req=%d resolved=%d resp=%d",
			idxToolStart, idxReq, idxResolved, idxResp)
	}
}

func TestExternalAgentTaskPermissionReject(t *testing.T) {
	m, buf := testManager(t)
	ws := t.TempDir()
	sid := newSessionID(t, m, buf, ws)
	extSetupFakeAgent(t, m, buf, "fake", "permission")

	ok, errMsg, code, data := extDispatchCmd(t, m, buf, "external_agent_task", map[string]any{
		"workspace": ws, "session_id": sid, "agent_id": "fake", "prompt": "run ls",
	})
	if !ok {
		t.Fatalf("external_agent_task 失败: %s (%s)", errMsg, code)
	}
	taskID := str(data, "task_id")

	var approvalReq map[string]any
	extWaitFor(t, "tool_approval_requested", 5*time.Second, func() bool {
		for _, l := range readAllLines(buf) {
			if l["event_type"] == "tool_approval_requested" && str(l, "agent_task_id") == taskID {
				approvalReq = l
				return true
			}
		}
		return false
	})
	callID := str(approvalReq, "id")
	ok, errMsg, code, _ = extDispatchCmd(t, m, buf, "approve", map[string]any{
		"workspace": ws, "session_id": sid, "id": callID, "approve": false,
	})
	if !ok {
		t.Fatalf("approve 命令失败: %s (%s)", errMsg, code)
	}
	extWaitFor(t, "task_end", 5*time.Second, func() bool {
		for _, l := range readAllLines(buf) {
			if l["event_type"] == "task_end" && str(l, "task_id") == taskID {
				return true
			}
		}
		return false
	})
	var resolved, toolResp map[string]any
	for _, l := range readAllLines(buf) {
		switch l["event_type"] {
		case "tool_approval_resolved":
			if str(l, "id") == callID {
				resolved = l
			}
		case "tool_run_end":
			if str(l, "agent_task_id") == taskID {
				toolResp = l
			}
		}
	}
	if resolved == nil || str(resolved, "decision") != "denied" {
		t.Fatalf("resolved = %v", resolved)
	}
	if toolResp == nil || !boolVal(toolResp["is_error"]) ||
		!strings.Contains(str(toolResp, "result"), "decision=opt-reject-once") {
		t.Fatalf("tool response = %v", toolResp)
	}
}

func TestExternalAgentTaskInterrupt(t *testing.T) {
	m, buf := testManager(t)
	ws := t.TempDir()
	sid := newSessionID(t, m, buf, ws)
	extSetupFakeAgent(t, m, buf, "fake", "slow_cancel")

	ok, errMsg, code, data := extDispatchCmd(t, m, buf, "external_agent_task", map[string]any{
		"workspace": ws, "session_id": sid, "agent_id": "fake", "prompt": "wait forever",
	})
	if !ok {
		t.Fatalf("external_agent_task 失败: %s (%s)", errMsg, code)
	}
	taskID := str(data, "task_id")

	extWaitFor(t, "agent waiting", 5*time.Second, func() bool {
		for _, l := range readAllLines(buf) {
			if l["event_type"] == "content_chunk" && str(l, "agent_task_id") == taskID && str(l, "content") == "waiting" {
				return true
			}
		}
		return false
	})

	ok, errMsg, code, data = extDispatchCmd(t, m, buf, "external_agents_list", map[string]any{})
	if !ok {
		t.Fatalf("external_agents_list 失败: %s (%s)", errMsg, code)
	}
	if st := str(extFindTask(t, data, taskID), "status"); st != "running" {
		t.Fatalf("任务运行中状态 = %q", st)
	}

	ok, errMsg, code, data = extDispatchCmd(t, m, buf, "interrupt_task", map[string]any{
		"workspace": ws, "session_id": sid, "task_id": taskID,
	})
	if !ok {
		t.Fatalf("interrupt_task 自有任务失败: %s (%s)", errMsg, code)
	}
	if str(data, "task_id") != taskID {
		t.Fatalf("interrupt_task data = %v", data)
	}

	var agentEnd, taskEnd map[string]any
	extWaitFor(t, "interrupted task_end", 6*time.Second, func() bool {
		for _, l := range readAllLines(buf) {
			if l["event_type"] == "task_end" && str(l, "task_id") == taskID {
				taskEnd = l
				return true
			}
		}
		return false
	})
	for _, l := range readAllLines(buf) {
		if l["event_type"] == "agent_end" && str(l, "task_id") == taskID {
			agentEnd = l
		}
	}
	if agentEnd == nil || str(agentEnd, "finish_reason") != "abort" {
		t.Fatalf("agent_end = %v", agentEnd)
	}
	if str(taskEnd, "status") != "interrupted" || str(taskEnd, "error") != "" {
		t.Fatalf("task_end = %v", taskEnd)
	}

	ok, _, _, data = extDispatchCmd(t, m, buf, "external_agents_list", map[string]any{})
	if st := str(extFindTask(t, data, taskID), "status"); st != "interrupted" {
		t.Fatalf("中断后任务状态 = %q", st)
	}

	// 未知 task id 必须回落主 switch（session.InterruptTask → registry not found → ok:false）。
	ok, errMsg, _, _ = extDispatchCmd(t, m, buf, "interrupt_task", map[string]any{
		"workspace": ws, "session_id": sid, "task_id": "task-zzzzzzzz",
	})
	if ok || errMsg == "" {
		t.Fatalf("未知 task id 应回落并报错: ok=%v err=%q", ok, errMsg)
	}
}

func TestExternalAgentTaskSpawnFailure(t *testing.T) {
	m, buf := testManager(t)
	ws := t.TempDir()
	sid := newSessionID(t, m, buf, ws)

	// 可执行文件但立刻退出：探测看得到命令（--version 失败被忽略），spawn 后握手失败。
	bin := filepath.Join(t.TempDir(), "crash-agent")
	if err := os.WriteFile(bin, []byte("#!/bin/sh\nexit 3\n"), 0o755); err != nil {
		t.Fatalf("write crash script: %v", err)
	}
	ok, errMsg, code, _ := extDispatchCmd(t, m, buf, "external_agents_set", map[string]any{
		"id": "crash", "name": "Crash Agent", "command": bin, "enabled": true,
	})
	if !ok {
		t.Fatalf("external_agents_set 失败: %s (%s)", errMsg, code)
	}
	ok, errMsg, code, data := extDispatchCmd(t, m, buf, "external_agent_task", map[string]any{
		"workspace": ws, "session_id": sid, "agent_id": "crash", "prompt": "hi",
	})
	if !ok {
		t.Fatalf("external_agent_task 失败: %s (%s)", errMsg, code)
	}
	taskID := str(data, "task_id")

	var taskEnd, agentEnd map[string]any
	extWaitFor(t, "failed task_end", 5*time.Second, func() bool {
		for _, l := range readAllLines(buf) {
			if l["event_type"] == "task_end" && str(l, "task_id") == taskID {
				taskEnd = l
				return true
			}
		}
		return false
	})
	for _, l := range readAllLines(buf) {
		if l["event_type"] == "agent_end" && str(l, "task_id") == taskID {
			agentEnd = l
		}
	}
	if str(taskEnd, "status") != "failed" || str(taskEnd, "error") == "" {
		t.Fatalf("task_end = %v", taskEnd)
	}
	if agentEnd == nil || str(agentEnd, "finish_reason") != "error" || str(agentEnd, "error") == "" ||
		str(agentEnd, "error_kind") != "external_error" {
		t.Fatalf("agent_end = %v", agentEnd)
	}
}

func TestExternalAgentTaskPromptError(t *testing.T) {
	m, buf := testManager(t)
	ws := t.TempDir()
	sid := newSessionID(t, m, buf, ws)
	extSetupFakeAgent(t, m, buf, "fake", "error")

	ok, errMsg, code, data := extDispatchCmd(t, m, buf, "external_agent_task", map[string]any{
		"workspace": ws, "session_id": sid, "agent_id": "fake", "prompt": "hi",
	})
	if !ok {
		t.Fatalf("external_agent_task 失败: %s (%s)", errMsg, code)
	}
	taskID := str(data, "task_id")
	var taskEnd map[string]any
	extWaitFor(t, "failed task_end", 5*time.Second, func() bool {
		for _, l := range readAllLines(buf) {
			if l["event_type"] == "task_end" && str(l, "task_id") == taskID {
				taskEnd = l
				return true
			}
		}
		return false
	})
	if str(taskEnd, "status") != "failed" || !strings.Contains(str(taskEnd, "error"), "boom") {
		t.Fatalf("task_end = %v", taskEnd)
	}
}

func TestExternalAgentTaskValidationErrors(t *testing.T) {
	m, buf := testManager(t)
	ws := t.TempDir()
	sid := newSessionID(t, m, buf, ws)

	ok, errMsg, code, _ := extDispatchCmd(t, m, buf, "external_agents_set", map[string]any{
		"id": "missing-bin", "name": "Missing", "command": "definitely-not-installed-ext-agent-zzz", "enabled": true,
	})
	if !ok {
		t.Fatalf("external_agents_set 失败: %s (%s)", errMsg, code)
	}

	cases := []struct {
		name    string
		payload map[string]any
		want    string
	}{
		{
			name: "session_not_found",
			payload: map[string]any{
				"workspace": ws, "session_id": "s-nope", "agent_id": "fake", "prompt": "hi",
			},
			want: "session_not_found",
		},
		{
			name: "agent_not_found",
			payload: map[string]any{
				"workspace": ws, "session_id": sid, "agent_id": "no-such-agent", "prompt": "hi",
			},
			want: "agent_not_found",
		},
		{
			name: "agent_not_enabled",
			payload: map[string]any{
				"workspace": ws, "session_id": sid, "agent_id": "gemini", "prompt": "hi",
			},
			want: "agent_not_enabled",
		},
		{
			name: "agent_not_available",
			payload: map[string]any{
				"workspace": ws, "session_id": sid, "agent_id": "missing-bin", "prompt": "hi",
			},
			want: "agent_not_available",
		},
	}
	for _, tc := range cases {
		ok, msg, gotCode, _ := extDispatchCmd(t, m, buf, "external_agent_task", tc.payload)
		if ok || gotCode != tc.want || msg == "" {
			t.Fatalf("%s: ok=%v code=%q msg=%q (want %q)", tc.name, ok, gotCode, msg, tc.want)
		}
	}

	// prompt 为空（agent 可用时）→ bad_request。用 sh 脚本作为已安装命令。
	bin := filepath.Join(t.TempDir(), "ok-agent")
	if err := os.WriteFile(bin, []byte("#!/bin/sh\necho 'ok 1.0'\n"), 0o755); err != nil {
		t.Fatalf("write bin: %v", err)
	}
	ok, errMsg, code, _ = extDispatchCmd(t, m, buf, "external_agents_set", map[string]any{
		"id": "ok-agent", "name": "OK", "command": bin, "enabled": true,
	})
	if !ok {
		t.Fatalf("external_agents_set failed: %s (%s)", errMsg, code)
	}
	ok, msg, gotCode, _ := extDispatchCmd(t, m, buf, "external_agent_task", map[string]any{
		"workspace": ws, "session_id": sid, "agent_id": "ok-agent", "prompt": "   ",
	})
	if ok || gotCode != "bad_request" || msg == "" {
		t.Fatalf("bad_request: ok=%v code=%q msg=%q", ok, gotCode, msg)
	}
}
func extHasAgent(data map[string]any, id string) bool {
	agents, _ := data["agents"].([]any)
	for _, a := range agents {
		if am, ok := a.(map[string]any); ok && str(am, "id") == id {
			return true
		}
	}
	return false
}

func TestExternalAgentsSetRemoveAndValidation(t *testing.T) {
	m, buf := testManager(t)
	settingsPath := homeCfgPath("settings.json")
	if err := os.MkdirAll(filepath.Dir(settingsPath), 0o700); err != nil {
		t.Fatalf("mkdir settings dir: %v", err)
	}
	initial := `{
  "lang": "zh-CN",
  "externalAgents": {
    "custom-legacy": {"enabled": false, "name": "Legacy", "command": "legacy-cmd", "args": [], "future_field": "keep"}
  }
}`
	if err := os.WriteFile(settingsPath, []byte(initial), 0o600); err != nil {
		t.Fatalf("write initial settings: %v", err)
	}
	bin := filepath.Join(t.TempDir(), "fake-agent-bin")
	if err := os.WriteFile(bin, []byte("#!/bin/sh\necho 'fake 9.9.9'\n"), 0o755); err != nil {
		t.Fatalf("write fake bin: %v", err)
	}
	ok, errMsg, code, data := extDispatchCmd(t, m, buf, "external_agents_set", map[string]any{
		"id": "custom-rm", "name": "Remove Me", "command": bin, "enabled": true,
		"env": map[string]any{"FOO": "bar"},
	})
	if !ok {
		t.Fatalf("create custom failed: %s (%s)", errMsg, code)
	}
	if !extHasAgent(data, "custom-rm") {
		t.Fatalf("custom-rm missing after create: %v", data["agents"])
	}
	ok, errMsg, code, _ = extDispatchCmd(t, m, buf, "external_agents_set", map[string]any{
		"id": "claude-code", "enabled": true,
	})
	if !ok {
		t.Fatalf("enable builtin failed: %s (%s)", errMsg, code)
	}

	// remove custom → gone from list + settings; unrelated keys / legacy unknown field preserved
	ok, errMsg, code, data = extDispatchCmd(t, m, buf, "external_agents_set", map[string]any{
		"id": "custom-rm", "remove": true,
	})
	if !ok {
		t.Fatalf("remove custom failed: %s (%s)", errMsg, code)
	}
	if extHasAgent(data, "custom-rm") {
		t.Fatalf("custom-rm still listed after remove: %v", data["agents"])
	}
	raw, err := os.ReadFile(settingsPath)
	if err != nil {
		t.Fatalf("read settings: %v", err)
	}
	var saved struct {
		Lang           string                                `json:"lang"`
		ExternalAgents map[string]map[string]json.RawMessage `json:"externalAgents"`
	}
	if err := json.Unmarshal(raw, &saved); err != nil {
		t.Fatalf("settings.json bad: %v\n%s", err, raw)
	}
	if saved.Lang != "zh-CN" {
		t.Fatalf("unrelated key lost: %s", raw)
	}
	if _, exists := saved.ExternalAgents["custom-rm"]; exists {
		t.Fatalf("custom-rm still on disk: %s", raw)
	}
	if _, exists := saved.ExternalAgents["custom-legacy"]["future_field"]; !exists {
		t.Fatalf("legacy future_field lost on remove: %s", raw)
	}

	// unknown id is idempotent (ok, not an error, file untouched)
	ok, errMsg, code, _ = extDispatchCmd(t, m, buf, "external_agents_set", map[string]any{
		"id": "no-such-agent-zzz", "remove": true,
	})
	if !ok {
		t.Fatalf("idempotent remove failed: %s (%s)", errMsg, code)
	}

	// removing a builtin override reverts to catalog defaults (disabled, command npx)
	ok, errMsg, code, data = extDispatchCmd(t, m, buf, "external_agents_set", map[string]any{
		"id": "claude-code", "remove": true,
	})
	if !ok {
		t.Fatalf("remove builtin override failed: %s (%s)", errMsg, code)
	}
	claude := extFindAgent(t, data, "claude-code")
	if boolVal(claude["enabled"]) || str(claude, "status") != "disabled" || str(claude, "command") != "npx" {
		t.Fatalf("builtin override not reset: %v", claude)
	}

	// validation errors
	badCases := []struct {
		name    string
		payload map[string]any
	}{
		{"remove without id", map[string]any{"remove": true}},
		{"remove wrong type", map[string]any{"id": "custom-rm", "remove": "yes"}},
		{"reserved id hai", map[string]any{"id": "hai", "name": "Hai", "command": bin}},
		{"env key with =", map[string]any{"id": "custom-bad-env", "name": "BadEnv", "command": bin, "env": map[string]any{"A=B": "v"}}},
		{"args with NUL", map[string]any{"id": "custom-bad-arg", "name": "BadArg", "command": bin, "args": []any{"a\x00b"}}},
	}
	for _, tc := range badCases {
		ok, errMsg, code, _ = extDispatchCmd(t, m, buf, "external_agents_set", tc.payload)
		if ok || code != "invalid_argument" || errMsg == "" {
			t.Fatalf("%s: ok=%v code=%q err=%q", tc.name, ok, code, errMsg)
		}
	}
}

func TestExternalAgentTaskElicitationRoundtrip(t *testing.T) {
	m, buf := testManager(t)
	ws := t.TempDir()
	sid := newSessionID(t, m, buf, ws)
	extSetupFakeAgent(t, m, buf, "fake", "elicitation")

	ok, errMsg, code, data := extDispatchCmd(t, m, buf, "external_agent_task", map[string]any{
		"workspace": ws, "session_id": sid, "agent_id": "fake", "prompt": "configure me",
	})
	if !ok {
		t.Fatalf("external_agent_task failed: %s (%s)", errMsg, code)
	}
	taskID := str(data, "task_id")
	runID := "extrun-" + taskID

	var ask map[string]any
	extWaitFor(t, "ask_user_question", 5*time.Second, func() bool {
		for _, l := range readAllLines(buf) {
			if l["event_type"] == "ask_user_question" && str(l, "agent_task_id") == taskID {
				ask = l
				return true
			}
		}
		return false
	})
	if str(ask, "id") != "extq-"+taskID+"-1" || str(ask, "run_id") != runID {
		t.Fatalf("ask_user_question envelope = %v", ask)
	}
	if n, _ := ask["timeout_ms"].(float64); n <= 0 {
		t.Fatalf("timeout_ms should mirror QuestionWaiter timeout: %v", ask["timeout_ms"])
	}
	rawQs, _ := ask["questions"].([]any)
	if len(rawQs) != 5 {
		t.Fatalf("question count = %d, want 5: %v", len(rawQs), rawQs)
	}
	byID := map[string]map[string]any{}
	for _, rq := range rawQs {
		q, _ := rq.(map[string]any)
		byID[str(q, "id")] = q
	}
	if q := byID["choice"]; q == nil || str(q, "question") != "Pick" || boolVal(q["multi"]) {
		t.Fatalf("choice question = %v", q)
	}
	optLabels := func(q map[string]any) []string {
		raw, _ := q["options"].([]any)
		out := make([]string, 0, len(raw))
		for _, o := range raw {
			if om, ok := o.(map[string]any); ok {
				out = append(out, str(om, "label"))
			}
		}
		return out
	}
	if labels := optLabels(byID["choice"]); strings.Join(labels, ",") != "Alpha,Beta" {
		t.Fatalf("choice options = %v", labels)
	}
	if tags := byID["tags"]; tags == nil || !boolVal(tags["multi"]) {
		t.Fatalf("tags question = %v", tags)
	} else if labels := optLabels(tags); strings.Join(labels, ",") != "x,y" {
		t.Fatalf("tags options = %v", labels)
	}
	if note := byID["note"]; note == nil || str(note, "question") != "Note text" || len(optLabels(note)) != 0 {
		t.Fatalf("note question = %v", note)
	}
	if count := byID["count"]; count == nil || str(count, "question") != "Count" {
		t.Fatalf("count question = %v", count)
	}
	if flag := byID["flag"]; flag == nil || str(flag, "kind") != "confirm" {
		t.Fatalf("flag question = %v", flag)
	}

	batchID := str(ask, "id")
	ok, errMsg, code, _ = extDispatchCmd(t, m, buf, "answer_question", map[string]any{
		"workspace": ws, "session_id": sid, "batch_id": batchID,
		"answers": []any{
			map[string]any{"question_id": "choice", "answer": "Beta", "value": map[string]any{"option": "1", "label": "Beta"}},
			map[string]any{"question_id": "tags", "answer": "x；y", "value": map[string]any{"options": []any{"0", "1"}, "labels": []any{"x", "y"}}},
			map[string]any{"question_id": "note", "answer": "hello"},
			map[string]any{"question_id": "count", "answer": "3", "value": map[string]any{"text": "3"}},
			map[string]any{"question_id": "flag", "answer": "是", "value": map[string]any{"ok": true}},
		},
	})
	if !ok {
		t.Fatalf("answer_question failed: %s (%s)", errMsg, code)
	}

	var taskEnd map[string]any
	extWaitFor(t, "task_end", 5*time.Second, func() bool {
		for _, l := range readAllLines(buf) {
			if l["event_type"] == "task_end" && str(l, "task_id") == taskID {
				taskEnd = l
				return true
			}
		}
		return false
	})
	if str(taskEnd, "status") != "completed" {
		t.Fatalf("task_end = %v", taskEnd)
	}
	var combined strings.Builder
	for _, l := range readAllLines(buf) {
		if l["event_type"] == "content_chunk" && str(l, "agent_task_id") == taskID {
			combined.WriteString(str(l, "content"))
		}
	}
	text := combined.String()
	idx := strings.Index(text, "elicit=")
	if idx < 0 {
		t.Fatalf("agent response missing elicit payload: %q", text)
	}
	payloadStr := strings.TrimSpace(text[idx+len("elicit="):])
	var got struct {
		Action  string         `json:"action"`
		Content map[string]any `json:"content"`
	}
	if err := json.Unmarshal([]byte(payloadStr), &got); err != nil {
		t.Fatalf("bad elicit payload %q: %v", payloadStr, err)
	}
	if got.Action != "accept" {
		t.Fatalf("elicitation action = %q, want accept", got.Action)
	}
	if got.Content["choice"] != "b" || got.Content["note"] != "hello" || got.Content["flag"] != true {
		t.Fatalf("elicitation content = %v", got.Content)
	}
	if got.Content["count"] != float64(3) {
		t.Fatalf("count = %v (%T), want 3", got.Content["count"], got.Content["count"])
	}
	tags, _ := got.Content["tags"].([]any)
	if len(tags) != 2 || tags[0] != "x" || tags[1] != "y" {
		t.Fatalf("tags = %v", got.Content["tags"])
	}
}

func TestExternalAgentTaskElicitationDeclinesOnEmptyAnswer(t *testing.T) {
	m, buf := testManager(t)
	ws := t.TempDir()
	sid := newSessionID(t, m, buf, ws)
	extSetupFakeAgent(t, m, buf, "fake", "elicitation")

	ok, errMsg, code, data := extDispatchCmd(t, m, buf, "external_agent_task", map[string]any{
		"workspace": ws, "session_id": sid, "agent_id": "fake", "prompt": "configure me",
	})
	if !ok {
		t.Fatalf("external_agent_task failed: %s (%s)", errMsg, code)
	}
	taskID := str(data, "task_id")
	var ask map[string]any
	extWaitFor(t, "ask_user_question", 5*time.Second, func() bool {
		for _, l := range readAllLines(buf) {
			if l["event_type"] == "ask_user_question" && str(l, "agent_task_id") == taskID {
				ask = l
				return true
			}
		}
		return false
	})
	// Skip / empty submission → bridge must decline instead of hanging the turn.
	ok, errMsg, code, _ = extDispatchCmd(t, m, buf, "answer_question", map[string]any{
		"workspace": ws, "session_id": sid, "batch_id": str(ask, "id"), "answers": []any{},
	})
	if !ok {
		t.Fatalf("answer_question(empty) failed: %s (%s)", errMsg, code)
	}
	extWaitFor(t, "task_end", 5*time.Second, func() bool {
		for _, l := range readAllLines(buf) {
			if l["event_type"] == "task_end" && str(l, "task_id") == taskID {
				return true
			}
		}
		return false
	})
	var combined strings.Builder
	for _, l := range readAllLines(buf) {
		if l["event_type"] == "content_chunk" && str(l, "agent_task_id") == taskID {
			combined.WriteString(str(l, "content"))
		}
	}
	if !strings.Contains(combined.String(), `"action":"decline"`) {
		t.Fatalf("expected decline on empty answer, got %q", combined.String())
	}
}

func TestExternalAgentInterruptWrongSessionFallsThrough(t *testing.T) {
	m, buf := testManager(t)
	ws := t.TempDir()
	sid := newSessionID(t, m, buf, ws)
	sid2 := newSessionID(t, m, buf, ws)
	extSetupFakeAgent(t, m, buf, "fake", "slow_cancel")

	ok, errMsg, code, data := extDispatchCmd(t, m, buf, "external_agent_task", map[string]any{
		"workspace": ws, "session_id": sid, "agent_id": "fake", "prompt": "wait forever",
	})
	if !ok {
		t.Fatalf("external_agent_task failed: %s (%s)", errMsg, code)
	}
	taskID := str(data, "task_id")
	extWaitFor(t, "agent waiting", 5*time.Second, func() bool {
		for _, l := range readAllLines(buf) {
			if l["event_type"] == "content_chunk" && str(l, "agent_task_id") == taskID && str(l, "content") == "waiting" {
				return true
			}
		}
		return false
	})

	// Same task id addressed to a different session → must fall through to the main
	// switch (task not found) and must NOT cancel the task.
	ok, errMsg, _, _ = extDispatchCmd(t, m, buf, "interrupt_task", map[string]any{
		"workspace": ws, "session_id": sid2, "task_id": taskID,
	})
	if ok || errMsg == "" {
		t.Fatalf("wrong-session interrupt should fail through main switch: ok=%v err=%q", ok, errMsg)
	}
	ok, _, _, data = extDispatchCmd(t, m, buf, "external_agents_list", map[string]any{})
	if st := str(extFindTask(t, data, taskID), "status"); st != "running" {
		t.Fatalf("task status after wrong-session interrupt = %q, want running", st)
	}

	ok, errMsg, code, _ = extDispatchCmd(t, m, buf, "interrupt_task", map[string]any{
		"workspace": ws, "session_id": sid, "task_id": taskID,
	})
	if !ok {
		t.Fatalf("correct interrupt failed: %s (%s)", errMsg, code)
	}
	extWaitFor(t, "interrupted task_end", 6*time.Second, func() bool {
		for _, l := range readAllLines(buf) {
			if l["event_type"] == "task_end" && str(l, "task_id") == taskID && str(l, "status") == "interrupted" {
				return true
			}
		}
		return false
	})
	// Finished task: a later interrupt is rejected (owned id, terminal state).
	ok, errMsg, code, _ = extDispatchCmd(t, m, buf, "interrupt_task", map[string]any{
		"workspace": ws, "session_id": sid, "task_id": taskID,
	})
	if ok || code != "task_finished" || errMsg == "" {
		t.Fatalf("interrupt after finish: ok=%v code=%q err=%q", ok, code, errMsg)
	}
}

// ── 模型侧工具（external_agent / _send / _interrupt / _resume / _list）──────────

func extToolCall(t *testing.T, bs *bridgeSession, name, args string) (string, error) {
	t.Helper()
	tl, err := bs.eng.GetTool(context.Background(), name)
	if err != nil {
		t.Fatalf("tool %s: %v", name, err)
	}
	return tl.Call(context.Background(), name, args)
}

func extToolSpawn(t *testing.T, bs *bridgeSession, args string) (taskID string, raw string) {
	t.Helper()
	raw, err := extToolCall(t, bs, "external_agent", args)
	if err != nil {
		t.Fatalf("external_agent: %v", err)
	}
	var out map[string]any
	if err := json.Unmarshal([]byte(raw), &out); err != nil {
		t.Fatalf("external_agent result json: %v (%s)", err, raw)
	}
	taskID = str(out, "task_id")
	if str(out, "status") != "started" || taskID == "" {
		t.Fatalf("external_agent result = %s", raw)
	}
	return taskID, raw
}

func extWaitTaskEnd(t *testing.T, buf *syncBuf, taskID, status string, n int) {
	t.Helper()
	extWaitFor(t, fmt.Sprintf("task_end(%s) x%d", status, n), 10*time.Second, func() bool {
		count := 0
		for _, l := range readAllLines(buf) {
			if l["event_type"] != "task_end" || str(l, "task_id") != taskID {
				continue
			}
			if status == "" || str(l, "status") == status {
				count++
			}
		}
		return count >= n
	})
}

func extWaitTaskResultDelivered(t *testing.T, buf *syncBuf, taskID, status string, n int) {
	t.Helper()
	extWaitFor(t, fmt.Sprintf("task_result_delivered(%s) x%d", status, n), 10*time.Second, func() bool {
		count := 0
		for _, l := range readAllLines(buf) {
			if l["event_type"] != "task_result_delivered" || str(l, "task_id") != taskID {
				continue
			}
			if status == "" || str(l, "status") == status {
				count++
			}
		}
		return count >= n
	})
}

func TestExternalAgentToolsGatedByEnabledAgents(t *testing.T) {
	m, buf := testManager(t)
	ws := t.TempDir()
	sid := newSessionID(t, m, buf, ws)
	bs := m.get(ws, sid)
	names := []string{"external_agent", "external_agent_send", "external_agent_interrupt", "external_agent_resume", "external_agent_list"}
	for _, name := range names {
		if _, err := bs.eng.GetTool(context.Background(), name); err == nil {
			t.Fatalf("session without enabled external agents must not expose %s", name)
		}
	}
	extSetupFakeAgent(t, m, buf, "fake", "happy")
	for _, name := range names {
		tl, err := bs.eng.GetTool(context.Background(), name)
		if err != nil {
			t.Fatalf("enabling an external agent must register %s (hot rebuild): %v", name, err)
		}
		// direct = 声明给模型 + 可在 codemode 脚本里 tools.<name> 调用。
		if got := tools.ToolExposureOf(tl); got != tools.ExposureDirect || !tools.CallableFromScript(tl) {
			t.Fatalf("%s exposure = %s (callable=%v), want direct + codemode callable", name, got, tools.CallableFromScript(tl))
		}
	}
	// schema 静态：不含启用清单/工作区等会话状态。
	rawParams, _ := json.Marshal(mustTool(t, bs, "external_agent").Parameters())
	for _, leak := range []string{"fake", ws, "Fake Agent"} {
		if strings.Contains(string(rawParams), leak) {
			t.Fatalf("external_agent schema must stay byte-stable (leaked %q): %s", leak, rawParams)
		}
	}
	ok, errMsg, code, _ := extDispatchCmd(t, m, buf, "external_agents_set", map[string]any{"id": "fake", "enabled": false})
	if !ok {
		t.Fatalf("disable: %s (%s)", errMsg, code)
	}
	for _, name := range names {
		if _, err := bs.eng.GetTool(context.Background(), name); err == nil {
			t.Fatalf("disabling the last external agent must unregister %s", name)
		}
	}
}

func mustTool(t *testing.T, bs *bridgeSession, name string) interface {
	Parameters() any
} {
	t.Helper()
	tl, err := bs.eng.GetTool(context.Background(), name)
	if err != nil {
		t.Fatalf("tool %s: %v", name, err)
	}
	return tl
}

func TestExternalAgentToolSpawnSendAndResultDelivery(t *testing.T) {
	m, buf := testManager(t)
	ws := t.TempDir()
	extSetupFakeAgent(t, m, buf, "fake", "slow_turns")
	sid := newSessionID(t, m, buf, ws)
	bs := m.get(ws, sid)

	taskID, raw := extToolSpawn(t, bs, `{"prompt":"say hi twice","title":"greet"}`)
	if !strings.Contains(raw, `"agent_id":"fake"`) || !strings.Contains(raw, `greet`) {
		t.Fatalf("spawn result = %s", raw)
	}

	// 运行中 send：排队，当前回合结束后送进同一个 ACP 会话。
	sendRaw, err := extToolCall(t, bs, "external_agent_send", fmt.Sprintf(`{"task_id":%q,"message":"say again"}`, taskID))
	if err != nil {
		t.Fatalf("external_agent_send: %v", err)
	}
	if !strings.Contains(sendRaw, `"queued"`) {
		t.Fatalf("send result = %s", sendRaw)
	}

	extWaitTaskEnd(t, buf, taskID, "completed", 1)
	lines := readAllLines(buf)
	var taskStarts, agentStarts, taskEnds int
	var taskEnd map[string]any
	var content strings.Builder
	for _, l := range lines {
		switch l["event_type"] {
		case "task_started":
			if str(l, "task_id") == taskID {
				taskStarts++
			}
		case "agent_start":
			if str(l, "task_id") == taskID {
				agentStarts++
			}
		case "agent_end":
			if str(l, "task_id") == taskID && str(l, "finish_reason") != "stop" {
				t.Fatalf("agent_end finish_reason = %q, want stop", str(l, "finish_reason"))
			}
		case "content_chunk":
			if str(l, "agent_task_id") == taskID {
				content.WriteString(str(l, "content"))
			}
		case "task_end":
			if str(l, "task_id") == taskID {
				taskEnds++
				taskEnd = l
			}
		}
	}
	if taskEnds != 1 || taskStarts != 1 || agentStarts != 1 {
		t.Fatalf("queued send must continue the same run: task_started=%d agent_start=%d task_end=%d\n%s", taskStarts, agentStarts, taskEnds, buf.String())
	}
	if got := content.String(); got != "turn1turn2" {
		t.Fatalf("content = %q, want turn1turn2 (both turns in one run)", got)
	}
	if str(taskEnd, "status") != "completed" || str(taskEnd, "result") != "turn1turn2" {
		t.Fatalf("task_end = %v", taskEnd)
	}
	// 模型侧发起的任务：结果回注会话（task_result_delivered）。
	extWaitFor(t, "task_result_delivered", 5*time.Second, func() bool {
		for _, l := range readAllLines(buf) {
			if l["event_type"] == "task_result_delivered" && str(l, "task_id") == taskID && str(l, "status") == "completed" {
				return true
			}
		}
		return false
	})
}

func TestExternalAgentToolInterruptAndTerminalGuards(t *testing.T) {
	m, buf := testManager(t)
	ws := t.TempDir()
	extSetupFakeAgent(t, m, buf, "fake", "slow_cancel")
	sid := newSessionID(t, m, buf, ws)
	bs := m.get(ws, sid)

	taskID, _ := extToolSpawn(t, bs, `{"prompt":"wait forever"}`)
	extWaitFor(t, "agent content", 5*time.Second, func() bool {
		for _, l := range readAllLines(buf) {
			if l["event_type"] == "content_chunk" && str(l, "agent_task_id") == taskID {
				return true
			}
		}
		return false
	})
	raw, err := extToolCall(t, bs, "external_agent_interrupt", fmt.Sprintf(`{"task_id":%q}`, taskID))
	if err != nil {
		t.Fatalf("external_agent_interrupt: %v", err)
	}
	if !strings.Contains(raw, `"interrupting"`) {
		t.Fatalf("interrupt result = %s", raw)
	}
	extWaitTaskEnd(t, buf, taskID, "interrupted", 1)
	extWaitTaskResultDelivered(t, buf, taskID, "interrupted", 1)

	// 终态后：再 interrupt 报错；send 报错并指向 resume。
	if _, err := extToolCall(t, bs, "external_agent_interrupt", fmt.Sprintf(`{"task_id":%q}`, taskID)); err == nil {
		t.Fatal("interrupting a finished task must error")
	}
	_, err = extToolCall(t, bs, "external_agent_send", fmt.Sprintf(`{"task_id":%q,"message":"hi"}`, taskID))
	if err == nil || !strings.Contains(err.Error(), "external_agent_resume") {
		t.Fatalf("send after finish error = %v, want pointer to external_agent_resume", err)
	}
}

func TestExternalAgentToolResumeContinuesSameTask(t *testing.T) {
	m, buf := testManager(t)
	ws := t.TempDir()
	extSetupFakeAgent(t, m, buf, "fake", "resume_echo")
	sid := newSessionID(t, m, buf, ws)
	bs := m.get(ws, sid)

	taskID, _ := extToolSpawn(t, bs, `{"prompt":"first turn"}`)
	extWaitTaskEnd(t, buf, taskID, "completed", 1)

	raw, err := extToolCall(t, bs, "external_agent_resume", fmt.Sprintf(`{"task_id":%q,"message":"second turn"}`, taskID))
	if err != nil {
		t.Fatalf("external_agent_resume: %v", err)
	}
	if !strings.Contains(raw, `"resumed"`) || !strings.Contains(raw, taskID) {
		t.Fatalf("resume result = %s", raw)
	}
	extWaitFor(t, "second task_end", 10*time.Second, func() bool {
		n := 0
		for _, l := range readAllLines(buf) {
			if l["event_type"] == "task_end" && str(l, "task_id") == taskID && str(l, "status") == "completed" {
				n++
			}
		}
		return n >= 2
	})

	extWaitTaskResultDelivered(t, buf, taskID, "completed", 2)

	lines := readAllLines(buf)
	var runIDs []string
	var taskEnds []map[string]any
	for _, l := range lines {
		switch l["event_type"] {
		case "agent_start":
			if str(l, "task_id") == taskID {
				runIDs = append(runIDs, str(l, "run_id"))
			}
		case "task_end":
			if str(l, "task_id") == taskID {
				taskEnds = append(taskEnds, l)
			}
		}
	}
	if len(runIDs) != 2 || runIDs[0] != "extrun-"+taskID || runIDs[1] != "extrun-"+taskID+"-r2" {
		t.Fatalf("agent_start run ids = %v", runIDs)
	}
	if len(taskEnds) != 2 || str(taskEnds[0], "result") != "resumed:no" || str(taskEnds[1], "result") != "resumed:yes" {
		t.Fatalf("task_end results = %v / %v", taskEnds[0]["result"], taskEnds[1]["result"])
	}
	// 续跑重发 TaskStarted（卡片从终态翻回 running）。
	nStarted := 0
	for _, l := range lines {
		if l["event_type"] == "task_started" && str(l, "task_id") == taskID {
			nStarted++
		}
	}
	if nStarted != 2 {
		t.Fatalf("task_started count = %d, want 2 (resume re-announces the task)", nStarted)
	}
}

func TestExternalAgentToolResumeAdoptsFromDisk(t *testing.T) {
	m, buf := testManager(t)
	ws := t.TempDir()
	extSetupFakeAgent(t, m, buf, "fake", "resume_echo")
	sid := newSessionID(t, m, buf, ws)
	bs := m.get(ws, sid)

	taskID, _ := extToolSpawn(t, bs, `{"prompt":"first turn"}`)
	extWaitTaskEnd(t, buf, taskID, "completed", 1)

	// 模拟 bridge 重启：内存任务表里没有了，只剩磁盘记录 + agent 自己持久化的会话。
	externalTasksFor(m).remove(taskID)
	raw, err := extToolCall(t, bs, "external_agent_resume", fmt.Sprintf(`{"task_id":%q,"message":"after restart"}`, taskID))
	if err != nil {
		t.Fatalf("resume after eviction: %v", err)
	}
	if !strings.Contains(raw, `"resumed"`) {
		t.Fatalf("resume result = %s", raw)
	}
	extWaitFor(t, "resumed-after-restart task_end", 10*time.Second, func() bool {
		n := 0
		for _, l := range readAllLines(buf) {
			if l["event_type"] == "task_end" && str(l, "task_id") == taskID && str(l, "status") == "completed" {
				n++
			}
		}
		return n >= 2
	})
	extWaitTaskResultDelivered(t, buf, taskID, "completed", 2)
	// list 也要能看见（磁盘记录 + 内存一致）。
	raw, err = extToolCall(t, bs, "external_agent_list", `{}`)
	if err != nil {
		t.Fatalf("external_agent_list: %v", err)
	}
	if !strings.Contains(raw, `"id":"fake"`) || !strings.Contains(raw, taskID) || !strings.Contains(raw, `"resumable":true`) {
		t.Fatalf("list result = %s", raw)
	}
}

func TestExternalAgentToolListAndResumeGuards(t *testing.T) {
	m, buf := testManager(t)
	ws := t.TempDir()
	extSetupFakeAgent(t, m, buf, "fake", "happy")
	sid := newSessionID(t, m, buf, ws)
	bs := m.get(ws, sid)

	if _, err := extToolCall(t, bs, "external_agent", `{"prompt":"  "}`); err == nil {
		t.Fatal("empty prompt must be rejected")
	}
	if _, err := extToolCall(t, bs, "external_agent", `{"prompt":"hi","agent_id":"nope"}`); err == nil || !strings.Contains(err.Error(), "external_agent_list") {
		t.Fatalf("unknown agent error = %v", err)
	}
	if _, err := extToolCall(t, bs, "external_agent_resume", `{"task_id":"task-zzzzzzzz"}`); err == nil {
		t.Fatal("resuming an unknown task must error")
	}
	taskID, _ := extToolSpawn(t, bs, `{"prompt":"say hi"}`)
	extWaitTaskEnd(t, buf, taskID, "completed", 1)
	extWaitTaskResultDelivered(t, buf, taskID, "completed", 1)

	raw, err := extToolCall(t, bs, "external_agent_list", `{}`)
	if err != nil {
		t.Fatalf("external_agent_list: %v", err)
	}
	if !strings.Contains(raw, `"id":"fake"`) || !strings.Contains(raw, taskID) || !strings.Contains(raw, `"status":"completed"`) || !strings.Contains(raw, `"resumable":true`) {
		t.Fatalf("list result = %s", raw)
	}
	if _, err := extToolCall(t, bs, "external_agent_send", `{"task_id":"task-zzzzzzzz","message":"hi"}`); err == nil {
		t.Fatal("send to an unknown task must error")
	}
}
