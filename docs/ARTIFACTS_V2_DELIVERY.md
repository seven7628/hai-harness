# Artifacts V2 · Wave 1 交付报告（2026-11-20）

> 规格：`docs/ARTIFACTS_V2_2026-11-19.md`（v2.8，含 §28 实施记录）
> 任务板：`docs/artifacts-tasks.html`（19 个任务，全部 DONE / PASS）
> 分支：`main`（4 个 worktree 已合并）

---

## 1. 一句话结论

**Wave 1 全部交付并合并**：产物从"会话里的一串文件名"变成了**可发现、可版本化、可管理、可打开查看**的资产 ——
左栏底部新增 **Artifacts** 管理页，卡片用**产物首页截图**做封面，可搜索/排序/重命名/删除；
"本轮改了哪些文件"的发现改为**文件系统检测**（快照 + fsnotify），`bash`/脚本/`rm`/`mv` 不再漏。

**未完成**（属 Wave 2，见 §5）：右栏 `kind:"artifact"` 预览标签、选区引用、11 个 Agent 工具、自检回灌、导出、Design type。
也就是说：**"可管理"闭环了，"可点可选可引用"还没闭环**。

---

## 2. 现在能用的东西

| 能力 | 用户动作 | 状态 |
|---|---|---|
| 产物管理页 | 左栏底部 **Artifacts**（在「技能」之上；折叠态也有图标） | ✅ 可用 |
| 卡片与封面 | 每张卡显示类型/vN/标题/入口/文件数·体积·相对时间 + **首页截图封面**（16:10） | ✅ 可用（封面需真机确认一次，见 §4） |
| 搜索 / 排序 / 筛选 | `/` 聚焦搜索；`updated/created/title/version` 排序；按 type 过滤 | ✅ 可用 |
| 重命名 | 卡片 `⋯` → 重命名（只改标题，不改路径/ID） | ✅ 可用 |
| 删除 | `⋯` → 删除（默认**只删版本记录**，勾选才删源码） | ✅ 可用 |
| 只读态 | 第二个实例打开同一工作区 → 页头细条 + 按钮置灰 | ✅ 可用 |
| 发现完整性 | `bash "…> artifacts/x/index.html"`、脚本写盘、`rm`、`mv` 都会进「本次改动」 | ✅ 可用（§8.3） |
| 版本库 | 内容寻址 + journal 回放 + 启动对账 + 保留 10 版 + GC | ✅ 可用（Open1k **2.67ms**） |
| 存储保护 | 模型 `write_file`/`read_file` 打 `.artifacts/` → `ARTIFACT_STORE_READONLY`；macOS Seatbelt 对 bash 亦然 | ✅ 可用 |
| 打开卡片 | 先走既有 `openFile(entry)`（内嵌浏览器 / file 预览） | ⚠️ 降级（W2-1 后换 artifact 标签） |

**怎么试**：`cd desktop/app && npm run dev` → 左栏底部「产物」。
若无产物：在某个会话里让 Agent 生成一个页面（`bash` 或 `write_file` 都行），跑完在该工作区打开管理页。

---

## 3. 任务 → 提交（与任务板一致）

| 任务 | 分支 commit | 合并 commit |
|---|---|---|
| A1 x/net | `7f8efd9` | `5d96e61` |
| A2 路径归一化 | `1ccb32b` | `04a7bb2` |
| A3 采集器单测 | `3c42e89` | `04a7bb2` |
| A4 版本库 | `702a7f3` | `1fec691` |
| A5 存储保护 | `83c4d02` | `1fec691` |
| A6 命令面（5 条） | `5192f55` | `1fec691` |
| B1 快照 | `e8c03ea` | `cd88df0` |
| B2 watcher | `685f43a` | `cd88df0` |
| B3 接线 | `a914c12` | `cd88df0` |
| B4 检测矩阵 | `c83be05` | `cd88df0` |
| C1 IPC 封装 | `a331b6e` | `2ec9d8a` |
| C2 store | `5d3f614` | `2ec9d8a` |
| C3 管理页 | `312183c` | `2ec9d8a` |
| C4 入口/路由 | `ed8ed83` | `2ec9d8a` |
| C5 封面 | `a8c8706` | `2ec9d8a` |
| C6 E2E | `7b95733` | `2ec9d8a` |
| E1 Go 集成 E2E | `62c37a1` | main |
| E2 前端 E2E | `7b95733` | `2ec9d8a` |
| E3 跨泳道验收 | `47c2a79` | main |

4 个 worktree 分支保留（`artifacts-core` / `artifacts-store` / `artifacts-detect` / `artifacts-ui`），便于回溯。

---

## 4. 验证证据

| 项 | 命令 | 结果 |
|---|---|---|
| 编译 | `go build ./...` | 通过 |
| 静态检查 | `go vet ./artifacts/ ./agents/ ./tools/builtin/ ./sandbox/` | 通过 |
| Go 测试 | `go test ./artifacts/ ./agents/ ./tools/builtin/ -count=1` | 全绿 |
| Go 测试（bridge） | `go test ./desktop/bridge/ -count=1` | 全绿（约 3–4 分钟） |
| 性能 | `go test ./artifacts/ -bench Open1k` | **2.67ms / 1k 产物**（门槛 150ms） |
| 前端类型 | `npx tsc --noEmit` + `npx tsc -p tsconfig.electron.json --noEmit` | 0 错误 |
| 前端 E2E | `npm run e2e:artifacts-page` | **23 项断言全过**（真实 Chromium，mock 数据源） |
| 跨泳道 E2E | `go test ./agents/ -run TestE3` | 通过（bash 写盘 → 清单 → publish → 管理页 → 改名 → 删除） |

E2E 覆盖的关键断言：入口顺序（产物在技能之前）、卡片数、vN 徽标、封面**首像素非背景色**、
`/` 聚焦、搜索过滤、重命名后**重新拉列表仍是新标题**、删除确认文案含"只删版本记录，不删源码"、
删除后卡片消失、只读态菜单 `disabled`、无页面脚本错误。

---

## 5. 未交付（Wave 2）与原因

| Wave 2 | 为什么本轮不做 |
|---|---|
| W2-1 预览宿主（HTTP + 签名 + `view_token` + `data-src` 注入 + SSE） | 体量最大，且需要 Electron/HTTP 联调；它决定"选区"能否工作，不能半成品 |
| W2-2 右栏 `kind:"artifact"` 标签 | 依赖 W2-1（没有 URL 就没有可加载的页面） |
| W2-3 选区协议 + 写守卫 | 依赖 W2-1；守卫需要引擎前闸（M16）与 M10 注入，属独立一块 |
| W2-4 自检闭环 | 依赖 W2-1；同时是封面/警告的来源 |
| W2-5 11 个 Agent 工具 | 依赖 W2-1（`source_*`/`preview_*` 读的都是预览副本） |
| W2-6 导出 | 依赖版本库（已有）+ 渲染（W2-1） |
| W2-7 Design type / 画布 | 后置（§17） |

因此**"卡片里点开产物、在右栏选中元素、引用回对话"这条主链还没通** —— 这是下一步的最大缺口。

---

## 6. 偏差（照 §28.2，重点 5 条）

1. **publish 的依赖闭包**：Phase 1 只收入口**所在目录**的常规文件，响应带 `"closure":"phase1-dir"`；跨目录依赖会漏（W2-1 补 `resolve.go`）。
2. **封面用 PNG 而非 webp**：Electron `nativeImage` 无 webp 编码；超 120KB 先降比例再 JPEG。
3. **启动对账异步**：全量同步在 1 万产物上 2.8s，改为"同步触碰集 + 后台审计"，一致视图用 `Store.WaitAudit(ctx)`。
4. **`x/net` 目前无 import**：`resolve.go` 属 W2-1，所以 `go mod tidy` 会删掉它；"tidy 无 diff"门禁从 W2-1 起生效。
5. **R13 写锁是 pid 文件**而非 flock：2026-09 起按 pid **存活**判定（死 pid / 坏内容 / 空文件一律视为陈旧锁并被下一个写者接管），正常退出也会删掉自己的 LOCK —— 不再需要手工删；W2 仍要补 flock + 心跳。

---

## 7. 回滚

```bash
# 单个泳道回滚（不影响其它）
git revert -m 1 1fec691   # A4–A6（版本库/命令面）
git revert -m 1 2ec9d8a   # C1–C6（管理页）
git revert -m 1 cd88df0   # B1–B4（检测）
git revert -m 1 04a7bb2   # A2/A3（路径归一化）
git revert -m 1 5d96e61   # A1（x/net）
```

注意：`A2` 改了既有测试的期望值（`diff_sink_test.go` 原断言"Diff.Path 是绝对路径"），
回滚 A2 需要一并把该断言改回 —— 这是**预期中的契约变更**，不是测试被迁就。

---

## 7.5 合并后核查发现（已修）

合并完成后逐个分支比对内容，发现 `artifacts-detect` 在合并之后又被改写过（rebased，SHA 变化：
`e8c03ea…` → `af77f09…`），其中 **3 个文件**是合并时没有的新改进：

| 文件 | 改进 | 为什么重要 |
|---|---|---|
| `agents/artifact_snapshot.go` | `scopeIsNoise` + **非 nil 空 scope = "什么都没扫"** 语义；hash 预算 15ms→10ms（实测） | 否则 `OnlyDirs` 传入 `node_modules` 一类忽略目录时会把依赖文件当成产物；全噪声时还可能误判"删除" |
| `agents/artifact_snapshot_test.go` | 上述两条的回归用例 | — |
| `agents/change_watch.go` | 注释说明「为什么不做 300ms 去抖」 | 与规格 §8.3.5 的转载经验不同，必须写明是有意为之 |

已以 **`fa13db2` `fix(artifacts): B5 tighten snapshot scope semantics and hash budget`** 补入 `main`，
`go test ./agents/ -count=1` 全绿。其余三个分支（core/store/ui）合并后未再变动（`git log main..<branch>` = 0）。

> 教训（写进流程）：**合并后要再对一次分支内容**（`git diff --stat main <branch>`），
> 不能只看合并那一刻的 SHA —— 子智能体可能在合并后继续提交/改写。

---

## 8. 建议的下一步（按依赖）

1. **W2-1 预览宿主**（N10/N12/N13 签名与注入）→ 有了 URL 才能做 W2-2/W2-3。
2. **W2-2 artifact 标签**：把卡片的 `openFile(entry)` 降级换成 `openArtifactTab`（代码里已留注释点）。
3. **W2-4 自检**：顺带产出 `verify/*.png` 与封面复用同一条渲染路径，封面"真机确认"这一步也在这里完成。
4. **W2-3 选区 + 守卫** → **W2-5 工具面** → **W2-6 导出**。
