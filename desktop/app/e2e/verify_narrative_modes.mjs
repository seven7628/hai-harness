#!/usr/bin/env node
// 会话转录的两个回归（真实 Narrative + 生产 CSS）：
//
// A. 极简档（narrative_density=minimal）
//    · 运行时默认**收起**：只有一行 Working + 时钟 + 活动指示器（环 + 正在做什么），
//      不渲染工作盒正文；
//    · 点一下头展开 → 就是简洁档的 LivePanel 展开态（同一份正文 DOM，同一套头）；
//    · 再点收起；跑完（AgentEnd）后与简洁档一样落成 Worked 行，点开读全过程。
//    · 简洁档自身不变：运行时仍默认展开，头不是折叠按钮。
//
// B. 上滑看历史时加载更早的滚动锚定
//    · 用户滚到半途（不是贴底）→ 加载历史（前插一页块）→ 正在看的那一轮
//      必须停在**同一像素位置**，不能跳回底部，也不能偏移；
//    · 连续两页前插都要稳（第二页不能退回到第一次补偿前的位置）；
//    · 底部追加新内容时锚点仍不动。
//
// 用法：cd desktop/app && node e2e/verify_narrative_modes.mjs
// 退出码：全通过 0；断言失败 1；前置不满足 2。
import { chromium } from 'playwright'
import { freePort, waitHttp, waitProbePage, exitCodeOf } from './_serve.mjs'
import { spawn } from 'child_process'
import path from 'path'
import fs from 'fs'
import { fileURLToPath } from 'url'

const __dirname = path.dirname(fileURLToPath(import.meta.url))
const APP = path.resolve(__dirname, '..')
const PORT = Number(process.env.PORT) || await freePort()
const SHOTS = path.join(__dirname, '_narrative_modes_shots')
const PROBE_DIR = path.join(__dirname, '_narrativeprobe_run')

let pass = 0
const ok = (m) => { pass++; console.log(`  ✅ ${m}`) }
const assert = (cond, m) => { if (!cond) throw new Error(`断言失败: ${m}`); ok(m) }

fs.rmSync(SHOTS, { recursive: true, force: true })
fs.mkdirSync(SHOTS, { recursive: true })
fs.mkdirSync(PROBE_DIR, { recursive: true })
fs.writeFileSync(path.join(PROBE_DIR, 'index.html'),
  '<!doctype html><html lang="zh-CN" data-theme="ink" data-skin="runtime"><head><meta charset="utf-8">'
  + '<title>narrative modes probe</title></head><body><div id="root"></div>'
  + '<script type="module" src="./main.tsx"></script></body></html>')

fs.writeFileSync(path.join(PROBE_DIR, 'main.tsx'), `
import { createRoot } from 'react-dom/client'
import Narrative from '../../src/components/Narrative'
import { useAppStore, dispatchEvent, hydrateCheckpoint, DEFAULT_SETTINGS } from '../../src/store/useAppStore'
import '../../src/index.css'
import '../../src/runtime-palette.css'
import '../../src/runtime-skin.css'

document.documentElement.setAttribute('data-skin', 'runtime')
document.documentElement.setAttribute('data-theme', 'ink')

const SID = 'probe-minimal'
window.__store = useAppStore
window.__hydrate = hydrateCheckpoint
window.__ev = (o) => dispatchEvent({ session_id: SID, timestamp: Date.now(), ...o })
window.__setDensity = (d) => useAppStore.setState((s) => ({ settings: { ...s.settings, narrative_density: d } }))

useAppStore.setState({
  workspace: '/mock/proj',
  activeSessionId: SID,
  bridgeStatus: 'running',
  settings: { ...DEFAULT_SETTINGS, narrative_density: 'concise', theme: 'dark' },
  projects: [{ path: '/mock/proj', sessions: [{ id: SID, title: '探针' }] }],
  sessions: [{ id: SID, title: '探针' }],
  views: {},
  blocks: [],
  runNodes: [],
  runEnded: true,
  approvals: [],
  questions: [],
  todos: [],
  pendingQueue: [],
  diffs: [],
  streaming: false,
  usage: { input: 0, output: 0, cacheRead: 0, cacheWrite: 0, reasoning: 0 },
  turns: [],
  costUsd: 0,
  toolStartTs: {},
  // 探针没有 bridge：拦截分页请求（历史前插由测试直接写 store 模拟响应）。
  loadOlderBlocks: () => {},
  loadAgentHistory: () => {},
})

function App() {
  return (
    <div style={{ display: 'flex', height: '100vh', width: '100vw', minHeight: 0 }}>
      <Narrative />
    </div>
  )
}
createRoot(document.getElementById('root')!).render(<App />)
`)

fs.writeFileSync(path.join(PROBE_DIR, 'vite.config.mts'), `
import { defineConfig } from 'vite'
import react from '@vitejs/plugin-react'
import path from 'path'
const APP = path.resolve(__dirname, '../..')
export default defineConfig({ root: APP, plugins: [react()], cacheDir: path.join(__dirname, '.vite'), server: { fs: { allow: [APP] } } })
`)

const URL_BASE = `http://localhost:${PORT}/e2e/_narrativeprobe_run/index.html`
const server = spawn('node', [path.join(APP, 'node_modules', 'vite', 'bin', 'vite.js'), '--port', String(PORT), '--strictPort', '--config', path.join(PROBE_DIR, 'vite.config.mts')], { cwd: APP, stdio: 'pipe' })
let stderr = ''
server.stderr.on('data', (d) => { stderr += String(d) })
const cleanup = () => {
  if (!process.env.KEEP_PROBE) try { server.kill('SIGTERM') } catch { /* 已退出 */ }
  if (!process.env.KEEP_PROBE) try { fs.rmSync(PROBE_DIR, { recursive: true, force: true }) } catch { /* 忽略 */ }
}
process.on('exit', cleanup)

const snapMin = (page) => page.evaluate(() => {
  const turn = document.querySelector('.rt-turn')
  const live = document.querySelector('.cy-live')
  const head = document.querySelector('.cy-live-head')
  const btn = document.querySelector('.cy-live-head-btn')
  const body = document.querySelector('.rt-work-body')
  const ring = document.querySelector('.cy-live .activity-ring')
  const act = document.querySelector('.cy-live .lv-act-text')
  const worked = document.querySelector('.rt-workbox .rt-act, .rt-turn > .rt-act')
  return {
    density: turn?.getAttribute('data-density') ?? null,
    open: turn?.getAttribute('data-open') ?? null,
    live: !!live,
    headTag: head?.tagName.toLowerCase() ?? null,
    headBtn: !!btn,
    ariaExpanded: btn?.getAttribute('aria-expanded') ?? null,
    body: !!body,
    bodyChildren: body ? body.querySelectorAll('.rt-turn-in > *').length : 0,
    ringState: ring?.getAttribute('data-state') ?? null,
    actText: (act?.textContent ?? '').trim(),
    worked: worked ? (worked.textContent ?? '').trim().slice(0, 80) : null,
  }
})

async function runMinimal(browser) {
  const page = await browser.newPage({ viewport: { width: 1000, height: 760 } })
  page.on('pageerror', (e) => console.error('[pageerror]', e.message))
  await page.goto(URL_BASE, { waitUntil: 'domcontentloaded' })
  await page.waitForSelector('.narrative', { timeout: 20000 })

  // 一场正在跑的主 run：agent_start → 运行中的 bash（python）调用。
  await page.evaluate(() => {
    window.__ev({ event_type: 'user_inputs_consumed', user_texts: ['跑一下测试'] })
    window.__ev({ event_type: 'agent_start', run_id: 'run-min', index: 0, content: '跑测试', model: 'deepseek-v4' })
    window.__ev({
      event_type: 'tool_run_start', run_id: 'run-min', id: 'call-min-1', name: 'bash',
      arguments: JSON.stringify({ command: 'python3 -m pytest -q' }),
    })
  })
  await page.waitForSelector('.cy-live', { timeout: 15000 })
  await page.waitForTimeout(300)

  // ① 简洁档（基线）：运行时默认展开，头不是折叠按钮
  const concise = await snapMin(page)
  assert(concise.density === 'concise', `简洁档 data-density=concise（实际 ${concise.density}）`)
  assert(concise.live && concise.body, '简洁档运行时默认展开（LivePanel + 正文）')
  assert(concise.headTag === 'div' && !concise.headBtn, '简洁档的 LivePanel 头是静止标题行，不是折叠按钮')
  assert(concise.bodyChildren > 0, `简洁档展开正文有内容（${concise.bodyChildren} 段）`)
  const conciseBodyChildren = concise.bodyChildren
  await page.screenshot({ path: path.join(SHOTS, 'concise-live.png') })

  // ② 切到极简档：同一场运行立刻收成一行，只留 Working + 活动指示器
  await page.evaluate(() => window.__setDensity('minimal'))
  await page.waitForSelector('.rt-turn[data-density="minimal"] .cy-live-head-btn', { timeout: 10000 })
  await page.waitForTimeout(250)
  const min = await snapMin(page)
  assert(min.density === 'minimal', `极简档 data-density=minimal（实际 ${min.density}）`)
  assert(min.live && min.headBtn && min.ariaExpanded === 'false', '极简档运行时默认收起（头是 aria-expanded=false 的按钮）')
  assert(!min.body, '极简档收起的运行盒不渲染正文（.rt-work-body 不存在）')
  assert(min.open == null, '极简档收起时轮上无 data-open')
  assert(min.ringState === 'running', `收起的一行仍显示活动环（状态=${min.ringState}）`)
  assert(min.actText.length > 0, `收起的一行仍显示正在做什么（「${min.actText}」）`)
  await page.screenshot({ path: path.join(SHOTS, 'minimal-live-collapsed.png') })

  // ③ 点开 → 就是简洁档的展开视图
  await page.click('.cy-live-head-btn')
  await page.waitForSelector('.cy-live .rt-work-body', { timeout: 10000 })
  await page.waitForTimeout(200)
  const expanded = await snapMin(page)
  assert(expanded.headBtn && expanded.ariaExpanded === 'true', '点开后头是 aria-expanded=true')
  assert(expanded.body && expanded.bodyChildren === conciseBodyChildren,
    `展开正文与简洁档同一份（段数 ${expanded.bodyChildren} vs ${conciseBodyChildren}）`)
  assert(expanded.open === '1', '展开后轮上有 data-open=1')
  await page.screenshot({ path: path.join(SHOTS, 'minimal-live-expanded.png') })

  // ④ 再点收起
  await page.click('.cy-live-head-btn')
  await page.waitForTimeout(200)
  const collapsedAgain = await snapMin(page)
  assert(!collapsedAgain.body && collapsedAgain.ariaExpanded === 'false', '再点一下收回到一行')

  // ⑤ 交卷后：极简档与简洁档一样落成 Worked 行；点开仍是简洁档展开态
  await page.evaluate(() => {
    window.__ev({ event_type: 'tool_run_end', run_id: 'run-min', id: 'call-min-1', name: 'bash', result: '3 passed', is_error: false })
    window.__ev({ event_type: 'agent_end', run_id: 'run-min', finish_reason: 'end', model: 'deepseek-v4' })
  })
  await page.waitForSelector('.rt-turn > .rt-act', { timeout: 15000 })
  await page.waitForTimeout(250)
  const settled = await snapMin(page)
  assert(!settled.live, 'AgentEnd 后不再显示 Working 面板')
  assert(settled.worked && /Worked/.test(settled.worked), `交卷后是 Worked 行（「${settled.worked}」）`)
  assert(!settled.body, '交卷后默认收起（无正文）')
  await page.click('.rt-turn > .rt-act')
  await page.waitForSelector('.rt-workbox .rt-work-body', { timeout: 10000 })
  const settledOpen = await snapMin(page)
  assert(settledOpen.body && settledOpen.bodyChildren > 0, '点开 Worked 行读全过程（与简洁档同一盒子）')

  await page.close()
}

const boxText = (i, prefix) => `${prefix}-U-${String(i).padStart(4, '0')}｜历史消息定位回归 ${prefix} ${i}`
const blocksPage = (startId, count, prefix) => {
  const out = []
  let id = startId
  for (let i = 0; i < count; i++) {
    out.push({
      kind: 'user', id: id++, text: boxText(i, prefix),
    })
    out.push({
      kind: 'assistant', id: id++, text: `回答 ${prefix}-${i}：这一段用于把转录撑到可滚动的长度，方便验证上滑历史时的滚动锚定是否精确。`,
      streaming: false, thinking: '',
    })
  }
  return out
}

async function runHistoryAnchor(browser) {
  const page = await browser.newPage({ viewport: { width: 1000, height: 760 } })
  page.on('pageerror', (e) => console.error('[pageerror]', e.message))
  await page.goto(URL_BASE, { waitUntil: 'domcontentloaded' })
  await page.waitForSelector('.narrative', { timeout: 20000 })

  // 首屏 = 40 轮（80 块，id 1000..1079）；更早还有两页（各 20 轮）。
  await page.evaluate(() => {
    window.__setDensity('concise')
    const blocks = []
    let id = 1000
    for (let i = 0; i < 40; i++) {
      blocks.push({ kind: 'user', id: id++, text: `HIST-U-${String(i).padStart(4, '0')}｜首屏历史定位 ${i}` })
      blocks.push({ kind: 'assistant', id: id++, text: `首屏回答 ${i}：这一段用于撑开滚动高度，验证加载更早时用户正在看的内容不会跳走。`, streaming: false, thinking: '' })
    }
    window.__hydrate('probe-minimal', { blocks, run_nodes: [], turns: [], todos: [], diffs: [] }, undefined, {
      blocksTotal: 1940, blocksCursor: 1000, blocksHasMore: true,
    })
  })
  await page.waitForSelector('.narrative .rt-turn', { timeout: 15000 })
  await page.waitForTimeout(500)

  const initial = await page.evaluate(() => {
    const n = document.querySelector('.narrative')
    return { top: n.scrollTop, max: n.scrollHeight - n.clientHeight, turns: n.querySelectorAll('.rt-turn').length }
  })
  assert(initial.turns === 40, `首屏渲染 40 轮（实际 ${initial.turns}）`)
  assert(initial.max > 1500, `首屏可滚动（max=${Math.round(initial.max)}px）`)

  // 真实滚轮上滑（建立用户手势 → 离开贴底），停在半途。
  const nb = await page.locator('.narrative').boundingBox()
  await page.mouse.move(nb.x + nb.width / 2, nb.y + nb.height / 2)
  for (let i = 0; i < 9; i++) {
    await page.mouse.wheel(0, -260)
    await page.waitForTimeout(35)
  }
  await page.waitForTimeout(300)

  // 用户气泡在 .rt-turn 之外（Narrative 先 push turn.user，再 push 轮盒），
  // 所以锚点找 .msg.user：它带 key=b.id，前插历史时 DOM 节点保留、位置可精确对齐。
  const pickAnchor = () => page.evaluate(() => {
    const n = document.querySelector('.narrative')
    const nr = n.getBoundingClientRect()
    for (const el of n.querySelectorAll('.msg.user')) {
      const r = el.getBoundingClientRect()
      if (r.top < nr.top + 20 || r.bottom > nr.bottom - 20) continue
      const m = /HIST-U-\d{4}/.exec(el.textContent || '')
      if (!m) continue
      return { marker: m[0], top: r.top, scrollTop: n.scrollTop, max: n.scrollHeight - n.clientHeight }
    }
    return null
  })
  const anchorOf = (marker) => page.evaluate((mk) => {
    const n = document.querySelector('.narrative')
    const t = [...n.querySelectorAll('.msg.user')].find((el) => (el.textContent || '').includes(mk))
    if (!t) return null
    return { top: t.getBoundingClientRect().top, scrollTop: n.scrollTop, max: n.scrollHeight - n.clientHeight }
  }, marker)

  const before = await pickAnchor()
  assert(!!before, '上滑后能找到视口内用于定位的用户消息')
  assert(before.scrollTop < before.max - 200, `处于非贴底阅读态（top=${Math.round(before.scrollTop)} / max=${Math.round(before.max)}）`)

  // 第一页前插（id 800..999）
  await page.evaluate((older) => {
    window.__store.setState((s) => {
      const v = s.views['probe-minimal']
      const nb = [...older, ...s.blocks]
      return {
        blocks: nb,
        blocksCursor: 800,
        blocksTotal: 1940,
        blocksHasMore: true,
        views: { ...s.views, 'probe-minimal': { ...v, blocks: nb, blocksCursor: 800, blocksHasMore: true } },
      }
    })
  }, blocksPage(800, 20, 'PAGE1'))
  await page.waitForFunction((n) => document.querySelectorAll('.narrative .rt-turn').length >= n, 60, { timeout: 10000 })
  await page.waitForTimeout(250)
  const after1 = await anchorOf(before.marker)
  assert(!!after1, '第一页前插后锚点消息仍在 DOM 里')
  const delta1 = after1.top - before.top
  assert(Math.abs(delta1) <= 2, `第一页前插后正在看的内容不位移（Δtop=${delta1.toFixed(1)}px）`)
  assert(after1.scrollTop > before.scrollTop + 500, `scrollTop 按前插高度补偿（${Math.round(before.scrollTop)} → ${Math.round(after1.scrollTop)}）`)
  assert(after1.max - after1.scrollTop > 120, '没有跳到底部（仍然停在原来的阅读位置）')

  // 第二页前插（id 600..799）：补偿必须从第一页补偿后的位置继续算
  await page.evaluate((older) => {
    window.__store.setState((s) => {
      const v = s.views['probe-minimal']
      const nb = [...older, ...s.blocks]
      return {
        blocks: nb,
        blocksCursor: 600,
        blocksHasMore: true,
        views: { ...s.views, 'probe-minimal': { ...v, blocks: nb, blocksCursor: 600, blocksHasMore: true } },
      }
    })
  }, blocksPage(600, 20, 'PAGE2'))
  await page.waitForFunction((n) => document.querySelectorAll('.narrative .rt-turn').length >= n, 80, { timeout: 10000 })
  await page.waitForTimeout(250)
  const after2 = await anchorOf(before.marker)
  assert(!!after2, '第二页前插后锚点消息仍在 DOM 里')
  const delta2 = after2.top - before.top
  assert(Math.abs(delta2) <= 2, `第二页前插后仍停在原位（相对初始 Δtop=${delta2.toFixed(1)}px）`)
  assert(after2.scrollTop > after1.scrollTop + 500, `第二页继续补偿（${Math.round(after1.scrollTop)} → ${Math.round(after2.scrollTop)}）`)

  // 底部追加新内容：上方阅读位置不能动
  await page.evaluate(() => {
    window.__store.setState((s) => {
      const v = s.views['probe-minimal']
      const extra = [
        { kind: 'user', id: 5000, text: '底部追加-新消息' },
        { kind: 'assistant', id: 5001, text: '底部追加-回复', streaming: false, thinking: '' },
      ]
      const nb = [...s.blocks, ...extra]
      return { blocks: nb, views: { ...s.views, 'probe-minimal': { ...v, blocks: nb } } }
    })
  })
  await page.waitForFunction((n) => document.querySelectorAll('.narrative .rt-turn').length >= n, 81, { timeout: 10000 })
  await page.waitForTimeout(250)
  const afterAppend = await anchorOf(before.marker)
  const deltaAppend = afterAppend.top - before.top
  assert(Math.abs(deltaAppend) <= 2, `底部追加新内容时阅读位置不动（Δtop=${deltaAppend.toFixed(1)}px）`)

  await page.screenshot({ path: path.join(SHOTS, 'history-anchored.png') })
  await page.close()
}

try {
  await waitHttp(URL_BASE, { child: server })
  await waitProbePage(URL_BASE, { marker: 'narrative modes probe', child: server, probe: 'verify_narrative_modes' })
  const browser = await chromium.launch({ headless: true, channel: 'chrome' })
  try {
    console.log('— A. 极简档 —')
    await runMinimal(browser)
    console.log('— B. 上滑看历史 + 加载更早 —')
    await runHistoryAnchor(browser)
  } finally {
    await browser.close()
  }
  console.log(`\n[verify] 会话极简档 / 历史滚动锚定通过（${pass} 项断言）· 截图 ${SHOTS}`)
  // 显式收尾：vite 子进程会让事件循环悬着（表现成「断言全过但脚本不退出」）。
  cleanup()
  process.exit(0)
} catch (e) {
  console.error('\n❌', e instanceof Error ? e.message : e)
  if (stderr) console.error(stderr.slice(-1200))
  cleanup()
  process.exit(exitCodeOf(e))
}
