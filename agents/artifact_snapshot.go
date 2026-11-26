package agents

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

// 工作区快照与差集（设计文档 §8.3.3，D13「文件系统是唯一事实源」）。
//
// 为什么需要它：`agents/artifacts.go` 的采集判据是「工具响应里带结构化 Diff」，
// 那只是**归因**信号。bash 里的重定向、`pandoc -o`、`vite build`、未声明 outputs 的
// 脚本、用户手改、`rm` / `mv` —— 这些写入一个都不会经过工具钩子（§1.1.1 的完整对照表）。
// 所以「本轮到底改了什么」只能由**开始快照 ↔ 结束快照**的差集给出，工具钩子退化为
// 给这些路径补 ±行数与内容指纹。
//
// 三个刻意的取舍（改这里之前先读）：
//
//	① **不解析 `.gitignore`**（§8.3.4）：否定规则、嵌套规则、全局规则、工作区可能根本
//	   不是 git —— 语义与成本都不划算。代价是「被 gitignore 的真实产物会出现在清单里」，
//	   这是多一条而不是少一条，方向安全。
//	② **大文件不算 hash**：收尾预算 80ms，一个 500MB 的视频就能把它吃光。上限之下
//	   只对**文本小文件**算 hash —— 那是「同大小同 mtime 的快速改写」唯一能被检出的途径（R11）。
//	③ **超限即降级**：条目数超过 snapshotMaxEntries 后只扫 `artifacts/` 前缀并标 partial。
//	   宁可在巨型仓库里少看见几条，也不能让 AgentEnd 卡住（R23）。
//	   `artifacts/` 是**旧工作区内布局**（迁移前）。全局产物库（迁移 §1：
//	   `$HAI_ARTIFACTS_DIR` / `$HOME/.go-code/artifacts`）在工作区之外，本快照的键是
//	   工作区相对路径，天然覆盖不到它 —— 产物源码的改动归因走工具钩子/产物命令，
//	   不靠这棵树。旧工作区里残留的 `artifacts/` 仍按原样降级扫描（兼容）。
const (
	// snapshotSmallFileBytes 计算内容 hash 的体积上限：只有小于它的**文本**文件算
	// sha256。同大小同 mtime 的改写（编辑器快速保存、脚本原地重写）靠它检出（R11）。
	snapshotSmallFileBytes int64 = 64 << 10

	// snapshotMaxHashBytes 超过它一律不算 hash（连大文本也不读）：§8.3.4 的 8MB 规则。
	// 与 snapshotSmallFileBytes 不重复：前者是「算 hash」的上限，后者是「must-have
	// 检出能力」的上限；将来的二进制哈希若放开，也只能从这里放宽。
	snapshotMaxHashBytes int64 = 8 << 20

	// defaultSnapshotHashBudget 单次快照花在「读文件算 hash」上的时间上限（默认值）。
	//
	// 为什么必须有：算 hash 是唯一的**读内容**操作，也是唯一不可省略的 O(文件数) IO。
	// 实测（Apple M4 / APFS，2 万个 15 字节 html）：遍历本身约 57-60ms，逐个开文件算
	// sha256 要约 3.1s —— 收尾预算 80ms（R23）根本容不下；给 hash 留 10ms 后整次
	// 快照稳定在 70-80ms。超预算后剩余文件 Hash 留空：
	// 退化的只是「同大小同 mtime 改写」在那一部分的检出能力，新增/删除/大小变化
	// 全都照旧可靠。宁可少一个增强信号，也不能让 AgentEnd 卡住。
	defaultSnapshotHashBudget = 10 * time.Millisecond

	// snapshotMaxEntries 条目数上限（默认值见变量声明）。
	// 超过 → 只扫 `artifacts/` 前缀（旧工作区内布局；全局库在工作区外，见文件头 ③），
	// Partial=true（§8.3.3）。20k 条 ≈ 单次收尾 80ms 预算。
	// 是变量而非常量：测试要用极小的上限验证降级路径，不该为此真的铺 2 万个文件。
	defaultSnapshotMaxEntries = 20000
)

// snapshotMaxEntries 条目数上限（var 供测试临时下调）。
var snapshotMaxEntries = defaultSnapshotMaxEntries

// snapshotHashBudget 算 hash 的时间预算（var 供测试置 0 来测量「纯遍历」基线）。
var snapshotHashBudget = defaultSnapshotHashBudget

// snapshotHashExts 计算内容 sha256 的扩展名白名单（**文本**类）。
// 只收「差一两个字节就算改过」的文本产物；二进制（png/zip/pdf）本来 mtime 就会变，
// 且 64KB 里塞不下有意义的二进制样本，算 hash 纯属浪费预算。
var snapshotHashExts = map[string]bool{
	".html": true, ".htm": true, ".css": true, ".js": true, ".mjs": true,
	".svg": true, ".md": true, ".json": true, ".txt": true,
}

// snapshotExtraNoiseDirs 在 artifactNoiseDirs 之外，快照另需跳过的目录（§8.3.4 固定表）。
// 复用 artifactNoiseDirs 而不是另立第二份「噪声目录」清单：两份表迟早会漂移，
// 而漂移的表现是「卡片里冒出 node_modules」这种用户可见的回归。
// 这里多出来的几类是 V2 自己与语言工具链的产物区：
//   - .artifacts/：**迁移前**的工作区版本库目录（迁移 §1 后版本库在全局根，工作区不再
//     写入它）。仍保留在跳过表里：老工作区的残留目录若被当成产物，会在卡片里冒出
//     索引/blob 之类的内部文件；而且它与全局根无关，扫描它纯属浪费预算。
//   - .scratch/：草稿区，单独统计，不进变更清单
//   - .venv/ target/ out/ coverage/：依赖与构建输出，与 dist/ build/ 同性质
//   - .go-code/：harness 自己的运行态（worktrees / 会话日志 / 缓存）。主工作区根下常有它，
//     而 `.go-code/worktrees` 里是**整棵主树的副本** —— 既不是产物，又会让快照与监听白扫
//     几十万条目（2026-11：递归 watch 在里面按文件开 fd，把进程 fd 打满）。
//     只跳**子目录**：扫描范围/监听的根设成 .go-code 自身时照常工作
//     （见 walkSnapshot 的「范围根自身不判定」与 skipWatchSubdir 的「根不跳」）。
var snapshotExtraNoiseDirs = []string{
	".venv", "target", "out", "coverage", ".artifacts", ".scratch", ".go-code",
}

// scopeIsNoise 判定扫描范围是否落在忽略表里（任一目录段命中即算）。
func scopeIsNoise(scope string) bool {
	skip := snapshotSkipDirNames()
	for _, seg := range strings.Split(strings.ToLower(scope), "/") {
		if skip[seg] {
			return true
		}
	}
	return false
}

// snapshotSkipDirNames 目录名集合（小写，无路径分隔符）：命中即整棵跳过。
func snapshotSkipDirNames() map[string]bool {
	set := make(map[string]bool, len(artifactNoiseDirs)+len(snapshotExtraNoiseDirs))
	for _, d := range artifactNoiseDirs {
		set[strings.TrimSuffix(d, "/")] = true
	}
	for _, d := range snapshotExtraNoiseDirs {
		set[d] = true
	}
	return set
}

// SnapEntry 单个路径的快照项。
//
// Dev/Ino 只在有 Unix Stat_t 的平台上有效（HasIno=false 表示该平台拿不到）：
// `mv old.html new.html` 与 `rm a && 写 b` 在 mtime/size 层面无法区分，
// 只有 (dev,ino) 不变才能判定「同一次改名」（§8.3.2 rename 判定）。
type SnapEntry struct {
	MTime  int64  // UnixNano：秒级精度会把「同一秒内改写」误判成没变
	Size   int64  // 字节数（符号链接取链接自身长度，不跟随）
	Hash   string // 十六进制 sha256；仅文本小文件计算，其余为空
	Dev    uint64 // 设备号（HasIno=false 时无意义）
	Ino    uint64 // inode 号（HasIno=false 时无意义）
	HasIno bool   // 本平台是否提供了 (dev,ino)
}

// Snapshot 一次遍历的结果：键 = 工作区根相对、posix 分隔的路径。
//
// Partial=true 表示**这次遍历没有覆盖整棵树**（条目超限 → 只扫了 artifacts/）。
// 它同时影响两个方向的判定：partial 快照里「没有某个路径」既不代表它被删了，
// 也不代表它是本轮新写的 —— 「没有」只有在扫过之后才算证据（见 DiffSnapshotsDetail）。
// 覆盖度本身也会随 SnapshotDiff.Partial 外带到诊断日志（§6.3-3）。
type Snapshot struct {
	Entries map[string]SnapEntry
	Partial bool

	// scope 本次实际扫描的目录（工作区根相对 posix；"." = 全树）。
	// 收尾时只 rescan 脏目录（§8.3.5），那些快照只覆盖少数目录 —— 若不记范围，
	// DiffSnapshots 会把「没扫到的旧路径」全报成 deleted。
	scope []string
}

// SnapshotOpts 快照选项。
type SnapshotOpts struct {
	// OnlyDirs 只扫这些目录（工作区根相对 posix，各自**递归**），空 = 全树。
	// 相互嵌套时自动去重（父目录已覆盖子目录）；"." 等价于全树。
	OnlyDirs []string
}

// ChangeKind 变更种类。
type ChangeKind string

const (
	ChangeCreated  ChangeKind = "created"
	ChangeModified ChangeKind = "modified"
	ChangeDeleted  ChangeKind = "deleted"
	ChangeMoved    ChangeKind = "moved"
)

// Change 一条变更。Moved 时 Path = 新路径、OldPath = 旧路径，且该对路径不会再各出一条
// created / deleted（改名在清单里算 1 次变更，不是 2 次，§8.3.2）。
type Change struct {
	Path    string
	OldPath string
	Kind    ChangeKind

	// size / hash / mtime 是**新快照里的盘上值**，随变更一起带出（DiffSnapshots 填）。
	// 为什么不让 absorbChanges 再去 stat：快照里本来就有这三个值，重读一次文件
	// 只为拿一个 size 是纯浪费；而 hash 重算会把 20k 预算又付一遍。
	// 手工构造的 Change（测试用）留零值 → absorbChanges 兜底 stat。
	//
	// mtime 是「这次变更发生在什么时候」的唯一证据：产出卡的归属靠它判断落盘是否
	// 落在本 run 自己的写工具窗口内（见 artifacts.go 的 attributable）。
	size  int64
	hash  string
	mtime int64 // UnixNano；0 = 未知（手工构造 / 删除）
}

// errSnapshotOverflow 内部哨兵：条目数超限，需要降级为「只扫 artifacts/」（旧布局兼容）。
var errSnapshotOverflow = errors.New("snapshot: entry limit exceeded")

// CaptureSnapshot 遍历工作区产出 path → SnapEntry 快照（§8.3.3）。
//
// 失败语义：只有「根不可读 / 根不是目录」才返回 error（调用方记日志后按无快照处理）；
// 单个条目读不到（权限、竞态删除）只跳过该条目 —— 一个坏文件不该让整次检测归零。
func CaptureSnapshot(root string, opts SnapshotOpts) (Snapshot, error) {
	snap := Snapshot{Entries: make(map[string]SnapEntry, 256)}
	if strings.TrimSpace(root) == "" {
		return snap, fmt.Errorf("snapshot: 工作区根为空")
	}
	abs, err := filepath.Abs(root)
	if err != nil {
		return snap, err
	}
	fi, err := os.Stat(abs)
	if err != nil {
		return snap, err
	}
	if !fi.IsDir() {
		return snap, fmt.Errorf("snapshot: %s 不是目录", abs)
	}

	scopes := normalizeSnapshotScopes(opts.OnlyDirs)
	snap.scope = scopes
	budget := &hashBudget{left: snapshotHashBudget}
	for _, sc := range scopes {
		dir := abs
		if sc != "." {
			dir = filepath.Join(abs, filepath.FromSlash(sc))
		}
		if err := walkSnapshot(abs, dir, &snap, budget); err != nil {
			if errors.Is(err, errSnapshotOverflow) {
				return captureArtifactsOnly(abs), nil
			}
			return snap, err
		}
	}
	return snap, nil
}

// captureArtifactsOnly 条目超限的降级路径：只扫 artifacts/ 前缀，标 Partial。
// 不报错——超限是**预期**的大工作区情形，不是故障（§8.3.3）。
//
// 这里扫的是**旧工作区内布局**（`<ws>/artifacts/`），迁移后新产物不在这里；保留它是
// 为了老工作区仍能降级出有意义的结果。全局根（`$HOME/.go-code/artifacts`）不进这条
// 路径：快照的键是工作区相对路径，混进工作区外的绝对路径会让 diff/归因的消费方
// （agents/artifacts.go、文件监听）把「库里的文件」当成「工作区里的文件」。
func captureArtifactsOnly(absRoot string) Snapshot {
	snap := Snapshot{
		Entries: make(map[string]SnapEntry, 64),
		Partial: true,
		scope:   []string{"artifacts"},
	}
	err := walkSnapshot(absRoot, filepath.Join(absRoot, "artifacts"), &snap, &hashBudget{left: snapshotHashBudget})
	if errors.Is(err, errSnapshotOverflow) {
		// artifacts/ 自己也超限：连这个范围都不算「看全」。收成空范围（= 没有任何路径
		// 能被当成「我扫过」的证据），于是 created / deleted 两侧都不再断言 —— 与
		// 「非 nil 空 scope 的删除判定一律不成立」是同一个语义。宁可只留 hook 通道的
		// 归因，也不要把既有的几万条产物报成「本轮新增」（§6.3-4）。
		snap.scope = []string{}
	}
	return snap
}

// normalizeSnapshotScopes 归一化扫描范围：空 = ["."]，清理 `./`、尾斜杠、绝对路径前缀，
// 并去掉被父范围覆盖的条目（重复扫描同一棵树只会让成本翻倍）。
func normalizeSnapshotScopes(dirs []string) []string {
	out := make([]string, 0, len(dirs))
	seen := make(map[string]bool, len(dirs))
	for _, d := range dirs {
		d = path.Clean(strings.TrimSpace(filepath.ToSlash(d)))
		if d == "" || d == "." || d == "/" {
			return []string{"."} // 任一项是全树 → 全树（不做部分扫描）
		}
		d = strings.TrimPrefix(d, "./")
		if strings.HasPrefix(d, "../") || d == ".." || path.IsAbs(d) {
			continue // 工作区外：快照不越界（脏目录来自 fsnotify，理论上不会，但不能假设）
		}
		if seen[d] {
			continue
		}
		seen[d] = true
		out = append(out, d)
	}
	if len(out) == 0 {
		return []string{"."} // 全部被拒绝 = 没有可扫范围 → 退回全树（宁可慢，不可漏）
	}
	// 忽略表内的目录不做扫描范围：脏目录理论上不会来自这些目录（watcher 也不挂它们），
	// 但 OnlyDirs 是导出选项 —— 一旦有人传进来，扫它就会把 node_modules 的内容
	// 当成新产物。全部命中 → 返回**非 nil 的空范围**（见 covers：断言「什么都没扫」）。
	noisy := make([]bool, len(out))
	allNoise := true
	for i, d := range out {
		noisy[i] = scopeIsNoise(d)
		if !noisy[i] {
			allNoise = false
		}
	}
	if allNoise {
		return []string{}
	}
	sort.Strings(out)
	kept := out[:0]
	for i, d := range out {
		if noisy[i] {
			continue
		}
		covered := false
		for _, p := range kept {
			if d == p || strings.HasPrefix(d, p+"/") {
				covered = true // 父范围已覆盖
				break
			}
		}
		if !covered {
			kept = append(kept, d)
		}
	}
	return kept
}

// walkSnapshot 递归遍历一个目录，把文件条目写进 snap.Entries。root 用于算相对路径。
func walkSnapshot(root, dir string, snap *Snapshot, budget *hashBudget) error {
	skipDirs := snapshotSkipDirNames()
	return filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			if p == dir {
				return nil // 范围目录不存在（例如新工作区还没有 artifacts/）：空范围，不是错误
			}
			return nil // 单个条目读不到：跳过
		}
		if d.IsDir() {
			if p == dir {
				return nil // 范围根自身不判定（它的名字可能恰好是 build/ 之类）
			}
			if skipDirs[strings.ToLower(d.Name())] {
				return fs.SkipDir
			}
			return nil
		}

		base := d.Name()
		if strings.HasPrefix(base, ".") {
			return nil // 隐藏文件：.DS_Store 之类（隐藏**目录**不在忽略表就不跳，见 §8.3.4）
		}
		lower := strings.ToLower(base)
		if strings.HasPrefix(lower, ".atomic-") {
			return nil // 工具自身原子写中间态（tools/builtin/lock.go）
		}
		for _, suf := range artifactNoiseSuffixes {
			if strings.HasSuffix(lower, suf) {
				return nil // .tmp/.bak/.log/.swp
			}
		}

		info, ierr := d.Info() // WalkDir 的 Info 是 lstat：符号链接不跟随
		if ierr != nil {
			return nil
		}
		rel, rerr := filepath.Rel(root, p)
		if rerr != nil {
			return nil
		}
		entry := SnapEntry{
			MTime: info.ModTime().UnixNano(),
			Size:  info.Size(),
		}
		if dev, ino, ok := statIdentity(info); ok {
			entry.Dev, entry.Ino, entry.HasIno = dev, ino, true
		}
		// 符号链接只记链接本身（不跟随即不 stats 目标）：既防环防逃逸，也避免把
		// 链接目标的大小当成产物大小。
		if info.Mode().IsRegular() && entry.Size < snapshotSmallFileBytes &&
			entry.Size <= snapshotMaxHashBytes && snapshotHashExts[strings.ToLower(filepath.Ext(base))] {
			if h, herr := budget.hash(p); herr == nil {
				entry.Hash = h
			}
		}
		snap.Entries[filepath.ToSlash(rel)] = entry
		if len(snap.Entries) > snapshotMaxEntries {
			return errSnapshotOverflow
		}
		return nil
	})
}

// hashBudget 是本轮快照共享的「算 hash」时间预算（见 snapshotHashBudget）。
// 用完即只留空 hash：budget 只影响增强信号的覆盖度，不影响任何一条变更被检出。
type hashBudget struct {
	left time.Duration
}

// hash 在预算内读文件算 sha256；预算耗尽 → 直接返回错误（调用方留空 hash）。
func (b *hashBudget) hash(p string) (string, error) {
	if b == nil || b.left <= 0 {
		return "", errHashBudgetSpent
	}
	start := time.Now()
	h, err := hashFile(p)
	b.left -= time.Since(start)
	return h, err
}

// errHashBudgetSpent 预算耗尽（内部信号，不外传）。
var errHashBudgetSpent = errors.New("snapshot: hash budget spent")

// hashFile 计算文件内容的 sha256（前 16 字节 hex，与 core.Artifact.SHA256 同口径）。
// 读失败只返回错误、由调用方留空 hash —— hash 是增强信号，缺它不能让整次快照失败。
func hashFile(p string) (string, error) {
	f, err := os.Open(p)
	if err != nil {
		return "", err
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, io.LimitReader(f, snapshotMaxHashBytes)); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)[:16]), nil
}

// SnapshotDiff 一次「开始快照 ↔ 收尾快照」的比较结果（§8.3.3）。
//
// 为什么必须把 Partial 一起带出来（而不是只让它在内层抑制删除判定）：Partial 快照
// **没看全整棵树**，「diff 里没有这条路径」既可能是「没变」也可能是「没扫到」。
// 只拿 []Change 的调用方无法区分这两种情形，于是「没看全」在用户眼里长成了
// 「这一轮什么都没改」（§6.3-3）。信号必须能一路走到诊断日志。
type SnapshotDiff struct {
	// Changes 变更集（created/modified/deleted/moved，已按路径排序）。
	Changes []Change

	// OldPartial / NewPartial 两个快照各自的覆盖度（见 Snapshot.Partial）。
	OldPartial bool
	NewPartial bool
}

// Partial 参与比较的任一快照没看全整棵树 ⇒ 这份 Changes 可能**漏报**（不是「没变」）。
func (d SnapshotDiff) Partial() bool { return d.OldPartial || d.NewPartial }

// DiffSnapshots 只要变更集（不需要覆盖度信号的调用方用）。
//
// **收尾路径（agent_loop）必须用 DiffSnapshotsDetail**：本函数会把「没看全」这件事
// 丢掉，只留下一份看起来完整的清单。保留它是为了那些确实只关心「变了哪些路径」的
// 场景（测试、只看清单的调用点）不必随身携带一个结构体。
func DiffSnapshots(old, new Snapshot) []Change {
	return DiffSnapshotsDetail(old, new).Changes
}

// DiffSnapshotsDetail 求两次快照的差集，连「覆盖度是否完整」一起返回
// （§8.3.3 / §8.3.2 合并规则里的「发现」一半）。
//
//	新增        new 有 old 无 **且 old 确实扫过该路径**
//	mtime/size 变 → modified
//	mtime+size 同但小文件 hash 变 → modified（R11：同大小快速改写）
//	old 有 new 无 → deleted（**仅当 new 覆盖了该路径**，见下）
//	(dev,ino) 相同且一删一增 → moved（仅 HasIno 平台）
//
// 三条防误报的硬规则（两个方向对称：**「没有」只有在扫过之后才算证据**）：
//   - new.Partial（只扫了 artifacts/）→ **完全不判删除**：没扫到的路径不是被删的路径；
//   - old.Partial（起始快照被条目上限截断）→ **不判该快照范围外的 created**：没扫到的
//     路径不是新文件。否则「起始快照截断 + 收尾全量」会把工作区里本就存在的上万文件
//     一次性报成「本轮新增」（§6.3-4）；
//   - new.scope 只覆盖脏目录 → 只在该范围内判删除。否则一次「只 rescan artifacts/x」
//     会把整棵树的旧条目报成删除，用户会看到「本次删除了 5000 个文件」。
func DiffSnapshotsDetail(old, new Snapshot) SnapshotDiff {
	diff := SnapshotDiff{OldPartial: old.Partial, NewPartial: new.Partial}
	var changes []Change

	for p, ne := range new.Entries {
		oe, ok := old.Entries[p]
		if !ok {
			if !old.coversCreated(p) {
				continue // 起始快照没扫过这里：「old 里没有」不是「这一轮新写的」
			}
			changes = append(changes, Change{Path: p, Kind: ChangeCreated, size: ne.Size, hash: ne.Hash, mtime: ne.MTime})
			continue
		}
		if !snapEntryEqual(oe, ne) {
			changes = append(changes, Change{Path: p, Kind: ChangeModified, size: ne.Size, hash: ne.Hash, mtime: ne.MTime})
		}
	}

	if !new.Partial {
		for p := range old.Entries {
			if _, ok := new.Entries[p]; ok {
				continue
			}
			if !new.covers(p) {
				continue // 本次没扫这个范围 → 不能断言删除
			}
			changes = append(changes, Change{Path: p, Kind: ChangeDeleted})
		}
	}

	changes = foldMoves(old, new, changes)
	sort.Slice(changes, func(i, j int) bool {
		if changes[i].Path != changes[j].Path {
			return changes[i].Path < changes[j].Path
		}
		return changes[i].Kind < changes[j].Kind
	})
	diff.Changes = changes
	return diff
}

// snapEntryEqual 判定快照项是否等价。
// 注意 mtime 用纳秒：只比秒会把「同一秒内的改写」漏掉；hash 只有两侧都算过才可比
// （一侧是新兴的大文件 = size 已经不同，走 size 分支）。
func snapEntryEqual(a, b SnapEntry) bool {
	if a.MTime != b.MTime || a.Size != b.Size {
		return false
	}
	if a.Hash != "" && b.Hash != "" {
		return a.Hash == b.Hash
	}
	return true
}

// coversCreated 判定「old 里没有这个路径」能否被当作 created 的证据。
//
// 与删除方向的 new.covers 完全对称：partial 快照只信任它**显式声明扫过**的范围。
// 典型场景是 >snapshotMaxEntries 条的工作区：起始快照退化成只扫 artifacts/
// （Partial + scope=["artifacts"]），收尾做全量 —— 不判这一步，工作区里本来就存在的
// 上万个文件会一次性变成「本轮新增」，卡片上就是满屏的假产物（§6.3-4）。
//
// 不把「Partial 就一律不判 created」写死：范围内确实新出现的文件仍要报（那正是这张
// 卡片的意义），不能因为起始快照被截断就把 artifacts/ 里的真新增也一起牺牲掉。
//
// 零值 scope 的非 partial 快照仍按「我知道全部」处理（手工构造的完整快照）；
// 声明了 Partial 却给不出范围 = 什么都没看全，一律不当证据。
func (s Snapshot) coversCreated(p string) bool {
	if s.Partial && s.scope == nil {
		return false
	}
	return s.covers(p)
}

// covers 判定路径是否落在本次扫描范围内（"." = 全树）。
//
// nil scope（零值 / 手工构造的 Snapshot）按全树处理：调用方显式构造的意思是
// 「我知道全部」。**非 nil 的空 scope** 则是相反的意思「本快照什么都没扫」——
// 于是删除判定一律不成立（这是 normalizeSnapshotScopes 全噪声时返回的形态）。
func (s Snapshot) covers(p string) bool {
	if s.scope == nil {
		return true
	}
	for _, sc := range s.scope {
		if sc == "." {
			return true
		}
		if p == sc || strings.HasPrefix(p, sc+"/") {
			return true
		}
	}
	return false
}

// foldMoves 把「一删一增且 (dev,ino) 相同」折成 moved，并从 created/deleted 里移除。
//
// 只看 HasIno 的条目（Windows 等平台 statIdentity 拿不到 inode → HasIno=false，
// 那边改名表现为「删一个 + 增一个」，功能不降级，只是清单里显示两条而不是一条）。
func foldMoves(old, new Snapshot, changes []Change) []Change {
	type inoKey struct{ dev, ino uint64 }
	createdByIno := make(map[inoKey]string, 8)
	deletedByIno := make(map[inoKey]string, 8)
	for _, ch := range changes {
		switch ch.Kind {
		case ChangeCreated:
			if e, ok := new.Entries[ch.Path]; ok && e.HasIno {
				createdByIno[inoKey{e.Dev, e.Ino}] = ch.Path
			}
		case ChangeDeleted:
			if e, ok := old.Entries[ch.Path]; ok && e.HasIno {
				deletedByIno[inoKey{e.Dev, e.Ino}] = ch.Path
			}
		}
	}
	if len(createdByIno) == 0 || len(deletedByIno) == 0 {
		return changes
	}
	movedNew := make(map[string]string, len(createdByIno)) // 新路径 → 旧路径
	for k, newPath := range createdByIno {
		if oldPath, ok := deletedByIno[k]; ok {
			movedNew[newPath] = oldPath
		}
	}
	if len(movedNew) == 0 {
		return changes
	}
	// claimedOld 是被某个 moved 认领的旧路径：它们不能再单独报 deleted，
	// 否则一次改名会在清单里出现两条（rename 算 1 次变更，§8.3.2）。
	claimedOld := make(map[string]bool, len(movedNew))
	for _, oldPath := range movedNew {
		claimedOld[oldPath] = true
	}
	out := make([]Change, 0, len(changes))
	for _, ch := range changes {
		switch ch.Kind {
		case ChangeCreated:
			if oldPath, ok := movedNew[ch.Path]; ok {
				out = append(out, Change{Path: ch.Path, OldPath: oldPath, Kind: ChangeMoved, size: ch.size, hash: ch.hash, mtime: ch.mtime})
				continue
			}
		case ChangeDeleted:
			if claimedOld[ch.Path] {
				continue
			}
		}
		out = append(out, ch)
	}
	return out
}
