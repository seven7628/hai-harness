> **2026-11-21 术语冻结**：最终产品模型以 `docs/DESIGN_WORKBENCH_SPEC_2026-11-21.md` 为准。
> 本文只保留「可编辑白板 Slice 1/2」的实现记录，不再作为最终产品模型依据。
> 关键修正：Board 是版本化文档；Whiteboard 是画布 surface；Artifact 是内容对象；Design 是产品能力，不是单个按钮。

# 可编辑白板（Whiteboard）Slice 1 规格

> 方向修订（2026-11-21）：用户提供两张 Claude 白板参考图后拍板 —— 不做「快照式只读画布」，做**元素级可编辑白板**。
> 之前 `DESIGN_CANVAS_VARIANTS_PLAN_2026-11-21.md` 的坐标/相机/手势数学仍然有效；交互与数据模型以本文为准。
> 目标不是「多板总览」，而是「一块白板 + 左侧对话 + 底部悬浮工具条 + Ask Agent」。

## 1. 参考图拆解

两张图的共同结构：

```
┌───────────────┬──────────────────────────────────────────────┐
│ 左侧对话       │ 白板页面                                     │
│ · 用户消息     │  标题 / 副标题                               │
│ · Used artifacts│  卡片、文字、箭头、便签、分组框              │
│ · Agent 回复   │                                              │
│ · Reply 输入   │                                              │
│               │        ┌──────────────────────────────┐      │
│               │        │ 底部悬浮工具条 + Ask Agent    │      │
│               │        └──────────────────────────────┘      │
│               │                                    42% 缩放  │
└───────────────┴──────────────────────────────────────────────┘
```

关键不是「画布能平移」，而是：

1. **元素是结构化的**：卡片有标题/正文/色调，箭头连接元素，便签有文本。
2. **元素可选中、可拖动、可改文案/颜色/尺寸**。
3. **画布可平移/缩放**，元素跟着世界坐标走。
4. **底部工具条是操作入口**：选择、手、文字、卡片、便签、形状、连接线、评论、更多。
5. **Ask Agent 读取当前选中元素 + 白板上下文**，把自然语言变成白板操作。
6. **白板是一份可保存/可回看的文档**（版本、分享）。

## 2. 数据模型

```ts
export type WhiteboardTone = 'neutral' | 'blue' | 'green' | 'orange' | 'red' | 'violet'

export interface WhiteboardBase {
  id: string
  x: number
  y: number
  w: number
  h: number
  tone?: WhiteboardTone
  locked?: boolean
}

export interface WhiteboardCard extends WhiteboardBase {
  type: 'card'
  title: string
  body?: string
  radius?: number
}

export interface WhiteboardText extends WhiteboardBase {
  type: 'text'
  text: string
  size?: number       // 14 / 18 / 28 / 40
  weight?: number
  align?: 'left' | 'center'
}

export interface WhiteboardNote extends WhiteboardBase {
  type: 'note'
  text: string
  author?: string
}

export interface WhiteboardShape extends WhiteboardBase {
  type: 'shape'
  shape: 'rect' | 'ellipse'
  fill?: WhiteboardTone
  stroke?: boolean
  label?: string
}

export interface WhiteboardArrow {
  id: string
  type: 'arrow'
  from: string          // element id
  to: string
  label?: string
  dashed?: boolean
}

export type WhiteboardElement =
  | WhiteboardCard | WhiteboardText | WhiteboardNote | WhiteboardShape

export interface WhiteboardScene {
  schema: 1
  title: string
  subtitle?: string
  elements: WhiteboardElement[]
  arrows: WhiteboardArrow[]
  viewport?: { x: number; y: number; k: number }
}
```

为什么箭头单独存 `from/to` 而不是自由折线：第一版要保证「拖动卡片时箭头跟着走」，连接关系是元素 id，不是坐标。自由画笔/贝塞尔留二期。

## 3. 操作模型（Agent 与 UI 共用）

```ts
export type WhiteboardOp =
  | { op: 'add'; element: WhiteboardElement }
  | { op: 'update'; id: string; patch: Partial<WhiteboardElement> }
  | { op: 'remove'; id: string }
  | { op: 'connect'; from: string; to: string; label?: string }
  | { op: 'disconnect'; id: string }
  | { op: 'set_title'; title: string; subtitle?: string }
```

所有 UI 手势最终都收敛成 `applyOps(ops)`：

- 拖动 = `update` 多次（提交时合并成一条历史）；
- 改文案 = `update {title/body/text}`；
- 改色 = `update {tone}`；
- 删除 = `remove` + 关联箭头清理；
- 连线 = `connect`。

这样 Ask Agent 只要产出同一套 ops，就能复用 UI 的校验、历史、持久化。

## 4. UI 结构

```
WhiteboardPage
├─ .wb-topbar          标题、Used artifact、分享、关闭
├─ .wb-viewport        网格背景；pan/zoom
│  └─ .wb-world
│     ├─ <svg class="wb-arrows">   箭头层（世界坐标）
│     ├─ <WhiteboardElement> × N
│     └─ .wb-selection            选中框 + 四角 resize
├─ .wb-toolbar        底部悬浮：选择/手/文字/卡片/便签/形状/连线/评论/更多 + Ask Agent
├─ .wb-zoom           右下角缩放百分比
└─ .wb-ask            点 Ask Agent 后浮出的输入条
```

### 4.1 顶部

- 左：白板标题（可双击改）、`Only you` 状态。
- 右：`+`（新增卡片）、适配、分享（复制 JSON）、关闭。
- 关闭回到右栏标签页；不销毁场景（store 保留）。

### 4.2 底部工具条

与参考图一致的顺序与分组：

| 组 | 工具 | 行为 |
|---|---|---|
| 选择 | 光标 | 单击选中；Shift 多选；空白拖动框选（二期） |
| 画布 | 手 | 拖动平移；空格临时切换 |
| 内容 | 文字 | 点画布创建文本，立即进入编辑 |
| 内容 | 卡片 | 点画布创建卡片（标题 + 正文） |
| 内容 | 便签 | 点画布创建黄色/中性便签 |
| 内容 | 形状 | 矩形/椭圆，带色调 |
| 连接 | 箭头 | 点源元素 → 点目标元素，创建连接 |
| 注释 | 评论 | 在点击位置创建 note（作者 = 当前用户） |
| 更多 | … | 删除、复制、置顶/置底、锁定（二期） |
| 主操作 | Ask Agent | 打开输入条；带选区上下文 |

工具条固定在视口底部居中，不随世界缩放；按钮 32×32，圆角 8，当前工具高亮。

### 4.3 选中

- 选中框：2px `--accent-border`，四角 8px 方块手柄。
- 多选：每个元素细框，整体包围盒（二期做整体拖动）。
- 选中后顶部出现浮动属性条（颜色、字号、删除、复制），或复用底部工具条右侧。
- 双击卡片/文本/便签 → `contentEditable`/textarea 就地编辑；Esc 取消，Cmd/Ctrl+Enter 提交。
- 拖动：`pointerdown` 记录起点，`pointermove` 更新元素 x/y（RAF），`pointerup` 合并成一条历史。
- 键盘：Delete/Backspace 删除；Cmd/Ctrl+D 复制；方向键 1px（Shift 10px）；Esc 取消选择。

### 4.4 平移/缩放

复用 `canvasViewport.ts` 的数学：

- 滚轮：默认平移；`Ctrl/Cmd+滚轮` 以指针为锚缩放。
- 手工具/空格+拖动/中键拖动：平移。
- 缩放档位：10/25/50/75/100/150/200/300/400%。
- 右下角显示百分比，点击可 100%/适配。
- 网格背景固定于屏幕（不随世界缩放），或按世界坐标画细线；第一版用屏幕点阵，避免缩放时网格过密。

### 4.5 箭头

- SVG 层在世界坐标中绘制，`marker-end` 箭头。
- 起点/终点取元素矩形边缘最近点，不取中心；拖动元素时实时重算。
- 选中箭头可改标签/虚线/删除（二期）。
- 箭头层 `pointer-events: none`；点击箭头命中用透明粗线（`stroke-width: 16`）覆盖。

## 5. Ask Agent

### 5.1 交互

- 底部 `Ask Agent` → 浮出输入条（参考图的底部输入）。
- 输入条显示当前选区 chip：`已选 2 个元素 · 卡片/文本`。
- 提交后：
  1. 把场景摘要 + 选中元素 + 用户要求拼成 prompt；
  2. 调 `useAppStore.getState().ask(prompt)`，走现有主会话；
  3. 白板进入 `agentBusy`，显示「Agent 正在修改…」；
  4. Agent 回复里的 `whiteboard_ops` JSON 被解析并 `applyOps`；
  5. 应用后写历史、持久化，并 toast「已应用 N 处修改」。

### 5.2 Prompt 契约（Slice 1）

```
你在编辑一块结构化白板。只输出一个 ```json 代码块，不要解释。
格式：{"ops":[{"op":"update","id":"...","patch":{"title":"..."}}]}
可用 op：add/update/remove/connect/disconnect/set_title。
当前场景（省略坐标以省 token）：...
选中元素：...
用户要求：...
```

Slice 1 用「解析回复 JSON」打通闭环；Slice 2 改为 bridge 工具 `whiteboard_apply`，让 Agent 直接调用、UI 订阅事件，不依赖解析自然语言。

### 5.3 为什么先解析回复

- 不需要新增 Agent 工具/后端命令，先把「选区 → prompt → 修改」体验跑通；
- 解析失败只提示「Agent 没有返回可应用的操作」，不破坏场景；
- 后续工具化时，ops 格式不变，UI 的 `applyOps` 不用改。

## 6. 持久化

Slice 1：

- `localStorage['go-code.whiteboard.v1.<workspace>']` 存 `{scene, updatedAt}`；
- 每次 `applyOps` 后 debounce 400ms 写入；
- 打开时恢复；无数据则加载 seed demo；
- 分享 = 复制 JSON 到剪贴板；
- 关闭页面不丢。

Slice 2：

- 绑定 artifact：`artifacts/<name>/whiteboard.json`，type=`whiteboard`；
- `artifact_cmd_whiteboard_get/save`；
- 手动编辑保存 = 发布新版本；Agent 用 `write_file` + `artifact_publish`；
- 版本/回看/多版本对比复用已有版本库。

## 7. 视觉规范

全部用现有 ink/paper 令牌，不写死颜色：

- 页面底：`--paper`；网格点：`--ink-line`；暗色模式自动切换。
- 卡片：`--paper-2` 底 + 1px `--ink-line`；色调用低饱和填充：
  - blue: `color-mix(in srgb, var(--indigo) 16%, var(--paper-2))`
  - green: `color-mix(in srgb, var(--bamboo) 16%, var(--paper-2))`
  - orange: `color-mix(in srgb, var(--ochre) 18%, var(--paper-2))`
  - red/violet 同理。
- 文字：标题 `--ink`，正文 `--ink-2`，辅助 `--ink-3`。
- 工具条：`--paper-2` + `--ink-line` + 8px 圆角 + backdrop blur；当前工具 `--accent-weak` / `--cinnabar`。
- 选中框：`--accent-border`；不要蓝框。
- 箭头：`--ink-3`，选中 `--cinnabar-2`。
- 字体：继承应用字体；白板标题 28/600，卡片标题 14/600，正文 12/1.5。

## 8. 文件拆分（Slice 1）

```
src/lib/whiteboard.ts                 类型、seed、applyOps、箭头几何、持久化 key
src/store/useWhiteboardStore.ts       scene/selection/viewport/tool/history/ask
src/components/whiteboard/
  WhiteboardPage.tsx                  页面壳 + 顶栏 + 关闭
  WhiteboardCanvas.tsx                视口、世界层、手势、选择、拖动
  WhiteboardElementView.tsx           卡片/文本/便签/形状渲染与就地编辑
  WhiteboardArrows.tsx                SVG 箭头层
  WhiteboardToolbar.tsx               底部工具条 + Ask Agent
  WhiteboardAsk.tsx                   Ask 输入条 + 选区 chip
  whiteboard.css                      全部样式
```

集成：

- `RightPanel.tsx`：`whiteboardOpen` 时整块替换为 `<WhiteboardPage />`；
- 右栏动作区加一个白板按钮（网格图标），点击 `openWhiteboard()` + `setRightMaximized(true)`；
- 关闭时 `closeWhiteboard()` + `setRightMaximized(false)`；
- 不改 `RightTab` 联合类型（避免动标签持久化/探针），白板是右栏的一种「全屏页面」，不是新 tab。

## 9. Slice 1 验收

1. 点右栏白板按钮 → 右栏最大化，左侧对话保留，出现 seed 白板。
2. 网格背景、标题、5 张卡片、箭头可见；暗/亮主题都正常。
3. 滚轮平移；Ctrl/Cmd+滚轮以指针为锚缩放；手工具拖动；适配/100%。
4. 单击卡片选中（2px 朱砂框）；拖动卡片，箭头跟随；方向键微调。
5. 双击卡片标题/正文就地编辑；Esc 取消；失焦提交。
6. 工具条：文字/卡片/便签/形状点击画布创建；箭头点两个元素连接；删除键删除。
7. 改色：选中卡片 → 工具条色板 → 卡片色调变化。
8. Ask Agent：选中 2 张卡片 → 输入「把这两张卡片的标题改成…」→ 发送 → 场景更新 + toast。
9. 关闭白板再打开：场景保留（localStorage）。
10. 不回归：右栏原有标签、WebTab、终端、文件预览、封面。

## 10. 明确不做（Slice 1）

- 不做自由画笔/贝塞尔曲线；
- 不做图片/文件嵌入；
- 不做多人协作/评论线程（只做单条 note）；
- 不做后端版本库（Slice 2）；
- 不做框选多选/整体缩放（先做单选拖动 + Shift 多选）；
- 不做移动端适配（桌面右栏优先）。

---

## 11. 实施进度（2026-11-21）

| 切片 | 状态 | 提交 / 验证 |
|---|---|---|
| 后端：`TypeWhiteboard` + `whiteboard.json` + get/save（CAS/原子写/回滚/发布事件） | 完成 | `0ead166`；`go test ./artifacts ./desktop/bridge -run 'Whiteboard\|ArtifactWhiteboard'`、`go test ./artifacts`、`go build ./...`、`go vet` 通过 |
| 前端 Slice 1：白板页面/画布/元素/箭头/工具条/Ask 输入/本地持久化 | 完成 | `d12482d`；`npm run test:whiteboard` 104 项、`test:right-tabs` 241 项、`test:artifact-tab` 62 项、`test:artifact-cover` 23 项、`test:artifact-design` 97 项、`tsc` 双配置、eslint 0 error |
| 集成：右栏入口 + `openArtifactTab` 识别 whiteboard + Electron/preload/transport + 发布重载 | 完成 | 同 `d12482d`；真实 Electron 启动需人工点右栏网格图标验收 |
| 多版本同屏 / 变体对比 | 未开始 | 旧 `DESIGN_CANVAS_VARIANTS_PLAN` 的坐标/相机/布局可复用；白板 scene 版本列待做 |
| 箭头命中/改标签、resize、框选、图片/自由画笔 | 未开始 | Slice 3 |

**怎么试**：`cd desktop/app && npm run dev` → 右栏标签条右侧网格图标（title/aria「白板」）→ 右栏最大化并出现 seed 白板。
可试：拖卡片看箭头跟随、双击改文案、选中改色、箭头工具连两张卡、Ask Agent 选两张卡提问。
关闭用页面右上 ✕；本地场景存 `localStorage['go-code.whiteboard.v1.<workspace>']`。
