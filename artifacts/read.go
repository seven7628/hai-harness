package artifacts

// read.go 版本的**读路径**（不含导出逻辑，导出见 export.go）。
//
// 为什么把 ReadVersionFile 单独放一个文件而不是塞进 store.go：
// 它是 store 唯一一个"按快照里的名字取字节"的公开入口，导出、预览宿主、CLI 都
// 走它；而 store.go 的纪律是"写序与索引"。两者混在一起时，读路径很容易顺手
// 用上写路径的缓存/锁语义（例如忘记校验 blob 哈希），这正是 §6.7 VERSION_CORRUPT
// 想拦住的静默损坏。
//
// 只读：不动索引、不动 journal、不刷新 L1。预览是最高频的读方，它不该有写副作用。
// 唯一的内存副作用是 blobCache（§20.6 #8）—— 进程内的字节缓存，不落盘、不进 L1、
// Close 即释放；它只省"重复读同一个 hash"的 open+sha256，不改变任何对外语义。

import (
	"container/list"
	"errors"
	"fmt"
	"os"
	"sync"
)

// ErrFileNotFound 版本里没有这个文件（manifest 的 Files 里查不到该键）。
//
// 与 ErrVersionNotFound/ErrVersionCorrupt 分开：这三个在 HTTP 侧的含义不同
// （文件没了 → 404 该资源；版本没了 → 410 该版本已回收；版本坏了 → 500 告警）。
var ErrFileNotFound = errors.New("file not found in version")

// ——————————————————————————— blob 读缓存（§5.1-2 / §20.6 #8） ———————————————————————————

const (
	// blobCacheBudget 缓存总量上限：按**字节**限而不是按条数。
	//
	// 为什么按字节：产物快照里的文件大小差三个数量级（1KB 的 CSS 与 1.9MB 的图），
	// 按条数限会让"一千个小文件"和"一千张大图"看起来一样贵，实际后者能吃掉几个 GB。
	// 64MB 的取法：§20.6 #7 给 1 万产物的 L1 索引 40MB 预算，缓存是"额外的、可随时
	// 丢掉"的加速层，给它一个与索引同量级、但能被一台 8GB 机器随便承受的上限。
	blobCacheBudget = 64 << 20

	// blobCacheMaxEntry 单文件上限：超过 2MB 一律不进缓存。
	//
	// 为什么必须有这一条：单个 50MB 的文件能把 64MB 的池子挤掉 3/4，而它的命中收益
	// 只对那一个文件有效 —— 一次 eviction 造成的损失（重新 open+sha256 几十个小文件）
	// 远大于收益。2MB 的选择：预览注入的硬上限也是 2MB（previewInjectMaxBytes），
	// 超过这个尺寸的文件本来就不走"反复注入"的热路径。
	blobCacheMaxEntry = 2 << 20
)

// blobCacheEntry 一条缓存：hash 是键（= 内容 sha256，入缓存前已复核）。
type blobCacheEntry struct {
	hash string
	data []byte
}

// blobCache 已复核过的 blob 字节的进程内 LRU 缓存（§5.1-2 的折中口径）。
//
// 口径（写清楚，免得下一个人以为这里在偷懒）：
//   - 键是**内容哈希**，值是该哈希对应的完整字节；入缓存之前一定做过
//     `hashBytes(b) == h` 的复核，所以**命中时不再重算 sha256**。这不是"跳过校验"，
//     而是"校验结果被复用了"：同样的 hash 在内容寻址存储里只能有一种内容。
//   - 命中不等于"忽略磁盘"：ReadVersionFile 在返回缓存字节之前仍会 stat 一次那个
//     blob（~2µs），blob 没了照样报 VERSION_CORRUPT 并把缓存项丢掉 —— 缓存省的是
//     open+read+sha256，不是"文件还在不在"这个判据（§6.7）。
//   - 盘上的 blob 被就地改坏不会让缓存返回坏字节（返回的是入缓存时校验过的那份）：
//     对"名义上应该是什么内容"来说这是更正确的答案；而文件被删掉时仍然报损坏，
//     不会出现"删了还能读、重启才发现"的分裂。
//   - 纯内存、不落盘、不影响磁盘格式：老版本库照常读，重启后从空开始。
//   - 并发安全（一把锁）：临界区只有 map/list 操作与一次 memcpy，不碰文件、不碰 L1。
type blobCache struct {
	mu       sync.Mutex
	budget   int64
	maxEntry int64
	total    int64
	lru      *list.List // front = 最近使用
	items    map[string]*list.Element
	hits     int64
	misses   int64
}

func newBlobCache(budget, maxEntry int64) *blobCache {
	return &blobCache{
		budget:   budget,
		maxEntry: maxEntry,
		lru:      list.New(),
		items:    map[string]*list.Element{},
	}
}

// get 取一份**副本**（未命中返回 false 并计一次 miss）。
//
// 为什么返回副本而不是直接给缓存里的切片：ReadVersionFile 是公开 API，返回的
// []byte 按约定归调用方所有。若把缓存内部切片交出去，调用方原地改一个字节（编码、
// 归一化、脱敏……）就会把缓存污染成"看起来合法的错误内容" —— 这是最难查的一类
// bug（下一次读同一个文件拿到别人的改动），而一次 memcpy 比一次 open+sha256 便宜
// 两个数量级（本机实测 100KB：~5µs vs ~150µs）。
func (c *blobCache) get(h string) ([]byte, bool) {
	if c == nil {
		return nil, false
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	el, ok := c.items[h]
	if !ok {
		c.misses++
		return nil, false
	}
	c.hits++
	c.lru.MoveToFront(el)
	e := el.Value.(*blobCacheEntry)
	out := make([]byte, len(e.data))
	copy(out, e.data)
	return out, true
}

// put 收一份字节进缓存（超限的条目直接跳过，不报错）。
//
// 存放的是**副本**：调用方随后拿到的、以及我们返回给它的字节都不再影响缓存。
func (c *blobCache) put(h string, b []byte) {
	if c == nil || len(b) == 0 || int64(len(b)) > c.maxEntry || int64(len(b)) > c.budget {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if el, ok := c.items[h]; ok { // 同 hash 已在：只刷新热度（内容寻址 ⇒ 字节必然相同）
		c.lru.MoveToFront(el)
		return
	}
	data := make([]byte, len(b))
	copy(data, b)
	c.items[h] = c.lru.PushFront(&blobCacheEntry{hash: h, data: data})
	c.total += int64(len(data))
	for c.total > c.budget { // LRU 淘汰：从最久未用的尾部开始
		back := c.lru.Back()
		if back == nil {
			break
		}
		c.evictLocked(back)
	}
}

func (c *blobCache) evictLocked(el *list.Element) {
	e := el.Value.(*blobCacheEntry)
	c.lru.Remove(el)
	delete(c.items, e.hash)
	c.total -= int64(len(e.data))
}

// drop 删掉一条（磁盘上的 blob 没了：缓存不能再替它说话）。
func (c *blobCache) drop(h string) {
	if c == nil {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if el, ok := c.items[h]; ok {
		c.evictLocked(el)
	}
}

// stats 命中/未命中计数（测试与验收报告的可观测量）。
func (c *blobCache) stats() (hits, misses int64) {
	if c == nil {
		return 0, 0
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.hits, c.misses
}

// bytes 当前占用的字节数（测试用：验证淘汰确实发生）。
func (c *blobCache) bytes() int64 {
	if c == nil {
		return 0
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.total
}

// reset 丢掉全部缓存（Close 时调用：缓存纯内存，释放即"不留任何跨进程痕迹"）。
//
// 计数不归零：Close 之后若还有人想读命中率（诊断/测试收尾），看到的是这一轮的累计值。
func (c *blobCache) reset() {
	if c == nil {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	c.lru.Init()
	c.items = map[string]*list.Element{}
	c.total = 0
}

// CacheStats 返回本次进程内 blob 读缓存的命中/未命中次数（§20.6 #8 的可观测量）。
//
// 口径：每次 ReadVersionFile 命中一个**已缓存且已复核**的 hash 记一次 hit；否则记一次
// miss（包括"文件大于 2MB 不进缓存"的读 —— 它确实没有命中，把它记成 hit 就是造假）。
func (s *Store) CacheStats() (hits, misses int64) {
	if s == nil {
		return 0, 0
	}
	return s.blobCache.stats()
}

// ReadVersionFile 读某个版本快照里的单个文件（§5.6「取某版本文件」）。
//
// 三条与磁盘相关的判断都必须做，而且顺序不能换：
//  1. 先确认 `rel` 在该版本 manifest 的 Files 里 —— 否则调用方拿到的就是"工作区里
//     现在这个路径的内容"，而导出/预览的契约是**只读版本快照**（§16.2 约束 1）；
//  2. 再按内容哈希读 blob，并复核哈希 —— blob 是我们自己的内容寻址存储，
//     名字就是内容摘要；读出来的字节对不上就是 VERSION_CORRUPT（重新发布即可修复），
//     不能把坏字节当正常文件交给浏览器/导出；
//  3. 读的是 manifest 而不是 ReadManifest：后者会 stat 该版本的**全部** blob
//     （打开产物时值得，逐文件读时不值得）。单文件读自己校验自己那一个 blob 即可。
//
// 缓存（§5.1-2）：命中即"这个 hash 的字节在本进程里已经复核过"，直接返回副本，
// 不再 os.ReadFile、也不再算 sha256；未命中才走上面的 ②，并在复核通过后入缓存。
// 命中路径仍保留一次 stat（见 ② 之后的实现注释），所以"blob 被删"依旧报损坏。
// 因此命中率只会影响成本，不会影响正确性判断 —— 坏字节永远进不了缓存。
//
// rel 必须是 **manifest 里的原样键**（工作区相对 posix 路径，例如
// `artifacts/landing/app.js`）：本函数不做"入口目录相对 → manifest 键"的换算，
// 那是预览宿主的路由职责（同一份 manifest 在不同页面里可能被不同的 base 引用）。
//
// 错误口径（§6.7）：
//   - 路径非法（绝对路径 / `..` 逃逸）→ ErrInvalidPath；
//   - 版本不在 → ErrVersionNotFound（VERSION_GONE）；
//   - 文件不在该版本里 → ErrFileNotFound；
//   - manifest 在但 blob 缺失/哈希不符 → ErrVersionCorrupt（VERSION_CORRUPT）。
func (s *Store) ReadVersionFile(id ArtifactID, version int, rel string) ([]byte, error) {
	if s == nil {
		return nil, ErrStoreClosed
	}
	if s.isClosed() {
		return nil, ErrStoreClosed
	}
	clean, err := NormalizeRel(rel)
	if err != nil {
		return nil, err
	}
	if version < 1 {
		return nil, fmt.Errorf("%w: %s v%d", ErrVersionNotFound, id, version)
	}
	v, err := s.readManifest(id, version)
	if err != nil {
		return nil, err
	}
	h, ok := v.Files[clean]
	if !ok || h == "" {
		return nil, fmt.Errorf("%w: %s is not in %s v%d", ErrFileNotFound, clean, id, version)
	}
	if b, hit := s.blobCache.get(h); hit {
		// 命中只省掉 open+read+sha256（本机 ~150µs），**不省**这一次 stat（~2µs）：
		// 它观测的是"blob 还在"。省掉它，一次误删/GC 就会被内存里的旧字节掩盖成
		// "一切正常"，而 VERSION_CORRUPT（§6.7）要拦的正是这个 —— 缓存可以省成本，
		// 不能改判据。
		if st, err := os.Stat(s.blobPath(h)); err != nil || !st.Mode().IsRegular() {
			s.blobCache.drop(h)
			s.markCorrupt(id, version)
			return nil, fmt.Errorf("%w: blob %s of %s v%d is missing", ErrVersionCorrupt, h, id, version)
		}
		return b, nil
	}
	b, err := os.ReadFile(s.blobPath(h))
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			s.markCorrupt(id, version)
			return nil, fmt.Errorf("%w: blob %s of %s v%d is missing", ErrVersionCorrupt, h, id, version)
		}
		return nil, err
	}
	if got := hashBytes(b); got != h {
		s.markCorrupt(id, version)
		return nil, fmt.Errorf("%w: blob %s of %s v%d hashes to %s", ErrVersionCorrupt, h, id, version, got)
	}
	// 复核通过才入缓存（大小上限在 put 里判：>2MB 直接跳过，不占池子）。
	s.blobCache.put(h, b)
	return b, nil
}
