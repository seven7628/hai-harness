# 全局产物库 + 画布修复 — 合并验收（2026-11-25）

> 口径以 `docs/GLOBAL_ARTIFACTS_MIGRATION_2026-11-24.md` 为唯一事实源。
> 本文只记录**落地结果与证据**；历史数据不兼容，不迁移、不双读。

## 1. 合并结果（main，未 push）

| 提交 | 内容 |
|---|---|
| `b0fb4ae` | Phase 1：artifacts 包全局 ID/路径/`ListAll`/`LookupEntry`（additive） |
| `7496e06` | 画布 P2-5 命中区 + 对比交互（含本地端口/接缝回归） |
| `e856028` | 迁移契约 + Phase 3b 清单 |
| `ec5cd21` | Phase 2：bridge 全局单库/单锁、全局源码根、命令归属、tools/guard/prompt、沙箱写面 |
| `9f2de96` | Electron：全局根路径模块、list/get 透传 `root`/`workspace`、cover/snapshot 全局根、沙箱 `WithArtifactsRoot` |
| `f652496` | 前端：跨工作区列表、来源 badge、`artifactAbsPath`、无 workspace mock |
| `0750cd7` | Phase 3b：seed/E2E/脚本全量全局根 + 跨工作区原生用例 |
| `26e8701` | 验收修复：Board 导出落全局根；snapshot/whiteboard/device/export 用例对齐 schema 3 与全局 entry |

## 2. 最终行为

### 磁盘与身份

```
$HOME/.go-code/artifacts/          # 0700；HAI_ARTIFACTS_DIR 可覆盖
  <slug>/...                       # 源码（也可由 Agent write_file 写）
  index.json / index.journal / LOCK
  idx/ blobs/ scratch/
  exports/                         # artifact 导出 <id>-v<N>/；Board 导出平铺 board-<id>-v<N>.<ext>
  art_<8hex>/v<N>/...              # 版本库
```

- `ArtifactID = art_ + sha256(entry)[:8]`，entry 全局相对 `<slug>/...`，**不含工作区**。
- `WSKey` = 首次发布的工作区绝对路径；跨工作区发布**不覆盖**，只做来源 badge/审计。
- 同一 entry 在任意工作区 = 同一 id；`ListAll` 全局返回，`workspace` 只是可选来源筛选。
- 单 Store / 单锁 `<root>/LOCK`：进程内按全局根单例；活锁 → READONLY，死锁接管。

### 工作区限制

- 读：list/get/export/cover/预览内容跨工作区；list 不传 workspace = 全量。
- 写：publish/save/design apply/delete/rename 需要活动 workspace（审计/session/preview），
  但**不按来源拒绝**。
- 预览宿主仍 per-workspace（`ws_<key>` 签名/Cookie）；内容来自全局库。
- Agent `write_file`：允许 `<root>/<slug>/...`；拒绝 `index.json`/`LOCK`/`idx`/`blobs`/
  `scratch`/`exports`/`art_*` 等库内部写。项目会话沙箱 `WithArtifactsRoot` 只给源码写面；
  Hub/插件/只读转换不获得全局写权限。
- 旧 `<ws>/artifacts`、`<ws>/.artifacts` 不读、不建、不迁移。

## 3. 测试证据

### Go

| 命令 | 结果 |
|---|---|
| `go build ./...` / `go vet ./...` | 通过 |
| `go test ./artifacts ./tools/builtin ./sandbox -count=1` | 通过 |
| `go test ./desktop/bridge -count=1` | 通过（~200s；一次 `TestPtyHistoryTrimSendsGap` 既有 PTY flake，单独 `-count=3` 与重跑全量均绿） |

### TypeScript / 构建

| 命令 | 结果 |
|---|---|
| `npx tsc --noEmit` | 通过 |
| `npx tsc -p tsconfig.electron.json --noEmit` | 通过 |
| `npx vite build` | 通过 |
| `npm run build:electron` | 通过 |
| `go build -o desktop/app/dist/hai-bridge ./desktop/bridge` | 通过 |

### 单元/纯脚本

`test:artifact-tab` 84、`test:artifact-cover` 23、`test:artifact-lint` 108、
`test:artifact-design` 145、`test:artifact-selection` 26、`test:artifact-export` 18、
`test:artifact-snapshot` 29、`test:artifact-paths` 6、`test:artifact-list` 6 均通过。
Phase 3b 的 25 条纯脚本套件（board/variant/canvas/whiteboard/node-state/live-view）全绿。

### Electron 原生 E2E（不用 Playwright）

| 套件 | 结果 |
|---|---|
| **global_artifacts（新增）** | 通过：A 发布 → 切 B 仍可见/可读/可改 → 切回 A 见 v2；来源 badge 仍 A；两个工作区无旧产物库 |
| artifact-snapshot | 通过（含 prune 传全局根） |
| artifact-delete | 通过 |
| toast-overlay / artifacts-overlay | 通过 |
| canvas-fullpage | 124/124 |
| canvas-comments | 80/80 |
| canvas-generate | 74/74 |
| canvas-compare | 73/73 |
| canvas-device | 112/112 |
| canvas-live-layer / live-switch / design | 48/48、26/26、28/28 |
| artifact-whiteboard / board / design / design-toolbar / design-host | 全部通过 |
| workbench-board / board-ask / board-edges / board-export | 全部通过；导出落 `<root>/exports/board-<id>-v<N>.<ext>` |

`test:creator-mode` 已接入 `global_artifacts`、`toast-overlay`、`artifacts-overlay`、
`test:artifact-paths/list/snapshot`；**整链 exit 0**（5796 行日志，全部子套件通过）。
为跑通长链，同时修正了两处既有陈旧断言：终端成为第四个 `ADDABLE_KINDS`、右栏第一个
`.tab-collapse` 已是白板入口（最大化改用 `[aria-pressed]` 精确定位）。

## 4. 已知边界 / 偏差

1. **预览 URL 不暴露 entry**：走 `ws_<key>/<id>/<v>/<签名 token>?e=...` 的签名路由；
   entry 由 host 侧映射，页面内容证明用的是全局 `<slug>/...`。不要按 URL 含 entry 断言。
2. **Board 导出**：生产仍弹「另存为」让用户选位置；`HAI_E2E=1` 固定写 `<root>/exports/`，
   不再写 `<ws>/exports`。artifact 导出（html/markdown/zip）落 `exports/<id>-v<N>/`。
3. **旧板兼容**：schema 1/2 可读，保存升 3；`schema 2 + comments` fail closed。
4. **沙箱边界**：Windows/Linux 的 bash 侧仍只有文件工具闸（既有已知限制，§12.2 M18）；
   macOS 项目会话由 Seatbelt `WithArtifactsRoot` 约束，Hub/插件不放开。
5. **历史数据**：不迁移；旧 `<ws>/.artifacts` 不读。回滚只能回滚代码，旧库不会被删除。
6. `test:creator-mode` 里 `e2e:artifacts-page` 属于既有 Playwright 页面校验，未纳入
   Electron 原生口径；本次迁移以原生 `global_artifacts` + 各 artifact/canvas 套件为准。

## 5. 清理

合并后删除 worktree/分支：`global-artifacts-core`、`global-artifacts-bridge`、
`global-artifacts-electron`、`global-artifacts-frontend`、`global-artifacts-e2e`、
`canvas-fixes`。主树不保留 `dist/`、`dist-electron/`、`.artifacts/`、`free-stale-stack.mjs`。
