<!--
visual-ui reference · Stability checklist (run before shipping a widget)
Check each item that applies. Start from this smallest complete widget:
-->

# Stability checklist

These are the failure modes that actually show up in this frame.

## Smallest complete widget

```html
<div class="hai-card">
  <div class="head"><h3>标题</h3><span class="stamp">示例数据</span></div>
  <p class="hai-num" id="out">—</p>
</div>
<style>
  .hai-card { padding: 14px 16px; }
  .head { display: flex; align-items: baseline; justify-content: space-between; gap: 10px; margin-bottom: 10px; }
  .head h3 { margin: 0; font-size: 15px; font-weight: 600; }
  .stamp { font-size: 11px; color: var(--hai-text-2); }
</style>
<script>
(function () {
  var el = document.getElementById('out');
  if (!el) return;                      // bail instead of throwing
  var n = 42;
  if (!Number.isFinite(n)) return;      // validate before printing
  el.textContent = n + ' ms';           // unit on every number
})();
</script>
```

## Scripts

- [ ] Every `<script>` block is **complete** — no half-written IIFE, no dangling `catch`.
- [ ] No `top-level await`, no ESM syntax (`import` / `export`), no `type="module"`.
- [ ] The script runs **after** the DOM it queries. Put `<script>` at the end, or wrap in
      `DOMContentLoaded`. Query the element first and bail with `if (!el) return;` rather than
      throwing.
- [ ] No `localStorage` / `sessionStorage` / `document.cookie` / `indexedDB` — they throw here.
      Use `window.hai.setState` / `getState` for state that can survive a re-render within the session.
- [ ] Use `window.hai` for host interaction; never touch `window.parent.*` / `window.top.*`.
- [ ] Never auto-send: call `window.hai.sendPrompt` / `submitForm` only from a real reader action;
      the action lands in the app's pending-send bar, not directly in the conversation.
- [ ] Scripts run only after the fence closes — do not rely on script state during streaming.
- [ ] Wrap anything that touches `JSON.parse` of user text in `try/catch`.

## Numbers

- [ ] No `NaN`, `Infinity`, `-0`, or `undefined` ever reaches the DOM.
- [ ] Every division is guarded against a zero denominator.
- [ ] `Math.round` / `toFixed` applied once, at the display step, not mid-calculation.
- [ ] **Watch float accumulation before rounding.** `toFixed(2)` on a running sum of weighted terms
      is order-dependent: `4.5*0.3 + 3*0.25 + 4*0.2 + 4.5*0.15 + 3.5*0.1` evaluates to
      `3.9249999999999994` → `"3.92"`, while the true value is `3.925`. Either show more precision,
      or round the *scaled* integer: `Math.round(sum * 1000) / 1000`. Do not let two places in the
      same widget print different values for the same quantity.
- [ ] Percentages have a defined base and the base is visible.
- [ ] Every number carries its unit; units are consistent across a chart series.

## Layout

- [ ] No fixed pixel `width` on a text container; `max-width` only.
- [ ] `min-width: 0` on flex/grid children holding long text.
- [ ] `overflow-wrap: anywhere` on cells that may hold IDs, URLs, or stack traces.
- [ ] Grids collapse: check a ~320 px width and a ~560 px width.
- [ ] Nothing important relies on hover — there is no persistent pointer on touch.
- [ ] The first screen carries the answer, not the setup.
- [ ] Tab containers have `min-height` so switching does not jump the frame.

## Charts

- [ ] Axes labelled, gridlines present, bar charts start at zero.
- [ ] Categories sorted when order matters.
- [ ] `<svg>` has `role="img"` and an `aria-label` that states what the chart shows **and its unit**.
- [ ] Text ≥ 12 px in SVG viewBox units, and does not overlap lines or other text.
- [ ] Colour carries meaning only alongside a label or shape (colour-blind safe).

## Theme

- [ ] No hardcoded `#fff`, `#000`, or grey hexes — tokens only.
- [ ] Nothing depends on the page being light or dark (check both mentally).
- [ ] `color-scheme` is left to the canvas; do not fight it.

## Sandbox

- [ ] No CDN `<script src>`, no `@import url(...)`, no web fonts.
- [ ] Images are `data:` URLs or absolute `https:` URLs — never relative paths.
- [ ] Animations respect `prefers-reduced-motion`.
