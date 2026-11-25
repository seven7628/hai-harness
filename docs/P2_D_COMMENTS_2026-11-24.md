# P2-D 板级评论（board.json schema 3）实施与验收 — 2026-11-24

分支 `p2-comments`（基于 main `d80e18e`）。契约：`docs/P2_C_D_CONTRACT_2026-11-24.md` §2；
计划：`docs/DESIGN_WORKBENCH_IMPLEMENTATION_PLAN_2026-11-21.md` P2 段（§1916–1943）。

## 1. 文档形状（schema 3）

```json
{
  "schema": 3,
  "title": "…",
  "nodes": [],
  "edges": [],
  "comments": [
    { "id": "c_mwvkkw04", "x": 100, "y": 480, "nodeId": "c1",
      "body": "这里留白太多，往左收 8px", "author": "阿珂",
      "createdAt": 1795577663236, "resolvedAt": 1795577669999 }
  ]
}
```

| 字段 | 规则（Go 与 TS 两侧同一份） |
|---|---|
| `id` | 1..64 个 `[A-Za-z0-9_-]`，板内唯一 |
| `x` / `y` | 世界坐标；有限且 `|v| ≤ 1e7` |
| `nodeId` | 可选锚点；添加时**恰好选中 1 个节点**才记；节点被删后评论仍有效（不做悬空校验） |
| `body` | trim 后 1..2000 字符（按字符/rune 计） |
| `author` | ≤ 80 字符；空串归一化为缺省 |
| `createdAt` | epoch 毫秒**整数** > 0 |
| `resolvedAt` | 缺省 = 未解决；给了就必须是 > 0 的整数 |
| 条数 | 每板 ≤ 200 |

归一化：`"comments": []` 与"没有 comments"是同一份文档 —— 读入归 `nil`/`undefined`，
写出按 `omitempty` 省略。所以"删掉最后一条评论"之后，字节里**没有** `comments` 键。

## 2. schema 迁移与拒绝（实测）

| 输入 | 行为 |
|---|---|
| `schema: 1` | 能读（`boardDocV1` 严格形状）；带任何新字段（groups / comments / artifact.viewport / variant）→ `BOARD_INVALID`（unknown field） |
| `schema: 2` | 能读；内存归一成 3；**带 `comments` 一律拒**（含 `[]` 与 `null`）→ `BOARD_INVALID` |
| `schema: 3` | 当前形状；保存/apply 时**字节原样返回**（不重编码，不制造假 diff） |
| `schema: 4+` | `BOARD_SCHEMA_NEWER`（**不是** `BOARD_INVALID`：修法是升级客户端，不是改 JSON） |
| 保存（`board_save`）schema 1 / 2 | 升级写 3（只改 schema 数字，内容零变化；`BoardDocToCurrentSchema` 里显式 `doc.Schema = BoardSchema`） |
| `board_apply` 一份 schema 1 / 2 板 | 输出 schema 3（`ApplyBoardOps` 出口显式写 `BoardSchema`，不依赖 decode 归一） |
| `board_create` 缺省空白板 | 直接是 `{"schema":3,"nodes":[]}`；带 payload 的 create/duplicate 仍按调用方字节原样落盘 |
| `board_get` 的 `schemaUpgraded` | `schema < 3` 即 true（1 **与 2** 都算旧板）——前端提示与"下次保存升 3"一致 |

三个曾经的坑（都已修 + 有测试钉住）：

1. `ApplyBoardOps` 解码后直接 `json.Marshal(doc)`：只改常量会让 apply 继续写 schema 2 →
   `doc.Schema = BoardSchema` 显式写入（`TestApplyBoardOpsUpgradesSchema2`）。
2. `BoardDocToSchema2` 对 schema 2 入参"重编码但没设 Schema" → 升级分支显式设 3，
   并保留"已是最新则字节原样"的契约（`TestBoardSchema2UpgradesToSchema3`）。
3. schema 2 文档带 `comments` 会被 `BoardDoc` 静默收下（它不是未知字段）→ 解码前用
   `map[string]json.RawMessage` 探头部键，**键存在即拒**（`TestBoardSchema2RejectsComments`，
   含 `[]` / `null` / schema 1 两条路径）。

## 3. 代码落点

**Go**

- `artifacts/board.go`：`BoardSchema = 3`（保留 `BoardSchemaLegacy = 1`、新增
  `boardSchemaGroups = 2`）、`BoardComment`、`BoardDoc.Comments`、`rejectLegacyComments`、
  `validateBoardComments` / `validBoardCommentID`、`BoardDocToCurrentSchema`
  （`BoardDocToSchema2` 保留为 deprecated 别名）。
- `artifacts/board_ops.go`：出口写当前 schema；`comments` 对 op 透明（不被重编码洗掉）。
- `desktop/bridge/board_commands.go`：`prepareSave = BoardDocToCurrentSchema`、
  `boardGetExtra` 用 `< BoardSchema`、空白板 `{"schema":3,"nodes":[]}`。

**TS**

- `lib/board.ts`：`BOARD_SCHEMA = 3`、`BOARD_SCHEMA_LEGACY/GROUPS/COMMENTS`、
  `BOARD_READABLE_SCHEMAS = [1,2,3]`、`BoardComment` + 上限常量、`parseBoardComment`、
  `readComments`（fail closed）、`boardToWire` 省略空 comments、`boardFromWire` 三档闸门
  （schema <3 出现 comments → null）。
- `lib/boardComments.ts`（新，纯模型）：`addComment` / `updateCommentBody` / `resolveComment` /
  `reopenComment` / `removeComment` / `commentNumbering` / `sortCommentsForPanel` /
  `visibleComments` / `commentCounts` / `commentFocusViewport` / `formatCommentTime` /
  `commentListIssue`。无 React/DOM 依赖，Node 直接跑。
- `store/useBoardStore.ts`：`commentMode` / `commentDraft` / `activeCommentId` /
  `commentsPanelOpen` / `showResolvedComments` / `commentError` 六个 UI 字段 +
  12 个 action。**只有文档动作走 `commitBoard`**（保存草稿 / 改正文 / 解决 / 重开 / 删除），
  进模式 / 打草稿 / 切卡片 / 居中视口都不进历史、不排保存。`contentKey` 与
  `commitBoard` 的 prune 都覆盖评论（撤销后卡片不会指向一条不存在的评论）。
- `components/board/BoardComments.tsx`（新）：世界坐标钉点 + 新建气泡 + 评论卡 + 面板
  （屏幕坐标，靠 `(screen - viewport) / k` 反解 + `scale(1/k)`）；`components/board/boardComments.css`。
- `components/board/BoardCanvas.tsx`：世界层里插一个 `<BoardComments />`，
  **位置在节点与组头之后、缩放手柄层之前**（DOM 顺序 = 绘制顺序：插在 `head` 之前时，
  后画的节点卡片会盖住钉点 / 评论卡 / 草稿气泡 / 面板 —— 面板按钮"看得见点不到"）。
  钉点刻意**不给 z-index**（靠顺序压住节点，同时不把 8px 的缩放手柄压到下面）；
  评论卡 / 气泡 / 面板各留一个 z-index 作为第二道保险。
  评论模式下空白 `pointerdown` 早退成"开草稿"（不框选、不清选区），长按不弹上下文菜单。
- `components/board/BoardPage.tsx`：工具条按钮 `data-board-comment-mode`（`aria-pressed`、
  未解决条数角标）。
- `i18n.ts`：`bd.cm.*` 35 个键，zh/en 齐平（2985 = 2985）。

**测试**

- `scripts/test-board-comments.mjs`（新，126 项）：纯模型 + 真 store。
- `e2e/native/canvas_comments_e2e.cjs`（新，66 项）+ `e2e/native/seed_comments/main.go`
  （seed schema 2 板 / `read` 子命令按 board_get 读序读回）。
- `scripts/test-css-sanity.mjs`：把 `boardComments.css` 加进检查清单
  （踩过 `--paper-*/` 提前闭合注释 → `.board-cm-pin` 整块被丢弃、钉点只有 5.5px 的坑）。

## 4. 验收（本机实测）

| 命令 | 结果 |
|---|---|
| `npx tsc --noEmit` | 0 错误 |
| `npx tsc -p tsconfig.electron.json --noEmit` | 0 错误 |
| `npx vite build` | 成功（`dist/`） |
| `npm run build:electron` | 成功（`dist-electron/`） |
| `go build -o desktop/app/dist/hai-bridge ./desktop/bridge` | 成功 |
| `go test ./artifacts` | ok（含新增 4 组 schema 3 用例） |
| `go test ./desktop/bridge` | ok（含 board 相关 12 条） |
| `npm run test:board` | 全部通过（347 项） |
| `npm run test:board-store` | 全部通过（72 项） |
| `npm run test:board-create` | 全部通过（53 项） |
| `npm run test:board-ops` | 全部通过（25 项 / 113 条断言） |
| `npm run test:board-comments` | 全部通过（126 项） |
| `npm run test:css` | CSS_SANITY_TEST_PASS |
| `npm run e2e:canvas-comments:native` | ✅ 80/80 通过 |

e2e 实测数字：磁盘 `v1（schema 2）→ v7（schema 3）`（含遮挡回归把那一次拖动也算一次保存），
`comments` 键 `false → false`
（先加一条、再删光）；钉点世界坐标 `(100,480)`（点击处 `(100,480)`）；
一次保存只发一条 `board_save`；`⌘Z` 一次退一条历史。

面板是**两段**（未解决 / 已解决，各有小标题与计数）；「显示已解决」关掉时只留未解决段
（已解决数量仍由顶部计数说明）。

**遮挡回归**（本轮追加，真鼠标）：把卡片节点**拖到钉点正上方**后 ——
`elementFromPoint` 打钉点中心仍命中钉点；真鼠标点下去打开的是评论卡（不是选中节点）；
评论卡的关闭按钮同样命中自己（截图 `comments-occlusion.png`）。面板的「解决 / 删除」、
气泡的「保存 / 输入框」也都用 `elementFromPoint` 做了命中检查。

## 5. 已知偏差

- **编号在删除后前移**（`1,2,3` 删掉 2 → `1,2`）：解决/重开不改号，删除会让后面的号前移
  （留空档会让用户以为"某条丢了"）。
- **评论模式下画布键盘让位**：`c` 进模式后方向键微移 / `Cmd+Z` / `Delete` 都交给评论层
  （Esc 按"草稿 → 评论卡 → 模式"分层退出）。这是**有意**的：评论模式是半模态。
- **面板可独立于模式存在**（`Esc` 退模式不收起面板，面板里有「新建评论」入口）。
- **`author` 目前不由 UI 填写**：模型/契约支持（≤80 字符），界面只写正文，作者字段留给
  后续"当前用户"接入；e2e 断言的是"空作者不写进字节"。
- `npm run test:css` 的清单里新增了 `boardComments.css`（既有文件未改动）。
