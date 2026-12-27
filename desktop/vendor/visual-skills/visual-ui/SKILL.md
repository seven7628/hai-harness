---
name: visual-ui
version: 1.10.0
description: 'Use when the user wants a summary, explanation or comparison of a system, change or numbers, or a diagram: the ```html``` block IS the whole answer. Triggers: 总结, 梳理, 讲解, 汇报, 架构, 时序, 流程图, 数据模型, ER图, 图表, 地图, 看板, 表单, 原型, dashboard, mockup, interactive. Not for auditing an existing UI (visual-review).'
---

# Visual answers as sandboxed HTML

## The frame is yours to code in

The `html` block is a **real sandboxed iframe**: any HTML/CSS/JS you can write runs there — free-form
layouts, `<canvas>`, SVG animation, custom controls, small games, whatever the answer needs. The
shapes in this file are a starting kit, **not an allow-list**: invent a structure when none of them
fits. Only the sandbox limits below apply (no network, opaque origin, classic scripts, `window.hai`
for host interaction). `render_ui` blocks and the catalogue are for when they fit — they are not the
ceiling of what you can make here.

## How to run this

- Emit **one** fenced ```` ```html ```` block in your reply — the app renders it in a sandboxed iframe
  immediately (and offers "open in browser"). Do not write the HTML to a file unless they asked for one.
- The host injects a base stylesheet, design tokens and local font into the frame. Ship your own
  `<style>` for layout and look: your rules come last and win, so you start from a page that already
  matches the app.
- **Pick the carrier first** (below). This skill is for the `html` fence — charts, maps, dashboards,
  long visual pages, diagrams, mockups, simulators. For ordinary structured UI use the **`render_ui`**
  tool; for a blocking question use **`ask_user`**; for an answer the reader decides to send use a
  **`hai-ui`** fence; for a file / persistent web app use **Open Artifact**.
- The block is **self-contained** on the **current theme's canvas**; prefer the theme variables over
  hardcoded colours so it looks native in both themes. Verify before you ship: no `NaN`, no empty
  denominators, no dead control, unit on every number. **Pick a shape from the catalogue below** —
  "card + a few paragraphs" is the most common way to produce valid HTML that is still worse than
  plain Markdown.

### Two modes — pick the lighter one that still works

| The ask | Mode | Outside the block |
|---|---|---|
| "总结 / 汇报 / 复盘 / 评审 / 讲讲这块" — an answer with parts, or one that ends in a decision | **Full answer**: the page *is* the answer | one lead-in line at most; never a second copy of the content |
| "画个图 / 对比一下 / 这组数据什么样 / 画个原型 / 地图" — one visual inside an explanation | **Single visual**: one card inside a normal reply | the prose that explains it |

Full-answer mode needs a masthead, a verdict in the first screen, 2–5 sections each carrying evidence,
and a footnote for scope/omissions. Use it when the answer has at least three parts or ends in a
decision; **a two-sentence answer or a single fact stays in Markdown**. Once this skill is loaded,
full-answer mode **replaces** the Markdown reply (do not write both).

## Pick the carrier first: primitive, fence, then page

| The situation | Use | Why |
|---|---|---|
| You cannot continue until the reader answers | the **`ask_user` tool** — `kind`: `choice` / `multi` / `confirm` / `text` / `form`, plus `spec` | Only "the model is waiting" may advance the turn; real panel + timeout |
| Ordinary structured UI (KPI cards, tables, comparisons, small forms, buttons) | the **`render_ui` tool** (query `ui_catalog` for block types) | Cheaper, theme-native, validated, no HTML needed |
| The answer is written and ends in one decision | a ```` ```hai-ui ```` fence (`choice` / `confirm`) | The reader decides when to send; nothing blocks |
| The layout itself is the answer (chart, map, board, page, diagram, mockup, simulator) | a ```` ```html ```` block (this skill) | The component vocabulary cannot express it |
| A file / deliverable to keep, edit, comment or export | **Open Artifact** (`open-artifact` skill) | Persistent folder, comments, export |

**Kinds this channel covers — and where the recipe lives:**

| Kind | Build it as | Read |
|---|---|---|
| 图表 chart (line, bar, donut, heatmap) | inline `<svg>` / plain DOM | `references/charts.md` |
| 地图 map (locations, routes, regions) | **offline SVG map** (world outline + lat/lon projection) — never tiles | `references/maps.md` |
| dashboard / 看板 | full-answer page: masthead → KPI row → sections | `references/summary-page.md` |
| diagram (architecture, sequence, ER, state) | SVG / layered HTML diagram | `references/architecture-and-uml.md`, `references/diagram-and-status.md` |
| form (输入/选择/单选复选/开关/滑块/日期/校验/分步) | **原生控件** + `.hai-form*` 类（宿主已配好设计系统样式）；提交走 `window.hai.submitForm`；简单表单优先 `ask_user`/`render_ui` inputs | `references/forms.md` |
| mockup (app screen, landing page) | phone frame / page section built with tokens | `references/mockup.md` |
| interactive (tabs, calculator, sorting, state) | local JS + `window.hai` (`sendPrompt` / `submitForm` / `setState`) | `references/interactive.md`, `references/live-widget.md` |

## Where the HTML actually runs

`<iframe sandbox="allow-scripts" srcdoc="…">` — consequences that change what you may write:

| Constraint | What it means for you |
|---|---|
| `allow-scripts` **without** `allow-same-origin` | Opaque origin. `localStorage`, `sessionStorage`, `document.cookie`, `IndexedDB`, same-origin `fetch` throw. |
| No access to the parent page | `window.parent.document` throws. The only channel is the host bridge `window.hai`. |
| Host bridge `window.hai` | `sendPrompt(text, opts?)`, `submitForm(values, opts?)`, `openLink(url)`, `download(name, data, opts?)`, `resize(height)`, `notify(text, level?)`, `setState(values)`, `getState()`. **Actions never auto-send**: `sendPrompt`/`submitForm` put a pending action in the app's send bar for the reader to confirm/edit. |
| Theme variables are injected | Full design tokens on `:root` + a base stylesheet with `.hai-*` classes; host base/theme styles come **before** your `<style>`, so your rules win (use `var(--token)`, never hex). |
| Streaming | While generating, the block is a **read-only preview** patched progressively; your `<script>` runs only **after** the fence closes. Don't rely on script state during streaming. |
| Responsive height | The frame measures content and grows — **no height cap**; still, the first screen carries the answer. |
| No bundler, no network, no import map | No `three`/`d3`/`chart.js`; CSP `default-src 'none'`. Inline everything (charts as `<svg>`, images as `data:` URLs). Relative URLs do not resolve. |
| State | `localStorage` throws. `window.hai.setState(values)` / `getState()` keeps state for the session; the host broadcasts it back (`hai:state`) after load. |

## Theme tokens and classes

Tokens on `:root`: `--paper(-2/-3)`, `--ink(-2/-3)`, `--ink-line(-2)`, `--cinnabar(-2)`/
`--accent-solid`/`--accent-hover`, `--bamboo`/`--ochre`/`--indigo`/`--crimson`/`--danger-solid`,
`--code-bg`, `--r-sm/md/lg`, `--focus-ring`, `--font-ui`/`--font-mono`, compat
`--hai-surface`/`--hai-text(-2)`/`--hai-line`/`--hai-accent` + legacy `--bg`/`--surface`/`--border`/
`--text`/`--accent`. **Colour carries meaning, not decoration**: semantic colours for **state only**
(pair with a label/icon); chrome on surface/text/line tokens; never hardcode a background or text
colour (derive from the accent — see `references/design-system.md`). Base classes: `.hai-card`,
`.hai-card-inner`, `.hai-btn`, `.hai-btn-primary`, `.hai-muted`, `.hai-mono`, `.hai-num`,
`.hai-badge`, `.hai-alert`, `.hai-row`, `.hai-grid`.

## Layout rules (details + CSS in `references/design-system.md`)

- Frame is typically **300–560 px** wide: design narrow-first; no fixed pixel widths on text.
- **One card per block** (padding 16/18, radius 10) — or one page card for a full answer.
- `min-width: 0` on flex/grid children; `overflow-wrap: anywhere` on IDs/URLs; grids collapse
  (`auto-fit, minmax(140px, 1fr)`); spacing `4/8/12/16/24`; type `h3 15/600`, body 13, caption
  11–12, big number 21–26 px, minimum **11 px**, `tabular-nums` on numbers.
- Unit on every number; sample data gets a `stamp` ("示例数据"); 4.5:1 contrast; `:focus-visible`
  outline kept; `role="img"` + `aria-label` on every `<svg>`.

## Shape catalogue

Single-visual mode: pick **one** shape. Full-answer mode: pick a few page blocks from
`references/summary-page.md` in order (verdict → evidence → footnote); each entry is the *shape*.

| The answer is… | Use | Avoid |
|---|---|---|
| one number with context | **KPI card** (one big number, unit, period, delta) | paragraph of numbers |
| a trend over time | **line / area chart** `<svg>` | bar chart for continuous time |
| magnitudes across categories | **horizontal bar** (sorted, from zero) | pie chart with 8 slices |
| part-to-whole, ≤ 4 parts | **stacked bar** or **donut** with legend + values | pie with no labels |
| where things are / routes | **dot map / arc map** on the world outline | street-map imitation |
| options against criteria | **comparison table**, or **weighted score** when deciding | prose "on one hand" |
| a sequence of steps / events | **timeline** (vertical, status per node) | bulleted list |
| hierarchy / dependencies | **SVG diagram** with arrow markers | ASCII art |
| how a system is put together | **layered architecture** (stacked bands, chips) | one SVG with 15 boxes |
| who calls whom, in what order | **sequence diagram** (lifelines + numbered messages) | flowchart with numbered arrows |
| entities and how they relate | **ER diagram** (entity cards + cardinality) | a table of tables |
| inputs that change a result | **calculator / simulator** or **form + result** | static numbers |
| gathering settings / sign-up / filter form | **form** (native controls + validation) | fake controls |
| status of many items | **status list** with a badge per row | traffic-light emoji |
| an app screen / a page to look at | **mockup** (phone frame / page section) | lorem ipsum + boxes |

### Diagram answers (architecture, sequence, ER, state)

- **Pick by the question, not by the noun.** "总结一下系统架构" is usually composition → layered
  architecture; a sequence only when how a request travels is asked; an ER only when the data model
  is. One diagram per answer. **Vertical beats horizontal** (sprawl dies at 300–560 px).
- **Budget ~8 boxes or ~6 messages; do not invent topology** — draw only what the code supports,
  mark the rest inferred, say what the notation means (`PK`/`FK`, `1:N`, solid/dashed), label the
  container (`role="img"` + `aria-label`). Skeletons: `references/architecture-and-uml.md`.

## Interaction policy

**Does the answer itself change when the reader supplies something different?** If yes, build the
control; if no, ship it static — pokeable-but-inert is worse than static.

| Tier | Meaning | Shapes |
|---|---|---|
| **Required** | Without the control the shape cannot answer | calculator / simulator, tabbed panels |
| **Conditional** | Only when the reader is deciding and weights are not fixed | comparison table (weights), bar chart (sort), ranking list |
| **Static** | The answer is fixed (dense cells may reveal values on hover/focus — also in the DOM) | KPI strip, line chart, timeline, SVG diagram, sequence, ER, state machine, pricing cards, status list, progress |
| **Outbound** | The widget sends a message back — rare | an explicit "reply with this" button |

1. **A control must change a rendered number, ordering, or selection** — else delete it.
2. **Hover is never the only channel** — put the value in the DOM (`<title>`, text, `aria-label`) and
   make it focusable (`tabindex="0"`); touch has no hover.
3. **Do not animate to look alive**; respect `prefers-reduced-motion`.
4. **State is session-local** — `window.hai.setState/getState` (not `localStorage`); replayed on load.
5. **Sending back is opt-in** — `sendPrompt` / `submitForm` only from a real reader action (never on
   load/scroll/hover); it lands in the pending-send bar, never auto-sent. For a plain choice use a
   `hai-ui` fence.
6. **Patterns to copy:** Tabs / Calculator (`interactive.md`); Forms (`forms.md`); Heatmap hover / Bar sort
   (`charts.md`); Weighted comparison (`compare-and-sequence.md`); Flowchart highlight
   (`diagram-and-status.md`). Everything else there is static — do not bolt on a control.

## Component reference files

Skeletons live in `references/`, one file per family. **Read only the file you need** — at most two
files for one answer.

| The shape you picked | Read this file |
|---|---|
| **the whole answer as a page** (summary / review / retrospective) | `references/summary-page.md` |
| bar chart · line chart · heatmap | `references/charts.md` |
| map · routes · region values | `references/maps.md` |
| mockup · app screen · landing page | `references/mockup.md` |
| tabbed panels · calculator | `references/interactive.md` |
| **forms** · every native control · validation · wizard | `references/forms.md` |
| comparison table · timeline · progress · pricing cards | `references/compare-and-sequence.md` |
| SVG diagram · KPI strip · status list | `references/diagram-and-status.md` |
| layered architecture · sequence · ER · state machine · class | `references/architecture-and-uml.md` |
| tokens · layout CSS · grid · header · full-answer skeleton · type scale | `references/design-system.md` |
| **the widget must send something back to the conversation** | `references/reply-protocol.md` |
| **host bridge (`window.hai`), state, `<meta name="hai-id">`, starter** | `references/live-widget.md` |
| **full stability checklist** (short list below) | `references/checklist.md` |

Paths are relative to this skill's directory; prefix the absolute directory from the "Skill
resources" section. Each snippet is complete — copy it, keep its `<style>` and validation logic.

## Rules that keep the widget honest

1. **Never invent data** — sample numbers get a visible "示例数据".
2. **Validate every input** (`valueAsNumber`, `Number.isFinite`, bounds, non-zero divisors) — error, not `NaN`.
3. **Every control must do real work**; a11y: semantic headings, `<label for>`, keyboard buttons, visible focus, contrast ≥ 4.5:1, `aria-live="polite"` on live results; **no `top-level await`**.

## Stability checklist (full list: `references/checklist.md`)

- [ ] Scripts complete; no `import`/`export`/`type="module"`; script after its DOM; no `localStorage`; `window.hai` only; `JSON.parse` in `try/catch`.
- [ ] No `NaN`/`Infinity`/`-0`; divisions guarded; round once at display; unit on every number;
      axes labelled; bars start at zero; sorted when order matters.
- [ ] No fixed pixel text width; `min-width: 0` on flex/grid; grids collapse at ~320/~560 px; nothing
      important relies on hover; `<svg role="img">` + `aria-label`; tokens only; both themes.
- [ ] **Cannot do**: live data / 3D / cross-message state / tiled street maps / huge tables — say so,
      and offer a labelled sample, SVG approximation, link or Open Artifact.
