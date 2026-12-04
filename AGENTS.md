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
  lever; `agent.context_budget_tokens` caps the effective window for subscription plans.
- **Tool schemas must be byte-stable across session state.** `tools` is the first cache segment; cwd,
  counts or any per-request value in a description resets the whole prefix. Dynamic state belongs in
  tool results (bash reports `Working directory is now <dir>`).
- **CodeMode is disjoint from the model tool table.** A tool is either declared (outer) or
  script-reachable (inner), never both: every engine registers `mode:"only"`, and outer tools are
  excluded from the catalog (`tools.X` / `searchTools` / `describeTool` all fail). Legacy
  `mode:"on"` is parsed but downgraded to `only` with a warning; plugin tools default to
  `exposure:"codemode"`, MCP tools to `deferred` while CodeMode is enabled.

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
   用户配的价目等于白填）。状态栏只显示**一个**数：实收 > 0 显示实收，实收为 0（配额内）
   显示清单价，两者差异放 tooltip —— 2026-11-30 报障：「为什么是 cost $0 = $0.285，直接
   $0.285 不行吗」。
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

## 6. Verification map

| Change | Run |
|---|---|
| Rail / navigation | `cd desktop/app && npm run e2e:platform:native` |
| 产物视图布局 / 主题 / LRU | `npm run e2e:platform-layout:native`, `npm run e2e:platform-lru:native`, `npm run e2e:platform-real:native` |
| Skills 分发 / 退役 | `go test ./desktop/bridge/ -run 'Skill|Sync|Retire'` |
| Provider 价源 / 端点自报价 | `go test ./desktop/bridge/ -run 'Price|ListModels' && go test ./provider/ -run 'Catalog|Price'` |
| 价格编辑器（规则明细 / 1h 写入价口径） | `cd desktop/app && npm run test:price-rules && npm run e2e:price-rules` |
| Artifact platform (Open Artifact) | `go test ./platform/... && go test ./desktop/bridge/ -run 'Platform'`, `cd desktop/app && npm run test:platform`, `npm run e2e:platform:native` (real daemon: `npm run e2e:platform-real:native`) |
| Surface 插件工具（`scope: global` / `web.tool_api` / `/plugin:<id>`） | `go test ./desktop/bridge/ -run 'Surface\|Plugin'`, `cd desktop/app && npm run test:surface-index && npm run test:slash-ref && npm run e2e:mcp-ref` |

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
