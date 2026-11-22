# LiveView 技术方案（实现级）

> 基线：`977dae0` + 工作树未提交改动（2026-11-22）。本文只描述 LiveView 的容器、生命周期与状态样式；
> BoardDoc / SelectionRef / EditOp 以 `DESIGN_WORKBENCH_SPEC_2026-11-21.md` 为准。
> 标注约定：**现状** = 可与代码逐行对照；**建议新增** = 目标态，尚未实现；**待确认** = 需产品拍板。

## 目录

1. 决策摘要与范围 —— 定义 LiveView/Snapshot/FocusView，划 Phase A / Phase B，列不做项与验收判据。
2. 现状审计 —— 用表格给出 focusNode → openArtifactTab → WebContentsView 与 Design Mode 的真实链路及 12 条缺口。
3. 领域模型与状态机 —— LiveSession/LiveTarget 的 TS 形状、状态转移表、单例规则、崩溃恢复。
4. 版本语义 —— pin / follow latest 的打开、发布、GC 行为矩阵与写回规则。
5. 架构与数据流 —— ASCII 全链路（进入、bounds、加载、注入、选区、发布、退出）与原生视图边界约束。
6. 代码改动清单 —— 文件/函数/签名、store 字段、IPC 与事件（复用 vs 建议新增）、清理顺序。
7. 关键伪代码 —— enterLive / exitLive / switchTarget / reloadLive / onPublished / onCrash。
8. 安全与性能 —— 导航拦截、CSP、DIP、单例与池化、快照缓存键、指标门槛。
9. UI/UX：Board 节点状态矩阵 —— 8 态，每态给视觉/几何/动效/交互/a11y。
10. UI/UX：LiveView 状态矩阵 —— mounting/ready/选中/编辑中/评论/Ask/发布/冲突/崩溃/只读。
11. 交互规则 —— 双击/Enter、Esc 分层、拖拽 vs 点击、滚动缩放、发布回板、关闭标签/切板。
12. 测试与验收 —— 纯模型测试、原生 Electron E2E 场景与断言口径、性能门槛、可写时点。
13. 分阶段实施 —— A0/A1/A2/A3/B1 的文件清单、验收、风险、回滚点。
14. 开放问题 —— 仅列需拍板项，每条给推荐默认值。
15. 代码细节附录 —— 事件/消息契约、函数级改动点、归约器实现、i18n 键、测试脚手架。

## 0. 一句话结论

LiveView = 一个真实 `WebContentsView`；同一时刻只允许一个；Phase A 让它占据右栏（现有产物标签），
Phase B 才讨论把它贴进画布。**先做 A，不要一上来做多 LiveView。**

---

## 1. 决策摘要与范围

### 1.1 三个词（canonical，勿混用）

| 词 | 是什么 | 实现载体（现状） | 不是什么 |
|---|---|---|---|
| **Snapshot** | 某 ArtifactVersion 在固定尺寸下的渲染图，**缓存** | `<ws>/.artifacts/<id>/v<N>/cover.png`（`electron/artifact-cover.ts`，640×400，冻动画，≤120KB） | 不是真相源；不参与版本哈希；删掉可重建 |
| **LiveView** | 真实 `WebContentsView` 里的 Artifact 页面 | `electron/embed.ts` 的视图池条目（独立渲染进程 + `persist:gocode-browser` 分区 + CDP attach） | 不是 Board 的渲染方式；不受 CSS 约束 |
| **FocusView** | 承载**唯一** LiveView 的舞台 | Phase A = 右栏整页（现有产物标签）；Phase B = 画布内贴片 | 不是第二个 WebTab 实现；不是多视图容器 |

关系：`BoardNode(artifact) → Snapshot`（多）；`BoardNode → FocusView → LiveView`（同一时刻至多 1 个）。

### 1.2 两阶段（推荐先 A 后 B）

| | Phase A（先做，风险低） | Phase B（可选，后做） |
|---|---|---|
| 形态 | FocusView = 右栏最大化，复用现有 `WebTab` + 原生视图 | 画布内**单节点** LiveView 贴片（feature flag `boardLiveInline`） |
| 板上其它节点 | 继续 Snapshot | 同左 |
| 关键约束 | 右栏 ↔ 画布互斥，DOM 不覆盖原生视图 | WebContentsView 不能 CSS transform / 自由缩放旋转；需裁剪、命中、层级、SNI |
| 前置 | A0 单例 + 状态机；A1 徽标/错误；A2 版本回流；A3 键盘/a11y | A 全部完成 + 池化 per-view bounds + 层级断言 |
| 结论 | **先做** | 只在 A 稳定并有真实需求时做 |

### 1.3 明确不做

多 `WebContentsView` 平铺模拟多版本同屏；多人协作；自由画笔/贝塞尔；移动端 Workbench；
Phase A 内做画布内 live；把 Snapshot 当真相源；用 DOM 浮层盖原生视图（恒失败）。

### 1.4 验收判据（A 完成即成立）

1. 双击节点 → 右栏出现该节点**钉住/解析后**版本的页面；返回后 Board 视口、选区、历史不变。
2. 任意时刻 `embedStatus().targets` 里处于「本板 live」的视图 ≤ 1；切节点不残留旧视图抢焦点。
3. 关掉 FocusView 标签、切板、切工作区三种路径都能回到 Board 或明确告知，不出现「回不去」。
4. 页面崩溃 / 版本被回收 / 加载失败都有稳定视觉与出口，无静默失败。
5. 发布后节点版本与 Snapshot 一致；follow latest 节点不会被悄悄钉死（当前有 bug，见 G4）。

---

## 2. 现状审计

### 2.1 真实链路（可与代码对照）

| # | 步骤 | 代码位置 | 机制 |
|---|---|---|---|
| 1 | 双击/Enter 节点 | `components/board/ArtifactNodeView.tsx` `onDoubleClick`/`onKeyDown` | 回调 `onOpen` |
| 2 | 打开聚焦 | `store/useBoardStore.ts` `focusNode` | 解析 `effective`（pin 直接用；follow=0 查列表 latest，再退 `getArtifact`）；`set({open:false,focusedNodeId})`；`setBoardFocus`；`openArtifactTab` |
| 3 | 打开产物标签 | `store/useAppStore.ts` `openArtifactTab` | `transport.artifactPreview` → 写 `artifactViewMeta`/`artifactDesign` → `embedOpenTarget(url,{sid,activate,srcPath})` |
| 4 | 建原生视图 | `electron/embed.ts` `createEntry` | `new WebContentsView({sandbox,contextIsolation,partition})`；`contentView.addChildView`；`setVisible(false)`；`loadURL` |
| 5 | 渲染标签页 | `components/RightPanel.tsx`（`boardOpen` 分支之后） | 渲染 `.rtabs` + `WebTab`；`boardFocusVisible` 时插返回条 |
| 6 | 量矩形 | `components/WebTab.tsx` + `lib/embedRect.ts` `embedRectOf` | CSS px；量不到返回 `undefined`（禁止下发 0×0） |
| 7 | 同步 bounds | `embed:resize` → `embed.ts` `setEmbedBounds` | `toDip`（× 窗口 `zoomFactor`）→ `applyViewBounds`：**所有视图同一矩形** |
| 8 | 显隐 | `embed.ts` `applyPanelVisibility` | `visible && id===activeId && sid 匹配`；`hideEmbed()` 是全局 |
| 9 | 返回画布 | `useBoardStore.returnToBoard` | `clearBoardFocus` + `open:true` + `setRightMaximized(true)`；**不关标签** |

### 2.2 Design Mode 链路（现状）

| 环节 | 代码 | 说明 |
|---|---|---|
| 开启 | `useAppStore.toggleArtifactDesign` → `evalInPreview(INSPECTOR_ENABLE_EXPR)` | 只发命令**不算**启用；等 `inspector_enabled`，500ms 超时判 `blocked` |
| 页面 chrome | `artifacts/inspector.js` `#hai-design-toolbar` / `#hai-design-pill` | 常驻只有底部 toolbar；pill 是选区回显 + 属性面板入口 |
| 上行动作 | `design_action`（select/hand/text/comment/ask/properties/reload/exit） | 页面只描述「点了什么 + 选区是谁」，副作用全在宿主 |
| 选区 | `selection_changed` → `artifact_selection` 事件 → `applyArtifactSelection` | 命中 `boardFocusBySrcPath` 才写 `boardSelectionRefs`（SelectionRef） |
| 属性面板 | `components/ArtifactDesignPanel.tsx` → `applyArtifactDesignOps` → `artifact:design-apply` | 仅文本工具/右键「改…」时挂载，`max-height: min(320px,32vh)` |
| 发布回流 | `artifact_published` → `notifyBoardPublished` → `setBoardPublishedHandler` | 推进节点 `version` + 丢封面 + 重写 `setBoardFocus` |

### 2.3 缺口（按严重度；编号在后续章节被引用）

| 编号 | 缺口 | 证据 | 影响 |
|---|---|---|---|
| G1 | 无 LiveSession/状态机，只有 `focusedNodeId?: string` + 「标签是否存在」 | `useBoardStore` BoardState | 表达不了 mounting/ready/crashed，无法做徽标与恢复 |
| G2 | 单例只在映射层：同一产物可同时开 `artifact:<id>` 与 `@v1` 两个标签；两个节点都能 focus（后者覆盖映射），旧标签仍活着 | `setBoardFocus` 全量替换 + `embedOpenTarget` 按 srcPath 去重 | 「同时一个 live」不成立，内存/焦点漂移 |
| G3 | 关掉 FocusView 标签即断回路：`boardFocusVisible` 要求 `tabs.some(srcPath 命中)`；`focusedNodeId` 不清；`closeBoard` 只在 BoardPage 里 | `RightPanel.tsx` `boardFocusVisible` | 用户回不去 Board，只能重开产物 |
| G4 | `artifact_published` 会把 follow latest（version=0）节点写成 pin：`if (v <= n.artifact.version) return` 对 0 恒不成立 | `setBoardPublishedHandler` | 与 `updateArtifactNodeVersion` 的「follow 一律不动」自相矛盾 |
| G5 | 同产物多节点时 published handler 只取第一个 `hit` 重写映射 | 同上 | 映射指向别的节点，选区/Ask 认错 |
| G6 | 节点无「版本已回收」态：只有 `bd.node.coverFail`；`artifactGone` 只作用于标签 | `ArtifactNodeView.tsx` 三态 | 节点仍可双击，失败后才知道 |
| G7 | 无 Live 徽标 / loading 态：标签条只有 sleeping/restoring | `EmbedTargetInfo` 有 `visible`，UI 未用 | 用户不知道哪块板正在 live |
| G8 | `display: 'snapshot'\|'live'\|'design'` 只存不用 | `lib/board.ts`、`lib/boardOps.ts`、序列化 | 文档承诺与渲染行为不一致 |
| G9 | 视图池 bounds 是全局单值 | `embed.ts` `applyViewBounds` 遍历所有视图 | Phase B 必须改 per-view，否则所有视图叠在同一矩形 |
| G10 | 层级 = 创建顺序（`addChildView` 追加），插件应用视图也追加；无显式 index/断言 | `embed.ts` / `plugin-app.ts` | 后建视图可能盖住 live 贴片 |
| G11 | 无崩溃态与首屏指标；`did-fail-load` 忽略 code/desc，无 `render-process-gone` | `embed.ts` `createEntry` | 崩溃只剩空白，无法恢复/度量 |
| G12 | 预览视图只 deny `window.open`，无 `will-navigate` 白名单 | `embed.ts`（对比 `plugin-app.ts` 有） | 页面内跳转可离开签名 URL |

### 2.4 已被实现、不要再当待做的项

- **pin / follow latest 已落地**：`version=0` = follow（`lib/board.ts` `isFollowLatest`/`resolvedArtifactVersion`/`coverKeyFor`），
  节点徽标三态、版本菜单「改为跟随最新」、`focusNode` 打开前解析 latest 全部存在。
- Design 常驻 dock 已删除：宿主只在文本工具时挂 `ArtifactDesignPanel`；画板切换/lint/退出在页面内 toolbar。
- 发布 → 节点版本推进（含 follow 的误伤，见 G4）已存在；**不要**再写一套发布监听。

---

## 3. 领域模型与状态机

### 3.1 TS 形状（**建议新增** `desktop/app/src/lib/liveView.ts`，纯模型、无 React/Electron）

```ts
export type LiveState =
  | 'idle' | 'mounting' | 'loading' | 'ready' | 'activating' | 'live'
  | 'editing' | 'publishing' | 'reloading'
  | 'stale' | 'pruned' | 'crashed' | 'closed'

export interface LiveTarget {
  boardId: string          // Board 的 artifactId（= BoardSource.artifactId）
  nodeId: string           // ArtifactNode.id
  artifactId: string
  version: number          // 文档里的引用：>0 pinned；0 = follow latest
  resolvedVersion: number  // 打开时解析出的真实版本（必须 >0）
  entry: string
  srcPath: string          // artifactSrcPath(artifactId, resolvedVersion)
  sid: string              // 会话分域：与 artifactDesign[srcPath].sid 同源
}

export interface LiveSession {
  target: LiveTarget
  state: LiveState
  epoch: number            // 每次进入/切换 +1；异步回包必须带同一个 epoch 才允许落地
  viewId?: string          // 视图池 id（t12）；mounting 期间为空
  since: number            // 进入当前状态的单调时间（性能指标/超时兜底）
  error?: { code: string; message: string; at: number }
}
```

关系：`LiveSession.target.nodeId` → `ArtifactNode`；`srcPath` → `artifactViewMeta` / `artifactDesign`；
`boardId + nodeId` → `SelectionRef`（`htmlSelectionRef` 的入参由 `boardFocusBySrcPath` 提供，不新造映射）。

### 3.2 状态转移表（事件 → 副作用 → 允许的退出）

| 当前 | 事件 | 下一状态 | 副作用 | 允许退出到 |
|---|---|---|---|---|
| idle | `ENTER(node)` | mounting | 解析版本；写 session；`open:false` | closed（解析失败→stale） |
| mounting | `VIEW_CREATED(viewId)` | loading | `embedOpenTarget` 回执；记录 viewId | crashed / stale |
| loading | `DOC_COMMITTED`（`did-finish-load`） | ready | 视图可见；`alignEntryViewport` | live / closed |
| loading | `LOAD_FAIL` | crashed | 记 `error.code='LOAD_FAIL'`；显示重试 | reloading / closed |
| ready | `SHOW`（面板展开+激活） | live | `embedShow({rect})` | ready（收起）/ closed |
| live | `DESIGN_ON` | editing | `toggleArtifactDesign`；toolbar 出现 | live（DESIGN_OFF） |
| editing | `DESIGN_APPLY` | publishing | 面板/工具条 busy；页面乐观预览 | editing（失败回滚）/ reloading（成功） |
| publishing | `PUBLISHED` | reloading | 节点版本 rebase（pinned）；丢封面；`openArtifactTab` 新版本 | ready（changed:false）/ crashed |
| reloading | `DOC_COMMITTED` | live | 新 srcPath 映射；Design wanted 继承 | editing / ready |
| live/ready | `EXIT`（返回 Board） | ready | `visible=false`；`open:true`；**不销毁视图** | closed（TTL 休眠） |
| 任意 | `VERSION_GONE` | pruned | 节点徽标「已回收」；禁止进入 live/design | closed |
| 任意 | `PROCESS_GONE` | crashed | 视图标脏；其它视图不受影响 | reloading（重建同 id） |
| 任意 | `TAB_CLOSED` / `BOARD_CLOSED` | closed | 清 session + `clearBoardFocus`；视图按池规则休眠 | — |

不变式：`ready/live/editing/publishing/reloading` 必须 `resolvedVersion>0`；`mounting/loading` 不得写 `boardFocusBySrcPath` 之外的任何 Board 字段。

### 3.3 单例与生命周期

- **键 = `boardId`**：`liveByBoard: Record<string, LiveSession>`；同一块板同一时刻至多一个非 closed 会话。
- **切换节点**：`srcPath` 相同 → 复用（`activateEmbedTarget`，epoch+1，状态 `activating`）；不同 → 先把旧会话置 `ready` 并 `setVisible(false)`，
  再 `enterLive(new)`。**不销毁**旧视图（池上限 12，LRU 休眠已有），只有池压力时才 `sleepEntry`。
- **返回 Board**：`state='ready'` + `visible=false`；`sleepAfterMs`（建议 10min）后调 `sleepEntry`，标签与 id 保留。
- **崩溃恢复**：`render-process-gone` → `crashed`；「重载」= 用**同 id** 重建（`reviveEntry` 语义），不新建标签。
- **清理顺序**（任何退出路径统一）：`clearTimeout(busy/ack)` → 解绑本会话 listener → `setVisible(false)` →
  `clearBoardFocus`（仅退出到 Board/关闭时）→ 视图 `sleepEntry` 或 `closeEmbedTarget` → 写 `closed`。
  顺序反了会出现「先销毁视图、再收到 selection 事件、写入已失效 srcPath 的 ref」。

## 4. 版本语义

### 4.1 行为矩阵（现状 + 目标）

| 节点引用 | 打开 | 本节点 Design 发布 | 别处/Agent 发布 | 版本被 GC |
|---|---|---|---|---|
| pinned `vN` | 开 `@vN` | 节点 → `vN+1`（rebase，写 board.json）**现状已做** | **不动**（只丢封面 + note）**现状会误推进，见 G4** | `pruned`：禁入 live/design；出口「打开最新版」「改为跟随最新」 |
| follow `0` | 解析 latest → 开 `@latest` | 保持 0，不写 version；丢封面 | 自动跟随：effective 变化 → 封面刷新；若正在 live 则 reload | 无（follow 永远解析到存在版本）；latest 拿不到 → `stale` |

### 4.2 写回规则（A2 要落地的唯一口径）

1. **广播事件不写节点版本**：`setBoardPublishedHandler` 对 pinned 节点**只** `dropCovers` + `note`，不 `set` version（修 G4）。
2. **显式 rebase 只来自「带 nodeId 的发布路径」**：`applyEditOps`（Ask）已有 `updateArtifactNodeVersion(nodeId,v)`；
   面板路径（`applyArtifactDesignOps` 成功分支）需补：`boardFocusBySrcPath[srcPath]` → `updateArtifactNodeVersion(nodeId, version)`。
3. `updateArtifactNodeVersion` 保持现有两条纪律：follow 节点直接 return；版本只进不退。
4. `setBoardFocus` 只由 `focusNode` / 显式 rebase 调用；广播事件**不得**重写映射（修 G5）。
5. 旧版本 GC：`artifact:preview` 回 `VERSION_GONE` → 节点 `pruned`；不得静默换版（SPEC §12.9）。

---

## 5. 架构与数据流

### 5.1 进入（现状链路，A 阶段沿用）

```
Board 节点 .board-node (DOM)
  │ dblclick / Enter / 选区条「打开」
  ▼
useBoardStore.focusNode(nodeId,{design})
  ├─ isFollowLatest? → latestVersionOf(items) 或 getArtifact() → effective
  ├─ set({ open:false, focusedNodeId, selection:[nodeId] })
  ├─ useAppStore.setBoardFocus({ srcPaths:[@vN, <id>], boardId, nodeId })
  └─ useAppStore.openArtifactTab(id,{version:effective,entry})
        ├─ transport.artifactPreview → { url, version, versionId, design }
        ├─ artifactViewMeta[srcPath] = { title, version, entry }
        ├─ artifactDesign[srcPath]  = { sid, capability, inspector:'unknown' }
        ├─ bridge.embedOpenTarget(url,{sid,activate:true,srcPath})
        │     └─ embed.ts createEntry
        │           ├─ session.fromPartition('persist:gocode-browser')
        │           ├─ win.contentView.addChildView(view)   // 追加 = 最上层
        │           ├─ view.setVisible(false)               // 建连即隐藏
        │           ├─ debugger.attach('1.3')               // CDP 通道
        │           └─ webContents.loadURL(url)
        └─ (design:true) → toggleArtifactDesign(srcPath) → evalInPreview(ENABLE_EXPR)
              └─ inspector.js 注入 toolbar / pill / selection
```

### 5.2 bounds 同步与显隐

```
WebTab .browser-shot
  ├─ embedRectOf(shotRef)  → {x,y,w,h} CSS px；<1px 或脱离文档 → undefined（不下发）
  ├─ bridge.embedShow({rect}) → embed.ts toDip(× win.webContents.getZoomFactor())
  │     → applyViewBounds(rect) → 所有视图 setBounds（G9：Phase B 必须 per-view）
  ├─ ResizeObserver(shotRef) → embed:resize → setEmbedBounds（同上）
  ├─ 动画结束再补一枪（右栏展开动画期间 RO 可能落在中间帧）
  └─ 可见性闸门：uiModalOpen || menuOpen || domOverlayOpen || !hasPages || !rect
        → embedHide()（全局）        // 浮层要让位：DOM 永远盖不住 WebContentsView
```

### 5.3 Design Mode 注入与选区回传

```
toggleArtifactDesign → Runtime.evaluate(ENABLE_EXPR)
  └─ inspector.js: state.design=true → 画 toolbar/pill，装 mousedown 拦截
        ├─ selection_changed(selector/tag/count/rect)  ─┐
        └─ design_action(action,tool,phase,…)          ─┤ 页面 → 预览宿主 → bridge
                                                        ▼
                                        Go 事件 artifact_inspector / artifact_selection
                                                        ▼
              useAppStore.applyArtifactSelection(ws,message,sid,src_path)
                ├─ srcPath 命中 boardFocusBySrcPath → boardSelectionRefs（SelectionRef）
                └─ 未命中 → artifactChips（普通预览标签，语义不变）
```

### 5.4 发布回板

```
ArtifactDesignPanel → applyArtifactDesignOps(srcPath, ops)
  ├─ artifact:design-apply → artifact_cmd_design_apply → 新 ArtifactVersion
  ├─ pinned：moveDesignState + 关旧标签 + openArtifactTab(@vN+1) + activateTab
  ├─ follow：同 srcPath 重开（原地导航到新 URL）
  └─ 事件 artifact_published → notifyBoardPublished
        ├─ 板自身：干净才 reloadArtifact；脏只 note
        └─ 引用产物：dropCovers +（A2 后）只刷新 follow 的 effective；pinned 不动
```

### 5.5 原生视图边界（硬约束，写代码前先读）

| 约束 | 事实 | 后果 |
|---|---|---|
| 单位 | `setBounds` 收 DIP；`embedRectOf` 给 CSS px；`toDip` × `zoomFactor`；**不乘 devicePixelRatio** | 外观字号放大后不换算会偏一圈 |
| 合法性 | `isValidEmbedRect` 要求 ≥80×80；`embedRectOf` <1px 返回 undefined | 禁止把 0×0 发给 `embed:resize`（会把页面排版视口钉死且不自愈） |
| 层级 | 视图在 `contentView`，恒在 DOM 之上；`addChildView` 追加 | 任何浮层（菜单/属性面板/Ask）必须改布局或 `embedHide` |
| 变换 | 不能 CSS transform / filter / clip-path | `.wb-world` 有 `translate+scale` → **禁止**把 live 贴片放进世界层 |
| 缩放 | 页面视口由 `setBounds` + `Emulation.setDeviceMetricsOverride(deviceScaleFactor:1)` 决定 | 「画布缩放」只能改容器矩形，不能改页面缩放 |
| 可见性 | 没有 `getVisible()`；`entry.shown` 是产品记账 | 测试断言用 `shown`，不要用 `getBounds()` 判断可见 |

### 5.6 重算矩阵（谁触发一次 bounds 同步）

| 触发 | 路径 | 备注 |
|---|---|---|
| 窗口 resize | `reflowEmbed()`（仅 `!manualBounds`） | 渲染层量过之后不再自动重排 |
| 右栏宽度拖动 / 展开 / 最大化 | WebTab `ResizeObserver` + `animationend` | 面板卸载即 `embedHide` |
| 标签切换 | WebTab 挂载/卸载 + `alignEntryViewport` | 同尺寸切标签 RO 不触发，靠主进程对齐 |
| Board ↔ FocusView | 组件卸载 → `embedHide`；进入 → `embedShow` | 不保留「隐藏但仍盖住」的中间态 |
| Ask dock / 属性面板展开 | 布局高度变化 → RO | 两者都是**占布局**，不是浮层 |
| 系统缩放/字号变化 | 下一次量测时 `toDip` 重算 | **待确认**：目前没有主动触发，建议 A1 加一次 `embed:resize` |

---

## 6. 代码改动清单（A 阶段）

### 6.1 文件 / 函数

| 文件 | 现状 | 改动（建议） |
|---|---|---|
| `src/lib/liveView.ts` | 不存在 | **新增**：`LiveState/LiveTarget/LiveSession`、`nextLiveState()`、`liveKeyOf()`、`liveBadgeOf()`、`shouldSleep()` |
| `src/lib/liveView-test.ts` | 不存在 | **新增**：纯模型测试（见 §12.1） |
| `src/store/useBoardStore.ts` | `focusedNodeId?: string` | 加 `liveByBoard` / `live?: LiveSession`；`focusNode` 改为 `enterLive` 的薄壳；新增 `exitLive` / `reloadLive` / `setLiveState` |
| `src/store/useAppStore.ts` | `boardFocusBySrcPath`、`applyArtifactDesignOps` | 面板发布成功后补 `updateArtifactNodeVersion`（G4/G5 修法见 §4.2） |
| `src/components/board/ArtifactNodeView.tsx` | 三态封面 + pin/follow 徽标 | 加 `is-live` / `is-pruned` / `is-error` 类与 `data-live-state`；`aria-busy` |
| `src/components/board/board.css` | `.board-node` 8 态缺 5 | 补 `.is-live` `.is-pruned` `.is-error` `.is-loading`；`.board-node-ver.is-follow` |
| `src/components/board/BoardPage.tsx` | 选区条 打开/设计/版本 | 加「回到 LiveView」当 `live.state` 非 closed；版本菜单对 `pruned` 禁用 |
| `src/components/RightPanel.tsx` | `boardFocusVisible` 依赖 tabs | 改为 `useBoardStore(s=>!!s.live)`；返回条加 live 状态点 |
| `src/components/WebTab.tsx` | `designPanelOpen` 本地态 | 加 `data-live-view` + `data-live-state`；composer/pill 遮挡修正（§10） |
| `electron/embed.ts` | 全局 bounds、无崩溃事件 | 新增 `setEntryBounds(id,rect)`、`render-process-gone` 处理、`will-navigate` 白名单 |
| `electron/main.ts` | `embed:resize` 全局 | 新增 `embed:entry-bounds`（per-view）；`embed:status` 增 `crashed` |
| `artifacts/inspector.js` | composer z-index 2147483646 盖住 pill | composer 位置改到 pill 之上（§10.4） |

### 6.2 store 字段与 action 签名（**建议新增**，命名与现有风格一致）

```ts
// useBoardStore
live?: LiveSession
enterLive: (nodeId: string, opts?: { design?: boolean }) => Promise<void>
exitLive: (opts?: { toBoard?: boolean; reason?: 'user' | 'tab-closed' | 'board-closed' }) => void
reloadLive: () => Promise<void>
setLiveState: (state: LiveState, patch?: Partial<LiveSession>) => void
// 派生（不新增状态）：liveBadgeOf(live) → 'none'|'mounting'|'live'|'editing'|'error'
```

`focusNode` 保留为兼容壳：`focusNode = (id,o) => void get().enterLive(id,o)`（现有 e2e 调 `focusNode` 的地方不用改）。

### 6.3 IPC / 事件：复用优先

| 用途 | 复用（现状） | 建议新增 |
|---|---|---|
| 取预览 URL | `artifact:preview` → `artifact_cmd_preview` | — |
| 开/激活/关视图 | `embed:open-target` / `embed:activate` / `embed:close-target` | — |
| 显隐 | `embed:show` / `embed:hide` | `embed:entry-visible`（按 id，避免全局 hide 误伤） |
| 矩形 | `embed:resize`（全局） | `embed:entry-bounds`（per-view，Phase B 必需） |
| 状态 | `embed:status`（`targets[].visible/sleeping/restoring`） | `targets[].crashed` |
| 设计 | `artifact:design-apply` / `artifact_cmd_design_apply` | — |
| 事件 | `artifact_inspector` / `artifact_selection` / `artifact_published` | `artifact_live_crashed`（或前端轮询 status） |
| 快照 | `artifact:cover-data`（640×400 封面） | `artifact:snapshot`（版本+entry+尺寸，计划 §4.3 提出，**未实现**） |

## 7. 关键伪代码

### 7.1 enterLive

```ts
async function enterLive(nodeId, opts) {
  const s = get(); const node = findArtifactNode(s.board, nodeId)
  if (!node) return
  if (s.live && s.live.target.nodeId !== nodeId) exitLive({ reason: 'user' })   // 先释放，保证单例
  const resolved = await resolveVersion(node.artifact)                          // pin→自身；follow→latest
  if (!resolved.ok) return set({ error: i18nT('bd.focusLatestUnknown') })        // 不打开空白页
  const epoch = (s.live?.epoch ?? 0) + 1
  set({ live: { target: mkTarget(node, resolved.version), state: 'mounting', epoch, since: now() } })
  set({ open: false, focusedNodeId: nodeId, selection: [nodeId] })
  setBoardFocus({ srcPaths: [srcPathOf(node, resolved.version)], boardId, nodeId })
  const r = await openArtifactTab(id, { version: resolved.version, entry })
  if (epoch !== get().live?.epoch) return                                       // 竞态：用户已切走
  if (!r.ok) return rollbackToBoard(r.error)                                    // 回板 + 贴原因
  setLiveState('loading', { viewId: viewIdOf(srcPath) })   // helper：按 srcPath 从 embedStatus().targets 取 id
  if (opts?.design) void toggleArtifactDesign(srcPath)                          // 能力 none → toast
}
```

### 7.2 exitLive / 清理

```ts
function exitLive({ toBoard = true, reason = 'user' } = {}) {
  const live = get().live; if (!live) return
  setLiveState('ready')                       // 视图保活，仅隐藏
  void bridge?.embedEntryVisible?.(live.viewId, false)   // 建议新增；否则退回 embedHide
  clearBoardFocus()
  set({ live: undefined, focusedNodeId: undefined, open: toBoard })
  if (toBoard) useAppStore.getState().setRightMaximized(true)
  scheduleSleep(live, SLEEP_AFTER_MS)          // 10min 后 sleepEntry，标签与 id 保留
}
// 关闭路径（标签被关/板被关）：先解绑 listener → hide → clearBoardFocus → sleep/close → state='closed'
```

### 7.3 reloadLive / onCrash / onPublished

```ts
async function reloadLive() {
  const live = get().live; if (!live) return
  setLiveState('reloading')
  const r = await bridge?.embedReloadTarget?.(live.viewId)     // 同 id 重建（崩溃）或 reload（正常）
  if (!r?.ok) setLiveState('crashed', { error: { code: 'RELOAD_FAIL', message: r?.error ?? '', at: now() } })
}
// 崩溃：embed.ts render-process-gone → 推 status(crashed) → setLiveState('crashed')
//       其它视图不受影响；UI 给「重载」「回板」两个出口
function onPublished(artifactId, version) {
  if (isBoardDoc(artifactId)) return reloadIfClean()
  dropCovers(artifactId)                                        // 所有引用该产物的节点
  if (get().live?.target.artifactId === artifactId) {
    if (isFollowLatest(live.target)) void reloadLive()           // 自动跟随
    else if (live.target.resolvedVersion < version) markStale(live)  // 提示有新版本，不自动跳
  }
}
```

---

## 8. 安全与性能

### 8.1 安全

| 项 | 现状 | 要求 |
|---|---|---|
| 分区 | `session.fromPartition('persist:gocode-browser')`，`sandbox/contextIsolation/nodeIntegration:false` | 保持；LiveView 不额外提权 |
| 新窗口 | `setWindowOpenHandler(() => deny)` | 保持；外链走 `shell.openExternal` 需显式白名单 |
| 导航 | **无** `will-navigate` 拦截（G12） | 只放行预览宿主 origin + `about:blank`；其它 `preventDefault` + toast「预览页试图离开产物地址」 |
| 注入 | CDP `Runtime.evaluate` / `addScriptToEvaluateOnNewDocument` | 页面 CSP 可能拦 `<style>`；注入失败按 `blocked` 处理（已有 500ms 握手超时） |
| 数据 | 预览 URL 带签名，不进日志 | `browserTrace` 不打完整 URL query |
| 权限 | 预览分区无媒体/剪贴板授权 | 不新增权限；需要时按 origin 逐项授予 |

### 8.2 性能

| 指标 | 建议门槛（待实测校准） | 度量点 |
|---|---|---|
| 首屏（冷，需建视图） | P50 ≤1.5s，P95 ≤3s；>8s 显示错误态 | `enterLive` → `did-finish-load` |
| 切换节点（视图已存在） | ≤300ms 可见 | `enterLive` → `entry.shown===true` |
| 返回 Board | ≤120ms 首帧（纯 DOM） | `exitLive` → BoardPage paint |
| 发布 → 新版本可见 | ≤2.5s（含新视图/导航） | `design-apply` 回执 → 新 srcPath `shown` |
| 内存 | 单板 live 渲染进程 ≤1；池 ≤12；休眠 TTL 10min；本板休眠 ≤2 | `embedStatus().targets` |

实现要点：

1. **单例**：`liveByBoard` 保证不并行建视图；切节点先 `exitLive` 再 `enterLive`（不并发 `openArtifactTab`）。
2. **池化/休眠**：复用 `sleepEntry/reviveEntry`（保 id、销毁渲染进程）；不要为 LiveView 另写一套驱逐。
3. **快照缓存键**：`${artifactId}@${effectiveVersion}@${entry}@${w}x${h}`；`effectiveVersion` 必须走 `resolvedArtifactVersion`（0 会得到 `@0` 永不命中）。
4. **崩溃隔离**：`render-process-gone` 只标该 entry；Board 与其它标签不受影响。
5. **首屏指标**：`live.since` → 事件时间差写 `console.debug('[live] first-paint …')`，e2e 读同一字段（不新增遥测后端）。

---

## 9. UI/UX：Board 节点状态矩阵

统一几何（现状，不改）：`border-radius:12px`；`border:1px`；底色 `--paper-2`；落影 `0 6px 18px #000/16%`；
选中环宽 `calc(2px / var(--wb-k))`（画布缩放后视觉恒 2px）。动效只做 `box-shadow/border-color 90ms`，
`prefers-reduced-motion` 下 `transition:none`（已有）。

| 状态 | 视觉 | 徽标 / 覆盖 | 交互 | 键盘 / aria |
|---|---|---|---|---|
| **default** | 现状：`ink-line-2` 边 + 落影 | 右上版本徽标（`固定 vN` / `跟随最新 · vN`） | 可拖、可双击、可框选 | `role=button` `tabIndex=0` `aria-label="标题 · vN"` |
| **hover** | 边 → `ink-3 55%`；**不位移、不放大** | 同上 | 光标 `grab` | — |
| **selected** | 边透明 + 2px accent 环（现状） | 同上 | 拖拽/对齐/删除可用 | `aria-selected` 由外层选区条表达 |
| **live-active** | 2px accent 环 + 外扩 5px `accent 12%` 光晕；**呼吸** 2.4s | 左上「● LIVE」胶囊 | 单击=选中；双击=回到该 LiveView（不新建） | `aria-current="true"`；`data-board-node-live="1"` |
| **loading**（正在建视图） | 边框保持 selected；右上角 12px 环形进度（`currentColor` accent） | 徽标替换为「打开中…」 | 双击去抖；**禁止**再次 enterLive | `aria-busy="true"` |
| **stale-version** | 边 `ink-line-2`；版本徽标加 `·有新版本` 文本（不加黄/橙） | 徽标尾缀 `vN→vM` | 双击仍开 pinned vN（不静默换版） | `aria-description="有新版本 vM"` |
| **pruned** | 封面替换为占位：`paper-3` 底 + 斜线 45°（`ink 6%`，1px/8px） | 居中「已回收」；副行 `vN` | 双击**不打开**，弹 toast + 提供「打开最新版」 | `aria-disabled="true"`（仍可聚焦读原因） |
| **error** | 边 `--danger` 40%；封面区显示原因一行（≤2 行省略） | 右上「!」16px 圆点 | 双击重试；Esc 清除 | `role=alert` 只在首次出现时播报 |

建议 CSS（**新增**，值可直接落盘）：

```css
.board-node.is-live { border-color: transparent;
  box-shadow: 0 0 0 calc(2px / var(--wb-k)) var(--accent-border),
              0 0 0 calc(5px / var(--wb-k)) color-mix(in srgb, var(--accent) 12%, transparent),
              0 6px 18px color-mix(in srgb, #000 16%, transparent); }
.board-node-live { position:absolute; left:8px; top:8px; height:18px; padding:0 6px;
  display:inline-flex; align-items:center; gap:4px; border-radius:999px;
  background: color-mix(in srgb, var(--accent) 16%, var(--paper-2));
  color: var(--accent); font-size:10px; line-height:1; font-weight:600; letter-spacing:.02em; }
.board-node-live-dot { width:5px; height:5px; border-radius:50%; background: var(--accent);
  animation: board-live-breathe 2.4s ease-in-out infinite; }
@keyframes board-live-breathe { 0%,100%{opacity:.55} 50%{opacity:1} }
@media (prefers-reduced-motion: reduce) { .board-node-live-dot { animation:none } }
.board-node-ver.is-follow { color: var(--accent);
  border-color: color-mix(in srgb, var(--accent) 40%, transparent); }  /* 现状缺失 */
```

规则：**LIVE 只用 accent，不用绿/橙**（绿点会被读成「运行中服务」，与「正在编辑」混淆）；
`pruned` 不用红色（不是错误，是历史），`error` 才用 `--danger`。

## 10. UI/UX：LiveView（FocusView）状态矩阵

宿主舞台（现状 + 新增标记）：`.right.expanded[data-live-view][data-live-state]`；顶部返回条 26px 按钮、`padding:5px 8px`；
页面内 chrome 只有底部 toolbar（`height:42px; bottom:18px; radius:13px; max-width:calc(100vw - 24px)`）
与 pill（`height:26px; bottom:70px; radius:999px`）。属性面板是**宿主 DOM、占布局**，`max-height:min(320px,32vh)`。

| 状态 | 视觉 | 几何 / 层级 | 动效 | 可交互性 / aria |
|---|---|---|---|---|
| **mounting / loading** | `.browser-shot` 显示骨架（两条 shimmer，1.15s）+ 顶部细进度条 2px accent | 原生视图**保持 hidden** 直到 `did-finish-load`（避免 about:blank 闪白） | 骨架常驻；进度条 indeterminate 1.2s | `aria-busy="true"`；返回条可用（可中止） |
| **ready-idle** | 页面 + toolbar；pill「设计模式 · 未选中」 | toolbar 距底 18；pill 距底 70 | 无 | toolbar 全按钮可用；`aria-pressed` 镜像工具 |
| **element-selected** | 页面内**仅一处** `.sel`：`rgba(138,160,255,.10)` 底 + 1.5px `rgba(138,160,255,.85)` 边 + `hai-breathe 2.4s`；**无外部遮罩、不 blur、不压暗** | 选区框贴合元素 rect（rAF 合并重画） | 呼吸 2.4s；`reduced-motion` 关闭呼吸保留静态边 | pill 变可点（`data-has-target=1`）；`aria-live="polite"` |
| **text-editing** | 选区高亮**不变**（同一套）；底部属性面板展开；页面**不糊** | 面板 `max-height:min(320px,32vh)`，`margin:8px 12px 12px`，radius 16 | 面板 160ms 进入；`reduced-motion` 直接出现 | 面板 `role=region`；Esc 先收面板再退选区 |
| **comment** | composer 卡片（`#121216`、radius 14、width 300、padding 8）贴在评论按钮上方 | **必须**满足 `composer.bottom ≤ pill.top - 8`（现状会盖住 pill，见下） | `hai-ctx-in 120ms` | `role=dialog`；⌘↵ 发送、Esc 取消；发送键空文本禁用 |
| **ask** | 右栏 dock：`position:static`，占布局高度，`margin:8px 12px` | 在标签条与视图之间 → 视图整体下移，**不覆盖**页面 | 120ms pop-in | `aria-expanded`；Esc 先收 Ask |
| **publishing** | toolbar 主按钮 busy（低干扰脉冲）；pill 文案「应用修改…」；页面保持可读 | 不变 | 1.2s 脉冲；`reduced-motion` 改静态透明度 | 发送/应用按钮 `aria-disabled`；画布仍可滚动 |
| **conflict** | 宿主顶部 32px 提示条（`--danger` 边，无填充）+「加载最新版」按钮；页面已回滚乐观改动 | 占布局，不遮页面 | 无 | `role=alert`；按钮可键盘达 |
| **crashed** | 视图 hidden；DOM 覆盖整块 `.browser-shot`：`paper-2` 底 + 居中「页面已停止」+ 重载/回板 | 覆盖层在 DOM（视图已隐藏，能盖住） | 无 | `role=alert`；焦点落在「重载」 |
| **readonly**（PDF/图片/能力 none） | 无 toolbar/pill；顶部 28px 只读徽标「此类型不支持设计模式」 | 徽标在视图之上方，占布局 | 无 | `aria-readonly="true"`；不渲染假按钮 |

### 10.1 选中 ≠ 编辑中（唯一口径）

- 页面内只有**一个** `.sel`；进入编辑**不新增**第二层高亮、不加 mask、不对页面加 `filter/backdrop-filter`。
- Board 节点选中环与页面 `.sel` **各自独立**：进入 LiveView 后 Board 不渲染，返回时环仍在原节点（`selection:[nodeId]`）。
- 「编辑中」由**属性面板存在**表达，不由颜色表达；面板收起即回到 `element-selected`。

### 10.2 composer 遮挡修正（真实缺陷）

现状：pill `bottom:70px`（占 `vh-96 … vh-70`）；composer `top = 按钮.top - h - 8`，底边约 `vh-68`，
且 `.hai-pop{z-index:2147483646}` > pill `2147483001` → **必然盖住 pill**。修法（inspector.js）：

```js
const pill = root.querySelector('#hai-design-pill')
const pillTop = pill && pill.style.display !== 'none' ? pill.getBoundingClientRect().top : vp.h
let top = anchorRect.top - r.height - 8
if (top + r.height > pillTop - 8) top = pillTop - 8 - r.height      // 抬到胶囊之上
pop.style.maxHeight = Math.max(120, pillTop - 16 - 8) + 'px'       // 空间不足时内部滚动
```

### 10.3 空 / 慢 / 错（禁止静默）

| 情形 | 呈现 | 出口 |
|---|---|---|
| 板无节点 | 现有 `.board-empty`：标题 + 「从产物添加」「新建卡片」 | 两个入口都可键盘达 |
| 封面加载慢 | 骨架 shimmer（已有），**不**显示「封面不可用」 | 失败才切 fail 文案 |
| 打开超 8s | 骨架 + 「仍在加载…」+ 取消 | 取消 = `exitLive` 回板 |
| 版本已回收 | 节点 `pruned`；进入 live 前拦截 | 「打开最新版」「改为跟随最新」 |
| 崩溃 | `crashed` 覆盖层 | 重载 / 回板 |

---

## 11. 交互规则

| 事件 | 作用域 | 规则 | 现状 |
|---|---|---|---|
| 双击节点 | Board | 进入 LiveView；`dragDistance>4px` 的双击不算（拖拽结束不触发） | 双击已接线；**缺**拖拽距离守卫 |
| Enter | Board | 打开聚焦节点；Space 归画布平移（不抢） | 已实现 |
| 单击节点 | Board | 只选中；Shift 追加；点击空白清空 | 已实现 |
| 拖拽 vs 点击 | Board | `pointerdown → move>4px` 即视为拖拽，`pointerup` 不选中切换 | 现有 pointer capture 已覆盖 |
| 滚轮 | Board | 默认平移；Ctrl/Cmd+滚轮以指针为锚缩放 | 已实现 |
| 滚轮 | LiveView | **交给页面**（原生视图自己处理），不缩画布 | 现状如此（视图在 DOM 之上） |
| hand / select | LiveView | hand = 不拦截点击、不选中；select = 拦截并选元素 | inspector.js 已实现，toolbar 镜像 |
| 文本编辑焦点 | LiveView | 属性面板打开时焦点进第一个可编辑字段；页面选区保持 | `focusArtifactDesignField` 已有 |
| 评论 | LiveView | 先选元素再评论；composer 不遮 pill；⌘↵ 发送、Esc 取消 | 已实现，遮挡待修（§10.2） |
| Ask | LiveView | 右栏 dock 占布局；Esc 先收 Ask，不退出 LiveView | 已实现（`dock`） |
| 发布后 | 全局 | 留在当前 LiveView（新版本标签已激活）；节点版本 rebase；返回时快照已是新版 | 已实现（pinned 分支） |
| 关闭 FocusView 标签 | LiveView | **必须**回 Board 或明确提示（G3） | 现状断回路 |
| 切板 / 切工作区 | 全局 | `clearBoardFocus` + 视图按池规则休眠；不跨板复用 srcPath 映射 | 切板已清映射；休眠未接 |

### 11.1 Esc 分层（建议统一为一条栈）

```
评论 composer → 属性面板 → 页面选区 → Ask dock → 退出 LiveView → 关闭 Workbench
```
实现：`RightPanel` 挂一个 `keydown` 捕获层，按上表顺序询问「谁能消费」；每个消费者返回 `true` 即停止。
现状是各 surface 自己处理（计划 §11.6 已记为延后项），A3 收敛。

### 11.2 焦点与 aria 纪律

- 进入 LiveView：焦点交给原生视图（`view.webContents.focus()`），返回条仍可 Shift+Tab 达。
- 退出 LiveView：焦点回 Board 上原节点（`data-board-node-id`），不是回标签条。
- `crashed` / `conflict`：`role=alert` 只在首次出现播报，重试后不重复。

## 12. 测试与验收

### 12.1 纯模型（现在就能写）

`src/lib/liveView-test.ts` + `package.json` `test:live-view`（esbuild → `node --test`，与 `test:webtab` 同款）：

- `nextLiveState` 全转移表：合法路径通过、非法路径（如 `loading → editing`）抛/拒绝。
- `liveKeyOf`：同板同节点稳定；不同板不撞。
- `shouldSleep`：TTL 内不休眠、超时休眠、`crashed` 不休眠（留证据）。
- `liveBadgeOf`：mounting/live/editing/error 四态映射。

`scripts/test-artifact-tab.mjs` 补：follow latest 节点打开时 `openArtifactTab` 收到的是**解析后**版本（不是 0）。

### 12.2 原生 Electron E2E（不用 Playwright）

探针口径（沿用现有）：`require(dist-electron/embed.js)` → `findEntryBySrcPath(srcPath)`；
可见性用 `entry.shown`（**不是** `getBounds()`）；页面内断言用 `view.webContents.executeJavaScript`。

| # | 场景 | 关键断言 |
|---|---|---|
| L1 | 双击节点 → FocusView | `entry.shown===true`；`.right[data-live-state="live"]`；返回条存在 |
| L2 | 返回 Board | `[data-board="1"]` 可见；节点 `is-selected` 仍在；`focusedNodeId` 清空 |
| L3 | 切节点单例 | 旧 entry `shown===false`；新 entry `shown===true`；live 视图计数 = 1 |
| L4 | 关掉 FocusView 标签 | 回到 Board（A0 后）；或出现「页面已关闭」提示（A0 前记为失败） |
| L5 | 版本已回收 | 节点 `is-pruned`；双击不建视图；toast 含「已回收」 |
| L6 | follow latest 发布 | 节点 `version` 仍为 0；`data-artifact-effective-version` 前移；封面刷新 |
| L7 | pinned 节点被别处发布 | 节点 `version` **不变**（G4 回归）；只出现 note |
| L8 | 页面崩溃 | `data-live-state="crashed"`；重载后同 `viewId`（标签不变） |
| L9 | 属性面板展开 | 原生视图 `bounds.height` 减少 ≈ 面板高度（占布局，不被盖） |
| L10 | 评论 composer | composer 底边 ≤ pill 顶边 - 8（§10.2 回归） |
| L11 | 选区回传 | `boardSelectionRefs[0]` 带 `boardId/nodeId/version/selector` |
| L12 | 池压力 | 开 13 个预览标签 → 至少 1 个 `sleeping`；live 视图不被休眠 |

### 12.3 依赖 Phase B 的测试（现在不写）

画布内贴片：`getBounds()` 随 pan/zoom 变化、裁剪（`setBounds` 与容器交集）、命中（点击落在 DOM 还是视图）、
层级（`contentView.children` 顺序）、SNI/窗口层级。

### 12.4 性能验收

按 §8.2 门槛，在 L1/L3/L6 三条 e2e 里打印 `enterLive→shown` 毫秒数；超门槛只警告不失败（首版校准）。

---

## 13. 分阶段实施

| 阶段 | 目标 | 文件清单 | 验收 | 风险 / 回滚 |
|---|---|---|---|---|
| **A0** | 单例 + 状态机 + 关标签回路 | `lib/liveView.ts`（新）、`lib/liveView-test.ts`（新）、`store/useBoardStore.ts`、`components/RightPanel.tsx`、`package.json` | L3、L4；`test:live-view` 绿 | `focusNode` 改签名会波及 e2e → 保留同名壳；回滚 = 删字段、恢复 `focusedNodeId` 判定 |
| **A1** | Live 徽标 + loading/error/pruned + 崩溃面 | `components/board/ArtifactNodeView.tsx`、`board/board.css`、`components/WebTab.tsx`、`electron/embed.ts`（`render-process-gone` + `crashed` + TTL 空闲扫描）、`store/useAppStore.ts`（embed 镜像加 `crashed`） | L1、L5、L8、L9 | 只加类与状态，不动链路；回滚 = 移除新类/CSS |
| **A2** | 版本回流正确性（修 G4/G5） | `store/useBoardStore.ts`（published handler）、`store/useAppStore.ts`（面板发布后 rebase） | L6、L7 | 会改变「别处发布推进节点」的既有行为 → 需在 PR 说明中标注语义变更 |
| **A3** | 键盘/a11y/Esc 栈 + composer 遮挡 | `components/RightPanel.tsx`、`components/WebTab.tsx`、`artifacts/inspector.js` | L10 + 键盘手测 | Esc 栈可能与 Board 的 Esc 抢事件 → 用捕获层 + 消费标记 |
| **B1** | 画布内贴片（flag `boardLiveInline`） | `electron/embed.ts`（per-view bounds）、`electron/main.ts`（`embed:entry-bounds`）、`components/board/LivePatchLayer.tsx`（新）、`BoardCanvas.tsx` | 仅 §12.3 场景 | 高：transform/裁剪/命中/层级；默认关，回滚 = 关 flag |

依赖：A1 依赖 A0 的状态字段；A2 可与 A1 并行；B1 必须 A 全绿 + 真实需求确认。

## 14. 开放问题（需拍板，各给推荐默认值）

| # | 问题 | 推荐默认 | 影响 |
|---|---|---|---|
| Q1 | Phase B（画布内贴片）是否值得做 | **先不做**；A 上线 4 周后按「进入 LiveView 次数/板」决定 | 决定是否投入 per-view bounds + 层级改造 |
| Q2 | follow latest 节点在别处发布后，正在看的 LiveView 是否自动跳新版 | **不自动跳**，只提示「有新版本」；用户点「重载」才换 | 自动跳会打断滚动/评论/选区 |
| Q3 | 视图池上限与休眠 TTL | 保持 `MAX_EMBED_VIEWS=12`、TTL 10min | 改小会增加重建次数，改大会涨内存 |
| Q4 | 关闭 FocusView 标签的语义 | **等于回 Board**（不是关板、不是清空） | 决定 G3 的修法 |
| Q5 | pinned 节点是否随「本节点」设计发布 rebase | **是**（现状）；别处/Agent 发布不 rebase | A2 的语义边界 |
| Q6 | 是否允许同一产物同时开 latest 与 pinned 两个标签 | **允许**（对照用），但只有当前聚焦节点是 live，另一个是普通预览 | 影响单例判定键（按 boardId 而非 artifactId） |

> 待确认项不阻塞 A0/A1：两阶段都可按推荐默认值先落地，Q1 只需在 A 完成后再回答。

---

## 15. 代码细节附录

### 15.1 事件与消息契约（精确字段，照抄即可）

| 通道 | 方向 | 形状（已实现） | 消费点 |
|---|---|---|---|
| `embed-nav` | main → renderer | `EmbedNavState = { ready, visible, attached, url, title, activeId, canGoBack, canGoForward, targets: EmbedTargetInfo[] }`；`EmbedTargetInfo = { id, url, title, loading, sid, visible, srcPath, sleeping, restoring }` | `bridge.onEmbedNav` → `useAppStore.embedNav` + `syncWebTabs('native', …)` |
| `artifact_inspector` | bridge → renderer | `{ workspace, session_id, artifact, version, message: { type, payload } }`；`type ∈ { inspector_enabled, inspector_disabled, design_action, context_action, design_focus_composer }` | `useAppStore` 事件 switch（`case 'artifact_inspector'`） |
| `design_action.payload` | 页面 → 宿主 | `{ action, tool, phase, selector, tag, dataSrc, text, count, selectors, kind }`；`action ∈ { select, hand, text, comment, ask, properties, reload, exit }` | `HOST_DESIGN_ACTIONS` 过滤 → `artifactDesignUiAction[srcPath]` → `WebTab` 消费 |
| `artifact_selection` | bridge → renderer | `{ workspace, session_id, src_path, message: { payload: { artifactId, version, versionId, page, kind: 'element'\|'text'\|'region'\|'none', refs: [{ dataNid, selector, dataSrc, text, rect, viewport, theme, outerHtml, styles }] } } }` | `applyArtifactSelection` → `chipsFromSelectionMessage` → `htmlSelectionRefsFromChips` |
| `artifact_published` | bridge → renderer | `{ workspace, session_id, artifact_id, version, version_id }` | `notifyBoardPublished` + `rebaseArtifactChips` |
| `artifact:preview` 回执 | main → renderer | `{ ok, url, version, versionId, design?: ArtifactDesignInfo }`；`ArtifactDesignInfo = { mode:'full'\|'reference'\|'none', reason, editable, entry, type, partial, max_elements, canvas?, board?, boards? }` | `openArtifactTab` 写 `artifactViewMeta` / `artifactDesign` |

### 15.2 函数级改动点（A 阶段最小集）

| 文件 : 函数 | 现状 | 改成 |
|---|---|---|
| `useBoardStore : focusNode` | 直接 `set` + `openArtifactTab` | 保留签名，函数体改调 `enterLive`；`open:false` 与 `setBoardFocus` 留在 `enterLive` 内 |
| `useBoardStore : BoardState` | `focusedNodeId?: string` | 加 `live?: LiveSession`；`focusedNodeId` 保留为派生（`live?.target.nodeId`）供旧代码读 |
| `useBoardStore : setBoardPublishedHandler` | 对全部同 artifact 节点写 `version: v` | 删掉这段写回；改为 `dropCovers` + `note`；follow 节点只靠 `resolvedArtifactVersion` 自然前移 |
| `useAppStore : applyArtifactDesignOps` 成功分支 | 只更新 `artifactViewMeta` | 追加：`const f = boardFocusBySrcPath[srcPath]; if (f) useBoardStore.getState().updateArtifactNodeVersion(f.nodeId, version)` |
| `useAppStore : openArtifactTab` | 失败即 toast | 失败时若 `live` 存在 → `setLiveState('stale', {error})`，由返回条显示，不重复 toast |
| `RightPanel : boardFocusVisible` | `boardFocused && !boardOpen && tabs.some(…)` | `!!live && live.state !== 'closed'`（G3：关标签也能回板） |
| `ArtifactNodeView : Props` | `{ node, selected, onPointerDown, onOpen }` | 加 `liveState?: LiveState`；渲染 `data-live-state` 与 `.is-live/.is-pruned/.is-error` |
| `WebTab : 根节点` | `.file-preview` | 加 `data-live-view={isArtifact ? '1' : undefined}` `data-live-state`（来自 `useBoardStore(s=>s.live?.state)`） |
| `embed.ts : createEntry` | 只有 `did-fail-load` 空处理器 | 加 `render-process-gone` → `entry.crashed=true` + `pushEmbedNav()`；`will-navigate` 白名单 |
| `embed.ts : applyViewBounds` | 对所有视图同一 rect | 拆成 `setEntryBounds(id, rect)` + 保留全局函数给旧调用方（Phase B 用新函数） |

### 15.3 归约器（可直接落盘到 `lib/liveView.ts`）

```ts
export type LiveEvent =
  | { type: 'ENTER'; target: LiveTarget }
  | { type: 'VIEW_CREATED'; viewId: string }
  | { type: 'DOC_COMMITTED' } | { type: 'LOAD_FAIL'; error: string }
  | { type: 'SHOW' } | { type: 'HIDE' }
  | { type: 'DESIGN_ON' } | { type: 'DESIGN_OFF' }
  | { type: 'APPLY' } | { type: 'PUBLISHED'; version: number } | { type: 'RELOAD' }
  | { type: 'VERSION_GONE' } | { type: 'PROCESS_GONE'; reason: string }
  | { type: 'TAB_CLOSED' } | { type: 'BOARD_CLOSED' }

export function nextLiveState(cur: LiveState, ev: LiveEvent): LiveState | null {
  const t = TRANSITIONS[cur]?.[ev.type]
  return t ?? null            // null = 非法转移：调用方 assert 并打日志，不静默吞
}

const TRANSITIONS: Partial<Record<LiveState, Partial<Record<LiveEvent['type'], LiveState>>>> = {
  idle:      { ENTER: 'mounting' },
  mounting:  { VIEW_CREATED: 'loading', VERSION_GONE: 'pruned', LOAD_FAIL: 'crashed', TAB_CLOSED: 'closed' },
  loading:   { DOC_COMMITTED: 'ready', LOAD_FAIL: 'crashed', PROCESS_GONE: 'crashed', VERSION_GONE: 'pruned' },
  ready:     { SHOW: 'live', HIDE: 'ready', DESIGN_ON: 'editing', RELOAD: 'reloading', TAB_CLOSED: 'closed' },
  live:      { HIDE: 'ready', DESIGN_ON: 'editing', RELOAD: 'reloading', PROCESS_GONE: 'crashed', TAB_CLOSED: 'closed' },
  editing:   { APPLY: 'publishing', DESIGN_OFF: 'live', HIDE: 'ready', PROCESS_GONE: 'crashed' },
  publishing:{ PUBLISHED: 'reloading', LOAD_FAIL: 'crashed' },
  reloading: { DOC_COMMITTED: 'live', LOAD_FAIL: 'crashed' },
  stale:     { RELOAD: 'reloading', TAB_CLOSED: 'closed', BOARD_CLOSED: 'closed' },
  pruned:    { TAB_CLOSED: 'closed', BOARD_CLOSED: 'closed' },
  crashed:   { RELOAD: 'reloading', TAB_CLOSED: 'closed', BOARD_CLOSED: 'closed' },
  closed:    {},
}
```

### 15.4 渲染层如何得知 `ready`（现状缺口 + 落点）

主进程**不推** `did-finish-load` 的专用事件，只推 `embed-nav`（`pushEmbedNav()` 在导航/加载/显隐后调用）。
因此状态派生放在 `bridge.onEmbedNav` 回调里，用 `targets` 反查：

```ts
const tp = nav.targets.find((x) => x.id === live.viewId)
if (!tp) return setLiveState('closed')                       // 条目消失 = 真关闭
// crashed 必须排在 loading/sleeping 之前：崩溃后 getURL() 仍是旧 URL、isLoading() 为 false，
// 先判 loading 会把崩溃误判成 ready（2026-11-22 审计）。
if (tp.crashed) return setLiveState('crashed')                // A1 新增字段
if (tp.sleeping) return setLiveState('ready')                 // 休眠 = 保活未销毁
if (tp.restoring) return setLiveState('loading')
if (tp.loading === false && tp.url && tp.url !== 'about:blank') setLiveState('ready')
```

注意：`loading:false` 只表示「当前没有在加载」，不代表文档可交互；`ready` 只用于**显示骨架的退出**，
真正的可交互判定仍是 `did-finish-load` 后页面自己的 `inspector_ready`（设计态）或首次 `selection_changed`。

### 15.5 i18n 新增键（`src/i18n.ts`，zh / en 各一份）

| key | zh | en |
|---|---|---|
| `bd.live.badge` | `LIVE` | `LIVE` |
| `bd.live.opening` | `打开中…` | `Opening…` |
| `bd.live.pruned` | `已回收` | `Retired` |
| `bd.live.openLatest` | `打开最新版` | `Open latest` |
| `bd.live.stale` | `有新版本 v{n}` | `Newer v{n}` |
| `bd.live.crashed` | `页面已停止` | `Page stopped` |
| `bd.live.reload` | `重载` | `Reload` |
| `bd.live.closed` | `页面已关闭，已回到画板` | `Page closed — back to board` |

### 15.6 测试脚手架（与现有 `scripts/test-*.mjs` 同款）

```js
// scripts/test-live-view.mjs 骨架：不启 Electron，只测归约器 + 版本解析
const mod = await import(bundle('src/lib/liveView.ts'))
assert(mod.nextLiveState('loading', { type: 'DOC_COMMITTED' }) === 'ready', 'loading→ready')
assert(mod.nextLiveState('loading', { type: 'DESIGN_ON' }) === null, '非法转移必须为 null')

// 原生 e2e 探针（沿用 artifact_board_e2e.cjs 的写法）
const e = require('../../dist-electron/embed.js').findEntryBySrcPath(srcPath)
assert(e.shown === true, 'live 可见')                        // 不用 getBounds()
assert(e.view.getBounds().height < panelH, 'Ask dock 占布局')  // 布局类断言才用 bounds
```

断言选择器统一：`.right[data-live-view="1"][data-live-state="…"]`、`.board-node[data-live-state]`、
`[data-board-node-live="1"]`；**不要**用 `.board-node.is-live` 单独做断言（类名可被样式重构改掉）。

### 15.7 仍未闭合的细节（实现时必须回来补）

- `embed-nav` 没有 `crashed` 字段 → A1 要加；否则崩溃态只能靠 `shown===false && url 不变` 猜。
- `pushEmbedNav()` 在 `setVisible` 之外是否覆盖 `render-process-gone` 路径：**待实现时确认**。
- `toDip` 只在 `embed:show/resize` 时算一次；系统字号变化后没有主动重算（§5.6 已记）。
- `sleepEntry` 会 `detach` debugger；唤醒后设计态需要重新握手（`wanted` 保留、`enabled` 必须回 false）。

### 15.8 `enterLive` 依赖的两个 helper（可直接落盘）

```ts
// 版本解析：pin 直接用；follow 先查列表（不花 IPC），再退 bridge。
async function resolveLiveVersion(ref: BoardArtifactRef):
  Promise<{ ok: true; version: number } | { ok: false; error: string }> {
  if (!isFollowLatest(ref)) {
    return ref.version > 0 ? { ok: true, version: ref.version } : { ok: false, error: 'BAD_REF' }
  }
  const known = latestVersionOf(useAppStore.getState().artifacts.items, ref.artifactId)
  if (known > 0) return { ok: true, version: known }
  const r = await useAppStore.getState().getArtifact(ref.artifactId)
  const latest = r.ok ? Number(r.artifact?.latest ?? 0) : 0
  return latest > 0 ? { ok: true, version: latest } : { ok: false, error: r.error ?? 'NO_VERSION' }
}

// viewId：openArtifactTab 不返回 id（回执里没有），只能从 embedNav 反查；
// 首次打开时 nav 推送晚于 open 回执，所以必须短轮询，不能读一次就走。
async function viewIdFor(srcPath: string, timeoutMs = 3000): Promise<string> {
  const t0 = Date.now()
  for (;;) {
    const tp = useAppStore.getState().embedNav?.targets?.find((x) => x.srcPath === srcPath && !x.sleeping)
    if (tp?.id) return tp.id
    if (Date.now() - t0 > timeoutMs) return ''            // 空 = 状态停在 loading，UI 给「仍在加载…」
    await new Promise((r) => setTimeout(r, 50))
  }
}
```

### 15.9 会话句柄与释放（防 timer/listener 泄漏）

```ts
interface LiveHandles {
  timers: Set<ReturnType<typeof setTimeout>>   // ack 超时 / 休眠 TTL / busy 兜底
  unsub: Array<() => void>                     // bridge.onEmbedNav 等订阅
  ro?: ResizeObserver                          // 仅 B1 贴片需要
}
const handles = new Map<string, LiveHandles>()  // key = boardId
```

释放顺序（`exitLive` / `TAB_CLOSED` / `BOARD_CLOSED` 共用）：

```
1) handles.get(boardId)?.timers.forEach(clearTimeout)  → timers.clear()
2) unsub.forEach(fn => fn()); unsub.length = 0
3) ro?.disconnect()
4) bridge.embedEntryVisible(viewId, false)   // 建议新增；旧路径退回 embedHide()
5) clearBoardFocus()                          // 只在退出到 Board / 关闭时
6) 视图：正常退出保活（sleepAfter 10min）；关闭/切板 → closeEmbedTarget
7) handles.delete(boardId); setLiveState('closed')
```

反例（现在的 `focusNode` 就有）：`setTimeout(enable, 60)` / `setTimeout(enable(attempt+1), 80)` 两个定时器
没有任何句柄，用户快速连点两个节点时**旧节点的 enable 仍会执行**，把 `toggleArtifactDesign` 打到已经失焦的
srcPath 上。A0 必须把这两个定时器收进 `handles.timers`，并在 `enterLive` 开头 `epoch+1` 后校验。

---

## 16. 决策记录（2026-11-22）

用户已拍板：§14 的 Q1–Q6 **全部按推荐默认执行**，不再等待。

- Q1：Phase B 画布内贴片先不做；A 上线 4 周后再按数据决定。
- Q2：follow latest 节点在别处发布后不自动跳，只提示“有新版本”，用户点重载才换。
- Q3：视图池保持 12 个 / TTL 10min。
- Q4：关闭 FocusView 标签 = 回 Board。
- Q5：pinned 节点随本节点设计发布 rebase；别处/Agent 发布不 rebase。
- Q6：同一产物允许 latest + pinned 并存，但只有当前聚焦节点是 live。

**实施顺序**：LiveView 实现（A0–A3）排在 P1-5 / P1-6 / P1-9 / P1-10 / P2-11 / P2-12 / P2-13 全部合并验收之后；B1 默认不做。当前只保留本文作为实现依据，不提前改代码。

### 16.1 A0–A3 落地口径（2026-11-22 代码审计后）

1. **G4 口径修正**：`isFollowLatest` 守卫已在 `useBoardStore` 的 published handler 中（b3b4f31）；A2 真正要修的是 **pinned 节点被别处广播推进** + 广播误置 `dirty`。A2 必须同时做「删广播写回」和「面板发布后 rebase」两半，否则 Board E2E 的「返回后版本 = v2」会红。
2. **A1 崩溃字段落点**：`crashed` 加在 `electron/embed.ts` 的 `EmbedTargetInfo` / `targetInfos()` / `EmbedNavState`，以及 `useAppStore` 的渲染层镜像；`electron/main.ts` 的 `embed:status` 不需要单独改。派生状态时 **crashed 必须排在 loading/ready 之前**（见 §15.4）。
3. **TTL**：Q3 的 10min 由 A1 在 `embed.ts` 内做空闲扫描（复用 `sleepEntry`），不新增 IPC；`lib/liveView.ts` 的 `shouldSleep` 只做纯模型。若扫描无法安全实现，回传时明确标注，不许假装已做。
4. **关闭 FocusView 标签**：接受「视图被 `closeTabNow` 销毁，下次进入重新 mounting」，不在 A0 改 `closeTabNow` 的销毁语义；A0 只负责把 `live` 置 `closed` 并回 Board。
5. **A3 Esc 边界**：宿主层（RightPanel / 属性面板 / Ask）用捕获层 + `preventDefault`；页面内（评论 composer / 选区）继续由 `inspector.js` 自己的捕获链处理。**不新增 `before-input-event` 跨进程转发**，因为原生视图获得焦点后宿主收不到 keydown；这是本阶段的明确边界，不再声称覆盖页面内所有层。
6. **A3 composer 遮挡**：按 §10.2 在 `inspector.js` 约 `:2009` 做几何抬升，不改 z-index 体系。
7. **测试脚手架**：用 `desktop/app/src/lib/liveView-test.ts` + `package.json` 的 `test:live-view`（esbuild → `node --test`），不要另写 `scripts/test-live-view.mjs`。
8. **A1 data 属性**：`data-live-view` / `data-live-state` 同时加在 `RightPanel` 的 `aside.right` 和 `WebTab` 的根节点，避免 L1 选择器落空。
9. **B1 不做**：`setEntryBounds` / `embed:entry-bounds` / `LivePatchLayer` / 画布贴片全部不做；A1 只做 `render-process-gone` + `crashed`。
10. **锚点会漂移**：实现时按「文件 + 函数名」定位，行号只作起点；P1/P2 合并后必须重新 grep 锚点。
