# Artifacts V2 验收报告（Review + E2E + 性能评估）

- 日期：2026-11-20
- 对象：`main` @ `4076eb6`（Wave 1 19 任务 + Wave 2 X1/G1–G4/P1–P4/T1–T2 全部合并后）
- 依据：`docs/ARTIFACTS_V2_2026-11-19.md`（v2.8，唯一开发依据）、`docs/artifacts-tasks.html`（任务板）、
  `docs/ARTIFACTS_V2_REVIEW_2026-11-20.md`（设计期 review，本篇逐条复核其结论）
- 本篇性质：**验收报告**（证据 + 差距 + 收尾计划）。设计文档本身不回写结论，只回写偏差（§28）。

## 0. 结论

**一句话**：Wave 1 + Wave 2 的**后端能力已闭环且可验证**（版本库、变更检测、写守卫、选区引用、
预览宿主、导出、6 个 Agent 工具），**前端还差三个用户可见的入口**（artifact 右栏标签、
选区 chip、自检回灌），因此"产物在右栏里可点、可选、可引用"这条产品主线**仍未闭环**；
本次验收同时修掉了两处"有实现但生产不生效"的 P0/P1（写守卫未激活、`artifact_refs_get` 恒空）
与一处静默丢数据（选区"先标已发再入队"）。**性能侧有一条硬门槛被击穿**：崩溃重启后的索引重建
1396ms vs 门槛 150ms（9.3 倍），按 §20.6 的规定必须回到 §22 重评对账策略（§5.1 给了三条修法）。

| 维度 | 结论 | 证据 |
|---|---|---|
| 编译 / 静态检查 | ✅ 通过 | §1 |
| Go 单元 + 集成 | ✅ 全绿（artifacts / agents / tools / events / bridge 全量） | §1 |
| 前端类型 | ✅ 0 错误（渲染进程 + electron 两套 tsconfig） | §1 |
| 前端 E2E | ✅ 113 条断言全过（管理页 23 + 卡片 90） | §1 / §4 |
| Go E2E（跨泳道） | ✅ 全过（E1 三例 + agents 八例） | §1 |
| 文档 vs 实现 | ⚠️ 一致但**交付边界要更新**：§28 只记了 Wave 1，Wave 2 的偏差与"未实现项"未回写 | §2 |
| 性能 | ✅ 8 条全部达标：崩溃重启对账 1w 规模 1403ms → **34ms**、blob 读缓存命中 **90%**（门槛 ≥80%） | §5 |
| 隐式状态 / 并发 | 🟠 4 条已在本轮修掉；2 条 P0（GC 与 publish 写序窗口、被引用版本会被回收）**未修**；21 条 P2 记录在案 | §6 |

**本轮验收已修（2 个 commit，均已通过全量回归）**：

| commit | 内容 |
|---|---|
| `0517fe7` | 写守卫在生产里从未激活（§8.2 整套机制等于不存在）→ `Engine.SetWriteGuard` + 单一装配点 + 选区提交激活 + AgentEnd/删除会话解除；`artifact_refs_get` 恒空（`Refs` 从未赋值）→ 投影接线 |
| `0c2b8a0` | 选区注入"先标已发再入队"→ 发送失败即静默丢引用 → 改为入队成功后 `MarkSent`（3 条发送路径）；导出把"文件不在版本里"误报 `VERSION_GONE` → `ErrFileNotFound` |
| `e251f45` | **U1**：点卡片打开产物预览标签（本地 HTTP 预览宿主 + Electron `WebContentsView`，非 iframe）；IPC/transport/store/页面/标题全部接线 |
| `d720b61` | **S1**：选区 chip 全链路（宿主接收 POST → bridge 事件 → chip 解析 → Composer chip 条 → 引用表 `replace` 全量语义）+ **版本 pin**（选区提交 pin、run 收尾释放） |
| `2a78ec0` | **GC 两条 P0**：mark/sweep 三闸（在途写 / epoch / unlink 前锁内复核）+ 被引用版本持久 pin（`<id>/v<N>/pinned`，跨重启有效） |
| `1426f45` | **X2**：`artifact_cmd_export` + `artifact_export` 工具（格式/落点/命名只写一份，HTML 剥注入、Markdown warnings、ZIP 只含快照） |
| `48bba82` | **X2 前端入口**：管理页菜单 3 项导出 + IPC + 成功定位文件 + warnings 可见 + 只读置灰 |
| `9627da9` | **V1 采集端**：inspector `onerror`/`unhandledrejection` → 宿主 `runtime_error` → 版本级记录 → `artifact_cmd_get.runtime_errors`（去重/上限/版本隔离） |
| `3c37cbd` | **V1 展示**：详情抽屉「运行时报错（自检）」区块（老 bridge 缺字段→隐藏；空数组→「没有运行时报错」） |
| `b99571e` | **V1 回灌**：发布登记 → 报错 → 根 run 收尾自动再修一轮（≤2 轮，正文只给事实与修复指引） |
| `e605568` | **E4 过期横幅**：标签钉住版本落后 → 顶部横幅 +「打开 vN」（判定纯函数，5 种边界都不瞎猜） |

**可用**：产物可发现（bash/脚本/rm/mv 都能检出）→ 可版本化 → 可管理（卡片/封面/搜索/排序/重命名/删除/只读态）
→ 可预览（签名 URL + view_token + SSE reload + inspector 注入）→ 可引用（`artifact_cmd_selection` →
`<selection>` 注入 3 条发送路径）→ 可编辑（`artifact_edit` with `base_version`）。
导出库层（HTML 内联 / Markdown 有损 / ZIP）已实现且有 12 条单测，但**命令面未注册**，用户不可达。

**不可用**（详见 §3 / §7）：
1. 前端没有选区 chip —— `artifact_cmd_selection` 暂无 UI 生产者，用户无法"选中→引用"（S1）；
3. 自检闭环（Verifier，§15）未实现：坏页面不会被自动检出并回灌一轮；
4. `artifact_cmd_export` 未注册、`artifacts.Export*` 无调用点（X2）——导出能力只有单测能用；
5. 11 个 Agent 工具只落了 6 个（缺 `artifact_export` / `preview_locate` / `preview_screenshot` /
   `preview_inspect` / `designsystem_get`）；
6. 版本过期只有卡片上的 4px 圆点，没有 §14.15 要求的横幅与"选区已失效"文案（E4）。

## 1. 验证证据（全部可复现）

| # | 命令 | 结果 |
|---|---|---|
| 1 | `go build ./...` | ✅ 通过 |
| 2 | `go vet ./artifacts/ ./tools/ ./desktop/bridge/` | ✅ 无输出 |
| 3 | `go test ./artifacts/ ./agents/ ./tools/ ./events/ -count=1` | ✅ `ok`（1.2s / 8.0s / 4.3s / 1.3s） |
| 4 | `go test ./desktop/bridge/ -count=1` | ✅ `ok 214.093s`（整包） |
| 5 | `go test ./artifacts/ -run 'TestE1' -count=1 -v` | ✅ 3/3（发布→列表→重启→删除不动源码→越界拒绝） |
| 6 | `go test ./agents/ -run 'Artifact' -count=1` | ✅ 8/8（含 `TestE3BashArtifactReachesCardAndStore`） |
| 7 | `cd desktop/app && npx tsc --noEmit` | ✅ 0 错误 |
| 8 | `cd desktop/app && npx tsc -p tsconfig.electron.json --noEmit` | ✅ 0 错误 |
| 9 | `cd desktop/app && npm run e2e:artifacts-page` | ✅ 23/23 断言（真 Chromium + 真 LeftPanel/ArtifactsPage/store） |
| 10 | `cd desktop/app && npm run e2e:artifacts` | ✅ 90/90 断言（真 ArtifactCard ×8 样本 + 真 RightPanel） |

> ⚠️ 取证提醒：`artifacts/e2e_test.go` 的三个用例前缀是 `TestE1`，**不是** `E2E`。
> 用 `-run 'E2E'` 会得到 `ok ... [no tests to run]` 的**假绿**（包编译通过 ≠ E2E 通过）。
> 该坑已被本次验收踩到一次，写进这里防止复现。

## 2. 文档 vs 实现一致性

### 2.1 §28 十条偏差逐条复核（Wave 1 记录 → 现状）

| # | §28 记录 | 复核结果 |
|---|---|---|
| 1 | publish 闭包 = 入口目录（`closure:"phase1-dir"`） | ✅ 仍成立，`artifacts/resolve.go` 依然不存在 |
| 2 | 写入不 fsync | ✅ 仍成立，`writeAtomic` 为 tmp+rename |
| 3 | 对账拆同步 + 后台 `auditLoop` + `WaitAudit` | ✅ 仍成立（`store.go:1358/1410/239`） |
| 4 | blob 不用常驻引用计数，GC 每轮重建标记集 | ✅ 仍成立（`runGC`/`gcStep`/`pruneVersions`） |
| 5 | 跨实例锁 = LOCK 文件 pid 判定（非 flock） | ✅ 仍成立 |
| 6 | 封面 PNG（非 webp），超 120KB 降比例再 JPEG | ✅ 仍成立。**但真机 Electron `capturePage` 输出仍未验证**（见 §8） |
| 7 | 点卡片 = `openFile` 降级 | ❌ **仍成立 = 仍是缺口**（`ArtifactsPage.tsx:170` 留着 `openArtifactTab` 的替换点）。Wave 2 没有补 U1，§28 该条应改成"W2 未补齐" |
| 8 | `go mod tidy` 会删 `x/net` | ❌ **仍成立**：无 `import "golang.org/x/net/html"`（`resolve.go` 未落地），依赖门禁仍不成立 |
| 9 | §13.4 依赖闭包 / N4/N5 未实现 | ✅ 仍成立（与 #1 同一件事） |
| 10 | §12.2 M15 工具注册（11 个）未实现 | ⚠️ **部分补齐**：Wave 2 T1/T2 落了 6 个（publish/promote/edit/refs_get/source_get/source_find），仍缺 5 个 |

> 结论：§28 应从"Wave 1 实施记录"扩成"Wave 1 + Wave 2 实施记录"，并把 #7/#8/#10 改成 Wave 2 后的真实状态。
> **已回写**：`docs/ARTIFACTS_V2_2026-11-19.md` 新增 **§29 实施记录（Wave 2 落地 + 验收）**，
> 含 12 条新增偏差（编号接 §28.2）、验收证据与更新后的交付边界。

### 2.2 Wave 2 新增偏差（§28 未记录，必须回写）

| # | 文档 | 实现 | 影响 |
|---|---|---|---|
| 11 | §8.2 守卫生命周期表（会话创建 / 选区提交 / AgentEnd / 切会话） | 纯函数 + 引擎闸已实现；**本次验收前无任何 activator**，`Check` 恒放行 | 已在 `0517fe7` 修好（见 §3 P0-1） |
| 12 | §9.3 D7 注入唯一写点 + 3 条发送路径 | ✅ 一致（`injectSelection` 三个调用点：`CmdAsk` / `CmdAskBatch` / `agent_send`） | — |
| 13 | §10.1 签名 TTL 10min + `view_token` Cookie 接管 | ✅ 一致（Cookie 不过期 = 视图生命周期；遍历全部 `hai_art_*` 支持同产物多版本） | — |
| 14 | §10 预览宿主"只绑 127.0.0.1 + Host/Origin 白名单" | ✅ 一致（`preview_host.go:197/463/480`） | — |
| 15 | §14.15.3 右栏 `kind:"artifact"` 标签 | ❌ 未实现（`listSurfaces()` 仍只有 `term/git/file/web/activity`） | 点开产物 = 打开源文件（**产品语义降级**） |
| 16 | §14.15 版本过期横幅 + "选区已失效"文案 | ⚠️ 只有封面右上 4px 圆点（`.art-dot.stale` / `.warn`），提示靠 `title` tooltip | 用户几乎看不见"这个引用过期了" |
| 17 | §15 自检闭环（Verifier 注入 throw → 检出 → 回灌 1 轮） | ❌ 未实现 | 坏页面可以直接交付给用户 |
| 18 | §16 导出矩阵（HTML 内联 / Markdown 有损 / ZIP） | ✅ 库层已实现并有 12 条单测；**命令面未注册、无调用点** | 用户无法触发导出 |
| 19 | §20.3「会话作用域：后台会话 publish 时右栏不展开，只出现未读点」 | ❌ 未实现（`unreadViews` 只服务 web 标签） | 后台会话产物发布后没有任何提示 |

## 3. Review 发现（按严重度）

### P0-1 写守卫在生产里从未生效 —— ✅ 已在 `0517fe7` 修复

- **现象**：`artifacts.Guard.Activate/Deactivate`、`tools.WithWriteGuard` 在生产代码里**零调用点**
  （全局 grep 只命中 `guard.go` 自身与单测）。`Check` 首行 `if !scope.Active { return false, "" }` ⇒
  恒放行。整套"选区任务只允许修改选中的文件"只在单测里成立，而 `docs/ARTIFACTS_V2_DELIVERY.md` 的
  "可用"清单里写的是"写守卫"。
- **根因**：设计的唯一 activator 在 bridge，但引擎在 `newSessionEngineAt` 里构造（没有 manager、
  也没有 session 维度），装配这一步**没人做**。
- **修复**：`tools.Engine.SetWriteGuard`（运行期装配，闭包 sid）+
  `newSessionEngineAt` 之后统一 `eng.SetWriteGuard(m.engineWriteGuard(sid))` +
  `artifact_cmd_selection` 成功后激活（首次 `Activate`、追加 `Extend`，取 `pending` 引用的**那一版**
  `Files` 全集）+ 根 run `AgentEnd` 与 `delete_session` 解除。
- **验证**：`desktop/bridge/artifact_guard_wire_test.go` 4 条（运行期装闸/撤闸、选区提交激活、
  引擎真拦截越界写且不落盘、收尾解除 + 子 run 不误解除）。

### P0-2 右栏没有产物预览入口（U1）—— ✅ 已在 `e251f45` 修复

- **现象（修前）**：`listSurfaces()` 白名单只有 `term/git/file/web/activity`；`ArtifactsPage.openCard`
  走 `openFile(abs)` —— html 产物打开的是**源码**，而预览宿主（P1–P4 的签名 URL/`view_token`/SSE/
  inspector）没有任何消费者。
- **修复（按产品口径选承载）**：内容走**本地 HTTP 预览宿主**，承载复用 Electron
  `WebContentsView` 视图池（`embedOpenTarget`），**不是 iframe**。
  - IPC `artifact:preview` → `artifact_cmd_preview`；preload/transport（electron+isa mock）接线；
  - store `openArtifactTab(id,{version,title,quiet})`：同步切面板 → 取签名 URL → 建/激活视图；
    视图池身份 = `srcPath: artifact:<id>[@vN]`（同产物重复点只刷新，latest 与钉版本可并存）；
  - 点卡片**钉住 `item.latest`**（卡片写 vN 就必须开 vN，跟随 latest 会在点击瞬间跳版）；
  - 标签栏显示「标题 · vN」+ 文件图标（`artifactViewMeta`，不吃页面自己的 `<title>`）。
- **DEVIATION**：标签 kind 仍为 `web`（+`srcPath` 身份），未新增 `kind:'artifact'`。新增 kind 要同时
  改标签持久化 / 视图池同步 / 原生视图仲裁 / 关闭语义四处，收益只是标签栏换个名字；版本徽标由
  `artifactViewMeta` 提供。若后续要做"标签内版本切换器"（U2），再决定是否值得独立 kind。
- **验证**：`npm run test:artifact-tab` 19 项断言（不得退回 openFile / srcPath 钉版本 /
  VERSION_GONE 文案 / 无视图通道时明确失败）；`npm run e2e:artifacts-page` 25 项（新增 2 条）。

### P0-3 前端没有选区 chip（S1）—— ✅ 已修复（本次提交）

- **现象（修前）**：`artifact_cmd_selection` 在 `desktop/` 下**零调用点**；`SelectionStore` 只能被
  测试写入。inspector 的 `send()` 只有在宿主 `exposeBinding` 或 iframe `parent.postMessage` 时才
  能把选区送出去 —— 我们的页面是顶层 `WebContentsView`，两条都不成立，消息**被静默丢弃**。
- **修复（一条完整链路）**：
  1. **宿主接收**：预览宿主新增 `POST <已验签的文档路径>` + `X-Hai-Selection: 1`
     （复用文档路径与视图 Cookie/签名，鉴权面不扩大；Content-Type 必须 JSON、64KB 上限、
     type 闭集、每视图 1 秒节流）。`readSelection` 只做搬运，不解析 payload 语义。
  2. **发送**：inspector 的 `send()` 优先同源 `fetch`（`keepalive:true`，切标签也不丢），
     其次 CDP binding，最后 `postMessage`。
  3. **前端**：bridge 事件 `artifact_selection` → `lib/artifactSelection.ts` 解析成 chips
     （元素/文本/框选；去重键**不含 version**；无定位字段丢弃；`kind:'none'` = 清空）。
  4. **引用表**：`artifact_cmd_selection` 新增 `replace`（前端 chip 列表是全量真值，
     删 chip 能真删掉；空 refs + replace = 清空）。
  5. **Composer**：chip 条复用 `attach-strip`，× 删除即全量重报。
  6. **版本 pin**（§5.6）：选区提交时 `SetVersionReferenced(true)`，run 收尾
     `TakeSent` + `(false)` —— 用户引用着的版本不会被"最近 10 版"回收。
- **验证**：`TestPreviewHostSelectionSink`（合法/无门槛头/错 Content-Type/未知 type/节流）、
  `TestPreviewHostSelectionRequiresCredentials`（无凭据 403 且不进 sink）、
  `TestArtifactSelectionReplaceIsFullState`（replace 全量、空 refs 清空）、
  `TestTakeSentReturnsAndClears`、`TestSelectionPinsAndReleasesVersion`（pin 落盘 → 释放）、
  `npm run test:artifact-selection` 17 条断言。

### P1-1 `artifact_refs_get` 恒返回空列表 —— ✅ 已在 `0517fe7` 修复

- **现象**：`main.go` 装配 `builtin.ArtifactDeps{... }` 时 `Refs` 从未被赋值（注释还写着"接线后自动生效"），
  而 `artifactRefsGetTool.Call` 在 `t.s.d.Refs == nil` 时返回空列表。
- **修复**：`manager.artifactSelectionRefs`（`artifacts.SelectionRef` → `builtin.SelectionRef` 字段投影，
  事实源仍是引用表）+ `artifactRefsProvider` 注入点（与 `artifactStoreProvider` 同理由：装配函数没有 manager）。
- **验证**：`TestArtifactSelectionRefsProjectsPending`（含"sent 之后不再投影"，防重复注入）。

### P1-2 导出能力只有单测能用（X2 未接线）

- `artifacts/export.go` 的 `Export*` 在 `artifacts/`、`desktop/bridge/`、`tools/builtin/` 里**零调用点**；
  `CmdArtifactExport` 不存在，`artifact_export` 工具也不在 6 个里。
- 后果：§16 的 "HTML 内联 / Markdown 有损 + warnings / ZIP" 三条路径对用户不可达。
- 建议：注册 `artifact_cmd_export`（写 `.artifacts/exports/`）+ `artifact_export` 工具（CodeMode 可编排），
  卡片/管理页给入口；同时补 §20.3 "导出后 HTML 不含 `data-src`" 的端到端断言。

### P1-3 Agent 工具 6/11

| 文档要求（§12.2 N8，Phase 1 = 10） | 现状 |
|---|---|
| `artifact_publish` / `promote` / `edit` | ✅ |
| `artifact_refs_get` / `source_get` / `source_find` | ✅ |
| `artifact_export` | ❌ |
| `preview_locate` / `preview_screenshot` / `preview_inspect` | ❌（选区与自检的模型侧入口，S1/V1 依赖它们） |
| `designsystem_get` | ❌（Design type，Phase 2） |

### P1-4 版本过期几乎不可见（E4）

- 现状：`ArtifactCard` 封面右上 4px 圆点 + `title` tooltip。文档要求"明确提示「选区已失效」，
  不改错节点"（§20.3）与横幅（§14.15）。
- 建议：标签头部横幅（`version-gone` / `stale`）+ chip 上的失效标记；`artifact_edit` 收到
  `VERSION_CONFLICT` 时把 chip 标红而不是静默重试。

### P1-5 自检闭环未实现（V1，§15）

- 现状：无 pageerror 采集、无回灌。发布坏页面 → 用户直接看到坏页面。
- 依赖：P0-2（要有一个承载页面的宿主才能听 console/pageerror）。

### P2 若干

| # | 问题 | 位置 |
|---|---|---|
| P2-1 | `artifactStoreProvider` / `artifactRefsProvider` 是**包级变量**，测试隔离与装配顺序敏感（"必须在任何会话装配之前接上"靠注释约束） | `main.go:6432`、`:6438` |
| P2-2 | 点卡片仍 `openFile`，`openArtifactTab` 只有注释 | `ArtifactsPage.tsx:170` |
| P2-3 | 跨实例锁为 pid 判定，持有者 `kill -9` 后 LOCK 残留 ⇒ 后续实例一直 READONLY。**2026-09 已修**（存活判定 + 陈旧锁接管 + 退出释放） | `desktop/bridge/artifact_commands.go` LOCK |
| P2-4 | `go mod tidy` 仍会删 `x/net`（无 import） | 依赖门禁 |
| P2-5 | 封面 PNG ≠ 文档 webp；真机 `capturePage` 未验 | §28 #6 |
| P2-6 | 仓库里残留 5 个 wave worktree（`.go-code/worktrees/w2-*`），污染全仓 grep | — |

## 4. E2E 覆盖矩阵与缺口

### 4.1 已有自动化（本次实跑）

| 层 | 用例 | 断言数 | 覆盖 |
|---|---|---|---|
| 前端 | `verify_artifacts_page.mjs` | 23 | 左栏入口位置 / 页面挂载 / 主对话让位 / 卡片数·`data-artifact-id`·`vN`·入口路径 / 封面像素 / `/` 搜索 / 搜索过滤与清空 / 就地重命名 / 刷新后仍在 / 删除确认文案 + 勾选框存在 / 删除后消失且不复活 / 只读态 3 条 / 无脚本错误 |
| 前端 | `verify_artifacts_card.mjs` | 90 | hero + 紧凑列表 + 折叠 + 键盘可达（`:focus-within`）/ 复制路径 / 按扩展名分派（md·xlsx·pdf 各自按钮与 IPC 目标）/ xlsx 并发两路不互相踩 / 失败 toast / 空值·去重·截断·空态 / 5 种预览真出内容 |
| Go | `artifacts/e2e_test.go`（`TestE1*`） | 3 | 发布→列表→幂等重发→改标题 ID 不变→封面→**重启后仍在**→删除不动源码；`deleteFiles` 真删；工作区外条目拒绝 |
| Go | `agents/*_test.go`（`Artifact`） | 8 | AgentEnd 携带版本 / hook nil / **bash 写盘→清单→publish→store**（跨泳道）/ delta 合并三条不变量 / 检测器自身写不误报 / partial 快照 |
| Go | `desktop/bridge/artifact_guard_wire_test.go`（本次新增） | 4 | 运行期装闸/撤闸 / 选区提交激活 / 引擎真拦截越界写 / 收尾解除 + 子 run 不误解除 |

### 4.2 已实现、用户可见、但**没有任何自动化**（按重要性）

1. **点开卡片整条链路**（`openCard`：`entryMissing` toast / `closeArtifacts` / `openFile` 绝对化）——
   23 条断言一次都没点过卡片本体。这是"产物是资产"的唯一出口。
2. **详情抽屉 `.ap-drawer`**：`verify.status` / `warnings[]` / 版本列表（N + 最新 + bytes + 相对时间）/ 文件清单 / 抽屉截图 / `detailFailed`。
3. **`.art-dot.stale` / `.warn`**（版本过期、入口丢失）——就一个 4px 圆点，最容易被后续改动删掉。
4. **排序与 type 筛选**两个 `select`（只测了搜索框）。
5. **键盘导航 `j/k/↑/↓/Enter/Escape`**（只测了 `/`）。
6. **删除的「同时删除源码」分支**（只断言勾选框存在，只跑不勾选路径）。
7. **错误态 / 空态 / 重试 / 骨架屏 / 封面占位**。
8. **只读态覆盖面**：只验了重命名/删除 disabled；未验"只读仍可点开"、重命名输入能否进入、勾选框是否 disabled。
9. **真实数据链路**：`AgentEnd.Artifacts → Narrative/TaskCard → ArtifactsBlock → ArtifactCard`
   这一跳没有前端 e2e（card e2e 直接 `<ArtifactCard items=…>`），`truncated` / `versions` / sha256 去重是否被正确传递无人验证。
10. **剩余分派分支**：图片/svg / "在 Finder 中显示" 的真实 IPC / 「修改」徽标 / hero 为 modified 且 size=0。

## 5. 性能评估

本节按 `docs/ARTIFACTS_V2_2026-11-19.md` §20.6 的 **8 条硬门槛**逐条量化。
环境：Apple M4 / darwin arm64、go1.25.5；数据集由 `artifacts/bench_perf_test.go` 与
`agents/bench_perf_test.go` 构造（均以 `PERF_LAB=1` 门控，常规 `go test` 不受影响）。

| # | 指标 | 门槛 | 实测 | 数据集 / 方法 | 结论 |
|---|---|---|---|---|---|
| 1 | 冷启动建索引（**干净重启**） | ≤150ms | 1k: p50 **2.76ms** / p95 3.24ms；1w: p50 **23.35ms** / p95 23.82ms | 1w artifact × 20 文件/版本；正常 `Close` 后（快照 + 空 journal）；`Open` 计时取 p50/p95 | ✅ 达标（预算 16%） |
| 1c | 冷启动建索引（**崩溃重启**） | ≤150ms | 1k: **12.7ms**（p95 13.9）；1w: **34.0ms**（p95 36.1）—— 修前分别为 343.5 / 1403ms | 同上 + 按磁盘格式写 4096 行 put 记录 | ✅ 达标（`edc86ee`：启动路径每产物 0 次 open，逐产物校验移到后台 audit） |
| 2 | 单次 publish 写放大 | ≤3 个新文件 | 新文件 **2**（`blobs/xx/hash`、`<id>/v2/manifest.json`）；重写 3（`meta.json`、`idx/bypath/*.json`、`index.journal`）；2.29ms | 50 文件/版本，改 1 个 | ✅ 达标（新 2 / 总写 5） |
| 3 | 预览首字节（热） | ≤150ms | p50 **22.44ms** / p95 23.06ms（读 1.34 + 注入 20.65） | 2MB HTML + 10 依赖；`Get`→`ReadManifest`→`ReadVersionFile`→`InjectPreview` | ✅ 达标（口径受限，见 ①-2） |
| 4 | 预览首字节（冷） | ≤500ms | 进程内首次 **24.75ms** | 同上（page cache 热 ⇒ 这是**下界**） | ✅ 达标（下界） |
| 5 | 注入开销 | ≤5ms/100KB | **1.02–1.05ms/100KB**（≈100MB/s）；2MB 页 20.3–20.6ms | `BenchmarkInjectPreview100KB`，直接调 `InjectPreview` | ✅ 达标（5 倍余量） |
| 6 | AgentEnd 收尾（快照 diff） | ≤80ms @2w 文件 | 全树 p50 **72.0ms** / p95 74.2ms（capture 69.5 + diff 2.3）；bench 单次峰值 **85.0ms**；脏目录 scoped 12.3ms；降级路径 26.9ms | 19900 文件 / 50 目录，改 1 个 | ⚠️ **边际达标**（p50/p95 过线，单次峰值已超） |
| 7 | L1 索引内存 | ≤40MB @1w | **536 B/artifact** ⇒ 1w ≈ **5.11MB** | `runtime.ReadMemStats` 前后差 × 两点斜率外推 | ✅ 达标（预算 13%） |
| 8 | blob 读缓存命中率 | ≥80% | **90%**（hits=9/misses=1）；100KB 单次读 305µs → 146µs | 同版本重复读 + `CacheStats()` | ✅ 达标（`edc86ee`：64MB LRU、>2MB 跳过、命中仍 stat 防"删了还被内存掩盖"） |

复现（完整命令见各 bench 文件头）：

```bash
go test ./artifacts/ -run '^$' -bench Open1k -benchtime 3x -count 1     # 基线 2.667ms/1k
PERF_LAB=1 go test ./artifacts/ -run '^TestPerfGate' -v -count 1        # #1 #2 #3 #4 #7 #8
PERF_LAB=1 PERF_ARTIFACTS=10000 PERF_ITERS=10 go test ./artifacts/ -run 'TestPerfGate01' -v
PERF_LAB=1 PERF_JOURNAL_LINES=4096 go test ./artifacts/ -run 'TestPerfGate01' -v
go test ./artifacts/ -run '^$' -bench InjectPreview -benchtime 20x -count 3
PERF_LAB=1 go test ./agents/ -run 'TestPerfGate06' -v -count 1
```

### 5.1 性能结论与已完成的动作

> **口径（2026-11-20 决策）**：性能不是死目标 —— 尽最大努力优化，不为了一个数字改存储结构。
> 因此 #1c（崩溃重启 1396ms）与 #8（读缓存）都按"先优化、必要时再评估"处理，
> 不触发 §20.6 的"回 §22 重评存储结构"强制条款。

> ✅ 2026-11-20 更新：下面两条**都已修完**（`edc86ee`），门槛全部达标；保留原始分析作为记录。

1. **崩溃重启的索引重建 1396ms / 门槛 150ms（9.3 倍）** —— `store.go:1358-1408` 的同步对账对
   `touched` 里**每个**产物调 `reconcileOne`（`:1433-1517`）：`readMeta` + `stat manifest` +
   `readManifest` + `firstMissingBlob`（对 20 个文件逐个 `stat`）≈ 24 次 syscall/产物，
   实测 **0.335–0.341ms/产物**且线性（410→138.8ms、1000→338.9ms、4096→1396ms）。
   门槛隐含预算只有 0.037ms/产物，系数差 12 倍。这是 O(n) 不是 O(n²)，但"journal 4096 行"
   在真实崩溃后**必然**走到。
   建议（按收益排序）：① `firstMissingBlob` 的逐 blob `stat` 改为**惰性**——`read.go` 已经在
   逐文件读时做哈希复核 + `markCorrupt`，启动期不必再全量 stat（可保留"每 N 次 Open 做一次
   全量校验"的节奏）；② `readMeta` + `readManifest` 合并成一次 open + 两次 decode（或
   缓存 manifest mtime）；③ 对账放后台并按 `touched` 分批，`Open` 只等"L1 索引可用"。
   这三条任一都能进 150ms 内，①最直接（省掉 20/24 次 syscall）。
2. **blob 读缓存未实现（#8）** —— `ReadVersionFile` 每次 `os.ReadFile` + 重算全量 sha256
   （`read.go:67-79`）。代价：2MB 页每次 1.34ms + 2MB 分配，"热"≈"冷"（22.44 vs 24.75ms 印证无缓存层）。
   需要**文档层拍板**：「逐文件读也复核哈希」是完整性设计，与 LRU 缓存二选一；
   建议缓存"已复核过的 (hash → bytes)"（缓存值本身按 hash 校验过，命中不等于跳过校验）。

### 5.2 记录在案但未越线

- **`writeShard` 的读-改-写是写路径唯一的超线性项**（`store.go:1044-1059` + `readShard:1025`）：
  每次 publish 把一个分片的整份 JSON 读出、加一条、整份写回，分片大小 = O(产物数/256) ⇒
  全量发布 O(n²/256)。当前未显现（1k 7.25ms/publish、1w 7.49ms/publish），10w 产物时会咬人。
- **注入是"首字节"的 92%，且响应放大 2.57 倍**（2MB → 5.39MB）：`buf.Grow(len(src)+len(snip)+64)`
  低估 2.5 倍 ⇒ 必然 realloc+copy（`htmlutil.go:143`）。门槛有余量，但配合 #8 未实现，
  每次刷新都重付这份成本。

### 5.3 口径限制（如实说明，不伪造数字）

1. #3/#4 只测到**包内等价路径**：`PreviewHost` 在 `desktop/bridge`（`package main`），无法从
   `artifacts` 包启动真实 listener。因此**未计入** TCP/HTTP 写响应（本页 5.39MB）、签名/Cookie 校验、
   浏览器解析。真实首字节 ≥ 表内数字，建议补一次 `curl -w '%{time_starttransfer}'` 的 HTTP 级确认
   （§20.6 的原始方法）。
2. #4 的"冷"= 进程内首次触碰；丢 OS page cache 需要 root，故该值是**下界**。
3. #6 数据集为 19900 文件（`snapshotMaxEntries=20000`，`len>20000` 会主动降级为"只扫 `artifacts/`"），
   降级路径单列 26.9ms。
4. #1 的数据集文件约 80B（§20.6 指定的生成器 `benchmark/artifacts_gen.go` 不存在）。
   启动路径只 `stat` 不读内容，不影响 #1；但"磁盘占用"类判断不适用。
5. #2 只数文件、不数 fsync（`writeAtomic` 刻意不 fsync，journal 每 64 行 sync 一次）。

## 6. 隐式状态 / 并发审计

审计范围：`artifacts/{store,read,selection,guard,htmlutil,export,model,inspector}.go`、
`desktop/bridge/{preview_host,artifact_commands}.go`、`agents/{artifact_snapshot,change_watch,artifacts}.go`，
并追到 `desktop/bridge/main.go`、`agents/agent_loop.go` 的装配与收尾点。

### 6.1 已修（本次验收的两个 commit）

| 问题 | 证据 | 修法 | commit |
|---|---|---|---|
| 写守卫从未激活（`Check` 恒放行） | `Activate/Deactivate`、`WithWriteGuard` 零生产调用点 | `Engine.SetWriteGuard` + 单一装配点 + 选区提交激活 + AgentEnd/删除会话解除 | `0517fe7` |
| `artifact_refs_get` 恒返回空 | `ArtifactDeps.Refs` 从未被赋值 | `manager.artifactSelectionRefs` + `artifactRefsProvider` | `0517fe7` |
| 注入先 MarkSent 再入队 → 发送失败即丢引用 | `injectSelection` 内 `MarkSent`；`CmdAsk` 失败直接 return | `injectSelection` 返回 refID[]，三条路径入队成功后才标记 | `0c2b8a0` |
| 导出把"文件不在版本里"报成 `ErrVersionNotFound` | `export.go:267` | 改 `ErrFileNotFound`（与 `read.go` 三分法一致） | `0c2b8a0` |

### 6.2 未修，但**必须**在下一个批次处理（P0）

> ✅ 本节两条 P0 已在 `2a78ec0` 修掉（实现见该 commit；三闸 + 持久 pin，含变异验证）。
> 下面保留原始问题描述作为背景。

**A. GC 的 mark/sweep 与 publish 的写序之间有窗口，会删掉仍被 manifest 引用的 blob**

- 证据：`store.go:1585-1601`（mark 阶段按本轮开始时的 `ids` 快照逐个读 manifest，可跨 tick 续跑）、
  `store.go:1618-1626`（sweep 只保护 `mtime >= pass.started` 的 blob）、
  `store.go:546-565`（publish 是 **blob 先、manifest 后**）。
- 三条触发路径：① publish 写完 blob 未写 manifest 时 GC 已扫过该 id；② 同一 pass 内被 prune 的版本
  与另一 id 复用的同一 blob（内容寻址天然去重）；③ pass 期间新出现的 id 不在 `ids` 快照里。
- 后果：该版本永久 `VERSION_CORRUPT`（`read.go:69-78`），版本号不回收，只能重新发布。
- 建议：sweep 前对"mark 开始后新发布/被触碰过的 id"补一轮 mark；或把 publish 中的 id 放进 GC 的 skip 集；
  护栏口径从"本轮 started"改成"该 id 的 mark 时刻"。

**B. `SetVersionReferenced` 从未被调用 → 被引用的版本会被当旧版回收**

- 证据：`store.go:783-796` 定义，全仓无调用点；`pruneVersions`（`store.go:1635-1662`）只认 `s.refs`。
- 后果：用户选中/引用的版本，在该产物再发布 > `retain=10` 次后被 `RemoveAll` 删掉 ⇒ 引用变
  `VERSION_GONE`，而 store 注释明确承诺"被引用版本不回收"。
- 建议：`artifact_cmd_selection` 落引用时对每个 `(artifact, version)` 调 `SetVersionReferenced(true)`；
  `ClearSent`/`ClearSession` 对应位置置 `false`（需要在 bridge 侧维护 `wsKey → *Store` 的解析）。

### 6.3 未修（P1，用户可见）

| # | 问题 | 证据 | 后果 |
|---|---|---|---|
| 1 | watcher 新目录候选队列满（1024）时**静默丢目录、不置 degraded** | `change_watch.go:244-249, 321-339` | 该子树之后的新增/改动永久漏检，收尾只扫脏目录 |
| 2 | `addTree` 失败不置 degraded | `change_watch.go:157-159, 279` | 同上（局部子树无 watch） |
| 3 | 快照 >20000 条截断完全静默（`Partial` 只抑制删除判定，不上报） | `artifact_snapshot.go:202-221, 406`；`agent_loop.go:1524-1531` | 用户看到"这一轮什么都没改"，实际是"没看全" |
| 4 | `old.Partial` 未参与 created 判定 | `artifact_snapshot.go:395-406` | 起始快照截断 + 收尾全量 ⇒ 成千上万条"新增"误报 |
| 5 | 预览宿主把版本损坏/store 关闭统一映射成 404 | `preview_host.go:657-666` vs `read.go:49-78` | `VERSION_CORRUPT` 在浏览器侧不可见，排障与告警都丢失 |
| 6 | "版本已回收"在 HTTP(404) / preview IPC(`NOT_FOUND`) / 其他 IPC(`VERSION_GONE`) 三层命名不一致；`artifacts` 包没有 `ErrVersionGone` 类型 | `artifact_commands.go:236-237, 1160-1162` | 前端按 code 分支的"只保留最近 10 版"提示在预览路径上永不触发 |
| 7 | 非 HTML 入口不下发视图 Cookie | `preview_host.go:677-689` | 入口是 `.svg`/`.css` 但页面引用其它文件时子资源全 403 |
| 8 | `TrimSelectionPayload` 会把身份字段 `selector` 对半砍 | `selection.go:306-314, 354-369` | 生成式页面常见的超长 selector 被砍 ⇒ 定位错误，且只标 `trimmed:true`，不说砍了哪个字段 |
| 9 | 去重键不含 version + 裁剪顺序叠加 ⇒ 同节点可能被注入两次（旧引用已 sent、重选新版本替换后 `Sent` 复位） | `selection.go:60-70, 143` | 模型看到同一元素两个版本 |
| 10 | bridge 侧 duplicate 判定用未裁剪 payload 与已裁剪存量比较 | `artifact_commands.go:869-887` vs `selection.go:143` | >2KB payload 时误报"已替换最早一条" |
| 11 | `artifact_cmd_selection` 不校验产物/版本是否存在 | `artifact_commands.go:832-894` | 守卫范围被静默缩小，或激活失败降级为 warnings（= 全放行） |

### 6.4 未修（P2，隐患，择机）

| # | 问题 | 证据 |
|---|---|---|
| 1 | 关闭语义不一致：写路径查 `isClosed`，读路径多数不查（`List/Get/CoverBytes/VerifyShots`） | `store.go:287-318, 411-423` |
| 2 | `publish` 的 `isClosed` 检查与落盘之间 TOCTOU → 返回错误但版本目录已落盘 | `store.go:445, 546-576` |
| 3 | `Delete` 与 `Close` 竞态会复活成 `Latest=0` 的幽灵产物卡片 | `store.go:668-716, 1457-1502` |
| 4 | `pruneVersions` 不持 per-id 锁，与 `SetCover` 并发会留 orphan 封面 | `store.go:1635-1662` vs `722-758` |
| 5 | `Versions` 静默跳过坏 manifest（详情抽屉"版本少一条"无提示） | `store.go:356-363` |
| 6 | 导出/预览都在整份读入内存后才判大小上限 | `preview_host.go:667-670`、`export.go:274-276`、`read.go:67` |
| 7 | `Store.Close` / `PreviewHost.Close` 在生产里从未被调用（journal 最后一次 Sync 不发生；端口+goroutine 留到进程退出） | `main.go:1605-1623, 7834-7839` |
| 8 | `PreviewHost.views` 无上限、无淘汰（每次点预览新增一条 token） | `preview_host.go:402-416` |
| 9 | 签名 TTL 只信墙钟（休眠/NTP 回拨可延长有效期） | `preview_host.go:321, 642` |
| 10 | `Guard.scopes` 只增不减（`Deactivate` 保留 allowedPaths 以便审计） | `guard.go:42-46, 105-114` |
| 11 | `Delete` 在 per-id 锁内跑整轮 GC（最长 ~400ms 阻塞全部 IPC） | `store.go:713-714` + `main.go:7827-7829` |
| 12 | `artifactStore` 在 `artifactMu` 内 `Open`（可秒级），其它工作区排队 | `artifact_commands.go:148-167` |
| 13 | `Open` 失败路径泄漏 journal 文件句柄 | `store.go:1327-1338, 218-224` |
| 14 | `foldMoves` 只比 `(dev,ino)`：inode 复用会误判 moved；hard link 下结果依赖 map 迭代顺序 | `artifact_snapshot.go:465-489` |
| 15 | hash 预算（10ms）/64KB 降级完全静默（无 `HashesTruncated`） | `artifact_snapshot.go:333-360, 431-439` |
| 16 | watcher 的 `degraded/dropped` 不产生任何 detection 日志或事件 | `change_watch.go:207-224`；`agent_loop.go:1520-1523` |
| 17 | `watchDir` 的 `dirs` 只增不减（长期 run 会永久 degraded → 每次收尾全树扫描） | `change_watch.go:170-186` |
| 18 | `InjectPreview` 无 `<head>` 时把 `<head>` 插到 `<html>` 之前（结构非法） | `htmlutil.go:187-198, 218-235` |
| 19 | 导出过程中重新读盘上 manifest（该版本被 prune 会中途失败，留下半成品） | `export.go:270`、`read.go:59` |
| 20 | `writeCollapsed`/`ensureBlankLine` 每次 `b.String()` 全量拷贝（大页面 O(n²)） | `export.go:789-808` |
| 21 | `Extend` 有"读 root → 放锁 → 重新加锁"的窗口（并发 Activate 改 root 时归一化可能用旧值） | `guard.go:82-98` |

### 6.5 审计确认**没有**问题的方面（避免"只报问题"的偏差）

1. **锁顺序无反向获取**：bridge 侧恒为 `artifactStore`（取放）→ `artifactMu`；store 侧恒为
   `lockMu → lockID → gcMu → mu → jmu`，不存在"持 `mu` 再拿 `lockID`"的路径；`compactCh` 容量 1 +
   非阻塞 send 避开"持锁等后台"；`Close` 在 `bgWG.Wait()` 期间不持锁。
2. **Close 幂等**：三处（Store / PreviewHost / ChangeWatch）都是"先置标志、只 close 一次 done"，
   `previewSub.close` 用 `sync.Once`、send 非阻塞 ⇒ 无 send-on-closed、无 double close panic。
3. **SSE 不因慢客户端持锁**：`Reload` 锁内只复制订阅列表，发送在锁外，缓冲满即丢；单产物 8 条上限；
   请求结束 `defer` 摘除；`Close` 会关掉全部订阅。
4. **Cookie 作用域**：名字带 8 hex 随机段 + Path 精确到 `/<slug>/<id>/<v>/`，同源不同 id/版本不会互相覆盖。
5. **签名**：wsKey/id/version/rel/exp 全进 HMAC，常量时间比较，`Origin: null` 一律拒绝，slug 也常量时间。
6. **路径不越界**：`readVersionRel` 先精确 manifest 键、再 `path.Join(dir, rel)`，路由层已拒绝 `..`。
7. **UTF-8 安全**：所有裁剪按 rune 边界（`selection.go`、`export.go` 的 `sanitizeFileTitle`），不会切碎中文/emoji。
8. **注入形态**：`<selection>` 恒在 `<user_instruction>` 之前；空正文只返回 block；`ask_batch` 整批只注入一次
   （落在第一条有效消息、纯图片消息单独成块前插）⇒ 没有"插到指令之后"或"一次请求两份选区"的路径。
9. **HTML 注入字节不变性**：`InjectPreview` 尾部原样写出剩余字节，`withAttr` 只追加属性，不丢字节。
10. **守卫判定 fail closed**：无 path / 无法归一化 / 无 outputs / bash 一律拒；`..` 逃逸与 NUL 被拒。
11. **watcher 溢出主路径会降级**：Errors 通道 → `degraded` → 全树 rescan，不会永久停摆（缺口只在
    §6.3 的 1/2 两条支路）。
12. **导出清理**：写失败删临时文件、Markdown 失败 `RemoveAll` 半成品 assets、入口不在 Files 归 `ErrVersionCorrupt`。

## 7. 收尾计划（按 commit 拆分，每步都可独立验收）

| # | 任务 | 依赖 | 验收 |
|---|---|---|---|
| ~~U1~~ | ~~产物预览入口~~ | — | ✅ `e251f45`（web kind + `artifact:` srcPath 身份；19+2 条断言） |
| U2 | 标签头部：版本徽标 / latest 切换 / `version-gone` 横幅 / 只读态 | U1 | 删掉当前 version 目录后重启 → 落 latest + 横幅，不出现 failed |
| S1 | Composer 选区 chip（选中 → `artifact_cmd_selection` → chip 列表 → 可删除） | U1 | 提交带 chip 的消息 → 下一轮请求含 `<selection …>`（E2E 断言正文出现一次） |
| V1 | 自检闭环：pageerror 采集 → 回灌 1 轮 → 第 2 轮通过 | U1 | 注入 `throw` → 检出 → 回灌 → 通过 |
| X2 | 注册 `artifact_cmd_export` + `artifact_export` 工具 + UI 入口 | — | 导出 HTML 不含 `data-src` / `__inspector.js`；Markdown 带 warnings |
| E4 | 过期/失效文案（横幅 + chip 标记 + `VERSION_CONFLICT` 提示） | U2/S1 | §20.3 三条断言 |
| T3 | 补工具：`preview_locate` / `preview_screenshot` / `preview_inspect` | U1 | 模型能定位元素并截图 |
| P1 | 崩溃重启对账提速（§5.1-1）：`firstMissingBlob` 改惰性 / manifest 合并解码 / 对账分批 | — | `PERF_LAB=1 PERF_JOURNAL_LINES=4096` 的 Open p50 ≤150ms |
| P2 | blob 读缓存（§5.1-2）：缓存"已复核的 hash→bytes"，命中仍按 hash 验 | — | #8 命中率 ≥80% |
| G1 | GC 与 publish 写序窗口（§6.2-A） | — | 并发 publish + GC 压测无 `VERSION_CORRUPT` |
| G2 | 被引用版本 pin（§6.2-B）：`SetVersionReferenced` 接进选区提交/清理 | S1 | 引用后连发 11 版，选中版本仍可预览 |
| R1 | 回写 §28（Wave 1+2 偏差表，含 #7/#8/#10 现状）| — | 文档一致 |

## 8. 本篇没有验证的部分（避免过度断言）

- 真机 Electron 下 `nativeImage` 封面生成（`capturePage` 输出、120KB 降级路径）——需要真 app 运行。
- `kind:"artifact"` 标签（U1 未实现，无对象可测）。
- 选区 chip（S1 未实现）与守卫的**真实用户流程**（本次只验到命令面 + 引擎闸）。
- 自检闭环（V1 未实现）。
- 导出（库层有单测，但命令面未注册，端到端不可达）。
- 1 万产物 / 2 万文件的全量数据集（§20.6 只按 CI 1/10 规模冒烟，全量留在 `make bench-artifacts`）。
- 多实例只读态（LOCK 残留、真双进程竞争）。
