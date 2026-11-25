# 全局产物库 Phase 3b — E2E/Seed/脚本迁移交付（2026-11-24）

> 分支 `global-artifacts-e2e`（基于 main `7496e06` + docs `e856028`）。
> 范围：只改 **seed 工具 / e2e cjs / 纯脚本 fixture / 新跨工作区用例 / 本文档**。
> 生产代码（Go bridge/tools、React、electron main）不在本分支改动范围内。

## 1. 落点口径（本分支所有测试与工具统一按它写）

```
根       $HAI_ARTIFACTS_DIR  或  $HOME/.go-code/artifacts        （与 Go 的 artifacts.DefaultGlobalRoot 同一口径）
源码     <root>/<slug>/...                 （无 artifacts/ 前缀）
入口     <slug>/index.html | <slug>/board.json | <slug>/whiteboard.json | <slug>/boards/<b>.html
版本库   <root>/art_<8hex>/v<N>/{manifest.json,nidmap.json,snapshots/}、<root>/blobs/<h2>/<h>、<root>/index.json
导出     <root>/exports/
写锁     <root>/LOCK
工作区   <ws> 只剩"来源"这一个身份（Artifact.WSKey）；**不再有** <ws>/artifacts、<ws>/.artifacts
```

## 2. 改动（5 个 commit）

| commit | 内容 |
|---|---|
| `3165a0a` | **seed 工具**：7 个 `seed_*` 全改全局根 + `ScopeGlobal`；入口去 `artifacts/` 前缀；新增 `internal/seedkit`（`--root` 解析、`WriteSource` 0700/0600）；新增 `seed_global`（指定 slug、可换正文） |
| `87cb0af` | **native cjs**：新增 `_artifacts_root.cjs`（路径口径）与 `_seed.cjs`（构建/运行隔离）；21 个 cjs 去掉 `go run`/自建二进制，16 个 cjs 的路径断言改全局根 |
| `996da1f` | **纯脚本**：`test-artifact-*`、`test-board*`、`test-variant-*`、`test-canvas-*`、`test-whiteboard*` 的 entry/dataSrc/snapshotKey/签名 URL/快照落盘路径改全局相对；`test-artifact-export` 的 mock 与断言改 `<root>/exports/`；`e2e/verify_artifacts_page` 只认 `exports/` |
| `6e90cb0` | **跨工作区原生用例** `e2e/native/global_artifacts_e2e.cjs` + `package.json` 独立 script `e2e:global-artifacts:native` |
| 本文档 | `docs/GLOBAL_ARTIFACTS_PHASE3B_E2E_2026-11-24.md` |

### 2.1 seed 工具 CLI（旧 → 新）

| 工具 | 旧 | 新 |
|---|---|---|
| `seed` | `seed <ws>`（固定 `artifacts/e2e/index.html`） | `seed <ws> [--slug S] [--title T] [--root DIR]` → `<slug>/index.html` |
| `seed_board` | `seed_board <ws>` | `seed_board <ws> [--root DIR]`，`board-page/*`、`board-demo/*` |
| `seed_canvas` | `seed_canvas <ws>` / `device <ws>` / `read <ws> <id> [entry]` | 同前两条 + **`read <id> [entry]`**（读不再需要工作区） |
| `seed_comments` | `seed_comments <ws>` / `read <ws> <id> [entry]` | 同上（`read <id> [entry]`） |
| `seed_compare` | `seed_compare <ws>` | `seed_compare <ws> [--root DIR]` |
| `seed_design` | `seed_design <ws>` | `seed_design <ws> [--root DIR]`，`studio/...` |
| `seed_whiteboard` | `seed_whiteboard <ws>` | `seed_whiteboard <ws> [--root DIR]`，`wb-a|wb-b/whiteboard.json` |
| `seed_global` | —（新增） | `seed_global <ws> <slug> [--title T] [--body HTML] [--root DIR]` |

所有 seed 的输出行都多了 `root`（实际使用的全局根）与 `workspace`（来源工作区，symlink 解析后），
e2e 用它断言"落点就是断言读的那个根"。

`--root` 优先级：`--root` > `$HAI_ARTIFACTS_DIR` > `$HOME/.go-code/artifacts`；未知选项直接报错
（拼错的 `--root` 不许静默回落到真实 HOME）。

### 2.2 两个新 helper

`e2e/native/_artifacts_root.cjs`（路径口径，**故意不接受 workspace 参数**）：

```
root() entryOf() sourcePath() artifactDir() versionDir() manifestPath() metaPath() blobPath()
exportsDir() lockPath() snapshotsDir() readMeta() readManifest() latestVersion()
readEntryAt() readEntryLatest() readBoardLatest() entryVersion() listRoot() describe()
```

`e2e/native/_seed.cjs`（构建/运行隔离）：

```
binary(tool) run(tool, args[, {root,home,dataDir,raw}]) origHome() seedHome()
```

- **构建**用真实 HOME（`~/go/pkg/mod`、`~/.cache/go-build`）——`go run` 做不到这件事：它把构建与
  运行塞进一个进程，只有一个 HOME；
- **运行**用临时 HOME（`HAI_DATA_DIR || HOME`），并自动补 `--root <全局根>`：seed 落库的位置与断言
  读的位置由同一份口径决定；
- 运行根必须在 `os.tmpdir()` 下，否则直接报错（防止把测试产物写进用户真实 `~/.go-code/artifacts`）。

## 3. 本分支能验证的部分（全部已执行）

| 项 | 命令 | 结果 |
|---|---|---|
| 格式化 | `gofmt -l desktop/app/e2e/native/` | 无输出 |
| 编译 | `go build ./desktop/... ./artifacts/...` | 通过 |
| 静态检查 | `go vet ./desktop/app/e2e/native/... ./artifacts/` | 通过 |
| seed 二进制 | 8 个工具 `go build` + 用临时 HOME 各跑一次 | 8/8 成功；两个临时工作区**零写入**；全部输出 `root=<临时 HOME>/.go-code/artifacts` |
| JS 语法 | `node --check` × 219（`e2e/native/*.cjs`、`e2e/*.mjs`、`scripts/*.mjs`） | 219/219 |
| 纯脚本 | `test:artifact-tab/cover/lint/design/selection/export` | 6/6 PASS |
| 纯脚本 | `test:board(-store,-ops,-ask,-generate,-comments,-create,-perf,-a11y,-gesture)` | 10/10 PASS |
| 纯脚本 | `test:variant-group/-compare/-matrix` | 3/3 PASS |
| 纯脚本 | `test:canvas-design/-live`、`test:whiteboard(-store)`、`test:node-state`、`test:live-view` | 6/6 PASS |
| 纯脚本 | `node scripts/test-artifact-design-panel.mjs` | PASS |

跨工作区语义（`ScopeGlobal`）的存储层事实也用 seed 直接验过：

```
seed_global wsA global-demo            → id=art_d4687471 v1 root=<tmp>/.go-code/artifacts ws=A
seed_global wsB global-demo --body …   → id 相同、v2、meta.ws_key 仍是 A（provenance 不覆盖）
```

## 4. 仍依赖 Phase 2 合并后才能跑的原生 e2e（现在跑必红）

app 侧还是旧 bridge（`.artifacts`、`go run` 前的旧路径、export 落点在工作区）。下列用例的**测试侧**
已改好，等 Phase 2 合并后统一验：

| 用例 | script | 依赖点 |
|---|---|---|
| `global_artifacts_e2e.cjs`（新） | `e2e:global-artifacts:native` | 全局库 + 来源 badge + `artifact:board-save` 跨工作区发布 |
| `artifact_delete_e2e.cjs` | `e2e:artifact-delete:native` | `<root>/LOCK`/全局 list（卡片数 2 而非 1） |
| `artifact_snapshot_e2e.cjs` | `e2e:artifact-snapshot:native` | 快照落 `<root>/<id>/v<N>/snapshots`，realpath 闸按全局根 |
| `artifact_board_export_e2e.cjs` | `e2e:workbench-board-export:native` | 导出落 `<root>/exports/` |
| `artifact_board_ask_e2e.cjs` | `e2e:workbench-board-ask:native` | 工具回执 entry 无 `artifacts/` 前缀 |
| `artifact_board(_edges)_e2e.cjs` | `e2e:workbench-board(-edges):native` | 源码在 `<root>/<slug>/` |
| `artifact_design(_board/_host/_toolbar)_e2e.cjs` | 对应 4 个 script | 设计源码在 `<root>/studio|e2e/...` |
| `artifact_whiteboard_e2e.cjs` | `e2e:artifact-whiteboard:native` | 白板源码在 `<root>/wb-a|wb-b/` |
| `canvas_fullpage/device/generate/compare/comments/design/live-layer/live-switch` | 对应 script | `seed_canvas read <id>` 新签名 + 全局源码树 |
| `artifacts_page_overlay_e2e.cjs` / `toast_overlay_e2e.cjs` | 对应 script | `<root>/LOCK`、全局 list |
| `e2e:artifacts-page`（Playwright 探针） | `e2e/verify_artifacts_page.mjs` | 导出 toast 前缀由主进程全局根决定 |

## 5. 旧路径残留 grep（必须为空）

```bash
cd desktop/app
grep -rn "\.artifacts'\|\.artifacts\"\|\.artifacts/\|'artifacts/\|\"artifacts/" \
  e2e scripts package.json | grep -v 'inspector.js\|design_patch.go\|\.artifacts-page\|\.artifacts-card'
```

现在只剩三类**有意**命中：① 注释里描述"不再有 artifacts/ 与 .artifacts/"；② 反向断言
（`!fs.existsSync(path.join(ws,'artifacts'))`、"toast 不许出现 .artifacts/"）；③ 全局根路径字面量
（`/home/e2e/.go-code/artifacts/...`）。产物路径本身零残留。

## 6. 已知偏差（需要主会话合并时确认）

1. **跨工作区用例里"B 改稿"走 `artifact:board-save`**，不是手点 UI 拖节点：HTML 产物没有 UI 发布入口，
   而 board-save 正是 UI 保存 Board 的同一条命令（真 IPC、真 bridge），版本推进与 provenance 都是真的。
   UI 手势本身由既有 board/whiteboard/design e2e 覆盖。
2. **`artifact_snapshot_e2e.cjs` 仍向服务传 `workspace`**：快照服务是 electron 侧的 API，Phase 2 若把入参
   改成 `root`（或 workspace 变可选），这里要跟着改一行；磁盘 fixture 与断言已按全局根。
3. **`canvas_generate_e2e.cjs` 的 `write_file` 传绝对路径**（`<root>/board-page/index.html`），
   依赖 Phase 2 的"`write_file` 接受绝对路径 + 选区守卫 root=全局根"（迁移契约 §5）。若 Phase 2 改成
   只收全局相对路径，这里要换成相对路径。
4. **`verify_artifacts_page.mjs` 的导出断言只认 `exports/`**：该探针的 mock 是 `src/transport/mock.ts`
   （生产侧 fixture），旧前缀要由 Phase 2 前端分支一起改；测试侧不再钉死前缀。
5. `test:creator-mode` 长链**未接入**新 script（按分工由主会话合并后统一接）。
6. 本 worktree 的 `node_modules` 是指向主树的软链（仅用于跑纯脚本，未提交）。
## 7. 与 main 的合并指引（写交付时才发现：main 已并入 Phase 2）

本分支基于 `7496e06`；写交付时 main 已经到 `f652496`（`merge: 全局产物库前端跨工作区列表/来源 badge`），
即 **Phase 2 的 bridge/electron/frontend 已经进了 main**。因此：

1. **先 rebase 到 main 再跑原生 e2e**：本节 §4 的"等 Phase 2"在合并后即消失，那些用例应该直接能跑。
2. **重叠文件只有 6 个**，处理方式：

   | 文件 | 处理 |
   |---|---|
   | `e2e/native/seed_board|seed_canvas|seed_comments|seed_design|seed_whiteboard/main.go` | **取本分支**。main 侧是同一件事的最小版（`DefaultGlobalRoot()` + `ScopeGlobal` + 去前缀），本分支是它的超集（多了 `--root`/`seedkit`/`read` 新签名/输出 root+workspace），且**本分支的 cjs 依赖这些签名** |
   | `desktop/app/package.json` | **取并集**：main 新增 `test:artifact-path`，本分支新增 `e2e:global-artifacts:native` |
   | `e2e/native/seed_global/main.go`、`internal/seedkit/` | 本分支新增，直接保留 |
   | `docs/GLOBAL_ARTIFACTS_{MIGRATION,PHASE3B}_2026-11-24.md` | 与 main 逐字一致（本分支是 cherry-pick `e856028`），不会冲突 |

3. **签名耦合点（必须一起看）**：
   - `_seed.cjs` 会给每次调用追加 `--root <全局根>`；main 侧的 seed 若保留原样（`len(os.Args) != 2`），
     会以"usage + exit 2"失败 —— 这就是上表"取本分支"的原因。
   - `runSeed(['read', boardId])`（canvas_fullpage/device/comments）依赖 `seed_canvas read <boardId>`
     的新签名；若改用 main 的 `read <ws> <boardId>`，这三处要补回 workspace 参数。
4. main 的 `scripts/test-artifact-path.mjs`（新）与本分支不冲突，但 `npm test` 里它排在
   `test:artifact-tab` 之后 —— 合并后建议把 `e2e:global-artifacts:native` 接进 `test:creator-mode`
   的那个位置（本分支按分工没动长链）。
