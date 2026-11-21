package artifacts

// store_gc_test.go GC 的两条数据安全护栏（审计 P0-A / P0-B）。
//
// 这两个缺陷的共同点是"GC 看到的世界与真实引用集不一致"，而且**都不是崩溃/报错**，
// 而是"某天打开一个旧版本变成 VERSION_CORRUPT / VERSION_GONE"。所以每个用例都必须
// 断言到"字节还能读出来"这一层，只断言目录存在是不够的。
//
// 两个缺陷各自的窗口：
//   - P0-A：blob 先落、manifest 后落。GC 在两步之间扫过这个 id，就会把一次**成功**
//     发布的内容当孤儿删掉。用例通过"手工复现 Publish 的前两步"来精确构造这个中间态
//     （生产代码里没有、也不需要测试专用分支），再用并发压测把真实路径跑一遍。
//   - P0-B：pin 只活在内存里。用例必须**关掉重开**同一个 root 才能测出"重启后 pin 失效"
//     —— 不重启的话，纯内存 map 也能通过测试。

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"
)

// ——————————————————— P0-A：mark/sweep 与 publish 写序之间的窗口 ———————————————————

// Publish 的写序是 blob → manifest。两步之间磁盘上没有任何引用关系：
// 这个 blob 既不在标记集里，mtime 又早于本轮 pass 的开始时刻 —— 旧的 mtime 护栏
// 拦不住它，一轮 GC 就会把一次**成功**发布的内容删掉，那个版本永久 VERSION_CORRUPT。
//
// 这里手工走 Publish 的前两步（beginWrite + writeBlob），精确停在这个中间态，
// 而不是靠 sleep 去撞窗口（撞不准就变成假绿）。
func TestGCKeepsBlobOfInFlightPublish(t *testing.T) {
	s := newStore(t)
	entry := "artifacts/late/index.html"
	a, _ := publish(t, s, "ws", entry, map[string]string{entry: "v1"})

	body := []byte("v2-published-but-manifest-not-yet-written")
	h := hashBytes(body)

	// ① 在途写登记（Publish 的第一件事）② 写 blob（第二件事）。
	// 此后的 GC 必须把这次发布当成"引用集还没定"，而不是"这个 blob 没人要"。
	end := s.beginWrite(a.ID)
	if err := s.writeBlob(h, body); err != nil {
		t.Fatalf("writeBlob: %v", err)
	}

	// 一整轮 GC（剪枝 + 标记 + 清扫），预算放大到能跑完。
	s.runGC(5 * time.Second)

	if _, err := os.Stat(s.blobPath(h)); err != nil {
		t.Fatalf("在途发布的 blob 被 GC 当孤儿删了（版本会永久 VERSION_CORRUPT）: %v", err)
	}

	// ③ 补完 manifest：这个"迟到"的版本必须一切正常。
	end()
	mv := ArtifactVersion{
		ArtifactID: a.ID,
		Version:    2,
		Entry:      entry,
		Files:      map[string]string{entry: h},
		Kind:       KindSnapshot,
		CreatedAt:  time.Now().UTC(),
	}
	mv.VersionID = VersionID(mv.Files)
	if err := s.writeManifest(mv); err != nil {
		t.Fatalf("writeManifest: %v", err)
	}
	if _, err := s.ReadManifest(a.ID, 2); err != nil {
		t.Fatalf("写序被 GC 打断的版本读不出来: %v", err)
	}
	got, err := s.ReadVersionFile(a.ID, 2, entry)
	if err != nil {
		t.Fatalf("ReadVersionFile v2: %v", err)
	}
	if string(got) != string(body) {
		t.Fatalf("v2 内容 = %q, want %q", got, body)
	}

	// 登记退掉之后，下一轮 GC 必须恢复清扫能力（不能因为一次在途写就永久停摆）。
	s.runGC(5 * time.Second)
	if _, err := s.ReadManifest(a.ID, 2); err != nil {
		t.Fatalf("退掉在途写之后 v2 反而不见了: %v", err)
	}
	if n := countBlobs(t, s.root); n < 2 {
		t.Fatalf("blob 数 = %d, want >= 2（v1 + v2 的内容都还在）", n)
	}
}

// 内容寻址去重下的同一个窗口：blob 是**跨 id 共享**的，新版本可以引用一个
// "看起来没人要"的旧 blob（writeBlob 见到同 hash 直接跳过写入，不产生新 mtime）。
//
// 所以 sweep 不能只靠 mtime：那个 blob 很旧，但它下一秒就会被一个新 manifest 引用。
// 必须靠"本轮期间参考集动过（epoch 变了）⇒ 整轮放弃清扫"来兜。
func TestGCKeepsBlobReferencedByNewVersionDuringPass(t *testing.T) {
	s := newStore(t, WithRetainedVersions(1))
	entryA := "artifacts/a/index.html"
	a, _ := publish(t, s, "ws", entryA, map[string]string{entryA: "shared-bytes"})
	shared := hashBytes([]byte("shared-bytes"))

	// 同一个 id 再发一版：v1 超出保留策略（retain=1），下一轮 GC 会把它剪掉，
	// 于是 shared 这个 blob 在磁盘上就成了"孤儿"。
	publish(t, s, "ws", entryA, map[string]string{entryA: "second-bytes"})

	// 只跑到"剪枝 + 标记"（此时 shared 已经不被任何 manifest 引用，不在标记集里）。
	p := startGCPass(t, s)
	if _, ok := p.mark[shared]; ok {
		t.Fatalf("前提不成立：shared 仍在标记集里（v1 没被剪掉？）")
	}
	if _, err := os.Stat(s.blobPath(shared)); err != nil {
		t.Fatalf("前提不成立：shared 还没被回收就应该还在: %v", err)
	}

	// mark 之后，另一个 id 才引用同一个 blob（去重：blob 已存在，mtime 不变）。
	entryB := "artifacts/b/index.html"
	b, _ := publish(t, s, "ws", entryB, map[string]string{entryB: "shared-bytes"})

	// 清扫：shared 不在标记集、mtime 也早于本轮开始 —— 只有"参考集动过"这道闸能拦住。
	if done := s.sweepStep(p, time.Now().Add(5*time.Second)); !done {
		t.Fatal("sweep 阶段没有跑完")
	}
	if _, err := os.Stat(s.blobPath(shared)); err != nil {
		t.Fatalf("被新版本引用的共享 blob 被删了: %v", err)
	}
	got, err := s.ReadVersionFile(b.ID, 1, entryB)
	if err != nil {
		t.Fatalf("新版本读不出来（blob 被另一条 GC 路径删了？）: %v", err)
	}
	if string(got) != "shared-bytes" {
		t.Fatalf("内容 = %q, want shared-bytes", got)
	}
	if _, err := s.ReadVersionFile(a.ID, 2, entryA); err != nil {
		t.Fatalf("被剪枝之外的版本反而不见了: %v", err)
	}
}

// 真实路径的并发压测：一边 publish，一边不停跑 GC，结束后**每一个**已提交版本的
// 每一个文件都必须还能读出来。这是 P0-A 的端到端版本（不构造中间态，只反复撞）。
func TestGCConcurrentPublishNeverCorrupts(t *testing.T) {
	s := newStore(t, WithRetainedVersions(10000))
	entry := "artifacts/race/index.html"
	const rounds = 40

	var (
		wg   sync.WaitGroup
		stop = make(chan struct{})
	)
	wg.Add(1)
	go func() {
		defer wg.Done()
		for {
			select {
			case <-stop:
				return
			default:
				s.runGC(5 * time.Millisecond)
				time.Sleep(time.Millisecond)
			}
		}
	}()

	var id ArtifactID
	for i := 1; i <= rounds; i++ {
		files := map[string]string{
			entry:                 fmt.Sprintf("body-%d", i),
			"artifacts/race/a.js": "shared-js", // 跨版本共享，去重路径
		}
		a, _ := publish(t, s, "ws", entry, files)
		id = a.ID
	}
	close(stop)
	wg.Wait()
	s.runGC(5 * time.Second)

	if n := len(s.versionsOnDisk(id)); n != rounds {
		t.Fatalf("版本数 = %d, want %d（保留策略放大到 10000，不该被剪）", n, rounds)
	}
	for v := 1; v <= rounds; v++ {
		// ReadManifest 会 stat 该版本的全部 blob：少一个就是 VERSION_CORRUPT。
		if _, err := s.ReadManifest(id, v); err != nil {
			t.Fatalf("v%d 被并发的 GC 弄坏了: %v", v, err)
		}
		if _, err := s.ReadVersionFile(id, v, entry); err != nil {
			t.Fatalf("v%d 的文件读不出来: %v", v, err)
		}
	}
}

// ——————————————————— P0-B：pin 必须跨重启生效 ———————————————————

// 旧实现把 pin 放在内存 map 里：`SetVersionReferenced` 从来没有调用方，而且即使调了，
// 重启就丢 —— "固定这个版本"会变成"固定到下次开机"。
//
// 这个用例必须真的关掉再 Open 同一个 root：不重启的话，内存实现也能全绿。
func TestPinnedVersionSurvivesRestartAndPrune(t *testing.T) {
	root := filepath.Join(t.TempDir(), ".artifacts")
	open := func() *Store {
		t.Helper()
		s, err := Open(root, WithGCInterval(0))
		if err != nil {
			t.Fatalf("Open(%s): %v", root, err)
		}
		t.Cleanup(func() { _ = s.Close() })
		return s
	}
	entry := "artifacts/pinned/index.html"
	files := map[string]string{entry: "pinned-v1"}

	s := open()
	a, _ := publish(t, s, "ws", entry, files)
	s.SetVersionReferenced(a.ID, 1, true) // 用户固定了 v1
	if !s.versionPinned(a.ID, 1) {
		t.Fatal("pin 没有落盘（重启后必失效）")
	}
	// pin 一个不存在的版本不能在 `<id>/` 下凭空造目录。
	s.SetVersionReferenced(a.ID, 99, true)
	if _, err := os.Stat(s.versionDir(a.ID, 99)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("pin 不存在的版本造出了脏目录: %v", err)
	}
	if err := s.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}

	// ——— 重启 ———
	s2 := open()
	if !s2.versionPinned(a.ID, 1) {
		t.Fatal("重启后 pin 丢了（pin 的语义是跨会话的）")
	}

	// 再发 11 版：默认保留 10 版，没有 pin 的话 v1 与它的 blob 会在这里被回收。
	for i := 2; i <= 12; i++ {
		files[entry] = fmt.Sprintf("v%d", i)
		publish(t, s2, "ws", entry, files)
	}
	s2.runGC(5 * time.Second)

	if !hasVersion(s2.versionsOnDisk(a.ID), 1) {
		t.Fatalf("pinned v1 的版本目录被回收了: %v", s2.versionsOnDisk(a.ID))
	}
	if _, err := s2.ReadManifest(a.ID, 1); err != nil {
		t.Fatalf("pinned v1 的 manifest 或 blob 丢了: %v", err)
	}
	got, err := s2.ReadVersionFile(a.ID, 1, entry)
	if err != nil {
		t.Fatalf("pinned v1 的文件读不出来: %v", err)
	}
	if string(got) != "pinned-v1" {
		t.Fatalf("pinned v1 内容 = %q, want pinned-v1", got)
	}
	vers, err := s2.Versions(a.ID)
	if err != nil {
		t.Fatalf("Versions: %v", err)
	}
	found := false
	for _, v := range vers {
		if v.Version == 1 {
			found = true
		}
	}
	if !found {
		t.Fatalf("Versions() 没列出 pinned v1: %d 个版本", len(vers))
	}

	// 取消 pin ⇒ 重新参与常规保留策略（最近 10 版）。
	s2.SetVersionReferenced(a.ID, 1, false)
	if s2.versionPinned(a.ID, 1) {
		t.Fatal("取消 pin 之后标记文件还在")
	}
	files[entry] = "v13"
	publish(t, s2, "ws", entry, files)
	s2.runGC(5 * time.Second)

	if hasVersion(s2.versionsOnDisk(a.ID), 1) {
		t.Fatalf("取消 pin 后 v1 仍被保留: %v", s2.versionsOnDisk(a.ID))
	}
	if _, err := s2.ReadManifest(a.ID, 1); !errors.Is(err, ErrVersionNotFound) {
		t.Fatalf("v1 应该已按保留策略回收，实际 err = %v", err)
	}
}

// ——————————————————— 小工具 ———————————————————

// startGCPass 开一轮 pass 并只跑完"剪枝 + 标记"，停在"mark 完成、sweep 未开始"的中间态。
//
// 为什么要在测试里手工搭 pass：生产代码没有、也不该有"只跑一半"的测试钩子；
// runGC 把三个阶段都塞在同一个预算循环里，从外面没法停在阶段之间。这里用的是本包
// 自己的字段（测试与实现在同一个 package），构造方式与 runGC 里那一处保持一致。
func startGCPass(t *testing.T, s *Store) *gcPass {
	t.Helper()
	p := &gcPass{
		ids:      s.artifactIDs(),
		mark:     map[string]struct{}{},
		markedAt: map[ArtifactID]time.Time{},
		started:  time.Now(),
		epoch:    s.writeEpoch(),
	}
	deadline := time.Now().Add(5 * time.Second)
	s.pruneVersions(deadline)
	if !s.markStep(p, deadline) {
		t.Fatal("mark 阶段没跑完")
	}
	return p
}

func hasVersion(versions []int, v int) bool {
	for _, got := range versions {
		if got == v {
			return true
		}
	}
	return false
}
