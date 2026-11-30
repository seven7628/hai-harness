#!/usr/bin/env electron
// P0 Agent host.open e2e：bridge 的 platform_event{type:open} → renderer 建标签 → platform.adopt
// → 独立池加载 daemon 已签好的 ticket（不再 view.open，也不碰 embed 池）。
const { app: electronApp } = require('electron')
const path = require('node:path')
const { makeChecks, waitFor, evalIn, boot, finish, artifactWebContents, click } = require('./_platform_e2e_harness.cjs')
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

    // 产物页「Ask HAI」：Shell 发 open_session → bridge 补 session/workspace → ipc 转给渲染层。
    // 这条曾经落在 forwardPlatformBridgeEvent 的 switch default 上被**静默丢弃** —— 用户点了
    // 按钮什么都没有（2026-12 报障，所有产物类型通用）。
    // 现在渲染层收到后只弹「用哪个会话聊」，**绝不自动切会话**（用户第二次报障：
    // 「我本来在 Session1，被强行跳到产物绑定的 session」）。
    forwardPlatformBridgeEvent({
      type: 'session',
      viewId: 'dlv_host_1',
      action: 'open',
      session: 's_owner_x',
      workspace: '/tmp/not-registered-ws',
      harness: 'HAI',
      artifactId: 'art_hostdeck01',
    })
    const choices = await waitFor(
      () => evalIn(win.webContents, `return [...document.querySelectorAll('.ask-target [data-choice]')].map((x) => x.getAttribute('data-choice'))`),
      { label: 'Ask HAI 的会话选择器' },
    )
    check('Ask HAI 弹出选择器（不再静默丢弃）', ['current', 'new-project', 'owner', 'artifact'].every((k) => choices.includes(k)), JSON.stringify(choices))
    // 产物专属会话是唯一绑定：不许"基于产物再新建一个"。
    check('没有「基于产物新建」这个口子', !choices.includes('new-artifact') && !choices.includes('artifact-new'), JSON.stringify(choices))
    check('选择器挂在模态层上（原生视图让得开）', (await evalIn(win.webContents, `return !!document.querySelector('.editor-confirm-backdrop .ask-target')`)) === true)
    // 取消 = 什么都不做（不切会话、不建会话）。
    await click(win, '.ask-target .editor-btn')
    await waitFor(() => evalIn(win.webContents, `return !document.querySelector('.ask-target')`), { label: '选择器关闭' })
    check('取消后标签与会话不变', (await evalIn(win.webContents, `return document.querySelectorAll('.rtab[data-artifact-id]').length`)) === 1)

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
