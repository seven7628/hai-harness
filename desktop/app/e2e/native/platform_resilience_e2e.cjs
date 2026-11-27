#!/usr/bin/env electron
// P0 韧性 e2e：视图崩溃 → 错误态 → 重试换新池身份；未保存 → 关闭确认；放弃后视图真的拆掉。
const { app: electronApp } = require('electron')
const path = require('node:path')
const { makeChecks, waitFor, evalIn, click, boot, finish, artifactWebContents } = require('./_platform_e2e_harness.cjs')
const { seedOpenArtifact } = require('./_seed_open_artifact.cjs')

const { fails, check } = makeChecks()
const VIEW_STATE = path.join(__dirname, '..', '..', 'dist-electron', 'platform', 'artifact-view.js')

const ctx = boot({ title: 'resilience', seed: (home) => seedOpenArtifact(home, { id: 'art_demodeck01', title: 'Demo deck', next: 8 }) })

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

    const oldWc = await waitFor(artifactWebContents, { label: 'artifact WebContentsView' })
    const oldPool = await waitFor(() => evalIn(win.webContents, `return document.querySelector('.artifact-surface')?.dataset.viewId || ''`), { label: 'viewId' })
    const shellOk = await waitFor(() => evalIn(oldWc, `return document.querySelector('#oa-shell')?.textContent || ''`), { label: 'shell page' })
    check('产物 Shell 先正常渲染', shellOk === 'OA fake shell', shellOk)

    // 崩溃：main 的 render-process-gone → renderer 收到 platform:event crashed。
    oldWc.forcefullyCrashRenderer()
    await waitFor(() => evalIn(win.webContents, `return !!document.querySelector('.artifact-status')`), { label: '崩溃错误态' })
    check('崩溃显示错误态', (await evalIn(win.webContents, `return document.querySelector('.artifact-status')?.innerText || ''`)).includes('产物打不开'))

    await click(win, '.artifact-status__actions button')
    const newWc = await waitFor(() => {
      const wc = artifactWebContents()
      return wc && wc.id !== oldWc.id ? wc : null
    }, { label: 'retry 后的新 WebContentsView', timeout: 15000 })
    const newPool = await waitFor(async () => {
      const id = await evalIn(win.webContents, `return document.querySelector('.artifact-surface')?.dataset.viewId || ''`)
      return id && id !== oldPool ? id : null
    }, { label: 'retry 后的新池身份' })
    const newShell = await waitFor(() => evalIn(newWc, `return document.querySelector('#oa-shell')?.textContent || ''`), { label: 'retry shell' })
    check('重试换了一个池身份', newPool !== oldPool, `${oldPool}→${newPool}`)
    check('重试后 Shell 重新渲染', newShell === 'OA fake shell', newShell)

    // 未保存：直接改 main 的视图状态（真实链路里由 shell.event saved 写入）。
    const { setArtifactSaved } = require(VIEW_STATE)
    setArtifactSaved(newPool, 'unsaved', true)

    await click(win, '.artifact-tabbar__actions button[title="关闭"]')
    await waitFor(() => evalIn(win.webContents, `return !!document.querySelector('.editor-confirm')`), { label: '未保存确认框' })
    const confirmText = await evalIn(win.webContents, `return document.querySelector('.editor-confirm')?.innerText || ''`)
    check('确认框说明会丢编辑', confirmText.includes('未保存') && confirmText.includes('放弃修改'))
    check('确认前视图还活着', !!artifactWebContents() && !artifactWebContents().isDestroyed())

    // 取消：标签与视图都留着。
    await click(win, '.editor-confirm-acts .editor-btn:first-child')
    await waitFor(() => evalIn(win.webContents, `return !document.querySelector('.editor-confirm')`), { label: '取消确认' })
    check('取消后标签仍在', await evalIn(win.webContents, `return !!document.querySelector('.artifact-surface')`))
    check('取消后视图仍在', !!artifactWebContents() && !artifactWebContents().isDestroyed())

    // 再关一次 → 放弃修改 → 视图拆掉、标签消失。
    await click(win, '.artifact-tabbar__actions button[title="关闭"]')
    await waitFor(() => evalIn(win.webContents, `return !!document.querySelector('.editor-confirm')`), { label: '二次确认框' })
    await click(win, '.editor-confirm-acts .editor-btn.danger')
    await waitFor(() => evalIn(win.webContents, `return !document.querySelector('.artifact-surface')`), { label: '标签关闭' })
    await waitFor(() => !artifactWebContents(), { label: '视图销毁', timeout: 8000 })
    check('放弃后 WebContentsView 已销毁', !artifactWebContents())

    code = fails.length ? 1 : 0
    console.log(fails.length ? `\n❌ ${fails.length} failed` : '\n✅ platform resilience e2e passed')
  } catch (e) {
    console.error(`\n❌ e2e 中断：${e?.stack ?? e}`)
    if (ctx) {
      try {
        const d = await evalIn(ctx.win.webContents, `return ({ text:(document.body?.innerText||'').slice(0,1500), surface:!!document.querySelector('.artifact-surface'), status:!!document.querySelector('.artifact-status'), confirm:!!document.querySelector('.editor-confirm') })`)
        console.error('[debug]', JSON.stringify(d, null, 2))
      } catch (x) { console.error('[debug failed]', x?.message ?? x) }
    }
  } finally {
    finish(ctx.server, code)
  }
})
