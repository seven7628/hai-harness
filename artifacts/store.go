package artifacts

// store.go 版本库的磁盘形态（§5.3）与唯一写序（§5.7）。
//
// 目录（root = 调用方给的版本库根：现状是 `<ws>/.artifacts`，迁移后是全局根
// `$HOME/.go-code/artifacts`，见 paths.go）：
//
//	index.json                    # 快照，journal 超过阈值时压缩生成
//	index.journal                 # 追加日志，每行一条 JSON，启动时回放
//	idx/bypath/<sha1%256>.json    # L2 反向索引分片（冷启动只读一个分片）
//	idx/byentry/<sha1%256>.json   # L2 全局 entry 分片（键不含 wsKey，只有全局发布写）
//	<id>/meta.json                # 产物元信息
//	<id>/v<N>/manifest.json       # 版本清单
//	<id>/v<N>/cover.webp          # 管理页封面（不进版本哈希）
//	<id>/v<N>/verify/*.png        # 自检截图（不进版本哈希）
//	blobs/<h[0:2]>/<h>            # 内容寻址，同 hash 只存一份
//	scratch/                      # 草稿区索引（7 天 GC，不进版本快照）
//
// 四条不能破的纪律（改这个文件前先读）：
//  1. **唯一写序**：blob → manifest → meta.json → journal → L1。任何一步失败都停在
//     "磁盘领先于索引"，由启动对账（reconcile）收口，绝不出现"索引指向不存在的内容"。
//  2. **版本号不回收**：publish 失败留下空洞是允许的（manifest 不存在 = 未提交）。
//  3. **请求路径不许 Walk**：所有查询走 L1（内存），冷路径走 L2 单分片，GC 才允许扫目录。
//  4. **GC 只能在"看得清引用集"的时候删东西**：写序的第 1→2 步之间（blob 已落、manifest
//     未落）在磁盘上没有任何引用关系，任何据此做的回收都会删掉一次成功发布的内容。
//     所以会写 blob/版本目录的入口必须 beginWrite 登记，GC 的 mark/sweep 都以登记
//     + 写序号（epoch）为准；pin（外部引用）是磁盘上的标记文件，必须跟着版本目录一起
//     被尊重，不能只活在内存里。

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
	byPathDir    = "idx/bypath"  // 只用 / 拼：它是磁盘契约，不跟平台分隔符走
	byEntryDir   = "idx/byentry" // 全局坐标系的 L2 分片（键不含 wsKey）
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
	// defaultRetainedStamps stamp 版本单独计数（§17.5 保留表）：3 个。stamp 是"补 id"
	// 的机械版本，和用户真正改稿产生的 snapshot 抢同一个 10 版名额，等于让设计稿的
	// 历史凭空少掉三分之一。
	defaultRetainedStamps = 3
	// journalFlushEvery fsync 批量窗口：每 200ms 或 64 条一次（§5.7）。逐条 fsync 在
	// 机械盘/网络盘上会把 publish 拖到 10ms 级。
	journalFlushEvery = 200 * time.Millisecond
	journalFlushLines = 64
	// defaultGCInterval 后台 GC 的间隔。GC 是为了回收磁盘，不是为了让用户等，
	// 所以低频；单次预算 gcBudget 保证它不会长期占着 CPU（§5.7「单次 ≤200ms、可中断」）。
	defaultGCInterval = 10 * time.Minute
	gcBudget          = 200 * time.Millisecond
)

// PublishScope 一次发布的**坐标系**，决定产物 id 由什么派生。
//
// 零值是 ScopeWorkspace：Phase 1 只多这一个开关，既有调用点不传 Scope，行为逐字不变。
// 迁移后（Phase 2）bridge 统一传 ScopeGlobal，那时一个 entry 全局只有一个产物。
type PublishScope int

const (
	// ScopeWorkspace 旧坐标系：id = sha256(wsKey\0entry)，产物按工作区归属（§5.2）。
	ScopeWorkspace PublishScope = iota
	// ScopeGlobal 全局坐标系：id = sha256(entry)，WSKey 降级为**来源工作区**。
	//
	// 跨工作区发布同一个 entry 得到同一个 id：第一次发布者的 WSKey 被保留（provenance
	// 不覆盖），版本号在同一个产物上递增。
	ScopeGlobal
)

// PublishRequest 一次发布：把"产物区当前内容"落成一个版本。
//
// Files 的键与 Entry 同一坐标系（现状：工作区相对 posix 路径；迁移后：全局根相对），
// 值直接是文件字节 —— 版本库自己做哈希与去重，调用方不需要（也不应该）先算哈希，
// 否则两处哈希实现迟早漂移。
type PublishRequest struct {
	WSKey string
	Entry string
	// Scope 坐标系（零值 ScopeWorkspace）。ScopeGlobal 时 WSKey 只作为**来源工作区**
	// 记录，不参与 id 派生、也不再是归属判定。
	Scope      PublishScope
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

// WithRetainedStamps 改 stamp 版本单独保留的数量（§17.5：默认 3）。
//
// 单独一个选项而不是复用 WithRetainedVersions：两种版本的回收口径是**两条产品
// 决策**（"用户看得到最近十次改稿"与"补 id 的机械版本留三份够回看"），合成一个数
// 就会在某一侧调参时把另一侧一起改掉。
func WithRetainedStamps(n int) Option {
	return func(s *Store) {
		if n >= 0 {
			s.retainStamps = n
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

// Store 一个版本库实例（一个版本库根一个：现状 `<ws>/.artifacts`，迁移后全局根）。
//
// 同一个根被两个进程/两个实例同时打开时，各自的 L1 只反映"自己写过的 + 启动时读到的"
// —— 反向查找因此必须有 L2 分片兜底（见 LookupPath / LookupEntry）。
//
// 并发模型：
//   - s.mu（RWMutex）保护 L1 内存索引；读路径只用 RLock，写路径末尾才取 Lock；
//   - s.locks 给每个 artifact 一把锁：同一产物串行（版本号不会撞），不同产物并行；
//   - s.jmu 串行化 journal 文件写入（append 单行 + fsync 批量）；
//   - s.lockMu 与 s.pinMu 是**叶子锁**：只保护自己的 map/计数器，临界区里除了极短的
//     map 读写与一次 unlink/RemoveAll 之外什么都不做，**从不**在持有时去取 mu/jmu/
//     gcMu 或 per-id 锁。所以任何顺序上都不会成环：
//     per-id 锁 → lockMu（Publish 先 lockID 再 beginWrite）、
//     gcMu → lockMu（sweep 的 unlink 复核）、gcMu → pinMu（prune 的 pin 判定与删目录）。
//     注意 pruneVersions **不取 per-id 锁**：Delete 是"持 per-id 锁 → runGC → 等 gcMu"，
//     若 prune 再去等别的 per-id 锁，两个 Delete 就会互相等成死锁。
type Store struct {
	root         string
	logf         func(format string, args ...any)
	compactLines int
	retain       int
	retainStamps int
	gcEvery      time.Duration

	mu     sync.RWMutex
	byID   map[ArtifactID]*Artifact
	byWS   map[string]map[ArtifactID]struct{}
	byPath map[string]ArtifactID // wsKey + "\x00" + entry
	// byEntry 全局坐标系的 L1 反向索引：entry → id（不含 wsKey，§2）。
	//
	// 维护点与 byPath 完全一致（indexPut/indexDelete，于是 load/journal/reconcile/publish/
	// delete 全覆盖）：只改 LookupEntry 而不维护它，冷启动（index.json + journal 回放）
	// 与热路径就会给出两个答案。同一个 entry 上有多个工作区派生的记录时按
	// preferEntryID 的规则选，与插入顺序无关。
	byEntry map[string]ArtifactID
	// touched 本次启动里"回放/收编"触碰到的产物 id：这些的磁盘状态**确定变过**，
	// 是后台对账的第一优先级（它们才可能"磁盘领先于索引"）。
	touched   map[ArtifactID]struct{}
	auditDone chan struct{}

	// blobCache 已复核 blob 字节的进程内 LRU（§5.1-2，容量/淘汰见 read.go）。
	// 放在 Store 上而不是全局：不同版本库根目录的 hash 空间互不相干，Close 时一起释放。
	blobCache *blobCache

	// corrupt 版本级损坏标记（artifactID + "\x00" + version）。
	// 只放内存：它是"这次进程里发现过缺 blob / manifest 解不开"的结论，重建成本很低
	// （打开这一版即可复现），写进 index.json 反而会让坏记录活过用户重新 publish 的修复。
	corrupt map[string]bool

	jmu          sync.Mutex
	journal      *os.File
	journalLines int
	journalDirty bool

	lockMu sync.Mutex
	locks  map[ArtifactID]*sync.Mutex
	// inflight 在途写（per-id 计数，见 beginWrite）：这些 id 盘上的版本列表随时会变，
	// GC 的 mark 不能拿它当引用集、sweep 更不能据此删 blob。
	inflight map[ArtifactID]int
	// writeSeq 每次 beginWrite 自增的"写序号"。gcPass 记下开跑时的值，清扫前比对：
	// 参考集在 pass 期间动过 ⇒ 整轮放弃（宁可下一轮从 L1 快照重标，也不误删）。
	writeSeq uint64

	// pinMu 让"pin 判定 + 删版本目录"与"写/删 pin 标记"互斥（叶子锁）。
	// 少了它就有"prune 判定时还没 pin、删完 pin 才落盘"的窗口：一次
	// SetVersionReferenced(true) 会静默失效（pin 住了，可版本已经没了）。
	pinMu sync.Mutex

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
		retainStamps: defaultRetainedStamps,
		gcEvery:      defaultGCInterval,
		byID:         map[ArtifactID]*Artifact{},
		byWS:         map[string]map[ArtifactID]struct{}{},
		byPath:       map[string]ArtifactID{},
		byEntry:      map[string]ArtifactID{},
		corrupt:      map[string]bool{},
		locks:        map[ArtifactID]*sync.Mutex{},
		inflight:     map[ArtifactID]int{},
		compactCh:    make(chan struct{}, 1),
		touched:      map[ArtifactID]struct{}{},
		auditDone:    make(chan struct{}),
		blobCache:    newBlobCache(blobCacheBudget, blobCacheMaxEntry),
	}
	for _, o := range opts {
		o(s)
	}
	for _, d := range []string{abs, filepath.Join(abs, blobsDir), filepath.Join(abs, byPathDir), filepath.Join(abs, byEntryDir), filepath.Join(abs, scratchDir)} {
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

	// blob 读缓存是纯内存的加速层：Close 就是它的生命周期终点（不落盘、不影响下次启动）。
	s.blobCache.reset()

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
//
// 全局库之后它只承担"按**来源工作区**筛选"这一个职责（§3）：产物不再归属于某个
// 工作区，跨工作区的列表请用 ListAll —— 同一个全局产物只会出现在第一次发布它的
// 工作区桶里。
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
	sortArtifacts(out)
	return out, nil
}

// ListAll 列**所有**产物（跨来源工作区），排序口径与 List 完全一致。
//
// 这是全局库里管理页/工具面的主路径：一个用户只有一份产物库，列表不再按工作区分桶。
// 返回的 Artifact.WSKey 是来源工作区，UI 用它显示来源标记（§2/§4）。
func (s *Store) ListAll() ([]Artifact, error) {
	s.mu.RLock()
	out := make([]Artifact, 0, len(s.byID))
	for _, a := range s.byID {
		out = append(out, *a)
	}
	s.mu.RUnlock()
	sortArtifacts(out)
	return out, nil
}

// sortArtifacts 管理页的固定排序：updated desc、id asc。
//
// 放在库里而不是命令面：list 有多个入口（命令面/工具面/管理页），各排各的迟早不一致，
// 而"顺序不同"在 UI 上就是"同一个列表看起来变了"。
func sortArtifacts(out []Artifact) {
	sort.Slice(out, func(i, j int) bool {
		if !out[i].UpdatedAt.Equal(out[j].UpdatedAt) {
			return out[i].UpdatedAt.After(out[j].UpdatedAt)
		}
		return out[i].ID < out[j].ID
	})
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
//
// 全局库之后这个入口属于**旧坐标系**（键含 wsKey）：它仍然只回答"这个工作区里的这个
// 路径"，跨工作区/全局的身份问题走 LookupEntry。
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

// LookupEntry 按**全局根相对** entry 找产物 id：先 L1（byEntry），未命中再读 L2 分片。
//
// 与 LookupPath 的分工（迁移期两套坐标并存，这不是冗余）：
//   - LookupPath(wsKey, rel) 是旧坐标系，键含工作区，工作区派生的产物都能查；
//   - LookupEntry(rel) 是全局坐标系，键不含工作区 —— Phase 2 的"这个路径是哪个产物"
//     一律走它，因为全局库里同一个 entry 在任意工作区都必须是同一个 id（§2）。
//
// 为什么 L1 未命中还要读 L2：同一份库可能被两个实例打开（两个窗口），对方刚 publish
// 时本实例的 L1 还没这条记录，而"按路径找产物"不能靠扫目录回答（§5.6）。
//
// 已知边界（Phase 1）：entry 分片只由**全局发布**写（见 publishWith）。工作区派生的
// 产物在同一个 entry 上可能有多条（不同 wsKey 不同 id），写进全局分片只会互相覆盖，
// 还会把 LookupEntry 指向一条不属于全局坐标系的记录。所以"另一个实例刚做过
// ScopeWorkspace 发布"时这里读不到它 —— Phase 2 全量 ScopeGlobal 之后不存在这种数据。
func (s *Store) LookupEntry(entry string) (ArtifactID, bool) {
	rel, err := NormalizeRel(entry)
	if err != nil {
		return "", false
	}
	s.mu.RLock()
	if id, ok := s.byEntry[rel]; ok && id != "" {
		s.mu.RUnlock()
		return id, true
	}
	s.mu.RUnlock()
	shard, err := s.readEntryShard(rel)
	if err != nil {
		return "", false
	}
	id, ok := shard[rel]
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
// 这是"打开产物"的唯一入口，所以在**读**的时候校验一次 blob 存在性：调用方是
// "用户真的要打开这一版"，此时 20 次 stat（本机 ~40µs）换"打开前就知道坏没坏"值得。
// 启动对账不再做这件事（§20.6 #1 的预算装不下，见 reconcile 注释），所以"坏版本"
// 的发现时机就从"启动后全量扫"变成了"打开它的那一刻 + 读文件时的哈希复核"。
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

// coverExts 版本目录里认的封面扩展名（顺序 = CoverPath 的探测顺序）。
//
// 一份表两处用（探测已有封面 / 计算写入路径）：分成两份的话，加一种编码格式时
// 必然有一边漏掉，症状是"写进去了但读不到"。
var coverExts = []string{"webp", "png", "jpg", "jpeg", "svg"}

// CoverPath 返回某个版本的封面文件路径（不存在返回 false）。
//
// 为什么要试多个扩展名：封面格式由截图编码器决定（webp 优先，编码器不可用时退 png），
// 调用方不该被"必须知道当时存的是哪种格式"绑架。
func (s *Store) CoverPath(id ArtifactID, version int) (string, bool) {
	for _, ext := range coverExts {
		p, ok := s.CoverFilePath(id, version, ext)
		if !ok {
			continue
		}
		if st, err := os.Stat(p); err == nil && st.Mode().IsRegular() {
			return p, true
		}
	}
	return "", false
}

// CoverFilePath 某个版本**封面文件**的规范路径（不要求文件已存在）。
//
// 存在的意义是给写入方一个唯一实现：`<root>/<id>/v<N>/cover.<ext>` 这件事只能有一份
// 拼路径的代码。bridge 的 artifact_cmd_cover_put 用它校验"调用方给的路径就是这个位置"，
// 否则那条命令就成了"往任意路径写 png"的写原语。
//
// 拒绝：空 id、不以 art_ 开头的 id（含路径分隔符的 id 会逃出 root）、version < 1、
// 不认识的扩展名。
func (s *Store) CoverFilePath(id ArtifactID, version int, ext string) (string, bool) {
	ext = strings.ToLower(strings.TrimPrefix(strings.TrimSpace(ext), "."))
	known := false
	for _, e := range coverExts {
		if e == ext {
			known = true
			break
		}
	}
	if !known || version < 1 {
		return "", false
	}
	name := string(id)
	if !strings.HasPrefix(name, artifactIDPrefix) || strings.ContainsAny(name, `/\`) || name == artifactIDPrefix {
		return "", false
	}
	return filepath.Join(s.versionDir(id, version), "cover."+ext), true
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
//
// 这是**非 Design** 的入口（快照版本）。Design 的 stamping 走 PublishStamped，
// 两者共用 publishWith 的同一份写序：多一条写路径就是多一处"顺序写错了"的机会。
func (s *Store) Publish(req PublishRequest) (Artifact, ArtifactVersion, error) {
	return s.publishWith(req, nil)
}

// publishCtx 一次发布在**版本号确定之后**的事实（stamping 的 First/Last 要它）。
type publishCtx struct {
	ID      ArtifactID
	Version int // 本次要写的版本号
	Latest  int // 上一版的版本号（0 = 首次发布）
}

// publishPre 一次发布的可选前置/后置钩子（目前只有 Design stamping 用；nil = 老行为）。
//
// 三个钩子对应 §3 的写序，缺一不可：
//
//	Transform（版本号确定后、任何 blob 之前）：stamping + **注册表预留**
//	Sidecar  （manifest 之后、meta 之前）：v<N>/nidmap.json
//	Commit   （journal/L1 之后）：墓碑落盘
//
// 为什么墓碑必须最后写：墓碑是"这些 id 死了"的不可逆宣告。发布在写 blob/manifest
// 途中失败时版本根本不存在，此时把 id 判死就是**凭空销毁**一份身份 —— 下一次成功
// 的发布只能给同一批元素发新 id，用户手里的引用全部失效。
type publishPre struct {
	Transform func(pc publishCtx, files map[string][]byte) (map[string][]byte, *StampInfo, error)
	Sidecar   func(pc publishCtx, ver ArtifactVersion, files map[string][]byte) error
	Commit    func(pc publishCtx, ver ArtifactVersion) error
}

// kindForStamp Kind 的判据（§2）：分配过新 nid 才是 stamp，纯复用/源码自带是 snapshot。
func kindForStamp(info *StampInfo) string {
	if info != nil && info.Allocated > 0 {
		return KindStamp
	}
	return KindSnapshot
}

// artifactIDFor 一次发布的产物 id：坐标系是唯一分歧点。
//
// 单独一个函数而不是在 publishWith 里写 if/else：按 id 反查"这次发布会落在哪个产物"
// 的地方不止一处（PublishCollected 的 type 兜底、Phase 2 的宿主侧预检），两处各写一遍
// 就会有一处忘记看 Scope，表现为"发布成功但更新的是另一个产物"。
func artifactIDFor(scope PublishScope, wsKey, entry string) ArtifactID {
	if scope == ScopeGlobal {
		return NewArtifactIDForEntry(entry)
	}
	return NewArtifactID(wsKey, entry)
}

func (s *Store) publishWith(req PublishRequest, pre *publishPre) (Artifact, ArtifactVersion, error) {
	if s.isClosed() {
		return Artifact{}, ArtifactVersion{}, ErrStoreClosed
	}
	wsKey := strings.TrimSpace(req.WSKey)
	if wsKey == "" {
		// 两种坐标系都需要它，但含义不同：ScopeWorkspace 是**归属键**（进 id），
		// ScopeGlobal 是**来源工作区**（只做 provenance/审计，不进 id）。
		return Artifact{}, ArtifactVersion{}, errors.New("artifacts: publish requires wsKey (ownership key, or source workspace for global scope)")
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
	// 源码版本哈希在 stamp **之前**算：它是幂等判据（stamp 会改字节，VersionID 比不了）。
	sourceVID := VersionID(hashes)
	declaredBy := strings.TrimSpace(req.DeclaredBy)
	if declaredBy == "" {
		declaredBy = DeclaredByTool
	}
	// 坐标系决定 id（§2 的唯一分歧点）：ScopeGlobal 之后一个 entry 全局只有一个产物，
	// WSKey 只记来源工作区；ScopeWorkspace 逐字保持旧的 sha256(wsKey\0entry) 派生。
	id := artifactIDFor(req.Scope, wsKey, entry)

	unlock := s.lockID(id)
	defer unlock()

	// 先问磁盘（meta.json），再退回索引：见 metaAuthority 的注释 —— 这一读就是
	// "启动对账不再逐产物读 meta" 的代价换来的那道闸门。
	var prev *Artifact
	if a, err := s.currentRecord(id); err == nil {
		prev = &a
	}

	// 类型解析：显式给了就用它；没给时**沿用已有产物的类型**，最后才按入口扩展名推断。
	// 为什么不能直接推断：重发布一个 design 产物（调用方没带 type）会把类型降成 html，
	// 于是闭包从"递归产物根"退回"入口目录"—— 一次重发布丢掉其他画板，用户只看到
	// "别的页面 404 了"。类型是产物的属性，不该因为"这次没说"而改变。
	typ := strings.TrimSpace(req.Type)
	if typ == "" && prev != nil {
		typ = prev.Type
	}
	if typ == "" {
		typ = InferType(entry)
	}
	if !ValidType(typ) {
		return Artifact{}, ArtifactVersion{}, fmt.Errorf("artifacts: type %q is not in the §6.8 enum", typ)
	}

	if prev != nil && prev.Latest > 0 {
		if mv, err := s.readManifest(id, prev.Latest); err == nil {
			// Design 比源码哈希（stamp 会改字节）；其余类型比版本哈希 —— 与 Slice 0
			// 之前逐字一致。老 manifest 没有 SourceVersionID 时不走这条短路：它多半
			// 是 stamp 之前的快照，值得补一次 stamp（升级路径只走一次）。
			same := mv.VersionID == sourceVID
			if pre != nil {
				same = mv.SourceVersionID != "" && mv.SourceVersionID == sourceVID
			}
			if same {
				return *prev, mv, nil // 幂等短路：内容一字不差
			}
		}
	}

	// 设计系统校验（D3-A Slice 3，fail closed）：design 产物根下有 design-system.json
	// 就必须解析通过，否则**整次发布失败**。静默发布一套坏 tokens 的代价是之后所有
	// `var(--x)` 都指向不存在的名字（L6），而模型拿到的错误已经太晚。
	//
	// 位置：幂等短路之后（内容没变的重复发布不重复校验）、beginWrite 之前（纯内存，
	// 失败不该推进 GC epoch）。非 design 完全不碰这个文件。
	var (
		ds      DesignSystem
		dsBytes []byte
		dsPath  string
	)
	if typ == TypeDesign {
		root := ArtifactRootFor(entry, typ)
		parsed, raw, ok, derr := DesignSystemFromFiles(req.Files, root)
		if derr != nil {
			return Artifact{}, ArtifactVersion{}, derr
		}
		if ok {
			ds, dsBytes, dsPath = parsed, raw, DesignSystemPathFor(root)
		}
	}

	// 在途写登记必须早于任何 writeBlob：GC 的全部安全闸都以它和 writeSeq 为准，
	// 晚一步就会留下"blob 已落、登记还没做"的真空。
	//
	// 为什么放在幂等短路之后：内容没变的重复 publish（看门狗每次存盘都可能触发）
	// 一个字节都不写，不该推进 epoch —— 否则那种空发布会把每一轮 GC 都顶掉。
	endWrite := s.beginWrite(id)
	defer endWrite()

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
	pc := publishCtx{ID: id, Version: art.Latest}
	if prev != nil {
		pc.Latest = prev.Latest
	}

	// ① Design stamping（只有 pre 非 nil 时）：字节变换 + 注册表预留。
	//
	// 位置是硬约束（§3）：注册表必须在**任何 blob 之前**落盘 —— 否则"blob 已写、
	// 注册表还没记"的中间态里，下一次 publish 会给同一批元素发第二组 id。
	var stamp *StampInfo
	if pre != nil && pre.Transform != nil {
		out, info, terr := pre.Transform(pc, req.Files)
		if terr != nil {
			return Artifact{}, ArtifactVersion{}, terr
		}
		stamp = info
		// stamped 字节 ≠ 源码字节：重新算哈希/内容（entry 必须还在，否则宁可失败）。
		hashes = make(map[string]string, len(out))
		contents = make(map[string][]byte, len(out))
		total = 0
		for p, c := range out {
			rel, rerr := NormalizeRel(p)
			if rerr != nil {
				return Artifact{}, ArtifactVersion{}, rerr
			}
			h := hashBytes(c)
			hashes[rel] = h
			contents[h] = c
			total += int64(len(c))
		}
		if _, ok := hashes[entry]; !ok {
			return Artifact{}, ArtifactVersion{}, fmt.Errorf("%w: %s is not in the published file set", ErrEntryMissing, entry)
		}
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
	art.SourceVersionID = sourceVID
	// 画板列表是**派生缓存**（唯一事实是版本文件集合）：类型换了就清掉，否则一个
	// 从 design 改成 html 的产物会一直挂着一份过期的画板清单。
	art.Boards = nil
	// 设计系统摘要同理（D3-A Slice 3）：非 design 恒 nil；design 无文件也 nil。
	// 字节取自发布入参 —— design-system.json 不是 HTML，stamping 不碰它，所以它与
	// 入库字节逐字节相同（下面的镜像也写这份）。
	art.DesignSystem = nil
	if typ == TypeDesign {
		art.Boards = BoardsFromFiles(hashes)
		if dsBytes != nil {
			art.DesignSystem = DesignSystemRefFor(dsPath, dsBytes, ds)
		}
	}
	art.UpdatedAt = now
	if err := art.Validate(); err != nil {
		return Artifact{}, ArtifactVersion{}, err
	}

	// ② blob：同 hash 跳过（内容寻址 = 天然去重，"没改的文件不产生新字节"）。
	for h, c := range contents {
		if err := s.writeBlob(h, c); err != nil {
			return Artifact{}, ArtifactVersion{}, err
		}
	}
	// ③ manifest（原子写，§5.7：写一半的清单不存在）
	ver := ArtifactVersion{
		ArtifactID:      id,
		Version:         art.Latest,
		VersionID:       VersionID(hashes),
		Entry:           entry,
		Files:           hashes,
		TotalBytes:      total,
		Kind:            KindSnapshot,
		SourceVersionID: sourceVID,
		Stamp:           stamp,
		CreatedAt:       now,
	}
	if pre != nil {
		ver.Kind = kindForStamp(stamp)
	}
	if err := s.writeManifest(ver); err != nil {
		return Artifact{}, ArtifactVersion{}, err
	}
	// ③.5 design-system 镜像（§2）：版本无关、原子写、不 GC。放在 meta 之前 ——
	// 镜像写失败就让整次发布失败，不留"版本已提交、镜像还是旧的"分叉。源码里没有
	// 这个文件时镜像会被删掉（同一个事实，不能留旧副本）。
	if typ == TypeDesign {
		if err := s.syncDesignSystemMirror(id, dsBytes); err != nil {
			return Artifact{}, ArtifactVersion{}, err
		}
	} else {
		// 类型从 design 改成 html 时，旧镜像必须一起消失：镜像按 artifact id 存，
		// 不随类型自动清；留着它会让下一次 designsystem_get 读到一个已经不属于
		// 这个产物的设计系统。
		if err := s.syncDesignSystemMirror(id, nil); err != nil {
			return Artifact{}, ArtifactVersion{}, err
		}
	}
	// ④ 版本内投影（v<N>/nidmap.json）：manifest 之后、meta 之前 —— 它是**这一版**
	// 的附属文件，版本还没提交时写它无害（下一次同号发布会覆盖），提交后再写就可能
	// 留下"版本已可见但 nidmap 缺失"的窗口。
	if pre != nil && pre.Sidecar != nil {
		if err := pre.Sidecar(pc, ver, contentsOf(hashes, contents)); err != nil {
			return Artifact{}, ArtifactVersion{}, err
		}
	}
	// ⑤ meta.json（单产物单文件，读隔离）
	if err := s.writeMeta(art); err != nil {
		return Artifact{}, ArtifactVersion{}, err
	}
	// ⑥ journal + ⑦ L1：两者必须在同一把写锁里，否则上一次 journal 与 L1 之间
	// 可能插进一次压缩（快照 + 截断），把这行日志连同它的版本一起丢掉。
	s.mu.Lock()
	if err := s.appendJournal(journalRecord{Op: opPut, ID: id, Artifact: &art, TS: now}); err != nil {
		s.mu.Unlock()
		return Artifact{}, ArtifactVersion{}, err
	}
	s.indexPut(&art)
	s.mu.Unlock()

	// 分片键用 art.WSKey 而不是调用方传的 wsKey：ScopeGlobal 里两者可能不同
	// （第二次以后发布的是别的工作区），而 L1 的 byPath 也是按 art.WSKey 建的 ——
	// 两边不一致，冷启动就会查不到热路径能查到的 id。旧坐标系下两者恒等。
	s.writeShard(art.WSKey, entry, id)
	// 全局 entry 分片只在"id 由 entry 派生"时写（见 LookupEntry 的已知边界）：
	// 工作区派生的产物写进去只会覆盖别人的键，还会让全局入口指向旧坐标系的记录。
	// 副作用是**好消息**：ScopeWorkspace 的发布不新增任何文件，磁盘形态逐字不变。
	if id == NewArtifactIDForEntry(entry) {
		s.writeEntryShard(entry, id)
	}
	s.clearCorrupt(id, art.Latest)

	// ⑧ 版本已可见之后的收尾（墓碑落盘）。失败只记日志：版本已经提交，把一次成功的
	// 发布报成失败会让调用方回滚源码，而版本库已经领先了。
	if pre != nil && pre.Commit != nil {
		if err := pre.Commit(pc, ver); err != nil {
			s.logf("artifacts: %s v%d committed but post-commit hook failed: %v", id, art.Latest, err)
		}
	}
	return art, ver, nil
}

// contentsOf 按 manifest 的路径→哈希还原路径→字节（sidecar 要按文件写）。
//
// contents 是以**哈希**为键的（同内容只留一份），这里按 manifest 反查：nidmap 需要
// 的是"每个文件自己的字节"，不能拿哈希表当文件表用。
func contentsOf(hashes map[string]string, contents map[string][]byte) map[string][]byte {
	out := make(map[string][]byte, len(hashes))
	for p, h := range hashes {
		if c, ok := contents[h]; ok {
			out[p] = c
		}
	}
	return out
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

	// 用磁盘上的记录而不是索引里的：改名只改 Title，但如果索引里的 Latest 落后，
	// writeMeta 会把旧的 Latest 写回去（一次崩溃后的改名就能"回退一个版本"）。
	art, err := s.currentRecord(id)
	if err != nil {
		return err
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
	art, err := s.currentRecord(id) // 同样以磁盘为准：别把落后的 Latest 写回去
	if err != nil {
		return err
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

	// 删除会一口气拿走 "<id>/v*/" 这整片引用源，也算"在途写"：本轮 GC 若正读到一半，
	// 它看到的版本列表既不是删前也不是删后。
	endWrite := s.beginWrite(id)
	defer endWrite()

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
	s.dropEntryShard(art.Entry, id)
	// blob 回收走统一的 mark-sweep（引用计数为 0 才删）；预算内跑不完就留给后台。
	// 先退掉自己的在途写登记，否则这轮 GC 会被我们自己挡住（sweep 见到在途写就整轮放弃）。
	endWrite()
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

	art, err := s.currentRecord(id) // 以磁盘为准（CoverVersion 与 Latest 一起写回）
	if err != nil {
		return err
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
	// 封面的写序也是 blob → 版本目录：这段窗口里 blob 没有任何引用者，
	// 必须让 GC 看见"这个 id 正在写"，否则刚截的图会被当成孤儿回收。
	endWrite := s.beginWrite(id)
	defer endWrite()
	if err := s.writeBlob(h, data); err != nil {
		return "", err
	}
	if err := s.SetCover(id, version, h, ext); err != nil {
		return "", err
	}
	return h, nil
}

// ——————————————————————————— 版本 pin（外部引用） ———————————————————————————

// pinFile 版本目录里的 pin 标记文件名（`<id>/v<N>/pinned`）。
//
// 为什么是"版本目录里的标记文件"，而不是 Artifact 上的一个字段（写进 meta.json）：
//  1. **不会和 Publish 抢 meta.json**：Publish 的写序是"复制上一份 Artifact → 改字段
//     → writeMeta"，pin 若也整份重写 meta，两边就会互相覆盖 —— 丢 pin，或者更糟：
//     把刚发布的 Latest 写回旧值。
//  2. **生命周期自动对齐**：版本目录被回收时标记跟着消失，不会留下指向不存在版本的
//     陈旧 pin；取消 pin 就是删这个文件，没有"列表里少一项"的读改写。
//  3. **向后兼容**：老的版本库只是没有这个文件 = 没有 pin，读路径一行都不用改；
//     版本目录里多一个文件也不影响任何既有读者（没有代码枚举版本目录）。
//
// 内容是给人看的 JSON（版本号 + 时间），解析与否都不影响语义：判定只看"在不在"。
const pinFile = "pinned"

// SetVersionReferenced 标记/取消标记"外部引用了这个版本"（选区引用、固定版本等）。
//
// 保留策略是"最近 10 版 + 被 pin 的版本"：没有这个钩子，用户引用着的版本会在第 11 次
// publish 之后被 GC 悄悄回收，前端拿 VERSION_GONE 也解释不清"谁删的"。
//
// 语义（签名不变）：referenced=true 让该版本在**重启之后**仍然不被保留策略回收；
// referenced=false 立刻让它重新参与常规保留策略（最近 retain 版，默认 10）。
// 落盘而不是只记内存，是因为"固定"这个词本身就是跨会话的承诺 —— 纯内存 map 重启即丢，
// 等于一个"下次开机前有效"的假 pin。
func (s *Store) SetVersionReferenced(id ArtifactID, version int, referenced bool) {
	if version < 1 {
		return
	}
	// 日志放在锁外：logf 是宿主传进来的，不能假设它不会回调本 store。
	if warn := s.setPinned(id, version, referenced); warn != "" {
		s.logf("%s", warn)
	}
}

// setPinned 落盘/删掉 pin 标记，返回需要记日志的告警（空 = 一切正常）。
func (s *Store) setPinned(id ArtifactID, version int, referenced bool) (warn string) {
	s.pinMu.Lock()
	defer s.pinMu.Unlock()
	marker := s.pinPath(id, version)
	if !referenced {
		if err := os.Remove(marker); err != nil && !errors.Is(err, os.ErrNotExist) {
			return fmt.Sprintf("artifacts: unpin %s v%d: %v", id, version, err)
		}
		return ""
	}
	// 只给真实存在的版本落标记：否则会在 `<id>/` 下凭空造出一个 v<N> 目录
	// （versionsOnDisk 以 manifest 为准，不会把它当版本，但脏目录没有任何意义）。
	if st, err := os.Stat(s.manifestPath(id, version)); err != nil || !st.Mode().IsRegular() {
		return fmt.Sprintf("artifacts: pin %s v%d: version is not on disk", id, version)
	}
	body := fmt.Sprintf("{\"version\":%d,\"pinned_at\":%q}\n", version, time.Now().UTC().Format(time.RFC3339Nano))
	if err := s.writeAtomic(marker, []byte(body)); err != nil {
		return fmt.Sprintf("artifacts: pin %s v%d: %v", id, version, err)
	}
	return ""
}

func (s *Store) pinPath(id ArtifactID, v int) string {
	return filepath.Join(s.versionDir(id, v), pinFile)
}

// versionPinned 该版本是否被 pin —— 磁盘上的事实，不缓存（重启后自动生效，
// 也不会出现"内存说 pin 了、盘上没有"的分歧）。
func (s *Store) versionPinned(id ArtifactID, v int) bool {
	st, err := os.Stat(s.pinPath(id, v))
	return err == nil && st.Mode().IsRegular()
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

// metaAuthority 写路径的"meta.json 是权威"闸门（对账四件事里的第 1 件，§5.7）。
//
// 为什么这道闸门从启动挪到了写路径：Open 不再逐产物读 meta.json（理由与实测见
// reconcile 注释），而"meta 已落盘、journal 行没落"的窗口依然存在 —— 那正是
// reconcileOne 第 1 件事要修的分歧。现在由"要动这个产物的人"在读改写之前收口：
// 读路径（List/Get）短暂落后是可见且自愈的，而写路径拿着旧 Latest 去写会**覆盖**
// 已经提交的版本目录（writeManifest 是 rename，静默丢一个版本）。
//
// 代价：每次写多一次 os.ReadFile（本机 ~0.12ms）。写路径本来就要落 blob + manifest +
// meta + journal（20 文件的一次 publish ≈ 3ms），这一次读不改变量级。
func (s *Store) metaAuthority(id ArtifactID) (Artifact, bool) {
	a, err := s.readMeta(id)
	if err != nil {
		return Artifact{}, false // 没有/读不动：退回索引记录（见 currentRecord 的调用方）
	}
	if a.ID != id {
		return Artifact{}, false // 路径与内容对不上 = 这份 meta 不可信
	}
	return a, true
}

// currentRecord 取一个产物当前的**权威**记录：meta.json 优先，退回 L1 索引。
//
// 两个都要：meta.json 是 Latest 的权威（磁盘可能领先），而索引是"meta 已被用户删掉"
// 时唯一还记得这个产物的地方（Delete 之外的场景不该因为一份 meta 丢失就丢整个记录）。
func (s *Store) currentRecord(id ArtifactID) (Artifact, error) {
	if a, ok := s.metaAuthority(id); ok {
		return a, nil
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	if cur := s.byID[id]; cur != nil {
		return *cur, nil
	}
	return Artifact{}, ErrArtifactNotFound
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

// firstMissingBlob 该版本的第一个缺失 blob（"" = 全部存在）。
//
// 只给 ReadManifest（"用户要打开这一版"）用：那里值得为 20 次 stat（本机 ~40µs）
// 换"打开前就知道坏没坏"。**启动对账不再调用它**（§5.1-1）：20 次 stat/产物 × 1 万
// 产物是 20 万次 syscall，而读路径的哈希复核（read.go）能给出更强的结论 —— 不仅
// "在不在"，还有"内容对不对"。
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
	old := s.byID[a.ID]
	s.byID[a.ID] = a
	if old != nil && old.Entry != a.Entry {
		delete(s.byPath, pathKey(old.WSKey, old.Entry))
		// entry 变了（防御性分支）：旧 entry 的代表 id 可能就指着这条记录，必须重算。
		s.reindexEntry(old.Entry)
	}
	bucket := s.byWS[a.WSKey]
	if bucket == nil {
		bucket = map[ArtifactID]struct{}{}
		s.byWS[a.WSKey] = bucket
	}
	bucket[a.ID] = struct{}{}
	s.byPath[pathKey(a.WSKey, a.Entry)] = a.ID
	s.indexEntry(a)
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
	if s.byEntry[a.Entry] == id {
		// 同一个 entry 上可能还挂着另一条记录（Phase 1 里两个工作区各自的产物）：
		// 直接删掉 byEntry 会让它在热路径上凭空消失，所以重算而不是删。
		s.reindexEntry(a.Entry)
	}
}

// indexEntry 把一条记录挂进 byEntry（全局 entry → id）。
//
// 同一个 entry 上可能有多条记录（Phase 1 的工作区派生 id 之间会撞 entry）。选谁必须
// **与插入顺序无关** —— 否则热路径（按 publish 顺序）与冷启动（按 journal/meta 顺序）
// 会给出不同的答案，表现为"重启前后按路径找到的产物变了"：
//  1. id 由 entry 派生（全局坐标系）的记录优先：那才是全局库里的正统身份；
//  2. 其余按 id 字典序取最小：稳定、可复现。
func (s *Store) indexEntry(a *Artifact) {
	if cur, ok := s.byEntry[a.Entry]; ok && !preferEntryID(a.ID, cur, a.Entry) {
		return
	}
	s.byEntry[a.Entry] = a.ID
}

// preferEntryID next 是否比 cur 更应该代表这个 entry（规则见 indexEntry）。
func preferEntryID(next, cur ArtifactID, entry string) bool {
	if next == cur {
		return false
	}
	global := NewArtifactIDForEntry(entry)
	if cur == global {
		return false
	}
	if next == global {
		return true
	}
	return next < cur
}

// reindexEntry 重算一个 entry 的代表 id（删除/改 entry 之后必须重算，O(制品数)）。
//
// 只在删除这类低频路径上走全表：publish 走 indexEntry 的增量判定，不能让每条
// journal 回放都变成 O(n²)。
func (s *Store) reindexEntry(entry string) {
	best := ArtifactID("")
	for _, a := range s.byID {
		if a.Entry != entry {
			continue
		}
		if best == "" || preferEntryID(a.ID, best, entry) {
			best = a.ID
		}
	}
	if best == "" {
		delete(s.byEntry, entry)
		return
	}
	s.byEntry[entry] = best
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

// ——————————————————————————— 在途写（GC 的安全闸） ———————————————————————————

// beginWrite 登记一次"会写 blob / manifest / 版本目录的在途写"，返回的 end 必须
// defer 调用（可重复调用，第二次起是空操作）。
//
// 为什么 GC 需要它：写序是 blob → manifest（纪律 1），这两步之间磁盘上没有任何引用
// 关系。一轮 pass 若正好在这段窗口里扫过这个 id，blob 就既不在标记集、mtime 又可能
// 早于本轮开始时刻 —— 删掉它就是删掉一次成功发布的内容；read.go 的哈希复核事后能
// 发现（VERSION_CORRUPT），但字节已经没了。登记的作用是告诉 GC："这个 id 现在不能
// 代表它最终的引用集"。
//
// 每次登记都推进 writeSeq（epoch）：一次写只要开始过，本轮 pass 的标记集就不再可信
// ——即使它在本轮结束前已经写完（这时 in-flight 已经空了，只有 epoch 记得它动过）。
func (s *Store) beginWrite(id ArtifactID) (end func()) {
	s.lockMu.Lock()
	s.writeSeq++
	s.inflight[id]++
	s.lockMu.Unlock()

	var done bool
	return func() {
		s.lockMu.Lock()
		defer s.lockMu.Unlock()
		if done {
			return
		}
		done = true
		if n := s.inflight[id]; n > 1 {
			s.inflight[id] = n - 1
			return
		}
		delete(s.inflight, id)
	}
}

// writing 该 id 是否正有在途写。
func (s *Store) writing(id ArtifactID) bool {
	s.lockMu.Lock()
	defer s.lockMu.Unlock()
	return s.inflight[id] > 0
}

// anyWriting 是否有任何在途写（清扫前用：这时它可能正要引用任意 blob）。
func (s *Store) anyWriting() bool {
	s.lockMu.Lock()
	defer s.lockMu.Unlock()
	return len(s.inflight) > 0
}

// writeEpoch 当前写序号（gcPass 用它判断"参考集在本轮期间动过没有"）。
func (s *Store) writeEpoch() uint64 {
	s.lockMu.Lock()
	defer s.lockMu.Unlock()
	return s.writeSeq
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
	if out == nil {
		// `null` 是合法 JSON，反序列化后 map 是 nil —— 下一个 shard[key] = id 就是
		// 赋值给 nil map 的 panic。坏文件不该让 publish 崩掉进程。
		out = map[string]ArtifactID{}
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

// ——————————————— L2 全局 entry 分片（键不含 wsKey，§2） ———————————————

// entryShardIndex 分片号 = sha1(entry)[0]（与 bypath 同一手法：冷启动只读一个分片）。
func entryShardIndex(entry string) int {
	sum := sha1.Sum([]byte(entry))
	return int(sum[0])
}

// entryShardPath 分片文件：`idx/byentry/<n>.json`，内容是 {entry: id}。
//
// 为什么不复用 idx/bypath 换个空 wsKey：两套分片的键空间不同（一个含 `\x00` 分隔的
// wsKey，一个只有 entry），混在同一批文件里，后续的清理/迁移脚本没法从文件名判断
// 里面装的是哪一套坐标。
func (s *Store) entryShardPath(entry string) string {
	return filepath.Join(s.root, byEntryDir, fmt.Sprintf("%d.json", entryShardIndex(entry)))
}

func (s *Store) readEntryShard(entry string) (map[string]ArtifactID, error) {
	out := map[string]ArtifactID{}
	b, err := os.ReadFile(s.entryShardPath(entry))
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return out, nil
		}
		return nil, err
	}
	if err := json.Unmarshal(b, &out); err != nil {
		// 派生数据：坏了就当空，下次全局 publish 重写（与 readShard 同一取舍）。
		s.logf("artifacts: entry shard %s is corrupt (%v), treating as empty", s.entryShardPath(entry), err)
		return map[string]ArtifactID{}, nil
	}
	if out == nil {
		// `null` 是合法 JSON：反序列化会把 map 置成 nil，而"往 nil map 写"是 panic。
		// 分片是磁盘上的派生数据，谁手改坏了都不该让 publish 崩掉进程。
		out = map[string]ArtifactID{}
	}
	return out, nil
}

// writeEntryShard 更新 entry 分片。失败只记日志：L1 是权威，L2 只是冷启动加速。
func (s *Store) writeEntryShard(entry string, id ArtifactID) {
	shard, err := s.readEntryShard(entry)
	if err != nil {
		s.logf("artifacts: read entry shard for %s: %v", entry, err)
		return
	}
	shard[entry] = id
	b, err := json.Marshal(shard)
	if err != nil {
		s.logf("artifacts: marshal entry shard for %s: %v", entry, err)
		return
	}
	if err := s.writeAtomic(s.entryShardPath(entry), b); err != nil {
		s.logf("artifacts: write entry shard for %s: %v", entry, err)
	}
}

// dropEntryShard 删掉一个 entry（只在这个分片确实指向 id 时才动它）。
//
// 为什么先比对 id：同一个 entry 上可能有另一条记录（旧坐标系）在用这个键，
// 删 A 时顺手把 B 的键删掉，会让 B 在冷启动路径上凭空消失。
func (s *Store) dropEntryShard(entry string, id ArtifactID) {
	shard, err := s.readEntryShard(entry)
	if err != nil {
		return
	}
	if cur, ok := shard[entry]; !ok || cur != id {
		return
	}
	delete(shard, entry)
	b, err := json.Marshal(shard)
	if err != nil {
		return
	}
	if err := s.writeAtomic(s.entryShardPath(entry), b); err != nil {
		s.logf("artifacts: drop entry shard %s: %v", entry, err)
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

// reconcile 启动对账（§5.7）。同步段只做"收编"，逐产物校验全部在后台段：
//
//	A. 同步段（Open 返回前）：收编磁盘上有、索引里没有的产物（一次 root ReadDir +
//	   每个**未知** id 一次 meta 读；正常情况下 0 次）。除此之外不读任何产物文件。
//	B. 后台段（auditLoop）：全量产物按 200ms 预算切片对账，本次 journal 触碰到的
//	   排在前面（它们才可能"磁盘领先于索引"）。
//
// 为什么同步段连 meta.json 都不读了（性能 P1 的核心取舍，§20.6 #1）：
//   - 旧实现对 min(回放行数,4096) 个产物各做一次完整对账：readMeta（open+read+close）
//     → stat manifest → readManifest（再一次 open+read+close）→ 20 个 blob 的 stat，
//     实测 0.335ms/产物 ⇒ 4096 个 ≈ 1.4s，超门槛 9 倍。
//   - 本机实测（Apple M4 + APFS + 企业端点安全代理）**一次 open ≈ 116µs**，而 stat
//     只有 ≈2µs、pread 命中页缓存 ≈0.6µs。门槛预算是 150ms/4096 产物 = 36µs/产物，
//     连一次 open 都装不下 —— 所以同步段必须做到"每个产物 0 次 open"，而不是"少几次
//     syscall"。换一台 open 只要几微秒的机器，这个结论也不会反过来（0 次 open 永远
//     不比 N 次差）。首次启动的"收编"是例外：它按**磁盘上有、索引里没有**计数，
//     一个全新目录下才发生，量级是"用户拷进来的产物数"，不是"回放行数"。
//   - 少读一份 meta.json 的代价：崩溃恰好停在"meta 已落盘、journal 行没落"时，L1 会
//     短暂落后于 meta.json（List/Get 少一个版本号，毫秒级，随后被后台段拉回）。
//     这条分歧本来由同步段收口，现在由三处共同兜住：
//     1. **写路径**：Publish/Rename/SetEntryMissing/SetCover 在 per-id 锁内先走
//     currentRecord()（meta.json 优先），绝不用落后的 Latest 覆盖已提交的版本目录；
//     2. **后台段**：auditLoop 以 touched 优先的顺序把 L1 拉回 meta；
//     3. **读路径**：ReadManifest/ReadVersionFile 以磁盘为准，读到的版本一定真实存在。
//
// 对账本身（reconcileOne）现在还做三件事，顺序不能换：
//  1. meta.json 是 Latest 的权威（磁盘领先是正常态）；
//  2. Latest 的 manifest 不存在 → 回退到最大的存在版本（记 warn + 补 journal）；
//  3. manifest 解不开 → 标记 corrupt；
//     任何修正都要落盘（meta + journal），否则下次启动又回到坏状态。
//
// blob 的**存在性**不再在启动期逐个 stat（§5.1-1）：那是 20 次 stat/产物、1 万产物
// 就是 20 万次，而为它换来的结论（"缺了"）读路径用哈希复核能给出更强的版本
// （不只是"在"，还要"内容对得上"，见 read.go）。要全量体检就打开产物（ReadManifest，
// 每版一次）或跑 GC —— 默认启动路径不做。
func (s *Store) reconcile() {
	// 收编：一次 root ReadDir（1 万条目也只是一次目录读），不按产物开文件。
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
}

// auditLoop 启动对账的后台段：全量审计一次，按 200ms 切片让出（可中断）。
//
// 只在启动时跑一轮 —— 它在修"上次进程死得不好看"留下的分歧，不是持续监听：
// 版本库对产物区**不监听** fsync 变更（§5.7），常态下磁盘与索引本来就可能不一致。
//
// 顺序：本次 journal 触碰到的 id 排在最前（touched）。它们是唯一"确定变过"的那批，
// 也就是唯一可能"meta 领先于 L1"的那批；其余产物排后面，早一轮晚一轮都对不上号。
func (s *Store) auditLoop() {
	defer s.bgWG.Done()
	defer func() {
		// touched 只服务于"后台对账从哪儿开始"：跑完就放掉，否则它会跟着 Store 活到
		// Close（1 万产物 ≈ 240KB 的死数据）。
		s.mu.Lock()
		s.touched = map[ArtifactID]struct{}{}
		s.mu.Unlock()
		close(s.auditDone)
	}()
	ids := s.auditOrder()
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

// auditOrder 后台审计顺序：touched（按 id 排序，稳定）在前，其余在后。
func (s *Store) auditOrder() []ArtifactID {
	s.mu.RLock()
	prio := make([]ArtifactID, 0, len(s.touched))
	for id := range s.touched {
		prio = append(prio, id)
	}
	s.mu.RUnlock()
	sort.Slice(prio, func(i, j int) bool { return prio[i] < prio[j] })

	all := s.artifactIDs()
	if len(prio) == 0 || len(prio) == len(all) {
		return all
	}
	seen := make(map[ArtifactID]struct{}, len(prio))
	for _, id := range prio {
		seen[id] = struct{}{}
	}
	out := make([]ArtifactID, 0, len(all))
	out = append(out, prio...)
	for _, id := range all {
		if _, ok := seen[id]; ok {
			continue
		}
		out = append(out, id)
	}
	return out
}

// reconcileOne 对单个产物做 §5.7 的对账（可重入、幂等；只在后台段调用）。
//
// 每个产物 2 次 open（meta.json + v<N>/manifest.json），各自 decode 一次。这两份是
// **不同目录下的不同文件**，没有"一次 open 读两份"的办法；能省的冗余访问已经省掉：
// 旧实现是 stat manifest → open+read+close manifest，现在 stat 的结论（在不在）由
// ReadFile 的 os.ErrNotExist 回答 —— 少一次目录查找，且不再"先问一遍再读一遍"。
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
	if latest := a.Latest; latest > 0 {
		// 一次 ReadFile 同时回答"manifest 在不在"和"能不能解开"：
		//   - 旧实现先 os.Stat 再 readManifest，两次都要走目录查找/打开，而 stat 的
		//     结论（在不在）已经包含在 ReadFile 的错误里（os.ErrNotExist）；
		//   - ErrVersionNotFound 是 readManifest 对"文件不存在"的映射（见它的实现），
		//     所以回退分支的判据一行都不用改。
		_, mErr := s.readManifest(id, latest)
		switch {
		case mErr == nil:
			// manifest 在且能解开：没有要修的东西。
			//
			// 这里**不**再 stat 20 个 blob（§5.1-1），也**不** clearCorrupt：
			// manifest 能解开 ≠ blob 都在（那正是我们不 stat 的东西），而把读路径
			// 刚发现（read.go 的哈希复核 → markCorrupt）的缺失在这里抹掉，等于让
			// 管理页把坏版本显示成正常版本。
		case errors.Is(mErr, ErrVersionNotFound):
			if onDisk := s.versionsOnDisk(id); len(onDisk) > 0 {
				a.Latest = onDisk[len(onDisk)-1]
			} else {
				a.Latest = 0
			}
			a.UpdatedAt = time.Now().UTC()
			changed = true
			s.logf("artifacts: reconcile: %s latest %d has no manifest, rolled back to %d", id, latest, a.Latest)
			// 回退后的 Latest 必须能打开：再读一次是被版本号变化逼出来的，
			// 而且只发生在"latest 的 manifest 丢了"这条罕见路径上。
			if a.Latest > 0 {
				if _, err := s.readManifest(id, a.Latest); err != nil {
					s.markCorrupt(id, a.Latest)
					s.logf("artifacts: reconcile: %s v%d manifest unreadable (%v)", id, a.Latest, err)
				}
			}
		default:
			s.markCorrupt(id, latest)
			s.logf("artifacts: reconcile: %s v%d manifest unreadable (%v)", id, latest, mErr)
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
				markedAt: map[ArtifactID]time.Time{},
				started:  time.Now(),
				epoch:    s.writeEpoch(),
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
	if !s.markStep(p, deadline) {
		return false // 预算用完，下一 tick 接着标
	}
	return s.sweepStep(p, deadline)
}

// markStep 标记阶段：按 L1 快照逐个 id 读盘上的 manifest，收集"还有人引用"的 blob。
//
// 在途写的 id 一律跳过，并把本轮记成"不可清扫"：本轮读到的是它写到一半的版本列表，
// 既不能当作它的最终引用集，也就不能据此删任何 blob（它下一步就可能引用任意 blob ——
// 内容寻址下同 hash 的文件是直接跳过写入的，新版本完全可以引用一个"看起来没人要"的
// 旧 blob）。
//
// 被 pin 的版本不需要单独分支：pin 让 pruneVersions 保住了它的版本目录，所以这里
// 照常能读到它的 manifest，它的 blob 自然进标记集。
func (s *Store) markStep(p *gcPass, deadline time.Time) bool {
	for p.markIdx < len(p.ids) && time.Now().Before(deadline) {
		id := p.ids[p.markIdx]
		p.markIdx++
		// 记下"这个 id 被 mark 的时刻"：sweep 的 mtime 护栏以它为准（见 gcPass.cutoff）。
		p.markedAt[id] = time.Now()
		if s.writing(id) {
			p.inflight = true
			continue
		}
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
	return p.markIdx >= len(p.ids)
}

// sweepStep 清扫阶段：删掉"没被标记 + 足够旧 + 本轮期间参考集没动过"的 blob。
//
// 三道闸，缺一不可（它们一起覆盖 publish 的 blob → manifest 窗口）：
//
//	闸一（mark 时）：这个 id 有在途写 ⇒ 不标 + p.inflight。
//	  覆盖"写在本轮开始**之前**就登记、在本轮 mark 期间才写完"的发布：它的版本在
//	  mark 看来是旧的那一份，manifest 却在 mark 之后才落盘，那时 in-flight 已经空了、
//	  epoch 也没变（登记发生在本轮开始前），只有 p.inflight 还记得它。
//	闸二（sweep 时）：仍有在途写 ⇒ 整轮放弃。覆盖"在本轮 mark 之后才开始"的写。
//	闸三（sweep 时）：epoch 变了 ⇒ 整轮放弃。覆盖"本轮开始后登记、清扫前结束"的写
//	  —— 这时 in-flight 已经空了，闸二看不见它，但它已经改过引用集。
//
// 三道闸都放行之后，剩下的判定只有"不太旧的孤儿"，且每一次 unlink 前都会在 lockMu 下
// 重做闸二/闸三（见 removeBlobIfQuiet）—— 那是唯一能覆盖"检查完到删完之间"的收口点。
//
// 放弃是整轮放弃而不是跳过几个 blob：blob 是跨 id 共享的，一个过期的标记集无法局部修补。
// 代价是"有写在飞就不回收"，但 pass 本身可中断、下一 tick 从 L1 快照重建，不会饿死。
func (s *Store) sweepStep(p *gcPass, deadline time.Time) bool {
	if p.markIdx < len(p.ids) {
		return false
	}
	if p.inflight {
		s.logf("artifacts: gc: defer sweep (a write was in flight while marking)")
		return true
	}
	if s.anyWriting() || s.writeEpoch() != p.epoch {
		s.logf("artifacts: gc: defer sweep (writes overlapped this pass)")
		return true
	}
	// 清扫：列出 blob 目录（只在标记完整之后，且只做一次）
	if p.sweep == nil {
		p.sweep = s.listBlobs()
	}
	cutoff := p.cutoff()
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
		// mtime 护栏：晚于 mark 时刻写下的 blob 可能属于一个还没进 manifest 的发布
		// （blob 先写、manifest 后写）。删它就是删掉一次成功的发布的内容 ——
		// 宁可留到下一轮（那时它已经被引用或已经成为孤儿）。
		if !st.ModTime().Before(cutoff) {
			continue
		}
		quiet, err := s.removeBlobIfQuiet(path, p.epoch)
		if !quiet {
			s.logf("artifacts: gc: defer sweep (a write started mid-sweep)")
			return true
		}
		if err != nil {
			s.logf("artifacts: gc: remove blob %s: %v", path, err)
		}
	}
	return p.sweepIdx >= len(p.sweep)
}

// removeBlobIfQuiet 在 lockMu 下复核"没有在途写、参考集自本轮开跑后没动过"，再 unlink。
//
// 复核与 unlink 必须在同一个临界区里：beginWrite（登记 + epoch++）早于同一次写的
// 任何 writeBlob，所以对一个 blob 只有两种可能 ——
//   - 复核时看得见那次写 ⇒ 跳过；
//   - 那次写在我们删完之后才登记 ⇒ 它随后的 writeBlob 先 stat 后写，会把同 hash 的
//     内容原样写回来。
//
// 不存在"写方已经确认 blob 在、清扫又把它删了"的中间状态。lockMu 是叶子锁，临界区
// 里只有一次 map 判断 + 一次 unlink；日志/回调一律放到锁外（logf 是宿主给的，
// 不能保证它不回调本 store）。
func (s *Store) removeBlobIfQuiet(path string, epoch uint64) (quiet bool, err error) {
	s.lockMu.Lock()
	defer s.lockMu.Unlock()
	if len(s.inflight) > 0 || s.writeSeq != epoch {
		return false, nil
	}
	if e := os.Remove(path); e != nil && !errors.Is(e, os.ErrNotExist) {
		return true, e
	}
	return true, nil
}

// pruneVersions 删除超出保留策略的版本目录（§17.5 保留表）。
//
// 两条配额**分开算**：
//   - snapshot：最近 retain 版（默认 10）；
//   - stamp：最近 retainStamps 版（默认 3）—— stamp 版本是"补 id"的机械版本，
//     它挤占 snapshot 的 10 个名额会让用户真正的十次改稿只剩七个。
//
// 外加两条永不回收：Latest（否则最新一版被删 = 产物打不开）与被 pin 的版本。
//
// 实现上从新到旧扫、按 kind 分账：每读一份 manifest 就给对应的配额记一笔，超了
// 就删。**不能**用"位置预算"（第 retain+retainStamps 新的版本之后一律删）省读盘：
// 两种版本交错时，一个刚超出总预算的旧 snapshot 仍然在它的 10 版配额里（例：stamp
// 与 snapshot 交替发布），按位置删会把它误杀。
//
// 顺序上先于标记：删掉的版本若还被别处引用，下一阶段标记就不会包含它的 blob，
// 而那些 blob 此时确实已经无人引用（引用它的版本刚被删）。
//
// pin 是**磁盘上的事实**（`<id>/v<N>/pinned`），不是内存 map：重启后它必须还在，
// 否则"用户固定了 v3"会在下次开机时静默失效、v3 在第 11 次 publish 后消失。
func (s *Store) pruneVersions(deadline time.Time) {
	for _, id := range s.artifactIDs() {
		if time.Now().After(deadline) {
			return
		}
		versions := s.versionsOnDisk(id)
		// 快路径：装得下最小配额时不必读任何 manifest（绝大多数产物停在这里：
		// 3 版以内，两种配额都还没满）。
		smallest := s.retain
		if s.retainStamps < smallest {
			smallest = s.retainStamps
		}
		if len(versions) <= smallest {
			continue
		}
		latest := versions[len(versions)-1]
		stamps, snaps := 0, 0
		for i := len(versions) - 1; i >= 0; i-- {
			if time.Now().After(deadline) {
				return // pin 判定要读盘：一个一个来，保持可中断
			}
			v := versions[i]
			mv, err := s.readManifest(id, v)
			if err != nil {
				// 读不懂的版本不动它：它可能是正在写（在途写已在别处挡住 GC）或磁盘
				// 损坏，两种都不该由剪枝来"顺手清理"。
				continue
			}
			if mv.Kind == KindStamp {
				stamps++
				// Latest 永不回收：即使调用方把 retainStamps 调成 0，最新一版也
				// 必须能打开（否则产物管理页/预览直接 404）。
				if stamps > s.retainStamps && v != latest {
					if err := s.pruneVersion(id, v); err != nil {
						s.logf("artifacts: gc: %v", err)
					}
				}
				continue
			}
			snaps++ // Kind 为空（老版本）按 snapshot 算，与它当时的语义一致
			if snaps > s.retain && v != latest {
				if err := s.pruneVersion(id, v); err != nil {
					s.logf("artifacts: gc: %v", err)
				}
			}
		}
	}
}

// pruneVersion 删一个版本目录，除非它被 pin。
//
// pin 判定与删除必须在同一把 pinMu 下：否则就有"判定时还没 pin、删完 pin 才落盘"的
// 窗口，一次 SetVersionReferenced(true) 会静默失效（pin 住了，可版本已经没了）。
// pinMu 只在这一处和 SetVersionReferenced 里用，临界区是一次 stat(+一次 writeAtomic)
// 或一次 RemoveAll，不嵌套其它锁；删除失败也只把错误交回调用方去记日志。
func (s *Store) pruneVersion(id ArtifactID, v int) error {
	s.pinMu.Lock()
	defer s.pinMu.Unlock()
	if s.versionPinned(id, v) {
		return nil
	}
	dir := s.versionDir(id, v)
	if err := os.RemoveAll(dir); err != nil {
		return fmt.Errorf("remove version dir %s: %w", dir, err)
	}
	return nil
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
	ids  []ArtifactID
	mark map[string]struct{}
	// markedAt 每个 id 被 mark 的时刻（sweep 的 mtime 护栏口径，见 cutoff）。
	markedAt map[ArtifactID]time.Time
	started  time.Time
	// epoch 本轮开跑时的写序号；清扫前与当前值比对，变过就整轮放弃（见 sweepStep 闸三）。
	epoch uint64
	// inflight 本轮 mark 期间撞上过在途写 ⇒ 标记集不完整 ⇒ 整轮不许清扫（闸一）。
	inflight bool
	pruneIdx int
	markIdx  int
	sweep    []string
	sweepIdx int
}

// cutoff 本轮清扫的 mtime 下界。
//
// 口径是"每个 id 被 mark 的时刻"而不是"本轮开始的时刻"：对某个 id 来说，只有早于它
// 被 mark 的 blob 才可能属于"mark 已经看漏了"的状态 —— 晚于那一刻写下的 blob 一定
// 来自那一刻之后才开始的写，而那种写会推进 epoch，本轮在 sweepStep 的闸二/闸三里
// 已经整轮放弃了。
//
// 但 blob 是内容寻址、跨 id 共享的：sweep 拿到一个 hash 时不知道它属于哪个 id
// （去重让同一个 hash 同时被十个 id 引用），所以只能取所有 mark 时刻里**最早**的那个
// 当全局下界，再与 pass 开始时刻取较早者。取值恒有 markedAt >= started，因此它不会让
// 护栏比"pass.started"更松 —— 写成 min 是为了把"为什么是这一刻"钉在 mark 时刻上，
// 而不是留一个与标记行为无关的常量；真正的收口在 sweepStep 的三道闸。
func (p *gcPass) cutoff() time.Time {
	c := p.started
	for _, at := range p.markedAt {
		if at.Before(c) {
			c = at
		}
	}
	return c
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
