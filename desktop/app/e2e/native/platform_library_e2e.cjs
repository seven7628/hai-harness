#!/usr/bin/env electron
// P0 原生产物页 e2e：3 条记录 → 卡片字段（版本/入口/封面）、搜索、类型过滤、丢失文件夹。
const { app: electronApp } = require('electron')
const fs = require('node:fs')
const path = require('node:path')
const { makeChecks, waitFor, evalIn, click, setControl, boot, finish } = require('./_platform_e2e_harness.cjs')

const { fails, check } = makeChecks()
const ONE_PX_PNG = Buffer.from(
  'iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAQAAAC1HAwCAAAAC0lEQVR42mP8/x8AAusB9Y9Zl1sAAAAASUVORK5CYII=',
  'base64',
)

function writeRecord(home, { id, title, type, version, detectFile, missing = false, project = null }) {
  const root = path.join(home, 'roots', id)
  const proj = project || path.join(home, 'work', id)
  fs.mkdirSync(path.join(root, 'history'), { recursive: true })
  fs.mkdirSync(proj, { recursive: true })
  fs.writeFileSync(path.join(root, '.artifact.json'), JSON.stringify({ type, id, release: '0.17.0' }))
  if (detectFile) {
    const f = path.join(root, detectFile)
    fs.mkdirSync(path.dirname(f), { recursive: true })
    fs.writeFileSync(f, JSON.stringify({ title }))
  }
  fs.writeFileSync(path.join(root, 'history', 'index.json'), JSON.stringify({ format: 1, next: version + 1, base: {}, versions: [], notices: [] }))
  fs.mkdirSync(path.join(home, 'artifacts'), { recursive: true })
  fs.mkdirSync(path.join(home, 'thumbnails'), { recursive: true })
  const now = new Date().toISOString()
  fs.writeFileSync(path.join(home, 'artifacts', `${id}.json`), JSON.stringify({
    id, root, type, title, project: proj, createdAt: now, updatedAt: now, contentAt: now, owner: null,
  }))
  fs.writeFileSync(path.join(home, 'thumbnails', `${id}.jpg`), ONE_PX_PNG)
  if (missing) fs.rmSync(root, { recursive: true, force: true })
}

function seed(home) {
  writeRecord(home, { id: 'art_alphadeck01', title: 'Alpha deck', type: 'slides', version: 7, detectFile: 'project/deck.json' })
  writeRecord(home, { id: 'art_betapage01', title: 'Beta page', type: 'page', version: 3, detectFile: 'index.html' })
  writeRecord(home, { id: 'art_gonedocs01', title: 'Gone docs', type: 'docs', version: 2, detectFile: 'doc/doc.json', missing: true })
}

const cardTexts = (win) => evalIn(win.webContents, `return [...document.querySelectorAll('.library-card')].map((x)=>x.innerText)`)

const ctx = boot({ title: 'library', seed })

electronApp.whenReady().then(async () => {
  let code = 1
  try {
    await ctx.listening
    const win = await ctx.ready

    const picked = await evalIn(win.webContents, `const b=[...document.querySelectorAll('button')].find((x)=>(x.textContent||'').includes('选择工作区')); if(!b) return false; b.click(); return true`)
    check('选择工作区按钮', picked === true)

    // ⌘⇧A 打开 Open Artifact（默认落产物库，不空白）：键盘入口必须是真按键，不是直接调 store。
    win.focus()
    win.webContents.focus()
    win.webContents.sendInputEvent({ type: 'keyDown', keyCode: 'A', modifiers: ['meta', 'shift'] })
    win.webContents.sendInputEvent({ type: 'keyUp', keyCode: 'A', modifiers: ['meta', 'shift'] })
    await waitFor(() => evalIn(win.webContents, `return !!document.querySelector('.library-page')`), { label: '⌘⇧A 打开产物库' })
    check('⌘⇧A 落在产物库而非空白页', await evalIn(win.webContents, `return document.querySelector('.library-page__title')?.textContent === '产物'`))
    await click(win, '.library-page__back')
    await waitFor(() => evalIn(win.webContents, `return !document.querySelector('.library-page')`), { label: '关闭产物库' })
    await waitFor(() => evalIn(win.webContents, `return !!document.querySelector('button[aria-label="产物"]')`), { label: '左栏产物入口' })
    await click(win, 'button[aria-label="产物"]')
    await waitFor(() => evalIn(win.webContents, `return document.querySelectorAll('.library-card').length === 3`), { label: '3 张卡片' })

    const texts = await cardTexts(win)
    const alpha = texts.find((x) => x.includes('Alpha deck')) || ''
    const beta = texts.find((x) => x.includes('Beta page')) || ''
    const gone = texts.find((x) => x.includes('Gone docs')) || ''
    check('slides 卡片显示 v7', alpha.includes('v7'), alpha)
    check('slides 入口来自 marker.detect', alpha.includes('project/deck.json'), alpha)
    check('page 入口是 index.html', beta.includes('index.html'), beta)
    check('丢失文件夹卡片带标记', await evalIn(win.webContents, `return document.querySelectorAll('.library-card--missing').length === 1`))
    check('丢失文件夹文案', gone.includes('文件夹丢失'), gone)
    check('封面走 hai-thumb / 本地文件', await evalIn(win.webContents, `const i=document.querySelector('.library-card__cover img'); return !!i && /^hai-thumb:/.test(i.getAttribute('src')||'')`))

    // 搜索：标题/项目/类型任一命中，计数跟着过滤结果走。
    await setControl(win, 'input[aria-label="搜索产物"]', 'Beta')
    await waitFor(() => evalIn(win.webContents, `return document.querySelectorAll('.library-card').length === 1`), { label: '搜索过滤' })
    check('搜索过滤到 Beta', (await cardTexts(win))[0]?.includes('Beta page'))
    check('计数同步', (await evalIn(win.webContents, `return document.querySelector('.library-toolbar__count')?.textContent || ''`)).includes('1 个'))
    await setControl(win, 'input[aria-label="搜索产物"]', '')
    await waitFor(() => evalIn(win.webContents, `return document.querySelectorAll('.library-card').length === 3`), { label: '清空搜索' })

    // 类型过滤：slides 只有 Alpha；Gone 是 docs（入口 doc/doc.json）。
    await setControl(win, 'select[aria-label="按类型筛选"]', 'slides', 'select')
    await waitFor(() => evalIn(win.webContents, `return document.querySelectorAll('.library-card').length === 1`), { label: '类型过滤' })
    check('类型过滤只剩 slides', (await cardTexts(win))[0]?.includes('Alpha deck'))
    await setControl(win, 'select[aria-label="按类型筛选"]', '', 'select')
    await waitFor(() => evalIn(win.webContents, `return document.querySelectorAll('.library-card').length === 3`), { label: '清空类型' })

    // 丢失文件夹不可打开：给 toast，不产生产物标签/视图。
    await click(win, '.library-card--missing')
    await waitFor(() => evalIn(win.webContents, `return !!document.querySelector('.toast-msg')`), { label: '丢失文件夹 toast' })
    check('丢失文件夹提示', (await evalIn(win.webContents, `return document.querySelector('.toast-msg')?.textContent || ''`)).includes('文件夹已丢失'))
    check('不打开丢失产物', await evalIn(win.webContents, `return !document.querySelector('.artifact-surface')`))

    code = fails.length ? 1 : 0
    console.log(fails.length ? `\n❌ ${fails.length} failed` : '\n✅ platform library e2e passed')
  } catch (e) {
    console.error(`\n❌ e2e 中断：${e?.stack ?? e}`)
    if (ctx) {
      try {
        const d = await evalIn(ctx.win.webContents, `return ({ text:(document.body?.innerText||'').slice(0,1200), cards:document.querySelectorAll('.library-card').length })`)
        console.error('[debug]', JSON.stringify(d, null, 2))
      } catch (x) { console.error('[debug failed]', x?.message ?? x) }
    }
  } finally {
    finish(ctx.server, code)
  }
})
