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
	// bargeASRMinRMS 是关键字路打断 ASR 的能量格栅（归一化 RMS，≈-40 dBFS）：
	// 静音/底噪帧不跑 ASR —— 本机 ASR 与 TTS 串行共享推理 worker，播报期空转的
	// 打断转写会一直抢 TTS 生成；静音期也不推进节拍（下一句开口立刻能发）。
	bargeASRMinRMS = 0.01
	// bargeInVoiceMs 是发第一发打断 ASR 前要累计的「像人声」帧时长（漏桶）：
	// 开口 ~200ms 后才发第一发，此时已经攒到关键字的大半，命中更稳（旧实现从
	// 播报一开始就按 800ms 打 ASR，常常在关键字说到一半时发了一发无效请求，
	// 下一次要 800ms 后 → 首字等 1.1s+，晚到还会把关键字开头挤出 1.2s 预卷缓冲，
	// 下一轮把「停一下」听成「等一下」）。
	bargeInVoiceMs = 200
	// bargeInASRRetry 是「有声音但转写还没命中关键字/为空」后的快速重试间隔：
	// 让关键字说完后半秒内就能被识别（回声命中仍按 bargeInASRInterval 放慢，
	// 不抢 TTS 的推理 worker）。
	bargeInASRRetry = 150 * time.Millisecond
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
		r.bargeVoiceMs = 0
		r.resetBargeProber()
	}
	// 关键字路的语音活跃漏桶：有声累加、静音衰减（ syllable 间隙不清零）。
	frameMs := r.bargeFormat().FrameMs
	if frameMs <= 0 {
		frameMs = 20
	}
	if pcmRMS(data) >= bargeASRMinRMS {
		r.bargeVoiceMs += frameMs
		if r.bargeVoiceMs > 2000 {
			r.bargeVoiceMs = 2000
		}
	} else if r.bargeVoiceMs > 0 {
		r.bargeVoiceMs -= frameMs
		if r.bargeVoiceMs < 0 {
			r.bargeVoiceMs = 0
		}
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
	if !keywordOnly && r.bargeSileroVADAvailable() && r.bargeVADProb < sileroThreshold {
		return
	}
	// 关键字路没有 VAD 判据：用漏桶里最近的声音能量顶上（静音不打 ASR）。
	// 门限跟 PartialASRMinAudio 取小值：测试/宿主可以把最小音频配置得更短。
	minVoice := bargeInVoiceMs
	if v := int(r.cfg.PartialASRMinAudio.Milliseconds()); v > 0 && v < minVoice {
		minVoice = v
	}
	if keywordOnly && r.bargeVoiceMs < minVoice {
		return
	}
	now := r.now()
	if !r.bargeLastAt.IsZero() && now.Before(r.bargeLastAt) {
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
	pcm := trimBargePCM(r.bargeBuf, format, bargeASRMinRMS)
	if len(pcm) == 0 {
		r.bargeLastAt = now.Add(bargeInASRRetry)
		return
	}
	req := ASRRequest{
		InputID: in.ID, Format: format, PCM: pcm,
		DurationMs: int64(len(pcm) / bytesPerMs),
	}
	inputID := in.ID
	r.bargeInFlight = true
	r.bargeLastAt = now.Add(bargeInASRInterval)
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
		r.bargeLastAt = r.now().Add(bargeInASRInterval)
		return
	}
	text := strings.TrimSpace(m.Text)
	if text == "" {
		// 只是还没听到字（半个音节/底噪）：马上允许下一发（能量格栅仍会拦静音）。
		r.bargeLastAt = r.now().Add(bargeInASRRetry)
		return
	}
	if r.bargeEcho(text) {
		// 整段来自助手自己正在说的话：是外放回声，不是用户在打断。
		// 回声期放慢节奏（800ms），别把 TTS 的推理 worker 打满。
		r.bargeTranscript = ""
		r.bargeLastAt = r.now().Add(bargeInASRInterval)
		return
	}
	r.bargeTranscript = text
	// 用户正在说话（不是回声）但还没命中关键字：尽快再转一次（含刚到的后半个词），
	// 但保留最小节拍，避免每帧都打 ASR；回放回声走上面的 800ms 节奏，不抢 TTS worker。
	r.bargeLastAt = r.now().Add(bargeInASRRetry)
}

// bargeEcho 判断转写文本是否只是助手当前播报内容的回声（归一化后整段被包含）。
// 阈值与归属门共用 minEchoRunes：「停一下」这类短打断不能因为碰巧是助手话里的
// 一截就被当回声吞掉（否则关键字打断永远不触发）。
func (r *Runtime) bargeEcho(text string) bool {
	resp := r.session.Responses[r.session.ActiveResponseID]
	if resp == nil || resp.GeneratedText == "" {
		return false
	}
	spoken := normalizeUtteranceText(resp.GeneratedText)
	heard := normalizeUtteranceText(text)
	if len([]rune(heard)) < minEchoRunes {
		return false
	}
	return strings.Contains(spoken, heard)
}

// interruptOverlappingSpeech 处理「用户已经在说话（VAD 正在收音、有 Listening 轮）时
// 助手才开始播报」的抢话场景：
//
//   - 不停播就会盖着用户说话，而且 onAudioFrame 会把播报期的麦克风帧切去打断检测，
//     用户这半句在 VAD 里永远等不到端点（2026-12 实测：7.9s 的一整句被切成 3 个
//     碎片回合，而且每一段回复又被下一段打断，连锁 5 个 turn）；
//   - 直接 interruptActive 停掉播报，但**不动** VAD / currentInput / Listening 轮：
//     不能走 triggerBargeIn（它会重置 VAD、只把最后 1.2s 塞进预卷，前半句就丢了）。
//
// 返回 true 表示本帧应继续按普通麦克风帧喂给 VAD（属于用户未说完的那句话）。
func (r *Runtime) interruptOverlappingSpeech() bool {
	if r.inputEndpointDone || r.currentInput == nil {
		return false
	}
	turn := r.session.Turns[r.activeTurnID]
	if turn == nil || turn.Status != TurnListening {
		return false
	}
	if r.vad == nil || !r.vad.InSpeech() {
		return false
	}
	resp := r.session.Responses[r.session.ActiveResponseID]
	if resp == nil || resp.Interrupt != nil {
		return false
	}
	r.emit("voice.barge_in", map[string]any{
		"input_id": r.currentInput.ID, "reason": "overlap", "keyword": "",
		"score": 0.0, "latency_ms": 0, "interrupted_response_id": resp.ID,
	})
	// 打断不是「播报正常结束」：清掉 outputEndedAt，否则后面 250ms 的回声尾巴
	// 守卫会把用户正在说的这句话的帧白白丢掉。
	r.outputEndedAt = time.Time{}
	r.interruptActive(InterruptUserBargeIn)
	return true
}

// trimBargePCM 去掉打断缓冲开头的静音段（有声起点前保留 100ms 余量）。
// 缓冲最长 1.2s，常常是「一段静音 + 用户刚开口的半个词」：整窗送 ASR 既慢
// （本机推理按音频长度算）又容易让模型在长静音上瞎猜；裁掉静音后首字更快。
func trimBargePCM(buf []byte, format AudioFormat, minRMS float64) []byte {
	bytesPerMs := voiceBytesPerMs(format)
	if bytesPerMs <= 0 || len(buf) == 0 {
		return buf
	}
	frameMs := format.FrameMs
	if frameMs <= 0 {
		frameMs = 20
	}
	frameBytes := bytesPerMs * frameMs
	firstVoiced := -1
	for off := 0; off+frameBytes <= len(buf); off += frameBytes {
		if pcmRMS(buf[off:off+frameBytes]) >= minRMS {
			firstVoiced = off
			break
		}
	}
	if firstVoiced <= 0 {
		return append([]byte(nil), buf...)
	}
	start := firstVoiced - 100*bytesPerMs
	if start < 0 {
		start = 0
	}
	// 对齐到帧边界
	start -= start % frameBytes
	return append([]byte(nil), buf[start:]...)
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
	r.bargeVoiceMs = 0
	r.outputEndedAt = time.Time{} // 打断不是「正常结束」，别把用户这句话当成回声丢掉
	r.resetBargeProber()
	if r.barge != nil {
		r.barge.Reset()
	}
	format := in.Format.Normalize()
	r.vad = NewVAD(r.cfg.Endpointing, format.SampleRate, format.Channels)
	r.inputEndpointDone = false
	// 打断后的新一句：bargeBuf 就是用户开口前后那段音频，种进真流式预卷，
	// 随后 VADSpeechStarted 打开会话时连同它一起喂进去（首字不被吞）。
	r.seedRealtimePreroll(preroll)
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
	r.bargeVoiceMs = 0
	r.resetBargeProber()
	if r.barge != nil {
		r.barge.Reset()
	}
}
