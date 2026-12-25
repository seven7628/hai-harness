// Package bargein implements a dependency-free, multi-signal barge-in detector
// for the realtime voice loop.
//
// The design is deliberately conservative: audio energy alone is not enough
// (desktop speakers leak TTS output into the microphone). Four independent
// detectors run in parallel for every frame/window and are fused by a small
// state machine:
//
//   - energy:   adaptive-noise-floor RMS / sustained speech (fallback when no
//     external VAD is available, e.g. non-16k input)
//   - vad:      the caller's speech probability for this window (the runtime
//     feeds Silero's probability; see Input.VADProb). When present it replaces
//     the energy detector as the "is this speech right now" gate: the same
//     judge that runs the endpointing VAD decides whether the user started
//     talking over the assistant.
//   - spectral: zero-crossing rate + crest factor + Goertzel band flatness
//     (rejects steady tones, clicks and broadband hiss)
//   - echo:     normalized correlation + energy ratio against the known TTS
//     playback reference (suppresses self-audio without AEC)
//   - keyword:  pure-Go tokenizer/regex over streaming ASR partial text
//     ("停一下", "别说了", "stop", "wait", ...)
//
// Callers feed 20ms PCM16 mono frames (plus the aligned playback reference
// when available) and act on Decision.Trigger. The package does not import
// any external dependency or any harness package.
package bargein

import (
	"math"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"
	"unicode"
)

// Config controls the detector. Zero values are normalized to safe defaults.
type Config struct {
	FrameMs           int
	SampleRate        int
	MinSpeechMs       int     // sustained speech required for non-keyword trigger
	EnergyThreshold   float64 // normalized PCM16 RMS (0..1)
	MinEnergyScore    float64
	MinSpectralScore  float64
	EchoLeakage       float64 // mic/reference RMS below this + high correlation => echo
	EchoCorrelation   float64 // normalized correlation above this => echo
	CooldownMs        int
	MinPlaybackMs     int // ignore the first N ms of playback (TTS onset/echo tail)
	Keywords          []string
	MaxTranscriptRune int
	// MinVADProb 是外接 VAD 判「正在说话」的概率阈值（Input.HasVAD 为真时生效）。
	// 默认 0.5 与端点 VAD（voice.sileroThreshold）同一个阈值，免得两处口径分家。
	MinVADProb float64
	// KeywordOnly 关掉能量/频谱/回声融合路，只认关键字。没有 AEC 的采集必须开：
	// 外放回声会让能量路在播报刚开始就误触发。
	KeywordOnly bool
}

// DefaultKeywords are short, unambiguous interrupt phrases. Chinese phrases
// are matched as phrases; single "停" only matches at a token boundary so
// "停车场" does not trigger.
var DefaultKeywords = []string{
	"停一下", "停下", "停止", "停停停", "停停", "先停", "打住", "等等", "先别说了",
	"别说了", "不要说了", "别说话", "不要说话", "别讲了", "不要讲了", "闭嘴", "安静",
	"stop", "wait", "hold on", "cancel", "shut up", "stop talking", "be quiet", "quiet",
}

func (c Config) normalize() Config {
	if c.FrameMs <= 0 {
		c.FrameMs = 20
	}
	if c.SampleRate <= 0 {
		c.SampleRate = 16000
	}
	if c.MinSpeechMs <= 0 {
		c.MinSpeechMs = 120
	}
	if c.EnergyThreshold <= 0 {
		c.EnergyThreshold = 0.02
	}
	if c.MinEnergyScore <= 0 {
		c.MinEnergyScore = 0.35
	}
	if c.MinSpectralScore <= 0 {
		c.MinSpectralScore = 0.30
	}
	if c.EchoLeakage <= 0 {
		c.EchoLeakage = 0.55
	}
	if c.EchoCorrelation <= 0 {
		c.EchoCorrelation = 0.65
	}
	if c.CooldownMs < 0 {
		c.CooldownMs = 0
	}
	if c.CooldownMs == 0 {
		c.CooldownMs = 500
	}
	if c.MinPlaybackMs < 0 {
		c.MinPlaybackMs = 0
	}
	if c.MinPlaybackMs == 0 {
		c.MinPlaybackMs = 150
	}
	if len(c.Keywords) == 0 {
		c.Keywords = append([]string(nil), DefaultKeywords...)
	}
	if c.MaxTranscriptRune <= 0 {
		c.MaxTranscriptRune = 256
	}
	if c.MinVADProb <= 0 {
		c.MinVADProb = 0.5
	}
	return c
}

// Input is one detection window. PCM and Reference are PCM16 little-endian
// mono at Config.SampleRate. Reference may be nil when no playback reference
// is available (echo detector then stays neutral). Transcript is optional
// streaming ASR partial text.
type Input struct {
	PCM               []byte
	Reference         []byte
	PlaybackActive    bool
	PlaybackElapsedMs int64
	Transcript        string
	NowMs             int64
	// VADProb 是调用方外接 VAD（runtime 喂的是 Silero）对当前窗口给出的语音
	// 概率 0..1；HasVAD=false 表示没有可用判据（如非 16k 单声道），融合路退回
	// 能量检测器。
	VADProb float64
	HasVAD  bool
	// SuppressSpeech 调用方已判定这段音频是附和词（嗯/好的…，不是打断意图）：
	// 引擎不把它计入持续语音（speechMs），避免 VAD 融合路被一声「嗯嗯」打断播报。
	SuppressSpeech bool
}

// Signal is one detector's output for an Input.
type Signal struct {
	Detector string
	Score    float64
	Speech   bool
	Suppress bool
	Reason   string
}

// Decision is the fused result for one Input.
type Decision struct {
	Trigger        bool
	Reason         string // "keyword" | "fused" | ""
	Score          float64
	Signals        []Signal
	SpeechMs       int
	EchoSuppressed bool
	Keyword        string
	LatencyMs      int64 // ms since speech onset (0 for keyword/no trigger)
}

// Detector is implemented by each independent signal source. Evaluate must be
// safe to call concurrently across different detectors; Engine never calls the
// same detector concurrently.
type Detector interface {
	Name() string
	Evaluate(in Input) Signal
}

// Engine runs all detectors in parallel and applies the fusion state machine.
// Engine itself is not safe for concurrent Feed calls (one voice session owns
// one Engine).
type Engine struct {
	cfg       Config
	detectors []Detector
	keyword   *KeywordDetector

	speechMs      int
	onsetMs       int64
	cooldownUntil int64
	lastDecision  Decision
}

// New creates an Engine with the built-in detectors.
func New(cfg Config) *Engine {
	cfg = cfg.normalize()
	kw := NewKeywordDetector(cfg.Keywords)
	return &Engine{
		cfg: cfg,
		detectors: []Detector{
			NewEnergyDetector(cfg),
			NewSpectralDetector(cfg),
			NewEchoDetector(cfg),
			kw,
		},
		keyword: kw,
	}
}

// Reset clears per-utterance state (call on session restart / manual mute).
func (e *Engine) Reset() {
	if e == nil {
		return
	}
	e.speechMs = 0
	e.onsetMs = 0
	e.cooldownUntil = 0
	e.lastDecision = Decision{}
	for _, d := range e.detectors {
		if r, ok := d.(interface{ Reset() }); ok {
			r.Reset()
		}
	}
}

// Config returns the normalized configuration.
func (e *Engine) Config() Config {
	if e == nil {
		return Config{}.normalize()
	}
	return e.cfg
}

// Feed evaluates one window. Detectors run in parallel; results are fused in
// a fixed detector order so output is deterministic.
func (e *Engine) Feed(in Input) Decision {
	if e == nil {
		return Decision{}
	}
	nowMs := in.NowMs
	if nowMs == 0 {
		nowMs = time.Now().UnixMilli()
	}
	n := len(e.detectors)
	signals := make([]Signal, n)
	var wg sync.WaitGroup
	wg.Add(n)
	for i, d := range e.detectors {
		go func(i int, d Detector) {
			defer wg.Done()
			signals[i] = d.Evaluate(in)
		}(i, d)
	}
	wg.Wait()

	var energy, spectral, echo Signal
	var kw Signal
	for _, s := range signals {
		switch s.Detector {
		case "energy":
			energy = s
		case "spectral":
			spectral = s
		case "echo":
			echo = s
		case "keyword":
			kw = s
		}
	}

	// 「此刻是不是人声」：有外接 VAD 就用它的概率（Silero 对噪声/click 的判别
	// 比自适应 RMS 稳得多），否则退回能量检测器。
	speechNow := energy.Speech
	speechScore := energy.Score
	if in.HasVAD {
		speechNow = in.VADProb >= e.cfg.MinVADProb
		speechScore = in.VADProb
		signals = append(signals, Signal{
			Detector: "vad", Score: clamp01(in.VADProb), Speech: speechNow,
			Reason: formatFloat(in.VADProb),
		})
	}
	if in.SuppressSpeech {
		// 附和词（嗯/好的…）：不算打断语音，能量/VAD 都不能累计 speechMs。
		speechNow = false
		speechScore = 0
	}

	d := Decision{Signals: signals, EchoSuppressed: echo.Suppress}
	frameMs := e.frameMs(len(in.PCM))
	// Track sustained speech only while playback is active (barge-in is only
	// meaningful while the assistant is producing output).
	if in.PlaybackActive && speechNow && spectral.Score >= e.cfg.MinSpectralScore && !echo.Suppress {
		if e.speechMs == 0 {
			e.onsetMs = nowMs
		}
		e.speechMs += frameMs
	} else if !in.PlaybackActive || echo.Suppress {
		e.speechMs = 0
		e.onsetMs = 0
	} else if e.speechMs > 0 {
		// brief dropout: keep a short hangover rather than resetting on one frame
		e.speechMs = maxInt(0, e.speechMs-frameMs/2)
	}
	d.SpeechMs = e.speechMs

	playbackOK := in.PlaybackActive && in.PlaybackElapsedMs >= int64(e.cfg.MinPlaybackMs)
	cooldownOK := nowMs >= e.cooldownUntil
	if playbackOK && cooldownOK {
		// Keyword is an explicit user intent: trigger immediately when it is
		// not clearly just speaker leakage (echo detector says suppressed).
		if kw.Speech && !echo.Suppress {
			kwText := kw.Reason
			d.Trigger = true
			d.Reason = "keyword"
			d.Keyword = kwText
			d.Score = 1
			d.LatencyMs = 0
		} else if !e.cfg.KeywordOnly && e.speechMs >= e.cfg.MinSpeechMs &&
			speechNow && spectral.Score >= e.cfg.MinSpectralScore && !echo.Suppress &&
			(in.HasVAD || energy.Score >= e.cfg.MinEnergyScore) {
			d.Trigger = true
			d.Reason = "fused"
			d.Score = math.Max(speechScore, spectral.Score)
			if e.onsetMs > 0 && nowMs > e.onsetMs {
				d.LatencyMs = nowMs - e.onsetMs
			}
		}
	}
	if d.Trigger {
		e.cooldownUntil = nowMs + int64(e.cfg.CooldownMs)
		e.speechMs = 0
		e.onsetMs = 0
	}
	e.lastDecision = d
	return d
}

// Last returns the most recent Decision (zero before the first Feed).
func (e *Engine) Last() Decision {
	if e == nil {
		return Decision{}
	}
	return e.lastDecision
}

func (e *Engine) frameMs(pcmBytes int) int {
	bytesPerMs := e.cfg.SampleRate * 2 / 1000
	if bytesPerMs <= 0 || pcmBytes <= 0 {
		return e.cfg.FrameMs
	}
	ms := pcmBytes / bytesPerMs
	if ms <= 0 {
		return e.cfg.FrameMs
	}
	return ms
}

func maxInt(a, b int) int {
	if a > b {
		return a
	}
	return b
}

func clamp01(v float64) float64 {
	if math.IsNaN(v) || v < 0 {
		return 0
	}
	if v > 1 {
		return 1
	}
	return v
}

// ─────────────────────────────── PCM helpers ───────────────────────────────

func pcm16Samples(pcm []byte) []float64 {
	n := len(pcm) / 2
	out := make([]float64, n)
	for i := 0; i < n; i++ {
		v := int16(uint16(pcm[i*2]) | uint16(pcm[i*2+1])<<8)
		out[i] = float64(v) / 32768.0
	}
	return out
}

func rmsOf(samples []float64) float64 {
	if len(samples) == 0 {
		return 0
	}
	var sum float64
	for _, v := range samples {
		sum += v * v
	}
	return math.Sqrt(sum / float64(len(samples)))
}

// ─────────────────────────────── energy ───────────────────────────────

// EnergyDetector is an adaptive-noise-floor RMS gate. It is intentionally the
// same style as voice.EnergyVAD but tracks its own noise floor so it can be
// used independently during TTS playback.
type EnergyDetector struct {
	cfg        Config
	noiseFloor float64
	lastRMS    float64
}

func NewEnergyDetector(cfg Config) *EnergyDetector {
	return &EnergyDetector{cfg: cfg.normalize(), noiseFloor: 0.002}
}

func (d *EnergyDetector) Name() string { return "energy" }

func (d *EnergyDetector) Reset() {
	d.noiseFloor = 0.002
	d.lastRMS = 0
}

func (d *EnergyDetector) Evaluate(in Input) Signal {
	samples := pcm16Samples(in.PCM)
	rms := rmsOf(samples)
	d.lastRMS = rms
	// Update noise floor slowly; never let a loud frame drag it up quickly.
	if rms < d.noiseFloor*2.5 {
		d.noiseFloor = d.noiseFloor*0.95 + rms*0.05
		if d.noiseFloor < 0.0005 {
			d.noiseFloor = 0.0005
		}
	}
	threshold := math.Max(d.cfg.EnergyThreshold, d.noiseFloor*3.0)
	speech := rms >= threshold
	// Score maps [threshold, 0.15] to [0,1]; slightly above threshold already
	// earns meaningful score so quiet-but-clear speech still passes.
	score := clamp01((rms - threshold*0.5) / 0.12)
	if !speech {
		score = math.Min(score, 0.3)
	}
	return Signal{
		Detector: "energy", Score: score, Speech: speech,
		Reason: formatFloat(rms),
	}
}

// ─────────────────────────────── spectral ───────────────────────────────

// SpectralDetector distinguishes speech-like signals from steady tones, clicks
// and broadband hiss using pure time/frequency features (no FFT dependency).
type SpectralDetector struct {
	cfg       Config
	lastScore float64
	lastZCR   float64
	lastFlat  float64
	lastCrest float64
}

func NewSpectralDetector(cfg Config) *SpectralDetector {
	return &SpectralDetector{cfg: cfg.normalize()}
}

func (d *SpectralDetector) Name() string { return "spectral" }

func (d *SpectralDetector) Reset() { d.lastScore = 0 }

func (d *SpectralDetector) Evaluate(in Input) Signal {
	samples := pcm16Samples(in.PCM)
	if len(samples) < 16 {
		return Signal{Detector: "spectral"}
	}
	rms := rmsOf(samples)
	if rms < 1e-5 {
		return Signal{Detector: "spectral", Reason: "silence"}
	}
	zcr := zeroCrossingRate(samples)
	crest := crestFactor(samples, rms)
	flatness := spectralFlatness(samples, d.cfg.SampleRate, 16)
	d.lastZCR, d.lastFlat, d.lastCrest = zcr, flatness, crest

	// Speech has moderate ZCR, moderate flatness (not tonal, not white noise)
	// and a crest factor above a pure sine. Each feature contributes; none is
	// a hard single-feature veto so quiet/mixed speech still scores.
	zcrScore := 1 - clamp01(math.Abs(zcr-0.11)/0.28)
	flatScore := 1 - clamp01(math.Abs(flatness-0.32)/0.45)
	crestScore := clamp01((crest - 1.25) / 1.6)
	score := 0.35*zcrScore + 0.40*flatScore + 0.25*crestScore
	// Steady tone: concentrated spectrum (flatness near 0) and sine-like crest
	// (~1.41) => strongly reject. The 0.10 bound tolerates Goertzel leakage on
	// short 20ms frames while still catching 440Hz-style tones.
	if flatness < 0.10 && crest < 1.65 {
		score *= 0.35
	}
	// Broadband hiss: flatness near 1.
	if flatness > 0.85 {
		score *= 0.45
	}
	d.lastScore = clamp01(score)
	return Signal{
		Detector: "spectral", Score: d.lastScore,
		Speech: d.lastScore >= d.cfg.MinSpectralScore,
		Reason: formatFloat(flatness),
	}
}

func zeroCrossingRate(samples []float64) float64 {
	if len(samples) < 2 {
		return 0
	}
	cross := 0
	prev := samples[0]
	for _, v := range samples[1:] {
		if (prev >= 0 && v < 0) || (prev < 0 && v >= 0) {
			cross++
		}
		prev = v
	}
	return float64(cross) / float64(len(samples)-1)
}

func crestFactor(samples []float64, rms float64) float64 {
	if rms <= 0 {
		return 0
	}
	peak := 0.0
	for _, v := range samples {
		if a := math.Abs(v); a > peak {
			peak = a
		}
	}
	return peak / rms
}

// spectralFlatness computes (geometric mean / arithmetic mean) of 16 Goertzel
// band powers between ~100 Hz and 4 kHz. 16 bins × ~320 samples is cheap
// (~5k ops/frame) and dependency-free.
func spectralFlatness(samples []float64, sampleRate, bins int) float64 {
	if bins < 2 || len(samples) == 0 || sampleRate <= 0 {
		return 0
	}
	const lowHz = 100.0
	const highHz = 4000.0
	powers := make([]float64, bins)
	var arith float64
	for b := 0; b < bins; b++ {
		freq := lowHz + (highHz-lowHz)*float64(b)/float64(bins-1)
		if freq >= float64(sampleRate)/2 {
			freq = float64(sampleRate) * 0.45
		}
		w := 2 * math.Pi * freq / float64(sampleRate)
		coeff := 2 * math.Cos(w)
		var s1, s2 float64
		for _, x := range samples {
			s0 := x + coeff*s1 - s2
			s2 = s1
			s1 = s0
		}
		p := s1*s1 + s2*s2 - coeff*s1*s2
		if p < 0 {
			p = 0
		}
		powers[b] = p
		arith += p
	}
	arith /= float64(bins)
	if arith <= 1e-12 {
		return 0
	}
	var logSum float64
	const eps = 1e-12
	for _, p := range powers {
		logSum += math.Log(p + eps)
	}
	geo := math.Exp(logSum / float64(bins))
	return clamp01(geo / arith)
}

// ─────────────────────────────── echo ───────────────────────────────

// EchoDetector compares the microphone frame with the known TTS playback
// reference. It is an acoustic self-audio gate, not a full AEC: if the mic is
// mostly a scaled copy of the reference (high correlation + low energy ratio)
// the frame is suppressed as echo.
type EchoDetector struct {
	cfg       Config
	lastCorr  float64
	lastRatio float64
}

func NewEchoDetector(cfg Config) *EchoDetector {
	return &EchoDetector{cfg: cfg.normalize()}
}

func (d *EchoDetector) Name() string { return "echo" }

func (d *EchoDetector) Evaluate(in Input) Signal {
	if !in.PlaybackActive || len(in.Reference) < 32 || len(in.PCM) < 32 {
		return Signal{Detector: "echo"}
	}
	mic := pcm16Samples(in.PCM)
	ref := pcm16Samples(in.Reference)
	n := len(mic)
	if len(ref) < n {
		n = len(ref)
	}
	if n < 16 {
		return Signal{Detector: "echo"}
	}
	micRMS := rmsOf(mic[:n])
	refRMS := rmsOf(ref[:n])
	if refRMS < 1e-4 {
		return Signal{Detector: "echo"}
	}
	ratio := micRMS / refRMS
	corr := normalizedCorrelation(mic[:n], ref[:n])
	d.lastCorr, d.lastRatio = corr, ratio
	suppress := ratio <= d.cfg.EchoLeakage && corr >= d.cfg.EchoCorrelation
	// Very high correlation is echo even when playback is loud.
	if corr >= 0.90 && ratio <= 0.9 {
		suppress = true
	}
	score := 0.0
	if suppress {
		score = clamp01(corr)
	}
	reason := "corr=" + formatFloat(corr) + ",ratio=" + formatFloat(ratio)
	return Signal{Detector: "echo", Score: score, Suppress: suppress, Reason: reason}
}

func normalizedCorrelation(a, b []float64) float64 {
	n := len(a)
	if len(b) < n {
		n = len(b)
	}
	if n == 0 {
		return 0
	}
	var dot, na, nb float64
	for i := 0; i < n; i++ {
		dot += a[i] * b[i]
		na += a[i] * a[i]
		nb += b[i] * b[i]
	}
	den := math.Sqrt(na * nb)
	if den <= 1e-12 {
		return 0
	}
	return clamp01(math.Abs(dot / den))
}

// ─────────────────────────────── keyword ───────────────────────────────

// KeywordDetector matches explicit interrupt phrases in streaming ASR partial
// text. It is pure Go (no tokenizer/model dependency): normalize -> tokenize
// on punctuation/whitespace -> regex with CJK phrase matching and ASCII word
// boundaries.
type KeywordDetector struct {
	cfg      Config
	pattern  *regexp.Regexp
	phrases  []string
	mu       sync.Mutex
	lastText string
}

func NewKeywordDetector(keywords []string) *KeywordDetector {
	cfg := Config{}.normalize()
	phrases := make([]string, 0, len(keywords))
	seen := map[string]bool{}
	for _, kw := range keywords {
		kw = normalizeKeyword(kw)
		if kw == "" || seen[kw] {
			continue
		}
		seen[kw] = true
		phrases = append(phrases, kw)
	}
	// Longest first so "停一下" wins over "停".
	sort.Slice(phrases, func(i, j int) bool { return len(phrases[i]) > len(phrases[j]) })
	var parts []string
	for _, p := range phrases {
		if isASCII(p) {
			parts = append(parts, `\b`+regexp.QuoteMeta(p)+`\b`)
		} else if len([]rune(p)) == 1 {
			// Single CJK character ("停"): require a token boundary so "停车场" does not match.
			q := regexp.QuoteMeta(p)
			parts = append(parts, `(?:^|[\s,，。.!！?？;；:：])`+q+`(?:$|[\s,，。.!！?？;；:：])`)
		} else {
			parts = append(parts, regexp.QuoteMeta(p))
		}
	}
	var re *regexp.Regexp
	if len(parts) > 0 {
		re = regexp.MustCompile(`(?i)(?:` + strings.Join(parts, "|") + `)`)
	}
	return &KeywordDetector{cfg: cfg, pattern: re, phrases: phrases}
}

func (d *KeywordDetector) Name() string { return "keyword" }

func (d *KeywordDetector) Evaluate(in Input) Signal {
	if d == nil || d.pattern == nil || strings.TrimSpace(in.Transcript) == "" {
		return Signal{Detector: "keyword"}
	}
	text := normalizeTranscript(in.Transcript, d.cfg.MaxTranscriptRune)
	d.mu.Lock()
	d.lastText = text
	d.mu.Unlock()
	loc := d.pattern.FindStringIndex(text)
	if loc == nil {
		return Signal{Detector: "keyword"}
	}
	matched := strings.TrimSpace(text[loc[0]:loc[1]])
	matched = strings.Trim(matched, " \t\r\n,，。.!！?？;；:：")
	return Signal{Detector: "keyword", Score: 1, Speech: true, Reason: matched}
}

// Tokenize is a small dependency-free tokenizer exposed for tests/callers:
// splits on punctuation/whitespace and separates ASCII words from CJK runs.
func Tokenize(text string) []string {
	text = strings.TrimSpace(text)
	if text == "" {
		return nil
	}
	var out []string
	var cur []rune
	flush := func() {
		if len(cur) > 0 {
			out = append(out, string(cur))
			cur = cur[:0]
		}
	}
	for _, r := range text {
		switch {
		case unicode.IsLetter(r) || unicode.IsDigit(r):
			if isCJK(r) && len(cur) > 0 && !isCJK(cur[len(cur)-1]) {
				flush()
			} else if !isCJK(r) && len(cur) > 0 && isCJK(cur[len(cur)-1]) {
				flush()
			}
			cur = append(cur, unicode.ToLower(r))
		default:
			flush()
		}
	}
	flush()
	return out
}

func normalizeTranscript(s string, maxRunes int) string {
	s = strings.TrimSpace(s)
	r := []rune(s)
	if maxRunes > 0 && len(r) > maxRunes {
		r = r[len(r)-maxRunes:]
	}
	return strings.ToLower(string(r))
}

func normalizeKeyword(s string) string {
	s = strings.ToLower(strings.TrimSpace(s))
	// collapse internal whitespace
	return strings.Join(strings.Fields(s), " ")
}

func isASCII(s string) bool {
	for _, r := range s {
		if r > unicode.MaxASCII {
			return false
		}
	}
	return true
}

func isCJK(r rune) bool {
	return unicode.Is(unicode.Han, r)
}

func formatFloat(v float64) string {
	// 3 decimal places without fmt (keeps package imports minimal/deterministic)
	neg := v < 0
	if neg {
		v = -v
	}
	scaled := math.Round(v * 1000)
	intPart := int64(scaled) / 1000
	frac := int64(scaled) % 1000
	s := itoa(intPart) + "." + pad3(frac)
	if neg {
		return "-" + s
	}
	return s
}

func itoa(v int64) string {
	if v == 0 {
		return "0"
	}
	var b [20]byte
	i := len(b)
	for v > 0 {
		i--
		b[i] = byte('0' + v%10)
		v /= 10
	}
	return string(b[i:])
}

func pad3(v int64) string {
	s := itoa(v)
	for len(s) < 3 {
		s = "0" + s
	}
	return s
}
