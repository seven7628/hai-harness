# P2-C / P2-D 产品与契约（2026-11-24，主会话拍板）

> 状态（2026-11-24）：已按本契约落地并合并 main（C `120ec46` / D `3113df3`）。
> 下面的「并行边界」保留为实施记录；实际合并顺序 C → D。

> 目的：P2-C（生成意图）与 P2-D（评论）并行开发。两条链路都必须按本文的契约实现，
> 不许各自发明形状。改动前先读 `docs/DESIGN_WORKBENCH_IMPLEMENTATION_PLAN_2026-11-21.md`
> 的 P2 段（§1916–1943）与相关源码。

## 0. 并行边界（硬约束）

| | P2-C `p2-generate` | P2-D `p2-comments` |
|---|---|---|
| 入口 | `components/board/BoardAsk.tsx`、`lib/boardAsk.ts`（只加生成 prompt） | 画布工具条 / `BoardCanvas.tsx` / 新 `BoardComments.tsx` |
| 文档 | **不改** `board.json` schema、不改 `lib/board.ts` 的 schema 常量、不改 Go | `board.json` 升 schema 3 + Go `artifacts/board.go` |
| 状态 | 生成意图是**临时态**，不落盘 | 评论是**文档内容**，落盘 |
| e2e | 新建 `e2e/native/canvas_generate_e2e.cjs` + `test:board-generate` | 新建 `e2e/native/canvas_comments_e2e.cjs` + `test:board-comments` |
| 禁止 | 不要改评论/`comments` 相关代码 | 不要改 Ask/生成意图相关代码 |

共享文件（`useBoardStore.ts`、`board.css`、`i18n.ts`、`BoardCanvas.tsx`、`BoardPage.tsx`、
`package.json`）双方都会改：**只加不改**（不要重排既有代码、不要改既有键/类/测试），
新增前缀分别是 `bd.gen.*` / `.board-gen-*` / `data-board-gen-*` 与
`bd.cm.*` / `.board-cm-*` / `data-board-comment-*`。`package.json` 只加自己的 script，
**不要动** `test:creator-mode` 那条长链（合并后由主会话统一接入）。

两条分支都从 `main` `d80e18e` 开出。只本地 commit，不 push；不碰主工作树；不提交
`.artifacts/`、`dist/`、`dist-electron/`、`desktop/app/scripts/free-stale-stack.mjs`。
文档在 `docs/`（被 gitignore），提交时 `git add -f`。

## 1. P2-C 生成意图

### 1.1 一句话

在 BoardAsk 里点「生成 N 个风格」→ 画布上出现 N 个**临时占位格**（`generating`）→
Agent 每发布一个新版本（`artifact_published`）→ 占位格逐个变成真实 ArtifactNode 并落盘 →
全部到齐后自动成为一个 `axis=style` 变体组；取消/超时只清临时态，绝不留下半截占位。

### 1.2 产品契约

- **只从 BoardAsk 发起**，且必须恰好选中 1 个 `artifact` 节点作为**源**。没有源时按钮
  disabled，`title` 说明「先选中一个产物卡片」。多选/选中元素节点同样禁用。
- 入口是 BoardAsk 输入条上的一个紧凑控件：`生成 2 个 / 3 个 / 4 个风格`。默认 3（文案
  就叫「生成 3 个风格」）。用户输入框里的文字作为风格 brief（可空）。
- 点击后：
  1. 输入框清空，进入生成态（`agentBusy` 已有机制照用）；
  2. 画布上源节点右侧 24px 起排 N 个占位格，尺寸与源 frame 相同（`w/h` 原样），
     **世界坐标**、随平移缩放；带 `data-board-gen-slot`、`data-index`、`data-state`；
  3. 发送一条**生成专用 prompt**（见 1.3），走现有 `submitInstruction` 管线。
- 占位格是**覆盖层**，不是 BoardNode：不进 `board.json`、不进撤销栈、不参与框选/吸附/
  连线/导出。它们只是"正在生成"的视觉承诺。
- `artifact_published(artifactId, version)` 且满足以下全部条件才落位：
  - 有活跃生成意图；
  - `artifactId === intent.artifactId`（源节点引用的产物）；
  - `version > intent.baseVersion` 且该版本尚未被这次意图消费；
  - 还没到 N 个。
  每来一个匹配版本：把下一个占位格替换为真实 ArtifactNode，`artifact.version = version`
  （pin，不 follow latest），`id = gen_<intentId>_<index>`，`artifact` 的
  `entry/display/viewport` 复制源节点，`label`/`variant.style` = `风格 <index+1>`；
  `frame` = 该占位格 frame。**立即落盘**（用户关应用不丢结果）。
- 一次意图的所有落位只占**一条撤销历史**：第一个节点用正常 commit，后续落位沿用同一个
  history 入口（不新增 `past`），保证 Cmd+Z 一次回到生成前。实现方式由子智能体在
  `commitBoard` 旁加内部参数，**不要**改公开 action 的语义。
- 全部 N 个到齐：把落位节点组为一个 `axis=style` 组（`layout.mode=row`，gap 24，
  `base` = 第一个），然后 `fitGroupInView` 把整组放进视口；清空意图/占位。若 Agent
  只发布了 1 个：也落位、不建组、fit 该节点；若 0 个：给 `bd.gen.none` 提示（不静默）。
- 「取消生成」按钮：清空剩余占位与意图；已经落位的真实节点**保留**（它们是已发布结果），
  若 ≥2 个且尚未建组则顺手建组。取消后迟到的 `artifact_published` 不再落位。
- 硬超时 90s（与 Ask 同口径）或 Ask 结束（`clearAgentBusy`）时收尾：已落位的保留并建组，
  未落位的占位清除，提示 `bd.gen.partial`（写了 `{done}/{total}`）。收尾必须**幂等**。
- 生成期间用户手动改板（拖拽/删除/撤销）不阻断生成，但若源节点被删除 → 取消生成并
  提示 `bd.gen.sourceGone`；不得把节点落在一块已关闭/已切换的板上（校验 boardId）。

### 1.3 Prompt 契约

新增纯函数 `buildGenerationPrompt(...)`（放 `lib/boardAsk.ts` 或新 `lib/boardGenerate.ts`，
不 import React/DOM/store）：

- 保留现有 Board Ask prompt 的全部上下文（board id、节点清单、选区、产物元数据）；
- 追加一段**生成模式**硬指令：
  - 「基于 `<artifactId>` v`<version>` 生成 `<N>` 个不同风格变体」；
  - 「每个风格向**同一个 artifactId** 发布一个新版本；不要新建产物」；
  - 「按风格 1..N 的顺序发布」；
  - 「**不要**调用 `board_propose` / `board_apply` 添加节点：宿主会按发布顺序自动落位」；
  - 风格 brief 原文（空则「风格 1..N 由你决定，但必须彼此明显不同」）；
  - 目标视口/入口/当前 frame 尺寸（模型据此保持页面宽度，别生成 404 宽）。
- 原有普通 Ask prompt 一个字不改（回归：`test:board-ask` 现有断言全绿）。

### 1.4 状态与 API（建议，命名可微调但语义固定）

```ts
// lib/boardGenerate.ts（纯模型，可 Node 测）
export interface GenerationSlot { index: number; x: number; y: number; w: number; h: number; label: string }
export interface GenerationIntent {
  id: string; boardId: string; sourceNodeId: string; artifactId: string; baseVersion: number
  entry: string; display?: string; viewport?: ArtifactViewport
  count: number; slots: GenerationSlot[]; landed: { index: number; version: number; nodeId: string }[]
  startedAt: number
}
export function planGenerationSlots(source: {x,y,w,h}, count: number, gap?: number): GenerationSlot[]
export function nextSlot(intent: GenerationIntent, version: number): { slot: GenerationSlot; index: number } | null
export function buildGeneratedNode(intent, slot, version): ArtifactNode
```

Store 新增（临时态，不落盘）：`generation: GenerationIntent | null`、
`startGeneration(input)`, `cancelGeneration()`, `finishGeneration(reason)`；
`artifact_published` 的现有 handler 先调 `consumeGenerationPublish(artifactId, version)`。
UI 只在 `data-board-gen-slot` 上读 `useBoardStore(s => s.generation)`。

### 1.5 测试与验收

- `scripts/test-board-generate.mjs`：纯模型（槽位排列/下一个槽/节点构造/schema 常量不写死）
  + store（起跑/落位/一条历史/建组/取消/超时/源删除/关板）；进 `test:board-generate`。
- `test:board-ask` 回归全绿（普通 prompt 不变）。
- `e2e/native/canvas_generate_e2e.cjs`（Electron 原生，假 Provider）：
  1. seed 一块板 + 一个真产物；
  2. 选中源节点 → 点「生成 3 个风格」→ 断言 3 个占位格、prompt 含生成模式关键字、
     普通 Ask 的 `board_propose` 段仍在但不要求它加节点；
  3. 用 `window` 的 bridge command 连续 `artifact_publish` 同一 artifact 的 3 个新版本
     （或让假 Provider 走工具调用，二选一，但必须真发布）；
  4. 断言 3 个占位变 3 个 `data-board-node-id`、`data-activity=generating` 在落位后消失、
     board.json 里有 3 个新节点（pin 到 v2/v3/v4）、一个 style 组、Cmd+Z 一次回到 0 个；
  5. 取消路径：再起一次 → 取消 → 占位消失、磁盘版本不因取消而增加。
- 跑 `npx tsc --noEmit`、`npx tsc -p tsconfig.electron.json --noEmit`、`npx vite build`、
  `npm run build:electron`、`go build -o desktop/app/dist/hai-bridge ./desktop/bridge`、
  自己的 e2e、`test:board-store` / `test:variant-group` 回归、`npm run test:css`。

## 2. P2-D 评论 / 批注（schema 3）

### 2.1 一句话

板级评论数组 + 画布钉点 + 解决态；评论是**文档内容**，升 `board.json` schema 3；
读 1/2/3，写 3；旧板打开不改内容、保存才升 3；旧客户端读到 3 必须 `BOARD_SCHEMA_NEWER`。

### 2.2 数据契约

```ts
export interface BoardComment {
  id: string          // 1..64，[A-Za-z0-9_-]，同一份文档内唯一
  x: number; y: number // 世界坐标（钉点左上角），有限数，|v| ≤ 1e7
  nodeId?: string     // 可选锚点：添加时恰好选中 1 个节点就记下；节点删了评论仍在（钉点不动）
  body: string        // 1..2000 字符（按 rune 计，前后 trim 后非空）
  author?: string     // ≤ 80 字符，空串归一化为缺省
  createdAt: number   // epoch ms 整数 > 0
  resolvedAt?: number // epoch ms 整数 > 0；缺省 = 未解决
}
```

- `BoardDoc.comments?: BoardComment[]`，空数组在读写两侧归一化为缺省（往返稳定）。
- 上限：200 条/板；超限 add 返回失败（不截断、不丢旧评论）。
- schema 规则：
  - schema 1/2 **不许**出现 `comments`（出现即 `BOARD_INVALID`，fail closed）；
  - schema 3 允许缺省/空/非空；
  - 写盘永远 3；读 1/2 时缺省 comments；读到 4+ → `BOARD_SCHEMA_NEWER`（前端
    `boardFromWire` 返回 null，bridge 给 code）。
- Go `artifacts/board.go`：`BoardSchema = 3`，`BoardSchemaLegacy = 1`，
  读 1/2/3；`ValidateBoardDoc` 同一套限制；`BoardDocToSchema2` 改为
  `BoardDocToCurrentSchema`（保留旧名 alias 以免大范围改测试也可以，但 bridge 的
  `prepareSave` 必须写 3）；schema 1/2 → 3 升级只加数字，不动内容。
- TS `lib/board.ts`：`BOARD_SCHEMA = 3`、`BOARD_READABLE_SCHEMAS = [1,2,3]`、
  `boardFromWire` 解析 comments、`boardToWire` 输出、`emptyBoard` 仍不带空 comments。

### 2.3 产品契约

- 画布工具条新增「评论」开关（`data-board-comment-mode`），快捷键 `c`（输入框聚焦时
  不触发），`Esc` 退出；进入后光标为十字，点击空白处在该世界坐标打开**新建评论**气泡。
- 新建气泡：多行输入 + `Cmd/Ctrl+Enter` 保存、`Esc` 取消；空正文不创建。若当前恰好
  选中 1 个节点，评论带 `nodeId` 锚点（仅作关联信息，钉点位置不跟随节点移动）。
- 钉点：世界坐标覆盖层，圆形编号徽标（按 `createdAt` 升序编号），`data-board-comment-pin`
  + `data-comment-id` + `data-resolved`；点击打开评论卡（正文、作者、时间、解决/重开/删除）。
  已解决钉点默认隐藏，面板有「显示已解决」开关；隐藏时不影响评论数据。
- 评论面板：`data-board-comments-panel`，列出未解决/已解决；点条目 → 选中评论并把视口
  居中到钉点；支持解决/重开/删除；关闭面板不等于退出评论模式。删除给二次确认（原生
  `confirm` 或面板内两步按钮，禁止无确认删）。
- 所有写操作（新增/改正文/解决/重开/删除）各一次 `commitBoard`（一条撤销 + 一次保存）。
- 评论模式与拖动/框选互斥：评论模式下点击画布不启动框选/平移；按住空格或中键仍可平移；
  节点仍可点选（点节点不新建评论，只有点空白才新建）。
- 键盘可达：钉点是 `button`，Tab 可聚焦，Enter 打开；面板条目同理；`aria-label` 带编号
  与正文摘要；解决态 `aria-pressed` 或文案明确。

### 2.4 Store / UI 形状（建议）

Store：`commentsMode: boolean`, `commentDraft: {x,y,nodeId?} | null`,
`activeCommentId: string | null`, `showResolvedComments: boolean`（三个 UI 态不落盘）；
actions：`setCommentsMode`, `openCommentDraft`, `closeCommentDraft`, `addComment`,
`updateComment`, `resolveComment`, `reopenComment`, `removeComment`, `setActiveComment`,
`setShowResolvedComments`。全部复用 `commitBoard`。

组件：`components/board/BoardComments.tsx`（钉点层 + 面板 + 新建气泡，可分文件但入口一个），
`boardComments.css`；`BoardCanvas.tsx` 只在 world 层插一个 `<BoardComments />`，并让画布
pointerdown 在评论模式/点钉点时早退；`BoardPage.tsx` 工具条加一个按钮。

i18n：`bd.cm.*` zh/en 各一套（工具名、空态、占位、保存/取消、解决/重开/删除确认、
显示已解决、作者、时间、上限提示、schema 升级提示）。两侧 key 必须齐平。

### 2.5 测试与验收

- `scripts/test-board-comments.mjs`：TS 纯模型（解析/序列化/schema 1/2 拒绝 comments/
  空数组归一化/上限/非法 id/坐标/时间/正文）+ store（增删改解决重开、一条历史、保存）；
  进 `test:board-comments`。
- Go：`artifacts/board_test.go` 增补 schema 3 读写/校验/升级/上限；`go test ./artifacts`；
  bridge 测试若有 schema 2 字面量一并更新（`desktop/bridge/board_commands_test.go`）。
- 前端 `test:board` / `test:board-store` / `test:board-create` / `test:board-ops` 回归。
- `e2e/native/canvas_comments_e2e.cjs`（Electron 原生）：
  1. seed 一块 schema 2 板 → 打开 → 工具条进评论模式 → 点空白 → 输入 → 保存；
  2. 钉点出现、面板 1 条、board.json schema=3 且有 comments；
  3. 解决 → 钉点按默认隐藏、面板已解决 1 条；关板重开 → 仍是已解决；
  4. 重开 → 删评论（确认）→ comments 空数组被省略；再保存 → schema 仍是 3；
  5. 旧 schema 2 板打开不崩、不改写；第一次保存后变 3。
- 跑 `npx tsc --noEmit`、`npx tsc -p tsconfig.electron.json --noEmit`、`npx vite build`、
  `npm run build:electron`、`go build -o desktop/app/dist/hai-bridge ./desktop/bridge`、
  `go test ./artifacts`、自己的 e2e、`npm run test:css`。

## 3. 合并顺序与冲突

主会话按 **C → D** 合并（`--no-ff`），每次合并前备份用户未提交的 `i18n.ts` /
`useAppStore.ts` 并 `git stash`，合并后 `git stash pop`。两条分支的提交按语义拆分
（模型/纯测、store、UI、e2e、文档各一条或两条），不要一个巨型 commit。
