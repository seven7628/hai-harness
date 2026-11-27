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

The rail is not "a session list". It carries seven object types:
**agents & groups · workspaces · sessions · canvas sessions · background tasks · plugin projects ·
artifacts/skills/cron/settings**.

Hard rules (they were all violated at some point, each with a user-visible bug):

1. **One scroll owner.** Exactly one `overflow-y: auto` in the rail (`.proj-list`). Groups that expand
   (agents, plugins, canvas sessions) expand **inline in that scroller** — never a second scrollbar
   (`.hub-side` used to have its own 38vh scroller; wheel over it felt "stuck" at the boundary).
2. **Sticky workspace headers.** The workspace row sticks while its sessions scroll under it; the next
   workspace pushes the previous one out (no floating overlay).
3. **Accordion = multi-open.** The active workspace is always open; switching workspaces never collapses
   the others.
4. **Collapse / "show more" / scroll position are persisted** (`localStorage`), and "show more" is
   **orthogonal** to collapse — collapsing and re-expanding must not reset it. (Both used to be component
   state; a reload lost them.)
5. **A new object type is a collapsible group, not a new vertical section.** This is the single rule that
   keeps the rail from growing unboundedly.
6. **Canvas sessions are a subgroup, default collapsed**, keyed by `canvas_artifact`; they must not consume
   the compact 5-slot budget of ordinary project sessions.
7. **Keyboard/browse:** the tree is `role=tree` with `aria-expanded`; ↑↓ move, ←→ collapse/expand,
   Home/End jump. Session switching is a high-frequency action; mouse-only is a regression.
8. **The workspace tree is the rail's root content — upper drawers give way.** Plugin / artifact-session
   groups are collapsible drawers whose body **scrolls inside itself** (`max-height` + `overflow-y`), open
   **one at a time** (accordion), and the tree keeps a hard floor (`.proj-list { min-height: min(160px, 30vh) }`).
   Two drawers open at once is the structural cause of "the workspace got squeezed out"; CSS caps alone
   do not prevent it.

## 5. Canvas sessions (the ownership model)

One artifact = one session. `artifactId → session` bindings live in
`desktop/bridge/canvas_sessions.go` (`~/.go-code/canvas_sessions.json`).

- Send with `askTo(sid, text)` / resolve with `canvasSessionFor(artifactId, …)` — **never** borrow the
  user's `activeSessionId` (that was the bug: canvas prompts landed in a project chat).
- Canvas sessions are ordinary sessions: full global settings (model/tools/skills/MCP), no reduced profile.
- Deleted session / removed workspace ⇒ the binding self-heals on next use (`created`, `replaced` in the reply).
- Agent element-level edits go through **`artifact_edit`** (source + `baseVersion`); `artifact_design_apply`
  does **not** exist as an agent tool.
- Pinned board nodes are rebased **only** when the publish originates from the canvas Ask (`agentBusy`);
  every other publish keeps G4 (drop cover + soft note, never silently move the pin).
- **视图池是 LRU 的（`MAX_LIVE`，每窗口）**：超限淘汰最久没用的**视图**，标签一个都不消失；切回该标签
  时按 `artifactId` 重新开票加载（`platform:reopen`，`tabArtifact` 必须保留）。`leaveLosesWork` 是唯一
  红线 —— Shell 说关掉会丢工作的视图永远不淘汰；其余按「已保存/只读 → 没报到状态 → 自动保存中」三档挑。
- **原生视图的坑位靠常驻低频兜底量测**（`ArtifactSurface` 的 150ms `getBoundingClientRect`，只在变化时下发）：
  ResizeObserver 只认尺寸不认 transform，拖动分隔条时布局可能在指针抬起后才提交，后台/被遮挡窗口还会
  暂停 rAF —— 只靠「事件 + 有界观察窗」一定会出现「开一会儿再拖，产物页不跟」。
- **产物页主题要注入到每一层**：Shell 的 `index.html` 用内联 preboot 样式把 `html, body` 底色钉在中性灰
  `#1a1a19`，且类型编辑器（slides/sheets/whiteboard…）是**独立端口**上的 cross-origin iframe，自定义属性
  不跨文档继承。所以 `artifact-view.ts` 的 palette 必须同时：改 `--oa-preboot-canvas` + 给 `html, body`
  一条 `!important` 底色，并逐帧（`framesInSubtree`）注入同一批变量。

## 6. Verification map

| Change | Run |
|---|---|
| Rail / navigation | `cd desktop/app && node scripts/test-canvas-session.mjs && node scripts/test-board.mjs` |
| Board / canvas / Ask | `npm run test:board-ask`, `test:board-store`, `test:board-ops`, `test:board-generate`, `test:whiteboard` |
| Canvas session contract | `go test ./desktop/bridge/ -run TestCanvasSession`, `go test ./desktop/bridge/ -run TestDeleteSession` |
| Board tools (Go) | `go test ./artifacts/ ./tools/builtin/ -run 'Board|Artifact'` |
| Native e2e (needs a build) | `npm run e2e:workbench-board-ask:native` |
| Artifact platform (Open Artifact) | `go test ./platform/... && go test ./desktop/bridge/ -run 'Platform'`, `cd desktop/app && npm run test:platform`, `npm run e2e:platform:native` (real daemon: `npm run e2e:platform-real:native`) |

Environment caveats: this repo's full `go test ./desktop/bridge/` expects macOS Seatbelt, `fsnotify`, and
`ffprobe`. In a restricted sandbox those tests fail for environmental reasons (`operation not permitted`,
`exit status 71`) — confirm against a clean worktree before blaming your change.

## 7. Docs

`docs/` is **gitignored** (local working notes: plans, acceptance records, design specs). Durable
conventions belong in this file or `README.md`; ephemeral design work goes in `docs/` and does not need a
commit.
