package voice

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"
)

// ─────────────────────── 流式 ASR 假实现（P4） ───────────────────────

// testStreamStep 是流式脚本里的一步：回调一条**累计**文本（与 provider 契约一致）。
type testStreamStep struct {
	Text string
	// Wait 非空则等它被 close 后再回调这一步（让用例控制增量出现的时机）。
	Wait <-chan struct{}
	// Block 为 true 时回调完这一步就阻塞直到 ctx 取消（验证端点的取消）。
	Block bool
}

type testStreamScript struct {
	Steps []testStreamStep
	// Err 在脚本走完后返回（用来测「中途失败」）。
	Err error
}

// streamASR 是「能力位 + 可选接口都成立」的 ASR provider。
type streamASR struct {
	*testASR
	streamMu      sync.Mutex
	streamScripts []testStreamScript
	streamCalls   int
	streamReqs    []ASRRequest
	// cancelObserved 在 Block 步骤等到 ctx 取消时收到 ctx.Err()。
	cancelObserved chan error
}

func newStreamASR(text string) *streamASR {
	return &streamASR{testASR: newFakeASR(text)}
}

func (f *streamASR) Capabilities() ASRCapabilities {
	return ASRCapabilities{Streaming: true, MaxAudioMs: 300000}
}

func (f *streamASR) EnqueueStream(scripts ...testStreamScript) *streamASR {
	f.streamMu.Lock()
	defer f.streamMu.Unlock()
	f.streamScripts = append(f.streamScripts, scripts...)
	return f
}

func (f *streamASR) StreamCalls() int {
	f.streamMu.Lock()
	defer f.streamMu.Unlock()
	return f.streamCalls
}

func (f *streamASR) StreamTranscribe(ctx context.Context, req ASRRequest, onPartial func(ASRPartial)) error {
	f.streamMu.Lock()
	f.streamCalls++
	f.streamReqs = append(f.streamReqs, req)
	var sc testStreamScript
	if len(f.streamScripts) > 0 {
		sc = f.streamScripts[0]
		f.streamScripts = f.streamScripts[1:]
	}
	f.streamMu.Unlock()
	for _, step := range sc.Steps {
		if step.Wait != nil {
			select {
			case <-step.Wait:
			case <-ctx.Done():
				return ctx.Err()
			}
		}
		if step.Text != "" {
			onPartial(ASRPartial{Text: step.Text, Language: "zh-CN"})
		}
		if step.Block {
			<-ctx.Done()
			if f.cancelObserved != nil {
				select {
				case f.cancelObserved <- ctx.Err():
				default:
				}
			}
			return ctx.Err()
		}
	}
	return sc.Err
}

// partialTexts 取出已发出的 voice.transcript.partial 文本序列。
func partialTexts(out *fakeOut) []string {
	var texts []string
	for _, ev := range out.eventsSnapshot() {
		if ev.Type == "voice.transcript.partial" {
			if s, ok := ev.Payload["text"].(string); ok {
				texts = append(texts, s)
			}
		}
	}
	return texts
}

func waitPartialText(t *testing.T, out *fakeOut, want string, timeout time.Duration) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		for _, tx := range partialTexts(out) {
			if tx == want {
				return
			}
		}
		time.Sleep(2 * time.Millisecond)
	}
	t.Fatalf("timeout waiting for partial %q; got %v", want, partialTexts(out))
}

func feedSpeechFrames(t *testing.T, rt *Runtime, inputID string, n int, gap time.Duration) {
	t.Helper()
	for i := 0; i < n; i++ {
		if err := rt.Send(MsgAudioFrame{InputID: inputID, Data: loudFrames(1)}); err != nil {
			t.Fatalf("Send frame: %v", err)
		}
		if gap > 0 {
			time.Sleep(gap)
		}
	}
}

func streamingPartialConfig(interval time.Duration) func(*SessionConfig) {
	return func(c *SessionConfig) {
		c.PartialASRInterval = interval
		c.PartialASRMinAudio = 60 * time.Millisecond
		c.PartialASRStreaming = true
	}
}

// 说话中：流式增量到达即发 voice.transcript.partial（逐字长出来，不去重错杀）；
// 端点之后的最终文本仍只走一次整段 ASR + 一次 voice.transcript.final / submit。
func TestActorStreamingPartialFollowsDeltasAndFinalIsWholeASR(t *testing.T) {
	gate1 := make(chan struct{})
	gate2 := make(chan struct{})
	asr := newStreamASR("最终整段文本").EnqueueStream(testStreamScript{
		Steps: []testStreamStep{
			{Text: "你在"},
			{Text: "你在干", Wait: gate1},
			{Text: "你在干什么", Wait: gate2},
		},
	})
	// interval 05s：整个用例只允许一发流式请求，脚本完全可控。
	rt, agent, _, out, _ := newTestRuntime(t, asr, streamingPartialConfig(5*time.Second))
	out.waitControl(t, "voice.session.ready", time.Second)

	sendInput(t, rt, "in_1")
	feedSpeechFrames(t, rt, "in_1", 20, 2*time.Millisecond)

	waitPartialText(t, out, "你在", 2*time.Second)
	if got := partialTexts(out); len(got) != 1 {
		t.Fatalf("partials = %v, want 只有首条", got)
	}
	close(gate1)
	waitPartialText(t, out, "你在干", 2*time.Second)
	if got := partialTexts(out); len(got) != 2 {
		t.Fatalf("partials = %v, want 2 条（gate2 未放行）", got)
	}
	// 说话中不得有 final、不得提交回合。
	for _, ev := range out.eventsSnapshot() {
		if ev.Type == "voice.transcript.final" {
			t.Fatalf("unexpected final while speaking: %+v", ev.Payload)
		}
	}
	if n := len(agent.submitsSnapshot()); n != 0 {
		t.Fatalf("submits while speaking = %d, want 0", n)
	}
	close(gate2)
	waitPartialText(t, out, "你在干什么", 2*time.Second)

	// 说完：最终文本来自整段 ASR（不是流式那条），且只发一次 final。
	if err := rt.Send(MsgInputStopped{InputID: "in_1", Reason: "ptt"}); err != nil {
		t.Fatalf("Send stopped: %v", err)
	}
	fin := out.waitControl(t, "voice.transcript.final", 2*time.Second)
	if got := fin.Payload["text"]; got != "最终整段文本" {
		t.Fatalf("final text = %v, want 最终整段文本（整段 ASR 的结果）", got)
	}
	out.waitControl(t, "voice.turn.committed", 2*time.Second)

	finals := 0
	for _, ev := range out.eventsSnapshot() {
		if ev.Type == "voice.transcript.final" {
			finals++
		}
	}
	if finals != 1 {
		t.Fatalf("voice.transcript.final count = %d, want 1", finals)
	}
	if n := len(agent.submitsSnapshot()); n != 1 {
		t.Fatalf("submit count = %d, want 1", n)
	}
	if got := partialTexts(out); len(got) != 3 || got[0] != "你在" || got[1] != "你在干" || got[2] != "你在干什么" {
		t.Fatalf("partials = %v", got)
	}
	if n := asr.StreamCalls(); n != 1 {
		t.Fatalf("StreamTranscribe calls = %d, want 1", n)
	}
	if n := asr.Calls(); n != 1 {
		t.Fatalf("Transcribe calls = %d, want 1（只有端点后的整段 ASR）", n)
	}
}

// 每次快照都从第一句重新解码：流的头几条会回到上一次已经显示过的前缀，
// 回显不得往回退（否则桌宠气泡会闪回「你好」）。
func TestActorStreamingPartialNeverRegresses(t *testing.T) {
	asr := newStreamASR("最终").EnqueueStream(
		testStreamScript{Steps: []testStreamStep{
			{Text: "你好，请"},
			{Text: "你好，请用一句话"},
		}},
		testStreamScript{Steps: []testStreamStep{
			{Text: "你好"},             // 上一次已显示文本的前缀：跳过
			{Text: "你好，"},            // 前缀：跳过
			{Text: "你好，请用一句话介绍"},     // 长出来了：发
			{Text: "你好，请用一句话介绍你自己。"}, // 继续长：发
		}},
	)
	rt, _, _, out, _ := newTestRuntime(t, asr, streamingPartialConfig(10*time.Millisecond))
	out.waitControl(t, "voice.session.ready", time.Second)

	sendInput(t, rt, "in_1")
	deadline := time.Now().Add(3 * time.Second)
	for i := 0; time.Now().Before(deadline); i++ {
		feedSpeechFrames(t, rt, "in_1", 2, 3*time.Millisecond)
		if got := partialTexts(out); len(got) > 0 && got[len(got)-1] == "你好，请用一句话介绍你自己。" {
			break
		}
	}
	want := []string{"你好，请", "你好，请用一句话", "你好，请用一句话介绍", "你好，请用一句话介绍你自己。"}
	got := partialTexts(out)
	if len(got) != len(want) {
		t.Fatalf("partials = %v, want %v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("partial[%d] = %q, want %q (全部: %v)", i, got[i], want[i], got)
		}
	}
	// 说够 MinSpeechMs（VAD 判定太短会按 too_short 取消回合），再结束输入。
	feedSpeechFrames(t, rt, "in_1", 10, 2*time.Millisecond)
	if err := rt.Send(MsgInputStopped{InputID: "in_1", Reason: "ptt"}); err != nil {
		t.Fatalf("Send stopped: %v", err)
	}
	out.waitControl(t, "voice.transcript.final", 2*time.Second)
	if n := asr.StreamCalls(); n < 2 {
		t.Fatalf("StreamTranscribe calls = %d, want >=2（两次快照）", n)
	}
}

// 流在第一字之前就失败：该发仍要降级成原有的一次整段转写，且不写错误态。
func TestActorStreamingPartialFallsBackWhenStreamFailsEarly(t *testing.T) {
	asr := newStreamASR("x").EnqueueStream(testStreamScript{Err: errors.New("stream down")})
	asr.Enqueue(scriptedText("降级文本"), scriptedText("最终整段"))
	rt, agent, _, out, _ := newTestRuntime(t, asr, streamingPartialConfig(5*time.Second))
	out.waitControl(t, "voice.session.ready", time.Second)

	sendInput(t, rt, "in_1")
	feedSpeechFrames(t, rt, "in_1", 20, 2*time.Millisecond)
	waitPartialText(t, out, "降级文本", 2*time.Second)

	if err := rt.Send(MsgInputStopped{InputID: "in_1", Reason: "ptt"}); err != nil {
		t.Fatalf("Send stopped: %v", err)
	}
	fin := out.waitControl(t, "voice.transcript.final", 2*time.Second)
	if got := fin.Payload["text"]; got != "最终整段" {
		t.Fatalf("final text = %v, want 最终整段", got)
	}
	for _, ev := range out.eventsSnapshot() {
		if ev.Type == "voice.error" {
			t.Fatalf("stream/partial failures must stay silent, got %+v", ev.Payload)
		}
	}
	if n := len(agent.submitsSnapshot()); n != 1 {
		t.Fatalf("submit count = %d, want 1", n)
	}
	if n := asr.StreamCalls(); n != 1 {
		t.Fatalf("StreamTranscribe calls = %d, want 1", n)
	}
	if n := asr.Calls(); n != 2 {
		t.Fatalf("Transcribe calls = %d, want 2（一次降级 + 一次最终）", n)
	}
}

// 流已经吐出文本后再失败：不得再补发一次整段转写（会重复烧一次模型），错误静默。
func TestActorStreamingPartialMidStreamFailureIsSilent(t *testing.T) {
	asr := newStreamASR("最终整段").EnqueueStream(testStreamScript{
		Steps: []testStreamStep{{Text: "半句"}},
		Err:   errors.New("stream broke"),
	})
	rt, agent, _, out, _ := newTestRuntime(t, asr, streamingPartialConfig(5*time.Second))
	out.waitControl(t, "voice.session.ready", time.Second)

	sendInput(t, rt, "in_1")
	feedSpeechFrames(t, rt, "in_1", 20, 2*time.Millisecond)
	waitPartialText(t, out, "半句", 2*time.Second)
	// 流结束后 in-flight 清掉，但 interval 还没到：不应再有转写调用。
	time.Sleep(30 * time.Millisecond)
	if n := asr.Calls(); n != 0 {
		t.Fatalf("Transcribe calls while speaking = %d, want 0（已吐出文本后不降级重发）", n)
	}
	if err := rt.Send(MsgInputStopped{InputID: "in_1", Reason: "ptt"}); err != nil {
		t.Fatalf("Send stopped: %v", err)
	}
	fin := out.waitControl(t, "voice.transcript.final", 2*time.Second)
	if got := fin.Payload["text"]; got != "最终整段" {
		t.Fatalf("final text = %v, want 最终整段", got)
	}
	for _, ev := range out.eventsSnapshot() {
		if ev.Type == "voice.error" {
			t.Fatalf("stream failure must stay silent, got %+v", ev.Payload)
		}
	}
	if n := len(agent.submitsSnapshot()); n != 1 {
		t.Fatalf("submit count = %d, want 1", n)
	}
	if n := asr.Calls(); n != 1 {
		t.Fatalf("Transcribe calls = %d, want 1（只留最终那一次）", n)
	}
}

// 默认关（PartialASRStreaming=false）：即使 provider 支持流式也走原有伪流式（整段重转）。
func TestActorStreamingPartialOffByDefault(t *testing.T) {
	asr := newStreamASR("最终").EnqueueStream(testStreamScript{
		Steps: []testStreamStep{{Text: "不该出现的流式文本"}},
	})
	asr.Enqueue(scriptedText("伪流式"), scriptedText("最终"))
	rt, _, _, out, _ := newTestRuntime(t, asr, func(c *SessionConfig) {
		c.PartialASRInterval = 5 * time.Second
		c.PartialASRMinAudio = 60 * time.Millisecond
	})
	out.waitControl(t, "voice.session.ready", time.Second)

	sendInput(t, rt, "in_1")
	feedSpeechFrames(t, rt, "in_1", 20, 2*time.Millisecond)
	waitPartialText(t, out, "伪流式", 2*time.Second)
	if n := asr.StreamCalls(); n != 0 {
		t.Fatalf("StreamTranscribe calls = %d, want 0（未开开关不得走流式）", n)
	}
	for _, tx := range partialTexts(out) {
		if tx == "不该出现的流式文本" {
			t.Fatalf("streaming partial leaked with switch off: %v", partialTexts(out))
		}
	}
	if err := rt.Send(MsgInputStopped{InputID: "in_1", Reason: "ptt"}); err != nil {
		t.Fatalf("Send stopped: %v", err)
	}
	out.waitControl(t, "voice.transcript.final", 2*time.Second)
}

// 端点时取消在途的流式请求：本机 mlx 服务是串行推理，不取消就会把最终整段 ASR 堵在后面。
func TestActorStreamingPartialIsCancelledAtEndpoint(t *testing.T) {
	asr := newStreamASR("最终整段")
	asr.cancelObserved = make(chan error, 1)
	asr.EnqueueStream(testStreamScript{
		Steps: []testStreamStep{
			{Text: "开头"},
			{Text: "开头也说了", Block: true},
		},
	})
	rt, agent, _, out, _ := newTestRuntime(t, asr, streamingPartialConfig(5*time.Second))
	out.waitControl(t, "voice.session.ready", time.Second)

	sendInput(t, rt, "in_1")
	feedSpeechFrames(t, rt, "in_1", 20, 2*time.Millisecond)
	waitPartialText(t, out, "开头也说了", 2*time.Second)

	if err := rt.Send(MsgInputStopped{InputID: "in_1", Reason: "ptt"}); err != nil {
		t.Fatalf("Send stopped: %v", err)
	}
	fin := out.waitControl(t, "voice.transcript.final", 2*time.Second)
	if got := fin.Payload["text"]; got != "最终整段" {
		t.Fatalf("final text = %v, want 最终整段", got)
	}
	select {
	case err := <-asr.cancelObserved:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("stream ctx err = %v, want context.Canceled", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("端点后没有取消在途的流式请求（会堵住最终整段 ASR）")
	}
	out.waitControl(t, "voice.turn.committed", 2*time.Second)
	if n := len(agent.submitsSnapshot()); n != 1 {
		t.Fatalf("submit count = %d, want 1", n)
	}
	// 端点之后不得再有新的 partial（在途结果按 turn 状态丢弃）。
	if got := partialTexts(out); len(got) != 2 {
		t.Fatalf("partials = %v, want 2 条", got)
	}
}
