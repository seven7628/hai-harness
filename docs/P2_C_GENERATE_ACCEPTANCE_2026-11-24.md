# P2-C 生成意图（生成 N 个风格）验收记录 — 2026-11-24

分支 `p2-generate`（基于 main `d80e18e`）。契约：`docs/P2_C_D_CONTRACT_2026-11-24.md` §1。

## 1. 一句话

BoardAsk 输入条上多了一个紧凑控件「生成 N 个风格」（2/3/4，默认 3）：源 ArtifactNode
右侧立刻出现 N 个**临时占位格**（generating），Agent 每发布一个**同 artifactId 的新版本**
（`artifact_published`）就落成一个真 ArtifactNode（pin 到该版本）；全部到齐后自动组成
`axis=style` 变体组（row / gap 24 / base = 首个）并 fit。取消 / 90s 超时 / Ask 结束只清
临时态，已落位保留；**整次意图只占一条撤销历史**。

不改 `board.json` schema、不改 Go、不改评论。

## 2. 数据与状态

### 2.1 纯模型 `src/lib/boardGenerate.ts`

| 导出 | 作用 |
| --- | --- |
| `GEN_COUNT_MIN/MAX/DEFAULT` = 2 / 4 / 3 | 数量区间与默认值 |
| `GEN_SLOT_GAP` / `GEN_GROUP_GAP` = 24 / 24 | 占位间距 = 建组 row/gap，落位不跳位置 |
| `GEN_TIMEOUT_MS` = 90_000 | 与 Ask 同一口径的硬超时 |
| `GEN_STYLE_TEMPLATE` = `风格 {n}` | 落位 label 与变体 style 的唯一来源 |
| `clampGenCount(n)` | 非法回落 3，越界夹到 [2,4] |
| `planGenerationSlots(frame, n, label)` | 源节点右侧 24px 起横排，尺寸复制源 frame |
| `pendingSlots(intent)` | 只给还没落位的槽（画布只画这些） |
| `nextGenerationSlot(intent, v)` | 四条判据：`v > baseVersion` / 未消费 / 槽位剩余 / `v > 0` |
| `buildGeneratedNode(intent, slot, v)` | id `gen_<intentId>_<i>`，`artifact.version` pin 到 v，复制 entry/display/viewport，`label = 风格 i`（不带 variant） |
| `landedNodeIds(intent, board)` | 只返回还在板上的落位节点（用户可能中途删/撤销） |
| `buildGenerationPrompt(input)` | `buildBoardAskPrompt(input)` + 追加「生成模式」段（**普通 prompt 一字不改**） |

### 2.2 store 临时态（`useBoardStore`）

```ts
generation: GenerationIntent | null   // 临时态：不写盘 / 不进历史 / 不参与框选
startGeneration(input)                // → { ok, intent } | { ok:false, error }
cancelGeneration()                    // 清剩余占位，已落位保留（≥2 建组）
finishGeneration(reason)              // complete | timeout | ask-end | cancel | source-gone | board-closed
consumeGenerationPublish(artifactId, version): boolean
```

`startGeneration` 的入口纪律（逐条对应断言）：`ready` / 非 busy / 无在跑意图 /
**恰好一个** artifact 节点被选中 / 源 artifactId ≠ 板自身 / `baseVersion > 0`。
被拒时**不动文档、不留意图、不发保存**。

### 2.3 published 匹配规则

```
if 板未就绪 / 已换板（intent.boardId ≠ source.artifactId） → 只丢临时态
if artifactId === 板自身 id                              → 不是生成结果（保存回声）
if artifactId ≠ intent.artifactId                        → 不消费
if 源节点已不在板上                                       → finishGeneration('source-gone')
slot = nextGenerationSlot(intent, version)               → null 则不消费（旧版本/重复/到齐）
```

顺序上：`consumeGenerationPublish` 在 published handler 里**先**于 `saving` 早退执行
（落位自己会排一次 board 保存，那条回声与"Agent 发布了新版本"是两件事），但板自身的
artifactId 一律排除 —— 否则每存一次板都会被当成"又出了一个风格"。

## 3. 一条撤销历史怎么实现

- 第一个落位：`commitBoard(nodes + gen_0)`（正常入口 = 往 `past` 压一份）。
- 第 2..N 个落位：`commitBoard(..., { history: false })` —— 只换文档/标脏/排保存。
- 最后建组：同一个 `history: false`（组节点与组一起写）。

于是 `past` 里只有"生成前"这一份，`Cmd+Z` 一次把 N 个节点 + 组一起撤掉
（e2e 第 5 步同时校验了画布与磁盘）。`undo()`/`redo()`/其它 public action 语义未改 ——
`history` 只是内部 `commitBoard` 的第三个参数。

## 4. 失败 / 取消路径

| 触发 | 行为 | 提示 |
| --- | --- | --- |
| 全部到齐 | 建组 + fit | 无（成功不吵） |
| 90s 硬超时（store 定时器 + BoardAsk 的同一口径） | 清剩余占位，≥2 建组，1 个只 fit | 有落位 → `bd.gen.partial`；0 个 → `bd.gen.none`（note + toast） |
| Ask 结束（`clearAgentBusy` 钩子 / BoardAsk 兜底） | 同上 | 同上 |
| 用户点「取消生成」 | 清剩余占位，≥2 建组；`agentBusy` 落下；迟到的发布不再落位 | 无（显式动作不报警） |
| 源节点被删除（`removeNodes` / 消费时发现） | 收尾，已落位保留（≥2 建组） | `bd.gen.sourceGone`（note + error toast） |
| 换板 / 关板 | 只丢临时态（不建组、不写历史、不排保存） | 无（板都没了） |
| 落位节点被 `Cmd+Z` 撤掉后收尾 | `landedNodeIds` 过滤，组不成立就只留节点 | — |

## 5. 验收命令与原始结果

环境：`desktop/app`，`node_modules` 与主工作树共用（符号链接，未提交）。

| 命令 | 结果 |
| --- | --- |
| `npx tsc --noEmit` | 通过（无输出） |
| `npx tsc -p tsconfig.electron.json --noEmit` | 通过（无输出） |
| `npx vite build` | `✓ built in 6.59s`（仅既有的 chunk > 500 kB 警告） |
| `npm run build:electron` | 通过（tsc -p tsconfig.electron.json） |
| `go build -o desktop/app/dist/hai-bridge ./desktop/bridge` | 通过（34,925,794 B） |
| `npm run test:board-ask` | **13 项 / 58 条断言** 全部通过（普通 Ask prompt 零回归） |
| `npm run test:board-generate` | **25 项 / 198 条断言** 全部通过 |
| `npm run test:board-store` | **72 项** 全部通过 |
| `npm run test:variant-group` | **193 项断言** 全部通过 |
| `npm run test:css` | `CSS_SANITY_TEST_PASS` |
| `npm run e2e:canvas-generate:native` | **74/74 项通过**（连续两次运行一致） |

e2e 覆盖（真 Electron / 真 bridge / 真工具发布 / 假 Provider 只做上游）：
3 个占位格（世界坐标右排 24、尺寸=源 frame、`data-state=generating`、`pointer-events:none`）
→ prompt 是生成模式且普通 Ask 段一字不改 → 3 次真发布（write_file + artifact_publish ×3）
落成 3 个节点（v2/v3/v4）+ style 组（row/gap24/base=v2）+ 磁盘 board.json 校验
→ **一次 Cmd+Z** 回到生成前（画布 5→2 节点、组框消失、磁盘同步）
→ 再发起（2 个）→ 取消：占位清空、节点数不变、Board/Page 版本都不推进
→ 之后迟到的真发布不落位。

## 6. 已知偏差 / 未做项

- **90s 超时只在单测里验证**（`startGeneration({ timeoutMs: 15 })`），e2e 不等 90 秒；
  产品路径上的两条兜底（store 定时器 + BoardAsk 的 `ASK_HARD_TIMEOUT_MS`）共用同一口径，
  BoardAsk 那条沿用既有的 90s 常量，未在浏览器里实测到点行为。
- 「Ask 结束 → 收尾」这条钩子挂在 `clearAgentBusy` 上：目前所有会提前调用它的路径
  （换板/关板）都已先 `dropGeneration()`，所以它在当前代码里主要是**安全网**；
  真正每天走的是 BoardAsk 的兜底与 store 定时器。
- 噪声：取消用例里假 Provider 对被取消的那次生成仍回了一句文本（不是发布），
  不影响任何断言；真实 Agent 在这种情况下通常会先说明再停。
- 生成节点的卡片标题仍显示产物标题（`artifact.label` 是变体坐标，显示在节点页面区左上角
  的 `.board-node-variant` chip 上）—— 与 P0-F2 变体的既有口径一致，未改卡片标题的取法。

## 7. 文件清单

新增：
- `desktop/app/src/lib/boardGenerate.ts`
- `desktop/app/scripts/test-board-generate.mjs`
- `desktop/app/e2e/native/canvas_generate_e2e.cjs`

修改：
- `desktop/app/src/store/useBoardStore.ts`（generation 临时态 + 4 个动作 + published 消费 +
  `commitBoard(..., { history })` + `fitFrameInView` / `flushSave`）
- `desktop/app/src/components/board/BoardAsk.tsx`（生成控件 / 进度 / 取消 / 生成 prompt / 超时分流）
- `desktop/app/src/components/board/BoardCanvas.tsx`（世界坐标占位覆盖层）
- `desktop/app/src/components/board/board.css`（占位格 + 控件样式，reduced-motion 退化）
- `desktop/app/src/i18n.ts`（zh/en 各 13 个 `bd.gen.*`）
- `desktop/app/package.json`（`test:board-generate` / `e2e:canvas-generate:native`）
