package artifacts

// board.go —— board 类型（Design Workbench 的画布文档，计划 §3.2）。
//
// 磁盘布局（产物根 = **入口所在目录**，与 whiteboard 同口径）：
//
//	artifacts/<name>/
//	  board.json        画布文档（唯一入口；**读 schema 1/2/3，写 schema 3**）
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
	// BoardSchemaLegacy 本进程仍能**读**的最老版本（schema 1）。
	//
	// 读旧写新：schema 1 文档原样能读（可见语义不变，缺省的视口/分组字段按计划 §2.3 的
	// 缺省值补齐），下一次保存才升成 BoardSchema。计划 §2.10 把这条定成"统一写最新"：
	// board.json 的读方只有本仓库两个实现，统一写比双写简单。代价写在同一节 —— 老客户端
	// 读到更新的版本必须**明确报错**（BOARD_SCHEMA_NEWER），而不是画半块板。
	BoardSchemaLegacy = 1
	// boardSchemaGroups schema 2：节点视口规格 / 变体组 / 节点标签。
	//
	// 单独一个常量（而不是"比 Legacy 大"）：解码时按**确切**的版本选形状 —— schema 2
	// 文档里出现 comments 必须被拒（那是 schema 3 的字段），这个判断需要一个名字。
	boardSchemaGroups = 2
	// BoardSchema 本进程写出的 BoardDoc 版本（schema 3：板级评论 comments）。
	//
	// 加字段必须继续升它：静默接受未知形状会让前端画出半块画布，而错误发生在用户点了
	// 保存之后（那时旧字节已经被覆盖）。
	BoardSchema = 3
	// boardMaxBytes Board 文档字节上限（4 MiB）。
	//
	// 为什么比 whiteboard 的 2 MiB 宽：Board 的每个节点除了文案还有 frame 与 artifact
	// 引用（{artifactId, version, entry, display}），元数据占比更高。为什么仍然要卡：
	// 文档是**整份重写**的（save 一次 = 一次发布 + 哈希 + 快照），不设上限等于把快照
	// 成本交给用户。4 MiB 足够放下上千个节点，超了说明有人把二进制塞进了文档。
	boardMaxBytes = 4 << 20

	// ——— 节点视口规格（BoardViewportSpec）的范围与缺省值，计划 §2.2 ———
	//
	// 超范围不是"坏数据"而是"不支持"：库这一层**不收敛**（不 clamp），直接拒 —— 悄悄
	// 改成 4096 会让用户以为自己选的是 5K 宽，而截图永远是错的（前端按 VIEWPORT_UNSUPPORTED
	// 给用户选预设）。
	boardViewportMinW = 160
	boardViewportMaxW = 4096
	boardViewportMinH = 120
	boardViewportMaxH = 8192

	// boardDPRFullCapture / boardDPRViewportCapture dpr 缺省值（按 capture 分档）。
	//
	// 整页截图默认 1x：9 张 1440×4000 的 2x 解码就是数百 MB（§5.2 风险表）。首屏/live
	// 截图默认 2x：面积小、要 Retina 清晰度。用一个全局默认值做不到这件事 —— "整页"
	// 与"首屏"的成本差一个数量级。
	boardDPRFullCapture     = 1
	boardDPRViewportCapture = 2

	// boardFitResponsive / boardFit / boardFill 取景方式（§2.2）。
	boardFitResponsive = "responsive"
	boardFitFit        = "fit"
	boardFitFill       = "fill"
	// boardCaptureFull / boardCaptureViewport 取景范围（§2.2）。
	boardCaptureFull     = "full"
	boardCaptureViewport = "viewport"

	// ——— 变体组（BoardVariantGroup）的枚举与上限，计划 §2.3 / §2.6 ———
	boardAxisStyle      = "style"
	boardAxisBreakpoint = "breakpoint"
	boardAxisMatrix     = "matrix"

	boardLayoutRow    = "row"
	boardLayoutColumn = "column"
	boardLayoutMatrix = "matrix"
	boardLayoutFree   = "free"

	// boardMaxLabelRunes artifact.label 上限：变体名是给画布头部显示的一行字，不是正文。
	boardMaxLabelRunes = 80
	// boardMaxStyleRunes variant.style 上限（style 是自由字符串，不做枚举，但要有界）。
	boardMaxStyleRunes = 40
	// boardMaxGroupGap groups[].layout.gap 上限（CSS px）。
	boardMaxGroupGap = 200

	// ——— 板级评论（BoardComment）的上限，契约 §2.2 ———
	//
	// 上限都是"拒"而不是"截断"：截断会在保存时静默丢掉用户刚写的东西（而且丢的是
	// 正文尾巴，最难发现）。超限的写操作由前端在**提交之前**报错，模型层只是最后一道闸。
	//
	// boardMaxComments 一块板最多几条评论。为什么卡：comments 会跟着每一次保存重写整份
	// 文档，无上限等于把发布成本交给用户；200 条足够一次设计评审的批注量。
	boardMaxComments = 200
	// boardMaxCommentBodyRunes 正文上限（按 rune 计，前后 trim 后必须非空）。
	boardMaxCommentBodyRunes = 2000
	// boardMaxCommentAuthorRunes 作者名上限：一行字，不是正文。
	boardMaxCommentAuthorRunes = 80
	// boardMaxCommentIDLen 评论 id 长度上限（1..64）。
	boardMaxCommentIDLen = 64
	// boardMaxCommentCoord 钉点世界坐标的绝对值上限（1e7）。
	//
	// 有限数还不够：1e300 也是有限的，但乘上缩放后所有几何都会变成 Inf/NaN，
	// 画布直接白屏。1e7 远大于任何真实画板（1000 万 CSS px）。
	boardMaxCommentCoord = 1e7
)

// ErrBoardInvalid Board 文档不合法（形状 / schema / id / frame / 引用 / 体积）。
//
// 单独一个哨兵而不是复用 ErrWhiteboardInvalid：调用方要能把它翻成 BAD_REQUEST，
// 而不是按白板那条链路（可能带兼容降级）处理；错误串也要能带上是**哪一条**不合法
// （模型据此改 JSON）。
var ErrBoardInvalid = errors.New("board doc invalid")

// ErrBoardSchemaNewer 文档的 schema 比本进程支持的更新（例如客户端已经升到 4）。
//
// 刻意**不**包 ErrBoardInvalid：两者的修法不同 —— 这个只能升级客户端（bridge 回
// BOARD_SCHEMA_NEWER），那个改 JSON 就能重试（BAD_REQUEST / BOARD_INVALID）。混成一个
// 码会让用户/模型去修一件修不好的事，也会让"降级写回"悄悄发生（计划 §4.10 明确禁止）。
var ErrBoardSchemaNewer = errors.New("board schema newer")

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

// BoardViewportSpec artifact 节点"页面窗口"的取景规格（schema 2，计划 §2.2）。
//
// 与上面的 BoardViewport 是**两件事**：那个是画布的平移/缩放（x/y/k），这个是节点里那块
// 页面以多宽、多清晰、怎么取景渲染。名字刻意不同（Spec 后缀）：两者混用是 review 中最
// 容易漏的一处。
//
// 字段几乎都能缺省，缺省值由 BoardViewportFor 补齐：
//   - 整个 viewport 缺省 = 旧行为（等于 frame 尺寸）—— schema 1 板升级后视觉零变化；
//   - capture 缺省 full（画布上看整页效果），fit 缺省 responsive（看这个宽度的真排版）；
//   - dpr 缺省按 capture 分档：full → 1（整页面积大），viewport → 2（首屏要清晰）。
type BoardViewportSpec struct {
	// W/H 设计视口宽高（CSS px）：W ∈ [160,4096]、H ∈ [120,8192]，必须是整数。
	// capture=full 时 H 是**最小**高度（整页高度由页面自己的 scrollHeight 决定）。
	W float64 `json:"w"`
	H float64 `json:"h"`
	// DPR 截图/栅格密度：1|2|3。0 = 未填（按 capture 取缺省，见上；JSON 里 0 与缺省
	// 不可区分，这是 omitempty 的既定语义，不是"静默收敛"）。
	DPR int `json:"dpr,omitempty"`
	// Fit 取景方式：responsive（按 w 重排）| fit（整页等比缩进 frame）| fill（铺满并裁切）。
	Fit string `json:"fit,omitempty"`
	// Capture 取景范围：full（整页，**缺省**）| viewport（只截首屏，live/极端长页降级用）。
	Capture string `json:"capture,omitempty"`
	// ScrollY 视口截图的滚动位置（CSS px，≥ 0），缺省 0。
	ScrollY float64 `json:"scrollY,omitempty"`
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
// 为什么不用"缺省字段/多一个字段"表达 follow：schema 1 时代这条语义就定下来了
// （boardSchema 升到 2 是为了视口/变体组，不是为了它），bridge 的 DisallowUnknownFields
// 也没为它加字段 —— 旧字节原样能读。**反过来不成立**：没放宽 version 校验的旧构建读到 0
// 会按 BOARD_INVALID 拒绝整份文档（fail closed，不会悄悄改成 v1 或丢节点）。0 只在用户
// 显式选择"跟随最新"时才写进文档，所以这条单向兼容的代价是"老客户端打不开显式跟随最新
// 的板"，而不是"旧板被改写"。
type BoardArtifactRef struct {
	ArtifactID string `json:"artifactId"`
	Version    int    `json:"version"`
	Entry      string `json:"entry"`
	// Display 只是渲染提示：snapshot（默认）/ live / design。
	//
	// 刻意不校验取值：它是前端的显示策略（同一版可以用快照或 LiveView 呈现），
	// 库这一层拒绝它只会让"先放节点、后挑显示方式"的正常编辑序列在保存时失败。
	Display string `json:"display,omitempty"`
	// Viewport 页面窗口的取景规格（schema 2，计划 §2.2）。缺省 = 旧行为（等于 frame
	// 尺寸，dpr=1、fit=responsive、capture=full）：schema 1 板升级后视觉零变化。
	Viewport *BoardViewportSpec `json:"viewport,omitempty"`
	// Label 变体/节点标签（schema 2，≤ 80 字符）：画布头部那行"暖色 · 卡片流"。
	// 放在 artifact 引用上而不是节点上：变体的名字属于"这个产物在这个宽度/风格下的这一版"，
	// 节点被复制时它跟着引用一起走。
	Label string `json:"label,omitempty"`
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

	// Variant 组内坐标（schema 2，计划 §2.3）：{groupId, style?, breakpoint?}。
	//
	// 只有 artifact 节点能带，且必须与 groups 表**双向一致**：groupId 必须存在于
	// groups，节点 id 必须在该组的 members 里，坐标必须与组的 axis 匹配（§2.6
	// "坐标与轴不匹配即拒"）。缺省 = 未分组。
	Variant *BoardVariantRef `json:"variant,omitempty"`
}

// BoardVariantRef 一个节点在变体组里的坐标（schema 2，计划 §2.3）。
//
// 为什么坐标不冗余存标题：标题只在组上存一份（BoardVariantGroup.Title），节点重复存
// 会在改名时立刻分叉 —— 而分叉的两份都"看起来是对的"。
type BoardVariantRef struct {
	// GroupID 所属组的 id（必填，且必须同时出现在该组的 members 里）。
	GroupID string `json:"groupId"`
	// Style 风格坐标（axis=style|matrix）：自由字符串（warm/cool/editorial），
	// 刻意不做枚举 —— 风格词是自然语言，枚举一定不够用。
	Style string `json:"style,omitempty"`
	// Breakpoint 断点坐标（axis=breakpoint|matrix）：CSS px，必须是 > 0 的整数。
	// 0 = 未设（一维 style 组里不该出现，校验器按 axis 拒）。
	Breakpoint int `json:"breakpoint,omitempty"`
}

// BoardGroupLayout 变体组的排布方式（schema 2，计划 §2.3）。
//
// Mode 缺省 row；Gap ∈ [0,200]。free = 用户手动摆放，不自动重排。
type BoardGroupLayout struct {
	Mode string  `json:"mode,omitempty"`
	Gap  float64 `json:"gap,omitempty"`
}

// BoardVariantGroup 一个变体组（schema 2，计划 §2.6）：术语统一为 VariantGroup，
// wire 字段是 groups。
//
// 为什么是"分组"而不是"新产物类型"：每个变体有独立版本史与保留策略，分组只在板里，
// 不污染产物系统；淘汰 = 删节点，产物可留档（§2.6 表 C）。
//
// **二维矩阵是"一个组"，不是"三个组"**：axis=matrix 的组里每个成员同时带 style 与
// breakpoint，列 = breakpoint 升序、行 = style 首现序。
type BoardVariantGroup struct {
	ID string `json:"id"`
	// Title 组标题（"首页 · 风格"）。可缺省：刚建组时用户还没想好叫什么。
	Title string `json:"title,omitempty"`
	// Axis 决定一维/二维布局：style（缺省）| breakpoint | matrix。
	Axis string `json:"axis,omitempty"`
	// Layout 排布方式（缺省 {row,24}）。matrix 只允许与 axis=matrix 同时出现。
	Layout *BoardGroupLayout `json:"layout,omitempty"`
	// Base "从哪一版生成"（重新生成同款 / 对比基准）。组解散后随组删除，不承担撤销职责。
	Base *BoardArtifactRef `json:"base,omitempty"`
	// Members 成员节点 id（去重；每个都必须存在、必须带匹配 axis 的 variant，
	// 且一个节点最多出现在一个组里）。刚建组、还没落成员时允许为空。
	Members []string `json:"members"`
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

// BoardComment 一条板级评论（schema 3，契约 §2.2）。
//
// 评论是**文档内容**，不是 UI 临时态：它跟节点一样进撤销栈、跟着保存进版本库。钉点用
// 世界坐标（x/y）而不是"挂在节点上"—— 节点可以删、可以移动，评论指的是"这块画布的
// 这个位置"，所以 NodeID 只是**关联信息**（添加时恰好选中一个节点才记），不承担定位。
//
// 字段类型的选择都是为了让坏文档在**解码**这一步就炸：
//   - CreatedAt / ResolvedAt 是 int64：epoch ms 的整数，JSON 里写 1.5 会直接解码失败，
//     不必事后再判断"是不是整数"；
//   - ResolvedAt 是 *int64：nil = 未解决，这是评论唯一的"状态"字段（不另设 bool，
//     两份真值会漂移）。
type BoardComment struct {
	// ID 1..64 个 [A-Za-z0-9_-]，同一份文档内唯一（前端按它定位/删除）。
	ID string `json:"id"`
	// X/Y 钉点左上角的世界坐标（有限，|v| ≤ 1e7）。
	X float64 `json:"x"`
	Y float64 `json:"y"`
	// NodeID 可选锚点：添加时恰好选中 1 个节点就记下。节点被删后评论仍然有效
	// （钉点不动，也不做悬空引用校验 —— 那会让"删掉一个节点"变成"保存整块板被拒"）。
	NodeID string `json:"nodeId,omitempty"`
	// Body 正文 1..2000 字符（按 rune 计，前后 trim 后非空）。
	Body string `json:"body"`
	// Author 作者名 ≤ 80 字符；空串归一化为缺省（omitempty）。
	Author string `json:"author,omitempty"`
	// CreatedAt 创建时间（epoch ms 整数 > 0）。钉点编号按它升序，所以它必须存在且稳定。
	CreatedAt int64 `json:"createdAt"`
	// ResolvedAt 解决时间（epoch ms 整数 > 0）；缺省 = 未解决。
	ResolvedAt *int64 `json:"resolvedAt,omitempty"`
}

// BoardDoc 一份 board.json（读 schema 1 / 2 / 3，写 schema 3）。
//
// 必填只有 Schema 与 Nodes：title 可缺省（空白板先画再说），edges 可缺省（没有连线），
// viewport 可缺省（首次打开由前端 fit），groups 可缺省（没有变体组），comments 可缺省
// （没有评论）。必填项越少，"先建板、后填内容"的正常编辑序列越不会在保存时失败。
//
// 三个版本之间**只是新增可选字段**：schema 1 的形状是 schema 2 的子集、schema 2 是
// schema 3 的子集，所以解码一份旧文档进这个结构 = 内存里的升级（groups 为空、节点视口
// 缺省、comments 缺省），视觉语义零变化（见 BoardDocToCurrentSchema / BoardViewportFor）。
type BoardDoc struct {
	Schema int    `json:"schema"`
	Title  string `json:"title,omitempty"`
	// Subtitle 是旧白板场景的副标题（画布头部在渲染）。保留它而不是在导入时丢掉：
	// 同一份场景换一个文件名不该让用户已经写好的副标题消失。
	Subtitle string         `json:"subtitle,omitempty"`
	Viewport *BoardViewport `json:"viewport,omitempty"`
	Nodes    []BoardNode    `json:"nodes"`
	// Groups 变体组（schema 2）。nil 与空数组都合法，写盘时空数组按 omitempty 省掉 ——
	// 空 groups 没有语义，少一个字段就少一处兼容坑（计划 §2.10）。
	Groups []BoardVariantGroup `json:"groups,omitempty"`
	// Comments 板级评论（schema 3）。nil 与空数组都合法，写盘时空数组按 omitempty 省掉
	// （契约 §2.2「空数组在读写两侧归一化为缺省」）—— 否则"删掉最后一条评论"会留下一个
	// 空的 comments:[]，与"从来没有评论"变成两种形状。
	Comments []BoardComment `json:"comments,omitempty"`
	Edges    []BoardEdge    `json:"edges,omitempty"`
}

// ValidateBoardDoc 校验一份 board.json 的原始字节（计划 §3.2 / §2.3）。
//
// 入参是**磁盘上/即将写盘的原始字节**（不是解析后的结构）：这样"校验的字节"与
// "发布的字节"是同一份，中间没有一次序列化往返可以悄悄改掉用户的数字字面量。
//
// 规则（每条都有测试）：
//   - 顶层必须是 JSON 对象，且**只有一个值**（尾随数据 = 坏文件）；
//   - `schema` 必须存在且是 1 / 2 / 3（缺省不认：没有 schema 的 JSON 不是这个格式，猜一个
//     版本等于把前端将来加的字段当成脏数据）；比 3 新 → ErrBoardSchemaNewer（修法是升级
//     客户端，不是改 JSON）；
//   - `nodes` 必须是数组（空数组合法，即空白板）；
//   - 每个 node：`id` 非空且全表唯一、`kind` ∈ artifact/card/text/note/shape、
//     `frame` 四个数都有限且 w/h > 0；
//   - artifact 节点必须有 `artifact.{artifactId, version>=0, entry}`（悬空引用 =
//     画布上一块永远打不开的方块）；`artifact.viewport` 给了就必须在 §2.2 的范围内，
//     `artifact.label` ≤ 80 字符；
//   - `edges` 可选，给了就每条 `id` 非空且全表唯一、`from`/`to` 引用**已存在的 node id**
//     （悬空连线 = 拖动时找不到端点，前端只能画一条指向 (0,0) 的线）；
//   - `groups` 可选，给了就必须与节点侧的 `variant` 双向一致（§2.3 一致性规则 1-8）；
//   - `comments` 可选（schema 3 起），给了就每条 `id` 1..64 个 [A-Za-z0-9_-] 且全表唯一、
//     `x`/`y` 有限且 |v| ≤ 1e7、`body` 1..2000 字符、`author` ≤ 80、`createdAt` > 0、
//     `resolvedAt` 缺省或 > 0；最多 200 条（契约 §2.2）；
//   - 总字节 ≤ 4 MiB。
//
// **只读旧形状的字段**：schema 1 文档里出现任何 schema 2/3 字段（groups / artifact.viewport /
// artifact.label / variant / comments）一律按未知字段拒 —— 用 schema 1 的 v1 形状解码，
// DisallowUnknownFields 就会替我们拦住"老客户端写新字段"这种最难查的坏文档。schema 2
// 复用 BoardDoc 解码（多出的 comments 不再是未知字段），所以那一档单独探一次头部字段，
// 见 rejectLegacyComments。
//
// 刻意**不**校验坐标的具体范围、tone 枚举、shape 枚举、display 取值：它们只是渲染
// 参数，前端有缺省值，库这一层拒绝它们只会让"先加节点、后调样式"的正常编辑序列在
// 保存时失败。
//
// 未知字段一律拒绝（DisallowUnknownFields，fail closed）：静默丢掉不认识的字段会让
// "用户以为保存了、其实少了一半"，而那种文档只有在别人打开时才会露馅。
func ValidateBoardDoc(raw []byte) error {
	_, err := DecodeBoardDoc(raw)
	return err
}

// BoardDocSchema 这份字节的 schema 版本（1 / 2 / 3），只解顶层 schema。
//
// 给 bridge 的 board_get 用：回执要带 schemaUpgraded（读到的旧板要不要在前端内存里
// 升级），而"是不是旧板"只有这里知道。失败语义与 ValidateBoardDoc 一致
// （ErrBoardInvalid / ErrBoardSchemaNewer）。
func BoardDocSchema(raw []byte) (int, error) {
	trimmed, err := boardDocBody(raw)
	if err != nil {
		return 0, err
	}
	return boardDocSchemaOf(trimmed)
}

// DecodeBoardDoc 严格解码一份 board.json，返回**当前 schema（3）形状**的文档。
//
// schema 1 / 2 在内存里升级：Groups 为空、节点的 Viewport/Label/Variant 缺省、Comments
// 缺省，并且 `Schema` 归一成 BoardSchema。这是一次**无损**升级 —— 旧形状是新形状的子集
// （计划 §4.10"内容零变化"）。
//
// 与 ValidateBoardDoc 同源（同一个 decodeBoardDoc），所以"能解出来"与"校验通过"
// 永远等价：board_ops 用它一次拿文档，不必"先校验一遍、再 json.Unmarshal 一遍"。
func DecodeBoardDoc(raw []byte) (BoardDoc, error) {
	doc, _, err := decodeBoardDoc(raw)
	return doc, err
}

// BoardDocToCurrentSchema 校验后返回**写盘用**的字节：一份当前 schema（3）文档。
//
//   - 入参已经是当前版本：**原样返回**（不重编码）。保存一份没变的文档不该产生假 diff，
//     get 的原样字节承诺与这里是一对：读进来什么样、写回去还是什么样。
//   - 入参是 schema 1 / 2：按当前形状重编码（只有 schema 值变 3，字段内容不变）。
//     重编码是必须的：直接把旧字节写进新版本，"读旧写新"的承诺就失效了，而旧形状是
//     新形状的子集，升级不丢信息（计划 §2.10 统一写最新）。
//     ⚠️ 重编码前必须显式 `doc.Schema = BoardSchema`：decodeBoardDoc 返回的文档虽然已经
//     归一，但这一行是升级路径的**唯一语义**（曾经写成"只依赖 decode 归一"，schema 2
//     入参就带着 2 被重新编码出去，等于没升）。
//
// bridge 的 board_save 走它（prepareSave）：**编辑写入**是"统一写最新"的唯一落点。
// 导入/复制（board_create / board_duplicate）刻意保持调用方字节原样 —— 那是"把这份文件
// 放进来"，重编码会让用户拿到的文档与请求里那份不一致，出问题时无从对账。
func BoardDocToCurrentSchema(raw []byte) ([]byte, error) {
	doc, schema, err := decodeBoardDoc(raw)
	if err != nil {
		return nil, err
	}
	if schema == BoardSchema {
		return raw, nil
	}
	doc.Schema = BoardSchema
	out, merr := json.Marshal(doc)
	if merr != nil {
		return nil, fmt.Errorf("%w: 升级 schema %d 失败（序列化）: %v", ErrBoardInvalid, BoardSchema, merr)
	}
	// 出口再校验一次：升级是"重编码"，任何一步写错都必须在写盘之前炸，而不是发布一份
	// 打不开的文档。
	if verr := ValidateBoardDoc(out); verr != nil {
		return nil, fmt.Errorf("%w: 升级后的 schema %d 文档不合法: %v", ErrBoardInvalid, BoardSchema, verr)
	}
	return out, nil
}

// BoardDocToSchema2 旧名字（schema 2 时代的入口）。保留它只是为了让外部调用点不必
// 一次性全改 —— 语义已经变成"升级到当前 schema（3）"，新代码请用
// BoardDocToCurrentSchema。
//
// Deprecated: 用 BoardDocToCurrentSchema。
func BoardDocToSchema2(raw []byte) ([]byte, error) {
	return BoardDocToCurrentSchema(raw)
}

// decodeBoardDoc 校验 + 解码的**唯一实现**（ValidateBoardDoc / DecodeBoardDoc /
// BoardDocToCurrentSchema 三条入口共用）。
//
// 返回的文档已经归一成当前 schema 形状，第二个返回值是**源字节**的版本（决定要不要重编码）。
func decodeBoardDoc(raw []byte) (BoardDoc, int, error) {
	trimmed, err := boardDocBody(raw)
	if err != nil {
		return BoardDoc{}, 0, err
	}
	schema, err := boardDocSchemaOf(trimmed)
	if err != nil {
		return BoardDoc{}, 0, err
	}
	doc, err := decodeBoardDocShape(trimmed, schema)
	if err != nil {
		return BoardDoc{}, 0, err
	}
	if err := validateBoardDocShape(doc); err != nil {
		return BoardDoc{}, 0, err
	}
	return doc, schema, nil
}

// boardDocBody 体积/空白/对象判定（把"不是对象"与"不是 JSON"分成两句人话）。
func boardDocBody(raw []byte) ([]byte, error) {
	if len(raw) == 0 {
		return nil, fmt.Errorf("%w: board 为空", ErrBoardInvalid)
	}
	if len(raw) > boardMaxBytes {
		return nil, fmt.Errorf("%w: board %d 字节，超过上限 %d", ErrBoardInvalid, len(raw), boardMaxBytes)
	}
	// 先看首个非空白字节：只有这样才能把"不是对象"与"不是 JSON"分成两句人话
	// （否则 encoding/json 的类型错误会原样抛给用户），同时不必为了判别多解一遍。
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 {
		// 纯空白也是空文档：不能走到下面的 trimmed[0]（越界），也不该被当成"合法空板"。
		return nil, fmt.Errorf("%w: board 为空（只有空白字符）", ErrBoardInvalid)
	}
	if trimmed[0] != '{' {
		var probe any
		if err := json.Unmarshal(trimmed, &probe); err != nil {
			return nil, fmt.Errorf("%w: board 不是合法 JSON: %v", ErrBoardInvalid, err)
		}
		return nil, fmt.Errorf("%w: board 必须是 JSON 对象（收到 %s）", ErrBoardInvalid, jsonKindName(probe))
	}
	return trimmed, nil
}

// boardDocSchemaOf 只看顶层 schema（决定按哪一版形状严格解码）。
//
// 用 *int 而不是 json.Number：Number 会把字符串 "1" 也收下（它只校验"像不像数字"），
// 于是 schema:"1" 会被当成 1 悄悄放行。字符串 schema 必须是坏文档。
//
// 用 Decoder 而不是 json.Unmarshal：后者会把"第二个 JSON 值/尾随垃圾"报成
// "invalid character … after top-level value"，而调用方需要的是"尾随数据"这句人话
// （旧版本的行为，测试按它断言）。顺带在这里就把尾随数据拦住 —— 只解头部不等于可以
// 忽略"这份文件里不止一个 JSON 值"。
func boardDocSchemaOf(trimmed []byte) (int, error) {
	var head struct {
		Schema *int `json:"schema"`
	}
	dec := json.NewDecoder(bytes.NewReader(trimmed))
	if err := dec.Decode(&head); err != nil {
		return 0, fmt.Errorf("%w: board 结构不合法: %v", ErrBoardInvalid, err)
	}
	if err := boardDocTail(dec); err != nil {
		return 0, err
	}
	if head.Schema == nil {
		return 0, fmt.Errorf("%w: board.schema = 0，want %d / %d / %d（缺省也拒绝：没有 schema 的 JSON 不是这个格式）",
			ErrBoardInvalid, BoardSchemaLegacy, boardSchemaGroups, BoardSchema)
	}
	switch schema := *head.Schema; schema {
	case BoardSchemaLegacy, boardSchemaGroups, BoardSchema:
		return schema, nil
	case 0:
		return 0, fmt.Errorf("%w: board.schema = 0，want %d / %d / %d（缺省也拒绝：没有 schema 的 JSON 不是这个格式）",
			ErrBoardInvalid, BoardSchemaLegacy, boardSchemaGroups, BoardSchema)
	default:
		if schema > BoardSchema {
			// 比本进程新：**不猜、不降级**（计划 §4.10）。前端据此提示"这块板由更新版本
			// 创建，请更新"，而不是画半块板或把它写成当前版本。
			return 0, fmt.Errorf("%w: board.schema = %d 比本进程支持的 %d 新（这块板由更新版本创建：升级客户端，本进程不会降级读写）",
				ErrBoardSchemaNewer, schema, BoardSchema)
		}
		return 0, fmt.Errorf("%w: board.schema = %d，want %d / %d / %d",
			ErrBoardInvalid, schema, BoardSchemaLegacy, boardSchemaGroups, BoardSchema)
	}
}

// boardDocTail 第一个 JSON 值之后必须是 EOF。
//
// Decoder 只解第一个值：`{"schema":1,...}{"schema":1,...}` 会"成功"解出前一半，把后
// 一半当空气 —— 那种文件按第一个值发布，用户下次读到的是另一份内容。所以必须再 Decode
// 一次，且只能得到 io.EOF（第二个值是合法 JSON 时 Decode 返回 nil，不是 EOF —— 同样
// 算尾随数据）。
func boardDocTail(dec *json.Decoder) error {
	var extra json.RawMessage
	if err := dec.Decode(&extra); !errors.Is(err, io.EOF) {
		return fmt.Errorf("%w: board 有尾随数据（一个文件只能有一个 JSON 值）", ErrBoardInvalid)
	}
	return nil
}

// decodeBoardDocShape 按 schema 选形状严格解码，并把旧 schema 归一成当前结构。
//
// 三档各有各的闸：
//   - schema 1：v1 形状（DisallowUnknownFields 天然拒掉 comments / groups / viewport…）；
//   - schema 2：复用 BoardDoc，所以 comments 不再是"未知字段"——先探一次头部字段，
//     出现即拒（见 rejectLegacyComments）；
//   - schema 3：当前形状，全部字段都认。
func decodeBoardDocShape(trimmed []byte, schema int) (BoardDoc, error) {
	if schema == BoardSchemaLegacy {
		var v1 boardDocV1
		if err := decodeBoardStrict(trimmed, &v1); err != nil {
			return BoardDoc{}, schema1FieldError(err)
		}
		return v1.toDoc(), nil
	}
	if schema < BoardSchema {
		if err := rejectLegacyComments(trimmed, schema); err != nil {
			return BoardDoc{}, err
		}
	}
	var doc BoardDoc
	if err := decodeBoardStrict(trimmed, &doc); err != nil {
		return BoardDoc{}, err
	}
	// 内存归一：解码出来的 Schema 是**源字节**的版本，而下游（board_ops 的 marshal、
	// 前端 store）只认"当前版本"。不归一的话，一次 apply 会把 2 原样写回去。
	doc.Schema = BoardSchema
	if len(doc.Comments) == 0 {
		// 空数组归一化成缺省：`"comments":[]` 与"没有 comments"必须是同一份文档，
		// 否则"删掉最后一条评论"会留下一个空字段（契约 §2.2）。
		doc.Comments = nil
	}
	return doc, nil
}

// rejectLegacyComments schema < 3 的文档里出现 `comments` 键 → 坏文档。
//
// 为什么必须单独探一次：schema 2 与 schema 3 共用 BoardDoc 解码，`comments` 是**已知**
// 字段，DisallowUnknownFields 查不出来 —— 于是"老客户端/手写文档把 schema 3 字段塞进
// schema 2"会静默通过，而那正是最该被拦下的形态（它声明自己是 2，内容却是 3）。
//
// 判据是**键存在**，不是"值非空"：`"comments": []`、`"comments": null` 一样拒。空数组
// 尤其危险 —— 它看起来"什么都没写"，但一份 schema 2 文档根本不该有这个概念。
func rejectLegacyComments(trimmed []byte, schema int) error {
	var head map[string]json.RawMessage
	if err := json.Unmarshal(trimmed, &head); err != nil {
		// 形状错误交给下面的严格解码报（这里的错会被它重复一遍，没必要自己编一句）。
		return nil
	}
	if _, ok := head["comments"]; !ok {
		return nil
	}
	return fmt.Errorf("%w: board.schema = %d 的文档不能带 comments（schema %d 才有；要么删掉它，要么把 schema 写成 %d）",
		ErrBoardInvalid, schema, BoardSchema, BoardSchema)
}

// decodeBoardStrict 严格解码（未知字段即错）+ 尾随数据判定。
func decodeBoardStrict(trimmed []byte, v any) error {
	dec := json.NewDecoder(bytes.NewReader(trimmed))
	dec.DisallowUnknownFields()
	if err := dec.Decode(v); err != nil {
		return fmt.Errorf("%w: board 结构不合法: %v", ErrBoardInvalid, err)
	}
	return boardDocTail(dec)
}

// schema1FieldError 给 schema 1 文档里的未知字段补一句"为什么"。
//
// 只对 unknown field 加提示：那种情况 99% 是"新客户端把旧 schema 没有的字段写进了
// schema 1 文档"，而 encoding/json 只会说 unknown field "viewport" —— 不补这一句，用户会以为
// 是自己少写了个逗号。
func schema1FieldError(err error) error {
	if !strings.Contains(err.Error(), "unknown field") {
		return err
	}
	return fmt.Errorf("%w（schema 1 文档不能带更新的字段：groups / comments / artifact.viewport / artifact.label / variant；要么删掉它们，要么把 schema 写成 %d）",
		err, BoardSchema)
}

// boardDocV1 schema 1 的线上形状：除 schema 2/3 新增字段外与 BoardDoc 逐字段一致。
//
// 为什么不复用 BoardDoc + 事后检查"有没有用到新字段"：DisallowUnknownFields 是对
// **结构体字段表**判的，新字段在 BoardDoc 里存在就查不出来 —— `"viewport": null` 这种
// "写了但等于没写"的文档会静默通过，而它正是"老客户端写坏新文档"的形态。单独一份 v1
// 形状让 schema 1 文档里的任何新字段都变成 unknown field。
//
// 漂移方向是安全的：将来往 BoardNode / BoardDoc 加字段时，忘了往这里加 = 该字段自动
// 变成"新版本专属"，而不是被 schema 1 文档悄悄使用。
type boardDocV1 struct {
	Schema   int            `json:"schema"`
	Title    string         `json:"title,omitempty"`
	Subtitle string         `json:"subtitle,omitempty"`
	Viewport *BoardViewport `json:"viewport,omitempty"`
	Nodes    []boardNodeV1  `json:"nodes"`
	Edges    []BoardEdge    `json:"edges,omitempty"`
}

type boardNodeV1 struct {
	ID    string     `json:"id"`
	Kind  string     `json:"kind"`
	Frame BoardFrame `json:"frame"`

	Artifact *boardArtifactRefV1 `json:"artifact,omitempty"`

	Title  string `json:"title,omitempty"`
	Body   string `json:"body,omitempty"`
	Text   string `json:"text,omitempty"`
	Author string `json:"author,omitempty"`
	Label  string `json:"label,omitempty"`
	Tone   string `json:"tone,omitempty"`
	Shape  string `json:"shape,omitempty"`
}

type boardArtifactRefV1 struct {
	ArtifactID string `json:"artifactId"`
	Version    int    `json:"version"`
	Entry      string `json:"entry"`
	Display    string `json:"display,omitempty"`
}

// toDoc schema 1 → 当前 schema 形状（内存升级：Groups/Comments 为空、节点视口/标签/坐标缺省）。
func (d boardDocV1) toDoc() BoardDoc {
	out := BoardDoc{
		Schema:   BoardSchema,
		Title:    d.Title,
		Subtitle: d.Subtitle,
		Viewport: d.Viewport,
		Edges:    d.Edges,
	}
	if d.Nodes != nil {
		out.Nodes = make([]BoardNode, len(d.Nodes))
		for i, n := range d.Nodes {
			out.Nodes[i] = n.toNode()
		}
	}
	return out
}

func (n boardNodeV1) toNode() BoardNode {
	out := BoardNode{
		ID:     n.ID,
		Kind:   n.Kind,
		Frame:  n.Frame,
		Title:  n.Title,
		Body:   n.Body,
		Text:   n.Text,
		Author: n.Author,
		Label:  n.Label,
		Tone:   n.Tone,
		Shape:  n.Shape,
	}
	if n.Artifact != nil {
		out.Artifact = &BoardArtifactRef{
			ArtifactID: n.Artifact.ArtifactID,
			Version:    n.Artifact.Version,
			Entry:      n.Artifact.Entry,
			Display:    n.Artifact.Display,
		}
	}
	return out
}

// validateBoardDocShape 语义校验（与形状无关的那一半：schema 1/2/3 共用）。
//
// 分开放的理由：解码是"形状"，这里是"文档自洽"。旧 schema 升级出来的文档要过同一套
// 自洽检查 —— 否则旧板里能夹带"悬空成员"之类只在新版本里才有意义的坏数据。
func validateBoardDocShape(doc BoardDoc) error {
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
		// 变体坐标只属于 artifact 节点（TS 侧 ArtifactNode.variant）：元素节点带它 =
		// 一份说不清"这个坐标标的是哪个产物"的文档。
		if n.Variant != nil && n.Kind != "artifact" {
			return fmt.Errorf("%w: board.nodes[%d].variant 只能出现在 artifact 节点上（kind = %q）",
				ErrBoardInvalid, i, n.Kind)
		}
		switch n.Kind {
		case "artifact":
			if n.Artifact == nil {
				return fmt.Errorf("%w: board.nodes[%d] 是 artifact 节点但缺少 artifact 引用", ErrBoardInvalid, i)
			}
			if verr := checkBoardArtifactRef(fmt.Sprintf("board.nodes[%d].artifact", i), n.Artifact); verr != nil {
				return verr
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

	// comments（schema 3）：只依赖自身，放在 groups 之前。
	if err := validateBoardComments(doc.Comments); err != nil {
		return err
	}

	// groups 放在最后：它要同时看节点侧（variant）与组侧（members），两边都解析完才判得动。
	return validateBoardGroups(doc.Nodes, doc.Groups, ids)
}

// validateBoardComments 评论表的自洽（schema 3，契约 §2.2）。
//
// 只校验"这份文档说不说得清"，不校验业务偏好：NodeID 允许指向已删除的节点（评论记的是
// 画布上的一个位置，删掉卡片不该让整块板保存失败），正文只 trim 前后空白，不做长度
// 之外的改写（用户写的换行与缩进是他的排版）。
func validateBoardComments(comments []BoardComment) error {
	if len(comments) > boardMaxComments {
		return fmt.Errorf("%w: board.comments %d 条，超过上限 %d",
			ErrBoardInvalid, len(comments), boardMaxComments)
	}
	seen := make(map[string]bool, len(comments))
	for i, c := range comments {
		if !validBoardCommentID(c.ID) {
			return fmt.Errorf("%w: board.comments[%d].id = %q 不合法（1..%d 个 [A-Za-z0-9_-]）",
				ErrBoardInvalid, i, c.ID, boardMaxCommentIDLen)
		}
		if seen[c.ID] {
			return fmt.Errorf("%w: board.comments[%d].id %q 与前面的评论重复（id 是编辑定位的唯一键）",
				ErrBoardInvalid, i, c.ID)
		}
		seen[c.ID] = true
		if !finite(c.X) || !finite(c.Y) ||
			math.Abs(c.X) > boardMaxCommentCoord || math.Abs(c.Y) > boardMaxCommentCoord {
			return fmt.Errorf("%w: board.comments[%d] 的钉点坐标非法（x/y 必须有限且 |v| ≤ %g，收到 %v/%v）",
				ErrBoardInvalid, i, boardMaxCommentCoord, c.X, c.Y)
		}
		body := strings.TrimSpace(c.Body)
		if body == "" {
			return fmt.Errorf("%w: board.comments[%d].body 为空（评论必须有正文）", ErrBoardInvalid, i)
		}
		if n := len([]rune(body)); n > boardMaxCommentBodyRunes {
			return fmt.Errorf("%w: board.comments[%d].body %d 个字符，超过上限 %d",
				ErrBoardInvalid, i, n, boardMaxCommentBodyRunes)
		}
		if n := len([]rune(strings.TrimSpace(c.Author))); n > boardMaxCommentAuthorRunes {
			return fmt.Errorf("%w: board.comments[%d].author %d 个字符，超过上限 %d",
				ErrBoardInvalid, i, n, boardMaxCommentAuthorRunes)
		}
		if c.CreatedAt <= 0 {
			return fmt.Errorf("%w: board.comments[%d].createdAt = %d，必须是 > 0 的 epoch 毫秒",
				ErrBoardInvalid, i, c.CreatedAt)
		}
		if c.ResolvedAt != nil && *c.ResolvedAt <= 0 {
			return fmt.Errorf("%w: board.comments[%d].resolvedAt = %d，必须是 > 0 的 epoch 毫秒（未解决就省掉这个字段）",
				ErrBoardInvalid, i, *c.ResolvedAt)
		}
	}
	return nil
}

// validBoardCommentID 评论 id 的形状：1..64 个 [A-Za-z0-9_-]。
//
// 为什么不用"非空即可"：id 会进 DOM 的 data 属性与 e2e 选择器（`[data-comment-id="…"]`），
// 引号/空格/中文会让选择器直接失效；限制成这套字符集，前端拼选择器才是安全的。
func validBoardCommentID(id string) bool {
	if id == "" || len(id) > boardMaxCommentIDLen {
		return false
	}
	for _, r := range id {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9', r == '_', r == '-':
		default:
			return false
		}
	}
	return true
}

// checkBoardArtifactRef 引用本身的合法性（artifact 节点与 groups[].base 共用一份实现）。
//
// 共用是刻意的：base 与 artifact 是**同一种引用**（同结构体），两处规则各写一遍，
// 早晚会出现"节点拒了、组基准放行"的分叉，而那种文档只有打开对比模式才会出事。
func checkBoardArtifactRef(where string, ref *BoardArtifactRef) error {
	if strings.TrimSpace(ref.ArtifactID) == "" {
		return fmt.Errorf("%w: %s.artifactId 为空", ErrBoardInvalid, where)
	}
	if ref.Version < 0 {
		// 0 是合法的 follow latest（见 BoardArtifactRef 的注释）：负版本不是"更早的版本"，
		// 只可能是算错了/手写坏了。真值校验在 bridge 的读取侧（版本不存在 → VERSION_GONE）。
		return fmt.Errorf("%w: %s.version = %d，不能为负（0 = 跟随最新，>0 = 固定版本）",
			ErrBoardInvalid, where, ref.Version)
	}
	if strings.TrimSpace(ref.Entry) == "" {
		return fmt.Errorf("%w: %s.entry 为空", ErrBoardInvalid, where)
	}
	if verr := checkBoardViewportSpec(where+".viewport", ref.Viewport); verr != nil {
		return verr
	}
	if n := len([]rune(strings.TrimSpace(ref.Label))); n > boardMaxLabelRunes {
		return fmt.Errorf("%w: %s.label %d 个字符，超过上限 %d", ErrBoardInvalid, where, n, boardMaxLabelRunes)
	}
	return nil
}

// checkBoardViewportSpec 节点视口规格的范围与枚举（计划 §2.2）。nil = 缺省，合法。
//
// **不 clamp**：越界值一律拒，错误串带上字段名与区间（BOARD_INVALID；前端翻成
// VIEWPORT_UNSUPPORTED 提示换预设）。悄悄把 5000 改成 4096 会让"用户选 5K、截图 4K"
// 永远对不上账，而那种 bug 只在对比截图时才会被发现。
func checkBoardViewportSpec(where string, v *BoardViewportSpec) error {
	if v == nil {
		return nil
	}
	checkDim := func(name string, val float64, min, max int) error {
		if !finite(val) || math.Trunc(val) != val || val < float64(min) || val > float64(max) {
			return fmt.Errorf("%w: %s.%s = %v，必须是 %d..%d 的整数（超范围不支持，不会被收敛到边界）",
				ErrBoardInvalid, where, name, val, min, max)
		}
		return nil
	}
	if err := checkDim("w", v.W, boardViewportMinW, boardViewportMaxW); err != nil {
		return err
	}
	if err := checkDim("h", v.H, boardViewportMinH, boardViewportMaxH); err != nil {
		return err
	}
	if v.DPR != 0 && (v.DPR < 1 || v.DPR > 3) {
		return fmt.Errorf("%w: %s.dpr = %d，只支持 1|2|3（缺省：capture=full 用 %d，capture=viewport 用 %d）",
			ErrBoardInvalid, where, v.DPR, boardDPRFullCapture, boardDPRViewportCapture)
	}
	switch v.Fit {
	case "", boardFitResponsive, boardFitFit, boardFitFill:
	default:
		return fmt.Errorf("%w: %s.fit = %q 不认识（只支持 %s|%s|%s）",
			ErrBoardInvalid, where, v.Fit, boardFitResponsive, boardFitFit, boardFitFill)
	}
	switch v.Capture {
	case "", boardCaptureFull, boardCaptureViewport:
	default:
		return fmt.Errorf("%w: %s.capture = %q 不认识（只支持 %s|%s，缺省 %s）",
			ErrBoardInvalid, where, v.Capture, boardCaptureFull, boardCaptureViewport, boardCaptureFull)
	}
	if !finite(v.ScrollY) || v.ScrollY < 0 {
		return fmt.Errorf("%w: %s.scrollY = %v，必须是 ≥ 0 的有限数（CSS px）", ErrBoardInvalid, where, v.ScrollY)
	}
	return nil
}

// validateBoardGroups 变体组与节点 variant 的**双向一致性**（计划 §2.3 规则 1-8）。
//
// 每条规则都在拦一种"UI 上看起来只是没对齐、实际是坏文档"的形态：
//  1. members 里的 id 必须存在（缺成员 = 组里少一个，对比墙会少一列，没人能解释）；
//  2. 一个节点最多属于一个组（要二维矩阵用 axis=matrix 在**一个组内**表达）；
//  3. variant.groupId 指向不存在的组 = 幽灵分组（删组时漏改节点）；
//  4. 有 variant 却不在任何 members 里 = 幽灵变体（加节点时漏登记）；
//  5. 坐标必须与 axis 匹配（style 组不该有 breakpoint，matrix 组两个都要有）——
//     这类错在 UI 上表现为"节点对不齐"，越早拒越好；
//  6. layout.mode=matrix 只允许与 axis=matrix 同时出现。
func validateBoardGroups(nodes []BoardNode, groups []BoardVariantGroup, ids map[string]bool) error {
	// 组索引：groupID → 组序号；memberOf：nodeID → 组序号（用于规则 2/4）。
	byID := make(map[string]int, len(groups))
	memberOf := make(map[string]int, len(nodes))
	axes := make([]string, len(groups))

	for gi := range groups {
		g := &groups[gi]
		id := strings.TrimSpace(g.ID)
		if id == "" {
			return fmt.Errorf("%w: board.groups[%d].id 为空", ErrBoardInvalid, gi)
		}
		if _, dup := byID[id]; dup {
			return fmt.Errorf("%w: board.groups[%d].id %q 与前面的组重复（id 是节点 variant 的唯一指向）",
				ErrBoardInvalid, gi, id)
		}
		byID[id] = gi

		axis := strings.TrimSpace(g.Axis)
		if axis == "" {
			axis = boardAxisStyle // 缺省 style：一维风格组是 90% 的用法
		}
		switch axis {
		case boardAxisStyle, boardAxisBreakpoint, boardAxisMatrix:
		default:
			return fmt.Errorf("%w: board.groups[%d].axis = %q 不认识（只支持 %s|%s|%s，缺省 %s）",
				ErrBoardInvalid, gi, g.Axis, boardAxisStyle, boardAxisBreakpoint, boardAxisMatrix, boardAxisStyle)
		}
		axes[gi] = axis

		mode := boardLayoutRow
		gap := 0.0
		if g.Layout != nil {
			mode = strings.TrimSpace(g.Layout.Mode)
			if mode == "" {
				mode = boardLayoutRow
			}
			gap = g.Layout.Gap
		}
		switch mode {
		case boardLayoutRow, boardLayoutColumn, boardLayoutMatrix, boardLayoutFree:
		default:
			return fmt.Errorf("%w: board.groups[%d].layout.mode = %q 不认识（只支持 %s|%s|%s|%s，缺省 %s）",
				ErrBoardInvalid, gi, g.Layout.Mode, boardLayoutRow, boardLayoutColumn, boardLayoutMatrix, boardLayoutFree, boardLayoutRow)
		}
		if !finite(gap) || gap < 0 || gap > boardMaxGroupGap {
			return fmt.Errorf("%w: board.groups[%d].layout.gap = %v，必须是 0..%d 的数",
				ErrBoardInvalid, gi, gap, boardMaxGroupGap)
		}
		// 规则 6：matrix 只与 matrix 同时出现（两个方向都拒 —— 一个"axis=matrix 却按
		// row 排"的组，前端要么忽略 layout、要么排成一维，两种都是静默丢失语义）。
		if mode == boardLayoutMatrix && axis != boardAxisMatrix {
			return fmt.Errorf("%w: board.groups[%d].layout.mode = matrix 只允许与 axis = matrix 同时出现（axis = %q）",
				ErrBoardInvalid, gi, axis)
		}
		if axis == boardAxisMatrix && mode != boardLayoutMatrix {
			return fmt.Errorf("%w: board.groups[%d].axis = matrix 的组 layout.mode 必须是 matrix（收到 %q）",
				ErrBoardInvalid, gi, mode)
		}

		if g.Base != nil {
			if verr := checkBoardArtifactRef(fmt.Sprintf("board.groups[%d].base", gi), g.Base); verr != nil {
				return verr
			}
		}

		for mi, mid := range g.Members {
			if !ids[mid] {
				return fmt.Errorf("%w: board.groups[%d].members[%d] = %q 不是已存在的节点 id（悬空成员）",
					ErrBoardInvalid, gi, mi, mid)
			}
			if prev, dup := memberOf[mid]; dup {
				if prev == gi {
					return fmt.Errorf("%w: board.groups[%d].members 里 %q 重复（去重后每个成员只登记一次）",
						ErrBoardInvalid, gi, mid)
				}
				return fmt.Errorf("%w: 节点 %q 同时属于 board.groups[%d] 与 board.groups[%d]（一个节点最多属于一个变体组；二维矩阵用 axis=matrix 在一个组内表达）",
					ErrBoardInvalid, mid, prev, gi)
			}
			memberOf[mid] = gi
		}
	}

	// 节点侧：规则 3/4/5。
	for ni := range nodes {
		n := &nodes[ni]
		if n.Variant == nil {
			continue
		}
		gid := strings.TrimSpace(n.Variant.GroupID)
		if gid == "" {
			return fmt.Errorf("%w: board.nodes[%d].variant.groupId 为空（不属于任何组就别写 variant）", ErrBoardInvalid, ni)
		}
		gi, known := byID[gid]
		if !known {
			return fmt.Errorf("%w: board.nodes[%d].variant.groupId = %q 对应的组不存在（幽灵分组）",
				ErrBoardInvalid, ni, gid)
		}
		if m, listed := memberOf[n.ID]; !listed || m != gi {
			return fmt.Errorf("%w: board.nodes[%d].variant 声称属于 %q，但节点 id %q 不在该组的 members 里（幽灵变体）",
				ErrBoardInvalid, ni, gid, n.ID)
		}
		style := strings.TrimSpace(n.Variant.Style)
		if cnt := len([]rune(style)); cnt > boardMaxStyleRunes {
			return fmt.Errorf("%w: board.nodes[%d].variant.style %d 个字符，超过上限 %d",
				ErrBoardInvalid, ni, cnt, boardMaxStyleRunes)
		}
		bp := n.Variant.Breakpoint
		if bp < 0 {
			return fmt.Errorf("%w: board.nodes[%d].variant.breakpoint = %d，不能为负（0 = 未设）",
				ErrBoardInvalid, ni, bp)
		}
		switch axes[gi] {
		case boardAxisStyle:
			if style == "" {
				return fmt.Errorf("%w: board.nodes[%d].variant.style 为空，但组 %q 的 axis = style（坐标与轴不匹配）",
					ErrBoardInvalid, ni, gid)
			}
			if bp != 0 {
				return fmt.Errorf("%w: board.nodes[%d].variant.breakpoint = %d，但组 %q 的 axis = style（坐标与轴不匹配）",
					ErrBoardInvalid, ni, bp, gid)
			}
		case boardAxisBreakpoint:
			if bp <= 0 {
				return fmt.Errorf("%w: board.nodes[%d].variant.breakpoint = %d，但组 %q 的 axis = breakpoint（必须是 > 0 的整数）",
					ErrBoardInvalid, ni, bp, gid)
			}
			if style != "" {
				return fmt.Errorf("%w: board.nodes[%d].variant.style = %q，但组 %q 的 axis = breakpoint（坐标与轴不匹配）",
					ErrBoardInvalid, ni, style, gid)
			}
		case boardAxisMatrix:
			if style == "" || bp <= 0 {
				return fmt.Errorf("%w: board.nodes[%d].variant 缺少坐标，但组 %q 的 axis = matrix（style 与 > 0 的 breakpoint 都要有）",
					ErrBoardInvalid, ni, gid)
			}
		}
	}
	return nil
}

// BoardViewportFor 节点**生效**的视口规格：缺省字段按计划 §2.2 补齐。
//
// 缺省规则（Go 与 TS 两侧必须一致，两侧都要有测试）：
//   - 整个 viewport 缺省 = 旧行为：等于 frame 尺寸、dpr=1、fit=responsive、capture=full。
//     这是"schema 1 板升级后视觉零变化"的那一半（另一半是 Groups 为空）。
//   - capture 缺省 full：画布上展示的是整页效果；viewport 只用于 live/极端长页降级。
//   - fit 缺省 responsive：用户 90% 的意图是"看这个宽度的真排版"。
//   - dpr 缺省按 capture 分档：full → 1（整页面积大，9 张 2x 解码就是数百 MB），
//     viewport → 2（面积小、要 Retina 清晰度）。
//
// 注意：这里只做**缺省**，不做 clamp —— 越界值在 ValidateBoardDoc 就被拒了，走到这里
// 的 v 一定是合法的（或来自调用方按契约构造的文档）。
func BoardViewportFor(v *BoardViewportSpec, frame BoardFrame) BoardViewportSpec {
	out := BoardViewportSpec{
		W:       frame.W,
		H:       frame.H,
		Fit:     boardFitResponsive,
		Capture: boardCaptureFull,
	}
	if v == nil {
		out.DPR = boardDPRFullCapture
		return out
	}
	out.W, out.H, out.ScrollY = v.W, v.H, v.ScrollY
	if v.Fit != "" {
		out.Fit = v.Fit
	}
	if v.Capture != "" {
		out.Capture = v.Capture
	}
	switch {
	case v.DPR != 0:
		out.DPR = v.DPR
	case out.Capture == boardCaptureViewport:
		out.DPR = boardDPRViewportCapture
	default:
		out.DPR = boardDPRFullCapture
	}
	return out
}

// finite 排除 NaN / ±Inf。
//
// JSON 本身写不出 NaN（字面量不是合法 JSON），但 BoardDoc 也可以由 Go 侧构造
// （bridge 拼文档、测试、将来的 ops 应用）：NaN 的 frame 一旦进版本库，前端量出的
// 矩形是 NaN，整块画布会塌成空白，而比较运算全都返回 false，没人能定位到那一个节点。
func finite(n float64) bool { return !math.IsNaN(n) && !math.IsInf(n, 0) }
