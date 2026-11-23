// seed_canvas 给「全页快照画布」的原生 e2e 造一个真实的 Workspace（P0-D / E2E-1）。
//
// 两个子命令：
//
//	seed_canvas <ws>
//	    发布两个真实 HTML 产物（桌面 1440 宽 / 手机 390 宽，页面高度差一倍多），
//	    再发布一块 schema 2 的 Board：两个 ArtifactNode 并排、各自显式 viewport
//	    {w,h,dpr:1,fit:responsive,capture:full}、frame 就按各自整页比例给死（不自动撑满）。
//	    输出一行 JSON（board + 两个 page 的 id/version/entry/frame/viewport）。
//
//	seed_canvas read <ws> <boardId>
//	    按 **board_get 的读序**（版本库最新版的 board.json）读回文档，输出一行 JSON：
//	    {version, schema, nodes:[{id,artifact:{...viewport}}], sourceSchema}。
//	    sourceSchema 读的是工作区源码树里那份 board.json —— 产品保存时写的就是它。
//
// 为什么必须走真实发布链路（与 seed_board 同一口径）：ArtifactNode 的引用要指向
// 版本库里真实存在的 id/version/entry；手写 .artifacts/meta 会造出「画得出来但快照
// 服务拒绝」的假数据（artifact:snapshot 先查 manifest 再查源码入口）。
//
// 为什么页面里要有**上下两个色带**：整页截图最容易出的错是「只截首屏然后拉长」。
// 顶部色带在首屏、底部色带只可能来自真正的整页；e2e 解码快照图后数「底部色带占几行」，
// 既能证明截到了下半页，也能证明缩放比例对（24px 的带子 ⇒ 24 行像素）。
package main

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"

	"github.com/seven7628/hai-harness/artifacts"
)

const (
	desktopEntry = "artifacts/canvas-desktop/index.html"
	phoneEntry   = "artifacts/canvas-phone/index.html"
	boardEntry   = "artifacts/canvas-fullpage/board.json"

	// 页面几何（CSS px）。三块定高相加 = 文档高度，页面里没有任何依赖字体的行高，
	// 所以 scrollHeight 是精确值 —— e2e 才能断言 naturalHeight === documentHeight × dpr。
	desktopDocHeight = 4200
	phoneDocHeight   = 5000
)

// fixture 描述一个页面产物：视口、文档高度、色带与 frame。
type fixture struct {
	key         string
	title       string
	entry       string
	viewportW   int
	viewportH   int
	docHeight   int
	topStrip    int
	topColor    string
	bottomStrip int
	bottomColor string
	topLabel    string
	bottomLabel string
	frameX      float64
	frameY      float64
	frameW      float64
	frameH      float64
	fillerColor string
}

type seeded struct {
	ID      string `json:"id"`
	Version int    `json:"version"`
	Entry   string `json:"entry"`
}

type nodeOut struct {
	ID       string         `json:"id"`
	Frame    map[string]any `json:"frame"`
	Viewport map[string]any `json:"viewport"`
}

type output struct {
	Board   seeded    `json:"board"`
	Desktop seeded    `json:"desktop"`
	Phone   seeded    `json:"phone"`
	Nodes   []nodeOut `json:"nodes"`
}

func desktopFixture() fixture {
	return fixture{
		key: "desktop", title: "Canvas Fixture · Desktop 1440",
		entry: desktopEntry,
		// 桌面：1440×900 设计视口，整页 4200（≈4.7 屏）。
		viewportW: 1440, viewportH: 900, docHeight: desktopDocHeight,
		topStrip: 20, topColor: "#1d4ed8",
		bottomStrip: 24, bottomColor: "#ff00ff",
		topLabel: "DESKTOP 1440 · TOP MARKER", bottomLabel: "DESKTOP 1440 · BOTTOM MARKER",
		// frame 宽高比 == 整页图宽高比（1440:4200 = 360:1050），展示宽 360。
		frameX: 120, frameY: 200, frameW: 360, frameH: 1050,
		fillerColor: "#f8fafc",
	}
}

func phoneFixture() fixture {
	return fixture{
		key: "phone", title: "Canvas Fixture · Phone 390",
		entry: phoneEntry,
		// 手机：390×844 设计视口，整页 5000（≈5.9 屏）。
		viewportW: 390, viewportH: 844, docHeight: phoneDocHeight,
		topStrip: 16, topColor: "#0f766e",
		bottomStrip: 20, bottomColor: "#00ff66",
		topLabel: "PHONE 390 · TOP MARKER", bottomLabel: "PHONE 390 · BOTTOM MARKER",
		// frame 宽高比 == 390:5000 = 195:2500，展示宽 195（与桌面并排、明显更瘦更高）。
		frameX: 560, frameY: 200, frameW: 195, frameH: 2500,
		fillerColor: "#f8fafc",
	}
}

// page 生成 fixture 的 HTML。三块定高：头部（色带 + 文案）、填充、尾部（文案 + 色带）。
//
// 色带贴死页面最上一行/最下一行：底部色带只可能出现在「真的截到页面底部」的图里，
// 拉伸一张首屏是造不出它的（首屏里根本没有这一段）。
func (f fixture) page() string {
	headCap := 100
	footCap := 100
	if f.viewportW < 480 {
		headCap, footCap = 80, 80
	}
	headCap -= f.topStrip
	footCap -= f.bottomStrip
	filler := f.docHeight - (headCap + f.topStrip) - (footCap + f.bottomStrip)
	if filler <= 0 {
		panic("fixture filler <= 0")
	}
	return fmt.Sprintf(`<!doctype html>
<html lang="en">
<head><meta charset="utf-8"><title>%[1]s</title>
<style>
  html,body{margin:0;padding:0;background:#ffffff}
  .marker{overflow:hidden;font:600 26px/1.2 system-ui,-apple-system,"Helvetica Neue",Arial,sans-serif;color:#0b1220}
  .strip{width:100%%}
  .cap{display:flex;align-items:center;box-sizing:border-box;padding-left:24px}
  .filler{background:%[2]s}
</style></head>
<body>
  <div class="marker">
    <div class="strip" style="height:%[3]dpx;background:%[4]s"></div>
    <div class="cap" style="height:%[5]dpx">%[6]s</div>
  </div>
  <div class="filler" style="height:%[7]dpx"></div>
  <div class="marker">
    <div class="cap" style="height:%[8]dpx">%[9]s</div>
    <div class="strip" style="height:%[10]dpx;background:%[11]s"></div>
  </div>
</body></html>
`, f.title, f.fillerColor,
		f.topStrip, f.topColor, headCap, f.topLabel,
		filler,
		footCap, f.bottomLabel, f.bottomStrip, f.bottomColor)
}

// viewportSpec 节点视口（schema 2）。dpr=1 / fit=responsive / capture=full 都是显式值：
// 缺省的 dpr 在 schema 2 里是 omitempty，缺了就看不出「测的是整页 1x」。
func (f fixture) viewportSpec() map[string]any {
	return map[string]any{
		"w": f.viewportW, "h": f.viewportH,
		"dpr": 1, "fit": "responsive", "capture": "full",
	}
}

func main() {
	if len(os.Args) >= 2 && os.Args[1] == "read" {
		if len(os.Args) != 4 {
			fmt.Fprintln(os.Stderr, "usage: seed_canvas read <workspace> <boardId>")
			os.Exit(2)
		}
		readBack(os.Args[2], os.Args[3])
		return
	}
	if len(os.Args) != 2 {
		fmt.Fprintln(os.Stderr, "usage: seed_canvas <workspace> | seed_canvas read <workspace> <boardId>")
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
	st, err := artifacts.Open(filepath.Join(ws, ".artifacts"))
	if err != nil {
		fail(err)
	}
	defer st.Close()

	pages := []fixture{desktopFixture(), phoneFixture()}
	published := make(map[string]seeded, len(pages))
	for _, f := range pages {
		if err := writeFile(ws, f.entry, []byte(f.page())); err != nil {
			fail(err)
		}
		files, info, err := artifacts.CollectClosure(ws, f.entry, artifacts.TypeHTML)
		if err != nil {
			fail(err)
		}
		art, ver, err := st.PublishCollected(artifacts.PublishRequest{
			WSKey: wsKey, Entry: f.entry, Type: artifacts.TypeHTML,
			Title: f.title, Files: files, DeclaredBy: "e2e",
		}, info.Root)
		if err != nil {
			fail(err)
		}
		published[f.key] = seeded{ID: string(art.ID), Version: ver.Version, Entry: f.entry}
	}

	// Board：两个 ArtifactNode 并排，frame 就是各自整页比例（桌面 360×1050、手机 195×2500）。
	// 显式 viewport 让打开时不做 fit，也让快照请求带上设计视口（而不是 frame 尺寸）。
	nodes := make([]map[string]any, 0, len(pages))
	for _, f := range pages {
		p := published[f.key]
		nodes = append(nodes, map[string]any{
			"id":    "n-" + f.key,
			"kind":  "artifact",
			"frame": map[string]any{"x": f.frameX, "y": f.frameY, "w": f.frameW, "h": f.frameH},
			"artifact": map[string]any{
				"artifactId": p.ID,
				"version":    p.Version,
				"entry":      p.Entry,
				"display":    "snapshot",
				"viewport":   f.viewportSpec(),
			},
		})
	}
	boardDoc := map[string]any{
		"schema": artifacts.BoardSchema,
		"title":  "全页快照画布 · e2e",
		// 副标题刻意短：board 顶栏在 1440 宽窗口下（左栏展开）放不下长副标题 ——
		// 右侧动作组会被挤出窗口，「关闭画板」点不到（P0-D e2e 跑出来的一条独立发现，
		// 与全页快照无关，见交付说明）。这里不为它背锅，选一个能放下的长度。
		"subtitle": "整页并排",
		"viewport": map[string]any{"x": 0, "y": -160, "k": 1},
		"nodes":    nodes,
		"edges":    []map[string]any{},
	}
	raw, err := json.MarshalIndent(boardDoc, "", "  ")
	if err != nil {
		fail(err)
	}
	raw = append(raw, '\n')
	if err := artifacts.ValidateBoardDoc(raw); err != nil {
		fail(fmt.Errorf("%s: %w", boardEntry, err))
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
		Title: "全页快照画布", Files: boardFiles, DeclaredBy: "e2e",
	}, boardInfo.Root)
	if err != nil {
		fail(err)
	}

	out := output{
		Board:   seeded{ID: string(boardArt.ID), Version: boardVer.Version, Entry: boardEntry},
		Desktop: published["desktop"],
		Phone:   published["phone"],
	}
	for _, f := range pages {
		out.Nodes = append(out.Nodes, nodeOut{
			ID:       "n-" + f.key,
			Frame:    map[string]any{"x": f.frameX, "y": f.frameY, "w": f.frameW, "h": f.frameH},
			Viewport: f.viewportSpec(),
		})
	}
	line, err := json.Marshal(out)
	if err != nil {
		fail(err)
	}
	fmt.Println(string(line))
}

// readBack 按 board_get 的**同一读序**把文档读回来：meta.json 的 latest → v<N>/manifest.json
// 的 files 表 → blobs/<hash>。这里刻意不 artifacts.Open：
//
//   - e2e 运行时 bridge 正开着同一个版本库，Open 会重放 journal（这是写路径的一部分），
//     一个只读的验收工具不该参与别人的日志重放；
//   - 读序才是要证明的东西 —— 「产品保存后，版本库里最新那份 board.json 是什么形状」。
//
// 输出里同时带 sourceSchema（工作区源码树那份 board.json 的 schema）：bridge 保存时写的是
// 它，e2e 用它证明「没有降级写回 schema 1」。
func readBack(wsArg, boardID string) {
	ws, err := filepath.Abs(wsArg)
	if err != nil {
		fail(err)
	}
	root := filepath.Join(ws, ".artifacts", boardID)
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
	hash, ok := manifest.Files[boardEntry]
	if !ok || len(hash) < 2 {
		fail(fmt.Errorf("v%d 里没有 %s", meta.Latest, boardEntry))
	}
	raw, err := os.ReadFile(filepath.Join(ws, ".artifacts", "blobs", hash[:2], hash))
	if err != nil {
		fail(err)
	}

	type viewportWire struct {
		W       float64 `json:"w"`
		H       float64 `json:"h"`
		DPR     int     `json:"dpr"`
		Fit     string  `json:"fit"`
		Capture string  `json:"capture"`
	}
	type artifactWire struct {
		ArtifactID string        `json:"artifactId"`
		Version    int           `json:"version"`
		Entry      string        `json:"entry"`
		Viewport   *viewportWire `json:"viewport"`
	}
	type nodeWire struct {
		ID       string         `json:"id"`
		Kind     string         `json:"kind"`
		Frame    map[string]any `json:"frame"`
		Artifact *artifactWire  `json:"artifact"`
	}
	type docWire struct {
		Schema int        `json:"schema"`
		Nodes  []nodeWire `json:"nodes"`
	}
	var doc docWire
	if err := json.Unmarshal(raw, &doc); err != nil {
		fail(fmt.Errorf("版本库里的 board.json 不是合法 JSON: %w", err))
	}
	ns := make([]any, 0, len(doc.Nodes))
	for _, n := range doc.Nodes {
		var artOut any
		if n.Artifact != nil {
			var vp any
			if n.Artifact.Viewport != nil {
				vp = map[string]any{
					"w": n.Artifact.Viewport.W, "h": n.Artifact.Viewport.H,
					"dpr": n.Artifact.Viewport.DPR, "fit": n.Artifact.Viewport.Fit,
					"capture": n.Artifact.Viewport.Capture,
				}
			}
			artOut = map[string]any{
				"artifactId": n.Artifact.ArtifactID,
				"version":    n.Artifact.Version,
				"entry":      n.Artifact.Entry,
				"viewport":   vp,
			}
		}
		ns = append(ns, map[string]any{"id": n.ID, "kind": n.Kind, "frame": n.Frame, "artifact": artOut})
	}
	out := map[string]any{
		"version": meta.Latest,
		"schema":  doc.Schema,
		"nodes":   ns,
	}
	// 源码树那份（产品保存时写的就是它）：schema 也是 2 才算没降级。
	if srcRaw, err := os.ReadFile(filepath.Join(ws, filepath.FromSlash(boardEntry))); err == nil {
		var src docWire
		if json.Unmarshal(srcRaw, &src) == nil {
			out["sourceSchema"] = src.Schema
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
	if err := json.Unmarshal(raw, dst); err != nil {
		return fmt.Errorf("%s: %w", p, err)
	}
	return nil
}

func writeFile(ws, rel string, raw []byte) error {
	abs := filepath.Join(ws, filepath.FromSlash(rel))
	if err := os.MkdirAll(filepath.Dir(abs), 0o755); err != nil {
		return err
	}
	return os.WriteFile(abs, raw, 0o644)
}

func fail(err error) {
	fmt.Fprintln(os.Stderr, "seed_canvas:", err)
	os.Exit(1)
}
