# P2-5：端口/手柄命中区 + 对比模式交互补全（2026-11-24）

两件事同批交付，因为它们都落在"画布上的一次指针按下到底归谁"这条链上：

1. **P2-5 端口/手柄命中区重叠**（`docs/DESIGN_WORKBENCH_IMPLEMENTATION_PLAN_2026-11-21.md` §12.3 记录项）；
2. **P2-A 对比模式的三处交互缺口**（同文档 P2-A 验收的"已知缺口"：⌥+点击、右键两项、chip 左右键、进入视口动画）。

分支 `canvas-fixes`（基于 `1be2f72`）。

---

## 1. 任务 A：命中区（P2-5）

### 1.1 记录的问题与真正的原因

记录项写的是"fine pointer 下边中点端口 18px 与手柄 24px 有约 7px 重叠"。实测发现**两层问题**：

| 层 | 事实 |
|---|---|
| 声明层 | 手柄命中区 24px（视觉 8 + 外扩 8×2）与端口命中区 18px（视觉 10 + 外扩 4×2）在底边中点重叠 7px，谁赢只看 DOM 顺序（端口在上） |
| 实现层（真正的坑） | `::after` 的 `inset` 是相对 **padding box** 算的。手柄/端口的 `border: 1.5px` 让 padding box 比 border box 小 3px：**声明 24px 的手柄实测只有 21px、声明 18px 的端口实测只有 15px**，并且整体偏移 1.5px |

实现层这件事是 e2e 用 `document.elementFromPoint` 逐 0.5px 扫出来的（声明 24px，实测 21px）。
修法是**把描边从 `border` 换成 `inset` box-shadow**（视觉一模一样，padding box 不再缩水），
命中区从此与声明值逐像素一致。

### 1.2 口径：手柄优先、端口避让

- **一个位置只有一个归属**：手柄命中区只在**朝端口那一侧**收到 `--bd-port-cross`，端口命中区
  正好从这条线开始 —— 不重叠。
- **也不能留缝**：缝里点下去会掉到画布空白上（= 取消选中 / 起框选），比"命中错对象"更糟。
  所以两套命中区是**首尾相接**，不是"拉开一段距离"。
- **相接的那条线归手柄**：`.board-resize` 的 `z-index` 高于 `.board-ports`（3 > 2），
  优先级与两层的 DOM 顺序无关。
- 手柄只交出自己的**外侧**外扩：内侧（朝卡片里）那 8px / 6px 一点没少。

四个边中点手柄（`h-n/h-e/h-s/h-w`）参与收边；四角手柄不参与（角的 45° 方向上没有端口）。

### 1.3 几何数字（屏幕像素，全部 `calc(px / var(--wb-k))` 反缩放）

| | 细指针（默认） | 粗指针（`@media (pointer: coarse)`） |
|---|---|---|
| 手柄视觉 | 8px | 12px |
| 手柄命中 | **24 × 17**（外侧收到 +5，内侧 12） | **24 × 18**（外侧收到 +6，内侧 12） |
| 端口视觉 | 10px | 14px |
| 端口中心 | 边框外 **14px** | 边框外 **20px**（原 18，见下） |
| 端口命中 | **18 @ +14**（内边 +5，外边 +23） | **28 @ +20**（内边 +6，外边 +34） |
| **接缝** | **+5px** | **+6px** |

粗指针为什么把端口从 18 推到 20：28px 命中区的内边是 `20 − 14 = 6`，正好等于手柄 12px 视觉框
的下沿（`+6`）。旧值 18 让 `+4…+6` 同时被端口覆盖 —— 手指点手柄那 12px 圆点的下半会**变成拉线**。

`--bd-port-cross = --bd-port-out − --bd-port-v/2 − --bd-port-hit` 是唯一派生量，
手柄的收边算式在 `.board-resize-h.h-{n,s,e,w}::after` 里由它推出（见 `board.css` 注释里的推导）。

### 1.4 怎么验的（不是"改完 CSS 看着像"）

`desktop/app/e2e/native/canvas_compare_e2e.cjs`（`npm run e2e:canvas-compare:native`）：

1. 选中一个 artifact 节点（真鼠标点击），对**底边中点**做 0.5px 步长的 `elementFromPoint` 扫描，
   得到归属序列 `node → handle → port → canvas`：手柄段、端口段各只有一段且紧邻，
   接缝数值（+4.5/+5、+5.5/+6）与上表一致；
2. 横向边界：端口命中区在 `±9`（细）之外不再归端口；
3. 真手势：底边外 **+4px** 按下拖 = 缩放（高度 240 → 300，宽度不变，无预览线）；
   端口圆点中心拖到另一节点 = 拉线（期间出现 `data-board-edge-preview`，frame 不变）；
   两处都只触发一种手势；**四角手柄不受收边影响**，拖东南角 = 宽高一起变大
   （320×240 → 368×292），三条手势各自 ⌘Z 回到种子 frame；
4. 粗指针：CDP `Emulation.setTouchEmulationEnabled` 把 primary pointer type 翻成 coarse
   （`Emulation.setEmulatedMedia` **不认** `pointer` 这个特性，实测 matchMedia 仍是 false），
   再扫一遍：手柄**整个 12px 视觉框（±6）**都归手柄、端口中心在 +20、接缝 +6，
   且两段仍然首尾相接；
5. 回归：`artifact_board_edges_e2e.cjs`（端口拖拽建边）全绿。

---

## 2. 任务 B：对比模式交互补全

### 2.1 `⌥+点击` 第二个产物节点 = 进对比

不再是"多选"。计划由纯函数 `lib/variantCompare.planComparePair(board, selection, clickedId)` 给出：

| 情形 | 计划 | 行为 |
|---|---|---|
| 点到的节点**已有组** | `enter` | 直接进那个组（用户的显式分组就是他的对比语境） |
| 两个都未分组、能建 style 组 | `group` | **先建组**（一次 `commitBoard` = 一条历史 + 一次保存）再进对比 |
| 凑不成一对（没有第二个选中 / 点了非产物 / 选中里不止一个候选） | `select` | 静默退回普通点击（选中 + 可拖），不 toast |
| 对手已在别的组 | `blocked:already-grouped` | toast：先进它自己的组，或先把两个节点放进同一个组 |
| 两个同名风格 | `blocked:duplicate-style` | toast：改一个名字再对比（计划阶段就用 `createVariantGroup` 真校验，**不留半个组**） |

store 入口：`useBoardStore.compareWithSelection(nodeId)`；成功返回 `{ok, groupId, created}`。
`enterCompare` 在"已在对比中"时沿用原视口快照（否则换组会把对比墙自己的视口存成"进入前"，
退出时跳到 k=1 而不是用户原来的位置）。

### 2.2 节点右键菜单（仅 artifact 节点）

菜单项插在「打开」之后（菜单在**右键那一刻**算计划 —— 右键会先把选区换成这个节点，
算晚了就没有"对手"了）：

| 项 | 可点条件 | 禁用时的 title |
|---|---|---|
| 设为基准 | 在对比中 + 是该组成员 + 还不是基准 | 先进入对比模式（⌥ 点两个产物节点）/ 这个节点不在当前对比组里 / 已经是基准了 |
| 与当前对比 | 计划不是 `select` / `blocked`，且不与当前对比组重复 | 先选中另一个产物节点，再右键这里对比 / 已在对比中 / 对手在别的组…（失败原因原文） |

「设为基准」走 `setCompareBase`（写 `groups[].base`，一条历史，`⌘Z` 可撤销）；
「与当前对比」走和 `⌥+点击` 完全相同的链路。两者都不新增写文档入口。

### 2.3 对比条 chip 键盘

| 键 | 行为 |
|---|---|
| `←` / `→` | 焦点与**选中**一起移到上一个/下一个成员（画布同步高亮；到头即停，不回绕） |
| `Home` / `End` | 跳到第一个 / 最后一个成员 |
| `Enter` | 把当前成员**设为基准**（`setCompareBase`，一条历史） |

`Enter` 选"切基准"而不是"聚焦节点"：聚焦对应节点这件事已经由 `←/→` 的选中 + 画布高亮承担，
而基准在对比墙里没有任何鼠标入口之外的快捷键。chip 的 `title` 与 `aria-keyshortcuts` 都写出来了。

方向键必须 `stopPropagation`：画布的 window keydown 把 `←/→` 当"微移选中节点"，
焦点停在 chip 上按一下会悄悄把卡片挪 1px（e2e 有专门一条断言：按 `→` 前后节点 frame 逐位不变）。

`Esc` 不接管 —— 退出对比的层级（live → 对比 → 拉线/框选 → 选区）由画布统一处理。

### 2.4 进入对比的 180ms 视口过渡

- 实现是纯 CSS：世界层多一个 `data-board-vp-enter="1"` + `--vp-fx/--vp-fy/--vp-fk`（进入前的视口），
  `@keyframes bd-vp-settle` **只写 `from` 帧**，`to` 由元素自己的 inline transform 补齐。
- 所以"有动画"和"没动画"的最终几何**逐位相同**（e2e 断言两次进入的 `matrix` 完全一致）。
- `prefers-reduced-motion: reduce` 下整条 animation 不存在（`animationName: none`），直接落到终点。
- 只在 `compare.groupId` 变化的那一帧挂上（render 期条件 setState，与新的 transform 同帧提交，
  不会先闪一帧终点再跳回起点）。

### 2.5 既有行为保持（e2e 断言）

- 进对比不新开 live（成员上没有 `is-canvas-live`）；
- 双击成员先 `exitCompare` 再进 live；
- 非成员 30% 降透明（`canvas_fullpage_e2e` [8/8]）；
- `⌘Z` 撤销基准（`groups[].base` 回到上一个成员，一次历史）；
- `Esc` 层级不变，退出后视口回到**第一次**进对比前的种子视口（k / x / y）。

---

## 3. 验收原始数字

单测（`cd desktop/app`）：

| 命令 | 结果 |
|---|---|
| `npm run test:variant-compare` | **98** 项断言（77 → 98，新增 21 条：`planComparePair` / `compareFailKey`） |
| `npm run test:board` | 347 项 |
| `npm run test:board-gesture` | 48 项 |
| `npm run test:board-a11y` | 33 项 |
| `npm run test:board-store` | 72 项 |
| `npm run test:board-ops` | 25 项 / 113 断言 |
| `npm run test:variant-group` / `variant-matrix` | 193 / 177 项 |
| `npm run test:board-comments` / `whiteboard` / `node-state` | 126 / 126 / 319 项 |
| `npm run test:css` | `CSS_SANITY_TEST_PASS` |
| `npx tsc --noEmit` / `npm run build:electron` | 0 error |
| `npx vite build` | 通过 |

原生 e2e（Electron，真鼠标 `sendInputEvent`、真 DOM 几何）：

| 命令 | 结果 |
|---|---|
| `npm run e2e:canvas-compare:native`（**新增**） | **73/73** |
| `npm run e2e:canvas-fullpage:native` | **124/124**（不退；`[8/8]` 对比段等视口过渡落定后读矩阵） |
| `npm run e2e:workbench-board-edges:native` | 全通过（端口拖拽回归） |

命中区数字（`elementFromPoint` 实测，DPR=2、k=1 的种子上）：

```
细指针 dx=0：node[-14,-12.5] handle[-12,4.5] port[5,22.5] canvas[23,…]     → 接缝 +5
粗指针 dx=0：node[-14,-12.5] handle[-12,5.5] port[6,33.5] canvas[34,…]     → 接缝 +6
```

---

## 4. 已知偏差

1. **`Enter` 只能"设为基准"，不能"聚焦对应节点"**：二选一，选了前者（理由见 §2.3）。
2. **对比中不能把组外节点"并进"当前对比**：`⌥+点击` / 「与当前对比」对"已在别的组里"的对手
   会明确拒绝，并提示先加进组（选区条的「加入组」是既有入口）；菜单不做隐式加组
   （那会同时改 `variant`、`members` 和视口，不该藏在一次右键里）。
3. **进入对比才有过渡**，退出是即时恢复：退出是"回到我刚才的位置"，动画反而让人以为是新位置。
4. **粗指针的端口中心比旧版外移 2px**（18 → 20，视觉圆点跟着外移）：为了让 28px 命中区的内边
   等于手柄视觉下沿。细指针的端口位置未变。
5. **命中区数值写在 CSS 变量里**（`.board-canvas` 的 `--bd-*`），没有 JS 侧镜像：
   纯测钉不住 DOM 几何，钉住它的是原生 e2e 的 `elementFromPoint` 扫描。
6. 「与当前对比」在**没有**第二个选中、且被右键的节点没有组时是禁用的（避免替用户猜"和谁比"）。
