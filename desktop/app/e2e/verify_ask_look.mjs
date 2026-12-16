#!/usr/bin/env node
// ask_user 提问面板「细节 pass」回归（84 审计 B1–B5 的钉死断言）。
//
// 背景：docs/agentic-ui/84-ask-audit.md 是设计审计（96 张截图 + computed style 实测）。
// 本脚本用真 CenterPanel + 真皮肤（data-skin=runtime）逐条钉住最容易回归的五件事：
//   B1 自由输入框的样式真的命中（.ask-body > input：有边框 / 高度 ≥30 / 内距 12）
//   B2 @container 两条断点在浏览器里存在（顶层 @container ask），≤620 预览折列、高度 10em
//   B3 卡片程序聚焦不画 focus-visible 环；用户正在 composer 打字时新提问不抢焦点
//   B4 选中一项后输入框不显示 label；随后打字不把选择冲掉
//   B5 confirm 的 danger:true 真的生效（危险按钮与安全版颜色/底色不同）+ reason 行
// 另外顺带钉住 M9（新批次自动展开）与 M10（分步模式也有跳过/全选）。
//
// 截图：SHOT_DIR=/abs/path node e2e/verify_ask_look.mjs 会把 6 个场景截到该目录。
//
// 用法：cd desktop/app && node e2e/verify_ask_look.mjs
// 退出码：全通过 0；任一断言失败非 0。
import { chromium } from 'playwright'
import { spawn } from 'child_process'
import path from 'path'
import { fileURLToPath } from 'url'
import net from 'net'
import fs from 'fs'

const __dirname = path.dirname(fileURLToPath(import.meta.url))
const APP = path.resolve(__dirname, '..')
const PORT = Number(process.env.PORT || 4194)
const SHOT_DIR = process.env.SHOT_DIR ? path.resolve(process.env.SHOT_DIR) : ''

let pass = 0
const ok = (m) => { pass++; console.log(`  ✅ ${m}`) }
const assert = (cond, m) => { if (!cond) throw new Error(`断言失败: ${m}`); ok(m) }

async function waitPort(port, timeoutMs = 30000) {
  const deadline = Date.now() + timeoutMs
  for (;;) {
    const up = await new Promise((resolve) => {
      const s = net.connect({ port, host: 'localhost' })
      const timer = setTimeout(() => { s.destroy(); resolve(false) }, 500)
      s.on('connect', () => { clearTimeout(timer); s.destroy(); resolve(true) })
      s.on('error', () => { clearTimeout(timer); resolve(false) })
    })
    if (up) return
    if (Date.now() > deadline) throw new Error('vite 未就绪')
    await new Promise((r) => setTimeout(r, 250))
  }
}

const PROBE_DIR = path.join(__dirname, '_asklook_run')
fs.mkdirSync(PROBE_DIR, { recursive: true })
fs.writeFileSync(path.join(PROBE_DIR, 'index.html'),
  '<!doctype html><html lang="zh"><head><meta charset="utf-8"><title>ask look probe</title></head>'
  + '<body><div id="root"></div><script type="module" src="./main.tsx"></script></body></html>')
fs.writeFileSync(path.join(PROBE_DIR, 'main.tsx'), `
import { createRoot } from 'react-dom/client'
import CenterPanel from '../../src/components/CenterPanel'
import { useAppStore, dispatchEvent } from '../../src/store/useAppStore'
import '../../src/index.css'
import '../../src/runtime-palette.css'
import '../../src/runtime-skin.css'

const q = new URLSearchParams(location.search)
document.documentElement.setAttribute('data-skin', 'runtime')
document.documentElement.setAttribute('data-theme', q.get('theme') || 'ink')

await useAppStore.getState().start('/tmp/ask-look-ws')
const timeoutMs = 30 * 60 * 1000
const T0 = Date.now() - 60_000
const ev = (o, at = 0) => dispatchEvent({ session_id: 'probe', timestamp: T0 + at, ...o })
ev({ event_type: 'user_inputs_consumed', user_texts: ['先翻一下历史'] })
ev({ event_type: 'agent_start', run_id: 'r0', index: 0, content: '历史轮', model: 'deepseek-v4' }, 0)
ev({ event_type: 'llm_start', run_id: 'r0', request_id: 'req0', model: 'deepseek-v4' }, 100)
ev({ event_type: 'content_chunk', run_id: 'r0', request_id: 'req0', content: '这段历史用来撑一下叙述区。'.repeat(8) }, 200)
ev({ event_type: 'llm_end', run_id: 'r0', request_id: 'req0', model: 'deepseek-v4', finish_reason: 'end', usage: { Input: 100, Output: 20, TotalTokens: 120 } }, 300)
ev({ event_type: 'agent_end', run_id: 'r0', index: 0, content: '', finish_reason: 'end', model: 'deepseek-v4' }, 400)

const PV = [
  { label: '401 + token_expired 错误码', preview: '**401** Unauthorized — {"code": "token_expired"}\\n{"request_id": "req-1234567890", "ts": "2026-12-11T09:44:00Z", "detail": "token expired at https://auth.example.com/oauth/callback?state=abc123"}\\n\\n{ "retry_after": 0, "next": "/login" }' },
  { label: '静默自动续期', preview: 'Set-Cookie: session=<new>（调用方无感）' },
  { label: '记录日志继续放行', preview: '(log) token expired → pass-through' },
]
const batch = (id, items) => ({ id, runId: 'run-7', timeoutMs, ts: Date.now() - 1000, items })
const choiceSpec = { options: [{ label: '401 + token_expired 错误码' }, { label: '静默自动续期' }, { label: '记录日志继续放行' }] }
const scenes = {
  choice: [batch('q-choice', [{ id: 'q1', question: '过期 token 的对外行为应如何处理？', options: choiceSpec.options, kind: 'choice', spec: choiceSpec }])],
  text: [batch('q-text', [{ id: 'q1', question: '补充说明一下你预期的行为？', options: [], kind: 'text', spec: {} }])],
  confirm: [batch('q-confirm', [{ id: 'q1', question: '要删除 feature/old-auth 分支吗？', options: [], kind: 'confirm', spec: { okLabel: '删除分支', cancelLabel: '保留' } }])],
  confirmDanger: [batch('q-confirm-danger', [{ id: 'q1', question: '要删除 feature/old-auth 分支吗？', options: [], kind: 'confirm', spec: { danger: true, reason: true, okLabel: '删除分支', cancelLabel: '保留' } }])],
  choicePreview: [batch('q-preview', [{ id: 'q1', question: '过期 token 的对外行为应如何处理？', options: [], kind: 'choice', spec: { options: PV } }])],
  form: [batch('q-form', [{ id: 'q1', question: '配置发布目标', options: [], kind: 'form', spec: { fields: [
    { id: 'env', label: '环境', type: 'select', options: ['staging', 'prod'], placeholder: '选择环境', required: true },
    { id: 'svc', label: '服务名', type: 'text', placeholder: '例如 auth-api', required: true },
    { id: 'note', label: '说明', type: 'textarea', placeholder: '补充发布窗口或回滚方式' },
    { id: 'retries', label: '重试次数', type: 'number', placeholder: '3' },
  ] } }])],
  steps: [batch('q-steps', [
    { id: 'q1', question: '这次改动要包含哪些范围？', options: [{ label: '仅 auth 包' }, { label: '连同 500 兜底' }], kind: 'multi', spec: { options: [{ label: '仅 auth 包' }, { label: '连同 500 兜底' }] } },
    { id: 'q2', question: '还有什么要交代的？', options: [], kind: 'text', spec: {} },
    { id: 'q3', question: '什么时候发布？', options: [{ label: '今天' }, { label: '明天' }], kind: 'choice', spec: { options: [{ label: '今天' }, { label: '明天' }] } },
  ])],
}
const initial = scenes[q.get('scene') || 'choice'] || scenes.choice
useAppStore.setState({ persona: 'code', activeSessionId: 'probe', questions: initial })
window.__askLook = {
  set(next) { useAppStore.setState({ questions: next || [] }) },
}

createRoot(document.getElementById('root')!).render(
  <div style={{ height: '100vh', display: 'flex' }}><CenterPanel /></div>,
)
`)
fs.writeFileSync(path.join(PROBE_DIR, 'vite.config.mts'), `
import { defineConfig } from 'vite'
import react from '@vitejs/plugin-react'
import path from 'path'
const APP = path.resolve(__dirname, '../..')
export default defineConfig({ root: APP, plugins: [react()], server: { fs: { allow: [APP] } } })
`)

const PROBE_URL = `http://localhost:${PORT}/e2e/_asklook_run/index.html`
const server = spawn('node', [path.join(APP, 'node_modules', 'vite', 'bin', 'vite.js'), '--port', String(PORT), '--strictPort', '--config', path.join(PROBE_DIR, 'vite.config.mts')], { cwd: APP, stdio: 'ignore' })
const cleanup = () => {
  try { server.kill('SIGTERM') } catch { /* 已退出 */ }
  try { fs.rmSync(PROBE_DIR, { recursive: true, force: true }) } catch { /* 忽略 */ }
}
process.on('exit', cleanup)
const watchdog = setTimeout(() => {
  console.error('\n❌ 超时（120s）：vite / chromium 未按预期完成')
  cleanup()
  process.exit(1)
}, 120_000)
watchdog.unref()

async function load(page, scene, { width = 1200, height = 900, theme = 'ink' } = {}) {
  await page.setViewportSize({ width, height })
  await page.goto(`${PROBE_URL}?theme=${theme}&scene=${scene}`)
  await page.waitForSelector('.dock')
  await page.waitForTimeout(350)
}

async function main() {
  await waitPort(PORT)
  const browser = await chromium.launch({ headless: true })
  const page = await browser.newPage({ viewport: { width: 1200, height: 900 } })
  const errs = []
  page.on('pageerror', (e) => errs.push('pageerror: ' + e.message))
  page.on('console', (m) => { if (m.type() === 'error') errs.push(m.text().slice(0, 200)) })

  // ── B1：自由输入框样式真的命中 ──────────────────────────────────────────────
  console.log('\n[B1] 自由输入框')
  await load(page, 'text')
  const b1 = await page.evaluate(() => {
    const el = document.querySelector('.ask-body > input')
    if (!el) return null
    const cs = getComputedStyle(el)
    const r = el.getBoundingClientRect()
    return {
      h: Math.round(r.height * 10) / 10,
      border: cs.borderTopWidth,
      padL: cs.paddingLeft,
      bg: cs.backgroundColor,
      radius: cs.borderTopLeftRadius,
      margin: cs.margin,
    }
  })
  console.log('  [b1]', JSON.stringify(b1))
  assert(b1 !== null, '自由输入框存在且是 .ask-body > input')
  assert(b1.h >= 30, `自由输入框有真实高度（${b1.h}px ≥ 30）`)
  assert(parseFloat(b1.border) >= 1, `自由输入框有 1px 边框（${b1.border}）`)
  assert(b1.padL === '12px', `自由输入框左右内距 12px（${b1.padL}）`)
  assert(b1.bg !== 'rgba(0, 0, 0, 0)', `自由输入框有底色（${b1.bg}）`)

  // ── M1：标题条不再负外边距歪出卡片 / 溢出 ──────────────────────────────────
  console.log('\n[M1] 标题条对齐')
  await load(page, 'choice')
  const m1 = await page.evaluate(() => {
    const hd = document.querySelector('.dock-hd')
    const card = document.querySelector('.dock .ask')
    const box = document.querySelector('.dock-box')
    const hr = hd.getBoundingClientRect()
    const cr = card.getBoundingClientRect()
    return {
      hdLeft: Math.round(hr.left), hdRight: Math.round(hr.right),
      cardLeft: Math.round(cr.left), cardRight: Math.round(cr.right),
      scroll: box.scrollWidth, client: box.clientWidth,
      radius: getComputedStyle(hd).borderTopLeftRadius,
    }
  })
  console.log('  [m1]', JSON.stringify(m1))
  assert(Math.abs(m1.hdLeft - m1.cardLeft) <= 1 && Math.abs(m1.hdRight - m1.cardRight) <= 1,
    `标题条与卡片同一条左右边线（hd ${m1.hdLeft}–${m1.hdRight} / card ${m1.cardLeft}–${m1.cardRight}）`)
  assert(m1.scroll <= m1.client, `标题条不再横向溢出（${m1.scroll} ≤ ${m1.client}）`)
  assert(m1.radius === '8px', `标题条圆角走 --blk-r-row（${m1.radius}）`)

  // ── B2：@container 规则存在 + ≤620 折列、高度 10em ─────────────────────────
  console.log('\n[B2] @container 断点')
  await load(page, 'choicePreview', { width: 560, height: 900 })
  const b2 = await page.evaluate(() => {
    const containers = []
    for (const sheet of document.styleSheets) {
      let rules
      try { rules = sheet.cssRules } catch { continue }
      for (const r of rules) {
        const txt = r.cssText || ''
        if (/@container[^{]*\bask\b/.test(txt) && r.cssRules) {
          containers.push({ txt: txt.slice(0, 120), sels: [...r.cssRules].map((x) => x.selectorText || '').join(' | ') })
        }
      }
    }
    const sc = document.querySelector('.ask-scope')
    const body = document.querySelector('.ask-body')
    const list = document.querySelector('.ask-list')
    const pv = document.querySelector('.ask-pv')
    const pre = document.querySelector('.ask-pv-pre')
    const lr = list.getBoundingClientRect()
    const pr = pv.getBoundingClientRect()
    return {
      containers,
      scopeW: Math.round(sc.getBoundingClientRect().width),
      cols: getComputedStyle(body).gridTemplateColumns,
      preH: Math.round(pre.getBoundingClientRect().height),
      stacked: pr.top >= lr.bottom - 1 && Math.abs(pr.left - lr.left) <= 2,
      kbd: getComputedStyle(document.querySelector('.ask-opt kbd') || document.querySelector('.ask-opt')).display,
    }
  })
  console.log('  [b2]', JSON.stringify({ scopeW: b2.scopeW, cols: b2.cols, preH: b2.preH, stacked: b2.stacked, containers: b2.containers }))
  assert(b2.containers.some((c) => /620/.test(c.txt) && /ask-pv-pre/.test(c.sels)),
    'styleSheets 里存在 ask 的 620px @container 规则（顶层，带 ask-pv-pre）')
  assert(b2.containers.some((c) => /480/.test(c.txt) && /kbd/.test(c.sels)),
    'styleSheets 里存在 ask 的 480px @container 规则（顶层，带 kbd）')
  assert(b2.scopeW <= 620, `560 视口下 .ask-scope 宽度 ≤620（${b2.scopeW}px）`)
  assert(b2.stacked, '窄宽下预览折到选项下方（不再并排挤成 237px）')
  assert(b2.preH <= 125 && b2.preH >= 100, `折列后预览高度按 10em（实测 ${b2.preH}px）`)

  // ── B3：程序聚焦不画环 + composer 打字时新提问不抢焦点 ──────────────────────
  console.log('\n[B3] 焦点策略')
  await load(page, 'choice')
  const b3a = await page.evaluate(() => {
    const card = document.querySelector('.ask')
    return {
      focused: document.activeElement === card,
      fv: card.matches(':focus-visible'),
      outline: getComputedStyle(card).outlineStyle,
    }
  })
  console.log('  [b3a]', JSON.stringify(b3a))
  assert(b3a.focused, '新提问挂载后卡片拿到键盘入口焦点')
  assert(!b3a.fv && b3a.outline === 'none', `程序聚焦不画可见焦点环（fv=${b3a.fv} outline=${b3a.outline}）`)

  await page.locator('.composer textarea.input').click()
  await page.keyboard.type('hi')
  await page.evaluate(() => {
    window.__askLook.set([{
      id: 'q-new-batch', runId: 'run-8', timeoutMs: 30 * 60 * 1000, ts: Date.now() - 400,
      items: [{ id: 'q2', question: '新的提问来了', options: [{ label: 'A' }, { label: 'B' }], kind: 'choice', spec: { options: [{ label: 'A' }, { label: 'B' }] } }],
    }])
  })
  await page.waitForTimeout(350)
  const b3b = await page.evaluate(() => {
    const ae = document.activeElement
    return {
      tag: ae?.tagName,
      inComposer: Boolean(ae?.closest?.('.composer')),
      value: document.querySelector('.composer textarea.input')?.value,
      askVisible: Boolean(document.querySelector('.dock .ask')),
    }
  })
  console.log('  [b3b]', JSON.stringify(b3b))
  assert(b3b.askVisible, '新批次仍渲染出新面板')
  assert(b3b.inComposer && b3b.tag === 'TEXTAREA', `composer 聚焦时新提问不抢焦点（active=${b3b.tag} inComposer=${b3b.inComposer}）`)
  assert(b3b.value === 'hi', `composer 里已输入的正文没被影响（"${b3b.value}"）`)

  // ── B4：选中与自由输入解耦 ─────────────────────────────────────────────────
  console.log('\n[B4] 选中 vs 自由输入')
  await load(page, 'choice')
  await page.locator('.dock .ask-opt').first().click()
  await page.waitForTimeout(120)
  const b4a = await page.evaluate(() => ({
    inputVal: document.querySelector('.dock .ask-body > input')?.value,
    checked: [...document.querySelectorAll('.dock .ask-opt')].map((b) => b.getAttribute('aria-checked')),
  }))
  console.log('  [b4a]', JSON.stringify(b4a))
  assert(b4a.inputVal === '', `选中一项后输入框不显示 label（value="${b4a.inputVal}"）`)
  assert(b4a.checked[0] === 'true', `选项行显示选中态（${JSON.stringify(b4a.checked)}）`)
  await page.locator('.dock .ask-body > input').fill('补充说明')
  const b4b = await page.evaluate(() => ({
    inputVal: document.querySelector('.dock .ask-body > input')?.value,
    checked: [...document.querySelectorAll('.dock .ask-opt')].map((b) => b.getAttribute('aria-checked')),
  }))
  console.log('  [b4b]', JSON.stringify(b4b))
  assert(b4b.inputVal === '补充说明', `输入框只显示自由输入（"${b4b.inputVal}"）`)
  assert(b4b.checked[0] === 'true', '随后打字不把已选选择冲掉（B4）')

  // ── B5：confirm danger / reason ────────────────────────────────────────────
  console.log('\n[B5] confirm danger + reason')
  const measureConfirm = () => page.evaluate(() => {
    const btn = document.querySelector('.dock .ask-opt')
    const cs = getComputedStyle(btn)
    const reason = document.querySelector('.dock .ask-reason')
    return {
      danger: btn.getAttribute('data-danger'),
      bg: cs.backgroundColor,
      boxShadow: cs.boxShadow,
      color: cs.color,
      weight: cs.fontWeight,
      reason: Boolean(reason),
      placeholder: reason?.getAttribute('placeholder') || '',
    }
  })
  await load(page, 'confirm')
  const plain = await measureConfirm()
  await load(page, 'confirmDanger')
  const danger = await measureConfirm()
  console.log('  [b5]', JSON.stringify({ plain, danger }))
  assert(plain.danger === null && plain.reason === false, '普通 confirm 没有 danger 标记/理由行')
  assert(danger.danger === '1', 'confirmDanger 的危险按钮带 data-danger')
  assert(danger.reason && /说明原因/.test(danger.placeholder), `reason:true 渲染理由输入行（placeholder="${danger.placeholder}"）`)
  assert(danger.bg !== plain.bg, `危险按钮底色不同于普通 confirm（${danger.bg} vs ${plain.bg}）`)
  assert(danger.boxShadow !== plain.boxShadow, `危险按钮描边/环不同于普通 confirm（${danger.boxShadow} vs ${plain.boxShadow}）`)
  assert(Number(danger.weight) >= 600, `危险按钮 600 字重（${danger.weight}）`)

  // ── M9：新提问到来时自动展开 ────────────────────────────────────────────────
  console.log('\n[M9] 新批次自动展开')
  await load(page, 'choice')
  await page.locator('.dock .dock-hd').click()
  await page.waitForTimeout(200)
  assert(await page.locator('.dock .ask').count() === 0, '点标题条收起后卡片不在 DOM 里')
  await page.evaluate(() => {
    window.__askLook.set([{
      id: 'q-after-fold', runId: 'run-9', timeoutMs: 30 * 60 * 1000, ts: Date.now() - 300,
      items: [{ id: 'q2', question: '收起后新来的一道题', options: [{ label: 'A' }, { label: 'B' }], kind: 'choice', spec: { options: [{ label: 'A' }, { label: 'B' }] } }],
    }])
  })
  await page.waitForTimeout(350)
  assert(await page.locator('.dock .ask').count() === 1, '新批次（question.id 变化）自动展开（M9）')

  // ── M10：分步模式也有跳过 / 全选 ────────────────────────────────────────────
  console.log('\n[M10] 分步模式 affordance')
  await load(page, 'steps')
  const m10 = await page.evaluate(() => {
    const acts = [...document.querySelectorAll('.dock .ask-acts button')].map((b) => b.textContent || '')
    return {
      acts,
      hasAll: Boolean(document.querySelector('.dock .ask-all')),
      note: document.querySelector('.dock .ask-foot .ask-note')?.textContent || '',
      hasRunId: /run /.test(document.querySelector('.dock .dock-hd')?.textContent || ''),
    }
  })
  console.log('  [m10]', JSON.stringify(m10))
  assert(m10.acts.some((x) => /跳过/.test(x)), `分步模式有「跳过」（${JSON.stringify(m10.acts)}）`)
  assert(m10.hasAll, '分步模式的多选也有「全选」')
  assert(/未答按跳过处理/.test(m10.note), `stepNote 文案不再歧义（"${m10.note}"）`)
  assert(!m10.hasRunId, '标题条不再印 run id（M2）')

  assert(errs.length === 0, `控制台 0 报错（实得 ${errs.length}：${errs.slice(0, 3).join(' | ')}）`)

  if (SHOT_DIR) {
    fs.mkdirSync(SHOT_DIR, { recursive: true })
    const shot = (name) => page.screenshot({ path: path.join(SHOT_DIR, name) })
    await load(page, 'choice', { width: 1200, height: 900 })
    await shot('choice-ink-1200.png')
    await page.locator('.dock .ask-opt').first().click()
    await page.waitForTimeout(120)
    await shot('selected-ink-1200.png')
    await load(page, 'text', { width: 1200, height: 900 })
    await shot('text-ink-1200.png')
    await load(page, 'confirmDanger', { width: 1200, height: 900 })
    await shot('confirmDanger-ink-1200.png')
    await load(page, 'choicePreview', { width: 560, height: 900 })
    await shot('choicePreview-ink-560.png')
    await load(page, 'form', { width: 1200, height: 900 })
    await shot('form-ink-1200.png')
    console.log(`  📸 6 张截图 → ${SHOT_DIR}`)
  }

  await browser.close()
  console.log(`\n全部通过（${pass} 项断言）`)
}

main().then(() => process.exit(0)).catch((e) => { console.error(`\n❌ ${e.message}`); process.exit(1) })
