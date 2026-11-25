// seed_compare 给「对比模式交互 + 端口/手柄命中区」（P2-5）的原生 e2e 造真实 Workspace。
//
// 与 seed_canvas 的差别只有一处，但很关键：**frame 小到能整块进视口**。
// P2-5 要沿下边中点做逐像素的命中归属探针，还要真的从底边手柄/端口拖鼠标 ——
// 边必须在屏幕里。所以两个 400×300 的静态页面，节点 frame 320×240、k=1、无平移。
//
// 输出的 board 里两个 ArtifactNode **没有 variant**（未分组）：e2e 的第一件事就是用
// ⌥+点击让它们建组并进对比，而不是先把组喂进去 —— 那正是要验的链路。
//
// 用法：
//
//	go run ./desktop/app/e2e/native/seed_compare <workspace>
//
// 输出一行 JSON：{board:{id,version,entry}, a:{id,version,entry}, b:{...}}。
package main

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"

	"github.com/seven7628/hai-harness/artifacts"
)

const (
	aEntry     = "artifacts/compare-a/index.html"
	bEntry     = "artifacts/compare-b/index.html"
	boardEntry = "artifacts/compare-board/board.json"

	// 页面几何（CSS px）。两个页面尺寸相同、配色不同 —— 对比墙把成员摊到同一条基线上时，
	// "看起来不一样"必须来自内容，而不是尺寸。
	pageW = 400
	pageH = 300
)

type seeded struct {
	ID      string `json:"id"`
	Version int    `json:"version"`
	Entry   string `json:"entry"`
}

type output struct {
	Board seeded `json:"board"`
	A     seeded `json:"a"`
	B     seeded `json:"b"`
}

func page(title, color, foot string) string {
	return fmt.Sprintf(`<!doctype html>
<html lang="zh"><head><meta charset="utf-8"><title>%s</title>
<style>
  html,body{margin:0;padding:0;background:#fff;font:14px/1.5 system-ui,sans-serif}
  .top{height:60px;background:%s}
  .body{height:%dpx;display:flex;align-items:center;justify-content:center;color:#111}
  .foot{height:40px;background:%s;color:#fff;display:flex;align-items:center;justify-content:flex-end;padding-right:12px}
</style></head>
<body><div class="top"></div><div class="body">%s</div><div class="foot">%s</div></body></html>
`, title, color, pageH-100, color, title, foot)
}

func openStore(ws string) (*artifacts.Store, string) {
	wsKey := ws
	if real, err := filepath.EvalSymlinks(ws); err == nil {
		wsKey = real
	}
	st, err := artifacts.Open(filepath.Join(ws, ".artifacts"))
	if err != nil {
		fail(err)
	}
	return st, wsKey
}

func publish(st *artifacts.Store, ws, wsKey, entry, title, html string) seeded {
	if err := writeFile(ws, entry, []byte(html)); err != nil {
		fail(err)
	}
	files, info, err := artifacts.CollectClosure(ws, entry, artifacts.TypeHTML)
	if err != nil {
		fail(err)
	}
	art, ver, err := st.PublishCollected(artifacts.PublishRequest{
		WSKey: wsKey, Entry: entry, Type: artifacts.TypeHTML,
		Title: title, Files: files, DeclaredBy: "e2e",
	}, info.Root)
	if err != nil {
		fail(err)
	}
	return seeded{ID: string(art.ID), Version: ver.Version, Entry: entry}
}

func main() {
	if len(os.Args) != 2 {
		fmt.Fprintln(os.Stderr, "usage: seed_compare <workspace>")
		os.Exit(2)
	}
	ws, err := filepath.Abs(os.Args[1])
	if err != nil {
		fail(err)
	}
	st, wsKey := openStore(ws)
	defer st.Close()

	a := publish(st, ws, wsKey, aEntry, "Compare Fixture A", page("对比 A", "#1d4ed8", "A"))
	b := publish(st, ws, wsKey, bEntry, "Compare Fixture B", page("对比 B", "#0f766e", "B"))

	// 两个节点并排、320×240、k=1、无平移：底边中点在屏幕里（P2-5 的探针与拖动都靠它）。
	// artifact 不带 label：两个未命名节点在 style 轴上会拿到不同的默认风格名，
	// 所以「⌥+点击 → 建 style 组」这条链路能走通（同名会被 planComparePair 挡成
	// duplicate-style，那是另一条断言）。
	nodes := []map[string]any{
		{
			"id": "n-a", "kind": "artifact",
			"frame": map[string]any{"x": 120, "y": 140, "w": 320, "h": 240},
			"artifact": map[string]any{
				"artifactId": a.ID, "version": a.Version, "entry": a.Entry, "display": "snapshot",
			},
		},
		{
			"id": "n-b", "kind": "artifact",
			"frame": map[string]any{"x": 520, "y": 140, "w": 320, "h": 240},
			"artifact": map[string]any{
				"artifactId": b.ID, "version": b.Version, "entry": b.Entry, "display": "snapshot",
			},
		},
	}
	boardDoc := map[string]any{
		"schema":   artifacts.BoardSchema,
		"title":    "对比交互 · e2e",
		"subtitle": "P2-5",
		"viewport": map[string]any{"x": 0, "y": 0, "k": 1},
		"nodes":    nodes,
		"edges":    []map[string]any{},
	}
	raw, err := json.MarshalIndent(boardDoc, "", "  ")
	if err != nil {
		fail(err)
	}
	raw = append(raw, '\n')
	if err := artifacts.ValidateBoardDoc(raw); err != nil {
		fail(err)
	}
	if err := writeFile(ws, boardEntry, raw); err != nil {
		fail(err)
	}
	boardFiles, boardInfo, err := artifacts.CollectClosure(ws, boardEntry, artifacts.TypeBoard)
	if err != nil {
		fail(err)
	}
	boardArt, boardVer, err := st.PublishCollected(artifacts.PublishRequest{
		WSKey: wsKey, Entry: boardEntry, Type: artifacts.TypeBoard,
		Title: "对比交互", Files: boardFiles, DeclaredBy: "e2e",
	}, boardInfo.Root)
	if err != nil {
		fail(err)
	}

	out := output{
		Board: seeded{ID: string(boardArt.ID), Version: boardVer.Version, Entry: boardEntry},
		A:     a,
		B:     b,
	}
	line, err := json.Marshal(out)
	if err != nil {
		fail(err)
	}
	fmt.Println(string(line))
}

func writeFile(ws, rel string, raw []byte) error {
	p := filepath.Join(ws, rel)
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		return err
	}
	return os.WriteFile(p, raw, 0o644)
}

func fail(err error) {
	fmt.Fprintln(os.Stderr, err)
	os.Exit(1)
}
