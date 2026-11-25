package artifacts

// export_format.go 导出格式枚举与宿主侧的**唯一**入口（§16）。
//
// 为什么这一层必须存在：命令面（`artifact_cmd_export`）与工具面（`artifact_export`）
// 是同一份导出语义的两个入口。format 字符串的归一化、扩展名、落点目录与
// `<title>-<versionShort>.<ext>` 的文件名如果各写一份，两边迟早对同一个 format
// 给出不同的文件名 —— 前端按命令面拿到的路径去打不开工具面导出的文件。
//
// 错误码仍由各层翻译（bridge → §6.7 命令码；工具 → §6.2 工具码）：本文件只返回
// ErrUnsupported / ErrTooLarge / ErrVersionNotFound 等既有哨兵错误。

import (
	"fmt"
	"path/filepath"
	"strings"
)

// ExportFormat 导出格式（§16.1 的矩阵列：html / markdown / zip）。
type ExportFormat string

const (
	ExportFormatHTML     ExportFormat = "html"
	ExportFormatMarkdown ExportFormat = "markdown"
	ExportFormatZip      ExportFormat = "zip"
)

// exportsDir 导出落点（库根下的 `exports/`，§16.2 约束 8）：现状是 `<ws>/.artifacts/exports/`，
// 全局库之后是 `$HOME/.go-code/artifacts/exports/`。
//
// 放在版本库根之下是规格的明确要求，也不会被 GC 误扫：后台清理只遍历 `blobs/` 与
// `<artifactID>/v<N>/`，启动对账也只认 `art_` 前缀的目录（见 store.go 的 runGC /
// reconcile）。所以这里不需要额外的白名单。
const exportsDir = "exports"

// ExportDir 导出输出目录的绝对路径（`<root>/exports`）。
//
// 由 Store 给出而不是调用方自己拼库根：库根是 Store 构造时 filepath.Abs 过的，
// 宿主侧再拼一次就可能与真正的根分叉（软链接/相对路径）。
func (s *Store) ExportDir() string {
	if s == nil {
		return ""
	}
	return filepath.Join(s.root, exportsDir)
}

// ParseExportFormat 归一化 format（大小写与首尾空白不敏感）；未知格式返回 false。
func ParseExportFormat(raw string) (ExportFormat, bool) {
	switch f := ExportFormat(strings.ToLower(strings.TrimSpace(raw))); f {
	case ExportFormatHTML, ExportFormatMarkdown, ExportFormatZip:
		return f, true
	}
	return "", false
}

// Ext 导出文件的扩展名（不含点）：html / md / zip。
func (f ExportFormat) Ext() string {
	switch f {
	case ExportFormatMarkdown:
		return "md"
	case ExportFormatZip:
		return "zip"
	default:
		return "html"
	}
}

// ExportSnapshot 把一个版本快照按 format 导出到 dstDir，文件名由 ExportFileName 决定。
//
// 只读 ver.Files（版本快照），不碰产物区源码（§16.2 约束 1）；dstDir 不存在时由
// writeExportFile 建目录。未知 format 返回 ErrUnsupported 而不是 panic —— 命令面与
// 工具面都可能在 `switch` 之外被调用（脚本/测试），默认分支必须是一个可翻译的错误。
//
// 产物类型 × 格式的矩阵**不在这里**：design 的 html/markdown 由 ExportHTML /
// ExportMarkdown 自己返回 ErrUnsupported（Slice 5）。这里只认 format 这一个维度，
// 否则同一张矩阵会分散到两个 switch，改一处漏一处就是"命令面能导、工具面不能导"。
func ExportSnapshot(src FileSource, art Artifact, ver ArtifactVersion, format ExportFormat, dstDir string) (ExportResult, error) {
	// 先选函数、再拼落点：未知 format 在碰文件系统之前就被拒绝（Ext() 对未知值
	// 没有意义，不能让它先拼出一个 ".html" 的名字再报错）。
	var export func(FileSource, Artifact, ArtifactVersion, string) (ExportResult, error)
	switch format {
	case ExportFormatHTML:
		export = ExportHTML
	case ExportFormatMarkdown:
		export = ExportMarkdown
	case ExportFormatZip:
		export = ExportZip
	default:
		return ExportResult{}, fmt.Errorf("%w: %q", ErrUnsupported, string(format))
	}
	dst := filepath.Join(dstDir, ExportFileName(art, ver, format.Ext()))
	return export(src, art, ver, dst)
}
