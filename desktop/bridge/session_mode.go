package main

// session_mode.go —— 会话级「权限模式 / 思考强度」的用户选择，作为 bridge 侧的事实源。
//
// # 为什么需要这一层（2026-12 用户报障：一个 `ls` 卡了几十秒）
//
// UI 的模式芯片是**全局乐观值**，每次激活会话都会把 `switch_mode{session_id, mode}`
// 发给 bridge（见 useAppStore.applySessionPrefs）。但会话在 bridge 里可能**还没物化**：
// 冷恢复的会话、视图缓存命中的会话、桥刚重启后的任何会话。旧实现在这种情况下直接回
// `session not found` 把选择丢掉，而前端又明确忽略这条回执（「UI 已乐观更新」）：
//
//	UI 显示「完全访问」   →   bridge 仍是默认 auto
//	→ 命令照旧进 Seatbelt 沙箱，`~/.go-code` 被拒 → 放行门等审批 → 工具行「运行中」
//	→ 120s 后被摘离为后台任务（事件日志里 tool_run_start → task_promoted 精确 120.000s）
//
// 用户看到的因此是「一个本该 3ms 的 ls 跑了好几十秒」，而任何设置项都显示正常。
//
// # 语义：这是**会话属性**，不是"延迟决策"
//
// 模式只有两种状态：已物化（立刻写进 bridgeSession + Session，下一次工具执行就按它走）
// 与未物化（记在这里，作为会话物化时的**初值** —— 该会话的第一条命令就是用户选的模式）。
// 另外会话会被执行器淘汰（evictIdleSessions）后重新物化，所以已物化的选择同样留一份，
// 否则模式会悄悄退回 auto：那正是"模式没对齐"的另一种表现。
//
// 为什么不在 switch_mode 里直接物化会话：物化 = 建 loop / 引擎 / 沙箱 / 提供方客户端
// 并读会话记录（冷启动成本 + 磁盘 IO）。用户只是拨一下芯片，不该为此拉起一个会话。

import (
	"sync"

	"github.com/seven7628/hai-harness/agents"
)

// sessionConfig 一个会话记住的用户选择（零值 = 全部沿用默认）。
type sessionConfig struct {
	mode   *agents.Mode // nil = 未设置（会话初值仍是 auto）
	effort string       // "" = 未设置（会话初值沿用调用方给的档位）
}

// sessionConfigStore 会话级配置，按 workspace + session_id 分区。零值可用。
type sessionConfigStore struct {
	mu   sync.Mutex
	cfgs map[string]sessionConfig
}

func sessionConfigKey(ws, sid string) string { return ws + "\x00" + sid }

// set 记住（或更新）该会话的用户选择。ws / sid 为空 = 没有可归属的会话，忽略。
func (s *sessionConfigStore) set(ws, sid string, apply func(*sessionConfig)) {
	if ws == "" || sid == "" || apply == nil {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.cfgs == nil {
		s.cfgs = make(map[string]sessionConfig)
	}
	k := sessionConfigKey(ws, sid)
	cfg := s.cfgs[k]
	apply(&cfg)
	s.cfgs[k] = cfg
}

// get 取该会话记住的配置（ok=false = 这个会话没有任何用户选择）。
func (s *sessionConfigStore) get(ws, sid string) (sessionConfig, bool) {
	if ws == "" || sid == "" {
		return sessionConfig{}, false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	cfg, ok := s.cfgs[sessionConfigKey(ws, sid)]
	return cfg, ok
}

// forget 会话被删除时清掉（会话 id 不保证永不复用，残留会串到新会话上）。
func (s *sessionConfigStore) forget(ws, sid string) {
	if ws == "" || sid == "" {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.cfgs, sessionConfigKey(ws, sid))
}

// parseModeChecked 只接受**产品可选**的模式名（含历史别名）；未知 / 空串 ⇒ ok=false。
//
// 为什么必须把它和 parseMode 分开：parseMode 的 default 分支落到 agents.NormalMode()
// （Approve == nil）。听起来"保守"，实际后果是「审批全免 + 沙箱照旧」—— 一个既不是自动
// 也不是手动、UI 上根本不存在的状态（实测有会话就停在这里：工具不弹审批，命令却照样
// 被沙箱拒绝）。模式是安全边界，宁可回错误让 UI 看得见，也不静默降级。
func parseModeChecked(name string) (*agents.Mode, bool) {
	switch name {
	case "auto", "hitl", "manual", "accept-edits", "full-access", "all-pass":
		return parseMode(name), true
	}
	return nil, false
}
