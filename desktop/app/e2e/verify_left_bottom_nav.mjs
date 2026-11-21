#!/usr/bin/env node
// 左栏底部菜单（产物/技能/定时任务/设置）折叠态回归 —— 一行图标条 + 停留浮出。
//
// 为什么这四处值得一条 e2e：这四项从「竖排四行」压成「一行图标」后，列表多出 ~120px 可见
// 空间，但代价是**图标挪了位置**——底栏贴着窗口下沿，展开只能向上长，四项会整体位移。
// 用纯 CSS :hover 立刻展开时，用户「瞄着产物按下去」真正命中的是挪到指针下的「设置」
// （实测：指针进入 30ms 后按下 → 命中 设置）。这类串项只会在真浏览器里出现，单元测试
// 看不见；而它一旦回归，四个入口会互相串台（点产物进设置），比"没有折叠"糟糕得多。
//
// 本脚本锁住的行为（每条都对应一个「实现错了会静默退化」的点）：
//   ① 收起态只占一行（≤36px）、四项同一 y、横向平分、不出文字
//   ② 收起态四项仍有 aria-label（只有图标时读屏/自动化不能失去名字）
//   ③ 进入 30ms 内不展开：快速瞄准点击命中的仍是原图标（延迟展开的意义）
//   ④ 点「产物」真的进产物页（不是走到挪位后的「设置」）
//   ⑤ 停留 ~400ms 后展开：四项各占一行、文字可见、底边锚定、**列表高度不变**（不重排/不跳滚动）
//   ⑥ 指针移开自动收回
//   ⑦ 键盘 Tab 进来立刻展开，失焦收回（不会粘住）
//   ⑧ 产物未读点（§20.3）收起态是贴在图标右上角的 6px 小点、不把图标挤歪；展开态回到文字右侧
//   ⑨ 亮/暗两主题同一套几何（浮层底色跟主题走，深色底板不能压在白底上）
//
// 用法：cd desktop/app && npm run e2e:left-nav
// 退出码：全通过 0；断言失败 1；前置不满足（探针服务起不来）2；缺浏览器 → E2E-SKIPPED、0。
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

const PROBE_MARKER = '<title>left bottom nav probe</title>'
const PROBE_DIR = path.join(__dirname, '_leftnav_run')
fs.rmSync(PROBE_DIR, { recursive: true, force: true })
fs.mkdirSync(PROBE_DIR, { recursive: true })
fs.writeFileSync(
  path.join(PROBE_DIR, 'index.html'),
  '<!doctype html><html lang="zh" data-theme="ink"><head><meta charset="utf-8"><title>left bottom nav probe</title></head>'
    + '<body><div id="root"></div><script type="module" src="./main.tsx"></script></body></html>',
)
// 探针 = 真 LeftPanel（不是截图版假壳）：底栏的展开态来自 LeftPanel 里的定时器，
// 探针自己写 DOM 只会验到探针自己。
fs.writeFileSync(
  path.join(PROBE_DIR, 'main.tsx'),
  `
import { createRoot } from 'react-dom/client'
import LeftPanel from '../../src/components/LeftPanel'
import { useAppStore } from '../../src/store/useAppStore'
import '../../src/index.css'

const WS = '/mock/workspace'
useAppStore.setState({ workspace: WS })
;(window as unknown as { __store: unknown }).__store = useAppStore
void useAppStore.getState().start(WS)

function Shell() {
  return (
    <div className="app-root">
      <main className="main">
        <div style={{ width: 236, height: 620, display: 'flex' }}>
          <LeftPanel />
        </div>
        <div style={{ flex: 1 }} data-probe-main />
      </main>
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

let server = null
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

// 收起态 / 展开态都读同一组几何量：柱子高度、浮层高度、四项的 x/y、文字可见性、列表高度。
const metrics = (page) => page.evaluate(() => {
  const stack = document.querySelector('.left-bottom .nav-stack')
  const bar = document.querySelector('.left-bottom')
  const list = document.querySelector('.proj-list')
  const items = [...document.querySelectorAll('.left-bottom .nav-item')]
  const labels = [...document.querySelectorAll('.left-bottom .nav-label')]
  const r = (el) => el.getBoundingClientRect()
  return {
    barH: r(bar).height,
    open: bar.classList.contains('open'),
    stackH: r(stack).height,
    stackW: r(stack).width,
    stackBg: getComputedStyle(stack).backgroundColor,
    listH: r(list).height,
    columns: items.map((i) => Math.round(r(i).x)),
    rows: items.map((i) => Math.round(r(i).y)),
    labelVisible: labels.map((l) => getComputedStyle(l).display !== 'none'),
    names: items.map((i) => i.getAttribute('aria-label')),
    stackTop: r(stack).top,
    barTop: r(bar).top,
  }
})

async function main() {
  const port = await freePort()
  const url = `http://localhost:${port}/e2e/_leftnav_run/index.html`
  server = spawn(
    'node',
    [path.join(APP, 'node_modules', 'vite', 'bin', 'vite.js'), '--port', String(port), '--strictPort', '--config', path.join(PROBE_DIR, 'vite.config.mts')],
    { cwd: APP, stdio: 'pipe' },
  )
  server.stderr.on('data', (d) => {
    const s = String(d)
    if (!/ready in|Local:|postcss/.test(s)) process.stderr.write(s)
  })
  await waitProbePage(url, { marker: PROBE_MARKER, probe: 'e2e:left-nav', child: server })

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

  const page = await browser.newPage({ viewport: { width: 900, height: 700 } })
  const errs = []
  page.on('pageerror', (e) => errs.push(String(e)))
  await page.goto(url)
  await page.waitForSelector('.left-bottom .nav-item')
  // 等 store.start() 把 Hub/工作区列表落定，再量 .proj-list 高度（否则量的是加载中的高度）。
  await page.waitForTimeout(400)

  // ── ① 收起态：一行、四项同 y、只出图标 ──
  const off = await metrics(page)
  assert(off.barH <= 36, `收起态底栏只占一行（${off.barH}px ≤ 36）`)
  assert(new Set(off.rows).size === 1, `收起态四项同一行（y=${[...new Set(off.rows)].join(',')}）`)
  assert(new Set(off.columns).size === 4, `收起态四项横向平分（x=${off.columns.join(',')}）`)
  assert(off.labelVisible.every((v) => !v), '收起态不出文字（只留图标）')
  assert(Math.abs(off.stackH - off.barH) <= 2, `收起态浮层不外溢（${off.stackH} vs ${off.barH}）`)
  assert(!off.open, '收起态没有 open 类')

  // ── ② 收起态仍有名字（只有图标 ≠ 只剩图标） ──
  assert(off.names.join('/') === '产物/技能/定时任务/设置', `四项 aria-label 齐全：${off.names.join(' / ')}`)

  // ── ③ 进入 30ms 内不展开：快速瞄准点击不会串项 ──
  const first = await page.$eval('.left-bottom .nav-item', (el) => {
    const r = el.getBoundingClientRect()
    return { x: r.x + r.width / 2, y: r.y + r.height / 2 }
  })
  await page.mouse.move(first.x, first.y)
  await page.waitForTimeout(30)
  const aimed = await page.evaluate(
    ({ x, y }) => document.elementFromPoint(x, y)?.closest('.nav-item')?.getAttribute('aria-label'),
    first,
  )
  assert(aimed === '产物', `指针进入 30ms 时命中的仍是原图标（${aimed}）`)
  const quick = await metrics(page)
  assert(!quick.open && Math.abs(quick.stackH - off.stackH) < 0.5, '进入 30ms 还没展开（点击落点及时序都对）')

  // ── ④ 点「产物」进产物页，而不是挪位后的「设置」 ──
  await page.mouse.down()
  await page.mouse.up()
  await page.waitForTimeout(150)
  const nav = await page.evaluate(() => ({
    artifacts: window.__store.getState().inArtifacts,
    settings: window.__store.getState().inSettings,
  }))
  assert(nav.artifacts === true && !nav.settings, `点「产物」进产物页（inArtifacts=${nav.artifacts}, inSettings=${nav.settings}）`)
  await page.evaluate(() => window.__store.setState({ inArtifacts: false }))
  await page.mouse.move(600, 200)
  await page.waitForTimeout(120)

  // ── ⑤ 停留后展开：向上长、带文字、列表不重排 ──
  await page.hover('.left-bottom .nav-item')
  await page.waitForTimeout(400)
  const on = await metrics(page)
  assert(on.open, '停留后进入展开态')
  assert(new Set(on.rows).size === 4, `展开态四项各占一行（y=${on.rows.join(',')}）`)
  assert(on.stackH > 100, `展开态浮层展开（${on.stackH}px > 100）`)
  assert(on.labelVisible.every(Boolean), '展开态四项文字全部可见')
  assert(Math.abs(on.listH - off.listH) < 0.5, `展开不挤压列表（${off.listH} → ${on.listH}）`)
  assert(Math.abs(on.barTop - off.barTop) < 0.5, '底栏位置不动（底边锚定）')
  assert(on.stackTop < on.barTop, `浮层向上长（顶端 ${on.stackTop} < 底栏 ${on.barTop}）`)
  assert(Math.abs(on.stackW - off.stackW) < 0.5, '浮层宽度不变（仍贴左栏）')
  assert(on.stackBg !== off.stackBg, `浮层抬起一档底色（${off.stackBg} → ${on.stackBg}）`)

  // ── ⑥ 移开收回 ──
  await page.mouse.move(600, 200)
  await page.waitForTimeout(150)
  const back = await metrics(page)
  assert(!back.open && Math.abs(back.stackH - off.stackH) < 0.5, '指针移开后自动收回')
  assert(back.labelVisible.every((v) => !v), '收回后文字再次隐藏')

  // ── ⑦ 键盘 Tab 进来立刻展开，失焦收回 ──
  // 必须走**真 Tab**：:focus-visible 只对键盘焦点成立，脚本 focus() 不算（算的话这条就测不到实现）。
  // 先把焦点放到「底栏之前最后一个可聚焦元素」上，再按一次 Tab —— 与用户从列表末尾 Tab 进来的
  // 路径完全一致，也不受列表里焦点项多少的影响。
  await page.evaluate(() => {
    const bar = document.querySelector('.left-bottom')
    const focusables = [...document.querySelectorAll('button, input, [tabindex]')]
      .filter((el) => !bar.contains(el) && !el.hasAttribute('disabled') && el.tabIndex >= 0)
    focusables.at(-1)?.focus()
  })
  await page.keyboard.press('Tab')
  await page.waitForTimeout(200)
  const focused = await metrics(page)
  assert(focused.open && focused.stackH > 100, `键盘聚焦即展开（${focused.stackH}px）`)
  assert(focused.labelVisible.every(Boolean), '键盘聚焦时文字可见（不靠鼠标也能认清入口）')
  await page.evaluate(() => document.activeElement instanceof HTMLElement && document.activeElement.blur())
  await page.mouse.move(600, 200)
  await page.waitForTimeout(150)
  assert(!(await metrics(page)).open, '失焦后收回（菜单不粘住）')

  // ── ⑧ 未读点：收起态贴图标右上角（不挤歪图标），展开态回到文字右侧 ──
  await page.evaluate(() => window.__store.setState({ artifactUnread: { a: 1790000000000, b: 1790000000001 } }))
  await page.waitForSelector('.left-bottom .nav-unread')
  const dotOff = await page.evaluate(() => {
    const dot = document.querySelector('.left-bottom .nav-unread')
    const btn = dot.closest('.nav-item')
    const icon = btn.querySelector('svg')
    const r = (el) => el.getBoundingClientRect()
    return {
      dot: { w: r(dot).width, h: r(dot).height, left: r(dot).left, right: r(dot).right, top: r(dot).top },
      icon: { cx: r(icon).left + r(icon).width / 2, right: r(icon).right, top: r(icon).top, bottom: r(icon).bottom },
      btn: { cx: r(btn).left + r(btn).width / 2 },
    }
  })
  assert(dotOff.dot.w === 6 && dotOff.dot.h === 6, `收起态未读点 6×6（${dotOff.dot.w}×${dotOff.dot.h}）`)
  assert(Math.abs(dotOff.icon.cx - dotOff.btn.cx) < 1, '未读点不把图标挤歪（图标仍居中）')
  assert(dotOff.dot.top < dotOff.icon.top + 4 && dotOff.dot.left > dotOff.icon.cx, '未读点贴在图标右上角')
  await page.hover('.left-bottom .nav-item')
  await page.waitForTimeout(400)
  const dotOn = await page.evaluate(() => {
    const dot = document.querySelector('.left-bottom .nav-unread')
    const label = dot.closest('.nav-item').querySelector('.nav-label')
    return {
      position: getComputedStyle(dot).position,
      dotLeft: dot.getBoundingClientRect().left,
      labelRight: label.getBoundingClientRect().right,
    }
  })
  assert(dotOn.position === 'static' && dotOn.dotLeft > dotOn.labelRight, '展开态未读点回到文字右侧（不盖住字）')
  await page.mouse.move(600, 200)
  await page.waitForTimeout(150)
  await page.evaluate(() => window.__store.setState({ artifactUnread: {} }))

  // ── ⑨ 亮色主题同一套几何 ──
  await page.evaluate(() => document.documentElement.setAttribute('data-theme', 'paper'))
  await page.waitForTimeout(150)
  const light = await metrics(page)
  assert(Math.abs(light.barH - off.barH) < 0.5, '亮色主题收起态同样一行')
  await page.hover('.left-bottom .nav-item')
  await page.waitForTimeout(400)
  const lightOn = await metrics(page)
  assert(lightOn.open && lightOn.stackH > 100, '亮色主题同样展开')
  assert(lightOn.stackBg !== off.stackBg, `亮色主题浮层底色跟主题走（${lightOn.stackBg}）`)

  assert(errs.length === 0, `无页面脚本错误（${errs.length ? errs.join(' | ') : 'clean'}）`)

  await browser.close()
  console.log(`\n✅ 左栏底部菜单折叠态：${pass} 项全部通过`)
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
