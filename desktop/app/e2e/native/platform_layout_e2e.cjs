#!/usr/bin/env electron
// P0 布局 e2e：panel → max → panel；原生视图 bounds 跟着 DOM 坑位；不 reload、URL（ticket）不变。
const { app: electronApp } = require('electron')
const path = require('node:path')
const { makeChecks, waitFor, evalIn, boxOf, click, realDrag, boot, finish, artifactWebContents, sleep } = require('./_platform_e2e_harness.cjs')
const { seedOpenArtifact } = require('./_seed_open_artifact.cjs')

const { fails, check } = makeChecks()
const VIEW_STATE = path.join(__dirname, '..', '..', 'dist-electron', 'platform', 'artifact-view.js')

const ctx = boot({ title: 'layout', seed: (home) => seedOpenArtifact(home, { id: 'art_demodeck01', title: 'Demo deck', next: 8 }) })

electronApp.whenReady().then(async () => {
  let code = 1
  try {
    await ctx.listening
    const win = await ctx.ready

    await evalIn(win.webContents, `const b=[...document.querySelectorAll('button')].find((x)=>(x.textContent||'').includes('选择工作区')); if(!b) return false; b.click(); return true`)
    await waitFor(() => evalIn(win.webContents, `return !!document.querySelector('button[aria-label="产物"]')`), { label: '左栏产物入口' })
    await click(win, 'button[aria-label="产物"]')
    await waitFor(() => evalIn(win.webContents, `return !!document.querySelector('.library-card')`), { label: 'library card' })
    await click(win, '.library-card')

    const wc = await waitFor(artifactWebContents, { label: 'artifact WebContentsView' })
    const url = wc.getURL()
    const poolId = await waitFor(() => evalIn(win.webContents, `return document.querySelector('.artifact-surface')?.dataset.viewId || ''`), { label: 'viewId' })
    const { artifactViewState } = require(VIEW_STATE)
    // 入场有 slideRight/上移动画（首帧量到的坑位偏右下十几像素）。这里等「视图 = 坑位」收敛，
    // 而不是拿第一帧的 box 去比 —— 那是一次竞态：动画位置上永远差一帧。
    const settled = await waitFor(async () => {
      const box = await boxOf(win, '.artifact-surface')
      const st = artifactViewState(poolId)
      const b = st.ok ? st.data.bounds : null
      if (!b) return null
      const near = Math.abs(b.x - box.x) <= 1 && Math.abs(b.y - box.y) <= 1 &&
        Math.abs(b.width - box.width) <= 2 && Math.abs(b.height - box.height) <= 2
      return near ? { box, bounds: b } : null
    }, { label: '视图与坑位对齐（等入场动画结束）', timeout: 5000 })
    const panelBox = settled.box
    const panelBounds = settled.bounds

    // 收敛断言：原生 bounds 与 DOM 坑位对齐（拖动结束后允许最多几秒 —— 后台窗口的
    // setInterval 会被节流到 1s，常驻兜底量测仍必须把它拉回来）。
    const waitAligned = (label, timeout = 6000) => waitFor(async () => {
      const box = await boxOf(win, '.artifact-surface')
      const st = artifactViewState(poolId)
      const b = st.ok ? st.data.bounds : null
      if (!b) return null
      const near = Math.abs(b.x - box.x) <= 1 && Math.abs(b.y - box.y) <= 1 &&
        Math.abs(b.width - box.width) <= 2 && Math.abs(b.height - box.height) <= 2
      return near ? { box, bounds: b } : null
    }, { label, timeout })

    check('没有多余的产物 tabbar', await evalIn(win.webContents, `return !document.querySelector('.artifact-tabbar')`))
    const tabLabel = await evalIn(win.webContents, `return (document.querySelector('.rtab.on .rtab-t')?.textContent || '').trim()`)
    check('标签标题是产物标题（不是 about:blank）', tabLabel === 'Demo deck', tabLabel)
    check('panel bounds 跟 DOM 坑位一致', !!panelBounds && Math.abs(panelBounds.width - panelBox.width) <= 2 && Math.abs(panelBounds.height - panelBox.height) <= 2,
      JSON.stringify({ panelBox, panelBounds }))
    // x/y 也要对：只比宽高会放过「视图整体右下偏移」（症状：左边/上边露底、右边/下边压住 footer）。
    check('panel bounds 的 x/y 也跟坑位一致', !!panelBounds && Math.abs(panelBounds.x - panelBox.x) <= 1 && Math.abs(panelBounds.y - panelBox.y) <= 1,
      JSON.stringify({ panelBox, panelBounds }))
    // 视图底边不能越过容器底边（原生视图浮在 DOM 上，越界就是盖住 statusbar）。
    const pane = await evalIn(win.webContents, `const p=document.querySelector('.artifact-surface')?.parentElement; const b=p?.getBoundingClientRect(); return b && {left:b.left, top:b.top, right:b.right, bottom:b.bottom}`)
    check('panel bounds 不越过容器四边', !!panelBounds && !!pane &&
      panelBounds.x >= Math.floor(pane.left) - 1 && panelBounds.y >= Math.floor(pane.top) - 1 &&
      panelBounds.x + panelBounds.width <= Math.ceil(pane.right) + 1 && panelBounds.y + panelBounds.height <= Math.ceil(pane.bottom) + 1,
      JSON.stringify({ pane, panelBounds }))

    // 收起左栏 / 拖动右栏分隔条：面板左边界会移动、宽度会变，原生视图必须跟住
    // （用户 2026-11-27 报：收起左栏 + 把会话区挪窄放大右侧后，产物页没自适应，左边露一条底）。
    const beforeLayout = await boxOf(win, '.artifact-surface')
    const collapsedByClick = await evalIn(win.webContents, `
      const b = [...document.querySelectorAll('button')].find((x) => (x.getAttribute('aria-label') || '').includes('左栏收缩'));
      if (!b) return false;
      b.click();
      return true`)
    if (!collapsedByClick) throw new Error('找不到左栏收起按钮')
    // 左栏收起不改变右栏的左边界（右栏宽度是固定像素、锚在右边），坑位不变也必须仍对齐。
    await sleep(350)
    const collapsed = await boxOf(win, '.artifact-surface')
    const collapsedBounds = artifactViewState(poolId)
    check('收起左栏后视图仍在坑位里', collapsedBounds.ok && collapsedBounds.data.bounds &&
      Math.abs(collapsedBounds.data.bounds.x - collapsed.x) <= 1 && Math.abs(collapsedBounds.data.bounds.y - collapsed.y) <= 1 &&
      Math.abs(collapsedBounds.data.bounds.width - collapsed.width) <= 2 && Math.abs(collapsedBounds.data.bounds.height - collapsed.height) <= 2,
      JSON.stringify({ collapsed, bounds: collapsedBounds.ok ? collapsedBounds.data.bounds : collapsedBounds }))

    // 等首轮逐帧观察窗（700ms）过期再拖：raf 句柄不归零的 bug 只在这个时间点后暴露。
    await sleep(1500)
    const sep = await evalIn(win.webContents, `
      const els = [...document.querySelectorAll('.resize-handle')];
      const el = els[els.length - 1];
      if (!el) return null;
      const r = el.getBoundingClientRect();
      return { x: Math.round(r.left + r.width / 2), y: Math.round(r.top + r.height / 2) }`)
    // 走 CDP 的真实指针序列：react-resizable-panels 只认 pointer capture 的拖动，
    // sendInputEvent 的合成 mouseMove 在它上面只挪 2px。
    {
      const dbg = win.webContents.debugger
      if (!dbg.isAttached()) dbg.attach('1.3')
      await dbg.sendCommand('Input.dispatchMouseEvent', { type: 'mousePressed', x: sep.x, y: sep.y, button: 'left', buttons: 1, clickCount: 1 })
      for (let i = 1; i <= 10; i++) {
        await dbg.sendCommand('Input.dispatchMouseEvent', { type: 'mouseMoved', x: sep.x - 12 * i, y: sep.y, button: 'left', buttons: 1 })
      }
      await dbg.sendCommand('Input.dispatchMouseEvent', { type: 'mouseReleased', x: sep.x - 120, y: sep.y, button: 'left', buttons: 0, clickCount: 1 })
    }
    await sleep(300)
    console.log('[drag] after', JSON.stringify(await boxOf(win, '.artifact-surface')), 'seps', JSON.stringify(await evalIn(win.webContents, `return [...document.querySelectorAll('.resize-handle')].map(e=>{const r=e.getBoundingClientRect();return [Math.round(r.left),Math.round(r.width),Math.round(r.top)]})`)))
    const dragged = await waitFor(async () => {
      const b = await boxOf(win, '.artifact-surface')
      return b && b.x < collapsed.x - 80 ? b : null
    }, { label: '拖动后变宽的坑位', timeout: 3000 })
    let dragAligned = null
    try { dragAligned = await waitAligned('拖动后视图与坑位对齐') } catch { dragAligned = null }
    check('拖动右栏宽度后视图跟住坑位（x/y/宽高）', !!dragAligned,
      JSON.stringify({ dragged, aligned: dragAligned }))

    // 观察窗过期后（打开 3s 之后）再拖：rAF 在后台/被遮挡的窗口里会被暂停，事件也可能
    // 只在指针抬起时提交 —— 用户 2026-11-27 报「产物开着不动一会儿，收起左栏 + 放大右侧
    // 就不自适应了」。常驻 150ms 兜底量必须让这条路径也跟住。
    await sleep(4000)
    const sep2 = await evalIn(win.webContents, `
      const els = [...document.querySelectorAll('.resize-handle')];
      const el = els[els.length - 1];
      const r = el.getBoundingClientRect();
      return { x: Math.round(r.left + r.width / 2), y: Math.round(r.top + r.height / 2) }`)
    const dbg2 = win.webContents.debugger
    if (!dbg2.isAttached()) dbg2.attach('1.3')
    await dbg2.sendCommand('Input.dispatchMouseEvent', { type: 'mousePressed', x: sep2.x, y: sep2.y, button: 'left', buttons: 1, clickCount: 1 })
    for (let i = 1; i <= 10; i++) {
      await dbg2.sendCommand('Input.dispatchMouseEvent', { type: 'mouseMoved', x: sep2.x + 12 * i, y: sep2.y, button: 'left', buttons: 1 })
    }
    await dbg2.sendCommand('Input.dispatchMouseEvent', { type: 'mouseReleased', x: sep2.x + 120, y: sep2.y, button: 'left', buttons: 0, clickCount: 1 })
    const idleDragged = await waitFor(async () => {
      const b = await boxOf(win, '.artifact-surface')
      return b && b.width < dragged.width - 60 ? b : null
    }, { label: '空闲后再拖动变窄的坑位', timeout: 3000 })
    let idleAligned = null
    try { idleAligned = await waitAligned('空闲拖动后视图与坑位对齐') } catch { idleAligned = null }
    check('空闲 >4s 后再拖右栏，视图仍跟住坑位', !!idleAligned,
      JSON.stringify({ idleDragged, aligned: idleAligned }))

    // 标签右键菜单：原生 WebContentsView 恒在 DOM 之上，菜单开着时必须先隐藏视图，
    // 否则菜单会被产物画面盖住（用户 2026-11-27 报「右键标签，弹框内容被遮挡」）。
    await evalIn(win.webContents, `
      const el = document.querySelector('.rtab.on') || document.querySelector('.rtab');
      const r = el.getBoundingClientRect();
      el.dispatchEvent(new MouseEvent('contextmenu', { bubbles: true, cancelable: true, button: 2, buttons: 2, clientX: r.left + r.width / 2, clientY: r.top + r.height / 2 }));
      return true`)
    await waitFor(() => evalIn(win.webContents, `return !!document.querySelector('.ctx-menu')`), { label: 'tab ctx menu' })
    await sleep(260)
    const ctxHidden = artifactViewState(poolId)
    check('标签右键菜单开着时产物视图让位', ctxHidden.ok && ctxHidden.data.visible === false,
      JSON.stringify(ctxHidden.ok ? ctxHidden.data : ctxHidden))
    await evalIn(win.webContents, `window.dispatchEvent(new KeyboardEvent('keydown', { key: 'Escape' })); return true`)
    await waitFor(async () => { const st = artifactViewState(poolId); return st.ok && st.data.visible === true }, { label: 'view back after ctx menu closed' })
    check('关掉菜单后产物视图回来', true)

    let loads = 0
    wc.on('did-start-loading', () => { loads++ })

    await click(win, '[data-act="max"]')
    const maxBox = await waitFor(async () => {
      const b = await boxOf(win, '.artifact-surface')
      return b && b.width > panelBox.width + 80 ? b : null
    }, { label: 'maximized surface' })
    const maxBounds = await waitFor(() => {
      const s = artifactViewState(poolId)
      return s.ok && s.data.bounds && Math.abs(s.data.bounds.width - maxBox.width) <= 2 ? s.data.bounds : null
    }, { label: 'maximized bounds' })
    await sleep(250)
    check('放大后右栏真的变宽', maxBox.width > panelBox.width + 80, `${panelBox.width}→${maxBox.width}`)
    check('放大后原生 bounds 同步（含 x/y：max 会同时移动左边界）', !!maxBounds &&
      Math.abs(maxBounds.width - maxBox.width) <= 2 && Math.abs(maxBounds.x - maxBox.x) <= 1 && Math.abs(maxBounds.y - maxBox.y) <= 1,
      JSON.stringify({ maxBox, maxBounds }))
    check('放大不 reload', loads === 0, `loads=${loads}`)
    check('放大后 URL（ticket）不变', artifactWebContents()?.getURL() === url)

    await click(win, '[data-act="max"]')
    const dockedBox = await boxOf(win, '.artifact-surface')
    const backBox = await waitFor(async () => {
      const b = await boxOf(win, '.artifact-surface')
      return b && Math.abs(b.width - dockedBox.width) <= 2 && b.width < maxBox.width - 80 ? b : null
    }, { label: 'restored surface' })
    const backBounds = artifactViewState(poolId)
    check('还原回 panel 尺寸', !!backBounds.ok && !!backBounds.data.bounds &&
      Math.abs(backBox.width - backBounds.data.bounds.width) <= 2 &&
      Math.abs(backBox.x - backBounds.data.bounds.x) <= 1,
      JSON.stringify({ dockedBox, backBox, bounds: backBounds.ok ? backBounds.data.bounds : backBounds }))
    check('还原也不 reload', loads === 0, `loads=${loads}`)
    check('还原后 URL 不变', artifactWebContents()?.getURL() === url)

    // 刷新渲染层：旧 tabId 全部作废，池里的视图必须先隐藏（用户 2026-11-27 报：
    // 右栏收起着刷新，产物页仍按旧矩形浮在新 UI 上）。restore 会按 artifactId 复用视图。
    const reloaded = new Promise((res) => win.webContents.once('did-finish-load', res))
    await win.webContents.reload()
    await reloaded
    await sleep(350)
    const afterReload = artifactViewState(poolId)
    check('刷新后旧产物视图被隐藏（不浮在新 UI 上）', afterReload.ok && afterReload.data.visible === false,
      JSON.stringify(afterReload.ok ? afterReload.data : afterReload))

    code = fails.length ? 1 : 0
    console.log(fails.length ? `\n❌ ${fails.length} failed` : '\n✅ platform layout e2e passed')
  } catch (e) {
    console.error(`\n❌ e2e 中断：${e?.stack ?? e}`)
    try {
      const w = await ctx.ready
      const d = await evalIn(w.webContents, `return ({ text:(document.body?.innerText||'').slice(0,900), surface:!!document.querySelector('.artifact-surface'), cards:document.querySelectorAll('.library-card').length, tabs:[...document.querySelectorAll('.rtab')].map(x=>x.innerText) })`)
      const urls = require('electron').webContents.getAllWebContents().map((x) => x.getURL())
      const bar = await evalIn(w.webContents, `const b=document.querySelector('[data-act="max"]'); const r=b?.getBoundingClientRect(); return { cls:document.querySelector('.right')?.className, max:document.querySelector('.right')?.dataset.maximized, btn:r&&{x:r.left,y:r.top,w:r.width,h:r.height}, surface:(()=>{const s=document.querySelector('.artifact-surface')?.getBoundingClientRect();return s&&{x:s.left,y:s.top,w:s.width,h:s.height}})() }`)
      console.error('[debug]', JSON.stringify({ ...d, urls, bar }, null, 2))
    } catch (x) { console.error('[debug failed]', x?.message ?? x) }
  } finally {
    finish(ctx.server, code)
  }
})
