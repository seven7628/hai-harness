package speech

import (
	"strings"
	"time"
	"unicode"
)

// SegmentDraft 分段器产出（尚未分配 TaskID；Sequence 1 起）。
type SegmentDraft struct {
	Sequence    uint64
	Text        string // 原文（可含 Markdown；不截断语义）
	SpeakText   string // 规范化后的送 TTS 文本
	SourceRange TextRange
}

// Segmenter 确定性流式分段状态机（05 §2.3）。纯逻辑 + 可注入时钟；
// 同一输入按任意安全切分喂入必须产生相同 Segment 序列（不变性属性测试）。
type Segmenter struct {
	policy SpeechPolicy
	now    Clock

	raw           []rune // 已见原文（SourceRange/Text 需要）
	lineStart     int    // 当前行在 raw 中的起点（围栏/表格分类用）
	lineRawStart  int    // 当前行尚未提交部分的起点（>= lineStart）
	pending       []rune // 尚未提交的规范化文本
	pendingOrigin []int  // pending 每个 rune 对应的 raw rune 下标
	linePendingAt int    // 当前行部分贡献在 pending 中的起点
	inFence       bool
	fenceChar     rune
	fenceLen      int
	lastDeltaAt   time.Time
	firstSegment  bool
	seq           uint64
	started       bool
	done          bool
}

// NewSegmenter 创建分段器（policy 自动 Normalize）。
func NewSegmenter(policy SpeechPolicy, now Clock) *Segmenter {
	if now == nil {
		now = time.Now
	}
	return &Segmenter{
		policy:        policy.Normalize(),
		now:           now,
		firstSegment:  true,
		linePendingAt: 0,
	}
}

// Feed 追加一段正文增量并返回本次可提交的 Segment。
func (s *Segmenter) Feed(delta string) []SegmentDraft {
	return s.FeedAt(delta, s.now())
}

// FeedAt 同 Feed，显式时间（测试/重放确定性）。
func (s *Segmenter) FeedAt(delta string, now time.Time) []SegmentDraft {
	if s.done || delta == "" {
		return nil
	}
	s.started = true
	s.raw = append(s.raw, []rune(delta)...)
	s.lastDeltaAt = now
	s.consumeLines()
	return s.extract(now, false)
}

// Tick 在流停滞达到 MaxWaitDuration 时提交可读缓冲（由 orchestrator 定时驱动）。
func (s *Segmenter) Tick(now time.Time) []SegmentDraft {
	if s.done {
		return nil
	}
	if s.policy.MaxWaitDuration <= 0 || s.lastDeltaAt.IsZero() {
		return nil
	}
	if now.Sub(s.lastDeltaAt) < s.policy.MaxWaitDuration {
		return nil
	}
	// 等待超时：先尝试常规边界；若缓冲已足够长但无边界，按弱边界/长度切。
	if len(s.pending) >= s.policy.MinSegmentLength {
		return s.extract(now, true)
	}
	return nil
}

// Flush 收到 content.completed / 取消前收尾：把剩余可朗读文本提交为最后段。
func (s *Segmenter) Flush() []SegmentDraft {
	if s.done {
		return nil
	}
	s.consumePartial()
	s.done = true
	return s.extract(s.now(), true)
}

// consumeLines 处理 raw 中已出现的完整行，再处理当前未完成行。
func (s *Segmenter) consumeLines() {
	for {
		nl := -1
		for i := s.lineStart; i < len(s.raw); i++ {
			if s.raw[i] == '\n' {
				nl = i
				break
			}
		}
		if nl < 0 {
			break
		}
		s.processFullLine(s.lineStart, nl)
		s.lineStart = nl + 1
		s.lineRawStart = s.lineStart
		s.linePendingAt = len(s.pending)
	}
	s.consumePartial()
}

func (s *Segmenter) consumePartial() {
	if s.lineRawStart >= len(s.raw) {
		return
	}
	full := s.raw[s.lineStart:]
	trimmed := trimLeftSpaces(full)
	if s.inFence {
		// 围栏内未闭合：整段丢弃；关闭围栏需要完整行，等换行。
		return
	}
	if looksLikeFencePrefix(trimmed) {
		return
	}
	if isTableLine(trimmed) {
		return
	}
	// 重新计算当前行未提交后缀（之前的部分贡献先摘掉）。
	s.trimCurrentLinePending()
	start := s.lineRawStart
	if start < s.lineStart {
		start = s.lineStart
	}
	out, origins := normalizeLine(s.raw[start:], start, s.policy)
	if len(out) > 0 {
		s.linePendingAt = len(s.pending)
		s.appendNormalized(out, origins)
	}
}

func (s *Segmenter) processFullLine(start, end int) {
	line := s.raw[start:end]
	trimmed := trimLeftSpaces(line)
	if s.inFence {
		if isClosingFence(trimmed, s.fenceChar, s.fenceLen) {
			s.inFence = false
		}
		s.trimCurrentLinePending()
		return
	}
	if ch, n, ok := openFence(trimmed); ok {
		s.inFence = true
		s.fenceChar = ch
		s.fenceLen = n
		s.trimCurrentLinePending()
		return
	}
	if isTableLine(trimmed) {
		s.trimCurrentLinePending()
		return
	}
	// 正常行：从尚未提交的 raw 位置开始规范化；整行结束后追加一个分隔空格。
	s.trimCurrentLinePending()
	normStart := s.lineRawStart
	if normStart < start {
		normStart = start
	}
	if normStart >= end {
		return
	}
	out, origins := normalizeLine(s.raw[normStart:end], normStart, s.policy)
	if len(out) > 0 {
		s.appendNormalized(out, origins)
		if len(s.pending) > 0 && s.pending[len(s.pending)-1] != ' ' {
			s.pending = append(s.pending, ' ')
			s.pendingOrigin = append(s.pendingOrigin, end-1)
		}
	}
}

func (s *Segmenter) trimCurrentLinePending() {
	if s.linePendingAt < 0 {
		s.linePendingAt = 0
	}
	if s.linePendingAt > len(s.pending) {
		s.linePendingAt = len(s.pending)
	}
	s.pending = s.pending[:s.linePendingAt]
	s.pendingOrigin = s.pendingOrigin[:s.linePendingAt]
}

func (s *Segmenter) appendNormalized(out []rune, origins []int) {
	for i, r := range out {
		if r == ' ' && len(s.pending) > 0 && s.pending[len(s.pending)-1] == ' ' {
			continue
		}
		s.pending = append(s.pending, r)
		o := 0
		if i < len(origins) {
			o = origins[i]
		}
		s.pendingOrigin = append(s.pendingOrigin, o)
	}
}

func (s *Segmenter) extract(now time.Time, final bool) []SegmentDraft {
	var out []SegmentDraft
	for len(s.pending) > 0 {
		s.trimLeadingPending()
		if len(s.pending) == 0 {
			break
		}
		maxLen := s.policy.MaxSegmentLength
		if s.firstSegment {
			maxLen = s.policy.FirstSegmentLength
		}
		if maxLen <= 0 {
			maxLen = s.policy.MaxSegmentLength
		}
		cut := 0
		if final {
			// 收尾：超过上限先按上限/弱边界切；剩余全部作为最后段（末端 flush 例外）。
			if len(s.pending) > maxLen {
				cut = s.cutByLength(maxLen)
			} else {
				cut = len(s.pending)
			}
		} else {
			strong := s.strongBoundaryCut()
			if strong > 0 && strong <= maxLen {
				cut = strong
			} else if len(s.pending) >= maxLen {
				cut = s.cutByLength(maxLen)
				// 硬切（找不到弱边界，按 maxLen 直接切）会把中文词从中间切断
				//（"我是你的软件工程|助手，"）：两段分别合成会各自起调、带尾音停顿，
				// 听感就是「第一句中间有个小停顿」。允许再多等少量字符：等来弱边界
				//（逗号/顿号/冒号/空格）就切在边界上；到 boundaryWaitSlack 还没等到才硬切。
				if cut == maxLen {
					if b := s.weakBoundaryCutAfter(maxLen, maxLen+boundaryWaitSlack); b > 0 {
						cut = b
					} else if strong > 0 && strong <= maxLen+boundaryWaitSlack {
						// 强边界就在等待窗口内（稍超 maxLen 的整句）：按句末提交。
						cut = strong
					} else if strong == 0 && len(s.pending) < maxLen+boundaryWaitSlack {
						cut = 0
					}
					// 强边界远在窗口之外（长句里一个逗号都没有）：仍按 maxLen 硬切。
					// 否则整段一次性到达时会「等句末」吐出一个几十字的长段（TTS 5s+ 才出声），
					// 且与流式到达（流式在 maxLen+slack 处就硬切了）产出的分段不一致。
				}
			} else if s.policy.MaxWaitDuration > 0 && !s.lastDeltaAt.IsZero() &&
				now.Sub(s.lastDeltaAt) >= s.policy.MaxWaitDuration &&
				len(s.pending) >= s.policy.MinSegmentLength {
				cut = s.cutByWait()
			}
		}
		if cut <= 0 {
			break
		}
		if cut > len(s.pending) {
			cut = len(s.pending)
		}
		draft, ok := s.commit(cut)
		if ok {
			out = append(out, draft)
		}
	}
	return out
}

func (s *Segmenter) strongBoundaryCut() int {
	for i := range s.pending {
		if !isStrongBoundaryAt(s.pending, i) {
			continue
		}
		end := i + 1
		// 连续标点视为一个边界。
		for end < len(s.pending) && isPunct(s.pending[end]) {
			end++
		}
		if end >= s.policy.MinSegmentLength {
			return end
		}
	}
	return 0
}

func (s *Segmenter) cutByLength(maxLen int) int {
	if maxLen > len(s.pending) {
		maxLen = len(s.pending)
	}
	low := maxLen * 7 / 10
	if low < 1 {
		low = 1
	}
	for i := maxLen - 1; i >= low; i-- {
		if isWeakBoundary(s.pending[i]) {
			if s.pending[i] == ' ' {
				return i
			}
			return i + 1
		}
	}
	return maxLen
}

// boundaryWaitSlack 是「等一个弱边界」的最大追加字符数：超过 maxLen 仍无弱边界时，
// 最多再等这么多字符；等来边界就切在边界上，等不到才按 maxLen 硬切。
// 目的：别把中文词从中间切断——两段 TTS 各自起调 + 尾音，听感就是句中一个小停顿。
const boundaryWaitSlack = 8

// weakBoundaryCutAfter 在 pending 的 [after, hardCap) 区间里找弱边界（空格/逗号/顿号/冒号），
// 返回切点（含边界标点，空格不含）。空间不足 hardCap 时只看已有字符。
func (s *Segmenter) weakBoundaryCutAfter(after, hardCap int) int {
	limit := hardCap
	if limit > len(s.pending) {
		limit = len(s.pending)
	}
	for i := limit - 1; i >= after; i-- {
		if isWeakBoundary(s.pending[i]) {
			if s.pending[i] == ' ' {
				return i
			}
			return i + 1
		}
	}
	return 0
}

func (s *Segmenter) cutByWait() int {
	// 先找最后一个弱边界；找不到就整段提交（避免用户长时间无声）。
	for i := len(s.pending) - 1; i >= s.policy.MinSegmentLength/2; i-- {
		if isWeakBoundary(s.pending[i]) {
			if s.pending[i] == ' ' {
				return i
			}
			return i + 1
		}
	}
	return len(s.pending)
}

func (s *Segmenter) commit(cut int) (SegmentDraft, bool) {
	if cut <= 0 {
		return SegmentDraft{}, false
	}
	if cut > len(s.pending) {
		cut = len(s.pending)
	}
	origCut := cut
	// 去掉尾部空白/纯符号。
	for cut > 0 && unicode.IsSpace(s.pending[cut-1]) {
		cut--
	}
	if cut == 0 {
		s.dropPending(origCut)
		return SegmentDraft{}, false
	}
	speak := s.pending[:cut]
	if !hasSpeakable(speak) {
		s.dropPending(cut)
		return SegmentDraft{}, false
	}
	rawStart := s.pendingOrigin[0]
	rawEnd := s.pendingOrigin[cut-1] + 1
	if rawEnd > len(s.raw) {
		rawEnd = len(s.raw)
	}
	if rawStart < 0 {
		rawStart = 0
	}
	if rawEnd < rawStart {
		rawEnd = rawStart
	}
	text := strings.TrimSpace(string(s.raw[rawStart:rawEnd]))
	if text == "" {
		text = strings.TrimSpace(string(speak))
	}
	s.seq++
	draft := SegmentDraft{
		Sequence:    s.seq,
		Text:        text,
		SpeakText:   strings.TrimSpace(string(speak)),
		SourceRange: TextRange{Start: rawStart, End: rawEnd},
	}
	s.firstSegment = false
	// 如果提交消耗了当前行的一部分，推进 lineRawStart，避免下一 delta 重新规范化旧前缀。
	if rawEnd > s.lineRawStart && s.lineStart <= rawEnd {
		s.lineRawStart = rawEnd
	}
	s.dropPending(cut)
	return draft, true
}

func (s *Segmenter) dropPending(n int) {
	if n > len(s.pending) {
		n = len(s.pending)
	}
	if n <= 0 {
		return
	}
	s.pending = s.pending[n:]
	s.pendingOrigin = s.pendingOrigin[n:]
	if s.linePendingAt > 0 {
		s.linePendingAt -= n
		if s.linePendingAt < 0 {
			s.linePendingAt = 0
		}
	}
	// 丢弃后若行前缀已空，后续仍从 lineRawStart 继续。
}

func (s *Segmenter) trimLeadingPending() {
	i := 0
	for i < len(s.pending) && unicode.IsSpace(s.pending[i]) {
		i++
	}
	if i > 0 {
		s.dropPending(i)
	}
}

func hasSpeakable(rs []rune) bool {
	for _, r := range rs {
		if unicode.IsLetter(r) || unicode.IsNumber(r) {
			return true
		}
	}
	return false
}

func isStrongBoundaryAt(rs []rune, i int) bool {
	r := rs[i]
	switch r {
	case '。', '！', '？', '；', '…':
		return true
	case '.', '!', '?', ';':
		if i+1 >= len(rs) {
			return true
		}
		next := rs[i+1]
		if unicode.IsSpace(next) {
			return true
		}
		return strings.ContainsRune("\"'”’）)]】》", next)
	}
	return false
}

func isPunct(r rune) bool {
	switch r {
	case '。', '！', '？', '；', '…', '.', '!', '?', ';', ',', '，', '、', ':', '：':
		return true
	}
	return false
}

func isWeakBoundary(r rune) bool {
	if unicode.IsSpace(r) {
		return true
	}
	switch r {
	case ',', '，', '、', ':', '：':
		return true
	}
	return false
}

// ---- 行分类 / 规范化 ----

func trimLeftSpaces(line []rune) []rune {
	i := 0
	for i < len(line) && (line[i] == ' ' || line[i] == '\t') {
		i++
	}
	return line[i:]
}

func looksLikeFencePrefix(trimmed []rune) bool {
	if len(trimmed) == 0 {
		return false
	}
	// 允许行首 ≤3 空格由调用方 trim 前保留；这里 trimmed 已去空白。
	ch := trimmed[0]
	if ch != '`' && ch != '~' {
		return false
	}
	n := 0
	for n < len(trimmed) && trimmed[n] == ch {
		n++
	}
	return n >= 3 || n == len(trimmed)
}

func openFence(trimmed []rune) (rune, int, bool) {
	if len(trimmed) == 0 {
		return 0, 0, false
	}
	ch := trimmed[0]
	if ch != '`' && ch != '~' {
		return 0, 0, false
	}
	n := 0
	for n < len(trimmed) && trimmed[n] == ch {
		n++
	}
	if n < 3 {
		return 0, 0, false
	}
	return ch, n, true
}

func isClosingFence(trimmed []rune, ch rune, minLen int) bool {
	if len(trimmed) == 0 || trimmed[0] != ch {
		return false
	}
	n := 0
	for n < len(trimmed) && trimmed[n] == ch {
		n++
	}
	if n < minLen {
		return false
	}
	return len(strings.TrimSpace(string(trimmed[n:]))) == 0
}

func isTableLine(trimmed []rune) bool {
	if len(trimmed) == 0 {
		return false
	}
	if trimmed[0] == '|' {
		return true
	}
	s := strings.TrimSpace(string(trimmed))
	if strings.Contains(s, "|") && strings.Contains(s, "-") {
		rest := strings.Trim(s, "|:- \t")
		if rest == "" {
			return true
		}
	}
	return false
}

// normalizeLine 把一行原文转为口语化 SpeakText，同时记录每个输出 rune 的原文下标。
func normalizeLine(line []rune, base int, policy SpeechPolicy) ([]rune, []int) {
	// 行首结构标记：标题/引用/列表。
	i := 0
	for i < len(line) && (line[i] == ' ' || line[i] == '\t') {
		i++
	}
	// 标题 #..###### + 空白
	if i < len(line) && line[i] == '#' {
		j := i
		for j < len(line) && line[j] == '#' {
			j++
		}
		if j-i >= 1 && j-i <= 6 && j < len(line) && (line[j] == ' ' || line[j] == '\t') {
			i = j
			for i < len(line) && (line[i] == ' ' || line[i] == '\t') {
				i++
			}
		}
	}
	// 引用 > + 空白（可重复）
	for i < len(line) && line[i] == '>' {
		i++
		for i < len(line) && (line[i] == ' ' || line[i] == '\t') {
			i++
		}
	}
	// 列表标记 [-*+] / 1. / 1) + 空白
	if i < len(line) {
		if line[i] == '-' || line[i] == '*' || line[i] == '+' {
			if i+1 < len(line) && (line[i+1] == ' ' || line[i+1] == '\t') {
				i += 2
			}
		} else if line[i] >= '0' && line[i] <= '9' {
			j := i
			for j < len(line) && line[j] >= '0' && line[j] <= '9' {
				j++
			}
			if j < len(line) && (line[j] == '.' || line[j] == ')') && j+1 < len(line) &&
				(line[j+1] == ' ' || line[j+1] == '\t') {
				i = j + 2
			}
		}
	}
	line = line[i:]
	base += i

	var out []rune
	var origins []int
	appendRune := func(r rune, origin int) {
		out = append(out, r)
		origins = append(origins, origin)
	}
	appendText := func(text string, origin int) {
		for _, r := range []rune(text) {
			appendRune(r, origin)
		}
	}
	skipSpace := func() bool {
		return len(out) == 0 || out[len(out)-1] == ' '
	}

	for p := 0; p < len(line); {
		r := line[p]
		// 转义字符：保留下一个字符
		if r == '\\' && p+1 < len(line) {
			p++
			appendRune(line[p], base+p)
			p++
			continue
		}
		// HTML 标签：<...> 去掉
		if r == '<' {
			if end := indexRuneFrom(line, '>', p+1); end > p && end-p <= 64 {
				p = end + 1
				continue
			}
		}
		// 图片 ![alt](url) / 链接 [label](url)
		if r == '!' && p+1 < len(line) && line[p+1] == '[' {
			if alt, next, ok := parseBracketLink(line, p+1); ok {
				if alt != "" {
					appendText(alt, base+p+2)
				}
				p = next
				continue
			}
			// 未闭合：跳过等待后续 delta（整行重算会补上）
			break
		}
		if r == '[' {
			if label, next, ok := parseBracketLink(line, p); ok {
				if label != "" {
					appendText(label, base+p+1)
				}
				p = next
				continue
			}
			break
		}
		// 行内代码 `...`
		if r == '`' {
			end := indexRuneFrom(line, '`', p+1)
			if end < 0 {
				break
			}
			code := line[p+1 : end]
			if len(code) <= 24 {
				for k, cr := range code {
					appendRune(cr, base+p+1+k)
				}
			}
			p = end + 1
			continue
		}
		// 裸 URL：http(s):// 或 www.
		if r == 'h' || r == 'w' {
			if n, ok := urlPrefixLen(line, p); ok {
				end := p + n
				for end < len(line) && !unicode.IsSpace(line[end]) && !strings.ContainsRune("，。！？；、）)]】》\"'", line[end]) {
					end++
				}
				if end == len(line) {
					// 可能是被 delta 截断的 URL：等后续；整行重算。
					break
				}
				switch policy.URLPolicy {
				case "skip":
				case "domain":
					u := string(line[p:end])
					dom := u
					if idx := strings.Index(dom, "://"); idx >= 0 {
						dom = dom[idx+3:]
					}
					if idx := strings.IndexAny(dom, "/?#"); idx >= 0 {
						dom = dom[:idx]
					}
					appendText(dom, base+p)
				default:
					appendText("链接", base+p)
				}
				p = end
				continue
			}
		}
		// 强调/删除线标记
		if r == '*' || r == '_' || r == '~' {
			p++
			continue
		}
		// 控制字符/零宽/emoji：不读
		if unicode.IsControl(r) || isZeroWidth(r) || isEmoji(r) {
			p++
			continue
		}
		if unicode.IsSpace(r) {
			if !skipSpace() {
				appendRune(' ', base+p)
			}
			p++
			continue
		}
		appendRune(r, base+p)
		p++
	}
	// 去掉尾部空白
	for len(out) > 0 && out[len(out)-1] == ' ' {
		out = out[:len(out)-1]
		origins = origins[:len(origins)-1]
	}
	return out, origins
}

func indexRuneFrom(rs []rune, target rune, from int) int {
	for i := from; i < len(rs); i++ {
		if rs[i] == target {
			return i
		}
	}
	return -1
}

// parseBracketLink 解析 [label](url)；返回 label 与 ')' 之后的下标。
func parseBracketLink(line []rune, open int) (string, int, bool) {
	if open >= len(line) || line[open] != '[' {
		return "", 0, false
	}
	closeLabel := indexRuneFrom(line, ']', open+1)
	if closeLabel < 0 || closeLabel+1 >= len(line) || line[closeLabel+1] != '(' {
		return "", 0, false
	}
	closeURL := indexRuneFrom(line, ')', closeLabel+2)
	if closeURL < 0 {
		return "", 0, false
	}
	return strings.TrimSpace(string(line[open+1 : closeLabel])), closeURL + 1, true
}

func urlPrefixLen(rs []rune, p int) (int, bool) {
	for _, prefix := range []string{"https://", "http://", "www."} {
		pr := []rune(prefix)
		if p+len(pr) > len(rs) {
			continue
		}
		match := true
		for i, want := range pr {
			r := rs[p+i]
			if r >= 'A' && r <= 'Z' {
				r += 'a' - 'A'
			}
			if r != want {
				match = false
				break
			}
		}
		if match {
			return len(pr), true
		}
	}
	return 0, false
}

func isZeroWidth(r rune) bool {
	switch r {
	case '\u200b', '\u200c', '\u200d', '\u200e', '\u200f', '\ufeff':
		return true
	}
	return false
}

func isEmoji(r rune) bool {
	return (r >= 0x1F000 && r <= 0x1FAFF) || (r >= 0x2600 && r <= 0x27BF) || (r >= 0x1F1E6 && r <= 0x1F1FF)
}
