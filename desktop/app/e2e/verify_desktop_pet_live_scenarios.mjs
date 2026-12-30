#!/usr/bin/env node
// 真实语音场景 E2E（默认 skip，仅 VOICE_LIVE_TEST=1 时跑；桌宠窗口，真 Electron + 真 bridge）：
//
//	真实 ASR：X-ASR 真流式（/v1/realtime）+ Qwen3-ASR 整段终稿（本机 mlx_audio）
//	真实 TTS：本机 mlx_audio（段内流式）
//	LLM：本脚本内置的本地 OpenAI 兼容 SSE stub（确定性，不依赖外网/密钥）
//	场景：一轮长回复播报中，用户说「停一下」→ 关键字打断（真实时间轴喂麦克风 WAV）
//	     → 第二轮「停一下」被识别并回复 → 两轮音频都真实播放。
//
// 环境变量：
//   VOICE_LIVE_TEST=1
//   VOICE_LIVE_ASR_MODEL / VOICE_LIVE_TTS_MODEL  本机模型目录（必填）
//   VOICE_LIVE_LOCAL_BASE        mlx_audio 地址，默认 http://127.0.0.1:8000
//   VOICE_LIVE_REALTIME_MODEL    真流式模型（默认 x-asr-zh-en-480ms；空字符串 = 不预置）
//   VOICE_LIVE_REALTIME_BASE_URL 真流式地址，默认 http://127.0.0.1:8001
//   VOICE_LIVE_FIXTURE_DIR       夹具目录（默认 ~/workspace/local-speech/fixtures）
//   VOICE_LIVE_SCENARIO_INPUT_WAV 可选：覆盖脚本拼的麦克风 WAV
//   VOICE_LIVE_KEEP=1            保留临时数据目录

import { _electron as electron } from 'playwright'
import { spawnSync, execSync } from 'node:child_process'
import fs from 'node:fs'
import http from 'node:http'
import os from 'node:os'
import path from 'node:path'
import { fileURLToPath } from 'node:url'
import { createRequire } from 'node:module'

const require = createRequire(import.meta.url)
const ELECTRON = require('electron')
const __dirname = path.dirname(fileURLToPath(import.meta.url))
const REPO = path.resolve(__dirname, '..', '..', '..')
const APP = path.resolve(__dirname, '..')

const log = (...a) => console.log('[e2e-pet-live-scenarios]', ...a)
const sleep = (ms) => new Promise((r) => setTimeout(r, ms))

const ASR_MODEL = (process.env.VOICE_LIVE_ASR_MODEL || '').trim()
const TTS_MODEL = (process.env.VOICE_LIVE_TTS_MODEL || '').trim()
const LOCAL_BASE = (process.env.VOICE_LIVE_LOCAL_BASE || 'http://127.0.0.1:8000').trim()
const REALTIME_MODEL = (process.env.VOICE_LIVE_REALTIME_MODEL ?? 'x-asr-zh-en-480ms').trim()
const REALTIME_BASE = (process.env.VOICE_LIVE_REALTIME_BASE_URL || 'http://127.0.0.1:8001').trim()
const FIXTURE_DIR = (process.env.VOICE_LIVE_FIXTURE_DIR || path.join(os.homedir(), 'workspace/local-speech/fixtures')).trim()
const LLM_MODEL = 'stub-llm'
const VOICE_ID = 'Vivian'

let pass = 0
let failCount = 0
const ok = (m) => { pass++; log('  ✓', m) }
const bad = (m) => { failCount++; log('  ✗', m) }

function waitFor(fn, { timeout = 20000, interval = 100, label = '条件' } = {}) {
  const end = Date.now() + timeout
  return new Promise((resolve, reject) => {
    const tick = async () => {
      try { const v = await fn(); if (v) return resolve(v) } catch { /* 继续等 */ }
      if (Date.now() >= end) return reject(new Error(`等待超时：${label}`))
      setTimeout(tick, interval)
    }
    void tick()
  })
}

function maxMtime(dir) {
  let max = 0
  try {
    for (const e of fs.readdirSync(dir, { withFileTypes: true })) {
      const p = path.join(dir, e.name)
      if (e.isDirectory()) max = Math.max(max, maxMtime(p))
      else max = Math.max(max, fs.statSync(p).mtimeMs)
    }
  } catch { /* ignore */ }
  return max
}

function ensureBuild() {
  const index = path.join(APP, 'dist', 'index.html')
  const mainJs = path.join(APP, 'dist-electron', 'main.js')
  const srcMtime = Math.max(maxMtime(path.join(APP, 'src')), maxMtime(path.join(APP, 'electron')))
  const outMtime = Math.min(
    fs.existsSync(index) ? fs.statSync(index).mtimeMs : 0,
    fs.existsSync(mainJs) ? fs.statSync(mainJs).mtimeMs : 0,
  )
  if (!fs.existsSync(index) || !fs.existsSync(mainJs) || srcMtime > outMtime) {
    log('renderer/electron main 有更新或缺失，执行 npm run build …')
    const b = spawnSync('npm', ['run', 'build'], { cwd: APP, encoding: 'utf8' })
    if (b.status !== 0) throw new Error(`npm run build 失败:\n${b.stdout}\n${b.stderr}`)
  }
  const r = spawnSync('go', ['build', '-o', 'desktop/app/dist/hai-bridge', './desktop/bridge'], { cwd: REPO, encoding: 'utf8' })
  if (r.status !== 0) throw new Error(`go build bridge 失败:\n${r.stderr}`)
}

// ───────────────────────── 本地 OpenAI 兼容 stub LLM ─────────────────────────
function startStubLLM(scenarioWavPath) {
  const REPLIES = [
    '好的，我来给你讲一个故事。从前有一座山，山里有一座庙，庙里有一个老和尚，每天都在给小和尚讲故事，讲的什么呢？我们一起来听一听吧。',
    '好的，我停下了。',
  ]
  let calls = 0
  const requests = []
  const server = http.createServer((req, res) => {
    let body = ''
    req.on('data', (c) => { body += c })
    req.on('end', () => {
      if (req.method === 'GET' && req.url.startsWith('/scenario.wav') && scenarioWavPath) {
        const raw = fs.readFileSync(scenarioWavPath)
        res.writeHead(200, { 'Content-Type': 'audio/wav', 'Access-Control-Allow-Origin': '*', 'Content-Length': String(raw.length) })
        res.end(raw)
        return
      }
      if (req.method === 'GET') {
        res.writeHead(200, { 'Content-Type': 'application/json', 'Access-Control-Allow-Origin': '*' })
        res.end(JSON.stringify({ object: 'list', data: [{ id: LLM_MODEL, object: 'model' }] }))
        return
      }
      let j = {}
      try { j = JSON.parse(body || '{}') } catch { /* ignore */ }
      const idx = Math.min(calls, REPLIES.length - 1)
      calls++
      requests.push({ at: Date.now(), stream: j.stream !== false, messages: (j.messages || []).length, reply: idx })
      const text = REPLIES[idx]
      const model = j.model || LLM_MODEL
      const created = Math.floor(Date.now() / 1000)
      if (j.stream === false) {
        res.writeHead(200, { 'Content-Type': 'application/json' })
        res.end(JSON.stringify({
          id: 'chatcmpl-stub', object: 'chat.completion', created, model,
          choices: [{ index: 0, message: { role: 'assistant', content: text }, finish_reason: 'stop' }],
          usage: { prompt_tokens: 1, completion_tokens: 10, total_tokens: 11 },
        }))
        return
      }
      res.writeHead(200, { 'Content-Type': 'text/event-stream', 'Cache-Control': 'no-cache', Connection: 'keep-alive' })
      const send = (delta, finish = null) => {
        try {
          res.write(`data: ${JSON.stringify({ id: 'chatcmpl-stub', object: 'chat.completion.chunk', created, model, choices: [{ index: 0, delta, finish_reason: finish }] })}\n\n`)
        } catch { /* closed */ }
      }
      send({ role: 'assistant', content: '' })
      const runes = Array.from(text)
      let i = 0
      const timer = setInterval(() => {
        if (i >= runes.length) {
          clearInterval(timer)
          send({}, 'stop')
          try { res.write('data: [DONE]\n\n'); res.end() } catch { /* closed */ }
          return
        }
        send({ content: runes.slice(i, i + 3).join('') })
        i += 3
      }, 30)
      res.on('close', () => clearInterval(timer))
    })
  })
  return new Promise((resolve) => {
    server.listen(0, '127.0.0.1', () => resolve({ server, port: server.address().port, count: () => calls, requests }))
  })
}

// ───────────────────────── 麦克风 WAV 拼接（16k 单声道 PCM16） ─────────────────────────
function readWavPCM16(file) {
  const buf = fs.readFileSync(file)
  if (buf.length < 12 || buf.toString('ascii', 0, 4) !== 'RIFF' || buf.toString('ascii', 8, 12) !== 'WAVE') {
    throw new Error(`不是 RIFF/WAVE: ${file}`)
  }
  const fmt = { sampleRate: 0, channels: 0, bits: 0 }
  let off = 12
  while (off + 8 <= buf.length) {
    const id = buf.toString('ascii', off, off + 4)
    const size = buf.readUInt32LE(off + 4)
    const body = off + 8
    if (id === 'fmt ' && size >= 16) {
      fmt.channels = buf.readUInt16LE(body + 2)
      fmt.sampleRate = buf.readUInt32LE(body + 4)
      fmt.bits = buf.readUInt16LE(body + 14)
    }
    if (id === 'data') {
      if (fmt.sampleRate !== 16000 || fmt.channels !== 1 || fmt.bits !== 16) {
        throw new Error(`夹具必须是 16k 单声道 PCM16: ${file} (${fmt.sampleRate}/${fmt.channels}/${fmt.bits})`)
      }
      return buf.subarray(body, body + size)
    }
    off = body + size + (size & 1)
  }
  throw new Error(`没有 data chunk: ${file}`)
}

function silencePCM(ms) {
  return Buffer.alloc(Math.round(16 * 2 * ms))
}

function writeWav16k(file, pcm) {
  const h = Buffer.alloc(44)
  h.write('RIFF', 0, 'ascii')
  h.writeUInt32LE(36 + pcm.length, 4)
  h.write('WAVE', 8, 'ascii')
  h.write('fmt ', 12, 'ascii')
  h.writeUInt32LE(16, 16)
  h.writeUInt16LE(1, 20)
  h.writeUInt16LE(1, 22)
  h.writeUInt32LE(16000, 24)
  h.writeUInt32LE(16000 * 2, 28)
  h.writeUInt16LE(2, 32)
  h.writeUInt16LE(16, 34)
  h.write('data', 36, 'ascii')
  h.writeUInt32LE(pcm.length, 40)
  fs.writeFileSync(file, Buffer.concat([h, pcm]))
}

// 场景时间轴（麦克风从点击时刻开始按实时播放）：
//   0s          zh1.wav（「你好，测试一下语音识别。」）
//   ~2.55s      2.4s 静音（等端点 + 首轮回复开始播报）
//   4.95s       stop.wav（「停一下。」）—— 落在长回复播报中
//   之后        60s 静音
function makeScenarioWav(dir) {
  const custom = (process.env.VOICE_LIVE_SCENARIO_INPUT_WAV || '').trim()
  if (custom && fs.existsSync(custom)) return custom
  const zh1 = readWavPCM16(path.join(FIXTURE_DIR, 'zh1.wav'))
  const stop = readWavPCM16(path.join(FIXTURE_DIR, 'stop.wav'))
  const pcm = Buffer.concat([zh1, silencePCM(2400), stop, silencePCM(60000)])
  const wav = path.join(dir, 'scenario.wav')
  writeWav16k(wav, pcm)
  return wav
}

const run = (async () => {
  if (process.env.VOICE_LIVE_TEST !== '1') {
    log('skipped: VOICE_LIVE_TEST != 1')
    return
  }
  if (!ASR_MODEL || !TTS_MODEL) {
    log('skipped: 需要 VOICE_LIVE_ASR_MODEL / VOICE_LIVE_TTS_MODEL（本机模型目录）')
    return
  }
  ensureBuild()
  const TMP_ROOT = fs.mkdtempSync(path.join(os.tmpdir(), 'go-code-e2e-pet-live-scen-'))
  const DATA = path.join(TMP_ROOT, 'data')
  const CFG_DIR = path.join(DATA, '.go-code')
  const WS = path.join(TMP_ROOT, 'ws')
  fs.mkdirSync(CFG_DIR, { recursive: true })
  fs.mkdirSync(WS, { recursive: true })
  const settingsFile = path.join(CFG_DIR, 'settings.json')
  const readSettings = () => JSON.parse(fs.readFileSync(settingsFile, 'utf8'))
  const wav = makeScenarioWav(TMP_ROOT)
  const stub = await startStubLLM(wav)
  const SCENARIO_URL = `http://127.0.0.1:${stub.port}/scenario.wav`
  log(`stub LLM: http://127.0.0.1:${stub.port}/v1 (model=${LLM_MODEL})`)

  let app = null
  let petWin = null
  let mainWin = null
  const errors = { main: [], pet: [] }
  try {
    log(`场景麦克风 WAV: ${path.basename(wav)}（${(fs.statSync(wav).size / 1024).toFixed(0)} KB）`)
    const seeded = {
      schema_version: 2,
      provider: {
        active: 'stub',
        stub: {
          base_url: `http://127.0.0.1:${stub.port}/v1`,
          api_key: 'stub-key',
          protocol: 'chat_completions',
          models: { [LLM_MODEL]: 1000000 },
          max_tokens: { [LLM_MODEL]: 4096 },
          input_types: { [LLM_MODEL]: ['text'] },
        },
      },
    }
    if (REALTIME_MODEL) {
      seeded.voice = {
        asr: { realtime_model: REALTIME_MODEL, realtime_base_url: REALTIME_BASE },
      }
    }
    fs.writeFileSync(settingsFile, JSON.stringify(seeded, null, 2))

    log('启动 Electron（真实 ASR/TTS + 本地 stub LLM）…')
    app = await electron.launch({
      executablePath: ELECTRON,
      args: [
        '.', '--no-sandbox',
        '--use-mock-keychain',
        '--use-fake-device-for-media-stream',
        '--use-fake-ui-for-media-stream',
        `--use-file-for-fake-audio-capture=${wav}`,
        '--autoplay-policy=no-user-gesture-required',
      ],
      cwd: APP,
      env: { ...process.env, HOME: DATA, HAI_DATA_DIR: DATA, GOMODCACHE: execSync('go env GOMODCACHE').toString().trim() },
    })
    await waitFor(() => app.windows().length >= 2, { timeout: 30000, label: '主窗口 + 桌宠窗口' })
    for (const w of app.windows()) {
      if (w.url().includes('pet=1')) petWin = w
      else mainWin = w
    }
    if (!petWin || !mainWin) throw new Error('窗口识别失败')
    const DEBUG = process.env.VOICE_LIVE_DEBUG === '1'
    if (DEBUG) {
      app.process().stdout?.on('data', (d) => log('[main:out]', String(d).trim().slice(0, 500)))
      app.process().stderr?.on('data', (d) => log('[main:err]', String(d).trim().slice(0, 500)))
    }
    petWin.on('console', (m) => {
      if (DEBUG) log('[pet:console]', m.type(), m.text().slice(0, 300))
      if (m.type() === 'error' && !/DevTools|Autofill/i.test(m.text())) errors.pet.push(m.text())
    })
    petWin.on('pageerror', (e) => { if (DEBUG) log('[pet:pageerror]', String(e).slice(0, 300)); errors.pet.push(String(e)) })

    await mainWin.waitForLoadState('domcontentloaded')
    await mainWin.evaluate(([ws]) => {
      localStorage.setItem('go-code.projects', JSON.stringify({ paths: [ws], active: ws }))
    }, [WS])
    await mainWin.reload()
    await waitFor(() => mainWin.locator('.nav-item:has-text("设置")').isVisible(), { timeout: 30000, label: '主界面挂载（bridge 启动）' })

    // 页面内探针：WS 事件 + Web Audio / HTMLMedia 播放事件 + 合成麦克风
    // （本机环境 getUserMedia 会被系统麦克风权限卡住，用 Web Audio 合成 MediaStream 顶替：
    //  抓 mic 的 AudioWorklet 照常把它重采样成 16k PCM 发给 bridge —— 除了麦克风硬件，
    //  其余全是真实链路。）
    await petWin.evaluate(async (scenarioUrl) => {
      const w = window
      w.__live = { log: [], t0: performance.now() }
      const push = (e) => w.__live.log.push({ t: Math.round(performance.now() - w.__live.t0), ...e })
      w.__livePush = push
      const OrigWS = w.WebSocket
      w.WebSocket = class extends OrigWS {
        constructor(url, ...rest) {
          super(url, ...rest)
          const origSend = this.send.bind(this)
          this.send = (data) => {
            if (typeof data === 'string') {
              try { const env = JSON.parse(data); push({ k: 'ws-out', type: env && env.type }) } catch { /* ignore */ }
            }
            return origSend(data)
          }
          this.addEventListener('message', (ev) => {
            if (typeof ev.data === 'string') {
              let env = null
              try { env = JSON.parse(ev.data) } catch { return }
              const type = env && typeof env.type === 'string' ? env.type : ''
              const payload = (env && typeof env.payload === 'object' && env.payload) ? env.payload : {}
              let brief = {}
              if (type === 'voice.latency') brief = payload
              else if (type === 'voice.transcript.final') brief = { text: String(payload.text || '') }
              else if (type === 'voice.response.started') brief = { response_id: payload.response_id, turn_id: payload.turn_id }
              else if (type === 'voice.response.chunk') brief = { text: String(payload.text || '').slice(0, 60), seq: payload.chunk_seq, stream: payload.stream === true }
              else if (type === 'voice.turn.committed') brief = { turn_id: payload.turn_id, text: String(payload.text || '') }
              else if (type === 'voice.response.interrupted' || type === 'voice.response.ended' || type === 'voice.turn.completed' || type === 'voice.turn.failed') brief = { reason: payload.reason, response_id: payload.response_id, turn_id: payload.turn_id, status: payload.status }
              else if (type === 'voice.barge_in') brief = { reason: payload.reason, keyword: payload.keyword }
              else if (type === 'voice.error') brief = { code: payload.code, message: payload.message }
              push({ k: 'ws', type, payload: brief })
            } else if (ev.data instanceof ArrayBuffer) {
              push({ k: 'ws-bin', bytes: ev.data.byteLength })
            }
          })
        }
      }
      if (navigator.mediaDevices) {
        navigator.mediaDevices.getUserMedia = async () => {
          const ctx = new AudioContext()
          await ctx.resume()
          const raw = await (await fetch(scenarioUrl)).arrayBuffer()
          const ab = await ctx.decodeAudioData(raw)
          const src = ctx.createBufferSource()
          src.buffer = ab
          src.__isFakeMic = true
          const dest = ctx.createMediaStreamDestination()
          src.connect(dest)
          const sink = ctx.createGain()
          sink.gain.value = 0
          src.connect(sink)
          sink.connect(ctx.destination)
          src.start()
          push({ k: 'fake-mic-start', durMs: Math.round(ab.duration * 1000), rate: ctx.sampleRate })
          const st = dest.stream
          return st
        }
      }
      try {
        const OrigAC = w.AudioContext
        if (OrigAC) {
          w.AudioContext = class extends OrigAC {
            constructor(...args) {
              super(...args)
              push({ k: 'ac-new', state: this.state, rate: this.sampleRate })
              this.addEventListener('statechange', () => push({ k: 'ac-state', state: this.state }))
            }
          }
        }
      } catch { /* ignore */ }
      // Web Audio 播放（段内流式走 AudioBufferSourceNode.start）
      if (w.AudioBufferSourceNode) {
        const origStart = w.AudioBufferSourceNode.prototype.start
        w.AudioBufferSourceNode.prototype.start = function (...args) {
          if (!this.__isFakeMic) push({ k: 'wb-start', dur: this.buffer ? Math.round(this.buffer.duration * 1000) : 0 })
          return origStart.apply(this, args)
        }
      }
      // HTMLAudioElement 播放（非流式块）
      const origPlay = HTMLMediaElement.prototype.play
      HTMLMediaElement.prototype.play = function () {
        const el = this
        if (!el.__liveHooked) {
          el.__liveHooked = true
          el.addEventListener('playing', () => push({ k: 'audio-playing' }))
          el.addEventListener('ended', () => push({ k: 'audio-ended' }))
          el.addEventListener('error', () => push({ k: 'audio-error' }))
        }
        return origPlay.apply(el, arguments)
      }
    }, SCENARIO_URL)

    // 1) 启用实时语音（真实用户路径）
    await waitFor(() => petWin.locator('[data-pet-action="enable-realtime"]').isVisible(), { timeout: 30000, label: '启用实时语音按钮' })
    await petWin.locator('[data-pet-action="enable-realtime"]').click()
    await waitFor(() => petWin.locator('[data-pet-action="mic"]').isVisible(), { timeout: 20000, label: '点击说话按钮' })

    // 2) 桌宠设置面板：配置本机 ASR/TTS（realtime_* 由 settings 预置，保存必须保留）
    await petWin.locator('.pet-avatar').click({ button: 'right' })
    await waitFor(() => petWin.locator('.pet-settings').isVisible(), { timeout: 10000, label: '打开桌宠设置面板' })
    await petWin.locator('[data-pet-field="asr-provider"]').fill('mlx_audio')
    await petWin.locator('[data-pet-field="asr-model"]').fill(ASR_MODEL)
    await petWin.locator('[data-pet-field="asr-base-url"]').fill(LOCAL_BASE)
    await petWin.locator('[data-pet-field="tts-provider"]').fill('mlx_audio')
    await petWin.locator('[data-pet-field="tts-model"]').fill(TTS_MODEL)
    await petWin.locator('[data-pet-field="tts-base-url"]').fill(LOCAL_BASE)
    await petWin.locator('[data-pet-field="tts-voice"]').selectOption(VOICE_ID)
    await petWin.locator('[data-pet-action="save"]').click({ timeout: 15000 })
    await waitFor(() => petWin.locator('.pet-notice').isVisible(), { timeout: 20000, label: '保存成功提示' })
    const sv = readSettings().voice ?? {}
    if (sv.mode === 'realtime_voice' && sv.asr?.provider === 'mlx_audio' && sv.asr?.model === ASR_MODEL &&
        sv.speech?.provider === 'mlx_audio' && sv.speech?.model === TTS_MODEL && sv.speech?.voice_id === VOICE_ID) {
      ok(`保存成功：voice=realtime_voice + mlx_audio ASR/TTS（voice=${VOICE_ID}）`)
    } else bad(`settings.json voice 字段不符: ${JSON.stringify(sv).slice(0, 300)}`)
    if (REALTIME_MODEL) {
      if (sv.asr?.realtime_model === REALTIME_MODEL && sv.asr?.realtime_base_url === REALTIME_BASE) {
        ok(`桌宠设置保存保留真流式配置：realtime_model=${REALTIME_MODEL} realtime_base_url=${REALTIME_BASE}`)
      } else bad(`realtime 配置被保存覆盖: ${JSON.stringify(sv.asr)}`)
    }
    if (sv.barge_in === true && sv.barge_in_vad !== true) ok('barge_in=true / barge_in_vad=false（默认关键字打断路）')
    else bad(`barge 配置不符: barge_in=${sv.barge_in} barge_in_vad=${sv.barge_in_vad}`)

    // 关闭设置回到宠物图标
    await petWin.locator('.pet-settings-head .pet-icon-btn').click()
    await waitFor(() => petWin.locator('[data-pet-action="mic"]').isVisible(), { timeout: 5000, label: '回到宠物图标' })

    // 3) 点击说话 → 真实音频链路（fake 麦克风按时间轴播放 scenario.wav）
    await petWin.evaluate(() => window.__livePush({ k: 'mic-click' }))
    await petWin.locator('[data-pet-action="mic"]').click()
    await waitFor(async () => (await petWin.locator('[data-pet-action="mic"]').getAttribute('data-mic-on')) === '1', { timeout: 8000, label: '麦克风开启' })

    const logSnapshot = () => petWin.evaluate(() => window.__live.log.slice())
    const findEvt = (arr, pred) => arr.find(pred)
    const countEvts = (arr, pred) => arr.filter(pred).length

    // 3.1 第一轮：真实人声 → 转写 → stub LLM → 真实 TTS → 真实播放
    const dumpLive = async (tag) => {
      const l = await logSnapshot().catch(() => [])
      log(`[debug ${tag}] stub calls=${stub.count()} reqs=${JSON.stringify(stub.requests)} ws:`,
        l.filter((x) => x.k !== 'ws-bin').map((x) => `${x.t}:${x.k === 'ws' ? x.type + (x.type === 'voice.error' || x.type === 'voice.transcript.final' ? JSON.stringify(x.payload) : '') : x.k + (x.type ? ':' + x.type : '')}`).join(' | ').slice(0, 3500))
      log(`[debug ${tag}] pet errors:`, JSON.stringify(errors.pet.slice(0, 5)), 'sid:', await petWin.evaluate(() => document.querySelector('[data-pet-action="mic"]')?.getAttribute('data-mic-on')).catch(() => '?'))
      log(`[debug ${tag}] dom:`, await petWin.evaluate(() => ({ text: (document.querySelector('.pet-app')?.innerText || '').slice(0, 200), bubble: document.querySelector('.pet-bubble')?.className || '', status: document.querySelector('.pet-app')?.className || '' })).catch((e) => String(e)))
    }
    await waitFor(async () => findEvt(await logSnapshot(), (e) => e.k === 'ws' && e.type === 'voice.response.started'), { timeout: 20000, label: '第一轮 response.started' }).catch(async (e) => { await dumpLive('no-response-started'); throw e })
    let snap = await logSnapshot()
    const firstAudio = await waitFor(async () => {
      const l = await logSnapshot()
      return findEvt(l, (e) => e.k === 'wb-start' || e.k === 'audio-playing')
    }, { timeout: 20000, label: '第一轮真实音频开始播放' }).catch(async (e) => {
      await dumpLive('no-first-audio')
      throw e
    })
    ok(`第一轮音频开始播放（${firstAudio.k}，点击后 ${firstAudio.t}ms）`)

    // 3.2 播报中「停一下」→ 关键字打断
    await waitFor(async () => findEvt(await logSnapshot(), (e) => e.k === 'ws' && e.type === 'voice.barge_in'), { timeout: 25000, label: 'voice.barge_in（停一下）' })
    await waitFor(async () => findEvt(await logSnapshot(), (e) => e.k === 'ws' && e.type === 'voice.response.interrupted'), { timeout: 8000, label: 'voice.response.interrupted' })
    snap = await logSnapshot()
    const barge = findEvt(snap, (e) => e.k === 'ws' && e.type === 'voice.barge_in')
    const interrupted = findEvt(snap, (e) => e.k === 'ws' && e.type === 'voice.response.interrupted')
    const ended1 = findEvt(snap, (e) => e.k === 'ws' && e.type === 'voice.response.ended')
    if (barge.payload.reason === 'keyword' && /停/.test(String(barge.payload.keyword || ''))) {
      ok(`播报中关键字打断：reason=${barge.payload.reason} keyword=${barge.payload.keyword}（点击后 ${barge.t}ms）`)
    } else bad(`barge_in 不符: ${JSON.stringify(barge.payload)}`)
    if (interrupted && ended1 && ended1.payload.reason === 'interrupted') ok(`第一轮响应被中断（${interrupted.t}ms 中断事件，${ended1.t}ms ended=interrupted）`)
    else bad(`第一轮响应未正确中断: interrupted=${JSON.stringify(interrupted?.payload)} ended1=${JSON.stringify(ended1?.payload)}`)

    // 3.3 第二轮：「停一下」被转写 + 回复 + 播完
    await waitFor(async () => countEvts(await logSnapshot(), (e) => e.k === 'ws' && e.type === 'voice.transcript.final') >= 2, { timeout: 20000, label: '第二轮 transcript.final' })
    snap = await logSnapshot()
    const finals = snap.filter((e) => e.k === 'ws' && e.type === 'voice.transcript.final')
    if (finals[0].payload.text.includes('语音识别')) ok(`第一轮终稿：「${finals[0].payload.text}」`)
    else bad(`第一轮终稿不符: ${finals[0].payload.text}`)
    if (/停/.test(finals[1].payload.text)) ok(`第二轮终稿（打断句）：「${finals[1].payload.text}」`)
    else bad(`第二轮终稿不符: ${finals[1].payload.text}`)
    await waitFor(async () => countEvts(await logSnapshot(), (e) => e.k === 'ws' && e.type === 'voice.response.started') >= 2, { timeout: 15000, label: '第二轮 response.started' })
    const bargeT = barge.t
    const secondAudio = await waitFor(async () => {
      const l = await logSnapshot()
      return findEvt(l, (e) => (e.k === 'wb-start' || e.k === 'audio-playing') && e.t > bargeT)
    }, { timeout: 20000, label: '第二轮音频开始播放' })
    ok(`第二轮音频开始播放（${secondAudio.k}，打断后 ${secondAudio.t - bargeT}ms）`)
    await waitFor(async () => {
      const l = await logSnapshot()
      const tc = l.filter((e) => e.k === 'ws' && e.type === 'voice.turn.completed')
      return tc.length >= 2 && tc[tc.length - 1].payload.reason !== 'user_barge_in' || tc.some((e) => e.payload.reason !== 'user_barge_in' && e.t > secondAudio.t)
    }, { timeout: 15000, label: '第二轮 turn.completed' }).catch((e) => { if (DEBUG) log('[debug] ' + e.message) })
    snap = await logSnapshot()
    const ended2 = snap.filter((e) => e.k === 'ws' && e.type === 'voice.response.ended').find((e) => e.t > secondAudio.t)
    if (ended2 && ended2.payload.reason === 'completed') ok(`第二轮响应正常收口（completed，${ended2.t}ms）`)
    else bad(`第二轮响应未正常收口: ${JSON.stringify(ended2?.payload)}`)

    // 3.4 校验
    const errEvt = snap.find((e) => e.k === 'ws' && e.type === 'voice.error')
    if (errEvt) bad(`语音链路报错：${JSON.stringify(errEvt.payload)}`)
    else ok('语音链路无 voice.error')
    if (stub.count() >= 2) ok(`stub LLM 收到 ${stub.count()} 次请求（两轮各一次）`)
    else bad(`stub LLM 请求数=${stub.count()} want >=2`)
    if (errors.pet.length) bad(`桌宠 renderer 报错：\n    ${errors.pet.slice(0, 5).join('\n    ')}`)
    else ok('桌宠 renderer 无报错')

    // 时延汇总
    const tClick = findEvt(snap, (e) => e.k === 'mic-click')?.t ?? 0
    const rel = (pred) => { const e = findEvt(snap, pred); return e ? e.t - tClick : null }
    const latEvts = snap.filter((e) => e.k === 'ws' && e.type === 'voice.latency').map((e) => e.payload).filter((p) => p && p.latency)
    const pickLat = (status, turnId) => latEvts.find((p) => p.latency.status === status && (!turnId || p.turn_id === turnId))
    const lat1 = pickLat('first_audio', undefined) || latEvts[latEvts.length - 1]
    const turns = snap.filter((e) => e.k === 'ws' && e.type === 'voice.turn.committed')
    const turn2Id = turns[1]?.payload?.turn_id
    const lat2 = pickLat('first_audio', turn2Id)
    const latShape = (l) => (l ? { total: l.latency?.server_total_ms, endpoint: l.latency?.endpoint_reason, stages: Object.fromEntries((l.latency?.stages || []).map((s) => [s.key, s.duration_ms])) } : null)
    const metrics = {
      speech_started_ms: rel((e) => e.k === 'ws' && e.type === 'voice.speech.started'),
      speech_ended_ms: rel((e) => e.k === 'ws' && e.type === 'voice.speech.ended'),
      first_final_ms: rel((e) => e.k === 'ws' && e.type === 'voice.transcript.final'),
      response1_started_ms: rel((e) => e.k === 'ws' && e.type === 'voice.response.started'),
      first_audio_ms: firstAudio.t - tClick,
      speech_end_to_first_audio_ms: firstAudio.t - finals[0].t,
      barge_in_ms: barge.t - tClick,
      barge_reason: barge.payload.reason,
      barge_keyword: barge.payload.keyword,
      interrupted_ms: interrupted.t - tClick,
      second_final_ms: finals[1].t - tClick,
      second_audio_ms: secondAudio.t - tClick,
      barge_to_second_audio_ms: secondAudio.t - barge.t,
      second_ended_ms: ended2 ? ended2.t - tClick : null,
      server_latency_turn1: latShape(lat1),
      server_latency_turn2: latShape(lat2),
      llm_calls: stub.count(),
    }
    console.log('LIVE_SCENARIO_METRICS=' + JSON.stringify(metrics))

    // 结束：静音
    await petWin.locator('[data-pet-action="mic"]').click()
    await sleep(300)
  } finally {
    try { stub.server.close() } catch { /* ignore */ }
    try { if (app) await Promise.race([app.close(), sleep(4000)]) } catch { /* ignore */ }
    try {
      if ((process.env.VOICE_LIVE_KEEP || '').trim() === '1') log(`VOICE_LIVE_KEEP=1，保留临时目录: ${TMP_ROOT}`)
      else fs.rmSync(TMP_ROOT, { recursive: true, force: true })
    } catch { /* ignore */ }
  }
})()

run.catch((e) => {
  console.error('[e2e-pet-live-scenarios] 失败:', e)
  failCount++
}).finally(() => {
  console.log(`[e2e-pet-live-scenarios] 通过 ${pass} 项，失败 ${failCount} 项`)
  if (failCount > 0 || (process.env.VOICE_LIVE_TEST === '1' && ASR_MODEL && pass === 0)) process.exitCode = 1
})
