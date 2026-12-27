<!--
visual-ui reference · Design system (tokens, layout, typography, page skeleton)
Read this file when you need the concrete CSS for a card, a grid, the full-answer page
skeleton or the type scale. Copy the CSS from here into your widget's <style>.
-->

# Design system for `html` widgets

The host injects `#hai-base` (base styles + `.hai-*` classes) and `#hai-theme` (tokens + fonts)
before your own `<style>`, so your rules win and you can use every `var(--token)`.

## Theme tokens

```css
:root {
  /* surfaces */ --paper: …; --paper-2: …; --paper-3: …;
  /* text */     --ink: …; --ink-2: …; --ink-3: …;
  /* lines */    --ink-line: …; --ink-line-2: …;
  /* accent */   --cinnabar: …; --cinnabar-2: …; --accent-solid: …; --accent-hover: …;
  /* semantic */ --bamboo: …; --ochre: …; --indigo: …; --crimson: …; --danger-solid: …;
  /* misc */     --code-bg: …; --r-sm: 8px; --r-md: 10px; --r-lg: 16px; --focus-ring: …;
  /* fonts */    --font-ui: 'IBM Plex Sans', …; --font-mono: 'IBM Plex Mono', …;
  /* compat */   --hai-bg; --hai-surface; --hai-text; --hai-text-2; --hai-line; --hai-accent;
}
```

Semantic colours (`--bamboo` success, `--ochre` warning, `--crimson` error/danger, `--indigo`
running/focus) exist — use them for **state only**, and always pair colour with a label or icon
(never colour alone). Keep chrome — background, text, borders — on the surface/text/line tokens.
Never hardcode a background or text colour: it will be unreadable in one of the two themes.

Base classes you can use instead of re-inventing styling: `.hai-card` (surface + 1px line +
radius 12 + card padding), `.hai-card-inner`, `.hai-btn`, `.hai-btn-primary` (solid accent + white
text), `.hai-muted`, `.hai-mono`, `.hai-num` (tabular numbers), `.hai-badge`, `.hai-alert`,
`.hai-row`, `.hai-grid`.

**How to get more than one color without breaking the theme.** Derive everything from the accent and
the text tokens instead of inventing hexes:

```css
/* a scale in one accent: opacity on a token color */
.s1 { fill: var(--hai-accent); fill-opacity: 1; }
.s2 { fill: var(--hai-accent); fill-opacity: .65; }
.s3 { fill: var(--hai-accent); fill-opacity: .35; }

/* a tinted background that works in both themes */
.tint { background: color-mix(in srgb, var(--hai-accent) 12%, var(--hai-bg)); }

/* status colors: pair the hue with a text label or icon, never hue alone */
.ok   { color: var(--hai-text);   border-color: var(--hai-accent); }
.warn { color: var(--hai-text-2); border-color: var(--hai-text-2); }
```

If you need a genuine multi-hue categorical palette (say 6 series), declare six fixed hues and keep
the *chrome* — background, text, borders — on tokens. Check them against both a light and a dark
surface: a palette tuned on white usually fails on near-black.

## Layout system

The frame is narrow-to-medium typically (300–560 px visible width). Build for that first.

### The container

```html
<div class="card"><!-- one visual, one card --></div>
```

```css
.card {
  background: var(--hai-surface);
  color: var(--hai-text);
  border: 1px solid var(--hai-line);
  border-radius: 10px;
  padding: 16px 18px;
  font-family: system-ui, -apple-system, "PingFang SC", sans-serif;
  line-height: 1.6;
  /* keep the card from collapsing when it sits in a flex/grid row */
  min-width: 0;
}
```

- **One card per block.** If the answer genuinely has two unrelated visuals, use two stacked cards, not
  one card with two unrelated things inside. A **full answer** is the exception in the other
  direction: one page card with sections inside it, never three sibling cards that each hold a part
  of the same answer.
- Do not set a fixed `width` on the card. It fills the frame.
- `padding: 16px 18px` and `border-radius: 10px` are the house defaults; stay near them so blocks
  generated at different times look like they belong to the same app.

### Grids that actually collapse

```css
/* auto-fit + minmax: 4 across when wide, 1 per row when narrow, no media query needed */
.grid { display: grid; gap: 10px;
        grid-template-columns: repeat(auto-fit, minmax(140px, 1fr)); }

/* a fixed column count that must collapse: override at the narrow breakpoint */
.kpis { display: grid; gap: 10px; grid-template-columns: repeat(4, 1fr); }
@media (max-width: 520px) { .kpis { grid-template-columns: repeat(2, 1fr); } }
```

Rules that prevent the usual breakage:

- `min-width: 0` on any flex/grid child that contains long text or a table, or it will refuse to
  shrink and push the card into horizontal scroll.
- Prefer `auto-fit`/`minmax` over a pile of media queries.
- Never set a fixed pixel width on a text container. `max-width` is fine and encouraged for prose.
- Long strings (IDs, URLs, stack traces) need `overflow-wrap: anywhere` or they overflow the card.

### Vertical rhythm

Use one spacing scale and stick to it: `4 / 8 / 12 / 16 / 24`. Section gap `16`, block gap `12`,
label-to-value `3–4`. If everything is `10px` the visual has no hierarchy.

### The header pattern

```html
<div class="head">
  <h3>标题</h3>
  <span class="stamp">示例数据 · 2026-10-19</span>
</div>
```

```css
.head { display: flex; align-items: baseline; justify-content: space-between;
        gap: 10px; margin-bottom: 12px; }
.card h3 { margin: 0; font-size: 15px; font-weight: 600; }
.stamp { font-size: 11px; color: var(--hai-text-2); font-variant-numeric: tabular-nums; }
```

The stamp is where the "示例数据" honesty label lives — visible, in the widget, not only in prose.

### Full-answer page

A full answer is a page: **masthead → verdict → sections → footnote**. It uses the same card, the
same tokens and the same type scale — only the sequence is different.

```css
.page h1 { margin: 0; font-size: 18px; font-weight: 650; line-height: 1.35; }
.verdict { margin: 0 0 16px; padding: 2px 0 2px 12px; font-size: 13px;
           border-left: 3px solid var(--hai-accent); }
.page h2 { margin: 20px 0 8px; font-size: 13px; font-weight: 600; }
.page h2 + p, .page h2 + ul { margin-top: 0; }
.foot { margin-top: 20px; padding-top: 10px; font-size: 11px; color: var(--hai-text-2);
        border-top: 1px solid var(--hai-line); }
```

- **Order is the design.** Masthead and verdict first, then the evidence that would change the
  reader's mind. The opening screen must contain the verdict and at least one piece of evidence; a
  conclusion below the fold is a scroll, not an answer.
- **2–5 sections, one idea each.** A section heading that only restates the previous sentence is a
  divider, not structure.
- **Each section carries one artifact**: a number row, a mini diagram, a short table, a code excerpt.
  A section that is three paragraphs of prose belongs in Markdown instead.
- **No table of contents, no jump links, no "back to top".** The frame already scrolls; those are
  controls that do nothing.
- **The footnote is part of the answer**: scope (which files/versions), what was omitted, whether the
  numbers are 示例数据. This is where honesty is cheap.
- **Do not restate the page in Markdown.** One lead-in sentence, then the block; after it, at most a
  next-step line. If the prose outside repeats the page, delete one of them.

### Typography scale

| Role | Size | Weight | Notes |
|---|---|---|---|
| Card title (`h3`) | 15 px | 600 | one per card |
| Section label | 11–12 px | 500 | `--hai-text-2`, often uppercase-ish |
| Body / table cell | 12.5–13 px | 400 | |
| The one big number | 21–26 px | 650 | `font-variant-numeric: tabular-nums` |
| Caption / note | 11–11.5 px | 400 | `--hai-text-2` |

- **Every number gets `font-variant-numeric: tabular-nums`.** Proportional digits make columns of
  figures look ragged.
- Minimum readable size is **11 px**; do not go smaller to fit more in. Cut content instead.
- Body text on `--hai-surface` must hit 4.5:1 contrast. `--hai-text-2` is for secondary labels, not
  for the answer itself.
