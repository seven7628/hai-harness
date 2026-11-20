package agents

// 产出采集器（agents/artifacts.go）的单元测试。
//
// 为什么现在才补（Artifacts V2 §20.1 / §20.4）：`artifacts.go` 是 AgentEnd.Artifacts
// 的**唯一**组装点，而 M2–M6 全都要改这个文件（子 agent 继承、噪声打标、快照 diff 兜底），
// 改造前它**零测试** —— 任何一条改动都无法判定是"改好了"还是"改坏了"。
//
// 本文件钉住四条既有语义（改动前先读，任何一条被打破都是回归）：
//   - mergeArtifactDeltas：与输入顺序无关；append 的 size/lines/sha=0 不覆盖已知值；
//     created 单调（先 create 后 edit 仍是 created）；
//   - collect：噪声路径被过滤且**不影响**其余条目的取值（与手工 merge+filter 逐字相等）；
//     > maxArtifacts 截断并置 truncated；
//   - 相对路径在 collect 里原样透传（工作区外才保留绝对）—— 这是 M0 相对化之后
//     采集器必须保持的行为：工具侧已经给出「工作区根相对」，采集器不得再猜锚点。

import (
	"fmt"
	"testing"

	"github.com/seven7628/hai-harness/core"
)

// delta 构造一条累积项（字段多，直接 struct 字面量在表里太难读）。
func delta(path string, created bool, added, removed int, size, lines int64, sha string) artifactDelta {
	return artifactDelta{
		path: path, created: created, added: added, removed: removed,
		size: size, lines: lines, sha256: sha,
	}
}

// deltaByPath 把合并结果按路径索引（合并只保证"同路径一条"，顺序是首次出现序）。
func deltaByPath(in []artifactDelta) map[string]artifactDelta {
	m := make(map[string]artifactDelta, len(in))
	for _, d := range in {
		m[d.path] = d
	}
	return m
}

// TestMergeArtifactDeltasOrderIndependent 合并结果与输入顺序无关。
//
// 顺序无关的可交换维度 = added/removed/created；size/lines/sha 是"最后一次"，本身
// **不**可交换。所以夹具里每个路径最多只让**一条** delta 带 size/lines/sha 非零，
// 否则"最后一次"在两种顺序下取值不同是设计如此（见 mergeArtifactDeltas 的注释），
// 断言会变成对错误契约的锁定。
func TestMergeArtifactDeltasOrderIndependent(t *testing.T) {
	a := "sub/a.txt"
	b := "other/a.txt"
	base := []artifactDelta{
		delta(a, true, 2, 1, 10, 2, "aa"), // 同一文件的第一次写（带落盘事实）
		delta(a, false, 3, 0, 0, 0, ""),   // 后续 append：size/lines/sha 留空
		delta(b, false, 1, 0, 5, 1, "bb"),
	}

	want := deltaByPath(mergeArtifactDeltas(base))
	if got := want[a]; got.added != 5 || got.removed != 1 || !got.created || got.size != 10 || got.lines != 2 || got.sha256 != "aa" {
		t.Fatalf("同路径合并结果不对（+%d -%d created=%v size=%d lines=%d sha=%q）：%+v",
			got.added, got.removed, got.created, got.size, got.lines, got.sha256, got)
	}

	// 几种排列：逆序、轮转——合并后每个路径的取值必须逐字相同。
	orders := [][]int{
		{2, 1, 0},
		{1, 2, 0},
		{2, 0, 1},
	}
	for _, order := range orders {
		perm := make([]artifactDelta, 0, len(base))
		for _, i := range order {
			perm = append(perm, base[i])
		}
		got := deltaByPath(mergeArtifactDeltas(perm))
		if len(got) != len(want) {
			t.Fatalf("顺序 %v：合并后 %d 条，want %d 条", order, len(got), len(want))
		}
		for p, w := range want {
			if got[p] != w {
				t.Fatalf("顺序 %v：%s 的合并结果不同\n got=%+v\nwant=%+v", order, p, got[p], w)
			}
		}
	}
}

// TestMergeArtifactDeltasAppendZeroKeepsKnown append 的 size=0/lines=0/sha="" 不得
// 覆盖已得到的精确值。
//
// 动机（tools/builtin writeFileTool.Call）：对**既有**文件的 append 只持有增量 ⇒
// size/lines 留空、指纹是增量指纹。若 0 当真值写进去，「先覆盖写、后 append」会把
// 卡片上的体积/行数抹成空 —— 用户看到"0 字节的产物"。
func TestMergeArtifactDeltasAppendZeroKeepsKnown(t *testing.T) {
	known := delta("a.txt", false, 1, 0, 100, 7, "hash")
	apnd := delta("a.txt", false, 2, 0, 0, 0, "")

	for name, acc := range map[string][]artifactDelta{
		"已知在前":      {known, apnd},
		"append 在前": {apnd, known},
	} {
		m := mergeArtifactDeltas(acc)
		if len(m) != 1 {
			t.Fatalf("%s：同路径应合并成 1 条，got %d", name, len(m))
		}
		if m[0].size != 100 || m[0].lines != 7 || m[0].sha256 != "hash" {
			t.Fatalf("%s：size/lines/sha 被 append 的空值覆盖了：%+v", name, m[0])
		}
		if m[0].added != 3 {
			t.Fatalf("%s：added 应累加（1+2=3），got %d", name, m[0].added)
		}
	}
}

// TestMergeArtifactDeltasCreatedMonotonic created 单调：本轮创建过就是 created，
// 后续 edit 不会把它改回 modified（否则「新建」徽标会在第二次编辑后消失）。
func TestMergeArtifactDeltasCreatedMonotonic(t *testing.T) {
	create := delta("a.txt", true, 3, 0, 12, 3, "h1")
	edit := delta("a.txt", false, 1, 1, 12, 3, "h2")

	for name, acc := range map[string][]artifactDelta{
		"create→edit": {create, edit},
		"edit→create": {edit, create},
	} {
		m := mergeArtifactDeltas(acc)
		if len(m) != 1 || !m[0].created {
			t.Fatalf("%s：created 应保持 true：%+v", name, m)
		}
	}
}

// TestCollectNoiseFilterMatchesManualPipeline collect 的噪声过滤 = merge→filter 的结果：
//   - 噪声条目一条都不出现；
//   - 带噪声的输入与**去掉噪声后的输入**产出**逐字相等**的 items（噪声不影响其它条目
//     的取值/顺序/截断）；
//   - 隐藏文件与工具自身的原子写临时文件同样被过滤。
func TestCollectNoiseFilterMatchesManualPipeline(t *testing.T) {
	clean := []artifactDelta{
		delta("sub/a.txt", false, 2, 1, 10, 2, "aa"),
		delta("sub/a.txt", false, 3, 0, 0, 0, ""),
		delta("other/b.md", true, 1, 0, 5, 1, "bb"),
	}
	noise := []artifactDelta{
		delta("node_modules/pkg/index.js", false, 9, 0, 99, 9, "n1"),
		delta("dist/bundle.js", false, 9, 0, 99, 9, "n2"),
		delta("sub/x.tmp", false, 9, 0, 99, 9, "n3"),
		delta("sub/.atomic-123", false, 9, 0, 99, 9, "n4"),
		delta(".env", false, 9, 0, 99, 9, "n5"),
		delta(".git/config", false, 9, 0, 99, 9, "n6"),
	}

	withNoise, _ := (&artifactCollector{root: t.TempDir(), acc: append(append([]artifactDelta(nil), clean...), noise...)}).collect()
	withoutNoise, _ := (&artifactCollector{root: t.TempDir(), acc: clean}).collect()

	if len(withNoise) != len(withoutNoise) {
		t.Fatalf("带噪声的输入产出 %d 条，去掉噪声后 %d 条（噪声没被完整过滤）",
			len(withNoise), len(withoutNoise))
	}
	for i := range withNoise {
		if withNoise[i] != withoutNoise[i] {
			t.Fatalf("第 %d 条不一致（噪声影响了取值/顺序）\n with=%+v\n  without=%+v",
				i, withNoise[i], withoutNoise[i])
		}
	}

	// 直接按 filterNoiseArtifacts 的口径再核一次，并把期望条目写成硬事实。
	want := filterNoiseArtifacts(mergeArtifactDeltas(append(append([]artifactDelta(nil), clean...), noise...)))
	if len(want) != 2 {
		t.Fatalf("merge→filter 后应剩 2 条，got %d：%+v", len(want), want)
	}
	// created 优先排序 ⇒ other/b.md 在前，sub/a.txt 在后；路径是相对路径原样（M0 后工具侧
	// 已给出「工作区根相对」，采集器不得再相对化一次一个绝对路径）。
	if withNoise[0].Path != "other/b.md" || withNoise[0].Kind != core.ArtifactKindCreated {
		t.Fatalf("created 应排在首位且路径为相对路径：%+v", withNoise[0])
	}
	if withNoise[1].Path != "sub/a.txt" || withNoise[1].Kind != core.ArtifactKindModified {
		t.Fatalf("第二条应是合并后的 sub/a.txt（modified）：%+v", withNoise[1])
	}
	if withNoise[1].Added != 5 || withNoise[1].Removed != 1 || withNoise[1].Size != 10 || withNoise[1].Lines != 2 || withNoise[1].SHA256 != "aa" {
		t.Fatalf("合并后的条目取值不对：%+v", withNoise[1])
	}
	if withNoise[1].Name != "a.txt" {
		t.Fatalf("Name 应为 basename，got %q", withNoise[1].Name)
	}
}

// TestCollectTruncatesBeyondMax > maxArtifacts 条 ⇒ 截断到上限并置 truncated。
// 同时钉住"created 优先"：截断发生在排序**之后**，所以新建的文件不会被挤出清单。
func TestCollectTruncatesBeyondMax(t *testing.T) {
	const extra = 5
	acc := make([]artifactDelta, 0, maxArtifacts+extra)
	// 第一条是 modified，最后一条是 created：若排序/截断顺序错了，created 会被切掉。
	for i := 0; i < maxArtifacts+extra-1; i++ {
		acc = append(acc, delta(fmt.Sprintf("f%02d.txt", i), false, 1, 0, 1, 1, fmt.Sprintf("h%02d", i)))
	}
	acc = append(acc, delta("zz-created.txt", true, 1, 0, 1, 1, "hc"))

	items, truncated := (&artifactCollector{root: t.TempDir(), acc: acc}).collect()
	if !truncated {
		t.Fatalf("超过上限（%d 条）必须置 truncated", len(acc))
	}
	if len(items) != maxArtifacts {
		t.Fatalf("截断后应剩 %d 条，got %d", maxArtifacts, len(items))
	}
	if items[0].Path != "zz-created.txt" || items[0].Kind != core.ArtifactKindCreated {
		t.Fatalf("created 应排在首位（截断在排序之后）：%+v", items[0])
	}
	seen := make(map[string]bool, len(items))
	for _, it := range items {
		if seen[it.Path] {
			t.Fatalf("截断后出现重复条目：%q", it.Path)
		}
		seen[it.Path] = true
	}
}

// TestCollectEmptyAndNil 空采集器 / nil 采集器 → 无产出、不 truncated（AgentEnd 不带字段）。
// 调用方（agent_loop）在失败/中断路径上也会调 collect，这里钉住 nil 安全。
func TestCollectEmptyAndNil(t *testing.T) {
	var nilCollector *artifactCollector
	if items, truncated := nilCollector.collect(); items != nil || truncated {
		t.Fatalf("nil 采集器应返回 (nil,false)，got (%v,%v)", items, truncated)
	}
	empty := newArtifactCollector(t.TempDir())
	if items, truncated := empty.collect(); items != nil || truncated {
		t.Fatalf("空采集器应返回 (nil,false)，got (%v,%v)", items, truncated)
	}
	// 只有噪声 ⇒ 过滤后为空 ⇒ 同样返回 nil（不报一个 0 条目的卡片）。
	noisy := &artifactCollector{root: t.TempDir(), acc: []artifactDelta{delta("node_modules/a.js", false, 1, 0, 1, 1, "n")}}
	if items, truncated := noisy.collect(); items != nil || truncated {
		t.Fatalf("只剩噪声时应返回 (nil,false)，got (%v,%v)", items, truncated)
	}
}
