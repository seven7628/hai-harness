package artifacts

// export.go 产物导出（§16）：HTML 单文件、Markdown、ZIP（design 是画板包，见 ExportZip）。
//
// 三条不可协商的前提（§16.2）：
//  1. **只读版本快照**：本文件只通过 ver.Files 取文件，绝不碰产物区（工作区）。
//     调用方给什么版本就导什么版本 —— 磁盘上现在的内容与这次导出无关；
//  2. **导出不改 artifact**：这里没有 Store 写路径，也不回写任何索引；
//  3. **半成品必须清理**：所有输出先写同目录临时文件再 rename；失败时临时文件与
//     已建的 `<name>_assets/` 都被删掉，调用方不会看到一个"看起来成功"的残缺文件。
//
// 为什么 HTML 内联用 x/net/html 解析而不是正则替换：导出要在**已注入**的页面上工作
// （预览宿主会给元素加 data-src/data-nid、往 head 插 __inspector.js）。正则既剥不干净
// 这些注入，也处理不了 `<style>` 里的 `url(...)` 与属性值里的实体。解析成 DOM 后
// 按标签处理、再渲染，剥离与内联就是同一棵树上的两种变换。

import (
	"archive/zip"
	"bytes"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"unicode/utf8"

	"golang.org/x/net/html"
	"golang.org/x/net/html/atom"
)

// 导出上限（§16.2 约束 5 / 10）。写成常量而不是配置：
//
//	单文件 50MB  —— 超过它的单文件不是"导出的产物"，是误把视频/数据库当页面；
//	ZIP 200MB    —— 单包上限，防止一次导出把磁盘写满；
//	内联资源 512KB —— HTML 内联图片的单张上限，超过就保留相对引用（见降级说明）。
const (
	maxExportFileBytes  = 50 << 20
	maxExportZipBytes   = 200 << 20
	maxInlineAssetBytes = 512 << 10
	maxTitleRunes       = 80
)

// ErrTooLarge 导出的单个文件超过 50MB（§6.7 TOO_LARGE）。
var ErrTooLarge = errors.New("artifact export too large")

// ErrUnsupported 该产物类型不支持这种导出格式（§6.7 UNSUPPORTED；§16.1 design 的 HTML/Markdown）。
var ErrUnsupported = errors.New("artifact export unsupported")

// FileSource 版本库存取的读接口：按 (产物, 版本, 相对路径) 取字节。
//
// 用接口而不是直接收 *Store：导出只需要"读一个快照文件"，这让测试可以用纯内存
// fake 构造超大/损坏/缺失的边界，而不必先往磁盘上落一个真的版本库。
type FileSource interface {
	ReadVersionFile(id ArtifactID, version int, rel string) ([]byte, error)
}

// ExportResult 一次导出的结果（Path 是绝对路径，§16.2 约束 8）。
//
// Warnings 是**降级记录**，不是错误：导出成功但少内联了一张图、或 Markdown 是有损
// 转换时，用户需要知道"这份文件与预览不完全一样"，而不是看到一个静默的差异。
type ExportResult struct {
	Path     string
	Bytes    int64
	Warnings []string
}

// ExportHTML 把版本快照导成单个自包含 HTML 文件。
//
// 内联范围：`<link rel=stylesheet>`、`<script src>`、`<img src>`、`<source src>`、
// `<video src/poster>`、`<audio src>`、`<track src>`、`<input src>`、`<link rel=icon>`，
// 以及 CSS（外链与 `<style>`/`style=` 属性）里的 `url(...)`。
// 剥离：`data-src`、`data-nid`、注入的 `__inspector.js` 脚本、`<base>`。
func ExportHTML(src FileSource, art Artifact, ver ArtifactVersion, dst string) (ExportResult, error) {
	// D3-A Slice 5 / §16.1：design 的 HTML 列是 UNSUPPORTED。一份 design 是多块画板
	// + 共享资产，压成单个 .html 只能留下其中一块（其余画板静默消失）；判定放在
	// 读文件之前，因为这是 (type, format) 的格式矩阵结论，不是这一版内容的问题。
	if art.Type == TypeDesign {
		return ExportResult{}, fmt.Errorf("%w: design artifacts have no single-file html export (use zip)", ErrUnsupported)
	}
	r, err := newExportRun(src, art, ver)
	if err != nil {
		return ExportResult{}, err
	}
	raw, err := r.read(r.entry)
	if err != nil {
		return ExportResult{}, err
	}
	doc, err := html.Parse(bytes.NewReader(raw))
	if err != nil {
		return ExportResult{}, fmt.Errorf("artifacts: parse %s: %w", r.entry, err)
	}
	r.processHTML(doc, r.entryDir)

	var buf bytes.Buffer
	if err := html.Render(&buf, doc); err != nil {
		return ExportResult{}, fmt.Errorf("artifacts: render %s: %w", r.entry, err)
	}
	if int64(buf.Len()) > maxExportFileBytes {
		return ExportResult{}, fmt.Errorf("%w: exported html is %d bytes (limit %d)", ErrTooLarge, buf.Len(), maxExportFileBytes)
	}
	n, err := writeExportFile(dst, func(w io.Writer) error {
		_, err := w.Write(buf.Bytes())
		return err
	})
	if err != nil {
		return ExportResult{}, err
	}
	return ExportResult{Path: absPath(dst), Bytes: n, Warnings: r.warnings()}, nil
}

// ExportMarkdown 把版本快照导成 Markdown。
//
// 两条路径的产品语义不同，warnings 也不同：
//   - 入口是 `.md`：**原文输出**（一个字都不改），只把本地图片复制到
//     `<name>_assets/` 并改写引用 —— 仍然无损，warnings 只记缺失/外部资源；
//   - 入口不是 `.md`：由 HTML **粗略**转文本（标题/段落/列表/链接/图片），
//     样式、脚本、布局全部丢失 —— 必须返回"有损转换"warning（§16.2 约束 3）。
func ExportMarkdown(src FileSource, art Artifact, ver ArtifactVersion, dst string) (ExportResult, error) {
	r, err := newExportRun(src, art, ver)
	if err != nil {
		return ExportResult{}, err
	}
	if art.Type == TypeDesign {
		// §16.1：design 的 Markdown 列是 UNSUPPORTED（按画板分节没有文本等价物）。
		// 提示语指向 zip：design 的 PDF/PNG 列同样不存在，让用户去试一个也不支持的
		// 格式只会多一次失败（Slice 5 的格式矩阵里 design 只有 zip）。
		return ExportResult{}, fmt.Errorf("%w: design artifacts have no markdown equivalent (use zip)", ErrUnsupported)
	}
	ext := strings.ToLower(path.Ext(r.entry))
	if ext == ".md" || ext == ".markdown" || art.Type == TypeMarkdown {
		return r.exportMarkdownSource(dst)
	}
	return r.exportMarkdownFromHTML(dst)
}

// ExportZip 把版本快照打成一个 ZIP（§16.2 约束 10：只打 Files）。
//
// 两种形状，由 type 决定（与闭包/改稿范围同一个判据，见 ArtifactRootFor）：
//
//	非 design（Slice 5 之前的行为，一个字没改）：条目数恒等于 len(ver.Files)，
//	          目录结构按入口所在目录为根保留 —— 解压即站点，而不是
//	          `artifacts/demo/...` 这种工作区前缀。
//
//	design（D3-A Slice 5）：导出的是**画板包**，ZIP 根 = 产物根（`boards/` 的父目录）：
//
//	    boards/**            画板与共享资产（boards/assets/**）
//	    design-system.json   设计系统 tokens（存在时；本文件只按名字收，不解析）
//	    design.json          模型写的原始画板清单（存在时，见下）
//	    boards.json          **生成**的已解析画板清单（见 buildBoardsManifest）
//
// 为什么 design 以产物根而不是入口目录为根：design 的入口通常就是
// `boards/<id>.html`，以入口目录为根会得到 `home.html` + `assets/…` —— 解压后既没有
// "这是哪块板"的信息，boards.json 里的 entry 也指不回 `boards/`。
//
// 为什么保留 design.json（计划 §6 的清单里只写了 boards/** + design-system.json +
// boards.json）：design 是**唯一**能落地的导出格式（html/markdown 都 UNSUPPORTED），
// 而 design.json 是模型亲手写的原始标注；只导出生成的 boards.json 会让用户拿到一份
// 无法再编辑/再发布的副本。两份清单的分工写在文件里：design.json = 输入（标注），
// boards.json = 输出（文件事实 + 标注合并后的结果）。
//
// 不导出的根文件：入口页（`index.html`，封面/导航，不是画板）、README 等。计划 §6
// 只要求画板与设计系统；多带一个根页面会让"解压即画板包"的契约变模糊。根文件是
// 显式白名单（design.json / design-system.json / boards/**），新增一个要改这里。
func ExportZip(src FileSource, art Artifact, ver ArtifactVersion, dst string) (ExportResult, error) {
	r, err := newExportRun(src, art, ver)
	if err != nil {
		return ExportResult{}, err
	}
	if art.Type == TypeDesign {
		return r.exportDesignZip(dst)
	}
	return r.exportSnapshotZip(dst)
}

// exportSnapshotZip 非 design 的 ZIP：逐文件原样打包（条目名见 ExportZip 注释）。
func (r *exportRun) exportSnapshotZip(dst string) (ExportResult, error) {
	paths := r.ver.FilePaths()
	entries := make([]string, len(paths))
	seen := make(map[string]string, len(paths))
	for i, rel := range paths {
		name := zipEntryName(r.entryDir, rel)
		if prev, dup := seen[name]; dup && prev != rel {
			// 入口目录之外的同名文件（如 ../shared/index.html）不能互相覆盖：
			// 退回完整工作区相对路径，宁可多一层目录也不丢文件。
			name = rel
		}
		seen[name] = rel
		entries[i] = name
	}
	var total int64
	n, err := writeExportFile(dst, func(w io.Writer) error {
		zw := zip.NewWriter(w)
		for i, rel := range paths {
			b, err := r.read(rel)
			if err != nil {
				return err
			}
			if err := writeZipEntry(zw, entries[i], b, &total); err != nil {
				return err
			}
		}
		return zw.Close()
	})
	if err != nil {
		return ExportResult{}, err
	}
	return ExportResult{Path: absPath(dst), Bytes: n, Warnings: r.warnings()}, nil
}

// exportDesignZip 画板包（见 ExportZip 注释的形状与理由）。
//
// 条目只来自两处：产物根下的白名单文件，以及生成的 boards.json。名字一律由
// zipNameUnderRoot 映射，**不接受**调用方给的路径 —— 这是这条路径上唯一的 zip-slip
// 面（版本键里出现 `..` 或绝对路径时直接丢弃该条目，而不是"修好"它）。
//
// HTML 条目剥 data-src/data-nid（宿主注入/stamping 写的元数据，不是源码）；其余
// 资产逐字节保留（字体/图片的字节变了就等于换了一张图）。
func (r *exportRun) exportDesignZip(dst string) (ExportResult, error) {
	// ArtifactRootFor 已经归一化（"": 工作区根；否则无首尾斜杠的相对目录）。
	root := ArtifactRootFor(r.entry, TypeDesign)
	type designZipEntry struct {
		name string // ZIP 内名字（相对产物根）
		rel  string // 版本快照键（工作区相对）
	}
	entries := make([]designZipEntry, 0, len(r.ver.Files))
	for _, rel := range r.ver.FilePaths() {
		name, ok := zipNameUnderRoot(root, rel)
		if !ok {
			// 产物根之外的文件按设计不导出（不吵）；但非法/非规范化键是坏数据，
			// 静默少一个文件是导出最难查的问题，所以要说出来。
			if clean, err := NormalizeRel(rel); err != nil || clean != rel {
				r.warnf("跳过非法或非规范化的版本路径 %q", rel)
			}
			continue
		}
		if name == exportBoardsManifestFile {
			// 产物根自带一个 boards.json：生成的那份才是契约（消费侧只认它），
			// 覆盖并留 warning，而不是让两个同名条目在包里打架。
			r.warnf("产物根已有 %s，导出时以生成的画板清单覆盖", exportBoardsManifestFile)
			continue
		}
		if !isDesignExportFile(name) {
			continue
		}
		entries = append(entries, designZipEntry{name: name, rel: rel})
	}
	manifest, err := r.buildBoardsManifest(root)
	if err != nil {
		return ExportResult{}, err
	}
	var total int64
	n, err := writeExportFile(dst, func(w io.Writer) error {
		zw := zip.NewWriter(w)
		for _, e := range entries {
			b, err := r.read(e.rel)
			if err != nil {
				return err
			}
			if IsHTMLDocument(e.name) {
				b = stripExportHostAttrs(b)
			}
			if err := writeZipEntry(zw, e.name, b, &total); err != nil {
				return err
			}
		}
		if err := writeZipEntry(zw, exportBoardsManifestFile, manifest, &total); err != nil {
			return err
		}
		return zw.Close()
	})
	if err != nil {
		return ExportResult{}, err
	}
	return ExportResult{Path: absPath(dst), Bytes: n, Warnings: r.warnings()}, nil
}

const (
	// exportBoardsManifestFile 导出的已解析画板清单（生成文件，位于 ZIP 根）。
	exportBoardsManifestFile = "boards.json"
)

// designBoardsManifest 是 `boards.json` 的形状。
//
// 与 design.json 同一代 schema（designManifestSchema），但语义是**已解析**：
//   - boards 来自文件事实（`boards/<id>.html` 存在 = 板存在），再按 design.json
//     合并标题/顺序/尺寸（MergeDesignManifest）—— 清单里写了但文件没有的板不会出现；
//   - entry 是 **ZIP 内相对路径**（`boards/home.html`），不是 design.json 里的工作区
//     相对路径：解压后没有工作区，`artifacts/landing/boards/home.html` 指不到任何文件；
//   - boards 恒为数组（空时 `[]` 而不是 null）：消费侧可以直接 `.length` / `.map()`。
//
// 字段顺序由 struct 固定、boards 顺序由 sortBoards 固定 → 同一份版本两次导出得到
// 逐字节相同的 boards.json（可复现，便于测试与 diff）。
type designBoardsManifest struct {
	Schema       int     `json:"schema"`
	Title        string  `json:"title,omitempty"`
	DefaultBoard string  `json:"default_board,omitempty"`
	Boards       []Board `json:"boards"`
}

// buildBoardsManifest 生成 boards.json 的字节。
//
// design.json 的两种坏数据都**降级而不是失败**（导出的主体是画板文件，元数据坏了
// 不该让人拿不到画板）：读不到 / 解析不了 → warning + 只按文件推导；schema 比本进程
// 新 → ParseDesignManifest 已拒绝，同样降级。
func (r *exportRun) buildBoardsManifest(root string) ([]byte, error) {
	files := make(map[string]string, len(r.ver.Files))
	for rel, hash := range r.ver.Files {
		name, ok := zipNameUnderRoot(root, rel)
		if !ok || !strings.HasPrefix(name, DesignBoardsDir+"/") {
			continue
		}
		files[rel] = hash
	}
	boards := BoardsFromFiles(files)
	out := designBoardsManifest{Schema: designManifestSchema}
	manifestRel := path.Join(root, DesignManifestFile)
	if _, inSnapshot := r.ver.Files[manifestRel]; inSnapshot {
		b, err := r.read(manifestRel)
		if err != nil {
			r.warnf("%s 读取失败，boards.json 只按文件推导：%v", DesignManifestFile, err)
		} else if m, perr := ParseDesignManifest(b); perr != nil {
			r.warnf("%s 解析失败，boards.json 只按文件推导：%v", DesignManifestFile, perr)
		} else {
			out.Title = m.Title
			out.DefaultBoard = m.DefaultBoard
			boards = MergeDesignManifest(boards, m)
		}
	}
	out.Boards = make([]Board, 0, len(boards))
	for _, b := range boards {
		name, ok := zipNameUnderRoot(root, b.Entry)
		if !ok {
			continue // 理论上不可达：boards 是从已过滤的文件集合推导出来的
		}
		b.Entry = name
		out.Boards = append(out.Boards, b)
	}
	if out.DefaultBoard != "" && !boardsContainID(out.Boards, out.DefaultBoard) {
		// 默认板指向一块不存在的板：已解析清单不该留一个打开必 404 的默认项。
		out.DefaultBoard = ""
	}
	b, err := json.MarshalIndent(out, "", "  ")
	if err != nil {
		return nil, fmt.Errorf("artifacts: marshal %s: %w", exportBoardsManifestFile, err)
	}
	return append(b, '\n'), nil
}

// isDesignExportFile design ZIP 的根文件白名单（见 ExportZip 注释）。
func isDesignExportFile(name string) bool {
	if name == DesignManifestFile || name == DesignSystemFile {
		return true
	}
	return strings.HasPrefix(name, DesignBoardsDir+"/")
}

// zipNameUnderRoot 把版本快照键映射成"落在 root 之内"的 ZIP 条目名。
//
// 路径安全的两道闸都在这里：
//   - 快照键先过 NormalizeRel（拒绝绝对路径、NUL 与 `..` 逃逸），且要求归一化后
//     与原文相同 —— 非规范化键（`./a`、`a/../b`）在版本库里本来就是坏数据（r.read
//     也按规范化键查 Files），导出时丢弃而不是替它猜一个目标；
//   - 名字必须是 root 的**子路径**；映射后再归一化一次并比对，保证 `name` 不会
//     以 `../` 开头或等于 `.`。
func zipNameUnderRoot(root, rel string) (string, bool) {
	clean, err := NormalizeRel(rel)
	if err != nil || clean != rel {
		return "", false
	}
	name := clean
	if root != "" {
		if !strings.HasPrefix(clean, root+"/") {
			return "", false
		}
		name = clean[len(root)+1:]
	}
	if name == "" || name == "." || name == DesignBoardsDir {
		return "", false
	}
	if got, err := NormalizeRel(name); err != nil || got != name {
		return "", false
	}
	return name, true
}

// stripExportHostAttrs 字节保真地剥掉 `data-src`（预览注入）与 `data-nid`（stamping）。
//
// 与 StripStampedBytes 共用 stripAttrFromTag 这条扫描器，而不是解析成 DOM 再
// Render：导出的是**产物源码**，重排属性/统一引号/重写实体会让导出的画板与源文件
// 不再逐字节可比（diff、再发布、按 data-src 回查源码都依赖这一点）。文本、注释、
// 结束标签与其余属性原样带出；tokenizer 未消费的尾部残片也原样带出，绝不丢字节。
//
// 只删这两个精确名字（大小写不敏感，见 stripAttrFromTag 的 EqualFold）：
// `data-component` 之类是页面自己的属性，不在剥离表里。
func stripExportHostAttrs(src []byte) []byte {
	z := html.NewTokenizer(bytes.NewReader(src))
	var buf bytes.Buffer
	buf.Grow(len(src))
	consumed := 0
	for {
		tt := z.Next()
		if tt == html.ErrorToken {
			buf.Write(src[consumed:])
			break
		}
		raw := z.Raw()
		consumed += len(raw)
		if tt == html.StartTagToken || tt == html.SelfClosingTagToken {
			raw = stripAttrFromTag(raw, "data-src")
			raw = stripAttrFromTag(raw, "data-nid")
		}
		buf.Write(raw)
	}
	return buf.Bytes()
}

// writeZipEntry 写一个条目，并把**未压缩**字节计入总上限（§16.2 约束 5）。
//
// 计数放在写之前：超过 200MB 时连最后那个条目都不写，而不是先落盘再报错。
func writeZipEntry(zw *zip.Writer, name string, b []byte, total *int64) error {
	*total += int64(len(b))
	if *total > maxExportZipBytes {
		return fmt.Errorf("%w: zip exceeds %d bytes", ErrTooLarge, maxExportZipBytes)
	}
	f, err := zw.CreateHeader(&zip.FileHeader{Name: name, Method: zip.Deflate})
	if err != nil {
		return err
	}
	_, err = f.Write(b)
	return err
}

func boardsContainID(boards []Board, id string) bool {
	for _, b := range boards {
		if b.ID == id {
			return true
		}
	}
	return false
}

// ExportFileName 规范导出文件名 `<title>-<versionShort>.<ext>`（§16.2 约束 4）。
//
// dst 由调用方拼（含输出目录 `<ws>/.artifacts/exports/`），本函数只负责**名字**：
// 标题做文件系统安全化（去 `/\\:*?"<>|` 与控制字符、截断 80 字符），
// versionShort 取 VersionID 前 8 位（没有 VersionID 时退回 `v<N>`）—— 同一标题的
// 多个版本因此不会互相覆盖，且文件名可复现（同内容同 hash 同名）。
func ExportFileName(art Artifact, ver ArtifactVersion, ext string) string {
	title := sanitizeFileTitle(art.Title)
	if title == "" {
		title = sanitizeFileTitle(defaultTitle(firstNonEmpty(ver.Entry, art.Entry)))
	}
	if title == "" {
		title = "artifact"
	}
	suffix := strings.TrimPrefix(strings.ToLower(strings.TrimSpace(ext)), ".")
	if suffix == "" {
		suffix = "bin"
	}
	return title + "-" + versionShort(ver) + "." + suffix
}

// ——————————————————————————— 导出运行态 ———————————————————

type exportRun struct {
	src      FileSource
	art      Artifact
	ver      ArtifactVersion
	entry    string // 归一化后的入口相对路径
	entryDir string // 入口所在目录（ZIP 的根）
	warns    map[string]struct{}
}

func newExportRun(src FileSource, art Artifact, ver ArtifactVersion) (*exportRun, error) {
	if src == nil {
		return nil, errors.New("artifacts: export requires a FileSource")
	}
	id := ver.ArtifactID
	if id == "" {
		id = art.ID
	}
	if id == "" {
		return nil, errors.New("artifacts: export requires an artifact id")
	}
	ver.ArtifactID = id
	if len(ver.Files) == 0 {
		return nil, fmt.Errorf("%w: %s v%d has no files", ErrVersionCorrupt, id, ver.Version)
	}
	entry := strings.TrimSpace(ver.Entry)
	if entry == "" {
		entry = strings.TrimSpace(art.Entry)
	}
	if entry == "" {
		return nil, fmt.Errorf("%w: artifact %s has no entry", ErrEntryMissing, id)
	}
	clean, err := NormalizeRel(entry)
	if err != nil {
		return nil, fmt.Errorf("%w: %q", ErrEntryMissing, entry)
	}
	if _, ok := ver.Files[clean]; !ok {
		// 快照自己不自洽（入口不在 Files 里）→ 版本损坏，而不是"入口文件缺失"：
		// 后者是产物区的问题（ENTRY_MISSING），这里是版本库的问题。
		return nil, fmt.Errorf("%w: entry %s is not in %s v%d", ErrVersionCorrupt, clean, id, ver.Version)
	}
	return &exportRun{
		src:      src,
		art:      art,
		ver:      ver,
		entry:    clean,
		entryDir: path.Dir(clean),
		warns:    map[string]struct{}{},
	}, nil
}

// read 取快照里的一个文件字节，并施加单文件 50MB 上限。
func (r *exportRun) read(rel string) ([]byte, error) {
	clean, err := NormalizeRel(rel)
	if err != nil {
		return nil, err
	}
	if _, ok := r.ver.Files[clean]; !ok {
		// 三分法（与 read.go 一致）：文件不在这一版里 ≠ 版本被回收。前者是"页面引用了一张
		// 不存在的图"（可解释、可修复），后者是"版本已被 GC"（需要重新发布）；混用会让
		// bridge 把前者映射成 VERSION_GONE，前端于是提示"只保留最近 10 版"，答非所问。
		return nil, fmt.Errorf("%w: %s is not in %s v%d", ErrFileNotFound, clean, r.ver.ArtifactID, r.ver.Version)
	}
	b, err := r.src.ReadVersionFile(r.ver.ArtifactID, r.ver.Version, clean)
	if err != nil {
		return nil, err
	}
	if int64(len(b)) > maxExportFileBytes {
		return nil, fmt.Errorf("%w: %s is %d bytes (limit %d)", ErrTooLarge, clean, len(b), maxExportFileBytes)
	}
	return b, nil
}

func (r *exportRun) warnf(format string, args ...any) {
	r.warns[fmt.Sprintf(format, args...)] = struct{}{}
}

func (r *exportRun) warnings() []string {
	out := make([]string, 0, len(r.warns))
	for w := range r.warns {
		out = append(out, w)
	}
	sort.Strings(out) // 同一输入必须得到同一份 warnings（可复现，便于测试与 diff）
	return out
}

// resolveRef 把 HTML/CSS/Markdown 里的引用解析成快照相对路径。
//
// 返回 false 表示"不是本地快照资源"（外链、data:、锚点、`//host`）或"本地缺失"；
// 本地缺失会记 warning —— 静默保留一个失效引用，是导出最常见的"看起来成功了"。
func (r *exportRun) resolveRef(baseDir, ref string) (string, bool) {
	raw := strings.TrimSpace(ref)
	if raw == "" || strings.HasPrefix(raw, "#") || strings.HasPrefix(raw, "//") || hasURLScheme(raw) {
		return "", false
	}
	p := raw
	if i := strings.IndexAny(p, "?#"); i >= 0 {
		p = p[:i]
	}
	if p == "" {
		return "", false
	}
	p = urlPathUnescape(p)
	if baseDir == "" {
		baseDir = r.entryDir
	}
	var joined string
	if strings.HasPrefix(p, "/") {
		// 预览宿主把产物目录当站点根：根相对引用按入口目录解析（不是工作区根）。
		joined = path.Join(r.entryDir, strings.TrimPrefix(p, "/"))
	} else {
		joined = path.Join(baseDir, p)
	}
	clean, err := NormalizeRel(joined)
	if err != nil {
		return "", false
	}
	if _, ok := r.ver.Files[clean]; !ok {
		r.warnf("引用的本地资源不在版本快照内，已保留原引用：%s", raw)
		return "", false
	}
	return clean, true
}

// inlineAsset 把本地资源转成 data URL；超 512KB 时降级（保留原引用 + warning）。
//
// 降级而不是失败，是因为"一张 800KB 的封面图"在单文件 HTML 里保留相对引用仍然
// 可读（用户可能把它和原文件一起拷走），而整份导出失败只会让人放弃导出。
func (r *exportRun) inlineAsset(baseDir, ref string) (string, bool) {
	rel, ok := r.resolveRef(baseDir, ref)
	if !ok {
		return "", false
	}
	b, err := r.read(rel)
	if err != nil {
		if errors.Is(err, ErrTooLarge) {
			r.warnf("资源超过 50MB 未内联，已保留原引用：%s", rel)
		} else {
			r.warnf("读取本地资源失败，已保留原引用：%s（%v）", rel, err)
		}
		return "", false
	}
	if len(b) > maxInlineAssetBytes {
		r.warnf("资源超过 512KB 未内联，已保留原引用：%s（%d KB）", rel, len(b)/1024)
		return "", false
	}
	return dataURL(rel, b), true
}

// ——————————————————————————— HTML 处理 ———————————————————

func (r *exportRun) processHTML(n *html.Node, baseDir string) {
	if n.Type == html.ElementNode {
		switch strings.ToLower(n.Data) {
		case "base":
			// 约束 2：`<base>` 会把内联后的相对引用重新指向别处，必须去掉。
			r.removeNode(n)
			return
		case "script":
			if r.inlineScript(n, baseDir) {
				return
			}
		case "link":
			if r.inlineStylesheet(n, baseDir) {
				return
			}
		}
		r.stripInjectedAttrs(n)
		r.inlineElementAssets(n, baseDir)
		r.inlineStyleAttribute(n, baseDir)
		if strings.EqualFold(n.Data, "style") {
			r.inlineStyleText(n, baseDir)
		}
	}
	for c := n.FirstChild; c != nil; {
		next := c.NextSibling
		r.processHTML(c, baseDir)
		c = next
	}
}

// inlineScript 内联 `<script src>`；返回 true 表示节点已被移除（调用方不再下探）。
func (r *exportRun) inlineScript(n *html.Node, baseDir string) bool {
	src := attrVal(n, "src")
	if src == "" {
		return false
	}
	if strings.Contains(src, "__inspector") {
		// 约束 2：预览宿主注入的选区脚本不属于产物。
		r.removeNode(n)
		return true
	}
	rel, ok := r.resolveRef(baseDir, src)
	if !ok {
		return false // 外链或缺失：保留标签（缺失已由 resolveRef 记 warning）
	}
	b, err := r.read(rel)
	if err != nil {
		r.warnf("读取脚本失败，已保留原引用：%s（%v）", rel, err)
		return false
	}
	if strings.EqualFold(attrVal(n, "type"), "module") {
		// 内联 module 的 import 说明符不会自动改写；能跑但可能解析失败，要说清楚。
		r.warnf("module 脚本已内联，其 import 说明符未改写，可能无法加载依赖：%s", rel)
	}
	dropAttr(n, "src")
	dropAttr(n, "defer")
	dropAttr(n, "async")
	n.AppendChild(&html.Node{Type: html.TextNode, Data: string(b)}) // script 文本按字面渲染
	return false
}

// inlineStylesheet 把 `<link rel=stylesheet>` 换成 `<style>`；返回 true 表示已替换。
func (r *exportRun) inlineStylesheet(n *html.Node, baseDir string) bool {
	rels := strings.Fields(strings.ToLower(attrVal(n, "rel")))
	href := attrVal(n, "href")
	if href == "" || !containsString(rels, "stylesheet") {
		return false
	}
	rel, ok := r.resolveRef(baseDir, href)
	if !ok {
		return false
	}
	b, err := r.read(rel)
	if err != nil {
		r.warnf("读取样式表失败，已保留原引用：%s（%v）", rel, err)
		return false
	}
	css := r.inlineCSS(string(b), path.Dir(rel))
	style := &html.Node{Type: html.ElementNode, Data: "style", DataAtom: atom.Style}
	if media := attrVal(n, "media"); media != "" {
		style.Attr = append(style.Attr, html.Attribute{Key: "media", Val: media})
	}
	style.AppendChild(&html.Node{Type: html.TextNode, Data: css})
	r.replaceNode(n, style)
	return true
}

// inlineElementAssets 覆盖所有"带本地资源引用的标签"（见 ExportHTML 注释的清单）。
func (r *exportRun) inlineElementAssets(n *html.Node, baseDir string) {
	switch strings.ToLower(n.Data) {
	case "img":
		r.replaceAssetAttr(n, "src", baseDir)
		if attrVal(n, "srcset") != "" {
			r.warnf("srcset 未内联，已保留原属性：%s", attrVal(n, "srcset"))
		}
	case "source":
		r.replaceAssetAttr(n, "src", baseDir)
		if attrVal(n, "srcset") != "" {
			r.warnf("srcset 未内联，已保留原属性：%s", attrVal(n, "srcset"))
		}
	case "video":
		r.replaceAssetAttr(n, "src", baseDir)
		r.replaceAssetAttr(n, "poster", baseDir)
	case "audio", "track", "input":
		r.replaceAssetAttr(n, "src", baseDir)
	case "link":
		if containsString(strings.Fields(strings.ToLower(attrVal(n, "rel"))), "icon") {
			r.replaceAssetAttr(n, "href", baseDir)
		}
	}
}

func (r *exportRun) replaceAssetAttr(n *html.Node, key, baseDir string) {
	val := attrVal(n, key)
	if val == "" {
		return
	}
	uri, ok := r.inlineAsset(baseDir, val)
	if !ok {
		return
	}
	setAttr(n, key, uri)
}

// stripInjectedAttrs 剥离预览注入的两个属性（约束 2）。
//
// 只删这两个精确名字：`data-src` 是宿主写入的"原始引用"，留着会让导出页在下次
// 被注入时指向错误位置；`data-nid` 是选区身份，不属于产物内容。
func (r *exportRun) stripInjectedAttrs(n *html.Node) {
	keep := n.Attr[:0]
	for _, a := range n.Attr {
		switch strings.ToLower(a.Key) {
		case "data-src", "data-nid":
			continue
		}
		keep = append(keep, a)
	}
	n.Attr = keep
}

func (r *exportRun) inlineStyleText(n *html.Node, baseDir string) {
	for c := n.FirstChild; c != nil; c = c.NextSibling {
		if c.Type == html.TextNode {
			c.Data = r.inlineCSS(c.Data, baseDir)
		}
	}
}

func (r *exportRun) inlineStyleAttribute(n *html.Node, baseDir string) {
	for i, a := range n.Attr {
		if strings.EqualFold(a.Key, "style") {
			n.Attr[i].Val = r.inlineCSS(a.Val, baseDir)
		}
	}
}

// cssURLRe 匹配 CSS 的 url(...)：三种引号形态（双引号/单引号/裸）。
var cssURLRe = regexp.MustCompile(`url\(\s*(?:"([^"]*)"|'([^']*)'|([^)'"\s]+))\s*\)`)

// inlineCSS 把 CSS 里的本地 url(...) 换成 data URL；baseDir 是该 CSS 文件所在目录
// （外链 CSS 可能引用 `../img/x.png`，必须按 CSS 自己的位置解析）。
func (r *exportRun) inlineCSS(css, baseDir string) string {
	return cssURLRe.ReplaceAllStringFunc(css, func(m string) string {
		sub := cssURLRe.FindStringSubmatch(m)
		ref := sub[1]
		if ref == "" {
			ref = sub[2]
		}
		if ref == "" {
			ref = sub[3]
		}
		uri, ok := r.inlineAsset(baseDir, ref)
		if !ok {
			return m
		}
		return `url("` + uri + `")`
	})
}

// ——————————————————————————— Markdown ———————————————————

// mdImageRe Markdown 图片：`![alt](url "title")`（url 里不含空白与右括号）。
var mdImageRe = regexp.MustCompile(`!\[([^\]]*)\]\(\s*([^)\s]+)([^)]*)\)`)

// mdImgTagRe Markdown 内嵌 HTML 的 `<img src="...">`。
var mdImgTagRe = regexp.MustCompile(`(?i)(<img\b[^>]*?\bsrc\s*=\s*["'])([^"']+)(["'])`)

type mdAsset struct {
	rel  string // 快照相对路径
	name string // 目标文件名（`<name>_assets/` 下的平铺名）
}

// markdownAssets 负责"把图片复制到 `<name>_assets/` 并给出新引用"的记账。
//
// 平铺（只留文件名）而不是保留子目录：导出是一份可拷走的文档，`img/a/logo.png`
// 与 `img/b/logo.png` 在平铺后靠 `-1` 后缀区分，比保留三层空目录更友好。
type markdownAssets struct {
	r       *exportRun
	dirName string
	byRel   map[string]string
	used    map[string]bool
	list    []mdAsset
}

func newMarkdownAssets(r *exportRun, dst string) *markdownAssets {
	stem := strings.TrimSuffix(filepath.Base(dst), filepath.Ext(dst))
	if stem == "" {
		stem = "export"
	}
	return &markdownAssets{
		r:       r,
		dirName: stem + "_assets",
		byRel:   map[string]string{},
		used:    map[string]bool{},
	}
}

// ref 把原始引用解析成 `<_assets>/<file>`；不是本地资源时返回 false（保留原样）。
func (m *markdownAssets) ref(raw string) (string, bool) {
	rel, ok := m.r.resolveRef(m.r.entryDir, raw)
	if !ok {
		return "", false
	}
	if name, hit := m.byRel[rel]; hit {
		return m.dirName + "/" + name, true
	}
	name := uniqueAssetName(path.Base(rel), m.used)
	m.byRel[rel] = name
	m.used[name] = true
	m.list = append(m.list, mdAsset{rel: rel, name: name})
	return m.dirName + "/" + name, true
}

func (m *markdownAssets) writeAll(dstDir string) (string, error) {
	if len(m.list) == 0 {
		return "", nil
	}
	dir := filepath.Join(dstDir, m.dirName)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return "", err
	}
	for _, a := range m.list {
		b, err := m.r.read(a.rel)
		if err != nil {
			return dir, err
		}
		if _, err := writeExportFile(filepath.Join(dir, a.name), func(w io.Writer) error {
			_, err := w.Write(b)
			return err
		}); err != nil {
			return dir, err
		}
	}
	return dir, nil
}

// exportMarkdownSource 入口是 `.md`：原文输出 + 图片本地化（无损）。
func (r *exportRun) exportMarkdownSource(dst string) (ExportResult, error) {
	raw, err := r.read(r.entry)
	if err != nil {
		return ExportResult{}, err
	}
	assets := newMarkdownAssets(r, dst)
	s := string(raw)
	s = mdImageRe.ReplaceAllStringFunc(s, func(m string) string {
		sub := mdImageRe.FindStringSubmatch(m)
		newRef, ok := assets.ref(sub[2])
		if !ok {
			return m
		}
		return "![" + sub[1] + "](" + newRef + sub[3] + ")"
	})
	s = mdImgTagRe.ReplaceAllStringFunc(s, func(m string) string {
		sub := mdImgTagRe.FindStringSubmatch(m)
		newRef, ok := assets.ref(sub[2])
		if !ok {
			return m
		}
		return sub[1] + newRef + sub[3]
	})
	if int64(len(s)) > maxExportFileBytes {
		return ExportResult{}, fmt.Errorf("%w: markdown is %d bytes (limit %d)", ErrTooLarge, len(s), maxExportFileBytes)
	}
	return r.finishMarkdown(dst, []byte(s), assets)
}

// exportMarkdownFromHTML 入口不是 `.md`：粗略转文本（有损，必须带 warning）。
func (r *exportRun) exportMarkdownFromHTML(dst string) (ExportResult, error) {
	raw, err := r.read(r.entry)
	if err != nil {
		return ExportResult{}, err
	}
	doc, err := html.Parse(bytes.NewReader(raw))
	if err != nil {
		return ExportResult{}, fmt.Errorf("artifacts: parse %s: %w", r.entry, err)
	}
	r.warnf("有损转换：入口 %s 不是 Markdown，已由 HTML 粗略转文本（仅保留标题/段落/列表/链接/图片），样式与脚本未导出", r.entry)
	assets := newMarkdownAssets(r, dst)
	var b strings.Builder
	htmlToMarkdown(doc, &b, assets)
	out := strings.TrimSpace(b.String()) + "\n"
	if int64(len(out)) > maxExportFileBytes {
		return ExportResult{}, fmt.Errorf("%w: markdown is %d bytes (limit %d)", ErrTooLarge, len(out), maxExportFileBytes)
	}
	return r.finishMarkdown(dst, []byte(out), assets)
}

// finishMarkdown 先落图片再原子写 md；任一步失败都清掉已建的 assets 目录。
func (r *exportRun) finishMarkdown(dst string, body []byte, assets *markdownAssets) (ExportResult, error) {
	dir, err := assets.writeAll(filepath.Dir(absPath(dst)))
	if err != nil {
		if dir != "" {
			_ = os.RemoveAll(dir) // 半成品目录必须清理（约束 12 的"清理半成品"）
		}
		return ExportResult{}, fmt.Errorf("artifacts: write markdown assets: %w", err)
	}
	n, err := writeExportFile(dst, func(w io.Writer) error {
		_, err := w.Write(body)
		return err
	})
	if err != nil {
		if dir != "" {
			_ = os.RemoveAll(dir)
		}
		return ExportResult{}, err
	}
	return ExportResult{Path: absPath(dst), Bytes: n, Warnings: r.warnings()}, nil
}

// htmlToMarkdown 是**刻意粗糙**的转换：只认块级/行内最常见的几种标签。
//
// 为什么不做完整实现（例如接一个 HTML→MD 库）：§16.1 把 HTML→MD 定义为"有损转换
// + warnings"，产品上它只是"把页面变成可读文本"的兜底；完整转换会给人"无损"的
// 错觉，比诚实的有损更糟。
func htmlToMarkdown(n *html.Node, b *strings.Builder, assets *markdownAssets) {
	switch n.Type {
	case html.TextNode:
		writeCollapsed(b, n.Data)
		return
	case html.ElementNode:
	default:
		for c := n.FirstChild; c != nil; c = c.NextSibling {
			htmlToMarkdown(c, b, assets)
		}
		return
	}
	tag := strings.ToLower(n.Data)
	switch tag {
	case "script", "style", "head", "noscript", "iframe", "svg", "template", "canvas":
		return
	case "br":
		b.WriteString("\n")
		return
	case "hr":
		ensureBlankLine(b)
		b.WriteString("---\n\n")
		return
	case "h1", "h2", "h3", "h4", "h5", "h6":
		ensureBlankLine(b)
		level := int(tag[1] - '0')
		b.WriteString(strings.Repeat("#", level) + " ")
		writeChildren(n, b, assets)
		b.WriteString("\n\n")
		return
	case "p", "div", "section", "article", "header", "footer", "main", "blockquote", "table", "tr":
		ensureBlankLine(b)
		writeChildren(n, b, assets)
		b.WriteString("\n\n")
		return
	case "ul", "ol":
		ensureBlankLine(b)
		writeChildren(n, b, assets)
		b.WriteString("\n")
		return
	case "li":
		if b.Len() > 0 && !strings.HasSuffix(b.String(), "\n") {
			b.WriteString("\n")
		}
		b.WriteString("- ")
		writeChildren(n, b, assets)
		b.WriteString("\n")
		return
	case "a":
		href := attrVal(n, "href")
		if href == "" || strings.HasPrefix(href, "javascript:") {
			writeChildren(n, b, assets)
			return
		}
		b.WriteString("[")
		writeChildren(n, b, assets)
		b.WriteString("](" + href + ")")
		return
	case "img":
		alt := attrVal(n, "alt")
		src := attrVal(n, "src")
		if newRef, ok := assets.ref(src); ok {
			src = newRef
		}
		b.WriteString("![" + alt + "](" + src + ")")
		return
	case "code":
		b.WriteString("`")
		writeChildren(n, b, assets)
		b.WriteString("`")
		return
	case "pre":
		ensureBlankLine(b)
		b.WriteString("```\n")
		b.WriteString(strings.TrimRight(textContent(n), "\n"))
		b.WriteString("\n```\n\n")
		return
	}
	writeChildren(n, b, assets)
}

func writeChildren(n *html.Node, b *strings.Builder, assets *markdownAssets) {
	for c := n.FirstChild; c != nil; c = c.NextSibling {
		htmlToMarkdown(c, b, assets)
	}
}

// writeCollapsed 把 HTML 里被换行/缩进切碎的空格折叠成一个空格。
//
// 行尾那个空格要保留：`Hello <a>link</a>` 折叠成 `Hello[link](...)` 会粘字，
// 而 Markdown 的块级元素最终会被 TrimSpace 收尾，多一个空格无害。
func writeCollapsed(b *strings.Builder, s string) {
	trailing := len(s) > 0 && (s[len(s)-1] == ' ' || s[len(s)-1] == '\n' || s[len(s)-1] == '\t')
	s = strings.Join(strings.Fields(s), " ")
	if s == "" {
		return
	}
	if b.Len() > 0 {
		last := b.String()[b.Len()-1]
		if last != ' ' && last != '\n' && last != '(' && last != '[' {
			b.WriteString(" ")
		}
	}
	b.WriteString(s)
	if trailing {
		b.WriteString(" ")
	}
}

func ensureBlankLine(b *strings.Builder) {
	if b.Len() == 0 {
		return
	}
	s := b.String()
	if strings.HasSuffix(s, "\n\n") {
		return
	}
	if strings.HasSuffix(s, "\n") {
		b.WriteString("\n")
		return
	}
	b.WriteString("\n\n")
}

func textContent(n *html.Node) string {
	var b strings.Builder
	for c := n.FirstChild; c != nil; c = c.NextSibling {
		if c.Type == html.TextNode {
			b.WriteString(c.Data)
			continue
		}
		if c.Type == html.ElementNode {
			b.WriteString(textContent(c))
		}
	}
	return b.String()
}

// ——————————————————————————— 输出与文件 ———————————————————

// writeExportFile 同目录临时文件 + rename：读者永远看不到半份文件，
// 失败时临时文件被删（约束 12 的"清理半成品"）。
func writeExportFile(dst string, write func(io.Writer) error) (int64, error) {
	if strings.TrimSpace(dst) == "" {
		return 0, errors.New("artifacts: export destination is empty")
	}
	dir := filepath.Dir(dst)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return 0, err
	}
	tmp, err := os.CreateTemp(dir, ".export-*")
	if err != nil {
		return 0, err
	}
	tmpName := tmp.Name()
	cleanup := func() {
		tmp.Close()
		os.Remove(tmpName)
	}
	if err := write(tmp); err != nil {
		cleanup()
		return 0, err
	}
	if err := tmp.Close(); err != nil {
		os.Remove(tmpName)
		return 0, err
	}
	if err := os.Rename(tmpName, dst); err != nil {
		os.Remove(tmpName)
		return 0, err
	}
	if st, err := os.Stat(dst); err == nil {
		return st.Size(), nil
	}
	return 0, nil
}

// ——————————————————————————— 小工具 ———————————————————

func absPath(p string) string {
	if abs, err := filepath.Abs(p); err == nil {
		return abs
	}
	return p
}

func hasURLScheme(ref string) bool {
	for i := 0; i < len(ref); i++ {
		c := ref[i]
		switch {
		case c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z':
			continue
		case c >= '0' && c <= '9' || c == '+' || c == '.' || c == '-':
			if i == 0 {
				return false
			}
			continue
		case c == ':':
			return i > 0
		default:
			return false
		}
	}
	return false
}

// urlPathUnescape 只处理 `%20` 这类路径转义；坏转义保持原文（找不到自然记 warning）。
func urlPathUnescape(p string) string {
	if !strings.Contains(p, "%") {
		return p
	}
	var b strings.Builder
	for i := 0; i < len(p); i++ {
		if p[i] != '%' || i+2 >= len(p) {
			b.WriteByte(p[i])
			continue
		}
		hi, ok1 := unhex(p[i+1])
		lo, ok2 := unhex(p[i+2])
		if !ok1 || !ok2 {
			b.WriteByte(p[i])
			continue
		}
		b.WriteByte(hi<<4 | lo)
		i += 2
	}
	return b.String()
}

func unhex(c byte) (byte, bool) {
	switch {
	case c >= '0' && c <= '9':
		return c - '0', true
	case c >= 'a' && c <= 'f':
		return c - 'a' + 10, true
	case c >= 'A' && c <= 'F':
		return c - 'A' + 10, true
	}
	return 0, false
}

func dataURL(rel string, data []byte) string {
	m := mime.TypeByExtension(strings.ToLower(path.Ext(rel)))
	if m == "" {
		m = "application/octet-stream"
	}
	return "data:" + m + ";base64," + base64.StdEncoding.EncodeToString(data)
}

func attrVal(n *html.Node, key string) string {
	for _, a := range n.Attr {
		if strings.EqualFold(a.Key, key) {
			return a.Val
		}
	}
	return ""
}

func setAttr(n *html.Node, key, val string) {
	for i := range n.Attr {
		if strings.EqualFold(n.Attr[i].Key, key) {
			n.Attr[i].Val = val
			return
		}
	}
	n.Attr = append(n.Attr, html.Attribute{Key: key, Val: val})
}

func dropAttr(n *html.Node, key string) {
	keep := n.Attr[:0]
	for _, a := range n.Attr {
		if strings.EqualFold(a.Key, key) {
			continue
		}
		keep = append(keep, a)
	}
	n.Attr = keep
}

func (r *exportRun) removeNode(n *html.Node) {
	p := n.Parent
	if p == nil {
		return
	}
	p.RemoveChild(n)
}

func (r *exportRun) replaceNode(old, repl *html.Node) {
	p := old.Parent
	if p == nil {
		return
	}
	p.InsertBefore(repl, old)
	p.RemoveChild(old)
}

func containsString(list []string, want string) bool {
	for _, s := range list {
		if s == want {
			return true
		}
	}
	return false
}

func uniqueAssetName(base string, used map[string]bool) string {
	base = sanitizeFileTitle(base)
	if base == "" {
		base = "asset"
	}
	name := base
	ext := path.Ext(name)
	stem := strings.TrimSuffix(name, ext)
	for i := 1; used[name]; i++ {
		name = fmt.Sprintf("%s-%d%s", stem, i, ext)
	}
	return name
}

// zipEntryName 去掉入口目录前缀（见 ExportZip 注释）。
func zipEntryName(entryDir, rel string) string {
	if entryDir == "" || entryDir == "." {
		return rel
	}
	if rel == entryDir {
		return path.Base(rel)
	}
	if strings.HasPrefix(rel, entryDir+"/") {
		return rel[len(entryDir)+1:]
	}
	return rel
}

func firstNonEmpty(vals ...string) string {
	for _, v := range vals {
		if strings.TrimSpace(v) != "" {
			return v
		}
	}
	return ""
}

func versionShort(ver ArtifactVersion) string {
	if len(ver.VersionID) >= 8 {
		return ver.VersionID[:8]
	}
	if ver.Version > 0 {
		return fmt.Sprintf("v%d", ver.Version)
	}
	return "v0"
}

// sanitizeFileTitle 文件系统安全化：去 `/\\:*?"<>|`、控制字符与首尾空白/点，截断 80 字符。
//
// 截断按 **rune** 而不是 byte：CJK 标题按 byte 截会把最后一个字切成非法 UTF-8，
// 生成一个打不开也删不掉的乱码文件名。
func sanitizeFileTitle(s string) string {
	var b strings.Builder
	for _, r := range s {
		if r < 0x20 || r == 0x7f || strings.ContainsRune(`/\:*?"<>|`, r) {
			continue
		}
		b.WriteRune(r)
	}
	out := strings.TrimSpace(b.String())
	out = strings.Trim(out, ".")
	out = strings.TrimSpace(out)
	if utf8.RuneCountInString(out) > maxTitleRunes {
		out = strings.TrimSpace(string([]rune(out)[:maxTitleRunes]))
	}
	return out
}
