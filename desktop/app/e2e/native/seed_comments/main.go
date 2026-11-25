// seed_comments 给评论（P2-D）的原生 e2e 造一个真实的 Workspace：
//
//  1. 一块 **schema 2** 的 Board（board.json）：一个普通卡片 + 一条连线 + 显式视口。
//     为什么刻意用 schema 2：e2e 要证明两件事 —— 旧板能打开、且**打开不改写**；第一次
//     保存才升成 schema 3。
//  2. `read` 子命令按 board_get 的同一读序把 board.json 读回来，输出
//     {version, schema, comments, hasComments, sourceSchema}。
//     `hasComments` 是"键存在"的判据（不是"数组非空"）：契约要求空 comments 在写盘时被
//     省略，所以"删光评论之后"必须是**没有这个键**，而不是 `"comments":[]`。
//
// 与 seed_board / seed_canvas 同一套：源码落盘 → CollectClosure → PublishCollected
// （走真实发布链路，不手写 .artifacts 的 meta）。
//
// 输出一行 JSON。
package main

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"

	"github.com/seven7628/hai-harness/artifacts"
)

const boardEntry = "board-comments/board.json"

type seeded struct {
	ID      string `json:"id"`
	Version int    `json:"version"`
	Entry   string `json:"entry"`
}

func main() {
	if len(os.Args) >= 2 && os.Args[1] == "read" {
		if len(os.Args) < 4 {
			fmt.Fprintln(os.Stderr, "usage: seed_comments read <workspace> <boardId> [entry]")
			os.Exit(2)
		}
		entry := boardEntry
		if len(os.Args) >= 5 {
			entry = os.Args[4]
		}
		readBack(os.Args[2], os.Args[3], entry)
		return
	}
	if len(os.Args) != 2 {
		fmt.Fprintln(os.Stderr, "usage: seed_comments <workspace> | seed_comments read <workspace> <boardId> [entry]")
		os.Exit(2)
	}
	seed(os.Args[1])
}

func seed(wsArg string) {
	ws, err := filepath.Abs(wsArg)
	if err != nil {
		fail(err)
	}
	wsKey := ws
	if real, err := filepath.EvalSymlinks(ws); err == nil {
		wsKey = real
	}
	// 全局产物库（e2e 的 HOME 是临时的，天然隔离到 $TMP/.go-code/artifacts）。
	root, err := artifacts.DefaultGlobalRoot()
	if err != nil {
		fail(err)
	}
	if err := os.MkdirAll(root, 0o700); err != nil {
		fail(err)
	}
	st, err := artifacts.Open(root)
	if err != nil {
		fail(err)
	}
	defer st.Close()

	// schema 2 文档：一个卡片 + 一条... 没有第二条，所以不给 edges（悬空连线会被校验拒）。
	// 显式 viewport 让打开时不做 fit —— e2e 要点画布上的世界坐标，视口必须是已知的。
	board := map[string]any{
		"schema":   2,
		"title":    "评论验收板",
		"subtitle": "e2e seed · schema 2（旧板）",
		"viewport": map[string]any{"x": 40, "y": 40, "k": 1},
		"nodes": []map[string]any{
			{
				"id":    "c1",
				"kind":  "card",
				"frame": map[string]any{"x": 560, "y": 480, "w": 240, "h": 140},
				"title": "右侧卡片",
				"body":  "评论模式下点它应该只是选中，不新建评论",
				"tone":  "blue",
			},
		},
		"edges": []map[string]any{},
	}
	raw, err := json.MarshalIndent(board, "", "  ")
	if err != nil {
		fail(err)
	}
	raw = append(raw, '\n')
	if err := artifacts.ValidateBoardDoc(raw); err != nil {
		fail(fmt.Errorf("%s: %w", boardEntry, err))
	}
	if err := writeFile(root, boardEntry, raw); err != nil {
		fail(err)
	}
	files, info, err := artifacts.CollectClosure(root, boardEntry, artifacts.TypeBoard)
	if err != nil {
		fail(err)
	}
	art, ver, err := st.PublishCollected(artifacts.PublishRequest{
		WSKey: wsKey, Entry: boardEntry, Type: artifacts.TypeBoard,
		Title: "评论验收板", Files: files, DeclaredBy: "e2e",
	}, info.Root)
	if err != nil {
		fail(err)
	}
	line, err := json.Marshal(map[string]any{
		"board": seeded{ID: string(art.ID), Version: ver.Version, Entry: boardEntry},
	})
	if err != nil {
		fail(err)
	}
	fmt.Println(string(line))
}

// readBack 按 board_get 的**同一读序**把文档读回来：meta.json 的 latest → v<N>/manifest.json
// 的 files 表 → blobs/<hash>。刻意不 artifacts.Open：e2e 运行时 bridge 正开着同一个版本库，
// Open 会重放 journal（那是写路径的一部分），只读验收工具不该参与别人的日志重放。
func readBack(_ string, boardID, entry string) {
	artRoot, err := artifacts.DefaultGlobalRoot()
	if err != nil {
		fail(err)
	}
	root := filepath.Join(artRoot, boardID)
	var meta struct {
		Latest int `json:"latest"`
	}
	if err := readJSON(filepath.Join(root, "meta.json"), &meta); err != nil {
		fail(err)
	}
	if meta.Latest < 1 {
		fail(fmt.Errorf("%s 没有已发布版本", boardID))
	}
	var manifest struct {
		Files map[string]string `json:"files"`
	}
	if err := readJSON(filepath.Join(root, fmt.Sprintf("v%d", meta.Latest), "manifest.json"), &manifest); err != nil {
		fail(err)
	}
	hash, ok := manifest.Files[entry]
	if !ok || len(hash) < 2 {
		fail(fmt.Errorf("v%d 里没有 %s", meta.Latest, entry))
	}
	raw, err := os.ReadFile(filepath.Join(artRoot, "blobs", hash[:2], hash))
	if err != nil {
		fail(err)
	}

	// 用 map 探"键存在"，再用结构体读内容：omitempty 的字段在"缺省"与"空数组"之间
	// 只有原始键能区分。
	var keys map[string]json.RawMessage
	if err := json.Unmarshal(raw, &keys); err != nil {
		fail(fmt.Errorf("版本库里的 board.json 不是合法 JSON: %w", err))
	}
	_, hasComments := keys["comments"]

	type commentWire struct {
		ID         string  `json:"id"`
		X          float64 `json:"x"`
		Y          float64 `json:"y"`
		NodeID     string  `json:"nodeId"`
		Body       string  `json:"body"`
		Author     string  `json:"author"`
		CreatedAt  int64   `json:"createdAt"`
		ResolvedAt *int64  `json:"resolvedAt"`
	}
	type docWire struct {
		Schema   int           `json:"schema"`
		Comments []commentWire `json:"comments"`
	}
	var doc docWire
	if err := json.Unmarshal(raw, &doc); err != nil {
		fail(fmt.Errorf("版本库里的 board.json 不是合法 JSON: %w", err))
	}
	comments := make([]any, 0, len(doc.Comments))
	for _, c := range doc.Comments {
		var resolved any
		if c.ResolvedAt != nil {
			resolved = *c.ResolvedAt
		}
		comments = append(comments, map[string]any{
			"id": c.ID, "x": c.X, "y": c.Y, "nodeId": c.NodeID,
			"body": c.Body, "author": c.Author, "createdAt": c.CreatedAt, "resolvedAt": resolved,
		})
	}
	out := map[string]any{
		"version":     meta.Latest,
		"schema":      doc.Schema,
		"hasComments": hasComments,
		"comments":    comments,
	}
	// 源码树那份（产品保存时写的就是它）：schema 也是 3 才算没降级。
	// 源码在全局根下（entry 全局相对）。
	srcRoot, rerr := artifacts.DefaultGlobalRoot()
	if rerr != nil {
		fail(rerr)
	}
	if srcRaw, err := os.ReadFile(filepath.Join(srcRoot, filepath.FromSlash(entry))); err == nil {
		var src struct {
			Schema int `json:"schema"`
		}
		if json.Unmarshal(srcRaw, &src) == nil {
			out["sourceSchema"] = src.Schema
			var srcKeys map[string]json.RawMessage
			if json.Unmarshal(srcRaw, &srcKeys) == nil {
				_, srcHas := srcKeys["comments"]
				out["sourceHasComments"] = srcHas
			}
		}
	}
	line, err := json.Marshal(out)
	if err != nil {
		fail(err)
	}
	fmt.Println(string(line))
}

func readJSON(p string, dst any) error {
	raw, err := os.ReadFile(p)
	if err != nil {
		return err
	}
	return json.Unmarshal(raw, dst)
}

func writeFile(root, rel string, raw []byte) error {
	abs := filepath.Join(root, filepath.FromSlash(rel))
	if err := os.MkdirAll(filepath.Dir(abs), 0o755); err != nil {
		return err
	}
	return os.WriteFile(abs, raw, 0o644)
}

func fail(err error) {
	fmt.Fprintln(os.Stderr, "seed_comments:", err)
	os.Exit(1)
}
