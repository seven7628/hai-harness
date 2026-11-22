# Design Workbench · 产品与技术术语规范（canonical）

> 状态：**方向冻结草案（2026-11-21）**。后续实现、Review、任务拆分、UI 文案、API 命名都以本文为准。
> 本文取代之前「白板是独立 artifact 类型」「Design 是预览页里的一个按钮」的表述。
> 旧文档 `WHITEBOARD_EDITOR_PLAN_2026-11-21.md` 只作为 Slice 1 实现记录，不再作为产品模型依据。

---

## 1. 一句话定义

**Design 是一套完整的设计工作台产品：**

> **Workbench** 是工作台页面；**Whiteboard** 是用户看到的无限画布；**Board** 是版本化的画布文档；**Artifact** 是画布上的内容对象；**Design Mode** 是 Artifact 的元素级编辑能力；**Ask Agent** 是面向统一选区的自然语言操作层。

不是四个功能，而是：

```
Design（产品）
└─ Design Workbench（工作台页面）
   ├─ Whiteboard（无限画布 surface）
   │  └─ Board（版本化文档：节点 + 元素 + 视口）
   │     ├─ ArtifactNode（引用一个 Artifact 的某一版）
   │     └─ BoardElement（卡片/文字/便签/形状/箭头）
   ├─ Artifacts Library（内容库：把 Artifact 放上 Board）
   ├─ Design Mode（HTML/SVG Artifact 的元素级编辑）
   └─ Ask Agent（读 Board + Selection，产出 EditOp）
```

---

## 2. 术语表（canonical）

| 术语 | 英文 / 代码名 | 定义 | 不是什么 |
|---|---|---|---|
| **Design** | `Design` | 产品名。包含工作台、画布、Artifact 编辑、Ask Agent | 不是「设计模式按钮」 |
| **Design Workbench** | `Workbench` | 用户打开的一个完整工作台页面：左侧对话 + 右侧 Whiteboard | 不是管理页，也不是单个预览标签 |
| **Whiteboard** | `Whiteboard` | 用户可见的无限画布 surface；负责视口、工具、交互 | 不是文档模型，不是 artifact 类型 |
| **Board** | `Board` / `BoardDoc` | 版本化的画布文档：`board.json`，包含节点、元素、连线、视口 | 不是「白板」这个 UI，也不是 HTML 页面 |
| **BoardVersion** | `BoardVersion` | Board 的一次不可变快照 | 不是 ArtifactVersion 的别名 |
| **BoardNode** | `BoardNode` | Board 上的一个节点，分 ArtifactNode 与 BoardElement | 不是任意 DOM 元素 |
| **ArtifactNode** | `ArtifactNode` | Board 上对某个 `Artifact` 某一版的引用 + 画框（frame） | 不是 Artifact 本身；不复制内容字节 |
| **BoardElement** | `BoardElement` | Board 原生元素：card / text / note / shape / arrow | 不是 Artifact，也不是 HTML 元素 |
| **Artifact** | `Artifact` | 版本化的内容对象：HTML / design / react / pdf / 图片等 | 不是 Board；不是画布节点 |
| **ArtifactVersion** | `ArtifactVersion` | Artifact 的一次不可变版本（内容寻址） | 不是 BoardVersion |
| **Entry** | `entry` | Artifact 版本的入口文件（工作区相对） | 不是 Board 的入口 |
| **Frame** | `frame` | ArtifactNode 在 Board 世界坐标里的矩形 `{x,y,w,h}` | 不是 DOM rect |
| **Snapshot** | `Snapshot` | Artifact 某版在某个尺寸下的渲染图，缓存 | 不是真相源，不是 Artifact 内容 |
| **LiveView** | `LiveView` | 真实 `WebContentsView` 里的 Artifact 页面 | 不是 Board 的渲染方式 |
| **Design Mode** | `DesignMode` | 对 HTML/SVG Artifact 的元素级选择/编辑能力 | 不是 Whiteboard 本身 |
| **Selection** | `SelectionRef` | 统一选区：BoardNode / Artifact / HTML 元素 / BoardElement | 不是 DOM selection，也不是单个 id |
| **EditOp** | `EditOp` | 统一编辑意图：board / element / design 三类 op | 不是直接 DOM 操作，也不是直接写文件 |
| **EditAdapter** | `EditAdapter` | 把 EditOp 落到具体能力（board store / whiteboard ops / design_apply） | 不是第二套业务逻辑 |
| **Ask Agent** | `AskAgent` | 读 Board + Selection + Artifact 元数据，产出 EditOp 的自然语言入口 | 不是「解析一段 JSON 的输入框」 |
| **Viewport** | `CanvasViewport` | Whiteboard 的 `{x,y,k}`：平移 + 缩放 | 不是 Board 数据，不持久化为内容真相 |
| **Variant** | `BoardVariant` / `ArtifactVariant` | Board 的布局变体 / Artifact 的设计变体 | 不是「版本号」的同义词 |
| **Workspace** | `workspace` | 用户打开的项目目录；Artifact 版本库按 workspace 隔离 | 不是 Board |

### 2.1 禁止/废弃的说法

以下说法以后不再使用，避免产品与代码继续分叉：

- ❌「白板是一种 artifact 类型」
  ✅ Board 是版本化文档；Whiteboard 是它的 surface。
- ❌「画布」单独使用（既指 Board 又指 viewport）
  ✅ 说 **Board**（文档）或 **CanvasViewport**（视口）。
- ❌「Design 就是设计模式」
  ✅ Design 是产品；Design Mode 是 HTML/SVG Artifact 的元素级编辑能力。
- ❌「Artifacts 就是管理页」
  ✅ Artifacts Library 是内容库；Artifact 是内容对象。
- ❌「多版本同屏 = 多开 WebContentsView」
  ✅ 多版本同屏 = 同一 Whiteboard 上多个 ArtifactNode/Snapshot；LiveView 同一时刻只保留一个。
- ❌「Ask Agent = 让模型回一段 JSON」
  ✅ Ask Agent 读统一上下文，产出 EditOp；JSON/工具调用只是传输形式。

---

## 3. 产品分层

```
┌──────────────────────────────────────────────────────────────┐
│ L0 产品层：Design                                            │
│    Workbench / Artifacts Library / Ask Agent                 │
├──────────────────────────────────────────────────────────────┤
│ L1 文档层：Board                                             │
│    board.json：nodes + elements + edges + viewport           │
│    版本：BoardVersion（不可变）                               │
├──────────────────────────────────────────────────────────────┤
│ L2 内容层：Artifact / ArtifactVersion                        │
│    HTML / design / react / pdf / image；内容寻址版本库        │
├──────────────────────────────────────────────────────────────┤
│ L3 交互层：Whiteboard / CanvasViewport / Selection / Tools    │
│    pan / zoom / select / drag / edit / connect / annotate     │
├──────────────────────────────────────────────────────────────┤
│ L4 能力层：Snapshot / LiveView / DesignMode / BoardOps        │
│    渲染、预览、元素级编辑、Board 变更                          │
├──────────────────────────────────────────────────────────────┤
│ L5 动作层：EditOp / EditAdapter / Ask Agent                   │
│    统一意图 → 适配到具体能力 → 版本化落盘                      │
└──────────────────────────────────────────────────────────────┘
```

依赖方向：**L0 → L1 → L2 → L3/L4 → L5**。
下层不能反向依赖上层；Agent 不能直接操作 DOM/文件，只能产出 EditOp。

---

## 4. 数据模型

### 4.1 BoardDoc

```ts
export type Frame = { x: number; y: number; w: number; h: number }
export type Tone = 'neutral' | 'blue' | 'green' | 'orange' | 'red' | 'violet'

export interface BoardDoc {
  schema: 1
  id: string
  title: string
  /** 画布视口；属于 Board 的“上次位置”，不是内容真相。 */
  viewport?: { x: number; y: number; k: number }
  nodes: BoardNode[]
  edges: BoardEdge[]
}

export type BoardNode = ArtifactNode | BoardElement

export interface ArtifactNode {
  id: string
  kind: 'artifact'
  artifactId: string
  /** 默认钉住具体版本；旧 Board 必须可复现。 */
  version: number
  entry: string
  frame: { x: number; y: number; w: number; h: number }
  /** 展示方式：snapshot 默认；live 仅当前聚焦节点；design 进入 Design Mode。 */
  display: 'snapshot' | 'live' | 'design'
  locked?: boolean
  z?: number
}

export type BoardElement =
  | { id: string; kind: 'card'; frame: Frame; title: string; body?: string; tone?: Tone }
  | { id: string; kind: 'text'; frame: Frame; text: string; size?: number; weight?: number }
  | { id: string; kind: 'note'; frame: Frame; text: string; author?: string; tone?: Tone }
  | { id: string; kind: 'shape'; frame: Frame; shape: 'rect' | 'ellipse'; label?: string; tone?: Tone }

export interface BoardEdge {
  id: string
  from: string // BoardNode id
  to: string   // BoardNode id
  label?: string
  dashed?: boolean
}
```

### 4.2 版本关系

```
BoardVersion
├─ board: BoardDoc
└─ artifactRefs: [{artifactId, version, entry}]
   ↑ 只记录引用；不复制 Artifact 字节

ArtifactVersion
├─ files: map<rel, hash>
└─ entry
```

- BoardVersion 是 Board 的不可变快照；
- ArtifactVersion 是内容的不可变快照；
- 打开旧 BoardVersion 时，ArtifactNode 指向当时钉住的 ArtifactVersion；
- Artifact 被 GC 时，Board 里的引用要显示「已回收」，不能静默换版。

### 4.3 所有权（source of truth）

| 数据 | 唯一真相源 | 不是 |
|---|---|---|
| Artifact 内容 | ArtifactVersion 的 files/blobs | 不是 Board 里的快照 |
| Board 布局/批注 | BoardDoc / BoardVersion | 不是 Artifact 文件 |
| 节点引用 | ArtifactNode `{artifactId, version, entry}` | 不是复制一份 HTML |
| 快照 | Snapshot 缓存 | 不是内容真相 |
| 视口 | BoardDoc.viewport + 运行时 | 不是内容数据 |
| 选区 | 运行时 SelectionRef | 不持久化进 Board（除非显式保存 selection） |

---

## 5. 统一选区（SelectionRef）

```ts
export type SelectionRef =
  | { kind: 'board_node'; boardId: string; nodeId: string }
  | { kind: 'artifact'; boardId: string; nodeId: string; artifactId: string; version: number; entry: string }
  | { kind: 'html_element'; boardId: string; nodeId: string; artifactId: string; version: number; selector: string; nid?: string }
  | { kind: 'board_element'; boardId: string; elementId: string }
```

规则：

1. 选区**必须**带 `boardId`；跨 Board 不共享。
2. 涉及 Artifact 的选区必须带 `artifactId + version + entry`；没有版本的选区是无效的。
3. HTML 元素选区带 `selector`（以及可用时的 `nid`）；BoardElement 选区带 `elementId`。
4. Ask Agent 只接收 `SelectionRef[]` + Board 摘要 + 必要的 Artifact 元数据，不接收任意 DOM/文件路径。
5. Design Mode 的 chip、Whiteboard 的选中框、Artifacts Library 的多选，最终都归一成 `SelectionRef`。

---

## 6. 统一编辑模型（EditOp）

```ts
export type EditOp =
  | BoardOp
  | BoardElementOp
  | DesignOp

export type BoardOp =
  | { op: 'add_artifact_node'; node: ArtifactNode }
  | { op: 'move_node'; nodeId: string; frame: Partial<Frame> }
  | { op: 'remove_node'; nodeId: string }
  | { op: 'connect'; from: string; to: string; label?: string }
  | { op: 'disconnect'; edgeId: string }
  | { op: 'set_board_title'; title: string }

export type BoardElementOp =
  | { op: 'add_element'; element: BoardElement }
  | { op: 'update_element'; id: string; patch: Partial<BoardElement> }
  | { op: 'remove_element'; id: string }
```

`DesignOp` 继续沿用现有 `artifact_cmd_design_apply` 的结构化 op（setText/setStyle/...）。

### 6.1 EditAdapter

```
EditOp
 ├─ BoardOp        → BoardStore.applyOps()
 ├─ BoardElementOp → BoardStore.applyOps()（同一份 scene 逻辑）
 └─ DesignOp       → artifact_cmd_design_apply（HTML/SVG 元素级）
```

**硬约束：**

- UI 手势与 Agent 必须走同一个 `applyOps` 入口；
- 任何写路径都必须经过 adapter，不能 UI 直接改 DOM、Agent 直接写文件；
- 每个 op 必须可校验、可记录历史、可回滚；
- 一次用户动作 = 一次事务（拖动合并成一条历史）。

---

## 7. Ask Agent

### 7.1 输入

```ts
interface AskContext {
  board: BoardDoc
  selection: SelectionRef[]
  artifacts: Array<{ artifactId: string; version: number; entry: string; type: string }>
  instruction: string
}
```

### 7.2 输出

- 统一 `EditOp[]`；
- 或明确「需要用户确认」的提案；
- 不允许直接返回 HTML/JS/文件内容让前端执行。

### 7.3 执行

```
Ask Agent → EditOp[] → 校验 → 预览（可选）→ applyOps → BoardVersion / ArtifactVersion
```

### 7.4 与当前 Slice 1 的区别

- 当前：Whiteboard Ask 只读 scene，返回 JSON ops，或让 Agent write_file + publish；
- 目标：Ask 读 Board + Selection + Artifact 元数据，产出 EditOp，由 adapter 统一落盘；
- JSON/工具调用只是传输形式，不是产品契约。

---

## 8. 版本与变体

### 8.1 Version

- **BoardVersion**：Board 的布局/节点/元素/连线快照；
- **ArtifactVersion**：内容快照；
- 两者独立版本化，通过 ArtifactNode 的 `{artifactId, version}` 关联。

### 8.2 Variant

- **BoardVariant**：同一 Board 的不同布局/叙事版本（如 “方案 A / 方案 B”）；
- **ArtifactVariant**：同一 Artifact 的不同设计实现（如 default/compact/dark）；
- 不要把 Variant 和 Version 混用：Version 是历史，Variant 是并行方案。

### 8.3 多版本同屏

- 同一 Whiteboard 上可以并排/叠加多个 ArtifactNode，分别指向不同 ArtifactVersion；
- 每个节点用 Snapshot 渲染；当前聚焦节点才升级为 LiveView；
- 不允许用多个 WebContentsView 平铺来“模拟”多版本同屏。

---

## 9. UI 结构

```
Design Workbench
├─ 左：Chat / Agent（现有左栏）
└─ 右：Whiteboard（右栏最大化）
   ├─ Topbar：Board 标题 / 版本 / 分享 / 关闭
   ├─ Canvas：Board 世界层
   │  ├─ ArtifactNode（Snapshot 卡片；双击进 Design/Live）
   │  └─ BoardElement（卡片/文字/便签/形状/箭头）
   ├─ Bottom Toolbar：选择/手/文字/卡片/便签/形状/箭头/评论/Ask Agent
   └─ Zoom / Minimap
```

- Whiteboard 是 **一个 surface**，不是多个 tab；
- Artifacts Library 是内容来源，不是 Whiteboard 本身；
- Design Mode 是选中 ArtifactNode 后的编辑能力，不是独立页面；
- 旧的 Artifact 预览标签保留为“打开 LiveView”的兼容入口，但不再是主工作台。

---

## 10. 当前实现映射（Slice 1/2）

| 当前实现 | 对应目标概念 | 差距 |
|---|---|---|
| `TypeWhiteboard` + `whiteboard.json` | BoardDoc 的早期形态 | 目前是独立 artifact 类型，不是 Workbench 的 Board |
| `WhiteboardScene` elements | BoardElement | 只有原生元素，没有 ArtifactNode |
| `useWhiteboardStore` | BoardStore（部分） | 只有 scene/selection/viewport，没有 Artifact 引用/版本 |
| `WhiteboardAsk` | Ask Agent（早期） | 只读 scene，不读 Artifact/Board 版本 |
| `openArtifactTab` whiteboard 分支 | 打开 Board 的兼容入口 | 只对 `type=whiteboard` 生效 |
| `ArtifactDesign` / Inspector | Design Mode | 只对 HTML/SVG Artifact 生效，未接入 Board |
| `artifact_cmd_whiteboard_get/save` | Board get/save 的早期命令 | 命名和模型需要迁移到 Board |

**结论：** Slice 1/2 是 Whiteboard/Board 内核的原型，不是最终产品模型。保留其画布、元素、ops、Agent 循环；新增 Board 容器层，把 ArtifactNode 放进去。

---

## 11. 迁移路线（避免大爆炸）

### Phase 0：术语冻结（本文）

- 所有新代码/文档/任务/Review 用本文术语；
- 不再新增 `TypeWhiteboard` 之外的“白板类型”；
- 不再把 Artifact 预览叫“画布”。

### Phase 1：Board 文档层

- 新增 `BoardDoc` / `BoardVersion` / `BoardStore`；
- `board.json` 取代 `whiteboard.json` 作为 canonical Board 文件；
- 现有 `whiteboard.json` 可导入为 BoardDoc.elements（兼容读取）；
- 新增 `artifact_node` 只读快照节点。

### Phase 2：ArtifactNode + Snapshot

- Artifacts Library 支持“添加到 Board”；
- 节点用 Snapshot 渲染；双击打开 LiveView/Design Mode；
- 节点拖动/缩放/删除/连线；
- 版本钉住 + 已回收占位。

### Phase 3：统一 Selection + Design Mode 接入

- SelectionRef 统一；
- 选中 ArtifactNode → Design Mode 编辑 HTML/SVG；
- 选中 BoardElement → 白板属性/编辑；
- chip/工具条/Ask 共用 SelectionRef。

### Phase 4：Ask Agent 统一

- AskContext = Board + Selection + Artifact 元数据；
- Agent 产出 EditOp；
- BoardOp / BoardElementOp / DesignOp 统一 adapter；
- 取消“解析自然语言 JSON”作为唯一闭环。

### Phase 5：版本/变体

- BoardVersion 时间线；
- BoardVariant / ArtifactVariant；
- 多版本同屏 / 并排 / overlay diff。

---

## 12. 不变量（Review checklist）

任何实现/PR 必须满足：

1. **Board 不复制 Artifact 字节**：ArtifactNode 只存 `{artifactId, version, entry}`。
2. **Artifact 不存 Board 布局**：位置/连线/批注只在 BoardDoc。
3. **Selection 必带 Board + 版本**：跨 Board/跨版本不共享。
4. **所有写操作走 EditOp + adapter**：UI 和 Agent 同一入口。
5. **Snapshot 是缓存**：失效由 ArtifactVersion 决定；不能当真相源。
6. **LiveView 单例**：同一时刻只允许一个聚焦 LiveView；Board 不依赖多 WebContentsView。
7. **版本不可变**：BoardVersion/ArtifactVersion 一旦发布不原地改。
8. **Agent 不直接执行 DOM/文件操作**：只产出 EditOp 或提案。
9. **旧版本可复现**：BoardVersion 指向的 ArtifactVersion 必须可回看；被 GC 要显示“已回收”。
10. **命名一致**：Board/Whiteboard/Artifact/Design Mode 不混用（见 §2）。

---

## 13. 代码/API 命名规范

### 13.1 代码

| 概念 | 推荐命名 | 禁止 |
|---|---|---|
| 画布文档 | `BoardDoc`, `BoardStore`, `BoardVersion` | `WhiteboardDoc`（产品 surface 才叫 Whiteboard） |
| 画布视口 | `CanvasViewport` | `BoardViewport`（容易和文档混） |
| Artifact 节点 | `ArtifactNode` | `ArtifactCard`（card 是 BoardElement） |
| 原生元素 | `BoardElement` | `WhiteboardElement`（旧名可兼容，新代码用 BoardElement） |
| 选区 | `SelectionRef` | `Selection`（太泛） |
| 编辑意图 | `EditOp` | `WhiteboardOp`（旧名仅兼容） |
| 适配器 | `EditAdapter` | `EditHandler`（太泛） |
| 产品页面 | `DesignWorkbench` | `WhiteboardPage`（旧名仅兼容） |

### 13.2 API / 命令

命名分层：

```
# 产品/文档 canonical 名称
board_cmd_get
board_cmd_save
board_cmd_apply
board_cmd_versions

# Phase 1/2 实现名（Board 作为 type=board 的 artifact，复用同一 dispatch）
artifact_cmd_board_get
artifact_cmd_board_save
artifact_cmd_board_apply

# 既有能力
artifact_cmd_preview
artifact_cmd_design_apply
artifact_cmd_snapshot
```

迁移期兼容：

- Phase 1/2 用 `artifact_cmd_board_*` 落地；Phase 3 再提供 `board_cmd_*` alias，文档/Agent 工具优先 canonical 名。
- `artifact_cmd_whiteboard_get/save` 保留为 legacy alias，内部转 Board/兼容读取；
- `whiteboard.json` 读取兼容，写入逐步改为 `board.json`。

### 13.3 UI 文案

- 产品名：**Design**（或「设计工作台」）
- 画布 surface：**Whiteboard / 白板**
- 文档：**Board**（用户可见可叫「白板文档」）
- 内容：**Artifact / 产物**
- 编辑能力：**Design Mode / 设计模式**
- 自然语言：**Ask Agent**

---

## 14. 明确不做（当前阶段）

- 不做多人实时协作；
- 不做自由画笔/贝塞尔（先做卡片/文字/便签/形状/箭头）；
- 不做多个 LiveView 平铺；
- 不做 WebGL/WebGPU 自绘；
- 不做移动端 Workbench；
- 不在 Board 里复制 Artifact 字节；
- 不让 Agent 直接写 DOM 或直接改文件（必须 EditOp）。

---

## 15. 下一步

1. 用本文术语重写/收口 `WHITEBOARD_EDITOR_PLAN` 的模型部分（只保留 Slice 1 实现记录）。
2. Review 子智能体的 P0/P1 按本文 §12 不变量归类；不满足不变量的直接修。
3. 先落 **Phase 1：BoardDoc + board.json + ArtifactNode 只读快照**，再继续 Ask Agent。
4. 任务板 `docs/artifacts-tasks.html` 增加 “Design Workbench / Board” 泳道，不再以 “Whiteboard Slice” 作为最终产品名。
---

## 16. Design Mode 与 Board 的融合（关键）

### 16.1 结论

**Design Mode 不是和白板并列的另一个页面，而是 ArtifactNode 的“编辑镜头”。**

```
Board（空间层：摆放、连线、批注、多 Artifact）
 └─ ArtifactNode（引用 artifactId + version）
      │ 选中节点 →「设计」
      ▼
   FocusView（单个 LiveView）
      └─ Design Mode（HTML/SVG 元素级选择 + 属性面板 + design_apply）
```

- **Board** 负责“多个 Artifact 怎么摆、怎么讲”；
- **Design Mode** 负责“一个 Artifact 内部长什么样”；
- 两者不是竞争关系，而是**外层容器 / 内层编辑**。

### 16.2 当前实现的差距

当前代码里：

```
产物标签（WebTab）
  ├─ 预览：WebContentsView
  └─ 设计按钮 → ArtifactDesignPanel → artifact_cmd_design_apply
```

Design 是 **tab 级**能力，绑定 `srcPath`；白板是另一个右栏页面，绑定 `WhiteboardScene`。两者没有共享的节点身份。

目标：

```
Board
  └─ ArtifactNode(id, artifactId, version, entry, frame)
       ├─ 双击 / 设计 → FocusView（同一个 WebContentsView 能力）
       └─ Design Mode → SelectionRef(html_element, nodeId, artifactId, version, selector/nid)
```

`srcPath` 仍然可以存在，但它只是 FocusView 的运行时句柄；**产品身份是 ArtifactNode**，不是标签。

### 16.3 交互流程

1. 用户在 Board 上选中一个 ArtifactNode；
2. 工具条出现上下文动作：`打开` / `设计` / `Ask Agent` / `固定版本`；
3. 点「设计」：
   - 如果节点是 HTML/SVG：打开该节点钉住版本的 FocusView，进入 Design Mode；
   - 如果节点是 PDF/图片/React：不进入 Design Mode，显示不可编辑原因；
   - 如果节点是 BoardElement：不进入 Design Mode，走 BoardElement 属性编辑。
4. Design Mode 中选中 DOM 元素：
   - `SelectionRef = {kind:'html_element', boardId, nodeId, artifactId, version, selector, nid?}`；
   - 属性面板/右键/Ask Agent 都读同一个 SelectionRef。
5. 应用修改：
   - `DesignOp` → `artifact_cmd_design_apply` → 新 ArtifactVersion；
   - ArtifactNode 的 `version` 更新（默认钉新版本；可选“跟随最新”）；
   - Snapshot 失效重取；BoardVersion 记录新的引用。
6. 退出 Design Mode → 回到 Board；节点显示新快照，其他节点不变。

### 16.4 截图里的「设计」按钮怎么处理

当前截图：

```
产物-v2 标签
  html v2  [设计]
```

目标中保留这个按钮的**能力**，但改变它的归属：

- 它不再是“某个预览标签的全局按钮”；
- 它是“当前选中 ArtifactNode 的上下文动作”；
- 当 Board 上没有选中节点时，不显示/置灰；
- 当从旧 Artifact 标签直接打开时，等价于“只选中这个节点”的 FocusView，仍可进入 Design Mode（兼容入口）。

也就是说：**按钮不删，能力下沉到节点。**

### 16.5 Board 编辑 vs Design 编辑的边界

| 操作 | 归属 | 例子 |
|---|---|---|
| 移动/缩放 ArtifactNode | Board | 把首页画框拖到左边 |
| 连线/批注/便签 | Board | 在两个页面之间加箭头，写“这里要改” |
| 改页面内标题/颜色/字号 | Design Mode | 选中 h1 → setText/setStyle |
| 改 BoardElement 文案 | Board | 双击便签改字 |
| Ask Agent 改页面 | Design Mode adapter | “把主标题改短” → DesignOp |
| Ask Agent 改布局 | Board adapter | “把三个页面排成一行” → BoardOp |

**判断规则：**

- 改的是 **Artifact 内部内容** → DesignOp；
- 改的是 **Board 上的位置/关系/批注** → BoardOp/BoardElementOp；
- 不确定时，Ask Agent 先产出提案，由用户确认目标层级。

### 16.6 FocusView 的约束

- 同一时刻只允许一个 FocusView（一个 `WebContentsView`）；
- FocusView 覆盖在 Board 的聚焦节点区域，或全屏覆盖 Board；
- 退出 FocusView 后回到 Board，不销毁 Board 状态；
- Board 上其他节点继续用 Snapshot，不因为 FocusView 而升级为 LiveView；
- 原生视图不能被 CSS transform，所以 **FocusView 不做画布内自由缩放**；需要看整体时退出 FocusView 回 Board。

### 16.7 Ask Agent 的层级选择

```ts
type AskTarget =
  | { layer: 'board'; boardId: string }
  | { layer: 'artifact_node'; nodeId: string }
  | { layer: 'html_element'; nodeId: string; selector: string; nid?: string }
  | { layer: 'board_element'; elementId: string }
```

- 用户在 Board 空白处 Ask → `layer:'board'`；
- 选中 ArtifactNode Ask → `layer:'artifact_node'`；
- 在 Design Mode 选中 h1 Ask → `layer:'html_element'`；
- 选中便签 Ask → `layer:'board_element'`。

Agent 输出对应层的 EditOp；adapter 决定落 BoardStore 还是 design_apply。

### 16.8 一句话记忆

> **Whiteboard 是桌子，Board 是桌上的纸，Artifact 是纸上的页面，Design Mode 是放大镜和笔，Ask Agent 是你说“帮我改这里”。**
