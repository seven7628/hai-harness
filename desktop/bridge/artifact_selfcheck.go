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
