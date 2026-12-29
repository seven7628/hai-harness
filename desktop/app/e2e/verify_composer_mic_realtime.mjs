#!/usr/bin/env node
// 话筒「真流式增量」（mlx_audio /v1/realtime WebSocket）端到端验收。
//
// 判的是**真渲染 + 真麦克风采集 + 真 WebSocket 客户端**（Chromium 假音频设备 +
// 脚本化的 /v1/realtime 服务端）：
//   ① 录音中增量文本直接来自 WS 的 append-only delta（不调用整段重转 sttTranscribe）；
//   ② 已显示过的字不回退、不改写（历史快照逐条 startsWith 前一条），且确实在长；
//   ③ 会话声明了 16k 输入（session.update），append 帧真的把 PCM 送出去了；
//   ④ 停止话筒：当下文本进草稿 → 整段转写（webm）回来润色成终稿，WS 被关掉；
//   ⑤ 非流式模型（服务端回 error 后断开）→ 自动回落原来的快照重转节拍，仍然有字。
//
// 用法：cd desktop/app && node e2e/verify_composer_mic_realtime.mjs
// 退出码：全通过 0；断言失败 1；前置不满足 2。
import { spawn } from 'node:child_process'
import crypto from 'node:crypto'
import fs from 'node:fs'
import net from 'node:net'
import path from 'node:path'
import { fileURLToPath } from 'node:url'
import { chromium } from 'playwright'
import { freePort, waitProbePage } from './_serve.mjs'

const __dirname = path.dirname(fileURLToPath(import.meta.url))
const APP = path.resolve(__dirname, '..')
const PORT = await freePort()
const WS_PORT = await freePort()
const PROBE_DIR = path.join(__dirname, `_micrealtime_run_${process.pid}`)
const PROBE_MARKER = '<title>composer mic realtime probe</title>'
const PROBE_URL = `http://localhost:${PORT}/e2e/${path.basename(PROBE_DIR)}/index.html`
const WS_PATH = '/mock/mic-realtime'

// ───────────────────────── 最小 WebSocket 服务端（零依赖） ─────────────────────────
// 只实现本验收需要的那点 RFC6455：握手、读 masked 文本帧、发 unmasked 文本帧。
function wsFrameText(str) {
  const p = Buffer.from(str)
  if (p.length < 126) return Buffer.concat([Buffer.from([0x81, p.length]), p])
  if (p.length < 65536) {
    const h = Buffer.alloc(4)
    h[0] = 0x81
    h[1] = 126
    h.writeUInt16BE(p.length, 2)
    return Buffer.concat([h, p])
  }
  const h = Buffer.alloc(10)
  h[0] = 0x81
  h[1] = 127
  h.writeBigUInt64BE(BigInt(p.length), 2)
  return Buffer.concat([h, p])
}

// 脚本化的增量：服务端按收到的 append 帧数分三段吐出 append-only token。
const DELTA_PARTS = ['你好', '，我在', '测试话筒']
const wsState = {
  connections: 0,
  active: 0,
  updates: [],
  appendFrames: 0,
  audioBytes: 0,
  models: [],
  closeFrames: 0,
}

function startWsServer(port) {
  const server = net.createServer((sock) => {
    let handshaken = false
    let buf = Buffer.alloc(0)
    let model = ''
    let frameCount = 0
    let partIdx = 0
    sock.on('error', () => undefined)
    sock.on('data', (chunk) => {
      buf = Buffer.concat([buf, chunk])
      if (!handshaken) {
        const idx = buf.indexOf('\r\n\r\n')
        if (idx < 0) return
        const head = buf.subarray(0, idx).toString()
        buf = buf.subarray(idx + 4)
        const keyMatch = /sec-websocket-key:\s*(.+)/i.exec(head)
        const line = head.split('\r\n')[0]
        const url = new URL('http://x' + (line.split(' ')[1] || '/'))
        model = url.searchParams.get('model') || ''
        wsState.models.push(model)
        wsState.connections++
        wsState.active++
        if (!keyMatch) {
          sock.end()
          return
        }
        const accept = crypto.createHash('sha1')
          .update(keyMatch[1].trim() + '258EAFA5-E914-47DA-95CA-C5AB0DC85B11')
          .digest('base64')
        sock.write(
          'HTTP/1.1 101 Switching Protocols\r\nUpgrade: websocket\r\nConnection: Upgrade\r\n'
          + `Sec-WebSocket-Accept: ${accept}\r\n\r\n`,
        )
        handshaken = true
        if (model === 'non-streaming') {
          // 与 mlx_audio.server 对非流式模型的应答一致：error 事件后关连接
          sock.write(wsFrameText(JSON.stringify({
            type: 'error',
            error: { message: `model '${model}' does not support streaming` },
          })))
          setTimeout(() => { try { sock.end() } catch { /* ignore */ } }, 50)
          return
        }
        if (model !== 'rt-model') {
          sock.write(wsFrameText(JSON.stringify({
            type: 'error',
            error: { message: `unexpected model ${model}` },
          })))
          setTimeout(() => { try { sock.end() } catch { /* ignore */ } }, 50)
          return
        }
        sock.write(wsFrameText(JSON.stringify({
          type: 'session.created',
          session: { model, audio: { input: { format: { type: 'audio/pcm', rate: 24000 } } } },
        })))
      }
      // 解帧循环（只关心文本帧 / close / ping）
      while (buf.length >= 2) {
        const b0 = buf[0]
        const b1 = buf[1]
        const opcode = b0 & 0x0f
        const masked = (b1 & 0x80) !== 0
        let len = b1 & 0x7f
        let off = 2
        if (len === 126) {
          if (buf.length < 4) return
          len = buf.readUInt16BE(2)
          off = 4
        } else if (len === 127) {
          if (buf.length < 10) return
          len = Number(buf.readBigUInt64BE(2))
          off = 10
        }
        const maskOff = off
        if (masked) off += 4
        if (buf.length < off + len) return
        const payload = Buffer.from(buf.subarray(off, off + len))
        if (masked) {
          const mask = buf.subarray(maskOff, maskOff + 4)
          for (let i = 0; i < payload.length; i++) payload[i] ^= mask[i % 4]
        }
        buf = buf.subarray(off + len)
        if (opcode === 8) {
          wsState.closeFrames++
          try { sock.end() } catch { /* ignore */ }
          return
        }
        if (opcode === 9) continue
        if (opcode !== 1) continue
        let msg
        try {
          msg = JSON.parse(payload.toString())
        } catch {
          continue
        }
        if (msg.type === 'session.update') {
          wsState.updates.push(msg)
        } else if (msg.type === 'input_audio_buffer.append') {
          wsState.appendFrames++
          frameCount++
          wsState.audioBytes += Buffer.from(msg.audio || '', 'base64').length
          // 分三段吐 append-only token：帧数阈值保证在录音过程中就能看到字长出来。
          const thresholds = [6, 12, 20]
          while (partIdx < DELTA_PARTS.length && frameCount >= thresholds[partIdx]) {
            sock.write(wsFrameText(JSON.stringify({
              type: 'conversation.item.input_audio_transcription.delta',
              delta: DELTA_PARTS[partIdx],
            })))
            partIdx++
          }
        }
      }
    })
    sock.on('close', () => {
      if (handshaken) {
        wsState.active--
        wsState.closedAfterHandshake++
      }
    })
  })
  server.listen(port, '127.0.0.1')
  return server
}

fs.mkdirSync(PROBE_DIR, { recursive: true })
fs.writeFileSync(path.join(PROBE_DIR, 'index.html'),
  '<!doctype html><html lang="zh" data-theme="ink" data-skin="runtime"><head><meta charset="utf-8">'
  + `<title>composer mic realtime probe</title></head>`
  + '<body><div id="root" style="height:100vh"></div>'
  + '<script type="module" src="./main.tsx"></script></body></html>')

fs.writeFileSync(path.join(PROBE_DIR, 'main.tsx'), `
import '../../src/index.css'

// 假 STT（整段转写端点）：wav = 旧式快照增量（真流式在线时**不该被调用**）；webm = 终稿。
let sttCalls = 0
let lastMime = ''
const sent: Array<Record<string, unknown>> = []
const stub: Record<string, unknown> = {
  startBridge: async () => ({ ok: true }),
  command: async (cmd: unknown) => {
    sent.push(cmd as Record<string, unknown>)
    return { ok: true }
  },
  onEvent: () => () => {},
  onExit: () => () => {},
  settingsGet: async () => ({}),
  settingsSet: async () => ({ ok: true }),
  startupMark: () => {},
  sttTranscribe: async (p: { audio: ArrayBuffer; mimeType: string }) => {
    sttCalls++
    const n = sttCalls
    lastMime = p?.mimeType ?? ''
    if ((p?.mimeType ?? '').includes('wav')) {
      await new Promise((r) => setTimeout(r, 30))
      return { ok: true, text: '旧式快照第' + n + '句' }
    }
    // 整段（webm，停止后）故意慢 400ms：验证「停止当下先把已识别文本落草稿，
    // 不等终稿」，否则中间态会被终稿覆盖、测不到。
    await new Promise((r) => setTimeout(r, 400))
    return { ok: true, text: '终稿第' + n + '句' }
  },
}
;(window as unknown as { desktop: unknown }).desktop = new Proxy(stub, {
  get(t, k) {
    if (k in t) return t[k as string]
    return () => Promise.resolve({ ok: true })
  },
})

const { createRoot } = await import('react-dom/client')
const { default: Composer } = await import('../../src/components/Composer')
const { useAppStore } = await import('../../src/store/useAppStore')

createRoot(document.getElementById('root')!).render(
  <div style={{ display: 'flex', flexDirection: 'column', minHeight: '100vh', background: 'var(--bg)' }}>
    <div style={{ flex: '1 1 auto' }} />
    <Composer />
  </div>,
)

const w = window as unknown as Record<string, unknown>
const draftOf = () => (document.querySelector('textarea.input') as HTMLTextAreaElement | null)?.value ?? ''
// 采样回显文本历史：验证 append-only（后一条永远以前一条为前缀、且确实在长）。
const history: string[] = []
let lastSample = ''
const sampler = setInterval(() => {
  const t = draftOf()
  if (t && t !== lastSample) {
    lastSample = t
    history.push(t)
  }
}, 25)

w.__probe = {
  store: useAppStore,
  setStt: (realtimeModel: string, baseUrl: string, realtimeBaseUrl = '') => useAppStore.setState((s) => ({
    settings: {
      ...s.settings,
      stt: {
        enabled: true, base_url: baseUrl, model: 'e2e-whole-asr', vendor: 'mlx_audio',
        realtime_model: realtimeModel,
        ...(realtimeBaseUrl ? { realtime_base_url: realtimeBaseUrl } : {}),
      },
    },
  })),
  newSession: () => useAppStore.getState().newSession(),
  draft: draftOf,
  history: () => history.slice(),
  resetHistory: () => { history.length = 0; lastSample = '' },
  recording: () => !!document.querySelector('.mic-btn.recording'),
  live: () => !!document.querySelector('.composer[data-live]'),
  sttCalls: () => sttCalls,
  lastMime: () => lastMime,
  sentTypes: () => sent.map((c) => c.type),
  turns: () => useAppStore.getState().turns.length,
  _sampler: sampler,
}

void useAppStore.getState().start(${JSON.stringify(WS_PATH)})
`)

fs.writeFileSync(path.join(PROBE_DIR, 'vite.config.mts'), `
import { defineConfig } from 'vite'
import react from '@vitejs/plugin-react'
import tailwindcss from '@tailwindcss/vite'
import path from 'path'
const APP = path.resolve(__dirname, '../..')
export default defineConfig({ root: APP, plugins: [react(), tailwindcss()], server: { fs: { allow: [APP] } } })
`)

const wsServer = startWsServer(WS_PORT)
const server = spawn('node', [path.join(APP, 'node_modules', 'vite', 'bin', 'vite.js'), '--port', String(PORT), '--strictPort', '--config', path.join(PROBE_DIR, 'vite.config.mts')], { cwd: APP, stdio: 'pipe' })
server.stderr.on('data', (d) => { const s = String(d); if (!/ready in|Local:/.test(s)) process.stderr.write(s) })
const cleanup = () => {
  try { server.kill('SIGTERM') } catch { /* 已退出 */ }
  try { wsServer.close() } catch { /* 已关闭 */ }
  try { fs.rmSync(PROBE_DIR, { recursive: true, force: true }) } catch { /* 忽略 */ }
}
process.on('exit', cleanup)

const fails = []
function check(label, cond, detail = '') {
  if (cond) console.log(`  ✅ ${label}`)
  else { fails.push(label); console.log(`  ❌ ${label}${detail ? ' —— ' + detail : ''}`) }
}
const sleep = (ms) => new Promise((r) => setTimeout(r, ms))

try {
  await waitProbePage(PROBE_URL, { marker: PROBE_MARKER, probe: 'e2e:mic-realtime', child: server })
  const browser = await chromium.launch({
    headless: true,
    channel: 'chrome',
    args: ['--use-fake-device-for-media-stream', '--use-fake-ui-for-media-stream', '--autoplay-policy=no-user-gesture-required'],
  })
  const page = await browser.newPage({ viewport: { width: 1100, height: 800 } })
  page.setDefaultTimeout(8000)
  const errs = []
  page.on('pageerror', (e) => errs.push('pageerror: ' + e.message))
  await page.goto(PROBE_URL, { waitUntil: 'domcontentloaded' })
  await page.waitForFunction(() => !!window.__probe, null, { timeout: 30000 })

  console.log('\nT1 配好带 realtime_model 的本机 STT → 话筒出现')
  // 整段基址故意填一个连不上的地址：真流式必须走 realtime_base_url（显式优先于 base_url）。
  await page.evaluate((u) => window.__probe.setStt('rt-model', 'http://127.0.0.1:1', u), `http://127.0.0.1:${WS_PORT}`)
  await page.waitForSelector('.mic-btn', { timeout: 8000 })
  check('话筒按钮可见', await page.locator('.mic-btn').isVisible())

  console.log('\nT2 点话筒：真流式 WS 连上并开始出字（不走整段重转）')
  await page.locator('.mic-btn').click()
  await page.waitForFunction(() => window.__probe.recording(), null, { timeout: 8000 })
  await page.waitForFunction(() => window.__probe.draft().includes('你好'), null, { timeout: 8000 }).catch(() => null)
  const live1 = await page.evaluate(() => window.__probe.draft())
  check('录音中出现真流式增量文本（WS delta）', live1.includes('你好'), JSON.stringify(live1))
  check('复用了运行中呼吸动效（composer[data-live]）', await page.evaluate(() => window.__probe.live()))
  check('ws 连接地址带了 model=rt-model', wsState.models.includes('rt-model'), JSON.stringify(wsState.models))

  console.log('\nT3 文本只在尾巴上长：append-only（已显示过的前缀不回退、不改写）')
  await page.waitForFunction(() => window.__probe.draft().includes('测试话筒'), null, { timeout: 10000 }).catch(() => null)
  const live2 = await page.evaluate(() => window.__probe.draft())
  check('三段 delta 都拼出来了', live2.includes('你好，我在测试话筒'), JSON.stringify(live2))
  // 采样器 25ms 一拍：等它把最后一段也采进来（不等就是竞态）。
  await page.waitForFunction(() => {
    const h = window.__probe.history()
    return h.length >= 3 && h[h.length - 1].includes('测试话筒')
  }, null, { timeout: 3000 }).catch(() => null)
  const hist = await page.evaluate(() => window.__probe.history())
  check('录音中出现了多次不同的增量（≥3 条历史）', hist.length >= 3, JSON.stringify(hist))
  let appendOnly = true
  for (let i = 1; i < hist.length; i++) {
    if (!hist[i].startsWith(hist[i - 1]) || hist[i].length <= hist[i - 1].length) {
      appendOnly = false
      break
    }
  }
  check('历史快照严格 append-only（后一条以前一条为前缀且更长）', appendOnly, JSON.stringify(hist))

  console.log('\nT4 会话声明了 16k 输入；PCM 帧真的送到了服务端')
  const updates = wsState.updates
  const rateOk = updates.length > 0 && updates.some((u) => {
    const f = u?.session?.audio?.input?.format
    return f && f.rate === 16000 && f.type === 'audio/pcm'
  })
  check('session.update 声明 16k 单声道 pcm', rateOk, JSON.stringify(updates[0] ?? null))
  check('服务端收到 PCM append 帧（≥12 帧）', wsState.appendFrames >= 12, String(wsState.appendFrames))
  check('PCM 字节数合理（> 10KB）', wsState.audioBytes > 10_000, String(wsState.audioBytes))

  console.log('\nT5 真流式在线时不发旧式快照重转、不发送')
  check('sttTranscribe 一次都没被调用（wav 快照重转被跳过）',
    (await page.evaluate(() => window.__probe.sttCalls())) === 0,
    String(await page.evaluate(() => window.__probe.sttCalls())))
  const sentTypes = await page.evaluate(() => window.__probe.sentTypes())
  check('没有发出任何消息命令', !sentTypes.includes('ask_batch'), JSON.stringify(sentTypes))
  check('会话没有多出轮次', (await page.evaluate(() => window.__probe.turns())) === 0)

  console.log('\nT6 停止话筒：当下文本进草稿 → 整段转写润色成终稿 → WS 被关掉')
  await page.locator('.mic-btn').click()
  await page.waitForFunction(() => !window.__probe.recording(), null, { timeout: 5000 }).catch(() => null)
  check('停止后不再录音', !(await page.evaluate(() => window.__probe.recording())))
  const rightAfterStop = await page.evaluate(() => window.__probe.draft())
  check('停止的当下文本还在草稿里', rightAfterStop.includes('你好，我在测试话筒'), JSON.stringify(rightAfterStop))
  await page.waitForFunction(() => window.__probe.draft().includes('终稿第'), null, { timeout: 10000 }).catch(() => null)
  const refined = await page.evaluate(() => window.__probe.draft())
  check('整段转写回来后润色成终稿', refined.includes('终稿第'), JSON.stringify(refined))
  check('终稿替换增量（不追加成两份）', !refined.includes('测试话筒'), JSON.stringify(refined))
  check('停止后 WS 被关闭（含 close 帧）', wsState.closeFrames >= 1 && wsState.active === 0,
    JSON.stringify({ closeFrames: wsState.closeFrames, active: wsState.active }))
  check('停止后也没有自动发送', !(await page.evaluate(() => window.__probe.sentTypes())).includes('ask_batch'))

  console.log('\nT7 非流式模型（服务端回 error）→ 自动回落旧式快照重转，仍有字')
  await page.evaluate(() => window.__probe.resetHistory())
  const before = await page.evaluate(() => window.__probe.sttCalls())
  await page.evaluate((u) => window.__probe.setStt('non-streaming', u), `http://127.0.0.1:${WS_PORT}`)
  await page.locator('.mic-btn').click()
  await page.waitForFunction(() => window.__probe.recording(), null, { timeout: 8000 })
  await page.waitForFunction(() => window.__probe.draft().includes('旧式快照'), null, { timeout: 10000 }).catch(() => null)
  const fallbackText = await page.evaluate(() => window.__probe.draft())
  check('回落路径仍然出字（旧式快照重转）', fallbackText.includes('旧式快照'), JSON.stringify(fallbackText))
  const after = await page.evaluate(() => window.__probe.sttCalls())
  check('回落路径真的调用了 sttTranscribe(wav)', after > before, JSON.stringify({ before, after }))
  check('服务端确实对非流式模型回了 error 并断开', wsState.models.includes('non-streaming'))
  await page.locator('.mic-btn').click()
  await page.waitForFunction(() => !window.__probe.recording(), null, { timeout: 5000 }).catch(() => null)
  await page.waitForFunction(() => window.__probe.draft().includes('终稿第'), null, { timeout: 10000 }).catch(() => null)
  check('回落路径停止后也能润色成终稿', (await page.evaluate(() => window.__probe.draft())).includes('终稿第'))
  check('没有未捕获的页面错误', errs.length === 0, errs.join(' | '))

  await browser.close()
} catch (e) {
  fails.push('运行异常: ' + (e instanceof Error ? e.message : String(e)))
  console.log('  ❌ 运行异常 —— ' + (e instanceof Error ? e.stack : String(e)))
}

console.log(`\n[e2e-mic-realtime] ${fails.length === 0 ? '全部通过' : `失败 ${fails.length} 项`}`)
cleanup()
process.exit(fails.length > 0 ? 1 : 0)
