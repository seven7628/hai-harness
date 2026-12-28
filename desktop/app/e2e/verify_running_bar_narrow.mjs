#!/usr/bin/env node
// 输入框上沿那一行（左：运行状态 · 右：待办页签）的**窄档**验收（2026-12 用户报障）。
//
// 报障：右栏占比较大时中栏被挤窄，「智能体运行中 + 3m52s」那一格没有让出规则 ——
// 文案按字断行，变成一列竖字（截图：智能 / 体运 / 行中）。要求：窄的时候只显示
// 「工作中 + 时长」，知道还在跑即可。
//
// 修法是容器查询（.composer-strip 是查询容器，按**这一行自身宽度**判，不按窗口宽度）：
//   · ≤520px：运行条换短档 —— 保留活动环（状态 + 字形）+ 短活动名（如「思考」）+ 时长；
//   · ≤400px：待办页签的格子让位（3/8 的数字还在）。
//
// 本脚本判的是**真渲染**，不是「CSS 里写了 @container」：
//   ① 任何宽度下运行条都只有**一行**（文字行盒 = 1，且各块竖直中心对齐 = 没被挤到第二行）；
//   ② 任何宽度下这一行都不横向溢出（scrollWidth ≤ clientWidth + 1）；
//   ③ 宽档显示完整活动文案、窄档显示短活动名，活动环在所有宽度都在，时长始终在（阈值两侧各测一次）；
//   ④ 待办页签同样只有一行，且 ≤400px 时格子隐藏、数字仍在；
//   ⑤ 容器查询没碰坏展开的待办卡片（左右各缩 20px、下沿钻进输入框 14px）；
//   ⑥ 桌面正在被操作时窄档说「操作桌面」（安全相关信号不降级成泛泛的「工作中」）。
//
// 用法：cd desktop/app && node e2e/verify_running_bar_narrow.mjs
//      REPORT=1 ... 只截图不判定（看排版用）
// 退出码：全通过 0；断言失败 1；前置不满足 2（见 e2e/_serve.mjs）。
import { chromium } from 'playwright'
import { freePort, waitHttp, waitProbePage, exitCodeOf } from './_serve.mjs'
import { spawn } from 'child_process'
import path from 'path'
import fs from 'fs'
import { fileURLToPath } from 'url'

const __dirname = path.dirname(fileURLToPath(import.meta.url))
const APP = path.resolve(__dirname, '..')
const PORT = Number(process.env.PORT) || await freePort()
const SHOTS = path.join(__dirname, '_runbar_shots')
const REPORT = process.env.REPORT === '1'
const PROBE_DIR = path.join(__dirname, '_runbarprobe_run')

let pass = 0
const ok = (m) => { pass++; console.log(`  ✅ ${m}`) }
const assert = (cond, m) => { if (!cond) throw new Error(`断言失败: ${m}`); ok(m) }

// —— 探针页：真的 TodoPanel（生产同一个组件）+ 生产同一份 index.css ——
fs.mkdirSync(PROBE_DIR, { recursive: true })
fs.writeFileSync(path.join(PROBE_DIR, 'index.html'),
  '<!doctype html><html lang="zh-CN" data-theme="ink" data-skin="runtime"><head><meta charset="utf-8">'
  + '<title>runbar probe</title></head><body><div id="root"></div>'
  + '<script type="module" src="./main.tsx"></script></body></html>')

fs.writeFileSync(path.join(PROBE_DIR, 'main.tsx'), `
import { createRoot } from 'react-dom/client'
import { useState } from 'react'
import TodoPanel from '../../src/components/TodoPanel'
import { useAppStore, dispatchEvent } from '../../src/store/useAppStore'
import '../../src/index.css'
import '../../src/runtime-palette.css'
import '../../src/runtime-skin.css'

document.documentElement.setAttribute('data-skin', 'runtime')
document.documentElement.setAttribute('data-theme', 'ink')

const SID = 'probe'
window.__store = useAppStore
window.__dispatch = dispatchEvent
useAppStore.setState({
  workspace: '/mock/proj-auth',
  activeSessionId: SID,
  bridgeStatus: 'running',
  projects: [{ path: '/mock/proj-auth', sessions: [{ id: SID, title: '主会话' }] }],
  sessions: [{ id: SID, title: '主会话' }],
  views: {},
  blocks: [],
  runNodes: [],
  todos: [],
  approvals: [],
  diffs: [],
  pendingQueue: [],
})

// 3m52s 的运行 + 8 条待办（3 条已完成）：就是截图里那一行（运行条与页签抢地方的最坏组合）。
const START = Date.now() - (3 * 60 + 52) * 1000
const ev = (o) => dispatchEvent({ session_id: SID, ...o })
ev({ event_type: 'agent_start', run_id: 'main-1', index: 0, content: '主任务', model: 'deepseek-v4', timestamp: START })
const todos = [
  ['核对 Hello 音频', true], ['统一第四页单词表', true], ['修正 smile/hell 配对', true],
  ['补第五页跟读提示', false], ['复核第九页无语音提示', false], ['导出 review 清单', false],
  ['同步给课程组', false], ['归档本轮截图', false],
].map(([title, done], i) => ({ id: 't' + (i + 1), title, done }))
ev({ event_type: 'tool_run_start', run_id: 'main-1', id: 'm-todo-1', name: 'todo_add', arguments: '{}', timestamp: START })
ev({ event_type: 'tool_run_end', run_id: 'main-1', id: 'm-todo-1', name: 'todo_add', result: 'ok', todos, timestamp: START })

const q = new URLSearchParams(location.search)
const initial = Number(q.get('w')) || 760

function Probe() {
  const [w, setW] = useState(initial)
  window.__setW = setW
  return (
    <div style={{ minHeight: '100vh', padding: '60px 0', background: 'var(--paper)' }}>
      <div style={{ width: w, margin: '0 auto' }}>
        <div className="composer-wrap">
          <TodoPanel />
        </div>
      </div>
    </div>
  )
}
createRoot(document.getElementById('root')!).render(<Probe />)
`)

fs.writeFileSync(path.join(PROBE_DIR, 'vite.config.mts'), `
import { defineConfig } from 'vite'
import react from '@vitejs/plugin-react'
import path from 'path'
const APP = path.resolve(__dirname, '../..')
export default defineConfig({ root: APP, plugins: [react()], cacheDir: path.join(__dirname, '.vite'), server: { fs: { allow: [APP] } } })
`)

const URL_BASE = `http://localhost:${PORT}/e2e/_runbarprobe_run/index.html`
const server = spawn('node', [path.join(APP, 'node_modules', 'vite', 'bin', 'vite.js'), '--port', String(PORT), '--strictPort', '--config', path.join(PROBE_DIR, 'vite.config.mts')], { cwd: APP, stdio: 'pipe' })
let stderr = ''
server.stderr.on('data', (d) => { stderr += String(d) })
const cleanup = () => {
  if (!process.env.KEEP_PROBE) try { server.kill('SIGTERM') } catch { /* 已退出 */ }
  if (!process.env.KEEP_PROBE) try { fs.rmSync(PROBE_DIR, { recursive: true, force: true }) } catch { /* 忽略 */ }
}
process.on('exit', cleanup)

// 量一件事：这一行现在长什么样（可见文案 / 行数 / 溢出 / 页签形态）。
const MEASURE = () => {
  const row = document.querySelector('.composer-strip-row')
  const strip = document.querySelector('.composer-strip')
  const bar = document.querySelector('.agent-running-bar')
  const label = document.querySelector('.agent-running-label')
  const full = document.querySelector('.agent-running-label-full')
  const short = document.querySelector('.agent-running-label-short')
  const ms = document.querySelector('.agent-running-ms')
  const ring = document.querySelector('.agent-running-bar .activity-ring')
  const tab = document.querySelector('.todo-hd')
  const segs = document.querySelector('.todo-hd .todo-segs')
  const count = document.querySelector('.todo-hd .todo-count')
  const shown = (el) => !!el && getComputedStyle(el).display !== 'none'
  // 行数用 Range 量**文字**的行盒（块级元素 getClientRects 恒为 1，量不出换行）
  const lines = (el) => {
    if (!el) return 0
    const r = document.createRange()
    r.selectNodeContents(el)
    return [...r.getClientRects()].map((b) => Math.round(b.top))
      .filter((t, i, a) => a.indexOf(t) === i).length
  }

  const box = (el) => { if (!el) return null; const b = el.getBoundingClientRect(); return { w: Math.round(b.width), h: Math.round(b.height) } }
  // 环的几何中心 vs 文字行盒中心：中文/数字的可见墨迹在行盒里偏上约 1px，
  // 所以 CSS 给环抬了 1px（见 index.css .agent-running-bar > .activity-ring）。
  // 这里量这个偏移，防止误删后「DOM 中心对齐但看起来图标偏低」回归。
  const ringY = ring ? (() => {
    const rb = ring.getBoundingClientRect()
    const lb = label?.getBoundingClientRect()
    return lb ? Math.round((rb.top + rb.height / 2 - (lb.top + lb.height / 2)) * 10) / 10 : null
  })() : null
  // 一行 = 所有子项的**竖直中心**对齐（align-items:center：字与点高度不同，中心一致）；
  // 被挤到第二行时中心会分成两组，差值 ≥ 行高。返回差值（px）。
  const spread = (el) => {
    const cs = [...(el?.children ?? [])].filter(shown).map((c) => {
      const b = c.getBoundingClientRect()
      return b.top + b.height / 2
    })
    return cs.length ? Math.round(Math.max(...cs) - Math.min(...cs)) : 0
  }
  return {
    stripW: strip ? Math.round(strip.getBoundingClientRect().width) : 0,
    rowOverflow: row ? row.scrollWidth - row.clientWidth : -1,
    barBox: box(bar),
    barLines: lines(label),
    barSpread: spread(bar),
    fullShown: shown(full),
    fullText: shown(full) ? full.textContent : '',
    shortShown: shown(short),
    shortText: shown(short) ? short.textContent : '',
    ringShown: shown(ring),
    ringBox: box(ring),
    ringOffsetY: ringY,
    ms: ms ? ms.textContent : '',
    msShown: shown(ms),
    tabBox: box(tab),
    tabSpread: spread(tab),
    tabOverflow: tab ? tab.scrollWidth - tab.clientWidth : -1,
    segsShown: shown(segs),
    countShown: shown(count),
    count: count ? count.textContent : '',
  }
}

async function main() {
  fs.rmSync(SHOTS, { recursive: true, force: true })
  fs.mkdirSync(SHOTS, { recursive: true })
  await waitHttp(URL_BASE, { child: server })
  await waitProbePage(URL_BASE, { marker: 'runbar probe', child: server, probe: 'verify_running_bar_narrow' })

  const browser = await chromium.launch({ headless: true, channel: 'chrome' })
  const page = await browser.newPage({ viewport: { width: 900, height: 520 } })
  page.on('pageerror', (e) => console.error('[pageerror]', e.message))
  await page.goto(URL_BASE, { waitUntil: 'domcontentloaded' })
  await page.waitForSelector('.agent-running-bar', { timeout: 20000 })
  await page.waitForSelector('.todo-hd', { timeout: 20000 })

  // 外框宽度 = 中栏宽度；strip 宽度 = 外框 - composer-wrap 左右各 24px。
  // 逐档看：宽档 / 阈值两侧 / 极窄。
  const widths = [760, 600, 570, 568, 540, 500, 460, 450, 420, 400, 360, 320, 300]
  const seen = []
  for (const w of widths) {
    await page.evaluate((n) => window.__setW(n), w)
    await page.waitForTimeout(120)
    const m = await page.evaluate(MEASURE)
    seen.push({ w, ...m })
    await page.screenshot({ path: path.join(SHOTS, `strip-${w}.png`), clip: { x: 0, y: 0, width: 900, height: 260 } })
    console.log(`  ${String(w).padStart(3)}px → strip ${String(m.stripW).padStart(3)} · bar ${m.barBox?.w}x${m.barBox?.h} lines=${m.barLines}`
      + ` full=${m.fullShown ? 'Y' : 'n'} short=${m.shortShown ? 'Y' : 'n'} ring=${m.ringShown ? `${m.ringBox?.w}x${m.ringBox?.h}` : 'n'} ms="${m.ms}"`
      + ` ringΔy=${m.ringOffsetY} · tab ${m.tabBox?.w}x${m.tabBox?.h} segs=${m.segsShown ? 'Y' : 'n'} count="${m.count}" overflow=${m.rowOverflow}`)
  }
  if (REPORT) { await browser.close(); console.log('[report] 只截图，未判定'); return }

  // ① 任何宽度：运行条一行、页签一行、这一行不横向溢出、时长在走
  for (const m of seen) {
    assert(m.barLines === 1, `${m.w}px：运行条只有一行（文字行盒=${m.barLines}，竖排会 >1）`)
    assert(m.barSpread <= 2, `${m.w}px：运行条各块同一行（中心差 ${m.barSpread}px）`)
    assert(m.ringOffsetY != null && m.ringOffsetY <= -0.5 && m.ringOffsetY >= -1.6,
      `${m.w}px：活动环按墨迹中心与文字对齐（环中心相对行盒中心 ${m.ringOffsetY}px，应约 -1px）`)
    assert(m.barBox.h <= 24, `${m.w}px：运行条高度是一行（${m.barBox.h}px）`)
    assert(m.tabSpread <= 2 && m.tabBox.h === 26, `${m.w}px：待办页签一行 26px（${m.tabBox.h}px / 中心差 ${m.tabSpread}px）`)
    assert(m.tabOverflow <= 1, `${m.w}px：页签内容不横向溢出（${m.tabOverflow}px）`)
    assert(m.rowOverflow <= 1, `${m.w}px：这一行不横向溢出（scrollWidth-clientWidth=${m.rowOverflow}）`)
    assert(m.msShown && /^\d+m?\d*s$/.test(m.ms.trim()), `${m.w}px：时长始终在（"${m.ms}"）`)
  }
  // ② 宽档：完整活动文案 + 活动环；窄档：短活动名，环仍在（不再有 logo）
  const wide = seen.find((m) => m.stripW > 520)
  const narrow = seen.find((m) => m.stripW <= 520)
  assert(wide && wide.fullShown && !wide.shortShown, `strip ${wide?.stripW}px：宽档说的是完整活动（「${wide?.fullText}」）`)
  assert(wide && wide.ringShown && wide.ringBox?.w === 16 && wide.ringBox?.h === 16,
    `strip ${wide?.stripW}px：宽档有 16px 活动环（实际 ${wide?.ringBox?.w}x${wide?.ringBox?.h}）`)
  assert(narrow && narrow.shortShown && !narrow.fullShown, `strip ${narrow?.stripW}px：窄档说的是短活动名（「${narrow?.shortText}」）`)
  assert(narrow && narrow.ringShown && narrow.ringBox?.w === 16 && narrow.ringBox?.h === 16,
    `strip ${narrow?.stripW}px：窄档仍保留活动环（实际 ${narrow?.ringBox?.w}x${narrow?.ringBox?.h}）`)
  // ③ 阈值两侧各测一次（不是「宽窄各撞对一次」）
  const justWide = seen.find((m) => m.stripW === 522)
  const justNarrow = seen.find((m) => m.stripW === 520)
  assert(justWide?.fullShown && !justWide.shortShown, `strip 522px（阈值上方 1px）：仍是完整说法`)
  assert(justNarrow?.shortShown && !justNarrow.fullShown, `strip 520px（阈值本身）：已换短档`)
  // ④ 极窄：页签格子让位，数字还在
  const tiny = seen.find((m) => m.stripW <= 400)
  assert(tiny && !tiny.segsShown, `strip ${tiny?.stripW}px：格子让位（不再挤成一团）`)
  assert(tiny && tiny.countShown && tiny.count === '3/8', `strip ${tiny?.stripW}px：进度数字仍在（"${tiny?.count}"）`)

  // ④a 容器查询不能把展开的待办卡片挤变形（卡片是「钻到输入框背后」的那张纸：
  //     左右各缩 20px，下沿负 14px）。container-type 只做 inline-size 包含、不做 paint 包含。
  await page.evaluate(() => window.__setW(430))
  await page.waitForTimeout(120)
  await page.locator('.todo-hd').click()
  await page.waitForTimeout(250)
  const card = await page.evaluate(() => {
    const strip = document.querySelector('.composer-strip').getBoundingClientRect()
    const el = document.querySelector('.todo-card')?.getBoundingClientRect()
    return el ? { dw: Math.round(strip.width - el.width), bottom: Math.round(el.bottom - strip.bottom) } : null
  })
  assert(card && card.dw === 40, `展开的待办卡片左右各缩 20px（差 ${card?.dw}px）`)
  assert(card && card.bottom > 0, `卡片下沿仍钻进输入框背后（${card?.bottom}px）`)
  await page.screenshot({ path: path.join(SHOTS, 'todo-card-430.png') })
  await page.locator('.todo-hd.open').click()
  await page.waitForTimeout(200)

  // ④b 桌面正在被操作：窄档也不能退成泛泛的「工作中」——
  //     那是**安全相关**的信号（模型正在动你的桌面），只是把进行语气去掉。
  await page.evaluate(() => {
    window.__dispatch({ event_type: 'tool_run_start', session_id: 'probe', run_id: 'main-1', id: 'cmp-1',
      name: 'computer_left_click', arguments: '{}' })
  })
  await page.evaluate(() => window.__setW(430))
  await page.waitForTimeout(150)
  const desk = await page.evaluate(MEASURE)
  assert(desk.shortShown && desk.shortText === '操作桌面',
    `桌面操作中，窄档文案保留「操作桌面」（实际「${desk.shortText}」）`)
  assert(desk.barLines === 1 && desk.rowOverflow <= 1,
    `桌面操作中，窄档仍是一行且不溢出（行盒=${desk.barLines} / 溢出=${desk.rowOverflow}）`)
  await page.screenshot({ path: path.join(SHOTS, 'desktop-control-430.png') })
  await page.evaluate(() => {
    window.__dispatch({ event_type: 'tool_run_end', session_id: 'probe', run_id: 'main-1', id: 'cmp-1',
      name: 'computer_left_click', result: 'ok' })
  })
  await page.waitForTimeout(120)

  // 用户截图里的那一版（中栏 ~430px）单独留一张全图给人工复核
  await page.evaluate(() => window.__setW(430))
  await page.waitForTimeout(150)
  await page.screenshot({ path: path.join(SHOTS, 'reported-430.png') })

  await browser.close()
  console.log(`\n[verify] 运行状态条窄档通过（${pass} 项断言）· 截图 ${SHOTS}`)
  // 显式收尾：vite 子进程会让进程悬着（表现为「断言全过但脚本不退出」）
  cleanup()
  process.exit(0)
}

main().catch((e) => {
  console.error('\nFAIL', e?.message || e)
  if (stderr.trim()) console.error('--- vite stderr ---\n' + stderr.trim().split('\n').slice(-12).join('\n'))
  cleanup()
  process.exit(exitCodeOf(e))
})
