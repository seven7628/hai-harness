package artifacts

// read_test.go —— 导出读路径 ReadVersionFile 的契约（P2 的宿主完全依赖它）。
//
// 三条要守住的性质：
//   - 只读：读文件不改变索引/版本（连 journal 都不该多一行）；
//   - 键是**manifest 键**：不做入口目录相对的猜测（那是宿主的路由职责）；
//   - 不是 404 语义的三件事分开：文件不在 → ErrFileNotFound，版本不在 → ErrVersionNotFound，
//     blob 丢了 → ErrVersionCorrupt（调用方据此给 404 / 410 / 告警）。
//
// 另外两条与缓存（§5.1-2）有关的契约：命中不改变字节与判据（blob 被删照样报损坏），
// 返回的切片归调用方所有（缓存给的是副本，调用方原地改不会污染别人）。

import (
	"bytes"
	"errors"
	"os"
	"testing"
)

func TestArtifactReadVersionFile(t *testing.T) {
	s := newStore(t)
	a, v := publish(t, s, "ws_read", "artifacts/land/app.html", map[string]string{
		"artifacts/land/app.html":  "<h1>x</h1>",
		"artifacts/land/app.css":   "h1{}",
		"artifacts/land/sub/a.txt": "deep",
	})

	cases := []struct{ rel, want string }{
		{"artifacts/land/app.html", "<h1>x</h1>"},
		{"artifacts/land/app.css", "h1{}"},
		{"artifacts/land/sub/a.txt", "deep"},
	}
	for _, c := range cases {
		got, err := s.ReadVersionFile(a.ID, v.Version, c.rel)
		if err != nil {
			t.Fatalf("ReadVersionFile(%q): %v", c.rel, err)
		}
		if string(got) != c.want {
			t.Fatalf("ReadVersionFile(%q) = %q, want %q", c.rel, got, c.want)
		}
	}

	// 文件不在：ErrFileNotFound（不是 VERSION_CORRUPT —— 别让宿主把"没有这张图"报成"版本坏了"）。
	if _, err := s.ReadVersionFile(a.ID, v.Version, "artifacts/land/nope.css"); !errors.Is(err, ErrFileNotFound) {
		t.Fatalf("缺文件应返回 ErrFileNotFound，实际 %v", err)
	}
	// 入口目录相对的写法**不**被接受（归一化是宿主的活，库只认 manifest 键）。
	if _, err := s.ReadVersionFile(a.ID, v.Version, "app.css"); !errors.Is(err, ErrFileNotFound) {
		t.Fatalf("非 manifest 键应返回 ErrFileNotFound，实际 %v", err)
	}
	// 路径穿越：直接被 NormalizeRel 拒掉。
	if _, err := s.ReadVersionFile(a.ID, v.Version, "../etc/passwd"); err == nil {
		t.Fatal("路径穿越应被拒绝")
	}
	// 版本不在。
	if _, err := s.ReadVersionFile(a.ID, 99, "artifacts/land/app.css"); !errors.Is(err, ErrVersionNotFound) {
		t.Fatalf("缺版本应返回 ErrVersionNotFound，实际 %v", err)
	}

	// blob 丢了 → 版本损坏（不是"文件不存在"）。
	hash := v.Files["artifacts/land/app.css"]
	if err := os.Remove(s.blobPath(hash)); err != nil {
		t.Fatal(err)
	}
	if _, err := s.ReadVersionFile(a.ID, v.Version, "artifacts/land/app.css"); !errors.Is(err, ErrVersionCorrupt) {
		t.Fatalf("blob 丢失应返回 ErrVersionCorrupt，实际 %v", err)
	}
}

// ——————————————————————————— blob 读缓存（§5.1-2 / §20.6 #8） ———————————————————————————

// TestBlobCacheHit 同一个文件连读 10 次：第一次 miss，之后全部命中，且字节不变。
//
// "命中"的口径（写清楚，否则这个数可以随便做）：命中 = 这个 hash 的字节在本进程里
// 已经按 hash 复核过，于是**不再 open、不再读盘、不再算 sha256**，只回一份副本。
func TestBlobCacheHit(t *testing.T) {
	s := newStore(t)
	files := map[string]string{"artifacts/c/index.html": "<h1>v1</h1>"}
	a, v := publish(t, s, "ws", "artifacts/c/index.html", files)

	const reads = 10
	for i := 0; i < reads; i++ {
		b, err := s.ReadVersionFile(a.ID, v.Version, "artifacts/c/index.html")
		if err != nil {
			t.Fatalf("第 %d 次读: %v", i+1, err)
		}
		if string(b) != "<h1>v1</h1>" {
			t.Fatalf("第 %d 次读到的字节不对: %q", i+1, b)
		}
	}
	hits, misses := s.CacheStats()
	if misses != 1 {
		t.Fatalf("首次读应记 1 次 miss，实际 hits=%d misses=%d", hits, misses)
	}
	if hits < reads-1 {
		t.Fatalf("连读 %d 次只命中 %d 次（要求 ≥ %d）", reads, hits, reads-1)
	}

	// 返回的是副本：调用方原地改字节不能污染缓存（公开 API 的既有契约）。
	b, err := s.ReadVersionFile(a.ID, v.Version, "artifacts/c/index.html")
	if err != nil {
		t.Fatal(err)
	}
	b[0] = 'X'
	if again, err := s.ReadVersionFile(a.ID, v.Version, "artifacts/c/index.html"); err != nil || string(again) != "<h1>v1</h1>" {
		t.Fatalf("缓存被调用方的原地修改污染了: %q %v", again, err)
	}

	// 内容变了 = 新版本 = 新 hash：不同键，绝不会读到旧字节。
	files["artifacts/c/index.html"] = "<h1>v2</h1>"
	a2, v2 := publish(t, s, "ws", "artifacts/c/index.html", files)
	if got, err := s.ReadVersionFile(a2.ID, v2.Version, "artifacts/c/index.html"); err != nil || string(got) != "<h1>v2</h1>" {
		t.Fatalf("改内容后读到了旧字节: %q %v", got, err)
	}
	// 老版本仍然读到老内容（内容寻址：新版本不会改写已提交的 blob）。
	if got, err := s.ReadVersionFile(a.ID, v.Version, "artifacts/c/index.html"); err != nil || string(got) != "<h1>v1</h1>" {
		t.Fatalf("老版本读到了新字节: %q %v", got, err)
	}
}

// TestBlobCacheSkipsLargeFiles > 2MB 的文件读两次仍然全部 miss：大文件不进缓存
// （一个 50MB 的文件能把 64MB 的池子挤爆，而收益只对那一个文件有效）。
func TestBlobCacheSkipsLargeFiles(t *testing.T) {
	s := newStore(t)
	big := bytes.Repeat([]byte("0123456789abcdef"), (3<<20)/16) // 3MB > blobCacheMaxEntry
	small := []byte("<h1>small</h1>")
	files := map[string][]byte{
		"artifacts/c/index.html": small,
		"artifacts/c/big.bin":    big,
	}
	a, v, err := s.Publish(PublishRequest{WSKey: "ws", Entry: "artifacts/c/index.html", Files: files})
	if err != nil {
		t.Fatal(err)
	}

	for i := 0; i < 2; i++ {
		got, err := s.ReadVersionFile(a.ID, v.Version, "artifacts/c/big.bin")
		if err != nil || !bytes.Equal(got, big) {
			t.Fatalf("第 %d 次读大文件: len=%d err=%v", i+1, len(got), err)
		}
	}
	if hits, misses := s.CacheStats(); hits != 0 || misses != 2 {
		t.Fatalf("大文件不该进缓存：hits=%d misses=%d, want 0/2", hits, misses)
	}
	if n := s.blobCache.bytes(); n != 0 {
		t.Fatalf("大文件占用了 %d 字节缓存（应直接跳过）", n)
	}
	// 对照：小文件两次读就有一次命中，说明不是"缓存没开"。
	for i := 0; i < 2; i++ {
		if _, err := s.ReadVersionFile(a.ID, v.Version, "artifacts/c/index.html"); err != nil {
			t.Fatal(err)
		}
	}
	if hits, _ := s.CacheStats(); hits != 1 {
		t.Fatalf("小文件第二次读应命中，实际 hits=%d", hits)
	}
	if n := s.blobCache.bytes(); n != int64(len(small)) {
		t.Fatalf("缓存占用 = %d 字节，want %d", n, len(small))
	}
}

// TestBlobCacheEvictsLRU 容量按字节算、淘汰按 LRU：超预算时丢最久未用的那一条。
// 直接压 blobCache（不起 Store）—— 否则要铺 64MB 数据才能出一轮淘汰。
func TestBlobCacheEvictsLRU(t *testing.T) {
	c := newBlobCache(100, 60)
	put := func(h string) { c.put(h, bytes.Repeat([]byte(h), 40)) }
	put("a")
	put("b")
	if got := c.bytes(); got != 80 {
		t.Fatalf("占用 = %d, want 80", got)
	}
	if _, ok := c.get("a"); !ok { // a 变热，b 变最久未用
		t.Fatal("a 不该被淘汰")
	}
	put("c") // 80+40 > 100 ⇒ 淘汰尾部
	if _, ok := c.get("b"); ok {
		t.Fatal("最久未用的 b 没有被淘汰")
	}
	if got := c.bytes(); got != 80 {
		t.Fatalf("淘汰后占用 = %d, want 80", got)
	}
	if _, ok := c.get("a"); !ok {
		t.Fatal("刚用过的 a 被淘汰了")
	}
	if _, ok := c.get("c"); !ok {
		t.Fatal("刚写入的 c 被淘汰了")
	}
	// 单条超 maxEntry 的不进缓存；Close 之后必须释放干净。
	c.put("huge", bytes.Repeat([]byte("x"), 61))
	if _, ok := c.get("huge"); ok {
		t.Fatal("超过单条上限的条目进了缓存")
	}
	c.reset()
	if got := c.bytes(); got != 0 {
		t.Fatalf("reset 后仍占用 %d 字节", got)
	}
}
