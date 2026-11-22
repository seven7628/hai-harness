// artifact_board_ask_e2e.cjs —— Board Ask Agent 的**真实全链路** e2e（Electron 原生，不用 Playwright）。
//
// 与 artifact_board_e2e.cjs 同一口径（临时 HOME / 真 Electron / sendInputEvent 真鼠标），
// 但这里要证明的是 P0-3 的**提案流**：
//
//   用户点发送 → 模型回 tool_calls(board_propose) → 工具**只算不写** → 提案条出现 →
//   用户点「取消」/「应用」/「撤销」→ 画布、磁盘、版本库各自按预期变或不变。
//
// 八步（每一步都同时看 DOM 与磁盘两侧）：
//   1. 本机 http.createServer 假 Provider（只做 POST /v1/chat/completions 与 GET /v1/models）；
//   2. 临时 HOME 写 settings.json（provider.active=local、base_url 指向假服务、只配一个模型
//      ⇒ 默认选择必然命中它，不需要用户在 UI 里切模型）；
//   3. seed_board 种一块真 Board（v1，n-page 在 y=140）；
//   4. 产物页 → Board 卡片 → 真鼠标选中 ArtifactNode → 点 Ask → 打字 → 点发送；
//   5. 第一轮回 tool_calls（name=board_propose，args 是 BoardOp），第二轮（messages 里出现
//      role=tool 之后）回文本 —— 此时**画布、磁盘、版本库都必须还是 v1**；
//   6. 提案条出现（data-board-proposal）→ 点「取消」：提案条消失，画布/磁盘/版本一个字节不变；
//   7. 再问一次 → 提案条 → 点「应用」：节点 top 140→240、磁盘 frame.y=240、版本推进到 v2，
//      并出现「撤销」入口；
//   8. 点「撤销」：节点回到 140、磁盘回到 140、版本推进到 v3（撤销也是一次保存/发布）。
//
// 另外钉住一条**布局回归**（真机截图发现的）：提案条/撤销条会让 Ask 面板变高，选区条
// （.board-selbar.is-ask-open）必须跟着抬起来 —— 提案条出现时（第 5 步）与撤销条出现时
// （第 6 步末）各量一次「选区条 bottom < 面板 top」，并核对面板高度确实写进了 .wb-stage
// 的 --board-ask-h。
//
// 为什么不用 Playwright：这条链路的关键是**输入从 Chromium 的输入管线进页面**（真鼠标选中
// ArtifactNode、真键盘打进 .wb-ask-input），以及「上游 → bridge → 工具 → 提案条 → 用户点击 →
// store → 保存/发布 → 渲染层事件」这一整条真实通路。测试里**不碰 store、不写 board.json**：
// 每一步的结果只可能来自真 bridge 工具与真 UI 点击（磁盘版本目录 + role=tool 的工具回执
// 都能对上）。
//
// 为什么「取消」放在「应用」之前：取消的判据是"什么都没变"，先跑它，后面的版本号断言
// （v2 / v3）才不会被上一轮的副作用污染。
//
// 用法：
//   cd desktop/app
//   npx vite build && npm run build:electron && npm run build:bridge
//   GO_CODE_DESKTOP_BIN="$PWD/dist/hai-bridge" HAI_E2E_SHOTS=/tmp/hai-board-ask-e2e \
//     node e2e/native/artifact_board_ask_e2e.cjs          # 或 npx electron e2e/native/…cjs
// 退出码：0 通过 / 1 断言失败 / 2 前置不满足（缺 dist / 缺桥 / 种子失败 / 模型没命中）。
const path = require('node:path')
const { spawnSync } = require('node:child_process')

// `node e2e/native/…cjs` 与 `electron e2e/native/…cjs` 两种跑法都支持：普通 Node 下
// require('electron') 只是**二进制路径字符串**，拿不到 app；这里原样重跑成 Electron 主进程。
if (!process.versions.electron) {
  const electronBin = require('electron')
  const r = spawnSync(electronBin, [__filename, ...process.argv.slice(2)], {
    stdio: 'inherit',
    env: process.env,
  })
  process.exit(r.status === null ? 1 : r.status)
}

const { app, webContents } = require('electron')
const http = require('node:http')
const { execFileSync } = require('node:child_process')
const fs = require('node:fs')
const os = require('node:os')

const APP = path.resolve(__dirname, '..', '..')
const REPO = path.resolve(APP, '..', '..')
const ORIG_HOME = process.env.HOME || os.homedir()
const sleep = (ms) => new Promise((r) => setTimeout(r, ms))
// 应用自己要把 HOME 指到临时数据根（bridge 读写 <HOME>/.go-code）；`go` 不该跟着丢模块缓存。
const goEnv = { ...process.env, HOME: ORIG_HOME }

/** 假上游只配这一个模型：settings.json 里只有它 ⇒ 默认选择必然命中（不靠 UI 切模型）。 */
const MODEL = 'fake-board-ask'
const CHAT_PATH = '/v1/chat/completions'
/** seed_board 的固定节点 id / 起始 y（见 desktop/app/e2e/native/seed_board/main.go）。 */
const NODE_ID = 'n-page'
const START_Y = 140
const TARGET_Y = 240
const ASK_TEXT = '把 ArtifactNode 往下移动 100'
/**
 * 第一轮故意晚 900ms 再回：Ask 的 busy 是「请求发出 → 发布回来」之间的真实窗口，
 * 假上游秒回的话这个窗口只有几十毫秒，断言会变成跟调度赛跑。
 */
const FIRST_ROUND_DELAY_MS = 900

class Precondition extends Error {}
const fails = []
function check(label, cond, detail = '') {
  if (cond) console.log(`  ✅ ${label}`)
  else {
    fails.push(label)
    console.log(`  ❌ ${label}${detail ? ` —— ${detail}` : ''}`)
  }
}

const SHOT_DIR = process.env.HAI_E2E_SHOTS || ''
async function shot(win, name) {
  if (!SHOT_DIR) return
  try {
    fs.mkdirSync(SHOT_DIR, { recursive: true })
    // 窗口被遮挡/在后台时，Chromium 会停掉合成：capturePage 可能拿到**上一次画出来的帧**
    // （本探针真踩过：DOM 里 .wb-ask-busy 已经没了，截图还挂着「Agent 正在修改…」）。
    // invalidate() 强制整页重绘，等一拍再截。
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

// —— 真输入（与 board / whiteboard e2e 同一套）：事件走 Chromium 输入管线，不是 DOM 派发 ——
async function realClick(win, x, y) {
  const px = Math.round(x)
  const py = Math.round(y)
  const wc = win.webContents
  wc.sendInputEvent({ type: 'mouseMove', x: px, y: py })
  await sleep(60)
  wc.sendInputEvent({ type: 'mouseDown', x: px, y: py, button: 'left', clickCount: 1 })
  wc.sendInputEvent({ type: 'mouseUp', x: px, y: py, button: 'left', clickCount: 1 })
  return { x: px, y: py }
}

async function realCombo(win, keyCode, modifiers) {
  win.webContents.sendInputEvent({ type: 'keyDown', keyCode, modifiers })
  win.webContents.sendInputEvent({ type: 'keyUp', keyCode, modifiers })
}

async function realKey(win, keyCode) {
  win.webContents.sendInputEvent({ type: 'keyDown', keyCode })
  win.webContents.sendInputEvent({ type: 'keyUp', keyCode })
}

/**
 * 真打字。三条通道按「像不像用户」排序，返回实际生效的那条（报告里能看出走的哪条）：
 *   ① char：Chromium 的输入字符通道，React 受控 textarea 照常收到 input；
 *   ② insertText：Electron 的输入法通道（CJK 在部分机器上只有这条进得去）；
 *   ③ keyDown/keyUp：ASCII 兜底。
 */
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
  } catch { /* 老版本没有 insertText：继续兜底 */ }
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

async function rectOfMatch(win, selector, re, attr = 'aria-label') {
  return await hostDom(win)(`
    const re = new RegExp(${JSON.stringify(re.source)}, ${JSON.stringify(re.flags)})
    const el = [...document.querySelectorAll(${JSON.stringify(selector)})]
      .find((x) => re.test(x.getAttribute(${JSON.stringify(attr)}) || '') || re.test((x.textContent || '').trim()))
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

async function clickMatch(win, selector, re, label) {
  const r = await waitFor(() => rectOfMatch(win, selector, re), { label, timeout: 30000 })
  return await realClick(win, r.x, r.y)
}

// ———————————————————————————— 假 Provider ————————————————————————————
//
// 只实现真 Provider 会打的两种请求。**分流按请求体**而不是按到达顺序：
//   · 体里有 `board_propose` ⇒ 这是 Board Ask 的那一轮（prompt 由 buildBoardAskPrompt 生成）；
//   · 其中最后一条 user 之后已有 role:"tool" ⇒ 工具结果回模型的第二轮；
//   · 其余请求（启动时的连通性探测等）回一句普通文本，别把无关请求也塞成工具轮。
const provider = {
  port: 0,
  requests: [], // { url, body, parsed, boardAsk, round2, at, respondedAt }
  boardId: '',
  baseVersion: 1,
  toolArgs: '',
  /** 工具调用 id 的序号：两轮 Ask 用不同的 id，避免上游把两次调用当成同一条。 */
  roundSeq: 0,
}

function contentTexts(m) {
  if (typeof m?.content === 'string') return [m.content]
  if (Array.isArray(m?.content)) {
    return m.content.filter((c) => c && typeof c.text === 'string').map((c) => String(c.text))
  }
  return []
}

/** 这次请求里**最后一条 user 之后**是否已有 role:"tool" ⇒ 同一轮的第二次请求。 */
function hasToolMessage(parsed) {
  const msgs = Array.isArray(parsed?.messages) ? parsed.messages : []
  let lastUser = -1
  for (let i = msgs.length - 1; i >= 0; i--) {
    if (msgs[i]?.role === 'user') { lastUser = i; break }
  }
  if (lastUser < 0) return false
  return msgs.slice(lastUser + 1).some((m) => m?.role === 'tool')
}

/**
 * 请求里 **user 消息**的文本拼起来 = 我们真正要断言的 prompt。
 *
 * 为什么不直接搜整个 body：system prompt 里本来就可能出现 JSON 代码块样例，
 * 拿整包 body 判「没有旧指令」会既漏（旧指令混在别处）又误伤（system 的样例）。
 */
function promptText(parsed) {
  const out = []
  for (const m of Array.isArray(parsed?.messages) ? parsed.messages : []) {
    if (m?.role !== 'user') continue
    out.push(...contentTexts(m))
  }
  return out.join('\n')
}

/**
 * 会话标题生成器也是走 /v1/chat/completions 的一次请求，而它的 user 消息**就是**用户第一条
 * 消息的（截断）副本 —— 里面可能带着 `board_propose`。把它误判成 Board Ask 的一轮，假上游
 * 就会多回一个 tool_calls（多出一次提案、断言当场漂移）。
 * 判据放在 system 消息上：标题生成器的 system 是它自己的那段话。
 */
function isTitleRequest(parsed) {
  const msgs = Array.isArray(parsed?.messages) ? parsed.messages : []
  const sys = msgs.find((m) => m?.role === 'system')
  return sys ? /session title/i.test(contentTexts(sys).join('\n')) : false
}

/** role:"tool" 的文本（工具回执）：用来断言 board_propose 真的算出了提案。 */
function toolTexts(parsed) {
  const out = []
  for (const m of Array.isArray(parsed?.messages) ? parsed.messages : []) {
    if (m?.role !== 'tool') continue
    out.push(...contentTexts(m))
  }
  return out
}

function startFakeProvider() {
  const server = http.createServer((req, res) => {
    const chunks = []
    req.on('error', () => {})
    res.on('error', () => {})
    let timer = null
    res.on('close', () => { if (timer) clearTimeout(timer) })
    req.on('data', (c) => chunks.push(c))
    req.on('end', () => {
      const body = Buffer.concat(chunks).toString('utf8')
      const url = (req.url || '').split('?')[0]
      if (req.method === 'POST' && url === CHAT_PATH) {
        let parsed = null
        try { parsed = JSON.parse(body) } catch { /* 记原文即可 */ }
        const boardAsk = body.includes('board_propose') && !isTitleRequest(parsed)
        const round2 = hasToolMessage(parsed)
        const rec = { url, body, parsed, boardAsk, round2, title: isTitleRequest(parsed), at: Date.now(), respondedAt: 0 }
        provider.requests.push(rec)
        res.writeHead(200, {
          'Content-Type': 'text/event-stream',
          'Cache-Control': 'no-cache',
          Connection: 'keep-alive',
        })
        const frame = (obj) => {
          try { res.write('data: ' + JSON.stringify(obj) + '\n\n') } catch { /* 客户端已断 */ }
        }
        const head = { id: 'chatcmpl-board-ask-e2e', object: 'chat.completion.chunk', model: MODEL }
        const frames = []
        const toolRound = boardAsk && !round2
        rec.reply = toolRound ? 'tool_calls' : 'text'
        if (toolRound) {
          provider.roundSeq += 1
          // 工具轮：id/name/arguments **一帧给齐**（真实网关的常见形态；拆帧是
          // provider/toolcall_merge.go 自己的单测面）。
          frames.push({
            ...head,
            choices: [{ index: 0, delta: { role: 'assistant', tool_calls: [{
              index: 0,
              id: `call_board_propose_${provider.roundSeq}`,
              type: 'function',
              function: { name: 'board_propose', arguments: provider.toolArgs },
            }] } }],
          })
          frames.push({
            ...head,
            choices: [{ index: 0, delta: {}, finish_reason: 'tool_calls' }],
            usage: { prompt_tokens: 30, completion_tokens: 20, total_tokens: 50 },
          })
        } else {
          // 第二轮（或无关请求）：一句人话收尾。工具轮的「已移动」必须来自**工具真的跑过**
          // 之后的那次请求，否则这条用例就是在自证空气。
          const text = boardAsk && round2 ? '提案已生成，等你在提案条上确认' : 'ok'
          frames.push({ ...head, choices: [{ index: 0, delta: { role: 'assistant', content: text } }] })
          frames.push({
            ...head,
            choices: [{ index: 0, delta: {}, finish_reason: 'stop' }],
            usage: { prompt_tokens: 40, completion_tokens: 3, total_tokens: 43 },
          })
        }
        const write = () => {
          if (res.writableEnded || res.destroyed) return
          rec.respondedAt = Date.now()
          for (const f of frames) frame(f)
          try { res.write('data: [DONE]\n\n'); res.end() } catch { /* 已断 */ }
        }
        if (toolRound) timer = setTimeout(write, FIRST_ROUND_DELAY_MS)
        else write()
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

/** 版本推进的磁盘判据：meta.json 的 latest + vN/manifest.json 真的存在。 */
function readDiskVersion(ws, boardId) {
  const dir = path.join(ws, '.artifacts', boardId)
  let meta = null
  try { meta = JSON.parse(fs.readFileSync(path.join(dir, 'meta.json'), 'utf8')) } catch { /* 还没写 */ }
  const latest = Number(meta?.latest) || 0
  const manifestAt = latest > 0 ? path.join(dir, `v${latest}`, 'manifest.json') : ''
  return { latest, meta, manifestExists: !!manifestAt && fs.existsSync(manifestAt) }
}

// ———————————————————————————— 页面探针 ————————————————————————————

function boardState(win) {
  return hostDom(win)(`
    const q = (s) => document.querySelector(s)
    const box = (el) => {
      if (!el) return null
      const r = el.getBoundingClientRect()
      return { x: Math.round(r.left), y: Math.round(r.top), w: Math.round(r.width), h: Math.round(r.height) }
    }
    const nodes = [...document.querySelectorAll('[data-board-node-id], .wb-el[data-el-id]')].map((el) => ({
      id: el.getAttribute('data-board-node-id') || el.getAttribute('data-el-id') || '',
      artifactId: el.getAttribute('data-artifact-id') || '',
      version: Number(el.getAttribute('data-artifact-version') || 0) || 0,
      selected: el.classList.contains('is-selected'),
      text: (el.textContent || '').trim().slice(0, 120),
      left: el.style.left, top: el.style.top,
      box: box(el),
    }))
    return {
      page: !!q('[data-board="1"]'),
      title: (q('[data-board-title]')?.textContent || '').trim(),
      nodes,
      selbar: q('[data-board-selection]')?.getAttribute('data-board-selection') || '',
      pageText: (q('[data-board="1"]')?.innerText || '').slice(0, 1200),
    }
  `)
}

function nodeBox(win, id) {
  return hostDom(win)(`
    const el = document.querySelector('[data-board-node-id=' + ${JSON.stringify(JSON.stringify(id))} + ']')
    if (!el) return null
    const world = document.querySelector('.wb-world')
    const r = el.getBoundingClientRect()
    const wr = world ? world.getBoundingClientRect() : null
    // 世界坐标 = (屏幕 - 世界原点) / k。用 computed transform 的 matrix a 分量读 k：
    // 画布可能因为状态栏/面板动画整体上下移动几像素，屏幕坐标差会跟着抖，
    // 世界坐标差不会 —— 断言必须落在后者上（inline style 另有一条精确判据）。
    let k = 1
    if (world) {
      const m = /matrix\\(([^)]+)\\)/.exec(getComputedStyle(world).transform)
      if (m) k = parseFloat(m[1].split(',')[0]) || 1
    }
    return {
      styleTop: el.style.top, styleLeft: el.style.left,
      top: r.top, left: r.left, w: r.width, h: r.height,
      cx: r.left + r.width / 2, cy: r.top + r.height / 2,
      k,
      worldTop: wr ? (r.top - wr.top) / k : null,
      selected: el.classList.contains('is-selected'),
      text: (el.textContent || '').trim().slice(0, 200),
    }
  `)
}

function askState(win) {
  return hostDom(win)(`
    const q = (s) => document.querySelector(s)
    const send = q('[data-board-ask-send]')
    const ta = q('.wb-ask-input')
    return {
      open: !!q('[data-board-ask-panel]'),
      busy: !!q('.wb-ask-busy'),
      chip: (q('[data-board-ask-chip]')?.textContent || '').trim(),
      value: ta ? ta.value : '',
      inputDisabled: ta ? !!ta.disabled : null,
      sendDisabled: send ? !!send.disabled : null,
      note: (q('.wb-ask-note')?.textContent || '').trim(),
      errToasts: [...document.querySelectorAll('.toast-view.error')].map((x) => (x.textContent || '').trim()),
    }
  `)
}

/**
 * 提案条探针（P0-3）。三个入口分别是「应用」「取消」「撤销」的 data 属性 —— e2e 点的是
 * 真实按钮（真鼠标），不是直接调 store：这条用例要证明的是"用户点了会发生什么"。
 */
function proposalState(win) {
  return hostDom(win)(`
    const q = (s) => document.querySelector(s)
    const bar = q('[data-board-proposal]')
    return {
      present: !!bar,
      ok: bar ? bar.getAttribute('data-board-proposal-ok') : '',
      applied: bar ? Number(bar.getAttribute('data-board-proposal-applied') || 0) : 0,
      skipped: bar ? Number(bar.getAttribute('data-board-proposal-skipped') || 0) : 0,
      text: bar ? (bar.textContent || '').trim() : '',
      hasApply: !!q('[data-board-proposal-apply]'),
      hasCancel: !!q('[data-board-proposal-cancel]'),
      hasUndo: !!q('[data-board-proposal-undo]'),
      done: !!q('[data-board-proposal-done]'),
    }
  `)
}

/**
 * 选区条与 Ask 面板的几何关系（P0-3 布局回归）。
 *
 * 提案条/撤销条会让面板变高；选区条是同一个 .wb-stage 里的贴底浮层，必须跟着抬起来。
 * 一起读 `--board-ask-h`：它由 BoardAsk 的 ResizeObserver 写入 —— 只断言"没压住"而不看
 * 变量，回归时只能看到结果，看不出是哪一环断的。
 */
function askLayout(win) {
  return hostDom(win)(`
    const stage = document.querySelector('.wb-stage')
    const sel = document.querySelector('.board-selbar')
    const ask = document.querySelector('.board-ask')
    if (!stage || !sel) return null
    const s = sel.getBoundingClientRect()
    const a = ask ? ask.getBoundingClientRect() : null
    return {
      selVisible: s.width > 0 && s.height > 0,
      selBottom: s.bottom,
      // 选区条底边距 stage 底边的距离：开启时应当 ≈ 20 + 面板高度，关闭时回到默认 64。
      selBottomFromStage: stage.getBoundingClientRect().bottom - s.bottom,
      // 面板收起时它整个卸载（BoardAsk 返回 null）：askTop=null 就是「没有面板要躲」。
      askTop: a ? a.top : null,
      askH: a ? a.height : 0,
      gap: a ? a.top - s.bottom : null,
      cssVar: (getComputedStyle(stage).getPropertyValue('--board-ask-h') || '').trim(),
      askOpen: sel.classList.contains('is-ask-open'),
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
    await clickMatch(win, '.nav-item, .rbtn', /产物|Artifacts/, '左栏「产物」')
  } catch {
    // 最大化覆盖层/收起态动画偶发点不到左栏：导航不是本用例被测行为，退化成程序化 click。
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
    timeout: 30000,
  })
}

async function openBoardCard(win, id) {
  await clickEl(win, `.art-card[data-artifact-id="${id}"]`, `Board 卡片 ${id}`)
  await waitFor(() => hostDom(win)(`return !!document.querySelector('[data-board="1"]')`), {
    label: 'Board 页面',
    timeout: 30000,
  })
}

// ———————————————————————————— 主流程 ————————————————————————————

const dataDir = makeTemp('hai-board-ask-e2e-data-')
const ws = makeTemp('hai-board-ask-e2e-ws-')
let seeded = null

/**
 * settings.json：**必须在渲染层发 bridge:start 之前**落盘（桥是渲染层点起来的，
 * main.ts 的 bridge:start handler 才 spawn 它）。
 *
 * 写两次、按内容幂等：
 *   ① 假上游一监听到端口就写（此刻 app 还没 ready）—— 这样应用自己的 v1→v2 迁移
 *      跑在**我们的文件**上，和真机首次启动同一条路；
 *   ② whenReady 里再调一次：万一 ① 晚于迁移（极端调度），这里补写一份同构配置
 *      （已带 schema_version: 2）。内容一致就一个字节都不动。
 */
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
        // 不写 api_key：启动时的明文 key 迁移会走 safeStorage（macOS 钥匙串），
        // 假上游也不校验 Authorization —— 这条链路不需要 key。
        // 模型只配一个 ⇒ defaultModelFor() 的「排序取首个」必然命中它。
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
  const mainJs = path.join(APP, 'dist-electron', 'main.js')
  const indexHtml = path.join(APP, 'dist', 'index.html')
  if (!fs.existsSync(mainJs)) missing.push(`dist-electron/main.js（先 npm run build:electron）`)
  if (!fs.existsSync(indexHtml)) missing.push(`dist/index.html（先 npx vite build）`)
  const bin = process.env.GO_CODE_DESKTOP_BIN || path.join(APP, 'dist', 'hai-bridge')
  if (!fs.existsSync(bin)) missing.push(`桥二进制 ${bin}（先 npm run build:bridge，或设 GO_CODE_DESKTOP_BIN）`)
  if (!missing.length) return null
  return `前置不满足：\n  · ${missing.join('\n  · ')}`
}

async function dump(win) {
  const out = []
  out.push('\n===== 失败现场 =====')
  out.push(`--- 假 Provider 收到的请求（${provider.requests.length} 条）---`)
  provider.requests.forEach((r, i) => {
    const msgs = Array.isArray(r.parsed?.messages) ? r.parsed.messages : []
    const lastUser = [...msgs].reverse().find((m) => m?.role === 'user')
    const userText = lastUser ? contentTexts(lastUser).join('\n') : ''
    const toolNames = (r.parsed?.tools ?? []).map((t) => t?.function?.name || t?.name || '').filter(Boolean)
    out.push(`#${i} POST ${r.url} title=${!!r.title} boardAsk=${r.boardAsk} round2=${r.round2} ` +
      `roles=[${msgs.map((m) => m?.role || '?').join(',')}] tools=${toolNames.length}`)
    if (userText) out.push(`  最后一条 user（前 600 字）：${userText.slice(0, 600).replace(/\n/g, '\\n')}`)
    out.push(r.body.length > 4000 ? r.body.slice(0, 4000) + '…（截断）' : r.body)
  })
  out.push('--- 假 Provider 回的 tool_calls.arguments ---')
  out.push(provider.toolArgs || '(还没造出来)')
  if (win && !win.isDestroyed()) {
    try { out.push('--- Board DOM ---\n' + JSON.stringify(await boardState(win), null, 2)) } catch (e) { out.push(`Board DOM 读不到：${e.message}`) }
    try { out.push('--- Ask DOM ---\n' + JSON.stringify(await askState(win), null, 2)) } catch (e) { out.push(`Ask DOM 读不到：${e.message}`) }
  }
  out.push('--- 磁盘 board.json ---')
  const disk = seeded ? readDiskBoard(ws, seeded.board.entry) : null
  out.push(disk ? disk.raw : '(读不到)')
  out.push('--- 磁盘版本 ---')
  out.push(JSON.stringify(seeded ? readDiskVersion(ws, seeded.board.id) : null, null, 2))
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
  try { app.focus({ steal: true }) } catch { /* 老 Electron */ }
  // 后台节流会让合成器停在旧帧（截图看着像 busy 还没解除，DOM 其实早变了）。
  // 这是探针自己的可观测性设置，不碰产品行为。
  try { win.webContents.setBackgroundThrottling(false) } catch { /* 老版本 */ }

  await hostDom(win)(`localStorage.setItem('go-code.projects', ${JSON.stringify(JSON.stringify({ paths: [ws], active: ws }))}); return true`)
  await win.webContents.reload()
  await waitFor(() => hostDom(win)(`return !!document.querySelector('.new-session-btn')`), { label: '应用壳' })
  await hostDom(win)(`
    const b = document.querySelector('.new-session-btn')
    if (!b) return false
    b.click(); return true
  `)
  await waitFor(() => hostDom(win)(`return !!document.querySelector('.session-item.active')`), { label: '活跃会话', timeout: 40000 })

  // 默认模型必须命中假上游：配错模型名的话请求根本不会到假服务，后面每条断言都会变成
  // 「等超时」——不如在这里当场报前置不满足（退出码 2）。
  const chip = await waitSoft(() => hostDom(win)(`
    const el = document.querySelector('.model-chip-label')
    return el && el.textContent.trim() ? el.textContent.trim() : ''
  `), { label: '模型 chip', timeout: 20000 })
  console.log(`  · 模型 chip：${chip || '(读不到)'}`)
  if (!chip || !chip.includes(MODEL)) {
    throw new Precondition(`默认模型没有命中假 Provider（chip=${chip || '空'}，期望含 ${MODEL}）`)
  }

  console.log('\n[1/8] 产物页 → Board 画布')
  await gotoArtifacts(win)
  await openBoardCard(win, seeded.board.id)
  const first = await waitFor(async () => {
    const st = await boardState(win)
    return st.page && st.nodes.length >= 2 ? st : null
  }, { label: 'Board 节点渲染', timeout: 30000 })
  check('打开的是 Board DOM 页面', first.page === true)
  check('Board 标题正确', first.title.includes('Board 演示'), first.title)
  const before = await waitFor(() => nodeBox(win, NODE_ID), { label: `节点 ${NODE_ID}`, timeout: 15000 })
  check(`n-page 起始 top=${START_Y}`, Math.abs(parseFloat(before.styleTop) - START_Y) <= 1, before.styleTop)
  await shot(win, 'board-ask-board-open')

  console.log('\n[2/8] 真鼠标选中 ArtifactNode → 打开 Ask')
  await realClick(win, before.cx, before.cy)
  const picked = await waitFor(async () => {
    const st = await boardState(win)
    const node = st.nodes.find((n) => n.id === NODE_ID)
    return node?.selected ? st : null
  }, { label: 'ArtifactNode 被选中', timeout: 15000 })
  check('点 ArtifactNode 后节点进入选中态', picked.nodes.find((n) => n.id === NODE_ID)?.selected === true)
  check('选区条是 artifact 作用域', picked.selbar === 'artifact', picked.selbar)
  await clickEl(win, '[data-board-ask]', 'Ask 按钮')
  const opened = await waitFor(async () => {
    const st = await askState(win)
    return st.open ? st : null
  }, { label: 'Ask 输入条', timeout: 15000 })
  check('点 [data-board-ask] 打开 Ask 输入条', opened.open === true)
  check('Ask chip 报「已选 1 个产物 · v1」', /产物/.test(opened.chip) && /v1/.test(opened.chip), opened.chip)
  // Phase 5：两者都贴底，Ask 打开时选区条必须整体抬到输入条上方（否则会互相压住）。
  // 等过渡结束再量：140ms 的 bottom 过渡中途量到的是起点，会误判成没抬。
  await sleep(220)
  const lay = await hostDom(win)(`
    const s = document.querySelector('.board-selbar')?.getBoundingClientRect()
    const a = document.querySelector('.board-ask')?.getBoundingClientRect()
    return s && a ? { selBottom: s.bottom, askTop: a.top } : null
  `)
  check('Ask 打开时选区条在输入条上方', !!lay && lay.selBottom <= lay.askTop + 1, JSON.stringify(lay))
  await shot(win, 'board-ask-open')

  console.log('\n[3/8] 真键盘输入指令 → 点发送')
  const inputRect = await waitFor(() => rectOf(win, '.wb-ask-input'), { label: 'Ask 输入框', timeout: 15000 })
  await realClick(win, inputRect.x, inputRect.y)
  const channel = await typeInto(win, ASK_TEXT, () => hostDom(win)(`
    const t = document.querySelector('.wb-ask-input')
    return !!t && t.value.includes('ArtifactNode')
  `))
  const typed = await askState(win)
  check(`指令进入 .wb-ask-input（通道 ${channel}）`, typed.value.trim() === ASK_TEXT, typed.value)
  check('输入非空时发送键可用', typed.sendDisabled === false, String(typed.sendDisabled))
  await clickEl(win, '[data-board-ask-send]', '发送按钮')

  // busy 窗口：假上游第一轮故意晚 900ms，这里能稳定看到「等上游」的忙碌态。
  const busySeen = await waitSoft(async () => {
    const st = await askState(win)
    return st.busy ? st : null
  }, { label: 'Ask busy', timeout: 6000, interval: 60 })
  check('发送后进入忙碌态（.wb-ask-busy）', !!busySeen)
  check('发送后输入框清空', (await askState(win)).value === '')
  await shot(win, 'board-ask-sent')

  console.log('\n[4/8] 假 Provider：prompt 形状 + board_propose 工具轮')
  const req1 = await waitFor(() => provider.requests.find((r) => r.boardAsk && !r.round2) || null, {
    label: 'Board Ask 第一轮请求',
    timeout: 40000,
  })
  check('第一轮请求打到 /v1/chat/completions', req1.url === CHAT_PATH, req1.url)
  const prompt = promptText(req1.parsed)
  check('user 消息里就是 Board Ask 的 prompt（不是空的）', prompt.length > 200, `${prompt.length} 字符`)
  check('prompt 指向提案工具 board_propose', prompt.includes('board_propose'))
  check('prompt 仍保留 board_apply（显式直接应用）', prompt.includes('board_apply'))
  check('prompt 含 board id', prompt.includes(seeded.board.id), seeded.board.id)
  check(`prompt 含节点 id ${NODE_ID}`, prompt.includes(NODE_ID))
  check('prompt 带节点坐标（Agent 不用猜位置）', prompt.includes('x=120 y=140 w=480 h=320'),
    prompt.split('\n').filter((l) => l.includes(NODE_ID)).join(' | ').slice(0, 300))
  check('prompt 含用户要求原文', prompt.includes(ASK_TEXT))
  // 旧口径：让模型「只输出一个 ```json 代码块」自己拼 ops —— 那会和 Agent 抢 board.json。
  check('prompt 不含旧指令「只输出一个 …json 代码块」',
    !prompt.includes('只输出一个') && !prompt.includes('```json'))
  check('prompt 明确禁止回 JSON 代码块', prompt.includes('不要回复 JSON 代码块'))
  check('prompt 明确禁止整份重写 board.json', prompt.includes('不要重写整份 board.json'))
  check('prompt 告诉 Agent 当前选中了哪个节点', /选中|selection/i.test(prompt), prompt.slice(0, 200))
  const advertised = (req1.parsed?.tools ?? [])
    .map((t) => t?.function?.name || t?.name || '')
    .filter(Boolean)
  check('请求把 board_propose 报给了模型（tools 清单）', advertised.includes('board_propose'),
    advertised.length ? advertised.slice(0, 12).join(',') : '(请求里没有 tools 字段)')
  check('请求仍把 board_apply 报给模型（显式直接应用没被顶掉）', advertised.includes('board_apply'),
    advertised.slice(0, 12).join(','))

  // 工具真的执行完才会有第二轮：role:"tool" 的回执就是 bridge 的返回值。
  const req2 = await waitFor(() => provider.requests.find((r) => r.boardAsk && r.round2) || null, {
    label: '工具结果回模型（第二轮请求）',
    timeout: 60000,
  })
  const toolOut = toolTexts(req2.parsed).join('\n')
  check('第二轮带回了 board_propose 的工具回执', toolOut.includes('"ok":true'), toolOut.slice(0, 300))
  check('工具回执 applied=1', /"applied":1\b/.test(toolOut), toolOut.slice(0, 300))
  check('工具回执带 entry（board.json）', toolOut.includes('artifacts/board-demo/board.json'))
  check('工具回执带 preview board（提案算出来的文档）', toolOut.includes('"preview"'), toolOut.slice(0, 300))
  check('工具回执基于 v1（based_on_version）', /"based_on_version":1\b/.test(toolOut), toolOut.slice(0, 300))
  // 提案不是一次发布：回执里不能出现 published 版本三件套（version_id / version）。
  check('提案没有发布版本（回执里没有 version_id）', !toolOut.includes('"version_id"'), toolOut.slice(0, 300))

  console.log('\n[5/8] 提案条出现；应用前画布/磁盘/版本都不变；点「取消」')
  const prop1 = await waitFor(async () => {
    const st = await proposalState(win)
    return st.present ? st : null
  }, { label: '提案条（data-board-proposal）', timeout: 30000 })
  check('提案条出现（data-board-proposal）', prop1.present === true)
  check('提案条带「应用」与「取消」两个按钮', prop1.hasApply === true && prop1.hasCancel === true, JSON.stringify(prop1))
  check('提案条摘要带生效条数与变更节点数',
    /1 条生效/.test(prop1.text) && /1 个节点/.test(prop1.text), prop1.text)
  check('提案条不是失败态（data-board-proposal-ok=1）', prop1.ok === '1', prop1.ok)
  // 布局回归：提案条让面板变高，选区条必须跟着抬起来（board.css 的固定 156px 会压住它）。
  // 等 .board-selbar 的 bottom 过渡（140ms）走完再量。
  await sleep(260)
  const propLay = await askLayout(win)
  check('提案条出现后选区条在 Ask 面板上方（bottom < top）',
    !!propLay && propLay.askOpen && propLay.selVisible && propLay.selBottom < propLay.askTop - 1,
    JSON.stringify(propLay))
  check('Ask 面板高度写进了 --board-ask-h（ResizeObserver）',
    !!propLay && /^\d+(\.\d+)?px$/.test(propLay.cssVar), propLay && propLay.cssVar)
  check('--board-ask-h 与面板实际高度一致（±2px）',
    !!propLay && Math.abs(parseFloat(propLay.cssVar) - propLay.askH) <= 2,
    propLay ? `${propLay.cssVar} vs ${propLay.askH}` : 'null')
  check('选区条 bottom = 20px + 面板高度（与高度同源，不是写死的值）',
    !!propLay && Math.abs(propLay.selBottomFromStage - (20 + propLay.askH)) <= 2,
    propLay ? `${propLay.selBottomFromStage.toFixed(1)} vs ${(20 + propLay.askH).toFixed(1)}` : 'null')
  await shot(win, 'board-ask-proposal')

  // 应用之前：画布、磁盘、版本库都必须一个字节没变。
  const beforeApply = await nodeBox(win, NODE_ID)
  check('提案未应用：画布 top 仍是 140', Math.abs(parseFloat(beforeApply.styleTop) - START_Y) <= 1, beforeApply.styleTop)
  const diskBefore = readDiskBoard(ws, seeded.board.entry)
  const yBefore = Math.round(Number((diskBefore?.doc?.nodes || []).find((n) => n.id === NODE_ID)?.frame?.y))
  check('提案未应用：磁盘 frame.y 仍是 140', yBefore === START_Y, String(yBefore))
  check('提案未应用：版本仍是 v1', readDiskVersion(ws, seeded.board.id).latest === seeded.board.version,
    String(readDiskVersion(ws, seeded.board.id).latest))

  // busy 的闭环：提案到达就是这一轮的收尾信号（不发布也不该报「没有发布新版本」）。
  const settled = await waitFor(async () => {
    const st = await askState(win)
    return !st.busy ? st : null
  }, { label: 'Ask 忙碌态解除', timeout: 30000 })
  check('提案到达后 Ask 忙碌态解除（.wb-ask-busy 消失）', settled.busy === false)
  check('没有「没有发布新版本」的 note（提案不是失败）', !settled.note, settled.note)
  check('没有 error toast', settled.errToasts.length === 0, settled.errToasts.join(' | '))
  check('Ask 输入条仍打开（结果没有把条子收掉）', settled.open === true)
  check('输入框没有被禁用（不是卡死在 busy）', settled.inputDisabled === false)

  await clickEl(win, '[data-board-proposal-cancel]', '提案「取消」')
  const canceled = await waitFor(async () => {
    const st = await proposalState(win)
    return st.present || st.hasApply ? null : st
  }, { label: '提案条消失', timeout: 15000 })
  check('点「取消」后提案条消失（含「应用」按钮）', canceled.present === false && canceled.hasApply === false)
  const afterCancel = await nodeBox(win, NODE_ID)
  check('取消后画布 top 仍是 140', Math.abs(parseFloat(afterCancel.styleTop) - START_Y) <= 1, afterCancel.styleTop)
  const diskCancel = readDiskBoard(ws, seeded.board.entry)
  const yCancel = Math.round(Number((diskCancel?.doc?.nodes || []).find((n) => n.id === NODE_ID)?.frame?.y))
  check('取消后磁盘 frame.y 仍是 140', yCancel === START_Y, String(yCancel))
  check('取消后版本仍是 v1（没有产生任何版本）', readDiskVersion(ws, seeded.board.id).latest === seeded.board.version,
    String(readDiskVersion(ws, seeded.board.id).latest))

  // 取消之后输入条仍可用：发送键只被「输入为空」禁用，不被上一轮锁住。
  const taRect = await rectOf(win, '.wb-ask-input')
  await realClick(win, taRect.x, taRect.y)
  const ch2 = await typeInto(win, 'x', () => hostDom(win)(`
    const t = document.querySelector('.wb-ask-input')
    return !!t && t.value.includes('x')
  `))
  check(`取消后输入条可用（通道 ${ch2}）`, (await askState(win)).sendDisabled === false)
  await realCombo(win, 'A', ['meta'])
  await realKey(win, 'Backspace')
  await sleep(150)
  check('清空输入后发送键回到禁用（只按空输入判）', (await askState(win)).sendDisabled === true)

  console.log('\n[6/8] 再问一次 → 点「应用」：节点移动 + 版本推进 + 撤销入口')
  const inputRect2 = await waitFor(() => rectOf(win, '.wb-ask-input'), { label: 'Ask 输入框（第二轮）', timeout: 15000 })
  await realClick(win, inputRect2.x, inputRect2.y)
  const channel3 = await typeInto(win, ASK_TEXT, () => hostDom(win)(`
    const t = document.querySelector('.wb-ask-input')
    return !!t && t.value.includes('ArtifactNode')
  `))
  check(`第二轮指令进入 .wb-ask-input（通道 ${channel3}）`, (await askState(win)).value.trim() === ASK_TEXT)
  await clickEl(win, '[data-board-ask-send]', '发送按钮（第二轮）')

  const req3 = await waitFor(() => {
    const list = provider.requests.filter((r) => r.boardAsk && !r.round2)
    return list.length >= 2 ? list[1] : null
  }, { label: '第二轮 Ask 的工具轮请求', timeout: 40000 })
  check('第二轮仍然指向 board_propose（模型没有退回直接写盘）', promptText(req3.parsed).includes('board_propose'))

  const prop2 = await waitFor(async () => {
    const st = await proposalState(win)
    return st.present && st.hasApply ? st : null
  }, { label: '第二个提案条', timeout: 60000 })
  check('第二个提案条出现且可应用', prop2.present === true && prop2.hasApply === true, JSON.stringify(prop2))
  // 应用之前再确认一次磁盘没变（这一次马上就要落地）。
  const diskBefore2 = readDiskBoard(ws, seeded.board.entry)
  const yBefore2 = Math.round(Number((diskBefore2?.doc?.nodes || []).find((n) => n.id === NODE_ID)?.frame?.y))
  check('应用前磁盘 frame.y 仍是 140', yBefore2 === START_Y, String(yBefore2))

  await clickEl(win, '[data-board-proposal-apply]', '提案「应用」')
  const moved = await waitFor(async () => {
    const b = await nodeBox(win, NODE_ID)
    if (!b) return null
    return Math.abs(parseFloat(b.styleTop) - TARGET_Y) <= 1 ? b : null
  }, { label: `Board 节点 top=${TARGET_Y}`, timeout: 30000 })
  check(`应用后 Board 节点 ${NODE_ID} 的 top 变成 ${TARGET_Y}`,
    Math.abs(parseFloat(moved.styleTop) - TARGET_Y) <= 1, moved.styleTop)
  // 世界坐标差（(屏幕差)/k）：画布整体可能因状态栏/面板动画上下移动几像素，屏幕差会跟着抖，
  // 世界坐标差不会 —— 这条才真的证明「节点在板里往下走了 100」。
  check(`世界坐标位移 ≈ ${TARGET_Y - START_Y}（k=${moved.k}）`,
    Math.abs((moved.worldTop - beforeApply.worldTop) - (TARGET_Y - START_Y)) <= 1,
    `worldTop ${Math.round(beforeApply.worldTop)} → ${Math.round(moved.worldTop)}；屏幕 ${Math.round(beforeApply.top)} → ${Math.round(moved.top)}`)
  check('起始世界坐标就是 seed 的 140', Math.abs(beforeApply.worldTop - START_Y) <= 1, String(beforeApply.worldTop))
  check('移动只改 y（left/w/h 不动）',
    moved.styleLeft === beforeApply.styleLeft
      && Math.abs(moved.w - beforeApply.w) <= 1 && Math.abs(moved.h - beforeApply.h) <= 1,
    `${beforeApply.styleLeft}/${beforeApply.w}x${beforeApply.h} → ${moved.styleLeft}/${moved.w}x${moved.h}`)

  const disk = await waitFor(() => {
    const d = readDiskBoard(ws, seeded.board.entry)
    if (!d) return null
    const node = (d.doc.nodes || []).find((n) => n.id === NODE_ID)
    return node && Math.round(Number(node.frame?.y)) === TARGET_Y ? { ...d, node } : null
  }, { label: '磁盘 board.json frame.y=240', timeout: 20000 })
  check('磁盘 artifacts/board-demo/board.json 的 frame.y=240', Math.round(disk.node.frame.y) === TARGET_Y,
    JSON.stringify(disk.node.frame))
  check('磁盘上 x/w/h 与 seed 一致', disk.node.frame.x === 120 && disk.node.frame.w === 480 && disk.node.frame.h === 320,
    JSON.stringify(disk.node.frame))
  check('磁盘 board.json 仍是合法 BoardDoc（nodes/edges 都在）',
    Array.isArray(disk.doc.nodes) && disk.doc.nodes.length === 2 && Array.isArray(disk.doc.edges) && disk.doc.edges.length === 1)

  const ver2 = await waitFor(() => {
    const v = readDiskVersion(ws, seeded.board.id)
    return v.latest >= seeded.board.version + 1 ? v : null
  }, { label: '版本推进（.artifacts/<id>/meta.json）', timeout: 20000 })
  check('应用后磁盘版本推进：latest=2', ver2.latest === 2, String(ver2.latest))
  check('v2 版本快照落盘（v2/manifest.json）', ver2.manifestExists === true)

  const undoEntry = await waitFor(async () => {
    const st = await proposalState(win)
    return st.hasUndo ? st : null
  }, { label: '「撤销」入口', timeout: 15000 })
  check('应用后出现「撤销」入口（data-board-proposal-undo）', undoEntry.hasUndo === true)
  check('应用后提案条消失（换成撤销条）', undoEntry.present === false, JSON.stringify(undoEntry))
  check('应用后没有 error toast', (await askState(win)).errToasts.length === 0)
  // 撤销条比提案条矮：高度换了一档，选区条仍要跟着走（三种高度都不能重叠）。
  await sleep(260)
  const undoLay = await askLayout(win)
  check('撤销条出现后选区条仍在 Ask 面板上方',
    !!undoLay && undoLay.askOpen && undoLay.selVisible && undoLay.selBottom < undoLay.askTop - 1,
    JSON.stringify(undoLay))
  check('撤销条的高度也写进了 --board-ask-h',
    !!undoLay && Math.abs(parseFloat(undoLay.cssVar) - undoLay.askH) <= 2,
    undoLay ? `${undoLay.cssVar} vs ${undoLay.askH}` : 'null')
  await shot(win, 'board-ask-applied')

  console.log('\n[7/8] 点「撤销」：画布与磁盘回到 140，版本推进到 v3')
  await clickEl(win, '[data-board-proposal-undo]', '「撤销」')
  const back = await waitFor(async () => {
    const b = await nodeBox(win, NODE_ID)
    return b && Math.abs(parseFloat(b.styleTop) - START_Y) <= 1 ? b : null
  }, { label: '撤销后 top=140', timeout: 30000 })
  check('撤销后画布 top 回到 140', Math.abs(parseFloat(back.styleTop) - START_Y) <= 1, back.styleTop)
  const diskBack = await waitFor(() => {
    const d = readDiskBoard(ws, seeded.board.entry)
    if (!d) return null
    const node = (d.doc.nodes || []).find((n) => n.id === NODE_ID)
    return node && Math.round(Number(node.frame?.y)) === START_Y ? { ...d, node } : null
  }, { label: '撤销后磁盘 frame.y=140', timeout: 20000 })
  check('撤销后磁盘 frame.y 回到 140', Math.round(diskBack.node.frame.y) === START_Y, JSON.stringify(diskBack.node.frame))
  const ver3 = await waitFor(() => {
    const v = readDiskVersion(ws, seeded.board.id)
    return v.latest >= seeded.board.version + 2 ? v : null
  }, { label: '撤销也发布新版本（v3）', timeout: 20000 })
  check('撤销也是一次保存/发布：版本推进到 v3', ver3.latest === 3, String(ver3.latest))
  const undoGone = await waitFor(async () => {
    const st = await proposalState(win)
    return st.hasUndo ? null : st
  }, { label: '撤销入口消失', timeout: 15000 })
  check('撤销后撤销入口消失', undoGone.hasUndo === false)
  check('撤销后没有 error toast', (await askState(win)).errToasts.length === 0)

  // 收条子：--board-ask-h 必须被清掉（否则选区条永远给一个不存在的面板留空档）。
  await clickEl(win, '[data-board-ask-close]', '关闭 Ask')
  const closedOpen = await waitFor(async () => {
    const st = await askLayout(win)
    return st && !st.askOpen ? st : null
  }, { label: 'Ask 关闭（选区条摘掉 is-ask-open）', timeout: 10000 })
  check('关闭 Ask 后 --board-ask-h 被清掉', closedOpen.cssVar === '', closedOpen.cssVar)
  // 选区条从「躲面板」回到默认 64px 有一段 140ms 的过渡：等它走完再量。
  await sleep(260)
  const closedLay = await askLayout(win)
  check('关闭 Ask 后选区条回到默认 bottom=64px（不再给面板留空档）',
    !!closedLay && Math.abs(closedLay.selBottomFromStage - 64) <= 1,
    closedLay ? String(closedLay.selBottomFromStage) : 'null')

  console.log('\n[8/8] Board 仍是 DOM 画布（没有 FocusView / WebContentsView）')
  const after = await boardState(win)
  check('Board DOM 页面还在（没跳到 FocusView）', after.page === true)
  check('没有多出 .at-design（Artifact 标签没被打开）',
    await hostDom(win)(`return !document.querySelector('.at-design')`))
  const extraViews = webContents.getAllWebContents()
    .filter((w) => !w.isDestroyed() && /^http:\/\/127\.0\.0\.1:/.test(w.getURL()))
    .map((w) => w.getURL())
  check('没有为预览起 WebContentsView（127.0.0.1 视图为空）', extraViews.length === 0, extraViews.join(' '))
  check('Board 上仍是两个节点（Agent 没整份重写板）', after.nodes.length === 2,
    after.nodes.map((n) => n.id).join(','))
  // 假上游的分流本身也要被钉住：标题生成请求同样带用户首条消息（可能含 board_propose），
  // 一旦被误判成工具轮，就会凭空多出一次提案（版本/提案条断言当场漂移）。
  const titleReqs = provider.requests.filter((r) => r.title)
  check('会话标题请求没有被当成工具轮（否则会多出一次提案）',
    titleReqs.every((r) => r.reply === 'text'),
    titleReqs.map((r) => r.reply).join(','))
  const askReqs = provider.requests.filter((r) => r.boardAsk)
  check('Board Ask 恰好四轮请求（两问 × 工具轮 + 收尾轮）', askReqs.length === 4,
    askReqs.map((r) => (r.round2 ? 'tool-result' : 'tool-call')).join(' → '))
  // 收尾那一刻再确认一次：截图与日志必须描述同一个状态（之前踩过截图停在旧帧）。
  check('收尾时 Ask 仍不是 busy（截图与断言同状态）', (await askState(win)).busy === false)
  await shot(win, 'board-ask-undone')

  console.log(`\n${fails.length ? '❌' : '✅'} Board Ask e2e：${fails.length ? `${fails.length} 项失败` : '全部通过'}`)
  if (fails.length) console.log(fails.map((f) => `  · ${f}`).join('\n'))
  return fails.length ? 1 : 0
}

// 前置检查放在 require main.js 之前：缺 dist / 缺桥时不该起半个应用。
const pre = preflight()
if (pre) {
  console.error(`❌ ${pre}`)
  process.exit(2)
}

// 假上游先起（端口要在 settings.json 里）：监听回调在 ready 之前就完成，所以
// whenReady 里 await 它拿到的已经是 resolve 过的 promise —— 写配置与发请求之间没有竞态。
const providerReady = startFakeProvider()
providerReady.catch((e) => {
  console.error(`❌ 假 Provider 起不来：${e && e.message ? e.message : e}`)
  process.exit(2)
})
// ① 端口一到手就写 settings.json（早于 app ready ⇒ 应用的 v1→v2 迁移会跑到我们的文件上）。
providerReady.then(() => {
  try { writeSettings() } catch (e) { console.error(`[e2e] settings.json 预写失败：${e.message}`) }
}).catch(() => {})

process.env.HOME = dataDir
process.env.HAI_DATA_DIR = dataDir
process.env.HAI_E2E = '1'
const winPromise = waitForWindow()
require(path.join(APP, 'dist-electron', 'main.js'))
let mainWin = null
winPromise.then((w) => { mainWin = w })

app.whenReady().then(async () => {
  let code = 1
  try {
    await providerReady
    // ① 配置（幂等：预写已经落盘就一个字节都不动）② 种子 ③ 造 tool_calls 的 arguments
    console.log(`  · settings.json ${writeSettings()}（${baseUrl()}）`)
    seeded = seedBoard(ws)
    provider.boardId = seeded.board.id
    provider.baseVersion = seeded.board.version
    provider.toolArgs = JSON.stringify({
      board_id: seeded.board.id,
      base_version: seeded.board.version,
      ops: [{ op: 'move_node', node_id: NODE_ID, frame: { y: TARGET_Y } }],
    })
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
