package speech

import (
	"strings"
	"testing"
	"time"
)

func collectDrafts(seg *Segmenter, chunks []string, now time.Time) []SegmentDraft {
	var out []SegmentDraft
	for i, c := range chunks {
		out = append(out, seg.FeedAt(c, now.Add(time.Duration(i)*time.Millisecond))...)
	}
	out = append(out, seg.Flush()...)
	return out
}

func TestSegmenterGoldenBasics(t *testing.T) {
	p := DefaultPolicy().Normalize()
	now := time.Unix(1700000000, 0)
	seg := NewSegmenter(p, func() time.Time { return now })
	text := "你好世界，这是第一句话。这是第二句话！\n```go\nfmt.Println(1)\n```\n请看 [文档](https://example.com/a?b=1) 和 **重点**。"
	drafts := seg.FeedAt(text, now)
	drafts = append(drafts, seg.Flush()...)
	if len(drafts) < 3 {
		t.Fatalf("drafts = %d, want >=3: %+v", len(drafts), drafts)
	}
	for i, d := range drafts {
		if d.Sequence != uint64(i+1) {
			t.Fatalf("seq[%d] = %d, want %d", i, d.Sequence, i+1)
		}
		if strings.Contains(d.SpeakText, "fmt.Println") || strings.Contains(d.SpeakText, "```") {
			t.Fatalf("代码块不应进入 SpeakText: %+v", d)
		}
		if strings.Contains(d.SpeakText, "**") || strings.Contains(d.SpeakText, "https://") {
			t.Fatalf("Markdown/URL 未规范化: %+v", d)
		}
		if d.SourceRange.Start < 0 || d.SourceRange.End < d.SourceRange.Start || d.SourceRange.End > len([]rune(text)) {
			t.Fatalf("bad SourceRange: %+v (text runes=%d)", d.SourceRange, len([]rune(text)))
		}
	}
	var joined strings.Builder
	for _, d := range drafts {
		joined.WriteString(d.SpeakText)
	}
	speak := joined.String()
	if !strings.Contains(speak, "文档") || !strings.Contains(speak, "重点") {
		t.Fatalf("SpeakText 缺少规范化内容: %q", speak)
	}
}

func TestSegmenterChunkInvariance(t *testing.T) {
	p := DefaultPolicy().Normalize()
	now := time.Unix(1700000000, 0)
	text := "第一句。第二句，带 **强调** 和 [链接](https://example.com/x)。\n- 列表项一\n- 列表项二\n最后一句！"

	base := collectDrafts(NewSegmenter(p, func() time.Time { return now }), []string{text}, now)

	cases := [][]string{
		splitRunes(text),
		splitFixed(text, 2),
		splitFixed(text, 5),
		splitFixed(text, 13),
		{"第一", "句。第二句，带 ", "**强调** 和 [链接](", "https://example.com/x)。\n- 列表项一\n- 列表项二\n最后", "一句！"},
	}
	for ci, chunks := range cases {
		got := collectDrafts(NewSegmenter(p, func() time.Time { return now }), chunks, now)
		if len(got) != len(base) {
			t.Fatalf("case %d: len=%d want %d\ngot=%+v\nbase=%+v", ci, len(got), len(base), got, base)
		}
		for i := range base {
			if got[i].Sequence != base[i].Sequence || got[i].Text != base[i].Text ||
				got[i].SpeakText != base[i].SpeakText || got[i].SourceRange != base[i].SourceRange {
				t.Fatalf("case %d draft %d differs:\ngot =%+v\nbase=%+v", ci, i, got[i], base[i])
			}
		}
	}
}

func splitRunes(s string) []string {
	var out []string
	for _, r := range s {
		out = append(out, string(r))
	}
	return out
}

func splitFixed(s string, n int) []string {
	rs := []rune(s)
	var out []string
	for i := 0; i < len(rs); i += n {
		end := i + n
		if end > len(rs) {
			end = len(rs)
		}
		out = append(out, string(rs[i:end]))
	}
	return out
}

func TestSegmenterFenceAndTable(t *testing.T) {
	p := DefaultPolicy().Normalize()
	now := time.Unix(1700000000, 0)
	seg := NewSegmenter(p, func() time.Time { return now })
	drafts := seg.FeedAt("前文。\n``", now)
	drafts = append(drafts, seg.FeedAt("`go\n不应朗读\n```\n表格：\n| a | b |\n|---|---|\n| 1 | 2 |\n后文。", now.Add(time.Second))...)
	drafts = append(drafts, seg.Flush()...)
	var speak strings.Builder
	for _, d := range drafts {
		speak.WriteString(d.SpeakText)
	}
	s := speak.String()
	if !strings.Contains(s, "前文") || !strings.Contains(s, "后文") {
		t.Fatalf("前后文丢失: %q", s)
	}
	if strings.Contains(s, "不应朗读") || strings.Contains(s, "| a |") || strings.Contains(s, "| 1 |") {
		t.Fatalf("围栏/表格内容被朗读: %q", s)
	}
}

func TestSegmenterURLAndAbbreviation(t *testing.T) {
	p := DefaultPolicy().Normalize()
	now := time.Unix(1700000000, 0)
	seg := NewSegmenter(p, func() time.Time { return now })
	drafts := seg.FeedAt("访问 https://example.com/a?x=1 查看。版本 3.14 和 e.g. 示例。", now)
	drafts = append(drafts, seg.Flush()...)
	var speak strings.Builder
	for _, d := range drafts {
		speak.WriteString(d.SpeakText)
	}
	s := speak.String()
	if !strings.Contains(s, "链接") || strings.Contains(s, "https://") {
		t.Fatalf("URL 规范化失败: %q", s)
	}
	if !strings.Contains(s, "3.14") {
		t.Fatalf("数字小数点被误切: %q", s)
	}
}

func TestSegmenterMaxWaitAndFlush(t *testing.T) {
	p := DefaultPolicy().Normalize()
	now := time.Unix(1700000000, 0)
	seg := NewSegmenter(p, func() time.Time { return now })
	if got := seg.FeedAt("这是一段没有句末标点的文字", now); len(got) != 0 {
		t.Fatalf("未到边界/超时不应提交: %+v", got)
	}
	got := seg.Tick(now.Add(p.MaxWaitDuration + time.Millisecond))
	if len(got) == 0 {
		t.Fatal("MaxWait 超时应提交可读文本")
	}
	if got[0].SpeakText == "" {
		t.Fatalf("空段: %+v", got[0])
	}
	// Flush 对空/纯符号不产生空段。
	seg2 := NewSegmenter(p, func() time.Time { return now })
	_ = seg2.FeedAt("   ...   ", now)
	if d := seg2.Flush(); len(d) != 0 {
		t.Fatalf("纯空白/符号 Flush 产生空段: %+v", d)
	}
}

func TestSegmenterLongTextHardCap(t *testing.T) {
	p := DefaultPolicy().Normalize()
	p.MaxSegmentLength = 20
	p.FirstSegmentLength = 20
	p.MinSegmentLength = 4
	now := time.Unix(1700000000, 0)
	seg := NewSegmenter(p, func() time.Time { return now })
	text := strings.Repeat("长", 100)
	drafts := seg.FeedAt(text, now)
	drafts = append(drafts, seg.Flush()...)
	if len(drafts) < 4 {
		t.Fatalf("长文本未按上限切分: %d", len(drafts))
	}
	total := 0
	for _, d := range drafts {
		n := len([]rune(d.SpeakText))
		if n > p.MaxSegmentLength {
			t.Fatalf("段超上限 %d: %d", p.MaxSegmentLength, n)
		}
		total += n
	}
	if total != 100 {
		t.Fatalf("长文本丢字: total=%d", total)
	}
}

// 2026-12 真实场景验收：realtime_voice 默认首段长度 8，句子 "我是你的软件工程助手，…" 曾在第 8 个字
// 处硬切（"我是你的软件工程" | "助手，"）——两段分别 TTS 各自起调，听感是句中一个小停顿。
// 修复：无弱边界时不立刻硬切，允许再等少量字符（≤ boundaryWaitSlack）；等来逗号就切在逗号后。
func TestSegmenterFirstSegmentWaitsForWeakBoundary(t *testing.T) {
	p := DefaultPolicy().Normalize()
	p.FirstSegmentLength = 8
	p.MinSegmentLength = 4
	p.MaxSegmentLength = 60
	p.MaxWaitDuration = 150 * time.Millisecond
	now := time.Unix(1700000000, 0)

	seg := NewSegmenter(p, func() time.Time { return now })
	if got := seg.FeedAt("我是你的软件工程", now); len(got) != 0 {
		t.Fatalf("无弱边界时不应在第 8 个字硬切，got=%+v", got)
	}
	got := seg.FeedAt("助手，", now.Add(time.Millisecond))
	if len(got) != 1 || got[0].SpeakText != "我是你的软件工程助手，" {
		t.Fatalf("应切在逗号后（%q），got=%+v", "我是你的软件工程助手，", got)
	}

	// 一直等不到边界：到 boundaryWaitSlack 硬上限仍按 maxLen 硬切（不会无限等）。
	seg2 := NewSegmenter(p, func() time.Time { return now })
	if got := seg2.FeedAt("一二三四五六七八", now); len(got) != 0 {
		t.Fatalf("8 字无边界不应立刻切: %+v", got)
	}
	if got := seg2.FeedAt("九十十一十二十三十四十五", now.Add(time.Millisecond)); len(got) == 0 {
		t.Fatalf("超过等待硬上限（%d 字）仍应硬切", 8+boundaryWaitSlack)
	} else if got[0].SpeakText != "一二三四五六七八" {
		t.Fatalf("硬切应仍按 maxLen=8，got=%q", got[0].SpeakText)
	}

	// 等超时（MaxWait 后 Tick）不会因为「等待弱边界」而吞掉首段：仍按已有内容提交。
	seg3 := NewSegmenter(p, func() time.Time { return now })
	if got := seg3.FeedAt("我是你的软件工程", now); len(got) != 0 {
		t.Fatalf("初始不应切: %+v", got)
	}
	if got := seg3.Tick(now.Add(200 * time.Millisecond)); len(got) != 1 || got[0].SpeakText != "我是你的软件工程" {
		t.Fatalf("Tick 后应提交已有首段，got=%+v", got)
	}
}

// 新的「等弱边界」逻辑必须仍是内容的纯函数：同一文本按整段/两段/逐字喂入产出相同分段。
func TestSegmenterWeakBoundaryWaitChunkInvariance(t *testing.T) {
	p := DefaultPolicy().Normalize()
	p.FirstSegmentLength = 8
	p.MinSegmentLength = 4
	p.MaxSegmentLength = 60
	p.MaxWaitDuration = 150 * time.Millisecond
	now := time.Unix(1700000000, 0)
	text := "我是你的软件工程助手，能帮你编写调试和优化代码，还能管理任务。"

	// 注意：整段一次性喂入会先命中「强边界（。）优先」切在句末（既有设计，与本次改动无关）；
	// 这里比较的是流式喂入（逐字 / 固定 2、5 字 / LLM 常见短 delta）之间的一致性。
	base := collectDrafts(NewSegmenter(p, func() time.Time { return now }), splitRunes(text), now)
	for ci, chunks := range [][]string{
		splitFixed(text, 2),
		splitFixed(text, 5),
		{"我是你的软件工程", "助手，能帮你编写调试和优化代码，", "还能管理任务。"},
	} {
		got := collectDrafts(NewSegmenter(p, func() time.Time { return now }), chunks, now)
		if len(got) != len(base) {
			t.Fatalf("case %d: len=%d want %d\ngot=%+v\nbase=%+v", ci, len(got), len(base), got, base)
		}
		for i := range base {
			if got[i].SpeakText != base[i].SpeakText {
				t.Fatalf("case %d draft %d 不同: got=%q base=%q", ci, i, got[i].SpeakText, base[i].SpeakText)
			}
		}
	}
	if len(base) == 0 || base[0].SpeakText != "我是你的软件工程助手，" {
		t.Fatalf("首段应在逗号后切分，got=%+v", base)
	}
}

// 整句超过 maxLen 时先按 maxLen/弱边界切（「我是你的软件工程助手，|很高兴认识你。」），
// 不在 maxLen 处字中硬切；等不到弱边界才退回句末强边界整句提交（既有语义）。
// 整段一次性到达与流式到达必须产出相同分段（本机 mlx_audio TTS 段越小越早出声）。
func TestSegmenterLongSentenceCutsAtWeakBoundaryBeforeStrong(t *testing.T) {
	p := DefaultPolicy().Normalize()
	p.FirstSegmentLength = 8
	p.MinSegmentLength = 2
	p.MaxSegmentLength = 15
	p.MaxWaitDuration = 150 * time.Millisecond
	now := time.Unix(1700000000, 0)
	text := "你好！我是你的软件工程助手，很高兴认识你。"
	want := []string{"你好！", "我是你的软件工程助手，", "很高兴认识你。"}

	check := func(name string, chunks []string) {
		t.Helper()
		got := collectDrafts(NewSegmenter(p, func() time.Time { return now }), chunks, now)
		if len(got) != len(want) {
			t.Fatalf("%s: got %d drafts %+v, want %q", name, len(got), got, want)
		}
		for i := range want {
			if got[i].SpeakText != want[i] {
				t.Fatalf("%s: draft %d = %q, want %q", name, i, got[i].SpeakText, want[i])
			}
		}
	}
	check("whole", []string{text})
	check("runes", splitRunes(text))
	check("2", splitFixed(text, 2))
	check("5", splitFixed(text, 5))

	// 无弱边界且句末远在 maxLen+boundaryWaitSlack 之外：按 maxLen 硬切（不再整句提交）。
	// 整句提交会让一段 20+ 字的文本一次性进 TTS（本机 mlx 5s+ 才出声），也违反
	// AGENTS.md 的「到硬上限才按 maxLen 硬切」。流式与整段到达必须一致。
	sentence := "如果没有的话我们再看一下网络连接是否正常。"
	wantHard := []string{"如果没有的话我们", "再看一下网络连接是否正常。"}
	for name, chunks := range map[string][]string{
		"whole": {sentence}, "runes": splitRunes(sentence), "5": splitFixed(sentence, 5),
	} {
		got := collectDrafts(NewSegmenter(p, func() time.Time { return now }), chunks, now)
		if len(got) != len(wantHard) {
			t.Fatalf("%s: 无弱边界长句 = %+v, want %q", name, got, wantHard)
		}
		for i := range wantHard {
			if got[i].SpeakText != wantHard[i] {
				t.Fatalf("%s: draft %d = %q, want %q", name, i, got[i].SpeakText, wantHard[i])
			}
		}
	}
}

// 长句里逗号落在 maxLen 之外、句末很远时：整段一次性到达（LLM 一次给完整句）不得
// 吐出一个几十字的长段——分段必须与流式到达一致，且每段都受 maxLen+boundaryWaitSlack 约束。
func TestSegmenterLongUnpunctuatedSentenceDoesNotBlob(t *testing.T) {
	p := DefaultPolicy().Normalize()
	p.FirstSegmentLength = 8
	p.MinSegmentLength = 2
	p.MaxSegmentLength = 15
	p.MaxWaitDuration = 150 * time.Millisecond
	now := time.Unix(1700000000, 0)
	text := "好的，我先把今天的会议纪要整理出来，然后帮你把待办事项排个优先级，最后再检查一下明天的日程安排。"
	limit := p.MaxSegmentLength + boundaryWaitSlack
	for name, chunks := range map[string][]string{
		"whole": {text}, "runes": splitRunes(text), "3": splitFixed(text, 3),
	} {
		got := collectDrafts(NewSegmenter(p, func() time.Time { return now }), chunks, now)
		if len(got) == 0 {
			t.Fatalf("%s: no drafts", name)
		}
		if n := len([]rune(got[0].SpeakText)); n > p.FirstSegmentLength+boundaryWaitSlack {
			t.Fatalf("%s: first segment = %q (%d runes), want <= %d", name, got[0].SpeakText, n, p.FirstSegmentLength+boundaryWaitSlack)
		}
		for i, d := range got {
			if n := len([]rune(d.SpeakText)); n > limit {
				t.Fatalf("%s: segment %d = %q (%d runes), want <= %d", name, i, d.SpeakText, n, limit)
			}
		}
	}
}
