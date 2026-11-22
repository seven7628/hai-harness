package artifacts

// board.go —— board 类型（Design Workbench 的画布文档，计划 §3.2）。
//
// 磁盘布局（产物根 = **入口所在目录**，与 whiteboard 同口径）：
//
//	artifacts/<name>/
//	  board.json        画布文档（唯一入口，schema 1）
//	  其它同目录文件     随闭包一起进版本（Phase 1 的 phase1-dir 口径）
//
// 为什么 Board 不复用 WhiteboardScene（whiteboard.go）：
//  1. WhiteboardScene 只有 elements/arrows，没有 ArtifactNode —— Board 要把一个
//     Artifact 的**某一版**钉在画布上，那个引用是文档内容，不是渲染参数；
//  2. Board 需要 nodes（artifact + element 两类）+ edges + viewport 的统一形状，
//     旧场景的 elements 只是它的一个子集；
//  3. 旧白板是"整份重写"的场景，Board 是版本化文档：旧 Board 必须能复现当时的
//     Artifact 版本，所以引用里带 version。**默认 pin（version > 0）；只有作者显式选
//     了"跟随最新"（version = 0）才会随最新变化** —— 那是用户意图，不是实现偷偷漂移
//     （见 BoardArtifactRef）。
//
// 为什么仍然走 artifact 版本库：内容寻址、CAS、GC、发布事件都已经有了，Board 只是
// type=board 的一份版本化文档，不需要第二套存储。**Board 不复制 Artifact 字节**：
// ArtifactNode 只存 {artifactId, version, entry}，字节永远留在 Artifact 自己的版本里
// —— 复制会让同一个 Artifact 在 Board 里长出一份永远追不上的副本。
//
// 三条纪律（改这个文件前先读）：
//  1. **文档合法性只有一个判据**：ValidateBoardDoc。bridge 的 save、发布前的自检、
//     测试都调它 —— 各写一遍必然出现"命令放行、别处拒绝"的分叉。
//  2. **根目录由入口推导，不查配置**：BoardRootFor 是唯一实现（写盘位置、闭包根、
//     读版本文件时的 manifest 键三处共用）。刻意不复用 ArtifactRootFor：那个函数对
//     design 会向上找 boards/，Board 的根就是入口的父目录，混用会把别的产物目录圈进来。
//  3. **这里不碰磁盘、不碰版本库**：纯函数才好测；写序在 bridge（先写源码 → 发布 →
//     失败回滚旧字节），与 whiteboard 是同一条。

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"path"
	"strings"
)

const (
	// BoardFile Board 文档的入口文件名（产物根下）。
	BoardFile = "board.json"
	// boardSchema 本进程读得懂的 BoardDoc 版本。加字段必须升它：静默接受未知形状会
	// 让前端画出半块画布，而错误发生在用户点了保存之后（那时旧字节已经被覆盖）。
	boardSchema = 1
	// boardMaxBytes Board 文档字节上限（4 MiB）。
	//
	// 为什么比 whiteboard 的 2 MiB 宽：Board 的每个节点除了文案还有 frame 与 artifact
	// 引用（{artifactId, version, entry, display}），元数据占比更高。为什么仍然要卡：
	// 文档是**整份重写**的（save 一次 = 一次发布 + 哈希 + 快照），不设上限等于把快照
	// 成本交给用户。4 MiB 足够放下上千个节点，超了说明有人把二进制塞进了文档。
	boardMaxBytes = 4 << 20
)

// ErrBoardInvalid Board 文档不合法（形状 / schema / id / frame / 引用 / 体积）。
//
// 单独一个哨兵而不是复用 ErrWhiteboardInvalid：调用方要能把它翻成 BAD_REQUEST，
// 而不是按白板那条链路（可能带兼容降级）处理；错误串也要能带上是**哪一条**不合法
// （模型据此改 JSON）。
var ErrBoardInvalid = errors.New("board doc invalid")

// IsBoardEntry 入口是不是 Board 文档（只看 basename，大小写不敏感）。
//
// 大小写不敏感的理由与 InferType 一致：`Board.JSON` 与 `board.json` 是同一个文件，
// 不该因为 Shift 键多按一次就变成一份 html 产物。
func IsBoardEntry(entry string) bool {
	base := path.Base(strings.TrimSpace(strings.ReplaceAll(entry, "\\", "/")))
	return strings.EqualFold(base, BoardFile)
}

// BoardRootFor Board 产物根（工作区相对 posix；"" = 工作区根）。
//
// 就是入口的父目录：Board 的闭包是「同目录」（CollectClosure 的非 design 口径），
// 写盘位置与读版本文件时的 manifest 键都必须由它推导，否则"写到哪"和"读哪一份"
// 会各自漂移。
func BoardRootFor(entry string) string {
	rel := path.Clean(strings.TrimSpace(strings.ReplaceAll(entry, "\\", "/")))
	if rel == "." || rel == "/" {
		return ""
	}
	dir := path.Dir(rel)
	if dir == "." || dir == "/" {
		return ""
	}
	return dir
}

// BoardFrame 节点在世界坐标里的矩形。
//
// 与旧白板的 x/y/w/h 平铺字段是**同一组数**，只是收进一个对象：Board 的节点有两类
// （artifact / element），画框是它们的共同部分，平铺会让"哪些字段属于画框"靠约定。
type BoardFrame struct {
	X float64 `json:"x"`
	Y float64 `json:"y"`
	W float64 `json:"w"`
	H float64 `json:"h"`
}

// BoardViewport 画布视口（平移 + 缩放）。
//
// 它是"上次看到哪"的渲染状态，不是内容真相：校验只要求它若出现就是三个数字，
// 不校验范围（缩放档位的上下限是前端的事）。
type BoardViewport struct {
	X float64 `json:"x"`
	Y float64 `json:"y"`
	K float64 `json:"k"`
}

// BoardArtifactRef 对某个 Artifact 的引用（不复制内容字节）。
//
// Version 的两种语义（P0-4）：
//   - `> 0` = **pin** 到这一版。默认形状：Board 的价值是"旧 Board 能复现当时的画面"，
//     所以新建引用一律写具体版本；
//   - `== 0` = **follow latest**。显式意图：作者选了"跟随最新"，这块板就要随最新版走
//     （评审页、总览页这类"永远看当前实现"的节点）。没有这个 0，用户只能重建节点，
//     而重建会丢掉布局/连线/批注。
//
// 负版本仍然非法：它不是"比最新更早"，只是坏数据。
//
// 为什么不用"缺省字段/多一个字段"表达 follow：schema 不升（boardSchema 仍是 1），
// bridge 的 DisallowUnknownFields 也不加新字段 —— 旧字节原样能读。**反过来不成立**：
// 没放宽 version 校验的旧构建读到 0 会按 BOARD_INVALID 拒绝整份文档（fail closed，
// 不会悄悄改成 v1 或丢节点）。0 只在用户显式选择"跟随最新"时才写进文档，所以这条
// 单向兼容的代价是"老客户端打不开显式跟随最新的板"，而不是"旧板被改写"。
type BoardArtifactRef struct {
	ArtifactID string `json:"artifactId"`
	Version    int    `json:"version"`
	Entry      string `json:"entry"`
	// Display 只是渲染提示：snapshot（默认）/ live / design。
	//
	// 刻意不校验取值：它是前端的显示策略（同一版可以用快照或 LiveView 呈现），
	// 库这一层拒绝它只会让"先放节点、后挑显示方式"的正常编辑序列在保存时失败。
	Display string `json:"display,omitempty"`
}

// BoardNode 画布上的一个节点：artifact 引用，或一个原生元素（card/text/note/shape）。
//
// 两类节点的字段并集放在同一个结构里（而不是 interface / 两条数组）：`kind` 是判别键，
// 文档里它们必须能按 id 互相引用（edge），分成两个数组就得在两处查 id。
//
// 字段集合**就是** schema：ValidateBoardDoc 用 DisallowUnknownFields，多一个字段就是
// 坏文档（见该函数的注释）。
type BoardNode struct {
	ID    string     `json:"id"`
	Kind  string     `json:"kind"` // artifact | card | text | note | shape
	Frame BoardFrame `json:"frame"`

	// kind=artifact
	Artifact *BoardArtifactRef `json:"artifact,omitempty"`

	// kind=card/text/note/shape
	//
	// 这几个字段与 WhiteboardElement 的对应成员同名同义（card.title/body、
	// text.text、note.text/author、shape.shape/label、共同 tone），前端才能在 Phase 2
	// 把同一个节点直接喂给现有画布渲染。
	Title  string `json:"title,omitempty"`
	Body   string `json:"body,omitempty"`
	Text   string `json:"text,omitempty"`
	Author string `json:"author,omitempty"`
	Label  string `json:"label,omitempty"`
	Tone   string `json:"tone,omitempty"`
	Shape  string `json:"shape,omitempty"`
}

// BoardEdge 两个节点之间的连线。
//
// 没有 `type` 字段（旧白板箭头是 `{type:"arrow"}`）：Board 的 edges 里只可能是连线，
// 判别键是冗余的；而 DisallowUnknownFields 意味着多一个 `type` 会让整份文档非法。
// 前端把 whiteboard.json 转成 BoardDoc 时必须剥掉它（desktop/app/src/lib/board.ts）。
type BoardEdge struct {
	ID     string `json:"id"`
	From   string `json:"from"`
	To     string `json:"to"`
	Label  string `json:"label,omitempty"`
	Dashed bool   `json:"dashed,omitempty"`
}

// BoardDoc 一份 board.json（schema 1）。
//
// 必填只有 Schema 与 Nodes：title 可缺省（空白板先画再说），edges 可缺省（没有连线），
// viewport 可缺省（首次打开由前端 fit）。必填项越少，"先建板、后填内容"的正常编辑
// 序列越不会在保存时失败。
type BoardDoc struct {
	Schema int    `json:"schema"`
	Title  string `json:"title,omitempty"`
	// Subtitle 是旧白板场景的副标题（画布头部在渲染）。保留它而不是在导入时丢掉：
	// 同一份场景换一个文件名不该让用户已经写好的副标题消失。
	Subtitle string         `json:"subtitle,omitempty"`
	Viewport *BoardViewport `json:"viewport,omitempty"`
	Nodes    []BoardNode    `json:"nodes"`
	Edges    []BoardEdge    `json:"edges,omitempty"`
}

// ValidateBoardDoc 校验一份 board.json 的原始字节（计划 §3.2）。
//
// 入参是**磁盘上/即将写盘的原始字节**（不是解析后的结构）：这样"校验的字节"与
// "发布的字节"是同一份，中间没有一次序列化往返可以悄悄改掉用户的数字字面量。
//
// 规则（每条都有测试）：
//   - 顶层必须是 JSON 对象，且**只有一个值**（尾随数据 = 坏文件）；
//   - `schema` 必须存在且为 1（缺省不认：没有 schema 的 JSON 不是这个格式，猜一个
//     版本等于把前端将来加的字段当成脏数据）；
//   - `nodes` 必须是数组（空数组合法，即空白板）；
//   - 每个 node：`id` 非空且全表唯一、`kind` ∈ artifact/card/text/note/shape、
//     `frame` 四个数都有限且 w/h > 0；
//   - artifact 节点必须有 `artifact.{artifactId, version>0, entry}`（悬空引用 =
//     画布上一块永远打不开的方块）；
//   - `edges` 可选，给了就每条 `id` 非空且全表唯一、`from`/`to` 引用**已存在的 node id**
//     （悬空连线 = 拖动时找不到端点，前端只能画一条指向 (0,0) 的线）；
//   - 总字节 ≤ 4 MiB。
//
// 刻意**不**校验坐标的具体范围、tone 枚举、shape 枚举、display 取值：它们只是渲染
// 参数，前端有缺省值，库这一层拒绝它们只会让"先加节点、后调样式"的正常编辑序列在
// 保存时失败。
//
// 未知字段一律拒绝（DisallowUnknownFields，Phase 1 fail closed）：此刻 schema 还没
// 稳定，静默丢掉不认识的字段会让"用户以为保存了、其实少了一半"；等 schema 冻结后
// 若要向前兼容，再放宽成忽略未知字段——**放宽必须与升 boardSchema 一起做**。
func ValidateBoardDoc(raw []byte) error {
	if len(raw) == 0 {
		return fmt.Errorf("%w: board 为空", ErrBoardInvalid)
	}
	if len(raw) > boardMaxBytes {
		return fmt.Errorf("%w: board %d 字节，超过上限 %d", ErrBoardInvalid, len(raw), boardMaxBytes)
	}
	// 先看首个非空白字节：只有这样才能把"不是对象"与"不是 JSON"分成两句人话
	// （否则 encoding/json 的类型错误会原样抛给用户），同时不必为了判别多解一遍。
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 {
		// 纯空白也是空文档：不能走到下面的 trimmed[0]（越界），也不该被当成"合法空板"。
		return fmt.Errorf("%w: board 为空（只有空白字符）", ErrBoardInvalid)
	}
	if trimmed[0] != '{' {
		var probe any
		if err := json.Unmarshal(trimmed, &probe); err != nil {
			return fmt.Errorf("%w: board 不是合法 JSON: %v", ErrBoardInvalid, err)
		}
		return fmt.Errorf("%w: board 必须是 JSON 对象（收到 %s）", ErrBoardInvalid, jsonKindName(probe))
	}

	var doc BoardDoc
	dec := json.NewDecoder(bytes.NewReader(trimmed))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&doc); err != nil {
		return fmt.Errorf("%w: board 结构不合法: %v", ErrBoardInvalid, err)
	}
	// Decoder 只解第一个值：`{"schema":1,...}{"schema":1,...}` 会"成功"解出前一半，
	// 把后一半当空气 —— 那种文件按第一个值发布，用户下次读到的是另一份内容。
	// 所以必须再 Decode 一次，且只能得到 io.EOF。
	var extra json.RawMessage
	if err := dec.Decode(&extra); !errors.Is(err, io.EOF) {
		return fmt.Errorf("%w: board 有尾随数据（一个文件只能有一个 JSON 值）", ErrBoardInvalid)
	}

	if doc.Schema != boardSchema {
		return fmt.Errorf("%w: board.schema = %d，want %d（缺省也拒绝：没有 schema 的 JSON 不是这个格式）",
			ErrBoardInvalid, doc.Schema, boardSchema)
	}
	// nil 而不是空 slice：`"nodes": null` 与缺字段都落到这里。两者都不是数组，而前端
	// 拿到 null 会崩在 `nodes.map`（与 whiteboard 的 elements 同一个坑）。
	if doc.Nodes == nil {
		return fmt.Errorf("%w: board.nodes 缺失（必须是数组，可以为空数组）", ErrBoardInvalid)
	}

	ids := make(map[string]bool, len(doc.Nodes))
	for i, n := range doc.Nodes {
		if strings.TrimSpace(n.ID) == "" {
			return fmt.Errorf("%w: board.nodes[%d].id 为空", ErrBoardInvalid, i)
		}
		if ids[n.ID] {
			return fmt.Errorf("%w: board.nodes[%d].id %q 与前面的节点重复（id 是连线引用的唯一键）",
				ErrBoardInvalid, i, n.ID)
		}
		ids[n.ID] = true
		// 0 尺寸节点在画布上不可选中、也不可拖拽 —— 它是一份坏文档，不是"还没量好"。
		if !finite(n.Frame.X) || !finite(n.Frame.Y) || !finite(n.Frame.W) || !finite(n.Frame.H) ||
			n.Frame.W <= 0 || n.Frame.H <= 0 {
			return fmt.Errorf("%w: board.nodes[%d].frame 非法（x/y/w/h 必须有限，w/h 必须 > 0）",
				ErrBoardInvalid, i)
		}
		switch n.Kind {
		case "artifact":
			if n.Artifact == nil {
				return fmt.Errorf("%w: board.nodes[%d] 是 artifact 节点但缺少 artifact 引用", ErrBoardInvalid, i)
			}
			if strings.TrimSpace(n.Artifact.ArtifactID) == "" {
				return fmt.Errorf("%w: board.nodes[%d].artifact.artifactId 为空", ErrBoardInvalid, i)
			}
			if n.Artifact.Version < 0 {
				// 0 是合法的 follow latest（见 BoardArtifactRef 的注释）：负版本不是"更早的版本"，
				// 只可能是算错了/手写坏了。真值校验在 bridge 的读取侧（版本不存在 → VERSION_GONE）。
				return fmt.Errorf("%w: board.nodes[%d].artifact.version = %d，不能为负（0 = 跟随最新，>0 = 固定版本）",
					ErrBoardInvalid, i, n.Artifact.Version)
			}
			if strings.TrimSpace(n.Artifact.Entry) == "" {
				return fmt.Errorf("%w: board.nodes[%d].artifact.entry 为空", ErrBoardInvalid, i)
			}
		case "card", "text", "note", "shape":
			// 文案 / 色调 / 形状都可缺省：元素刚加上、还没填内容也是合法文档。
		default:
			return fmt.Errorf("%w: board.nodes[%d].kind = %q 不认识（只支持 artifact/card/text/note/shape）",
				ErrBoardInvalid, i, n.Kind)
		}
	}

	// edges 可缺省（没有连线的板），但给了就必须自洽。
	edgeIDs := make(map[string]bool, len(doc.Edges))
	for i, e := range doc.Edges {
		if strings.TrimSpace(e.ID) == "" {
			return fmt.Errorf("%w: board.edges[%d].id 为空", ErrBoardInvalid, i)
		}
		if edgeIDs[e.ID] {
			return fmt.Errorf("%w: board.edges[%d].id %q 与前面的连线重复（id 是编辑定位的唯一键）",
				ErrBoardInvalid, i, e.ID)
		}
		edgeIDs[e.ID] = true
		for _, end := range [...]struct{ name, id string }{{"from", e.From}, {"to", e.To}} {
			if strings.TrimSpace(end.id) == "" {
				return fmt.Errorf("%w: board.edges[%d].%s 为空", ErrBoardInvalid, i, end.name)
			}
			// 引用用**原始字符串**查表，不修剪：id 里带空白本身就是文档问题，而
			// "修剪后再匹配"会让 "n1 " 悄悄连到 "n1"，把上游的脏数据藏起来。
			if !ids[end.id] {
				return fmt.Errorf("%w: board.edges[%d].%s 引用了不存在的节点 id %q",
					ErrBoardInvalid, i, end.name, end.id)
			}
		}
	}
	return nil
}

// finite 排除 NaN / ±Inf。
//
// JSON 本身写不出 NaN（字面量不是合法 JSON），但 BoardDoc 也可以由 Go 侧构造
// （bridge 拼文档、测试、将来的 ops 应用）：NaN 的 frame 一旦进版本库，前端量出的
// 矩形是 NaN，整块画布会塌成空白，而比较运算全都返回 false，没人能定位到那一个节点。
func finite(n float64) bool { return !math.IsNaN(n) && !math.IsInf(n, 0) }
