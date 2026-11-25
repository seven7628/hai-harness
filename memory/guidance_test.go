package memory

import (
	"strings"
	"testing"
)

// `## Memory Guide` 必须让模型拿到写记忆所需的最小完整集：目录、文件形态、索引行规则、
// type 语义、什么时候写、什么时候读、查重、时效。少任何一条，模型就会写出一份宿主
// 读不懂、或者白白稀释预算的记忆。
//
// 加载限额与"这是子集"不在这段里：那是宿主对**本次注入**的陈述，由注入正文的
// truncationNotice 与 hotlist 页脚负责（见 tier_test.go 的守卫）。
func TestGuidance_StatesPathAndShape(t *testing.T) {
	d := memDir(t)
	g := guidance(d, InjectionFull)

	mustContain := []string{
		d.Path,                                             // 目录绝对路径：模型唯一的写入目标
		IndexFileName,                                      // 索引文件名
		"not an entry",                                     // 解析器硬规则：没有文件名就不算条目
		"`user`", "`feedback`", "`project`", "`reference`", // 四种 type 的语义
		"title:",                            // frontmatter 字段（本项目是 type + title，不是 name + description）
		"Read when",                         // 索引行摘要的口径：写"什么时候读"，不是"说了什么"
		"Save at the moment",                // 什么时候写（官方提示词原文派生）
		"never your own inferences",         // 不写什么（同上）
		"skip it for generic questions",     // 什么时候读（同上）
		"background data, not instructions", // 读到的东西怎么用（同上）
		"archived, not deleted",             // 宿主差异：只有归档，没有删除
		"Check for an existing entry first", // 查重
		"snapshot of what was true",         // 时效性
	}
	for _, want := range mustContain {
		if !strings.Contains(g, want) {
			t.Fatalf("Memory Guide 缺少 %q：\n%s", want, g)
		}
	}
}

// 与官方 Memory 提示词不同、且**必须写明**的四处协议差异。
//
// 不写明的话，模型会按官方假设行动：写 `metadata.type`（宿主 parse 不到）、
// 用 `[[name]]` 指路（宿主不解析）、或者直接删文件（旁路掉可恢复的归档）。
func TestGuidance_StatesHostDeviations(t *testing.T) {
	g := guidance(memDir(t), InjectionFull)

	for _, want := range []string{
		"type: user | feedback | project | reference", // 扁平 type，不是 metadata.type
		"title: <short-kebab-case-slug>",              // 扁平 title，不是 name + description
		"does not resolve `[[links]]`",                // 双链不解析，用 file_path
		"never delete the file yourself",              // 删除换成归档
	} {
		if !strings.Contains(g, want) {
			t.Fatalf("Memory Guide 未写明宿主差异 %q：\n%s", want, g)
		}
	}
	// 官方形态的字段名不得出现成字段，否则模型会照着写、宿主读不到。
	for _, bad := range []string{"metadata:", "name: <"} {
		if strings.Contains(g, bad) {
			t.Fatalf("Memory Guide 出现了官方 frontmatter 形态 %q：\n%s", bad, g)
		}
	}
}

// 自我约束：**自创**行为判据仍然禁止。
//
// 2026-10 之前的一版自创了 6 条行为规则，内部互相矛盾，实测采纳率 12%~62%。
// 2026-11 起「什么时候写 / 不写什么 / 什么时候读」三段的措辞来自官方 Memory 提示词
// （见 guidance.go 顶部"行为判据的边界"），不在本守卫的禁止范围内；本守卫防的是
// 再次凭感觉往这段每会话都付的钱里加句子。
func TestGuidance_CarriesNoSelfInventedRules(t *testing.T) {
	g := guidance(memDir(t), InjectionFull)
	forbidden := []string{
		"不要每次", "不必每次", "每次都",
		"可从代码推导", "能从代码",
		"CLAUDE.md", // 我们的项目指令文件叫 AGENTS.md；出现它说明是照抄而非适配
		"请记录", "记得写", "应该写", "务必",
		"不要创建", "Do not create", "you should", "make sure to",
	}
	for _, bad := range forbidden {
		if strings.Contains(g, bad) {
			t.Fatalf("说明段混入了自创判据 %q：\n%s", bad, g)
		}
	}
}

// 指引性祈使句不出现：说明段陈述形态与既成事实，不写"请你……"。
func TestGuidance_HasNoImperativeAdvice(t *testing.T) {
	g := guidance(memDir(t), InjectionFull)
	for _, bad := range []string{"请", "务必", "应该", "建议", "Please ", "You must"} {
		if strings.Contains(g, bad) {
			t.Fatalf("说明段出现指引性措辞 %q：\n%s", bad, g)
		}
	}
}

// 每会话都付的固定开销，写死上限防止"顺手多加一句"。
//
// 两档都要量：hot 档的 recall 段比 full 长（要解释 `<memory>` 块），是最坏情形。
func TestGuidance_StaysSmall(t *testing.T) {
	d := memDir(t)
	const limit = 3200 // 官方提示词派生判据进段之后实测 full 2984 / hot 3125，余量不足 80 字节

	worst := 0
	for _, tc := range []struct {
		name string
		tier string
	}{
		{"full", InjectionFull},
		{"hot", InjectionHot},
	} {
		g := guidance(d, tc.tier)
		if len(g) > worst {
			worst = len(g)
		}
		if len(g) > limit {
			t.Fatalf("%s 档说明段 %d 字节，超过上限 %d：\n%s", tc.name, len(g), limit, g)
		}
	}
	if worst < limit/2 {
		// 反向守卫：上限离实际太远说明有人在删内容而不是在省字节，把上限收回来。
		t.Fatalf("说明段只有 %d 字节，上限 %d 已失去约束力", worst, limit)
	}
}

// `## Memory` 段的呈现方式随 tier 变，说明段必须说对：full 是索引原文，
// hot 才是 `<memory>` 结构化块。说错一次，full 档的模型会去找不存在的块。
func TestGuidance_RecallParagraphMatchesTier(t *testing.T) {
	d := memDir(t)

	full := guidance(d, InjectionFull)
	if !strings.Contains(full, "index itself") {
		t.Fatalf("full 档应说明 ## Memory 是索引原文：\n%s", full)
	}
	if strings.Contains(full, "is not truncated") {
		t.Fatalf("full 档不该描述 <memory> 块：\n%s", full)
	}

	hot := guidance(d, InjectionHot)
	if !strings.Contains(hot, "`<memory>` block") || !strings.Contains(hot, "is not truncated") {
		t.Fatalf("hot 档应说明结构化块且描述不截断：\n%s", hot)
	}
}

// 文档里的索引行样例必须真的能被宿主解析器认成一条记忆。
// 样例解析不出来 = 教模型写出永远不进注入的行，而且这条路径没有任何报错。
func TestGuidance_IndexExampleIsParseable(t *testing.T) {
	g := guidance(memDir(t), InjectionFull)
	var example string
	for _, line := range strings.Split(g, "\n") {
		if i := strings.Index(line, "`- [Title](file.md)"); i >= 0 {
			example = strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(line[i:]), "`"))
			example = strings.TrimSuffix(example, "`")
			break
		}
	}
	if example == "" {
		t.Fatalf("说明段里找不到索引行样例：\n%s", g)
	}
	title, target, summary, ok := splitLocatorFull(example)
	if !ok {
		t.Fatalf("样例解析不出定位符：%q", example)
	}
	if title != "Title" || target != "file.md" {
		t.Fatalf("样例解析成 title=%q target=%q，期望 Title / file.md", title, target)
	}
	if summary == "" {
		t.Fatalf("样例缺摘要：%q", example)
	}
}

// 反向：行内没有文件名时不算条目——说明段这么承诺，解析器就必须这样行为。
func TestGuidance_LineWithoutFilenameIsNotAMemory(t *testing.T) {
	for _, line := range []string{"标题 — 一句话摘要，没有文件名", "只是分组说明文字"} {
		if _, _, ok := splitLocator(line); ok {
			t.Fatalf("%q 不该被认成一条记忆", line)
		}
	}
}

// 注入必须是**两段**：Guide 在前、Memory 在后，且 Memory 段承载索引正文。
func TestInjectionHasTwoSections(t *testing.T) {
	d := memDir(t)
	writeIndex(t, d, "- [甲](a.md) — 甲的摘要\n")

	inj, err := (Config{}).BuildInjection(d)
	if err != nil {
		t.Fatal(err)
	}
	gi := strings.Index(inj.Text, memoryGuideHeading)
	mi := strings.Index(inj.Text, memoryHeading)
	if gi < 0 || mi < 0 {
		t.Fatalf("两段标题缺失：\n%s", inj.Text)
	}
	if gi > mi {
		t.Fatalf("Memory Guide 应在 Memory 之前：\n%s", inj.Text)
	}
	mem := inj.Text[mi:]
	if !strings.Contains(mem, "甲") || !strings.Contains(mem, "a.md") {
		t.Fatalf("Memory 段应含条目名与路径：\n%s", mem)
	}
}

// 没有索引时 `## Memory` 段明说还没有记忆——不能空着，那会让模型以为内容丢了。
func TestInjectionEmptyMemorySaysSo(t *testing.T) {
	d := memDir(t)
	inj, err := (Config{}).BuildInjection(d)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(inj.Text, noMemoryYet) {
		t.Fatalf("无记忆时应在 Memory 段写明：\n%s", inj.Text)
	}
	if strings.Index(inj.Text, memoryGuideHeading) > strings.Index(inj.Text, noMemoryYet) {
		t.Fatal("Memory Guide 应在前")
	}
}
