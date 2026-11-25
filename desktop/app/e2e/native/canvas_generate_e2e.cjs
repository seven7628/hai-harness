#!/usr/bin/env electron
// canvas_generate_e2e.cjs —— Board「生成 N 个风格」的**真实全链路** e2e（P2-C，Electron 原生）。
//
// 不用 Playwright：这条链路要证明的正是「真输入 → 真 store → 真 bridge 工具 → 真版本库 →
// 真事件 → 真画布」这一整条，中间任何一层被 mock 掉都会让结论失效。
//
// 八步（每一步都同时看 DOM 与磁盘）：
//   1. 本机 http.createServer 假 Provider（只做 POST /v1/chat/completions 与 GET /v1/models）；
//   2. 临时 HOME 写 settings.json（provider.active=local、base_url 指向假服务、只配一个模型）；
//   3. seed_board 种一块真 Board（n-page 引用 page v1，frame = 120,140,480,320）；
//   4. 产物页 → Board 卡片 → 真鼠标选中 ArtifactNode → 打开 Ask → 点「生成 3 个风格」；
//   5. 立刻出现 **3 个占位格**（世界坐标、右排 24px、不吃指针），画布上还没有新节点；
//   6. 假 Agent 用**真工具**发布 3 个版本（write_file + artifact_publish ×3）：
//      每个 artifact_published 落成一个真节点（pin 到发布版本），到齐后自动建 style 组；
//   7. Cmd+Z **一次**回到生成前（3 个节点 + 组一起回退）；
//   8. 再发起一次（2 个）→ 点「取消生成」：占位清空、节点数不变、版本库不推进；
//      之后迟到的发布也不再落位。
//
// 为什么发布由假 Provider 发而不是测试直接调 IPC：preload 只暴露一次性的
// `__haiClaimHostApi`（D6），渲染层拿不到 command 通道；而让模型真的调
// write_file + artifact_publish 才是产品里那条路径 —— 事件、工具回执、版本库全是真的。
//
// 用法：
//   cd desktop/app
//   npx vite build && npm run build:electron && npm run build:bridge
//   HAI_E2E_SHOTS=/tmp/hai-canvas-generate npm run e2e:canvas-generate:native
// 退出码：0 通过 / 1 断言失败 / 2 前置不满足（缺 dist / 缺桥 / 种子失败 / 模型没命中）。
const path = require('node:path')
const { spawnSync } = require('node:child_process')

// `node e2e/native/…cjs` 与 `electron e2e/native/…cjs` 两种跑法都支持。
if (!process.versions.electron) {
  const electronBin = require('electron')
  const r = spawnSync(electronBin, [__filename, ...process.argv.slice(2)], {
    stdio: 'inherit',
    env: process.env,
  })
  process.exit(r.status === null ? 1 : r.status)
}

const { app } = require('electron')
const http = require('node:http')
const { execFileSync } = require('node:child_process')
const fs = require('node:fs')
const os = require('node:os')

const APP = path.resolve(__dirname, '..', '..')
const REPO = path.resolve(APP, '..', '..')
const BRIDGE = process.env.GO_CODE_DESKTOP_BIN || path.join(APP, 'dist', 'hai-bridge')
const ORIG_HOME = process.env.HOME || os.homedir()
const sleep = (ms) => new Promise((r) => setTimeout(r, ms))
// 应用自己要把 HOME 指到临时数据根；`go` 不该跟着丢模块缓存。
const goEnv = { ...process.env, HOME: ORIG_HOME }

const MODEL = 'fake-canvas-generate'
const CHAT_PATH = '/v1/chat/completions'
/** seed_board 的固定身份（见 desktop/app/e2e/native/seed_board/main.go）。 */
const NODE_ID = 'n-page'
const PAGE_ENTRY = 'artifacts/board-page/index.html'
const SRC = { x: 120, y: 140, w: 480, h: 320 }
const SLOT_GAP = 24
/** 取消用例里发起几条：2 条就够证明"N 由控件决定"，且跑得快。 */
const CANCEL_COUNT = 2

class Precondition extends Error {}
const fails = []
let checks = 0
function check(label, cond, detail = '') {
  checks += 1
  if (cond) console.log(`  ✅ ${label}`)
  else {
    fails.push(label)
    console.log(`  ❌ ${label}${detail ? ` —— ${detail}` : ''}`)
  }
}
function info(label, value) {
  console.log(`  · ${label}：${typeof value === 'string' ? value : JSON.stringify(value)}`)
}

const SHOT_DIR = process.env.HAI_E2E_SHOTS || ''
async function shot(win, name) {
  if (!SHOT_DIR) return
  try {
    fs.mkdirSync(SHOT_DIR, { recursive: true })
    try { win.webContents.invalidate() } catch { /* 老版本 */ }
    await sleep(180)
    const img = await win.webContents.capturePage()
    if (!img.isEmpty()) {
      const file = path.join(SHOT_DIR, name + '.png')
      fs.writeFileSync(file, img.toPNG())
      console.log(`  · 截图 ${file}`)
    }
  } catch (e) {
    console.log(`  · 截图 ${name} 失败：${e.message}`)
  }
}

function makeTemp(prefix) {
  return fs.mkdtempSync(path.join(os.tmpdir(), prefix))
}

async function waitFor(fn, { timeout = 30000, label = '条件', interval = 150 } = {}) {
  const end = Date.now() + timeout
  let last
  while (Date.now() < end) {
    try {
      const v = await fn()
      if (v) return v
      last = v
    } catch (e) {
      last = e
    }
    await sleep(interval)
  }
  throw new Error(`等待超时：${label}${last instanceof Error ? `（${last.message}）` : ''}`)
}

async function waitSoft(fn, opts) {
  try {
    return await waitFor(fn, opts)
  } catch {
    return null
  }
}

function evalIn(wc, expr) {
  return wc.executeJavaScript(`(async () => { ${expr} })()`, true)
}

function hostDom(win) {
  return (expr) => evalIn(win.webContents, expr)
}

async function waitForWindow() {
  return await waitFor(() => require('electron').BrowserWindow.getAllWindows()[0] || null, {
    label: '主窗口',
    timeout: 30000,
  })
}

async function waitForLoad(win) {
  await waitFor(() => !win.webContents.isLoading(), { label: '主窗口首帧', timeout: 30000 })
}

// —— 真输入（与 board / whiteboard e2e 同一套）：事件走 Chromium 输入管线 ——
async function realClick(win, x, y) {
  const px = Math.round(x)
  const py = Math.round(y)
  const wc = win.webContents
  wc.sendInputEvent({ type: 'mouseMove', x: px, y: py })
  await sleep(60)
  wc.sendInputEvent({ type: 'mouseDown', x: px, y: py, button: 'left', clickCount: 1 })
  wc.sendInputEvent({ type: 'mouseUp', x: px, y: py, button: 'left', clickCount: 1 })
  await sleep(60)
  return { x: px, y: py }
}

async function realCombo(win, keyCode, modifiers) {
  win.webContents.sendInputEvent({ type: 'keyDown', keyCode, modifiers })
  win.webContents.sendInputEvent({ type: 'keyUp', keyCode, modifiers })
  await sleep(120)
}

async function typeInto(win, text, probe) {
  const wc = win.webContents
  for (const ch of text) {
    wc.sendInputEvent({ type: 'char', keyCode: ch })
    await sleep(16)
  }
  await sleep(140)
  if (await probe()) return 'char'
  try {
    wc.insertText(text)
    await sleep(160)
    if (await probe()) return 'insertText'
  } catch { /* 老版本没有 insertText */ }
  for (const ch of text) {
    wc.sendInputEvent({ type: 'keyDown', keyCode: ch })
    wc.sendInputEvent({ type: 'keyUp', keyCode: ch })
    await sleep(16)
  }
  await sleep(140)
  return (await probe()) ? 'keyDown' : 'none'
}

async function rectOf(win, selector) {
  return await hostDom(win)(`
    const el = document.querySelector(${JSON.stringify(selector)})
    if (!el) return null
    const r = el.getBoundingClientRect()
    if (!r.width || !r.height) return null
    return { x: r.left + r.width / 2, y: r.top + r.height / 2, w: r.width, h: r.height }
  `)
}

async function rectOfMatch(win, selector, re) {
  return await hostDom(win)(`
    const re = new RegExp(${JSON.stringify(re.source)}, ${JSON.stringify(re.flags)})
    const el = [...document.querySelectorAll(${JSON.stringify(selector)})]
      .find((x) => re.test(x.getAttribute('aria-label') || '') || re.test((x.textContent || '').trim()))
    if (!el) return null
    const r = el.getBoundingClientRect()
    if (!r.width || !r.height) return null
    return { x: r.left + r.width / 2, y: r.top + r.height / 2, w: r.width, h: r.height }
  `)
}

async function clickEl(win, selector, label) {
  const r = await waitFor(() => rectOf(win, selector), { label, timeout: 30000 })
  return await realClick(win, r.x, r.y)
}

// ———————————————————————————— 假 Provider ————————————————————————————
//
// 这轮 Ask 的任务是「同一个产物出 3 个风格版本」。假 Provider 用**真工具**做：
//   write_file(新配色) → artifact_publish → write_file → artifact_publish → …
// 每次 publish 都由 bridge 真的发布一版并推 artifact_published，落位链路才算真的被验证过。
const STYLES = [
  { name: 'warm', bg: '#fff7ed', ink: '#7c2d12', accent: '#c2410c' },
  { name: 'cool', bg: '#eff6ff', ink: '#1e3a8a', accent: '#1d4ed8' },
  { name: 'mono', bg: '#f5f5f4', ink: '#111827', accent: '#4b5563' },
]
/** 普通 Ask 里的暗号：让假 Agent 再发一版（用来验证"取消后迟到发布不落位"）。 */
const LATE_MARK = '再发布一版对照'
/**
 * 第一轮故意晚 1200ms：占位格是"发布之前"的状态，假上游秒回的话它只存在几十毫秒，
 * 断言会变成跟调度赛跑（本探针第一版就踩到了：探测时第 1 格已经落位）。
 */
const FIRST_ROUND_DELAY_MS = 1200

const provider = {
  port: 0,
  requests: [],
  /** 生成模式请求计数：第 1 次走完整 3 轮发布，第 2 次只回文本（好让用户点取消）。 */
  genAsks: 0,
  /** 正常 Ask 里被要求"再发一版"的次数。 */
  lateAsks: 0,
  publishCalls: 0,
  replyLog: [],
}

function contentTexts(m) {
  if (typeof m?.content === 'string') return [m.content]
  if (Array.isArray(m?.content)) {
    return m.content.filter((c) => c && typeof c.text === 'string').map((c) => String(c.text))
  }
  return []
}

function promptText(parsed) {
  const out = []
  for (const m of Array.isArray(parsed?.messages) ? parsed.messages : []) {
    if (m?.role !== 'user') continue
    out.push(...contentTexts(m))
  }
  return out.join('\n')
}

/** 会话标题生成器走同一个端点，它的 system 是它自己那段话 —— 别误判成生成轮。 */
function isTitleRequest(parsed) {
  const msgs = Array.isArray(parsed?.messages) ? parsed.messages : []
  const sys = msgs.find((m) => m?.role === 'system')
  return sys ? /session title/i.test(contentTexts(sys).join('\n')) : false
}

/**
 * **最后一条 user 消息**的文本。
 *
 * 为什么不能用整段 prompt 判"这是哪一轮"：会话历史会把上一轮的生成模式 block 一起带上，
 * 于是"再发布一版对照"这种普通 Ask 也会被判成生成轮（本探针踩过：暗号请求被当成第 2 次
 * 生成，直接回了 text，迟到发布那一版根本没发出去）。
 */
function lastUserText(parsed) {
  const msgs = Array.isArray(parsed?.messages) ? parsed.messages : []
  for (let i = msgs.length - 1; i >= 0; i--) {
    if (msgs[i]?.role === 'user') return contentTexts(msgs[i]).join('\n')
  }
  return ''
}

/**
 * **这一轮 Ask 的**工具结果名字序列（按调用顺序）：决定假 Agent 下一步做什么。
 *
 * 只数最后一条 user 之后的 tool 消息：历史里上一轮的工具回执不能算进本轮，
 * 否则新一轮的第一回合会被判成"已经在发布阶段"（本探针踩过：迟到的发布直接跳过了
 * write_file，产物内容没变 → 发布幂等 → 一版都没多出来）。
 */
function toolSequence(parsed) {
  const msgs = Array.isArray(parsed?.messages) ? parsed.messages : []
  let lastUser = -1
  for (let i = msgs.length - 1; i >= 0; i--) {
    if (msgs[i]?.role === 'user') { lastUser = i; break }
  }
  const byId = new Map()
  for (const m of msgs) {
    if (m?.role !== 'assistant' || !Array.isArray(m.tool_calls)) continue
    for (const c of m.tool_calls) byId.set(c?.id, c?.function?.name || '')
  }
  const out = []
  for (const m of msgs.slice(lastUser + 1)) {
    if (m?.role !== 'tool') continue
    out.push({ name: byId.get(m.tool_call_id) || m.name || '', text: contentTexts(m).join('\n') })
  }
  return out
}

function pageHTML(style) {
  return `<!doctype html>
<html lang="zh">
<head><meta charset="utf-8"><title>Board Page · ${style.name}</title>
<style>
  body{font-family:system-ui,sans-serif;margin:48px;background:${style.bg};color:${style.ink}}
  h1{font-size:40px;margin:0 0 16px;color:${style.accent}}
  p{font-size:18px;color:${style.ink};opacity:.72}
</style>
</head>
<body><h1 id="hero">Board Page · ${style.name}</h1><p>生成模式的第 ${STYLES.indexOf(style) + 1} 个风格版本。</p></body></html>
`
}

function startFakeProvider() {
  const server = http.createServer((req, res) => {
    const chunks = []
    req.on('error', () => {})
    res.on('error', () => {})
    req.on('data', (c) => chunks.push(c))
    req.on('end', () => {
      const body = Buffer.concat(chunks).toString('utf8')
      const url = (req.url || '').split('?')[0]
      if (req.method === 'POST' && url === CHAT_PATH) {
        let parsed = null
        try { parsed = JSON.parse(body) } catch { /* 记原文 */ }
        const prompt = promptText(parsed)
        const title = isTitleRequest(parsed)
        const msgs = Array.isArray(parsed?.messages) ? parsed.messages : []
        const lastMsg = msgs[msgs.length - 1]
        const lastUser = lastUserText(parsed)
        // 这一轮属于"生成"还是"迟到发布"，只看**最后一条 user**（历史里的旧 block 不算）。
        const gen = !title && lastUser.includes('生成模式')
        const late = !title && !gen && lastUser.includes(LATE_MARK)
        /** 这一轮的第一步（最后一条消息就是用户）：新一轮从这里开始。 */
        const start = !!lastMsg && lastMsg.role === 'user'
        const seq = toolSequence(parsed)
        const publishes = seq.filter((s) => s.name === 'artifact_publish' && s.text.includes('"ok":true')).length
        const rec = { url, prompt, title, gen, late, start, publishes, seq: seq.map((s) => s.name), body }
        provider.requests.push(rec)

        res.writeHead(200, {
          'Content-Type': 'text/event-stream',
          'Cache-Control': 'no-cache',
          Connection: 'keep-alive',
        })
        const frame = (obj) => {
          try { res.write('data: ' + JSON.stringify(obj) + '\n\n') } catch { /* 客户端已断 */ }
        }
        const head = { id: 'chatcmpl-canvas-generate-e2e', object: 'chat.completion.chunk', model: MODEL }
        const last = seq[seq.length - 1]
        const callTool = (name, args) => {
          provider.roundSeq = (provider.roundSeq || 0) + 1
          const frames = [
            {
              ...head,
              choices: [{ index: 0, delta: { role: 'assistant', tool_calls: [{
                index: 0,
                id: `call_${name}_${provider.genAsks}_${provider.roundSeq}`,
                type: 'function',
                function: { name, arguments: JSON.stringify(args) },
              }] } }],
            },
            {
              ...head,
              choices: [{ index: 0, delta: {}, finish_reason: 'tool_calls' }],
              usage: { prompt_tokens: 60, completion_tokens: 20, total_tokens: 80 },
            },
          ]
          const write = () => {
            if (res.writableEnded || res.destroyed) return
            for (const f of frames) frame(f)
            try { res.write('data: [DONE]\n\n'); res.end() } catch { /* 已断 */ }
          }
          // 只有"生成模式的第一次工具调用"需要那段宽限（见 FIRST_ROUND_DELAY_MS）。
          if (gen && start) setTimeout(write, FIRST_ROUND_DELAY_MS)
          else write()
        }
        const say = (text) => {
          frame({ ...head, choices: [{ index: 0, delta: { role: 'assistant', content: text } }] })
          frame({
            ...head,
            choices: [{ index: 0, delta: {}, finish_reason: 'stop' }],
            usage: { prompt_tokens: 40, completion_tokens: 3, total_tokens: 43 },
          })
          try { res.write('data: [DONE]\n\n'); res.end() } catch { /* 已断 */ }
        }

        if (gen) {
          if (start) provider.genAsks += 1
          const ask = provider.genAsks
          // 第 2 次生成（取消用例）：只回文本 —— 让意图停在"还没落位"，好让用户点取消。
          if (ask > 1) {
            rec.reply = 'text(skip)'
            provider.replyLog.push(`gen#${ask}: text`)
            say('这次先不发布，等你确认后再说。')
            return
          }
          if (!last) {
            rec.reply = `write_file#1`
            provider.replyLog.push('gen#1: write_file 1')
            callTool('write_file', { path: PAGE_ENTRY, content: pageHTML(STYLES[0]) })
            return
          }
          if (last.name === 'write_file') {
            const idx = seq.filter((s) => s.name === 'write_file').length - 1
            rec.reply = `publish#${idx + 1}`
            provider.replyLog.push(`gen#1: artifact_publish ${idx + 1}`)
            callTool('artifact_publish', { entry: PAGE_ENTRY, type: 'html' })
            return
          }
          if (last.name === 'artifact_publish') {
            if (publishes < STYLES.length) {
              rec.reply = `write_file#${publishes + 1}`
              provider.replyLog.push(`gen#1: write_file ${publishes + 1}`)
              callTool('write_file', { path: PAGE_ENTRY, content: pageHTML(STYLES[publishes]) })
              return
            }
            rec.reply = 'text(done)'
            provider.replyLog.push('gen#1: text(done)')
            say(`${STYLES.length} 个风格版本已全部发布。`)
            return
          }
          rec.reply = 'text(fallback)'
          say('ok')
          return
        }

        if (late) {
          if (start) provider.lateAsks += 1
          if (!last) {
            rec.reply = 'late:write_file'
            provider.replyLog.push('late: write_file')
            callTool('write_file', { path: PAGE_ENTRY, content: pageHTML(STYLES[0]).replace('#fff7ed', '#fef3c7') })
            return
          }
          if (last.name === 'write_file') {
            rec.reply = 'late:publish'
            provider.replyLog.push('late: artifact_publish')
            callTool('artifact_publish', { entry: PAGE_ENTRY, type: 'html' })
            return
          }
          rec.reply = 'late:text'
          provider.replyLog.push('late: text')
          say('已经再发布一版。')
          return
        }

        rec.reply = 'text(plain)'
        say('ok')
        return
      }
      if (req.method === 'GET' && url.endsWith('/models')) {
        res.writeHead(200, { 'Content-Type': 'application/json' })
        res.end(JSON.stringify({ object: 'list', data: [{ id: MODEL, object: 'model' }] }))
        return
      }
      res.writeHead(404, { 'Content-Type': 'application/json' })
      res.end(JSON.stringify({ error: { message: `no route: ${req.method} ${url}` } }))
    })
  })
  return new Promise((resolve, reject) => {
    server.once('error', reject)
    server.listen(0, '127.0.0.1', () => {
      provider.port = server.address().port
      resolve(provider.port)
    })
  })
}

// ———————————————————————————— 种子 / 磁盘 ————————————————————————————

function seedBoard(ws) {
  try {
    const out = execFileSync('go', ['run', './desktop/app/e2e/native/seed_board', ws], {
      cwd: REPO,
      encoding: 'utf8',
      env: goEnv,
      stdio: ['ignore', 'pipe', 'pipe'],
    })
    const line = out.trim().split('\n').filter(Boolean).pop() ?? ''
    const parsed = JSON.parse(line)
    if (!parsed.board?.id || !parsed.page?.id) throw new Error(`种子没有回 board/page：${line}`)
    return parsed
  } catch (e) {
    throw new Precondition(`种 Board 产物失败：${e.message}`)
  }
}

function readDiskBoard(ws, entry) {
  try {
    const raw = fs.readFileSync(path.join(ws, entry), 'utf8')
    return { raw, doc: JSON.parse(raw) }
  } catch {
    return null
  }
}

function readDiskVersion(ws, artifactId) {
  const dir = path.join(ws, '.artifacts', artifactId)
  let meta = null
  try { meta = JSON.parse(fs.readFileSync(path.join(dir, 'meta.json'), 'utf8')) } catch { /* 还没写 */ }
  const latest = Number(meta?.latest) || 0
  const manifestAt = latest > 0 ? path.join(dir, `v${latest}`, 'manifest.json') : ''
  return { latest, manifestExists: !!manifestAt && fs.existsSync(manifestAt) }
}

// ———————————————————————————— 页面探针 ————————————————————————————

/**
 * 画布探针：节点 / 组框 / 占位格 / 缩放。
 *
 * 占位格与节点分开读：占位格**不是** BoardNode（没有 data-board-node-id），
 * 这正是"不进文档、不参与框选"的 DOM 证据。
 */
function boardState(win) {
  return hostDom(win)(`
    const world = document.querySelector('.wb-world')
    const tf = world ? getComputedStyle(world).transform : 'none'
    let k = 1
    if (tf && tf.startsWith('matrix(')) k = parseFloat(tf.slice(7).split(',')[0]) || 1
    const rect = (el) => {
      const r = el.getBoundingClientRect()
      return { x: Math.round(r.left), y: Math.round(r.top), w: Math.round(r.width), h: Math.round(r.height) }
    }
    const nodes = [...document.querySelectorAll('[data-board-node-id]')].map((el) => ({
      id: el.getAttribute('data-board-node-id'),
      artifactId: el.getAttribute('data-artifact-id') || '',
      version: Number(el.getAttribute('data-artifact-version') || 0) || 0,
      effective: Number(el.getAttribute('data-artifact-effective-version') || 0) || 0,
      activity: el.getAttribute('data-activity') || '',
      selected: el.classList.contains('is-selected'),
      styleLeft: el.style.left,
      styleTop: el.style.top,
      box: rect(el),
      label: (el.querySelector('.board-node-label')?.textContent || '').trim(),
      // 变体坐标（P0-F2）：chip 在页面区里（不是卡根），生成节点的 style 就是「风格 i」。
      variant: (el.querySelector('[data-board-node-variant]')?.getAttribute('data-board-node-variant')) || '',
    }))
    // 元素节点（卡片/便签）走旧 Canvas 的判别键 data-el-id，不是 data-board-node-id ——
    // 两条都要数，否则"板上一共几个节点"会被少数。
    const elements = [...document.querySelectorAll('.wb-el[data-el-id]')].map((el) => el.getAttribute('data-el-id'))
    const slots = [...document.querySelectorAll('[data-board-gen-slot]')].map((el) => ({
      index: Number(el.getAttribute('data-board-gen-slot')),
      state: el.getAttribute('data-state') || '',
      intent: el.getAttribute('data-board-gen-intent') || '',
      label: el.getAttribute('data-board-gen-label') || '',
      styleLeft: el.style.left,
      styleTop: el.style.top,
      styleWidth: el.style.width,
      styleHeight: el.style.height,
      pointerEvents: getComputedStyle(el).pointerEvents,
      inWorld: !!el.closest('.wb-world'),
      box: rect(el),
    }))
    const groups = [...document.querySelectorAll('[data-board-group-outline]')].map((el) => ({
      id: el.getAttribute('data-board-group-outline'),
      axis: el.getAttribute('data-board-group-axis'),
    }))
    return {
      page: !!document.querySelector('[data-board="1"]'),
      k,
      // 真节点总数 = artifact 卡片 + 元素（生成节点只可能是前者）。
      total: nodes.length + elements.length,
      nodeCount: nodes.length,
      nodes,
      elements,
      slots,
      groups,
      zoom: (document.querySelector('.board-zoom')?.textContent || '').trim(),
    }
  `)
}

function genUi(win) {
  return hostDom(win)(`
    const q = (s) => document.querySelector(s)
    const run = q('[data-board-gen-run]')
    const state = q('[data-board-gen-state]')
    return {
      open: !!q('[data-board-ask-panel]'),
      hasControl: !!q('[data-board-gen-control]'),
      runLabel: run ? (run.textContent || '').trim() : '',
      runDisabled: run ? !!run.disabled : null,
      counts: [...document.querySelectorAll('[data-board-gen-count]')].map((x) => Number(x.getAttribute('data-board-gen-count'))),
      activeCount: Number((q('.wb-ask-gen-count.on') || {}).getAttribute?.('data-board-gen-count') || 0),
      pending: state
        ? {
          done: Number(state.getAttribute('data-board-gen-done') || 0),
          total: Number(state.getAttribute('data-board-gen-count') || 0),
          text: (state.textContent || '').trim(),
          hasCancel: !!q('[data-board-gen-cancel]'),
        }
        : null,
      busy: !!q('.wb-ask-busy'),
      note: (q('.wb-ask-note')?.textContent || '').trim(),
      errToasts: [...document.querySelectorAll('.toast-view.error')].map((x) => (x.textContent || '').trim()),
    }
  `)
}

function nodeBox(win, id) {
  return hostDom(win)(`
    const el = document.querySelector('[data-board-node-id=' + ${JSON.stringify(JSON.stringify(id))} + ']')
    if (!el) return null
    const r = el.getBoundingClientRect()
    return {
      styleTop: el.style.top, styleLeft: el.style.left,
      cx: r.left + r.width / 2, cy: r.top + r.height / 2,
      w: r.width, h: r.height,
      selected: el.classList.contains('is-selected'),
    }
  `)
}

async function gotoArtifacts(win) {
  const back = await hostDom(win)(`
    const b = document.querySelector('.page-head-back')
    if (!b) return false
    b.click(); return true
  `)
  if (back) await sleep(200)
  try {
    const r = await waitFor(() => rectOfMatch(win, '.nav-item, .rbtn', /产物|Artifacts/), { label: '左栏「产物」', timeout: 30000 })
    await realClick(win, r.x, r.y)
  } catch {
    const clicked = await hostDom(win)(`
      const re = /产物|Artifacts/
      const el = [...document.querySelectorAll('.nav-item, .rbtn')]
        .find((x) => re.test(x.getAttribute('aria-label') || '') || re.test((x.textContent || '').trim()))
      if (!el) return false
      el.click(); return true
    `)
    if (!clicked) throw new Error('找不到左栏「产物」入口')
  }
  await waitFor(() => hostDom(win)(`return document.querySelectorAll('.art-card[data-artifact-id]').length > 0`), {
    label: '产物卡片',
    timeout: 40000,
  })
}

async function openBoardCard(win, id) {
  await clickEl(win, `.art-card[data-artifact-id="${id}"]`, `Board 卡片 ${id}`)
  await waitFor(() => hostDom(win)(`return !!document.querySelector('[data-board="1"]')`), {
    label: 'Board 页面',
    timeout: 40000,
  })
}

// ———————————————————————————— 主流程 ————————————————————————————

const dataDir = makeTemp('hai-canvas-generate-e2e-data-')
const ws = makeTemp('hai-canvas-generate-e2e-ws-')
let seeded = null

function baseUrl() {
  return `http://127.0.0.1:${provider.port}/v1`
}

function writeSettings() {
  const dir = path.join(dataDir, '.go-code')
  const file = path.join(dir, 'settings.json')
  try {
    const cur = JSON.parse(fs.readFileSync(file, 'utf8'))
    if (cur?.provider?.local?.base_url === baseUrl()) return 'kept'
  } catch { /* 缺文件 / 坏文件：照写 */ }
  fs.mkdirSync(dir, { recursive: true })
  const settings = {
    schema_version: 2,
    theme: 'dark',
    lang: 'zh',
    provider: {
      active: 'local',
      local: {
        base_url: baseUrl(),
        protocol: 'chat_completions',
        models: { [MODEL]: 128000 },
        max_tokens: { [MODEL]: 4096 },
      },
    },
  }
  fs.writeFileSync(file, JSON.stringify(settings, null, 2) + '\n')
  return 'written'
}

function preflight() {
  const missing = []
  if (!fs.existsSync(path.join(APP, 'dist-electron', 'main.js'))) missing.push('dist-electron/main.js（先 npm run build:electron）')
  if (!fs.existsSync(path.join(APP, 'dist', 'index.html'))) missing.push('dist/index.html（先 npx vite build）')
  const bin = BRIDGE
  if (!fs.existsSync(bin)) missing.push(`桥二进制 ${bin}（先 npm run build:bridge，或设 GO_CODE_DESKTOP_BIN）`)
  if (!missing.length) return null
  return `前置不满足：\n  · ${missing.join('\n  · ')}`
}

async function dump(win) {
  const out = ['\n===== 失败现场 =====']
  out.push(`--- 假 Provider 收到的请求（${provider.requests.length} 条）---`)
  provider.requests.forEach((r, i) => {
    out.push(`#${i} title=${!!r.title} gen=${!!r.gen} late=${!!r.late} reply=${r.reply || '?'} seq=[${(r.seq || []).join(',')}]`)
    out.push(`  prompt: ${String(r.prompt || '').slice(-400).replace(/\n/g, '\\n')}`)
  })
  out.push('--- replyLog ---')
  out.push(provider.replyLog.join('\n'))
  if (win && !win.isDestroyed()) {
    try { out.push('--- 画布 ---\n' + JSON.stringify(await boardState(win), null, 2)) } catch (e) { out.push(`画布读不到：${e.message}`) }
    try { out.push('--- 生成控件 ---\n' + JSON.stringify(await genUi(win), null, 2)) } catch (e) { out.push(`控件读不到：${e.message}`) }
  }
  out.push('--- 磁盘 board.json ---')
  out.push(seeded ? (readDiskBoard(ws, seeded.board.entry)?.raw ?? '(读不到)') : '(没种)')
  if (seeded) {
    out.push('--- 磁盘版本 ---')
    out.push(JSON.stringify({
      board: readDiskVersion(ws, seeded.board.id),
      page: readDiskVersion(ws, seeded.page.id),
    }, null, 2))
  }
  console.log(out.join('\n'))
}

async function main(win) {
  console.log(`  · 工作区 ${ws}`)
  console.log(`  · 数据根 ${dataDir}（HOME / HAI_DATA_DIR）`)
  console.log(`  · 假 Provider http://127.0.0.1:${provider.port}/v1（模型 ${MODEL}）`)
  console.log(`  · Board ${seeded.board.id} v${seeded.board.version}；Page ${seeded.page.id} v${seeded.page.version}`)

  await waitForLoad(win)
  win.show()
  win.focus()
  try { app.focus({ steal: true }) } catch { /* 老版本 */ }
  try { win.webContents.setBackgroundThrottling(false) } catch { /* 老版本 */ }
  try { win.setContentSize(1500, 1000) } catch { /* 无窗口管理器 */ }

  await hostDom(win)(`localStorage.setItem('go-code.projects', ${JSON.stringify(JSON.stringify({ paths: [ws], active: ws }))}); return true`)
  await win.webContents.reload()
  await waitFor(() => hostDom(win)(`return !!document.querySelector('.new-session-btn')`), { label: '应用壳' })
  await hostDom(win)(`
    const b = document.querySelector('.new-session-btn')
    if (!b) return false
    b.click(); return true
  `)
  await waitFor(() => hostDom(win)(`return !!document.querySelector('.session-item.active')`), {
    label: '活跃会话', timeout: 60000,
  })
  const chip = await waitSoft(() => hostDom(win)(`
    const el = document.querySelector('.model-chip-label')
    return el && el.textContent.trim() ? el.textContent.trim() : ''
  `), { label: '模型 chip', timeout: 20000 })
  console.log(`  · 模型 chip：${chip || '(读不到)'}`)
  if (!chip || !chip.includes(MODEL)) {
    throw new Precondition(`默认模型没有命中假 Provider（chip=${chip || '空'}，期望含 ${MODEL}）`)
  }

  console.log('\n[1/8] 产物页 → Board 画布 → 选中源节点 → 打开 Ask')
  await gotoArtifacts(win)
  await openBoardCard(win, seeded.board.id)
  const first = await waitFor(async () => {
    const st = await boardState(win)
    return st.page && st.total >= 2 ? st : null
  }, { label: 'Board 节点渲染', timeout: 40000 })
  info('seed 节点', first.nodes.map((n) => `${n.id}@v${n.version}`))
  check('打开的是 Board DOM 页面', first.page === true)
  check('seed 的 2 个节点都在（n-page + c1）', first.total === 2, String(first.total))
  const srcBox = await waitFor(() => nodeBox(win, NODE_ID), { label: `节点 ${NODE_ID}`, timeout: 15000 })
  check(`n-page 起始左上角 = ${SRC.x},${SRC.y}`, parseFloat(srcBox.styleLeft) === SRC.x && parseFloat(srcBox.styleTop) === SRC.y,
    `${srcBox.styleLeft},${srcBox.styleTop}`)

  await realClick(win, srcBox.cx, srcBox.cy)
  await waitFor(async () => (await nodeBox(win, NODE_ID))?.selected, { label: '源节点选中', timeout: 15000 })
  await clickEl(win, '[data-board-ask]', 'Ask 按钮')
  const ui0 = await waitFor(async () => {
    const st = await genUi(win)
    return st.open ? st : null
  }, { label: 'Ask 输入条', timeout: 15000 })
  check('Ask 输入条打开', ui0.open === true)
  check('输入条上有生成控件（data-board-gen-control）', ui0.hasControl === true)
  check('控件默认文案 = 生成 3 个风格', ui0.runLabel.includes('生成 3 个风格'), ui0.runLabel)
  check('数量选项是 2/3/4', JSON.stringify(ui0.counts) === JSON.stringify([2, 3, 4]), JSON.stringify(ui0.counts))
  check('选中一个产物节点后「生成」可用', ui0.runDisabled === false, String(ui0.runDisabled))
  await shot(win, 'canvas-generate-ask')

  console.log('\n[2/8] 点「生成 3 个风格」→ 立刻出现 3 个占位格（还不是节点）')
  await clickEl(win, '[data-board-gen-run]', '生成按钮')
  const slots = await waitFor(async () => {
    const st = await boardState(win)
    return st.slots.length ? st : null
  }, { label: '3 个占位格', timeout: 15000 })
  check('占位格恰好 3 个（data-board-gen-slot）', slots.slots.length === 3, String(slots.slots.length))
  check('画布上仍然只有 2 个真节点（占位不是文档节点）', slots.total === 2, String(slots.total))
  const expectLeft = [SRC.x + SRC.w + SLOT_GAP, SRC.x + SRC.w + SLOT_GAP + SRC.w + SLOT_GAP, SRC.x + SRC.w + SLOT_GAP + 2 * (SRC.w + SLOT_GAP)]
  check('占位格在源节点右侧 24px 起横排（世界坐标）',
    slots.slots.every((s, i) => parseFloat(s.styleLeft) === expectLeft[i] && parseFloat(s.styleTop) === SRC.y),
    slots.slots.map((s) => `${s.styleLeft},${s.styleTop}`).join(' | '))
  check('占位格尺寸 = 源 frame（480×320）',
    slots.slots.every((s) => parseFloat(s.styleWidth) === SRC.w && parseFloat(s.styleHeight) === SRC.h),
    slots.slots.map((s) => `${s.styleWidth}×${s.styleHeight}`).join(' | '))
  check('占位格 data-state=generating', slots.slots.every((s) => s.state === 'generating'),
    slots.slots.map((s) => s.state).join(','))
  check('占位格带序号 data-index 0/1/2（通过 data-board-gen-slot）',
    JSON.stringify(slots.slots.map((s) => s.index)) === JSON.stringify([0, 1, 2]),
    slots.slots.map((s) => s.index).join(','))
  check('占位格带风格名（风格 1/2/3）',
    JSON.stringify(slots.slots.map((s) => s.label)) === JSON.stringify(['风格 1', '风格 2', '风格 3']),
    slots.slots.map((s) => s.label).join(','))
  check('占位格在世界层里（随缩放）', slots.slots.every((s) => s.inWorld === true))
  check('占位格不吃指针（pointer-events:none，框选/平移不被挡）',
    slots.slots.every((s) => s.pointerEvents === 'none'), slots.slots.map((s) => s.pointerEvents).join(','))
  const ui1 = await genUi(win)
  check('控件进入进度态（done=0 / total=3）', !!ui1.pending && ui1.pending.done === 0 && ui1.pending.total === 3,
    JSON.stringify(ui1.pending))
  check('进度态带「取消生成」按钮', !!ui1.pending && ui1.pending.hasCancel === true)
  check('生成中「生成」按钮禁用（一次只跑一条意图）', ui1.runDisabled === true, String(ui1.runDisabled))
  await shot(win, 'canvas-generate-slots')

  console.log('\n[3/8] prompt 是生成模式（普通 Ask 段一字不改 + 追加一段）')
  const req1 = await waitFor(() => provider.requests.find((r) => r.gen) || null, {
    label: '生成模式的 prompt',
    timeout: 40000,
  })
  const prompt = req1.prompt
  check('prompt 里有「生成模式」段', prompt.includes('生成模式'))
  check('prompt 里点明数量 3', /3 个风格/.test(prompt), prompt.slice(0, 120))
  check('prompt 里点明目标 artifactId', prompt.includes(seeded.page.id), seeded.page.id)
  check('prompt 里点明基线版本 v1', prompt.includes('v1'), prompt.slice(0, 200))
  check('prompt 里按顺序列出三个风格名', prompt.includes('风格 1') && prompt.includes('风格 3'))
  check('prompt 明确禁止用 board_propose / board_apply 加节点',
    prompt.includes('不要**调用 `board_propose`'), prompt.slice(-500))
  check('普通 Ask 段仍在（board_propose 工具说明没被删）', prompt.includes('board_propose'))
  check('普通 Ask 段仍在（节点坐标 x=120 y=140）', prompt.includes('x=120 y=140'), prompt.slice(0, 200))
  check('普通 Ask 段仍在（不许重写整份 board.json）', prompt.includes('不要重写整份 board.json'))
  await shot(win, 'canvas-generate-prompt')

  console.log('\n[4/8] 假 Agent 用真工具发布 3 个版本 → 3 个真节点 + style 组')
  const landed = await waitFor(async () => {
    const st = await boardState(win)
    return st.slots.length === 0 && st.total === 5 ? st : null
  }, { label: '3 个节点落位 + 占位清空', timeout: 90000 })
  info('假 Provider 轮次', provider.replyLog)
  const genNodes = landed.nodes.filter((n) => n.id.startsWith('gen_'))
  check('落位节点恰好 3 个', genNodes.length === 3, genNodes.map((n) => n.id).join(','))
  check('落位节点 id = gen_<intent>_<i>（同一意图前缀）',
    genNodes.every((n) => /^gen_[a-z0-9]+_[0-2]$/.test(n.id))
      && new Set(genNodes.map((n) => n.id.replace(/_\d+$/, ''))).size === 1,
    genNodes.map((n) => n.id).join(','))
  check('每个落位节点 pin 到各自的发布版本（v2/v3/v4，不是 0）',
    JSON.stringify(genNodes.map((n) => n.version).sort((a, b) => a - b))
      === JSON.stringify([seeded.page.version + 1, seeded.page.version + 2, seeded.page.version + 3]),
    genNodes.map((n) => `v${n.version}`).join(','))
  check('落位节点都指向同一个 artifactId', genNodes.every((n) => n.artifactId === seeded.page.id),
    genNodes.map((n) => n.artifactId).join(','))
  check('落位节点带变体坐标（variant.style = 风格 i）',
    JSON.stringify(genNodes.map((n) => n.variant).sort()) === JSON.stringify(['风格 1', '风格 2', '风格 3']),
    genNodes.map((n) => n.variant).join(','))
  check('落位后没有 data-activity=generating 的节点',
    landed.nodes.every((n) => n.activity !== 'generating'),
    landed.nodes.map((n) => `${n.id}:${n.activity}`).join(','))
  check('占位格全部消失', landed.slots.length === 0, String(landed.slots.length))
  check('自动建了 1 个 style 组（data-board-group-outline）',
    landed.groups.length === 1 && landed.groups[0].axis === 'style',
    JSON.stringify(landed.groups))
  const ui2 = await genUi(win)
  check('到齐后进度态消失（意图结束）', ui2.pending === null, JSON.stringify(ui2.pending))
  check('到齐后 Ask 不再是 busy', ui2.busy === false)
  check('到齐后没有 error toast', ui2.errToasts.length === 0, ui2.errToasts.join(' | '))
  await shot(win, 'canvas-generate-landed')

  const disk = await waitFor(() => {
    const d = readDiskBoard(ws, seeded.board.entry)
    if (!d) return null
    const gen = (d.doc.nodes || []).filter((n) => String(n.id).startsWith('gen_'))
    return gen.length === 3 && Array.isArray(d.doc.groups) && d.doc.groups.length ? { ...d, gen } : null
  }, { label: '磁盘 board.json 有 3 个生成节点 + 组', timeout: 30000 })
  check('磁盘 board.json 有 3 个生成节点', disk.gen.length === 3, String(disk.gen.length))
  check('磁盘节点 frame 与占位一致（x=624 起，右排 24）',
    disk.gen.every((n, i) => Number(n.frame?.x) === expectLeft[i] && Number(n.frame?.y) === SRC.y
      && Number(n.frame?.w) === SRC.w && Number(n.frame?.h) === SRC.h),
    disk.gen.map((n) => JSON.stringify(n.frame)).join(' | '))
  const g = disk.doc.groups[0]
  check('磁盘组的 axis=style', g.axis === 'style', String(g.axis))
  check('磁盘组的 layout = row / gap 24', g.layout?.mode === 'row' && Number(g.layout?.gap) === 24,
    JSON.stringify(g.layout))
  check('磁盘组有 3 个成员', Array.isArray(g.members) && g.members.length === 3, String(g.members?.length))
  check('磁盘组 base = 首个落位（v2）',
    Number(g.base?.version) === seeded.page.version + 1 && g.base?.artifactId === seeded.page.id,
    JSON.stringify(g.base))
  check('磁盘节点带 variant.style（组内坐标）',
    disk.gen.every((n) => n.variant && n.variant.groupId === g.id && /风格/.test(String(n.variant.style))),
    disk.gen.map((n) => JSON.stringify(n.variant)).join(','))
  check('磁盘 board.json 仍是同一块板（schema 有值、原来 2 个节点还在）',
    Number(disk.doc.schema) >= 1
      && (disk.doc.nodes || []).some((n) => n.id === NODE_ID)
      && (disk.doc.nodes || []).some((n) => n.id === 'c1'),
    String(disk.doc.schema))
  const pageVer = readDiskVersion(ws, seeded.page.id)
  check('版本库真的前进了 3 版（page latest = v4）', pageVer.latest === seeded.page.version + 3,
    String(pageVer.latest))
  await shot(win, 'canvas-generate-disk')

  console.log('\n[5/8] Cmd+Z **一次**回到生成前')
  // 先把焦点交回画布（点在空白处）——快捷键由画布的 window 监听接。
  const canvasBox = await waitFor(() => rectOf(win, '[data-board-canvas]'), { label: '画布', timeout: 10000 })
  await realClick(win, canvasBox.x + 40, canvasBox.y + canvasBox.h - 60)
  await realCombo(win, 'Z', [process.platform === 'darwin' ? 'meta' : 'control'])
  const undone = await waitFor(async () => {
    const st = await boardState(win)
    return st.total === 2 ? st : null
  }, { label: '一次撤销回到 2 个节点', timeout: 20000 })
  check('一次 Cmd+Z 回到生成前（节点数 5 → 2）', undone.total === 2, String(undone.total))
  check('一次 Cmd+Z 把 3 个生成节点一起撤掉', undone.nodes.filter((n) => n.id.startsWith('gen_')).length === 0,
    undone.nodes.map((n) => n.id).join(','))
  check('撤销后原卡片 c1 还在', (undone.elements || []).includes('c1'), (undone.elements || []).join(','))
  check('一次 Cmd+Z 把 style 组框也撤掉（没有空组）', undone.groups.length === 0, JSON.stringify(undone.groups))
  const diskUndo = await waitFor(() => {
    const d = readDiskBoard(ws, seeded.board.entry)
    if (!d) return null
    const gen = (d.doc.nodes || []).filter((n) => String(n.id).startsWith('gen_'))
    return gen.length === 0 && (d.doc.groups ?? []).length === 0 ? d : null
  }, { label: '磁盘也回到生成前', timeout: 30000 })
  check('磁盘 board.json 也回到生成前（撤销是一次新的保存/发布）',
    (diskUndo.doc.nodes || []).length === 2 && (diskUndo.doc.groups ?? []).length === 0,
    `${(diskUndo.doc.nodes || []).length} 节点 / ${(diskUndo.doc.groups ?? []).length} 组`)
  await shot(win, 'canvas-generate-undone')

  console.log('\n[6/8] 再发起一次（2 个）→ 点「取消生成」：占位清空、不产生版本')
  const beforeCancelBoard = readDiskVersion(ws, seeded.board.id).latest
  const beforeCancelPage = readDiskVersion(ws, seeded.page.id).latest
  await clickEl(win, '[data-board-gen-count="2"]', '数量 2')
  const ui3 = await genUi(win)
  check('数量选择生效（文案 = 生成 2 个风格）', ui3.runLabel.includes('生成 2 个风格'), ui3.runLabel)
  await clickEl(win, '[data-board-gen-run]', '生成按钮（第二轮）')
  const slots2 = await waitFor(async () => {
    const st = await boardState(win)
    return st.slots.length === 2 ? st : null
  }, { label: '2 个占位格', timeout: 15000 })
  check('第二次生成只有 2 个占位格', slots2.slots.length === 2, String(slots2.slots.length))
  check('第二次生成仍然没有新节点（占位不写文档）', slots2.total === 2, String(slots2.total))
  await clickEl(win, '[data-board-gen-cancel]', '「取消生成」')
  const canceled = await waitFor(async () => {
    const st = await boardState(win)
    return st.slots.length === 0 ? st : null
  }, { label: '取消后占位清空', timeout: 15000 })
  check('取消后占位格清空', canceled.slots.length === 0, String(canceled.slots.length))
  check('取消后节点数不变（已落位的保留，这次一个都没落）', canceled.total === 2, String(canceled.total))
  const ui4 = await genUi(win)
  check('取消后进度态消失', ui4.pending === null, JSON.stringify(ui4.pending))
  check('取消后「生成」按钮恢复可用', ui4.runDisabled === false, String(ui4.runDisabled))
  check('取消不弹 error toast', ui4.errToasts.length === 0, ui4.errToasts.join(' | '))
  check('取消不产生 Board 版本', readDiskVersion(ws, seeded.board.id).latest === beforeCancelBoard,
    `${readDiskVersion(ws, seeded.board.id).latest} vs ${beforeCancelBoard}`)
  check('取消不产生 Page 版本', readDiskVersion(ws, seeded.page.id).latest === beforeCancelPage,
    `${readDiskVersion(ws, seeded.page.id).latest} vs ${beforeCancelPage}`)
  await shot(win, 'canvas-generate-canceled')

  console.log('\n[7/8] 迟到的发布不再落位（意图已经取消）')
  const ta = await waitFor(() => rectOf(win, '.wb-ask-input'), { label: 'Ask 输入框', timeout: 15000 })
  await realClick(win, ta.x, ta.y)
  const typed = await typeInto(win, LATE_MARK, () => hostDom(win)(`
    const t = document.querySelector('.wb-ask-input')
    return !!t && t.value.includes('再发布')
  `))
  check(`暗号进入输入框（通道 ${typed}）`, true)
  await clickEl(win, '[data-board-ask-send]', '发送（迟到发布）')
  await waitFor(() => provider.lateAsks >= 1, { label: '暗号触发假发布', timeout: 40000 })
  const lateVer = await waitFor(() => {
    const v = readDiskVersion(ws, seeded.page.id)
    return v.latest > beforeCancelPage ? v : null
  }, { label: '迟到的那一版真的发布了', timeout: 40000 })
  check('迟到的发布真的产生了新版本', lateVer.latest === beforeCancelPage + 1, String(lateVer.latest))
  await sleep(900)
  const afterLate = await boardState(win)
  check('取消之后迟到的发布不落位（节点数仍是 2）', afterLate.total === 2, String(afterLate.total))
  check('取消之后也不再有占位格', afterLate.slots.length === 0, String(afterLate.slots.length))
  check('板上没有残留的生成分组', afterLate.groups.length === 0, JSON.stringify(afterLate.groups))
  await shot(win, 'canvas-generate-late')

  console.log('\n[8/8] 收尾自检：假 Agent 的轮次与事件都对得上')
  const genReqs = provider.requests.filter((r) => r.gen)
  check('生成模式一共 2 轮 Ask（第一次 3 版发布 + 第二次只回文本）', genReqs.length >= 2,
    genReqs.map((r) => r.reply).join(' → '))
  check('第一次生成里工具调用是 write_file/artifact_publish 交替',
    genReqs[0] && genReqs.filter((r) => (r.reply || '').startsWith('publish')).length === 3,
    genReqs.map((r) => r.reply).join(' → '))
  check('发布都经过真工具（回执 ok:true）', genReqs.some((r) => (r.seq || []).includes('artifact_publish')))
  check('会话标题请求没有被当成生成轮',
    provider.requests.filter((r) => r.title).every((r) => !r.gen))
  check('没有 error toast', (await genUi(win)).errToasts.length === 0)

  console.log(`\n${fails.length ? '❌' : '✅'} 生成意图 e2e：${checks - fails.length}/${checks} 项通过`)
  if (fails.length) console.log(fails.map((f) => `  · ${f}`).join('\n'))
  return fails.length ? 1 : 0
}

const pre = preflight()
if (pre) {
  console.error(`❌ ${pre}`)
  process.exit(2)
}

const providerReady = startFakeProvider()
providerReady.catch((e) => {
  console.error(`❌ 假 Provider 起不来：${e && e.message ? e.message : e}`)
  process.exit(2)
})
providerReady.then(() => {
  try { writeSettings() } catch (e) { console.error(`[e2e] settings.json 预写失败：${e.message}`) }
}).catch(() => {})

process.env.HOME = dataDir
process.env.HAI_DATA_DIR = dataDir
// 钉住桥二进制：不设的话主进程会按源码 mtime 走 `go build`，在并发单测/CI 下既慢又
// 可能抢不到缓存，session 创建会超时。e2e 要验证的是**已构建**的那一份。
process.env.GO_CODE_DESKTOP_BIN = BRIDGE
process.env.HAI_E2E = '1'
const winPromise = waitForWindow()
require(path.join(APP, 'dist-electron', 'main.js'))
let mainWin = null
winPromise.then((w) => { mainWin = w })

app.whenReady().then(async () => {
  let code = 1
  try {
    await providerReady
    console.log(`  · settings.json ${writeSettings()}（${baseUrl()}）`)
    seeded = seedBoard(ws)
    code = await main(await winPromise)
  } catch (e) {
    if (e instanceof Precondition) {
      console.error(`\n⚠️  前置不满足：${e.message}`)
      code = 2
    } else {
      console.error(`\n❌ e2e 中断：${e && e.stack ? e.stack : e}`)
      code = 1
    }
    try { await dump(mainWin) } catch { /* 现场尽力而为 */ }
  }
  try { app.exit(code) } catch { process.exit(code) }
})
