# 画布内嵌真实 Artifact · 页内 Design Mode · 多风格 / 多断点变体

> 产品与架构实施方案 · 2026-11-23
> 基线：`main@785414d`（初版基于 `5b76783`）
> 修订（同日晚）：§7 由"12 个待拍板"改为"12 条已定决策"；变体坐标由 `axis/value` 改为 `style/breakpoint` 双坐标，新增 `axis:'matrix'` 矩阵组（见 §7 #2）
> 状态：**待评审**（§7 是 12 条已定决策的论证 + 1 个范围选择；§5 的 P1 依赖 §4.4 的 spike S1 结论）
>
> 阅读约定：
> - **「现状 → 改为 → 理由」** 三列出现在 §1.3（六个问题）与 §4.2.6（为什么不能直接搬）——这是本方案的核心论证方式。
> - **已有 / 新增 / 不做** 三张清单分别在 §1.2（能力盘点）、§4.9（文件级改动）、§1.4（非目标）。
> - 表格里的 **✅ / ❌ / ⚠️** = 开箱可行 / 不可行 / 需附加条件。
> - 引用格式 `file:line` 一律指向本仓库当前分支的真实文件，不是文档里的转述。

---

## 0. 一页结论

### 0.1 十条核心决策

> 这 10 条**没有待定项**：每条都能由现有代码约束或产品原则推出，论证（含"反着做会付什么代价"）集中在 §7。唯一与资源有关的是"本期做到哪一阶段"，见 §7.2。

| # | 决策 | 现状 | 理由 | 阶段 |
|---|---|---|---|---|
| D1 | **节点是"页面窗口"，不是封面**：`ArtifactNode` 增加 `viewport{w,h}`；快照默认**整页 full-page**（宽 = 视口宽，高 = 文档 scrollHeight），不是首屏局部；尺寸不再固定 640×400 | 节点只显示 `artifact:cover`（640×400，`artifact-cover.ts:63-64`） | 手机页面在 640×400 里必然被裁成"什么都没有"，这是用户第一条抱怨的根因 | P0 |
| D2 | **风格变体 = 独立产物 + 板上分组（VariantGroup）**，不是"同产物多版本" | 版本保留策略为最近 10 个 snapshot + 3 个 stamp（`store.go:1071,2199`） | 3 风格 × 每轮 2-3 次迭代，一周就会把基础版本挤出保留窗口；变体需要独立演进、独立淘汰 | P1 |
| D3 | **所有节点显示最新视口快照；同时最多 1 个 hot live**，锚定被选中节点；单 frame 内可多元素编辑；画布缩放不在"1:1 视口"档位时自动降级为快照 | LiveView 已实现"1 会话 / 1 目标"，但画布贴片被显式延后（`docs/DESIGN_WORKBENCH_IMPLEMENTATION_PLAN_2026-11-21.md` §12.5 Q1） | 原生视图恒在 DOM 之上且不可 transform；1 个是唯一能保证 Design Mode 与遮挡仲裁都可推理的上限 | P1 |
| D4 | **Design Mode 复用现有 Inspector + `ArtifactDesignPanel`**；Inspector dock 走右栏/底栏**占布局**，绝不浮在原生视图上 | Design Mode 已按 `srcPath` 打通：inject/选中/属性/撤销/重做 | 覆盖式 dock 会被原生视图盖住（`docs/ARTIFACTS_DESIGN_MODE_2026-11-20.md` §13 已把它列为"确定"风险） | P1 |
| D5 | 新增独立 **`render:*` IPC + `electron/liveLayer.ts`**，不复用 `embed:*` | `embed:*` 只有单一 `activeId`、`applyViewBounds` 一次改所有视图（`embed.ts:1009-1012`） | 复用会与浏览器 tab 抢 12 个视图池名额，并让"当前显示哪一页"语义分叉 | P1 |
| D6 | `board.json` 升 **schema 2**（读 1/2、写 2），新增 `viewport` / `variant` / `groups` | `boardSchema = 1` 严格相等，且 `DisallowUnknownFields`（`board.go:49-51,262-266,224-225`） | 不升 schema 就没法加字段；宽松解析会造成"旧客户端静默丢字段"，比拒收更危险 | P0 |
| D7 | 生成态 = **光晕呼吸**（2px accent 环 + 18% 外光晕，1.8s），禁止旋转/闪烁/绿色 | 已有 live 呼吸点 2.4s、reduced-motion 关动画（`board.css:1205-1226`） | 沿用同一套令牌与节奏；1.8s 比 live 的 2.4s 更"忙"，用节奏区分"工作中的会话"与"就绪的会话" | P0 |
| D8 | P0 **全部是 DOM**（快照 + 设备预设 + 变体墙），不引入任何原生视图 | 已有离屏 `artifact-cover` 截图管线可参数化复用 | P0 是"能立刻排期、能被现有 e2e 覆盖"的一档；风险全在 P1 | P0 |
| D9 | 变体生成走 **BoardAsk + 结构化意图**，由 Agent 产出新产物；画布只负责落位 | `BoardAsk` 已能带选区上下文派发 | 生成逻辑属于 Agent，画布不该内置模板引擎 | P2 |
| D10 | **不做多 frame 同时 live**：用户已确认单 frame 多元素即可；画布用快照 + 热切换；iframe 多 live 仅作为未来非本期选项 | 单用户一次只有一个焦点；预览鉴权是 `SameSite=Strict` 视图 Cookie（`preview_host.go:1103`），iframe 跨站**必然**拿不到 | 多 live 要 URL token + `frame-ancestors` + 焦点栈，属于独立安全项目 | 未来 |

### 0.2 三阶段一句话

- **P0（2 周）**：节点变页面窗口（视口快照、设备预设、Fit/Fill/Responsive、状态机、动效、全部交互与 a11y）。产物是"一块板上并排 6 个手机首页截图，每个都完整"。
- **P1（4–5 周 + 1 周 spike）**：被选中节点变成**真页面**（原生视图锚定 + 缩放档位仲裁 + 遮挡仲裁），所有节点快照 + 点击热切换；页内 Design Mode 直接改稿、单 frame 内多元素批量改并升版。
- **P2（4–6 周）**：变体矩阵（风格 × 断点）、生成态、对比模式（快照 + 单 hot）、评论；**不做多 frame 同时 live**。

### 0.3 怎么读这份文档

- 只想排期：读 §0、§5.1（P0/P1/P2 的验收标准）、§7.2（只剩一个范围选择）。
- 要写代码：读 §2（数据模型）、§4.3（推荐架构）、§4.6（协议）、§4.9（文件级清单）。
- 要做设计/评审：读 §3（体验、状态机、交互矩阵、动效）。
- 要评估风险：读 §4.2（路线比较）、§4.4（缩放问题）、§6.6（回归风险）。

### 0.4 本版 Review 修订（2026-11-23）

这一版不是只改措辞，专门做了一轮**前后一致性 + 隐式状态**审计：

- 状态计数统一为 **17 个基态 + 3 个装饰态**（旧文里 15/16/4 轴混用）；补 `publishing`，把 `error` 放回 health 轴，明确 `idle/ok` 不是视觉基态。
- `VariantSet` 统一为 **`VariantGroup`**；补成员必须带 `variant.groupId` 且坐标匹配 axis 的硬校验；`layout.mode=matrix` 只能配 `axis=matrix`。
- 补 **§3.4.5 隐式状态账本**：Board 保存态、RenderSession、LiveSession 13 态、DesignSession 9 态、手势、生成、变体组选择、文本编辑、浮层、Inspector dock 的 owner/持久化/投影全部列出，并规定唯一派生公式。
- 修两个交互矛盾：多选 resize 默认只改 frame（不再一次拖拽改掉整墙设计宽度）；变体组一键整理不再把 breakpoint 390 统一成 768。
- 新增 **§1.7 与 Figma 的边界**：Frame/Constraints/Variants/多人协同逐项说明，明确"Figma 式浏览与就地小改，不是 Figma 编辑器替代品"。
- Board 自动保存按现有 `ARTIFACT_SAVE_DEBOUNCE=1200ms` 写清；排期表补"2 人并行"口径。
- 用户确认最终形态：**不做多 frame 同时 live**；所有节点显示最新视口快照，点击热切换为 **1 个 hot live**；快照 `object-fit:contain` 等比缩放；单 active frame 内允许多元素批量编辑。P1 增加约 1 周，A 调整为 6–7 周。
- 用户再次确认：画布展示**整页**而不是首屏局部；`capture` 默认改为 `full`，frame 宽高比按整页图，`object-fit:contain`；整页默认 1x 控制内存，hot live 仍只是设计视口。

---

## 1. 背景、问题与目标

### 1.1 用户场景还原

> "设计一个手机应用首页，想在画布中展示不同风格的设计；不能只展示一个封面；同时希望能直接在画布内部集成 Artifact Design 的能力。"

拆成四件事，缺一不可：

1. **尺寸对**：手机页面必须按手机视口（393×852 或 390×844）呈现，而不是被塞进 640×400 的封面框。
2. **能并排**：同一页面的 3–6 个风格要能同屏比较，每个都是完整页面（不是缩略图、不是裁切）。
3. **能进去改**：在画布上选中某个变体，直接点页面里的元素改文案/颜色/间距，改完立刻看到结果并升版。
4. **能扩断点**：同一条设计在 393 / 768 / 1440 三个断点下的表现要能成组查看。

### 1.2 现状能力盘点（读源码得来，不是推测）

| 能力 | 代码位置 | 现在能做什么 | 与目标的差距 |
|---|---|---|---|
| Board 画布（世界层 `translate+scale`） | `BoardCanvas.tsx:1522-1523` | 平移/缩放/框选/8 手柄 resize/网格吸附 | 节点内容只是 `<img>` 封面 |
| 节点模型 | `artifacts/board.go:149-168`、`lib/board.ts:62-67` | `{id,kind,frame,artifact{artifactId,version,entry,display}}` | **没有 viewport、没有 label、没有分组** |
| 版本 pin / follow | `lib/board.ts:40-59`、`board.go:131-139` | `version>0` = pin，`0` = follow latest | 可直接复用；但 follow 的失效语义要扩到快照 |
| 封面快照 | `artifact-cover.ts:58-79`（离屏 BrowserWindow `offscreen:true` + `capturePage`） | 任意 `width/height` 截图，PNG→JPEG 兜底，写 `<ws>/.artifacts/<id>/v<N>/cover.png`（`store.go:493,1013`） | 调用方固定 640×400；**无按视口/DPR 的缓存键、无批量、无矩阵** |
| 预览宿主 | `embed.ts:71-80,985-998,1009-1012` | 视图池 12、`persist:gocode-browser`、`Emulation.setDeviceMetricsOverride` 把排版视口对齐容器、只显示 `activeId` | 一个 `activeId`、一次改全部 bounds → **不能逐节点锚定** |
| LiveView 会话机 | `lib/liveView.ts:15-63,82-93` | 13 状态机 + epoch 防串台 + badge | 目标在**右栏标签**（FocusView），不是画布节点 |
| FocusView | `RightPanel.tsx:739,771-800`、`useBoardStore.ts:226-246` | 双击节点 → 打开产物标签（右栏整页替换）+ 返回条 | 是"离开画布去看"，不是"在画布里看" |
| Design Mode | `useAppStore.ts:295-296,4480`、`ArtifactDesignPanel.tsx:473`、`design_patch.go:38-91` | 页内选元素 → chip → 属性面板（5 个属性）/ 文本 → `design_apply` 升版 → inverse 撤销/重做 | 全部按 `srcPath` 工作；**画布节点没有 `srcPath` 身份** |
| 画布浮层仲裁 | `lib/boardOverlay.ts:1-30` | 浮层计数，>0 时画布不抢键 | 可直接复用为"原生视图遮挡仲裁"的一半 |
| 离屏整页截图 | `embed.ts:232-260`（`captureEntryFullPage`，含 16384 边长 / 16M 像素上限） | 整页截图 | 无 DPR 分档、无缓存 |

**结论**：P0 需要的东西 80% 已有，缺的是"视口语义 + 缓存键 + 状态机 + 交互"；P1 缺的是"把 native view 从右栏搬到节点矩形上"以及它带来的一整套几何/遮挡/缩放仲裁。

### 1.3 六个具体问题（现状 → 改为 → 理由）

**P-1 封面不是页面。**
- 现状：每个节点一张 640×400 封面，手机页面按桌面宽度截图。
- 改为：快照按节点 `viewport.w` 截**整页**（默认 393×documentHeight @1x；桌面 1440×documentHeight），节点内 `object-fit: contain`，多余留白用棋盘格底纹。
- 理由：这是"不能只展示一个封面"的字面解法；且不改任何原生视图，风险最低。

**P-2 一屏只有一个"真页面"。**
- 现状：`embed.ts` 只有 `activeId` 一个可见视图，`applyViewBounds` 把所有视图设成同一矩形。
- 改为：新增 `liveLayer`（独立视图表 + 独立 bounds + 独立分区），同时最多 1 个 live 节点；其余节点保持快照，选中即切换（带 600ms 宽限，复用 `previewEmbed.ts:43` 的关闭宽限思路）。
- 理由：原生视图不能 transform/clip，多个同屏就是多个不可裁切的矩形；1 个的上限让"遮挡、缩放、Esc 归属"全部可穷举。

**P-3 画布缩放会把页面挤成手机版（或反过来）。**
- 现状：排版视口 = 容器矩形（`embed.ts:985-998`），画布 zoom 直接改容器 → 媒体查询跟着变。
- 改为：**视口与 bounds 解耦**——排版视口永远等于节点 `viewport`，bounds 等于节点的屏幕矩形；两者不等时（缩放档位偏离 1:1）降级为快照。
- 理由：设计工具里"缩放画布"绝不能触发重排；这是本方案最重要的一条技术边界（详见 §4.4）。

**P-4 改稿要离开画布。**
- 现状：FocusView = 右栏整页替换（`RightPanel.tsx:739`），画布消失。
- 改为：选中节点 → 「设计」→ 同一位置进入页内设计；右栏显示 dock（占布局）；返回即退出设计、节点回到快照。
- 理由：Design Mode 的所有能力都按 `srcPath` 挂载，只要给节点一个 `srcPath` 身份就能 0 改动复用。

**P-5 变体之间没有关系。**
- 现状：板上 6 个节点互相独立，没有"这 3 个是同一页的 3 个风格"的概念。
- 改为：`VariantGroup`（板级、可折叠、可一键对齐/重排/对比）。
- 理由：用户要的是"比较"，比较需要"它们是一组"的显式语义；否则对齐、批量换版本、淘汰都只能手工。

**P-6 状态不可读。**
- 现状：只有 `is-selected / is-live / is-loading / is-pruned / is-error / has-health`（`ArtifactNodeView.tsx:166`），没有"生成中""有新版本""入口缺失""离线"。
- 改为：正交状态轴 + 合成解析器（§3.4），每个合成态有 `data-state` 供 e2e 断言。
- 理由：17 个基态如果做成一条线性状态机，转移数会爆炸；拆成 3 条基态轴（render/activity/health）+ 1 条 social 装饰轴后，每条都能单测。

### 1.4 目标 / 非目标

**目标（本期承诺）**

1. 一块板上可以并排 6–12 个"完整页面窗口"，各自尺寸/视口独立，首屏可用时间达标（§1.5）。
2. 被选中的节点可以进入 live：页面可滚动、可点击、可进 Design Mode 改稿并升版，改完画布上的快照自动刷新。
3. 同一页面的多个风格与多个断点可以成组管理：命名、重排、对比、淘汰、整体换版本。
4. 每个状态都有稳定的视觉、文案、动效、可执行动作与无障碍播报；`prefers-reduced-motion` 下全部可用。
5. 全部改动在现有 e2e 体系内可验证（Go 单测 / TS 单测 / Electron 原生 e2e），不需要 Playwright。

**非目标（明确不做，本期）**

- **不做**在线协同编辑（多人同板光标、CRDT）。同一时刻一个窗口一份 board.json，冲突用 `base_version` CAS 拒收（已有，`board_commands.go:93-102`）。
- **不做**任意角度的画布旋转/斜切。全局只有 `translate+scale`（`BoardCanvas.tsx:1522`），原生视图只支持轴对齐矩形。
- **不做**在画布内直接跑多页面 JS 应用（多 tab 路由同屏）。一个节点 = 一个文档 URL。
- **不做**变体的自动 A/B 测试或埋点回流。这是产品分析能力，不属于画布。
- **不做**新的产物类型（不引入 `type: variant`）。变体是 Board 的分组语义，不是产物类型。
- **不做**把 Design Mode 的 op 集扩大到布局拖拽（move/resize 元素）。`design_patch.go:38-42` 目前只有 `setText`/`setStyle`，扩 op 是独立项目。

### 1.5 成功指标

**产品指标（可埋点、可周对比）**

| 指标 | 定义 | 目标 |
|---|---|---|
| M1 变体成板时长 | 从"新建画布"到"板上出现 ≥2 个同源变体"的时长中位数 | ≤ 90s（P0 后） |
| M2 变体密度 | 每块板的 artifact 节点数中位数 | ≥ 3（P1 后） |
| M3 live 转化率 | 打开过的板中，至少一次进入 live 的比例 | ≥ 55% |
| M4 设计闭环率 | 进入 design 后至少成功 apply 一次的比例 | ≥ 70% |
| M5 返回率 | 从 live 回到画布后 10 分钟内再次进入 live 的比例 | ≥ 40%（说明"就地看"有价值） |
| M6 降级率 | live 请求因缩放档位/遮挡被降级的比例 | ≤ 25%（超过说明阈值定错了） |

**性能预算（硬门槛，超出即视为回归）**

| 指标 | 预算 | 测量点 |
|---|---|---|
| 画布 pan/zoom 帧率 | 30 节点、快照已缓存时 ≥ 55fps，无 >50ms 长任务 | `test:board-perf` + rAF 采样 |
| 节点首帧（缓存命中） | p95 ≤ 80ms | `performance.mark` → `img.onload` |
| 节点首帧（冷快照，整页 393×5000@1x） | p95 ≤ 3000ms | 主进程 `artifact:snapshot` 计时 |
| 9 节点变体墙冷启动 | ≤ 6s 全部可见 | e2e 断言 |
| live 挂载（复用池）p95 | ≤ 350ms；冷挂载 ≤ 1200ms | `render:live-open` → `DOC_COMMITTED` |
| 页内选中 → chip 出现 | ≤ 150ms | 已有指标（`ARTIFACTS_DESIGN_MODE` §11） |
| design apply 往返 p95 | ≤ 450ms | `artifact:design-apply` |
| 1 个 live 视图 RSS | ≤ 220MB（含 renderer） | 主进程 `process.getProcessMemoryInfo` |
| 空闲板增量内存 | 12 节点快照 ≤ 120MB | 同上 |
| 快照磁盘占用 | 每产物 ≤ 200 张、全局 ≤ 2GB，LRU 淘汰 | 缓存模块自检 |
| 缩放降级判定 | 每次 zoom 结束只 IPC 一次，≤ 16ms | 主进程计时 |

**守卫指标（负向）**

- 画布交互期间不得出现 > 2 次全量 store 更新/帧（现有 `test:board-perf` 已钉住 50→1 的合并）。
- live 期间不得出现"原生视图盖住 DOM 浮层"的可用性缺陷（§6.3 E2E-7 专项）。
- 任何降级都必须有可见原因（badge 或 tooltip），不允许静默降级（沿用 design doc §5.1 不变式 4）。

### 1.6 与既有文档的关系（增量，不重复）

| 文档 | 它已经决定了 | 本文只做 |
|---|---|---|
| `docs/ARTIFACTS_V2_2026-11-19.md` | 产物/版本/预览服务/选区协议/Design type 画布（§17） | 复用其 URL 与选区语义；**不重开**其协议 |
| `docs/ARTIFACTS_DESIGN_MODE_2026-11-20.md` | 设计模式状态机、Inspector 协议、op 白名单 | 把状态机从"标签级"接到"节点级"，不新增 op |
| `docs/DESIGN_WORKBENCH_SPEC_2026-11-21.md` | Board/Variant Node、单一 LiveView、覆盖式 UI 禁令 | 落实 §16.6 留下的"Phase 2B：bounds 对准节点" |
| `docs/LIVEVIEW_TECH_PLAN_2026-11-21.md` | LiveView 13 状态机、G1–G12 缺口、A0/A1/A2 | 补齐 G9（逐视图 bounds）、把 G 系列映射到 §4.9 的文件清单 |
| 本文 | — | 视口语义 / 变体分组 / 画布内 design / 缩放与遮挡仲裁 |

### 1.7 与 Figma 心智模型的对应（避免过度承诺）

用户说的"类似 Figma"是**产品心智**，不是实现方式。本文对齐的是"Frame + 变体墙 + 就地改稿"的工作流；明确不对齐 Figma 的矢量引擎、多人协同和组件库。

| Figma 概念 | 本文对应 | 本期边界 |
|---|---|---|
| Frame | `ArtifactNode` + `ArtifactViewport` | 一个节点 = 一个文档 URL；不是任意嵌套 frame |
| Constraints / Auto layout | `fit: responsive` + 拖手柄改 `viewport.w` | 只按宽度重排；不做 left/right/top/bottom 约束编辑器，不做自动布局引擎 |
| Variants / Component set | `VariantGroup`（`axis: style｜breakpoint｜matrix`） | 组是**板级展示语义**，不是组件库；成员是独立产物或临时版本对比，不能跨板复用 |
| 画布上多个 frame 同时 live | **所有 frame 显示最新快照；点击任意 frame 热切换为 1 个 hot live**；单 active frame 内可多元素编辑 | 不做 N 个 frame 同时可交互；原生视图不可裁切 + 内存预算，且单用户一次只有一个焦点 |
| 就地编辑 | P1 画布内 Design Mode（5 个属性 + 文本 + Shift 多选批量） | 不做矢量拖拽/自由布局；单 active frame 内可改多个元素，跨 frame 不同时编辑 |
| Inspect / Dev Mode | 源码定位、`data_src`、属性面板 | 不做设计稿转代码的交付面板 |
| 多人协同 | **非目标** | 同一时刻一个窗口一份 board.json，CAS 拒收；评论是 P2 的独立项目，不计入本文 P0/P1 |

**一句话**：本期做的是"**Figma 式的画布浏览与就地小改**"，不是"Figma 的编辑器替代品"。把这句话写进 UI 文案与首次引导，避免用户按 Figma 的全能力预期来验收 P0/P1。

---

## 2. 核心概念与数据模型

### 2.1 术语与归属

| 概念 | 一句话定义 | 归属层 | 持久化 |
|---|---|---|---|
| `ArtifactNode` | 画布上的一个"页面窗口" | board.json | ✅ |
| `ArtifactViewport` | 这个窗口的**设计视口**（CSS px）+ 取景方式 + DPR | board.json（节点内） | ✅ |
| `Breakpoint` | 一组预置视口宽度（390 / 768 / 1440 …），是 `ArtifactViewport` 的模板 | 前端常量 | ❌ |
| `RenderSession` | 渲染层账本：某个节点当前这一帧是"快照/直播/帧流"，带 key 与代次 | 渲染层 + 主进程 | ❌（内存） |
| `RenderKey` | 快照缓存的唯一键（含解析后版本、视口、DPR、配色方案） | 纯函数 | ❌ |
| `LiveSession` | 可交互会话（13 状态机，已有） | `lib/liveView.ts` | ❌（内存） |
| `Variant` | 一个节点在变体组里的身份（轴 + 值 + 来源） | board.json（节点内） | ✅ |
| `VariantGroup` | 板级的变体组（同一页面的 N 个风格或 N 个断点） | board.json（`groups`） | ✅ |
| `DesignSession` | 页内设计会话（9 状态，已有定义） | `useAppStore` 的 `artifactDesign[srcPath]` | ❌（内存） |
| `NodeState` | 节点视觉状态 = 3 条基态轴（render/activity/health）+ 1 条 social 装饰轴合成 | 纯函数派生 | ❌ |

**为什么把"视口"放在节点上而不是产物上**：同一个产物在不同画布上可能要按不同尺寸看（评审板用 393，交付板用 1440）。视口是"这次怎么呈现"，属于引用而不属于产物。

### 2.2 `ArtifactViewport` / `Breakpoint` / 设备预设

```ts
type ViewportFit = 'responsive' | 'fit' | 'fill'

interface ArtifactViewport {
  /** 设计视口宽（CSS px），160..4096 */
  w: number
  /** 设计视口高（CSS px），120..8192；capture='full' 时是"最小高度" */
  h: number
  /** 截图/栅格密度：1 | 2 | 3。默认 2（Retina 清晰度） */
  dpr: 1 | 2 | 3
  /** 取景：responsive=按 w 重排；fit=整页等比缩进 frame；fill=铺满并裁切 */
  fit: ViewportFit
  /** 取景范围：full=整页（默认）；viewport=只截首屏（live/降级用） */
  capture?: 'viewport' | 'full'
  /** 滚动位置（视口截图用），默认 0 */
  scrollY?: number
}
```

**默认值与约束**（Go 与 TS 两侧都要校验，fail closed）：

- `w/h` 必须是有限整数，`w ∈ [160, 4096]`、`h ∈ [120, 8192]`；超出不是"坏数据"而是"不支持"，返回 `VIEWPORT_UNSUPPORTED` 并保留旧值。
- `dpr` 缺省 = 2（**viewport 截图/live**）；**整页 full 截图默认 1x**，因为 9 张 1440×4000 的 2x 解码就是数百 MB。选中/高缩放需要清晰时才按需重截 2x，不改变基准档。不把 dpr 做成 UI 主选项。
- `fit` 缺省 = `responsive`（这是用户 90% 的意图：我要看这个宽度的真排版）。
- `capture` 缺省 = **`full`**：画布上展示整页效果；`viewport` 只用于 live/极端长页降级。整页高度由离屏 `scrollHeight` 决定，`h` 是**最小视口高**，不是最终图高。

**设备预设（在产品里叫"设备"）**

| 预设 ID | 名称 | w×h (CSS px) | 备注 |
|---|---|---|---|
| `iphone-16` | iPhone 16 | 393×852 | 默认手机预设 |
| `iphone-se` | iPhone SE | 375×667 | 小屏回归 |
| `pixel-8` | Pixel 8 | 412×915 | Android 基准 |
| `ipad-mini` | iPad mini | 744×1133 | 平板 |
| `ipad-pro-11` | iPad Pro 11" | 834×1194 | 平板横屏基准 |
| `laptop` | Laptop | 1280×800 | 常见断点 lg/xl 之间 |
| `desktop` | Desktop | 1440×900 | 默认桌面 |
| `custom` | 自定义 | 用户输入 | 记住最近 5 个 |

**断点（用于矩阵）**：`390 / 768 / 1024 / 1440`。选这四个的理由：390 = 手机主流宽度（与 `iphone-16` 同档）；768 = Tailwind `md`，也是平板竖屏；1024 = `lg`，笔记本临界；1440 = 常见桌面设计稿宽度。**不选 640/1280**：它们与 768/1440 的差异在“看排版差异”这个目的下收益很低，却让矩阵多一列。矩阵默认 `1 行 × 4 列`（同风格不同宽度）或 `N 行 × 1 列`（不同风格同宽度），由 `groups.layout` 决定。

> **注意**：断点用**固定宽度**，不用 `min-width` 媒体查询字符串。因为快照截的是"某个具体宽度的渲染结果"，媒体查询是页面自己的事。

### 2.3 `board.json` schema 2

**为什么必须升 schema**（三条硬证据）：

1. `board.go:262-266` 要求 `doc.Schema == boardSchema`，`boardSchema = 1`，且注释明写"加字段必须升它"（`board.go:49-51`）。
2. 解码器 `DisallowUnknownFields`（`board.go:224-225`），新增字段不升 schema 会被判 `BOARD_INVALID`。
3. `lib/board.ts:240-241` 在 `raw.schema !== BOARD_SCHEMA` 时**整板返回 null**（fail closed，不画半块板）。

因此：**schema 2 = 本期唯一合法的形状变更**，且必须双向兼容读取。

```json
{
  "schema": 2,
  "title": "首页风格探索",
  "subtitle": "2026-11-23 · 3 风格 × 手机",
  "viewport": { "x": 120, "y": 80, "k": 1 },
  "nodes": [
    {
      "id": "n_7f3a1c",
      "kind": "artifact",
      "frame": { "x": 0, "y": 0, "w": 236, "h": 3000 },
      "artifact": {
        "artifactId": "art_1a2b3c4d",
        "version": 7,
        "entry": "artifacts/landing/index.html",
        "viewport": { "w": 393, "h": 852, "dpr": 1, "fit": "responsive", "capture": "full" },
        "display": "snapshot",
        "label": "暖色 · 卡片流"
      },
      "variant": { "groupId": "vg_home", "style": "warm" }
    },
    {
      "id": "n_9b2e04",
      "kind": "artifact",
      "frame": { "x": 260, "y": 0, "w": 236, "h": 3000 },
      "artifact": {
        "artifactId": "art_5c6d7e8f",
        "version": 0,
        "entry": "artifacts/landing-v2/index.html",
        "viewport": { "w": 393, "h": 852, "dpr": 1, "fit": "responsive", "capture": "full" },
        "label": "冷色 · 大图"
      },
      "variant": { "groupId": "vg_home", "style": "cool" }
    }
  ],
  "groups": [
    {
      "id": "vg_home",
      "title": "首页 · 风格",
      "axis": "style",
      "layout": { "mode": "row", "gap": 24 },
      "base": {
        "artifactId": "art_1a2b3c4d",
        "version": 7,
        "entry": "artifacts/landing/index.html",
        "viewport": { "w": 393, "h": 852, "dpr": 1, "fit": "responsive", "capture": "full" }
      },
      "members": ["n_7f3a1c", "n_9b2e04"]
    }
  ],
  "edges": []
}
```

**字段语义与校验**

| 字段 | 类型 | 缺省 | 校验 | 说明 |
|---|---|---|---|---|
| `artifact.viewport` | object | 无（缺省 = 旧行为：等于 frame 尺寸，dpr=1，fit=responsive，capture=full） | 见 §2.2 | 新 |
| `artifact.label` | string ≤ 80 | `''` | trim 后可为空 | 新（变体名） |
| `artifact.display` | `snapshot｜live｜design` | `snapshot` | 枚举 | 已有（`board.ts:57-59`），**以前只写不读**，本期开始生效 |
| `node.variant` | `{groupId, style?, breakpoint?}` | 无（= 未分组） | `groupId` 必须存在于 `groups`；坐标必须与组的 `axis` 匹配（§2.6）；`style` trim 后非空且 ≤40；`breakpoint` 必须是 >0 的整数；有 `variant` 的节点**必须**在对应 `members` 里 | 新；**不冗余存标题** |
| `groups[].axis` | `style｜breakpoint｜matrix` | `style` | 枚举；`style` 只允许 `style`、`breakpoint` 只允许 `breakpoint`、`matrix` 要求两者都有；多余坐标即拒 | 决定一维/二维布局（§2.6） |
| `groups[].layout` | `{mode,gap}` | `{row,24}` | `mode ∈ row｜column｜matrix｜free`，`gap ∈ [0,200]`；`matrix` 只允许配 `axis=matrix` | `free` = 用户手动摆放，不自动重排 |
| `groups[].members` | string[] | `[]` | 每个必须是已存在节点 id 且位于本 group；去重；**每个成员必须有 `variant` 且坐标匹配 axis** | 双向一致性由校验器保证 |
| `groups[].base` | ref | 无 | 同 `artifact` 但 `version ≥ 0` | 生成新变体时的"从哪来" |

**一致性规则（Go 侧 `ValidateBoardDoc` 新增）**

1. `groups[].members` 里的 id 必须存在于 `nodes`；不存在 → `BOARD_INVALID`（不是"忽略"）。
2. 同一节点出现在两个 group → `BOARD_INVALID`（一个节点最多属于一个变体组；要做"同一变体同时属于风格组和断点组"是二维矩阵，用 `layout.mode='matrix'` 在**一个组内**表达）。
3. 节点有 `variant.groupId` 但组不存在 → `BOARD_INVALID`（fail closed，避免"幽灵分组"）。
4. `frame.w/h` 与 `viewport.w/h` **不要求相等**（填充/裁切是合法表达）；但两者都为 0 或负数非法（沿用 `board.go:281-284`）。
5. schema 2 允许 schema 1 的全部形状：`groups` 可缺省、`viewport` 可缺省、`variant` 可缺省（= 未分组）。**写 2 的最小文档与写 1 等价**。
6. `groups[].members` 里的节点必须带 `variant.groupId === group.id`；节点有 `variant` 但不在任何成员表 → `BOARD_INVALID`（不允许"幽灵变体"）。
7. `groups[].members` 允许为空（刚建组、尚未落成员）；一旦非空，每个成员的坐标必须能按 axis 排序：`style` 组按 `style` 首现序，`breakpoint` 组按数值升序，`matrix` 组按 `(breakpoint 升序, style 首现序)`。
8. `groups[].layout.mode='matrix'` 与 `axis!='matrix'` 同时出现 → `BOARD_INVALID`；一维组用 `row/column/free`。

### 2.4 TS 与 Go 的类型对应（新增部分）

```ts
// lib/board.ts（改）
export interface BoardArtifactRef {
  artifactId: string
  version: number                         // 0 = follow latest
  entry: string
  display?: 'snapshot' | 'live' | 'design'
  viewport?: ArtifactViewport             // 新
  label?: string                          // 新
}

export interface ArtifactNode {
  id: string
  kind: 'artifact'
  frame: BoardFrame
  artifact: BoardArtifactRef
  variant?: {                                    // 新：组内坐标（不是自由文本）
    groupId: string
    style?: string                                // axis=style | matrix
    breakpoint?: number                           // axis=breakpoint | matrix
  }
}

export interface VariantGroup {
  id: string
  title: string
  axis: 'style' | 'breakpoint' | 'matrix'
  layout: { mode: 'row' | 'column' | 'matrix' | 'free'; gap: number }
  base?: BoardArtifactRef
  members: string[]
}

export interface BoardDoc {
  schema: 2
  title: string
  subtitle?: string
  viewport?: BoardViewport
  nodes: BoardNode[]
  groups?: VariantGroup[]                 // 新；读入后归一化为 []，写出时省略空数组
  edges: BoardEdge[]
}
```

```go
// artifacts/board.go（改）
const boardSchema = 2

type BoardViewportSpec struct {          // 名字避开已有的 BoardViewport（画布视口）
	W       float64 `json:"w"`
	H       float64 `json:"h"`
	DPR     int     `json:"dpr,omitempty"`
	Fit     string  `json:"fit,omitempty"`      // responsive | fit | fill
	Capture string  `json:"capture,omitempty"`  // viewport | full
	ScrollY float64 `json:"scrollY,omitempty"`
}

type BoardArtifactRef struct {
	ArtifactID string             `json:"artifactId"`
	Version    int                `json:"version"`
	Entry      string             `json:"entry"`
	Display    string             `json:"display,omitempty"`
	Viewport   *BoardViewportSpec `json:"viewport,omitempty"`   // 新
	Label      string             `json:"label,omitempty"`      // 新
}

type BoardVariantRef struct {
	GroupID    string `json:"groupId"`
	Style      string `json:"style,omitempty"`      // axis=style | matrix
	Breakpoint int    `json:"breakpoint,omitempty"` // axis=breakpoint | matrix（0 = 未设）
}

type BoardGroupLayout struct {
	Mode string  `json:"mode,omitempty"` // row | column | matrix | free
	Gap  float64 `json:"gap,omitempty"`
}

type BoardVariantGroup struct {
	ID      string            `json:"id"`
	Title   string            `json:"title,omitempty"`
	Axis    string            `json:"axis,omitempty"` // style | breakpoint | matrix
	Layout  *BoardGroupLayout `json:"layout,omitempty"`
	Base    *BoardArtifactRef `json:"base,omitempty"`
	Members []string          `json:"members"`
}
```

> **命名纪律**：Go 侧已有 `BoardViewport`（画布的 x/y/k，`board.go:109-112`）。节点视口必须叫 `BoardViewportSpec`，否则将来一定有人把两者混用 —— 这是 review 时最容易漏的一处。

### 2.5 `RenderSession` / `RenderKey` / 缓存

```ts
// lib/renderSession.ts（新）
export type RenderMode = 'snapshot' | 'live' | 'stream'

export interface RenderKeyParts {
  artifactId: string
  resolvedVersion: number     // 必须是解析后的真实版本，不是 ref.version
  entry: string
  w: number
  h: number
  dpr: 1 | 2 | 3
  capture: 'viewport' | 'full'
  scrollY: number
  scheme: 'light' | 'dark'    // 来自 nativeTheme.shouldUseDarkColors
}

export interface RenderSession {
  /** rs_ + ulid；渲染层生成，主进程回包必须带同一个 id */
  id: string
  boardId: string
  nodeId: string
  mode: RenderMode
  key: string                 // sha1(RenderKeyParts 的稳定序列化)
  srcPath: string             // artifact:<id>@vN（Design Mode 的身份）
  viewport: ArtifactViewport
  state: 'idle' | 'capturing' | 'ready' | 'mounting' | 'degraded' | 'failed'
  /** 仅 mode==='live' 时有值；live 状态的唯一事实源仍是 LiveSession */
  live?: { sessionId: string; epoch: number }
  error?: { code: string; message: string; at: number }
  /** 代次：节点换版本/换视口 +1，异步回包 epoch 不匹配就丢弃 */
  epoch: number
}
```

**`RenderKey` 的稳定序列化**（必须逐字节可复现）：

```
sha1([
  artifactId, resolvedVersion, normEntryPath(entry),
  w, h, dpr, capture, round(scrollY), scheme
].join('\u0000'))
```

三条纪律：

1. **必须用 `resolvedVersion`**，不能用 `ref.version`。`0`（follow latest）在解析前不是键的一部分；否则所有 follow 节点会共用一张永远过期的图。已有先例：`coverKeyFor(artifactId, effectiveVersion)`（`lib/board.ts:377`）用的就是 effective version，注释里明写了原因（`useBoardStore.ts:407-410`）。
2. **`frame` 不进 key**：改节点大小只改显示，不重截（除非 `fit` 变化导致需要新宽度 —— 但 `responsive` 的宽度来自 `viewport.w`，不是 `frame.w`）。
3. **`entry` 必须归一化**（`normEntryPath`，`lib/board.ts:465`），否则 `a/index.html` 与 `./a/index.html` 会各存一份。

**缓存布局**（沿用现有 cover 的位置约定）：

```
<ws>/.artifacts/<artifactId>/v<resolvedVersion>/snapshots/<sha1-prefix16>-<w>x<h>@<dpr>.png
```

- 与 `cover.png` 同级、同一个版本目录（`store.go:493,1013` 已证明版本目录里可以放派生文件）。
- 版本被回收 → 整个 `v<N>/` 被删 → 快照自动消失，无需额外 GC。
- 额外维护 `snapshots/index.json`（仅本地缓存元数据：键 → 尺寸/字节/最后访问/命中次数），**不写 manifest、不进版本哈希**，删掉可重建。
- LRU：每产物 ≤ 200 张、全局 ≤ 2GB；淘汰按"最后访问"倒序，跳过被当前板引用的键（引用集由渲染层每次 board 变更上报一次，节流 2s）。

### 2.6 `Variant` / `VariantGroup`：为什么是"分组"而不是"新产物类型"

> 术语统一：产品/文档一律用 **VariantGroup**；Go 类型名 `BoardVariantGroup`，wire 字段 `groups`。旧称 `VariantSet` 不再使用。

| 方案 | 优点 | 缺点 | 结论 |
|---|---|---|---|
| A. 变体 = 同产物的不同版本 | 不用改 board schema，版本切换已有 UI | 版本保留只有 10 个 snapshot（`store.go:1071`）；3 风格 × 2 轮就挤掉基础版；线性历史无法表达"3 个平行方向" | ❌ |
| B. 变体 = 新产物类型 `type:variant` | 语义最强 | 要动 `InferType/ValidType/导出/预览/工具枚举`（`model.go:135-190`），牵一发动全身 | ❌ |
| C. **变体 = 独立产物 + 板级分组** | 每个变体有独立版本史与保留策略；分组只在板里，不污染产物系统；淘汰=删节点，产物可留档 | 板里多一张表；跨板复用不了分组 | ✅ |

**关键推论**：

- `Variant.style` 是**自由字符串**（`warm`/`cool`/`editorial`），不做枚举 —— 风格词是自然语言，枚举一定不够用。
- `Variant.breakpoint` 是**数字**（CSS px），不是字符串：矩阵要按数值排序成列。
- `VariantGroup.base` 记录"从哪一版生成"，用于「重新生成同款」与「对比基准」；组被解散后 base 随组删除，不承担撤销职责。
- **二维矩阵是"一个组"，不是"三个组"**（决策 §7 #2）。`axis:'matrix'` 的组里，每个成员的 `variant` 同时带 `style` 与 `breakpoint`；渲染规则**固定**为：**列 = 去重后的 `breakpoint` 升序，行 = 按首次出现顺序的 `style`**。于是"3 风格 × 4 断点"= 12 个节点、1 个组、1 次对齐、1 次对比。
- 一维组（`axis:'style'` 或 `'breakpoint'`）是矩阵组的退化：成员只带一个坐标，布局按 `row`/`column` 排；`layout.mode:'matrix'` 只允许与 `axis:'matrix'` 同时出现。
- **坐标与轴不匹配即拒**（`VARIANT_GROUP_INVALID`）：`axis:'style'` 的组里出现 `breakpoint`、`axis:'matrix'` 的组里缺任一坐标，都是坏文档 —— 这类错在 UI 上表现为"节点对不齐"，越早拒越好。

### 2.7 `DesignSession`：不新增状态值

`DesignSession` 的状态值域**完全等于** `docs/ARTIFACTS_DESIGN_MODE_2026-11-20.md` §5.1 的 9 个状态（`idle/enabling/picking/selected/sending/sent/reloading/stale/blocked`），一个不多、一个不少。本期只做三件事：

1. 把键从 `srcPath` 扩展为 `(srcPath, boardNodeId?)`，让同一个 `srcPath` 能知道"我是从哪个节点进来的"。
2. 增加 `apply` 之后的**节点回写**：新版本号写回 `node.artifact.version`（pinned）或提示"有新版本"（follow，见 §3.3.6）。
3. 增加**唯一性约束**：一个 board 同时最多一个 `state ∉ {idle, blocked}` 的 DesignSession（§2.8 I2）。

```ts
interface DesignSession {
  srcPath: string
  nodeId?: string          // 从画布进来时才有
  state: DesignState       // 复用既有 9 态
  baseVersion: number      // apply 时的 base_version（= 当前视图版本）
  selectionCount: number
  undoDepth: number
  redoDepth: number
}
```

### 2.8 不变量（每条都要有测试）

| # | 不变量 | 落在哪 |
|---|---|---|
| I1 | 一块板同时最多 1 个 `mode==='live'` 的 RenderSession（不做多 frame 同时 live；热切换） | `lib/renderSession.ts` 纯函数 + store 断言 |
| I2 | 一块板同时最多 1 个活跃 DesignSession，且它必然属于当前 live 节点 | `useBoardStore` 的 `enterLive` 前置检查 |
| I3 | RenderKey 必含 `resolvedVersion`；follow 解析结果变化 ⇒ key 变 | `test:board-snapshot` |
| I4 | 快照永不写 manifest / 不进版本哈希 / 可删除重建 | Go 测试：publish 后 hash 不变 |
| I5 | 改 `frame` 不改 key；改 `viewport` 必改 key | 纯函数测试 |
| I6 | schema 1 客户端读到 schema 2 必须拒收，且错误码是 `BOARD_SCHEMA_NEWER` | Go + TS 各一条 |
| I7 | live 视图排版视口 ≡ `viewport.w/h`；bounds ≠ 视口时不许 live | 主进程几何测试 |
| I8 | 与 live 视图相交的 DOM 浮层打开时，live 视图必须隐藏（不是缩小、不是移动） | E2E-7 |
| I9 | 页面不可信：`sandbox:true`、`contextIsolation:true`、`nodeIntegration:false`、导航白名单 | 主进程单测 |
| I10 | 所有命令带 workspace，且 bridge 校验产物归属 | 已有模式，新增命令照抄 |
| I11 | 失败必须有 `error.code`，不允许停在"看起来在加载" | 状态机收口（同 design doc 不变式 4） |
| I12 | 删节点 / 关板 / 换板必须释放会话，无泄漏 | E2E + store 单测 |
| I13 | 快照必须 `object-fit:contain` 等比例显示；frame 与 viewport 比例不同只 letterbox，不裁切/不拉伸 | CSS + 截图 E2E |
| I14 | Design 选择集必须全部属于同一个 frame；跨 frame 选择在 UI 层拒绝（不是静默丢掉） | `ArtifactDesignPanel` 多选测试 |
| I15 | 热切换前旧 hot 的未决文本编辑必须提交/取消；切换后新 hot 底下有快照，不出现空白帧 | 原生 E2E |
| I16 | frame 尺寸独立于画布/viewport；任何节点不得自动撑满画布；初始 frame 宽高比 = **整页图**（`viewport.w : documentHeight`），不是首屏 viewport 宽高比 | 纯函数 + 几何 E2E |

### 2.9 与版本 pin / follow、工作区的关系

**版本语义（沿用，不改）**：`version > 0` = pin；`0` = follow latest（`lib/board.ts:40-52`、`board.go:126-138` 注释同义）。新增的只有"解析时机"：

| 时机 | pinned (`>0`) | follow (`0`) |
|---|---|---|
| 节点首次可见 | 直接用 `version` 作 resolvedVersion | 调 `artifact_cmd_get` 取 `latest`，成功后才发快照 |
| 板上别处发布 | 不跟随；节点显示 `is-newer` 徽标（已有 `ArtifactNodeView.tsx:320-324`） | 不自动跳（LiveView 计划 Q2 已定，`LIVEVIEW` §12.5）；只提示 + 一键刷新 |
| 本节点发布（design apply） | rebase 到新版本（LiveView 计划 Q5 已定） | rebase（因为就是它自己改的） |
| 版本被 GC | 显示 `version-gone` 占位 | 重新解析 latest |

**工作区边界**：Board 属于某工作区；节点引用的产物必须同工作区。现有命令都带 `workspace` 参数（`artifact:design-apply` 等），新增命令照抄。**新增一条**：`groups[].base` 与所有成员的 `artifactId` 必须属于同一个 workspace，跨工作区引用在**写入时**拒（`WORKSPACE_MISMATCH`），不在读取时容错 —— 否则板一打开就有一半节点是黑洞。

### 2.10 迁移与回滚

| 场景 | 策略 |
|---|---|
| 旧板（schema 1）在新客户端打开 | `boardFromWire` 接受 1 与 2；1 升级为内存中的 2（`groups: []`，节点 `viewport` 缺省） |
| 新板（schema 2）在旧客户端打开 | 旧客户端 `raw.schema !== 1` → 目前整板 null（"文档损坏"）。**改为**：返回可区分的错误 `BOARD_SCHEMA_NEWER` + 文案"这块板由更新版本创建，请更新"，并**只读展示**节点框（不含内容） |
| 写盘策略 | 只有文档真正用到 2 的特性（viewport/groups/variant）时才写 `schema:2`；否则仍写 2（统一），但**不写空 `groups`**（少 4 字节没意义，少一个字段少一处兼容坑）。**决定：统一写 2**，因为 `board.json` 的读方只有本仓库两个实现，统一比双写简单 |
| 回滚 | 关闭 P0 的功能开关后，前端仍能读 2、写 1（`boardToWire` 带 `schemaOverride` 参数，降级时丢弃 groups/variant/viewport 并告警）。代价：回滚会丢分组信息，因此**回滚前必须导出** |
| 白板兼容 | `whiteboard.json` 不受影响（另一条命令面），`boardFromWhiteboard/boardToWhiteboard` 不变 |

---

## 3. 产品体验

### 3.1 节点是"页面窗口"，不是封面

#### 3.1.1 三种取景方式

| 取景 | 定义 | 画面关系 | 何时用 | P0（快照） | P1（live） |
|---|---|---|---|---|---|
| **Responsive**（默认） | 页面按 `viewport.w` 真排版 | 整页快照在 frame 内 contain；不同宽高比只 letterbox（不裁切） | 看"这个宽度下整页长什么样" | ✅ `object-fit: contain` + **整页截图** | ✅ 原生支持 |
| **Fit** | 整页等比缩进 frame | 不重排，纯缩放 | 变体墙缩略、一屏看全 | ✅ `object-fit: contain` | ⚠️ 需缩放原语（§4.4），否则降级 |
| **Fill** | 铺满 frame，超出裁切 | 不重排，裁切 | 卡片式封面、局部细节 | ✅ `object-fit: cover` | ⚠️ 同 Fit，且裁切需 mask |

**产品规则**：快照**默认等比例 contain**，不裁切、不拉伸。拖节点手柄默认只改 `frame`（等比缩放展示），保持设计视口不变；要改"设计宽度"（reflow + 重截）用 `⌥`（Alt）拖拽，或直接换设备预设。这样手机页不会因为把框拉大就悄悄变成桌面布局。

#### 3.1.2 节点上的尺寸信息

节点头部右侧显示 `393×5000 · 整页`（宽来自 `viewport.w`，高来自 documentHeight；不是 `viewport.h`）与 `Fit/1:1` 状态；hot live 时追加 `视口 393×852`。画布缩放 ≠ 1 时追加 `· 62%` 的显示比例（屏幕像素 / CSS 像素）。**不显示 frame 尺寸** —— 用户关心的是"页面多宽"，不是"框多大"。

#### 3.1.3 拖手柄时：reflow 还是缩放（明确回答）

| 操作 | `frame.w/h` | `viewport.w/h` | 页面行为 | 副作用 |
|---|---|---|---|---|
| 拖右下/右中手柄 | 变 | **不变**（保持设计宽度） | **等比缩放快照**（contain，letterbox） | 不重截；只在 dpr 档位变化时换缓存 |
| `⌥` + 拖手柄 | 变 | **跟随变**（= 新的设计宽度） | **reflow** | 保存后重截快照（新 key） |
| `⇧` + 拖 | 按原比例 | 不变 | 等比缩放快照 | 同上 |
| 键盘 `⌥←/→` | 变 8px | 不变 | 等比缩放快照 | 不重截 |
| 换设备预设 | 变（= 预设） | = 预设 | reflow | 立即重截 |
| 画布缩放 `k` | 不变 | 不变 | **不变** | ≥0.85 且 ≤1.15 时 live，否则快照 |

> 这条表是产品与实现的合同：**默认拖手柄 = 改画框并等比缩放快照**；**`⌥` = 改设计宽度并 reflow**。两者必须都有，否则要么裁掉手机页，要么把手机页拉成桌面布局。

#### 3.1.4 缩放档位与 snapshot ↔ live 切换

| 显示比例 `s = frame.w × k / viewport.w` | 节点状态 | 行为 |
|---|---|---|
| `s ∈ [0.85, 1.15]` 且节点是 live 目标 | **live** | 原生视图锚定，可交互 |
| `s ∉ [0.85, 1.15]` | **snapshot** | 显示最近一帧；badge 显示 `62% · 快照`，hover 提示"放大到 100% 可交互" |
| `k < 0.35` | **snapshot（低清）** | 用 dpr=1 的缓存帧，避免解码大图 |
| 节点 `area < 120×120` | **placeholder** | 只画标题条与一个角标，不请求快照 |

**阈值取 0.85/1.15 的理由**：低于 0.85 时 CSS px 与屏幕像素的比例失真已经肉眼可见（1px 边框会变成半像素），高于 1.15 时文字先糊；且这个区间能容纳"100% ± 一次滚轮档位（≈10%）"的手感，避免用户轻轻一滚就掉出 live。

**降级必须可见**：右上角 badge 从 `● LIVE` 变为 `◍ 快照`，点击 badge 直接 `zoom to fit node`（把 k 调到使 s=1）。不允许静默降级（I11）。

#### 3.1.5 快照自适应与热切换（用户确认的最终形态）

**快照显示合同**：

先分清三种缩放，它们不能混：

| 缩放 | 作用对象 | 规则 |
|---|---|---|
| 页面排版宽度 | `viewport.w` | 由设备预设或 `⌥` 拖拽决定；改变它才 reflow + 重截 |
| 节点显示尺寸 | `frame.w/h` | 由用户拖拽/预设决定；快照在 frame 内 `contain` 等比缩放，不改变页面排版 |
| 画布缩放 | 整个 Board（已有能力） | 所有 frame 一起缩放；不重截、不改 viewport |

所以桌面网站首页和手机 App 首页可以并排：

| 产物 | design viewport | 整页快照（示例） | 默认 frame（示例） | 显示比例 |
|---|---|---|---|---|
| 桌面官网 | 1440×900 | 1440×4200（整页） | 360×1050 | 0.25 |
| 手机 App | 390×844 | 390×5000（整页） | 195×2500 | 0.50 |

两个 frame 各自保留**整页宽高比**，**不会有一个自动撑满画布**。用户再放大画布时，两个 frame 一起等比放大；要改某个页面的设计宽度，才用设备预设/`⌥` 改 `viewport`。

**初始 frame 规则**：新增 ArtifactNode 时，先按 `viewport.w` 截整页，量出 `documentHeight`；`frame` 的宽高比默认等于**整页图**（`viewport.w : documentHeight`），展示宽度取一个约 240–400px 的基准，高度按比例自然变长。之后用户可自由改 frame；frame 与整页图比例不同时只 letterbox。

**整页快照合同**：

- 快照按 `viewport.w × documentHeight` 截取，**不是**按 frame 尺寸，也**不是**只截首屏。
- 截图前等 `document.fonts.ready` + 两帧布局稳定；`scrollHeight` 是权威高度。
- 长页预算：沿用 `captureEntryFullPage` 的 16384 边长 / 16M 像素上限；超出时优先**等比降 dpr/缩放整页图**，并在节点角标写「页面过长，已按 N% 缩放」；**绝不静默裁掉下半页**。极端长页才降级为首屏 + 「打开完整页面」入口，并在状态上明确标记。
- `<img>` 用 `width:100%; height:100%; object-fit:contain; object-position:top center`；**禁止 cover**。frame 与整页图比例不同时就 letterbox，绝不再裁掉页面。
- 画布缩放 `k` 只通过父级 CSS `transform` 等比缩放，不重新截图、不改变页面排版。
- 画布缩放跨 0.35 时只切 1x/2x/3x 缓存；跨 0.85/1.15 才切 live/快照（§3.1.4）。
- `frame` 变化（默认拖拽）只缩放快照；`viewport` 变化（设备预设或 `⌥` 拖拽）才重截。

**热切换**：所有节点先显示快照；用户点页面内部（不是头部/边框带）：

1. 若指针移动 < 4px → 选中节点；若 `s ∈ [0.85,1.15]`，在 **120ms** 内把 hot live 从旧节点切到新节点；
2. 若 `s ∉ [0.85,1.15]`：只选中，不挂 live；节点上显示「放大到 100% 可交互」提示，双击页面/点提示才把画布调到 `s=1` 并热切换（不在单击时偷偷改用户的缩放）；
3. 旧节点在切换前**先提交** Design 的未决文本编辑（若有），然后回到最新快照；新节点底下已有快照，不闪白；
4. 若指针移动 ≥ 4px → 按画布拖动节点处理，不触发 hot 切换；
5. 头部/边框带始终是 DOM：拖动、选中、右键、双击 FocusView 都不和页面抢。

**未决编辑**：同一时刻只有一个 hot live，因此只允许一个未提交文本草稿；切换 frame 时自动提交或明确提示，不允许两个 frame 同时挂着未提交 Design 草稿。

**整页快照 vs hot live**：hot live 是**设计视口**（例如 1440×900 / 390×844），不是把原生视图拉成 4000px 高——那会改变 `100vh`、媒体查询和页面布局。用户不进 live 时看整页快照；进 live 后在视口内滚动/编辑，退出或发布后重截整页快照。要"整页同时可交互"只能走 iframe，本期不做。

**快照刷新**：`artifact_published` 到达 → 只清受影响 `(artifactId, version)` 的 snapshot 缓存 → 可见节点 200ms 去抖后重截；不可见节点标记 stale，滚动进视口再截。这样"所有 frame 看起来都是最新的"，但不会为 12 个节点持续跑渲染。


**多元素**：hot live 内可 Shift/框选多个元素，批量改字号/文字色/背景色；一次提交 = 多个 DesignOp = **一个**新版本/一个撤销组。跨 frame 多选不成立（画布选择单位是 frame，页面选择单位是元素）。

### 3.2 多风格 / 多变体

#### 3.2.1 变体从哪来（三个来源，一个模型）

| 来源 | `axis` | 成员关系 | 典型操作 |
|---|---|---|---|
| **同产物多版本（临时对比）** | `style` | 同一 `artifactId`，不同 `version` | 选中节点 →「复制节点」→ 选版本；**只适合短期对比**，长期风格请用独立产物（版本保留 10 个，会被挤掉） |
| **不同产物**（Agent 生成了 3 个方向） | `style` | 不同 `artifactId`，同一 `base` | 「生成 3 个风格」→ 自动落位 |
| **同产物多断点** | `breakpoint` | 同一 `artifactId` + 同一 `version`，不同 `viewport` | 「加断点矩阵」→ 一次建 4 个节点 |
| **风格 × 断点矩阵** | `matrix` | 同一 `base`，N 个 style × M 个 breakpoint 的节点 | 「展开为矩阵」→ 把一维风格组一次性铺成 3×4 |

#### 3.2.2 「生成新风格」工作流（P2，但 P0 就要留出入口）

```mermaid
sequenceDiagram
  actor U as 用户
  participant C as BoardCanvas
  participant S as useBoardStore
  participant B as BoardAsk
  participant A as Agent
  participant G as ArtifactStore(Go)

  U->>C: 选中节点 → 右键「生成 3 个风格」
  C->>S: openVariantGenDialog(nodeId)
  U->>S: 选 3 个 / 手机视口 / 风格提示词(可选)
  S->>B: dispatch(VariantGenIntent)
  B->>A: Ask（带 base ref + viewport + 选区上下文）
  A->>G: artifact_publish ×3（新产物）
  G-->>S: artifact_published 事件（3 次）
  S->>S: 逐个建 VariantNode（frame 按矩阵排布）
  S->>C: 渲染 3 个占位 → 快照
```

**关键约束**：

- 画布**不内置生成逻辑**，只发意图并接收 `artifact_published`。生成质量属于 Agent。
- 意图里必须带 `base`（artifactId/version/entry）+ `viewport` + `count`；不带就是"凭空画"，结果不可用。
- **落位规则**：新变体按 `groups.layout.mode` 追加在最后一个成员右侧，间距 = `layout.gap`（默认 24），并让视口中心对准新节点（若超出屏幕）。
- 生成期间：新节点一创建就进入 `generating` 态（§3.5），先占位、后填快照。**不允许**先生成再一次性插入（用户会以为没反应）。
- 取消：`Esc` 或「取消」→ 已创建但无内容的占位节点删除；已发布的产物**保留**（产物不可撤销，这是既有语义）。

#### 3.2.3 对比模式（Compare）

**触发**：选中一个变体组 → 工具条「对比」；或 `⌥+点击组内第二个节点`。

**表现**：

1. 组内所有成员临时对齐到同一缩放档位（`s=1`），并水平居中；
2. 非组内节点降到 30% 不透明度（不隐藏，保留空间感）；
3. 顶部出现对比条：`暖色 · 卡片流 | 冷色 · 大图 | 编辑感 · 衬线`，hover 高亮对应节点；
4. 对比条右侧有「设为基准」（写回 `groups.base`）、「淘汰」（删除节点，产物留档）；
5. `Esc` 退出对比，恢复原缩放与位置。

**对比模式只允许 1 个 hot live**（I1），其余为最新快照；对比墙本身是"多快照 + 点击热切换"，不追求 4 个同时交互。

#### 3.2.4 命名 / 复制 / 淘汰

| 动作 | 入口 | 行为 | 落盘 |
|---|---|---|---|
| 节点命名 | 双击节点头部标题 / 右键「重命名」 | 内联输入，≤80 字，回车提交 | `artifact.label` |
| 组命名 | 双击组头 | 内联输入，≤80 字，回车提交 | `groups[].title` |
| 复制节点 | 右键 / `⌘D` | 复制节点（同 artifact/version/viewport），label 加 ` 副本`；**不产生新产物**，需要独立演进时走 Agent 生成/另存 | 新节点 + 追加 members |
| 换来源版本 | 右键「版本」菜单（已有） | pin/follow 切换 | `artifact.version` |
| 淘汰 | 右键「淘汰」 | 节点淡出 200ms 后删除；产物不删；提示「产物已保留，可在产物库找回」 | 删节点 + 从 members 移除；**最后一个成员被移除时自动解散组**（不留空组） |
| 设为基准 | 对比条 / 右键 | 写 `groups.base` | `groups[].base` |
| 解散组 | 组头右键 | 删除 groups 条目；节点保留为未分组；**同时清空每个成员的 node.variant**（避免幽灵分组）；不删除产物 | 双向清理 |

#### 3.2.5 与 Board 版本语义的关系

- 变体组是**板内容**的一部分，随 board 发布进版本；回滚板 = 连组一起回滚（用户可预期）。
- 变体的**产物版本**不随 board 回滚：board v12 里的节点仍指向 `art_x@v7`，即使产物已经到 v9。这是"旧文档能复现当时画面"的既有原则（`board.ts:41-45`）。
- 组内"批量换到最新"是一个**显式动作**（右键「全部跟随最新」），不是自动行为。

### 3.3 画布内 Design Mode

#### 3.3.1 入口与三段式

```
选中节点 → [设计] → enabling(握手) → picking(可点选) → 选中元素 → 右栏属性面板 / Ask
```

| 步骤 | 触发 | 视觉 | 可撤销 |
|---|---|---|---|
| 1. 选中 | 单击节点头部或边框带 | 2px accent 选中环 + 8 手柄 | — |
| 2. 进设计 | 工具条「设计」/ `⌘E` / 右键「设计」 | 节点边框变为 1px 虚线 accent + 顶部出现页内胶囊「设计模式 · 点击选择」 | Esc |
| 3. 点选 | 页面内单击 | 元素 2px 高亮 + 面包屑（≤4 段）+ 右栏面板填充 | Esc（清选区）→ Esc（退设计） |

**必须点名的一件事**：进入 design 时**不改变节点的几何**（不放大、不居中、不隐藏邻居）。用户要的是"就地改"，不是"跳到一个编辑器"。若节点当前是快照（`s ∉ [0.85,1.15]`），点「设计」会先把画布调到 `s=1` 并居中该节点（一次 180ms 的 `viewport` 动画），再进入 —— 否则无法保证点击坐标与页面坐标一致。

#### 3.3.2 唯一 active session 的规则

| 场景 | 行为 |
|---|---|
| A 在编辑，点 B 的「设计」 | A 先 `design off`（若 A 有未 apply 的乐观改动 → 弹「放弃 / 应用并切换」二选一）；然后 B 成为 live + editing |
| A 在编辑，双击 B 想进 live | 同上；或按 `⌥` 强制"只预览 B"，A 保持编辑态但不可见 —— **不做**（两个会话会让 Esc/快捷键归属不可推理） |
| A 在编辑，选中 A 内的多个元素 | 允许（多选属于同一会话） |
| A 在编辑，删除 A 节点 | 先 `design off`，再删除；若正在 apply → 阻止删除并提示"正在保存" |
| 关闭板 / 切换板 | 无条件 `design off` + 释放会话（I12） |

#### 3.3.3 Inspector dock 放哪（这是本方案最容易被低估的约束）

**硬约束**：原生 `WebContentsView` 永远在渲染层 DOM 之上，**任何 DOM 浮层都不能覆盖它**（`embed.ts` 的实现方式决定了这一点；`docs/ARTIFACTS_DESIGN_MODE_2026-11-20.md` §13 已把"原生视图遮挡"列为"确定"风险，对策是"工具条占布局，不做覆盖式 UI"）。

因此三种 dock 位置只有一种在 P1 可行：

| 方案 | 是否可行 | 原因 |
|---|---|---|
| A. 悬浮在节点右侧（DOM，绝对定位） | ❌ | 与 live 视图相交时被盖住；不相交时又离得远 |
| B. **复用右栏**（`ArtifactDesignPanel` 原地不动） | ✅ | 右栏本来就是 DOM，永不与画布视图相交；零改动复用全部状态与撤销栈 |
| C. 画布底部抽屉（撑开布局，画布变矮） | ✅（P2） | 需要把 `.board-canvas` 高度让出 280px，并让 live 视图 bounds 跟着变；可用但会挤掉变体墙 |

**P1 选择 B**，并在画布右上角加一个"面板已移到右栏"的轻提示（首次 3 次）。**C 作为 P2 的可选项**，前提是窄屏（<1280）下右栏会遮住画布时才启用。

页内浮层（胶囊、面包屑、hover 高亮）由 `inspector.js` 在**页面内部**绘制，不受此限制 —— 这是它存在的核心价值。

#### 3.3.4 页内能力矩阵（现状 vs 本期）

| 能力 | 现状 | 本期 | 说明 |
|---|---|---|---|
| 点选元素 / 多选 | ✅ | 复用 | 单击、Shift 追加、Alt 层叠循环 |
| 面包屑选父级 | ✅ | 复用 | 最多 4 段 + `…` |
| 文本编辑 | ✅ `setText` | 复用 | 含子元素的元素不允许（`ErrDesignUnsupported`） |
| 颜色 | ✅ `color` / `background-color` | 复用 | 有设计系统时给 token 建议 |
| 字号 / 间距 | ✅ `font-size` / `margin` / `padding` | 复用 | 白名单 5 项（`design_patch.go:49`） |
| 撤销 / 重做 | ✅ inverse ops | 复用 | 每步一个新版本；`⌘Z` / `⇧⌘Z` |
| 定位到源码 | ✅ `data_src` | 复用 | 面板里的 `文件:行` |
| class / 规则级样式 | ❌ | ❌ | D2-B，独立项目 |
| 拖拽移动元素 | ❌ | ❌ | 需要新 op + 布局引擎，明确不做 |
| 多元素批量改 | 部分（`multiOpsOf`） | 复用 + 补齐 | **单 active frame 内** Shift/框选；字号/文字色/背景色 3 项；同属性同值；一次提交=一个版本/一个撤销组；多选不改文本 |
| 跨 frame 同时编辑 | ❌ | ❌ | 明确不做；画布选择单位是 frame，页面选择单位是元素 |
| 评论 / 批注 | ❌ | P2 | 见 §3.3.8 |

#### 3.3.5 编辑时 pan / zoom / 拖拽如何互斥

原生视图会吃掉指针事件，所以必须显式定义"哪块区域归谁"：

```
┌─────────────────────────────────────────┐  ← 节点外框（DOM，可点可拖）
│ ┌─────────────────────────────────────┐ │
│ │  头部 26px：标题/版本/设备/LIVE 徽标  │ │  ← DOM：拖动、双击、右键都在这里
│ ├─────────────────────────────────────┤ │
│ │◄ 8px 边框带（DOM，拖动/选中/右键）   │ │
│ │  ┌───────────────────────────────┐  │ │
│ │  │                               │  │ │
│ │  │   页面（原生视图 / 快照 img）  │  │ │  ← live 时归页面；快照时归画布
│ │  │                               │  │ │
│ │  └───────────────────────────────┘  │ │
│ │                        8px 边框带 ► │ │
│ └─────────────────────────────────────┘ │
└─────────────────────────────────────────┘
```

**手势归属优先级（从高到低）**：缩放/连线端口 > 头部 > 边框带 > 页面 > 画布。

| 手势 | 快照节点 | live（设计关闭） | live（设计开启） |
|---|---|---|---|
| 左键拖页面内部 | 拖动节点 | **滚动页面** | 点选元素（Inspector 接管） |
| 左键拖头部 | 拖动节点 | 拖动节点 | 拖动节点（设计时也允许挪位置，坐标要重算） |
| 左键拖边框带 | 拖动节点 | 拖动节点 | 拖动节点 |
| 滚轮 | 画布平移 | **页面滚动** | 页面滚动 |
| `⌘/Ctrl` + 滚轮 | 画布缩放 | 画布缩放（主进程 `before-input-event` 拦截后转发） | 同左 |
| 空格 + 拖 | 画布平移 | 画布平移（拦截） | 画布平移（拦截） |
| 双指滚动 | 画布平移 | 页面滚动 | 页面滚动 |
| 双指捏合 | 画布缩放 | 画布缩放（需拦截） | 画布缩放 |
| 右键 | 画布上下文菜单 | **页面自己的菜单**（不劫持） | Inspector 菜单（阻断页面菜单） |
| 框选起点在空白处 | 框选 | 框选，且**框选期间隐藏 live 视图**（I8） | 同左 |

**"框选期间隐藏 live 视图"** 是必须的：否则框选矩形遇到视图就被截断，用户会觉得"框选坏了"。隐藏 120ms 内不闪烁（只在 `marquee` 持续 > 80ms 后才隐藏，避免单击误触）。

#### 3.3.6 改完之后发生什么（版本回写）

```mermaid
sequenceDiagram
  participant P as 页面(Inspector)
  participant H as 渲染层
  participant M as 主进程
  participant G as Go bridge
  participant S as useBoardStore

  P->>H: selection(selector, computed, data_src)
  H->>H: 右栏面板填充（chip）
  H->>M: artifact:design-apply {ops, base_version, session_id}
  M->>G: artifact_cmd_design_apply
  G-->>M: {changed, applied, inverse, version: v8}
  M-->>H: ok + version
  H->>S: artifact_published {artifactId, version:8}
  S->>S: 节点 rebase v7→v8（LiveView 计划 Q5）；清快照 key；重新截
  H->>M: 预览重载（新 URL）→ inspector_ready
```

| 结果 | 节点表现 | 文案 |
|---|---|---|
| 成功且字节有变 | 版本号 +1，快照骨架 → 新图（交叉淡入 160ms） | toast「已保存 v8」 |
| 成功但无变化（`changed:false`） | 不动，不发布 | 不提示（避免噪音） |
| 冲突（`VERSION_CONFLICT`） | 显示冲突条（已有 `artifact-design-conflict.css`） | 「别处已更新到 v9，选择保留我的/用新的」 |
| 目标丢失（`OLD_STR_NOT_FOUND`） | 选区清空，面板红标 | 「元素已变化，请重选」 |
| 只读（产物被锁） | 「设计」按钮禁用 + tooltip | 「该产物正被另一个任务使用」 |
| 网络/超时/5xx 失败 | 节点回 `editing`；页面保持旧版本；未提交 op 不写 board | 「保存失败，重试」 |

#### 3.3.7 与 FocusView 的关系（不是替代，是分工）

| | 画布内 Design（本期 P1） | FocusView（已有） |
|---|---|---|
| 目的 | 就地小改、并排比较 | 沉浸式大改、看完整页面 |
| 视口 | 节点大小（通常 393 宽） | 面板大小（可最大化到整窗） |
| 适合 | 改文案/颜色/间距 | 改结构、连改十几处、配合 Ask 长对话 |
| 入口 | 节点工具条「设计」 | 双击节点头部「打开」 |
| 会话 | 同一个 `srcPath`，状态天然连续 | 同左 |

**规则**：从画布进 design，再点「打开」→ 会话**不重建**（同 `srcPath` 复用），只是把视图搬到右栏。反之从 FocusView 返回画布 → 若节点仍可见则回到节点锚定，否则退出 design 并提示。这条规则让"小改→大改"没有断裂感。

#### 3.3.8 评论 / Ask（P2）

- **Ask**：页内选中元素 → `⌘K` 或右栏 Ask 输入框 → 带 chip 派发。已有能力（`BoardAsk` + `artifact_selection`），本期只增加"从画布节点发起的 Ask 上下文"（`boardNodeId`）。
- **评论**：在页面上钉一个点（`x,y` 相对元素 + 文本），存到 board 的 `comments`（**P2 才加 schema 字段，本期不预留**）。评论不阻塞任何操作。

### 3.4 状态机

#### 3.4.1 四条轴 = 3 条基态轴 + 1 条装饰轴（不要做成一条线性状态机）

| 轴 | 取值 | 谁来定 |
|---|---|---|
| `render` | `empty` `placeholder` `loading` `snapshot` `live` `stream` | 渲染会话 |
| `activity` | `idle` `generating` `editing` `publishing` `complete` | 生成/设计/发布事件 |
| `health` | `ok` `stale` `newer` `version-gone` `entry-missing` `offline` `read-only` `error` | 产物、网络与渲染会话 |
| `social` | `none` `hover` `selected` `focused` `multi` | 画布交互 |

**`NodeState = base(render, activity, health)` + `decoration(social)`**。选中是装饰，不是基态 —— 所以"live + selected"是合法的，而"live"和"selected"不该互斥。

> 计数口径：`idle` 与 `ok` 是"无活动/健康"的轴默认值，不单独成为视觉基态；可视觉化的基态 = render 6 + activity 4（generating/editing/publishing/complete）+ health 7（stale/newer/version-gone/entry-missing/offline/read-only/error）= **17**。

> `social.multi` 不是第 4 个装饰态，而是 `selected` 的修饰位（`data-multi=1` + 计数徽标），避免节点同时挂 `selected` 与 `multi` 两套视觉；所以装饰态仍计 3 个。

> 为什么不做成线性状态机：17 个基态两两之间最多 240 条有向边，其中绝大多数非法（"生成中"不可能同时是"版本已回收"）；拆成 3 条基态轴（6×5×8=240 种组合）后，**真正可达的合成态由一条 9 层优先级链裁决**，实现与测试都是线性的。

#### 3.4.2 合成优先级

```mermaid
flowchart TD
  E[error / crashed] --> V[version-gone]
  V --> M[entry-missing]
  M --> O[offline]
  O --> G[generating]
  G --> D[editing / publishing]
  D --> L[live]
  L --> S[snapshot]
  S --> P[placeholder / empty]
```

**取第一个命中的基态**；`social` 与 `activity=complete` 作为叠加层（边框加粗 / 一次性高亮），不改变基态。

#### 3.4.3 状态表（17 个基态 + 3 个装饰态；视觉 / 动效 / 文案 / 动作 / a11y）

| 状态 | 进入 | 退出 | 视觉 | 动效 | 文案 | 可执行动作 | a11y / reduced-motion |
|---|---|---|---|---|---|---|---|
| `empty` | 新建空节点 | 有引用 | 1px 虚线边框 + 居中 `+` | 无 | 「选择产物」 | 点击打开选择器 | `role=button`，label「添加产物」 |
| `placeholder` | 节点过小 / 未请求 | 尺寸恢复 | 标题条 + 斜纹底 | 无 | 节点标题 | 放大、打开 | 斜纹对读屏隐藏 |
| `loading` | 已发快照请求 | 成功/失败 | 斜纹骨架 + 顶部 2px indeterminate 进度 | 1.4s 线性循环 | 「加载中」 | 取消等待（请求仍在后台完成并写缓存，只是不再占用 UI） | `aria-busy=true`；reduced-motion：静态骨架 |
| `snapshot` | 拿到整页图 | 进 live / 换 key | 图片 `contain` + 细边框 | 首次淡入 120ms | `393×5000 · 整页` | 双击进 live、右键菜单 | 图片 `alt="整页预览"` + 节点 label |
| `live` | 视图挂载且档位合格 | 降级/退出 | 无边框（页面自带）+ 左上 `● LIVE` 胶囊 | 呼吸点 2.4s（已有） | `● LIVE` | 滚动、点击、设计、退出 | 胶囊 `aria-live=polite` 只播一次 |
| `selected` | 单击/框选 | 取消选中 | 2px accent 环 + 8 手柄 | 90ms opacity | — | 拖、缩、删、对齐 | `aria-selected=true` |
| `hover` | 指针进入（快照态） | 离开 | 边框提亮到 accent 40% + 右上快捷条 | 90ms | — | 打开/设计/刷新 | 快捷键可达（Tab 到节点） |
| `focused` | Tab / 键盘进入 | 失焦 | 双环（accent + 2px 白） | 无 | — | 方向键微移、回车进 live | `:focus-visible` 必现 |
| `editing` | 进设计并选中元素 | 退设计 | 1px 虚线 accent + 页内胶囊 | 无 | 「设计模式 · 点击选择」 | 属性/文本/撤销 | 页内胶囊 `aria-live=polite` |
| `publishing` | design apply 已发出、回包未到 | 成功/冲突/失败 | 2px accent 环 + 属性面板禁用 + 顶部 1.4s 进度发丝 | 1.4s linear；reduced-motion 静态 | 「保存中…」 | 等待（写已发出，不提供取消） | `aria-busy=true`；失败转 `error`/冲突条 |
| `generating` | 生成意图已派发 | 快照就绪/失败 | 2px accent 环 + 18% 外光晕 + 骨架微光 | **呼吸 1.8s**（§3.5） | 「生成中 · 2/3」 | 取消、查看进度 | `aria-busy=true`；reduced-motion：静态环 + 文案 |
| `stream`（未来） | 帧流会话就绪（`render=stream`） | 停止/降级 | 右下角 `◉ 实时` 小徽标 | 无（帧本身就是动效） | `◉ 实时 12fps` | 降为快照 | 同 live，另需播报一次"实时流已开启" |
| `complete` | 快照/新版本就绪 | 3s 后 | 一次性 1px accent 外扩 | 600ms 一次 | 「已更新 v8」 | — | 用 `BoardLive` 播报一次 |
| `stale` | 当前帧与解析版本不一致（快照过期，或设计选区重定位失败） | 重截/重选/重载 | 节点右上 `⚠` 黄点（非红） | 无 | 「画面待更新」/「选区已失效」 | 刷新、重选 | `role=status` |
| `newer` | 别处发布了新版本 | 刷新/跟随 | 右上 `↑ v9` 徽标（已有 `is-newer`） | 无 | 「有新版本」 | 刷新到新版 | 按钮 label 含版本号 |
| `version-gone` | 版本被 GC | 换版本 | 灰底 + 「v3 已回收」 | 无 | 「版本已回收」 | 切到最新、换版本 | 禁用「设计」，说明原因 |
| `entry-missing` | 入口文件不在 manifest | 换入口 | 灰底 + 文件名 + 「入口不存在」 | 无 | 「入口不存在」 | 换入口、打开产物 | 同上 |
| `offline` | 快照缺失且网络不可用 | 网络恢复 | 云朵断线图标 + 重试 | 无 | 「离线，无法加载」 | 重试 | `role=alert` |
| `read-only` | 产物被锁 / 工作区只读 / 页面不可编辑（capability） | 解锁/能力恢复 | 锁或斜杠图标 + 设计按钮禁用 | 无 | 「只读」+ 具体原因 | 打开、导出 | `aria-disabled=true` + 原因；`blocked` 设计态归到这里 |
| `error` | 视图崩溃 / 加载失败 | 重载 | 红色 1px 环 + 错误行（`role=alert`） | 无 | 「页面崩溃」/「加载失败」 | 重载、退出 live | 播报一次，不重复 |

**颜色纪律**（沿用 `board.css:1169-1174` 的既有口径）：**live 与 generating 只用 `--accent`，不用绿/橙**；`version-gone`/`pruned` 不用红（不是错误）；只有 `error` 用 `--danger`。

#### 3.4.4 `data-state` 契约（给 e2e 与样式）

```html
<div class="board-node"
     data-board-node-id="n_7f3a1c"
     data-state="live"                 <!-- base：上表 17 个基态之一（selected/hover/focused/multi 是装饰态，走单独属性） -->
     data-activity="idle"              <!-- idle|generating|editing|publishing|complete -->
     data-health="ok"                  <!-- ok|stale|newer|version-gone|entry-missing|offline|read-only|error -->
     data-selected="1" data-hover="0" data-focused="0" data-multi="0"
     data-render-mode="live"           <!-- snapshot|live|stream -->
     data-live-state="live"            <!-- 既有：LiveState 原值，便于回查状态机 -->
     aria-busy="false"> ...
```

保留既有属性（`data-board-node-live`、`data-board-node-health`、`data-board-node-newer`、`data-board-node-busy`），**只新增不重命名** —— 现有 e2e 与 CSS 都在用它们。

#### 3.4.5 隐式状态账本（谁拥有、谁派生、不能重复存）

状态表只列了"用户能看到的基态"，但实现里还有多套**有自己生命周期的状态机**。不把它们记账，最后一定会出现"两个 boolean 各说各话"（例如 `live=true` 但 `crashed=true`，或 `dirty` 被当成 `stale`）。

**唯一派生公式**（组件不得各自拼状态）：

```ts
activity = deriveActivity(liveState, generationState, designState)
health   = deriveHealth(artifactHealth, liveState, designState)
render   = deriveRender(renderSession, liveState)
social   = deriveSocial(selectionState, hover, focus, multi)
nodeState = resolveNodeState({ render, activity, health, social })
```

| 状态机 | 值 | owner / 持久化 | 到 NodeState 的投影 | 禁止事项 |
|---|---|---|---|---|
| `BoardDoc` 保存态 | `clean` `dirty` `saving` `save-error` `conflict` | `useBoardStore`，`dirty` 与会话同寿命；其余内存 | **不进 NodeState**；板头 badge / 自动保存指示。编辑后 **1200ms** 自动保存（沿用 `ARTIFACT_SAVE_DEBOUNCE`）；CAS 冲突进 `conflict`，不静默覆盖 | 不得把 `dirty` 映射成节点的 `stale`；不得新增手动保存按钮 |
| 页内文本编辑 | `closed` `contenteditable` `committing` `escape` | `ArtifactDesignPanel` 局部状态，内存 | `contenteditable/committing→editing`；不单独新增 NodeState | 不得把文本编辑态写进 board.json；Esc 先退文本再退设计 |
| 画布浮层/菜单 | `none` `menu` `dialog` `ask` `comment` | `useBoardStore` 的 overlay 计数（已有） | **不进 NodeState**；浮层 > 0 时 hide live 视图（I8），不是缩小/移动 | 不得用 z-index 和原生视图抢层级 |
| Inspector dock | `closed` `open` `resizing` | 右栏/底栏布局状态，内存 | **不进 NodeState**；节点保持 `editing` | 不得与节点相交；相交即被原生视图盖住 |
| `RenderSession` | `idle` `measuring` `stale_wait` `capturing` `ready` `mounting` `live` `crashed` `evicted` | `lib/renderSession.ts`，内存 | `idle→empty/placeholder`；`measuring/capturing→loading`；`stale_wait→stale`；`ready→snapshot`；`mounting→loading`；`live→live`；`crashed→error`；`evicted→snapshot` | `RenderSession` 只管"这一帧怎么来"，不决定是否可编辑 |
| `LiveSession`（既有 13 态） | `idle` `mounting` `loading` `ready` `activating` `live` `editing` `publishing` `reloading` `stale` `pruned` `crashed` `closed` | `lib/liveView.ts`，内存 | `live→live`；`editing→editing`；`publishing/reloading→publishing`；`mounting/loading/activating→loading`；`stale→stale`；`pruned→snapshot`（**不是** `version-gone`）；`crashed→error`；`ready/closed/idle→snapshot` | `pruned` 是"视图被 TTL 回收"，`version-gone` 才是"版本被 GC"；两者不得合并 |
| `DesignSession`（既有 9 态） | `idle` `enabling` `picking` `selected` `sending` `sent` `reloading` `stale` `blocked` | `artifactDesign[srcPath]`，内存；`selection.targets[]` 可多元素但必须同一 frame | `enabling/picking/selected/sent→editing`；`sending/reloading→publishing`；`stale→stale`；`blocked→read-only`；`idle→无活动` | 设计态不得再写一套 `editing` boolean；LiveState 的 `editing/publishing` 优先；跨 frame 多选拒绝 |
| 画布手势 | `idle` `panning` `zooming` `dragging` `resizing` `marquee` `connecting` | `BoardCanvas` 本地 ref / store transient | **不进 NodeState**；`marquee > 80ms` 时隐藏 live 视图；拖动/缩放中的节点保留选中环 | 手势状态不写 board.json，不发 IPC |
| 生成会话（P2） | `idle` `queued` `running` `cancelling` `complete` `failed` `cancelled` | 变体生成 store，内存 | `queued/running/cancelling→generating`；`complete→complete`（3s 瞬态）；`failed/cancelled→` 回 placeholder/snapshot + 一次性错误条（**不是** NodeState error） | 生成失败不能把已有快照删掉；失败不是页面崩溃 |
| 变体组选择 | `none` `member` `group` `compare` `collapsed` | board 文档（`groups[].collapsed`）+ 渲染层选择 | `member→selected`；`group→多个 selected + 组框`；`compare` 是**板级模式**，节点只叠加 `data-dimmed` | 组选中不是新基态；不得新增 `data-state="group"`；compare 不写 NodeState |
| 评论（P2） | `draft` `anchored` `resolved` | board schema 3，**P2 才落盘** | 不参与 NodeState | 本期不预留 schema 字段 |

**互斥与优先级（必须写成 resolver 单测）**：

1. `error` > `version-gone` > `entry-missing` > `offline` > `read-only` > `generating` > `publishing` > `editing` > `live` > `loading` > `snapshot` > `placeholder`。
2. `publishing` 与 `generating` 不能同时是 true；若设计 apply 未回包时又收到生成事件，生成排队而不是叠加呼吸动画。
3. `complete` 是 3s 瞬态，结束后回到当时的基态；它不是持久态。
4. `selected/hover/focused/multi` 只做装饰，不能改变 render/activity/health 的裁决。
5. `dirty`（board 未保存）与 `stale`（画面与版本不一致）是两个维度，不能互相推断。
6. 每个异步状态必须有终态与超时；`loading/mounting/publishing/generating` 不允许永久停留（I11）。

### 3.5 生成态动效规范（"光晕呼吸"的明确方案）

**结论：用光晕呼吸，不用旋转 spinner，不用整卡闪烁。**

| 项 | 规格 | 理由 |
|---|---|---|
| 主视觉 | `box-shadow: 0 0 0 2px accent-border, 0 0 0 7px accent@18%` | 与选中环（2px）同宽，视觉上"比选中更热" |
| 呼吸 | `opacity 0.45 ↔ 0.85`，`1.8s ease-in-out infinite` | 比 live 的 2.4s 快一档，读作"在干活"；>1.5s 不会引起光敏不适 |
| 相位 | `animation-delay: calc(var(--node-i, 0) * -0.45s)` | 一排 3 个节点不同步呼吸，避免整墙频闪 |
| 次视觉（可选 1） | 节点顶部 2px 进度发丝：`translateX(-100%) → 100%`，`1.4s linear infinite` | 表达"有进度但不知道多久" |
| 次视觉（可选 2） | 内容区骨架微光：`background-position 0 → 200%`，`1.6s` | 只在没有旧快照时出现 |
| **同节点最多 2 个动画** | 主视觉 + 1 个次视觉 | 3 个以上会显得"卡住了在乱动" |
| 禁止 | 旋转 spinner 作为主视觉；`filter: brightness` 脉冲；红/绿闪烁；`animation-duration < 1.2s` 的整卡动画 | spinner 读作"加载数据"而非"AI 在生成"；闪烁有光敏风险 |
| reduced-motion | 关掉呼吸与发丝，保留静态 2px 环 + 文案「生成中 · 2/3」 | 信息不丢失，只是不动 |
| 结束后 | `complete` 一次性 600ms 外扩（`box-shadow` 从 7px 到 0），只播一次 | 给"完成"一个明确的句号 |
| 失败 | 环变 `--danger`，停呼吸，出现「重试」 | 失败不该继续"呼吸"假装在干活 |

**与 live 呼吸点的区分**：live 的呼吸点在**左上角 5px 圆点**（`board.css:1205-1211`），生成态的光晕在**整卡边框**。两者同时存在时（正在生成的分支 + 已 live 的基准），用户能一眼分开。

### 3.6 交互细节矩阵

#### 3.6.1 指针

| 手势 | 行为 | 备注 |
|---|---|---|
| 单击节点头部/边框带 | 选中（`⇧` 追加，`⌥` 减选） | 已有 |
| 单击页面内部（快照） | 选中；`s∈[0.85,1.15]` 时热切换为 hot live（移动 < 4px） | 点击不转发给页面，避免误触；缩放越界只选中并提示「放大到 100% 可交互」 |
| 单击页面内部（live，设计关） | 交给页面 | 页面自己处理 |
| 单击页面内部（live，设计开） | 选中元素 | Inspector 接管 |
| 双击头部 | 打开 FocusView | 已有 |
| 双击页面内部（快照） | 缩放到 `s=1` 并热切换 | 与单击分工：单击不抢用户缩放；双击才主动进入交互 |
| 双击页面内部（live） | 交给页面（`dblclick`） | 不劫持 |
| 右键头部/边框带 | 画布上下文菜单 | 菜单项随状态变（§3.6.4） |
| 右键页面内部（快照） | 画布上下文菜单 | 不触发热切换 |
| 右键页面内部（live，设计关） | 页面菜单 | 不劫持 |
| 右键页面内部（live，设计开） | Inspector 菜单 | 阻断页面菜单 |
| 拖头部/边框带 | 移动节点（8px 吸附） | 已有 |
| 拖页面内部（快照） | 移动节点（移动 ≥ 4px） | 与热切换共用 pointerdown，按位移阈值分流 |
| 拖页面内部（live） | 页面滚动/文字选择 | 不劫持 |
| 中键拖 | 画布平移（任意位置） | 新（全局） |
| 长按 500ms（触屏） | 上下文菜单 | 已有模式 |

#### 3.6.2 键盘

| 键 | 作用域 | 行为 |
|---|---|---|
| `Tab` / `⇧Tab` | 画布 | 在节点间移动焦点（`focused` 态） |
| `↑↓←→` | 焦点在节点 | 微移 8px（`⇧` = 1px） |
| `Enter` | 焦点在节点 | 进 live（快照）/ 进设计（live） |
| `Space`（按住） | 画布 | 抓手平移 |
| `⌘/Ctrl + E` | live 节点 | 切换设计模式（输入框聚焦时不劫持） |
| `⌘/Ctrl + Z` / `⇧⌘Z` | design | 撤销/重做（走 inverse ops） |
| `⌘/Ctrl + D` | 选中节点 | 复制节点 |
| `Delete` | 选中节点 | 删除（浮层打开时不生效，已有 `overlayCount`） |
| `Esc` | 见 §3.6.3 | 逐层退出 |
| `⌘/Ctrl + 0` | 画布 | 缩放到 100% |
| `⌘/Ctrl + 1` | 画布 | 缩放到适应全部节点 |

#### 3.6.3 `Esc` 层级（严格顺序，不允许跳层）

```
1. 页内选区存在          → 清空选区（Inspector 内部处理）
2. 设计模式开            → 退出设计（design off，节点仍 live）
3. live 中              → 退出 live（回快照）
4. 有 DOM 浮层（菜单/面板）→ 关浮层（既有 useOverlayOpen 仲裁）
5. 有选中节点            → 清空选区
6. 对比模式              → 退出对比
7. 否则                  → 交给浏览器/输入框默认行为
```

**归属规则**：1–2 由页面内 Inspector 处理（宿主不抢）；3 由主进程 `before-input-event` 捕获后转发渲染层；4–6 由渲染层处理。**同一时刻只有一个处理者**，通过 `designMode ? page : host` 的布尔开关决定。

#### 3.6.4 上下文菜单（随状态变化）

| 状态 | 菜单项 |
|---|---|
| `snapshot` | 打开 / 设计 / 进 live / 版本 / 复制节点 / 加断点矩阵 / 刷新快照 / 删除 |
| `live` | 退出 live / 设计 / 固定版本 / 打开（FocusView） / 刷新 / 删除 |
| `editing` | 退出设计 / 撤销 / 重做 / 打开（FocusView） / 保存状态 |
| `version-gone` | 切到最新 / 换版本 / 打开产物 / 删除 |
| `entry-missing` | 换入口 / 打开产物 / 删除 |
| `read-only` | 打开 / 导出 / 删除（禁用「设计」并说明原因） |
| `generating` | 取消生成 / 查看进度（P2） |
| 变体组成员 | 以上 + 设为基准 / 对比 / 从组移除 / 解散组 |

**不可用项一律保留在菜单里 + `title` 说明原因**（沿用 `docs/DESIGN_WORKBENCH_IMPLEMENTATION_PLAN` §11.1 的"不可用项说明原因"）。

#### 3.6.5 触控板 / 触屏

| 设备 | 手势 | 行为 |
|---|---|---|
| 触控板 | 双指滚动 | 画布平移；指针在 live 节点内 → 页面滚动 |
| 触控板 | 双指捏合 | 画布缩放（`s` 跨阈值时切 live/快照） |
| 触控板 | 轻点 | 同单击 |
| 触屏 | 单指拖 | 画布平移（`pointer: coarse` 下不拖节点，避免误触） |
| 触屏 | 双指捏合 | 画布缩放 |
| 触屏 | 长按 500ms | 上下文菜单 |
| 触屏 | 手柄 | 命中区 24×24（已有 `board.css:1155-1162`） |

#### 3.6.6 多选、对齐与"生成中能不能编辑"

| 场景 | 行为 |
|---|---|
| 框选 / `⇧` 单击多选 | 选中集合；节点显示 2px 环，但**只有最后点的一个**显示 8 手柄（避免 8×N 手柄糊成一片） |
| 多选后拖动 | 整体移动，相对位置不变，8px 吸附 |
| 多选后 resize | 默认**只改 `frame`**（等比缩放展示，不改设计视口）；按住 `⌥` 才同步 `viewport.w`（重排并重截快照）。反过来会一次拖拽把整面变体墙的排版宽度全改掉 |
| 对齐（新增） | 左/水平居中/右/上/垂直居中/下；基准 = 最后选中的节点（或包围盒） |
| 分布（新增） | 水平/垂直等距；≥3 个节点才可用 |
| 一键整理变体组 | 按 `layout.mode` 重排，`gap` 生效；**style 组**统一到 base 的 viewport，**breakpoint/matrix 组**保留各成员自己的断点宽度（只统一 frame 高度/间距，绝不把 390 改成 768） |
| **生成中（`generating`）** | 允许：拖动、缩放、删除、取消生成；**禁止**：进 live、进设计、改版本、复制节点（没有可靠版本可引用） |
| 生成完成后 | 自动落入 `snapshot`，徽标从「生成中 · 2/3」变「已更新」，并播报一次 |

> 为什么"生成中禁止进设计"：此时节点还没有 `resolvedVersion`（产物未发布），DesignSession 的 `base_version` 无值可填，进去只会得到一个必然冲突的会话。

### 3.7 文案（i18n）

所有新增文案进 `desktop/app/src/i18n.ts`，命名空间 `cv.*`（canvas variant），与既有 `bd.*` 并列。**不允许**在组件里写中文（既有 `BoardExport.tsx:42` 的注释解释了为何少数例外存在，新增代码不享受例外）。

| key | zh | en |
|---|---|---|
| `cv.viewport.label` | 视口 | Viewport |
| `cv.viewport.responsive` | 自适应 | Responsive |
| `cv.viewport.fit` | 适应框内 | Fit |
| `cv.viewport.fill` | 铺满裁切 | Fill |
| `cv.state.generating` | 生成中 · {n}/{total} | Generating · {n}/{total} |
| `cv.state.live` | 实时 | Live |
| `cv.state.snapshotHint` | 放大到 100% 可交互 | Zoom to 100% to interact |
| `cv.state.versionGone` | 版本已回收 | Version pruned |
| `cv.state.entryMissing` | 入口不存在 | Entry missing |
| `cv.state.offline` | 离线，无法加载 | Offline |
| `cv.state.readOnly` | 只读 | Read-only |
| `cv.variant.group` | 变体组 | Variant group |
| `cv.variant.compare` | 对比 | Compare |
| `cv.variant.promote` | 设为基准 | Set as baseline |
| `cv.variant.retire` | 淘汰 | Retire |
| `cv.variant.genTitle` | 生成新风格 | Generate variants |
| `cv.variant.genCount` | 生成数量 | Count |
| `cv.design.enter` | 设计 | Design |
| `cv.design.dockMoved` | 属性面板在右侧 | Inspector is in the right panel |
| `cv.design.conflict` | 别处已更新到 v{n} | Updated elsewhere to v{n} |
| `cv.breakpoint.matrix` | 断点矩阵 | Breakpoint matrix |

### 3.8 可访问性

| 项 | 要求 |
|---|---|
| 画布容器 | `role="application"` + `aria-label`（已有），`aria-describedby` 指向一段快捷键说明 |
| 节点 | `role="group"` + `aria-label="{label} · v{n} · {w}×{h}"`，`aria-selected` |
| 状态播报 | 复用 `BoardLive` 的**派生式播报**（`BoardLive.tsx:1-16`）：只播状态**变化**，不逐帧播 |
| 生成态 | `aria-busy="true"` + 播报「开始生成 3 个风格」；完成播报「生成完成 3 个」 |
| live 切换 | 播报「进入实时预览」/「退出实时预览」，不播滚动 |
| 焦点 | live 时焦点进入页面（原生视图拿到焦点）；退出时焦点回到节点（`data-focused`） |
| 对比度 | 所有状态环在亮/暗主题下 ≥ 3:1（非文本 UI 元素）；文字标签 ≥ 4.5:1 |
| reduced-motion | 所有呼吸/发丝/淡入改为立即切换；**信息不以动画承载**（"生成中"仍然有文字） |
| 键盘 | 所有右键菜单项都能通过键盘打开并操作；`Esc` 层级见 §3.6.3 |
| 屏幕阅读器 | live 页面的内容对宿主读屏不可见（原生视图）→ 节点 `aria-label` 必须包含"实时预览，内容在右侧"之类的替代说明 |

---

## 4. 架构方案

### 4.1 现状硬约束（先钉死五条，后面所有取舍都从这里推）

| # | 约束 | 证据 | 后果 |
|---|---|---|---|
| C1 | 原生 `WebContentsView` 合成在窗口 DOM **之上**，不受 CSS `z-index`/`overflow`/`transform`/`border-radius` 影响 | `embed.ts` 全文用 `winRef.contentView.addChildView(view)`（`:385`）；`embed.ts:1472-1474` 注释直接写明"HTML overlay 盖不住原生视图" | 圆角/阴影只能靠"留边 + DOM 画框"近似；任何浮层都要躲开它 |
| C2 | 视图的**排版视口**由 `Emulation.setDeviceMetricsOverride` 显式决定，不随 bounds 自动变 | `embed.ts:973-998`（注释解释了为什么必须显式下发） | 想"缩放页面但不重排"必须另找原语（§4.4） |
| C3 | 现有 `embed:*` 是**单活动视图**模型：`activeId` 一个、`applyViewBounds` 一次设置全部视图 | `embed.ts:963-968,1009-1012` | 不能靠改 `embed:*` 实现"每个节点各自一个矩形" |
| C4 | 视图池上限 12，与浏览器标签共用，且空闲 10 分钟休眠 | `embed.ts:71-80,608-610` | 画布节点若混用，会挤掉用户的浏览器标签 |
| C5 | 预览内容的鉴权是**视图 Cookie + `SameSite=Strict`**，不是 URL token | `preview_host.go:618-636,1088-1103` | iframe 跨站**拿不到** Cookie（生产是 `file://`，见 `main.ts:1031,1085`） |

### 4.2 四条路线

#### 4.2.1 路线 A：原生 `WebContentsView` 逐节点叠层

每个 live 节点一个 `WebContentsView`，bounds = 节点屏幕矩形。

- 能力：真页面、真交互、真滚动、Design Mode 零改动（Inspector 本来就在页面里跑）。
- 缩放/裁切/圆角/阴影：**默认做不到**（C1/C2）。圆角/阴影/裁切恒不可得；"缩放但不重排"要额外原语（§4.4），不是开箱能力。
- 性能/内存：每个视图 ≈ 一个 Chrome 标签（预估 150–250MB）；3 个就 500MB+，且每个都是独立合成层。
- 实现复杂度：中（复用 `createEntry` 的 webPreferences、`toDip`、`alignEntryViewport`）。
- 对现有代码侵入：低（新模块，不动 `embed.ts` 的 `activeId`）。
- 安全：好（可独立 partition、sandbox、导航白名单）。
- **结论**：单节点可行且是 P1 的最优解；多节点不可行（内存 + 无裁切 + 遮挡不可穷举）。

#### 4.2.2 路线 B：画布内 iframe

每个节点一个 `<iframe src="{previewUrl}">`，外层 CSS `transform: scale()`。这也是 `ARTIFACTS_V2` §17.4 给 Design type 画布选的方案（"每画板一个 iframe"+ 外层 transform）。

- 能力：完美合成（圆角/阴影/裁切/z-index/变换全支持）、N 个同屏、滚动天然、DOM 事件天然。
- 缩放/裁切/圆角/阴影：**全部支持**。这是它唯一的、但决定性的优势。
- 致命阻塞（必须先解决 3 件事）：
  1. **鉴权**：`SameSite=Strict` Cookie 在跨站 iframe 里不会发送（C5）→ 必须新增 **URL token**（`?vt=<signed>`），或对 canvas 场景下发 `SameSite=None; Secure`（`127.0.0.1` 在 Chromium 里算可信源，可行但要单独测试）。
  2. **CSP/frame-ancestors**：当前预览响应没有 `frame-ancestors` 限制（等于允许任何父页面），一旦引入 iframe 必须显式加白名单，否则任何网页都能嵌我们的产物。
  3. **Inspector 通信**：页内 Inspector 现在用 `fetch(POST)` 回宿主（同源），在 iframe 里仍然可用；但"宿主 → iframe 内元素定位/滚动到可见"需要新增 `postMessage` 通道（现在走 CDP，iframe 里没有 debugger 句柄）。
- 性能/内存：每个 iframe 预估 80–150MB（跨源会 OOPIF，独立进程）；3–6 个可接受，12 个开始吃力。
- 安全：**变差**——`file://` 父页面 + `http://127.0.0.1` 子框架，`sandbox` 属性可收紧但不能阻止产物页面加载外部资源；需要 `webRequest` 白名单。
- **结论**：**本期不做**。只有未来确实需要"多 frame 同时交互"时才值得；鉴权改造是独立安全项目。

#### 4.2.3 路线 C：离屏渲染 + 帧流

每个 live 节点一个离屏 `BrowserWindow`（`offscreen: true`，已有先例 `artifact-cover.ts:79`），通过 `webContents.on('paint')` 或 `beginFrameSubscription` 拿 `NativeImage`，画到 canvas 的 `ImageBitmap` 上；输入用 `sendInputEvent` 反向注入。

- 能力：完美合成（它就是一张位图）、N 个同屏、缩放/圆角/裁切随便做。
- 性能：每帧 `NativeImage` → `ImageBitmap` 有拷贝成本；**预估** 393×852 下 20–30fps、CPU 常驻 8–15%/节点（须由 P2 的 S2 实测，不得直接写进验收）。
- 事件：`sendInputEvent` 是单向的（无 hover 语义、无 IME 组合、无右键菜单、无拖拽的 drag image），做"可点选元素"够用，做"完整网页交互"不够。
- 复杂度：**高**（帧泵、背压、DPR、失效重绘、光标形状、焦点）。
- 安全：中（离屏窗口同样要 sandbox）。
- **结论**：**本期不做**；只在未来"多 live 同屏"需求上才值得。

#### 4.2.4 路线 D：混合（推荐）

```
┌─────────────────────────── P0 ───────────────────────────┐
│  全部节点 = 视口快照（离屏截图，一次性，非帧流）           │
│  → 零原生视图、零合成问题、可在 2 周内交付                 │
└──────────────────────────────────────────────────────────┘
┌─────────────────────────── P1 ───────────────────────────┐
│  仅"被选中的那一个"节点 = 原生视图锚定（路线 A）           │
│  其余节点 = 快照；缩放档位偏离 1:1 → 自动降级快照          │
└──────────────────────────────────────────────────────────┘
┌──────────────────── 非本期（未来可选） ────────────────────┐
│  对比墙 = 快照 + 单 hot（本期方案）；多 live 才走 iframe    │
│  iframe 需 URL token + frame-ancestors，独立安全项目        │
└──────────────────────────────────────────────────────────┘
```

#### 4.2.5 比较矩阵（12 维）

| 维度 | A 原生叠层 | B iframe | C 离屏帧流 | D 混合（推荐） |
|---|---|---|---|---|
| 同屏 live 数 | 1–2（内存墙） | 6–12 | 4–6（CPU 墙） | **1（本期）** |
| 圆角 / 阴影 / 裁切 | ❌ | ✅ | ✅ | 本期 ❌（单 hot） |
| 任意缩放（不重排） | ❌（需原语） | ✅ | ✅ | 分档 |
| 画布 zoom 跟手 | ❌ | ✅ | ✅（有帧延迟） | 分档降级 |
| 滚动 / 点击 / 表单 | ✅ | ✅ | ⚠️ 合成事件 | ✅ |
| Design Mode（Inspector） | ✅ 零改动 | ⚠️ 需 postMessage | ✅（CDP 仍在） | ✅ |
| 右键菜单 / IME / 拖拽 | ✅ | ✅ | ❌ | ✅ |
| 内存（每实例） | 150–250MB | 80–150MB | 120–200MB | 1×A |
| 首帧 | 350–1200ms | 200–800ms | 600–1500ms | 同左 |
| 实现复杂度 | 中 | 中高 | 高 | 低→中→高 |
| 对现有代码侵入 | 低 | 中（鉴权） | 低 | 低 |
| 安全隔离 | 好 | 中（需 CSP/白名单） | 好 | 好 |
| **结论** | P1 单选 | 未来多 live 才用 | 未来备选 | ✅ 本期单活 |

> 表中内存/首帧/CPU 均为**工程预估**，不是实测。P1 的 S1 与 P2 的 S2 各测一轮后必须把真实数字回填本节；**预估不能作为验收依据**（验收门槛见 §6.4）。

#### 4.2.6 为什么现有 `WebContentsView` 不能"直接搬进画布"

五条，每条都有代码依据：

1. **它不属于画布，属于窗口**。视图挂在 `mainWindow.contentView`（`embed.ts:385`），坐标系是**窗口 client 区**，不是画布世界层。画布有 `translate+scale`（`BoardCanvas.tsx:1522`），窗口没有。要把"世界坐标 → 窗口坐标"算对，必须在**每次几何变化时**把矩阵投影出来（§4.5.1），这不是"搬过去"，是"新增一层几何"。
2. **一个 `activeId`，一次设置所有 bounds**（`embed.ts:1009-1012`）。节点 A 和节点 B 不能同时有各自的矩形 —— 这是现有 API 的结构性限制，不是参数没传。
3. **排版视口是绑在容器上的**（`embed.ts:985-998`）。搬进画布后，"容器"变成节点框，画布一缩放，页面就重排（P-3）。要修就得把 metrics 与 bounds 拆开，这是新能力。
4. **它会盖住画布自己的 chrome**。选择框、手柄、上下文菜单、Ask 停靠条、缩放条全是 DOM；视图在它们上面（C1）。今天在右栏没有这个问题，是因为右栏里除了它没有别的 DOM。
5. **它和浏览器标签抢池子**（C4，12 个上限）。一块板放 6 个变体就会把用户的浏览器标签挤休眠。

**所以 P1 要做的不是"搬"，是"加一层"**：新模块 `electron/liveLayer.ts` + 新 IPC 命名空间 `render:*` + 几何/遮挡/缩放三套仲裁。这也是 D5 的理由。

### 4.3 推荐架构

#### 4.3.1 分层

```mermaid
flowchart TB
  subgraph R["渲染层（React）"]
    BC[BoardCanvas<br/>世界层 transform]
    ANV[ArtifactNodeView<br/>快照/占位/状态]
    LCM[RenderCoordinator<br/>lib/renderCoordinator.ts<br/>可见性/预算/降级决策]
    LSM[useBoardStore.live<br/>LiveSession 13 态]
    DSP[ArtifactDesignPanel<br/>右栏 dock]
  end
  subgraph M["主进程（Electron）"]
    LL[liveLayer.ts<br/>1 个 WebContentsView]
    SN[artifact-snapshot.ts<br/>离屏截图 + 缓存]
    OCC[Occlusion/geometry<br/>anchor → DIP]
    PRX[debugger proxy<br/>targetId 寻址]
  end
  subgraph G["Go bridge"]
    BC2[board_commands.go<br/>schema 2 + BoardOps]
    AC[artifact_commands.go<br/>preview/design_apply]
    PH[preview_host.go<br/>127.0.0.1 + view cookie]
  end
  BC --> ANV
  ANV -->|可见性/尺寸| LCM
  LCM -->|render:open/rect/close| LL
  LCM -->|artifact:snapshot| SN
  LSM --> LCM
  DSP -->|artifact:design-apply| AC
  ANV -->|artifact_cmd_board_save| BC2
  LL -->|加载| PH
  LL -->|注册 target| PRX
  SN -->|请求 URL| AC
```

**职责边界（一句话版）**：

- `RenderCoordinator`（渲染层，纯函数 + 一个 store slice）：决定"这个节点这一帧该用哪种模式"，它不碰 Electron。
- `liveLayer`（主进程）：只负责"把某一个 webContents 放到某个矩形上"，不决定该不该放。
- `artifact-snapshot`（主进程）：只负责"给定 key 产出一张图"，不关心谁要。
- Go bridge：只负责"文档与版本的真相"，不关心渲染。

#### 4.3.2 live budget / LRU / 降级阶梯

| 资源 | 上限 | 满了怎么办 |
|---|---|---|
| 同时 live 节点 | **1**（P1/P2；热切换） | 新的请求踢掉旧的（切换语义），旧的回快照 |
| live 视图池 | 1 个（常驻），切换时复用同一 `WebContentsView` | 换 URL（同源导航）比销毁重建快 3–5 倍 |
| 快照并发 | 2（主进程 2 个离屏窗口） | 排队，队列按"可见优先级"排序 |
| 每节点在途快照 | 1（inflight 去重，沿用计划 §4.3 的模式） | 复用同一个 Promise |
| 内存快照 | 按**解码字节** LRU，预算 ≤ 400MB（full 默认 1x；裸条目数不再作为常量） | 淘汰最久未见；当前板可见节点 pin |
| 磁盘快照 | 200/产物，2GB 全局；整页图用 JPEG/WebP | LRU（跳过被当前板引用的键） |
| 帧流（未来，不在本期） | 4 节点 × 12fps | 超出降为快照 |

**降级阶梯（永远从这里选，不许发明新的）**：

```
live ──(档位越界/遮挡/超预算/崩溃)──► snapshot@1x ──(缺失)──► snapshot@0.5x ──(失败)──► skeleton ──(失败)──► placeholder + 错误行
```

每一级都要有 badge 或文案（I11）。

#### 4.3.3 渲染生命周期

```mermaid
stateDiagram-v2
  [*] --> idle
  idle --> measuring: 节点进入视口 & area≥120×120
  measuring --> capturing: 组 key（含 resolvedVersion）
  measuring --> stale_wait: version 解析失败
  capturing --> ready: 命中/写入缓存
  capturing --> failed: 超时(20s)/空图/超大
  ready --> mounting: 被选中 & s∈[0.85,1.15] & 预算允许
  mounting --> live: 视图 DOC_COMMITTED
  mounting --> ready: 失败/超时 → 回快照
  live --> ready: 降级(档位/遮挡/取消选中)
  live --> crashed: PROCESS_GONE
  crashed --> mounting: 重载
  ready --> capturing: key 变(版本/视口/主题)
```

**关键时序（切换 live 目标，必须防抖）**：

1. 用户点 B → store 先 `exitLive(A)`（A 立刻回快照，视觉不闪：快照本来就在下面）；
2. `render:rect` 把视图移到 B 的矩形（同一视图换位置，不重建）；
3. 若 B 的 `srcPath` 与 A 不同 → `loadURL(B)` + `alignViewport(viewport)`；
4. `DOC_COMMITTED` → `live`；此前 B 显示快照（不是空白）；
5. 期间 `epoch+1`，旧回包一律丢弃（复用 `LiveSession.epoch` 的既有做法，`liveView.ts:41-47`）。

#### 4.3.4 缓存键与失效矩阵

| 变化 | key 变？ | 处理 |
|---|---|---|
| `resolvedVersion` 变（follow 解析到新版 / design apply 升版） | ✅ | 新 key，旧图保留（LRU） |
| `viewport.w/h` 变（拖手柄、换预设） | ✅ | 新 key；节流 200ms，松手才请求 |
| `dpr` 变（缩放跨档） | ✅ | 用 1x/2x/3x 三档，**不做连续 DPR** |
| `entry` 变 | ✅ | 新 key |
| `scheme` 变（系统亮/暗） | ✅ | 全板失效一次（可接受，频率低） |
| `frame.w/h` 变（纯显示） | ❌ | 只改 CSS，不请求 |
| 画布缩放 `k` 变 | ❌（仅显示） | 跨过 0.35 时切 1x/2x 缓存 |
| 板上别处发布（节点是 pinned） | ❌ | 只亮 `is-newer` 徽标 |
| 产物被删除 | ✅（不可用） | 节点进 `version-gone`，不请求 |
| 工作区切换 | ✅（整体） | 清空内存缓存 + `render:close` |

**写失效（write-through）**：`artifact_published` 事件到达 → 对受影响的 `(artifactId)` 清 `covers`（已有 `dropCovers`，`useBoardStore.ts:1867`）+ 清快照索引里该 artifact 的 **旧版本**条目（新版本本来就没图）。

#### 4.3.5 快照服务的接口（伪代码，不写实现）

```ts
// electron/artifact-snapshot.ts（新）
export interface SnapshotRequest {
  workspace: string
  artifactId: string
  version: number          // 必须是 resolvedVersion > 0
  entry: string
  viewport: { w: number; h: number; dpr: 1 | 2 | 3; fit: 'responsive'|'fit'|'fill'; capture?: 'viewport'|'full'; scrollY?: number }
}

export interface SnapshotResult {
  ok: true
  dataUrl: string          // 渲染层直接 <img src>
  path: string             // <ws>/.artifacts/<id>/v<N>/snapshots/<hash>.png
  width: number; height: number; bytes: number
  hash: string
  cached: boolean
  elapsedMs: number
} | { ok: false; code: SnapshotErrorCode; message: string }

export function snapshotKey(req: SnapshotRequest, scheme: 'light'|'dark'): string
export function captureSnapshot(req: SnapshotRequest, resolveUrl: () => Promise<string>): Promise<SnapshotResult>
export function pruneSnapshots(workspace: string, budgetBytes: number): Promise<{ removed: number; freedBytes: number }>
```

**复用而非重写**：`artifact-cover.ts` 的 `capturePageToFile` 已经支持任意 `width/height`、PNG→JPEG 兜底、字节上限（`:58-153`）。快照服务只需：① 传 `viewport` 而不是 640×400；② 把结果同时返回 `dataUrl`；③ 加 key/索引/LRU。**不新建截图管线**。

**不要沿用 cover 的 120KB 上限**：现有 `COVER_MAX_BYTES = 120 * 1024`（`artifact-cover.ts:24`），而整页 393×5000@1x 的 WebP 通常 ~0.6–2MB（PNG 更大）。若直接复用同一上限，快照会被自动降级成 JPEG(q=80)，文字与 1px 边框先糊 —— 用户第一眼就会觉得"画质差"。**整页快照单独设 ≤8MB、优先 WebP/JPEG**；超限先降 dpr/缩放整页，不裁下半页（§4.6.8）。

**离屏窗口的复用**：现有 `artifact-cover` 每次新建一个 `BrowserWindow`。批量（9 节点墙）时改为**2 个常驻离屏窗口**轮转（loadURL → 等 `did-finish-load` + 一帧 rAF → `capturePage` → 复用）。这把 9 次冷启动从 ~9×600ms 压到 ~2.5s。

### 4.4 缩放问题（本方案最大的技术不确定性）

#### 4.4.1 三个候选原语

| 原语 | 语义 | 会不会重排 | 风险 | 验证成本 |
|---|---|---|---|---|
| `Emulation.setDeviceMetricsOverride({width,height,deviceScaleFactor})` | 直接指定排版视口 | 会（这就是"指定视口"） | 与 bounds 不等时**只裁切不缩放**（推测） | 低 |
| `webContents.setZoomFactor(z)` | 1 CSS px = z DIP | 会（CSS 视口 = bounds/z），但与 metrics override 冲突 | 与 C2 的显式 metrics 互相覆盖 | 低 |
| `Emulation.setPageScaleFactor(s)` | 捏合缩放，视觉视口缩放 | **不会**（这是它的定义） | 视觉视口语义、`position:fixed` 跟随、页面可能感知 | 中 |
| `Emulation.setDeviceMetricsOverride({..., scale})` | CDP 的 "scale to apply to resulting view image" | 不会 | 命令支持度/平台差异 | 中 |

> **诚实标注**：上表里"会不会重排/是否只裁切"有两条是**基于 Chromium 语义的推断，本仓库没有实测**。所以 P1 必须有一个 0.5–1 天的 spike 把它变成事实，而不是把推断写进代码。

#### 4.4.2 Spike S1（P1 第 1 周，0.5–1 天，产出判定表）

```ts
// debug/spike-live-scale.mjs（一次性脚本，不进主链路）
// 对同一个 preview URL 依次：
//  1) metrics={w:393,h:852}, bounds=393×852  → 基准截图 A
//  2) metrics={w:393,h:852}, bounds=196×426  → 截图 B
//  3) metrics={w:393,h:852}, bounds=196×426 + setZoomFactor(0.5) → 截图 C
//  4) metrics={w:393,h:852}, bounds=196×426 + setPageScaleFactor(0.5) → 截图 D
//  5) metrics={w:393,h:852,scale:0.5}, bounds=196×426 → 截图 E
// 判定：
//  · B 若 = A 的左上角裁切（且无缩放）→ 证明"只裁切"，A 路线必须降级
//  · C/D/E 中谁 ≈ A 的等比缩小（SSIM > 0.95）且 media query 未变（读 getComputedStyle 的 display）
//    → 那个就是 P1 的缩放原语
//  · 全都失败 → P1 采用"仅 s∈[0.85,1.15] 允许 live"的保守策略（产品已接受）
```

**S1 的产出是一张表**：`原语 × 是否等比 × 是否重排 × 是否清晰 × 是否稳定`。这张表决定 P1 的 `s` 阈值是 `[0.85,1.15]` 还是 `[0.2,5]`。

#### 4.4.3 阈值策略（无论 S1 结果如何都能落地）

| S1 结果 | `s` 允许范围 | 用户体验 |
|---|---|---|
| 找到可用原语 | `[0.2, 5]` | 缩放时页面跟着缩，随时可交互 |
| 只有部分原语（有伪影） | `[0.6, 1.6]` | 轻微缩放可用，极端缩放降级 |
| 全部失败 | `[0.85, 1.15]` | 只有"接近 100%"可交互；其余快照 + 一键回 100% |

**产品承诺不变**：任何时候点节点都能"回到 100% 并可交互"（`⌘0` 或点 badge）。这让最差情况也只是"多点一下"，不是"用不了"。

### 4.5 几何、锚定与遮挡

#### 4.5.1 锚点矩形（世界坐标 → 屏幕 → DIP）

```
renderer:  node.frame (世界) ──worldToScreen──► rect_css (视口内 CSS px)
                                                   │ getBoundingClientRect 的同一坐标系
                                                   ▼
main:      rect_dip = rect_css × window.webContents.getZoomFactor()
           view.setBounds(rect_dip)  // 必须是整数，且 clamp 到 client 区
```

- 已有先例：`embed.ts:697-706` 的 `toDip(win, rect)` 用 `webContents.getZoomFactor()` 换算；`BoardExport.tsx:114-116` 已经在用 `.board-canvas` 的 `getBoundingClientRect()` 算导出矩形。**复用同一套换算，不新造**。
- **必须 clamp**：`capturePage` 对越界矩形不报错、只给残缺图（`main.ts:1768-1771` 的注释）；`setBounds` 越界则会把视图画到别的窗口区域上。所以 `rect_dip` 必须先与 `mainWindow.getContentBounds()` 求交，**交集为空 → `setVisible(false)`**。
- **必须整数化**：非整数 bounds 会导致 1px 抖动（尤其在高 DPI）。所有换算最后 `Math.round`。

#### 4.5.2 遮挡仲裁（DOM 浮层 vs 原生视图）

```ts
// 渲染层：任何会与节点相交的浮层，打开时把"被遮挡的节点集合"上报
useEffect(() => {
  if (!open) return
  const r = panelRef.current?.getBoundingClientRect()
  useBoardStore.getState().setOccluder('ask-dock', r ?? null)
  return () => useBoardStore.getState().setOccluder('ask-dock', null)
}, [open])
```

规则（与 I8 一致）：

| 情况 | 处理 |
|---|---|
| 浮层与当前 live 节点矩形相交 | **隐藏 live 视图**（`setVisible(false)`），节点回快照；关闭浮层后 120ms 恢复 |
| 浮层只与快照节点相交 | 什么都不做（DOM 本来就盖得住） |
| 框选进行中（>80ms） | 隐藏 live 视图（§3.3.5） |
| 窗口失焦 / 最小化 | 隐藏（省电，避免后台合成） |
| 板被切换到别的板 | `render:close`（不是 hide） |

**已有半套机制**：`lib/boardOverlay.ts` 的 `overlayCount()` 已经在做"浮层打开时画布不抢键"。本期把它扩展成"浮层矩形登记"，**不新建第二个仲裁器**。

#### 4.5.3 DPR 与清晰度

| 画布显示比例 `s` | 取哪档快照 | 理由 |
|---|---|---|
| `s < 0.35` | dpr=1 | 缩略图，省内存 |
| `0.35 ≤ s < 1.2` | dpr=2 | 主流档，`393×852@2` = 786×1704 |
| `s ≥ 1.2` | dpr=3（若无则 2 + `image-rendering: auto`） | 放大时仍然清晰 |
| live 视图 | 固定 `deviceScaleFactor: 1`（与现有 `embed.ts:993` 一致）+ 由 Chromium 自身按屏幕 DPR 光栅化 | 不需要我们管 |

**不要做连续 DPR**（如 1.37）：缓存会爆炸，收益是 0。

#### 4.5.4 同步节流

- 画布 pan/zoom 每帧都会改节点的屏幕矩形 → **不能每帧 IPC**。
- 规则：`requestAnimationFrame` 合并 + 16ms 最小间隔 + 只在 `rect` 变化 > 1px 时发。
- 视图移动本身在主进程是同步的（`setBounds`），所以"跟手"取决于 IPC 频率；实测 60fps 下每 2 帧一次（30Hz）已经跟得住，且省一半 IPC。
- **缩放结束后补一次精确同步**（`wheel` 停止 120ms 后），避免累积误差。

### 4.6 协议

#### 4.6.1 命名与命名空间

| 命名空间 | 归属 | 用途 |
|---|---|---|
| `embed:*` | 已有 | 浏览器标签 / 右栏预览；**本期不改** |
| `render:*` | **新增** | 画布内的 live 视图（1 个） |
| `artifact:*` | 已有 | 产物 CRUD / 预览 URL / design apply / 截图 |
| `artifact:snapshot*` | **新增** | 视口快照（单张 / 批量 / GC） |
| `artifact_cmd_*` | 已有 | bridge 命令 |

#### 4.6.2 `render:*`（新增）

```jsonc
// invoke  render:open
{
  "boardId": "art_board01",
  "nodeId": "n_7f3a1c",
  "srcPath": "artifact:art_1a2b3c4d@7",
  "url": "http://127.0.0.1:54321/ws/art_1a2b3c4d/7/<sig>/artifacts/landing/index.html?e=1732",
  "viewport": { "w": 393, "h": 852 },
  "rect": { "x": 812, "y": 96, "width": 393, "height": 852 },   // CSS px，视口坐标
  "interactive": true,
  "occluded": false
}
// reply
{ "ok": true, "sessionId": "rl_01J...", "state": "mounting", "viewId": "lv1" }
{ "ok": false, "code": "LIVE_SCALE_OUT_OF_RANGE", "message": "显示比例 0.42 超出可交互范围" }
```

```jsonc
// send（高频，无回包）  render:rect
{ "sessionId": "rl_01J...", "rect": { "x": 812, "y": 96, "width": 402, "height": 871 },
  "scale": 1.02, "visible": true, "occluded": false }

// invoke  render:close
{ "sessionId": "rl_01J..." }
// reply
{ "ok": true }

// event  主进程 → 渲染层（webContents.send）
{ "type": "render:state", "sessionId": "rl_01J...", "state": "live",
  "viewId": "lv1", "reason": null, "at": 1732000000000 }
{ "type": "render:state", "sessionId": "rl_01J...", "state": "crashed",
  "reason": "PROCESS_GONE", "detail": "render-process-gone: killed" }
```

**契约**：

- `render:open` 幂等：同 `(boardId,nodeId,srcPath)` 重复调用 → 复用会话，返回同一 `sessionId`（`epoch` 不变）。
- 同板已有 live 且目标不同 → 主进程**不**自动切换（切换是渲染层的策略），返回 `LIVE_BUSY` + 当前 sessionId。
- `render:rect` 必须容忍乱序：带 `seq` 单调递增，主进程丢弃 `seq <= last`。
- `render:close` 幂等：已关闭返回 `{ok:true}`。

#### 4.6.3 `artifact:snapshot*`（新增）

```jsonc
// invoke  artifact:snapshot
{
  "workspace": "/Users/u/ws",
  "artifactId": "art_1a2b3c4d",
  "version": 7,
  "entry": "artifacts/landing/index.html",
  "viewport": { "w": 393, "h": 852, "dpr": 1, "fit": "responsive", "capture": "full" }
}
// reply
{ "ok": true, "path": ".../snapshots/9f2c1a3b-393x5000@1.webp", "url": "hai-media://...",
  "width": 393, "height": 5000, "documentHeight": 5000, "bytes": 612000, "hash": "9f2c1a3b", "cached": false, "elapsedMs": 812 }
{ "ok": false, "code": "SNAPSHOT_TIMEOUT", "message": "截图超时（20s）" }

// invoke  artifact:snapshot-batch
{ "workspace": "...", "requests": [ /* SnapshotRequest[]，≤ 24 */ ], "concurrency": 2 }
// reply
{ "ok": true, "results": [ { "ok": true, ... }, { "ok": false, "code": "ENTRY_MISSING" } ] }

// invoke  artifact:snapshot-gc
{ "workspace": "...", "budgetBytes": 2147483648 }
// reply
{ "ok": true, "removed": 42, "freedBytes": 91234567 }
```

**校验**：`version > 0`（快照不允许 follow —— 解析是调用方的事，避免"截了 latest 却标成 v0"）、`entry` 必须在该版本 manifest 里（否则 `ENTRY_MISSING`）、`viewport.w/h` 在 §2.2 范围内。

#### 4.6.4 bridge 命令（Go）

| 命令 | 变更 | 说明 |
|---|---|---|
| `artifact_cmd_board_get` | **改** | 接受 schema 1/2；返回 `{doc, version, schemaUpgraded}` |
| `artifact_cmd_board_save` | **改** | 写 schema 2；校验 groups 一致性；`base_version` CAS 已有（`board_commands.go:93-102`） |
| `artifact_cmd_board_apply` | **改** | 新增 op（见下） |
| `artifact_cmd_preview` | 不改 | 已在用 |
| `artifact_cmd_design_apply` | 不改 | 已在用（`main.ts:2635`） |
| `artifact_cmd_get` | 不改 | 解析 latest 用 |

**新增 BoardOps**（供前端与 Agent 共用，`board_ops.go`）：

```jsonc
{ "op": "setNodeViewport", "nodeId": "n_7f3a1c",
  "viewport": { "w": 393, "h": 852, "dpr": 1, "fit": "responsive", "capture": "full" } }
{ "op": "setNodeLabel", "nodeId": "n_7f3a1c", "label": "暖色 · 卡片流" }
{ "op": "setVariantCoord", "nodeId": "n_7f3a1c", "style": "warm", "breakpoint": 390 }
{ "op": "addArtifactNode", "node": { "id": "n_...", "frame": {...}, "artifact": {...},
  "variant": { "groupId": "vg_home", "style": "warm" } } }
{ "op": "createVariantGroup", "group": { "id": "vg_home", "title": "首页 · 风格",
  "axis": "style", "layout": { "mode": "row", "gap": 24 }, "base": {...}, "members": [] } }
{ "op": "addGroupMember", "groupId": "vg_home", "nodeId": "n_..." }
{ "op": "removeGroupMember", "groupId": "vg_home", "nodeId": "n_..." }
{ "op": "setGroupBase", "groupId": "vg_home", "base": { "artifactId": "...", "version": 7, "entry": "..." } }
```

**为什么给 Agent 也要 op**：`board_apply` 已是 Agent 工具（`docs/DESIGN_WORKBENCH_IMPLEMENTATION_PLAN` §6.1）。Agent 生成完 3 个风格后，必须能**原子地**建组+落位，否则会出现"3 个节点建了但组没建"的半成品。

#### 4.6.5 错误码（新增部分）

| code | 场景 | 可恢复 | 用户文案 |
|---|---|---|---|
| `BOARD_SCHEMA_NEWER` | 读到更高 schema | 升级客户端 | 「这块板由更新版本创建」 |
| `VARIANT_GROUP_INVALID` | 组/成员不一致 | 改文档 | 「变体组数据不完整」 |
| `VIEWPORT_UNSUPPORTED` | 视口超范围 | 改预设 | 「这个尺寸暂不支持」 |
| `LIVE_BUSY` | 已有 live 会话 | 切换 | 内部用，不展示 |
| `LIVE_SCALE_OUT_OF_RANGE` | 档位越界 | 缩放回 100% | 「放大到 100% 可交互」 |
| `LIVE_MOUNT_TIMEOUT` | 8s 未提交文档 | 重试 | 「页面打开超时」 |
| `SNAPSHOT_TIMEOUT` | 20s | 重试 | 「截图超时，点重试」 |
| `SNAPSHOT_TOO_LARGE` | 超过字节上限 | 降 dpr | 「图片过大，已降清晰度」 |
| `SESSION_STALE` | epoch 不匹配 | 自动重发 | 不展示（内部） |
| `DESIGN_READONLY` | 产物锁 | 解锁 | 「产物只读」 |

沿用既有码：`NOT_FOUND` / `VERSION_GONE` / `ENTRY_MISSING` / `ENTRY_OUTSIDE` / `VERSION_CONFLICT`（`board_commands.go:70`）。

#### 4.6.6 超时 / 幂等 / 校验

| 操作 | 超时 | 幂等键 | 校验 |
|---|---|---|---|
| `artifact:snapshot` | 20s | `snapshotKey`（inflight 去重） | workspace / version>0 / entry∈manifest / viewport 范围 |
| `artifact:snapshot-batch` | 60s | 每项各自 key | 同上 + 上限 24 项 |
| `render:open` | 8s（到 `DOC_COMMITTED`） | `(boardId,nodeId,srcPath)` | `srcPath` 必须是 `artifact:` 前缀且命中预览源 |
| `render:rect` | 无（send） | `seq` 单调 | rect 有限、clamp |
| `render:close` | 3s | `sessionId` | — |
| `board_save` | 20s | `base_version` CAS | schema 2 全量校验 |
| `design_apply` | 15s | `(srcPath, base_version, ops)` | 已有（服务端白名单 `design_patch.go:49`） |

#### 4.6.7 事件（主进程 ↔ 渲染层）

| 事件 | 方向 | payload |
|---|---|---|
| `render:state` | main → renderer | `{sessionId, state, reason?, viewId?, at}` |
| `render:focus` | main → renderer | `{sessionId, focused: boolean}`（视图抢/失焦点，用于 Esc 归属） |
| `artifact_published` | bridge → renderer | 已有 |
| `artifact_selection` / `_consumed` | bridge → renderer | 已有 |
| `artifact_inspector` | bridge → renderer | 已有 |

#### 4.6.8 截图与帧流格式

| 项 | 规格 | 理由 |
|---|---|---|
| 快照格式 | 视口快照：PNG；整页快照：**WebP(lossless) 优先**，> 8MB 才降 dpr/缩放，最后 JPEG(q=85) | 整页 PNG 可能几 MB；WebP 在文字/1px 边框上比 JPEG 好，体积可控 |
| 传输 | 小图（≤1.2MB）可 `data:`；整页图返回**落盘 path + `hai-media://` URL**，`<img>` 直接引用 | 整页 8MB 再 base64 过 IPC 会卡顿；复用现有 media scheme，避免新协议 |
| 尺寸 | `viewport.w*dpr × documentHeight*dpr`；长边上限 16384、总像素上限 16M。超限先缩放整页，不截断 | 整页高度是图高，不是视口高；截断=局部截图，违反产品要求 |
| 文件名 | `<sha1(key) 前 16 位>-<w>x<documentHeight>@<dpr>.<ext>` | 可读、可去重、不含用户输入 |
| 帧流（未来） | `webContents.on('paint')` 的 `NativeImage` → `toBitmap()` → 渲染层 `createImageBitmap` → `canvas.drawImage`；**不跨 IPC 传图**，用 `MessagePort` 传 `ArrayBuffer` | 60fps 下每帧 base64 过 IPC 必然掉帧；`ArrayBuffer` 可转移（零拷贝） |
| 帧率 | 空闲 6fps、交互 15fps、静止 0fps（停帧） | 帧流是"看着像活的"，不是"视频" |
| 背压 | 上一帧未消费则丢弃本帧（只保留最新） | 宁可掉帧，不可堆积 |

### 4.7 会话 id 与生命周期

| id | 由谁生成 | 生命周期 | 存在哪 |
|---|---|---|---|
| `sessionId`（`rl_*`） | 主进程 `liveLayer` | `open` → `close`；切节点**不换 id**（换 rect/URL） | 主进程 Map + 渲染层 `RenderSession.live` |
| `epoch` | store | 每次切目标/换版本 +1 | `LiveSession.epoch`（已有） |
| `viewId`（`lv1`） | 主进程 | 视图池唯一，跨会话复用 | `liveLayer` |
| `RenderSession.id`（`rs_*`） | 渲染层 | 节点可见期间 | store（非持久） |
| `srcPath` | 已有 `artifactSrcPath()` | 随版本变 | `artifactTab.ts:21` |
| `sid`（设计会话） | 已有 | 随会话变 | `artifactDesign[srcPath].sid` |
| `ref_id`（选区） | 渲染层 | 随 chip 变 | 已有协议 |

**释放路径（I12）**：节点删除 / 板关闭 / 板切换 / 窗口关闭 / 崩溃 —— 五条路径都必须走到 `render:close`，由 `useEffect` 清理 + store 的 `closeBoard` 兜底双保险。

### 4.8 安全

| 面 | 措施 | 与现状的关系 |
|---|---|---|
| 进程隔离 | live 视图用**独立 partition** `persist:gocode-artifact-live`，`sandbox:true`、`contextIsolation:true`、`nodeIntegration:false` | 现有 `embed` 用 `persist:gocode-browser`（`embed.ts:67`），与浏览器共用；新层必须分开 |
| 导航 | `will-navigate` 只允许预览源（`http://127.0.0.1:<port>/`）；`setWindowOpenHandler` 一律 `deny` | 新增 |
| 权限 | `session.setPermissionRequestHandler` 全部拒绝（摄像头/麦克风/通知/剪贴板写） | 新增 |
| CDP | live 层只允许 3 条命令：`Emulation.setDeviceMetricsOverride`、`Page.addScriptToEvaluateOnNewDocument`、`Runtime.evaluate`；**不**开放 `debugger-proxy` 给页面侧 | 现有 `embed:debugger-proxy` 是通用通道（`main.ts:3556`），新层不加宽 |
| 内容 | 产物 HTML 是**不可信数据**（同 `ARTIFACTS_DESIGN_MODE` §10） | 不变 |
| 跨工作区 | 所有命令带 `workspace`；`artifact:snapshot` 校验 `artifactId` 属于该 workspace；组/base 引用同 workspace | 新增校验 |
| 快照落盘 | 0600；只在 `<ws>/.artifacts/` 内；文件名用 hash（不含用户输入） | 沿用 cover 的约定（`store.go:1013`） |
| 注入 | 不给页面注入任何我们自己的脚本（Inspector 是**预览宿主注入**，走 `Page.addScriptToEvaluateOnNewDocument`，与现有 design 一致） | 不变 |

### 4.9 文件级改动清单

**Go（`artifacts/`）**

| 文件 | 改动 | 责任 |
|---|---|---|
| `artifacts/board.go` | `boardSchema=2`；新增 `BoardViewportSpec` / `BoardVariantRef` / `BoardVariantGroup`；`ValidateBoardDoc` 加 groups 一致性；接受旧 schema | 数据模型 owner |
| `artifacts/board_ops.go` | 新增 8 个 op 的解析与应用；op 级错误码 | 同上 |
| `artifacts/board_test.go` `board_ops_test.go` | schema 1↔2、groups 校验、每个 op 的正反例 | 同上 |
| `artifacts/store.go` | 无需改（可考虑快照目录的自检忽略规则，避免 `reconcile` 把 `snapshots/` 当异常） | 需确认 |

**Go（`desktop/bridge/`）**

| 文件 | 改动 | 责任 |
|---|---|---|
| `board_commands.go` | get/save 支持 schema 2；`BOARD_SCHEMA_NEWER` 映射；`base_version` 冲突文案 | bridge owner |
| `command_registry.go` | 若新增命令（大概率不需要，快照在 Electron 侧） | 同上 |
| `board_commands_test.go` | schema 2 往返、旧客户端拒收、并发 CAS | 同上 |

**Electron（`desktop/app/electron/`）**

| 文件 | 改动 | 责任 |
|---|---|---|
| `artifact-snapshot.ts`（**新**） | key、缓存、索引、LRU、离屏窗口池、批量 | 预览/截图 owner |
| `artifact-cover.ts` | 抽出可复用的 `capturePageToFile` 选项（若需要）；**不改默认行为** | 同上 |
| `liveLayer.ts`（**新**） | 单视图、锚定、metrics 与 bounds 解耦、可见性、崩溃恢复、`registerDebugTarget` | 原生视图 owner |
| `embed.ts` | 新增导出 `registerDebugTarget(id, wc)` / `unregisterDebugTarget(id)`，让代理能寻址 live 视图 | 同上 |
| `main.ts` | 注册 `render:*` 与 `artifact:snapshot*`；`isTrustedIpcSender` 校验（已有模式） | 同上 |
| `preload.ts` | 暴露 `renderOpen/renderRect/renderClose/onRenderState`、`artifactSnapshot/SnapshotBatch` | 同上 |
| `liveLayer.test.ts`（**新**） | 几何换算、clamp、越界隐藏、幂等、seq 丢弃 | 同上 |

**渲染层（`desktop/app/src/`）**

| 文件 | 改动 | 责任 |
|---|---|---|
| `lib/board.ts` | schema 2 类型、`boardFromWire` 接受 1/2、`boardToWire` 写 2、groups 归一化、`snapshotKey`/`coverKeyFor` 扩展 | 前端模型 owner |
| `lib/renderSession.ts`（**新**） | `RenderSession`、`RenderKey`、降级决策纯函数、预算 | 同上 |
| `lib/renderCoordinator.ts`（**新**） | 可见性观察（IntersectionObserver）、排队、节流、与 store 的接线 | 同上 |
| `lib/variantGroup.ts`（**新**） | 组布局（row/column/matrix）、重排、成员增删的纯函数 | 同上 |
| `lib/liveView.ts` | `LiveTarget` 增加 `viewport`；转移表补 `DEGRADE` / `SCALE_OUT` | 会话 owner |
| `store/useBoardStore.ts` | `render` slice、`setOccluder`、`enterLive` 接 viewport、快照 key 改造、组操作 | store owner |
| `components/board/ArtifactNodeView.tsx` | 状态轴、`data-state`、设备标签、生成态、badge、双击进 live | 组件 owner |
| `components/board/BoardCanvas.tsx` | 手势归属（边框带/头部）、框选隐藏 live、`⌘0`、对齐/分布 | 画布 owner |
| `components/board/BoardVariantBar.tsx`（**新**） | 对比条、组操作 | 设计 owner |
| `components/board/BoardNodeMenu.tsx`（若不存在，从 ArtifactNodeView 抽出） | 上下文菜单随状态变化 | 组件 owner |
| `components/board/board.css` | 状态视觉、生成态动效、边框带、设备标签 | 视觉 owner |
| `components/ArtifactDesignPanel.tsx` | **不改**（复用）；只在 `useAppStore.artifactViewMeta` 增加 `boardNodeId` | — |
| `i18n.ts` | `cv.*` 全部文案 | — |

**测试与脚手架**

| 文件 | 改动 |
|---|---|
| `scripts/test-board-snapshot.mjs`（新） | 快照 key / LRU / 降级决策纯函数 |
| `scripts/test-board-variant.mjs`（新） | 组布局、成员一致性、重排 |
| `scripts/test-board.mjs` / `test-board-store.mjs` | 增加 schema 2 与状态轴断言（不重写） |
| `e2e/native/canvas_snapshot_e2e.cjs`（新） | 真 Electron：视口快照尺寸、9 宫格、状态属性 |
| `e2e/native/canvas_live_e2e.cjs`（新） | 真 Electron：锚定几何、遮挡隐藏、降级、退出 |
| `e2e/native/canvas_design_e2e.cjs`（新） | 真 Electron：画布内进设计、改文案、升版、快照刷新 |

### 4.10 向前兼容 / 迁移 / 回滚

| 项 | 策略 |
|---|---|
| 功能开关 | `board.canvasLive`（默认关→灰度）。关时：schema 2 仍可读，但 live 永不进入，`display` 被忽略 |
| 老客户端 | 服务端（bridge）不能"降级写 1"，否则分组信息丢失。**统一写 2**，老客户端读不了就明确报错（`BOARD_SCHEMA_NEWER`） |
| 老板 | 读 1 → 内存升 2（`groups: []`，`viewport` 缺省 = frame 尺寸）→ 下次保存写 2。**内容零变化** |
| 白板 | 完全不涉及 |
| 撤销/历史 | board 的 undo 栈已有（`BoardHistory`）。schema 升级后历史项仍是"整份 doc 快照"，不需要迁移 |
| 回滚 | 关开关 → 旧行为（快照 640×400 / 无 live）。**已写盘的分组会保留但被忽略**；若必须回退到 schema 1，用导出工具转一份降级副本，不原地改 |
| 数据风险 | 快照目录可随时删除（I4）；`groups` 是纯增量字段，删掉不损失节点内容 |

---

## 5. 分阶段实施

### 5.1 总览

| 阶段 | 主题 | 周期 | 依赖 | 交付判据（一句话） |
|---|---|---|---|---|
| **S1** | 缩放原语 spike | 0.5–1 天 | 无 | 产出"原语 × 是否等比 × 是否重排"判定表（§4.4.2） |
| **P0** | 页面窗口（快照） | 2 周 | schema 2 合入 | 一块板上 9 个手机变体，每个都完整、状态可读、可交互 |
| **P1** | 热切换 + 就地 live + 画布内设计 | 4–5 周 | S1 结论 | 所有节点最新快照；点击热切换；页内改稿、多元素批量、升版 |
| **P2** | 变体矩阵 / 生成 / 对比（快照） | 4–6 周 | P0+P1 数据 | 3 风格 × 4 断点矩阵、生成工作流、对比墙（单 hot） |

### 5.2 P0：最小可用（页面窗口）

**范围**

1. `board.json` schema 2（viewport / label / groups）+ 双向兼容 + `BOARD_SCHEMA_NEWER`。
2. `artifact:snapshot` + `artifact:snapshot-batch` + 缓存/索引/LRU + 离屏窗口池。
3. 设备预设与视口 UI（头部标签 + 右键菜单 + 预设下拉）。
4. 三档取景（Responsive/Fit/Fill）在前端的实现（纯 CSS）。
5. 节点状态轴 + 17 个基态视觉 + 3 个装饰态 + 生成态动效规范落地（先生成态先用"加载中"占位）。
6. 交互：单击/双击/右键/拖/缩/框选/键盘/Esc 层级/上下文菜单；对齐与分布（新增）。
7. 变体组的最小闭环：建组、加入、重排（row/column）、命名、复制、淘汰。
8. i18n 与 a11y 全量。

**不在 P0**：任何 live 视图、任何帧流、生成意图（只留入口按钮，点了提示"P2 开放"）。

**风险**

| 风险 | 概率 | 影响 | 对策 |
|---|---|---|---|
| schema 2 让旧构建打不开板 | 中 | 高 | 灰度 + `BOARD_SCHEMA_NEWER` 明确文案 + 回滚开关 |
| 9 张整页快照的解码内存 | 高 | 中 | full 默认 1x；按解码字节 LRU ≤400MB；2x 仅按需；可见性懒加载 |
| 离屏截图在隐藏窗口拿到空图 | 中 | 高 | 已有先例注释（`main.ts:2989-2990`）：空图必须报错重试，`paintWhenInitiallyHidden:true`（`main.ts:1807-1808`） |
| 拖手柄连续触发重截 | 高 | 中 | 200ms 节流 + 松手才请求 + inflight 去重 |

**验收标准（可测）**

- [ ] 新建板 → 加 9 个手机变体 → 全部首帧 < 6s（冷）、< 800ms（热）。
- [ ] 每个节点 `img.naturalWidth === viewport.w * dpr`、`img.naturalHeight === documentHeight * dpr`（E2E 断言；整页不是首屏）。
- [ ] 同一板放 1440×900 桌面页与 390×844 手机页：两个 frame 各自保持宽高比、完整可见，没有一个撑满画布；画布 50%/100%/200% 缩放后仍完整。
- [ ] 拖手柄从 393 拉到 768：**默认只缩快照**，`viewport` 仍 393；`⌥` 拖或换预设才 viewport=768、重截，且页面里 `matchMedia` 真的变了。
- [ ] 快照 `object-fit:contain`：frame 与 viewport 比例不同时 letterbox，不裁切/不拉伸。
- [ ] 17 个基态各有 `data-state`、3 个装饰态各有独立属性，且用固定 seed 可复现（E2E 逐态截图）。
- [ ] `⌘Z` 撤销一次分组操作，组与节点同时回滚。
- [ ] 旧 schema 1 板打开无差异（渲染 diff 为空）。
- [ ] a11y：`test:board-a11y` 全绿 + 新增 6 条断言。

### 5.3 P1：画布内 live + 页内 Design Mode

**范围**

1. `liveLayer.ts`：单视图、锚定矩形、metrics/bounds 解耦、可见性、崩溃恢复。
2. `render:*` IPC + `renderCoordinator`（可见性、预算、降级、节流）。
3. 缩放档位仲裁（按 S1 结论）+ badge + 一键回 100%。
4. 遮挡仲裁：浮层登记矩形 → 隐藏 live 视图（扩展 `boardOverlay`）。
5. 手势归属：头部/边框带/页面三层；`before-input-event` 拦截 `⌘wheel`/`Space`/`Esc`。
6. 画布内 Design：入口、唯一会话、右栏 dock、版本回写、冲突条、Esc 层级。
7. Design ↔ FocusView 的会话连续性（同 `srcPath` 不重建）。
8. `registerDebugTarget`：让 Go 的 `preview_locate/inspect/screenshot` 能寻址 live 视图。
9. 热切换：点击 snapshot 选中 +（`s` 在 1:1 档）切 hot；旧 hot 先提交未决文本；120ms 内完成。
10. 快照刷新：`artifact_published` → 可见节点 200ms 去抖重截，不可见标记 stale。
11. 单 active frame 多元素：Shift/框选、`multiOpsOf` 批量、一个版本/撤销组；跨 frame 拒绝。

**依赖**：S1 的判定表；P0 的 schema 2 与状态轴。

**风险**

| 风险 | 概率 | 影响 | 对策 |
|---|---|---|---|
| 缩放原语全部不可用 | 中 | 中 | 保守策略 `[0.85,1.15]`，产品已接受（§4.4.3） |
| 原生视图盖住 Ask/菜单 | 高 | 高 | 遮挡仲裁（I8）+ E2E-7 专项 |
| 拖动手感（IPC 频率） | 中 | 中 | 30Hz + 停手补帧 + 1px 阈值 |
| 崩溃/白屏 | 中 | 高 | `render-process-gone` → `crashed` → 快照 + 重载按钮（已有 LiveState） |
| 与浏览器标签抢池 | 低（已隔离） | 中 | 独立 partition + 独立视图表 |

**验收标准**

- [ ] 点任意快照（`s` 在 1:1 档）→ 120ms 内 hot 切换，底下快照不闪白；点第二张时第一张先提交。
- [ ] 选中节点 → `⌘E` → 3s 内可点选元素（p95）。
- [ ] 缩放画布到 60%：badge 变「快照」，live 视图隐藏；回到 100% 自动恢复且滚动位置不丢。
- [ ] 打开 Ask 停靠条与节点相交：live 视图隐藏；关闭后 120ms 恢复。
- [ ] 框选跨过 live 节点：框选矩形完整，节点不拦截（隐藏生效）。
- [ ] 页内改文案 → 新版本 → 画布节点版本 +1、快照 160ms 内交叉淡入。
- [ ] 选中同一 frame 内 2 个元素 → 批量改字号/文字色/背景色 → 一个版本、一个撤销组。
- [ ] 跨 frame 多选：UI 明确拒绝并提示，不静默丢半个选择集。
- [ ] `Esc` 严格按 §3.6.3 的 7 层退出（E2E 逐层断言）。
- [ ] 崩溃注入（`webContents.forcefullyCrashRenderer()`）→ `crashed` + 可重载。
- [ ] 关板/切板/删节点后主进程视图数为 0（E2E 读 `render:status`）。

### 5.4 P2：矩阵 / 生成 / 对比

**范围**

1. 断点矩阵（`axis:'matrix'` + `layout.mode:'matrix'`）：一次建 4 个断点节点；已有风格组时「展开为矩阵」得到 3×4，行列对齐（列=breakpoint 升序，行=style 首现序）。
2. 生成意图（BoardAsk + `variant.generate`）：占位 → 3 个产物 → 落位。
3. 对比模式（缩放对齐、非成员降透明、对比条、设基准/淘汰）。
4. 对比墙：**多快照 + 单 hot**；不做多 frame 同时 live（iframe 多 live 明确移出本期）。
5. 评论/批注（页内钉点 + 板级 `comments`，schema 3 才加字段）。
6. 对齐/分布/自动布局的补齐（矩阵吸附、一键整理）。

**风险**：矩阵与生成的模型依赖 P0/P1；评论是独立子系统。**多 frame 同时 live 不在 P2**，需要时另立 iframe 安全项目。

**验收标准**

- [ ] 一键生成 3 风格：占位 < 300ms 出现，全部就绪 < 30s（受模型速度影响，超时给可重试）。
- [ ] 3×4 矩阵：12 个节点自动排布，间距一致，缩放后仍对齐。
- [ ] 对比墙：4 个快照 + 1 个 hot，切换 < 120ms，无空白帧。
- [ ] 淘汰一个变体：节点消失、组更新、产物仍在产物库可检索。

### 5.5 人力与排期建议

| 角色 | P0 | P1 | P2 |
|---|---|---|---|
| Go（board/schema/op） | 3d | 1d | 2d |
| Electron（截图/视图/IPC） | 4d | 8d | 6d |
| 前端（store/组件/几何） | 5d | 8d | 10d |
| 设计（状态/动效/视觉） | 2d | 2d | 3d |
| 测试（单测+原生 E2E） | 2d | 3d | 3d |
| **合计** | **≈16 人日（2 周并行）** | **≈26 人日（4–5 周）** | **≈24 人日（4–6 周）** |

> 排期口径：上表按 **2 人并行** 折算；单人顺序做约为 P0 3 周、P1 4–5 周、P2 5–6 周。不要把"人日"和"日历周"当成同一单位。

---

## 6. 测试计划

### 6.1 Go 单测（`go test ./artifacts ./desktop/bridge`）

| 用例 | 断言 |
|---|---|
| schema 1 → 2 升级 | 读 1 得到 `groups: []`，节点 viewport 缺省，保存写 2，内容语义不变 |
| schema 2 拒收 | 未知字段 / 版本负数 / groups 悬空成员 → `BOARD_INVALID` |
| `BOARD_SCHEMA_NEWER` | schema 3 → 特定错误码（不是 BOARD_INVALID） |
| groups 一致性 | 成员重复、跨组、group 不存在 → 各自错误 |
| 8 个新 op | 每个 op 的正例 + 3 个反例（缺字段/类型错/引用不存在/坐标与轴不匹配） |
| op 幂等 | 同一 op 应用两次结果一致（setNodeViewport / setNodeLabel） |
| CAS | `base_version` 过期 → `VERSION_CONFLICT` + `current_version` |
| 快照不影响版本 | 在版本目录写 `snapshots/*.png` 后，publish 的 hash 与文件集合不变 |
| 保留策略 | 10 snapshot + 3 stamp 的边界不因快照文件改变 |

### 6.2 TS 单测（`node scripts/test-*.mjs`，纯函数优先）

| 用例 | 断言 |
|---|---|
| `snapshotKey` | 同输入同 key；version/视口/dpr/scheme/entry 归一化各变一次 key；frame 变化不变 |
| `resolveRenderMode` | 17 个基态输入 → 期望合成态；优先级链（error > version-gone > … > snapshot） |
| 预算 | 第 2 个 live 请求被拒（`LIVE_BUSY`）；快照队列按可见优先级排序 |
| 组布局 | row/column/matrix 的坐标；matrix 的列=breakpoint 升序、行=style 首现序；gap 生效；重排幂等 |
| 成员一致性 | 增删成员后 groups 与节点 `variant` 双向一致；坐标与 `axis` 不匹配 → `VARIANT_GROUP_INVALID` |
| 手势归属 | 给定 (状态, 指针位置) → 期望处理者（节点/页面/画布） |
| Esc 层级 | 7 层逐层退出，不跳层 |
| liveView 转移表 | 新增 `DEGRADE` / `SCALE_OUT` 两条边；非法事件返回 null |
| 降级阶梯 | live→snapshot→skeleton→placeholder 的顺序与原因码 |

### 6.3 Electron 原生 E2E（不用 Playwright）

复用现有 harness：`desktop/app/e2e/native/*.cjs`（真 Electron + 真 preload + 真 Go 桥 + 真 `WebContentsView` + `sendInputEvent` 真鼠标）。新增三条脚本，沿用 `check(label, cond)` + `Precondition` + 退出码 0/1/2 的约定（见 `artifact_design_board_e2e.cjs:53-60`）。

| # | 脚本 | 场景 |
|---|---|---|
| E2E-1 | `canvas_snapshot_e2e.cjs` | 建板 → 加 3 个手机 + 1 个桌面首页 → 等首帧 → 断言 `img.naturalWidth/Height` 等于整页尺寸、桌面/手机 frame 宽高比各自保留、`data-state`/设备标签 |
| E2E-2 | 同上 | 拖 frame 393→768：viewport 不变、快照只 contain 缩放；`⌥` 拖或换预设才 viewport=768、重截、`matchMedia('(min-width:768px)')` 为真 |
| E2E-3 | 同上 | 断网（`session.setNetworkConditions`）→ `offline` 态 + 重试可恢复 |
| E2E-4 | `canvas_live_e2e.cjs` | 双击进 live → 断言视图存在（`render:status`）、几何与节点矩形差 ≤ 1 DIP |
| E2E-5 | 同上 | 缩放 60% → `data-render-mode=snapshot`，`render:status.visible=false`；回 100% 恢复 |
| E2E-6 | 同上 | `⌘wheel` 在页面内触发画布缩放（不是页面缩放） |
| E2E-7 | 同上 | 打开 Ask 停靠条与节点相交 → 视图隐藏；关闭 120ms 后恢复；截图对比无遮挡 |
| E2E-8 | 同上 | 框选跨 live 节点 → 框选矩形完整，节点不吞事件 |
| E2E-9 | 同上 | `forcefullyCrashRenderer()` → `crashed` 态 + 重载后恢复 |
| E2E-10 | 同上 | 删节点/切板 → `render:status.viewCount === 0`（无泄漏） |
| E2E-11 | `canvas_design_e2e.cjs` | 进设计 → 真鼠标点 h1 → 右栏面板出现 → 改文案 → 新版本 → 画布版本 +1 |
| E2E-12 | 同上 | `Esc` 7 层：选区→设计→live→浮层→选中→对比→默认 |
| E2E-13 | 同上 | 设计冲突：外部改版 → 面板冲突条出现 → 选择保留/放弃 |
| E2E-14 | 同上 | 从画布进设计 → 点「打开」→ 会话不重建（`sid` 相同）→ 返回画布仍在设计态 |

**前置**：`npm run build`（要有 dist）、bridge 二进制（`GO_CODE_DESKTOP_BIN`）、临时 `HOME`。截图用 `HAI_E2E_SHOTS=<dir>`，从**预览视图自己的 webContents** 拍（宿主 `capturePage` 不一定合成原生视图，见 `artifact_design_board_e2e.cjs:30-32`）。

### 6.4 性能与内存门槛（可执行）

| 脚本 | 断言 |
|---|---|
| `test:board-perf`（已有，扩展） | 30 节点 pan/zoom：通知合并 ≤ 1 次/帧；无 >50ms 长任务 |
| `scripts/perf-canvas-snapshot.mjs`（新） | 9 个 393×5000 整页 1x：冷 ≤ 12s、热 ≤ 1.5s；解码内存 ≤ 300MB；混合桌面整页 ≤ 600MB；2x 仅按需且 ≤ +150MB |
| `scripts/perf-canvas-live.mjs`（新） | 挂载 p95 ≤ 350ms（复用）/1200ms（冷）；RSS ≤ 220MB；100 次 rect 更新 ≤ 300ms |
| `scripts/perf-design-apply.mjs`（新） | 往返 p95 ≤ 450ms（本地 bridge） |
| 磁盘 | 200 张/产物、2GB 全局；GC 后 `du` 下降 |

门槛写进 CI 的软门禁（超 20% 告警、超 50% 失败），避免机器差异导致假红。

### 6.5 视觉验收（截图矩阵）

| 维度 | 取值 |
|---|---|
| 主题 | light / dark |
| 状态 | 17 个基态 + selected/hover/focused 三个装饰态 |
| 密度 | 1 节点 / 9 节点 / 30 节点 |
| 视口 | 393 / 768 / 1440 |
| 动效 | 正常 / `prefers-reduced-motion` |
| 对比 | 调整前后并排（PR 附图） |

用 Electron 原生截图（不是浏览器截图），因为"原生视图与 DOM 的层级关系"只有真窗口能体现。

### 6.6 回归风险清单（改这些地方必须跑全量）

| 改动 | 必须跑 |
|---|---|
| `boardFromWire` / `boardToWire` | `test:board` `test:board-store` `test:board-ops` + 老板兼容用例 |
| `useBoardStore` 的 live slice | `test:board-store` + E2E-4/5/10 |
| `ArtifactNodeView` 的 className/data-* | `e2e:artifact-board:native`（现有断言依赖 `data-board-node-*`） |
| `embed.ts`（任何导出改动） | `test:artifact-tab` `e2e:artifact-design*` `e2e:artifact-whiteboard:native` |
| `board.css` 的 `--wb-k` 反缩放 | 全量视觉截图（缩放 25%/100%/200%） |
| `i18n.ts` | `test:css` + 文案快照（长英文不换行溢出） |

---

## 7. 决策记录（12 条已定）

> 上一版这里列了 12 个"待拍板"，那是判断失误：**这 12 条全部能由既有代码约束或产品原则推出**，没有一条是"口味问题"，更不该交回给你。本节改为决策日志，每条给「决定 / 为什么不需要再问 / 反着做要付什么 / 反悔成本」。
> 真正需要你点头的只剩一件——**本期做到哪一阶段**（§7.2），那是资源分配，不是产品歧义。

| # | 议题 | 决定 | 为什么能直接定 | 反着做的代价 | 反悔成本 |
|---|---|---|---|---|---|
| 1 | 变体 = 独立产物 还是 同产物多版本 | **独立产物 + 板上分组** | 版本保留只有 10 个 snapshot（`store.go:1071`）；3 风格 × 2 轮迭代就会把基准版挤出保留窗口。平行方向本来就不是线性历史 | 基准版被 GC；无法表达"3 个平行方向"；淘汰一个风格只能删版本（连历史一起没） | 低（`groups` 可整体丢弃，节点退回独立） |
| 2 | 3 风格 × 4 断点：3 个组 还是 1 个矩阵组 | **1 个 `axis:'matrix'` 组**（成员带 `style` + `breakpoint` 两个坐标） | 用户心智是"一整面墙"，不是"3 个互不相干的组"；只有矩阵组能整体对齐、整体对比、整体换基准。代价仅是 `variant` 多一个可选字段 | 3 个组要跨组对齐；对比模式得先"合并组"；最终一定要补一层矩阵——现在省 1 天，以后还 3 天 | 中（一维组→矩阵组只需补坐标；反向要丢坐标或拆节点） |
| 3 | live 同时几个 | **1 个 hot live；不做多 frame 同时 live** | 单用户一次只有一个焦点；原生视图不可裁切/不可 transform；多元素在 active frame 内批量改已覆盖"同时改多个对象"。多 live 要 iframe + 鉴权 + 焦点栈，收益不抵成本 | 处理视图互叠、焦点轮转、Esc 双归属、内存翻倍；用户实际仍只能操作一个 | 低 |
| 4 | 缩放越界：降级快照 还是 允许页面重排 | **降级快照；画布缩放永不触发重排** | 设计工具的第一性原理：缩放是"看"，不是"改"。让 zoom 改媒体查询，等于"看一眼就把设计改了" | 用户缩放后看到的是另一个页面，快照与 live 对不上，评审时说不清"以哪个为准" | 低（一个常量） |
| 5 | Inspector dock 放哪 | **右栏（复用 `ArtifactDesignPanel`）**，不做底部抽屉 | 原生视图恒在 DOM 之上（`embed.ts:1472`），与节点相交的浮层必被盖住；右栏永不相交，且零改动复用全部状态与撤销栈 | 抽屉要重排画布、挤压变体墙、再做一套尺寸动画与断点 | 低（抽屉是纯增量） |
| 6 | 生成新风格是否自动发布 | **自动发布为独立产物** | 产物可删、可回滚；"草稿态产物"会引入第二套生命周期与 GC，收益只是省一次删除 | 多一套"未发布产物"的存储、清理、工具枚举、导出语义，且模型分叉 | 中（草稿要动 store 与工具） |
| 7 | dpr 是否给用户 | **默认隐藏，只给高级面板** | dpr 是清晰度成本，不是设计意图；用户要表达的是"393 宽"，不是"2x" | UI 多一个没人懂的开关；用户调成 1x 后抱怨糊，又得解释 | 低 |
| 8 | 快照缓存放哪 | **版本目录 `v<N>/snapshots/`** | 与 `cover.png` 同位置（`store.go:493`）；版本被回收时快照自动消失，零额外 GC | 全局目录要自建"版本删除 → 快照失效"的反向索引，还会留孤儿文件 | 低 |
| 9 | 变体组能否跨板复用 | **不做** | 跨板复用 = 模板系统（独立实体、生命周期、权限）。目前没有第二个使用场景 | 给一个还没出现的问题先写框架，之后还要兼容它 | 低 |
| 10 | A 范围内做不做评论 | **不做评论，只做 Ask；评论留到 P2 单独立项** | 评论要锚点、未读、解决态、通知，是一整个子系统；Ask 已覆盖"指着元素说话" | 半成品评论比没有更糟——用户会等一个永远不来的回复 | 低 |
| 11 | 最大化板时 live 跟着变宽还是保持视口 | **保持视口宽度，居中留白** | 视口是设计事实（用户选的是 393），窗口大小不是。变宽等于替用户改了设计宽度 | 最大化一次，页面变成桌面版，用户以为产物被改了 | 低 |
| 12 | 一个节点能否 = 多页 | **不能，一节点一 URL** | 多页会让快照键、会话、选区、版本回写全部翻倍；需要多页时用多个节点——这正是画布的强项 | 节点变成"微型浏览器"，与"页面窗口"的心智直接冲突 | 低 |

### 7.1 这 12 条背后的三条产品原则

1. **画布是"看设计"的地方，不是"改设计参数"的地方**：缩放不改排版（#4）、最大化不改视口（#11）、默认拖手柄只改画框、快照等比缩放；`⌥` 才改设计宽度并 reflow（§3.1.3）；多选默认同样只改 frame（§3.6.6）。
2. **一个会话只做一件事**：同时 1 个 hot live、同时 1 个 DesignSession（I2）、一个节点一个 URL（#12）；但一个 active frame 内可以多元素批量编辑。所有"要不要支持两个 frame"的问题都由这条回答。
3. **能用"删除/重来"解决的，就不引入新状态**：产物可删 → 不做草稿（#6）；快照可重建 → 放版本目录随 GC（#8）；变体可淘汰 → 不做归档态（§3.2.4）。

### 7.2 只剩一件事要你点头：范围

| 选项 | 内容 | 工期 | 判断 |
|---|---|---|---|
| **A** | P0（页面窗口 + 变体墙）+ P1（热切换 + 就地 live + 画布内多元素设计） | 6–7 周 | ✅ **推荐**：已完整回答你原话里的三件事（不同风格并排、不是封面、画布内 design） |
| B | A + P2（矩阵/生成/对比快照/评论） | 10–13 周 | 不建议一次做完：P2 的矩阵与生成依赖 P0/P1 数据，评论是独立子系统；**多 frame 同时 live 不在 B 范围** |
| C | 只做 P0 | 2 周 | 可以先验证"变体墙有没有用"，但"在画布里改"这个核心诉求没被满足 |

**为什么 P2 必须单独立项**：矩阵与生成依赖 P0/P1 的数据（`groups`、`resolvedVersion`、快照键），提前做必返工；评论是独立子系统。**多 frame 同时 live 需要 iframe 鉴权，明确不在本期**。

### 7.3 如果你不同意，改这三条最便宜

按"改一句话 + 1–2 天"排序：

1. **缩放阈值**（#4）：`0.85/1.15` 换成别的区间；S1 成功后放宽到 `0.2/5`。
2. **dock 位置**（#5）：右栏 → 底部抽屉，纯增量组件。
3. **变体组是否要跨板复用**（#9）：以后加一个"模板"实体即可，不动现有数据。

---

## 附录 A · 术语中英对照

| 中文 | English | 代码符号 |
|---|---|---|
| 页面窗口 | page window | `ArtifactNode` + `ArtifactViewport` |
| 设计视口 | design viewport | `ArtifactViewport.w/h` |
| 取景方式 | fit mode | `ArtifactViewport.fit` |
| 渲染会话 | render session | `RenderSession` |
| 渲染键 | render key | `snapshotKey()` |
| 变体 | variant | `BoardVariantRef` |
| 变体组 | variant group | `BoardVariantGroup` |
| 断点 | breakpoint | `Breakpoint` 常量 |
| 设计会话 | design session | `DesignSession` / `artifactDesign[srcPath]` |
| 降级 | degrade | `RenderMode` + `degradeReason` |
| 锚定 | anchor | `render:rect` |
| 遮挡 | occlusion | `setOccluder()` |

## 附录 B · 参考（按可查性排序）

**代码**

- `artifacts/board.go:49-51,98-197,224-266`（schema、节点、严格解析）
- `artifacts/board_ops.go`（BoardOp 应用）
- `artifacts/design_patch.go:38-91`（design op 与白名单）
- `artifacts/store.go:493,1013,1071,1121-1134,2199-2232`（版本目录、cover、保留）
- `desktop/bridge/board_commands.go:63-175`（get/save/apply、CAS）
- `desktop/bridge/preview_host.go:416-459,597-636,1088-1103`（URL、视图 Cookie）
- `desktop/app/electron/embed.ts:67-80,232-260,385,608-610,973-1020,1449-1470`（池、截图、对齐、bounds、代理）
- `desktop/app/electron/artifact-cover.ts:52-153`（离屏截图）
- `desktop/app/src/lib/board.ts:40-122,240-341,377,465`（模型、wire、key）
- `desktop/app/src/lib/liveView.ts:15-93,114`（状态机）
- `desktop/app/src/lib/previewEmbed.ts:36-43,133-153`（所有权、600ms 宽限）
- `desktop/app/src/lib/boardOverlay.ts:1-40`（浮层仲裁）
- `desktop/app/src/store/useBoardStore.ts:160,226-252,1231-1360,1867-1902`（live、会话、封面）
- `desktop/app/src/store/useAppStore.ts:295-296,3855-3868,4513-4550,14657-14890`（design、历史、rekey）
- `desktop/app/src/components/board/ArtifactNodeView.tsx:15,43-45,97,166-182,242-449`
- `desktop/app/src/components/board/BoardCanvas.tsx:1522-1523,1657`（世界层、手柄）
- `desktop/app/src/components/board/board.css:1028-1062,1155-1235`（手柄、状态、动效）
- `desktop/app/src/components/RightPanel.tsx:725-800`（板宿主、返回条）
- `desktop/app/src/components/ArtifactDesignPanel.tsx:473`（面板入口）

**文档**

- `docs/ARTIFACTS_V2_2026-11-19.md` §5.2/§7/§8.3/§10/§17
- `docs/ARTIFACTS_DESIGN_MODE_2026-11-20.md` §5.1/§6.7/§10/§11/§13
- `docs/DESIGN_WORKBENCH_SPEC_2026-11-21.md` §16.1/§16.6
- `docs/DESIGN_WORKBENCH_IMPLEMENTATION_PLAN_2026-11-21.md` §4.3–§4.8/§11/§12.5
- `docs/LIVEVIEW_TECH_PLAN_2026-11-21.md` §3/§5/§9–§15
