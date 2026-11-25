# 全局产物库（跨工作区）迁移契约 — 2026-11-24

> 用户拍板：产物迁移为跨工作区全局库；历史数据**不兼容**；路径统一到 `~/.go-code/artifacts`；
> E2E 同步调整；明确工作区限制。本文是实施唯一口径，子智能体不得自行改路径/ID 语义。
>
> **源码位置（主会话在用户未答复 30 分钟后按字面口径拍板）：源码也全局。**
> `~/.go-code/artifacts/<slug>/` 是唯一源码根；工作区不再有 `artifacts/` 或 `.artifacts/`；
> `entry = <slug>/...`（全局相对）。因此 Board/白板节点不需要再带 workspace 字段：
> entry 本身全局唯一，`Artifact.WSKey` 只做来源 badge/审计。

## 0. 目标与非目标

**目标**
- 一个用户只有一份产物库：所有工作区看到同一批产物，可跨工作区打开、预览、改稿、发布、删除。
- 源码和版本库都在 `$HOME/.go-code/artifacts` 下；工作区目录不再有 `artifacts/` 或 `.artifacts/`。
  **这是主会话的最终选择：源码也搬，不做“只搬版本库”的双布局。**
- 产物身份不再含工作区；产物记录**来源工作区**（provenance/UI 标记），但不因切换工作区改变。
- 读（list/get/export/cover/预览快照）跨工作区；写（publish/save/design apply/delete/rename）也不按
  来源工作区设限 —— 只要求调用方有活动工作区做审计/session/preview host。
- 旧 `<ws>/artifacts` 与 `<ws>/.artifacts` 不读取、不迁移、不自动删除；新代码视而不见。

**非目标**
- 多 frame 同时 live、B1 画布内贴片（既有非目标）。
- 跨机器同步、云库、用户账号级多租户。
- 旧数据迁移/双读。

## 1. 磁盘布局

```
$HOME/.go-code/artifacts/          # 全局根（0700）
  <slug>/                          # 产物源码（Agent write_file / 用户文件）
    index.html
    ...
  index.json                       # 版本库索引
  index.journal
  idx/bypath/...
  blobs/...
  scratch/                         # 草稿区
  exports/                         # 导出（用户可见；artifact 导出按 <id>-v<N>/ 分目录，Board 导出平铺）
  art_<8hex>/                      # 版本库产物目录（保留前缀）
    meta.json
    v1/manifest.json ...
  LOCK                             # 全局写锁（内容 = pid）
```

- `$HOME` 由 bridge 的 HOME 决定；E2E 用临时 HOME，天然隔离到 `$TMP/.go-code/artifacts`。
- 可选 `HAI_ARTIFACTS_DIR` 环境变量覆盖全局根（测试/便携模式）；生产默认不设。
- 源码 slug：`[a-z0-9][a-z0-9-]{0,63}`，全局唯一；保留名不能用作 slug：
  `index.json`、`index.journal`、`idx`、`blobs`、`scratch`、`exports`、`LOCK`，以及任何 `art_` 前缀。
- Board/白板/Design 的入口仍是 `board.json` / `whiteboard.json` / design 入口，但路径相对全局根：
  `<slug>/board.json`、`<slug>/index.html`；**不再有 `artifacts/` 前缀**。
- 新建画布默认 slug `board`、`board-2`…（全局找空位）；复制板 `<源 slug>-copy`、`-copy-2`。
- 导出落点 `$HOME/.go-code/artifacts/exports/`；artifact 导出按 `exports/<id>-v<N>/` 分目录，
  Board 导出（json/png/pdf）平铺为 `exports/board-<id>-v<N>.<ext>`（文件名自带 id/版本，不会撞名）。

## 2. 身份与元数据

- `ArtifactID = "art_" + sha256(entry)[:8]`，`entry` = 全局根相对 posix（如 `landing/index.html`）。
  **不含工作区**；同一个 entry 在所有窗口/工作区是同一个 id。
- `Artifact.WSKey` 语义改为**来源工作区绝对路径**（第一次 publish 时记录；后续跨工作区发布不覆盖）。
- `ArtifactListItem` 新增 `workspace`（来源工作区，可空）；前端在卡片/抽屉显示来源工作区标记。
- 版本 manifest 的 `Files` 键 = 全局根相对 posix；`ArtifactRootFor(entry, typ)` 返回 `<slug>`（design 为 boards 父目录）。
- 旧 ID 不兼容：不读取旧 manifest，不尝试复用旧 `art_*` id。

## 3. 工作区限制（明确口径）

| 操作 | 需要 workspace | 按来源工作区过滤 | 说明 |
|---|---|---|---|
| list / get / export / cover 读 | 否 | 否 | 全局可见；list 可带 `workspace` 仅作来源筛选参数（可选） |
| preview | 是 | 否 | 预览宿主仍按活动工作区隔离运行时/错误/视图；内容来自全局库 |
| publish / save / design apply / rename / delete | 是 | 否 | workspace 仅用于审计/session/preview，不阻止跨工作区改稿 |
| Agent write_file 到全局根 | 会话有 workspace | 否 | 选区守卫 root = 全局根；只允许本次选区版本 Files 集合 |
| bash/run_python | 会话 workspace cwd | 否 | 沙箱显式开放全局根读写；不得因此开放其他工作区任意路径 |

- `artifact_*` 命令不再有 `a.WSKey != wsKey` 的归属拒绝。
- 写锁是**全局单锁**（`<root>/LOCK`），不再按工作区各一把；两个窗口仍按 pid 存活判定只读/接管。
- 写类命令的审计/事件 `workspace` 字段 = 调用方活动工作区，不是产物来源。

## 4. 前端契约

- 产物管理页/抽屉/Board picker 全部列全局条目；不再按活动工作区过滤。
- 列表卡片新增来源工作区 badge；无活动工作区时可打开产物页并 list/get（若 UI 入口允许）。
- 打开/预览/改稿仍用 `artifact:<id>` / `artifact:<id>@vN` 身份，不变。
- Board ArtifactNode 的 `entry` 是全局相对路径；Picker 返回全局 entry。
- 删除/改名/导出文案不再出现“工作区”归属限制。
- 任何 `srcPath` 仍是 ID 形状（`artifact:`），不把绝对源码路径写进标签身份。

## 5. Agent / 工具契约

- Agent prompt 明确给出 `Artifacts root: <绝对路径>`，要求产物写到 `<root>/<slug>/...`；
  禁止再写 `<workspace>/artifacts/...`。
- `write_file`/`edit_file` 接受绝对路径；`artifact_publish` 的 `entry` 接受绝对路径或全局相对路径；
  二者都归一成全局相对 entry。
- `artifact_promote`：从工作区 `.scratch/<name>` 复制到全局根 `<slug>`；目标已存在 → `TARGET_EXISTS`。
- `artifact_export` 从全局 `exports/` 输出。
- 守卫 `Activate(sid, globalRoot, version.Files)`；`allowedPaths` 全局相对；校验时绝对路径按 globalRoot 归一。
- 沙箱：项目会话 `WithArtifactsRoot(globalRoot)` —— 整根 read/write 放行（源码可写），
  `index.json`/`index.journal`/`LOCK`/`idx`/`blobs`/`scratch`/`exports`/`art_*` 写拒绝、读放行；
  不开放其他工作区路径；Hub/插件/只读转换不获得全局写权限（沿用既有 hub 边界）。

## 6. E2E / 测试

- 所有 seed 工具写 `$HOME/.go-code/artifacts/<slug>/...`；board/whiteboard 的 entry 去掉 `artifacts/` 前缀。
- `workspace` 仍作为命令参数（审计/预览 host），但同一产物可以从第二个工作区 list/get/预览。
- 新增跨工作区用例：ws A 创建/发布 → ws B 列表能看到 → ws B 打开/改稿/发布 → ws A 看到新版本；
  ws A 的旧 `<ws>/artifacts`、`<ws>/.artifacts` 不参与。
- 所有旧路径断言更新；不保留兼容测试。
- E2E 的临时 HOME 保证不碰真实 `~/.go-code/artifacts`。

## 7. 实施阶段

1. **Core additive**（`artifacts` 包）：新增全局 ID/ListAll/LookupEntry/来源工作区字段/路径校验，
   不改变 bridge 现有调用行为；`go test ./artifacts` 绿后合并（main 仍绿）。
2. **Bridge switch**（`desktop/bridge`）：全局单 store/锁、源码根、路径解析、命令归属、preview/board/
   whiteboard/design、工具/守卫/prompt；`go test ./artifacts ./desktop/bridge` 绿。
3. **Frontend + E2E**：列表全局/来源 badge/无工作区读取、Board picker、所有 seed/e2e、跨工作区用例。
4. **收尾**：文档、`test:creator-mode`、全量 tsc/build/原生 e2e、worktree 清理。

## 8. 禁止事项

- 不写双读/迁移代码；不读取旧 `.artifacts`。
- 不把全局根塞进工作区 trick（软链、把 HOME 指到 ws 等）。
- 不允许 slug 越出全局根、`..`、绝对路径逃逸、保留名/`art_` 前缀。
- 不让 `artifact_cmd_*` 再按 `WSKey` 拒绝跨工作区操作。
- 不提交 `.artifacts/`、`dist/`、`dist-electron/`、`free-stale-stack.mjs`。


## 9. 实施状态（2026-11-25）

四个阶段均已落地并合并到 main（未 push；GitHub 不可达）：

| 阶段 | 合并提交 | 内容 |
|---|---|---|
| Phase 1 | `b0fb4ae` | artifacts 包全局 ID/路径/ListAll/LookupEntry（additive） |
| Phase 2 | `ec5cd21` | bridge 全局单库/单锁、全局源码根、命令归属、tools/guard/prompt、沙箱写面 |
| Phase 3a | `9f2de96` / `f652496` | Electron 全局根/IPC 透传 + 前端跨工作区列表/来源 badge |
| Phase 3b | `0750cd7` / `26e8701` | seed/E2E/脚本全量全局根 + 跨工作区原生用例 |

验收（详见 `docs/GLOBAL_ARTIFACTS_ACCEPTANCE_2026-11-25.md`）：

- `go build ./...`、`go vet ./...`、`go test ./artifacts ./tools/builtin ./sandbox`、`go test ./desktop/bridge` 全绿。
- `npx tsc --noEmit`、`npx tsc -p tsconfig.electron.json --noEmit`、`npx vite build`、`npm run build:electron` 全绿。
- 新增 `e2e:global-artifacts:native`：A 发布 → 切 B 可见/可读/可改 → 切回 A 看到 v2，两个工作区无旧产物库。
- 全部受影响的原生 e2e（snapshot/delete/board/design/whiteboard/canvas/export/toast/overlay/live）通过；
  `test:creator-mode` 已接入新用例。
