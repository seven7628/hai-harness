<!--
visual-ui reference · Forms (every native control, validation, wizard, submit)
Read this file when the answer needs a form: fields, toggles, choices, filters or a small wizard.
Every snippet is self-contained: copy it, then replace the content.
-->

# Forms in a widget

A form inside an `html` widget is for **gathering structured input in the page**: filter panels that
drive a chart, a small settings sheet, a checklist, a multi-step wizard. It is not the right carrier
for everything:

| The situation | Use |
|---|---|
| You must wait for the reader before you can continue | `ask_user` (kind `text` / `form` / …) — blocks the turn |
| One decision after the answer is written (pick one / confirm) | a ```` ```hai-ui ```` fence |
| Ordinary structured UI, small forms, few fields | `render_ui` (`Input` / `Textarea` / `Select` / `Checkbox` / `Radio` / `Slider` / `Switch` / `Button`) |
| A form that is part of a visual answer (filters + chart, wizard, settings card) | **this file** — native controls + `window.hai.submitForm` |

> Never collect secrets (passwords, API keys, tokens, payment details) in a widget form — the
> widget is model-authored content; ask the reader to put secrets in the app's Settings instead.

## Control catalogue — use native elements

The host base stylesheet styles every native control with the design tokens (background, border,
focus ring, accent colour). **Use the native element**: you get keyboard behaviour, screen-reader
roles, mobile keyboards and validation for free. Do not re-implement a select or a checkbox out of
`<div>`s.

| Need | Element | Notes |
|---|---|---|
| single-line text / number / email / password-less | `<input type="text\|number\|email\|url\|tel">` | always with `<label for>`; `inputmode` for numbers |
| long text | `<textarea rows="3">` | vertical resize only |
| one of few options | `<select>` + `<option>` | for ≤ 5 options consider a radio group instead |
| one of few options, all visible | `<input type="radio" name="g">` + `<label>` | wrap in `<fieldset><legend>` |
| several of many | `<input type="checkbox" name="x">` + `<label>` | `fieldset` + `legend` |
| on / off | `<input type="checkbox" role="switch">` or `.hai-switch` | label states what on means |
| number in a range | `<input type="range" min max step">` + `<output>` | show the current value as text too |
| date / time | `<input type="date">` / `type="time"` / `type="datetime-local"` | the value is `YYYY-MM-DD`; show it in words next to it |
| search / filter | `<input type="search">` | debounce in JS if it drives a chart |
| actions | `<button type="submit">` (primary), `<button type="button">` (secondary) | `.hai-btn-primary` / `.hai-btn` |
| grouping / layout | `<fieldset>` + `<legend>`, `.hai-form`, `.hai-form-row` | native fieldset is styled too |

Base classes from `#hai-base`: `.hai-form` (grid, 12px gap), `.hai-form-row` (auto-fit columns),
`.hai-field` (label+control+help+error stack), `.hai-label`, `.hai-help`, `.hai-error`,
`.hai-check` (checkbox/radio + label row), `.hai-switch` (toggle), `.hai-form-actions`.
Control states (hover / disabled / focus-visible) and `accent-color` come from the design tokens.

## Starter: settings form (validate → submitForm → pending)

```html
<div class="hai-card">
  <h3>回测参数</h3>
  <form class="hai-form" id="f" novalidate>
    <div class="hai-form-row">
      <div class="hai-field">
        <label class="hai-label" for="days">窗口（天）</label>
        <input id="days" name="days" type="number" min="1" max="365" step="1" value="90" inputmode="numeric">
        <span class="hai-help" id="days-help">1–365 天</span>
      </div>
      <div class="hai-field">
        <label class="hai-label" for="market">市场</label>
        <select id="market" name="market">
          <option value="all">全部</option>
          <option value="hs">沪深</option>
          <option value="hk">港股</option>
        </select>
      </div>
    </div>

    <fieldset class="hai-field">
      <legend class="hai-label">再平衡频率</legend>
      <div class="hai-form-row">
        <label class="hai-check"><input type="radio" name="rebal" value="none" checked> 不再平衡</label>
        <label class="hai-check"><input type="radio" name="rebal" value="m"> 每月</label>
        <label class="hai-check"><input type="radio" name="rebal" value="q"> 每季</label>
      </div>
    </fieldset>

    <label class="hai-check">
      <input type="checkbox" role="switch" name="dividend" id="dividend"> 计入分红再投资
    </label>

    <div class="hai-field">
      <label class="hai-label" for="note">备注（可选）</label>
      <textarea id="note" name="note" rows="2" maxlength="200"></textarea>
    </div>

    <p class="hai-error" id="err" role="alert" hidden></p>
    <div class="hai-form-actions">
      <button class="hai-btn" type="button" id="reset">恢复默认</button>
      <button class="hai-btn-primary" type="submit" id="go">应用到回测</button>
    </div>
  </form>
</div>
<style>
  .hai-card { padding: 14px 16px; }
  .hai-card h3 { margin: 0 0 10px; font-size: 15px; font-weight: 600; }
</style>
<script>
(function () {
  var f = document.getElementById('f');
  var err = document.getElementById('err');
  var go = document.getElementById('go');
  var days = document.getElementById('days');

  function read() {
    return {
      days: days.valueAsNumber,
      market: f.elements.market.value,
      rebal: f.elements.rebal.value,
      dividend: f.elements.dividend.checked,
      note: f.elements.note.value.trim()
    };
  }
  function validate(v) {
    if (!Number.isFinite(v.days) || v.days < 1 || v.days > 365) return '窗口需为 1–365 的整数天';
    if (v.note.length > 200) return '备注最多 200 字';
    return '';
  }
  f.addEventListener('submit', function (e) {
    e.preventDefault();
    var v = read();
    var bad = validate(v);
    if (bad) {
      err.textContent = bad;
      err.hidden = false;
      days.setAttribute('aria-invalid', 'true');
      days.focus();
      return;
    }
    err.hidden = true;
    days.removeAttribute('aria-invalid');
    go.disabled = true;
    go.textContent = '已加入待发送';
    if (window.hai && window.hai.submitForm) {
      window.hai.submitForm(v, { label: '应用回测参数：' + v.days + ' 天' });
    }
  });
  document.getElementById('reset').addEventListener('click', function () {
    f.reset();
    err.hidden = true;
  });
})();
</script>
```

## Filters that drive a chart locally (no round-trip)

If the controls only **change what is drawn** (a range slider, a filter select, a sort toggle), do
not call `submitForm` at all — recompute in the page. That is the "calculator / simulator" pattern
and it is the best use of a form in a visual answer:

```html
<div class="hai-card">
  <div class="hai-form-row">
    <div class="hai-field">
      <label class="hai-label" for="qps">峰值 QPS</label>
      <input id="qps" type="range" min="100" max="5000" step="100" value="1500">
    </div>
    <div class="hai-field">
      <label class="hai-label" for="hit">缓存命中率</label>
      <input id="hit" type="range" min="0" max="100" step="5" value="80">
    </div>
  </div>
  <p class="hai-num" id="out" aria-live="polite">—</p>
</div>
<style>.hai-card{padding:14px 16px}</style>
<script>
(function () {
  var qps = document.getElementById('qps');
  var hit = document.getElementById('hit');
  var out = document.getElementById('out');
  function update() {
    var q = qps.valueAsNumber, h = hit.valueAsNumber;
    if (!Number.isFinite(q) || !Number.isFinite(h)) return;
    out.textContent = '数据库 QPS：' + Math.round(q * (1 - h / 100)).toLocaleString('zh-CN');
  }
  qps.addEventListener('input', update);
  hit.addEventListener('input', update);
  update();
})();
</script>
```

State that must survive a re-render (tab switch, theme change): persist with `window.hai.setState`
and restore from the `hai:state` event after load.

## Multi-step wizard

Keep one `<form>` and one step visible at a time (`hidden` on the others); keep values in a closure
object so "上一步" never loses them; validate the current step on "下一步"; only the last step calls
`window.hai.submitForm`. Give the step container `min-height` so the frame does not jump, and put
`aria-live="polite"` on the step title.

## Rules that keep a form honest

- **Labels, always**: every control has `<label for>` (or wraps its input); radio/checkbox groups sit
  in `<fieldset>` with a `<legend>`. Placeholder is not a label.
- **Validate on submit (and on blur), not on every keystroke.** Show the message next to the field
  (`.hai-error`, `role="alert"`), set `aria-invalid="true"`, focus the first bad field.
- **Never disable the keyboard path**: `<button type="submit">` inside the form, Enter submits.
- **Pending state is visible and idempotent**: disable the submit button and change its label while
  an action is pending; pass a stable `id` to `submitForm` for one logical action (the host
  deduplicates `(widget, id)` and answers with `hai:ack`).
- **One action = one message.** `submitForm(values, {label})` puts a pending action in the app's
  send bar; the reader still confirms. Never send on load, scroll or hover.
- **Bound what you send**: values stay small JSON (≤ 4 KB total) — no base64 blobs, no passwords.
- **`submitForm` degrades silently**: check `if (window.hai && window.hai.submitForm)` so a widget
  still works where no host listens (the page still shows its local result).
- **Don't use `novalidate` without your own checks** — the starter uses it only because it renders
  its own Chinese error; if you keep native validation, drop `novalidate` and rely on `required`,
  `min`, `max`, `pattern`, `type="email"`.
