# Live widget starter (v2 host bridge + design tokens)

Copy this skeleton when you need the `html` fence to interact with the host (send a prompt/form,
open a link, download, keep state) or when you want the page to match the app's design system out
of the box. Everything below is self-contained — no imports, no network.

## Starter

```html
<meta name="hai-id" content="w-my-widget"><!-- optional: keep this id when you re-emit a fix -->
<title>回测结果</title>
<style>
  /* The host injects base styles + tokens + .hai-* classes before this <style>.
     Your rules come last and win. Use tokens, never hardcode hex. */
  .panel { padding: 14px 16px; }
  .big { font-size: 26px; font-weight: 650; font-variant-numeric: tabular-nums; }
  .row { display: flex; gap: 8px; align-items: center; }
</style>
<div class="hai-card panel">
  <h3>回测结果</h3>
  <div class="row">
    <label class="hai-muted" for="days">窗口</label>
    <input id="days" type="number" min="1" max="365" value="90">
    <button id="go" class="hai-btn-primary">应用</button>
  </div>
  <p class="big" id="out">—</p>
</div>
<script>
  var out = document.getElementById('out')
  var days = document.getElementById('days')
  function render() {
    var n = Number(days.value)
    out.textContent = Number.isFinite(n) && n > 0 ? n + ' 天' : '—'
  }
  days.addEventListener('input', render)
  document.getElementById('go').addEventListener('click', function () {
    var n = Number(days.value)
    if (!window.hai || !Number.isFinite(n) || n <= 0) return
    // Goes to the pending-send bar for the reader to confirm/edit; never auto-sends.
    window.hai.sendPrompt('把窗口改成 ' + n + ' 天', { id: 'window-' + n, data: { window: n } })
  })
  // Restore session state (broadcast by the host after load)
  window.addEventListener('hai:state', function (e) {
    var v = e.detail && e.detail.values
    if (v && typeof v.window === 'number') { days.value = String(v.window); render() }
  })
  days.addEventListener('change', function () {
    var n = Number(days.value)
    if (window.hai && Number.isFinite(n)) window.hai.setState({ window: n })
  })
  render()
</script>
```

## Host API (`window.hai`)

| Call | Effect |
|---|---|
| `sendPrompt(text, {label?, id?, data?})` | Stage a pending `prompt` action (send bar; reader confirms) |
| `submitForm(values, {label?, id?})` | Stage a pending `submit` action with structured payload |
| `openLink(url)` | Open an `http/https` link in the system browser |
| `download(name, data, {mime?})` | Save a file (string or Blob; ≤ 8 MB) |
| `resize(height)` | Explicit height px; the frame also auto-measures |
| `notify(text, level?)` | Toast (`info` / `warn` / `error`), never reaches the model |
| `setState(values)` / `getState()` | Session-local state (not `localStorage`; resets on reload) |

Events: `hai:state` (`detail = {values, answered}`) after load / state change; `hai:ack`
(`detail = {id, status}`) after an action is staged / deduped / rejected.

Rules: one action = one message; call only from real reader actions (never on load/scroll/hover);
pass a stable `id` per logical action; degrade silently when `window.hai` is absent.

## Design tokens and classes

The host injects these CSS custom properties on `:root`:
`--paper`, `--paper-2`, `--paper-3`, `--ink`, `--ink-2`, `--ink-3`, `--ink-line`, `--ink-line-2`,
`--cinnabar`, `--cinnabar-2`, `--accent-solid`, `--accent-hover`, `--bamboo`, `--ochre`, `--indigo`,
`--crimson`, `--danger-solid`, `--code-bg`, `--r-sm/md/lg`, `--radius`, `--ease`, `--focus-ring`,
`--font-ui`, `--font-mono`, plus compat names `--hai-bg/surface/text/text-2/line/accent` and legacy
aliases (`--bg`, `--surface`, `--border`, `--text`, `--accent`, …).

Base classes: `.hai-card`, `.hai-card-inner`, `.hai-btn`, `.hai-btn-primary`, `.hai-muted`,
`.hai-mono`, `.hai-num`, `.hai-badge`, `.hai-alert`, `.hai-row`, `.hai-grid`.

Rules: semantic colours on state only (pair with label/icon); solid accent buttons use
`--accent-solid` with white text; focus uses `--focus-ring`; never hardcode hex colours.

## Streaming and fixes

- During generation the block is a **read-only preview** patched progressively; your `<script>` runs
  only after the fence closes.
- Runtime errors are captured by the host and shown with a "fix" action.
- A fix re-emits the whole fence; keep `<meta name="hai-id" content="…">` so the host treats it as
  the same widget and keeps the state.
- Height: no cap (the chat scrolls). Answer first screen before decoration.
