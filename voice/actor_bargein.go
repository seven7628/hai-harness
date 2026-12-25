package voice

import (
	"context"
	"strings"
	"time"

	"github.com/seven7628/hai-harness/voice/bargein"
)

// ─────────────────────────────── 打断（P1 barge-in） ───────────────────────────────
//
// 播报期间的麦克风帧不走 VAD/端点，只喂给 bargein.Engine 做打断检测：
//
//	· **融合路（VAD 自动打断）是 opt-in**：会话开了 BargeInVAD 且客户端声明 AEC
//	  （getUserMedia echoCancellation，随 input.started 上报）才启用。Silero 语音概率
//	  （与端点同一个内嵌模型，见 speechProber）+ 频谱 + 回声门持续够 bargeInMinSpeechMs
//	  就打断，用户直接开口说话即可，不用喊关键字；
//	· 否则**只认关键字**（停一下/别说了/stop…，bargein.DefaultKeywords）：外放 +
//	  开放空间下话筒会收到自己的 TTS 回流和环境人声，Silero 判它们也是语音
//	  （真实 TTS 回放 p≈0.96），融合路会一播报就自打断；
//	· 关键字来自增量转写（每 BargeInASRInterval 对播放期缓冲重转一次），
//	  转写文本若整段来自助手自己正在说的话（GeneratedText）就丢弃 —— 那是回声；
//	· 触发后：interruptActive(user_barge_in) 打断当前播报/生成，把打断前 1.2s 的
//	  麦克风音频当 preroll 起一个新的 VAD，用户这句话自然成为下一轮输入。
//
// 会话不开 BargeIn 时行为完全不变（onAudioFrame 里仍然丢麦 + 报 mic_ignored）。

const (
	bargeInBufMs = 1200
	// bargeInASRInterval 播放期增量转写的节拍：既给关键字检测，也别把本机
	// mlx_audio.server 打满（它同时还在合成 TTS）。
	bargeInASRInterval = 800 * time.Millisecond
	// bargeInMinSpeechMs 融合路要求「持续像人声」的最短时长：比按键/click 长、
	// 比一句真打断（通常 >500ms）短，也和 32ms 的 Silero 帧粒度对得上。
	bargeInMinSpeechMs = 200
	// bargeInEchoGraceMs 播报正常结束后的回声尾巴：这 250ms 的帧不进 VAD，
	// 否则外放余音会被当成「用户开口」起一个 TooShort 的回合（打断触发的结束不走这里）。
	bargeInEchoGrace = 250 * time.Millisecond
)

func (r *Runtime) bargeFormat() AudioFormat {
	if r.currentInput != nil {
		return r.currentInput.Format.Normalize()
	}
	return AudioFormat{Codec: "pcm16", SampleRate: 16000, Channels: 1, FrameMs: 20}.Normalize()
}

func (r *Runtime) bargeBufLimit() int {
	f := r.bargeFormat()
	bytesPerMs := f.SampleRate * f.Channels * 2 / 1000
	if f.Codec == "pcm8" {
		bytesPerMs = f.SampleRate * f.Channels / 1000
	}
	if bytesPerMs < 1 {
		bytesPerMs = 32
	}
	return bargeInBufMs * bytesPerMs
}

// feedBargeIn 处理播报期间的一帧麦克风音频；返回 true 表示这一帧触发了打断。
func (r *Runtime) feedBargeIn(data []byte) bool {
	// 融合路 = BargeInVAD 显式打开 + 客户端声明 AEC（见文件头注释）；默认只认关键字。
	keywordOnly := !(r.inputAEC && r.cfg.BargeInVAD)
	if r.barge == nil || r.bargeKeywordOnly != keywordOnly {
		r.barge = bargein.New(bargein.Config{KeywordOnly: keywordOnly, MinSpeechMs: bargeInMinSpeechMs})
		r.bargeKeywordOnly = keywordOnly
	}
	now := r.now()
	if r.bargeArmedAt.IsZero() {
		r.bargeArmedAt = now
		r.barge.Reset()
		r.bargeTranscript = ""
		r.bargeInFlight = false
		r.bargeLastAt = time.Time{}
		r.resetBargeProber()
	}
	r.bargeBuf = append(r.bargeBuf, data...)
	if limit := r.bargeBufLimit(); len(r.bargeBuf) > limit {
		r.bargeBuf = append([]byte(nil), r.bargeBuf[len(r.bargeBuf)-limit:]...)
	}
	in := bargein.Input{
		PCM:               data,
		PlaybackActive:    true,
		PlaybackElapsedMs: now.Sub(r.bargeArmedAt).Milliseconds(),
		Transcript:        r.bargeTranscript,
		NowMs:             now.UnixMilli(),
	}
	if !keywordOnly {
		if p := r.bargeSileroProber(); p != nil {
			in.HasVAD = true
			in.VADProb = p.Feed(data)
			r.bargeVADProb = in.VADProb
		}
	}
	r.maybeBargeASR(keywordOnly)
	// 用户只是「嗯/好的」附和：不打断播报（融合路不累计 speechMs，关键字也不匹配）。
	in.SuppressSpeech = isBackchannelText(r.bargeTranscript)
	dec := r.barge.Feed(in)
	if !dec.Trigger {
		return false
	}
	r.triggerBargeIn(dec)
	return true
}

// bargeSileroVADAvailable 报告打断融合路能否用 Silero 判据（16 kHz 单声道 PCM16；
// 其它格式退回 bargein 的能量检测器）。
func (r *Runtime) bargeSileroVADAvailable() bool {
	f := r.bargeFormat()
	return f.Codec == "pcm16" && f.SampleRate == 16000 && f.Channels == 1
}

// bargeSileroProber 返回打断融合路用的 Silero 判据（格式不支持时 nil）。
func (r *Runtime) bargeSileroProber() *speechProber {
	if !r.bargeSileroVADAvailable() {
		return nil
	}
	if r.bargeProber == nil {
		r.bargeProber = newSpeechProber()
	}
	return r.bargeProber
}

func (r *Runtime) resetBargeProber() {
	if r.bargeProber != nil {
		r.bargeProber.Reset()
	}
	r.bargeVADProb = 0
}

// maybeBargeASR 在播报期按节拍对缓冲音频跑一次 ASR，只为拿关键字文本。
func (r *Runtime) maybeBargeASR(keywordOnly bool) {
	if r.asr == nil || r.bargeInFlight || r.cfg.PartialASRInterval <= 0 {
		return
	}
	// 有 AEC 的融合路：Silero 说此刻没人声（外放回放已被消掉）就别在播报期反复
	// 跑打断 ASR —— 本机 mlx_audio.server 的 ASR 与 TTS 串行共享同一个推理 worker，
	// 空转的转写会抢占 TTS 生成，把流式播报拖出卡顿（2026-12 报障）。
	// 没 AEC 的关键字路不能这么筛（那种采集只能靠 ASR 文本认关键字），维持原样。
	if !keywordOnly && r.bargeSileroVADAvailable() && r.bargeVADProb < sileroThreshold {
		return
	}
	now := r.now()
	if !r.bargeLastAt.IsZero() && now.Sub(r.bargeLastAt) < bargeInASRInterval {
		return
	}
	in := r.currentInput
	if in == nil {
		return
	}
	if len(r.bargeBuf) < r.partialMinBytes(in.Format) {
		return
	}
	format := in.Format.Normalize()
	bytesPerMs := format.SampleRate * format.Channels * 2 / 1000
	if format.Codec == "pcm8" {
		bytesPerMs = format.SampleRate * format.Channels / 1000
	}
	if bytesPerMs < 1 {
		bytesPerMs = 32
	}
	req := ASRRequest{
		InputID: in.ID, Format: format, PCM: append([]byte(nil), r.bargeBuf...),
		DurationMs: int64(len(r.bargeBuf) / bytesPerMs),
	}
	inputID := in.ID
	r.bargeInFlight = true
	r.bargeLastAt = now
	r.spawn(func() {
		ctx, cancel := context.WithTimeout(r.ctx, r.cfg.ASRTimeout)
		defer cancel()
		res, err := r.asr.Transcribe(ctx, req)
		r.deliver(MsgBargeASR{InputID: inputID, Text: res.Text, Err: err})
	})
}

func (r *Runtime) onBargeASR(m MsgBargeASR) {
	r.bargeInFlight = false
	if r.currentInput == nil || m.InputID != r.currentInput.ID || !r.outputActive() {
		return
	}
	if m.Err != nil {
		return
	}
	text := strings.TrimSpace(m.Text)
	if text == "" {
		return
	}
	if r.bargeEcho(text) {
		// 整段来自助手自己正在说的话：是外放回声，不是用户在打断。
		r.bargeTranscript = ""
		return
	}
	r.bargeTranscript = text
}

// bargeEcho 判断转写文本是否只是助手当前播报内容的回声（归一化后整段被包含）。
func (r *Runtime) bargeEcho(text string) bool {
	resp := r.session.Responses[r.session.ActiveResponseID]
	if resp == nil || resp.GeneratedText == "" {
		return false
	}
	norm := func(s string) string {
		var b strings.Builder
		for _, ru := range strings.ToLower(s) {
			if ru == ' ' || ru == '\t' || ru == '\n' || ru == '\r' {
				continue
			}
			if strings.ContainsRune("，,。.！!？?、：:；;…\"'“”‘’（）()", ru) {
				continue
			}
			b.WriteRune(ru)
		}
		return b.String()
	}
	spoken := norm(resp.GeneratedText)
	heard := norm(text)
	if len([]rune(heard)) < 2 {
		return false
	}
	return strings.Contains(spoken, heard)
}

// triggerBargeIn 打断当前回复，并把打断前的缓冲音频起成新一句的开头。
func (r *Runtime) triggerBargeIn(dec bargein.Decision) {
	in := r.currentInput
	if in == nil {
		return
	}
	r.emit("voice.barge_in", map[string]any{
		"input_id": in.ID, "reason": dec.Reason, "keyword": dec.Keyword,
		"score": dec.Score, "latency_ms": dec.LatencyMs,
	})
	r.interruptActive(InterruptUserBargeIn)

	preroll := r.bargeBuf
	r.bargeBuf = nil
	r.bargeTranscript = ""
	r.bargeArmedAt = time.Time{}
	r.bargeInFlight = false
	r.bargeLastAt = time.Time{}
	r.outputEndedAt = time.Time{} // 打断不是「正常结束」，别把用户这句话当成回声丢掉
	r.resetBargeProber()
	if r.barge != nil {
		r.barge.Reset()
	}
	format := in.Format.Normalize()
	r.vad = NewVAD(r.cfg.Endpointing, format.SampleRate, format.Channels)
	r.inputEndpointDone = false
	if len(preroll) > 0 {
		for _, ev := range r.vad.Feed(preroll) {
			r.handleVADEvent(ev)
		}
	}
}

func (r *Runtime) resetBargeIn() {
	r.bargeBuf = nil
	r.bargeTranscript = ""
	r.bargeArmedAt = time.Time{}
	r.bargeInFlight = false
	r.bargeLastAt = time.Time{}
	r.resetBargeProber()
	if r.barge != nil {
		r.barge.Reset()
	}
}
