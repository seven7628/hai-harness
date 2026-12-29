#!/usr/bin/env node
// 右栏终端「最底一行被底栏吃掉」回归（2026-12 用户报障）。
//
// 根因：`.term-host` 上写了 padding（8px 10px），而全局是 border-box。xterm FitAddon
// 用 `terminal.element.parentElement` 的 getComputedStyle().height/width 算行/列 ——
// 在 border-box 下拿到的是含 padding 的外盒高。结果行数按 728px 排满，xterm-screen 实际
// 画到 774px（越过 host 内容盒 712px），`.term-host { overflow: hidden }` 把最后一行拦腰
// 截掉；那 8px 正好贴着底部状态栏，看起来就是「bash 底部被 footbar 挡住」。
//
// 修法：把四周呼吸边挪到 `.term-pane`（FitAddon 的容器不吃 padding），`.term-host` 零
// padding；mousedown 监听从 host 上移到 pane，点边距照样能聚焦输入。
//
// 本脚本在真浏览器里挂**生产组件**（RightPanel + 内置 term provider → TerminalPane →
// xterm + FitAddon，外加 App 同款三栏骨架与 Statusbar），断言：
//   A. 正常右栏与最大化右栏：pane 底边 = statusbar 顶边（终端不钻到底栏后面）；
//   B. `.term-host` 零 padding，`.term-pane` 保留 8/10px 呼吸边；
//   C. xterm-screen / 最后一行底边 ≤ host 底边，host/xterm 没有滚动溢出（行不被裁）；
//   D. 视口缩小后 FitAddon 重新 fit，行数减少且仍满足 C（不是只在首帧碰巧对齐）；
//   E. 点 pane 的 padding 边距仍能把焦点交给 xterm textarea（不丢原交互）。
//
// 用法：cd desktop/app && node e2e/verify_terminal_fit.mjs
// 退出码：全通过 0；断言失败 1；前置不满足 2。
import { spawn } from 'node:child_process'
import fs from 'node:fs'
import path from 'node:path'
import { fileURLToPath } from 'node:url'
import { chromium } from 'playwright'
import { exitCodeOf, isPrecondition, waitProbePage, freePort } from './_serve.mjs'

const __dirname = path.dirname(fileURLToPath(import.meta.url))
const APP = path.resolve(__dirname, '..')
const PORT = await freePort()
const PROBE_DIR = path.join(__dirname, '_termfitprobe_run')
const PROBE_MARKER = '<title>terminal-fit probe</title>'

let pass = 0
const ok = (m) => { pass++; console.log(`  ✅ ${m}`) }
const assert = (cond, m, detail = '') => {
  if (!cond) throw new Error(`断言失败: ${m}${detail ? ' —— ' + detail : ''}`)
  ok(m)
}

fs.rmSync(PROBE_DIR, { recursive: true, force: true })
fs.mkdirSync(PROBE_DIR, { recursive: true })
fs.writeFileSync(path.join(PROBE_DIR, 'index.html'),
  '<!doctype html><html lang="zh" data-theme="ink" data-skin="runtime"><head><meta charset="utf-8">'
  + `<title>terminal-fit probe</title></head><body><div id="root"></div>`
  + '<script type="module" src="./main.tsx"></script></body></html>')
fs.writeFileSync(path.join(PROBE_DIR, 'main.tsx'), `
import { createRoot } from 'react-dom/client'
import { Group, Panel, Separator } from 'react-resizable-panels'
import RightPanel from '../../src/components/RightPanel'
import Statusbar from '../../src/components/Statusbar'
import '../../src/surfaces/builtin'
import { useAppStore } from '../../src/store/useAppStore'
import '../../src/index.css'
import '../../src/runtime-palette.css'
import '../../src/runtime-skin.css'
import '../../src/hub/hub.css'

const q = new URLSearchParams(location.search)
const maximized = q.get('max') === '1'
useAppStore.setState({
  workspace: '/mock/proj-auth',
  activeSessionId: 'S1',
  rightExpanded: true,
  rightMaximized: maximized,
  bridgeStatus: 'running',
  mode: 'auto',
  model: 'deepseek-v4',
  tabsByScope: { S1: { tabs: [{ id: 't-term', kind: 'term' }], activeId: 't-term', closed: [] } },
  term: { 't-term': { status: 'running', ptyId: 'p1' } },
} as never)
;(window as any).__store = useAppStore

function Probe() {
  return (
    <div className="app-root">
      <main className="main">
        <Group orientation="horizontal" className="main-group" style={maximized ? ({ '--right-max-left': '240px' } as any) : undefined}>
          <Panel id="left" collapsible collapsedSize={44} defaultSize={236} minSize={140} maxSize={360}>
            <div style={{ width: '100%', height: '100%', background: '#222' }}>left</div>
          </Panel>
          <Separator className="resize-handle" />
          <Panel minSize={300}>
            <div className="hub-host-stack"><div className="hub-host-cell workspace-cell">
              <section className="center"><div className="narrative-wrap"><div className="narrative">center</div></div></section>
            </div></div>
          </Panel>
          <Separator className="resize-handle" />
          <Panel id="right" collapsible collapsedSize={44} defaultSize={360} minSize={200} maxSize="80%">
            <div className="hub-host-stack"><div className="hub-host-cell workspace-cell">
              <RightPanel maximized={maximized} />
            </div></div>
          </Panel>
        </Group>
      </main>
      <Statusbar />
    </div>
  )
}

// xterm 的 CharSizeService 在 open() 时同步量字形高度；若等宽字体随后才到，行高会从
// fallback 值跳成真实值（那是另一条竞态）。真实应用里 Statusbar 等早就在用这两个字体，
// 终端通常在字体就绪后才打开 —— 所以先等它们，别把无关竞态混进这条布局回归。
async function boot() {
  await document.fonts.load('12px "JetBrains Mono"')
  await document.fonts.load('12px "IBM Plex Mono"')
  await document.fonts.ready
  createRoot(document.getElementById('root')!).render(<Probe />)
}
void boot()
`)
fs.writeFileSync(path.join(PROBE_DIR, 'vite.config.mts'), `
import { defineConfig } from 'vite'
import react from '@vitejs/plugin-react'
import path from 'path'
const APP = path.resolve(__dirname, '../..')
export default defineConfig({ root: APP, plugins: [react()], cacheDir: path.join(__dirname, '.vite'), server: { fs: { allow: [APP] } } })
`)

const URL_BASE = `http://localhost:${PORT}/e2e/_termfitprobe_run/index.html`
const server = spawn('node', [path.join(APP, 'node_modules', 'vite', 'bin', 'vite.js'), '--port', String(PORT), '--strictPort', '--config', path.join(PROBE_DIR, 'vite.config.mts')], { cwd: APP, stdio: 'pipe' })
let stderr = ''
server.stderr.on('data', (d) => { stderr += String(d) })
const cleanup = () => {
  if (!process.env.KEEP_PROBE) try { server.kill('SIGTERM') } catch { /* 已退出 */ }
  if (!process.env.KEEP_PROBE) try { fs.rmSync(PROBE_DIR, { recursive: true, force: true }) } catch { /* 忽略 */ }
}
process.on('exit', cleanup)

const MEASURE = () => {
  const box = (sel) => {
    const el = document.querySelector(sel)
    if (!el) return null
    const b = el.getBoundingClientRect()
    return { top: b.top, bottom: b.bottom, left: b.left, right: b.right, height: b.height, width: b.width }
  }
  const host = document.querySelector('.term-host')
  const xterm = document.querySelector('.xterm')
  const pane = document.querySelector('.term-pane')
  const rows = [...document.querySelectorAll('.xterm-rows > div')]
  const cs = (el) => (el ? getComputedStyle(el) : null)
  return {
    pane: box('.term-pane'),
    host: box('.term-host'),
    screen: box('.xterm-screen'),
    xterm: box('.xterm'),
    status: box('.statusbar'),
    rowCount: rows.length,
    firstRow: rows.length ? rows[0].getBoundingClientRect().toJSON() : null,
    lastRow: rows.length ? rows[rows.length - 1].getBoundingClientRect().toJSON() : null,
    hostPad: cs(host) ? [cs(host).paddingTop, cs(host).paddingRight, cs(host).paddingBottom, cs(host).paddingLeft] : null,
    panePad: cs(pane) ? [cs(pane).paddingTop, cs(pane).paddingRight, cs(pane).paddingBottom, cs(pane).paddingLeft] : null,
    hostScrollH: host?.scrollHeight ?? -1,
    hostClientH: host?.clientHeight ?? -1,
    xtermScrollH: xterm?.scrollHeight ?? -1,
    xtermClientH: xterm?.clientHeight ?? -1,
    maximized: !!document.querySelector('.right.maximized'),
    focusedClass: document.activeElement?.className ?? '',
  }
}

const EPS = 0.75
const checkGeometry = (label, m, expectMaximized) => {
  assert(m.maximized === expectMaximized, `${label}：右栏最大化态=${expectMaximized}`, JSON.stringify(m))
  assert(!!m.pane && !!m.host && !!m.screen && !!m.status, `${label}：终端与状态栏都渲染了`)
  assert(m.pane.bottom <= m.status.top + EPS, `${label}：终端底边不越过状态栏顶边`,
    `pane.bottom=${m.pane.bottom} status.top=${m.status.top}`)
  assert(m.hostPad.every((v) => v === '0px'), `${label}：.term-host 零 padding（FitAddon 量的是它）`, JSON.stringify(m.hostPad))
  assert(m.panePad[0] === '8px' && m.panePad[2] === '8px' && m.panePad[1] === '10px' && m.panePad[3] === '10px',
    `${label}：.term-pane 保留 8/10px 呼吸边`, JSON.stringify(m.panePad))
  assert(m.rowCount > 0, `${label}：xterm 已排出真实行`, `rows=${m.rowCount}`)
  assert(m.screen.bottom <= m.host.bottom + EPS, `${label}：xterm-screen 不越过 host 内容盒`,
    `screen.bottom=${m.screen.bottom} host.bottom=${m.host.bottom}`)
  assert(m.lastRow.bottom <= m.host.bottom + EPS, `${label}：最后一行完整落在 host 内`,
    `lastRow.bottom=${m.lastRow.bottom} host.bottom=${m.host.bottom}`)
  assert(m.hostScrollH <= m.hostClientH + EPS, `${label}：.term-host 无纵向溢出`,
    `scrollH=${m.hostScrollH} clientH=${m.hostClientH}`)
  assert(m.xtermScrollH <= m.xtermClientH + EPS, `${label}：.xterm 无纵向溢出`,
    `scrollH=${m.xtermScrollH} clientH=${m.xtermClientH}`)
}

let code = 0
try {
  await waitProbePage(URL_BASE, { marker: PROBE_MARKER, probe: 'e2e:terminal-fit', child: server })
  const browser = await chromium.launch({ headless: true, channel: 'chrome' })
  const page = await browser.newPage({ viewport: { width: 1280, height: 800 } })
  page.setDefaultTimeout(8000)
  const errs = []
  page.on('pageerror', (e) => errs.push('pageerror: ' + e.message))

  await page.goto(URL_BASE, { waitUntil: 'domcontentloaded' })
  await page.waitForSelector('.xterm-screen', { timeout: 15000 })
  await page.waitForTimeout(400)
  const base = await page.evaluate(MEASURE)
  checkGeometry('常规右栏', base, false)

  // 点 pane 上侧 padding（y=top+4，在 8px 边距内）仍应把焦点交给 xterm。
  await page.evaluate(() => { document.activeElement?.blur?.() })
  const pane = base.pane
  await page.mouse.click(pane.left + pane.width / 2, pane.top + 4)
  await page.waitForTimeout(120)
  const afterClick = await page.evaluate(MEASURE)
  assert(afterClick.focusedClass.includes('xterm-helper-textarea'),
    '点击 padding 边距仍聚焦 xterm 输入框', `active=${afterClick.focusedClass}`)

  // 视口缩小 → ResizeObserver 触发 FitAddon 重新 fit：行数必须跟着减少，且仍不裁行。
  await page.setViewportSize({ width: 1000, height: 600 })
  await page.waitForTimeout(500)
  const shrunk = await page.evaluate(MEASURE)
  assert(shrunk.rowCount < base.rowCount,
    '缩小视口后 xterm 行数跟着变少（FitAddon 真的重排了）',
    `before=${base.rowCount} after=${shrunk.rowCount}`)
  checkGeometry('缩小视口后', shrunk, false)

  // 最大化右栏：覆盖会话区时也不能钻到状态栏后面。
  await page.setViewportSize({ width: 1280, height: 800 })
  await page.goto(`${URL_BASE}?max=1`, { waitUntil: 'domcontentloaded' })
  await page.waitForSelector('.xterm-screen', { timeout: 15000 })
  await page.waitForTimeout(400)
  const max = await page.evaluate(MEASURE)
  checkGeometry('最大化右栏', max, true)

  assert(errs.length === 0, '无页面异常', errs.join('; '))
  await browser.close()
} catch (e) {
  code = exitCodeOf(e)
  if (isPrecondition(e)) console.error(`\n前置不满足（${code}）：${e.message}`)
  else {
    console.error(`\n❌ ${e instanceof Error ? e.message : String(e)}`)
    if (stderr.trim()) console.error('--- vite stderr ---\n' + stderr.slice(-1200))
  }
}
if (!code) console.log(`\n终端贴合回归通过（${pass} 项断言）`)
process.exit(code)
