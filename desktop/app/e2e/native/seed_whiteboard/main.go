// seed_whiteboard 给 Electron 原生 e2e 造**两个**已发布的 whiteboard 产物（A / B）。
//
// 为什么是两个：白板最危险的一类回归是「串号」—— 打开 A、改一版、立刻关掉再打开 B，
// A 的迟到回包/定时器把 A 的场景写进 B（或反过来）。只有一块板测不出这件事，
// 所以种子刻意造两块**文案完全不同**的白板（Alpha / Beta），断言靠文案区分身份。
//
// 与真实发布同一条链路（与 seed_design 同一风格，不走 bridge 命令）：
//  1. 源码先落盘：`<root>/wb-a/whiteboard.json`、`<root>/wb-b/whiteboard.json`
//     （产物区是磁盘契约，模型/工具写的就是这两个文件）；
//  2. artifacts.CollectClosure 收入口所在目录的闭包（白板根 = 入口父目录）；
//  3. st.PublishCollected(type=whiteboard) 走版本库唯一的写序（非 design 走快照发布）；
//  4. 输出 {root, workspace, a:{id,version,entry}, b:{...}}，e2e 拿它当断言期望值
//     （不自己再猜 id）。
//
// 落点（全局产物库，Phase 2 口径）：源码 `<root>/<slug>/...`、版本库同根；工作区只作为
// **来源**（Artifact.WSKey），它自己不再有 `artifacts/` 或 `.artifacts/`。
//
// 坐标是刻意选的：卡片排成两行、整体落在画布左上区域，1440×900 的窗口里打开就整块
// 可见 —— e2e 要真的把鼠标放到卡片上（拖拽/双击），被工具条或 Ask 条盖住的卡片会
// 变成一条"假失败"。场景里**显式带 viewport**，于是打开时不做 fit，世界坐标就是
// 画布坐标，鼠标落点完全确定。
//
// 用法：seed_whiteboard <workspace> [--root DIR]
// 输出：一行 JSON 到 stdout（失败走 stderr + 非 0 退出码）。
package main

import (
	"encoding/json"
	"fmt"
	"os"

	"github.com/seven7628/hai-harness/artifacts"
	"github.com/seven7628/hai-harness/desktop/app/e2e/native/internal/seedkit"
)

// 卡片布局（世界坐标）。第二行第 3 张卡片仍然在画布上半部分。
const (
	cardW   = 220
	cardH   = 110
	colGap  = 40
	rowGap  = 40
	originX = 120
	originY = 130
)

// 一块板的身份与文案：A=Alpha、B=Beta。id 前缀与文案前缀一起换，
// 断言才能同时看"元素 id 是谁的"和"屏幕上写的是谁的文案"。
type board struct {
	key      string // 输出键（a / b）
	prefix   string // 元素 id 前缀（a / b）
	title    string // 场景标题（也是产物标题）
	subtitle string
	labels   [3]string // 三张卡片的标题
	bodies   [3]string // 三张卡片的正文
	tones    [3]string
	arrow    string // 箭头标签
	dir      string // 产物目录（工作区相对）
}

var boards = []board{
	{
		key:      "a",
		prefix:   "a",
		title:    "Alpha 白板",
		subtitle: "e2e seed A · Alpha only",
		labels:   [3]string{"A1", "A2", "A3"},
		bodies:   [3]string{"Alpha card one", "Alpha card two", "Alpha card three"},
		tones:    [3]string{"blue", "green", "orange"},
		arrow:    "A1 → A2",
		dir:      "wb-a",
	},
	{
		key:      "b",
		prefix:   "b",
		title:    "Beta 白板",
		subtitle: "e2e seed B · Beta only",
		labels:   [3]string{"B1", "B2", "B3"},
		bodies:   [3]string{"Beta card one", "Beta card two", "Beta card three"},
		tones:    [3]string{"violet", "red", "neutral"},
		arrow:    "B1 → B2",
		dir:      "wb-b",
	},
}

// 输出给 e2e 的一条产物身份。
type seeded struct {
	ID      string `json:"id"`
	Version int    `json:"version"`
	Entry   string `json:"entry"`
}

func (b board) entry() string { return b.dir + "/whiteboard.json" }

func (b board) card(i int) map[string]any {
	// 3 张卡片排成 2 行：0/1 在第一行，2 在第二行第一列。
	x := originX
	y := originY
	if i >= 2 {
		y = originY + cardH + rowGap
	} else if i == 1 {
		x = originX + cardW + colGap
	}
	return map[string]any{
		"id":    fmt.Sprintf("%s%d", b.prefix, i+1),
		"type":  "card",
		"x":     x,
		"y":     y,
		"w":     cardW,
		"h":     cardH,
		"title": b.labels[i],
		"body":  b.bodies[i],
		"tone":  b.tones[i],
	}
}

// scene 拼一份完整的场景文档。字段与前端 isWhiteboardScene / Go ValidateWhiteboardScene
// 的"最小合法形状"一致：schema=1、elements 必填，title/arrows 可省（这里都给）。
func (b board) scene() []byte {
	doc := map[string]any{
		"schema":   1,
		"title":    b.title,
		"subtitle": b.subtitle,
		// 显式 viewport = 打开时不做 fit（见文件头）。
		"viewport": map[string]any{"x": 40, "y": 20, "k": 1},
		"elements": []map[string]any{b.card(0), b.card(1), b.card(2)},
		"arrows": []map[string]any{{
			"id":    b.prefix + "-arrow",
			"type":  "arrow",
			"from":  b.prefix + "1",
			"to":    b.prefix + "2",
			"label": b.arrow,
		}},
	}
	raw, err := json.MarshalIndent(doc, "", "  ")
	if err != nil {
		fail(err)
	}
	return append(raw, '\n')
}

func main() {
	args, err := seedkit.Parse(os.Args[1:])
	if err != nil {
		fail(err)
	}
	if err := args.Need(1, "seed_whiteboard <workspace> [--root DIR]"); err != nil {
		fail(err)
	}
	// wsKey 与 bridge 的 artifactWorkspace 同一口径（符号链接解析后才是同一个工作区）：
	// /tmp 在 macOS 上是 /private/tmp 的链接，两边不一致会让产物"存在但打不开"。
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

	published := make(map[string]seeded, len(boards))
	for _, b := range boards {
		// ① 源码落盘。
		entry := b.entry()
		raw := b.scene()
		// 发布前先过一遍与 bridge 相同的校验：种子写坏了要在**种子**这一步失败，
		// 而不是让 e2e 在"白板打不开"上耗时间。
		if verr := artifacts.ValidateWhiteboardScene(raw); verr != nil {
			fail(fmt.Errorf("%s: %w", entry, verr))
		}
		if err := seedkit.WriteSource(root, entry, raw); err != nil {
			fail(err)
		}
		// ② 闭包（白板根 = 入口父目录）。
		files, info, cerr := artifacts.CollectClosure(root, entry, artifacts.TypeWhiteboard)
		if cerr != nil {
			fail(cerr)
		}
		// ③ 唯一写序（非 design 走快照发布，与 bridge 的 artifact_cmd_publish 同一条）。
		art, ver, perr := st.PublishCollected(artifacts.PublishRequest{
			WSKey:      wsKey,
			Scope:      artifacts.ScopeGlobal,
			Entry:      entry,
			Type:       artifacts.TypeWhiteboard,
			Title:      b.title,
			Files:      files,
			DeclaredBy: "e2e",
		}, info.Root)
		if perr != nil {
			fail(perr)
		}
		published[b.key] = seeded{
			ID:      string(art.ID),
			Version: ver.Version,
			Entry:   entry,
		}
	}
	out := make(map[string]any, len(published)+2)
	out["root"] = root
	out["workspace"] = wsKey
	for k, v := range published {
		out[k] = v
	}
	line, err := json.Marshal(out)
	if err != nil {
		fail(err)
	}
	fmt.Println(string(line))
}

func fail(err error) {
	fmt.Fprintln(os.Stderr, "seed_whiteboard:", err)
	os.Exit(1)
}
