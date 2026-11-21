package artifacts

// bench_perf_test.go —— §20.6 八项性能硬门槛的**实测**（只测量，不改产品逻辑）。
//
// 为什么单独一个文件：这里的每个用例都对应文档里的一行门槛，数据集构造（N 个产物 ×
// 20 文件/版本、"干净重启" vs "崩溃后 4096 行 journal"）本身就是测量口径的一部分。
// 混进 store_test.go 会让人以为它们只是普通回归用例。
//
// 不是 `go test ./...` 的常规负担：这些用例只吃 `-run 'TestPerfGate'`，默认规模是
// §20.6 的 1/10（CI 口径），放大到 1 万用环境变量：
//
//	go test ./artifacts/ -run 'TestPerfGate' -v                                    # 1k 默认
//	PERF_ARTIFACTS=10000 go test ./artifacts/ -run 'TestPerfGate01' -v -timeout 1h  # 1w
//
// 输出一律是 `PERF #n ...` 一行一个指标，便于贴进 PR 描述。
//
// 测量纪律（三条，写在这里以免下一个人把数字当结论用）：
//  1. 只测**库内**时间：HTTP 层（签名/Cookie/连接）与浏览器解析不在包内，口径见各处注释；
//  2. 温度口径是"OS page cache 热"（刚构造的数据集）；丢 page cache 需要 root，本机做不到；
//  3. 每次 Open 后都 Close：Close 会压缩快照，所以"干净重启"用例会自然地重置到 snapshot 状态。

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"testing"
	"time"
)

const perfWSKey = "ws:perf"

// ——————————————————————————— 通用小工具 ———————————————————————————

func perfIntEnv(key string, def int) int {
	if v := strings.TrimSpace(os.Getenv(key)); v != "" {
		if n, err := strconv.Atoi(v); err == nil && n > 0 {
			return n
		}
	}
	return def
}

// perfPct 返回 p50/p95/max（样本已排序）。p 用 nearest-rank，样本量小时不会插值出一个
// 根本不存在的时间。
func perfPct(samples []time.Duration) (p50, p95, max time.Duration) {
	if len(samples) == 0 {
		return 0, 0, 0
	}
	s := append([]time.Duration(nil), samples...)
	sort.Slice(s, func(i, j int) bool { return s[i] < s[j] })
	max = s[len(s)-1]
	at := func(p float64) time.Duration {
		i := int(p*float64(len(s))+0.5) - 1
		if i < 0 {
			i = 0
		}
		if i >= len(s) {
			i = len(s) - 1
		}
		return s[i]
	}
	return at(0.50), at(0.95), max
}

func perfDur(d time.Duration) string {
	return fmt.Sprintf("%.3fms", float64(d)/float64(time.Millisecond))
}

// perfSkipUnlessEnabled 默认跳过：这些用例要铺 1k~1w 个产物（几十秒到几分钟），
// 混进 `go test ./artifacts/` 会把常规回归拖慢一个数量级。它们只在显式要做
// §20.6 门槛验收时跑：`PERF_LAB=1 go test ./artifacts/ -run 'TestPerfGate' -v`。
func perfSkipUnlessEnabled(tb testing.TB) {
	tb.Helper()
	if strings.TrimSpace(os.Getenv("PERF_LAB")) == "" {
		tb.Skip("§20.6 性能门槛实测：设 PERF_LAB=1 才运行（数据集构造很重）")
	}
}

// perfEntry 第 i 个产物的入口（工作区相对 posix 路径）。
func perfEntry(i int) string { return fmt.Sprintf("artifacts/gen/a%05d/index.html", i) }

// perfFiles 造 n 个文件（index.html 必在其中），内容唯一 —— 唯一是刻意的：
// 内容重复会被 blob 内容寻址去重，写盘量就不是"20 文件/版本"而是 1 个 blob。
func perfFiles(i, n int) map[string][]byte {
	dir := fmt.Sprintf("artifacts/gen/a%05d", i)
	out := make(map[string][]byte, n)
	for f := 0; f < n; f++ {
		name := fmt.Sprintf("asset%02d.css", f)
		switch f {
		case 0:
			name = "index.html"
		case 1:
			name = "app.js"
		}
		out[dir+"/"+name] = []byte(strings.Repeat(fmt.Sprintf("%05d/%02d;", i, f), 6))
	}
	return out
}

// perfBuildStore 造一个规模数据集并正常 Close（= 快照已写、journal 已清空）。
func perfBuildStore(tb testing.TB, n, filesPer int) string {
	tb.Helper()
	root := filepath.Join(tb.TempDir(), ".artifacts")
	s, err := Open(root, WithGCInterval(0))
	if err != nil {
		tb.Fatalf("Open: %v", err)
	}
	start := time.Now()
	for i := 0; i < n; i++ {
		if _, _, err := s.Publish(PublishRequest{WSKey: perfWSKey, Entry: perfEntry(i), Files: perfFiles(i, filesPer)}); err != nil {
			tb.Fatalf("Publish %d: %v", i, err)
		}
	}
	if err := s.Close(); err != nil {
		tb.Fatalf("Close: %v", err)
	}
	tb.Logf("PERF dataset artifacts=%d files/version=%d build=%v", n, filesPer, perfDur(time.Since(start)))
	return root
}

// perfOpenSamples 测 Open 的 p50/p95（每次 Open 后 Close 归还状态）。
func perfOpenSamples(tb testing.TB, root string, iters int, before func()) []time.Duration {
	tb.Helper()
	out := make([]time.Duration, 0, iters)
	for i := 0; i < iters; i++ {
		if before != nil {
			before()
		}
		start := time.Now()
		s, err := Open(root, WithGCInterval(0))
		d := time.Since(start)
		if err != nil {
			tb.Fatalf("Open: %v", err)
		}
		out = append(out, d)
		if err := s.Close(); err != nil {
			tb.Fatalf("Close: %v", err)
		}
	}
	return out
}

// ——————————————————————————— #1 冷启动建索引 ———————————————————————————

// TestPerfGate01ColdOpen §20.6 #1：冷启动建索引（快照 + journal 回放）≤150ms @ 1 万产物。
//
// 两个口径必须分开报，因为代码里它们是**两条完全不同的路径**：
//   - clean：进程正常退出后重启。Close 写过快照 ⇒ journal 0 行、touched 0，启动只读
//     一个 index.json + 一次 root ReadDir；
//   - crash：崩溃重启。journal 4096 行 ⇒ 回放后 touched ≈ min(N,4096)。
//
// P1（§5.1-1）之后这两个口径的 Open **都不再读任何产物文件**：逐产物对账（读 meta、
// stat manifest、stat 全部 blob）整体挪到了后台 auditLoop，Open 里只剩"解析 journal
// 的 JSON 行"。所以 crash 与 clean 的差现在主要是 4096 行的解码量，不再是 4096×24 次
// syscall —— 本机一次 open 就要 ~116µs（APFS + 端点安全代理），同步段只要还 per-产物
// 开文件，这道 150ms 的门槛就不可能过。
//
// 门槛原文写的是"快照 + journal 回放"，所以 clean 与 crash 都要看，不能只报好的那个。
func TestPerfGate01ColdOpen(t *testing.T) {
	perfSkipUnlessEnabled(t)
	n := perfIntEnv("PERF_ARTIFACTS", 1000)
	filesPer := perfIntEnv("PERF_FILES", 20)
	iters := perfIntEnv("PERF_ITERS", 20)
	journalLines := perfIntEnv("PERF_JOURNAL_LINES", 4096)

	root := perfBuildStore(t, n, filesPer)

	// —— 口径 A：干净重启（快照在、journal 空）——
	clean := perfOpenSamples(t, root, iters, nil)
	cleanP50, cleanP95, cleanMax := perfPct(clean)
	t.Logf("PERF #1 clean artifacts=%d iters=%d p50=%s p95=%s max=%s",
		n, iters, perfDur(cleanP50), perfDur(cleanP95), perfDur(cleanMax))

	// —— 口径 B：崩溃重启（journal 4096 行，覆盖 min(N,4096) 个产物）——
	// journal 行由测试按 journalRecord 的磁盘格式直接写入：模拟"进程被杀、压缩没跑完"。
	// 覆盖的产物都真实存在于快照与磁盘上（否则测到的就是"收编未索引产物"，那是另一码事）。
	jb := perfMakeJournal(t, root, journalLines)
	journalPath := filepath.Join(root, journalFile)
	crash := perfOpenSamples(t, root, iters, func() {
		if err := os.WriteFile(journalPath, jb, 0o600); err != nil {
			t.Fatalf("write journal: %v", err)
		}
	})
	p50, p95, mx := perfPct(crash)
	touched := min(n, journalLines)
	t.Logf("PERF #1 crash artifacts=%d journal_lines=%d touched≈%d iters=%d p50=%s p95=%s max=%s",
		n, journalLines, touched, iters, perfDur(p50), perfDur(p95), perfDur(mx))
	// 单次对账成本（给诊断用：crash - clean 就是回放 + 同步对账的代价）。
	t.Logf("PERF #1 delta (crash-clean p50) = %s", perfDur(p50-cleanP50))
}

// perfMakeJournal 造 journalLines 行 put 记录（按真实磁盘格式），覆盖 min(N,lines) 个产物。
func perfMakeJournal(tb testing.TB, root string, lines int) []byte {
	tb.Helper()
	s, err := Open(root, WithGCInterval(0))
	if err != nil {
		tb.Fatalf("Open: %v", err)
	}
	arts, err := s.List(perfWSKey)
	if err != nil {
		tb.Fatalf("List: %v", err)
	}
	if err := s.Close(); err != nil {
		tb.Fatalf("Close: %v", err)
	}
	if len(arts) == 0 {
		tb.Fatal("数据集为空")
	}
	var buf []byte
	for i := 0; i < lines; i++ {
		a := arts[i%len(arts)]
		rec := journalRecord{Op: opPut, ID: a.ID, Artifact: &a, TS: a.UpdatedAt}
		b, err := json.Marshal(rec)
		if err != nil {
			tb.Fatalf("marshal journal record: %v", err)
		}
		buf = append(buf, b...)
		buf = append(buf, '\n')
	}
	return buf
}

// ——————————————————————————— #2 单次 publish 写放大 ———————————————————————————

// TestPerfGate02WriteAmplification §20.6 #2：50 文件/版本、改 1 个文件 ⇒ ≤3 个新文件。
//
// 把"新增"与"重写"分开报：门槛原文是"新文件数（manifest + 1 blob 分片 + journal 行）"，
// 但重写数才是磁盘抖动（rename + 元数据更新）的真实来源，只报新文件会显得太好。
func TestPerfGate02WriteAmplification(t *testing.T) {
	perfSkipUnlessEnabled(t)
	root := filepath.Join(t.TempDir(), ".artifacts")
	s, err := Open(root, WithGCInterval(0))
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer s.Close()

	const filesPer = 50
	dir := "artifacts/wa"
	v1 := make(map[string][]byte, filesPer)
	for f := 0; f < filesPer; f++ {
		name := "index.html"
		if f > 0 {
			name = fmt.Sprintf("asset%02d.css", f)
		}
		v1[dir+"/"+name] = []byte(fmt.Sprintf("v1-%02d", f))
	}
	entry := dir + "/index.html"
	if _, _, err := s.Publish(PublishRequest{WSKey: perfWSKey, Entry: entry, Files: v1}); err != nil {
		t.Fatalf("publish v1: %v", err)
	}

	before := perfFileStates(t, root)

	v2 := make(map[string][]byte, filesPer)
	for p, c := range v1 {
		v2[p] = c
	}
	v2[dir+"/asset07.css"] = []byte("v2-CHANGED") // 唯一改动

	start := time.Now()
	if _, _, err := s.Publish(PublishRequest{WSKey: perfWSKey, Entry: entry, Files: v2}); err != nil {
		t.Fatalf("publish v2: %v", err)
	}
	elapsed := time.Since(start)

	after := perfFileStates(t, root)
	var added, rewritten, removed []string
	for p, a := range after {
		b, ok := before[p]
		if !ok {
			added = append(added, p)
			continue
		}
		if !a.equal(b) {
			rewritten = append(rewritten, p)
		}
	}
	for p := range before {
		if _, ok := after[p]; !ok {
			removed = append(removed, p)
		}
	}
	sort.Strings(added)
	sort.Strings(rewritten)
	sort.Strings(removed)

	t.Logf("PERF #2 publish(50 files, 1 changed) elapsed=%s new=%d rewritten=%d removed=%d",
		perfDur(elapsed), len(added), len(rewritten), len(removed))
	for _, p := range added {
		t.Logf("PERF #2   new: %s", p)
	}
	for _, p := range rewritten {
		t.Logf("PERF #2   rewritten: %s", p)
	}
	for _, p := range removed {
		t.Logf("PERF #2   removed: %s", p)
	}
}

type perfFileState struct {
	size int64
	mod  int64
}

func (a perfFileState) equal(b perfFileState) bool { return a.size == b.size && a.mod == b.mod }

func perfFileStates(tb testing.TB, root string) map[string]perfFileState {
	tb.Helper()
	out := map[string]perfFileState{}
	err := filepath.Walk(root, func(p string, info os.FileInfo, err error) error {
		if err != nil {
			return err
		}
		if !info.Mode().IsRegular() {
			return nil
		}
		rel, rerr := filepath.Rel(root, p)
		if rerr != nil {
			return nil
		}
		out[filepath.ToSlash(rel)] = perfFileState{size: info.Size(), mod: info.ModTime().UnixNano()}
		return nil
	})
	if err != nil {
		tb.Fatalf("walk %s: %v", root, err)
	}
	return out
}

// ——————————————————————————— #3 / #4 预览首字节 ———————————————————————————

// perfBigHTML 造一份**恰好** 2MB 的 HTML（§20.6 #3/#4 的数据集）。
//
// 恰好而不是超过：previewInjectMaxBytes = 2<<20，`len(src) > 2<<20` 才降级为 partial。
// 用恰好 2MB 测到的就是"逐 token 注入 data-src"的最贵那条路径。
func perfBigHTML(size int) []byte {
	const tail = "</body>\n</html>\n"
	var b strings.Builder
	b.Grow(size)
	b.WriteString("<!DOCTYPE html>\n<html lang=\"zh-CN\">\n<head>\n<meta charset=\"utf-8\">\n<title>perf</title>\n</head>\n<body>\n")
	line := 0
	for b.Len()+len(tail)+256 < size {
		fmt.Fprintf(&b, "<div class=\"card c%d\" id=\"card-%d\"><span>第 %d 行</span><p>payload %d</p></div>\n", line, line, line, line)
		line++
	}
	b.WriteString(tail)
	out := []byte(b.String())
	if len(out) > size { // 只会因为上面的余量判断被推翻：硬截断也比超限好
		out = out[:size]
	}
	return out
}

// perfPreviewFixture 造"2MB 入口 + 10 个依赖"的产物，返回 root 与 id。
func perfPreviewFixture(tb testing.TB) (string, ArtifactID) {
	tb.Helper()
	root := filepath.Join(tb.TempDir(), ".artifacts")
	s, err := Open(root, WithGCInterval(0))
	if err != nil {
		tb.Fatalf("Open: %v", err)
	}
	dir := "artifacts/preview"
	files := map[string][]byte{
		dir + "/index.html": perfBigHTML(previewInjectMaxBytes),
		dir + "/app.js":     []byte(strings.Repeat("console.log('perf');\n", 3300)),
		dir + "/style.css":  []byte(strings.Repeat(".card{display:block;}\n", 3000)),
	}
	for i := 0; i < 8; i++ {
		files[fmt.Sprintf("%s/dep%02d.svg", dir, i)] = []byte(fmt.Sprintf("<svg><!-- %05d -->%s</svg>", i, strings.Repeat("x", 2000)))
	}
	a, _, err := s.Publish(PublishRequest{WSKey: perfWSKey, Entry: dir + "/index.html", Files: files})
	if err != nil {
		tb.Fatalf("publish preview fixture: %v", err)
	}
	if err := s.Close(); err != nil {
		tb.Fatalf("Close: %v", err)
	}
	return root, a.ID
}

// perfServeEntry 走 preview_host.serveArtifact 在包内能复现的那一段：
//
//	Get → ReadManifest → ReadVersionFile（命中缓存 / 否则读 blob + 复核 sha256）→ InjectPreview
//
// 不在口径内的（如实标注）：HTTP 连接/写响应、Cookie 与路径签名校验、浏览器解析与渲染。
// 含 blob 读缓存（§5.1-2）：冷读是一次 miss，之后同 hash 的读都命中（省 open+sha256）。
func perfServeEntry(t *testing.T, s *Store, id ArtifactID) (time.Duration, time.Duration, time.Duration, int) {
	t.Helper()
	t0 := time.Now()
	a, err := s.Get(id)
	if err != nil {
		t.Fatalf("Get: %v", err)
	}
	v, err := s.ReadManifest(id, a.Latest)
	if err != nil {
		t.Fatalf("ReadManifest: %v", err)
	}
	t1 := time.Now()
	data, err := s.ReadVersionFile(id, v.Version, v.Entry)
	if err != nil {
		t.Fatalf("ReadVersionFile: %v", err)
	}
	t2 := time.Now()
	out, _ := InjectPreview(data, v.Entry, "/ws/art/1/sig/", "nonce-perf", string(id), v.Version)
	t3 := time.Now()
	return t3.Sub(t0), t2.Sub(t1), t3.Sub(t2), len(out)
}

// TestPerfGate0304PreviewFirstByte §20.6 #3（热 ≤150ms）/ #4（冷 ≤500ms）。
func TestPerfGate0304PreviewFirstByte(t *testing.T) {
	perfSkipUnlessEnabled(t)
	iters := perfIntEnv("PERF_ITERS", 20)
	root, id := perfPreviewFixture(t)

	s, err := Open(root, WithGCInterval(0))
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer s.Close()

	// 冷：本进程第一次碰这个产物（manifest/blobs 都还没读过；OS page cache 是热的，
	// 因为数据集刚写完 —— 丢 page cache 要 root，这里做不到，见文件头口径 ②）。
	cold, coldRead, coldInject, n := perfServeEntry(t, s, id)
	t.Logf("PERF #3/#4 cold total=%s (read=%s inject=%s) response_bytes=%d",
		perfDur(cold), perfDur(coldRead), perfDur(coldInject), n)

	var totals, reads, injects []time.Duration
	for i := 0; i < iters; i++ {
		total, rd, inj, _ := perfServeEntry(t, s, id)
		totals = append(totals, total)
		reads = append(reads, rd)
		injects = append(injects, inj)
	}
	tp50, tp95, tmax := perfPct(totals)
	rp50, _, _ := perfPct(reads)
	ip50, _, _ := perfPct(injects)
	hits, misses := s.CacheStats()
	rate := 0.0
	if n := hits + misses; n > 0 {
		rate = 100 * float64(hits) / float64(n)
	}
	t.Logf("PERF #3 hot total p50=%s p95=%s max=%s | read p50=%s | inject p50=%s | iters=%d",
		perfDur(tp50), perfDur(tp95), perfDur(tmax), perfDur(rp50), perfDur(ip50), iters)
	t.Logf("PERF #3 blob_cache hits=%d misses=%d (命中率 %.0f%%)", hits, misses, rate)
}

// ——————————————————————————— #5 注入开销 ———————————————————————————

// BenchmarkInjectPreview100KB §20.6 #5：注入开销 ≤5ms / 100KB HTML。
func BenchmarkInjectPreview100KB(b *testing.B) {
	src := perfBigHTML(100 << 10)
	b.SetBytes(int64(len(src)))
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		out, _ := InjectPreview(src, "artifacts/p/index.html", "/ws/a/1/s/", "n", "art_deadbeef", 1)
		if len(out) == 0 {
			b.Fatal("empty output")
		}
	}
}

// BenchmarkInjectPreview2MB 同一函数的 2MB 口径（#3/#4 的首字节成本主要在这里）。
func BenchmarkInjectPreview2MB(b *testing.B) {
	src := perfBigHTML(previewInjectMaxBytes)
	b.SetBytes(int64(len(src)))
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		out, partial := InjectPreview(src, "artifacts/p/index.html", "/ws/a/1/s/", "n", "art_deadbeef", 1)
		if len(out) == 0 || partial {
			b.Fatalf("unexpected output: len=%d partial=%v", len(out), partial)
		}
	}
}

// ——————————————————————————— #7 L1 索引内存 ———————————————————————————

// TestPerfGate07L1IndexMemory §20.6 #7：1 万 artifact 的 L1 索引常驻内存 ≤40MB。
//
// 方法：runtime.ReadMemStats 的前后差（HeapAlloc delta），GC 两次压掉噪声。
// 两点必须写明：
//   - 这是**整个进程**的堆增量，含 Open 顺带产生的临时对象（已 GC 掉的是噪声，留下的算进去）；
//   - 单个规模点的 delta 会被 GC 时机影响，所以同时报"两点斜率"（n 与 2n 的差 / n），
//     斜率才是可以外推到 1 万的量。绝对 delta 与斜率一起看，别只看其中一个。
func TestPerfGate07L1IndexMemory(t *testing.T) {
	perfSkipUnlessEnabled(t)
	n := perfIntEnv("PERF_ARTIFACTS", 1000)
	filesPer := perfIntEnv("PERF_FILES", 20)

	measure := func(n int) (int64, int) {
		root := perfBuildStore(t, n, filesPer)
		runtime.GC()
		runtime.GC()
		var before, after runtime.MemStats
		runtime.ReadMemStats(&before)
		s, err := Open(root, WithGCInterval(0))
		if err != nil {
			t.Fatalf("Open: %v", err)
		}
		runtime.GC()
		runtime.ReadMemStats(&after)
		arts, err := s.List(perfWSKey)
		if err != nil {
			t.Fatalf("List: %v", err)
		}
		if err := s.Close(); err != nil {
			t.Fatalf("Close: %v", err)
		}
		delta := int64(after.HeapAlloc) - int64(before.HeapAlloc)
		if delta < 0 {
			delta = 0
		}
		return delta, len(arts)
	}

	d1, c1 := measure(n)
	d2, c2 := measure(2 * n)
	slope := float64(d2-d1) / float64(c2-c1) // bytes/artifact
	t.Logf("PERF #7 n=%d count=%d heap_delta=%.2fMB (%.0f B/artifact)",
		c1, c1, float64(d1)/(1<<20), float64(d1)/float64(c1))
	t.Logf("PERF #7 n=%d count=%d heap_delta=%.2fMB (%.0f B/artifact)",
		c2, c2, float64(d2)/(1<<20), float64(d2)/float64(c2))
	t.Logf("PERF #7 slope=%.0f B/artifact ⇒ 1w artifacts ≈ %.2fMB",
		slope, slope*10000/(1<<20))
}

// ——————————————————————————— #8 blob 读缓存 ———————————————————————————

// TestPerfGate08BlobReadCache §20.6 #8：连续 10 次切换版本的 blob 读命中率 ≥80%。
//
// 口径（§5.1-2 选的折中，写清楚以免这个数被当成"跳过校验"）：
//   - 键是**内容哈希**，入缓存前已经按哈希复核过，所以命中时不再 open、不再读盘、
//     不再重算 sha256；返回的是**副本**（公开 API 的既有契约：[]byte 归调用方所有）。
//   - 命中路径仍保留一次 stat（~2µs）：缓存省成本，不改"blob 还在不在"这个判据。
//   - 大文件（>2MB）不进缓存，所以它们的读永远算 miss（见 TestBlobCacheSkipsLargeFiles）。
//
// 数据集："连续切换版本"用两个只差一个文件的版本来表达 —— 入口文件两版内容相同，
// 内容寻址 ⇒ 同一个 hash ⇒ 交替读两个版本应当命中。命中率按 CacheStats 实测，
// 不靠耗时推断。
func TestPerfGate08BlobReadCache(t *testing.T) {
	perfSkipUnlessEnabled(t)
	root := filepath.Join(t.TempDir(), ".artifacts")
	s, err := Open(root, WithGCInterval(0))
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer s.Close()

	const dir = "artifacts/cache"
	entry := dir + "/index.html"
	// 64KB 的入口：足够大到让 sha256 与 open 的差别显出来，又远小于 2MB 的上限。
	page := []byte("<html>" + strings.Repeat("cache-probe;", 64<<10/12) + "</html>")
	v1 := map[string][]byte{entry: page, dir + "/style.css": []byte("h1{color:red}")}
	v2 := map[string][]byte{entry: page, dir + "/style.css": []byte("h1{color:blue}")}
	if _, _, err := s.Publish(PublishRequest{WSKey: perfWSKey, Entry: entry, Files: v1}); err != nil {
		t.Fatalf("publish v1: %v", err)
	}
	if _, _, err := s.Publish(PublishRequest{WSKey: perfWSKey, Entry: entry, Files: v2}); err != nil {
		t.Fatalf("publish v2: %v", err)
	}
	id := NewArtifactID(perfWSKey, entry)

	var samples []time.Duration
	var allocs []uint64
	runtime.GC()
	for i := 0; i < 10; i++ {
		ver := 1 + i%2 // 在同一份 blob 上交替读 v1/v2
		var m0, m1 runtime.MemStats
		runtime.ReadMemStats(&m0)
		start := time.Now()
		if _, err := s.ReadVersionFile(id, ver, entry); err != nil {
			t.Fatalf("ReadVersionFile(v%d): %v", ver, err)
		}
		samples = append(samples, time.Since(start))
		runtime.ReadMemStats(&m1)
		allocs = append(allocs, m1.TotalAlloc-m0.TotalAlloc)
	}
	p50, _, _ := perfPct(samples[1:])
	t.Logf("PERF #8 first=%s p50(2..10)=%s alloc_first=%dB alloc_p50=%dB",
		perfDur(samples[0]), perfDur(p50), allocs[0], allocs[len(allocs)/2])
	t.Logf("PERF #8 samples=%v allocs=%v", samples, allocs)

	hits, misses := s.CacheStats()
	total := hits + misses
	rate := 0.0
	if total > 0 {
		rate = float64(hits) / float64(total)
	}
	t.Logf("PERF #8 hits=%d misses=%d hit_rate=%.0f%% (门槛 ≥80%%, 10 次切换版本)", hits, misses, 100*rate)
	t.Logf("PERF #8 alloc 口径：命中仍有一次 memcpy（返回副本），省掉的是 open+read+sha256")
	if rate < 0.80 {
		t.Fatalf("blob 读缓存命中率 %.0f%% < 80%%（§20.6 #8）", 100*rate)
	}
}

// BenchmarkReadVersionFileColdWarm 同一个 100KB blob 的冷读（未命中）与热读（命中）：
// 差值就是"缓存省下的 open + read + sha256"。放在这里是因为它是 #8 的实现依据。
func BenchmarkReadVersionFileColdWarm(b *testing.B) {
	root := filepath.Join(b.TempDir(), ".artifacts")
	s, err := Open(root, WithGCInterval(0))
	if err != nil {
		b.Fatal(err)
	}
	defer s.Close()
	const dir = "artifacts/bench"
	src := []byte(strings.Repeat("0123456789abcdef", (100<<10)/16))
	if _, _, err := s.Publish(PublishRequest{
		WSKey: perfWSKey, Entry: dir + "/index.html",
		Files: map[string][]byte{dir + "/index.html": []byte("<html>x</html>"), dir + "/asset.bin": src},
	}); err != nil {
		b.Fatal(err)
	}
	id := NewArtifactID(perfWSKey, dir+"/index.html")
	b.SetBytes(int64(len(src)))

	b.Run("warm", func(b *testing.B) {
		if _, err := s.ReadVersionFile(id, 1, dir+"/asset.bin"); err != nil { // 先填缓存
			b.Fatal(err)
		}
		b.ResetTimer()
		for i := 0; i < b.N; i++ {
			if _, err := s.ReadVersionFile(id, 1, dir+"/asset.bin"); err != nil {
				b.Fatal(err)
			}
		}
	})
	b.Run("cold", func(b *testing.B) {
		b.ResetTimer()
		for i := 0; i < b.N; i++ {
			s.blobCache.reset() // 每轮清空 = 每次都是未命中（os.ReadFile + sha256）
			if _, err := s.ReadVersionFile(id, 1, dir+"/asset.bin"); err != nil {
				b.Fatal(err)
			}
		}
	})
}
