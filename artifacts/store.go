package artifacts

// store.go 版本库的磁盘形态（§5.3）与唯一写序（§5.7）。
//
// 目录（root = `<ws>/.artifacts`）：
//
//	index.json                    # 快照，journal 超过阈值时压缩生成
//	index.journal                 # 追加日志，每行一条 JSON，启动时回放
//	idx/bypath/<sha1%256>.json    # L2 反向索引分片（冷启动只读一个分片）
//	<id>/meta.json                # 产物元信息
//	<id>/v<N>/manifest.json       # 版本清单
//	<id>/v<N>/cover.webp          # 管理页封面（不进版本哈希）
//	<id>/v<N>/verify/*.png        # 自检截图（不进版本哈希）
//	blobs/<h[0:2]>/<h>            # 内容寻址，同 hash 只存一份
//	scratch/                      # 草稿区索引（7 天 GC，不进版本快照）
//
// 三条不能破的纪律（改这个文件前先读）：
//  1. **唯一写序**：blob → manifest → meta.json → journal → L1。任何一步失败都停在
//     "磁盘领先于索引"，由启动对账（reconcile）收口，绝不出现"索引指向不存在的内容"。
//  2. **版本号不回收**：publish 失败留下空洞是允许的（manifest 不存在 = 未提交）。
//  3. **请求路径不许 Walk**：所有查询走 L1（内存），冷路径走 L2 单分片，GC 才允许扫目录。

import (
	"bytes"
	"context"
	"crypto/sha1"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"
)

// 索引与存储的固定文件名（写死是刻意的：这些是磁盘契约，不是配置）。
const (
	indexFile    = "index.json"
	journalFile  = "index.journal"
	metaFile     = "meta.json"
	manifestFile = "manifest.json"
	blobsDir     = "blobs"
	byPathDir    = "idx/bypath" // 只用 / 拼：它是磁盘契约，不跟平台分隔符走
	scratchDir   = "scratch"
)

// 默认参数。写在这里而不是散在调用点，是为了让"这些数字是产品决策"可见：
const (
	// defaultCompactLines journal 超过 4096 行即压缩成 index.json（§5.7 / §20.6 指标 1
	// 就是按"journal 4096 行"建立的启动预算）。太小 = 频繁重写快照；太大 = 启动变慢。
	defaultCompactLines = 4096
	// defaultRetainedVersions 保留最近 10 版（§6.7 VERSION_GONE 的口径就是按这 10 版
	// 判"已回收"）+ 被引用版本。
	defaultRetainedVersions = 10
	// journalFlushEvery fsync 批量窗口：每 200ms 或 64 条一次（§5.7）。逐条 fsync 在
	// 机械盘/网络盘上会把 publish 拖到 10ms 级。
	journalFlushEvery = 200 * time.Millisecond
	journalFlushLines = 64
	// defaultGCInterval 后台 GC 的间隔。GC 是为了回收磁盘，不是为了让用户等，
	// 所以低频；单次预算 gcBudget 保证它不会长期占着 CPU（§5.7「单次 ≤200ms、可中断」）。
	defaultGCInterval = 10 * time.Minute
	gcBudget          = 200 * time.Millisecond
)

// PublishRequest 一次发布：把"产物区当前内容"落成一个版本。
//
// Files 的键是**工作区相对 posix 路径**（与 entry 同一坐标系），值直接是文件字节 ——
// 版本库自己做哈希与去重，调用方不需要（也不应该）先算哈希，否则两处哈希实现迟早漂移。
type PublishRequest struct {
	WSKey      string
	Entry      string
	Type       string
	Title      string
	Files      map[string][]byte
	DeclaredBy string
	Provenance *Provenance
}

// ErrEntryMissing 入口文件不在本次发布的文件集合里（§6.7 ENTRY_MISSING）。
var ErrEntryMissing = errors.New("entry missing")
var ErrStoreClosed = errors.New("artifact store closed")

// Option 构造选项（默认值就是生产口径；选项只给测试与宿主定制）。
type Option func(*Store)

// WithLogger 注入日志出口（默认丢弃）：journal 修复/对账/GC 这些"磁盘上发生了异常"
// 的事实必须能被看到，但库不该决定写到哪里。
func WithLogger(fn func(format string, args ...any)) Option {
	return func(s *Store) {
		if fn != nil {
			s.logf = fn
		}
	}
}

// WithCompactThreshold 改 journal 压缩阈值（测试用：无需写 4096 行就能覆盖压缩路径）。
func WithCompactThreshold(n int) Option {
	return func(s *Store) {
		if n > 0 {
			s.compactLines = n
		}
	}
}

// WithRetainedVersions 改保留版本数（测试用：无需 11 个版本就能覆盖 GC）。
func WithRetainedVersions(n int) Option {
	return func(s *Store) {
		if n > 0 {
			s.retain = n
		}
	}
}

// WithGCInterval 改后台 GC 间隔。WithGCInterval(0) 关闭后台 GC（只保留 Close 时的收尾），
// 让"GC 不参与"的读写用例不被后台删除干扰。
func WithGCInterval(d time.Duration) Option {
	return func(s *Store) {
		s.gcEvery = d
	}
}

// Store 一个版本库实例（一个 `<ws>/.artifacts` 一个）。
//
// 并发模型：
//   - s.mu（RWMutex）保护 L1 内存索引；读路径只用 RLock，写路径末尾才取 Lock；
//   - s.locks 给每个 artifact 一把锁：同一产物串行（版本号不会撞），不同产物并行；
//   - s.jmu 串行化 journal 文件写入（append 单行 + fsync 批量）。
type Store struct {
	root         string
	logf         func(format string, args ...any)
	compactLines int
	retain       int
	gcEvery      time.Duration

	mu     sync.RWMutex
	byID   map[ArtifactID]*Artifact
	byWS   map[string]map[ArtifactID]struct{}
	byPath map[string]ArtifactID // wsKey + "\x00" + entry
	// touched 本次启动里"回放/收编"触碰到的产物 id：这些的磁盘状态**确定变过**，
	// 必须在 Open 返回前对账完（数量 = journal 尾部行数，远小于总数）。
	touched   map[ArtifactID]struct{}
	auditDone chan struct{}

	// corrupt 版本级损坏标记（artifactID + "\x00" + version）。
	// 只放内存：它是"这次启动扫到 blob 缺失"的结论，重建成本很低（一次 stat），
	// 写进 index.json 反而会让坏记录活过用户重新 publish 的修复。
	corrupt map[string]bool

	jmu          sync.Mutex
	journal      *os.File
	journalLines int
	journalDirty bool

	lockMu sync.Mutex
	locks  map[ArtifactID]*sync.Mutex
	refs   map[string]struct{} // 外部引用（选区引用等）的版本键，GC 不回收

	gcMu sync.Mutex
	gc   *gcPass

	// compactCh 请求后台压缩的信号（容量 1 = 合并请求）。用通道而不是 go func()，
	// 是为了让后台 goroutine 成为**唯一**的压缩执行者 —— Close 时不必与临时
	// goroutine 抢 WaitGroup，也就不会出现 Add/Wait 竞争。
	compactCh chan struct{}

	bgCtx    context.Context
	bgCancel context.CancelFunc
	bgWG     sync.WaitGroup
	closed   bool
}

// Open 打开（必要时创建）一个版本库根目录。
//
// 启动顺序是 §5.7 的唯一答案：快照 → journal 回放 → 对账（含残行修复）→ 起后台
// （fsync 批处理 + GC）。顺序反了就会出现"对账把 journal 里已有的版本又当新发现"，
// 于是同一个版本被追加两次修复记录。
func Open(root string, opts ...Option) (*Store, error) {
	if strings.TrimSpace(root) == "" {
		return nil, errors.New("artifacts: root is empty")
	}
	abs, err := filepath.Abs(root)
	if err != nil {
		return nil, fmt.Errorf("artifacts: resolve root %q: %w", root, err)
	}
	s := &Store{
		root:         abs,
		logf:         func(string, ...any) {},
		compactLines: defaultCompactLines,
		retain:       defaultRetainedVersions,
		gcEvery:      defaultGCInterval,
		byID:         map[ArtifactID]*Artifact{},
		byWS:         map[string]map[ArtifactID]struct{}{},
		byPath:       map[string]ArtifactID{},
		corrupt:      map[string]bool{},
		locks:        map[ArtifactID]*sync.Mutex{},
		refs:         map[string]struct{}{},
		compactCh:    make(chan struct{}, 1),
		touched:      map[ArtifactID]struct{}{},
		auditDone:    make(chan struct{}),
	}
	for _, o := range opts {
		o(s)
	}
	for _, d := range []string{abs, filepath.Join(abs, blobsDir), filepath.Join(abs, byPathDir), filepath.Join(abs, scratchDir)} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			return nil, fmt.Errorf("artifacts: create %s: %w", d, err)
		}
	}
	if err := s.loadSnapshot(); err != nil {
		return nil, err
	}
	repairs, err := s.replayJournal()
	if err != nil {
		return nil, err
	}
	if err := s.recoverJournal(repairs); err != nil {
		return nil, err
	}
	s.reconcile()
	s.bgCtx, s.bgCancel = context.WithCancel(context.Background())
	s.bgWG.Add(1)
	go s.background()
	s.bgWG.Add(1)
	go s.auditLoop()
	return s, nil
}

// WaitAudit 等启动对账的后台部分跑完（ctx 取消即返回）。
//
// 为什么需要一个可见的"对账完成"信号：Open 只同步修"确定变过的那批"，其余在后台按
// 200ms 预算切片审计（见 reconcile 的注释）。管理页首屏/测试若要与磁盘完全一致，
// 就该等这个信号，而不是 sleep 一个魔数。
func (s *Store) WaitAudit(ctx context.Context) error {
	select {
	case <-s.auditDone:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// Close 停后台、冲一次 journal 并写一份快照（幂等）。
//
// 为什么 Close 要写快照：进程正常退出是最便宜的压缩时机（用户已经在关窗口，不差这几
// 毫秒），下次启动就能跳过成千上万行回放。写失败只是"下次启动慢一点"，不报错。
func (s *Store) Close() error {
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return nil
	}
	s.closed = true
	s.mu.Unlock()

	if s.bgCancel != nil {
		s.bgCancel()
	}
	s.bgWG.Wait()

	_ = s.compactLocked()
	s.jmu.Lock()
	defer s.jmu.Unlock()
	if s.journal != nil {
		_ = s.journal.Sync()
		err := s.journal.Close()
		s.journal = nil
		return err
	}
	return nil
}

// Root 版本库根目录（绝对路径），供宿主定位 blob/封面等文件。
func (s *Store) Root() string { return s.root }

// ——————————————————————————— 读路径（只读 L1） ———————————————————————————

// List 按 wsKey 列产物（只读 L1，§5.6：O(1) 取桶 + 一次排序）。
//
// 排序口径固定为 updated desc、id asc：管理页默认就是"最近改过的在上面"，
// 把排序放在库里（而不是只由命令面做）保证不同调用方看到同一个顺序。
func (s *Store) List(wsKey string) ([]Artifact, error) {
	if strings.TrimSpace(wsKey) == "" {
		return nil, errors.New("artifacts: wsKey is empty")
	}
	s.mu.RLock()
	ids := s.byWS[wsKey]
	out := make([]Artifact, 0, len(ids))
	for id := range ids {
		if a := s.byID[id]; a != nil {
			out = append(out, *a)
		}
	}
	s.mu.RUnlock()
	sort.Slice(out, func(i, j int) bool {
		if !out[i].UpdatedAt.Equal(out[j].UpdatedAt) {
			return out[i].UpdatedAt.After(out[j].UpdatedAt)
		}
		return out[i].ID < out[j].ID
	})
	return out, nil
}

// Get 取单个产物元信息（不存在返回 ErrArtifactNotFound，调用方据此给 NOT_FOUND 而不是空对象）。
func (s *Store) Get(id ArtifactID) (Artifact, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	a := s.byID[id]
	if a == nil {
		return Artifact{}, ErrArtifactNotFound
	}
	return *a, nil
}

// LookupPath 按 (wsKey, 产物区相对路径) 找产物 id：先 L1，未命中再读 L2 单分片。
//
// 为什么要 L2：跨进程/冷启动时 L1 可能还没载到这条记录（例如另一实例刚 publish），
// 而"这个路径是哪个产物"是管理页与文件卡片的第一个问题，不能靠扫目录回答。
func (s *Store) LookupPath(wsKey, relPath string) (ArtifactID, bool) {
	rel, err := NormalizeRel(relPath)
	if err != nil {
		return "", false
	}
	key := pathKey(wsKey, rel)
	s.mu.RLock()
	if id, ok := s.byPath[key]; ok {
		s.mu.RUnlock()
		return id, true
	}
	s.mu.RUnlock()
	shard, err := s.readShard(wsKey, rel)
	if err != nil {
		return "", false
	}
	id, ok := shard[key]
	if !ok || id == "" {
		return "", false
	}
	return id, true
}

// Versions 列出一个产物**磁盘上存在的**版本（升序）。
//
// 为什么不从 L1 推：Latest 只是一个数字，中间版本可能在 GC 里被回收（VERSION_GONE）。
// 详情抽屉要画的是"现在真正能打开的版本"，所以必须以磁盘为准。
func (s *Store) Versions(id ArtifactID) ([]ArtifactVersion, error) {
	if _, err := s.Get(id); err != nil {
		return nil, err
	}
	nums := s.versionsOnDisk(id)
	out := make([]ArtifactVersion, 0, len(nums))
	for _, v := range nums {
		mv, err := s.readManifest(id, v)
		if err != nil {
			continue // 目录在但 manifest 坏了：不列出来，读它本来也只能得到 VERSION_CORRUPT
		}
		out = append(out, mv)
	}
	return out, nil
}

// ManifestPath 版本清单的绝对路径（宿主读 verify/封面时不必自己拼目录结构）。
func (s *Store) ManifestPath(id ArtifactID, version int) string {
	return filepath.Join(s.versionDir(id, version), manifestFile)
}

// ReadManifest 读某个版本的清单；blob 缺失时返回 ErrVersionCorrupt（不是 404）。
//
// 这是"打开产物"的唯一入口，所以在**读**的时候校验一次 blob 存在性：在启动对账里
// 全量校验 10k×20 个 blob 会吃掉启动预算，而真正需要知道"坏了"的时刻就是现在。
func (s *Store) ReadManifest(id ArtifactID, version int) (ArtifactVersion, error) {
	v, err := s.readManifest(id, version)
	if err != nil {
		return v, err
	}
	if missing := s.firstMissingBlob(v); missing != "" {
		s.markCorrupt(id, version)
		return v, fmt.Errorf("%w: blob %s of %s v%d is missing", ErrVersionCorrupt, missing, id, version)
	}
	return v, nil
}

// VersionCorrupt 该版本在这次进程生命周期内是否被判定为损坏（管理页据此置灰/告警）。
func (s *Store) VersionCorrupt(id ArtifactID, version int) bool {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.corrupt[corruptKey(id, version)]
}

// CoverPath 返回某个版本的封面文件路径（不存在返回 false）。
//
// 为什么要试多个扩展名：封面格式由截图编码器决定（webp 优先，编码器不可用时退 png），
// 调用方不该被"必须知道当时存的是哪种格式"绑架。
func (s *Store) CoverPath(id ArtifactID, version int) (string, bool) {
	dir := s.versionDir(id, version)
	for _, ext := range []string{"webp", "png", "jpg", "jpeg", "svg"} {
		p := filepath.Join(dir, "cover."+ext)
		if st, err := os.Stat(p); err == nil && st.Mode().IsRegular() {
			return p, true
		}
	}
	return "", false
}

// CoverBytes 读封面字节（不存在返回 ErrVersionNotFound，让调用方区分"还没生成"与"读失败"）。
func (s *Store) CoverBytes(id ArtifactID, version int) ([]byte, error) {
	p, ok := s.CoverPath(id, version)
	if !ok {
		return nil, ErrVersionNotFound
	}
	return os.ReadFile(p)
}

// VerifyShots 列出某版本目录 `verify/` 下的自检截图文件名（缺失 = 空，不是错误）。
//
// 空是正常状态：自检是 §15 的功能，Phase 1 可能还没跑过；把"没跑过"报成错误会让
// 详情抽屉在每次打开时都显示一条红字。
func (s *Store) VerifyShots(id ArtifactID, version int) []string {
	entries, err := os.ReadDir(filepath.Join(s.versionDir(id, version), "verify"))
	if err != nil {
		return nil
	}
	out := make([]string, 0, len(entries))
	for _, e := range entries {
		if e.Type().IsRegular() {
			out = append(out, e.Name())
		}
	}
	sort.Strings(out)
	return out
}

// ——————————————————————————— 写路径 ———————————————————————————

// Publish 把一份文件集合落成一个新版本（§5.7 唯一写序）。
//
// 幂等短路：版本哈希与 Latest 相同就直接返回现有版本，**不新建目录、不写 journal**
// ——"又 publish 了一次没改任何东西"不该在历史里留下一个空版本。
func (s *Store) Publish(req PublishRequest) (Artifact, ArtifactVersion, error) {
	if s.isClosed() {
		return Artifact{}, ArtifactVersion{}, ErrStoreClosed
	}
	wsKey := strings.TrimSpace(req.WSKey)
	if wsKey == "" {
		return Artifact{}, ArtifactVersion{}, errors.New("artifacts: publish requires wsKey (every artifact must be workspace-scoped)")
	}
	entry, err := NormalizeRel(req.Entry)
	if err != nil {
		return Artifact{}, ArtifactVersion{}, err
	}
	if len(req.Files) == 0 {
		return Artifact{}, ArtifactVersion{}, errors.New("artifacts: publish requires at least one file")
	}
	hashes := make(map[string]string, len(req.Files))
	contents := make(map[string][]byte, len(req.Files))
	var total int64
	for p, c := range req.Files {
		rel, err := NormalizeRel(p)
		if err != nil {
			return Artifact{}, ArtifactVersion{}, err
		}
		h := hashBytes(c)
		hashes[rel] = h
		contents[h] = c
		total += int64(len(c))
	}
	if _, ok := hashes[entry]; !ok {
		return Artifact{}, ArtifactVersion{}, fmt.Errorf("%w: %s is not in the published file set", ErrEntryMissing, entry)
	}
	typ := strings.TrimSpace(req.Type)
	if typ == "" {
		typ = InferType(entry)
	}
	if !ValidType(typ) {
		return Artifact{}, ArtifactVersion{}, fmt.Errorf("artifacts: type %q is not in the §6.8 enum", typ)
	}
	declaredBy := strings.TrimSpace(req.DeclaredBy)
	if declaredBy == "" {
		declaredBy = DeclaredByTool
	}
	id := NewArtifactID(wsKey, entry)

	unlock := s.lockID(id)
	defer unlock()

	var prev *Artifact
	s.mu.RLock()
	if a := s.byID[id]; a != nil {
		cp := *a
		prev = &cp
	}
	s.mu.RUnlock()

	vid := VersionID(hashes)
	if prev != nil && prev.Latest > 0 {
		if mv, err := s.readManifest(id, prev.Latest); err == nil && mv.VersionID == vid {
			return *prev, mv, nil // 幂等短路：内容一字不差
		}
	}

	now := time.Now().UTC()
	art := Artifact{
		ID:         id,
		WSKey:      wsKey,
		Entry:      entry,
		Type:       typ,
		DeclaredBy: declaredBy,
		Provenance: req.Provenance,
		CreatedAt:  now,
	}
	if prev != nil {
		art = *prev
		art.Type = typ
		art.DeclaredBy = declaredBy
		if req.Provenance != nil {
			art.Provenance = req.Provenance
		}
		if art.CreatedAt.IsZero() {
			art.CreatedAt = now
		}
	}
	art.Latest = 1
	if prev != nil {
		art.Latest = prev.Latest + 1
	}
	// 标题只在"没给"且"还没有"时用默认名：rename 过的标题必须活过后续 publish，
	// 否则用户每次重新发布都要再改一次名字。
	if t := strings.TrimSpace(req.Title); t != "" {
		art.Title = t
	} else if strings.TrimSpace(art.Title) == "" {
		art.Title = defaultTitle(entry)
	}
	art.FileCount = len(hashes)
	art.TotalBytes = total
	art.EntryMissing = false
	art.UpdatedAt = now
	if err := art.Validate(); err != nil {
		return Artifact{}, ArtifactVersion{}, err
	}

	// ① blob：同 hash 跳过（内容寻址 = 天然去重，"没改的文件不产生新字节"）。
	for h, c := range contents {
		if err := s.writeBlob(h, c); err != nil {
			return Artifact{}, ArtifactVersion{}, err
		}
	}
	// ② manifest（原子写，§5.7：写一半的清单不存在）
	ver := ArtifactVersion{
		ArtifactID: id,
		Version:    art.Latest,
		VersionID:  vid,
		Entry:      entry,
		Files:      hashes,
		TotalBytes: total,
		Kind:       KindSnapshot,
		CreatedAt:  now,
	}
	if err := s.writeManifest(ver); err != nil {
		return Artifact{}, ArtifactVersion{}, err
	}
	// ③ meta.json（单产物单文件，读隔离）
	if err := s.writeMeta(art); err != nil {
		return Artifact{}, ArtifactVersion{}, err
	}
	// ④ journal + ⑤ L1：两者必须在同一把写锁里，否则上一次 journal 与 L1 之间
	// 可能插进一次压缩（快照 + 截断），把这行日志连同它的版本一起丢掉。
	s.mu.Lock()
	if err := s.appendJournal(journalRecord{Op: opPut, ID: id, Artifact: &art, TS: now}); err != nil {
		s.mu.Unlock()
		return Artifact{}, ArtifactVersion{}, err
	}
	s.indexPut(&art)
	s.mu.Unlock()

	s.writeShard(wsKey, entry, id)
	s.clearCorrupt(id, art.Latest)
	return art, ver, nil
}

// Rename 只改 Title（不改路径/ID/版本，§6.6）。
//
// 为什么只允许改 Title：ID 由 (wsKey, entry) 派生，entry 是产物区的真实路径。
// 允许改 entry 等于允许"发明一个磁盘上不存在的产物"，而版本库不是真相源。
func (s *Store) Rename(id ArtifactID, title string) error {
	if s.isClosed() {
		return ErrStoreClosed
	}
	title = strings.TrimSpace(title)
	if title == "" {
		return errors.New("artifacts: title is empty")
	}
	if len([]rune(title)) > 200 {
		return errors.New("artifacts: title is longer than 200 characters")
	}
	unlock := s.lockID(id)
	defer unlock()

	s.mu.RLock()
	cur := s.byID[id]
	var art Artifact
	if cur != nil {
		art = *cur
	}
	s.mu.RUnlock()
	if cur == nil {
		return ErrArtifactNotFound
	}
	art.Title = title
	art.UpdatedAt = time.Now().UTC()
	if err := s.writeMeta(art); err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.appendJournal(journalRecord{Op: opRename, ID: id, Title: title, TS: art.UpdatedAt}); err != nil {
		return err
	}
	s.indexPut(&art) // byPath 不变（entry 没变），但时间戳要进 L1
	return nil
}

// SetEntryMissing 记录"入口文件在磁盘上已经不存在"（§5.2 v2.7 字段）。
//
// 入口存在性是**工作区**的事实（产物区），版本库里看不出来 —— 只有宿主知道 ws 根，
// 所以由宿主判定、版本库记录，管理页才有稳定的告警依据。
func (s *Store) SetEntryMissing(id ArtifactID, missing bool) error {
	unlock := s.lockID(id)
	defer unlock()
	s.mu.RLock()
	cur := s.byID[id]
	var art Artifact
	if cur != nil {
		art = *cur
	}
	s.mu.RUnlock()
	if cur == nil {
		return ErrArtifactNotFound
	}
	if art.EntryMissing == missing {
		return nil
	}
	art.EntryMissing = missing
	if err := s.writeMeta(art); err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.appendJournal(journalRecord{Op: opPut, ID: id, Artifact: &art, TS: time.Now().UTC()}); err != nil {
		return err
	}
	s.indexPut(&art)
	return nil
}

// Delete 删除一个产物的**版本库**（默认保留产物区源码）。
//
// 参数的三层意思（§6.6）：
//   - 默认只删 `.artifacts/<id>/`：用户点"删除"通常是想让卡片消失，而不是想删掉自己
//     磁盘上的文件；
//   - deleteFiles=true 时通过 removeSource 回到宿主删源码 —— **版本库不自己删工作区文件**，
//     因为路径越界校验、目录边界（入口的父目录）都在宿主那一侧；
//   - blob 只有引用计数为 0 才删（别的产物共用同一份内容很常见，比如同一张图）。
func (s *Store) Delete(id ArtifactID, deleteFiles bool, removeSource func(rel string) error) error {
	if s.isClosed() {
		return ErrStoreClosed
	}
	unlock := s.lockID(id)
	defer unlock()

	s.mu.RLock()
	cur := s.byID[id]
	var art Artifact
	if cur != nil {
		art = *cur
	}
	s.mu.RUnlock()
	if cur == nil {
		return ErrArtifactNotFound
	}

	if deleteFiles && removeSource != nil {
		files := []string{art.Entry}
		if mv, err := s.readManifest(id, art.Latest); err == nil {
			files = mv.FilePaths()
		}
		for _, rel := range files {
			if err := removeSource(rel); err != nil {
				// 源码删不掉就**不要**动版本库：否则用户会看到"卡片没了但文件还在"，
				// 再也找不到入口去删它们。
				return fmt.Errorf("artifacts: remove source %s: %w", rel, err)
			}
		}
	}

	if err := os.RemoveAll(filepath.Join(s.root, string(id))); err != nil {
		return fmt.Errorf("artifacts: remove %s: %w", id, err)
	}
	s.mu.Lock()
	if err := s.appendJournal(journalRecord{Op: opDelete, ID: id, TS: time.Now().UTC()}); err != nil {
		s.mu.Unlock()
		return err
	}
	s.indexDelete(id)
	delete(s.corrupt, corruptKey(id, art.Latest))
	s.mu.Unlock()

	s.dropShard(art.WSKey, art.Entry)
	// blob 回收走统一的 mark-sweep（引用计数为 0 才删）；预算内跑不完就留给后台。
	s.runGC(gcBudget)
	return nil
}

// SetCover 记录某版本的封面：把已经进 blob 的图片落到 `<id>/v<N>/cover.<ext>` 并更新 meta。
//
// 为什么封面也是 blob：截图字节在写进版本目录前先做一次哈希，天然带来"同一张图不重复
// 存"与"封面内容可校验"，也让预览服务能按 hash 做缓存键。
func (s *Store) SetCover(id ArtifactID, version int, hash, ext string) error {
	if s.isClosed() {
		return ErrStoreClosed
	}
	hash = strings.TrimSpace(hash)
	ext = strings.TrimPrefix(strings.ToLower(strings.TrimSpace(ext)), ".")
	if len(hash) != 64 || ext == "" {
		return errors.New("artifacts: SetCover needs a 64-char blob hash and a file extension")
	}
	unlock := s.lockID(id)
	defer unlock()

	s.mu.RLock()
	cur := s.byID[id]
	art := Artifact{}
	if cur != nil {
		art = *cur
	}
	s.mu.RUnlock()
	if cur == nil {
		return ErrArtifactNotFound
	}
	src, err := os.ReadFile(s.blobPath(hash))
	if err != nil {
		return fmt.Errorf("artifacts: cover blob %s: %w", hash, err)
	}
	if err := os.MkdirAll(s.versionDir(id, version), 0o700); err != nil {
		return err
	}
	if err := s.writeAtomic(filepath.Join(s.versionDir(id, version), "cover."+ext), src); err != nil {
		return err
	}
	art.CoverVersion = version
	art.CoverHash = hash
	if err := s.writeMeta(art); err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.appendJournal(journalRecord{Op: opCover, ID: id, CoverVersion: version, CoverHash: hash, TS: time.Now().UTC()}); err != nil {
		return err
	}
	s.indexPut(&art)
	return nil
}

// PutCover 存封面字节（hash → blob → SetCover），返回封面内容哈希。
func (s *Store) PutCover(id ArtifactID, version int, data []byte, ext string) (string, error) {
	if len(data) == 0 {
		return "", errors.New("artifacts: cover image is empty")
	}
	h := hashBytes(data)
	if err := s.writeBlob(h, data); err != nil {
		return "", err
	}
	if err := s.SetCover(id, version, h, ext); err != nil {
		return "", err
	}
	return h, nil
}

// SetVersionReferenced 标记/取消标记"外部引用了这个版本"（选区引用、固定版本等）。
//
// 保留策略是"最近 10 版 + 被引用版本"：没有这个钩子，用户引用着的版本会在第 11 次
// publish 之后被 GC 悄悄回收，前端拿 VERSION_GONE 也解释不清"谁删的"。
func (s *Store) SetVersionReferenced(id ArtifactID, version int, referenced bool) {
	s.lockMu.Lock()
	defer s.lockMu.Unlock()
	key := corruptKey(id, version)
	if referenced {
		s.refs[key] = struct{}{}
	} else {
		delete(s.refs, key)
	}
}

// ——————————————————————————— 磁盘原语 ———————————————————————————

func (s *Store) metaPath(id ArtifactID) string { return filepath.Join(s.root, string(id), metaFile) }

func (s *Store) versionDir(id ArtifactID, v int) string {
	return filepath.Join(s.root, string(id), fmt.Sprintf("v%d", v))
}

func (s *Store) manifestPath(id ArtifactID, v int) string {
	return filepath.Join(s.versionDir(id, v), manifestFile)
}

func (s *Store) blobPath(h string) string {
	if len(h) < 2 {
		return filepath.Join(s.root, blobsDir, "xx", h)
	}
	return filepath.Join(s.root, blobsDir, h[:2], h)
}

// writeAtomic 同目录临时文件 + rename（读者永远看到完整文件）。
//
// 为什么**不** fsync（与 internal/atomicfile 的差别，故意的）：一次 publish 要落
// blob + manifest + meta + 分片 4 个文件，逐文件 fsync 在本机实测 6ms/次 ⇒ 单次
// publish 24ms，直接违反 §20.6「写放大 ≤3 文件」背后的性能意图。
// 代价是有界的：掉电可能丢最近一次 publish 的**索引**，但
//   - journal 行最后由 Close/压缩时 fsync，且
//   - blob 用内容哈希校验，缺了就是 VERSION_CORRUPT（重新发布即可修复），
//   - 启动对账以 meta.json 为 Latest 权威。
//
// 也就是说：不 fsync 丢的是"最近的可见性"，不是"数据的正确性"。
func (s *Store) writeAtomic(p string, b []byte) error {
	dir := filepath.Dir(p)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, ".tmp-*")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	defer func() {
		tmp.Close()
		os.Remove(tmpName) // rename 成功后已不存在，清理调用无害
	}()
	if err := tmp.Chmod(0o600); err != nil {
		return err
	}
	if _, err := tmp.Write(b); err != nil {
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmpName, p)
}

func (s *Store) writeBlob(h string, data []byte) error {
	p := s.blobPath(h)
	if st, err := os.Stat(p); err == nil && st.Mode().IsRegular() {
		return nil // 同 hash 跳过（§5.7 写放大 ≤3）
	}
	return s.writeAtomic(p, data)
}

func (s *Store) writeManifest(v ArtifactVersion) error {
	if err := v.Validate(); err != nil {
		return err
	}
	b, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return err
	}
	return s.writeAtomic(s.manifestPath(v.ArtifactID, v.Version), b)
}

func (s *Store) writeMeta(a Artifact) error {
	if err := a.Validate(); err != nil {
		return err
	}
	b, err := json.MarshalIndent(a, "", "  ")
	if err != nil {
		return err
	}
	return s.writeAtomic(s.metaPath(a.ID), b)
}

func (s *Store) readManifest(id ArtifactID, v int) (ArtifactVersion, error) {
	var mv ArtifactVersion
	b, err := os.ReadFile(s.manifestPath(id, v))
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return mv, ErrVersionNotFound
		}
		return mv, err
	}
	if err := json.Unmarshal(b, &mv); err != nil {
		return ArtifactVersion{}, fmt.Errorf("%w: manifest of %s v%d: %v", ErrVersionCorrupt, id, v, err)
	}
	return mv, nil
}

func (s *Store) readMeta(id ArtifactID) (Artifact, error) {
	var a Artifact
	b, err := os.ReadFile(s.metaPath(id))
	if err != nil {
		return a, err
	}
	if err := json.Unmarshal(b, &a); err != nil {
		return Artifact{}, fmt.Errorf("artifacts: meta of %s: %w", id, err)
	}
	if err := a.Validate(); err != nil {
		return Artifact{}, err
	}
	return a, nil
}

// versionsOnDisk 一个产物目录下真实存在的版本号（升序）。
func (s *Store) versionsOnDisk(id ArtifactID) []int {
	entries, err := os.ReadDir(filepath.Join(s.root, string(id)))
	if err != nil {
		return nil
	}
	var out []int
	for _, e := range entries {
		if !e.IsDir() || !strings.HasPrefix(e.Name(), "v") {
			continue
		}
		var n int
		if _, err := fmt.Sscanf(e.Name(), "v%d", &n); err != nil || n < 1 {
			continue
		}
		if st, err := os.Stat(s.manifestPath(id, n)); err != nil || !st.Mode().IsRegular() {
			continue
		}
		out = append(out, n)
	}
	sort.Ints(out)
	return out
}

func (s *Store) firstMissingBlob(v ArtifactVersion) string {
	for _, h := range v.Files {
		if st, err := os.Stat(s.blobPath(h)); err != nil || !st.Mode().IsRegular() {
			return h
		}
	}
	return ""
}

// ——————————————————————————— L1 索引 ———————————————————————————

func pathKey(wsKey, rel string) string { return wsKey + "\x00" + rel }

func corruptKey(id ArtifactID, v int) string { return string(id) + "\x00" + fmt.Sprint(v) }

func (s *Store) indexPut(a *Artifact) {
	if old := s.byID[a.ID]; old != nil && old.Entry != a.Entry {
		delete(s.byPath, pathKey(old.WSKey, old.Entry))
	}
	s.byID[a.ID] = a
	bucket := s.byWS[a.WSKey]
	if bucket == nil {
		bucket = map[ArtifactID]struct{}{}
		s.byWS[a.WSKey] = bucket
	}
	bucket[a.ID] = struct{}{}
	s.byPath[pathKey(a.WSKey, a.Entry)] = a.ID
}

func (s *Store) indexDelete(id ArtifactID) {
	a := s.byID[id]
	if a == nil {
		return
	}
	delete(s.byID, id)
	if bucket := s.byWS[a.WSKey]; bucket != nil {
		delete(bucket, id)
		if len(bucket) == 0 {
			delete(s.byWS, a.WSKey)
		}
	}
	delete(s.byPath, pathKey(a.WSKey, a.Entry))
}

func (s *Store) markCorrupt(id ArtifactID, v int) {
	s.mu.Lock()
	s.corrupt[corruptKey(id, v)] = true
	s.mu.Unlock()
}

func (s *Store) clearCorrupt(id ArtifactID, v int) {
	s.mu.Lock()
	delete(s.corrupt, corruptKey(id, v))
	s.mu.Unlock()
}

func (s *Store) isClosed() bool {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.closed
}

// lockID 取某个产物的互斥锁（per-id mutex，§5.7：同一产物串行，不同产物并行）。
func (s *Store) lockID(id ArtifactID) func() {
	s.lockMu.Lock()
	l := s.locks[id]
	if l == nil {
		l = &sync.Mutex{}
		s.locks[id] = l
	}
	s.lockMu.Unlock()
	l.Lock()
	return l.Unlock
}

// ——————————————————————————— L2 分片 ———————————————————————————

// shardIndex 分片号 = sha1(wsKey\0rel) % 256（§5.6）。
func shardIndex(wsKey, rel string) int {
	sum := sha1.Sum([]byte(wsKey + "\x00" + rel))
	return int(sum[0])
}

func (s *Store) shardPath(wsKey, rel string) string {
	return filepath.Join(s.root, byPathDir, fmt.Sprintf("%d.json", shardIndex(wsKey, rel)))
}

func (s *Store) readShard(wsKey, rel string) (map[string]ArtifactID, error) {
	out := map[string]ArtifactID{}
	b, err := os.ReadFile(s.shardPath(wsKey, rel))
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return out, nil
		}
		return nil, err
	}
	if err := json.Unmarshal(b, &out); err != nil {
		// 分片是可重建的派生数据：坏了就当空，下次 publish 重写。
		s.logf("artifacts: shard %s is corrupt (%v), treating as empty", s.shardPath(wsKey, rel), err)
		return map[string]ArtifactID{}, nil
	}
	return out, nil
}

// writeShard 更新一个分片。失败只记日志：L1 是权威，L2 只是冷启动加速，
// 为它让一次成功的 publish 返回失败是错的取舍。
func (s *Store) writeShard(wsKey, entry string, id ArtifactID) {
	shard, err := s.readShard(wsKey, entry)
	if err != nil {
		s.logf("artifacts: read shard for %s: %v", entry, err)
		return
	}
	shard[pathKey(wsKey, entry)] = id
	b, err := json.Marshal(shard)
	if err != nil {
		s.logf("artifacts: marshal shard for %s: %v", entry, err)
		return
	}
	if err := s.writeAtomic(s.shardPath(wsKey, entry), b); err != nil {
		s.logf("artifacts: write shard for %s: %v", entry, err)
	}
}

func (s *Store) dropShard(wsKey, entry string) {
	shard, err := s.readShard(wsKey, entry)
	if err != nil {
		return
	}
	key := pathKey(wsKey, entry)
	if _, ok := shard[key]; !ok {
		return
	}
	delete(shard, key)
	b, err := json.Marshal(shard)
	if err != nil {
		return
	}
	if err := s.writeAtomic(s.shardPath(wsKey, entry), b); err != nil {
		s.logf("artifacts: drop shard entry %s: %v", entry, err)
	}
}

// ——————————————————————————— journal ———————————————————————————

const (
	opPut    = "put"
	opDelete = "delete"
	opRename = "rename"
	opCover  = "cover"
)

// journalRecord 一行日志。字段是**向前兼容**的取舍：
//   - put 带整份 Artifact（回放不需要再读 meta.json，启动就是纯顺序 IO）；
//   - delete/rename/cover 只带增量（省体积，且这些操作不影响 entry/files）。
type journalRecord struct {
	Op           string     `json:"op"`
	ID           ArtifactID `json:"id"`
	Artifact     *Artifact  `json:"artifact,omitempty"`
	Title        string     `json:"title,omitempty"`
	CoverVersion int        `json:"cover_version,omitempty"`
	CoverHash    string     `json:"cover_hash,omitempty"`
	TS           time.Time  `json:"ts"`
}

func (s *Store) openJournal() error {
	f, err := os.OpenFile(filepath.Join(s.root, journalFile), os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		return fmt.Errorf("artifacts: open journal: %w", err)
	}
	s.journal = f
	return nil
}

// appendJournal 追加一行并（必要时）请求后台压缩。调用方必须持有 s.mu 写锁 ——
// 见 Publish 的 ④⑤ 注释：journal 与 L1 的顺序不能被打断。
func (s *Store) appendJournal(rec journalRecord) error {
	b, err := json.Marshal(rec)
	if err != nil {
		return err
	}
	b = append(b, '\n')
	s.jmu.Lock()
	if s.journal == nil {
		s.jmu.Unlock()
		return ErrStoreClosed
	}
	if _, err := s.journal.Write(b); err != nil {
		s.jmu.Unlock()
		return fmt.Errorf("artifacts: append journal: %w", err)
	}
	s.journalLines++
	s.journalDirty = true
	lines := s.journalLines
	// 每 64 条内联 fsync 一次（§5.7 的"每 200ms 或 64 条"）：纯靠定时器的话，
	// 崩溃最多丢 200ms 的 publish，而这个数在"用户刚点了发布就断电"的场景下太随机。
	if lines%journalFlushLines == 0 {
		if err := s.journal.Sync(); err != nil {
			s.logf("artifacts: journal fsync: %v", err)
		} else {
			s.journalDirty = false
		}
	}
	s.jmu.Unlock()

	if lines > s.compactLines {
		select {
		case s.compactCh <- struct{}{}:
			s.logf("artifacts: journal reached %d lines, scheduling compaction", lines)
		default: // 已有一个待执行的压缩请求，合并即可
		}
	}
	return nil
}

func (s *Store) flushJournal() {
	s.jmu.Lock()
	defer s.jmu.Unlock()
	if s.journal == nil || !s.journalDirty {
		return
	}
	if err := s.journal.Sync(); err != nil {
		s.logf("artifacts: journal fsync: %v", err)
		return
	}
	s.journalDirty = false
}

// compactBackground 后台压缩：快照 → 截断 journal。
//
// 崩溃安全性：两步之间挂掉只会让"已经进了快照的记录"在 journal 里**再出现一次**，
// 回放是幂等 upsert，所以最坏结果是多一层 IO，不是数据错乱。
func (s *Store) compactBackground() {
	if err := s.compactLocked(); err != nil {
		s.logf("artifacts: compact journal: %v", err)
	}
}

// compactLocked 写快照并截断 journal（持 s.mu 写锁，见上面关于顺序的说明）。
func (s *Store) compactLocked() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.journal == nil {
		return nil
	}
	arts := make([]*Artifact, 0, len(s.byID))
	for _, a := range s.byID {
		cp := *a
		arts = append(arts, &cp)
	}
	sort.Slice(arts, func(i, j int) bool { return arts[i].ID < arts[j].ID })
	snap := indexSnapshot{Version: 1, SavedAt: time.Now().UTC(), Artifacts: arts}
	b, err := json.Marshal(snap)
	if err != nil {
		return err
	}
	if err := s.writeAtomic(filepath.Join(s.root, indexFile), b); err != nil {
		return err
	}
	s.jmu.Lock()
	defer s.jmu.Unlock()
	// 截断必须走同一把 journal 锁：交换文件句柄期间不能有 append 落在旧句柄上。
	if err := s.journal.Truncate(0); err != nil {
		return err
	}
	if _, err := s.journal.Seek(0, io.SeekStart); err != nil {
		return err
	}
	s.journalLines = 0
	s.journalDirty = false
	return nil
}

type indexSnapshot struct {
	Version   int         `json:"version"`
	SavedAt   time.Time   `json:"saved_at"`
	Artifacts []*Artifact `json:"artifacts"`
}

func (s *Store) loadSnapshot() error {
	b, err := os.ReadFile(filepath.Join(s.root, indexFile))
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		return fmt.Errorf("artifacts: read index: %w", err)
	}
	var snap indexSnapshot
	if err := json.Unmarshal(b, &snap); err != nil {
		// 快照坏了不能拒绝启动：journal 与 meta.json 还在，最坏是"少数产物暂时不可见"，
		// 而启动失败会让用户连管理页都打不开（连修都无从修）。
		s.logf("artifacts: index.json is corrupt (%v), falling back to journal replay", err)
		return nil
	}
	for _, a := range snap.Artifacts {
		if a == nil {
			continue
		}
		if err := a.Validate(); err != nil {
			s.logf("artifacts: skip invalid index entry %q: %v", a.ID, err)
			continue
		}
		s.indexPut(a)
	}
	return nil
}

// replayJournal 回放追加日志，返回"被丢弃的行数"（撕裂/非法行）。
//
// 为什么按行校验而不是只看最后一行：完整行也可能在 fsync 前被撕裂（写完但没同步、
// 进程被杀），丢一行坏行比让整个索引错位安全。
func (s *Store) replayJournal() (int, error) {
	b, err := os.ReadFile(filepath.Join(s.root, journalFile))
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return 0, nil
		}
		return 0, fmt.Errorf("artifacts: read journal: %w", err)
	}
	lines := bytes.Split(b, []byte("\n"))
	// 末尾以 '\n' 结尾时 Split 会多出一个空串，那是正常的行尾，不是残行。
	if len(lines) > 0 && len(lines[len(lines)-1]) == 0 {
		lines = lines[:len(lines)-1]
	}
	dropped := 0
	for _, line := range lines {
		if len(bytes.TrimSpace(line)) == 0 {
			dropped++
			continue
		}
		var rec journalRecord
		if err := json.Unmarshal(line, &rec); err != nil {
			dropped++
			continue
		}
		if err := s.applyJournal(rec); err != nil {
			dropped++
		}
	}
	return dropped, nil
}

// applyJournal 把一条记录灌进 L1（幂等 upsert：重复回放同一行不产生第二份数据）。
func (s *Store) applyJournal(rec journalRecord) error {
	switch rec.Op {
	case opPut:
		if rec.Artifact == nil {
			return errors.New("put record without artifact")
		}
		if err := rec.Artifact.Validate(); err != nil {
			return err
		}
		a := *rec.Artifact
		s.indexPut(&a)
		s.touched[idOr(rec.ID, a.ID)] = struct{}{}
	case opDelete:
		if rec.ID == "" {
			return errors.New("delete record without id")
		}
		s.indexDelete(rec.ID)
	case opRename:
		a := s.byID[rec.ID]
		if a == nil {
			return errors.New("rename record for unknown artifact")
		}
		cp := *a
		cp.Title = rec.Title
		s.indexPut(&cp)
		s.touched[rec.ID] = struct{}{}
	case opCover:
		a := s.byID[rec.ID]
		if a == nil {
			return errors.New("cover record for unknown artifact")
		}
		cp := *a
		cp.CoverVersion = rec.CoverVersion
		cp.CoverHash = rec.CoverHash
		s.indexPut(&cp)
		s.touched[rec.ID] = struct{}{}
	default:
		return fmt.Errorf("unknown journal op %q", rec.Op)
	}
	return nil
}

// recoverJournal 把 journal 重写成"只含合法行"的形态（丢弃的行已记日志）。
//
// 为什么必须真重写而不是"下次压缩顺手清掉"：残行会让后续每次启动都重新丢一遍，
// 而丢的可能是**中间**的一行（不是尾巴）——那意味着一个知情的修复动作永远不发
// 确认信号，review 时无从判断到底修复了什么。
func (s *Store) recoverJournal(dropped int) error {
	// 先开句柄再谈修复：compactLocked 通过这个句柄截断 journal。
	if err := s.openJournal(); err != nil {
		return err
	}
	if dropped == 0 {
		return nil
	}
	s.logf("artifacts: journal_repaired: dropped %d unreadable line(s)", dropped)
	// 回放后的 L1 就是真相：直接压缩成全量快照并把 journal 清空。
	return s.compactLocked()
}

// ——————————————————————————— 启动对账 ———————————————————————————

// reconcile 启动对账（§5.7）。分两段，**语义不变，只是把"全量"从启动路径挪掉**：
//
//	A. 同步段（Open 返回前）：收编磁盘上有、索引里没有的产物；对"本次回放/收编
//	   触碰到的"产物做完整对账。数量 = journal 尾部行数（≤4096）而不是产物总数。
//	B. 后台段（auditLoop）：其余产物按 200ms 预算切片审计，Open 不必等它。
//
// 为什么必须分两段（§20.6 指标 1 是硬门槛）：全量对账要为**每个**产物读 meta.json、
// stat manifest、stat blob，实测约 0.28ms/产物 ⇒ 1 万产物 2.8s，超门槛 19 倍。
// 而"没被这次启动触碰过"的产物，其索引就来自上一次的快照/journal，磁盘不可能凭空
// 变过（变过的话 journal 里会有它的记录，它必然在 touched 里）。
//
// 对账本身（reconcileOne）的四件事，顺序不能换：
//  1. meta.json 是 Latest 的权威（磁盘领先是正常态）；
//  2. Latest 的 manifest 不存在 → 回退到最大的存在版本（记 warn + 补 journal）；
//  3. Latest 的 blob 缺失 → 标记 corrupt（列表可见、打开 VERSION_CORRUPT）；
//  4. 任何修正都要落盘（meta + journal），否则下次启动又回到坏状态。
func (s *Store) reconcile() {
	// ① 收编：一次 root ReadDir（1 万条目也只是一次目录读），不按产物开文件。
	entries, err := os.ReadDir(s.root)
	if err != nil {
		s.logf("artifacts: reconcile: read root: %v", err)
		return
	}
	for _, e := range entries {
		name := e.Name()
		if !e.IsDir() || !strings.HasPrefix(name, artifactIDPrefix) {
			continue
		}
		id := ArtifactID(name)
		s.mu.RLock()
		_, known := s.byID[id]
		s.mu.RUnlock()
		if known {
			continue
		}
		a, err := s.readMeta(id)
		if err != nil {
			s.logf("artifacts: reconcile: skip %s (meta unreadable: %v)", id, err)
			continue
		}
		s.mu.Lock()
		if err := s.appendJournal(journalRecord{Op: opPut, ID: id, Artifact: &a, TS: time.Now().UTC()}); err != nil {
			s.logf("artifacts: reconcile: journal %s: %v", id, err)
		}
		s.indexPut(&a)
		delete(s.touched, id) // 刚收编的，L1 就是 meta 的副本，无需再核
		s.mu.Unlock()
		s.logf("artifacts: reconcile: adopted %s (%s) from disk", id, a.Entry)
	}

	// ② 同步对账：只碰"确定变过"的那批。
	s.mu.Lock()
	ids := make([]ArtifactID, 0, len(s.touched))
	for id := range s.touched {
		ids = append(ids, id)
	}
	s.touched = map[ArtifactID]struct{}{}
	s.mu.Unlock()
	sort.Slice(ids, func(i, j int) bool { return ids[i] < ids[j] })
	for _, id := range ids {
		s.reconcileOne(id)
	}
}

// auditLoop 启动对账的后台段：全量审计一次，按 200ms 切片让出（可中断）。
//
// 只在启动时跑一轮 —— 它在修"上次进程死得不好看"留下的分歧，不是持续监听：
// 版本库对产物区**不监听** fsync 变更（§5.7），常态下磁盘与索引本来就可能不一致。
func (s *Store) auditLoop() {
	defer s.bgWG.Done()
	defer close(s.auditDone)
	ids := s.artifactIDs()
	deadline := time.Now().Add(gcBudget)
	for i := 0; i < len(ids); {
		for i < len(ids) && time.Now().Before(deadline) {
			s.reconcileOne(ids[i])
			i++
		}
		if i >= len(ids) {
			return
		}
		deadline = time.Now().Add(gcBudget)
		select {
		case <-s.bgCtx.Done():
			return
		case <-time.After(10 * time.Millisecond):
		}
	}
}

// reconcileOne 对单个产物做 §5.7 的对账（可重入、幂等；同步段与后台段共用）。
func (s *Store) reconcileOne(id ArtifactID) {
	unlock := s.lockID(id)
	defer unlock()

	a, err := s.readMeta(id)
	if err != nil {
		// meta 读不到就退回索引里的记录：版本库不能因为一个产物坏掉就罢工，
		// 而且"索引有、meta 没了"本身就是该报的异常（用户手删了 meta.json）。
		s.mu.RLock()
		cur := s.byID[id]
		var cp Artifact
		if cur != nil {
			cp = *cur
		}
		s.mu.RUnlock()
		if cur == nil {
			return
		}
		a = cp
		s.logf("artifacts: reconcile: %s meta.json unreadable (%v), using index record", id, err)
	}

	changed := false
	latest := a.Latest
	if latest > 0 {
		if st, err := os.Stat(s.manifestPath(id, latest)); err != nil || !st.Mode().IsRegular() {
			if onDisk := s.versionsOnDisk(id); len(onDisk) > 0 {
				a.Latest = onDisk[len(onDisk)-1]
			} else {
				a.Latest = 0
			}
			a.UpdatedAt = time.Now().UTC()
			changed = true
			s.logf("artifacts: reconcile: %s latest %d has no manifest, rolled back to %d", id, latest, a.Latest)
		}
	}
	if a.Latest > 0 {
		if mv, err := s.readManifest(id, a.Latest); err != nil || s.firstMissingBlob(mv) != "" {
			s.markCorrupt(id, a.Latest)
			s.logf("artifacts: reconcile: %s v%d is corrupt (manifest or blob missing)", id, a.Latest)
		} else {
			s.clearCorrupt(id, a.Latest)
		}
	}
	if a.CoverVersion > 0 {
		if _, ok := s.CoverPath(id, a.CoverVersion); !ok {
			// 封面文件没了（用户清理/截图失败）：把元信息清掉，管理页才会重新生成，
			// 而不是拿着一个 CoverHash 去缓存一个不存在的图。
			a.CoverVersion = 0
			a.CoverHash = ""
			changed = true
		}
	}
	if !changed {
		// meta.json 是权威：只要 L1 与它有任何一处不一致（回放丢行、手改 meta），
		// 就以 meta 为准修回去，并补一条 journal（否则下次启动又是同样的分歧）。
		s.mu.RLock()
		cur := s.byID[id]
		var same bool
		if cur != nil {
			same = cur.Latest == a.Latest && cur.Title == a.Title && cur.Entry == a.Entry &&
				cur.CoverVersion == a.CoverVersion && cur.CoverHash == a.CoverHash &&
				cur.EntryMissing == a.EntryMissing && cur.UpdatedAt.Equal(a.UpdatedAt)
		}
		s.mu.RUnlock()
		if same {
			return
		}
	}
	if err := s.writeMeta(a); err != nil {
		s.logf("artifacts: reconcile: rewrite meta %s: %v", id, err)
		return
	}
	s.mu.Lock()
	if err := s.appendJournal(journalRecord{Op: opPut, ID: id, Artifact: &a, TS: a.UpdatedAt}); err != nil {
		s.logf("artifacts: reconcile: journal %s: %v", id, err)
	}
	s.indexPut(&a)
	s.mu.Unlock()
}

// ——————————————————————————— 后台：fsync 批处理 + GC ———————————————————————————

func (s *Store) background() {
	defer s.bgWG.Done()
	flush := time.NewTicker(journalFlushEvery)
	defer flush.Stop()
	var gcC <-chan time.Time
	if s.gcEvery > 0 {
		t := time.NewTicker(s.gcEvery)
		defer t.Stop()
		gcC = t.C
	}
	for {
		select {
		case <-s.bgCtx.Done():
			return
		case <-flush.C:
			s.flushJournal()
			s.jmu.Lock()
			enforce := s.journalLines >= journalFlushLines && s.journalDirty
			s.jmu.Unlock()
			if enforce {
				s.flushJournal()
			}
		case <-gcC:
			s.runGC(gcBudget)
		case <-s.compactCh:
			s.compactBackground()
		}
	}
}

// runGC 跑一次"剪枝 → 标记 → 清扫"的预算内 GC。
//
// 为什么要分三阶段且可中断（§5.7）：单个 200ms 里要把 1 万产物 × 20 文件的引用关系
// 全部读完是不可能的，硬做就是"用户点删除后界面卡两秒"。所以按预算切片，状态留在
// s.gc 里，下一次 tick 接着跑 —— 中断只会让回收晚一点，不会漏删（下一轮重新标记）。
func (s *Store) runGC(budget time.Duration) {
	deadline := time.Now().Add(budget)
	s.gcMu.Lock()
	defer s.gcMu.Unlock()
	for time.Now().Before(deadline) {
		if s.gc == nil {
			s.gc = &gcPass{
				ids:      s.artifactIDs(),
				mark:     map[string]struct{}{},
				started:  time.Now(),
				pruneIdx: 0,
				markIdx:  0,
			}
			// 版本剪枝会改变引用关系，必须先于标记完成。
			s.pruneVersions(deadline)
			if time.Now().After(deadline) {
				return
			}
			continue
		}
		done := s.gcStep(deadline)
		if done {
			s.gc = nil
			return
		}
	}
}

// gcStep 推进当前 pass；返回 true 表示整轮结束（调用方可以开始下一轮）。
func (s *Store) gcStep(deadline time.Time) bool {
	p := s.gc
	if p == nil {
		return true
	}
	if p.markIdx < len(p.ids) {
		for p.markIdx < len(p.ids) && time.Now().Before(deadline) {
			id := p.ids[p.markIdx]
			p.markIdx++
			for _, v := range s.versionsOnDisk(id) {
				mv, err := s.readManifest(id, v)
				if err != nil {
					continue
				}
				for _, h := range mv.Files {
					p.mark[h] = struct{}{}
				}
			}
		}
		if p.markIdx < len(p.ids) {
			return false // 预算用完，下一 tick 接着标
		}
	}
	// 清扫：列出 blob 目录（只在标记完整之后，且只做一次）
	if p.sweep == nil {
		p.sweep = s.listBlobs()
	}
	for p.sweepIdx < len(p.sweep) && time.Now().Before(deadline) {
		h := p.sweep[p.sweepIdx]
		p.sweepIdx++
		if _, ok := p.mark[h]; ok {
			continue
		}
		path := s.blobPath(h)
		st, err := os.Stat(path)
		if err != nil {
			continue
		}
		// mtime 护栏：标记阶段开始之后才写入的 blob 可能属于一个还没进 L1 的发布
		// （blob 先写、manifest 后写）。删它就是删掉一次成功的发布的内容 ——
		// 宁可留到下一轮（那时它已经被引用或已经成为孤儿）。
		if !st.ModTime().Before(p.started) {
			continue
		}
		if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
			s.logf("artifacts: gc: remove blob %s: %v", path, err)
		}
	}
	return p.sweepIdx >= len(p.sweep)
}

// pruneVersions 删除超出保留策略的版本目录（最近 retain 版 + 被引用版本）。
//
// 顺序上先于标记：删掉的版本若还被别处引用，下一阶段标记就不会包含它的 blob，
// 而那些 blob 此时确实已经无人引用（引用它的版本刚被删）。
func (s *Store) pruneVersions(deadline time.Time) {
	ids := s.artifactIDs()
	s.lockMu.Lock()
	refs := make(map[string]struct{}, len(s.refs))
	for k := range s.refs {
		refs[k] = struct{}{}
	}
	s.lockMu.Unlock()
	for _, id := range ids {
		if time.Now().After(deadline) {
			return
		}
		versions := s.versionsOnDisk(id)
		if len(versions) <= s.retain {
			continue
		}
		cut := len(versions) - s.retain
		for _, v := range versions[:cut] {
			if _, pinned := refs[corruptKey(id, v)]; pinned {
				continue
			}
			dir := s.versionDir(id, v)
			if err := os.RemoveAll(dir); err != nil {
				s.logf("artifacts: gc: remove version dir %s: %v", dir, err)
			}
		}
	}
}

// listBlobs 列出 blobs/ 下所有内容文件（只取两字符分片里的常规文件）。
func (s *Store) listBlobs() []string {
	shards, err := os.ReadDir(filepath.Join(s.root, blobsDir))
	if err != nil {
		return nil
	}
	var out []string
	for _, sh := range shards {
		if !sh.IsDir() {
			continue
		}
		files, err := os.ReadDir(filepath.Join(s.root, blobsDir, sh.Name()))
		if err != nil {
			continue
		}
		for _, f := range files {
			if f.Type().IsRegular() {
				out = append(out, f.Name())
			}
		}
	}
	sort.Strings(out)
	return out
}

// artifactIDs L1 里全部产物 id 的快照（GC 用；排序让中断点可复现）。
func (s *Store) artifactIDs() []ArtifactID {
	s.mu.RLock()
	out := make([]ArtifactID, 0, len(s.byID))
	for id := range s.byID {
		out = append(out, id)
	}
	s.mu.RUnlock()
	sort.Slice(out, func(i, j int) bool { return out[i] < out[j] })
	return out
}

// gcPass 一轮 GC 的进度（可中断的核心：索引即断点）。
type gcPass struct {
	ids      []ArtifactID
	mark     map[string]struct{}
	started  time.Time
	pruneIdx int
	markIdx  int
	sweep    []string
	sweepIdx int
}

// ——————————————————————————— 小工具 ———————————————————————————

// idOr 取第一个非空的 id（journal 记录的 id 与 artifact.id 冗余时以记录为准）。
func idOr(a ArtifactID, b ArtifactID) ArtifactID {
	if a != "" {
		return a
	}
	return b
}

func hashBytes(b []byte) string {
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

// defaultTitle 没给标题时的默认名：取入口所在目录名（产物区约定 `<name>/index.html`），
// 目录名不可用时退回文件名去扩展名。
//
// 为什么不用"未命名产物"：管理页一排同名卡片无法区分，而目录名正是用户自己起的名字。
func defaultTitle(entry string) string {
	dir := path.Dir(entry)
	if dir != "." && dir != "/" && dir != "" {
		if base := path.Base(dir); base != "." && base != "/" {
			return base
		}
	}
	base := path.Base(entry)
	if ext := path.Ext(base); ext != "" && ext != base {
		base = strings.TrimSuffix(base, ext)
	}
	if base == "" {
		return "artifact"
	}
	return base
}
