package main

// 真实语音场景验证（二）：打断 / 连续多轮 / 轮次检测 / 思考中插话。
// 与 voice_live_scenarios_test.go 共用场景台（真实 X-ASR 流式 + Qwen3 终稿 + mlx TTS +
// 真实 Speech/Voice Runtime + 模拟客户端）。默认 skip，仅 VOICE_LIVE_TEST=1 时跑。

import (
	"context"
	"encoding/binary"
	"fmt"
	"math"
	"strings"
	"testing"
	"time"

	"github.com/seven7628/hai-harness/voice"
)

// ───────────────────────── 通用小工具 ─────────────────────────

// waitNth 等第 n 次出现某类事件（可附加过滤）。
func (s *liveScenario) waitNth(t *testing.T, typ string, n int, timeout time.Duration, extra func(simEvent) bool) simEvent {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		var hits []simEvent
		for _, e := range s.out.eventsSnapshot() {
			if e.ev.Type == typ && (extra == nil || extra(e)) {
				hits = append(hits, e)
			}
		}
		if len(hits) >= n {
			return hits[n-1]
		}
		time.Sleep(5 * time.Millisecond)
	}
	s.dumpTimeline(t, time.Now())
	t.Fatalf("timeout waiting for %s #%d", typ, n)
	return simEvent{}
}

func (s *liveScenario) waitRespEnded(t *testing.T, respID string, timeout time.Duration) simEvent {
	t.Helper()
	return s.out.waitEvent(t, timeout, "response ended "+respID, func(e simEvent) bool {
		return e.ev.Type == "voice.response.ended" && strAny(e.ev.Payload["response_id"]) == respID
	})
}

func (s *liveScenario) waitTurnEvent(t *testing.T, turnID string, timeout time.Duration) simEvent {
	t.Helper()
	return s.out.waitEvent(t, timeout, "turn terminal "+turnID, func(e simEvent) bool {
		if e.ev.Type != "voice.turn.completed" && e.ev.Type != "voice.turn.failed" && e.ev.Type != "voice.turn.cancelled" {
			return false
		}
		got := strAny(e.ev.Payload["turn_id"])
		return got == "" || got == turnID
	})
}

// dumpTimeline 把控制事件按相对时间打印成一行，便于排查失败。
func (s *liveScenario) dumpTimeline(t *testing.T, since time.Time) {
	t.Helper()
	var lines []string
	for _, e := range s.out.eventsSnapshot() {
		switch e.ev.Type {
		case "voice.transcript.partial", "voice.response.chunk.updated", "voice.latency", "voice.response.chunk":
			continue
		}
		extra := ""
		for _, k := range []string{"reason", "code", "text", "too_short", "keyword"} {
			if v, ok := e.ev.Payload[k]; ok && fmt.Sprint(v) != "" {
				extra += fmt.Sprintf(" %s=%v", k, v)
			}
		}
		lines = append(lines, fmt.Sprintf("%dms:%s%s", e.at.Sub(since).Milliseconds(), e.ev.Type, extra))
	}
	t.Logf("timeline: %s", strings.Join(lines, " | "))
}

func (s *liveScenario) assertNoSimErrors(t *testing.T) {
	t.Helper()
	s.sim.mu.Lock()
	errs := append([]string(nil), s.sim.errors...)
	s.sim.mu.Unlock()
	if len(errs) > 0 {
		t.Errorf("sim client errors: %v", errs)
	}
}

func fmtLatency(tr *voice.TurnLatency) string {
	if tr == nil {
		return "latency=<nil>"
	}
	var parts []string
	for _, st := range tr.Stages {
		parts = append(parts, fmt.Sprintf("%s=%d", st.Key, st.DurationMs))
	}
	return fmt.Sprintf("status=%s endpoint=%s total=%dms [%s]", tr.Status, tr.EndpointReason, tr.ServerTotalMs, strings.Join(parts, " "))
}

func dtMs(a, b time.Time) int64 {
	if a.IsZero() || b.IsZero() {
		return -1
	}
	return b.Sub(a).Milliseconds()
}

// pcmSpeechBoundsMs 用 20ms RMS 门限找 PCM 里第一段/最后一段语音的位置（毫秒）。
func pcmSpeechBoundsMs(pcm []byte) (first, last int) {
	const frameSamples = 320 // 20ms @16k
	n := len(pcm) / 2
	first = -1
	for i := 0; i+frameSamples <= n; i += frameSamples {
		var sum int64
		for j := 0; j < frameSamples; j++ {
			off := (i + j) * 2
			s := int16(binary.LittleEndian.Uint16(pcm[off : off+2]))
			sum += int64(s) * int64(s)
		}
		rms := math.Sqrt(float64(sum) / float64(frameSamples))
		if rms > 400 {
			ms := i * 1000 / 16000
			if first < 0 {
				first = ms
			}
			last = ms + 20
		}
	}
	if first < 0 {
		first = 0
	}
	return first, last
}

// lowNoisePCM 生成一段确定性低噪声（16k mono pcm16，RMS≈100）。
func lowNoisePCM(ms int) []byte {
	samples := 16 * ms
	out := make([]byte, samples*2)
	seed := uint32(12345)
	for i := 0; i < samples; i++ {
		seed = seed*1664525 + 1013904223
		v := int16(int(seed>>16)%241 - 120)
		binary.LittleEndian.PutUint16(out[i*2:i*2+2], uint16(v))
	}
	return out
}

// slicePCM 截取 PCM 前 ms 毫秒。
func slicePCM(pcm []byte, ms int) []byte {
	n := ms * 32
	if n > len(pcm) {
		n = len(pcm)
	}
	return append([]byte(nil), pcm[:n]...)
}

// ───────────────────────── 场景 1：连续多轮（无打断） ─────────────────────────

func TestVoiceLiveScenarioMultiTurn(t *testing.T) {
	sc := newLiveScenario(t, scenarioOpts{
		Replies: []agentReply{
			{Text: "你好，我在。今天有什么可以帮你的？", FirstDelay: 200 * time.Millisecond, ChunkRunes: 3, ChunkEvery: 30 * time.Millisecond},
			{Text: "好的，已经为你打开音乐。", FirstDelay: 180 * time.Millisecond, ChunkRunes: 4, ChunkEvery: 25 * time.Millisecond},
			{Text: "今天北京晴，气温十二度。", FirstDelay: 180 * time.Millisecond, ChunkRunes: 4, ChunkEvery: 25 * time.Millisecond},
		},
	})
	cases := []struct {
		label    string
		file     string
		wantText string
	}{
		{"u1", "zh1.wav", "你好"}, {"u2", "zh_short.wav", "打开音乐"}, {"u3", "td_question.wav", "天气"},
	}
	t0 := time.Now()
	for i, c := range cases {
		pcm := fixturePCM(t, c.file)
		lgBefore := sc.sim.segLog(c.label)
		_ = lgBefore
		sc.sim.Say(c.label, pcm)
		lg := sc.sim.waitSegFed(c.label, 15*time.Second)
		if lg == nil {
			t.Fatalf("%s: segment not fed", c.label)
		}
		fin := sc.waitNth(t, "voice.transcript.final", i+1, 15*time.Second, nil)
		text := strAny(fin.ev.Payload["text"])
		if !strings.Contains(text, c.wantText) {
			t.Errorf("%s: transcript=%q, want contains %q", c.label, text, c.wantText)
		}
		started := sc.waitNth(t, "voice.response.started", i+1, 15*time.Second, nil)
		respID := strAny(started.ev.Payload["response_id"])
		turnID := strAny(started.ev.Payload["turn_id"])
		playedAt, ok := sc.sim.waitPlayed(respID, 20*time.Second)
		if !ok {
			t.Fatalf("%s: playback never started for %s", c.label, respID)
		}
		ended := sc.waitRespEnded(t, respID, 25*time.Second)
		if reason := strAny(ended.ev.Payload["reason"]); reason != "completed" {
			t.Errorf("%s: response ended reason=%q, want completed", c.label, reason)
		}
		turnDone := sc.waitTurnEvent(t, turnID, 5*time.Second)
		if status := strAny(turnDone.ev.Payload["status"]); status != "completed" {
			t.Errorf("%s: turn status=%q want completed", c.label, status)
		}
		lat := sc.latencyFor(turnID)
		speechEndMs := 0
		if lg.last.After(lg.onset) {
			speechEndMs = int(lg.last.Sub(lg.onset).Milliseconds())
		}
		t.Logf("[%d %s] text=%q resp=%s | feed=%dms firstPlay=+%dms(from feed end) | %s",
			i+1, c.label, text, respID, speechEndMs, dtMs(lg.last, playedAt), fmtLatency(lat))
		// 状态检查：每条响应播完必须回到 active、无残留活跃响应
		snap, err := sc.rt.Snapshot(context.Background())
		if err != nil {
			t.Fatalf("snapshot: %v", err)
		}
		if snap.ActiveResponseID != "" {
			t.Errorf("%s: ActiveResponseID still %q after response ended", c.label, snap.ActiveResponseID)
		}
	}
	sc.assertNoSimErrors(t)
	if n := sc.out.countEvents("voice.error"); n > 0 {
		evs := sc.out.eventsOf("voice.error")
		for _, e := range evs {
			t.Logf("voice.error: %v", e.ev.Payload)
		}
		t.Errorf("unexpected voice.error events: %d", n)
	}
	t.Logf("multi-turn total=%dms", time.Since(t0).Milliseconds())
}

// ───────────────────────── 场景 2：关键字打断（默认、无 AEC） ─────────────────────────

const longStoryText = "好的，我来给你讲一个故事。从前有一座山，山里有一座庙，庙里有一个老和尚。老和尚每天都在给小和尚讲故事，讲的什么呢？我们一起来听一听吧。"

func TestVoiceLiveScenarioKeywordBargeIn(t *testing.T) {
	sc := newLiveScenario(t, scenarioOpts{
		Replies: []agentReply{
			{Text: longStoryText, FirstDelay: 100 * time.Millisecond, ChunkRunes: 4, ChunkEvery: 25 * time.Millisecond},
			{Text: "好的，我停下了。", FirstDelay: 100 * time.Millisecond, ChunkRunes: 4, ChunkEvery: 25 * time.Millisecond},
		},
	})
	t0 := time.Now()
	sc.sim.Say("u1", fixturePCM(t, "zh1.wav"))
	fin1 := sc.waitNth(t, "voice.transcript.final", 1, 15*time.Second, nil)
	started1 := sc.waitNth(t, "voice.response.started", 1, 15*time.Second, nil)
	resp1 := strAny(started1.ev.Payload["response_id"])
	turn1 := strAny(started1.ev.Payload["turn_id"])
	played1, ok := sc.sim.waitPlayed(resp1, 20*time.Second)
	if !ok {
		t.Fatalf("resp1 never started playing")
	}
	t.Logf("turn1 text=%q resp=%s playback started at +%dms(from u1 final); response still playing...",
		strAny(fin1.ev.Payload["text"]), resp1, dtMs(fin1.at, played1))

	// 播报开始 400ms 后说「停一下。」
	time.Sleep(400 * time.Millisecond)
	sc.sim.Say("stop", fixturePCM(t, "stop.wav"))
	lg := sc.sim.waitSegFed("stop", 8*time.Second)
	if lg == nil {
		t.Fatal("stop segment not fed")
	}
	barge := sc.out.waitEvent(t, 8*time.Second, "voice.barge_in", func(e simEvent) bool {
		return e.ev.Type == "voice.barge_in"
	})
	interrupted := sc.out.waitEvent(t, 5*time.Second, "voice.response.interrupted", func(e simEvent) bool {
		return e.ev.Type == "voice.response.interrupted" && strAny(e.ev.Payload["response_id"]) == resp1
	})
	stopAtDeadline := time.Now().Add(3 * time.Second)
	var stopAt time.Time
	for time.Now().Before(stopAtDeadline) {
		if at, ok := sc.sim.stoppedAt(resp1); ok {
			stopAt = at
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	ended1 := sc.waitRespEnded(t, resp1, 5*time.Second)
	turn1Done := sc.waitTurnEvent(t, turn1, 5*time.Second)
	t.Logf("[barge] reason=%v keyword=%v latency_ms=%v | from stop.wav onset=%dms (speech onset≈+470ms) | clientStop=+%dms(barge) | interruptedEv=+%dms | ended=%v status=%v",
		barge.ev.Payload["reason"], barge.ev.Payload["keyword"], barge.ev.Payload["latency_ms"],
		dtMs(lg.onset, barge.at), dtMs(barge.at, stopAt), dtMs(barge.at, interrupted.at),
		ended1.ev.Payload["reason"], turn1Done.ev.Payload["status"])
	if strAny(barge.ev.Payload["reason"]) != "keyword" {
		t.Errorf("barge reason=%q want keyword", strAny(barge.ev.Payload["reason"]))
	}
	if !strings.Contains(fmt.Sprint(barge.ev.Payload["keyword"]), "停") {
		t.Errorf("keyword=%v want 停一下", barge.ev.Payload["keyword"])
	}
	if strAny(ended1.ev.Payload["reason"]) != "interrupted" {
		t.Errorf("resp1 ended reason=%q want interrupted", strAny(ended1.ev.Payload["reason"]))
	}
	if strAny(turn1Done.ev.Payload["status"]) != "interrupted" {
		t.Errorf("turn1 status=%q want interrupted", strAny(turn1Done.ev.Payload["status"]))
	}
	if stopAt.IsZero() || dtMs(barge.at, stopAt) > 500 {
		t.Errorf("client did not stop playback promptly: stopAt=%v barge=%v", stopAt, barge.at)
	}

	// 被打断时用户说的「停一下」本身成为下一轮输入。
	fin2 := sc.waitNth(t, "voice.transcript.final", 2, 12*time.Second, nil)
	text2 := strAny(fin2.ev.Payload["text"])
	t.Logf("turn2 transcript=%q (final at +%dms after barge)", text2, dtMs(barge.at, fin2.at))
	started2 := sc.waitNth(t, "voice.response.started", 2, 15*time.Second, nil)
	resp2 := strAny(started2.ev.Payload["response_id"])
	turn2 := strAny(started2.ev.Payload["turn_id"])
	played2, ok := sc.sim.waitPlayed(resp2, 20*time.Second)
	if !ok {
		t.Fatalf("resp2 never started playing")
	}
	ended2 := sc.waitRespEnded(t, resp2, 25*time.Second)
	turn2Done := sc.waitTurnEvent(t, turn2, 5*time.Second)
	t.Logf("turn2 resp=%s firstPlay=+%dms(after barge) ended=%v status=%v | %s",
		resp2, dtMs(barge.at, played2), ended2.ev.Payload["reason"], turn2Done.ev.Payload["status"],
		fmtLatency(sc.latencyFor(turn2)))
	if strAny(ended2.ev.Payload["reason"]) != "completed" {
		t.Errorf("resp2 ended reason=%q want completed", strAny(ended2.ev.Payload["reason"]))
	}
	if strAny(turn2Done.ev.Payload["status"]) != "completed" {
		t.Errorf("turn2 status=%q want completed", strAny(turn2Done.ev.Payload["status"]))
	}
	if !strings.Contains(text2, "停") {
		t.Errorf("turn2 transcript=%q want contains 停", text2)
	}
	sc.assertNoSimErrors(t)
	if n := sc.out.countEvents("voice.error"); n > 0 {
		for _, e := range sc.out.eventsOf("voice.error") {
			t.Logf("voice.error: %v", e.ev.Payload)
		}
		t.Errorf("unexpected voice.error events: %d", n)
	}
	t.Logf("keyword barge scenario total=%dms", time.Since(t0).Milliseconds())
}

// ───────────────────────── 场景 3：VAD 融合打断（AEC + BargeInVAD） ─────────────────────────

func TestVoiceLiveScenarioFusedVADBargeIn(t *testing.T) {
	sc := newLiveScenario(t, scenarioOpts{
		AEC:        true,
		BargeInVAD: true,
		Replies: []agentReply{
			{Text: longStoryText, FirstDelay: 100 * time.Millisecond, ChunkRunes: 4, ChunkEvery: 25 * time.Millisecond},
			{Text: "好的，你说。", FirstDelay: 100 * time.Millisecond, ChunkRunes: 4, ChunkEvery: 25 * time.Millisecond},
		},
	})
	sc.sim.Say("u1", fixturePCM(t, "zh1.wav"))
	started1 := sc.waitNth(t, "voice.response.started", 1, 15*time.Second, nil)
	resp1 := strAny(started1.ev.Payload["response_id"])
	if _, ok := sc.sim.waitPlayed(resp1, 20*time.Second); !ok {
		t.Fatalf("resp1 never started playing")
	}
	time.Sleep(400 * time.Millisecond)
	// 直接开口说真实人声（非关键字）——AEC+VAD 融合路应该自动打断。
	sc.sim.Say("u2", fixturePCM(t, "zh2.wav"))
	lg := sc.sim.waitSegFed("u2", 15*time.Second)
	if lg == nil {
		t.Fatal("u2 not fed")
	}
	barge := sc.out.waitEvent(t, 8*time.Second, "voice.barge_in", func(e simEvent) bool {
		return e.ev.Type == "voice.barge_in"
	})
	interrupted := sc.out.waitEvent(t, 5*time.Second, "voice.response.interrupted", func(e simEvent) bool {
		return e.ev.Type == "voice.response.interrupted" && strAny(e.ev.Payload["response_id"]) == resp1
	})
	t.Logf("[fused barge] reason=%v latency_ms=%v | from u2 onset=%dms | interruptedEv=+%dms",
		barge.ev.Payload["reason"], barge.ev.Payload["latency_ms"], dtMs(lg.onset, barge.at), dtMs(barge.at, interrupted.at))
	if strAny(barge.ev.Payload["reason"]) != "fused" {
		t.Errorf("barge reason=%q want fused", strAny(barge.ev.Payload["reason"]))
	}
	if d := dtMs(lg.onset, barge.at); d < 0 || d > 1500 {
		t.Errorf("fused barge latency from onset=%dms want <=1500ms", d)
	}
	ended1 := sc.waitRespEnded(t, resp1, 5*time.Second)
	if strAny(ended1.ev.Payload["reason"]) != "interrupted" {
		t.Errorf("resp1 ended reason=%q want interrupted", strAny(ended1.ev.Payload["reason"]))
	}
	// 打断的那句话应完整成为下一轮（异步：u2 共 7.9s，说完才端点）。
	fin2 := sc.waitNth(t, "voice.transcript.final", 2, 20*time.Second, nil)
	text2 := strAny(fin2.ev.Payload["text"])
	t.Logf("turn2 transcript=%q (at +%dms after barge)", text2, dtMs(barge.at, fin2.at))
	if !strings.Contains(text2, "发布计划") || !strings.Contains(text2, "延迟") {
		t.Errorf("turn2 transcript=%q want full zh2 text", text2)
	}
	started2 := sc.waitNth(t, "voice.response.started", 2, 15*time.Second, nil)
	resp2 := strAny(started2.ev.Payload["response_id"])
	turn2 := strAny(started2.ev.Payload["turn_id"])
	if _, ok := sc.sim.waitPlayed(resp2, 20*time.Second); !ok {
		t.Fatalf("resp2 never played")
	}
	ended2 := sc.waitRespEnded(t, resp2, 25*time.Second)
	if strAny(ended2.ev.Payload["reason"]) != "completed" {
		t.Errorf("resp2 ended reason=%q want completed", strAny(ended2.ev.Payload["reason"]))
	}
	sc.waitTurnEvent(t, turn2, 5*time.Second)
	sc.assertNoSimErrors(t)
	if n := sc.out.countEvents("voice.error"); n > 0 {
		for _, e := range sc.out.eventsOf("voice.error") {
			t.Logf("voice.error: %v", e.ev.Payload)
		}
		t.Errorf("unexpected voice.error events: %d", n)
	}
}

// ───────────────────────── 场景 4：连续多次打断（交替关键字 / VAD） ─────────────────────────

func TestVoiceLiveScenarioRepeatedBargeIns(t *testing.T) {
	sc := newLiveScenario(t, scenarioOpts{
		AEC:        true,
		BargeInVAD: true,
		Replies: []agentReply{
			{Text: longStoryText, FirstDelay: 100 * time.Millisecond, ChunkRunes: 4, ChunkEvery: 25 * time.Millisecond},
			{Text: "好的，我停下了。", FirstDelay: 100 * time.Millisecond, ChunkRunes: 4, ChunkEvery: 25 * time.Millisecond},
			{Text: longStoryText, FirstDelay: 100 * time.Millisecond, ChunkRunes: 4, ChunkEvery: 25 * time.Millisecond},
			{Text: "明白，我不说了。", FirstDelay: 100 * time.Millisecond, ChunkRunes: 4, ChunkEvery: 25 * time.Millisecond},
			{Text: longStoryText, FirstDelay: 100 * time.Millisecond, ChunkRunes: 4, ChunkEvery: 25 * time.Millisecond},
			{Text: "收到。", FirstDelay: 100 * time.Millisecond, ChunkRunes: 4, ChunkEvery: 25 * time.Millisecond},
		},
	})
	t0 := time.Now()
	type round struct {
		label    string
		file     string
		barge    string // "keyword" | "fused"
		bargeWav string
	}
	// 注意：AEC+BargeInVAD 下融合路 200ms 就会触发（比关键字 ASR 更快），所以即使
	// 用户喊「停一下」也会以 reason=fused 触发 —— 关键字路的单独覆盖见
	// TestVoiceLiveScenarioKeywordBargeIn（默认无 AEC）。
	rounds := []round{
		{"u1", "zh1.wav", "fused", "stop.wav"},
		{"u2", "zh_short.wav", "fused", "zh2.wav"},
		{"u3", "td_question.wav", "fused", "zh3.wav"},
	}
	finN, startedN, bargeN := 0, 0, 0
	for i, rd := range rounds {
		sc.sim.Say(rd.label, fixturePCM(t, rd.file))
		finN++
		fin := sc.waitNth(t, "voice.transcript.final", finN, 15*time.Second, nil)
		startedN++
		started := sc.waitNth(t, "voice.response.started", startedN, 15*time.Second, nil)
		respID := strAny(started.ev.Payload["response_id"])
		turnID := strAny(started.ev.Payload["turn_id"])
		played, ok := sc.sim.waitPlayed(respID, 20*time.Second)
		if !ok {
			t.Fatalf("round %d: resp %s never played", i+1, respID)
		}
		time.Sleep(400 * time.Millisecond)
		sc.sim.Say(fmt.Sprintf("%s-barge", rd.label), fixturePCM(t, rd.bargeWav))
		lg := sc.sim.waitSegFed(fmt.Sprintf("%s-barge", rd.label), 12*time.Second)
		if lg == nil {
			t.Fatalf("round %d: barge audio not fed", i+1)
		}
		bargeN++
		barge := sc.waitNth(t, "voice.barge_in", bargeN, 8*time.Second, nil)
		interrupted := sc.out.waitEvent(t, 5*time.Second, "response interrupted "+respID, func(e simEvent) bool {
			return e.ev.Type == "voice.response.interrupted" && strAny(e.ev.Payload["response_id"]) == respID
		})
		ended := sc.waitRespEnded(t, respID, 5*time.Second)
		turnDone := sc.waitTurnEvent(t, turnID, 5*time.Second)
		t.Logf("[round %d %s] resp=%s text=%q | barge reason=%v in %dms | interrupted=+%dms | ended=%v turn=%v | firstPlay=+%dms(final)",
			i+1, rd.label, respID, strAny(fin.ev.Payload["text"]),
			barge.ev.Payload["reason"], dtMs(lg.onset, barge.at), dtMs(barge.at, interrupted.at),
			ended.ev.Payload["reason"], turnDone.ev.Payload["status"], dtMs(fin.at, played))
		if strAny(barge.ev.Payload["reason"]) != rd.barge {
			t.Errorf("round %d: barge reason=%q want %s", i+1, strAny(barge.ev.Payload["reason"]), rd.barge)
		}
		if strAny(ended.ev.Payload["reason"]) != "interrupted" {
			t.Errorf("round %d: resp ended reason=%q want interrupted", i+1, strAny(ended.ev.Payload["reason"]))
		}
		// 打断说的那句成为下一轮输入；等它的回答播完才进入下一轮。
		finN++
		finNext := sc.waitNth(t, "voice.transcript.final", finN, 20*time.Second, nil)
		startedN++
		startedNext := sc.waitNth(t, "voice.response.started", startedN, 15*time.Second, nil)
		nextResp := strAny(startedNext.ev.Payload["response_id"])
		nextTurn := strAny(startedNext.ev.Payload["turn_id"])
		if _, ok := sc.sim.waitPlayed(nextResp, 25*time.Second); !ok {
			t.Fatalf("round %d: reply resp %s never played", i+1, nextResp)
		}
		nextEnded := sc.waitRespEnded(t, nextResp, 25*time.Second)
		nextDone := sc.waitTurnEvent(t, nextTurn, 5*time.Second)
		t.Logf("  ↳ reply transcript=%q resp=%s ended=%v turn=%v | %s",
			strAny(finNext.ev.Payload["text"]), nextResp, nextEnded.ev.Payload["reason"], nextDone.ev.Payload["status"],
			fmtLatency(sc.latencyFor(nextTurn)))
		if strAny(nextEnded.ev.Payload["reason"]) != "completed" {
			t.Errorf("round %d: reply ended reason=%q want completed", i+1, strAny(nextEnded.ev.Payload["reason"]))
		}
		// 下一轮要送的是「第 i+3 个用户输入」——先把 index 推进到实际已消费的 final 数。
		// 由于每轮消耗 2 个 final，下方用已出现数量重新计数。
	}
	// 修正计数：每轮产生 2 个 transcript.final（打断句 + 下一轮），共 6 个。
	if got := len(sc.out.eventsOf("voice.transcript.final")); got < 6 {
		t.Errorf("transcript.final count=%d want >=6", got)
	}
	if got := len(sc.out.eventsOf("voice.barge_in")); got != 3 {
		t.Errorf("barge_in count=%d want 3", got)
	}
	if n := sc.out.countEvents("voice.error"); n > 0 {
		for _, e := range sc.out.eventsOf("voice.error") {
			t.Logf("voice.error: %v", e.ev.Payload)
		}
		t.Errorf("unexpected voice.error events: %d", n)
	}
	snap, err := sc.rt.Snapshot(context.Background())
	if err != nil {
		t.Fatalf("snapshot: %v", err)
	}
	if snap.ActiveResponseID != "" {
		t.Errorf("ActiveResponseID=%q after all rounds", snap.ActiveResponseID)
	}
	if snap.Status != voice.SessionActive {
		t.Errorf("session status=%q want active", snap.Status)
	}
	sc.assertNoSimErrors(t)
	t.Logf("repeated barge-ins total=%dms", time.Since(t0).Milliseconds())
}

// ───────────────────────── 场景 5：轮次检测（端点 / 语义 / 噪声 / 过短 / 回声） ─────────────────────────

func TestVoiceLiveScenarioTurnDetection(t *testing.T) {
	cases := []struct {
		name string
		file string
		want string
	}{
		{"zh1", "zh1.wav", "你好，测试一下语音识别。"},
		{"zh2_long_pause", "zh2.wav", "今天下午"},
		{"zh3_long", "zh3.wav", "配置文件"},
		{"en1", "en1.wav", "configuration file"},
		{"strong", "td_strong.wav", "把灯打开。"},
		{"question", "td_question.wav", "天气"},
		{"comma", "td_comma.wav", "我想问一下"},
		{"short_yes", "td_yes.wav", "好的"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			sc := newLiveScenario(t, scenarioOpts{
				Replies: []agentReply{{
					Text: "好的，收到了。", FirstDelay: 100 * time.Millisecond, ChunkRunes: 4, ChunkEvery: 25 * time.Millisecond,
				}},
			})
			pcm := fixturePCM(t, c.file)
			firstMs, lastMs := pcmSpeechBoundsMs(pcm)
			sc.sim.Say("u", pcm)
			lg := sc.sim.waitSegFed("u", 20*time.Second)
			if lg == nil {
				t.Fatal("not fed")
			}
			fin := sc.waitNth(t, "voice.transcript.final", 1, 15*time.Second, nil)
			text := strAny(fin.ev.Payload["text"])
			started := sc.waitNth(t, "voice.response.started", 1, 15*time.Second, nil)
			respID := strAny(started.ev.Payload["response_id"])
			turnID := strAny(started.ev.Payload["turn_id"])
			if _, ok := sc.sim.waitPlayed(respID, 20*time.Second); !ok {
				t.Fatalf("resp never played")
			}
			ended := sc.waitRespEnded(t, respID, 25*time.Second)
			sc.waitTurnEvent(t, turnID, 5*time.Second)

			var endedEv simEvent
			var speechEndedAt time.Time
			for _, e := range sc.out.eventsOf("voice.speech.ended") {
				endedEv = e
				speechEndedAt = e.at
			}
			// 真实语音结束点（相对喂入开始）
			trueSpeechEnd := lg.onset.Add(time.Duration(lastMs) * time.Millisecond)
			// 端点静音等待：speech.ended 时刻 - 真实语音末帧（扣掉喂帧节拍误差）
			silenceWaitMs := dtMs(trueSpeechEnd, speechEndedAt)
			lat := sc.latencyFor(turnID)
			var latencyAny *voice.TurnLatency
			for _, e := range sc.out.eventsOf("voice.latency") {
				if tr, ok := e.ev.Payload["latency"].(*voice.TurnLatency); ok && tr.TurnID == turnID {
					latencyAny = tr
				}
			}
			_ = lat
			turns := 0
			for _, e := range sc.out.eventsOf("voice.turn.started") {
				turns++
				_ = e
			}
			t.Logf("[%s] pcm speech=%d-%dms feed=%dms | endpointReason=%v silenceWait=%dms (payload dur=%v speech_ms=%v) | transcript=%q turns=%d | resp ended=%v",
				c.name, firstMs, lastMs, int(lg.last.Sub(lg.onset).Milliseconds()),
				endedEv.ev.Payload["reason"], silenceWaitMs, endedEv.ev.Payload["duration_ms"], endedEv.ev.Payload["speech_ms"],
				text, turns, ended.ev.Payload["reason"])
			if latencyAny != nil {
				t.Logf("  latency: %s", fmtLatency(latencyAny))
			}
			var partials []string
			for _, e := range sc.out.eventsOf("voice.transcript.partial") {
				partials = append(partials, fmt.Sprintf("%dms:%q", e.at.Sub(lg.onset).Milliseconds(), strAny(e.ev.Payload["text"])))
			}
			t.Logf("  partials(%d): %s", len(partials), strings.Join(partials, " | "))
			if !strings.Contains(strings.ToLower(text), strings.ToLower(c.want)) {
				t.Errorf("transcript=%q want contains %q", text, c.want)
			}
			if turns != 1 {
				t.Errorf("turns=%d want 1 (utterance was split)", turns)
			}
			if strAny(ended.ev.Payload["reason"]) != "completed" {
				t.Errorf("response ended=%q want completed", strAny(ended.ev.Payload["reason"]))
			}
			sc.assertNoSimErrors(t)
		})
	}
}

// 过短语音（<min_speech）/ 噪声不应触发一轮；之后正常说话必须还能工作（麦克风不失聪）。
func TestVoiceLiveScenarioTooShortAndNoise(t *testing.T) {
	sc := newLiveScenario(t, scenarioOpts{
		Replies: []agentReply{
			{Text: "好的，收到了。", FirstDelay: 100 * time.Millisecond, ChunkRunes: 4, ChunkEvery: 25 * time.Millisecond},
			{Text: "我在听。", FirstDelay: 100 * time.Millisecond, ChunkRunes: 4, ChunkEvery: 25 * time.Millisecond},
		},
	})
	// 1) 过短语音：只喂 140ms 的语音开头
	sc.sim.Say("short", slicePCM(fixturePCM(t, "zh1.wav"), 140))
	shortEnded := sc.out.waitEvent(t, 6*time.Second, "voice.speech.ended(too_short)", func(e simEvent) bool {
		if e.ev.Type != "voice.speech.ended" {
			return false
		}
		ts, _ := e.ev.Payload["too_short"].(bool)
		return ts
	})
	shortCancel := sc.out.waitEvent(t, 3*time.Second, "turn.cancelled(too_short)", func(e simEvent) bool {
		return e.ev.Type == "voice.turn.cancelled" && strAny(e.ev.Payload["reason"]) == "too_short"
	})
	t.Logf("[too_short] reason=%v speech_ms=%v dur=%v cancelled=%v",
		shortEnded.ev.Payload["reason"], shortEnded.ev.Payload["speech_ms"], shortEnded.ev.Payload["duration_ms"], shortCancel.ev.Payload["reason"])
	if sc.out.countEvents("voice.turn.committed") != 0 {
		t.Errorf("too_short utterance should not commit a turn")
	}

	// 2) 低噪声 1s：不应起 speech.started
	noiseStart := len(sc.out.eventsOf("voice.speech.started"))
	sc.sim.Say("noise", lowNoisePCM(1000))
	time.Sleep(1600 * time.Millisecond)
	if got := len(sc.out.eventsOf("voice.speech.started")); got != noiseStart {
		t.Errorf("noise triggered speech.started (%d → %d)", noiseStart, got)
	}
	// 等噪声段喂完并开新 input（noise 不会触发 speech.ended；客户端一直在同一个 input 上发帧，
	// 这没问题——后续真正说话会在同一 input 里被 VAD 检测到）。
	// 3) 正常说话必须被识别并回复（不失聪）
	sc.sim.Say("u1", fixturePCM(t, "zh_short.wav"))
	fin := sc.waitNth(t, "voice.transcript.final", 1, 15*time.Second, nil)
	started := sc.waitNth(t, "voice.response.started", 1, 15*time.Second, nil)
	respID := strAny(started.ev.Payload["response_id"])
	turnID := strAny(started.ev.Payload["turn_id"])
	if _, ok := sc.sim.waitPlayed(respID, 20*time.Second); !ok {
		t.Fatalf("resp never played")
	}
	ended := sc.waitRespEnded(t, respID, 25*time.Second)
	sc.waitTurnEvent(t, turnID, 5*time.Second)
	t.Logf("[after noise/too_short] transcript=%q response=%v", strAny(fin.ev.Payload["text"]), ended.ev.Payload["reason"])
	if strAny(ended.ev.Payload["reason"]) != "completed" {
		t.Errorf("response ended=%q want completed", strAny(ended.ev.Payload["reason"]))
	}
	sc.assertNoSimErrors(t)
}

// 播报期把助手自己的声音灌回麦克风（无 AEC、关键字路）：不得误打断、不得产生新轮次。
func TestVoiceLiveScenarioEchoNoFalseBargeIn(t *testing.T) {
	const replyText = "我想问一下，明天北京天气怎么样啊？"
	sc := newLiveScenario(t, scenarioOpts{
		Replies: []agentReply{
			{Text: replyText, FirstDelay: 100 * time.Millisecond, ChunkRunes: 4, ChunkEvery: 25 * time.Millisecond},
			{Text: "好的。", FirstDelay: 100 * time.Millisecond, ChunkRunes: 4, ChunkEvery: 25 * time.Millisecond},
		},
	})
	sc.sim.Say("u1", fixturePCM(t, "zh1.wav"))
	started := sc.waitNth(t, "voice.response.started", 1, 15*time.Second, nil)
	respID := strAny(started.ev.Payload["response_id"])
	if _, ok := sc.sim.waitPlayed(respID, 20*time.Second); !ok {
		t.Fatalf("resp never played")
	}
	// 把助手正在说的内容（同一段文本的 TTS 录音）在播报期灌回麦克风，模拟外放回流。
	// 取前 3.2s：回放在播报结束前就停了（真实场景里麦克风听到的外放也随播报结束而消失），
	// 验证播报期的回声不会误触发关键字打断 / 不会起新回合。
	sc.sim.Say("echo", slicePCM(fixturePCM(t, "td_comma.wav"), 3200))
	ended := sc.waitRespEnded(t, respID, 30*time.Second)
	if strAny(ended.ev.Payload["reason"]) != "completed" {
		t.Errorf("response ended=%q want completed（回声不应打断播报）", strAny(ended.ev.Payload["reason"]))
	}
	if n := sc.out.countEvents("voice.barge_in"); n != 0 {
		t.Errorf("echo triggered barge_in: %d", n)
	}
	// 播完之后再等一会儿：回声不应提交新轮次（忽略回声）。
	time.Sleep(1500 * time.Millisecond)
	if n := len(sc.out.eventsOf("voice.transcript.final")); n > 1 {
		var texts []string
		for _, e := range sc.out.eventsOf("voice.transcript.final") {
			texts = append(texts, strAny(e.ev.Payload["text"]))
		}
		t.Errorf("echo created extra turns: %v", texts)
	}
	if n := len(sc.out.eventsOf("voice.turn.started")); n > 1 {
		t.Errorf("echo started extra turn: %d", n)
	}
	sc.assertNoSimErrors(t)
}

// ───────────────────────── 场景 6：思考中（播报前）用户开口 ─────────────────────────

func TestVoiceLiveScenarioInterruptWhileThinking(t *testing.T) {
	sc := newLiveScenario(t, scenarioOpts{
		AEC:        true,
		BargeInVAD: true,
		Replies: []agentReply{
			{Text: longStoryText, FirstDelay: 2200 * time.Millisecond, ChunkRunes: 4, ChunkEvery: 25 * time.Millisecond},
			{Text: "好的，你说。", FirstDelay: 100 * time.Millisecond, ChunkRunes: 4, ChunkEvery: 25 * time.Millisecond},
		},
	})
	t0 := time.Now()
	sc.sim.Say("u1", fixturePCM(t, "zh1.wav"))
	fin1 := sc.waitNth(t, "voice.transcript.final", 1, 15*time.Second, nil)
	started1 := sc.waitNth(t, "voice.response.started", 1, 15*time.Second, nil)
	resp1 := strAny(started1.ev.Payload["response_id"])
	turn1 := strAny(started1.ev.Payload["turn_id"])
	t.Logf("turn1 committed text=%q resp=%s; assistant still thinking (FirstDelay=2.2s)...", strAny(fin1.ev.Payload["text"]), resp1)
	// 思考期间立刻说第二句（7.9s 长句，横跨助手开始播报的时刻）。
	sc.sim.Say("u2", fixturePCM(t, "zh2.wav"))
	lg := sc.sim.waitSegFed("u2", 15*time.Second)
	if lg == nil {
		t.Fatal("u2 not fed")
	}

	// 助手开始播报时必须立刻被打断（reason=overlap），且用户这句话保持完整。
	barge := sc.waitNth(t, "voice.barge_in", 1, 12*time.Second, nil)
	ended1 := sc.waitRespEnded(t, resp1, 5*time.Second)
	t1 := sc.waitTurnEvent(t, turn1, 5*time.Second)
	t.Logf("[overlap] at +%dms(u2 onset) reason=%v | resp1 ended=%v turn1=%v",
		dtMs(lg.onset, barge.at), barge.ev.Payload["reason"], ended1.ev.Payload["reason"], t1.ev.Payload["status"])
	if strAny(barge.ev.Payload["reason"]) != "overlap" {
		t.Errorf("barge reason=%q want overlap", strAny(barge.ev.Payload["reason"]))
	}
	if strAny(ended1.ev.Payload["reason"]) != "interrupted" {
		t.Errorf("resp1 ended=%q want interrupted", strAny(ended1.ev.Payload["reason"]))
	}
	if strAny(t1.ev.Payload["status"]) != "interrupted" {
		t.Errorf("turn1 status=%q want interrupted", strAny(t1.ev.Payload["status"]))
	}

	// 用户整句说完 → 只提交一次、转写完整（不能被切成碎片回合）。
	fin2 := sc.waitNth(t, "voice.transcript.final", 2, 20*time.Second, nil)
	text2 := strAny(fin2.ev.Payload["text"])
	t.Logf("turn2 transcript=%q (span=%dms)", text2, dtMs(lg.onset, fin2.at))
	if !strings.Contains(text2, "发布计划") || !strings.Contains(text2, "延迟") {
		t.Errorf("second utterance truncated: %q", text2)
	}
	started2 := sc.waitNth(t, "voice.response.started", 2, 15*time.Second, nil)
	resp2 := strAny(started2.ev.Payload["response_id"])
	turn2 := strAny(started2.ev.Payload["turn_id"])
	played2, ok := sc.sim.waitPlayed(resp2, 20*time.Second)
	if !ok {
		t.Fatalf("resp2 never played")
	}
	ended2 := sc.waitRespEnded(t, resp2, 25*time.Second)
	t2 := sc.waitTurnEvent(t, turn2, 5*time.Second)
	t.Logf("turn2 resp=%s firstPlay=+%dms(fin2) ended=%v status=%v | %s",
		resp2, dtMs(fin2.at, played2), ended2.ev.Payload["reason"], t2.ev.Payload["status"], fmtLatency(sc.latencyFor(turn2)))
	if strAny(ended2.ev.Payload["reason"]) != "completed" {
		t.Errorf("resp2 ended=%q want completed", strAny(ended2.ev.Payload["reason"]))
	}
	if strAny(t2.ev.Payload["status"]) != "completed" {
		t.Errorf("turn2 status=%q want completed", strAny(t2.ev.Payload["status"]))
	}
	// 全程只能有 2 个 turn、2 个 final、1 次打断。
	if n := len(sc.out.eventsOf("voice.turn.started")); n != 2 {
		t.Errorf("turn.started count=%d want 2", n)
	}
	if n := len(sc.out.eventsOf("voice.transcript.final")); n != 2 {
		t.Errorf("transcript.final count=%d want 2", n)
	}
	if n := sc.out.countEvents("voice.barge_in"); n != 1 {
		t.Errorf("barge_in count=%d want 1", n)
	}
	if n := sc.out.countEvents("voice.error"); n > 0 {
		for _, e := range sc.out.eventsOf("voice.error") {
			t.Logf("voice.error: %v", e.ev.Payload)
		}
		t.Errorf("unexpected voice.error events: %d", n)
	}
	sc.assertNoSimErrors(t)
	t.Logf("thinking-interrupt total=%dms", time.Since(t0).Milliseconds())
}

// 默认（无 AEC、只认关键字）：播报期用户说了一句不含关键字的普通话（6.9s 真实人声），
// 不得打断播报、不得起新回合；播报结束后正常说话必须仍能工作（输入/状态没被搞坏）。
func TestVoiceLiveScenarioKeywordOnlyIgnoresNonKeywordSpeech(t *testing.T) {
	sc := newLiveScenario(t, scenarioOpts{
		Replies: []agentReply{
			{Text: "好的，我来给你讲一个故事。从前有一座山，山里有一座庙。", FirstDelay: 100 * time.Millisecond, ChunkRunes: 4, ChunkEvery: 25 * time.Millisecond},
			{Text: "好的，我在。", FirstDelay: 100 * time.Millisecond, ChunkRunes: 4, ChunkEvery: 25 * time.Millisecond},
		},
	})
	sc.sim.Say("u1", fixturePCM(t, "zh1.wav"))
	started1 := sc.waitNth(t, "voice.response.started", 1, 15*time.Second, nil)
	resp1 := strAny(started1.ev.Payload["response_id"])
	if _, ok := sc.sim.waitPlayed(resp1, 20*time.Second); !ok {
		t.Fatalf("resp1 never played")
	}
	time.Sleep(300 * time.Millisecond)
	// 播报期说一句普通话（2.5s，无关键字，且在播报结束前就说完）——关键字路不触发打断。
	sc.sim.Say("speech", fixturePCM(t, "td_question.wav"))
	if lg := sc.sim.waitSegFed("speech", 15*time.Second); lg == nil {
		t.Fatal("speech segment not fed")
	}
	ended := sc.waitRespEnded(t, resp1, 30*time.Second)
	if strAny(ended.ev.Payload["reason"]) != "completed" {
		t.Errorf("resp1 ended=%q want completed", strAny(ended.ev.Payload["reason"]))
	}
	if n := sc.out.countEvents("voice.barge_in"); n != 0 {
		t.Errorf("non-keyword speech triggered barge_in: %d", n)
	}
	if n := sc.out.countEvents("voice.transcript.final"); n != 1 {
		t.Errorf("speech during playback created extra transcript.final: %d", n)
	}
	// 播报结束后重新说一句：必须正常识别并回复。
	sc.sim.Say("u2", fixturePCM(t, "zh_short.wav"))
	fin2 := sc.waitNth(t, "voice.transcript.final", 2, 15*time.Second, nil)
	if got := strAny(fin2.ev.Payload["text"]); !strings.Contains(got, "打开音乐") {
		t.Errorf("turn2 transcript=%q want 打开音乐", got)
	}
	started2 := sc.waitNth(t, "voice.response.started", 2, 15*time.Second, nil)
	resp2 := strAny(started2.ev.Payload["response_id"])
	turn2 := strAny(started2.ev.Payload["turn_id"])
	if _, ok := sc.sim.waitPlayed(resp2, 20*time.Second); !ok {
		t.Fatalf("resp2 never played")
	}
	ended2 := sc.waitRespEnded(t, resp2, 25*time.Second)
	done2 := sc.waitTurnEvent(t, turn2, 5*time.Second)
	t.Logf("after ignored speech: transcript=%q resp=%s ended=%v turn=%v | %s",
		strAny(fin2.ev.Payload["text"]), resp2, ended2.ev.Payload["reason"], done2.ev.Payload["status"], fmtLatency(sc.latencyFor(turn2)))
	if strAny(ended2.ev.Payload["reason"]) != "completed" {
		t.Errorf("resp2 ended=%q want completed", strAny(ended2.ev.Payload["reason"]))
	}
	sc.assertNoSimErrors(t)
	if n := sc.out.countEvents("voice.error"); n > 0 {
		for _, e := range sc.out.eventsOf("voice.error") {
			t.Logf("voice.error: %v", e.ev.Payload)
		}
		t.Errorf("unexpected voice.error events: %d", n)
	}
}
