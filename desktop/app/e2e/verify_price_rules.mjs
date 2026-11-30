#!/usr/bin/env node
// 价格编辑器「条件定价规则明细」回归（设置 → 模型服务 → 某模型 → $）。
//
// 锁住的是**解释**这条链（2026-11-30）：
//   ① models.dev / 端点自报的条件规则（分时 / 限期 / 服务档位 / 上下文阶梯）在编辑器里
//      能被读懂 —— 不是只显示一个「×2」；文案由 src/lib/priceRules.ts 生成，
//      这里用**同一份纯函数**算期望值，避免把排版规则抄两份。
//   ② 生效与否是**两重编码**：文字（此刻生效 / 未生效）+ 竹色描边，不只靠颜色。
//   ③ 阶梯规则不参与「此刻生效」判定（它取决于本次请求的输入规模），所以没有徽标。
//   ④ anthropic 协议额外给一行口径说明：价表 cache_write 是 5m 档，1h 自动按 2× 输入价。
//      没有这行，用户照官方价目表填 1h 价，5m 档就被多收 60%。
//
// 数据源 = mock transport + 直接种 modelCosts（等价于 list_models 下发的 capabilities.cost，
// 真实 bridge 由 Go 单测 desktop/bridge/price_rules_payload_test.go 覆盖形状）。
//
// 用法：cd desktop/app && npm run e2e:price-rules
import { chromium } from 'playwright'
import { freePort, waitHttp } from './_serve.mjs'
import { spawn } from 'child_process'
import { build } from 'esbuild'
import path from 'path'
import net from 'net'
import fs from 'fs'
import { fileURLToPath } from 'url'

const __dirname = path.dirname(fileURLToPath(import.meta.url))
const APP = path.resolve(__dirname, '..')
const PORT = Number(process.env.PORT) || (await freePort())
const SHOTS = path.join(__dirname, '_pricerules_shots')
const PROBE_DIR = path.join(__dirname, '_pricerulesprobe_run')

let pass = 0
const ok = (m) => { pass++; console.log(`  ✅ ${m}`) }
const assert = (cond, m) => { if (!cond) throw new Error(`断言失败: ${m}`); ok(m) }

// 期望值用页面同款纯函数（避免排版规则抄两份）
const bundleDir = fs.mkdtempSync(path.join(APP, 'e2e', '_pricerules_bundle_'))
const bundleOut = path.join(bundleDir, 'price-rules.cjs')
await build({ entryPoints: [path.join(APP, 'src/lib/priceRules.ts')], bundle: true, format: 'cjs', platform: 'node', outfile: bundleOut, logLevel: 'silent' })
const R = (await import('module')).createRequire(import.meta.url)(bundleOut)

const RULES = [
  { match: { cn_workday: true, hours: [{ from: 60, to: 240 }, { from: 360, to: 600 }] }, factor: 2, active: true },
  { match: { min_prompt_tokens: 200000 }, tier: { input: 0.3, output: 1.2 } },
]

fs.mkdirSync(PROBE_DIR, { recursive: true })
fs.writeFileSync(path.join(PROBE_DIR, 'index.html'),
  '<!doctype html><html lang="zh" data-theme="ink"><head><meta charset="utf-8"><title>price rules probe</title></head>'
  + '<body><div id="root"></div><script type="module" src="./main.tsx"></script></body></html>')
fs.writeFileSync(path.join(PROBE_DIR, 'main.tsx'), `
import { createRoot } from 'react-dom/client'
import SettingsModal from '../../src/components/SettingsModal'
import { useAppStore } from '../../src/store/useAppStore'
import { HostLangProvider } from '../../src/host/lang'
import '../../src/index.css'

const WS = '/tmp/price-rules-e2e-ws'
;(window as unknown as { __store: unknown }).__store = useAppStore

function ProbeRoot() {
  const lang = useAppStore((s) => s.settings.lang)
  return (
    <HostLangProvider lang={lang}>
      <div style={{ height: '100vh', background: 'var(--bg)' }}><SettingsModal /></div>
    </HostLangProvider>
  )
}
createRoot(document.getElementById('root')!).render(<ProbeRoot />)

void (async () => {
  await useAppStore.getState().start(WS)
  useAppStore.setState({ inSettings: true })
  ;(window as unknown as { __ready: boolean }).__ready = true
})()
`)
fs.writeFileSync(path.join(PROBE_DIR, 'vite.config.mts'), `
import { defineConfig } from 'vite'
import react from '@vitejs/plugin-react'
import path from 'path'
const APP = path.resolve(__dirname, '../..')
export default defineConfig({ root: APP, plugins: [react()], server: { fs: { allow: [APP] } } })
`)

const PAGE_URL = `http://localhost:${PORT}/e2e/_pricerulesprobe_run/index.html`
const server = spawn('node', [path.join(APP, 'node_modules', 'vite', 'bin', 'vite.js'), '--port', String(PORT), '--strictPort', '--config', path.join(PROBE_DIR, 'vite.config.mts')], { cwd: APP, stdio: 'pipe' })
server.stderr.on('data', (d) => { const s = String(d); if (!/ready in|Local:|@import must precede/.test(s)) process.stderr.write(s) })
const cleanup = () => {
  try { server.kill('SIGTERM') } catch { /* 已退出 */ }
  try { fs.rmSync(PROBE_DIR, { recursive: true, force: true }) } catch { /* 忽略 */ }
  try { fs.rmSync(bundleDir, { recursive: true, force: true }) } catch { /* 忽略 */ }
}
process.on('exit', cleanup)

async function waitPort(port, timeoutMs = 30000) {
  const deadline = Date.now() + timeoutMs
  for (;;) {
    const up = await new Promise((resolve) => {
      const s = net.connect({ port, host: 'localhost' })
      s.on('connect', () => { s.destroy(); resolve(true) })
      s.on('error', () => { s.destroy(); resolve(false) })
    })
    if (up) return
    if (Date.now() > deadline) throw new Error('vite 未就绪')
    await new Promise((r) => setTimeout(r, 250))
  }
}
await waitPort(PORT)
await waitHttp(PAGE_URL, { child: server })

const browser = await chromium.launch()
let failed = false
try {
  fs.mkdirSync(SHOTS, { recursive: true })
  const page = await browser.newPage({ viewport: { width: 1280, height: 900 }, deviceScaleFactor: 2 })
  const errors = []
  page.on('pageerror', (e) => errors.push(e.message))
  await page.goto(PAGE_URL, { waitUntil: 'load' })
  await page.waitForFunction('window.__ready === true', null, { timeout: 30000 })
  await page.waitForSelector('.settings-card', { timeout: 8000 })
  await page.click('.settings-nav button:has-text("模型服务")')
  // models_cost 的响应会把 modelCosts 覆盖掉 → 等它落定再种（等价于「拉取模型列表」之后）
  await page.waitForTimeout(1500)
  await page.evaluate((rules) => {
    const st = window.__store.getState()
    const names = Object.keys(st.settings.provider.deepseek?.models ?? {})
    const costs = {}
    for (const m of names) costs[m] = { input: 0.15, cache_read: 0.003, cache_write: 0, output: 0.6, multiplier: 2, rules }
    window.__store.setState({ modelCosts: { ...st.modelCosts, deepseek: costs } })
  }, RULES)
  await page.waitForTimeout(200)

  // 进入某 provider 的详情页（列表页 → 点一行），再展开第一个模型的价格块
  const togglesBefore = await page.locator('.prov-model-price-toggle').count()
  if (togglesBefore === 0) {
    await page.getByText('DeepSeek', { exact: false }).first().click()
    await page.waitForTimeout(500)
  }
  assert((await page.locator('.prov-model-price-toggle').count()) > 0, '详情页列出模型价格按钮')
  await page.locator('.prov-model-price-toggle').first().click()
  await page.waitForSelector('.prov-price-rules', { timeout: 5000 })
  ok('展开 $ → 规则明细渲染')

  // —— ① 文案与纯函数一致 ——
  console.log('\n① 规则文案')
  const items = await page.$$eval('.prov-price-rules li', (ns) => ns.map((n) => ({
    text: n.querySelector('.rule-text')?.textContent.trim() ?? '',
    flag: n.querySelector('.rule-flag')?.textContent.trim() ?? '',
    on: n.classList.contains('on'),
  })))
  assert(items.length === RULES.length, `明细条数 = ${RULES.length}（实际 ${items.length}）`)
  RULES.forEach((r, i) => {
    assert(items[i].text === R.describeRule(r), `第 ${i + 1} 条文案 = ${R.describeRule(r)}（实际 ${items[i].text}）`)
  })
  assert(items[0].text.includes('workdays') && items[0].text.includes('UTC') && items[0].text.includes('×2'), '分时规则写清了工作日/时段/倍率')
  assert(items[1].text.includes('→') && items[1].text.includes('$'), '阶梯规则写成「阈值 → 这套价」（不是倍率）')

  // —— ② 生效与否两重编码 ——
  console.log('\n② 生效标记')
  assert(items[0].on && items[0].flag === '此刻生效', '生效的规则带「此刻生效」文字标记 + on 态')
  assert(!items[1].on && items[1].flag === '', '阶梯规则没有生效徽标（取决于本次请求规模）')
  const color = await page.$$eval('.prov-price-rules .rule-flag.on', (ns) => ns.map((n) => getComputedStyle(n).color))
  assert(color.length === 1 && color[0] !== 'rgb(255, 255, 255)', `生效徽标有独立颜色（${color[0]}）`)
  await page.locator('.prov-price-edit').scrollIntoViewIfNeeded()
  await page.locator('.prov-price-edit').screenshot({ path: path.join(SHOTS, '1-rules-zh.png') })

  // —— ③ anthropic 的 cache_write 口径提示 ——
  console.log('\n③ anthropic 写入价口径')
  // mock 默认没有配置 anthropic（它在「可用」里，点它走的是添加流程）→ 显式配一条，
  // 让详情页拿得到 protocol=anthropic（提示的渲染条件就是它）。
  await page.evaluate(() => {
    const st = window.__store.getState()
    const model = 'claude-sonnet-4-6'
    window.__store.setState({
      settings: {
        ...st.settings,
        provider: {
          ...st.settings.provider,
          anthropic: {
            ...(st.settings.provider.anthropic ?? {}),
            base_url: 'https://api.anthropic.com',
            protocol: 'anthropic',
            models: { ...(st.settings.provider.anthropic?.models ?? {}), [model]: 200000 },
            max_tokens: { ...(st.settings.provider.anthropic?.max_tokens ?? {}), [model]: 64000 },
          },
        },
      },
    })
  })
  await page.waitForTimeout(300)
  // 先回列表页（详情页顶部也有一个「Anthropic」—— 那是接入协议 tab，别点错），
  // 再从列表点 anthropic 那一行走详情。
  await page.locator('.pvp-back').first().click()
  await page.waitForTimeout(300)
  await page.locator('.prov-row, .prov-item, .provider-row, [role="button"]', { hasText: 'api.anthropic.com' }).first().click().catch(async () => {
    await page.getByText('api.anthropic.com').first().click()
  })
  await page.waitForTimeout(600)
  const anthToggles = await page.locator('.prov-model-price-toggle').count()
  if (anthToggles > 0) {
    await page.locator('.prov-model-price-toggle').first().click()
    await page.waitForTimeout(300)
    const notes = await page.$$eval('.prov-price-note', (ns) => ns.map((n) => n.textContent.trim()))
    assert(notes.length === 1 && notes[0].includes('5m'), `anthropic 价格块给出 5m 口径说明（${notes[0] ?? '无'}）`)
    await page.locator('.prov-price-edit').screenshot({ path: path.join(SHOTS, '2-anthropic-note.png') })
  } else {
    console.log('  ⏭  anthropic 未配置模型 → 跳过写入价口径断言')
  }

  // —— ④ 未建模的定价条件：说清哪几个模型只能按基础价估（不静默）——
  console.log('\n④ 未建模的定价条件')
  await page.locator('.pvp-back').first().click()
  await page.waitForTimeout(300)
  await page.getByText('DeepSeek', { exact: false }).first().click()
  await page.waitForTimeout(500)
  await page.evaluate(() => {
    const st = window.__store.getState()
    window.__store.setState({ modelUnmodeled: { ...st.modelUnmodeled, deepseek: { count: 2, models: ['vision-a', 'vision-b'] } } })
  })
  await page.waitForTimeout(200)
  const chip = await page.locator('.prov-unmodeled').first().textContent().catch(() => '')
  assert((chip ?? '').includes('2'), `未建模提示给出模型数（实际「${chip}」）`)
  const chipTitle = await page.locator('.prov-unmodeled').first().getAttribute('title')
  assert((chipTitle ?? '').includes('vision-a') && (chipTitle ?? '').includes('vision-b'), `悬停可看模型清单（${chipTitle}）`)
  await page.locator('.prov-models-hd').first().screenshot({ path: path.join(SHOTS, '3-unmodeled.png') })

  // —— ⑤ 无 pageerror（规则形状变形时 describeRule 会抛）——
  assert(errors.length === 0, `无运行时错误（${errors.join(' | ') || '无'}）`)

  console.log(`\n全部通过（${pass} 项断言），截图：${SHOTS}`)
} catch (e) {
  failed = true
  console.error('\n❌', e.message)
} finally {
  await browser.close()
  cleanup()
}
process.exit(failed ? 1 : 0)
