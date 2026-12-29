package voice

// live-input 真流式 ASR（mlx_audio /v1/realtime）的 actor 侧接线。
//
// 与「伪流式」（maybePartialASR：每 600ms 把 utterance 快照整段重转一次）的区别：
//   · 模型级增量解码：说话中把**每一帧** PCM 持续喂给流式会话，模型边收边出 token；
//   · 文本 append-only：provider 回调的累计文本只会在尾巴上长，已经显示过的字不会
//     被重转改写（用户 2026-12：可以变，但确认过的就不能再变）；
//   · 一次 utterance 一条会话：VAD 说话开始打开（把开口前的预卷一起喂进去，避免吞掉
//     首字），端点/取消/关会话立刻关掉——不 commit、不取流式终稿：终稿仍走端点后的
//     整段 ASR（Qwen3-ASR 中文更准，标点规范），流式只服务「说话中的回显」。
//
// 失败即回落：打不开（非流式模型 / 服务不可达）或中途断线 → rtFailed=true，本 input
// 里不再尝试，原有伪流式 / 投机终稿 / 整段终稿照常工作（它们一直在，不需要切换开关）。

import (
	"context"
	"strings"
	"time"
)

const (
	// rtOpenPendingMaxMs 会话打开期间最多攒多少音频：超了就不等了（判打开失败，回落）。
	rtOpenPendingMaxMs = 3000
	// rtBargePrerollMaxMs 打断触发时喂给新会话的预卷上限（bargeBuf 可能比端点预卷长）。
	rtBargePrerollMaxMs = 1500
)

// realtimeUtteranceActive 报告当前 utterance 的回显是否由真流式会话接管
// （是 → 伪流式/投机终稿让位，不再并发发整段重转）。
func (r *Runtime) realtimeUtteranceActive() bool {
	return r.rtTurnID != "" && r.rtTurnID == r.partialTurnID && (r.rtOpening || r.rtSess != nil)
}

// startRealtimeUtterance 在一次说话开始时打开流式会话（异步，结果经 MsgRealtimeOpen）。
// 预卷（开口前攒下的帧）+ 打开期间到达的帧都排在 rtPending，就绪后按序补喂。
func (r *Runtime) startRealtimeUtterance(turnID string) {
	if r.realtimeASR == nil || r.rtFailed || r.rtTurnID != "" || r.currentInput == nil || turnID == "" {
		return
	}
	in := r.currentInput
	format := in.Format.Normalize()
	r.rtReq++
	reqID := r.rtReq
	r.rtInputID = in.ID
	r.rtTurnID = turnID
	r.rtLastText = ""
	r.rtOpening = true
	r.rtSess = nil
	r.rtPending = append([][]byte(nil), r.rtPreroll...)
	r.rtPendingMs = 0
	bpm := voiceBytesPerMs(format)
	for _, f := range r.rtPending {
		r.rtPendingMs += len(f) / bpm
	}
	r.rtPreroll = nil
	r.rtPrerollBytes = 0

	ctx, cancel := context.WithTimeout(r.ctx, r.cfg.ASRTimeout)
	r.rtOpenCancel = cancel
	inputID, turn := in.ID, turnID
	opts := ASRRealtimeOptions{
		InputID: inputID,
		Format:  format,
		OnPartial: func(part ASRPartial) {
			r.deliver(MsgRealtimePartial{ReqID: reqID, InputID: inputID, TurnID: turn, Text: part.Text})
		},
	}
	r.spawn(func() {
		defer cancel()
		sess, err := r.realtimeASR.OpenRealtime(ctx, opts)
		r.deliver(MsgRealtimeOpen{ReqID: reqID, InputID: inputID, TurnID: turn, Session: sess, Err: err})
	})
}

// onRealtimeOpen 处理会话打开结果：就绪后补喂攒下的帧；失败则本 input 整体回落。
func (r *Runtime) onRealtimeOpen(m MsgRealtimeOpen) {
	if m.ReqID != r.rtReq || m.InputID != r.rtInputID || m.TurnID != r.rtTurnID {
		if m.Session != nil {
			m.Session.Cancel()
		}
		return
	}
	if r.rtOpenCancel != nil {
		r.rtOpenCancel()
		r.rtOpenCancel = nil
	}
	r.rtOpening = false
	if m.Err != nil || m.Session == nil {
		r.failRealtimeASR()
		return
	}
	r.rtSess = m.Session
	pending := r.rtPending
	r.rtPending = nil
	r.rtPendingMs = 0
	for _, f := range pending {
		if err := r.rtSess.Feed(f); err != nil {
			r.failRealtimeASR()
			return
		}
	}
}

// onRealtimePartial 处理 append-only 的累计文本：只更新回显 + 语义端点提示。
func (r *Runtime) onRealtimePartial(m MsgRealtimePartial) {
	if m.ReqID != r.rtReq || m.InputID != r.rtInputID || m.TurnID != r.rtTurnID {
		return
	}
	turn := r.session.Turns[m.TurnID]
	if turn == nil || turn.Status != TurnListening {
		return
	}
	text := strings.TrimSpace(m.Text)
	if text == "" || text == r.rtLastText {
		return
	}
	if strings.HasPrefix(r.rtLastText, text) {
		// append-only 的保守兜底：不往回退。
		return
	}
	r.rtLastText = text
	r.partialLastText = text
	r.applySemanticEndpoint(text)
	r.emit("voice.transcript.partial", map[string]any{
		"input_id": m.InputID, "turn_id": m.TurnID, "text": text, "final": false,
	})
}

// feedRealtimeAudio 把一帧 PCM 交给流式会话：未开口时进预卷环，开口后直接喂
// （会话还在打开就攒在 rtPending 里，就绪后补喂）。
func (r *Runtime) feedRealtimeAudio(frame []byte) {
	if r.realtimeASR == nil || r.rtFailed || len(frame) == 0 || r.currentInput == nil {
		return
	}
	if r.rtTurnID != "" && (r.rtOpening || r.rtSess != nil) {
		if r.rtSess != nil {
			if err := r.rtSess.Feed(frame); err != nil {
				r.failRealtimeASR()
			}
			return
		}
		if r.rtPendingMs >= rtOpenPendingMaxMs {
			r.failRealtimeASR()
			return
		}
		cp := append([]byte(nil), frame...)
		r.rtPending = append(r.rtPending, cp)
		r.rtPendingMs += len(cp) / voiceBytesPerMs(r.currentInput.Format)
		return
	}
	if r.rtTurnID != "" {
		return // 本 utterance 的会话已经失败/关闭：不再喂（等端点走整段）
	}
	r.pushRealtimePreroll(frame, r.cfg.Endpointing.PrerollMs)
}

// pushRealtimePreroll 把帧追加进预卷环（按毫秒数裁剪最旧的帧）。
func (r *Runtime) pushRealtimePreroll(frame []byte, maxMs int) {
	if r.currentInput == nil || len(frame) == 0 {
		return
	}
	if maxMs <= 0 {
		maxMs = 300
	}
	maxBytes := maxMs * voiceBytesPerMs(r.currentInput.Format)
	cp := append([]byte(nil), frame...)
	r.rtPreroll = append(r.rtPreroll, cp)
	r.rtPrerollBytes += len(cp)
	for r.rtPrerollBytes > maxBytes && len(r.rtPreroll) > 1 {
		r.rtPrerollBytes -= len(r.rtPreroll[0])
		r.rtPreroll = r.rtPreroll[1:]
	}
}

// seedRealtimePreroll 在打断触发时把 bargeBuf（播报末尾+刚开口）种进预卷，
// 让紧接着打开的流式会话从用户的第一个字就有音频。
func (r *Runtime) seedRealtimePreroll(preroll []byte) {
	if r.realtimeASR == nil || r.rtFailed || len(preroll) == 0 || r.currentInput == nil {
		return
	}
	r.rtPreroll = nil
	r.rtPrerollBytes = 0
	r.pushRealtimePreroll(preroll, rtBargePrerollMaxMs)
}

// failRealtimeASR 会话打不开/中途失败：关掉并本 input 整体回落（伪流式立刻接手）。
func (r *Runtime) failRealtimeASR() {
	if r.rtOpenCancel != nil {
		r.rtOpenCancel()
		r.rtOpenCancel = nil
	}
	if r.rtSess != nil {
		r.rtSess.Cancel()
		r.rtSess = nil
	}
	r.rtOpening = false
	r.rtFailed = true
	r.rtPending = nil
	r.rtPendingMs = 0
	r.rtTurnID = ""
	r.rtLastText = ""
	// 让伪流式立刻接手：清掉上一发节流时间（下一帧就会重转一次快照）。
	r.partialLastAt = time.Time{}
}

// endRealtimeUtterance 关闭当前 utterance 的流式会话（幂等）：端点/取消/新输入。
func (r *Runtime) endRealtimeUtterance() {
	r.rtReq++ // 在途打开/残留回调按 ReqID 丢弃
	if r.rtOpenCancel != nil {
		r.rtOpenCancel()
		r.rtOpenCancel = nil
	}
	if r.rtSess != nil {
		r.rtSess.Cancel()
		r.rtSess = nil
	}
	r.rtOpening = false
	r.rtInputID = ""
	r.rtTurnID = ""
	r.rtLastText = ""
	r.rtPending = nil
	r.rtPendingMs = 0
}

// resetRealtimeInputState 在 input 开始/结束/取消时清掉全部流式状态（含本 input 的
// 失败标记与预卷）：下一条 input 重新尝试真流式。
func (r *Runtime) resetRealtimeInputState() {
	r.endRealtimeUtterance()
	r.rtFailed = false
	r.rtPreroll = nil
	r.rtPrerollBytes = 0
}
