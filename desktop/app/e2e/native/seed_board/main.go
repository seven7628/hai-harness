// seed_board 给 Board/FocusView 的原生 e2e 造一个真实的 Workspace：
//
//  1. 一个已发布的 HTML 产物（page），Board 的 ArtifactNode 引用它的 v1；
//  2. 一个已发布的 Board（board.json），节点是 ArtifactNode + 一张普通卡片 + 一条连线。
//
// 为什么走真实发布链路而不是直接写版本库 meta：Board 的 artifact 引用必须
// 指向版本库里真实存在的 id/version/entry；手写 meta 很容易造出“画得出来但打不开”的
// 假数据，e2e 会在 FocusView 那一步浪费大量时间。这里与 seed_whiteboard 同一套：
// 源码落盘 → CollectClosure → PublishCollected。
//
// 落点（全局产物库，Phase 2 口径）：源码 `<root>/<slug>/...`，版本库同根；工作区只作为
// **来源**（Artifact.WSKey），它自己不再有 `artifacts/` 或 `.artifacts/`。
//
// 输出一行 JSON：{root, workspace, board:{id,version,entry}, page:{id,version,entry}}。
package main

import (
	"encoding/json"
	"fmt"
	"os"

	"github.com/seven7628/hai-harness/artifacts"
	"github.com/seven7628/hai-harness/desktop/app/e2e/native/internal/seedkit"
)

const (
	pageEntry  = "board-page/index.html"
	boardEntry = "board-demo/board.json"
)

type seeded struct {
	ID      string `json:"id"`
	Version int    `json:"version"`
	Entry   string `json:"entry"`
}

type output struct {
	Root      string `json:"root"`
	Workspace string `json:"workspace"`
	Board     seeded `json:"board"`
	Page      seeded `json:"page"`
}

func main() {
	args, err := seedkit.Parse(os.Args[1:])
	if err != nil {
		fail(err)
	}
	if err := args.Need(1, "seed_board <workspace> [--root DIR]"); err != nil {
		fail(err)
	}
	wsKey, err := seedkit.Workspace(args.Positional[0])
	if err != nil {
		fail(err)
	}
	root := args.Root
	st, err := artifacts.Open(root)
	if err != nil {
		fail(err)
	}
	defer st.Close()

	// ① HTML 页面：够简单，Design Mode 能稳定选中 h1；不依赖外部资源。
	page := []byte(`<!doctype html>
<html lang="zh">
<head><meta charset="utf-8"><title>Board Page</title>
<style>body{font-family:system-ui,sans-serif;margin:48px;background:#faf9f7;color:#1d1d1b}h1{font-size:40px;margin:0 0 16px}p{font-size:18px;color:#555}</style>
</head>
<body><h1 id="hero">Board Page v1</h1><p>FocusView 从这里进入 Design Mode。</p></body></html>
`)
	if err := seedkit.WriteSource(root, pageEntry, page); err != nil {
		fail(err)
	}
	pageFiles, pageInfo, err := artifacts.CollectClosure(root, pageEntry, artifacts.TypeHTML)
	if err != nil {
		fail(err)
	}
	pageArt, pageVer, err := st.PublishCollected(artifacts.PublishRequest{
		WSKey: wsKey, Scope: artifacts.ScopeGlobal, Entry: pageEntry, Type: artifacts.TypeHTML,
		Title: "Board Page", Files: pageFiles, DeclaredBy: "e2e",
	}, pageInfo.Root)
	if err != nil {
		fail(err)
	}

	// ② Board 文档：ArtifactNode 固定引用 page v1；卡片给画布一个非页面元素，
	// 方便断言“Board 自己也能渲染普通节点”。显式 viewport 让打开时不做 fit。
	board := map[string]any{
		"schema":   1,
		"title":    "Board 演示",
		"subtitle": "e2e seed · ArtifactNode → FocusView",
		"viewport": map[string]any{"x": 40, "y": 20, "k": 1},
		"nodes": []map[string]any{
			{
				"id":    "n-page",
				"kind":  "artifact",
				"frame": map[string]any{"x": 120, "y": 140, "w": 480, "h": 320},
				"artifact": map[string]any{
					"artifactId": string(pageArt.ID),
					"version":    pageVer.Version,
					"entry":      pageEntry,
					"display":    "snapshot",
				},
			},
			{
				"id":    "c1",
				"kind":  "card",
				"frame": map[string]any{"x": 660, "y": 140, "w": 240, "h": 120},
				"title": "Board 卡片",
				"body":  "普通元素与 ArtifactNode 同屏",
				"tone":  "blue",
			},
		},
		"edges": []map[string]any{
			{"id": "e1", "from": "n-page", "to": "c1", "label": "引用"},
		},
	}
	raw, err := json.MarshalIndent(board, "", "  ")
	if err != nil {
		fail(err)
	}
	raw = append(raw, '\n')
	if err := artifacts.ValidateBoardDoc(raw); err != nil {
		fail(fmt.Errorf("%s: %w", boardEntry, err))
	}
	if err := seedkit.WriteSource(root, boardEntry, raw); err != nil {
		fail(err)
	}
	boardFiles, boardInfo, err := artifacts.CollectClosure(root, boardEntry, artifacts.TypeBoard)
	if err != nil {
		fail(err)
	}
	boardArt, boardVer, err := st.PublishCollected(artifacts.PublishRequest{
		WSKey: wsKey, Scope: artifacts.ScopeGlobal, Entry: boardEntry, Type: artifacts.TypeBoard,
		Title: "Board 演示", Files: boardFiles, DeclaredBy: "e2e",
	}, boardInfo.Root)
	if err != nil {
		fail(err)
	}

	line, err := json.Marshal(output{
		Root:      root,
		Workspace: wsKey,
		Board:     seeded{ID: string(boardArt.ID), Version: boardVer.Version, Entry: boardEntry},
		Page:      seeded{ID: string(pageArt.ID), Version: pageVer.Version, Entry: pageEntry},
	})
	if err != nil {
		fail(err)
	}
	fmt.Println(string(line))
}

func fail(err error) {
	fmt.Fprintln(os.Stderr, "seed_board:", err)
	os.Exit(1)
}
