#!/usr/bin/env node
// composer.quote 端到端（09-agent-bridge §6.2 / D7）—— 真 Composer + 真 loader + 真插件。
//
// 这条门禁只钉一件事，但每一格都是「实现错了会静默」的那种：
//   ① 引用的**唯一**出口是 `host.command('composer.quote', {text, source})`：不经过 bridge
//      （渲染层本地命令），也不经过 surface_command —— 通道错了在产品里表现为「偶发丢引用」；
//   ② 文本进的是**当前草稿**（追加到末尾、不覆盖用户已经打的字），且带一枚可删的来源 chip；
//   ③ **绝不自动发送**（D7）：插完草稿之后 ask_batch 一次都不许发出去；
//   ④ 同一动作重复投递（连点 / 面板重挂载）只插一次：文本一次、chip 一枚；
//   ⑤ 上限与拒绝：空文本 / 超 8 KiB → invalid_input；没有活动会话 → no_session。
//
// 端口由内核分配（e2e/_serve.mjs 的 freePort）—— 不占 5231/5241/5262/5264/5265 那几条
// 固定给别的探针的端口，也不和固定端口链抢。
//
// 用法：cd desktop/app && npm run e2e:composer-quote
// 退出码：全通过 0；任一断言失败 1；前置不满足（端口/编译）2。
import { spawn } from 'node:child_process'
import fs from 'node:fs'
import path from 'node:path'
import { fileURLToPath } from 'node:url'
import { chromium } from 'playwright'
import { exitCodeOf, freePort, waitProbePage } from './_serve.mjs'

const __dirname = path.dirname(fileURLToPath(import.meta.url))
const APP = path.resolve(__dirname, '..')
const PORT = await freePort()
const PROBE_DIR = path.join(__dirname, `_composerquote_run_${process.pid}`)
const PROBE_MARKER = '<title>composer quote probe</title>'
const PROBE_URL = `http://localhost:${PORT}/e2e/${path.basename(PROBE_DIR)}/index.html`
const WS = '/mock/composer-quote'
const WS2 = '/mock/composer-quote-2'

fs.mkdirSync(path.join(PROBE_DIR, 'plugins', 'quoter'), { recursive: true })
fs.writeFileSync(path.join(PROBE_DIR, 'index.html'),
  '<!doctype html><html lang="zh" data-theme="ink"><head><meta charset="utf-8">'
  + '<title>composer quote probe</title></head>'
  + '<body><div id="root" style="height:100vh"></div>'
  + '<script type="module" src="./main.tsx"></script></body></html>')

// 探针插件：只做一件事 —— 把真 loader 给的 host 挂到 globalThis，测试经它调 composer.quote。
// 这就是插件作者会写的那一行（host.command('composer.quote', …)），没有别的入口。
fs.writeFileSync(path.join(PROBE_DIR, 'plugins/quoter/panel.js'), `
export const surface = {
  kind: 'plugin:quoter',
  apply({ host, React, surfaces }) {
    globalThis.__hostQuote = host
    surfaces.register({
      kind: 'plugin:quoter', group: 'plugin', order: 10,
      title: () => 'Quoter', render: () => React.createElement('div', { 'data-plugin': 'quoter' }, 'quoter'),
    })
  },
}
`)

fs.writeFileSync(path.join(PROBE_DIR, 'main.tsx'), `
// 探针页：**真** Composer + **真** loader + **真** store（mock transport）。
// ⚠️ 注入必须在任何 src 模块求值之前（L0：桥在模块求值时一次性消费 window.desktop），
// 所以先摆 window.desktop，再 await import —— static import 会被 hoist 到赋值之前。
import '../../src/index.css'

const sent: Array<Record<string, unknown>> = []
const feeds: Array<(line: string) => void> = []
const agentFeeds: Array<(p: Record<string, unknown>) => void> = []
const pluginIndex = {
  version: 1,
  items: [{
    id: 'quoter',
    version: '1.0.0',
    hash: 'h'.padEnd(64, '0'),
    enabled: true,
    kind: 'plugin:quoter',
    name: 'Quoter',
    entries: [],
    commands: ['composer.quote', 'agent.run', 'ui.toast'],
    data: ['agent.delta', 'surfaces_changed'],
    entry: 'panel.js',
  }],
}

// 假 bridge 的**回执**要真的回一条 command_response：真 bridge 的响应走事件流（不是 invoke
// 的返回值），少这一条 new_session 就永远激活不了会话 —— no_session 那条会变成假绿。
const respond = (cmd: Record<string, unknown>, data: Record<string, unknown>) => {
  setTimeout(() => {
    const line = JSON.stringify({ event_type: 'command_response', id: cmd.id, ok: true, workspace: '${WS}', data })
    feeds.forEach((f) => f(line))
  }, 0)
}
let sessionSeq = 0
const stub: Record<string, unknown> = {
  startBridge: async () => ({ ok: true }),
  command: async (cmd: unknown) => {
    const c = cmd as Record<string, unknown>
    sent.push({ ...c, __at: performance.now() })
    if (c?.type === 'new_session') {
      const sid = 'probe-s' + (++sessionSeq)
      respond(c, { session_id: sid, sessions: [{ id: sid, title: 'probe ' + sessionSeq }], todos: [], live: false })
    }
    return { ok: true }
  },
  onEvent: (cb: (line: string) => void) => {
    feeds.push(cb)
    return () => {
      const i = feeds.indexOf(cb)
      if (i >= 0) feeds.splice(i, 1)
    }
  },
  onExit: () => () => {},
  settingsGet: async () => ({}),
  settingsSet: async () => ({ ok: true }),
  startupMark: () => {},
  surfaceIndex: async () => pluginIndex,
  surfaceCommand: async () => ({ ok: true, data: {} }),
  surfaceAgentToken: async (id: string) => ({ ok: true, token: 'probe-token-' + id }),
  surfaceAgent: async () => ({ ok: true, data: {} }),
  // 终端探针（T13）：ptyTicket 给一个假 WS 地址，数据面由 Playwright routeWebSocket 接住。
  ptyTicket: async () => ({ ok: true, data: { url: 'ws://127.0.0.1:9/pty', ticket: 'probe-ticket', expires_in: 60 } }),
  onSurfaceAgentEvent: (cb: (p: Record<string, unknown>) => void) => {
    agentFeeds.push(cb)
    return () => {
      const i = agentFeeds.indexOf(cb)
      if (i >= 0) agentFeeds.splice(i, 1)
    }
  },
}
;(window as unknown as { desktop: unknown }).desktop = new Proxy(stub, {
  get(t, k) {
    if (k in t) return t[k as string]
    return () => Promise.resolve({ ok: true })
  },
})

const { createRoot } = await import('react-dom/client')
const [{ default: Composer }, { default: SelectionMenu }, { TerminalPane }] = await Promise.all([
  import('../../src/components/Composer'),
  import('../../src/components/SelectionMenu'),
  import('../../src/components/terminal/TerminalPane'),
])
const { setPluginBaseUrlForTest } = await import('../../src/surfaces/plugin/loader')
setPluginBaseUrlForTest((id: string) => \`/e2e/${path.basename(PROBE_DIR)}/plugins/\${id}\`)
const { useAppStore } = await import('../../src/store/useAppStore')

createRoot(document.getElementById('root')!).render(
  <div style={{ display: 'flex', flexDirection: 'column', height: '100vh', background: 'var(--bg)' }}>
    <div style={{ position: 'fixed', left: 400, top: 20, width: 420, height: 200, minHeight: 0, border: '1px solid #444' }}>
      <TerminalPane tabId="t-quote" ptyId="p-1" />
    </div>
    <div style={{ flex: '1 1 auto', minHeight: 0 }} />
    <Composer />
    <SelectionMenu />
  </div>,
)

const w = window as unknown as Record<string, unknown>
w.__probe = {
  store: useAppStore,
  // 插件世界里那次调用（host 是 loader 给的，token 在 loader 闭包里）
  command: (name: string, payload?: unknown) =>
    (globalThis as Record<string, unknown>).__hostQuote
      ? (globalThis as any).__hostQuote.command(name, payload)
      : Promise.resolve({ ok: false, reason: 'no_host' }),
  hostShape: () => {
    const host = (globalThis as Record<string, unknown>).__hostQuote as Record<string, unknown> | undefined
    return host ? { keys: Object.keys(host).sort(), events: typeof host.events } : null
  },
  // 草稿与 chip 只看 DOM 事实（不读内部 state）
  draft: () => (document.querySelector('textarea.input') as HTMLTextAreaElement | null)?.value ?? '',
  chips: () => [...document.querySelectorAll('[data-quote-chip]')].map((n) => n.getAttribute('data-quote-chip')),
  removeChip: () => {
    const btn = document.querySelector('[data-quote-chip] .attach-x') as HTMLElement | null
    btn?.click()
    return !!btn
  },
  sent: () => sent,
  sentTypes: () => sent.map((c) => c.type),
  sessionId: () => useAppStore.getState().activeSessionId ?? '',
  turns: () => useAppStore.getState().turns.length,
  newSession: () => useAppStore.getState().newSession(),
}

// 真启动路径（mock transport）；会话在测试里显式建（这样 no_session 那条也能测到）。
void useAppStore.getState().start(${JSON.stringify(WS)})
`)

fs.writeFileSync(path.join(PROBE_DIR, 'vite.config.mts'), `
import { defineConfig } from 'vite'
import react from '@vitejs/plugin-react'
import tailwindcss from '@tailwindcss/vite'
import path from 'path'
const APP = path.resolve(__dirname, '../..')
export default defineConfig({ root: APP, plugins: [react(), tailwindcss()], server: { fs: { allow: [APP] } } })
`)

const server = spawn('node', [path.join(APP, 'node_modules', 'vite', 'bin', 'vite.js'), '--port', String(PORT), '--strictPort', '--config', path.join(PROBE_DIR, 'vite.config.mts')], { cwd: APP, stdio: 'pipe' })
server.stderr.on('data', (d) => { const s = String(d); if (!/ready in|Local:/.test(s)) process.stderr.write(s) })
const cleanup = () => {
  try { server.kill('SIGTERM') } catch { /* 已退出 */ }
  try { fs.rmSync(PROBE_DIR, { recursive: true, force: true }) } catch { /* 忽略 */ }
}
process.on('exit', cleanup)

const fails = []
function check(label, cond, detail = '') {
  if (cond) console.log(`  ✅ ${label}`)
  else { fails.push(label); console.log(`  ❌ ${label}${detail ? ' —— ' + detail : ''}`) }
}

try {
  await waitProbePage(PROBE_URL, { marker: PROBE_MARKER, probe: 'e2e:composer-quote', child: server })
  const browser = await chromium.launch({ headless: true, channel: 'chrome' })
  const page = await browser.newPage({ viewport: { width: 1100, height: 800 } })
  page.setDefaultTimeout(5000)
  const errs = []
  page.on('pageerror', (e) => errs.push('pageerror: ' + e.message))
  // 终端探针（T13）：WS 数据面用 Playwright 的 routeWebSocket 拦下来，推一段可见输出，
  // 让 TerminalPane 走 replaying → live（菜单「引用当前屏幕」引的就是这块屏幕缓冲）。
  await page.routeWebSocket(/\/pty\?ticket=/, (ws) => {
    ws.onMessage(() => {})
    const ctrl = (o) => Buffer.concat([Buffer.from([0]), Buffer.from(JSON.stringify(o))])
    ws.send(ctrl({ t: 'hello' }))
    ws.send(ctrl({ t: 'reset' }))
    ws.send(Buffer.from('hello from stub terminal\r\n$ ls -la\r\n'))
  })
  await page.goto(PROBE_URL, { waitUntil: 'domcontentloaded', timeout: 30000 })
  await page.waitForFunction(() => !!window.__probe, null, { timeout: 30000 })
  // 等真 loader 把探针插件装上（host 由 apply 交出来）
  await page.waitForFunction(() => !!globalThis.__hostQuote, null, { timeout: 15000 })

  const call = (name, payload) => page.evaluate(([n, p]) => window.__probe.command(n, p), [name, payload])
  const draft = () => page.evaluate(() => window.__probe.draft())
  const chips = () => page.evaluate(() => [...document.querySelectorAll('[data-quote-chip]')].map((n) => n.getAttribute('data-quote-chip')))
  const chipFacts = () => page.evaluate(() => [...document.querySelectorAll('[data-quote-chip]')].map((n) => ({
    title: n.getAttribute('data-quote-chip'),
    hasComment: n.getAttribute('data-has-comment') === '1',
    comment: n.querySelector('.quote-chip-comment')?.textContent ?? '',
    label: n.innerText,
  })))
  const editorOpen = () => page.evaluate(() => !!document.querySelector('[data-quote-editor]'))
  const sentTypes = () => page.evaluate(() => window.__probe.sentTypes())
  const askBatches = () => page.evaluate(() => window.__probe.sent().filter((c) => c.type === 'ask_batch'))
  const textOfMessage = (batch, i = 0) => {
    const blocks = batch?.payload?.messages?.[i]?.content ?? []
    return blocks.filter((b) => b.type === 'text').map((b) => b.content).join('\n')
  }
  const waitChips = (n) => page.waitForFunction((want) => document.querySelectorAll('[data-quote-chip]').length === want, n, { timeout: 3000 })
  const waitEditorClosed = () => page.waitForFunction(() => !document.querySelector('[data-quote-editor]'), null, { timeout: 3000 })
  const openEditor = async () => {
    await page.click('[data-quote-chip] [data-quote-edit]')
    await page.waitForSelector('[data-quote-editor]', { timeout: 3000 })
  }
  const createSession = async () => {
    const prev = await page.evaluate(() => window.__probe.sessionId())
    await page.evaluate(() => window.__probe.newSession())
    await page.waitForFunction((p) => !!window.__probe.sessionId() && window.__probe.sessionId() !== p, prev, { timeout: 8000 })
  }

  console.log('\nT1 host 的形状：command + onEvent，没有 events')
  const shape = await page.evaluate(() => window.__probe.hostShape())
  check('host.onEvent 在', Array.isArray(shape?.keys) && shape.keys.includes('onEvent'), JSON.stringify(shape))
  check('host.events 不在', shape?.events === 'undefined', JSON.stringify(shape))

  console.log('\nT2 没有活动会话 → no_session（不静默写进另一份草稿）')
  const noSession = await call('composer.quote', { text: '没有会话时', source: { id: 'sel-0', title: '讲义' } })
  check('回执 no_session', noSession?.ok === false && noSession?.reason === 'no_session', JSON.stringify(noSession))
  check('草稿还是空的', (await draft()) === '', JSON.stringify(await draft()))
  check('没有 chip', (await chips()).length === 0, JSON.stringify(await chips()))

  console.log('\nT3 引用只挂来源 chip（原文不进输入框），编辑器可看原文')
  await page.evaluate(() => window.__probe.newSession())
  await page.waitForFunction(() => !!window.__probe.sessionId(), null, { timeout: 8000 })
  await page.click('textarea.input')
  await page.keyboard.type('我的问题：')
  const okQuote = await call('composer.quote', { text: '  选中了一段讲义  ', source: { id: 'sel-1', title: '讲义 p.12' } })
  check('回执 ok', okQuote?.ok === true, JSON.stringify(okQuote))
  await waitChips(1)
  const d1 = await draft()
  check('引用原文不再塞进输入框（只显示来源 chip）', d1 === '我的问题：' && !d1.includes('选中了一段讲义'), JSON.stringify(d1))
  const c1 = await chipFacts()
  check('chip 文案 = source.title', c1.length === 1 && c1[0].title === '讲义 p.12', JSON.stringify(c1))
  check('未评论时 chip 显示「＋评论」且无评论摘要', c1[0].hasComment === false && c1[0].comment === '', JSON.stringify(c1[0]))
  check('用户已打的字还在', d1.startsWith('我的问题：'), JSON.stringify(d1))

  console.log('\nT3b 评论编辑器：看原文 → 写评论 → 保存 / Esc 放弃 / 点外部保存')
  await openEditor()
  const previewText = await page.locator('.quote-editor-text').innerText()
  check('编辑器显示引用原文预览', previewText.includes('选中了一段讲义'), JSON.stringify(previewText))
  await page.fill('[data-quote-comment-input]', '临时评论不要保存')
  await page.keyboard.press('Escape')
  await waitEditorClosed()
  check('Esc 关闭编辑器', (await editorOpen()) === false)
  check('Esc 放弃未保存的评论（chip 仍无评论）', (await chipFacts())[0].hasComment === false, JSON.stringify(await chipFacts()))
  await openEditor()
  await page.fill('[data-quote-comment-input]', '把这段写短一点')
  await page.click('[data-quote-comment-save]')
  await waitEditorClosed()
  const c2 = await chipFacts()
  check('保存后 chip 带评论摘要（data-has-comment + 文案）',
    c2[0].hasComment === true && c2[0].comment.includes('把这段写短一点'), JSON.stringify(c2))
  await openEditor()
  const savedComment = await page.inputValue('[data-quote-comment-input]')
  check('再次打开编辑器回显已保存的评论', savedComment === '把这段写短一点', JSON.stringify(savedComment))
  await page.click('[data-quote-comment-cancel]')
  await waitEditorClosed()
  check('取消不丢已保存的评论', (await chipFacts())[0].hasComment === true)

  console.log('\nT4 绝不自动发送（D7）')
  check('没有任何 ask_batch 发出去', !(await sentTypes()).includes('ask_batch'), JSON.stringify(await sentTypes()))
  check('会话里没有多出轮次', (await page.evaluate(() => window.__probe.turns())) === 0, String(await page.evaluate(() => window.__probe.turns())))
  check('输入框里仍有内容（不是被发送清空）', (await draft()) === '我的问题：')

  console.log('\nT5 重复投递 / 同文不同来源 → 同一段文本只挂一枚 chip（不重复发送）')
  const again = await call('composer.quote', { text: '选中了一段讲义', source: { id: 'sel-1', title: '讲义 p.12' } })
  check('重复投递仍回 ok（幂等，不是错误）', again?.ok === true, JSON.stringify(again))
  check('chip 仍是一枚', (await chips()).length === 1, JSON.stringify(await chips()))
  const other = await call('composer.quote', { text: '选中了一段讲义', source: { id: 'sel-2', title: '另一份讲义' } })
  check('换来源仍 ok', other?.ok === true, JSON.stringify(other))
  check('同文不同来源仍只一枚 chip（引用正文只发一遍）', (await chips()).length === 1, JSON.stringify(await chips()))
  check('已有 chip 的评论保留', (await chipFacts())[0].comment.includes('把这段写短一点'), JSON.stringify(await chipFacts()))

  console.log('\nT6 移除 chip 不动正文；点编辑器外部 = 保存并关闭')
  await page.click('[data-quote-chip] .attach-x')
  await waitChips(0)
  check('× 移除引用 chip', (await chips()).length === 0, JSON.stringify(await chips()))
  check('正文一个字都没少', (await draft()) === '我的问题：', JSON.stringify(await draft()))
  const readd = await call('composer.quote', { text: '选中了一段讲义', source: { id: 'sel-1', title: '讲义 p.12' } })
  check('重新引用 ok', readd?.ok === true, JSON.stringify(readd))
  await waitChips(1)
  check('重新引用后评论为空（新的一枚 chip）', (await chipFacts())[0].hasComment === false, JSON.stringify(await chipFacts()))
  await openEditor()
  await page.fill('[data-quote-comment-input]', '改短一点')
  await page.click('textarea.input')
  await waitEditorClosed()
  const c3 = await chipFacts()
  check('点编辑器外部 → 编辑器关闭并保存评论', c3[0].hasComment === true && c3[0].comment.includes('改短一点'), JSON.stringify(c3))

  console.log('\nT7 拒绝：空文本 / 超 8 KiB / 非字符串')
  check('空文本 → invalid_input', (await call('composer.quote', { text: '   ' }))?.reason === 'invalid_input')
  check('缺 text → invalid_input', (await call('composer.quote', {}))?.reason === 'invalid_input')
  check('数字 text → invalid_input', (await call('composer.quote', { text: 42 }))?.reason === 'invalid_input')
  check('8 KiB+1 → invalid_input', (await call('composer.quote', { text: 'x'.repeat(8193) }))?.reason === 'invalid_input')
  check('拒绝没有改动草稿 / chip', (await draft()) === '我的问题：' && (await chips()).length === 1)

  console.log('\nT8 换会话：引用属于那份草稿（不串台，切回来连同评论原样还在）')
  const firstId = await page.evaluate(() => window.__probe.sessionId())
  await createSession()
  const second = await call('composer.quote', { text: '第二个会话的引用', source: { id: 'sel-9', title: '另一课' } })
  check('第二个会话回执 ok', second?.ok === true, JSON.stringify(second))
  await waitChips(1)
  check('新会话的草稿为空（引用正文不落输入框）', (await draft()) === '', JSON.stringify(await draft()))
  check('新会话 chip 只有一枚且是新课的', (await chips())[0] === '另一课', JSON.stringify(await chips()))
  await page.evaluate((id) => window.__probe.store.getState().setActiveSession(id), firstId)
  await page.waitForFunction((id) => window.__probe.sessionId() === id, firstId, { timeout: 5000 })
  await waitChips(1)
  const backChip = await chipFacts()
  check('切回来草稿 = 第一个会话那份', (await draft()) === '我的问题：', JSON.stringify(await draft()))
  check('切回来的 chip + 评论也回来了', backChip[0].title === '讲义 p.12' && backChip[0].comment.includes('改短一点'), JSON.stringify(backChip))

  console.log('\nT9 发送：引用 + 评论拼进消息正文，chip 清空；↑ 历史能回填引用与评论')
  const beforeSend = (await askBatches()).length
  await page.click('.send-btn')
  await page.waitForFunction((n) => window.__probe.sent().filter((c) => c.type === 'ask_batch').length > n, beforeSend, { timeout: 5000 })
  const batches = await askBatches()
  const sentText = textOfMessage(batches[batches.length - 1])
  check('ask_batch 文本以 <quote source="讲义 p.12"> 开头',
    sentText.startsWith('<quote source="讲义 p.12">\n选中了一段讲义\n</quote>\n<comment>\n改短一点\n</comment>'), JSON.stringify(sentText))
  check('用户正文在引用块之后（空一行）', sentText.endsWith('\n\n我的问题：'), JSON.stringify(sentText))
  await waitChips(0)
  check('发送后引用 chip 清空', (await chips()).length === 0, JSON.stringify(await chips()))
  check('发送后草稿清空', (await draft()) === '', JSON.stringify(await draft()))
  check('发送后编辑器关闭', (await editorOpen()) === false)

  // ↑ 历史：刚发的这条带引用 + 评论，必须原样回填（引用正文不在 text 里，靠 quotes 快照）
  await page.click('textarea.input')
  await page.keyboard.press('ArrowUp')
  await waitChips(1)
  const histChip = await chipFacts()
  check('↑ 回填正文', (await draft()) === '我的问题：', JSON.stringify(await draft()))
  check('↑ 回填引用 chip 与评论', histChip[0].title === '讲义 p.12' && histChip[0].comment.includes('改短一点'), JSON.stringify(histChip))

  console.log('\nT10 会话正文选中文本 → 右键：复制 / 引用到会话（+ 评论随消息发送）')
  await createSession()
  await page.evaluate(() => {
    const d = document.createElement('div')
    d.id = 'probe-scope'
    d.setAttribute('data-quote-scope', 'narrative')
    d.style.cssText = 'position:fixed;left:20px;top:20px;width:320px;color:#fff;background:#111;padding:8px'
    d.textContent = '这是会话正文里的选中文本'
    document.body.appendChild(d)
  })
  const selectIn = async (sel) => {
    await page.evaluate((q) => {
      const el = document.querySelector(q)
      const range = document.createRange()
      range.selectNodeContents(el)
      const s = window.getSelection()
      s.removeAllRanges()
      s.addRange(range)
      const r = el.getBoundingClientRect()
      el.dispatchEvent(new MouseEvent('contextmenu', { bubbles: true, cancelable: true, clientX: r.left + 6, clientY: r.top + 6 }))
    }, sel)
    await page.waitForSelector('[data-selection-menu]', { timeout: 2000 }).catch(() => null)
    return page.evaluate(() => !!document.querySelector('[data-selection-menu]'))
  }
  const clearSel = () => page.evaluate(() => window.getSelection()?.removeAllRanges())

  check('正文里选中后右键 → 菜单出现', await selectIn('#probe-scope'))
  check('菜单有两项（复制 / 引用到会话）',
    (await page.evaluate(() => document.querySelectorAll('[data-selection-menu] .ctx-item').length)) === 2)
  await clearSel()
  await page.click('[data-sel-quote]')
  await page.waitForSelector('[data-quote-confirm-dialog]', { timeout: 3000 })
  const dlgText = await page.locator('.quote-confirm-text').innerText()
  check('点「引用到会话」先弹二次确认弹窗（展示引用原文）', dlgText.includes('这是会话正文里的选中文本'), JSON.stringify(dlgText))
  check('弹窗未确认时不挂 chip、草稿仍为空',
    (await chips()).length === 0 && (await draft()) === '', JSON.stringify({ chips: await chips(), draft: await draft() }))
  check('菜单在弹窗出现后已关闭', !(await page.evaluate(() => !!document.querySelector('[data-selection-menu]'))))
  await page.keyboard.press('Escape')
  await page.waitForFunction(() => !document.querySelector('[data-quote-confirm-dialog]'), null, { timeout: 3000 })
  check('Esc 取消弹窗：不挂 chip', (await chips()).length === 0, JSON.stringify(await chips()))
  // 重新选中 → 引用 → 在弹窗里写评论 → 确认 → 才挂到输入框
  await selectIn('#probe-scope')
  await clearSel()
  await page.click('[data-sel-quote]')
  await page.waitForSelector('[data-quote-confirm-dialog]', { timeout: 3000 })
  await page.fill('[data-quote-confirm-input]', '这里语气太硬，改柔一点')
  await page.click('[data-quote-confirm-ok]')
  await waitChips(1)
  check('确认后弹窗关闭', !(await page.evaluate(() => !!document.querySelector('[data-quote-confirm-dialog]'))))
  check('「引用到会话」只挂来源 chip（原文不进输入框）', (await draft()) === '', JSON.stringify(await draft()))
  check('引用带来源 chip = 对话选中', (await chips())[0] === '对话选中', JSON.stringify(await chips()))
  const selChip = await chipFacts()
  check('弹窗里写的评论随引用挂到 chip 上', selChip[0].hasComment === true && selChip[0].comment.includes('这里语气太硬'), JSON.stringify(selChip))
  // 输入框仍保留修改能力：点 chip 打开评论编辑器，弹窗写的评论已回显且可再改
  await openEditor()
  const selPrefill = await page.inputValue('[data-quote-comment-input]')
  check('编辑器回显弹窗里写的评论', selPrefill === '这里语气太硬，改柔一点', JSON.stringify(selPrefill))
  await page.fill('[data-quote-comment-input]', '这里语气太硬，改柔一点（输入框补改）')
  await page.click('[data-quote-comment-save]')
  await waitEditorClosed()
  check('输入框里改评论生效（覆盖弹窗里的版本）', (await chipFacts())[0].comment.includes('输入框补改'), JSON.stringify(await chipFacts()))
  const beforeSelSend = (await askBatches()).length
  await page.click('.send-btn')
  await page.waitForFunction((n) => window.__probe.sent().filter((c) => c.type === 'ask_batch').length > n, beforeSelSend, { timeout: 5000 })
  const selBatch = (await askBatches()).slice(-1)[0]
  const selText = textOfMessage(selBatch)
  check('选中引用 + 评论随消息发送',
    selText === '<quote source="对话选中">\n这是会话正文里的选中文本\n</quote>\n<comment>\n这里语气太硬，改柔一点（输入框补改）\n</comment>', JSON.stringify(selText))
  await waitChips(0)
  check('选中引用发送后 chip 清空', (await chips()).length === 0)

  // 复制保留 Markdown：正文里一段**加粗** + 列表，复制出来的 text/plain 必须还是 Markdown，
  // 而不是浏览器那种扁平文字（用户报障的正是「加粗/列表/代码围栏全丢了」）。
  await page.evaluate(() => {
    const d = document.getElementById('probe-scope')
    d.innerHTML = '<p>开头 <strong>重点</strong></p><ul><li>甲</li><li>乙</li></ul>'
  })
  // 剪贴板权限：无头 Chromium 里要显式授予，否则 navigator.clipboard.write 直接抛。
  const ctx2 = page.context()
  await ctx2.grantPermissions(['clipboard-read', 'clipboard-write']).catch(() => {})
  await selectIn('#probe-scope')
  await clearSel()
  await page.click('[data-sel-copy]')
  await page.waitForTimeout(120)
  const clip = await page.evaluate(async () => {
    try { return await navigator.clipboard.readText() } catch { return '' }
  })
  check('复制的是 Markdown（加粗保留）', clip.includes('开头 **重点**'), JSON.stringify(clip))
  check('列表保留成 - 项', clip.includes('- 甲') && clip.includes('- 乙'), JSON.stringify(clip))

  // 作用域外（body 直接选中）→ 不接管，系统菜单照常
  const outside = await page.evaluate(() => {
    const d = document.createElement('div')
    d.id = 'probe-outside'
    d.style.cssText = 'position:fixed;left:20px;top:120px;width:320px'
    d.textContent = '不在作用域里的文本'
    document.body.appendChild(d)
    const range = document.createRange()
    range.selectNodeContents(d)
    const s = window.getSelection()
    s.removeAllRanges()
    s.addRange(range)
    d.dispatchEvent(new MouseEvent('contextmenu', { bubbles: true, cancelable: true, clientX: 30, clientY: 130 }))
    return !!document.querySelector('[data-selection-menu]')
  })
  check('作用域外右键 → 不接管（放行系统菜单）', outside === false)
  await clearSel()

  // 输入框里右键 → 不接管（粘贴/拼写菜单不能被吃掉）
  const inInput = await page.evaluate(() => {
    const ta = document.querySelector('textarea.input')
    ta.focus()
    ta.setSelectionRange(0, Math.min(2, ta.value.length))
    ta.dispatchEvent(new MouseEvent('contextmenu', { bubbles: true, cancelable: true, clientX: 40, clientY: 40 }))
    return !!document.querySelector('[data-selection-menu]')
  })
  check('输入框里右键 → 不接管', inInput === false)

  console.log('\nT11 图片压缩黄色提示：发送后必须消失（2027-01 报障）')
  await createSession()
  // 当前模型要有图片输入能力（隐藏的 <input type=file> 才会渲染）
  await page.evaluate(() => {
    const st = window.__probe.store.getState()
    const prov = st.settings.provider.active
    const model = st.model
    const cfg = st.settings.provider[prov]
    window.__probe.store.setState({
      settings: {
        ...st.settings,
        provider: {
          ...st.settings.provider,
          [prov]: { ...cfg, input_types: { ...(cfg.input_types ?? {}), [model]: ['text', 'image'] } },
        },
      },
    })
  })
  await page.waitForSelector('input[type=file]', { state: 'attached', timeout: 3000 })
  const bigUrl = await page.evaluate(() => {
    const c = document.createElement('canvas')
    c.width = 1300
    c.height = 1300
    const ctx = c.getContext('2d')
    const img = ctx.createImageData(c.width, c.height)
    let x = 2463534242
    const next = () => {
      x ^= x << 13
      x >>>= 0
      x ^= x >>> 17
      x ^= x << 5
      x >>>= 0
      return x
    }
    for (let i = 0; i < img.data.length; i += 4) {
      img.data[i] = next() >>> 24
      img.data[i + 1] = next() >>> 24
      img.data[i + 2] = next() >>> 24
      img.data[i + 3] = 255
    }
    ctx.putImageData(img, 0, 0)
    return c.toDataURL('image/png')
  })
  check('测试图确实超过附件压缩阈值（>3MiB data URL）', bigUrl.length > 3 * 1024 * 1024, String(bigUrl.length))
  await page.locator('input[type=file]').setInputFiles({ name: 'big-noise.png', mimeType: 'image/png', buffer: Buffer.from(bigUrl.split(',')[1], 'base64') })
  await page.waitForFunction(() => document.querySelectorAll('.cy-im').length === 1, null, { timeout: 15000 })
  const noticeText = await page.evaluate(() => document.querySelector('.attach-notice')?.textContent ?? '')
  check('压缩后出现黄色提示', /压缩|compress/i.test(noticeText), JSON.stringify(noticeText))
  check('图片附件缩略图在', (await page.evaluate(() => document.querySelectorAll('.cy-im').length)) === 1)
  const beforeImgSend = (await askBatches()).length
  await page.click('.send-btn')
  await page.waitForFunction((n) => window.__probe.sent().filter((c) => c.type === 'ask_batch').length > n, beforeImgSend, { timeout: 8000 })
  const imgBatch = (await askBatches()).slice(-1)[0]
  const imgBlocks = imgBatch?.payload?.messages?.[0]?.content ?? []
  check('ask_batch 带上了图片块', imgBlocks.some((b) => b.type === 'image'), JSON.stringify(imgBlocks.map((b) => b.type)))
  await page.waitForFunction(() => !document.querySelector('.attach-notice'), null, { timeout: 3000 }).catch(() => null)
  check('发送后黄色提示消失', (await page.evaluate(() => !document.querySelector('.attach-notice') && !document.querySelector('.attach-notice')?.textContent)))
  check('发送后图片附件清空', (await page.evaluate(() => document.querySelectorAll('.cy-im').length)) === 0)

  console.log('\nT13 终端引用：同样先弹评论确认框（引用当前屏幕 / 评论框聚焦 / 确认挂 chip / 取消）')
  await createSession()
  await page.waitForSelector('.term-pane[data-state="live"]', { timeout: 8000 })
  // xterm 的写入是异步批量的：等屏幕缓冲真的出现那两行再引用（否则场景会偶发拿到空屏）。
  await page.waitForFunction(() => (document.querySelector('.xterm-rows')?.textContent ?? '').includes('hello from stub terminal'), null, { timeout: 5000 })
  const quoteTermScreen = async () => {
    await page.click('.term-host', { button: 'right', position: { x: 24, y: 24 } })
    await page.waitForSelector('.term-menu', { timeout: 3000 })
    const items = await page.evaluate(() => [...document.querySelectorAll('.term-menu [role="menuitem"]')].map((n) => n.textContent ?? ''))
    await page.locator('.term-menu [role="menuitem"]').nth(1).click()
    await page.waitForSelector('[data-quote-confirm-dialog]', { timeout: 3000 })
    return items
  }
  const termMenuItems = await quoteTermScreen()
  check('终端右键菜单有引用项', termMenuItems.some((x) => x.includes('引用当前屏幕')), JSON.stringify(termMenuItems))
  const termDlgText = await page.locator('.quote-confirm-text').innerText()
  const termDlgSrc = await page.locator('.quote-confirm-src').innerText()
  check('终端引用先弹二次确认框（展示屏幕内容）',
    termDlgText.includes('hello from stub terminal') && termDlgText.includes('$ ls -la'), JSON.stringify(termDlgText))
  check('弹窗来源 = 终端', termDlgSrc === '终端', JSON.stringify(termDlgSrc))
  check('终端引用未确认时不挂 chip', (await chips()).length === 0, JSON.stringify(await chips()))
  // 终端 pane 有原生 mousedown（preventDefault + 抢焦点给 xterm）：弹窗里的点击/输入不能被它吞掉。
  await page.click('[data-quote-confirm-input]')
  check('点评论框后焦点在评论框（终端 pane 不抢焦点）',
    (await page.evaluate(() => document.activeElement?.getAttribute('data-quote-confirm-input'))) === '1',
    await page.evaluate(() => document.activeElement?.className ?? ''))
  await page.keyboard.type('终端这段报错了，帮我看看')
  const termComment = await page.inputValue('[data-quote-confirm-input]')
  check('弹窗评论框可键入', termComment === '终端这段报错了，帮我看看', JSON.stringify(termComment))
  await page.keyboard.press('Escape')
  await page.waitForFunction(() => !document.querySelector('[data-quote-confirm-dialog]'), null, { timeout: 3000 })
  check('Esc 取消终端引用：不挂 chip', (await chips()).length === 0, JSON.stringify(await chips()))
  await quoteTermScreen()
  await page.fill('[data-quote-confirm-input]', '终端这段报错了，帮我看看')
  await page.click('[data-quote-confirm-ok]')
  await waitChips(1)
  const termChip = await chipFacts()
  check('终端引用确认后挂来源 chip + 评论',
    termChip[0].title === '终端' && termChip[0].comment.includes('终端这段报错了'), JSON.stringify(termChip))
  check('终端引用同样不把原文塞进输入框', (await draft()) === '', JSON.stringify(await draft()))
  const beforeTermSend = (await askBatches()).length
  await page.click('.send-btn')
  await page.waitForFunction((n) => window.__probe.sent().filter((c) => c.type === 'ask_batch').length > n, beforeTermSend, { timeout: 5000 })
  const termBatch = (await askBatches()).slice(-1)[0]
  const termSent = textOfMessage(termBatch)
  check('终端引用 + 评论随消息发送',
    termSent.startsWith('<quote source="终端">\n')
      && termSent.includes('hello from stub terminal')
      && termSent.includes('<comment>\n终端这段报错了，帮我看看\n</comment>'),
    JSON.stringify(termSent))
  await waitChips(0)

  console.log('\nT14 全程零 pageerror')
  check('pageerror = 0', errs.length === 0, errs.slice(0, 3).join(' | '))

  await browser.close()
} catch (e) {
  cleanup()
  console.error(`\n❌ ${e?.message ?? e}`)
  process.exit(exitCodeOf(e))
}

cleanup()
if (fails.length) {
  console.error(`\n❌ ${fails.length} 条断言失败：\n  - ${fails.join('\n  - ')}`)
  process.exit(1)
}
console.log('\n✅ composer.quote 全部通过')
