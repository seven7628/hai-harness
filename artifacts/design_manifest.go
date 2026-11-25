package artifacts

// design_manifest.go —— Design type 的结构约定（§17.2 / 实施计划 §2）。
//
// 磁盘布局（产物根 = `boards/` 的父目录）：现状是 `<ws>/artifacts/<name>/`，
// 全局库之后是 `<全局根>/<slug>/`（少一层 `artifacts/`，§1）。
//
//	artifacts/<name>/
//	  design.json          画板清单（默认板、顺序、标题）
//	  design-system.json   tokens（Slice 3，本文件只认它在不在）
//	  index.html           入口页（可以是封面/导航，不是画板）
//	  boards/<boardId>.html
//	  boards/assets/...    画板共用的 CSS/图片/字体
//
// 三条纪律：
//  1. **文件是事实，design.json 只是标注**。一块板"存在"的判据是版本文件集合里有
//     `boards/<id>.html`，不是 design.json 里写了它 —— 反过来会让"清单里写了但文件
//     被删"的画板在 UI 上可点、点开 404。
//  2. **boardId 有格式**（`^[a-z0-9-]{1,32}$`）：它是 URL 段、也是 iframe 的标识，
//     大小写/空格/中文都会在 URL 归一化后变成另一个名字。
//  3. **产物根是推导出来的，不是配置**。`ArtifactRootFor` 是唯一实现：闭包收集
//     （递归从哪开始）、改稿范围（哪个文件属于这个产物）、`isBoardFile`（哪个文件
//     该 stamp）三处必须用同一个根，各写一遍迟早错位。

import (
	"encoding/json"
	"fmt"
	"path"
	"strings"
)

const (
	// DesignManifestFile 画板清单的文件名（产物根下）。
	DesignManifestFile = "design.json"
	// DesignBoardsDir 画板目录名（产物根下）。
	DesignBoardsDir = "boards"
	// designManifestSchema 本进程读得懂的 design.json 版本。
	designManifestSchema = 1
	// boardIDMax boardId 的长度上限（§17.2）。
	boardIDMax = 32
)

// BoardSize 画板的设计尺寸（可选；画布按它算缩放，缺省时按实际内容）。
type BoardSize struct {
	W int `json:"w"`
	H int `json:"h"`
}

// Board 一块画板（`design.boards[]` 的元素）。
//
// Entry 是**工作区相对**路径（`artifacts/landing/boards/home.html`，与 manifest.Files
// 的键同一坐标系）：前端拿它拼预览 URL，后端拿它读 blob；只有 ID 没有路径的话，两边
// 都要再推导一次"boards/<id>.html"这个约定。
type Board struct {
	ID    string     `json:"id"`
	Title string     `json:"title,omitempty"`
	Order int        `json:"order,omitempty"`
	Entry string     `json:"entry"`
	Size  *BoardSize `json:"size,omitempty"`
}

// DesignManifest `design.json` 的形状（schema 1）。
type DesignManifest struct {
	Schema       int     `json:"schema"`
	Title        string  `json:"title,omitempty"`
	DefaultBoard string  `json:"default_board,omitempty"`
	Boards       []Board `json:"boards,omitempty"`
}

// ValidBoardID `^[a-z0-9-]{1,32}$`（§17.2）。
//
// 手写而不是 regexp：它会在每次列出画板时对每个文件跑一次，而规则只有三条。
func ValidBoardID(id string) bool {
	if id == "" || len(id) > boardIDMax {
		return false
	}
	for i := 0; i < len(id); i++ {
		c := id[i]
		if (c >= 'a' && c <= 'z') || (c >= '0' && c <= '9') || c == '-' {
			continue
		}
		return false
	}
	return true
}

// ArtifactRootFor 产物根（工作区相对 posix；"" = 工作区根）。
//
// 非 design：入口所在目录（Phase 1 闭包就是"入口目录"）。
// design：`boards/` 的父目录。入口在 boards/ 之下时向上找那一段；入口在产物根
// （`index.html`）时它就是产物根 —— 两种布局都要能判，否则"从 index.html 发布"
// 与"从 boards/home.html 发布"会得到两个不同的产物（id 由 entry 派生）。
func ArtifactRootFor(entry, typ string) string {
	rel := path.Clean(strings.TrimSpace(strings.ReplaceAll(entry, "\\", "/")))
	if rel == "." || rel == "/" {
		return ""
	}
	rel = strings.TrimPrefix(rel, "/")
	if typ != TypeDesign {
		dir := path.Dir(rel)
		if dir == "." || dir == "/" {
			return ""
		}
		return dir
	}
	segs := strings.Split(rel, "/")
	for i, seg := range segs {
		if seg != DesignBoardsDir {
			continue
		}
		// boards 必须是**目录那一段**（最后一段是入口文件名）：`…/boards` 结尾的
		// 入口不存在（目录不是文件），真出现也只能退回"入口目录"。
		if i == len(segs)-1 {
			continue
		}
		return strings.Join(segs[:i], "/")
	}
	dir := path.Dir(rel)
	if dir == "." || dir == "/" {
		return ""
	}
	return dir
}

// BoardIDFor 版本内路径 → boardId（不是画板返回 false）。
//
// 只认**平铺**的 `boards/<id>.html`：`boards/sub/x.html` 的 id 里带 `/`，既过不了
// ValidBoardID，也会在 URL 里变成两段路径。嵌套画板仍会被 stamping 补 id（isBoardFile
// 认它），只是不进画板列表 —— 这是 Slice 1 的已知边界（§17.2 的布局本来就只有一层）。
func BoardIDFor(rel string) (string, bool) {
	p := path.Clean(strings.TrimSpace(strings.ReplaceAll(rel, "\\", "/")))
	segs := strings.Split(p, "/")
	for i := len(segs) - 2; i >= 0; i-- {
		if segs[i] != DesignBoardsDir {
			continue
		}
		if i != len(segs)-2 {
			return "", false // boards/ 之下还有子目录：不是平铺画板
		}
		switch strings.ToLower(path.Ext(segs[i+1])) {
		case ".html", ".htm":
		default:
			return "", false
		}
		id := strings.TrimSuffix(segs[i+1], path.Ext(segs[i+1]))
		if !ValidBoardID(id) {
			return "", false
		}
		return id, true
	}
	return "", false
}

// BoardsFromFiles 从**版本文件集合**推导画板列表（只按路径，不读内容）。
//
// 为什么只按路径：DesignCapability 是纯函数（UI/工具/测试同一份判定），它拿不到
// 文件字节。标题/顺序由 design.json 提供，而那是"标注"—— 缺失时前端按 id 显示，
// 不影响"有没有这块板"这个事实（文件在 = 板在）。
//
// 排序按 (Order, ID)：Order 是 design.json 的显式顺序，缺省 0 时退回字典序，
// 保证同一份版本两次列出得到同一个顺序（map 迭代顺序是随机的）。
func BoardsFromFiles(files map[string]string) []Board {
	boards := make([]Board, 0, len(files))
	for p := range files {
		id, ok := BoardIDFor(p)
		if !ok {
			continue
		}
		boards = append(boards, Board{ID: id, Entry: p})
	}
	sortBoards(boards)
	return boards
}

// MergeDesignManifest 把 design.json 的标注合并到**文件事实**上。
//
// 合并规则（每一条都对应一种坏数据）：
//   - 清单里有、文件集合里没有 → 丢掉（打开必 404，§纪律 1）；
//   - 文件集合里有、清单里没有 → 保留，标题留空（模型新加了一块板但没更新清单，
//     不该因此看不见它）；
//   - 重复的 id → 先到先得（清单顺序即优先级）。
func MergeDesignManifest(boards []Board, m DesignManifest) []Board {
	if len(m.Boards) == 0 {
		return boards
	}
	byID := make(map[string]Board, len(boards))
	for _, b := range boards {
		byID[b.ID] = b
	}
	out := make([]Board, 0, len(boards))
	seen := make(map[string]bool, len(boards))
	for _, declared := range m.Boards {
		cur, ok := byID[declared.ID]
		if !ok || seen[declared.ID] {
			continue
		}
		seen[declared.ID] = true
		if declared.Title != "" {
			cur.Title = declared.Title
		}
		cur.Order = declared.Order
		if declared.Size != nil {
			cur.Size = declared.Size
		}
		out = append(out, cur)
	}
	for _, b := range boards {
		if !seen[b.ID] {
			out = append(out, b)
		}
	}
	sortBoards(out)
	return out
}

// sortBoards (Order, ID) 升序 —— Order 全为 0 时就是字典序。
func sortBoards(boards []Board) {
	// 插入排序：画板是十几个的量级，而 sort.Slice 的闭包在热路径上没必要。
	for i := 1; i < len(boards); i++ {
		for j := i; j > 0 && boardLess(boards[j], boards[j-1]); j-- {
			boards[j], boards[j-1] = boards[j-1], boards[j]
		}
	}
}

func boardLess(a, b Board) bool {
	if a.Order != b.Order {
		return a.Order < b.Order
	}
	return a.ID < b.ID
}

// ParseDesignManifest 解析 design.json。
//
// schema 比本进程新时**拒绝**而不是按 v1 读：新字段会被我们丢掉，下一次写回就抹了
// 它们（与 NIDRegistry 的 schema 判定同一条理由）。
func ParseDesignManifest(b []byte) (DesignManifest, error) {
	var m DesignManifest
	if err := json.Unmarshal(b, &m); err != nil {
		return m, fmt.Errorf("artifacts: parse %s: %w", DesignManifestFile, err)
	}
	if m.Schema > designManifestSchema {
		return m, fmt.Errorf("artifacts: %s schema %d is newer than this build understands (%d)",
			DesignManifestFile, m.Schema, designManifestSchema)
	}
	return m, nil
}
