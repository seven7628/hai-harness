# 全局产物库 Phase 3b — E2E/路径对齐清单（2026-11-24）

> 前提：Phase 2 bridge 已合并（全局根 `$HOME/.go-code/artifacts`，源码 `<slug>/...`）。
> 本阶段只改 E2E、seed、脚本与断言；不改生产逻辑（生产问题回 Phase 2）。

## 1. 全局根与隔离

- E2E 进程已把 `HOME` / `HAI_DATA_DIR` 指到临时目录；全局根 = `$HOME/.go-code/artifacts`。
- seed 工具（Go 二进制）必须用**同一个 HOME**（或显式 `HAI_ARTIFACTS_DIR`）：
  - `go build` 用真实 HOME（模块缓存），**运行** seed 用临时 HOME；
  - 不允许写真实 `~/.go-code/artifacts`。
- 每个 e2e 开头断言/打印全局根，失败现场 dump 带 root + 目录内容。
- 旧 `<ws>/artifacts`、`<ws>/.artifacts` 不再创建；测试里也不应再读取。

## 2. Seed 工具（`desktop/app/e2e/native/seed_*/main.go`）

| 工具 | 改动 |
|---|---|
| `seed` | publish 到全局 root；entry `<slug>/index.html` |
| `seed_board` | board.json 在 `<root>/<slug>/board.json`；节点 artifact entry 全局相对 |
| `seed_canvas` | 两/多个产物写到 `<root>/<slug>`；board entry 全局相对 |
| `seed_comments` | board/页面全局根 |
| `seed_design` | design 产物全局根；boards/entry 全局相对 |
| `seed_whiteboard` | whiteboard.json 全局根 |
| `seed_compare` | 对比 e2e 的产物/板全局根 |
| 新增（可选） | `seed_global`：给跨工作区用例造 ws A/B 的产物 |

- 所有 `artifacts.Open(filepath.Join(ws,".artifacts"))` 改 `artifacts.Open(globalRoot)`；
- `NewArtifactID(wsKey, entry)` 改 `NewArtifactIDForEntry(entry)` / `ScopeGlobal`；
- `wsKey` 仅作来源元数据。

## 3. JS e2e（`desktop/app/e2e/native/*.cjs`）

已知直接读旧路径（全部要改）：

- `artifact_snapshot_e2e.cjs`（`.artifacts` / `<ws>` 路径）
- `artifact_delete_e2e.cjs`
- `artifact_board_export_e2e.cjs`
- `artifact_board_ask_e2e.cjs`
- `canvas_fullpage_e2e.cjs`
- `canvas_generate_e2e.cjs`
- `toast_overlay_e2e.cjs`（LOCK）
- `canvas_compare_e2e.cjs`（新，seed_compare）
- `canvas_comments_e2e.cjs`
- 及其它 grep 到 `.artifacts`/`artifacts/` 的断言。

统一 helper（建议新建 `e2e/native/_artifacts_root.cjs`）：

```js
const ROOT = path.join(dataDir, '.go-code', 'artifacts') // 或 process.env.HAI_ARTIFACTS_DIR
const entryOf = (slug, file='index.html') => `${slug}/${file}`
const versionDir = (id, n) => path.join(ROOT, id, `v${n}`)
```

- 断言 `board.json` / manifest 时从 root 读；不再拼 `<ws>/.artifacts`。
- 删除/导出/LOCK 断言路径全部 root 相对。
- `artifact_snapshot` 的 realpath 闸按全局根。
- 所有 seed 调用带 `{ HOME: dataDir }`（GO 模块缓存用 ORIG_HOME 只在 build 时）。

## 4. 脚本（`desktop/app/scripts/*.mjs`）

- `verify_artifacts_page.mjs`：导出落点 `exports/`、卡片入口、来源 badge。
- `test-artifact-tab/cover/lint/design/selection/export`：workspace 可选、entry 全局相对、root 字段。
- `test-board*`/`test-variant*` 的 fixture 路径（纯模型多用 `<tmp>/.artifacts`；改显式 root 或常量）。
- `test-css` 不受影响。

## 5. 跨工作区原生用例（新增）

`e2e/native/global_artifacts_e2e.cjs`（Electron 原生、真鼠标/IPC）：

1. 临时 HOME；建 ws A / ws B 两个目录。
2. 用 seed 在全局根造 `<slug>/index.html` 并 publish（或 UI 创建画布）。
3. 打开 app、工作区 A：产物页看到条目，来源 badge = A。
4. 切到工作区 B（不重启 app）：产物页仍看到同一条，来源 badge 仍是 A；打开预览成功。
5. 在 B 改稿/发布（Design 或 Board 保存），版本推进；切回 A 看到 latest 更新。
6. 断言 `<wsA>/artifacts`、`<wsA>/.artifacts`、`<wsB>/...` 都不存在。
7. 断言全局根在临时 HOME 下，未触碰真实 HOME。

## 6. 验收

- `go test ./artifacts ./tools/builtin ./sandbox ./desktop/bridge ./agents`
- `go build ./...`、`go vet ./...`
- `npx tsc --noEmit`、`npx tsc -p tsconfig.electron.json --noEmit`
- `npx vite build`、`npm run build:electron`、`go build -o desktop/app/dist/hai-bridge ./desktop/bridge`
- 原生 e2e：artifacts page、artifact delete/snapshot/board/board-ask/export、canvas fullpage/generate/compare/comments/design/device、whiteboard、toast overlay、**global_artifacts**。
- `test:creator-mode` 链（含新 global e2e）能整链跑；`npm run test:css`。
- 清理 worktree；文档更新；不 push。
