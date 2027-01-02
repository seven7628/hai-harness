#!/usr/bin/env node
// 输入框底部工具条（.row2）的**窄档**验收（2027-01 用户报障）。
//
// 报障：右栏占大半屏、中栏被挤到 ~450px 时，底部这一行（模式 / 智能体 / 模型 /
// Effort / 能力 / ctx / 附件 / 发送）仍然是完整文案，整行横向溢出：ctx、附件、
// 发送钮被顶到输入框框外、被右栏裁掉（截图里发送钮只剩一半）。
//
// 根因：容器查询阈值写的是 430px，但完整文案在 runtime 皮肤下实测要 ~705px
// （composer 自身宽度），composer 最宽也只有 752px（composer-wrap 800 - 48 内距）。
// 430–705 之间没有任何让位规则，整行只能溢出。
//
// 修法（index.css + runtime-skin.css，都在 .composer 这个 inline-size 容器上）：
//   · ≤720px：模式 / 智能体 / 模型 / Effort 收成 30×30 图标按钮，能力只留图标+数量；
//   · ≤340px：能力与 ctx 环让位、按钮 28px（中栏下限 300px → composer 252px 仍不溢出）；
//   · 宽档只有模型名收缩（长模型名省略号），多出服务档位 / 话筒（.row2.dense）时才
//     允许模式 / 智能体 / Effort / 能力跟着收成省略号兜底。
//
// 本脚本判的是**真渲染**（真 Composer + 真皮肤 + 真 store）：
//   ① 252–752px 每一档：row2 / 右组不横向溢出，发送钮在框内且贴右，控件互不重叠；
//   ② 窄档（≤720）是图标按钮（30×30、标签隐藏），模型 chip 有图标（不是空盒子）；
//   ③ 宽档（>720）恢复完整文案（模式/Effort/能力 标签可见）；
//   ④ 极窄（≤340）能力与 ctx 让位；
//   ⑤ 加开「服务档位 + 话筒」（最挤的组合）后所有宽度仍然不溢出、不重叠；
//   ⑥ 下拉菜单在窄档仍能打开（chip 不能为了截断去写 overflow:hidden）。
//
// 用法：cd desktop/app && node e2e/verify_composer_narrow.mjs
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
const SHOTS = path.join(__dirname, '_composer_narrow_shots')
const REPORT = process.env.REPORT === '1'
const PROBE_DIR = path.join(__dirname, `_composer_narrow_probe_${process.pid}`)

let pass = 0
const ok = (m) => { pass++; console.log(`  ✅ ${m}`) }
const assert = (cond, m) => { if (!cond) throw new Error(`断言失败: ${m}`); ok(m) }

// —— 探针页：真 Composer + 真 index.css / runtime 皮肤（跑完删除）——
fs.mkdirSync(PROBE_DIR, { recursive: true })
fs.writeFileSync(path.join(PROBE_DIR, 'index.html'),
  '<!doctype html><html lang="zh-CN" data-theme="ink" data-skin="runtime"><head><meta charset="utf-8">'
  + '<title>composer narrow probe</title></head><body><div id="root"></div>'
  + '<script type="module" src="./main.tsx"></script></body></html>')

fs.writeFileSync(path.join(PROBE_DIR, 'main.tsx'), `
import { createRoot } from 'react-dom/client'
import { useState } from 'react'
import Composer from '../../src/components/Composer'
import { useAppStore, dispatchEvent } from '../../src/store/useAppStore'
import '../../src/index.css'
import '../../src/runtime-palette.css'
import '../../src/runtime-skin.css'
import '../../src/runtime-tokens.css'

document.documentElement.setAttribute('data-skin', 'runtime')
document.documentElement.setAttribute('data-theme', 'ink')

const WS = '/tmp/composer-narrow-probe-ws'
;(window as unknown as { __store: unknown }).__store = useAppStore

const q = new URLSearchParams(location.search)
const initial = Number(q.get('w')) || 760

function Probe() {
  const [w, setW] = useState(initial)
  ;(window as unknown as { __setW: (n: number) => void }).__setW = setW
  return (
    <div style={{ minHeight: '100vh', display: 'flex', flexDirection: 'column', background: 'var(--bg)' }}>
      <div style={{ flex: '1 1 auto' }} />
      <div style={{ width: w, margin: '0 auto' }}>
        <div className="center" style={{ height: 'auto' }}>
          <Composer />
        </div>
      </div>
    </div>
  )
}
createRoot(document.getElementById('root')!).render(<Probe />)

// 最挤的组合开关：服务档位 chip + 话筒（都需要端点/设置在场才会渲染）。
;(window as unknown as { __setStress: (on: boolean) => void }).__setStress = (on) => {
  const st = useAppStore.getState()
  const prov = (st.settings.provider as { active?: string }).active ?? ''
  if (on) {
    useAppStore.setState({
      modelServiceTiers: { ...st.modelServiceTiers, [prov]: { ...(st.modelServiceTiers[prov] ?? {}), [st.model]: ['auto', 'flex', 'priority'] } },
      settings: { ...st.settings, stt: { enabled: true, base_url: 'http://127.0.0.1:8000/v1', model: 'Qwen3-ASR', api_key: 'k' } } as never,
    })
  } else {
    useAppStore.setState({
      modelServiceTiers: {},
      settings: { ...st.settings, stt: { enabled: false } } as never,
    })
  }
}

// 真实启动路径（mock transport）+ 建会话 + 跑一轮（运行条 + 待办都要在，跟报障截图同态）。
void (async () => {
  await useAppStore.getState().start(WS)
  await useAppStore.getState().newSession()
  const t0 = Date.now()
  while (!useAppStore.getState().activeSessionId && Date.now() - t0 < 5000) await new Promise((r) => setTimeout(r, 50))
  const SID = useAppStore.getState().activeSessionId!
  const START = Date.now() - 39000
  const ev = (o: Record<string, unknown>) => dispatchEvent({ session_id: SID, ...o } as never)
  ev({ event_type: 'agent_start', run_id: 'main-1', index: 0, content: '主任务', model: 'deepseek-v4', timestamp: START })
  ev({ event_type: 'tool_run_start', run_id: 'main-1', id: 'b1', name: 'bash', arguments: '{"command":"mkdir -p .trash"}', timestamp: START })
  const todos = ['核对 Hello 音频', '统一第四页单词表', '修正 smile/hell 配对', '补第五页跟读提示', '复核第九页无语音提示']
    .map((title, i) => ({ id: 't' + (i + 1), title, done: i < 2 }))
  ev({ event_type: 'tool_run_start', run_id: 'main-1', id: 'm-todo-1', name: 'todo_add', arguments: '{}', timestamp: START })
  ev({ event_type: 'tool_run_end', run_id: 'main-1', id: 'm-todo-1', name: 'todo_add', result: 'ok', todos, timestamp: START })
  await new Promise((r) => setTimeout(r, 300))
  ;(window as unknown as { __ready: boolean }).__ready = true
})()
`)

fs.writeFileSync(path.join(PROBE_DIR, 'vite.config.mts'), `
import { defineConfig } from 'vite'
import react from '@vitejs/plugin-react'
import tailwindcss from '@tailwindcss/vite'
import path from 'path'
const APP = path.resolve(__dirname, '../..')
export default defineConfig({ root: APP, plugins: [react(), tailwindcss()], cacheDir: path.join(__dirname, '.vite'), server: { fs: { allow: [APP] } } })
`)

const URL_BASE = `http://localhost:${PORT}/e2e/${path.basename(PROBE_DIR)}/index.html`
const server = spawn('node', [path.join(APP, 'node_modules', 'vite', 'bin', 'vite.js'), '--port', String(PORT), '--strictPort', '--config', path.join(PROBE_DIR, 'vite.config.mts')], { cwd: APP, stdio: 'pipe' })
let stderr = ''
server.stderr.on('data', (d) => { stderr += String(d) })
const cleanup = () => {
  if (!process.env.KEEP_PROBE) try { server.kill('SIGTERM') } catch { /* 已退出 */ }
  if (!process.env.KEEP_PROBE) try { fs.rmSync(PROBE_DIR, { recursive: true, force: true }) } catch { /* 忽略 */ }
}
process.on('exit', cleanup)

// 量这一行：溢出 / 发送钮位置 / 控件重叠 / 窄档形态。
const MEASURE = () => {
  const R = (el) => { if (!el) return null; const b = el.getBoundingClientRect(); return { x: +b.x.toFixed(1), r: +b.right.toFixed(1), y: +b.y.toFixed(1), b: +b.bottom.toFixed(1), w: +b.width.toFixed(1), h: +b.height.toFixed(1) } }
  const shown = (el) => !!el && getComputedStyle(el).display !== 'none' && el.getBoundingClientRect().width > 0
  const composer = document.querySelector('.composer')
  const row2 = document.querySelector('.composer .row2')
  const right = document.querySelector('.composer .row2-right')
  const send = document.querySelector('.composer .send-btn')
  const mode = document.querySelector('.composer .mode-chip')
  const agent = document.querySelector('.composer .agent-pick-chip')
  const model = document.querySelector('.composer .row2-right .model-chip:not(.effort-chip)')
  const effort = document.querySelector('.composer .effort-chip')
  const caps = document.querySelector('.composer .caps-btn')
  const ctx = document.querySelector('.composer .ctx-wrap')
  const cr = R(composer)
  const cs = getComputedStyle(row2)
  const padR = parseFloat(cs.paddingRight)
  const sr = R(send)
  // 同一行里可见控件的两两重叠（含子项溢出到别人身上的情况用真实盒判断）
  const items = [
    ['mode', mode], ['agent', agent],
    ...(right ? [...right.children].map((el, i) => [el.className || `r${i}`, el]) : []),
  ].filter(([, el]) => shown(el)).map(([name, el]) => ({ name, ...R(el) }))
  const overlap = []
  for (let i = 0; i < items.length; i++) for (let j = i + 1; j < items.length; j++) {
    const a = items[i], b = items[j]
    if (a.x < b.r - 0.5 && b.x < a.r - 0.5 && a.y < b.b - 0.5 && b.y < a.b - 0.5) overlap.push(`${a.name}∩${b.name}`)
  }
  const modelSpark = model?.querySelector('.spark')
  return {
    composerW: cr.w,
    row2Overflow: row2.scrollWidth - row2.clientWidth,
    rightOverflow: right.scrollWidth - right.clientWidth,
    sendInside: !!sr && sr.r <= cr.r + 0.5 && sr.x >= cr.x - 0.5,
    sendPinned: !!sr && Math.abs(sr.r - (cr.r - padR)) < 1.5,
    overlap,
    modeW: R(mode)?.w, modeH: R(mode)?.h,
    effortW: R(effort)?.w,
    agentW: R(agent)?.w,
    modelW: R(model)?.w,
    modeLabelShown: shown(mode?.querySelector('.chip-full-label')),
    modelSparkShown: shown(modelSpark),
    capsShown: shown(caps),
    ctxShown: shown(ctx),
    chipOverflow: model ? getComputedStyle(model).overflow : null,
    docScrollOverflow: document.documentElement.scrollWidth - document.documentElement.clientWidth,
  }
}

async function main() {
  fs.rmSync(SHOTS, { recursive: true, force: true })
  fs.mkdirSync(SHOTS, { recursive: true })
  await waitHttp(URL_BASE, { child: server })
  await waitProbePage(URL_BASE, { marker: 'composer narrow probe', child: server, probe: 'verify_composer_narrow' })

  const browser = await chromium.launch({ headless: true, channel: 'chrome' })
  const page = await browser.newPage({ viewport: { width: 1400, height: 700 } })
  page.on('pageerror', (e) => console.error('[pageerror]', e.message))
  await page.goto(URL_BASE, { waitUntil: 'domcontentloaded' })
  await page.waitForFunction('window.__ready === true', null, { timeout: 20000 })
  await page.waitForSelector('.composer', { timeout: 10000 })

  // 外框宽度 = 中栏宽度（composer = 外框 - 左右各 24px 内距；最宽 800 - 48 = 752）。
  // 覆盖：中栏下限 300（composer 252）→ 报障截图 ~495（composer 447）→ 阈值两侧 → 最宽。
  const widths = [300, 320, 340, 350, 380, 420, 450, 480, 495, 520, 560, 600, 660, 700, 720, 740, 760, 780, 800, 840]
  const seen = []
  for (const w of widths) {
    await page.evaluate((n) => window.__setW(n), w)
    await page.waitForTimeout(110)
    const m = await page.evaluate(MEASURE)
    seen.push({ w, ...m })
    await page.screenshot({ path: path.join(SHOTS, `composer-${w}.png`) })
    console.log(`  ${String(w).padStart(3)}px → composer ${String(m.composerW).padStart(5)} · row2 溢出 ${m.row2Overflow} / 右组 ${m.rightOverflow}`
      + ` · send 内=${m.sendInside ? 'Y' : 'n'} 贴右=${m.sendPinned ? 'Y' : 'n'} · mode ${m.modeW}x${m.modeH}`
      + ` · 标签=${m.modeLabelShown ? 'Y' : 'n'} spark=${m.modelSparkShown ? 'Y' : 'n'} caps=${m.capsShown ? 'Y' : 'n'} ctx=${m.ctxShown ? 'Y' : 'n'}`
      + ` · 重叠=${m.overlap.length ? m.overlap.join(',') : '—'}`)
  }
  if (REPORT) { await browser.close(); console.log('[report] 只截图，未判定'); return }

  // ① 任何宽度：不溢出、发送钮在框内且贴右、控件不重叠
  for (const m of seen) {
    assert(m.row2Overflow <= 1, `${m.w}px（composer ${m.composerW}）：底部行不横向溢出（${m.row2Overflow}px）`)
    assert(m.rightOverflow <= 1, `${m.w}px（composer ${m.composerW}）：右组不横向溢出（${m.rightOverflow}px）`)
    assert(m.sendInside, `${m.w}px（composer ${m.composerW}）：发送钮在输入框内`)
    assert(m.sendPinned, `${m.w}px（composer ${m.composerW}）：发送钮贴右（padding 内沿）`)
    assert(m.overlap.length === 0, `${m.w}px（composer ${m.composerW}）：控件不重叠（${m.overlap.join(',')}）`)
    assert(m.docScrollOverflow <= 1, `${m.w}px：页面不横向溢出`)
  }

  // ② 窄档（composer ≤720）：模式/Effort/智能体/模型都是 30×30 图标按钮，标签隐藏；
  //    模型 chip 必须有图标（runtime 皮肤默认把 ✦ 藏了，窄档不放回来就是空盒子）
  const narrow = seen.filter((m) => m.composerW <= 720)
  for (const m of narrow) {
    assert(!m.modeLabelShown, `${m.w}px：窄档模式 chip 只留图标（标签隐藏）`)
    assert(m.modeW <= 32 && m.modeH >= 26 && m.modeH <= 32, `${m.w}px：模式图标按钮约 30×30（${m.modeW}×${m.modeH}）`)
    assert(m.effortW <= 32, `${m.w}px：Effort 图标按钮 ≤32px（${m.effortW}）`)
    assert(m.agentW <= 32, `${m.w}px：智能体图标按钮 ≤32px（${m.agentW}）`)
    assert(m.modelW <= 32, `${m.w}px：模型图标按钮 ≤32px（${m.modelW}）`)
    assert(m.modelSparkShown, `${m.w}px：模型 chip 窄档显示 ✦ 图标（不是空盒子）`)
  }

  // ③ 宽档（composer >720）：恢复完整文案
  const wide = seen.filter((m) => m.composerW > 720)
  assert(wide.length > 0, '覆盖到宽档（composer >720）')
  for (const m of wide) {
    assert(m.modeLabelShown, `${m.w}px（composer ${m.composerW}）：宽档模式 chip 显示完整标签`)
  }

  // ④ 极窄（composer ≤340）：能力入口与 ctx 环让位
  const tiny = seen.filter((m) => m.composerW <= 340)
  assert(tiny.length > 0, '覆盖到极窄档（composer ≤340）')
  for (const m of tiny) {
    assert(!m.capsShown, `${m.w}px（composer ${m.composerW}）：极窄档能力入口让位`)
    assert(!m.ctxShown, `${m.w}px（composer ${m.composerW}）：极窄档 ctx 环让位`)
  }

  // ⑤ 最挤组合（服务档位 + 话筒）：所有宽度仍不溢出、不重叠
  await page.evaluate(() => window.__setStress(true))
  await page.waitForTimeout(250)
  for (const w of widths) {
    await page.evaluate((n) => window.__setW(n), w)
    await page.waitForTimeout(110)
    const m = await page.evaluate(MEASURE)
    assert(m.row2Overflow <= 1, `stress ${w}px：底部行不横向溢出（${m.row2Overflow}px）`)
    assert(m.rightOverflow <= 1, `stress ${w}px：右组不横向溢出（${m.rightOverflow}px）`)
    assert(m.sendInside && m.sendPinned, `stress ${w}px：发送钮在框内且贴右`)
    assert(m.overlap.length === 0, `stress ${w}px：控件不重叠（${m.overlap.join(',')}）`)
  }
  await page.screenshot({ path: path.join(SHOTS, 'stress-800.png') })
  await page.evaluate(() => window.__setStress(false))
  await page.waitForTimeout(200)

  // ⑥ 窄档下拉菜单仍能打开（chip 不能为了截断写 overflow:hidden）
  await page.evaluate(() => window.__setW(495))
  await page.waitForTimeout(150)
  const pop = await page.evaluate(() => {
    const chip = document.querySelector('.composer .row2-right .model-chip:not(.effort-chip)')
    const ov = chip ? getComputedStyle(chip).overflow : ''
    chip?.dispatchEvent(new MouseEvent('click', { bubbles: true }))
    return { ov }
  })
  await page.waitForTimeout(250)
  const popup = await page.evaluate(() => {
    const el = document.querySelector('.composer .row2-right .model-chip:not(.effort-chip) .popup.open')
    if (!el) return { exists: false }
    const b = el.getBoundingClientRect()
    return { exists: true, w: Math.round(b.width), h: Math.round(b.height), items: el.querySelectorAll('.mi').length, visible: b.top >= 0 && b.bottom <= innerHeight }
  })
  assert(pop.ov === 'visible', `窄档模型 chip overflow=visible（实际 ${pop.ov}）`)
  assert(popup.exists && popup.items > 0 && popup.visible, `窄档模型菜单可见可点（${popup.w}×${popup.h}，${popup.items} 项）`)

  // 报障场景（中栏 495 → composer 447）留一张全图给人工复核
  await page.keyboard.press('Escape')
  await page.mouse.click(10, 10)
  await page.evaluate(() => window.__setW(495))
  await page.waitForTimeout(200)
  await page.screenshot({ path: path.join(SHOTS, 'reported-495.png') })

  await browser.close()
  console.log(`\n[verify] 输入框底部工具条窄档通过（${pass} 项断言）· 截图 ${SHOTS}`)
  cleanup()
  process.exit(0)
}

main().catch((e) => {
  console.error('\nFAIL', e?.message || e)
  if (stderr.trim()) console.error('--- vite stderr ---\n' + stderr.trim().split('\n').slice(-12).join('\n'))
  cleanup()
  process.exit(exitCodeOf(e))
})
