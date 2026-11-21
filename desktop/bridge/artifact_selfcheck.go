package main

// artifact_selfcheck.go —— 预览页运行时报错的采集与展示（§15 自检的第一半）。
//
// 为什么只做"采集 + 展示"：自检闭环的第二半是"把错误回灌给模型再修一轮"，它需要
// ①一次额外的模型轮次 ②预算与轮次上限 ③与用户意图的交互（模型正在改别的文件时不该插队）。
// 这三件事都是产品口径，先把**事实**收齐并能给用户看，比先跑一个可能插队的自动修复更稳。
// 采集端已经就绪（inspector 的 window.onerror / unhandledrejection → 预览宿主 → 这里），
// 回灌接线见 docs/ARTIFACTS_V2_ACCEPTANCE_2026-11-20.md 的 §7-V1。

import (
	"encoding/json"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/seven7628/hai-harness/artifacts"
)

const (
	// selfCheckMaxPerArtifact 单个产物最多保留多少条运行时报错（去重后）。
	selfCheckMaxPerArtifact = 10
	// selfCheckMessageMax 单条消息字数上限：错误信息进抽屉是给人看的，不是日志搬运。
	selfCheckMessageMax = 300
)

// runtimeErrorView 一条运行时报错（抽屉展示用；字段名与前端对齐）。
type runtimeErrorView struct {
	Kind    string `json:"kind"`
	Message string `json:"message"`
	At      int64  `json:"at"` // unix ms
}

// runtimeErrorKey 采集键：工作区 + 产物 + 版本（三者共同决定"哪一页跑出来的"）。
type runtimeErrorKey struct {
	ws      string
	id      artifacts.ArtifactID
	version int
}

// selfCheckState 自检采集的内存表（进程级；不落盘 —— 它是"这次预览的事实"，
// 重启后旧的运行时报错对用户没有意义，反而会让人以为问题还在）。
type selfCheckState struct {
	mu    sync.Mutex
	byKey map[runtimeErrorKey][]runtimeErrorView
	// pending 已发布、等这一轮跑完做自检回灌的版本（见 watchPublished / takeFeedback）。
	pending map[runtimeErrorKey]*selfCheckPending
}

func (s *selfCheckState) add(key runtimeErrorKey, view runtimeErrorView) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.byKey == nil {
		s.byKey = map[runtimeErrorKey][]runtimeErrorView{}
	}
	list := s.byKey[key]
	// 去重按 message：同一个 throw 在每次 reload 都会重报，重复它在抽屉里只是噪音。
	for _, old := range list {
		if old.Message == view.Message {
			return
		}
	}
	if len(list) >= selfCheckMaxPerArtifact {
		list = list[len(list)-selfCheckMaxPerArtifact+1:]
	}
	s.byKey[key] = append(list, view)
}

func (s *selfCheckState) list(key runtimeErrorKey) []runtimeErrorView {
	s.mu.Lock()
	defer s.mu.Unlock()
	src := s.byKey[key]
	out := make([]runtimeErrorView, len(src))
	copy(out, src)
	return out
}

// rememberRuntimeError 把 inspector 上报的原文折成一条可展示的报错。
//
// 只取 message/kind，不整段透传：payload 里可能有页面数据（innerHTML 片段），
// 送进 IPC 再进抽屉既占地方也泄漏页面内容；排障需要的只是"哪一类错、说了什么"。
func (m *manager) rememberRuntimeError(ws string, ev PreviewRuntimeError) {
	// 报文形状是 inspector 的协议信封 `{v,type,seq,payload:{kind,message,…}}`：
	// 字段在 payload 里，不在顶层（取错层会得到一条空消息，抽屉里只剩时间戳）。
	var env struct {
		Payload struct {
			Kind    string `json:"kind"`
			Message string `json:"message"`
		} `json:"payload"`
	}
	if err := json.Unmarshal(ev.Raw, &env); err != nil {
		return
	}
	payload := env.Payload
	msg := payload.Message
	if len([]rune(msg)) > selfCheckMessageMax {
		msg = string([]rune(msg)[:selfCheckMessageMax]) + "…"
	}
	kind := payload.Kind
	if kind == "" {
		kind = "error"
	}
	m.selfCheck.add(runtimeErrorKey{ws: ws, id: ev.ArtifactID, version: ev.Version}, runtimeErrorView{
		Kind:    kind,
		Message: msg,
		At:      time.Now().UnixMilli(),
	})
}

// runtimeErrorsOf 取某个版本的运行时报错（空切片而不是 nil：前端直接 length/map）。
func (m *manager) runtimeErrorsOf(ws string, id artifacts.ArtifactID, version int) []runtimeErrorView {
	if version <= 0 {
		return []runtimeErrorView{}
	}
	out := m.selfCheck.list(runtimeErrorKey{ws: ws, id: id, version: version})
	if out == nil {
		return []runtimeErrorView{}
	}
	return out
}

// selfCheckSummary 给日志/事件用的一行摘要（空 = 没有报错）。
func (m *manager) selfCheckSummary(ws string, id artifacts.ArtifactID, version int) string {
	errs := m.runtimeErrorsOf(ws, id, version)
	if len(errs) == 0 {
		return ""
	}
	return fmt.Sprintf("%d runtime error(s), first: %s", len(errs), errs[0].Message)
}

// ————————————————————— 自检回灌（§15 第二半） —————————————————————

// selfCheckWatch 一次"发布的产物版本 + 它属于哪个会话"的登记。
type selfCheckWatch struct {
	ws      string
	id      artifacts.ArtifactID
	version int
	sid     string
}

// selfCheckState 增补：等待自检回灌的版本 + 已经回灌过的次数。
//
// 为什么要计数而不是布尔：回灌会让模型再发布一版（v2）。如果 v2 还有报错，
// 只允许再回灌一次（§15：≤2 轮），超过就停手交给用户 —— 否则一个改不好的页面
// 会让会话在"发布→报错→回灌"里无限循环，烧的是用户的额度。
type selfCheckPending struct {
	watch  selfCheckWatch
	rounds int
}

// watchPublished 发布成功后登记"等这一轮跑完做一次自检回灌"。
func (s *selfCheckState) watchPublished(w selfCheckWatch) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.pending == nil {
		s.pending = map[runtimeErrorKey]*selfCheckPending{}
	}
	key := runtimeErrorKey{ws: w.ws, id: w.id, version: w.version}
	if p := s.pending[key]; p != nil {
		p.watch = w // 同一版本重复发布：只保留最新一次登记（sid 可能不同）
		return
	}
	s.pending[key] = &selfCheckPending{watch: w}
}

// takeFeedback 取出该会话**应当回灌**的自检文本（没有则空串）。
//
// 条件（全部满足才回灌）：① 这个版本有运行时报错；② 该版本还没回灌过或未超过 2 轮；
// ③ 会话 id 与登记一致。取走后轮次 +1，因此同一版本的第二次调用会返回空 ——
// 不会因为 AgentEnd 被触发多次而重复灌。
func (s *selfCheckState) takeFeedback(sid string) (selfCheckWatch, []runtimeErrorView, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for key, p := range s.pending {
		if p.watch.sid != sid || p.rounds >= selfCheckMaxRounds {
			continue
		}
		errs := s.byKey[key]
		if len(errs) == 0 {
			continue
		}
		p.rounds++
		if p.rounds >= selfCheckMaxRounds {
			delete(s.pending, key)
		}
		out := make([]runtimeErrorView, len(errs))
		copy(out, errs)
		return p.watch, out, true
	}
	return selfCheckWatch{}, nil, false
}

// selfCheckMaxRounds 同一版本最多自动回灌几轮（§15：≤2）。
const selfCheckMaxRounds = 2

// selfCheckFeedbackText 回灌正文：只给事实与边界，不给"必须改"的指令式语气 ——
// 模型要自己判断是页面 bug 还是外部依赖失败（例如 CDN 被墙也会抛 fetch 失败）。
func selfCheckFeedbackText(w selfCheckWatch, errs []runtimeErrorView) string {
	var b strings.Builder
	b.WriteString("自检：你刚发布的产物 ")
	b.WriteString(string(w.id))
	if w.version > 0 {
		b.WriteString(fmt.Sprintf(" v%d", w.version))
	}
	b.WriteString(" 在预览里报了运行时报错（浏览器实际执行时抛出的）：\n")
	for i, e := range errs {
		if i >= 5 {
			b.WriteString(fmt.Sprintf("…以及另外 %d 条\n", len(errs)-5))
			break
		}
		b.WriteString(fmt.Sprintf("- %s: %s\n", e.Kind, e.Message))
	}
	b.WriteString("\n如需修复，请直接改产物区源码并重新 artifact_publish；" +
		"若是外部依赖（网络/第三方脚本）导致的，说明原因即可，不必强行改。")
	return b.String()
}

// rememberPublishedArtifact 供 publish 命令调用：登记一次自检观察。
func (m *manager) rememberPublishedArtifact(ws string, sid string, id artifacts.ArtifactID, version int) {
	if sid == "" || id == "" || version <= 0 {
		return
	}
	m.selfCheck.watchPublished(selfCheckWatch{ws: ws, id: id, version: version, sid: sid})
}

// selfCheckFeedbackFor 取出该会话本轮该回灌的正文（空串 = 不回灌）。
func (m *manager) selfCheckFeedbackFor(sid string) string {
	w, errs, ok := m.selfCheck.takeFeedback(sid)
	if !ok {
		return ""
	}
	return selfCheckFeedbackText(w, errs)
}
