#!/usr/bin/env electron
// P0 Agent host.open e2e：bridge 的 platform_event{type:open} → renderer 建标签 → platform.adopt
// → 独立池加载 daemon 已签好的 ticket（不再 view.open，也不碰 embed 池）。
const { app: electronApp } = require('electron')
const path = require('node:path')
const { makeChecks, waitFor, evalIn, boot, finish, artifactWebContents } = require('./_platform_e2e_harness.cjs')
const { seedOpenArtifact } = require('./_seed_open_artifact.cjs')

const { fails, check } = makeChecks()
const IPC = path.join(__dirname, '..', '..', 'dist-electron', 'platform', 'ipc.js')

const ctx = boot({ title: 'host-open', seed: (home) => seedOpenArtifact(home, { id: 'art_demodeck01', next: 8 }) })

electronApp.whenReady().then(async () => {
  let code = 1
  try {
    await ctx.listening
    const win = await ctx.ready
    const picked = await evalIn(win.webContents, `const b=[...document.querySelectorAll('button')].find((x)=>(x.textContent||'').includes('选择工作区')); if(!b) return false; b.click(); return true`)
    check('选择工作区', picked === true)
    await waitFor(() => evalIn(win.webContents, `return !!document.querySelector('.right')`), { label: '右栏挂载' })
    const shellUrl = `http://127.0.0.1:${process.env.FAKE_PLATFORM_PORT}/a/art_hostdeck01?oa_view=host`
    const { forwardPlatformBridgeEvent } = require(IPC)
    check('IPC 暴露 bridge 事件转译', typeof forwardPlatformBridgeEvent === 'function')

    // Agent 的 host.open 已经拿到 view ticket；bridge 只发事件，不经过 platform:open。
    forwardPlatformBridgeEvent({
      type: 'open',
      artifactId: 'art_hostdeck01',
      viewId: 'dlv_host_1',
      embedUrl: shellUrl,
      title: 'Host deck',
      session: 's_host',
    })

    const wc = await waitFor(() => artifactWebContents('art_hostdeck01'), { label: 'host.open 的 WebContentsView' })
    check('采用 daemon 的 ticket（不是新 view.open）', wc.getURL() === shellUrl, wc.getURL())
    await waitFor(() => evalIn(win.webContents, `return !!document.querySelector('.rtab[data-artifact-id="art_hostdeck01"]')`), { label: '产物标签' })
    check('标签标题来自事件', (await evalIn(win.webContents, `return document.querySelector('.rtab[data-artifact-id="art_hostdeck01"] .rtab-t')?.textContent || ''`)) === 'Host deck')
    const shell = await waitFor(() => evalIn(wc, `return document.querySelector('#oa-shell')?.textContent || ''`), { label: 'shell page' })
    check('adopt 后 Shell 渲染', shell === 'OA fake shell', shell)

    // 再发一次 activate：同一产物只应有一个标签，且不新建 view。
    const tabCount = await evalIn(win.webContents, `return document.querySelectorAll('.rtab[data-artifact-id]').length`)
    forwardPlatformBridgeEvent({ type: 'activate', artifactId: 'art_hostdeck01', viewId: 'dlv_host_1' })
    await new Promise((r) => setTimeout(r, 1400))
    const after = await evalIn(win.webContents, `return [...document.querySelectorAll('.rtab[data-artifact-id]')].map(x=>x.innerText)`)
    check('activate 不新建标签', after.length === tabCount, JSON.stringify({ tabCount, after }))
    check('activate 不新建 view', require('electron').webContents.getAllWebContents().filter((x) => /oa_view=host/.test(x.getURL())).length === 1)

    code = fails.length ? 1 : 0
    console.log(fails.length ? `\n❌ ${fails.length} failed` : '\n✅ platform host.open e2e passed')
  } catch (e) {
    console.error(`\n❌ e2e 中断：${e?.stack ?? e}`)
    try {
      const w = await ctx.ready
      const d = await evalIn(w.webContents, `return ({ text:(document.body?.innerText||'').slice(0,1200), tabbars:document.querySelectorAll('.rtab[data-artifact-id]').length })`)
      console.error('[debug]', JSON.stringify(d, null, 2))
    } catch (x) { console.error('[debug failed]', x?.message ?? x) }
  } finally {
    finish(ctx.server, code)
  }
})
