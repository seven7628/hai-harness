package artifacts

// lint.go —— Design 的 tokens lint（D3-A Slice 4，实施计划 §4）。
//
// 一条纪律先写在最前面：**lint 是只读的、确定性的、可截断的**。
//   - 只读：本文件不改任何字节，也不碰版本库；输入是「已载入的版本 + 设计系统」，
//     输出是一份报告。publish 用它做**建议**（advisory），永远不因为它失败。
//   - 确定性：同一份 (版本, 设计系统) 两次 lint 得到逐字段相同的报告。所以扫描顺序
//     按路径字典序、问题按 (file, offset, rule) 排序，绝不依赖 map 迭代顺序。
//   - 可截断：200 个文件 / 单文件 2MB / 200 条问题（单规则 40 条），超出如实回报
//     `truncated:true`，而不是悄悄少扫。
//
// 六条规则（rule id 是产品契约，前端/模型按它分支，改名字等于改协议）：
//
//	L1_COLOR_LITERAL  内联 style / <style> 里的颜色字面量（error）
//	L2_HARDCODED_SIZE font-size / margin* / padding* / gap 的裸数字（warn）
//	L3_Z_INDEX        z-index 的裸数字（warn）
//	L4_INLINE_STYLE   出现了 style="…" 属性（warn）
//	L5_NID_MISSING    画板没有 data-nid（error）—— 与 StampInfo.Skipped / 版本 kind 对齐
//	L6_UNKNOWN_TOKEN  var(--x) 不在设计系统里（error）
//
// 为什么 L1/L2/L3 要扫**声明**而不是整段文本：`#fade` 是合法选择器（`#fade { … }`），
// 只有出现在声明值里才是颜色；`margin: 0 auto` 里的 0 是复位，不是设计决策。所以本文件
// 带一个极小的 CSS 声明扫描器（scanCSSDecls），它不是 CSS 解析器，只回答"这一段的属性
// 名和值分别是什么、值从哪个字节开始"。
//
// 已知边界（刻意的）：不认 CSS 具名颜色（`color: red`）—— 只在声明值里找 #hex 与
// rgb()/hsl() 一类函数。具名颜色的判定要一张 148 项的色表，而设计稿里几乎总是写 hex；
// 误报（把 class 名当颜色）比漏报更伤可用性。
//
// 没有设计系统时（design-system.json 不存在）：
//   - L1/L2 仍然报（没有可豁免的 token 值），L3 仍然报；
//   - L6 **不**逐个 var 报错（那会把一份没有设计系统的产物刷成几百条），只在
//     report.warnings 里给一条"tokens 缺失"的提示。这是刻意的：报错是给"能改的人"看的，
//     而"先去建一个设计系统"是一件事，不是 N 件事。

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"path"
	"sort"
	"strings"

	"golang.org/x/net/html"
)

const (
	// LintMaxFiles 一次 lint 最多扫多少个画板文件（与 stamping 的 200 文件上限同口径）。
	LintMaxFiles = 200
	// LintMaxFileBytes 单文件字节上限（超过不扫，只记一条 warning）。
	LintMaxFileBytes = 2 << 20
	// LintMaxIssues 一次 lint 最多回多少条问题。
	LintMaxIssues = 200
	// LintMaxIssuesPerRule 单条规则最多回多少条（防止"一处写法错、全文件刷屏"）。
	LintMaxIssuesPerRule = 40
	// lintSnippetMax snippet 的字节上限：报告是给模型读的，不是给编辑器跳转的。
	lintSnippetMax = 160
	// lintWarningMax warnings 的条数上限（读取失败可能成百上千）。
	lintWarningMax = 20
)

// 规则 id（§4 的 L1–L6）。
const (
	LintRuleColorLiteral  = "L1_COLOR_LITERAL"
	LintRuleHardcodedSize = "L2_HARDCODED_SIZE"
	LintRuleZIndex        = "L3_Z_INDEX"
	LintRuleInlineStyle   = "L4_INLINE_STYLE"
	LintRuleNIDMissing    = "L5_NID_MISSING"
	LintRuleUnknownToken  = "L6_UNKNOWN_TOKEN"
)

// 严重度（只有两种：error 让 ok=false，warn 只是建议）。
const (
	LintSeverityError = "error"
	LintSeverityWarn  = "warn"
)

// lintRuleSeverity 规则 → 严重度（唯一的表：判定与输出都从这里取，避免两处漂移）。
var lintRuleSeverity = map[string]string{
	LintRuleColorLiteral:  LintSeverityError,
	LintRuleHardcodedSize: LintSeverityWarn,
	LintRuleZIndex:        LintSeverityWarn,
	LintRuleInlineStyle:   LintSeverityWarn,
	LintRuleNIDMissing:    LintSeverityError,
	LintRuleUnknownToken:  LintSeverityError,
}

// ErrLintNotDesign lint 只对 design 产物有意义（非 design 没有画板）。
//
// 为什么是错误而不是"空报告 ok:true"：空报告会让模型以为"检查过了，没问题"，
// 而真相是"这份产物根本没有可检查的画板"。与导出矩阵的 UNSUPPORTED 同一条理由。
var ErrLintNotDesign = errors.New("lint only applies to design artifacts")

// LintCounts 问题计数（只统计**实际回出去的**问题：counts 与 issues 永远对得上）。
type LintCounts struct {
	Error int `json:"error"`
	Warn  int `json:"warn"`
}

// LintIssue 一条问题。line/col 是 1 基字节列（与 data-src / nidmap 同一口径）。
type LintIssue struct {
	Rule     string `json:"rule"`
	Severity string `json:"severity"`
	File     string `json:"file"`
	Line     int    `json:"line"`
	Col      int    `json:"col"`
	Message  string `json:"message"`
	Snippet  string `json:"snippet"`
}

// LintReport 一次 lint 的完整报告（字段名是磁盘/命令契约）。
//
// Truncated 覆盖两种"结果不完整"：问题被 200/40 的上限截掉，或有画板因为
// 200 文件 / 2MB 每文件的上限（或读盘失败）没被扫描。两者都必须让读者知道，
// 否则"只报了 40 条"会被当成"只有 40 处"。
//
// Boards 是**被检查的画板 id 列表**（字典序），不是数量：模型据此知道"哪几块板覆盖到了"，
// 而 issues 里的 file 已经指出问题在哪一块。没有画板时是 `[]`，不是 null。
type LintReport struct {
	OK         bool           `json:"ok"`
	ArtifactID string         `json:"artifact_id"`
	Version    int            `json:"version"`
	VersionID  string         `json:"version_id"`
	Kind       string         `json:"kind"`
	Boards     []string       `json:"boards"`
	Counts     LintCounts     `json:"counts"`
	Issues     []LintIssue    `json:"issues"`
	Truncated  bool           `json:"truncated"`
	Tokens     map[string]int `json:"tokens"`
	Warnings   []string       `json:"warnings"`
}

// LintSummary 发布/详情里用的紧凑摘要（完整报告走 artifact_lint / artifact_cmd_lint）。
type LintSummary struct {
	Counts    LintCounts `json:"counts"`
	Truncated bool       `json:"truncated"`
}

// Summary 报告的紧凑摘要。
func (r LintReport) Summary() LintSummary {
	return LintSummary{Counts: r.Counts, Truncated: r.Truncated}
}

// ————————————————————————— 纯函数：对已载入的版本做 lint —————————————————————————

// LintDesignVersion 对一份**已载入字节**的版本做确定性 lint（纯函数，不碰磁盘）。
//
// files 是"版本内路径 → 字节"，只需要画板文件与 design-system.json（其余键被忽略）；
// ver.Files 是"版本里有哪些文件"的事实来源（画板列表从它来，所以超限没读的文件
// 仍然会被算进 boards 并给出 warning）。ds 为 nil 表示这一版没有设计系统。
//
// 调用方：publish（advisory）、artifact_lint 工具、artifact_cmd_lint、Store.LintVersion。
func LintDesignVersion(art Artifact, ver ArtifactVersion, files map[string][]byte, ds *DesignSystem) LintReport {
	rep := LintReport{
		OK:         true,
		ArtifactID: string(art.ID),
		Version:    ver.Version,
		VersionID:  ver.VersionID,
		Kind:       ver.Kind,
		Boards:     []string{},
		Counts:     LintCounts{},
		Issues:     []LintIssue{},
		Tokens:     map[string]int{},
		Warnings:   []string{},
	}
	if rep.ArtifactID == "" {
		rep.ArtifactID = string(ver.ArtifactID)
	}
	if rep.Kind == "" {
		// 老版本没有 kind：按"分配过 nid 才是 stamp"（store.kindForStamp）同一判据补。
		if ver.Stamp != nil && ver.Stamp.Allocated > 0 {
			rep.Kind = KindStamp
		} else {
			rep.Kind = KindSnapshot
		}
	}
	if art.Type != "" && art.Type != TypeDesign {
		// 命令面/工具在调用前就会拒（ErrLintNotDesign）；这里再兜一层，保证纯函数
		// 在任何入参下都返回一份形状完整的报告，而不是半个。
		rep.Warnings = append(rep.Warnings, fmt.Sprintf(
			"artifact %s is not a design artifact (type %q): no board files were linted", rep.ArtifactID, art.Type))
		return rep
	}

	env := newLintEnv(ds)
	env.kind = rep.Kind
	if ver.Stamp != nil {
		for _, p := range ver.Stamp.Skipped {
			env.skipped[path.Clean(strings.ReplaceAll(p, "\\", "/"))] = true
		}
	}
	if ds != nil {
		rep.Tokens = ds.TokenCounts()
	}

	// 画板列表：manifest 的键 + 已载入字节的键取并集（两者都可能比对方全）。
	boardPaths := lintBoardPaths(ver.Files, files)
	boardIDs := make([]string, 0, len(boardPaths))
	for _, p := range boardPaths {
		if id, ok := BoardIDFor(p); ok {
			boardIDs = append(boardIDs, id)
		}
	}
	sort.Strings(boardIDs)
	rep.Boards = boardIDs

	all := make([]lintIssueAt, 0, 32)
	scanned, unread := 0, make([]string, 0, 4)
	for _, p := range boardPaths {
		if _, skipped := env.skipped[p]; skipped {
			// stamping 跳过的文件：不读、不猜，直接报"这块板没有身份"。
			all = append(all, lintIssueAt{off: 0, issue: LintIssue{
				Rule: LintRuleNIDMissing, Severity: LintSeverityError, File: p, Line: 1, Col: 1,
				Message: "board was skipped during stamping (size / element / file-count cap): no element ids",
				Snippet: "",
			}})
			continue
		}
		src, ok := files[p]
		if !ok {
			unread = append(unread, p)
			continue
		}
		if len(src) > LintMaxFileBytes {
			unread = append(unread, p)
			continue
		}
		if scanned >= LintMaxFiles {
			unread = append(unread, p)
			continue
		}
		scanned++
		all = append(all, lintBoardFile(p, src, env)...)
	}
	if len(unread) > 0 {
		rep.Truncated = true
		shown := unread
		suffix := ""
		if len(shown) > 5 {
			suffix = fmt.Sprintf(" … (+%d more)", len(shown)-5)
			shown = shown[:5]
		}
		rep.Warnings = append(rep.Warnings, fmt.Sprintf(
			"%d board file(s) were not scanned (over the %d-file / %d-byte cap or unreadable): %s%s",
			len(unread), LintMaxFiles, LintMaxFileBytes, strings.Join(shown, ", "), suffix))
	}
	if ds == nil {
		// 一条就够：没有设计系统时，逐个 var 报错只会把真正要修的那件事埋掉。
		// 不论这一版有没有用 var() 都给：tokens 缺失本身就是报告里要说明的事实
		// （否则 tokens:{} 会被读成"设计系统是空的"）。
		rep.Warnings = append(rep.Warnings, fmt.Sprintf(
			"no design system (%s): var(--…) references were not verified", DesignSystemFile))
	}

	// 确定性排序：file → 字节偏移 → rule（同偏移同规则再按文案，保证稳定）。
	sort.SliceStable(all, func(i, j int) bool {
		a, b := all[i], all[j]
		if a.issue.File != b.issue.File {
			return a.issue.File < b.issue.File
		}
		if a.off != b.off {
			return a.off < b.off
		}
		if a.issue.Rule != b.issue.Rule {
			return a.issue.Rule < b.issue.Rule
		}
		return a.issue.Message < b.issue.Message
	})

	perRule := map[string]int{}
	for _, it := range all {
		if len(rep.Issues) >= LintMaxIssues {
			rep.Truncated = true
			break
		}
		if perRule[it.issue.Rule] >= LintMaxIssuesPerRule {
			rep.Truncated = true
			continue
		}
		perRule[it.issue.Rule]++
		rep.Issues = append(rep.Issues, it.issue)
		if it.issue.Severity == LintSeverityError {
			rep.Counts.Error++
		} else {
			rep.Counts.Warn++
		}
	}
	rep.OK = rep.Counts.Error == 0
	if len(rep.Warnings) > lintWarningMax {
		rep.Warnings = append(rep.Warnings[:lintWarningMax], fmt.Sprintf(
			"… %d more warning(s) truncated", len(rep.Warnings)-lintWarningMax))
	}
	return rep
}

// lintIssueAt 内部排序用：issue + 它在文件里的字节偏移（不进 JSON）。
type lintIssueAt struct {
	off   int
	issue LintIssue
}

// lintBoardPaths 版本里所有**平铺画板**的路径（字典序）。
//
// 只认 BoardIDFor 能给出 id 的路径（`boards/<id>.html|htm`）：嵌套画板不进画板列表，
// 也就不在这里 lint —— 与 Slice 1 的画板边界同一条（见 design_manifest.go 的注释）。
func lintBoardPaths(fileSet map[string]string, files map[string][]byte) []string {
	seen := map[string]bool{}
	for p := range fileSet {
		if _, ok := BoardIDFor(p); ok {
			seen[p] = true
		}
	}
	for p := range files {
		if _, ok := BoardIDFor(p); ok {
			seen[p] = true
		}
	}
	out := make([]string, 0, len(seen))
	for p := range seen {
		out = append(out, p)
	}
	sort.Strings(out)
	return out
}

// ————————————————————————— 扫描环境（token 集合） —————————————————————————

// lintEnv 一次 lint 共享的 token 集合（每份设计系统只展开一次）。
type lintEnv struct {
	ds      *DesignSystem
	vars    map[string]bool // `--color-bg` → 存在
	colors  map[string]bool // color 分类的 token 值（规范化）
	values  map[string]bool // 所有分类的 token 值（规范化）
	skipped map[string]bool // StampInfo.Skipped（版本内路径）
	kind    string          // 版本 kind（L5 只在 stamp 版本里断言）
}

func newLintEnv(ds *DesignSystem) *lintEnv {
	env := &lintEnv{
		ds:      ds,
		vars:    map[string]bool{},
		colors:  map[string]bool{},
		values:  map[string]bool{},
		skipped: map[string]bool{},
	}
	if ds == nil {
		return env
	}
	for _, cat := range DesignTokenCategories {
		for name, raw := range ds.Tokens[cat] {
			env.vars[designTokenVar(cat, name)] = true
			v := normalizeCSS(tokenValueString(raw))
			if v == "" {
				continue
			}
			env.values[v] = true
			if cat == "color" {
				env.colors[v] = true
			}
		}
	}
	return env
}

// tokenValueString token 的原始 JSON 值 → CSS 文本（字符串去掉引号，数字原样）。
func tokenValueString(raw []byte) string {
	var s string
	if err := json.Unmarshal(raw, &s); err == nil {
		return s
	}
	return strings.TrimSpace(string(raw))
}

// allowsColor 颜色字面量是否可豁免：等于某个 color token 的值，或整段声明值恰好等于
// 某个 token 的值（shadow token 的值里带 rgba(…)，整段匹配才算"用了 token"）。
func (e *lintEnv) allowsColor(lit, whole string) bool {
	if e == nil || e.ds == nil {
		return false
	}
	if e.colors[normalizeCSS(lit)] {
		return true
	}
	return e.values[normalizeCSS(whole)]
}

// allowsSize 尺寸值是否可豁免：整段值恰好等于某个 token 的值（`padding: 16px` + spacing.md）。
func (e *lintEnv) allowsSize(whole string) bool {
	if e == nil || e.ds == nil {
		return false
	}
	return e.values[normalizeCSS(whole)]
}

// hasVar 变量是否在设计系统里（没有设计系统时恒 true：L6 交给 warning 处理）。
func (e *lintEnv) hasVar(name string) bool {
	if e == nil || e.ds == nil {
		return true
	}
	return e.vars[name]
}

// ————————————————————————— 扫描一个画板文件 —————————————————————————

// lintBoardFile 扫一个画板文件：元素/nid 计数 + style 属性 + <style> 块。
//
// 用 x/net/html 的 tokenizer（与 stamping 同一个），所以"什么算元素"与打戳一侧一致；
// 格式错误的 HTML 不会 panic，tokenizer 会按浏览器的方式补齐（这正是我们要的：
// 用户手写的半截标签也要能 lint）。
func lintBoardFile(path string, src []byte, env *lintEnv) []lintIssueAt {
	c := &lintFileCtx{path: path, src: src, ix: newLineIndex(src), env: env, out: make([]lintIssueAt, 0, 8)}
	z := html.NewTokenizer(bytes.NewReader(src))
	consumed := 0
	inBody, inStyle := false, false
	// 两套计数：正常文档数 body 内的元素（与 stamping 同一口径）；没有 <body> 的碎片
	// 文件（模型常写 `<div>…</div>` 片段）数"非文档骨架"的元素 —— 否则一块根本没被
	// 戳过的碎片画板会静默通过 L5。
	elements, nids := 0, 0
	anyElements, anyNIDs := 0, 0
	sawBody := false
	for {
		tt := z.Next()
		if tt == html.ErrorToken {
			break
		}
		raw := z.Raw()
		start := consumed
		consumed = start + len(raw)
		switch tt {
		case html.StartTagToken, html.SelfClosingTagToken:
			name, hasAttr := z.TagName()
			tag := strings.ToLower(string(name))
			attrs := make([][2]string, 0, 8)
			for hasAttr {
				k, v, more := z.TagAttr()
				attrs = append(attrs, [2]string{strings.ToLower(string(k)), string(v)})
				hasAttr = more
			}
			if tag == "style" {
				inStyle = true
			}
			if tag == "body" {
				inBody, sawBody = true, true
				break // body 自己不是设计元素（与 stamping 同一条）
			}
			hasNID := false
			for _, kv := range attrs {
				if kv[0] == nidAttrName && validNID(kv[1]) {
					hasNID = true
					break
				}
			}
			if inBody {
				elements++
				if hasNID {
					nids++
				}
			}
			if !isDocumentTag(tag) {
				anyElements++
				if hasNID {
					anyNIDs++
				}
			}
			// style 属性：L4 一条，然后按声明逐条查 L1/L2/L3/L6。
			for _, kv := range attrs {
				if kv[0] != "style" {
					continue
				}
				off := start + findAttrValueOffset(raw, "style")
				c.add(LintRuleInlineStyle, off, "inline style attribute; move rules to a stylesheet or use token vars", snippetOf(kv[1]))
				for _, d := range scanCSSDecls(kv[1], off, true) {
					c.decl(d)
				}
				break // 同一个元素上重复的 style 属性浏览器只认第一个
			}
		case html.EndTagToken:
			name, _ := z.TagName()
			switch strings.ToLower(string(name)) {
			case "body":
				inBody = false
			case "style":
				inStyle = false
			}
		case html.TextToken:
			if inStyle {
				for _, d := range scanCSSDecls(string(raw), start, false) {
					c.decl(d)
				}
			}
		}
	}
	if !sawBody {
		elements, nids = anyElements, anyNIDs
	}
	// L5：stamp 版本里"有元素、却没有一个 data-nid"说明这个文件没被戳过。
	// 被 stamping 跳过的文件已在报告层统一报过（这里不重复）。
	if elements > 0 && nids == 0 && env.kind == KindStamp && !env.skipped[path] {
		c.add(LintRuleNIDMissing, 0, fmt.Sprintf(
			"board has %d element(s) but no data-nid; this version was stamped, so the file was not", elements), "")
	}
	return c.out
}

// isDocumentTag 文档骨架标签（不是设计元素）：没有 <body> 的碎片文件里，这些不算元素。
func isDocumentTag(tag string) bool {
	switch tag {
	case "html", "head", "title", "meta", "link", "base", "script", "style", "body":
		return true
	}
	return false
}

// lintFileCtx 单个文件的扫描上下文（path/行列索引/输出）。
type lintFileCtx struct {
	path string
	src  []byte
	ix   *lineIndex
	env  *lintEnv
	out  []lintIssueAt
}

// add 记一条问题（严重度由规则表决定，调用点不写死）。
func (c *lintFileCtx) add(rule string, off int, msg, snippet string) {
	sev := lintRuleSeverity[rule]
	if sev == "" {
		sev = LintSeverityWarn
	}
	if off < 0 {
		off = 0
	}
	if off > len(c.src) {
		off = len(c.src)
	}
	line, col := c.ix.lineCol(off)
	c.out = append(c.out, lintIssueAt{off: off, issue: LintIssue{
		Rule: rule, Severity: sev, File: c.path, Line: line, Col: col,
		Message: msg, Snippet: snippet,
	}})
}

// decl 一条 CSS 声明的四条规则（L1/L2/L3/L6）。
func (c *lintFileCtx) decl(d cssDecl) {
	val := d.value
	trimmed := strings.TrimSpace(val)
	if trimmed == "" {
		return
	}
	// L1 颜色字面量
	if s, e, ok := findColorLiteral(val); ok {
		lit := val[s:e]
		if !c.env.allowsColor(lit, trimmed) {
			c.add(LintRuleColorLiteral, d.valOff+s, fmt.Sprintf(
				"color literal %s; use var(--color-*) or a design token", lit), declSnippet(d.prop, val))
		}
	}
	// L2 裸数字尺寸
	if isSpacingProp(d.prop) && !isTokenRef(trimmed) && !c.env.allowsSize(trimmed) {
		if s, e, ok := findUnitNumber(val); ok {
			c.add(LintRuleHardcodedSize, d.valOff+s, fmt.Sprintf(
				"%s: %s is a raw value; use a design token (var(--spacing-*) / var(--font-*))",
				d.prop, val[s:e]), declSnippet(d.prop, val))
		}
	}
	// L3 裸 z-index
	if d.prop == "z-index" && !isTokenRef(trimmed) && !isCSSKeyword(trimmed) {
		c.add(LintRuleZIndex, d.valOff, fmt.Sprintf(
			"z-index: %s is a raw value; use a design token (var(--z-*))", trimmed), declSnippet(d.prop, val))
	}
	// L6 未知 token
	for _, ref := range findVarRefs(val) {
		if c.env.ds == nil {
			continue // 没有设计系统：L6 退化成报告层的一条 warning
		}
		if c.env.hasVar(ref.name) {
			continue
		}
		c.add(LintRuleUnknownToken, d.valOff+ref.start, fmt.Sprintf(
			"var(%s) is not defined in the design system", ref.name), declSnippet(d.prop, val))
	}
}

// ————————————————————————— 极小的 CSS 声明扫描器 —————————————————————————

// cssDecl 一条声明：属性名（小写）+ 值原文 + 值在文件里的字节偏移。
type cssDecl struct {
	prop   string
	value  string
	valOff int
}

// scanCSSDecls 从一段 CSS 文本里收声明（inline=true 表示这是 style 属性的值）。
//
// 不做的事（刻意的）：不校验属性名合法性、不展开嵌套、不解析 @supports 的条件。
// 它只保证两件事：**选择器里的 `:` 不会被当成声明**（靠花括号深度判断），以及
// 每个声明的值有一个可信的起始偏移（报告里的行列靠它）。
func scanCSSDecls(s string, base int, inline bool) []cssDecl {
	out := make([]cssDecl, 0, 8)
	i, n := 0, len(s)
	depth := 0
	for i < n {
		c := s[i]
		switch {
		case c == ' ' || c == '\t' || c == '\r' || c == '\n':
			i++
		case c == '/' && i+1 < n && s[i+1] == '*':
			j := strings.Index(s[i+2:], "*/")
			if j < 0 {
				return out
			}
			i += 2 + j + 2
		case c == '{':
			depth++
			i++
		case c == '}':
			if depth > 0 {
				depth--
			}
			i++
		case c == ';':
			i++
		case c == '@':
			// @media / @font-face 的前导：跳到块开始或分号，块内声明照常解析。
			for i < n && s[i] != '{' && s[i] != ';' && s[i] != '}' {
				i++
			}
		default:
			j := i
			for j < n && s[j] != ':' && s[j] != ';' && s[j] != '{' && s[j] != '}' {
				j++
			}
			if j >= n || s[j] != ':' {
				i = j
				continue
			}
			if !inline && depth == 0 {
				// 选择器里的伪类（`a:hover {`）：这个 `:` 不是声明分隔符。
				i = j + 1
				continue
			}
			prop := strings.ToLower(strings.TrimSpace(s[i:j]))
			k := j + 1
			valStart := k
			for k < n && s[k] != ';' && s[k] != '}' {
				switch s[k] {
				case '"', '\'':
					q := s[k]
					k++
					for k < n && s[k] != q {
						if s[k] == '\\' {
							k++
						}
						k++
					}
					if k < n {
						k++
					}
				case '(':
					// 括号里的 `;`/`}` 不是分隔符（url(data:…)、rgb(…)、var(--x, …)）。
					d := 0
					for k < n {
						if s[k] == '(' {
							d++
						} else if s[k] == ')' {
							d--
							if d == 0 {
								k++
								break
							}
						}
						k++
					}
				default:
					k++
				}
			}
			val := s[valStart:k]
			lead := len(val) - len(strings.TrimLeft(val, " \t\r\n"))
			if prop != "" && strings.TrimSpace(val) != "" {
				out = append(out, cssDecl{prop: prop, value: val, valOff: base + valStart + lead})
			}
			i = k
		}
	}
	return out
}

// ————————————————————————— 字面量识别 —————————————————————————

// findColorLiteral 在声明值里找第一个颜色字面量：`#rgb[a]|#rrggbb[aa]` 或颜色函数。
func findColorLiteral(s string) (int, int, bool) {
	lower := strings.ToLower(s)
	for i := 0; i < len(s); i++ {
		if s[i] == '#' {
			j := i + 1
			for j < len(s) && isHexDigit(s[j]) {
				j++
			}
			switch j - i - 1 {
			case 3, 4, 6, 8:
				// 后面紧跟标识符字符说明不是颜色（`#fffbar` 是选择器/片段，不是颜色）。
				if j >= len(s) || !isIdentChar(s[j]) {
					return i, j, true
				}
			}
			continue
		}
		if !isIdentChar(s[i]) {
			continue
		}
		j := i
		for j < len(s) && (isIdentChar(s[j]) || s[j] == '-') {
			j++
		}
		if j < len(s) && s[j] == '(' && isColorFunc(lower[i:j]) {
			return i, matchParen(s, j), true
		}
		i = j - 1
	}
	return 0, 0, false
}

// isColorFunc 颜色函数名（只收真实存在的：多收一个就会把 `translate(` 之类误判）。
func isColorFunc(name string) bool {
	switch name {
	case "rgb", "rgba", "hsl", "hsla", "hwb", "lab", "lch", "oklab", "oklch", "color", "color-mix":
		return true
	}
	return false
}

// matchParen s[open] == '('，返回匹配的 ')' 之后的位置（不匹配时到串尾）。
func matchParen(s string, open int) int {
	depth := 0
	for i := open; i < len(s); i++ {
		switch s[i] {
		case '(':
			depth++
		case ')':
			depth--
			if depth == 0 {
				return i + 1
			}
		}
	}
	return len(s)
}

// findUnitNumber 找一个**带单位**的数字（`14px` / `1.5rem` / `100%`）。
//
// 不带单位的数字不算：`line-height: 1.6`、`flex: 1` 不是间距决策；`0` 是复位，
// 也不报（这是 L2 唯一放行的裸值，写在这里以免下一个人以为漏了）。
func findUnitNumber(s string) (int, int, bool) {
	for i := 0; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			continue
		}
		// 前面的字符是标识符/数字/`#`/`.` 时，这不是一个独立数字（`#0f`、`x2`、`.5`）。
		if i > 0 {
			p := s[i-1]
			if isIdentChar(p) || p == '#' || p == '.' {
				continue
			}
		}
		j := i
		for j < len(s) && (s[j] >= '0' && s[j] <= '9') {
			j++
		}
		if j < len(s) && s[j] == '.' {
			j++
			for j < len(s) && (s[j] >= '0' && s[j] <= '9') {
				j++
			}
		}
		k := j
		for k < len(s) && isIdentChar(s[k]) {
			k++
		}
		if k > j && isCSSUnit(s[j:k]) {
			return i, k, true
		}
		if k < len(s) && s[k] == '%' {
			return i, k + 1, true
		}
		i = j - 1
	}
	return 0, 0, false
}

// isCSSUnit 长度单位（`s`/`ms` 是时间，不在间距里；`fr` 是网格份数，也不是长度）。
func isCSSUnit(u string) bool {
	switch strings.ToLower(u) {
	case "px", "rem", "em", "ex", "ch", "vw", "vh", "vmin", "vmax", "cm", "mm", "in", "pt", "pc", "q":
		return true
	}
	return false
}

// varRef 一个 `var(--name)` 引用。
type varRef struct {
	name  string // `--color-bg`
	start int
}

// findVarRefs 收一段文本里所有 `var(--x)`（忽略 `var(--x, fallback)` 的 fallback 部分）。
func findVarRefs(s string) []varRef {
	out := make([]varRef, 0, 2)
	for i := 0; i+4 <= len(s); i++ {
		if !strings.EqualFold(s[i:i+4], "var(") {
			continue
		}
		j := i + 4
		for j < len(s) && (s[j] == ' ' || s[j] == '\t' || s[j] == '\n' || s[j] == '\r') {
			j++
		}
		if j+2 > len(s) || s[j] != '-' || s[j+1] != '-' {
			continue
		}
		k := j
		for k < len(s) && (isIdentChar(s[k]) || s[k] == '-') {
			k++
		}
		out = append(out, varRef{name: s[j:k], start: j})
		i = k - 1
	}
	return out
}

// isTokenRef 整段值就是一个 var(--…) 引用（允许前后空白）。
func isTokenRef(v string) bool {
	if !strings.HasPrefix(v, "var(") || !strings.HasSuffix(v, ")") {
		return false
	}
	return strings.Count(v, "(") == strings.Count(v, ")")
}

// isCSSKeyword 这些 z-index 取值不是"魔法数字"，不该报。
func isCSSKeyword(v string) bool {
	switch strings.ToLower(v) {
	case "auto", "inherit", "initial", "unset", "revert", "revert-layer":
		return true
	}
	return false
}

// isSpacingProp L2 的属性集合：font-size / margin* / padding* / gap*。
func isSpacingProp(prop string) bool {
	switch prop {
	case "font-size", "gap", "row-gap", "column-gap", "grid-gap", "grid-row-gap", "grid-column-gap":
		return true
	}
	return strings.HasPrefix(prop, "margin") || strings.HasPrefix(prop, "padding")
}

// findAttrValueOffset 在起始标签的原文里找某个属性的**值**起始偏移（找不到返回 0）。
//
// 为什么不用 tokenizer 的偏移：x/net/html 不提供属性级偏移，而报告要的是"这一行第几列"。
// 在 raw 里按属性名边界扫一遍是最省事且够准的办法（raw 就是这个标签的原文）。
func findAttrValueOffset(raw []byte, name string) int {
	lower := bytes.ToLower(raw)
	n := []byte(name)
	for i := 0; i+len(n) <= len(lower); i++ {
		if !bytes.Equal(lower[i:i+len(n)], n) {
			continue
		}
		if i > 0 && !isHTMLSpace(lower[i-1]) {
			continue
		}
		j := i + len(n)
		for j < len(lower) && (lower[j] == ' ' || lower[j] == '\t' || lower[j] == '\n' || lower[j] == '\r') {
			j++
		}
		if j >= len(lower) || lower[j] != '=' {
			continue
		}
		j++
		for j < len(lower) && (lower[j] == ' ' || lower[j] == '\t' || lower[j] == '\n' || lower[j] == '\r') {
			j++
		}
		if j < len(lower) && (lower[j] == '"' || lower[j] == '\'') {
			j++
		}
		return j
	}
	return 0
}

// ————————————————————————— 小工具 —————————————————————————

// normalizeCSS 比较 token 值用的规范形：小写 + 折叠空白 + 去首尾。
func normalizeCSS(s string) string {
	return strings.Join(strings.Fields(strings.ToLower(strings.TrimSpace(s))), " ")
}

// declSnippet 一条声明的摘要（报告里给人/模型看的那一行）。
func declSnippet(prop, val string) string {
	return snippetOf(prop + ": " + strings.TrimSpace(val))
}

// snippetOf 截断到 lintSnippetMax 字节（按 rune 边界退，避免半个汉字）。
func snippetOf(s string) string {
	s = strings.Join(strings.Fields(s), " ")
	if len(s) <= lintSnippetMax {
		return s
	}
	cut := lintSnippetMax
	for cut > 0 && !utf8RuneStart(s[cut]) {
		cut--
	}
	return s[:cut] + "…"
}

func isHexDigit(b byte) bool {
	return (b >= '0' && b <= '9') || (b >= 'a' && b <= 'f') || (b >= 'A' && b <= 'F')
}

// isIdentChar CSS 标识符字符（保守：字母/数字/下划线/非 ASCII 字节）。
func isIdentChar(b byte) bool {
	return (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z') || (b >= '0' && b <= '9') || b == '_' || b == '-' || b >= 0x80
}

// utf8RuneStart b 是不是一个 UTF-8 字符的起始字节。
func utf8RuneStart(b byte) bool { return b&0xC0 != 0x80 }

// ————————————————————————— Store 入口 —————————————————————————

// LintVersion 对版本库里的一个版本做 lint（version<=0 表示 Latest）。
//
// 读的是**版本自己**的字节（不是工作区源码）：lint 的对象是"这一版发布出去的东西"，
// 用当前源码的 tokens 去判旧版本，会把后来新增的 token 当成"旧版本也允许"。
// 非 design 产物返回 ErrLintNotDesign；版本不存在返回 ErrVersionNotFound。
func (s *Store) LintVersion(id ArtifactID, version int) (LintReport, error) {
	var zero LintReport
	a, err := s.Get(id)
	if err != nil {
		return zero, err
	}
	if a.Type != TypeDesign {
		return zero, fmt.Errorf("%w: %s has type %q", ErrLintNotDesign, id, a.Type)
	}
	want := version
	if want <= 0 {
		want = a.Latest
	}
	if want <= 0 {
		return zero, ErrVersionNotFound
	}
	ver, err := s.ReadManifest(id, want)
	if err != nil {
		return zero, err
	}
	root := ArtifactRootFor(a.Entry, a.Type)
	files, warnings := s.readLintFiles(id, ver, root)

	var ds *DesignSystem
	parsed, _, ok, derr := DesignSystemFromFiles(files, root)
	switch {
	case ok:
		ds = &parsed
	case derr != nil:
		// 坏文件不阻断 lint：L1/L2 仍然有意义，L6 退化成"没有设计系统"的 warning。
		warnings = append(warnings, "design-system.json is invalid: "+derr.Error())
	}
	rep := LintDesignVersion(a, ver, files, ds)
	if len(warnings) > 0 {
		rep.Warnings = append(warnings, rep.Warnings...)
	}
	if len(rep.Warnings) > lintWarningMax {
		rep.Warnings = append(rep.Warnings[:lintWarningMax], fmt.Sprintf(
			"… %d more warning(s) truncated", len(rep.Warnings)-lintWarningMax))
	}
	return rep, nil
}

// readLintFiles 按上限读一个版本的画板文件 + design-system.json。
//
// 只读"要 lint 的东西"：整份闭包可能含图片/字体，把 50MB 的图读进内存只为不检查它
// 是最贵的错误。读取失败/超限都变成 warning（lint 不该因为一个坏 blob 整份失败）。
func (s *Store) readLintFiles(id ArtifactID, ver ArtifactVersion, root string) (map[string][]byte, []string) {
	files := map[string][]byte{}
	warnings := make([]string, 0, 4)
	paths := lintBoardPaths(ver.Files, nil)
	scanned := 0
	for _, p := range paths {
		if scanned >= LintMaxFiles {
			break
		}
		b, err := s.ReadVersionFile(id, ver.Version, p)
		if err != nil {
			if len(warnings) < lintWarningMax {
				warnings = append(warnings, fmt.Sprintf("read %s: %v", p, err))
			}
			continue
		}
		if len(b) > LintMaxFileBytes {
			if len(warnings) < lintWarningMax {
				warnings = append(warnings, fmt.Sprintf("%s is larger than %d bytes; not scanned", p, LintMaxFileBytes))
			}
			continue
		}
		files[p] = b
		scanned++
	}
	dsRel := DesignSystemPathFor(root)
	if b, err := s.ReadVersionFile(id, ver.Version, dsRel); err == nil && len(b) <= LintMaxFileBytes {
		files[dsRel] = b
	}
	return files, warnings
}
