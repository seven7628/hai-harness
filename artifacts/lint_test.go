package artifacts

// lint_test.go —— tokens lint 的契约（D3-A Slice 4，实施计划 §4）。
//
// 断言的是**报告的性质**，不是内部实现：
//   - 六条规则各自能报、各自的严重度对（L1/L5/L6 是 error，L2/L3/L4 是 warn）；
//   - 设计系统的 token 值与 var(--…) 能豁免（否则模型每写一个 token 都要被骂一次）；
//   - 没有设计系统时**不**逐个 var 报错，只有一条 warning；
//   - 上限与截断如实回报，且同一输入两次 lint 逐字段相同；
//   - 只扫平铺画板（index.html 与 boards/sub/x.html 不进扫描集）。

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"
)

const lintBoard = "artifacts/demo/boards/home.html"

// lintFixture 构造一份直接喂给纯函数的版本（不落盘）。
func lintFixture(t *testing.T, files map[string][]byte, kind string, skipped []string) (Artifact, ArtifactVersion) {
	t.Helper()
	art := Artifact{ID: "a1", Type: TypeDesign, Entry: lintBoard}
	ver := ArtifactVersion{ArtifactID: "a1", Version: 3, VersionID: "vid3", Kind: kind}
	ver.Files = make(map[string]string, len(files))
	for p := range files {
		ver.Files[p] = "hash"
	}
	if skipped != nil {
		ver.Stamp = &StampInfo{Skipped: skipped}
	}
	return art, ver
}

func lintBoardFiles(t *testing.T, board string, kind string, ds *DesignSystem) LintReport {
	t.Helper()
	files := map[string][]byte{lintBoard: []byte(board)}
	art, ver := lintFixture(t, files, kind, nil)
	return LintDesignVersion(art, ver, files, ds)
}

func lintDS(t *testing.T, body string) *DesignSystem {
	t.Helper()
	ds, err := ParseDesignSystem([]byte(body))
	if err != nil {
		t.Fatalf("ParseDesignSystem: %v", err)
	}
	return &ds
}

func issuesOf(rep LintReport, rule string) []LintIssue {
	out := make([]LintIssue, 0, 4)
	for _, is := range rep.Issues {
		if is.Rule == rule {
			out = append(out, is)
		}
	}
	return out
}

func hasWarning(rep LintReport, sub string) bool {
	for _, w := range rep.Warnings {
		if strings.Contains(w, sub) {
			return true
		}
	}
	return false
}

// TestLintColorLiteralAndInlineStyle L1 是 error、L4 是 warn，且行列指向 style 属性。
func TestLintColorLiteralAndInlineStyle(t *testing.T) {
	rep := lintBoardFiles(t, `<!DOCTYPE html>
<html><body>
<div style="color: #ff0000">x</div>
</body></html>
`, KindSnapshot, nil)

	l1 := issuesOf(rep, LintRuleColorLiteral)
	if len(l1) != 1 {
		t.Fatalf("L1 应报 1 条，得到 %d: %+v", len(l1), rep.Issues)
	}
	if l1[0].Severity != LintSeverityError {
		t.Fatalf("L1 必须是 error: %+v", l1[0])
	}
	if l1[0].File != lintBoard || l1[0].Line != 3 || l1[0].Col <= 1 {
		t.Fatalf("L1 位置不对: %+v", l1[0])
	}
	if !strings.Contains(l1[0].Message, "#ff0000") || !strings.Contains(l1[0].Snippet, "color") {
		t.Fatalf("L1 文案/snippet 不对: %+v", l1[0])
	}
	l4 := issuesOf(rep, LintRuleInlineStyle)
	if len(l4) != 1 || l4[0].Severity != LintSeverityWarn {
		t.Fatalf("L4 应报 1 条 warn: %+v", rep.Issues)
	}
	if rep.OK {
		t.Fatal("有 error 时 ok 必须是 false")
	}
	if rep.Counts.Error != 1 || rep.Counts.Warn != 1 {
		t.Fatalf("counts 不对: %+v", rep.Counts)
	}
}

// TestLintAllowsTokenValues token 值与 var(--…) 不报 L1/L2/L6（豁免是 lint 可用的前提）。
func TestLintAllowsTokenValues(t *testing.T) {
	ds := lintDS(t, `{"schema":1,"tokens":{
		"color":{"bg":"#0f1115"},
		"spacing":{"md":"16px","sm":"8px"},
		"font":{"body":"14px/1.6 -apple-system"},
		"z":{"modal":100}}}`)
	rep := lintBoardFiles(t, `<html><body>
<div style="color: #0f1115; padding: 16px; margin: 0; gap: var(--spacing-md); font-size: 14px/1.6 -apple-system; z-index: var(--z-modal)">x</div>
</body></html>
`, KindSnapshot, ds)

	for _, rule := range []string{LintRuleColorLiteral, LintRuleHardcodedSize, LintRuleZIndex, LintRuleUnknownToken} {
		if got := issuesOf(rep, rule); len(got) != 0 {
			t.Fatalf("%s 不该报（token 值/var 已豁免）: %+v", rule, got)
		}
	}
	if rep.Counts.Error != 0 || !rep.OK {
		t.Fatalf("应无 error: %+v", rep)
	}
	if rep.Counts.Warn != 1 {
		t.Fatalf("只该有 L4 一条 warn: %+v", rep.Issues)
	}
}

// TestLintRawNumbers L2/L3：裸数字尺寸与裸 z-index 都是 warn。
func TestLintRawNumbers(t *testing.T) {
	rep := lintBoardFiles(t, `<html><body>
<div style="font-size: 14px; margin: 8px; padding: 1.5rem; gap: 4px; z-index: 10">x</div>
<div style="margin: 0; z-index: auto">y</div>
</body></html>
`, KindSnapshot, nil)

	l2 := issuesOf(rep, LintRuleHardcodedSize)
	if len(l2) != 4 {
		t.Fatalf("L2 应报 4 条（14px/8px/1.5rem/4px），得到 %d: %+v", len(l2), l2)
	}
	for _, is := range l2 {
		if is.Severity != LintSeverityWarn {
			t.Fatalf("L2 必须是 warn: %+v", is)
		}
	}
	l3 := issuesOf(rep, LintRuleZIndex)
	if len(l3) != 1 {
		t.Fatalf("L3 应只报裸 z-index（auto 与 var 不报），得到 %d: %+v", len(l3), l3)
	}
	if rep.Counts.Error != 0 || rep.OK != true {
		t.Fatalf("warn 不该让 ok=false: %+v", rep)
	}
}

// TestLintUnknownToken L6：var(--x) 不在设计系统里是 error；在的就不报。
func TestLintUnknownToken(t *testing.T) {
	ds := lintDS(t, `{"schema":1,"tokens":{"color":{"bg":"#0f1115"}}}`)
	rep := lintBoardFiles(t, `<html><body>
<div style="color: var(--color-brand)">x</div>
<div style="color: var(--color-bg)">y</div>
</body></html>
`, KindSnapshot, ds)

	l6 := issuesOf(rep, LintRuleUnknownToken)
	if len(l6) != 1 {
		t.Fatalf("L6 应只报未知的那个 var，得到 %d: %+v", len(l6), l6)
	}
	if l6[0].Severity != LintSeverityError || !strings.Contains(l6[0].Message, "--color-brand") {
		t.Fatalf("L6 内容不对: %+v", l6[0])
	}
	if rep.Counts.Error != 1 {
		t.Fatalf("counts.error = %d，want 1", rep.Counts.Error)
	}
}

// TestLintNoDesignSystem 没有设计系统：不逐个 var 报错，只给一条 warning；tokens 是 {}。
func TestLintNoDesignSystem(t *testing.T) {
	rep := lintBoardFiles(t, `<html><body>
<div style="color: var(--color-brand)">x</div>
<div style="background: var(--color-bg)">y</div>
<div style="border-color: var(--color-line)">z</div>
</body></html>
`, KindSnapshot, nil)

	if got := issuesOf(rep, LintRuleUnknownToken); len(got) != 0 {
		t.Fatalf("没有设计系统时不该逐个 var 报错: %+v", got)
	}
	if !hasWarning(rep, "no design system") {
		t.Fatalf("缺少 tokens 缺失的 warning: %v", rep.Warnings)
	}
	if n := len(rep.Warnings); n != 1 {
		t.Fatalf("只该有一条 warning，得到 %d: %v", n, rep.Warnings)
	}
	if rep.Tokens == nil || len(rep.Tokens) != 0 {
		t.Fatalf("没有设计系统时 tokens 必须是空对象: %#v", rep.Tokens)
	}
	b, err := json.Marshal(rep)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(b), `"tokens":null`) {
		t.Fatalf("tokens 不能是 null: %s", b)
	}
}

// TestLintNIDMissing L5 与版本 kind / StampInfo.Skipped 对齐：只对 stamp 版本断言，
// 源码快照（snapshot）不盲报。
func TestLintNIDMissing(t *testing.T) {
	const noNID = `<html><body><div><p>x</p><span>y</span></div></body></html>`
	const withNID = `<html><body><div data-nid="n_abc123"><p data-nid="n_def456">x</p></div></body></html>`

	cases := []struct {
		name    string
		board   string
		kind    string
		skipped []string
		want    int
	}{
		{name: "stamp 版本无 nid", board: noNID, kind: KindStamp, want: 1},
		{name: "stamp 版本有 nid", board: withNID, kind: KindStamp, want: 0},
		{name: "snapshot 不盲报", board: noNID, kind: KindSnapshot, want: 0},
		{name: "被 stamping 跳过", board: noNID, kind: KindStamp, skipped: []string{lintBoard}, want: 1},
		{name: "跳过且 snapshot 也报", board: noNID, kind: KindSnapshot, skipped: []string{lintBoard}, want: 1},
		{name: "空文件不算缺 nid", board: "", kind: KindStamp, want: 0},
		// 碎片文件（没有 <body>）：模型常写 `<div>…</div>`，stamping 一样戳不到它。
		{name: "无 body 的碎片", board: `<div>x</div>`, kind: KindStamp, want: 1},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			files := map[string][]byte{lintBoard: []byte(tc.board)}
			art, ver := lintFixture(t, files, tc.kind, tc.skipped)
			rep := LintDesignVersion(art, ver, files, nil)
			got := issuesOf(rep, LintRuleNIDMissing)
			if len(got) != tc.want {
				t.Fatalf("L5 = %d，want %d: %+v", len(got), tc.want, rep.Issues)
			}
			for _, is := range got {
				if is.Severity != LintSeverityError {
					t.Fatalf("L5 必须是 error: %+v", is)
				}
			}
		})
	}
}

// TestLintSkippedFileNotRead 被跳过且**没读字节**的画板也要报 L5（不读也能从 Stamp 得知）。
func TestLintSkippedFileNotRead(t *testing.T) {
	files := map[string][]byte{lintBoard: []byte(`<html><body><div>x</div></body></html>`)}
	art, ver := lintFixture(t, files, KindStamp, []string{lintBoard})
	rep := LintDesignVersion(art, ver, map[string][]byte{}, nil)

	l5 := issuesOf(rep, LintRuleNIDMissing)
	if len(l5) != 1 || !strings.Contains(l5[0].Message, "skipped") {
		t.Fatalf("跳过文件必须报 L5（即使没读字节）: %+v", rep.Issues)
	}
	if len(rep.Boards) != 1 || rep.Boards[0] != "home" {
		t.Fatalf("boards 应来自 manifest: %v", rep.Boards)
	}
}

// TestLintOnlyFlatBoards 只扫平铺画板：index.html 与 boards/sub/x.html 不在扫描集。
func TestLintOnlyFlatBoards(t *testing.T) {
	files := map[string][]byte{
		"artifacts/demo/index.html":            []byte(`<html><body><div style="color:#fff">cover</div></body></html>`),
		"artifacts/demo/boards/sub/x.html":     []byte(`<html><body><div style="color:#fff">nested</div></body></html>`),
		"artifacts/demo/boards/home.html":      []byte(`<html><body><div>clean</div></body></html>`),
		"artifacts/demo/boards/assets/app.css": []byte(`.a{color:#fff}`),
	}
	art, ver := lintFixture(t, files, KindSnapshot, nil)
	rep := LintDesignVersion(art, ver, files, nil)

	if len(rep.Issues) != 0 {
		t.Fatalf("非画板文件不该被扫: %+v", rep.Issues)
	}
	if len(rep.Boards) != 1 || rep.Boards[0] != "home" {
		t.Fatalf("boards 应只有 home: %v", rep.Boards)
	}
}

// TestLintStyleBlock 只写 <style> 的产物也要能被 lint（L1/L2/L6 都覆盖）。
func TestLintStyleBlock(t *testing.T) {
	ds := lintDS(t, `{"schema":1,"tokens":{"spacing":{"md":"16px"}}}`)
	rep := lintBoardFiles(t, `<html><head><style>
.hero { color: #123456; padding: 24px; z-index: 3 }
.hero:hover { color: var(--nope) }
#fade { color: var(--spacing-md) }
</style></head><body><div class="hero">x</div></body></html>
`, KindSnapshot, ds)

	if n := len(issuesOf(rep, LintRuleColorLiteral)); n != 1 {
		t.Fatalf("L1 应只报 #123456（#fade 是选择器，不是颜色），得到 %d: %+v", n, issuesOf(rep, LintRuleColorLiteral))
	}
	if n := len(issuesOf(rep, LintRuleHardcodedSize)); n != 1 {
		t.Fatalf("L2 应报 24px: %+v", issuesOf(rep, LintRuleHardcodedSize))
	}
	if n := len(issuesOf(rep, LintRuleZIndex)); n != 1 {
		t.Fatalf("L3 应报 z-index: 3: %+v", issuesOf(rep, LintRuleZIndex))
	}
	if n := len(issuesOf(rep, LintRuleUnknownToken)); n != 1 {
		t.Fatalf("L6 应报 var(--nope): %+v", issuesOf(rep, LintRuleUnknownToken))
	}
	if n := len(issuesOf(rep, LintRuleInlineStyle)); n != 0 {
		t.Fatalf("<style> 块不是内联属性: %+v", issuesOf(rep, LintRuleInlineStyle))
	}
}

// TestLintPerRuleCap 单规则 40 条上限 + truncated。
func TestLintPerRuleCap(t *testing.T) {
	var b strings.Builder
	b.WriteString("<html><body>")
	for i := 0; i < 50; i++ {
		b.WriteString(`<div style="color:#fff">x</div>`)
	}
	b.WriteString("</body></html>")
	rep := lintBoardFiles(t, b.String(), KindSnapshot, nil)

	if n := len(issuesOf(rep, LintRuleColorLiteral)); n != LintMaxIssuesPerRule {
		t.Fatalf("L1 应被截到 %d 条，得到 %d", LintMaxIssuesPerRule, n)
	}
	if n := len(issuesOf(rep, LintRuleInlineStyle)); n != LintMaxIssuesPerRule {
		t.Fatalf("L4 应被截到 %d 条，得到 %d", LintMaxIssuesPerRule, n)
	}
	if !rep.Truncated {
		t.Fatal("截断必须如实回报 truncated=true")
	}
	if rep.Counts.Error != LintMaxIssuesPerRule || rep.Counts.Warn != LintMaxIssuesPerRule {
		t.Fatalf("counts 必须是**回出去的**条数: %+v", rep.Counts)
	}
}

// TestLintTotalCap 200 条总上限：五个规则各 40 条之后，第 201 条（L5）被丢掉。
func TestLintTotalCap(t *testing.T) {
	ds := lintDS(t, `{"schema":1,"tokens":{"color":{"bg":"#0f1115"}}}`)
	var b strings.Builder
	b.WriteString("<html><body>")
	for i := 0; i < 40; i++ {
		b.WriteString(`<div style="color:#fff;margin:1px;z-index:1;background:var(--nope)">x</div>`)
	}
	b.WriteString("</body></html>")
	files := map[string][]byte{
		"artifacts/demo/boards/a.html":    []byte(b.String()),
		"artifacts/demo/boards/skip.html": []byte("<html><body><div>x</div></body></html>"),
	}
	// snapshot + skipped：a.html 本身不产生 L5（否则它自己就占掉第 200 条）。
	art, ver := lintFixture(t, files, KindSnapshot, []string{"artifacts/demo/boards/skip.html"})
	rep := LintDesignVersion(art, ver, files, ds)

	if len(rep.Issues) != LintMaxIssues {
		t.Fatalf("总条数必须截到 %d，得到 %d", LintMaxIssues, len(rep.Issues))
	}
	if !rep.Truncated {
		t.Fatal("截断必须如实回报 truncated=true")
	}
	if rep.Counts.Error+rep.Counts.Warn != LintMaxIssues {
		t.Fatalf("counts 之和必须等于 issues 条数: %+v / %d", rep.Counts, len(rep.Issues))
	}
	if n := len(issuesOf(rep, LintRuleNIDMissing)); n != 0 {
		t.Fatalf("第 201 条（L5）应被总上限丢掉: %d", n)
	}
}

// TestLintDeterministic 同一输入两次 lint 逐字段相同，且按 file → offset → rule 排序。
func TestLintDeterministic(t *testing.T) {
	files := map[string][]byte{
		"artifacts/demo/boards/b.html": []byte(`<html><body><div style="margin:2px">b</div></body></html>`),
		"artifacts/demo/boards/a.html": []byte(`<html><body><div style="color:#fff">a</div><div style="margin:1px">a2</div></body></html>`),
	}
	art, ver := lintFixture(t, files, KindSnapshot, nil)
	rep1 := LintDesignVersion(art, ver, files, nil)
	rep2 := LintDesignVersion(art, ver, files, nil)
	b1, _ := json.Marshal(rep1)
	b2, _ := json.Marshal(rep2)
	if string(b1) != string(b2) {
		t.Fatalf("两次 lint 不一致:\n%s\n%s", b1, b2)
	}
	// a.html 的问题必须全部排在 b.html 之前；同一文件内按 (line, col) 非降序。
	prevFile, prevLine, prevCol := "", 0, 0
	for _, is := range rep1.Issues {
		if is.File < prevFile {
			t.Fatalf("文件顺序不是字典序: %+v", rep1.Issues)
		}
		if is.File != prevFile {
			prevFile, prevLine, prevCol = is.File, 0, 0
		}
		if is.Line < prevLine || (is.Line == prevLine && is.Col < prevCol) {
			t.Fatalf("同文件内顺序不是 (line,col) 升序: %+v", rep1.Issues)
		}
		prevLine, prevCol = is.Line, is.Col
	}
	if rep1.Issues[0].File != "artifacts/demo/boards/a.html" {
		t.Fatalf("a.html 必须排在最前: %+v", rep1.Issues)
	}
}

// TestLintMalformedHTML 坏 HTML 不 panic，能扫到的东西照样报。
func TestLintMalformedHTML(t *testing.T) {
	// 结尾那个 </span> 是多余的、<p> 没闭合、最后一个 div 的属性没加引号：都不是合法 HTML。
	rep := lintBoardFiles(t, `<div style="color:#fff"><p>oops</div></span><div style=margin:2px>tail`,
		KindSnapshot, nil)

	if len(issuesOf(rep, LintRuleColorLiteral)) != 1 {
		t.Fatalf("坏 HTML 里的颜色字面量仍要报: %+v", rep.Issues)
	}
	if len(issuesOf(rep, LintRuleHardcodedSize)) != 1 {
		t.Fatalf("坏 HTML 里的裸数字仍要报: %+v", rep.Issues)
	}
}

// TestLintNotDesign 纯函数对非 design 返回形状完整的空报告（命令面会先拒，见 LintVersion）。
func TestLintNotDesign(t *testing.T) {
	art := Artifact{ID: "a1", Type: TypeHTML, Entry: "artifacts/doc/index.html"}
	ver := ArtifactVersion{ArtifactID: "a1", Version: 1, VersionID: "v", Kind: KindSnapshot,
		Files: map[string]string{"artifacts/doc/index.html": "h"}}
	rep := LintDesignVersion(art, ver, map[string][]byte{}, nil)

	if len(rep.Issues) != 0 || len(rep.Boards) != 0 || !rep.OK {
		t.Fatalf("非 design 不该产生问题: %+v", rep)
	}
	if !hasWarning(rep, "not a design artifact") {
		t.Fatalf("非 design 必须留一条 warning: %v", rep.Warnings)
	}
}

// ————————————————————————— Store 入口 —————————————————————————

// TestLintVersionStore 版本库入口：读版本自己的字节，非 design 与缺版本各自报错。
func TestLintVersionStore(t *testing.T) {
	s := newStore(t)
	files := designPublishFiles("Hello", `<div style="color: #ff0000">bad</div>`)
	a, v := stampPublish(t, s, files)

	rep, err := s.LintVersion(a.ID, v.Version)
	if err != nil {
		t.Fatalf("LintVersion: %v", err)
	}
	if rep.ArtifactID != string(a.ID) || rep.Version != v.Version || rep.VersionID != v.VersionID {
		t.Fatalf("报告头部不对: %+v", rep)
	}
	if len(rep.Boards) != 1 || rep.Boards[0] != "home" {
		t.Fatalf("boards 不对: %v", rep.Boards)
	}
	if len(issuesOf(rep, LintRuleColorLiteral)) != 1 {
		t.Fatalf("画板里的颜色字面量没被读到: %+v", rep.Issues)
	}
	if len(issuesOf(rep, LintRuleNIDMissing)) != 0 {
		t.Fatalf("stamp 过的版本不该报 L5: %+v", rep.Issues)
	}
	if rep.Tokens == nil || len(rep.Tokens) != 0 {
		t.Fatalf("没有设计系统时 tokens 是空对象: %#v", rep.Tokens)
	}

	// version=0 → Latest
	rep2, err := s.LintVersion(a.ID, 0)
	if err != nil || rep2.Version != v.Version {
		t.Fatalf("version=0 必须落到 Latest: %+v / %v", rep2, err)
	}

	// 缺版本
	if _, err := s.LintVersion(a.ID, 99); !errors.Is(err, ErrVersionNotFound) {
		t.Fatalf("缺版本应返回 ErrVersionNotFound，得到 %v", err)
	}

	// 非 design
	doc, _, err := s.Publish(PublishRequest{
		WSKey: "ws", Entry: "artifacts/doc/index.html", Type: TypeHTML,
		Files: map[string][]byte{"artifacts/doc/index.html": []byte("<html><body>x</body></html>")},
	})
	if err != nil {
		t.Fatalf("Publish(doc): %v", err)
	}
	if _, err := s.LintVersion(doc.ID, 0); !errors.Is(err, ErrLintNotDesign) {
		t.Fatalf("非 design 应返回 ErrLintNotDesign，得到 %v", err)
	}
}

// TestLintVersionUsesVersionTokens lint 用的是**这一版**的 design-system.json。
func TestLintVersionUsesVersionTokens(t *testing.T) {
	s := newStore(t)
	files := designPublishFiles("Hello", `<div style="color: var(--color-bg)">ok</div>`)
	files["artifacts/demo/design-system.json"] = []byte(`{"schema":1,"tokens":{"color":{"bg":"#0f1115"}}}`)
	a, v := stampPublish(t, s, files)

	rep, err := s.LintVersion(a.ID, v.Version)
	if err != nil {
		t.Fatalf("LintVersion: %v", err)
	}
	if len(issuesOf(rep, LintRuleUnknownToken)) != 0 {
		t.Fatalf("var(--color-bg) 在版本的设计系统里，不该报 L6: %+v", rep.Issues)
	}
	if rep.Tokens["color"] != 1 {
		t.Fatalf("tokens 摘要不对: %#v", rep.Tokens)
	}
	if len(rep.Tokens) != len(DesignTokenCategories) {
		t.Fatalf("六个分类必须恒在: %#v", rep.Tokens)
	}
}
