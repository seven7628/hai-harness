<!--
visual-ui reference · Mockups (in-chat screens & landing pages)
Read this file when the visual is a mockup: an app screen, a component, a landing page.
Every snippet is self-contained: copy it, then replace the content.
-->

# Mockups in the chat

A mockup drawn here is an **answer you look at**, not the editable deliverable. If the person will
edit it, compare versions, comment on it or export it → an Open Artifact `design` (the `open-artifact`
skill carries its own instructions). If they just want to see what a screen could look like in the
reply → build it here.

## Rules that make a mockup read as a mockup

- **One screen per block.** The frame is usually 320–560 px wide: design mobile-first. Use a phone
  frame (`max-width: 360px; margin: 0 auto`) for an app screen, full width for a landing-page section.
- **Real layout, not coloured boxes with lorem.** Use the design tokens and `.hai-card` /
  `.hai-btn*` classes. Put realistic labels and numbers (with units) in it — a mockup is judgeable
  only when its content is plausible. Mark sample copy with a `stamp` ("示例文案").
- **No external images or fonts.** Draw icons/avatars/charts as inline `<svg>` or simple shapes.
  A labelled placeholder block is fine (`图 · 3:2`).
- **Controls look real and are real**: `<button>`, `<input>`, `<label for>`, focus outline. If a
  control does nothing, remove it — or make it do the one thing the mockup is about (tabs, an option
  toggle) with plain JS. Do not build a fake nav bar full of dead links.
- **Annotate outside the frame**, not inside: callouts go in the prose or a numbered list under the
  block. Leave the screen itself clean unless the ask is a design critique.
- **No "coming soon" filler sections** to make the page look longer.
- **Accessibility is not optional in a mockup**: labels, `aria-label` on SVGs, ≥ 4.5:1 contrast,
  keyboard-focusable controls, `prefers-reduced-motion` for any transition.
- **Dark and light both work**: tokens only, no hardcoded hex.

## Starter: app screen

```html
<div class="phone" role="img" aria-label="App 首页 mockup：标题、今日专注时长、三个待办、新建按钮">
  <div class="notch" aria-hidden="true"></div>
  <header>
    <div>
      <h3>今日</h3>
      <p class="muted">3 项待办 · 1 项完成</p>
    </div>
    <span class="avatar" aria-hidden="true">林</span>
  </header>
  <div class="hai-card stat">
    <span class="k">专注时长</span>
    <strong class="big">2h 40m</strong>
    <span class="delta">↑ 12% 较昨日</span>
  </div>
  <ul class="list">
    <li><span class="dot ok" aria-hidden="true"></span><span>读完设计评审</span><span class="meta">已完成</span></li>
    <li><span class="dot" aria-hidden="true"></span><span>准备周四演示</span><span class="meta">14:00</span></li>
    <li><span class="dot" aria-hidden="true"></span><span>回复客户邮件</span><span class="meta">15:30</span></li>
  </ul>
  <button class="hai-btn-primary cta" type="button">新建任务</button>
</div>
<style>
  .phone { max-width: 360px; margin: 0 auto; padding: 14px 16px 18px;
           background: var(--hai-surface); color: var(--hai-text);
           border: 1px solid var(--hai-line); border-radius: 20px; }
  .notch { width: 86px; height: 15px; margin: 0 auto 12px; border-radius: 99px;
           background: var(--hai-bg); }
  header { display: flex; align-items: center; justify-content: space-between; margin-bottom: 12px; }
  header h3 { margin: 0; font-size: 16px; font-weight: 600; }
  .muted { margin: 2px 0 0; font-size: 11.5px; color: var(--hai-text-2); }
  .avatar { width: 30px; height: 30px; border-radius: 50%; display: grid; place-items: center;
            background: var(--hai-accent); color: #fff; font-size: 12px; }
  .stat { display: flex; flex-direction: column; gap: 2px; margin-bottom: 10px; }
  .k { font-size: 11.5px; color: var(--hai-text-2); }
  .big { font-size: 26px; font-weight: 650; font-variant-numeric: tabular-nums; }
  .delta { font-size: 11.5px; color: var(--bamboo); }
  .list { list-style: none; margin: 0 0 12px; padding: 0; display: grid; gap: 8px; }
  .list li { display: flex; align-items: center; gap: 8px; font-size: 13px; padding: 9px 10px;
             border: 1px solid var(--hai-line); border-radius: 8px; }
  .meta { margin-left: auto; font-size: 11.5px; color: var(--hai-text-2); }
  .dot { width: 8px; height: 8px; border-radius: 50%;
         border: 1.5px solid var(--ink-line-2, var(--hai-line)); }
  .dot.ok { background: var(--bamboo); border-color: var(--bamboo); }
  .cta { width: 100%; }
</style>
```

## Starter: landing-page section

```html
<section class="hero">
  <span class="eyebrow">文档协作</span>
  <h1>把评审意见变成可执行的任务</h1>
  <p class="sub">团队在同一页上批注、改稿、定稿。示例页面 · 文案仅为示意。</p>
  <div class="actions">
    <button class="hai-btn-primary" type="button">免费开始</button>
    <button class="hai-btn" type="button">看演示</button>
  </div>
  <div class="cards">
    <div class="hai-card-inner"><h3>批注</h3><p>在任意段落上开始讨论。</p></div>
    <div class="hai-card-inner"><h3>版本</h3><p>每次修改都可回溯。</p></div>
    <div class="hai-card-inner"><h3>导出</h3><p>PDF / PNG / Markdown。</p></div>
  </div>
</section>
<style>
  .hero { padding: 22px 18px; background: var(--hai-surface);
          border: 1px solid var(--hai-line); border-radius: 12px; }
  .eyebrow { font-size: 11px; letter-spacing: .04em; color: var(--hai-accent); font-weight: 600; }
  .hero h1 { margin: 6px 0 8px; font-size: 24px; line-height: 1.25; letter-spacing: -.01em; }
  .sub { margin: 0 0 14px; font-size: 13px; color: var(--hai-text-2); max-width: 46ch; }
  .actions { display: flex; gap: 8px; margin-bottom: 18px; flex-wrap: wrap; }
  .cards { display: grid; gap: 8px; grid-template-columns: repeat(auto-fit, minmax(150px, 1fr)); }
  .cards h3 { margin: 0 0 4px; font-size: 13px; }
  .cards p { margin: 0; font-size: 12px; color: var(--hai-text-2); }
</style>
```

## Mockup checklist

- [ ] One screen / one section per block; fits 320–560 px with no horizontal scroll.
- [ ] Plausible labels + sample numbers (unit + 示例标记).
- [ ] No external images/fonts; icons are inline SVG.
- [ ] Interactive bits actually do something — or are removed.
- [ ] No dead nav, no lorem ipsum, no "coming soon".
- [ ] Tokens only — looks right in dark and light.
