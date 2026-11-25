// Package artifacts 是 V2 产物体系的**版本库**。
//
// 职责边界（docs/ARTIFACTS_V2_2026-11-19.md §5.3）：
//   - 产物区（源码）由 Agent 用 write_file 写，路径即意图；
//   - 版本库根是**快照**，内容寻址（blob），只有本包写；
//   - 两者会分叉，且「磁盘领先」是正常状态（§5.7），版本库**不监听** fsnotify。
//
// 版本库根由调用方给（Open(root)），本包不猜位置，因此两套布局并存于同一份代码：
//   - 现状：bridge 传 `<ws>/.artifacts`，源码在 `<ws>/artifacts/<name>/`；
//   - 迁移目标（docs/GLOBAL_ARTIFACTS_MIGRATION_2026-11-24.md §1）：**全局单库**
//     `$HOME/.go-code/artifacts`（DefaultGlobalRoot），源码在 `<root>/<slug>/`，
//     不再有 `artifacts/` 前缀。Phase 1 只把这条路需要的能力（全局 id / ListAll /
//     LookupEntry / 坐标校验）加成新 API，一个现有调用点都不切。
//
// 为什么 ArtifactID 与 VersionID 都必须可复现（而不是随机 id）：
//   - ArtifactID 由入口路径派生 → 同一个产物在任意会话/重启/不同实例上都是同一个 id，
//     前端标签、引用、IPC 参数才有稳定的身份。派生有两种坐标系：旧的
//     `NewArtifactID(wsKey, entry)`（含工作区，仍是 Phase 1 的默认）与全局的
//     `NewArtifactIDForEntry(entry)`（不含工作区，迁移后唯一）；
//   - VersionID 由「排序后的 path→hash」派生 → 内容没变就是同一个版本（幂等短路，§5.5），
//     不会因为「又 publish 了一次」凭空多出版本。
//
// 为什么 wsKey 必须进**旧**坐标系的每个键（§5.6 / §22 R1）：`artifacts/index.html` 在
// 所有工作区里都叫这个名字。凡是「只按 relPath 找产物」的索引，都会让两个工作区串读。
// 全局坐标系换掉了这个前提（entry 本身全局唯一，见 NewArtifactIDForEntry），隔离由
// 坐标而不是 wsKey 承担 —— 过渡期两套索引必须同时维护，这不是冗余。
package artifacts

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"path"
	"sort"
	"strings"
	"time"
)

// ArtifactID 产物稳定身份："art_" + sha256(wsKey\0entry) 的前 8 个十六进制字符。
type ArtifactID string

// artifactIDPrefix ArtifactID 的固定前缀，便于日志与前端识别（也是"这不是路径"的信号）。
const artifactIDPrefix = "art_"

// ArtifactID 由 wsKey + 入口相对路径派生（稳定可复现，§5.2）。
//
// 为什么取前 8 hex（32 bit）就够：id 的碰撞面是本机**单工作区**的产物数量（百级到万级），
// 而不是全网名字空间；真撞了也只影响两个产物互相覆盖，而那是可观测的（meta 里 wsKey/entry
// 对不上），不是静默数据损坏。
func NewArtifactID(wsKey, entry string) ArtifactID {
	sum := sha256.Sum256([]byte(wsKey + "\x00" + entry))
	return ArtifactID(artifactIDPrefix + hex.EncodeToString(sum[:])[:8])
}

// NewArtifactIDForEntry 全局坐标系里的产物 id：`art_` + sha256(entry)[:8]
// （GLOBAL_ARTIFACTS_MIGRATION_2026-11-24 §2）。
//
// 与 NewArtifactID 的唯一差别是**不含工作区**：迁移后一个 entry 在所有窗口/工作区里
// 是同一个产物，切换工作区不该让身份变化（Artifact.WSKey 降级为来源记录）。
//
// entry 先按 NormalizeRel 归一化再哈希：`landing/./index.html` 与 `landing/index.html`
// 是同一个坐标，各得一个 id 会让 publish 与「按路径找产物」互相看不见。归一化失败
// （空/绝对路径/`..`）时按原样哈希 —— 本函数只负责身份，坐标合不合法由
// ValidateArtifactEntry 在写入口上把关，读路径不该因为一条脏路径就把 id 变成另一种算法。
func NewArtifactIDForEntry(entry string) ArtifactID {
	if rel, err := NormalizeRel(entry); err == nil {
		entry = rel
	}
	sum := sha256.Sum256([]byte(entry))
	return ArtifactID(artifactIDPrefix + hex.EncodeToString(sum[:])[:8])
}

// Artifact 产物元信息（§5.2 逐字段对齐；聚合字段由 Latest 版本推导并缓存）。
//
// 为什么要缓存 FileCount/TotalBytes 而不是每次读 manifest：管理页每屏 60 张卡片，
// 1k 产物时"每卡读一个 manifest"就是 60 次随机读，而这两个数字只在 publish 时变。
//
// CoverVersion 与 Latest 分开记：封面来自**某个具体版本**的首页截图。publish 之后
// CoverVersion < Latest 是正常状态（管理页显示"封面待更新"），而不是把封面删掉重来
// ——用户看到的是"内容变了但封面还是旧的"，比空封面诚实。
type Artifact struct {
	ID ArtifactID `json:"id"`
	// WSKey 旧的「归属工作区」。§5.2 时它是隔离键（id 由它派生）；全局库之后降级为
	// **来源工作区**（provenance）：第一次 publish 时记录，后续跨工作区发布不覆盖，
	// UI 用它显示来源标记。隔离不再靠它，而靠 entry 坐标本身。
	WSKey        string `json:"ws_key"`
	Title        string `json:"title"`
	Entry        string `json:"entry"`
	Type         string `json:"type"`
	Latest       int    `json:"latest"`
	DeclaredBy   string `json:"declared_by"`
	FileCount    int    `json:"file_count"`
	TotalBytes   int64  `json:"total_bytes"`
	CoverVersion int    `json:"cover_version,omitempty"`
	CoverHash    string `json:"cover_hash,omitempty"`
	EntryMissing bool   `json:"entry_missing,omitempty"`
	// SourceVersionID 是 Latest 版本的**源码**哈希（stamp 之前）。Design 的幂等判据
	// 用它而不是 VersionID：stamp 会改字节，拿"戳过的字节"比"磁盘源码"永远不相等，
	// 于是每次存盘都会凭空多出版本（§17.5 幂等）。非 Design 类型两者恒相等。
	SourceVersionID string `json:"source_version_id,omitempty"`
	// Boards 是 Latest 版本里的画板（只有 Design 有；按 Order/ID 排序）。
	//
	// 为什么不从 manifest 现算：管理页/抽屉要"这个产物有几块板"时，manifest 的
	// Files 只是一堆路径，前端不该为了一个列表去理解 `boards/<id>.html` 这个约定。
	// 它是**派生缓存**，唯一事实仍是版本文件集合（每次发布重算）。
	//
	// DesignSystem 是 Latest 对应的设计系统摘要（D3-A Slice 3；只有 Design 有，缺文件
	// 为 nil），与 Boards 同一性质：派生缓存，每次发布重算，唯一事实是产物根下的
	// design-system.json。
	Boards       []Board          `json:"boards,omitempty"`
	DesignSystem *DesignSystemRef `json:"design_system,omitempty"`
	Provenance   *Provenance      `json:"provenance,omitempty"`
	CreatedAt    time.Time        `json:"created_at"`
	UpdatedAt    time.Time        `json:"updated_at"`
}

// Provenance 生成来源（§5.2）：脚本产物不是"Agent 手写"的，要能"重新生成"。
type Provenance struct {
	Script  string `json:"script"`
	Cmdline string `json:"cmdline,omitempty"`
}

// ArtifactVersion 一个不可变版本（§5.2）。
//
// Files 的键是**工作区相对 posix 路径**、值是 blob 的内容哈希：路径是"快照里的名字"，
// 哈希是"快照里的内容"。两者分开才能去重（同内容只存一份）且保持可复现。
type ArtifactVersion struct {
	ArtifactID ArtifactID        `json:"artifact_id"`
	Version    int               `json:"version"`
	VersionID  string            `json:"version_id"`
	Entry      string            `json:"entry"`
	Files      map[string]string `json:"files"`
	TotalBytes int64             `json:"total_bytes"`
	Kind       string            `json:"kind"`
	// SourceVersionID 是 stamp **之前**那份源码的版本哈希（D3-A §2/§3）。
	//
	// 为什么版本里要存两份哈希：VersionID 描述"这一版的字节"（可能带 data-nid），
	// 幂等却必须比"源码有没有变"（SourceVersionID）。只存 VersionID 的话，设计稿
	// 第一次 stamp 之后每次 publish 都会得到"与 Latest 不同"的结论 —— 版本爆炸。
	// 老 manifest 没有这个字段（空串），幂等退回比 VersionID（与 Slice 0 之前一致）。
	SourceVersionID string `json:"source_version_id,omitempty"`
	// Stamp 是这一版的 stamping 计数（Kind=stamp 时必有；snapshot 上 Allocated 恒 0）。
	Stamp     *StampInfo `json:"stamp,omitempty"`
	CreatedAt time.Time  `json:"created_at"`
}

// 版本 Kind：snapshot = 整份快照；stamp = Design type 的增量戳。
const (
	KindSnapshot = "snapshot"
	KindStamp    = "stamp"
)

// type 枚举（§6.8）。存常量而不是散落的字符串字面量：UI 的能力矩阵、导出的矩阵、
// 编辑的可用性都以这个枚举为唯一事实源。
//
// TypeWhiteboard / TypeBoard 是**入口文件名即类型**的成员（`whiteboard.json` /
// `board.json`，见 whiteboard.go / board.go）：它们的入口不是页面，预览宿主不该按
// HTML 去渲染它们。
const (
	TypeHTML       = "html"
	TypeMarkdown   = "markdown"
	TypeSVG        = "svg"
	TypePDF        = "pdf"
	TypeSlides     = "slides"
	TypeDesign     = "design"
	TypeReact      = "react"
	TypeWhiteboard = "whiteboard"
	// TypeBoard 是 Design Workbench 的画布文档（board.json）：它不是页面，也不是
	// "白板 scene 的别名"，而是 nodes+edges+viewport 的版本化文档。TypeWhiteboard
	// 保留为 Slice 1 兼容类型（现有白板 UI 仍只认它，Phase 2 之后逐步只读）。
	TypeBoard = "board"
)

// declared_by 取值（§5.2）：谁把这个文件认定为产物入口。
//
// 记下来不是为了审计好看，而是**入口选定有争议时能解释**（manifest 声明的入口
// 与评分选出的不一致时，用户需要知道为什么选了这个）。
const (
	DeclaredByTool       = "tool"
	DeclaredByManifest   = "manifest"
	DeclaredByConvention = "convention"
	DeclaredByScore      = "score"
	DeclaredByUser       = "user"
)

// ErrArtifactNotFound 产物不存在（已被删除 / 从未发布）。
var ErrArtifactNotFound = errors.New("artifact not found")

// ErrVersionNotFound 版本不存在（已被保留策略回收，§6.7 VERSION_GONE）。
var ErrVersionNotFound = errors.New("version not found")

// ErrVersionCorrupt 版本数据损坏：manifest 在但 blob 缺失/不可读（§6.7 VERSION_CORRUPT）。
//
// 与 ErrVersionNotFound 必须分开：前者是"这份数据坏了，重新发布即可"，后者是
// "这个版本已经按保留策略回收了"。前端对两者的说法完全不同（一个是告警，一个是提示）。
var ErrVersionCorrupt = errors.New("version corrupt")

// ErrInvalidPath 相对路径非法（绝对路径、`..` 逃逸、空路径）。
var ErrInvalidPath = errors.New("invalid artifact path")

// ValidType type 是否在 §6.8 的枚举内。
func ValidType(t string) bool {
	switch t {
	case TypeHTML, TypeMarkdown, TypeSVG, TypePDF, TypeSlides, TypeDesign, TypeReact, TypeWhiteboard, TypeBoard:
		return true
	}
	return false
}

// InferType 由入口扩展名推导 type（§6.8 规则 1：manifest > 扩展名 > html）。
//
// 大小写不敏感：模型产出的 `Index.HTML` 与 `.html` 是同一个东西，不该因此被判成
// 未知类型再回退到 html——那会让 `.MD` 被当成 html 预览（渲染出原始 Markdown 文本）。
//
// board 与 whiteboard 都是**按文件名**而不是扩展名认的：`.json` 的默认仍是 html
// （既有行为，发布一份 data.json 不会被突然标成画布文档），只有 basename ==
// board.json / whiteboard.json 才是画布文档。这两条规则与 IsBoardEntry /
// IsWhiteboardEntry 是同一份判定。
//
// 顺序（board 先于 whiteboard）只影响可读性：两个文件名互斥，不会同时命中；把新类型
// 放在判断链前面，新增画布类型时不必回头重排这里的条件。
func InferType(entry string) string {
	if IsBoardEntry(entry) {
		return TypeBoard
	}
	if IsWhiteboardEntry(entry) {
		return TypeWhiteboard
	}
	switch strings.ToLower(path.Ext(entry)) {
	case ".md", ".markdown":
		return TypeMarkdown
	case ".svg":
		return TypeSVG
	case ".pdf":
		return TypePDF
	case ".tsx", ".jsx":
		return TypeReact
	default:
		return TypeHTML
	}
}

// VersionID 版本哈希（§5.5）：键排序后对 `path\x00hash\n` 求 sha256。
//
// 两条性质都是产品行为，不是实现细节：
//   - **顺序无关**：同一个 Files map 无论怎么遍历都得到同一个版本 → publish 幂等短路成立；
//   - **同内容同 hash**：文件一个字节都不差就是同一个版本，不产生"空版本"。
//
// 单文件变动必然改变结果（哈希进摘要），所以它同时也是"内容是否真的变了"的判据。
func VersionID(files map[string]string) string {
	keys := make([]string, 0, len(files))
	for k := range files {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	h := sha256.New()
	for _, k := range keys {
		fmt.Fprintf(h, "%s\x00%s\n", k, files[k])
	}
	return hex.EncodeToString(h.Sum(nil))
}

// NormalizeRel 把路径归一化成「工作区相对 posix 路径」，非法时返回 ErrInvalidPath。
//
// 全局库之后它归一化的是「全局根相对 posix 路径」：规则一模一样（不许绝对路径 / `..` /
// NUL / 空串，统一分隔符），变的只是坐标系。entry 的额外约束（首段 slug、保留名、
// 至少两层）在 ValidateArtifactEntry 里，只对新写入口生效 —— 旧产物仍要能读能写。
//
// 为什么版本库**自己**再校验一遍（调用方已经校验过）：Files 的键就是版本哈希的输入，
// 一个 `../x` 或绝对路径进到键里，会让同一个文件在不同调用方下产生不同版本哈希
// （相对 vs 绝对），幂等短路立刻失效。这里是唯一入口，所以必须自己守。
func NormalizeRel(p string) (string, error) {
	s := strings.TrimSpace(strings.ReplaceAll(p, "\\", "/"))
	if s == "" {
		return "", fmt.Errorf("%w: empty path", ErrInvalidPath)
	}
	if strings.Contains(s, "\x00") {
		return "", fmt.Errorf("%w: %q contains NUL", ErrInvalidPath, p)
	}
	if strings.HasPrefix(s, "/") || (len(s) > 1 && s[1] == ':') {
		return "", fmt.Errorf("%w: %q is absolute", ErrInvalidPath, p)
	}
	clean := path.Clean(s)
	if clean == "." || clean == ".." || strings.HasPrefix(clean, "../") {
		return "", fmt.Errorf("%w: %q escapes the workspace", ErrInvalidPath, p)
	}
	return clean, nil
}

// Validate 校验产物元信息的不变性（读盘/回放后的自检用）。
//
// 为什么读路径也要校验：index.json 与 journal 是**我们自己的格式**，但它们在磁盘上，
// 用户/脚本完全可能改坏（版本库对模型只读，对用户不是）。把坏记录当成"没有这个产物"
// 比让管理页带着空 id/空 entry 渲染要可控。
func (a Artifact) Validate() error {
	if a.ID == "" || !strings.HasPrefix(string(a.ID), artifactIDPrefix) {
		return fmt.Errorf("artifact id %q is not derived (%s prefix)", a.ID, artifactIDPrefix)
	}
	if a.WSKey == "" {
		return errors.New("artifact ws_key is empty (every artifact must be workspace-scoped)")
	}
	if _, err := NormalizeRel(a.Entry); err != nil {
		return fmt.Errorf("artifact entry %q: %w", a.Entry, err)
	}
	if a.Type != "" && !ValidType(a.Type) {
		return fmt.Errorf("artifact type %q is not in the §6.8 enum", a.Type)
	}
	if a.Latest < 0 {
		return fmt.Errorf("artifact latest = %d, want >= 0", a.Latest)
	}
	// 设计系统摘要只能挂在 design 产物上（D3-A Slice 3）：挂在别的类型上说明 meta.json
	// 被写坏了，而 UI 会据此以为一个 html 产物有 tokens。
	if a.DesignSystem != nil {
		if a.Type != TypeDesign {
			return fmt.Errorf("artifact type %q must not carry a design system", a.Type)
		}
		if a.DesignSystem.Schema < 1 {
			return fmt.Errorf("design system schema = %d, want >= 1", a.DesignSystem.Schema)
		}
	}
	return nil
}

// Validate 校验版本记录自洽：版本号、版本哈希、入口与文件集合必须互相对得上。
//
// 四条都要查，因为它们各自能单独坏掉：
//   - Latest 版本号在路径里（v<N>/manifest.json），与内容不符 = 目录名与记录打架；
//   - VersionID 必须等于 Files 的哈希，否则幂等短路会认错版本；
//   - Entry 必须在 Files 里，否则「打开产物」指向一个快照里不存在的文件；
//   - Kind 与 Stamp 必须自洽（stamp ⟺ 本次分配过 nid），否则保留策略按错误的分账
//     回收版本（§17.5「stamp 单独计数」）。
func (v ArtifactVersion) Validate() error {
	if v.ArtifactID == "" {
		return errors.New("version artifact_id is empty")
	}
	if v.Version < 1 {
		return fmt.Errorf("version number = %d, want >= 1", v.Version)
	}
	if len(v.Files) == 0 {
		return errors.New("version has no files")
	}
	for p, h := range v.Files {
		if _, err := NormalizeRel(p); err != nil {
			return fmt.Errorf("version file %q: %w", p, err)
		}
		if len(h) != 64 {
			return fmt.Errorf("version file %q has blob hash %q (want 64 hex chars)", p, h)
		}
	}
	if v.Entry != "" {
		if _, ok := v.Files[v.Entry]; !ok {
			return fmt.Errorf("version entry %q is not in files", v.Entry)
		}
	}
	if v.VersionID != "" && v.VersionID != VersionID(v.Files) {
		return errors.New("version_id does not match files (hash mismatch)")
	}
	if v.Kind != "" && v.Kind != KindSnapshot && v.Kind != KindStamp {
		return fmt.Errorf("version kind %q is not snapshot|stamp", v.Kind)
	}
	// SourceVersionID 与 VersionID 同一口径（64 hex）：它是幂等判据，坏值会让
	// "内容没变"被当成"变了"（版本爆炸）或反之（静默丢改动）。
	if v.SourceVersionID != "" && len(v.SourceVersionID) != 64 {
		return fmt.Errorf("version source_version_id %q is not a 64-hex hash", v.SourceVersionID)
	}
	// Kind 与 Stamp 必须自洽（§2）：stamp 版本 = 这一次真的分配了新 nid；
	// 一个 nid 都没分配（全部按指纹复用/源码自带）就不是 stamp，只是 snapshot。
	// 反过来，Kind=stamp 却没有 Stamp 计数说明记录被写坏了 —— 保留策略要按它分账，
	// 读到一个"看起来是 stamp、其实不知道"的版本会让配额算错。
	switch {
	case v.Kind == KindStamp && (v.Stamp == nil || v.Stamp.Allocated <= 0):
		return errors.New("version kind=stamp requires stamp.allocated > 0")
	case v.Kind == KindSnapshot && v.Stamp != nil && v.Stamp.Allocated > 0:
		return errors.New("version kind=snapshot must not allocate nids (kind should be stamp)")
	}
	return nil
}

// Files 返回版本文件集合的**副本**（调用方可能排序/改动，不能让它改到共享 map）。
func (v ArtifactVersion) FilePaths() []string {
	out := make([]string, 0, len(v.Files))
	for p := range v.Files {
		out = append(out, p)
	}
	sort.Strings(out)
	return out
}
