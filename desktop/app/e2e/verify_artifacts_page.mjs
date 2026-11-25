#!/usr/bin/env node
// Artifacts 管理页回归（C6，§14.15）—— 产物管理页的端到端验收。
//
// 为什么这页值得一条 e2e：它把**四个用户面**串在一根线上（§3.1）——左栏入口 → 管理页网格 →
// 卡片动作 → 详情抽屉。任何一处把「同一个 ArtifactID」换成路径、把局部更新换成整页重拉、
// 或者让写动作在只读工作区仍然可点，用户看到的就是「点了没反应 / 改了又变回去 / 删了一个
// 另一个也没了」这类只有在真页面上才暴露的故障。
//
// 本脚本锁住的行为（每条都对应一个「实现错了就会静默退化」的点）：
//   ① 左栏「产物」入口可见，且排在「技能」**之前**（§27-16：左栏底部第一项）
//   ② 点入口 → 管理页出现、主对话让位（.app-root.in-artifacts .main 隐藏）
//   ③ 卡片数 = mock 预置数（3），每张卡有 type/vN 徽标与入口路径
//   ④ 封面 <img> 真的画出了像素（首像素带色彩，不是背景色）—— 不是「有个 img 标签」
//   ⑤ `/` 聚焦搜索，输入后列表被过滤（不是本地隐藏：走的是 store.refreshArtifacts）
//   ⑥ 重命名后**重新拉列表仍是新标题**（写动作落到了数据源，不是只改了内存里的标题）
//   ⑦ 删除后卡片消失，重新拉列表也不再回来
//   ⑧ 只读态：细条出现 + 重命名/删除禁用，但导出仍可点且真的成功（导出不写版本库）
//
// 用法：cd desktop/app && npm run e2e:artifacts-page
// 退出码：全通过 0；断言失败 1；前置不满足（探针服务起不来）2；缺浏览器/环境 → 打印
//         E2E-SKIPPED 并以 0 退出（这不是通过，是**跳过**，链上看得见）。
import { chromium } from 'playwright'
import { spawn } from 'child_process'
import path from 'path'
import { fileURLToPath } from 'url'
import fs from 'fs'
import { exitCodeOf, isPrecondition, waitProbePage, freePort } from './_serve.mjs'

const __dirname = path.dirname(fileURLToPath(import.meta.url))
const APP = path.resolve(__dirname, '..')

let pass = 0
const ok = (m) => {
  pass++
  console.log(`  ✅ ${m}`)
}
const assert = (cond, m) => {
  if (!cond) throw new Error(`断言失败: ${m}`)
  ok(m)
}

const PROBE_MARKER = '<title>artifacts page probe</title>'
const PROBE_DIR = path.join(__dirname, '_artpage_run')
fs.rmSync(PROBE_DIR, { recursive: true, force: true })
fs.mkdirSync(PROBE_DIR, { recursive: true })
fs.writeFileSync(
  path.join(PROBE_DIR, 'index.html'),
  '<!doctype html><html lang="zh" data-theme="ink"><head><meta charset="utf-8"><title>artifacts page probe</title></head>'
    + '<body><div id="root"></div><script type="module" src="./main.tsx"></script></body></html>',
)
// 探针 = 真 LeftPanel + 真 ArtifactsPage（不是截图版的假壳）：左栏入口必须走真实点击，
// 页面必须走真实的 store → transport（mock）→ 组件三层，否则验的是探针自己写的 DOM。
fs.writeFileSync(
  path.join(PROBE_DIR, 'main.tsx'),
  `
import { createRoot } from 'react-dom/client'
import LeftPanel from '../../src/components/LeftPanel'
import ArtifactsPage from '../../src/components/ArtifactsPage'
import { useAppStore } from '../../src/store/useAppStore'
import '../../src/index.css'

const WS = '/mock/workspace'
useAppStore.setState({ workspace: WS })
;(window as unknown as { __store: unknown }).__store = useAppStore
// 复刻真实启动路径：不调 start() 就建不起 transport，页面的 refreshArtifacts 会永远 loading。
void useAppStore.getState().start(WS)

// App shell 的最小复刻：只有 app-root + in-artifacts 门（真 App.tsx 里由 {inArtifacts && ...}
// 条件挂载 + CSS 隐藏 .main）。少了这个门，验不出「进管理页后主对话让位」这条。
function Shell() {
  const inArtifacts = useAppStore((s) => s.inArtifacts)
  return (
    <div className={\`app-root\${inArtifacts ? ' in-artifacts' : ''}\`}>
      {/* 不写内联 display：.main 的 flex 来自 index.css，内联会盖掉 .in-artifacts .main 的隐藏规则 */}
      <main className="main">
        <LeftPanel />
        <div style={{ flex: 1, padding: 16, color: 'var(--text-2)' }} data-probe-main>主对话占位</div>
      </main>
      {inArtifacts && <ArtifactsPage />}
    </div>
  )
}

createRoot(document.getElementById('root')!).render(<Shell />)
`,
)
fs.writeFileSync(
  path.join(PROBE_DIR, 'vite.config.mts'),
  `
import { defineConfig } from 'vite'
import react from '@vitejs/plugin-react'
import path from 'path'
const APP = path.resolve(__dirname, '../..')
export default defineConfig({ root: APP, plugins: [react()], server: { fs: { allow: [APP] } } })
`,
)

// 预置数据 = src/transport/mock.ts 的 mockArtifactRecords（3 条）。这条断言的意义是
// 「卡片数与数据源一致」—— 多一条少一条都说明渲染层在自作主张地增删。
const SEEDED = 3

const cleanup = () => {
  try {
    server?.kill('SIGTERM')
  } catch {
    /* 已退出 */
  }
  try {
    fs.rmSync(PROBE_DIR, { recursive: true, force: true })
  } catch {
    /* 忽略 */
  }
}

let server = null

async function main() {
  const port = await freePort()
  const url = `http://localhost:${port}/e2e/_artpage_run/index.html`
  server = spawn(
    'node',
    [path.join(APP, 'node_modules', 'vite', 'bin', 'vite.js'), '--port', String(port), '--strictPort', '--config', path.join(PROBE_DIR, 'vite.config.mts')],
    { cwd: APP, stdio: 'pipe' },
  )
  server.stderr.on('data', (d) => {
    const s = String(d)
    if (!/ready in|Local:/.test(s)) process.stderr.write(s)
  })
  await waitProbePage(url, { marker: PROBE_MARKER, probe: 'e2e:artifacts-page', child: server })

  // —— 浏览器：优先 playwright 自带 chromium；本机没下载时退回系统 Chrome/Edge（channel）。
  // 两条都不行 → 打印 E2E-SKIPPED 并以 0 退出：这不是通过，是**跳过**，链上看得见。
  let browser
  try {
    browser = await chromium.launch({ headless: true })
  } catch {
    let lastErr = ''
    for (const channel of ['chrome', 'msedge']) {
      try {
        browser = await chromium.launch({ headless: true, channel })
        break
      } catch (e) {
        lastErr = e instanceof Error ? e.message.split('\n')[0] : String(e)
      }
    }
    if (!browser) {
      console.log(`E2E-SKIPPED 缺浏览器环境：${lastErr}`)
      console.log('（安装 playwright chromium：npx playwright install chromium；或安装本机 Google Chrome）')
      cleanup()
      process.exit(0)
    }
  }

  const page = await browser.newPage({ viewport: { width: 1280, height: 900 } })
  const errs = []
  page.on('pageerror', (e) => errs.push(String(e)))
  await page.goto(url, { waitUntil: 'domcontentloaded' })
  await page.waitForFunction(() => !!window.__store, null, { timeout: 30_000 })

  // ── ① 左栏入口：可见，且排在「技能」之前 ──
  const navLabels = await page.evaluate(() =>
    [...document.querySelectorAll('.left-bottom .nav-item')].map((b) => (b.textContent ?? '').trim()),
  )
  const artIdx = navLabels.indexOf('产物')
  const skillIdx = navLabels.indexOf('技能')
  assert(artIdx >= 0, `左栏底部有「产物」入口（实得 ${JSON.stringify(navLabels)}）`)
  assert(skillIdx < 0 || artIdx < skillIdx, `「产物」排在「技能」之前（产物 @${artIdx}，技能 @${skillIdx}）`)

  // ── ② 进入页面 ──
  await page.locator('.left-bottom .nav-item', { hasText: '产物' }).first().click()
  await page.waitForSelector('.artifacts-page', { timeout: 10_000 })
  assert((await page.locator('.artifacts-page').count()) === 1, '进入管理页：.artifacts-page 挂载')
  const mainHidden = await page.evaluate(() => {
    const el = document.querySelector('.main')
    return !el || getComputedStyle(el).display === 'none'
  })
  assert(mainHidden, '管理页全屏：主对话让位（.main 隐藏）')

  // ── ③ 卡片数 = 预置数，卡片有徽标与入口 ──
  await page.waitForFunction((n) => document.querySelectorAll('.art-card:not(.art-skel)').length === n, SEEDED, { timeout: 10_000 })
  const cards = await page.evaluate(() =>
    [...document.querySelectorAll('.art-card:not(.art-skel)')].map((c) => ({
      id: c.getAttribute('data-artifact-id'),
      title: c.querySelector('.art-card-title')?.textContent?.trim() ?? '',
      entry: c.querySelector('.art-card-entry')?.textContent?.trim() ?? '',
      badges: [...c.querySelectorAll('.art-badge')].map((b) => (b.textContent ?? '').trim()),
      meta: c.querySelector('.art-card-meta')?.textContent?.trim() ?? '',
    })),
  )
  assert(cards.length === SEEDED, `卡片数 = 预置数 ${SEEDED}（实得 ${cards.length}）`)
  assert(cards.every((c) => c.id && c.title), '每张卡都有 data-artifact-id 与标题（同一 ArtifactID 的落点）')
  assert(cards.every((c) => c.badges.some((b) => /^v\d+$/.test(b))), `每张卡都有 vN 版本徽标（${JSON.stringify(cards.map((c) => c.badges))}）`)
  assert(cards.every((c) => c.entry.length > 0), '每张卡都显示入口路径')

  // ── ④ 封面真的画出了像素 ──
  await page.waitForFunction(() => !!document.querySelector('.art-card img'), null, { timeout: 15_000 })
  const pixel = await page.evaluate(async () => {
    const img = document.querySelector('.art-card img')
    if (!(img instanceof HTMLImageElement)) return null
    if (!img.complete) await new Promise((r) => img.addEventListener('load', r, { once: true }))
    const c = document.createElement('canvas')
    c.width = 1
    c.height = 1
    const ctx = c.getContext('2d')
    if (!ctx) return null
    // 取左上角（object-position: top 下 = 页头区域）——这一格在有内容的截图里一定不着色于
    // 卡片底色，能区分「真图」与「一张空白底」。
    ctx.drawImage(img, 0, 0, 1, 1)
    const [r, g, b, a] = ctx.getImageData(0, 0, 1, 1).data
    return { r, g, b, a, src: img.src.slice(0, 24) }
  })
  assert(!!pixel && pixel.a > 0, `封面 <img> 有像素（${JSON.stringify(pixel)}）`)
  const spread = Math.max(pixel.r, pixel.g, pixel.b) - Math.min(pixel.r, pixel.g, pixel.b)
  assert(spread > 16, `封面首像素不是背景色（通道差 ${spread}，rgb=${pixel.r},${pixel.g},${pixel.b}）`)

  // ── ⑤ `/` 聚焦搜索 → 过滤 ──
  await page.locator('.artifacts-page').click({ position: { x: 8, y: 60 } })
  await page.keyboard.press('/')
  const focused = await page.evaluate(() => document.activeElement?.getAttribute('type') === 'search')
  assert(focused, '`/` 把焦点送进搜索框')
  await page.locator('.ap-search input').fill('定价')
  await page.waitForFunction(() => document.querySelectorAll('.art-card:not(.art-skel)').length === 1, null, { timeout: 10_000 })
  const filtered = await page.locator('.art-card-title').allTextContents()
  assert(filtered.length === 1 && filtered[0].includes('定价'), `搜索过滤到 1 条（实得 ${JSON.stringify(filtered)}）`)
  await page.locator('.ap-search input').fill('')
  await page.waitForFunction((n) => document.querySelectorAll('.art-card:not(.art-skel)').length === n, SEEDED, { timeout: 10_000 })
  ok(`清空搜索后回到 ${SEEDED} 条`)

  // ── ⑥ 重命名 → 重新拉列表仍是新标题 ──
  const first = page.locator('.art-card:not(.art-skel)').first()
  await first.hover()
  await first.locator('.art-act.icon').click()
  await page.locator('.art-menu button', { hasText: '重命名' }).click()
  const input = page.locator('.art-rename')
  await input.waitFor({ timeout: 5_000 })
  await input.fill('打砖块 v2')
  await input.press('Enter')
  await page.waitForFunction(() => document.querySelector('.art-card-title')?.textContent?.trim() === '打砖块 v2', null, { timeout: 10_000 })
  ok('重命名后就地更新标题（不重拉整页）')
  // 「刷新」= 重新拉列表（mock 的版本库在内存里；这不是 page.reload —— 重载会重置 mock）
  await page.locator('.ap-icon-btn').first().click()
  await page.waitForFunction(() => document.querySelector('.art-card-title')?.textContent?.trim() === '打砖块 v2', null, { timeout: 10_000 })
  assert(true, '重新拉列表后仍是新标题（写动作落到了数据源）')

  // ── ⑥b 导出（§16）：三种格式各一项，点了有明确落点 ──
  await first.hover()
  await first.locator('.art-act.icon').click()
  const exportItems = page.locator('.art-menu button', { hasText: '导出' })
  assert((await exportItems.count()) === 3, '卡片菜单有 3 个导出项（HTML / Markdown / ZIP）')
  await page.evaluate(() => { globalThis.__store.setState({ toast: null }) })
  await page.locator('.art-menu button', { hasText: '导出 HTML' }).click()
  // 落点是全局库的 `exports/`（Phase 2）：这里只认 `exports/` 这一段 —— 具体前缀由
  // 主进程的全局根决定，前端不该把 `<ws>/.artifacts` 这样的旧前缀写进断言。
  await page.waitForFunction(() => /exports\//.test(String(globalThis.__store.getState().toast?.msg ?? '')), null, { timeout: 10_000 })
  const exportToast = await page.evaluate(() => String(globalThis.__store.getState().toast?.msg ?? ''))
  assert(/exports\//.test(exportToast), `导出成功要给出落点（实际 "${exportToast}"）`)
  // 这里不断言"不含 .artifacts/"：本探针的 mock 是 src/transport/mock.ts（生产侧 fixture），
  // 旧前缀在 Phase 2 分支里一起改；测试只认 exports/ 这一段落点。

  // ── ⑥c 详情抽屉 + 自检运行时报错（§15 采集端）──
  await first.hover()
  await first.locator('.art-act.icon').click()
  await page.locator('.art-menu button', { hasText: '详情' }).click()
  await page.waitForSelector('.ap-drawer', { timeout: 10_000 })
  await page.waitForSelector('.ap-drawer-sec', { timeout: 10_000 })
  const drawerSecs = await page.locator('.ap-drawer-sec h3').allTextContents()
  assert(drawerSecs.some((x) => x.includes('自检')), `抽屉有"自检"区块（实际：${drawerSecs.join(' / ')}）`)
  const errsCount = await page.locator('.ap-runtime-error').count()
  assert(errsCount === 2, `自检报错逐条列出（mock 第一张卡给了 2 条，实际 ${errsCount}）`)
  assert((await page.locator('.ap-runtime-msg').first().textContent() ?? '').includes('ReferenceError'),
    '报错条目要显示消息正文（不是只有一个图标）')
  // 关掉抽屉（Escape）—— 后面的删除流程需要干净的菜单态
  await page.keyboard.press('Escape')

  // ── ⑦ 删除 → 卡片消失，重拉也不回来 ──
  const before = await page.locator('.art-card:not(.art-skel)').count()
  await first.hover()
  await first.locator('.art-act.icon').click()
  await page.locator('.art-menu button', { hasText: '删除' }).click()
  const modal = page.locator('.modal-hint.open')
  await modal.waitFor({ timeout: 5_000 })
  const modalText = (await modal.textContent()) ?? ''
  assert(/只删版本记录，不删源码/.test(modalText), '删除确认文案含「只删版本记录，不删源码」')
  assert((await modal.locator('.ap-check input').count()) === 1, '确认弹窗有「同时删除源码」勾选项')
  await modal.locator('.btn.primary').click()
  await page.waitForFunction((n) => document.querySelectorAll('.art-card:not(.art-skel)').length === n, before - 1, { timeout: 10_000 })
  ok(`删除后卡片数 ${before} → ${before - 1}`)
  await page.locator('.ap-icon-btn').first().click()
  await page.waitForTimeout(400)
  const after = await page.locator('.art-card:not(.art-skel)').count()
  assert(after === before - 1, `重新拉列表后仍是 ${before - 1} 条（实得 ${after}）`)

  // ── ⑧ 只读态：细条出现 + 写动作菜单项 disabled ──
  await page.evaluate(() => {
    globalThis.__haiArtifactsReadonly = true
  })
  await page.locator('.ap-icon-btn').first().click()
  await page.waitForSelector('.ap-readonly', { timeout: 10_000 })
  assert((await page.locator('.ap-readonly').count()) === 1, '只读工作区：页头下方出现只读细条')
  const readonlyCard = page.locator('.art-card:not(.art-skel)').first()
  await readonlyCard.hover()
  await readonlyCard.locator('.art-act.icon').click()
  const renameBtn = page.locator('.art-menu button', { hasText: '重命名' })
  const deleteBtn = page.locator('.art-menu button', { hasText: '删除' })
  assert(await renameBtn.isDisabled(), '只读态：重命名菜单项 disabled')
  assert(await deleteBtn.isDisabled(), '只读态：删除菜单项 disabled')
  // 导出写全局库的 <root>/exports/，但只读版本快照 + 原子 rename，不写版本库索引 ⇒
  // 只读实例也必须能导出（§12.2.2 的导出口径；bridge 已无 artifactWriteGate）。
  const exportBtns = page.locator('.art-menu button', { hasText: '导出' })
  assert((await exportBtns.count()) === 3, '只读态：导出项仍在（不是消失）')
  for (let i = 0; i < 3; i++) {
    assert(!(await exportBtns.nth(i).isDisabled()), `只读态：导出项 ${i + 1} 仍可点`)
  }
  await exportBtns.first().click()
  await page.waitForFunction(
    () => /已导出/.test(globalThis.__store.getState().toast?.msg ?? ''),
    undefined,
    { timeout: 5_000 },
  )
  ok('只读态：导出 HTML 真的走到导出成功（不是 disabled 假按钮）')

  // ── ⑨ 点卡片 = 打开**产物预览**，不再退回 openFile（U1）──
  //
  // 为什么这条必须在此刻钉（浏览器档没有 Electron 内嵌视图通道）：
  //   · U1 之前 openCard 调 `openFile(entry)` —— html 产物打开的是**源码**，
  //     而页面上一切正常，只有点下去才知道错了；
  //   · 这一档里 openArtifactTab 会因缺 embedOpenTarget 明确失败（quiet=false → toast），
  //     但**绝不能**退回 openFile —— 断言的就是这条边界。
  //   真正的 HTTP 预览 + 视图池身份由 scripts/test-artifact-tab.mjs 用假宿主桥钉。
  await page.evaluate(() => {
    const st = globalThis.__store
    globalThis.__openFileCalls = []
    st.setState({ openFile: (p) => globalThis.__openFileCalls.push(p) })
  })
  // 上一段（只读态）把「⋯」菜单留在打开状态：先关掉，否则点击落在菜单遮罩上。
  await page.keyboard.press('Escape')
  await page.waitForSelector('.art-menu', { state: 'detached', timeout: 5_000 }).catch(() => {})
  // 点卡片上的「打开」按钮（而不是卡片中心）：卡片中心可能正好落在 ⋯ 按钮上，
  // 那种不确定性会让这条断言时红时绿。
  const firstCard = page.locator('.art-card:not(.art-skel)').first()
  await firstCard.hover()
  await firstCard.locator('.art-act').first().click()
  await page.waitForFunction(() => globalThis.__store.getState().inArtifacts === false, undefined, { timeout: 10_000 })
  const openCardRes = await page.evaluate(() => ({
    calls: globalThis.__openFileCalls ?? [],
    toast: globalThis.__store.getState().toast?.msg ?? '',
  }))
  assert(openCardRes.calls.length === 0,
    `点卡片不得退回 openFile(entry)（U1：html 产物会把源码当预览）；实际调了 ${JSON.stringify(openCardRes.calls)}`)
  assert(/预览|preview|浏览器/i.test(openCardRes.toast),
    `浏览器档缺内嵌视图通道时必须给出可行动的提示（不是静默无反应）；实际 toast=${JSON.stringify(openCardRes.toast)}`)

  assert(errs.length === 0, `无页面脚本错误（${errs.length ? errs.join(' | ') : 'clean'}）`)

  await browser.close()
  console.log(`\n✅ artifacts 管理页：${pass} 项全部通过`)
}

main()
  .then(() => {
    // 成功也必须显式退出：vite 子进程（stdio:'pipe'）持有事件循环。
    cleanup()
    process.exit(0)
  })
  .catch((e) => {
    const pre = isPrecondition(e)
    console.error(`\n${pre ? '⛔ 前置不满足（退出码 2，不是测试失败）' : '❌'} ` + (e?.message ?? e))
    cleanup()
    process.exit(exitCodeOf(e))
  })
