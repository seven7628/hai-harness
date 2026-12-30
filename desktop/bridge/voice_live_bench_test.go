package main

// 真实组件性能基准（默认 skip，仅 VOICE_LIVE_TEST=1 时跑）：
//
//	go test ./desktop/bridge -run TestVoiceLiveBench -count=1 -v
//
// 量的是本机真实组件：X-ASR 真流式（/v1/realtime :8001）、Qwen3-ASR 整段终稿（:8000）、
// Qwen3-TTS（:8000，流式 vs 非流式）、以及整条链路的分阶段首声时延（真实 Speech/Voice
// Runtime + 模拟客户端播放，LLM 是确定性 stub，时延可控）。同时在运行期间采样两个
// sidecar 进程的 CPU 时间与 RSS。

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"sort"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/seven7628/hai-harness/speech"
	speechtts "github.com/seven7628/hai-harness/speech/tts"
	"github.com/seven7628/hai-harness/voice"
	voiceasr "github.com/seven7628/hai-harness/voice/asr"
)

func benchStats(ds []time.Duration) (min, p50, max, mean time.Duration) {
	if len(ds) == 0 {
		return 0, 0, 0, 0
	}
	cp := append([]time.Duration(nil), ds...)
	sort.Slice(cp, func(i, j int) bool { return cp[i] < cp[j] })
	min, max = cp[0], cp[len(cp)-1]
	p50 = cp[len(cp)/2]
	var sum time.Duration
	for _, d := range cp {
		sum += d
	}
	mean = sum / time.Duration(len(cp))
	return
}

// ───────────────────────── 进程资源采样 ─────────────────────────

type procSample struct {
	name    string
	pid     int
	cpuSec  float64
	rssKB   int
	at      time.Time
	started bool
}

type procSampler struct {
	mu      sync.Mutex
	samples map[string][]procSample
	stopCh  chan struct{}
	wg      sync.WaitGroup
	start   time.Time
}

func parseCPUTime(s string) float64 {
	parts := strings.Split(strings.TrimSpace(s), ":")
	var sec float64
	for _, p := range parts {
		v, _ := strconv.ParseFloat(p, 64)
		sec = sec*60 + v
	}
	return sec
}

func findPid(pattern string) int {
	out, err := exec.Command("pgrep", "-f", pattern).Output()
	if err != nil {
		return 0
	}
	lines := strings.Split(strings.TrimSpace(string(out)), "\n")
	if len(lines) == 0 {
		return 0
	}
	pid, _ := strconv.Atoi(strings.TrimSpace(lines[0]))
	return pid
}

func startProcSampler(t *testing.T) *procSampler {
	t.Helper()
	ps := &procSampler{samples: map[string][]procSample{}, stopCh: make(chan struct{}), start: time.Now()}
	targets := []struct{ name, pattern string }{
		{"xasr-realtime", "xasr_realtime_server.py"},
		{"mlx-audio", "mlx_audio.server"},
	}
	pids := map[string]int{}
	for _, tg := range targets {
		pids[tg.name] = findPid(tg.pattern)
	}
	ps.wg.Add(1)
	go func() {
		defer ps.wg.Done()
		tk := time.NewTicker(250 * time.Millisecond)
		defer tk.Stop()
		sample := func() {
			for _, tg := range targets {
				pid := pids[tg.name]
				if pid == 0 {
					continue
				}
				out, err := exec.Command("ps", "-o", "cputime=,rss=", "-p", strconv.Itoa(pid)).Output()
				if err != nil {
					continue
				}
				fields := strings.Fields(string(out))
				if len(fields) < 2 {
					continue
				}
				// cputime 是 mm:ss.ss 或 hh:mm:ss.ss；rss 是最后一列（KB）。
				cpu := parseCPUTime(fields[len(fields)-2])
				rss, _ := strconv.Atoi(fields[len(fields)-1])
				ps.mu.Lock()
				ps.samples[tg.name] = append(ps.samples[tg.name], procSample{name: tg.name, pid: pid, cpuSec: cpu, rssKB: rss, at: time.Now()})
				ps.mu.Unlock()
			}
		}
		sample()
		for {
			select {
			case <-ps.stopCh:
				sample()
				return
			case <-tk.C:
				sample()
			}
		}
	}()
	return ps
}

func (ps *procSampler) report() string {
	close(ps.stopCh)
	ps.wg.Wait()
	ps.mu.Lock()
	defer ps.mu.Unlock()
	var parts []string
	for name, ss := range ps.samples {
		if len(ss) < 2 {
			parts = append(parts, fmt.Sprintf("%s: pid=未找到", name))
			continue
		}
		first, last := ss[0], ss[len(ss)-1]
		wall := last.at.Sub(first.at).Seconds()
		cpuPct := 0.0
		if wall > 0 {
			cpuPct = (last.cpuSec - first.cpuSec) / wall * 100
		}
		maxRSS := 0
		for _, s := range ss {
			if s.rssKB > maxRSS {
				maxRSS = s.rssKB
			}
		}
		parts = append(parts, fmt.Sprintf("%s pid=%d cpu=%.0f%% peakRSS=%.0fMB", name, first.pid, cpuPct, float64(maxRSS)/1024))
	}
	sort.Strings(parts)
	return strings.Join(parts, " | ")
}

// ───────────────────────── 1) Qwen3-ASR 整段终稿 ─────────────────────────

func TestVoiceLiveBenchASRFinal(t *testing.T) {
	if os.Getenv("VOICE_LIVE_TEST") != "1" {
		t.Skip("VOICE_LIVE_TEST != 1")
	}
	asrModel, _, mlxBase, _, _ := scenarioEnv(t, t.Name())
	prov := voiceasr.NewMLXAudioProvider(voiceasr.MLXAudioConfig{BaseURL: mlxBase, Model: asrModel})
	format := voice.AudioFormat{Codec: "pcm16", SampleRate: 16000, Channels: 1, FrameMs: 20}
	fixtures := []struct {
		name string
		file string
		want string
	}{
		{"zh_short", "zh_short.wav", "打开音乐"},
		{"td_strong", "td_strong.wav", "把灯打开"},
		{"zh1", "zh1.wav", "测试一下语音识别"},
		{"td_question", "td_question.wav", "天气"},
		{"en1", "en1.wav", "configuration file"},
		{"zh3", "zh3.wav", "配置文件"},
		{"zh2", "zh2.wav", "发布计划"},
	}
	sampler := startProcSampler(t)
	// 预热（模型懒加载，首请求不计入）
	_, _ = prov.Transcribe(context.Background(), voice.ASRRequest{
		InputID: "warm", Format: format, PCM: fixturePCM(t, "zh_short.wav"), DurationMs: 2000,
	})
	for _, fx := range fixtures {
		pcm := fixturePCM(t, fx.file)
		req := voice.ASRRequest{InputID: "bench", Format: format, PCM: pcm, DurationMs: int64(len(pcm) / 32)}
		var ds []time.Duration
		var last string
		for i := 0; i < 5; i++ {
			st := time.Now()
			res, err := prov.Transcribe(context.Background(), req)
			d := time.Since(st)
			if err != nil {
				t.Fatalf("%s: Transcribe: %v", fx.name, err)
			}
			ds = append(ds, d)
			last = res.Text
		}
		min, p50, max, mean := benchStats(ds)
		okText := strings.Contains(last, fx.want)
		t.Logf("[asr-final] %-12s audio=%4dms runs=5 min=%3dms p50=%3dms mean=%3dms max=%3dms ok=%v text=%q",
			fx.name, len(pcm)/32, min.Milliseconds(), p50.Milliseconds(), mean.Milliseconds(), max.Milliseconds(), okText, last)
		if !okText {
			t.Errorf("%s: transcript %q missing %q", fx.name, last, fx.want)
		}
	}
	t.Logf("[proc] %s", sampler.report())
}

// ───────────────────────── 2) X-ASR 真流式 partial ─────────────────────────

func TestVoiceLiveBenchASRRealtime(t *testing.T) {
	if os.Getenv("VOICE_LIVE_TEST") != "1" {
		t.Skip("VOICE_LIVE_TEST != 1")
	}
	asrModel, _, mlxBase, rtBase, rtModel := scenarioEnv(t, t.Name())
	prov := voiceasr.NewMLXAudioProvider(voiceasr.MLXAudioConfig{
		BaseURL: mlxBase, Model: asrModel, RealtimeModel: rtModel, RealtimeBaseURL: rtBase,
	})
	rp, ok := voice.ASRRealtime(prov)
	if !ok {
		t.Fatal("mlx_audio provider does not negotiate realtime ASR")
	}
	format := voice.AudioFormat{Codec: "pcm16", SampleRate: 16000, Channels: 1, FrameMs: 20}
	fixtures := []struct {
		name string
		file string
	}{
		{"zh1", "zh1.wav"}, {"en1", "en1.wav"}, {"zh2", "zh2.wav"},
	}
	sampler := startProcSampler(t)
	const frameBytes = 640
	for _, fx := range fixtures {
		pcm := fixturePCM(t, fx.file)
		for run := 0; run < 2; run++ {
			type part struct {
				at   time.Duration
				text string
			}
			var mu sync.Mutex
			var parts []part
			ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
			var start time.Time
			sess, err := rp.OpenRealtime(ctx, voice.ASRRealtimeOptions{
				InputID: "bench", Format: format,
				OnPartial: func(p voice.ASRPartial) {
					mu.Lock()
					parts = append(parts, part{at: time.Since(start), text: p.Text})
					mu.Unlock()
				},
			})
			if err != nil {
				cancel()
				t.Fatalf("%s open realtime: %v", fx.name, err)
			}
			start = time.Now()
			for off := 0; off+frameBytes <= len(pcm); off += frameBytes {
				// 按 20ms 实时节奏喂帧（太快会把服务端 chunk 节奏打乱，测不出真实首字时延）
				next := start.Add(time.Duration(off/frameBytes+1) * 20 * time.Millisecond)
				if d := time.Until(next); d > 0 {
					time.Sleep(d)
				}
				if err := sess.Feed(pcm[off : off+frameBytes]); err != nil {
					t.Fatalf("%s feed: %v", fx.name, err)
				}
			}
			time.Sleep(500 * time.Millisecond) // 收尾最后一两个 chunk 的 partial
			sess.Cancel()
			cancel()
			mu.Lock()
			ps := append([]part(nil), parts...)
			mu.Unlock()
			if len(ps) == 0 {
				t.Errorf("%s run %d: no partial received", fx.name, run)
				continue
			}
			var gaps []time.Duration
			for i := 1; i < len(ps); i++ {
				gaps = append(gaps, ps[i].at-ps[i-1].at)
			}
			var medGap time.Duration
			if len(gaps) > 0 {
				_, medGap, _, _ = benchStats(gaps)
			}
			last := ps[len(ps)-1]
			t.Logf("[asr-realtime] %-4s run=%d audio=%4dms firstPartial=%4dms partials=%2d medGap=%3dms lastPartialAt=%4dms text=%q",
				fx.name, run, len(pcm)/32, ps[0].at.Milliseconds(), len(ps), medGap.Milliseconds(), last.at.Milliseconds(), last.text)
		}
	}
	t.Logf("[proc] %s", sampler.report())
}

// ───────────────────────── 3) Qwen3-TTS（流式 vs 非流式） ─────────────────────────

func TestVoiceLiveBenchTTS(t *testing.T) {
	if os.Getenv("VOICE_LIVE_TEST") != "1" {
		t.Skip("VOICE_LIVE_TEST != 1")
	}
	_, ttsModel, mlxBase, _, _ := scenarioEnv(t, t.Name())
	prov := speechtts.NewMLXAudioProvider(speechtts.MLXAudioConfig{BaseURL: mlxBase, Model: ttsModel})
	voiceSpec := speech.VoiceSpec{Provider: "mlx_audio", Model: ttsModel, VoiceID: "Vivian", Language: "zh-CN", Format: "wav", SampleRate: 24000, Channels: 1}
	texts := []struct {
		name string
		text string
	}{
		{"short(5)", "好的，我在。"},
		{"medium(17)", "今天北京晴，气温十二度，出门记得带件外套。"},
		{"long(44)", "好的，我来给你讲一个故事。从前有一座山，山里有一座庙，庙里有一个老和尚，每天都在给小和尚讲故事。"},
	}
	sampler := startProcSampler(t)
	warm := speech.TTSSynthesizeRequest{Text: "预热一下。", Voice: voiceSpec, Format: "wav"}
	if st, err := prov.Stream(context.Background(), warm); err == nil {
		for {
			_, err := st.Recv()
			if err != nil {
				break
			}
		}
		_ = st.Close()
	}
	for _, tc := range texts {
		req := speech.TTSSynthesizeRequest{Text: tc.text, Voice: voiceSpec, Format: "wav"}
		// 非流式整段
		var wholeDs []time.Duration
		var durMs int64
		for i := 0; i < 2; i++ {
			st := time.Now()
			res, err := prov.Synthesize(context.Background(), req)
			if err != nil {
				t.Fatalf("%s synthesize: %v", tc.name, err)
			}
			wholeDs = append(wholeDs, time.Since(st))
			durMs = res.Duration.Milliseconds()
			if durMs == 0 {
				durMs = int64(len(res.Audio))
			}
		}
		_, wholeP50, _, _ := benchStats(wholeDs)
		// 段内流式（0.32s/片）
		var firstDs, totalDs []time.Duration
		var chunks int
		for i := 0; i < 3; i++ {
			st := time.Now()
			stream, err := prov.Stream(context.Background(), req)
			if err != nil {
				t.Fatalf("%s stream: %v", tc.name, err)
			}
			var first time.Duration
			n := 0
			for {
				ev, err := stream.Recv()
				if errors.Is(err, io.EOF) {
					break
				}
				if err != nil {
					t.Fatalf("%s stream recv: %v", tc.name, err)
				}
				if len(ev.AudioDelta) == 0 {
					continue
				}
				if n == 0 {
					first = time.Since(st)
				}
				n++
			}
			_ = stream.Close()
			total := time.Since(st)
			firstDs = append(firstDs, first)
			totalDs = append(totalDs, total)
			chunks = n
		}
		_, firstP50, _, _ := benchStats(firstDs)
		_, totalP50, _, _ := benchStats(totalDs)
		t.Logf("[tts] %-10s audio=%4dms | non-stream whole p50=%4dms | stream firstDelta p50=%4dms total p50=%4dms chunks=%d",
			tc.name, durMs, wholeP50.Milliseconds(), firstP50.Milliseconds(), totalP50.Milliseconds(), chunks)
	}
	t.Logf("[proc] %s", sampler.report())
}

// ───────────────────────── 4) 整条链路分阶段首声时延 ─────────────────────────

func TestVoiceLiveBenchPipeline(t *testing.T) {
	if os.Getenv("VOICE_LIVE_TEST") != "1" {
		t.Skip("VOICE_LIVE_TEST != 1")
	}
	sc := newLiveScenario(t, scenarioOpts{Replies: []agentReply{
		{Text: "好的，收到了。", FirstDelay: 200 * time.Millisecond, ChunkRunes: 4, ChunkEvery: 25 * time.Millisecond},
		{Text: "好的，收到了。", FirstDelay: 200 * time.Millisecond, ChunkRunes: 4, ChunkEvery: 25 * time.Millisecond},
		{Text: "好的，收到了。", FirstDelay: 200 * time.Millisecond, ChunkRunes: 4, ChunkEvery: 25 * time.Millisecond},
		{Text: "好的，收到了。", FirstDelay: 200 * time.Millisecond, ChunkRunes: 4, ChunkEvery: 25 * time.Millisecond},
	}})
	inputs := []string{"zh_short.wav", "td_strong.wav", "td_question.wav", "zh1.wav"}
	sampler := startProcSampler(t)
	type stageRec struct {
		label           string
		silenceWait     int64
		asr             int64
		llm             int64
		firstSentence   int64
		firstSound      int64
		serverTotal     int64
		clientFirstPlay int64
		text            string
	}
	var recs []stageRec
	for i, file := range inputs {
		pcm := fixturePCM(t, file)
		_, lastMs := pcmSpeechBoundsMs(pcm)
		sc.sim.Say(fmt.Sprintf("u%d", i), pcm)
		fin := sc.waitNth(t, "voice.transcript.final", i+1, 15*time.Second, nil)
		started := sc.waitNth(t, "voice.response.started", i+1, 15*time.Second, nil)
		respID := strAny(started.ev.Payload["response_id"])
		turnID := strAny(started.ev.Payload["turn_id"])
		playedAt, ok := sc.sim.waitPlayed(respID, 20*time.Second)
		if !ok {
			t.Fatalf("%s: no playback", file)
		}
		ended := sc.waitRespEnded(t, respID, 25*time.Second)
		sc.waitTurnEvent(t, turnID, 5*time.Second)
		if strAny(ended.ev.Payload["reason"]) != "completed" {
			t.Fatalf("%s: ended=%v", file, ended.ev.Payload["reason"])
		}
		lat := sc.latencyFor(turnID)
		if lat == nil {
			t.Fatalf("%s: no latency", file)
		}
		rec := stageRec{label: file, text: strAny(fin.ev.Payload["text"]), serverTotal: lat.ServerTotalMs}
		for _, st := range lat.Stages {
			switch st.Key {
			case "silence_wait":
				rec.silenceWait = st.DurationMs
			case "asr":
				rec.asr = st.DurationMs
			case "first_words":
				rec.llm = st.DurationMs
			case "first_sentence":
				rec.firstSentence = st.DurationMs
			case "first_sound":
				rec.firstSound = st.DurationMs
			}
		}
		// 客户端视角：真实语音末帧 → 首帧音频开始播放（含端点等待 + ASR + LLM + TTS + 客户端收帧/解码）
		lg := sc.sim.segLog(fmt.Sprintf("u%d", i))
		if lg != nil {
			speechEndWall := lg.onset.Add(time.Duration(lastMs) * time.Millisecond)
			rec.clientFirstPlay = playedAt.Sub(speechEndWall).Milliseconds()
		}
		recs = append(recs, rec)
		t.Logf("[pipeline] %-16s text=%q | server_total=%3dms (silence=%3d asr=%3d llm_first_words=%3d first_sentence=%2d first_sound=%3d) | client speech_end→first_play=%4dms",
			rec.label, rec.text, rec.serverTotal, rec.silenceWait, rec.asr, rec.llm, rec.firstSentence, rec.firstSound, rec.clientFirstPlay)
	}
	var totals, waits, asrs, llms, sounds, clients []time.Duration
	for _, r := range recs {
		totals = append(totals, time.Duration(r.serverTotal)*time.Millisecond)
		waits = append(waits, time.Duration(r.silenceWait)*time.Millisecond)
		asrs = append(asrs, time.Duration(r.asr)*time.Millisecond)
		llms = append(llms, time.Duration(r.llm)*time.Millisecond)
		sounds = append(sounds, time.Duration(r.firstSound)*time.Millisecond)
		clients = append(clients, time.Duration(r.clientFirstPlay)*time.Millisecond)
	}
	stat := func(name string, ds []time.Duration) string {
		min, p50, max, _ := benchStats(ds)
		return fmt.Sprintf("%s min/p50/max=%d/%d/%dms", name, min.Milliseconds(), p50.Milliseconds(), max.Milliseconds())
	}
	t.Logf("[pipeline-summary] %s | %s | %s | %s | %s | %s", stat("server_total", totals), stat("silence_wait", waits),
		stat("asr", asrs), stat("llm_first_words", llms), stat("first_sound", sounds), stat("client_first_play", clients))
	t.Logf("[proc] %s", sampler.report())
	sc.assertNoSimErrors(t)
}
