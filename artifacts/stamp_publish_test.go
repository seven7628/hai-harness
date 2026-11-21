package artifacts

// stamp_publish_test.go —— Design 发布路径的契约（D3-A Slice 1，实施计划 §3 / §9）。
//
// 断言的是**版本库层面的性质**（不是 stamping 内部实现，那些在 stamp_test.go）：
//   - 幂等比的是源码哈希：同一份源码重复发布不产生新版本（stamp 会改字节，比 VersionID 永远不等）；
//   - 只复用已有 nid 的发布是 snapshot（不是 stamp）：保留策略按 kind 分账，标签错了配额就错；
//   - 失败不落版本：注册表坏了就整次发布失败，磁盘上不多出一个版本目录；
//   - 注册表可以重建：删掉 nid.json 之后，下一次发布靠 Latest 的画板 blob 反推出同一批 id；
//   - 版本内的 nidmap 与 blob 里的 data-nid 一一对应（file:line:col 与 data-src 同口径）。

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

const (
	designEntry = "artifacts/demo/boards/home.html"
	designRoot  = "artifacts/demo"
)

// designPublishFiles 一份最小的 design 产物：入口页 + design.json + 一块画板 + 共用资源。
//
// 画板正文用参数化：文本变化不换 nid（指纹只含 tag/属性/结构路径），而新增元素会换。
// 这两个性质正是下面几条用例区分 stamp / snapshot 的依据。
func designPublishFiles(text, extra string) map[string][]byte {
	return map[string][]byte{
		"artifacts/demo/index.html":  []byte(`<!DOCTYPE html><html><body><div id="cover">cover</div></body></html>`),
		"artifacts/demo/design.json": []byte(`{"schema":1,"default_board":"home"}`),
		"artifacts/demo/boards/home.html": []byte(`<!DOCTYPE html>
<html><body>
<div class="hero"><h1>` + text + `</h1><p>static</p>` + extra + `</div>
</body></html>
`),
		"artifacts/demo/boards/assets/app.css": []byte("body{margin:0}"),
	}
}

// stampPublish 发布一次 design 产物（失败直接 Fatal）。
func stampPublish(t *testing.T, s *Store, files map[string][]byte) (Artifact, ArtifactVersion) {
	t.Helper()
	a, v, err := s.PublishStamped(PublishRequest{
		WSKey: "ws", Entry: designEntry, Type: TypeDesign, Files: files,
	}, StampPublishOptions{Root: designRoot})
	if err != nil {
		t.Fatalf("PublishStamped: %v", err)
	}
	return a, v
}

// TestPublishStampedIdempotentBySourceVersion 幂等判据是**源码**哈希（§3）。
//
// 这条是 Design 发布最容易写错的一条：stamp 之后 VersionID 描述的是"带 data-nid 的
// 字节"，拿它和磁盘源码比永远不相等 —— 每次存盘都会凭空多出一个版本。
func TestPublishStampedIdempotentBySourceVersion(t *testing.T) {
	s := newStore(t)
	files := designPublishFiles("Hello", "")
	a1, v1 := stampPublish(t, s, files)

	if v1.Kind != KindStamp {
		t.Fatalf("首次发布必须分配 nid（kind=stamp），得到 %q", v1.Kind)
	}
	if v1.Stamp == nil || v1.Stamp.Allocated == 0 {
		t.Fatalf("stamp 计数缺失: %+v", v1.Stamp)
	}
	if v1.SourceVersionID == "" || v1.SourceVersionID == v1.VersionID {
		t.Fatalf("源码哈希与版本哈希必须分开记（stamp 改了字节）: %+v", v1)
	}
	// blob 是 stamped 字节，源码（入参）一个字节都不该被改。
	blob, err := s.ReadVersionFile(a1.ID, v1.Version, designEntry)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Contains(blob, []byte(`data-nid="n_`)) {
		t.Fatalf("版本 blob 里没有 data-nid:\n%s", blob)
	}
	if !bytes.Equal(files[designEntry], designPublishFiles("Hello", "")[designEntry]) {
		t.Fatal("PublishStamped 改了调用方传进来的字节（源码必须保持原样）")
	}
	// 再发布同一份源码：一个字节都不写。
	a2, v2 := stampPublish(t, s, files)
	if v2.Version != v1.Version || a2.Latest != a1.Latest {
		t.Fatalf("同源码重复发布产生了新版本: v%d → v%d", v1.Version, v2.Version)
	}
	if got := s.versionsOnDisk(a1.ID); len(got) != 1 {
		t.Fatalf("版本目录多了: %v", got)
	}
	art, err := s.Get(a1.ID)
	if err != nil {
		t.Fatal(err)
	}
	if art.SourceVersionID != v1.SourceVersionID {
		t.Fatalf("Artifact.SourceVersionID = %q，want %q", art.SourceVersionID, v1.SourceVersionID)
	}
}

// TestPublishStampedReuseOnlyIsSnapshot 只复用已有 nid = snapshot（§2）。
//
// kind 不是装饰：保留策略按它分账（stamp 3 版 / snapshot 10 版）。把"改了一句文案"
// 记成 stamp，用户的十次改稿会被挤成三次。
func TestPublishStampedReuseOnlyIsSnapshot(t *testing.T) {
	s := newStore(t)
	a, v1 := stampPublish(t, s, designPublishFiles("Hello", ""))
	_, v2 := stampPublish(t, s, designPublishFiles("Hello v2", ""))

	if v2.Kind != KindSnapshot {
		t.Fatalf("只改文本不该分配新 nid（kind=%q，stamp=%+v）", v2.Kind, v2.Stamp)
	}
	if v2.Stamp == nil || v2.Stamp.Allocated != 0 || v2.Stamp.Reused == 0 {
		t.Fatalf("snapshot 也要留下复用计数（不然无从判断 stamp 有没有生效）: %+v", v2.Stamp)
	}
	m1, err := s.ReadNIDMap(a.ID, v1.Version)
	if err != nil || len(m1) == 0 {
		t.Fatalf("v%d 的 nidmap 缺失: %v（%d 条）", v1.Version, err, len(m1))
	}
	m2, err := s.ReadNIDMap(a.ID, v2.Version)
	if err != nil {
		t.Fatal(err)
	}
	if len(m1) != len(m2) {
		t.Fatalf("改文本换掉了 nid: v1=%d 条, v2=%d 条", len(m1), len(m2))
	}
	for nid := range m1 {
		if _, ok := m2[nid]; !ok {
			t.Fatalf("v2 里少了 nid %s（改文本不该换身份）", nid)
		}
	}
}

// TestPublishStampedFailureLeavesNoVersion 注册表坏了 → 发布失败，磁盘上不多一个版本。
func TestPublishStampedFailureLeavesNoVersion(t *testing.T) {
	s := newStore(t)
	id := NewArtifactID("ws", designEntry)
	if err := os.MkdirAll(filepath.Dir(s.NIDRegistryPath(id)), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(s.NIDRegistryPath(id), []byte("{not json"), 0o600); err != nil {
		t.Fatal(err)
	}
	_, _, err := s.PublishStamped(PublishRequest{
		WSKey: "ws", Entry: designEntry, Type: TypeDesign, Files: designPublishFiles("Hello", ""),
	}, StampPublishOptions{Root: designRoot})
	if err == nil {
		t.Fatal("损坏的注册表必须让发布失败（静默当空表会丢掉墓碑）")
	}
	if got := s.versionsOnDisk(id); len(got) != 0 {
		t.Fatalf("失败的发布留下了版本目录: %v", got)
	}
	if _, gerr := s.Get(id); !errors.Is(gerr, ErrArtifactNotFound) {
		t.Fatalf("失败的发布留下了产物记录: %v", gerr)
	}
}

// TestNIDRegistrySeedsFromLatestBoardBlobs 注册表丢了 → 从 Latest 的画板 blob 重建。
//
// 判据用"下一次发布是 snapshot 还是 stamp"：重建成功 ⇒ 所有 nid 都被复用 ⇒ snapshot；
// 重建失败 ⇒ 全部重新分配 ⇒ stamp，而且 id 全变（用户手里的引用集体失效）。
func TestNIDRegistrySeedsFromLatestBoardBlobs(t *testing.T) {
	s := newStore(t)
	a, v1 := stampPublish(t, s, designPublishFiles("Hello", ""))
	m1, err := s.ReadNIDMap(a.ID, v1.Version)
	if err != nil || len(m1) == 0 {
		t.Fatalf("v1 的 nidmap 缺失: %v", err)
	}
	if err := os.Remove(s.NIDRegistryPath(a.ID)); err != nil {
		t.Fatal(err)
	}
	_, v2 := stampPublish(t, s, designPublishFiles("Hello v2", ""))
	if v2.Kind != KindSnapshot {
		t.Fatalf("注册表没有从 Latest 重建（kind=%q, stamp=%+v）", v2.Kind, v2.Stamp)
	}
	m2, err := s.ReadNIDMap(a.ID, v2.Version)
	if err != nil {
		t.Fatal(err)
	}
	for nid := range m1 {
		if _, ok := m2[nid]; !ok {
			t.Fatalf("重建后 nid %s 变了（身份没保住）", nid)
		}
	}
	// 重建写回的注册表必须真的落盘：下一次（不删表）发布仍然是 snapshot。
	if _, statErr := os.Stat(s.NIDRegistryPath(a.ID)); statErr != nil {
		t.Fatalf("重建后注册表没有落盘: %v", statErr)
	}
	_, v3 := stampPublish(t, s, designPublishFiles("Hello v3", ""))
	if v3.Kind != KindSnapshot {
		t.Fatalf("重建后的注册表没被用上（kind=%q）", v3.Kind)
	}
}

// TestRetentionSplitsStampAndSnapshot 保留策略按 kind 分账（§17.5 保留表）。
//
// 交错发布是本用例的重点：只用"位置预算"实现会误删配额内的旧 snapshot。
func TestRetentionSplitsStampAndSnapshot(t *testing.T) {
	s := newStore(t, WithRetainedVersions(2), WithRetainedStamps(1))
	v1 := mustPublishDesign(t, s, designPublishFiles("v1", ""))                                             // stamp：全是新元素
	v2 := mustPublishDesign(t, s, designPublishFiles("v2", ""))                                             // snapshot：只改文本
	v3 := mustPublishDesign(t, s, designPublishFiles("v2", `<span class="a">a</span>`))                     // stamp：新元素
	v4 := mustPublishDesign(t, s, designPublishFiles("v2", `<span class="a">a</span><em class="b">b</em>`)) // stamp
	v5 := mustPublishDesign(t, s, designPublishFiles("v5", `<span class="a">a</span><em class="b">b</em>`)) // snapshot

	if v1.Kind != KindStamp || v2.Kind != KindSnapshot || v3.Kind != KindStamp || v4.Kind != KindStamp || v5.Kind != KindSnapshot {
		t.Fatalf("夹具前提不成立：kind = %q %q %q %q %q", v1.Kind, v2.Kind, v3.Kind, v4.Kind, v5.Kind)
	}
	s.runGC(5 * time.Second)
	left := s.versionsOnDisk(v1.ArtifactID)
	want := []int{2, 4, 5} // snapshot 留最近 2 版（v5,v2）+ stamp 留最近 1 版（v4）
	if len(left) != len(want) {
		t.Fatalf("保留策略留下 %v，want %v", left, want)
	}
	for i := range want {
		if left[i] != want[i] {
			t.Fatalf("保留策略留下 %v，want %v", left, want)
		}
	}
}

func mustPublishDesign(t *testing.T, s *Store, files map[string][]byte) ArtifactVersion {
	t.Helper()
	_, v := stampPublish(t, s, files)
	return v
}

// TestPublishStampedWritesNIDMapSidecar v<N>/nidmap.json 与 blob 里的 data-nid 一一对应。
func TestPublishStampedWritesNIDMapSidecar(t *testing.T) {
	s := newStore(t)
	a, v := stampPublish(t, s, designPublishFiles("Hello", ""))
	blob, err := s.ReadVersionFile(a.ID, v.Version, designEntry)
	if err != nil {
		t.Fatal(err)
	}
	m, err := s.ReadNIDMap(a.ID, v.Version)
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(string(blob), "\n")
	if len(m) == 0 {
		t.Fatalf("nidmap 是空的（blob 里有 %d 个 data-nid）", bytes.Count(blob, []byte("data-nid=")))
	}
	for nid, ref := range m {
		if ref.File != designEntry {
			t.Fatalf("nid %s 的 file = %q，want %q（必须是工作区相对路径）", nid, ref.File, designEntry)
		}
		if ref.Line < 1 || ref.Line > len(lines) {
			t.Fatalf("nid %s 的行号越界: %d（共 %d 行）", nid, ref.Line, len(lines))
		}
		if !strings.Contains(lines[ref.Line-1], `data-nid="`+nid+`"`) {
			t.Fatalf("nid %s 的 line=%d 指错了行:\n%s", nid, ref.Line, lines[ref.Line-1])
		}
		if ref.Col < 1 {
			t.Fatalf("nid %s 的列号非法: %d", nid, ref.Col)
		}
	}
	// 入口页（产物根下的 index.html）不是画板：不该出现在 nidmap 里。
	if len(m) != 3 { // div/h1/p
		t.Fatalf("nidmap 收了 %d 条，want 3（只有画板里的元素）: %+v", len(m), m)
	}
}

// TestPublishNonDesignUnchanged 非 Design 的发布路径必须与 Slice 0 之前逐字一致：
// 版本是 snapshot、没有 Stamp、SourceVersionID == VersionID、不写 nidmap/注册表。
func TestPublishNonDesignUnchanged(t *testing.T) {
	s := newStore(t)
	files := map[string][]byte{
		"artifacts/plain/index.html": []byte("<h1>hi</h1>"),
		"artifacts/plain/app.css":    []byte("body{}"),
	}
	a, v, err := s.Publish(PublishRequest{WSKey: "ws", Entry: "artifacts/plain/index.html", Files: files})
	if err != nil {
		t.Fatal(err)
	}
	if v.Kind != KindSnapshot || v.Stamp != nil {
		t.Fatalf("非 design 不该 stamp: %+v", v)
	}
	if v.SourceVersionID != v.VersionID {
		t.Fatalf("非 design 的两个哈希必须相等（stamp 没改字节）: %q vs %q", v.SourceVersionID, v.VersionID)
	}
	if _, err := os.Stat(s.NIDMapPath(a.ID, v.Version)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("非 design 不该写 nidmap: %v", err)
	}
	if _, err := os.Stat(s.NIDRegistryPath(a.ID)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("非 design 不该写注册表: %v", err)
	}
	// 幂等：与 Slice 0 之前同一判据（VersionID）。
	_, v2, err := s.Publish(PublishRequest{WSKey: "ws", Entry: "artifacts/plain/index.html", Files: files})
	if err != nil {
		t.Fatal(err)
	}
	if v2.Version != v.Version {
		t.Fatalf("非 design 的幂等短路失效: v%d → v%d", v.Version, v2.Version)
	}
}

// TestArtifactCarriesBoardsDerived Cache 派生缓存：meta 上带画板列表，类型换了就清。
func TestArtifactCarriesBoardsDerived(t *testing.T) {
	s := newStore(t)
	a, _ := stampPublish(t, s, designPublishFiles("Hello", ""))
	got, err := s.Get(a.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(got.Boards) != 1 || got.Boards[0].ID != "home" {
		t.Fatalf("Artifact.Boards = %+v，want [home]", got.Boards)
	}
	if got.Boards[0].Entry != designEntry {
		t.Fatalf("画板 Entry 必须是版本内路径: %+v", got.Boards[0])
	}
	// 同一份内容按 html 发布（类型换了）：画板缓存必须清掉，别留一份过期清单。
	if _, _, err := s.Publish(PublishRequest{
		WSKey: "ws", Entry: designEntry, Type: TypeHTML, Files: designPublishFiles("Hello", ""),
	}); err != nil {
		t.Fatal(err)
	}
	got, err = s.Get(a.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(got.Boards) != 0 {
		t.Fatalf("类型改成 html 之后仍带着画板清单: %+v", got.Boards)
	}
}

// TestPublishKeepsTypeWhenOmitted 没带 type 的重发布不能把 design 降级成 html。
//
// 降级的后果不是"标签变了"，而是闭包从"递归产物根"退回"入口目录"：下一次发布只收
// 入口目录，其他画板直接从新版本里消失（用户看到的是"别的页面 404"）。
func TestPublishKeepsTypeWhenOmitted(t *testing.T) {
	s := newStore(t)
	a1, _ := stampPublish(t, s, designPublishFiles("Hello", ""))
	if a1.Type != TypeDesign {
		t.Fatalf("夹具前提：首次发布的类型 = %q", a1.Type)
	}
	a2, v2, err := s.PublishCollected(PublishRequest{
		WSKey: "ws", Entry: designEntry, Files: designPublishFiles("Hello v2", ""),
	}, designRoot)
	if err != nil {
		t.Fatal(err)
	}
	if a2.Type != TypeDesign {
		t.Fatalf("没带 type 的重发布把类型改成了 %q", a2.Type)
	}
	if len(a2.Boards) != 1 || a2.Boards[0].ID != "home" {
		t.Fatalf("画板缓存丢了: %+v", a2.Boards)
	}
	if v2.Kind != KindSnapshot {
		t.Fatalf("只改文本应是 snapshot，得到 %q", v2.Kind)
	}
}

// TestPublishCollectedInfersExistingDesignType 调用方漏传 type 时不能把 design 降级。
//
// 回归场景：重发布一个已有 design 产物，命令/工具只带 entry + files。若这里先按
// 扩展名推断成 html，就会走 Publish（非 stamp）分支 —— 闭包虽然是递归的，但新版本
// 没有 data-nid，画板上的元素身份全部断掉。
func TestPublishCollectedInfersExistingDesignType(t *testing.T) {
	s := newStore(t)
	files := designPublishFiles("v1", "")
	a, v1 := stampPublish(t, s, files)
	if a.Type != TypeDesign {
		t.Fatalf("夹具类型 = %q，want design", a.Type)
	}
	files2 := designPublishFiles("v2", "")
	a2, v2, err := s.PublishCollected(PublishRequest{
		WSKey: "ws", Entry: designEntry, Files: files2,
	}, designRoot)
	if err != nil {
		t.Fatalf("PublishCollected: %v", err)
	}
	if a2.Type != TypeDesign {
		t.Fatalf("漏传 type 的重发布把类型降成了 %q", a2.Type)
	}
	if v2.Version != v1.Version+1 {
		t.Fatalf("应产生新版本 v%d，实际 v%d", v1.Version+1, v2.Version)
	}
	if v2.Stamp == nil {
		t.Fatalf("design 重发布必须走 stamping（Stamp 为空）: %+v", v2)
	}
	if v2.SourceVersionID == "" {
		t.Fatalf("design 版本缺 SourceVersionID: %+v", v2)
	}
}

// TestRetentionKeepsLatestWithZeroStampQuota 最新一版永不回收（即使配额是 0）。
func TestRetentionKeepsLatestWithZeroStampQuota(t *testing.T) {
	s := newStore(t, WithRetainedVersions(1), WithRetainedStamps(0))
	a, v := stampPublish(t, s, designPublishFiles("only", ""))
	s.runGC(5 * time.Second)
	if _, err := s.ReadVersionFile(a.ID, v.Version, designEntry); err != nil {
		t.Fatalf("最新一版被 GC 删掉了: %v", err)
	}
	if got := s.versionsOnDisk(a.ID); len(got) != 1 || got[0] != v.Version {
		t.Fatalf("保留结果 = %v，want [%d]", got, v.Version)
	}
}
