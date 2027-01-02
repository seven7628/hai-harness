# AGENTS.md

Working agreement for agents (and humans) contributing to HAI Harness. Read this before changing code;
it encodes the decisions that are expensive to re-derive and easy to regress.

## 1. Layering is one-way

`core` → `events` → `provider`/`tools`/`agents` → `session`/`subagent` → host (`desktop/`).

- `core` stays dependency-free.
- Product-facing behaviour belongs in the host (`desktop/bridge`, `desktop/app`), not in the harness.
- Events are a **public contract**: adding/changing one is an API change — update every consumer and say so.
- Never fail silently: a new failure path surfaces as an event, a classified error code, or a persisted field.
- `platform/` is the **artifact-platform adapter** (Open Artifact daemon WebSocket client + session/view
  registry). It depends only on `core`/`events`/`tools` and knows nothing about the desktop host. Type
  capabilities come from the daemon's `tools.list` at runtime — never write `switch(type)` in Go.
- **Context budget is compression-only.** Never rewrite old messages (placeholders, image eviction,
  read folding, duplicate-pair merging): a rewrite invalidates the provider prefix cache from that
  point, which costs far more than the tokens it saves. Compaction (`compress_threshold`) is the only
  lever; `agent.context_budget_tokens` caps the effective window — **opt-in only, never a per-provider
  default**: unset means the model's real window (a 1M model gets 1M), otherwise the picker and the
  status bar disagree and it reads as a silently downgraded capability.
- **LLM 超时/重试是客户端类口径：不设激进 TTFT，已产出内容后不自动重试。** 只有两段计时：
  `FirstChunkTimeout` 默认 **0 = 关**（显式配置才开），`StreamStallTimeout`（3min）从**请求
  发出**即计时、覆盖「还没有第一个事件」；HTTP 层 60s 只等响应头。重试最多 **3 次尝试**
  （含首次），`SteppedBackoff(1s, 2s)`，不做指数/抖动/连续空等预算。**任何语义增量
  （正文/思考/工具参数）到达后都不自动重试**：重试会丢弃已生成内容并重发整份 prompt；
  `LLMError.PartialOutput` 把这层事实交给前端，文案不得说成「重试耗尽」。四个装配点
  （主 loop / Hub / spawn / explore）必须同值，改策略先改这里。
- **MCP 服务器名禁 `__`；工具清单是运行时刷新的。** 引擎名 `mcp__<server>__<tool>` 是裸拼接，
  只有 server 名不含 `__` 时映射才是单射的。新配置（`mcp_set` / `mcp_project_set`）强校验，
  存量只告警（`name_warning`）；`Manager.Tools` 按引擎名去重并把 `tool_conflicts` 交给
  `mcp_list`，不静默丢工具。工具清单不靠「重开会话」更新：订阅
  `notifications/tools/list_changed`，同一连接重拉；不发通知的 server 由 **60s TTL 后台**
  兜底；`mcp_reload force` 显式刷新。所有刷新只在 **run 边界**生效（运行中的 run 用旧 loop
  快照），摘要（`tools_digest`）变了才重建 loop。
- **Model-facing hints are evidence-only.** 工具结果里的提示语（`TOOL_ERROR` 的 `next_action/fix`、各工具尾句、`task_output.hint`、注入的 reminder）只准陈述**本次调用拿得到的证据** + 一个可执行的下一步。**归因不许猜**：「不是参数问题 / 不是权限问题 / 什么都没变 / 结果已送达 / 参数与权限都不涉及」这类断言，只能来自工具自报的只读声明、结构化 `Exec` 结局、账本里确有的记录；来自白名单、字符串匹配或状态码族推断的，一律不写（宁可不说）。2026-12 报障：上游回 `details:"validation failed"`，我们的 hint 却断言「参数与权限都没问题」，模型于是只做无效重试；同仓实例见 `agents/fileledger.go` 的 `repeated_failed_call`（旧文案 “no file/todo change happened since”，判据却看不见 bash 写盘）。命中同类问题的既有范例：管道失败归因歧义时明确说不知道（`tools/exec_status.go` 的 `stage name omitted`）。
- **`run_in_background` 是进程任务，不是「被摘离的工具调用」。** 起进程成功即发
  `TaskPromoted{process:true}`（TaskId 复用本次调用的 `tooltask-*`），进程退出才发
  `TaskEnd`；工具响应/`tool_run_end` 只代表**启动调用返回**，不得把任务收敛成 completed。
  **停止入口**：任务树 / 工具行 / 子会话头的停止按钮 → `interrupt_task` →
  `Session.InterruptTask` 在批控制器未命中时走 `tools.InterruptProcessTask`（bash 起进程时
  按 taskId 登记 kill 进程组，退出自动注销）→ `TaskEnd{status:"interrupted"}`。`TaskEnd` 状态按
  退出事实：宿主 kill = interrupted，退出码 0 = completed，非零/信号 = failed + 原因
  （`sandbox.BackgroundOutcome`）—— 不再一刀切 completed。
  只有主 agent 直调会登记（子 agent 的 handler 随它的 run 结束，进程却可能活得更久）。
  任务标签用 `toolNodeLabel(name, args)`（`bash <命令摘要>`），否则左栏会出现一排
  「bash」——2026-12 报障的原图。
- **`ViewReducer` 的块字节缓存只认写入方 `markBlockDirty`。** `encodeLockedMode` / `MarshalTail`
  按 `dirtyBlocks` 决定是否重序列化块、其余直接复用 `blockBytes`；所以**任何原地改块**
  （`r.blocks[idx] = b`）都必须 `r.markBlockDirty(b.ID)`，且 `MarshalTail` 的截断分支也要
  尊重脏集合。漏标 = 内存里改了、Marshal/checkpoint/UI 快照仍返回旧字节 —— 2027-01 报障的
  「run_in_background 进程早已退出（task_end 已到），任务树/记录永远显示运行中」就是
  `applyTaskEndLocked` 漏了 `markBlockDirty`。新增改块路径后跑
  `go test ./desktop/bridge -run 'IncrementalMarshal|BlockCache|ProcessTask'`。
- **`read_file` 是「行数 + 连续字节」双预算：500 行 / 256 KB，先到者生效。** 工具必须
  自己按整行截断并在表头给出真实的 `start_line`，不能把 500 行丢给引擎的 20 KB
  「头尾保留、中间打洞」（首尾行号断开、续读位置对不上）。`read_file` 通过
  `tools.ResponseLimitProvider` 把引擎侧上限抬到 260 KB（**只此一个工具**；其他工具
  的 20 KB 是刻意设计）。单行上限 64 KB。**这是 2026-12 用户决策：宁可一次多读
  （最多 ~64k tokens），也不要因为裁太多让模型多做工具调用**；不要擅自把 256 KB
  改小。改行数/字节预算时三处必须同改：`defaultReadMaxLines`、
  `readFileBytesCap`/`readFileResponseCap`、描述与 schema。
- **Tool schemas must be byte-stable across session state.** `tools` is the first cache segment; cwd,
  counts or any per-request value in a description resets the whole prefix. Dynamic state belongs in
  tool results (bash reports `Working directory is now <dir>`).
- **Built-in panel plugins ship via a startup sync, not a one-shot install.** Source lives in
  `desktop/vendor/builtin-surfaces/<id>/` (packaged to `Resources/builtin-surfaces`), Electron passes
  `GO_CODE_BUILTIN_SURFACES_DIR`, and the bridge installs each subdir into `~/.go-code/surfaces/` on
  boot (same installer as `surface_install`, see `bundled_surface_sync.go`). Four rules are
  load-bearing: content hash decides upgrade (never rewrite on every launch); an upgrade **preserves
  the user's `enabled` bit**; a user's own plugin with the same id or a `dev` hot-reload install is
  never overwritten (only records whose `source` is the bundle itself or our legacy
  `templates/<id>` path are adopted — and a dev link to that legacy path **whose source is gone**
  is repaired into the bundled copy, so moving the directory cannot leave a tombstone tab behind);
  "record exists" alone never short-circuits a reinstall (a missing/悬空 install dir is repaired
  even when the hash matches); and **uninstalling a built-in writes a tombstone**
  (`builtin-removed.json`) so the same version cannot come back — only a higher bundled `version`
  (or an explicit reinstall) clears it. A new built-in plugin is one subdirectory plus an entry in
  §6's verification row.
- **Concurrency is per call, not per tool.** `CanParallel()` 只是静态兜底；能按参数判定的工具实现
  `tools.CallParallelizer`（bash：只读 allowlist，见 `tools/builtin/bash_parallel.go`）。三处调度点
  必须都走 `tools.ToolCanParallel`（引擎 `runBatch` / `agents` 分桶 / codemode 串行门），否则同一条
  命令在脚本里和外层会是两种调度。方向单向保守：**证明不了就独占**；MCP 的 annotation 只是 hint，
  不能当保证。同一批里并行桶在串行桶之后执行（既有 read_file/write_file 语义），模型侧的契约是
  「独立的调用才一起发」。
- **CodeMode is disjoint from the model tool table.** A tool is either declared (outer) or
  script-reachable (inner), never both: every engine registers `mode:"only"`, and outer tools are
  excluded from the catalog (`tools.X` / `searchTools` / `describeTool` all fail). Legacy
  `mode:"on"` is parsed but downgraded to `only` with a warning; plugin tools default to
  `exposure:"codemode"`, MCP tools to `deferred` while CodeMode is enabled.
- **Permission mode is a session property, not a UI-global value.** The chip is global and
  optimistic in the renderer, but `switch_mode` / `switch_effort` are addressed to one
  `session_id` — so a session that is not yet materialized in the bridge (cold restore, cached
  view, bridge restart) must have its choice **recorded as that session's initial value**
  (`desktop/bridge/session_mode.go`), and a materialized session applies it immediately (the
  sandbox backend is re-picked on every `Run`). Unknown/empty mode names must be rejected
  (`invalid_mode`): silently falling back to `agents.NormalMode()` (`Approve == nil`) is not
  "conservative", it is *no approvals + sandbox still on* — a state the UI cannot produce, and
  the root cause of 2026-12 "a 3ms `ls` ran for 120s" (the chip said 完全访问, the bridge ran
  `auto`, so `~/.go-code` stayed denied and the release gate waited for an approval nobody saw).
  `full-access` must mean the sandbox is bypassed entirely — never add a per-mode carve-out
  that keeps filtering in the name of safety.
- **`~/.go-code` is open; only its secret files are denied.** `harnesscfg` is the single
  judge (SBPL regex / bwrap masking / file tools / codemode host reads / `@` refs all call it):
  `settings.json*` and `keys.json*` — direct children only, backups included; everything else
  (sessions, events, metrics, memory, plugins, runtime, previews) is read+write. The old
  "deny the whole directory, re-open a few subtrees" shape is gone: it made models unable to
  look at their own history, and every denial turned into an approval prompt. Two escapes are
  still real and must stay closed: symlinks **and** hardlinks into a secret file (EvalSymlinks
  cannot see hardlinks — inode compare, `isHardlinkToProtected`).
- **User-level CLIs live in `~/.local/bin`; the bridge must see it.** A desktop app started from
  Finder/Dock inherits launchd's minimal PATH, so `exec.LookPath("dsh")` reported "not installed" even
  though the DSH desktop app was installed (its "管理 dsh 命令…" writes the `dsh` launcher into
  `~/.local/bin`). Electron `bridgeEnv` / `serverSpawnEnv` now prepend `~/.local/bin` unconditionally
  (`augmentPathWithLocalBin`), and `externalagent` falls back to `~/.local/bin`, `/usr/local/bin`,
  `/opt/homebrew/bin` for bare command names **and spawns through `ResolveCommand`** — probe and spawn
  must resolve the same binary, or detection says ready and the child dies ENOENT.

## 2. Before you push

```bash
gofmt -l .            # must print nothing
go vet ./... && go build ./...
cd desktop/app && npx tsc --noEmit -p tsconfig.json && npm run lint
```

Then run the narrowest test group that covers your change (see §5). The desktop client has no single
"fast" aggregate — the per-area scripts below are the contract.

## 3. UI: design system, not local taste

**Tokens live in `desktop/app/src/index.css`.** Two layers exist:

> Migration status: the canvas/artifact surfaces already use the design tokens below; the **left rail is
> still on the legacy composition** (aliased colours, 7px radii, dashed CTAs, 11px uppercase labels) and
> is scheduled for migration. Do not "half-migrate" it in passing — change it in one dedicated pass, and
> don't add a second visual language to it either. Structural changes (grouping, collapse, scroll) are
> independent of that pass and are welcome on their own.

| Layer | Names | Use |
|---|---|---|
| Design tokens | `--paper` `--paper-2` `--paper-3` `--ink` `--ink-2` `--ink-3` `--ink-line(-2)` `--cinnabar(-2)` `--accent-solid` `--bamboo` `--ochre` `--indigo` `--crimson` `--radius` `--ease` `--font-ui` `--font-mono` | **new code** |
| Legacy aliases | `--bg` `--surface` `--elevated` `--border` `--text` `--text-2` `--text-3` `--accent` `--running` `--success` `--error` `--warning` | existing code only; do not extend |

Rules that keep the client coherent:

1. **Colour carries meaning, not decoration.** Classification colours (`--cat-*`, `--ft-*`) only on nouns;
   semantic colours (`--bamboo`/`--ochre`/`--crimson`) only on state. Error state wins over classification.
2. **Anything with text on a filled colour uses `--accent-solid`** (hover `--accent-hover`). `--accent` /
   `--accent-strong` are the *text-on-paper* tints; white on them fails contrast.
3. **Radius has three steps** — 8px (rows/inputs), 10px (cards), 12px (containers). No 7/9px drift.
4. **Motion** uses `--ease` at 140–180ms. Hover/active/focus are three distinct states; `:focus-visible`
   uses a `--focus-ring` outline (never removed without a replacement).
5. **Encode state twice** (dot + label/pill), never colour alone — colour-blind users and "mystery red dot"
   reports both come from single-encoding.
6. **Section labels** are 12px, weight 600, sentence case. The 11px uppercase + 0.06em style is legacy.
7. **Primary CTA is solid, secondary is a ghost outline.** The dashed-border buttons in the left rail are legacy.
8. **输入框上沿那一行（运行状态 · 待办页签）按「自身宽度」降档，不按窗口宽度。** `.composer-strip`
   是容器查询宿主：strip ≤520px 运行条换「工作中 + 时长」（去掉 logo、保留呼吸点），≤400px 待办格子让位
   （`3/8` 仍在）。阈值只在那里改，别散落到调用点；这一行**永远只有一行**，任何文案都不得按字断行
   （2026-12 报障：中栏被右栏挤窄，「智能体运行中」变成一列竖字）。验收 `npm run e2e:running-bar`。
9. **长正文折叠只有一处口径**：`components/collapse/CollapsibleBody` + `lib/collapse.ts`。用户输入的
   一句话按**行**折（8 行；且至少还要藏 3 行才折 —— 11 行以内一律不折，避免「只藏一行」的按钮），
   智能体回答按 420px；行数由元素自身的 computed line-height 换成 px，别写死像素。折叠只裁视觉
   （mask + overflow），DOM 里仍是全文，`查看完整详情` 是 portal 弹窗（会话页与 Hub 共用同一个壳，
   样式各随其面）。验收 `npm run test:collapse && npm run e2e:user-blocks`。
10. **文件预览先绝对化再读，读不到要说话。** `store.openFile` / `requestFilePreview` 经
   `lib/filePaths.toAbsPath` 把工作区相对的写法还原成绝对再发给桥 —— `core.Artifact.path` 是相对
   路径，靠 `payload.workspace` 锚定会在跨工作区/任务卡/恢复中的会话上静默失败；身份判定
   （`fileKeyOf` / `sameFilePath`）仍按归一化路径，标签与缓存匹配不变。`file_preview` 失败必须落
   `filePreviewErrors` 并在面板画「读取失败 + 原因 + 重试」：停在「正在读取文件…」是本项目反复
   出现的报障形态。
11. **会话内 `html` 围栏是 Live Widget v2**（`docs/agentic-ui/86-live-widget-v2-plan.md`）：
   流式期只挂**不含模型脚本**的 shell iframe + 节流 patch 去脚本 HTML/CSS，围栏闭合/消息结束才
   一次性重挂完整文档执行脚本；宿主桥 `window.hai`（sendPrompt/submitForm/openLink/download/
   resize/notify/setState）的动作只进**待发送条**（`kind:"widget"`，绝不自动推进回合）；
   运行时错误条 +「让 AI 修复」是宿主按钮（iframe 不能触发发送）；样式由宿主注入
   `#hai-base` 设计系统基础 + 全量 token + 本地 Plex 字体（完整文档用 `#hai-doc` revert 保留
   作者画布）；加组件/改路由看 `visual-ui` 技能与 `agents/prompt`（常驻提示词**不再**写
   `render_ui`/`ui_catalog` 路由）。改这里先读该方案文档与 `10-protocol.md` §5。
12. **Agent 活动指示器只有一套口径**（`desktop/app/src/lib/agentActivity.ts` +
   `components/activity/ActivityRing|Glyph`）：左栏会话行 / SubAgent 树 / 输入框上沿运行条 /
   LivePanel / Hub 单聊与群聊都从它取 `ActivitySummary.top`，同一套内联 SVG 字形（Lucide ISC +
   Simple Icons CC0，字形统一 `--ink-2`，颜色只表达状态：运行靛蓝旋转 28% 弧 1.6s linear、等待
   琥珀静态 72%、重试朱红旋转；`prefers-reduced-motion` 停转保留静态弧）。优先级固定为
   **等你确认（审批 / 提问 / 沙箱放行）> 重试 > 命令（Bash/Python/Node）= 写/改文件 >
   读取/检索/加载技能 > 其他工具 > 压缩上下文 > 输出中 > 思考中 > 子智能体占位**；同级取最早
   `startedAt`，其余并发进 tooltip「+N」。新工具/状态先改 `classifyToolActivity` + 单测，不要在
   组件里另写 if/else 猜工具名；selector 必须返回稳定值（不要每 chunk 新对象），否则整栏每
   token 重渲染。**已摘离为后台任务的工具（`promoted`）不参与活动推导**：任务还在跑时它的块/节点
   `status` 仍是 `running`，但那是任务自己的生命周期（任务卡 / 子智能体树里照旧可见），不是「Agent
   此刻在做什么」—— 不排除的话，长 bash 一被自动摘离就永远占着 exec 档，运行条 / Working 头 /
   左栏会话行一直停在它上面，不再跟着实时活动变（2026-12 用户报障）。
13. **转录密度三档**（设置 → 外观 → 会话密度）：`minimal` 极简 / `concise` 简洁（默认）/
   `detailed` 详细。极简与简洁共用同一套工作盒 / 分段 / 结论口径，唯一区别是运行中的盒子默认
   收起：只留一行 `Working + 时钟 · 调用数 + 活动指示器`，点开头展开的正是简洁档的 LivePanel
   （头是 `aria-expanded` 按钮 + FoldIcon）；交卷后同样落成 Worked 行、点开读全过程。不要给极简
   另造一套渲染分支。
14. **上滑读历史时保持阅读位置**（`Narrative` 的 `anchorRef2` + `.narrative[data-away]`）：离开
   底部阅读时启用浏览器原生 scroll anchoring，并用视口内参考节点（优先 `.msg.user`）校准前插
   历史。补偿必须基于**此刻**的 scrollTop / 参考节点几何，不能用上次 blocks 变化时的旧快照
   （否则加载更早会跳回底部或漂十几像素）；贴底跟随态继续关掉原生锚定（防与钉底循环抖动），
   底部追加新内容不能改 scrollTop。
15. **输入框底部工具条按自身宽度收档**（`.composer` 是 inline-size 容器，阈值只在 index.css 改；
   runtime-skin.css 有一组同阈值的皮肤层覆盖）：>720px 完整文案——只有模型名收缩，服务档位 /
   话筒在场（`.row2.dense`）才允许模式 / 智能体 / Effort / 能力收成省略号兜底；≤720px 模式 /
   智能体 / 模型 / Effort 收成 30×30 图标按钮、能力只留图标+数量；≤340px 能力与 ctx 环让位、
   按钮 28px（中栏下限 300 → composer 252 仍不溢出、发送钮恒在框内贴右）。旧阈值 430 只在
   「已经挤爆」时才触发，430–705 之间整行横向溢出（2027-01 右栏占大半屏、中栏 ~447px 报障）。
   验收 `npm run e2e:composer-narrow`。
16. **引用只挂来源 chip、正文随消息发送；评论进同一份正文（唯一编解码 = `lib/userQuote.ts`）。**
   对话选中 / 终端 / 右侧文件预览与编辑器选中（「Ask Agent」）/ 插件面板的引用都走同一条
   `composer_quote` 通道：只把 `{来源, 原文, 评论}` 加进草稿 chips，**不把原文塞进 textarea**
   （用户 2027-01 决策：标签更清楚）；**所有人工引用入口**（会话正文右键「引用到会话」/
   终端「引用选中内容·引用当前屏幕」/ 文件预览与编辑器「Ask Agent」）都先弹
   `QuoteConfirmModal` 二次弹窗（看原文 + 写评论，确认才挂进输入框；Esc / 点背景 = 取消，
   什么都不挂；统一走 `components/useQuoteConfirm.tsx`，Ask Agent 预填默认评论可改可清。
   终端 pane 的原生 mousedown「抢焦点给 xterm」必须放行 `.modal-hint`，弹窗也 stopPropagation
   右键，否则评论框聚焦不了/终端菜单弹出来）；点 chip（或弹窗确认后再次点 chip）打开编辑器
   看原文 + 改评论 + 保存（点外部 = 保存、Esc = 放弃），也就是弹窗之后**输入框里的修改能力
   仍保留**（同一份 DraftQuote）。发送时拼成消息正文前缀
   `<quote source="…">…</quote>\n<comment>…</comment>`（无评论不写 comment 块），这是唯一同时
   满足「模型读得到 / 事件日志与 checkpoint 原样持久化 / 刷新后还能还原结构」的载体 ——
   `core.Content` 没有 quote 类型，**不要再造第二套编码或在 Go 加块类型**。`UserBlock` 解析开头
   连续的引用块渲染成卡片（来源 + 原文 + 评论），原始标签绝不出现在可见文本里；`inputHistory`
   单独存 quotes 快照（引用正文不在 text 里，不存就 ↑ 回填丢引用）；暂存队列展示用
   `messagePreview`、编辑只改用户正文并在保存时拼回引用。清理是硬要求：**发送成功后必须清掉
   引用 chips 与 `attachmentNotice`**（黄色「图片已自动压缩」提示说的是上一份附件，2027-01 报障
   是发送后仍挂着）；`hasDraft`（停止钮 vs 发送钮）必须把 chips 算进草稿，否则「只有引用」的
   草稿在运行中会变成停止钮。Go 侧标题生成/回退用 `titleTextFromUserInput` 剥掉这些标签
   （`desktop/bridge/user_quote.go`）。验收 `npm run test:user-quote && npm run e2e:composer-quote
   && npm run e2e:user-blocks && npm run test:input-history && npm run test:input-history-file`。

## 4. Left rail: one information architecture

The rail is not "a session list". It carries six object types:
**agents & groups · workspaces · sessions · background tasks · plugin projects ·
artifacts/skills/cron/settings**.

Hard rules (they were all violated at some point, each with a user-visible bug):

1. **One scroll owner.** Exactly one `overflow-y: auto` in the rail (`.proj-list`). Groups that expand
   (agents, plugins) expand **inline in that scroller** — never a second scrollbar
   (`.hub-side` used to have its own 38vh scroller; wheel over it felt "stuck" at the boundary).
2. **Sticky workspace headers.** The workspace row sticks while its sessions scroll under it; the next
   workspace pushes the previous one out (no floating overlay).
3. **Accordion = multi-open.** The active workspace is always open; switching workspaces never collapses
   the others.
4. **Collapse / "show more" / scroll position are persisted** (`localStorage`), and "show more" is
   **orthogonal** to collapse — collapsing and re-expanding must not reset it. (Both used to be component
   state; a reload lost them.)
5. **A new object type is a collapsible group, not a new vertical section.** This is the single rule that
   keeps the rail from growing unboundedly. 现有折叠组：`插件`（虚拟 Project）、`产物会话`（平台 registry 里
   「产物 → 会话」的绑定，标题用**产物标题**；行点击 = 打开该会话，归属钉在产物根上）。两组都走
   `RailGroup`（分组头 + 内容区自滚），**同一时间只开一个**（手风琴，`singleOpenGroup`）。
6. **Keyboard/browse:** the tree is `role=tree` with `aria-expanded`; ↑↓ move, ←→ collapse/expand,
   Home/End jump. Session switching is a high-frequency action; mouse-only is a regression.
7. **The workspace tree is the rail's root content — upper drawers give way.** Plugin / artifact-session
   groups are collapsible drawers whose body **scrolls inside itself** (`max-height` + `overflow-y`), open
   **one at a time** (accordion), and the tree keeps a hard floor (`.proj-list { min-height: min(160px, 30vh) }`).
   Two drawers open at once is the structural cause of "the workspace got squeezed out"; CSS caps alone
   do not prevent it.
8. **Right-panel yield is a rule with a dead band, not a level check.** 右栏占整体界面宽度 ≥60%
   时左栏自动收成 44px 图标条，回落到 ≤52% 才自动恢复（`lib/layout` 的 `LEFT_YIELD` /
   `leftYieldNext`，单测在 `lib/layout-test.ts`，真浏览器验收 `npm run e2e:left-yield`）。
   60 与 52 之间是死区：手动展开左栏会把右栏挤回 ~59%，水平判会立刻再收回去 —— ⌘B 看起来失灵。
   左栏 `固定`（pin）时不收；Hub / 右栏最大化期间规则休眠；`rightSize`（文件标签 60% 宽规则、
   内嵌 viewport）同样会触发，所以阈值只能在 `LEFT_YIELD` 改，别散落到调用点。

## 5. Artifact platform (Open Artifact)

产物平台（`platform/` + `desktop/app/electron/platform/` + Shell 的 9 种类型）是产物的唯一形态；
旧的版本库 / Board / Whiteboard / Design Mode / 画布会话已删除（2026-11，P2 清理）——不要在
`artifacts/`、`artifact_*` 工具或 `board`/`canvas` 命令上再建任何东西。

- 一个产物 = 一个文件夹（`~/OpenArtifact/...`），记录在 daemon 里；宿主只经 `platform` 适配器说话，
  **不写 `switch(type)`**（能力来自 daemon 的 `tools.list`）。
- 视图池是 LRU 的（`MAX_LIVE`，每窗口）：超限淘汰最久没用的**视图**，标签一个都不消失；切回该标签
  时按 `artifactId` 重新开票加载（`platform:reopen`，`tabArtifact` 必须保留）。`leaveLosesWork` 是唯一
  红线 —— Shell 说关掉会丢工作的视图永远不淘汰。
- **原生视图的坑位靠常驻低频兜底量测**（`ArtifactSurface` 的 150ms `getBoundingClientRect`，只在变化时下发）：
  ResizeObserver 只认尺寸不认 transform，拖动分隔条时布局可能在指针抬起后才提交，后台/被遮挡窗口还会
  暂停 rAF —— 只靠「事件 + 有界观察窗」一定会出现「开一会儿再拖，产物页不跟」。
- **产物页主题要注入到每一层**：Shell 的 `index.html` 用内联 preboot 样式把 `html, body` 底色钉在中性灰
  `#1a1a19`，且类型编辑器（slides/sheets/whiteboard…）是**独立端口**上的 cross-origin iframe，自定义属性
  不跨文档继承。所以 `artifact-view.ts` 的 palette 必须同时：改 `--oa-preboot-canvas` + 给 `html, body`
  一条 `!important` 底色，并逐帧（`framesInSubtree`）注入同一批变量。
- 产物的 owner 常常是**项目会话**：打开产物时按需冷恢复它并 `session.attach`（否则 HAI 永远 Offline），
  永不把它绑成产物会话（`Ensure` 只认 registry）。
- **Ask/评论只投给 record.owner**。owner 不可达（会话删了/别的工作区/别的机器）时，daemon 的唯一出口是
  `wake.deliver` 应答里的 `session`（它据此 handOver）—— 所以 `WakeResult.Session` 必须回填：
  adapter 走 `ArtifactSessionAdopter`（bridge 的 `AdoptArtifactSession` → `Service.EnsureForced`）开一个
  产物专属会话接住，并 `DropQueued` 摘掉 owner 队列里的副本。开不出来就保持 queued 并报事件，绝不静默。
- 用户显式切换：`platform_session_pick {artifact_id, mode}`（产物标签右键菜单 / Ask HAI 选择器），
  `artifact`（复用专属会话）、`owner`（回到产出它的会话）、`session`（认领 payload.session_id
  那个已有会话）。三条都靠 `Artifact{action:"adopt"}` 写 owner；**产物不绑定死一个会话** ——
  宿主绝不自动替用户切会话，只给选择器。**没有 `artifact-new`**：产物专属会话是唯一绑定
  （一个产物一条 registry 记录），"基于产物再新建"会把旧会话解绑、聊天从 UI 里消失。
- **Shell 的 Ask HAI / Start a session 是「请宿主接住这次对话」，不是 Shell 自己能完成的事**：
  `open_session`（Ask HAI 按钮）/ `new_session`（空产物页）→ `platform_event{type:"session", action}`，
  `comment_summon` → `platform_event{type:"ask"}`。Shell 只给**意图**（open_session 给 session id，
  new_session 只给 prompt），`session`/`workspace` 由 bridge 按 record.owner（退到产物专属会话）
  补齐。IPC 里 `switch(type)` 漏一个 case 的后果不是报错而是**静默丢弃**——用户看到的就是
  「Ask HAI 点了没反应」，且与产物类型无关。
  **`action=open` 不得自动切会话**：产物不是只能绑一个会话，渲染层弹 `AskTargetDialog`
  （就在当前会话问 / 新建(基于项目|基于产物会话) / 原会话 / 产物会话）让人自己选；只有
  `action=new`（用户点的是"开会话"）才建会话。

### 5.1 价源：一条链，顺序即权威性

`用户手填（settings.prices） > 端点自报（GET /models 的 cost/pricing）> models.dev 目录 >
厂商族兜底（canonical 模型名的官方价）> 无价`。三条硬规则：

1. **端点身份不比 URL 字符串。** 按 host + 已配置模型命中数 + 路径词元判定；models.dev 会改
   `provider.api`（2026-11 opencode 从 `/zen/go/v1` 改成 `/inference/go/openai/v1`，字符串相等
   的旧实现整链断掉，用户看到的是「价源不可达？」）。并列时**不猜**：报候选，让用户用
   `refresh_prices {source:"modelsdev:<id>"}` 钉死。
2. **`/models` 的自描述字段一次全接。** 只解 `id` 会把「新模型落地即带价 + 真实窗口/上限/模态」
   丢掉（`provider/model_catalog.go`）。价源不可达时端点仍可能是权威价源。
3. **无价 ≠ 免费；实收 ≠ 清单价。** 全 0 价保持 `Priced=false`（`explicit_zero` / `none`），
   任何管道都不得把它写成 0 元成本。上游自报金额时 `Cost.Total` 是**实收**，`Cost.ListTotal`
   是按价目表应付的**清单价**（订阅/额度端点如 OpenCode Zen Go 每笔实收 0，只剩一个 0 的话
   用户配的价目等于白填）。状态栏只显示**一个**数，且必须**逐笔**回落：每笔
   `实收 > 0 ? 实收 : 清单价` 累加成 `shown_cost_usd`（`desktop/bridge/view_reducer.go`
   的 `shownCostOf` + `desktop/app/src/store/cost.ts`，唯一实现），两个原始数放 tooltip ——
   2026-11-30 报障：「为什么是 cost $0 = $0.285，直接 $0.285 不行吗」。**判据绝不能按
   会话累计值求值**（「累计实收 > 0 ? 累计实收 : 累计清单价」）：配额端点跑出 $23 清单价后，
   一笔本地折算的失败轮（$0.0418 实收）会把整栏读数换成 $0.04 并卡住，用户读到的是
   「切换 Provider/模型后 cost 从 0 开始计费」（2026-12-14 报障，实测 18,372 次调用里
   只有 1 笔实收非零）。旧 record 没有该字段时两侧同取 `max(实收, 清单价)` 迁移，
   否则升级后第一次提交会把前端读数覆盖成「只剩新调用」。失败轮的成本照旧记账
   （实收 + 清单价 + 错误块的重试浪费），只是不再当展示基准。
4. **定价有三个正交维度，必须分开建模。** ①**规模**（上下文阶梯：`PriceRule.Tier`，
   **整单改价**不是增量加价，阈值 `>=`，用总输入 `u.Input` 判）②**时机**（分时/限期：
   `PriceRule.Factor`）③**服务档位**（`when.service_tier`，只有请求真的用了才生效）。
   求值只有一条路：`ModelPrice.AtContext` 的 `Select → Adjust`（先选档再乘倍率，顺序不可交换），
   计费唯一入口 `FillUsageCostAt`；任何调用方都不得直接拿四段相乘后忽略 `Rules`。
   用户手填基础价时阶梯按 `ScaleTiers` 等比缩放（改单价不改阶梯形状）；端点自报的阶梯
   优先于目录（两个价系混算会错）。未知谓词**整条丢弃并留痕**（`ModelCatalogEntry.Unmodeled`
   → `list_models` 的 `unmodeled_count` / `unmodeled_models` + stderr + Provider 面板的赭色标记）：
   「少算且看得见」优于「按猜的倍率算」。
   思考 token 有独立价（`ModelPrice.Reasoning`）时 Output 价只作用于正文，Total 不双计。
   缓存写入分两档：价表 `cache_write` 是 **5m 档**（Anthropic 官方 1.25× 输入价），
   1h extended TTL 是 **2× 基础输入价** —— 由 `provider.CacheWriteCost` 唯一实现，
   provider 只负责把 `Usage.CacheWrite1h` 填对，绝不"事后改金额"（那样 metrics 重算历史、
   视图层复用 `Cost` 都拿不到，报表会比账单便宜一截）。
   时间条件的**日历是数据不是算法**：「工作日」不含法定节假日、含调休上班的周末
   （`PriceMatch.CNWorkday` + `provider/price_calendar.go` 逐年补表）；没有可信请求时刻时
   时间条件**整体不命中**（零值 time 是周四，不守这条会凭空翻倍）。
5. **服务档位（`service_tier`）只发端点声明过的值。** OpenAI 规范的顶层字段
   （`auto|default|flex|priority`），语义是延迟/价格档；Anthropic 同名字段是 `auto|standard_only`
   （是否允许走优先容量），**不是一回事，不得混用**。门控在 `provider.ResolveServiceTier`：
   端点 `/models` 的 `capabilities.service_tier` 优先，其次 `openai_compat.service_tiers`，
   两者都没有就不发（严格端点对未知字段可能 400）。计费用**响应回显**的档位，取不到回落到
   请求时记录的值 —— 否则 priority 请求会按默认价记账，每笔少算一倍。
6. **价目快照落 `~/.go-code/prices.json`，与 `settings.prices` 分工。** `settings.prices` 是
   **用户意志**（永远优先）；快照是「价源上次说了什么」，带 `source` / `fetched_at` / 端点指纹，
   可整体过期、可被下一次刷新覆盖。价源不可达 → 降级用快照并把 `stale` + `age_hours` 说清楚，
   而不是一句「价源不可达？」。端点快照在启动时**回灌注册表**：条件倍率不在 settings 里，
   不回灌就是每天重启后高峰时段又少算一半。换了 `base_url`（指纹不符）→ 旧价作废。

### 5.2 Hooks（自动化规则）

`hooks/` 是**外部命令** hook；设置页的面板名是「自动化」，代码/事件里仍叫 hook。

1. **先分类，再决定字段是否合法。** 事件三档：`Decision`（PreToolUse / UserPromptSubmit / Stop，
   能阻断/改写/续跑）、`Context`（SessionStart / PostToolUse / PostToolUseFailure /
   PostToolBatch / PostCompact / StopFailure / Notification，只注入或仅观测）、
   `Windowed`（PreCompact，必须在压缩前同步完成；SessionEnd 是关闭窗口，默认 1.5s）。
   `async` **只允许 Context**：决策类异步化等于「用户以为会拦、实际不拦」，Windowed 异步化
   会错过窗口。`Notification` 强制异步（挂在事件派发路径上，不能阻塞 UI）；`SessionEnd`
   不允许 async（进程要退出）。`deliver`（none|context）只在 `async:true` 时有意义。
   保存时拒绝非法组合；第三方配置加载期**降级为同步 + 告警**，不静默关闭。
2. **超时一律按秒**（对齐 Claude Code 2026-12 reference）：command 默认 600s，
   UserPromptSubmit 30s，硬上限 3600s。旧的「`>=1000` 当毫秒」启发式已删除；加载期对
   `>3600` 告警并截断，`hooks_set` 直接拒绝。
3. **保存后对下一次派发生效**（不是下一次 Run）：一次派发内 Runner 只 Load 一次配置，
   同一事件 × 同一个工具/输入不会新旧混用；已在执行的单个 hook 保持它启动时的 timeout。
   每个会话长期持有一个 `Dispatcher`，`hooks_set` 走 `SetConfig`，**不重建** ——
   在途 async 结果要回到同一个会话。`Session.Start` 每会话只派发一次，保存后不会补跑。
4. **async 永不阻塞，也永不决策。** 每会话 4 并发 / 进程 32 / 队列 64；队列满 → 丢并报
   `dropped_queue_full`。回合中断不杀后台，**会话关闭才取消**（`stopSession` →
   `Dispatcher.Close`），journal 记 `cancelled`。
5. **异步结果回注是显式选择**：`deliver:context` 才把 `additionalContext` 作为 system 消息
   投进 `Session.inbox`（运行中下一次 LLM 轮次前、空闲时下一回合；**不唤醒**会话）。
   消息带 `core.HookRef`，消费时发 `hook_result{phase:delivered}`；队列满/会话关闭发
   `dropped`，绝不静默。`deliver:none` 成功静默、失败/超时才提示。
6. **可观测事件是公开契约**：`hook_run_start`（>200ms 才发）/ `hook_run_end`（每次发）/
   `hook_result`。`DispatchWallMs` 是派发真正阻塞 agent 的时间（按 DispatchId 去重），
   `DurationMs` 是单条 handler 的墙钟；async 的 `DispatchWallMs=0`。command 不进事件
   （隐私 + 体积），完整记录在 `~/.go-code/hooks-runs.jsonl`（`hooks_runs` 只读，面板展示
   `p50/p95/超时数`）。设置页/面板读 journal 时不暴露 command。
7. **v3 事件边界（2026-12）：`PostToolUse` 只覆盖成功，失败走 `PostToolUseFailure`**
   （失败注入只追加到结果，不能替换）。`StopFailure` 在 `SessionRunError` 之前派发，
   abort 不算失败。`SessionEnd` 在 `SessionClosed` 之前派发、默认 1.5s、单条上限 60s
   （reason 当前统一 `other`）。`Notification` 只在审批 / 提问两个「用户必须介入」的
   点派发（`permission_prompt` / `agent_needs_input`），输出忽略。
8. **归属只到主智能体（现行产品范围）。** 事件里的 `agent_task_id` 契约保留，但 UI 不做
   子 agent 卡片内的 hook chip / 汇总；store 与 bridge reducer 都**忽略**带
   `agent_task_id` 的 `hook_run_start/end`、`hook_result`（子 agent 的 hook 不得冒充
   主智能体在等自动化，也不得清掉主智能体的等待头）。「在等谁」只挂在主会话视图与
   它的工具行上。
   `SessionStart` / `UserPromptSubmit` 跑在第一次 LLM 调用之前，没有工具行——必须由
   `lib/turnSettle.hookOnlyLive` 单独画一个 Working 头（否则用户只看到消息发出后什么都不发生）。
   `activeHook` 由 `agent_end` / `session_run_error` / `session_closed` 兜底清；不能只靠
   `hook_run_end`（丢一条就永久停在 running automation）。
9. **v4（2026-12）审批闸门只做加法，不改 `events.Approver`。** 新增可选
   `DecidedApprover`（hook 在注册期直接 allow/deny，engine 不再发 `ToolApprovalRequested`）
   与 `ApprovalDeniedError`（带原因的拒绝，reason 进模型可见结果）。`PermissionRequest`
   只在「本来就要问人」的 `ApprovalRequired` 分支运行：Auto/AllPass **不运行**（不能凭空
   制造审批），`ApprovalBlock` **不可放宽**（只派发 `PermissionDenied` 观测），
   `MandatoryApproval` 由 `unwrapApprover` 完全绕过（hook 不能替人强制放行），未注入
   Approver 时不安装。hook 失败默认回落人工；`failureMode: fail_closed` 才 deny。
   **不支持 `updatedInput`**：改写参数仍走 `PreToolUse`。
10. **`TaskCreated` / `TaskCompleted` 只覆盖后台 SubAgent 任务，不碰 TODO。** Created 的
    block = 任务不启动（原因回传模型）；Completed 的 block = 终态转 failed、结果不被当成功
    消费。**`UserPromptExpansion`** 在命令展开前拦截（matcher = 命令名，不含 `/`），block
    经 `CommandResult` 回传。**`FileChanged`** 的 matcher 是**字面文件名**（`|` 分隔，不走
    正则；`config/.env` 精确路径），只监听 workspace 内、目录级 watch + 120ms 去抖，强制
    异步；`FileWatchNames` 是 dispatcher 提供给 Session 的唯一注册入口。
11. **子 agent 执行级继承与 UI 归属分开。** `PermissionRequest`/`PermissionDenied` 随
    `ToolContext.Approver` 继承到子 agent 工具调用（`DisableHookInherit` 可关）；
    `FileChanged` 是会话级监听，不随子 agent。UI 仍只显示主智能体的 hook 卡片/等待态。
12. **Python/Node 脚本与 `binDir`。** `command` 经 `/bin/sh -c` 执行，可直接写
    `python3 .go-code/hooks/check.py`、`node .go-code/hooks/check.mjs`；stdin 仍是 JSON
    payload、stdout 仍是可选 JSON、环境变量契约不变。解释器不在全局 PATH 时，handler 的
    `binDir` 会**前置**到子进程 PATH（留空 = 全局 PATH；支持绝对、`~/`、相对项目根）。
    只前置不替换：hook 里的 `git`/`gofmt` 等仍走全局 PATH。

### 5.3 实时语音与桌宠

- **全局实时语音不绑 workspace。** `voice.global` 会话是唯一入口，空 workspace 的
  `manager.get` / `runtime` 必须返回 nil（不能造幻影项目 runtime）；`speech_*` 以
  `session_id` 为主键解析 store，路径组件过 `session.ValidateSessionID`。
- **同一时刻只有一个窗口持有全局语音**：`voice:claim-owner` / `release-owner` /
  `owner-lost`；被接管或隐藏时必须停采集、停播放、关 WS 并清 inputId/PCM 缓冲。
- **语音助手专用 LLM 在 `settings.voice.llm`（provider/model/effort，空字段跟随全局）。**
  只作用于全局语音会话（`voice.global`）：语音要低延迟（常关思考），与聊天用强模型诉求不同
  （范式同 `hubLoopOptions`）。装配 `createIn` 一次性解析（`resolveVoiceLLM`）并同时写进
  `buildLoop` 实参与 `bridgeSession.provider/model` —— 只改 loop 不改 bs 的话 `rebuildLoop`
  会掉回全局 active；`buildLoop` 内采样默认 / opencode 网关判定也必须按**显式 prov** 取
  （`samplingDefaultsFor` / `isOpenCodeGatewayFor`），按全局 active 取会把 A 的默认发给 B。
  配错（provider 已删 / 模型不属于它 / effort 非法）不静默：回退到可用值并发
  `voice_llm_invalid`（首次装配在 `createIn` 尾部发，改配置经 `applyVoiceLLMConfig` 热应用）；
  会话级 `switch_effort` 永远优先于 `voice.llm.effort`。
- **桌宠窗口几何以主进程 `petAnchor`（right/bottom）为准。** 展开/收起只从锚点换算左上角，
  绝不用 `getBounds()` 反推——快速连续切换尺寸时 macOS 的 `setBounds`/`getBounds` 会短暂
  不同步，反推会让宠物图标永久漂移；拖拽时同步更新锚点并落 `pet-window.json`。
- **barge-in：`realtime_voice` 默认开（`barge_in` 缺省 = 开），默认只认关键字；VAD 自动打断是
  opt-in（`barge_in_vad`，默认关，还要客户端声明 AEC）。** `voice/actor_bargein.go`：
  - 客户端采集 `getUserMedia({echoCancellation:true})`，把 `track.getSettings().echoCancellation`
    随 `voice.input.started` 的 `echo_cancellation` 上报（`MsgInputStarted.AEC`）；
  - **`barge_in_vad` 开 + 有 AEC → 融合路**：`bargein.Engine` 的「此刻是人声」判据是 **Silero 语音概率**
    （`speechProber`，与端点同一个内嵌模型；16k 单声道才有，其它格式退回能量检测器）+ 频谱 + 回声门，
    持续 `bargeInMinSpeechMs`(200ms) 就打断 —— 用户直接开口，不用喊关键字；
  - **默认（没开 `barge_in_vad` 或客户端没声明 AEC）→ 只认关键字**：外放 + 开放空间下 Mac 话筒会
    收到自己的 TTS 回流和环境人声，Silero 判它们也是语音（真实 TTS 回放 p≈0.96），融合路会在播报
    刚起 ~200ms 就把自己打断（2026-12 报障：桌宠开放空间外放，5 次回复里 3 次 0.2s 自断 + 把
    打断前沿的回声当新一句转成乱码回合）。关键字路对 1.2s 缓冲的打断 ASR 有**能量格栅**
    （`bargeASRMinRMS` + 200ms 语音漏桶）：播报期静音不跑 ASR（本机 ASR 与 TTS 串行共享推理
    worker，空转转写会抢 TTS）；有声音后才起第一发，且先裁掉缓冲开头的静音（`trimBargePCM`）。
    非回声结果 150ms 快重试，回声/失败按 800ms 放慢（不抢 TTS）。2026-12 实测「停一下」从
    开口到打断 ~1.0s（旧 800ms 固定节拍 ~1.1–1.5s，晚到还会把关键字开头挤出 1.2s 缓冲 →
    下一轮把「停一下」听成「等一下」）；
  - 两条路都要求转写文本不是助手自己正在说的话（整段被 `resp.GeneratedText` 包含 = 回声，丢弃）；
  - 触发 → `voice.barge_in`（`reason: fused|keyword|overlap`）→ `interruptActive(user_barge_in)` +
    用打断前 1.2s 缓冲起新 VAD/新 turn。**`overlap` 是另一条路**：用户已经在说（VAD 正在收音、
    有 Listening 轮）时助手才把音频投出来 —— 助手抢了话头，直接 `interruptActive` 停播，但
    **不动 VAD / currentInput / Listening 轮**（不走 `triggerBargeIn`：它重置 VAD、只留最后
    1.2s，2026-12 实测 7.9s 的一整句被切成 3 个碎片回合并连锁打断 5 个 turn）；
  - 客户端在 `bargeIn` 为真时**播报期也保持输入在线**（`useRealtimeVoice` 的连续模式 effect），
    半双工（`barge_in:false`）下服务端仍丢麦并报 `mic_ignored_during_playback`。`voice.barge_in`
    是公开事件（store 清 partial 字幕）。UI 不得再写死 `barge_in:false`
    （桌宠启用实时语音 = `barge_in:true`；设置页保存不再携带 `barge_in`，跟随默认）。
  - `barge_in_vad` 只能显式打开（设置页「直接说话打断（VAD）」/ 桌宠设置面板同一开关），
    缺省必须 false，且不随 `mode` 切换或无关字段更新被翻动。
  - 关键字清单（`bargein.DefaultKeywords`）含常见口语说法（停停停 / 别说话 / 闭嘴 /
    quiet…）：播报期用户说「停停停」必须真的打断，而不是被当普通回合再回一句。
- **实时语音不按 generation 丢帧，响应不能被「卡住」**：一个 turn 可以连续产出多条响应
  （工具调用后的第二段回答），用户连续快说也会让新 turn 的响应排队 —— 服务端会先发
  后续响应的 `voice.response.started` 再发当前响应的音频。客户端 `pendingMeta` 按
  `generation:seq` 存、认领只看「元数据在不在 + 响应是否已死」（`streamPlayback.ts` 的
  `rememberChunkMeta/claimChunkMeta`，`deadResponses` 由 interrupted/failed 标记），
  `response.started` 绝不清元数据/重置播放基准/停掉正在播的流。服务端兜底：响应投递完
  （Delivered）后 `DeliveryCreditTimeout`（bridge 8s）内没有任何播放进展 → `playback_timeout`
  判失败并推进 ActiveResponseID（`armPlaybackWatchdog`）；非流式 chunk 投递额度回收后仍
  无任何播放证据同样升级为 `delivery_timeout`（`deliveryConfirmStalled`）。没有兜底时，
  一次丢帧会让当前响应永远占着 ActiveResponseID，后面排队的响应全被饿死（2026-12 实证：
  delivery=delivered/playback=idle 挂了 89s，用户连按两次停止才出声）。
- **实时语音采集走 AudioWorklet（音频线程）**：`voice/micCaptureWorklet.js` 做采集 +
  多相 windowed-sinc 抗混叠重采样（48k/44.1k→16k）+ 切 20ms 帧；主线程只收已切好的
  Int16 帧塞 WS，`audioWorklet` 不可用时才回退 ScriptProcessor。原因：ScriptProcessor 的
  `onaudioprocess` 在主线程，解码 TTS 帧/渲染气泡时会丢输入缓冲，而对话框话筒的最终
  文本来自 MediaRecorder（音频线程）—— 同一 Qwen3-ASR 模型下实时语音识别更差的一个
  结构性原因。判据 `npm run test:mic-worklet`。
- **段内流式 chunk 的「投递完成」必须等分片发完 + `StreamFinal`**：`MarkChunkDelivered` 在
  首片发出时就把 chunk 置 delivered（状态不回退），`finishResponseDeliveryIfReady` 若不看
  `PartsDelivered == len(Parts) && StreamFinal`，排队响应的末块一旦在合成任务已完成之后才
  开始投递，首片就会被当成「整个响应投递完成」→ `resp.Delivery` 变 delivered →
  `deliverReadyChunks` 的 Receiving 闸把剩下分片永远挡住（2026-12 实证：gen8 3 片只发 1 片、
  gen9 末块 10 片只发 1 片）。首声耗时里 `first_sound` 是**首片音频就绪**（`firstAudioReady`，
  段内流式不等整段 ready），`delivery` 是首片真正下发；别再用 `firstSegmentReady` 充首声。
- **本机模型懒加载要预热**：mlx_audio lazily load 模型（冷启 ASR ~2–4s / TTS ~2–4s；闲置后首请求
  也抖动）—— 2026-12-24 18:10 实证首轮 ASR 2225ms / 首段 TTS ~1.8s，后续轮 160–290ms / 180ms。
  provider 实现可选接口 `voice.ASRPrewarmer` / `speech.TTSPrewarmer`（`Prewarm(ctx)`），云端
  provider **不实现**（不能产生收费请求）。桥在 `speech_config_get`（桌宠/主窗挂载都会发）、
  `speech_config_set`、`voice_session_create`、`reloadSpeechSettings` 后台调用
  `speechHost.warmLocalSpeech()`（单飞 + 5min 冷却；ASR 先 TTS 后；失败静默）。
- **点「点击说话」即可开口**：`startCapture` 并行跑 `connect()` 与 `getUserMedia + AudioWorklet`，
  arming 期间的 PCM 先攒本地预卷（`PREROLL_MAX_SAMPLES` = 1.2s），`voice.input.started` 发出后
  `activateInput()` 立刻补发；`captureLive` 之前桌宠只显示「正在准备麦克风…」，不许先显示
  「正在听」（2026-12 实证：点完立刻说「你好」，连接/取麦 1.5s 空窗让首句直接丢了没回复）。
- **语义端点（P2）用增量转写文本改静音阈值**（`voice/endpoint_semantic.go` +
  `EnergyVAD.SetSemanticSilenceMs`）：句末标点/语气词（。？！吗呢吧…）→ 280ms 提前收，逗号/顿号/
  连接词（然后、因为、就是…）→ 600ms 多等，看不出来 → 基础 400ms；端点原因记 `semantic`
  （i18n `voice.latency.reason.semantic` 已有）。**判据只来自 ASR 自报文本**（本地 Qwen3-ASR 带标点），
  ASR 不吐标点时自然退化成原行为。装配点 `desktop/bridge/voice_commands.go` 的
  `SemanticEndpoint/SemanticCompleteMs/SemanticContinueMs`，判据 `voice/actor_semantic_endpoint_test.go`。
- **前端 VAD 默认是内嵌 Silero（纯 Go，`voice/vadsilero/`），`EnergyVAD` 只作 fallback。**
  判据是 Silero 概率 ≥ 0.5（噪声峰值 0.06–0.22）；16 kHz 单声道才走它，别的格式由
  `voice.NewVAD` 退到能量判据；帧长由判据定（Silero 32 ms = 512 样本，对外协议帧长 20 ms
  不变，`Feed` 内部重组）。权重是**官方 fp32 ONNX**导出的（`weights_gen.py`，纯标准库），
  不是 govad 自带那份——govad 的 silero_vad.bin 数值分布明显不同（概率偏低、onset 慢
  0–200 ms、且它没有 64 样本 context 输入），别把它当「同一模型的半精度」。替换点：
  `EndpointingConfig.Vad`（`silero` 默认 / `energy`，其它值 Validate 拒绝）；**单测/夹具里
  用正弦当语音时必须显式 `Vad: voice.VadEnergy`**（Silero 不把 440Hz 正弦当人声）。
  **Silero 判不出「自己外放的声音」**：真实 TTS 回放（RMS 0.06–0.10）p≈0.96 —— 打断融合路
  因此有两道闸：`barge_in_vad` 默认关 + 客户端 AEC 声明（`echo_cancellation`），缺一条就只能
  退回关键字；别把任何一道闸去掉。
- **端点静音默认跟判据走**（`voice/ports.go` 的 `EndpointingConfig.Normalize`）：
  `energy` 400 ms（600 每轮白等 200 ms；350 贴着真实录音的句内停顿 fixtures `short.wav`
  340ms@500ms、`medium.wav` 320ms@4420ms，一帧噪声就切句）；`silero` 350 ms（32 ms 帧 →
  有效 352 ms；200 ms 会把短句切两段。**2026-12 从 300 抬到 350**：真实语句的句内停顿
  可到 320ms —— `fixtures/zh2.wav`「…发布计划，」后 320ms 静音正好被 300ms（10 帧 = 320ms）
  切成两段回复；350ms 只多等一帧 +32ms。**semantic 端点提示实际几乎不生效**：X-ASR 真流式
  partial 每 ~480ms 才来一条且大多不带标点（只有偶尔带逗号），端点时最后一条 partial 往往
  只是半句，所以绝大多数端点 reason=silence；别指望它替代静音阈值）。
  判据是 `voice/vad_fixture_test.go` + `voice/vadsilero/vad_test.go` 的黄金概率
  （`VOICE_FIXTURE_DIR` 或本机 `~/workspace/local-speech/fixtures`，缺了 skip）。
- **实时语音首段策略默认 8/4/150ms**（`speech_settings.go` 的 `toSpeechPolicy`，显式用户
  policy 优先）；`voice/bargein` 是纯 Go 零依赖模块（外部 VAD 概率由 runtime 经
  `Input.VADProb/HasVAD` 传入，包本身不 import vadsilero）。
- **分段器不硬切中文词。** 超过 maxLen 仍找不到弱边界（逗号/顿号/冒号/空格）时，允许再等
  `boundaryWaitSlack`(8) 个字符：等来边界就切在边界上，到硬上限才按 maxLen 硬切。2026-12 实
  报：「我是你的软件工程助手，…」被切成「我是你的软件工程」+「助手，…」，两段 TTS 各自起调
  听成句中停顿。硬切前先等边界（含测试 `TestSegmenterFirstSegmentWaitsForWeakBoundary`）。
  **强边界只在 `maxLen+boundaryWaitSlack` 窗口内才「整句提交」**：句末远在窗口外（长句里一个
  逗号都没有 / 整段一次性到达）时仍按 maxLen 硬切 —— 否则一整段 40+ 字会一次性塞进 TTS
  （本机 mlx 实测 5.2s 才出声，分段器还把整段当一段），且与流式到达的分段不一致
  （`TestSegmenterLongUnpunctuatedSentenceDoesNotBlob`）。
- **桌宠气泡按说话人着色（双重编码）。** `petBubble.ts` 的 `derivePetBubble` 产出
  `is-user`（人声收音/ASR 识别，朱砂）/ `is-agent`（Agent 播报，靛蓝）+ 角色胶囊（你 / Agent）；
  回放上一轮问答、思考中、错误态保持中性不标说话人。连续语音一轮播完后（listening 且
  transcriptFinal 已收口）气泡保留上一轮助手回复，不回退显示用户原话。
- **本机语音走 `mlx_audio` provider（mlx-audio / Qwen3-0.6B）。** `voice.asr.provider` /
  `voice.speech.provider = "mlx_audio"` 时：ASR 调 `POST /v1/audio/transcriptions`（multipart WAV +
  `response_format=verbose_json`），TTS 调 `POST /v1/audio/speech`（`voice` / `lang_code` / `instruct`；
  非流式，`Capabilities.Streaming=false`，`Stream` 显式报 unsupported）。`model` 字段必须是本机模型目录
  （`base_url` 留空默认 `http://127.0.0.1:8000`，指向 `~/workspace/local-speech` 的 `mlx_audio.server`，
  模型 `Qwen3-ASR-0.6B-8bit` / `Qwen3-TTS-12Hz-0.6B-CustomVoice-8bit`）。音色是下拉：mlx 9 个预设
  （Vivian / Serena / Uncle_Fu / Dylan / Eric / Ryan / Aiden / Ono_Anna / Sohee，默认 Vivian），
  aliyun 6 个（Cherry / Ethan / Nofish / Chelsie / Serena / Dylan，默认 Cherry）；预设外已存值保留为
  下拉首项。供应商错配的 model（fake-tts / qwen3-tts-flash）在构造 provider 时报配置错误，不静默兜底。
  桌宠端到端 live 验收（`verify_desktop_pet_live.mjs`）可切本机语音：
  `VOICE_LIVE_ASR_PROVIDER=mlx_audio` / `VOICE_LIVE_TTS_PROVIDER=mlx_audio` + `VOICE_LIVE_ASR_MODEL` /
  `VOICE_LIVE_TTS_MODEL`（LLM 仍走 `VOICE_LIVE_LLM_*` + `ALIYUN_API_KEY`）；`GO_CODE_DESKTOP_BIN` 指定
  现成 bridge，避免覆盖正在运行的 app 的 `dist/hai-bridge`。
  本机 TTS 的默认策略（`speech_settings.go` 的 `toSpeechPolicy`，显式 `voice.speech.policy` 仍优先）：
  `first=8 / min=2 / max=15 / max_concurrent=1`（text_speech 的 `max_wait_ms` 保持 300，realtime 150）。
  两条实测依据：①`min=2` 让「你好！」这类强边界短句直接成为首段（首声 ~0.6-0.9s，min=4 要等到第一个逗号
  ~2.0-2.2s）；②`mlx_audio.server` 会把**同一批同时到达**的同音色请求合成一批生成，短段被长段拖慢
  （「你好！」单独 796ms → 同毫秒并发 2398ms），RTF≈0.55 串行足够，所以默认 MaxConcurrent=1。
  `speech/segmenter.go`：强边界在 `max_len` 之外时先按 maxLen/弱边界切（≥70% 窗口内找弱边界），
  等不到弱边界才退回句末强边界整句提交——整段一次性到达与流式到达分段一致，不在字中硬切。
  `max_wait_ms` 不要小于 LLM 的 token 间隔（真流式 ~30-80ms）：实测 50ms 会把回复切成 5 个 2-4 字碎片。
- **话筒（Composer 语音输入）复用主进程 `transcribeAudio`，本机 ASR 是其中一条分支。** `settings.stt`
  的 `vendor` 为本机 provider（`mlx_audio` 及别名；缺 vendor 时按 loopback 端点兜底）→ 免 `api_key`、
  **必须显式 `response_format=json`**（本机服务默认回 `application/x-ndjson` 流，JSON.parse 必炸），
  端点根只有 `/v1` 前缀路由（裸 host 补 `/v1`，实测 `/audio/transcriptions` 404）。云端 OpenAI 兼容端点
  仍按 `base_url + model + api_key` 三件套。判据有两份同构实现：`desktop/app/electron/stt.ts`（主进程）
  与 `desktop/app/src/lib/sttConfig.ts`（renderer：Composer 显隐 / 设置页校验 / mock transport）——
  `tsconfig.electron` 的 rootDir 是 `electron`，两边互相 import 不到，所以 `npm run test:stt` 里有一条
  「两份实现在全部用例上结果一致」的断言强制对齐；改动判据必须两边同改。设置页 STT 服务商多了
  「本机 MLX（Qwen3-ASR）」预设（无密钥输入框，模型 = 本机模型目录，按 `custom_models[mlx_audio]` 记住）。
- **增量转写（P4）是结果侧流式，不是上传侧流式。** 本机 `mlx_audio.server` 的
  `POST /v1/audio/transcriptions` 先 `await file.read()` 收完整个 multipart body 再推理（慢速 chunked
  上传实测：响应首行出现在 body 结束之后），所以「边说话边上传」这条路走不通；`stream=true`
  流的是**结果**（`application/x-ndjson`，逐 token `{text,is_final,language}` 增量，最后一条
  `is_final:true`），服务端另有的真流式 WebSocket `/v1/realtime` 需要 `create_streaming_session`，
  Qwen3-ASR 没实现。契约在 `voice/ports.go`：`ASRPartial`（累计文本）+ `ASRStreamProvider` +
  唯一协商入口 `ASRStreaming`（能力位 **与** 接口都要成立；`mlx_audio` true，aliyun/fake false）。
  `SessionConfig.PartialASRStreaming` 默认关 = 原有「每 600ms 整段重转」；开了且协商通过时 actor
  用 `StreamTranscribe` 逐条发 `voice.transcript.partial`（文本变化才发），首字之前流式失败降级成一次整段
  `Transcribe`，已吐出文本后失败静默；**端点后的最终文本仍只走一次整段 ASR + `voice.transcript.final`**。
  端点/新输入/取消会 `cancel` 在途那一发（本机服务串行推理，留着会堵住最终整段 ASR）。
  本机实测（`medium.wav` 6.77s，`voice/asr/mlx_audio_stream_live_test.go`）：流式首字中位 132ms vs
  整段 278ms，整段耗时基本持平（278ms vs 278ms）。
- **真流式 ASR（live-input `/v1/realtime`，2026-12 用户决策）：说话中的回显走模型级增量解码，
  文本 append-only —— 用户口径「可以变，但确认过的就不能再变」。** 旧口径（每 350–600ms 把累计
  音频整段重转一次）对同一前缀**不保证稳定**：本机 Qwen3-ASR 实测大小写/标点/断句每 350ms 翻一次、
  尾巴还冒幻觉词，用户看到字一直在删了又加。`mlx_audio.server` 的 `POST /v1/audio/transcriptions`
  只有结果侧流式（上传仍整段，见上条）；真流式是另一条 WebSocket `/v1/realtime`：客户端把 PCM 帧
  **持续**喂进去，模型的流式解码只会在尾巴上长 token，provider 累加成累计文本按 trim 后去重回调。
  **流式后端 = X-ASR-zh-en sidecar（`~/workspace/local-speech/xasr_realtime_server.py`，监听
  `127.0.0.1:8001`，LaunchAgent `com.hai.xasr-realtime` / `start-xasr.sh`）**：0.16B Zipformer2
  RNN-T（Apache-2.0，480ms chunk，int8 encoder）跑 sherpa-onnx **CPU**（RTF ≈ 0.15，RSS ~520MB），
  中英双语自带标点/大小写，协议与 mlx_audio 的 `/v1/realtime` 兼容（HAI 侧 Go provider 与话筒
  客户端协议不变）。为什么不用 nemotron：600M MLX 模型中文会把「话筒」听成同音「话桶」、流式无
  标点；为什么不用 MLX 流式 Qwen3：Qwen3-ASR 没有 `create_streaming_session`（mlx-audio 0.6.13
  里只有 nemotron_asr / voxtral_realtime / fish_omni 有，连上去服务端回 `error` 后关闭）。CPU
  sidecar 还不抢 GPU：整段终稿与 TTS 仍在 `mlx_audio.server`（:8000）上。**终稿仍由 Qwen3-ASR
  整段转写**给出（流式只服务回显，不 commit、不取 completed——中文精度/标点靠 Qwen3；连 26 字节
  WAV 头噪声喂进流式模型都会把「讨论一下」听成「讨论伊夏」，测试取 PCM 必须按 data chunk 而不是
  `wav[44:]`，见 `voice/asr/wav_helper_test.go`）。
  协议要点（踩过的坑）：客户端必须先 `session.update` 声明输入采样率（`audio.input.format.rate`）
  ——缺了服务端按默认 24k 线性重采样 16k→24k→16k，实测「测试」被识别成「此学」；`turn_detection:null`
  手动模式；delta 是 token 增量（`conversation.item.input_audio_transcription.delta`）；sidecar
  自己也不改写已发前缀（非前缀结果忽略并计数告警），480ms chunk 首条 partial 实测 ~1.2s（zh）/
  ~0.7s（en）；160ms chunk 质量相同但 CPU 约 2 倍，不用。
  配置：`voice.asr.realtime_model`（桌宠 actor）与 `settings.stt.realtime_model`（Composer 话筒）
  = `x-asr-zh-en-480ms`，配 `voice.asr.realtime_base_url` / `settings.stt.realtime_base_url` =
  `http://127.0.0.1:8001`（**空 = 跟 `base_url` 同址**，显式写了但非法就报错不回落；TS
  `micRealtimeUrl` 与 Go `OpenRealtime` 同口径）；**realtime_model 空 = 不启用**，回落原来的
  伪流式/整段，一切照旧工作。TS 设置白名单（`electron/settings-store.ts` 的 stt / voice.asr）
  必须放行 `realtime_model` / `realtime_base_url`，否则保存被拒/丢字段。接入点：
  `voice/ports.go` 的 `ASRRealtimeProvider` + `ASRRealtime` 协商（能力位 `Capabilities().Realtime`
  **与** 接口都要成立）→ `voice/asr/mlx_audio_realtime.go`（WS 客户端；`Prewarm` 会开/关一条会话把
  流式模型也预热）→ actor `voice/actor_realtime.go`（**一次 utterance 一条会话**：VAD `speech_started`
  打开并把预卷环（`Endpointing.PrerollMs`）一起补喂、开口后每帧 `Feed`；端点/取消/新 input/关会话
  `endRealtimeUtterance` 关掉；打开期间攒帧 ≤3s；建连失败/中途断线置 `rtFailed=true` 本 input 回落，
  并清 `partialLastAt` 让伪流式立刻接手；打断触发时把 `bargeBuf` 种进预卷；**会话在线时
  `maybePartialASR`/`maybeSpeculativeASR` 让位**（两套 partial 会打架、抢本机串行推理）；partial 仍
  走 `applySemanticEndpoint`）；话筒在渲染层直连流式服务（`desktop/app/src/lib/micRealtime.ts`：
  `micRealtimeUrl` + 建连期间最多缓冲 12s 音频、就绪后先 `session.update` 再补发；`Composer` 的
  `PcmCapture.rt` 非空时 `sendMicPartial` 不发快照，`onFail` 置空即回落旧节拍）。两条路停止/端点后
  仍走一次整段转写润色（用户接受的一次收口），**不要改成用流式 completed 当终稿**——中文精度靠 Qwen3。
- **段内流式 TTS（P3）：一个语音段还没合成完就按片交付，首片就能出声。** 本机 `mlx_audio.server`
  `POST /v1/audio/speech` 带 `stream:true` 时，每个 `streaming_interval` 回一片**独立 WAV**
  （RIFF 头 + 负载），所以别把它当成「一个文件的字节切片」拼（旧 `TTSStreamEvent` 语义）——
  `Standalone:true` 的 delta 是自包含音频，立刻 `Store.Put` + 发公开事件 `speech.segment.audio`
  （`PartIndex/OffsetMs/DurationMs/AudioRef`），Voice 侧 `ChunkRecord.Parts` 一片一片发二进制帧
  （同 chunk_id，`OffsetMs` 递增），**`segment.ready` 仍在本段所有分片之后**（带合并后的整段
  `AudioRef` 与总时长，重投递/恢复时整段重放）；分片发完且 segment ready 后补一条
  `voice.response.chunk{stream:true, final:true, duration_ms}` 收口。服务端默认
  `streaming_interval=2.0s` 太粗（一段 3.7s 只两片、首片 ~1.2s），请求里固定 0.32s（首片
  ~400-600ms）。策略开关：`policy.Streaming` 对 `mlx_audio` 起默认开
  （`speechPolicyConfig.Streaming` 是 `*bool`，显式 `false` 仍优先；fake/aliyun 不默认开）。
  客户端（`useRealtimeVoice.ts` + `voice/streamPlayback.ts`）用 Web Audio
  `decodeAudioData` + `AudioBufferSourceNode.start(nextStartAt)` 无缝接续，**不能**逐帧 `new Audio`
  等 `onended`（每 0.32s 会被切出一个可闻空隙）；收口判据在 `streamReadyToFinish`（final + 无在途解码
  + 全部播完，少一条会吞尾音）。实测（`TestVoiceLiveLatencyTrace`，ASR 之后到首个音频帧）：
  流式 216-227ms vs 非流式 3153-3519ms。
  **时间轴按 response+generation，不按 chunk**：合成比实时快，下一 chunk 的第一片常在上一段还没播完
  时到达 —— 同一响应的后续 chunk 必须 append 到同一条 `nextStartAt` 时间轴上（`streamFrameAction`），
  「来了新 chunk 就把正在播的停掉」会在每个 chunk 边界把上一句拦腰截断（2026-12 报障：桌宠 TTS
  播报严重卡顿/跳字）；`playback.completed` 仍按 chunk 各自在「final + 本 chunk 帧全部放完」时收口；
  `decodeAudioData` 的解码/排播要串行（`decodeChain`，promise 不保证按到达顺序 resolve）。
  **打断 ASR 在有 AEC 的融合路下按 Silero 概率门控**（`bargeVADProb >= sileroThreshold` 才跑）：
  `mlx_audio.server` 的 ASR 与 TTS 串行共享同一个推理 worker，播报期空转的 1.2s 打断转写会抢 TTS
  生成（无 AEC 的关键字路不能筛，那种采集只能靠 ASR 文本认关键字）。
- **E2E 的 `HOME` 是临时目录，必须给 Electron 传 `--use-mock-keychain`。** 否则
  `safeStorage.encryptString` 会弹 macOS 钥匙串授权框并同步阻塞主进程，点击/保存永久挂起
  （表现为 Playwright click 超时，而非保存逻辑失败）。
- **语音前后台拆分（M1）：前台快答派活，后台 Model 独立干活，结果以 `background_report` 轮播报。**
  全局语音会话 persona=`voice`（`voiceFront`，= code 提示 + 语音对话规则 + 只在此会话注册的
  `voice_background` 工具）；后台 loop 用 `settings.voice.background.llm`（空=跟随全局 active，
  配错发 `voice_background_llm_invalid`，单会话并发上限 3，满则报错不阻塞）。任务终态经
  `Bridge.reportTaskResultToVoice` → 语音 actor `MsgBackgroundReport` →
  `Session.PushVoiceReport` 把 task_result 带 **TurnID** 投进会话（`Run` 的 TurnID 认非文本输入的
  meta，模型消息 4000 rune 截断、`TaskResultDelivered` 事件仍全文）→ `AgentStart.TurnId` 绑回
  report 轮。actor 只在「无说话中 input / 无在途轮次 / 无排队提交」时提交（排队上限 8，满发
  `voice.background.task{phase:"dropped"}`）；无活跃语音运行时就地回落 `PushTaskResultUsage`。
  新增事件：`voice.turn.started{kind,task_id,task_name}`、`voice.background.task{phase,...}`、
  `voice.turn.ignored{reason,text}`（events 只增不改；消费方 `desktop/app/src/voice/voiceStore.ts`）。
- **连续听（B0）：新 input 只取消 Listening 轮。** `onInputStarted` / `VADSpeechStarted` 不得
  取消已在 Transcribing/Recognized/Committed/Processing 的旧轮；客户端 `transcribing` 也保持
  输入在线（`useRealtimeVoice.ts` 效果）。已提交未收尾的轮还在时，新一轮的 `SubmitTurn` 进
  `pendingSubmits` 排队、前一轮收尾后自动提交（否则 `Session.pollInputs` 会把第二句当插话塞进
  第一轮，第二句永远停在 committed）。**例外：用户已经在说话（Listening 轮 + VAD in speech）
  时助手开始播报 → `interruptOverlappingSpeech` 停播并保留这一句**（`reason: overlap`，见
  barge-in 一节）—— 这条不走排队：用户没说完就被抢话还继续排队，等于让助手盖着用户说。
- **语音轮不能停在「没人再触发」的状态。** ①空文本 LLM 响应（纯工具调用轮）不会在
  speech 运行时建 task / 回 `SpeechTaskCompleted` → actor 在 `onAgentResponseCompleted` 直接按
  delivery-only 收口（`MarkDeliveryOnly` + Delivered + `response.ended{reason:delivered}`），否则
  永远占着 ActiveResponseID、turn/队列全卡死；②`voiceAgentBridge.SubmitTurn` 在
  `Session.IsRunning()` 时返回 `SubmitQueueFull`（项目会话里用户同时在打字聊天）：绝不能把语音
  输入塞 inbox —— `pollInputs` 会当插话吞掉、语音轮永远拿不到自己的 AgentStart；actor 退避重试
  （200ms→1s，约 30 次后可见失败）且排队期保持 FIFO；③取消/失败收尾（`cancelTurn` 的
  Committed/Processing 分支、停止后 run 以 failed 结束、转写中按停止）都必须放行
  `pendingSubmits`。
- **打断状态属于单条响应，不跨响应残留。** `maybeEndResponse` 清掉 bargeBuf/转写/prober/
  引擎（连续听时 input 常开、跨响应不换 input，旧缓冲会让下一段播报第一帧就误触发 ASR）；
  触发打断的那一帧已随 preroll 喂进新 VAD，`onAudioFrame` 不能再喂第二遍。
- **端点/终稿（B1）：语义阈值分档 + 投机终稿 ASR。** 强句末（。？！!?…）`SemanticStrongMs=180`、
  语气词 `SemanticCompleteMs=280`、续说 `SemanticContinueMs=600`；强/弱完成 + 静音 ≥
  `SpeculativeASRProbeMs=120` 时对 `UtteranceSnapshot` 提前发整段 ASR，端点时若 `SpeechMs` 未增长
  （期间没新语音）直接复用（latency `asr` stage detail 带 `reuse`），期间有新语音或出错则作废/回退
  正常 `startASR`；`partialInFlight` 时不并发投机；播报期（`outputActive`）不跑 partial。桥装配
  `PartialASRMinAudio=200ms / PartialASRInterval=600ms`。
- **语音归属门（C）：`voice/gate.go` 纯函数规则。** 顺序 echo → low_confidence → backchannel →
  ambient → addressed；默认只开 echo（`settings.voice.gate` 显式开其余），回声只在 OutputActive 或
  outputEndedAt 后 2s 内、且文本 ≥5 字整段被最近 3 条 `GeneratedText` 包含时命中（阈值太低会把
  「继续」「打开设置」这类短回答当回声吞掉）。命中不提交
  Agent：发 `voice.turn.ignored` + `cancelTurn("ignored:<reason>")`（voiceStore 不写红色错误态）。
  播报期（barge-in）附和词走 `bargein.Input.SuppressSpeech`（不累计 speechMs、不触发融合路），
  空闲附和词只有 `backchannel_idle=true` 才忽略。指标在 `desktop/bridge/voice_metrics.go`
  （`voice_semantic_endpoint_total` / `voice_spec_asr_reuse_total` / `voice_ignored_*` /
  `voice_background_report_total`）。

## 6. Verification map

| Change | Run |
|---|---|
| Rail / navigation | `cd desktop/app && npm run e2e:platform:native` |
| 产物视图布局 / 主题 / LRU | `npm run e2e:platform-layout:native`, `npm run e2e:platform-lru:native`, `npm run e2e:platform-real:native` |
| Skills 分发 / 退役 | `go test ./desktop/bridge/ -run 'Skill|Sync|Retire'` |
| 技能描述 / 技能命中观测 | `cd desktop/app && npm run test:skill-descriptions`（description linter + 黄金基线） 与 `npm run skill:hit-report`（从既有 `tool_run_start`/`user_inputs_consumed` 派生，只读、不新增事件） |
| Provider 价源 / 端点自报价 | `go test ./desktop/bridge/ -run 'Price|ListModels' && go test ./provider/ -run 'Catalog|Price'` |
| LLM 超时/重试（客户端类口径：无默认 TTFT 闸、3 次尝试、已产出不重试） | `go test ./agents/ -run 'Retry|Partial|Stall|FirstChunk|Compress' -count=1` |
| 前端 VAD（内嵌 Silero 推理 / fp32 权重导出 / 黄金概率 / 静音下限 300 / 噪声与低音量） | `go test ./voice/vadsilero/ -count=1 && go test ./voice/ -run 'VAD|Silero|Fixture' -count=1 && go test ./desktop/bridge/ -run 'Voice|Speech|P1|P2' -count=1` |
| 实时语音 P0 事件/取消契约（`response_id`、`llm_cancelled`、`tool_approval_resolved`、`cancel_*`、`input_ids/turn_id`、chunk `sequence`） | `go test ./events/... ./agents ./session ./tools -run 'P0|ApprovalResolved|Increment|Mapping' -count=1 && go test ./desktop/bridge/ -run 'TestP0' -count=1 && cd desktop/app && npx tsc --noEmit -p tsconfig.json` |
| 语音播报 P1（text_speech / fake TTS / `voice_event`）与实时语音 P2（voice actor / Ledger / VAD / 本地 WS / PTT / cleanup / metrics） | `go test ./speech/... ./voice/... -count=1 -race && go test ./desktop/bridge/ -run 'TestP1|TestP2|TestVoice|TestSpeech' -count=1`, `cd desktop/app && npm run test:voice && npm run test:store && npm run test:settings-store` |
| 实时语音不卡死（排队/多轮响应不按 generation 丢帧、playback_timeout / delivery_timeout 兜底）与音频线程采集（AudioWorklet 抗混叠 16k） | `go test ./voice/ -run 'PlaybackTimeout\|CreditTimeout\|Delivery' -count=1 && go test ./desktop/bridge/ -run 'Voice\|P1\|P2' -count=1`, `cd desktop/app && npm run test:voice-stream && npm run test:mic-worklet && npm run test:voice && npm run e2e:pet` |
| 话筒边说边出字（识别文本直接画在输入框里、不分两层；100ms 节拍 + 本地 350ms / 云端 700ms 节流增量转写、自动跟到最新；停止立刻落草稿、整段转写回来再润色） | `cd desktop/app && npm run test:mic-pcm && npm run test:mic-transcript && npm run test:voice-echo && npm run e2e:mic-stream`（真麦克风采集 + 假 STT：录音中回显且草稿为空） |
| 话筒 STT（本机 mlx_audio 分支 / 端点与表单判据 / 设置页本机预设） | `cd desktop/app && npm run test:stt && npm run test:tts-voices && npx tsc --noEmit -p tsconfig.electron.json && npx tsc --noEmit -p tsconfig.json` |
| 真流式 ASR（live-input `/v1/realtime`：桌宠 actor + 话筒；append-only 增量 / 失败回落 / 终稿仍整段） | `go test ./voice/... -count=1 && go test ./desktop/bridge/ -run 'RealtimeModelWiring' -count=1`, live（需 X-ASR sidecar :8001 或 mlx_audio.server + `realtime_model`）：`VOICE_LIVE_TEST=1 MLX_AUDIO_REALTIME_BASE_URL=http://127.0.0.1:8001 MLX_AUDIO_REALTIME_MODEL=x-asr-zh-en-480ms MLX_AUDIO_LIVE_WAV=<wav> go test ./voice/asr -run 'TestMLXAudioRealtimeLive|TestVoiceActorRealtimeASRLive' -count=1 -v`, `cd desktop/app && npm run test:mic-realtime && npm run e2e:mic-realtime && npm run e2e:mic-stream` |
| 桌宠真流式 ASR 回落 / 语义端点 / 打断预卷 | `go test ./voice/ -run 'TestActorRealtime' -count=1 && go test ./voice/asr/ -run 'TestMLXAudioRealtime' -count=1` |
| 语音助手专用 LLM（`voice.llm` provider/model/effort 与全局语音会话装配/热更新） | `go test ./desktop/bridge -run 'VoiceLLM|GlobalVoice' -count=1`, `cd desktop/app && npm run test:settings-store` |
| 本地 ASR/TTS（`mlx_audio` provider / Qwen3-0.6B / 音色下拉） | `go test ./voice/asr ./speech/tts ./desktop/bridge -run 'MLXAudio' -count=1`, `cd desktop/app && npm run test:tts-voices && npm run e2e:pet`；live（需本机 `mlx_audio.server`）：`MLX_AUDIO_LIVE=1 MLX_AUDIO_ASR_MODEL=<模型目录> MLX_AUDIO_LIVE_WAV=<wav> go test ./voice/asr -run TestMLXAudioASRLive -v`、`MLX_AUDIO_LIVE=1 MLX_AUDIO_TTS_MODEL=<模型目录> go test ./speech/tts -run TestMLXAudioTTSLive -v`、`MLX_AUDIO_LIVE=1 MLX_AUDIO_TTS_MODEL=<目录> MLX_AUDIO_ASR_MODEL=<目录> MLX_AUDIO_LIVE_WAV=<wav> go test ./desktop/bridge -run TestSpeechMLXAudioLive -count=1 -v`、分段策略/时延 trace：`VOICE_LIVE_TEST=1 VOICE_LIVE_TTS_PROVIDER=mlx_audio VOICE_LIVE_ASR_PROVIDER=mlx_audio MLX_AUDIO_TTS_MODEL=<目录> MLX_AUDIO_ASR_MODEL=<目录> VOICE_LIVE_REPLY_TEXT=… VOICE_LIVE_FIRST_SEGMENT=8 VOICE_LIVE_MIN_SEGMENT=2 VOICE_LIVE_MAX_SEGMENT=15 VOICE_LIVE_MAX_WAIT_MS=150 VOICE_LIVE_MAX_CONCURRENT=1 go test ./desktop/bridge -run TestVoiceLiveLatencyTrace -count=1 -v`；桌宠端到端（本机 ASR/TTS）：`VOICE_LIVE_TEST=1 VOICE_LIVE_ASR_PROVIDER=mlx_audio VOICE_LIVE_TTS_PROVIDER=mlx_audio VOICE_LIVE_ASR_MODEL=<目录> VOICE_LIVE_TTS_MODEL=<目录> VOICE_LIVE_LLM_MODEL=<模型> VOICE_LIVE_LLM_BASE_URL=<LLM 端点> ALIYUN_API_KEY=<LLM key> node e2e/verify_desktop_pet_live.mjs` |
| 语音前后台拆分 / 连续听 + 投机终稿 / 归属门（M1-M3） | `go test ./voice/... -count=1 && go test ./session -run 'VoiceReport\|TaskResult' -count=1 && go test ./desktop/bridge -run 'VoiceBackground\|ReportTaskResult\|VoiceMetrics\|VoiceGate' -count=1`, `cd desktop/app && npm run test:voice && npx tsx electron/settings-store-test.ts` |
| 桌宠悬浮窗 / 全局实时语音 / 点击说话·静音（`e2e:pet`） | `cd desktop/app && npm run e2e:pet && npm run test:pet-bubble`（真 Electron：168×168 置顶可拖动、点击说话/静音、右键设置、密钥只落 keys.json、无项目会话可启用、隐藏停麦、主窗关闭后仍可说话；`e2e:pet:live` 是 `VOICE_LIVE_TEST=1` opt-in 的真实 ASR/LLM/TTS 验收） |
| 增量转写 P4（结果侧流式 ASR：ndjson 行解析 / 能力协商 / actor 流式 partial + 端点取消 + 降级 / 最终仍整段 ASR） | `go test ./voice/... -count=1 -race`（`TestMLXAudioStreamTranscribe*`、`TestASRStreamingCapabilityNegotiation`、`TestActorStreamingPartial*`），live（需本机 `mlx_audio.server`）：`VOICE_LIVE_TEST=1 MLX_AUDIO_ASR_MODEL=<模型目录> MLX_AUDIO_LIVE_WAV=<wav> go test ./voice/asr -run TestMLXAudioStreamTranscribeLive -count=1 -v` |
| 段内流式 TTS P3（WAV 分片切流 / `speech.segment.audio` / 渐进投递 / 客户端无缝排播） | `go test ./speech/... ./voice/... -count=1`（`TestMLXAudioTTSStreamUnits`、`TestRuntimeStreamsStandaloneUnitsProgressively`、`TestSegmentPartsDeliveredProgressively`）、`go test ./desktop/bridge -run 'TestMLXAudioDefaultsToStreamingPolicy' -count=1`、`cd desktop/app && npm run test:voice-stream && npm run test:voice`；live（需本机 `mlx_audio.server`）：`MLX_AUDIO_LIVE=1 MLX_AUDIO_TTS_MODEL=<模型目录> go test ./speech/tts -run TestMLXAudioTTSLive -count=1 -v` 与 `VOICE_LIVE_TEST=1 VOICE_LIVE_TTS_PROVIDER=mlx_audio VOICE_LIVE_ASR_PROVIDER=mlx_audio MLX_AUDIO_TTS_MODEL=<目录> MLX_AUDIO_ASR_MODEL=<目录> VOICE_LIVE_REPLY_TEXT=… go test ./desktop/bridge -run TestVoiceLiveLatencyTrace -count=1 -v`（对比 `VOICE_LIVE_STREAMING=0/1` 的 `first_audio_ms` / `audio_frames`） |
| 零依赖打断模块（`voice/bargein`：VAD/能量/频谱/回声门/关键词正则并行融合） | `go test ./voice/bargein/ -count=1 -race`（含 `BenchmarkEngineFeed`） |
| 打断（`barge_in` 默认开=关键字；`barge_in_vad` opt-in + AEC 才走融合路） | `go test ./voice/ -run 'BargeIn' -count=1 && go test ./desktop/bridge/ -run 'BargeIn' -count=1`（真实录音用例需 `VOICE_FIXTURE_DIR` 或本机 fixtures，缺了 skip） |
| 真实语音场景验证（单轮/多轮/关键字&融合打断/连续多打断/思考中插话/轮次检测/回声/过短/噪声）与组件基准（X-ASR 流式 + Qwen3 终稿 + MLX TTS） | `VOICE_LIVE_TEST=1 go test ./desktop/bridge -run 'TestVoiceLiveScenario' -count=1 -v`；`VOICE_LIVE_TEST=1 go test ./desktop/bridge -run 'TestVoiceLiveBench' -count=1 -v`（需本机 mlx_audio :8000 + X-ASR sidecar :8001 + fixtures zh1/zh2/zh3/en1/stop/td_*）；真 Electron 桌宠（关键字打断 + 两轮 + 真实 Web Audio 播放，本地 stub LLM）：`cd desktop/app && VOICE_LIVE_TEST=1 VOICE_LIVE_ASR_MODEL=<目录> VOICE_LIVE_TTS_MODEL=<目录> npm run e2e:pet:live-scenarios` |
| MCP 服务器名校验 / 工具清单刷新 / 撞名可见 | `go test ./mcp/ -count=1 && go test ./desktop/bridge/ -run 'MCP|Mcp' -count=1` |
| read_file 窗口（500 行）/ 256 KB 连续预算 / 引擎 per-tool 上限 | `go test ./tools/builtin/ -run 'ReadFile' -count=1 && go test ./tools/ -run 'ResponseLimit|Truncate|Spill' -count=1` |
| UI 积木（`render_ui` / `ui_catalog`：28 类型 = 24 原语 + 4 预设；校验/展开/a11y/schema/预算/目录/性能） | `go test ./tools/render_ui/ -count=1 && go test ./desktop/bridge -run 'TestCodemodeModeCounts\|TestCodemodeRenderUIStaysOuter\|TestCodemodeUICatalogStaysOuter\|TestToolSchemaMetrics' -count=1`, `cd desktop/app && npm run test:block-spec && npm run test:render-ui-catalog && npm run test:render-ui-budget && npm run test:render-ui-schema && npm run test:render-ui-perf && npm run e2e:blocks && npm run e2e:skin-blocks`（`e2e:skin-blocks` 用真机 `data-skin="runtime"`——探针皮肤与真机不同，缺了它会「绿着但屏幕上看不见」） |
| html 围栏 live frame 上限 / 离屏卸载 / 计量 | `cd desktop/app && npm run e2e:frame-cap && npm run e2e:html-preview`（上限 6、占位高度 = 卸载前实测、`[budget]` 里 `frames n/m`） |
| Live widget v2（html 围栏：token 级流式 / `window.hai` 回传 / 错误条修复 / 样式对齐 / `kind:"widget"` / hai-font 字体） | `go test ./events/... ./agents/prompt/... && cd desktop/app && npm run test:live-widget && npm run test:font-protocol && npm run test:widget-spec && npm run test:widget-reply && npm run test:block-spec && npm run test:render-ui-schema && npm run test:render-ui-budget && npm run test:skill-descriptions && npm run test:host-seams && go test ./desktop/bridge/ -run 'Skill\|Sync\|Retire\|Visual' && npm run e2e:html-preview && npm run e2e:frame-cap && npm run e2e:live-widget` |
| 权限模式 / 沙箱边界（`~/.go-code` 放开、密钥文件 deny、full-access 直通） | `go test ./desktop/bridge/ -run 'Mode|Switch|Sandbox' && go test ./sandbox/... && go test ./tools/builtin/ ./tools/builtin/codemode/ -run 'Resolve|Secret|Previews|Memory|DenyHostRead|Image'` |
| Hooks（超时/async/回注/热配置/等待态/v3+v4 事件） | `go test ./hooks/... && go test ./session/ -run 'Hook|SessionEnd|StopFailure|Notification|Permission|FileWatch|UserPrompt' && go test ./agents/ -run 'Hook\|PostToolUse\|PreToolUse\|Permission\|UserPrompt' && go test ./subagent/ -run 'Task' && go test ./desktop/bridge/ -run 'Hook'`, `cd desktop/app && npm run test:hook-rules && npm run test:signal-facts && npm run test:turn-layout && npm run test:turn-settle && npm run test:store` |
| 价格编辑器（规则明细 / 1h 写入价口径） | `cd desktop/app && npm run test:price-rules && npm run e2e:price-rules` |
| 会话成本展示口径（逐笔回落 / 失败轮记账 / 旧 record 迁移） | `go test ./desktop/bridge/ -run 'ShownCost\|ListCost\|Upstream' -count=1 && cd desktop/app && npm run test:store` |
| 输入框上沿（运行状态 / 待办页签 / 窄档） | `cd desktop/app && npm run e2e:running-bar` |
| 输入框底部工具条窄档（右栏挤窄中栏：图标按钮 / 不溢出 / 发送钮贴右 / dense 兜底） | `cd desktop/app && npm run e2e:composer-narrow` |
| 引用 + 评论（chip-only / 编解码 / 持久化回显 / 发送清 chips 与黄色提示 / ↑ 历史回填） | `go test ./desktop/bridge -run 'TitleText\|FirstUserTextStripsQuote' -count=1 && cd desktop/app && npm run test:user-quote && npm run e2e:composer-quote && npm run e2e:user-blocks && npm run test:input-history && npm run test:input-history-file` |
| 转录极简档 / 上滑加载历史的滚动锚定 | `cd desktop/app && npm run e2e:narrative-modes` |
| 长正文折叠（用户输入 / 智能体回答 / 完整内容弹窗） | `cd desktop/app && npm run test:collapse && npm run e2e:user-blocks` |
| 文件预览读取（产出卡相对路径 / 失败可见） | `cd desktop/app && npm run e2e:artifacts && npm run test:right-tabs && npm run e2e:md-file-modes && npm run e2e:csv` |
| 图像输出（`image_gen` 文生图/图生图、媒体卡片状态与动作、Hub 媒体卡片） | `go test ./media/... -count=1 && go test ./tools/builtin/ -run 'ImageGen' -count=1 && go test ./agents/ -run 'Materialize' -count=1 && go test ./desktop/bridge/ -run 'Media\|ImportUser\|HubRunMedia' -count=1`, `cd desktop/app && npm run e2e:media-output && npm run test:media-protocol` |
| 应用自更新（设置 → 软件更新：检查 / 下载校验 / 换包重启 / 失败面） | `cd desktop/app && npm run test:update && npm run e2e:update-settings` |
| 会话内交互组件（ask_user / `hai-ui` 原生组件 / 待发送条 / 动作 chip） | `cd desktop/app && npm run test:hai-ui && npm run test:widget-spec && npm run test:widget-reply && npm run e2e:hai-ui && npm run e2e:ask-look`（store 级 = `value` 入库 / B-3 去重；浏览器级 = 渲染 → 待发送条 → 发送 → chip、只读降级、流式骨架、键盘、切主题不重挂） |
| Artifact platform (Open Artifact) | `go test ./platform/... && go test ./desktop/bridge/ -run 'Platform'`, `cd desktop/app && npm run test:platform`, `npm run e2e:platform:native` (real daemon: `npm run e2e:platform-real:native`) |
| Surface 插件工具（`scope: global` / `web.tool_api` / `/plugin:<id>`） | `go test ./desktop/bridge/ -run 'Surface\|Plugin'`, `cd desktop/app && npm run test:surface-index && npm run test:slash-ref && npm run e2e:mcp-ref` |
| 随包内置插件（安装/升级/保留启停/卸载墓碑） | `go test ./desktop/bridge/ -run 'BuiltinSurface\|Surface'`, `cd desktop/vendor/builtin-surfaces/context-insights && node --test server.test.mjs`, `bash desktop/vendor/create-mode-skills/create-mode/scripts/install-smoke.sh "$PWD/desktop/vendor/builtin-surfaces/context-insights"` |
| ACP 适配器（`desktop/acp` + `hai-acp`：独立进程经现有 bridge NDJSON 翻译，零核心改动、单向依赖；compaction_update / list 游标分页 / session/resume） | `go test ./desktop/acp/... -count=1 -race`（fake bridge、golden、双向 import 分层测试）；`go build ./desktop/acp/cmd/hai-acp`；真机联调：`cd desktop/app && npm run e2e:acp`（`hai-bridge` + `hai-acp`，temp HOME：`initialize` / `session/new|list|load|resume` / `set_mode` / `prompt` 错误面） |
| 外部智能体（`desktop/externalagent` + `external_agents_list/refresh/set`、`external_agent_task` + 设置页/Composer 选择器/任务与审批徽标；**模型侧工具 `external_agent` / `external_agent_send` / `external_agent_interrupt` / `external_agent_resume` / `external_agent_list`**（只在至少启用一个外部智能体时注册，direct = 声明给模型 + codemode 可编排；ACP `session/resume` 恢复、磁盘记录跨重启 adopt；终态经 `PushTaskResultUsage` 回注 inbox）；elicitation→AskUserQuestion、`remove:true`、选择持久化） | `go test ./desktop/externalagent/... -count=1 && go test ./desktop/bridge -run 'ExternalAgent|ElicitationSchema' -count=1`, `cd desktop/app && npm run test:external-agents && npm run test:external-agents-store && npm run e2e:external-agents`（+ `npx tsc --noEmit -p tsconfig.json && npm run lint`）；改 PATH/探测兜底时加 `npm run test:node-path && npm run test:plugin-server-common` |
| headless CLI 与 ACP 分发（`hai-exec` stream-json v1 / `@hai/cli` npx 包装 / `HAI-acp-<v>-macos-arm64.zip` / `packaging/acp/agent.json`） | `go test ./desktop/acp/exec/... -count=1 && go build ./desktop/acp/cmd/hai-acp ./desktop/acp/cmd/hai-exec`, `node --check packaging/npm/bin/hai.js && node --test packaging/npm/test/hai-test.mjs` |

Environment caveats: this repo's full `go test ./desktop/bridge/` expects macOS Seatbelt, `fsnotify`, and
`ffprobe`. In a restricted sandbox those tests fail for environmental reasons (`operation not permitted`,
`exit status 71`) — confirm against a clean worktree before blaming your change.

Linux sandbox backend: `sandbox.New` dispatches to Seatbelt (macOS) / bubblewrap (Linux); tests live in
`sandbox/bwrap_linux_test.go` and skip unless `bwrap` works. To exercise them from a Mac:

```bash
GOOS=linux GOARCH=arm64 go test -c -o /tmp/linux/sandbox.test ./sandbox
docker run --rm --init --cap-add SYS_ADMIN --security-opt seccomp=unconfined \
  -v /tmp/linux:/t:ro -v "$PWD":/repo:ro -w /repo debian:bookworm bash -c \
  'apt-get update -qq && apt-get install -y -qq bubblewrap bash && /t/sandbox.test'
```

`--init` matters: without a real PID 1, a killed child stays a zombie and the "reaped after normal
exit" test fails for the wrong reason. `--cap-add SYS_ADMIN --security-opt seccomp=unconfined` is what
this container needs to create namespaces; a normal Linux desktop does not.

## 7. Docs

`docs/` is **gitignored** (local working notes: plans, acceptance records, design specs). Durable
conventions belong in this file or `README.md`; ephemeral design work goes in `docs/` and does not need a
commit.
