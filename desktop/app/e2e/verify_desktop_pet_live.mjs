#!/usr/bin/env node
// 桌宠「真实场景」验收（默认 skip，仅 VOICE_LIVE_TEST=1 + LLM 密钥时跑）：
//   真实中文语音 WAV（Chromium fake audio capture 注入麦克风）
//     → 真实 ASR（默认阿里云 qwen3-asr-flash；VOICE_LIVE_ASR_PROVIDER=mlx_audio 走本机 mlx-audio）
//     → 真实全局语音智能体（LLM，DashScope OpenAI 兼容 / qwen-flash，可用 VOICE_LIVE_LLM_* 改端点）
//     → 真实 TTS（默认阿里云 qwen3-tts-flash；VOICE_LIVE_TTS_PROVIDER=mlx_audio 走本机 mlx-audio）
//     → 桌宠气泡 + 真实音频播放（HTMLAudioElement）
//
// 环境变量：
//   VOICE_LIVE_TEST=1            必须显式打开（否则 exit 0 skip）
//   ALIYUN_API_KEY / DASHSCOPE_API_KEY  真实密钥（只从 env 读；不打印、不进日志；只落在临时数据目录，结束删除）
//   VOICE_LIVE_LLM_MODEL         默认 qwen-flash
//   VOICE_LIVE_LLM_BASE_URL      默认 https://dashscope.aliyuncs.com/compatible-mode/v1
//   VOICE_LIVE_ASR_PROVIDER / VOICE_LIVE_TTS_PROVIDER  默认 aliyun_dashscope；可设 mlx_audio（本机）
//   VOICE_LIVE_ASR_MODEL / VOICE_LIVE_TTS_MODEL        本地模式必填：本机模型目录
//   VOICE_LIVE_VOICE_ID          默认 Cherry（mlx_audio 默认 Vivian）
//   VOICE_LIVE_LOCAL_BASE        本机 mlx-audio 地址，默认 http://127.0.0.1:8000
//   VOICE_LIVE_INPUT_WAV         可选：自定义输入 WAV（缺失时用 `say -v Tingting` + ffmpeg 现造）
//   VOICE_LIVE_SAY_TEXT          默认「你好，请用一句话介绍你自己。」
//   GO_CODE_DESKTOP_BIN          指定现成 bridge 二进制（不重建，避免覆盖正在运行的 app 的 dist/hai-bridge）
//   VOICE_LIVE_KEEP=1            失败排查时保留临时数据目录（默认结束后删除）
//
// 输出：每阶段时延（mic 点击 → ASR final → LLM 首字/首句 → TTS 首帧 → 实际播放）、
// voice.latency 服务端分解、气泡文本与断言结果，最后一行 LIVE_METRICS=<json> 便于汇总。
import { _electron } from 'playwright'
import { createRequire } from 'module'
import { execSync, spawnSync } from 'child_process'
import fs from 'fs'
import os from 'os'
import path from 'path'
import { fileURLToPath } from 'url'

const require = createRequire(import.meta.url)
const __dirname = path.dirname(fileURLToPath(import.meta.url))
const APP = path.resolve(__dirname, '..')
const REPO = path.resolve(APP, '../..')
const ELECTRON = require('electron')

const KEY = (process.env.ALIYUN_API_KEY || process.env.DASHSCOPE_API_KEY || '').trim()
const LLM_MODEL = (process.env.VOICE_LIVE_LLM_MODEL || 'qwen-flash').trim()
const LLM_BASE = (process.env.VOICE_LIVE_LLM_BASE_URL || 'https://dashscope.aliyuncs.com/compatible-mode/v1').trim()
const SAY_TEXT = (process.env.VOICE_LIVE_SAY_TEXT || '你好，请用一句话介绍你自己。').trim()
const ALIYUN_BASE = 'https://dashscope.aliyuncs.com'
// ASR/TTS 可切本机 mlx-audio（Qwen3-0.6B，~/workspace/local-speech），此时不填阿里云密钥；
// 本机模型的 model 必须是服务端可解析的模型目录，所以本地模式必须显式给 *_MODEL。
const ASR_PROVIDER = (process.env.VOICE_LIVE_ASR_PROVIDER || 'aliyun_dashscope').trim()
const TTS_PROVIDER = (process.env.VOICE_LIVE_TTS_PROVIDER || 'aliyun_dashscope').trim()
const LOCAL_BASE = (process.env.VOICE_LIVE_LOCAL_BASE || 'http://127.0.0.1:8000').trim()
const ASR_MODEL = (process.env.VOICE_LIVE_ASR_MODEL || (ASR_PROVIDER === 'mlx_audio' ? '' : 'qwen3-asr-flash')).trim()
const TTS_MODEL = (process.env.VOICE_LIVE_TTS_MODEL || (TTS_PROVIDER === 'mlx_audio' ? '' : 'qwen3-tts-flash')).trim()
const VOICE_ID = (process.env.VOICE_LIVE_VOICE_ID || (TTS_PROVIDER === 'mlx_audio' ? 'Vivian' : 'Cherry')).trim()

const sleep = (ms) => new Promise((r) => setTimeout(r, ms))
let pass = 0
let failCount = 0
const log = (...a) => console.log('[e2e-pet-live]', ...a)
function ok(label) { pass++; console.log(`  ✅ ${label}`) }
function bad(msg) { failCount++; console.error(`  ❌ ${msg}`) }

async function waitFor(fn, { timeout = 20000, interval = 100, label = '条件' } = {}) {
  const end = Date.now() + timeout
  while (Date.now() < end) {
    try { const v = await fn(); if (v) return v } catch { /* 继续等 */ }
    await sleep(interval)
  }
  throw new Error(`等待超时：${label}`)
}

function maxMtime(dir) {
  let max = 0
  try {
    for (const e of fs.readdirSync(dir, { withFileTypes: true })) {
      const p = path.join(dir, e.name)
      if (e.isDirectory()) max = Math.max(max, maxMtime(p))
      else max = Math.max(max, fs.statSync(p).mtimeMs)
    }
  } catch { /* 目录缺失 */ }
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
  if ((process.env.GO_CODE_DESKTOP_BIN || '').trim()) return
  const r = spawnSync('go', ['build', '-o', 'desktop/app/dist/hai-bridge', './desktop/bridge'], { cwd: REPO, encoding: 'utf8' })
  if (r.status !== 0) throw new Error(`go build bridge 失败:\n${r.stderr}`)
}

// makeInputWav：用系统中文语音合成一段真实语音（16k 单声道 PCM16），尾部补 40s 静音，
// 这样 Chromium fake audio capture 循环播放时一轮说完后不会立刻触发第二轮。
function makeInputWav(dir) {
  const custom = (process.env.VOICE_LIVE_INPUT_WAV || '').trim()
  if (custom && fs.existsSync(custom)) return custom
  const aiff = path.join(dir, 'say.aiff')
  const wav = path.join(dir, 'input.wav')
  const say = spawnSync('say', ['-v', 'Tingting', '-r', '170', '-o', aiff, SAY_TEXT], { encoding: 'utf8' })
  if (say.status !== 0 || !fs.existsSync(aiff)) throw new Error(`say 合成输入语音失败: ${say.stderr || say.stdout}`)
  const ff = spawnSync('ffmpeg', ['-y', '-v', 'error', '-i', aiff, '-af', 'apad=pad_dur=40', '-ar', '16000', '-ac', '1', '-c:a', 'pcm_s16le', '-t', '45', wav], { encoding: 'utf8' })
  if (ff.status !== 0 || !fs.existsSync(wav)) throw new Error(`ffmpeg 转换输入语音失败: ${ff.stderr}`)
  return wav
}

const run = (async () => {
  if (process.env.VOICE_LIVE_TEST !== '1') {
    log('skipped: VOICE_LIVE_TEST != 1（真实场景验收默认关闭）')
    return
  }
  if (!KEY) {
    log('skipped: ALIYUN_API_KEY / DASHSCOPE_API_KEY 未设置')
    return
  }
  if (ASR_PROVIDER === 'mlx_audio' && !ASR_MODEL) {
    log('skipped: VOICE_LIVE_ASR_MODEL 未设置（mlx_audio 的 model 必须是本机 ASR 模型目录）')
    return
  }
  if (TTS_PROVIDER === 'mlx_audio' && !TTS_MODEL) {
    log('skipped: VOICE_LIVE_TTS_MODEL 未设置（mlx_audio 的 model 必须是本机 TTS 模型目录）')
    return
  }
  ensureBuild()
  const TMP_ROOT = fs.mkdtempSync(path.join(os.tmpdir(), 'go-code-e2e-pet-live-'))
  const DATA = path.join(TMP_ROOT, 'data')
  const CFG_DIR = path.join(DATA, '.go-code')
  const WS = path.join(TMP_ROOT, 'ws')
  fs.mkdirSync(CFG_DIR, { recursive: true })
  fs.mkdirSync(WS, { recursive: true })
  const settingsFile = path.join(CFG_DIR, 'settings.json')
  const keysFile = path.join(CFG_DIR, 'keys.json')
  const readSettings = () => JSON.parse(fs.readFileSync(settingsFile, 'utf8'))

  let app = null
  let petWin = null
  const errors = { main: [], pet: [] }
  try {
    const wav = makeInputWav(TMP_ROOT)
    log(`输入语音 WAV: ${path.basename(wav)}（${(fs.statSync(wav).size / 1024).toFixed(0)} KB，say: ${SAY_TEXT}）`)

    // 只在临时数据目录里预置 LLM provider（app 启动时会把明文 api_key 迁移进 keys.json 并注入 bridge）。
    // 语音（ASR/TTS/key）全部走桌宠设置面板真实保存流程。
    if (process.env.VOICE_LIVE_SEED_PROVIDER !== '0') {
      fs.writeFileSync(settingsFile, JSON.stringify({
        schema_version: 2,
        provider: {
          active: 'dashscope',
          dashscope: {
            base_url: LLM_BASE,
            api_key: KEY,
            protocol: 'chat_completions',
            models: { [LLM_MODEL]: 1000000 },
            max_tokens: { [LLM_MODEL]: 8192 },
            input_types: { [LLM_MODEL]: ['text'] },
          },
        },
      }, null, 2))
    }

    log(`启动 Electron（真实 ASR/LLM/TTS；LLM=${LLM_MODEL}）…`)
    app = await _electron.launch({
      executablePath: ELECTRON,
      args: [
        '.', '--no-sandbox',
        // 临时 HOME 下避免真实 macOS 钥匙串授权框阻塞主进程
        '--use-mock-keychain',
        // Chromium fake 麦克风：把 input.wav 当作真实采集输入
        '--use-fake-device-for-media-stream',
        '--use-fake-ui-for-media-stream',
        `--use-file-for-fake-audio-capture=${wav}`,
        '--autoplay-policy=no-user-gesture-required',
      ],
      cwd: APP,
      env: { ...process.env, HOME: DATA, HAI_DATA_DIR: DATA, GOMODCACHE: execSync('go env GOMODCACHE').toString().trim() },
    })
    await waitFor(() => app.windows().length >= 2, { timeout: 30000, label: '主窗口 + 桌宠窗口' })
    let mainWin = null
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

    const petWindowInfo = () => app.evaluate(({ BrowserWindow }) => {
      const w = BrowserWindow.getAllWindows().find((x) => x.webContents.getURL().includes('pet=1'))
      return w ? w.getBounds() : null
    })

    // 主窗口挂载会触发 transport.start() 拉起 bridge；不等它就点桌宠按钮会卡在「语音命令超时」。
    // 没有 workspace 时主界面停在引导页，先按真实用户路径写入临时 workspace 再 reload。
    await mainWin.waitForLoadState('domcontentloaded')
    await mainWin.evaluate(([ws]) => {
      localStorage.setItem('go-code.projects', JSON.stringify({ paths: [ws], active: ws }))
    }, [WS])
    await mainWin.reload()
    await waitFor(() => mainWin.locator('.nav-item:has-text("设置")').isVisible(), { timeout: 30000, label: '主界面挂载（bridge 启动）' })
    await waitFor(() => app.evaluate(({ BrowserWindow }) => BrowserWindow.getAllWindows().length >= 2), { timeout: 5000, label: '窗口就绪' })

    // 在页面里挂 WS / 音频播放探针（只记事件时间与类型，不记完整 payload 以免日志噪声）。
    await petWin.evaluate(() => {
      const w = window
      w.__live = { log: [], t0: performance.now() }
      const push = (e) => w.__live.log.push({ t: Math.round(performance.now() - w.__live.t0), ...e })
      w.__livePush = push
      const OrigWS = w.WebSocket
      w.WebSocket = class extends OrigWS {
        constructor(url, ...rest) {
          super(url, ...rest)
          push({ k: 'ws-open-url', url: String(url).replace(/ticket=[^&]+/, 'ticket=***').slice(0, 80) })
          this.addEventListener('open', () => push({ k: 'ws-open' }))
          this.addEventListener('close', (ev) => push({ k: 'ws-close', code: ev.code, reason: String(ev.reason || '').slice(0, 120), wasClean: ev.wasClean }))
          this.addEventListener('error', () => push({ k: 'ws-error' }))
          const origSend = this.send.bind(this)
          this.send = (data) => {
            if (typeof data === 'string') {
              try {
                const env = JSON.parse(data)
                push({ k: 'ws-out', type: env && env.type })
              } catch { /* ignore */ }
            } else if (data instanceof ArrayBuffer) {
              push({ k: 'ws-out-bin', bytes: data.byteLength })
            }
            return origSend(data)
          }
          this.addEventListener('message', (ev) => {
            if (typeof ev.data === 'string') {
              let env = null
              try { env = JSON.parse(ev.data) } catch { return }
              const type = env && typeof env.type === 'string' ? env.type : ''
              const payload = (env && typeof env.payload === 'object' && env.payload) ? env.payload : {}
              let brief
              if (type === 'voice.latency') brief = payload
              else if (type === 'voice.transcript.final') brief = { text: String(payload.text || '') }
              else if (type === 'voice.response.chunk') brief = { text: String(payload.text || '').slice(0, 60), seq: payload.chunk_seq }
              else if (type === 'voice.response.started') brief = { response_id: payload.response_id }
              else if (type === 'voice.response.ended' || type === 'voice.turn.completed' || type === 'voice.turn.failed') brief = { reason: payload.reason }
              else if (type === 'voice.error') brief = { code: payload.code, message: payload.message }
              push({ k: 'ws', type, payload: brief })
            } else if (ev.data instanceof ArrayBuffer) {
              push({ k: 'ws-bin', bytes: ev.data.byteLength })
            }
          })
        }
      }
      if (navigator.mediaDevices && navigator.mediaDevices.getUserMedia) {
        const origGum = navigator.mediaDevices.getUserMedia.bind(navigator.mediaDevices)
        navigator.mediaDevices.getUserMedia = async (c) => {
          try {
            const s = await origGum(c)
            push({ k: 'gum-ok', labels: s.getAudioTracks().map((t) => t.label) })
            return s
          } catch (e) {
            push({ k: 'gum-err', msg: String((e && e.message) || e) })
            throw e
          }
        }
      }
      const origPlay = HTMLMediaElement.prototype.play
      HTMLMediaElement.prototype.play = function () {
        const el = this
        push({ k: 'audio-play' })
        if (!el.__liveHooked) {
          el.__liveHooked = true
          el.addEventListener('playing', () => push({ k: 'audio-playing' }))
          el.addEventListener('ended', () => push({ k: 'audio-ended' }))
          el.addEventListener('error', () => push({ k: 'audio-error' }))
        }
        return origPlay.apply(el, arguments)
      }
    })

    // 1) 启用实时语音（真实用户路径：桌宠上点「启用实时语音」）
    await waitFor(() => petWin.locator('[data-pet-action="enable-realtime"]').isVisible(), { timeout: 30000, label: '启用实时语音按钮' })
    await petWin.locator('[data-pet-action="enable-realtime"]').click()
    try {
      await waitFor(() => petWin.locator('[data-pet-action="mic"]').isVisible(), { timeout: 20000, label: '点击说话按钮' })
    } catch (e) {
      if (DEBUG) {
        log('[debug] pet innerText:', await petWin.locator('.pet-app').innerText().catch((x) => 'err:' + x.message))
        log('[debug] pet errors:', JSON.stringify(errors.pet.slice(0, 5)))
        log('[debug] settings.json:', fs.existsSync(settingsFile) ? fs.readFileSync(settingsFile, 'utf8').replace(KEY, '<KEY>').slice(0, 1200) : 'missing')
        log('[debug] windows:', app.windows().map((w) => w.url().slice(0, 120)).join(' | '))
      }
      throw e
    }
    ok('桌宠启用实时语音（点击说话/静音按钮出现）')

    // 2) 打开设置面板，填入真实 ASR/TTS 端点（阿里云或本机 mlx_audio）与密钥并保存
    await petWin.locator('.pet-avatar').click({ button: 'right' })
    await waitFor(() => petWin.locator('.pet-settings').isVisible(), { timeout: 10000, label: '打开桌宠设置面板' })
    const needsSpeechKey = ASR_PROVIDER === 'aliyun_dashscope' || TTS_PROVIDER === 'aliyun_dashscope'
    const speechBase = (prov) => (prov === 'aliyun_dashscope' ? ALIYUN_BASE : LOCAL_BASE)
    await petWin.locator('[data-pet-field="asr-provider"]').fill(ASR_PROVIDER)
    if (ASR_PROVIDER === 'aliyun_dashscope') {
      await waitFor(async () => (await petWin.locator('[data-pet-field="asr-model"]').inputValue()) === 'qwen3-asr-flash', { timeout: 5000, label: 'ASR 模型自动填充' })
    } else {
      await waitFor(async () => (await petWin.locator('[data-pet-field="asr-model"]').inputValue()) === '', { timeout: 5000, label: '切到本机 ASR 后清空占位模型' })
      await petWin.locator('[data-pet-field="asr-model"]').fill(ASR_MODEL)
    }
    await petWin.locator('[data-pet-field="asr-base-url"]').fill(speechBase(ASR_PROVIDER))
    await petWin.locator('[data-pet-field="tts-provider"]').fill(TTS_PROVIDER)
    if (TTS_PROVIDER === 'aliyun_dashscope') {
      await waitFor(async () => (await petWin.locator('[data-pet-field="tts-model"]').inputValue()) === 'qwen3-tts-flash', { timeout: 5000, label: 'TTS 模型自动填充' })
    } else {
      await waitFor(async () => (await petWin.locator('[data-pet-field="tts-model"]').inputValue()) === '', { timeout: 5000, label: '切到本机 TTS 后清空占位模型' })
      await petWin.locator('[data-pet-field="tts-model"]').fill(TTS_MODEL)
    }
    await petWin.locator('[data-pet-field="tts-voice"]').selectOption(VOICE_ID)
    await petWin.locator('[data-pet-field="tts-base-url"]').fill(speechBase(TTS_PROVIDER))
    if (needsSpeechKey) await petWin.locator('[data-pet-field="api-key"]').fill(KEY)
    await petWin.locator('[data-pet-action="save"]').click({ timeout: 15000 })
    await waitFor(() => petWin.locator('.pet-notice').isVisible(), { timeout: 20000, label: '保存成功提示' })
    const sv = readSettings().voice ?? {}
    if (
      sv.mode === 'realtime_voice' &&
      sv.asr?.provider === ASR_PROVIDER && sv.asr?.model === ASR_MODEL &&
      sv.speech?.provider === TTS_PROVIDER && sv.speech?.model === TTS_MODEL &&
      sv.speech?.voice_id === VOICE_ID
    ) {
      ok(`保存成功：settings.json voice=realtime_voice + ${ASR_PROVIDER}/${TTS_PROVIDER} 配置落盘（voice=${VOICE_ID}）`)
    } else bad(`settings.json voice 字段不符: ${JSON.stringify(sv).slice(0, 300)}`)
    if (JSON.stringify(readSettings()).includes(KEY)) bad('API key 明文出现在 settings.json')
    else ok('settings.json 不含明文密钥')
    if (fs.existsSync(keysFile) && !fs.readFileSync(keysFile, 'utf8').includes(KEY)) ok('密钥只落在 keys.json（mock keychain 加密）')
    else bad('keys.json 缺失或含明文密钥')

    // 关闭设置回到宠物图标
    await petWin.locator('.pet-settings-head .pet-icon-btn').click()
    await waitFor(() => petWin.locator('[data-pet-action="mic"]').isVisible(), { timeout: 5000, label: '回到宠物图标' })

    // 3) 点击说话 → 真实音频链路（fake 麦克风播放 input.wav）
    await petWin.evaluate(() => window.__livePush({ k: 'mic-click' }))
    await petWin.locator('[data-pet-action="mic"]').click()
    await waitFor(async () => (await petWin.locator('[data-pet-action="mic"]').getAttribute('data-mic-on')) === '1', { timeout: 8000, label: '麦克风开启' })
    await waitFor(() => petWin.locator('.pet-bubble.is-user').isVisible().catch(() => false), {
      timeout: 12000, label: '人声阶段气泡切换为 is-user（说话人=你）',
    })
    const userPhase = await petWin.evaluate(() => {
      const b = document.querySelector('.pet-bubble')
      return { cls: b?.className || '', speaker: b?.getAttribute('data-speaker') || '', role: (b?.querySelector('.pet-bubble-role')?.textContent || '').trim() }
    })
    if (userPhase.speaker === 'user' && userPhase.cls.includes('is-user') && /你|You/.test(userPhase.role)) {
      ok(`人声阶段气泡标为「${userPhase.role}」+ is-user 色调`)
    } else bad(`人声阶段气泡说话人标记不符: ${JSON.stringify(userPhase)}`)

    const logSnapshot = () => petWin.evaluate(() => window.__live.log.slice())
    const findEvt = (logArr, pred) => logArr.find(pred)
    // 页面 DOM 快照：不用 locator.textContent（元素不存在时会等 30s 默认超时，把轮询卡住）。
    const domSnapshot = () => petWin.evaluate(() => {
      const bubble = document.querySelector('.pet-bubble')
      return {
        user: (document.querySelector('.pet-bubble-user-text')?.textContent || '').trim(),
        main: (document.querySelector('.pet-bubble-main')?.textContent || '').trim(),
        status: document.querySelector('.pet-avatar')?.getAttribute('data-status') || '',
        micOn: document.querySelector('[data-pet-action="mic"]')?.getAttribute('data-mic-on') || '',
        speaker: bubble?.getAttribute('data-speaker') || '',
        bubbleClass: bubble?.className || '',
        roleLabel: (bubble?.querySelector('.pet-bubble-role')?.textContent || '').trim(),
        text: (document.querySelector('.pet-app')?.innerText || '').slice(0, 400),
      }
    })
    const PLACEHOLDER = /^(我在听…?|正在识别…?|让我想想…?|我在回答…?|连接语音中…?|正在听…?|语音出了点问题|Listening…|Transcribing…|Thinking…|Answering…|Connecting voice…|Voice hit a problem)$/

    let transcript
    try {
      transcript = await waitFor(async () => {
        const l = await logSnapshot()
        const dom = await domSnapshot()
        const fin = findEvt(l, (e) => e.k === 'ws' && e.type === 'voice.transcript.final' && e.payload && String(e.payload.text || '').trim())
        const bubble = [dom.user, dom.main].find((t) => t && !PLACEHOLDER.test(t)) || ''
        return fin || bubble ? { log: l, finText: fin?.payload?.text || '', bubbleText: bubble } : null
      }, { timeout: 25000, label: '真实 ASR 识别结果（transcript.final / 气泡）' })
    } catch (e) {
      const l = await logSnapshot().catch(() => [])
      log('[debug] 等待 ASR 超时；live log 摘要:', JSON.stringify(l.filter((x) => x.k !== 'ws-out-bin' && x.k !== 'ws-bin').map((x) => ({ t: x.t, k: x.k, type: x.type, bytes: x.bytes, labels: x.labels, msg: x.msg })).slice(0, 80)))
      log('[debug] DOM:', JSON.stringify(await domSnapshot().catch(() => ({}))))
      throw e
    }
    const finalText = String(transcript.finText || transcript.bubbleText || '').trim()
    if (finalText) ok(`真实 ASR 识别到用户语音：「${finalText}」`)
    else bad('未收到真实 ASR 识别文本')

    let reply
    try {
      reply = await waitFor(async () => {
        const l = await logSnapshot()
        const chunk = findEvt(l, (e) => e.k === 'ws' && e.type === 'voice.response.chunk' && e.payload && String(e.payload.text || '').trim())
        const dom = await domSnapshot()
        if (chunk) return { log: l, chunkText: chunk?.payload?.text || '', dom }
        return null
      }, { timeout: 30000, label: '真实 LLM 回复（response.chunk）' })
    } catch (e) {
      const l = await logSnapshot().catch(() => [])
      log('[debug] 等待 LLM 超时；事件:', l.filter((x) => x.k !== 'ws-out-bin' && x.k !== 'ws-bin').map((x) => `${x.t}:${x.k === 'ws' ? x.type : x.k}${x.type === 'voice.error' ? JSON.stringify(x.payload) : ''}`).join(' | ').slice(0, 1200))
      log('[debug] DOM:', JSON.stringify(await domSnapshot().catch(() => ({}))))
      throw e
    }
    if (reply.chunkText) ok(`真实 LLM 回复开始流式到达：「${reply.chunkText}」`)
    else bad('未收到 LLM 回复文本')

    // 等音频真正开始播放（HTMLAudioElement 'playing' 事件）
    await waitFor(async () => {
      const l = await logSnapshot()
      return findEvt(l, (e) => e.k === 'audio-playing')
    }, { timeout: 30000, label: '真实 TTS 音频开始播放（audio-playing）' })
    await waitFor(() => petWin.locator('.pet-bubble.is-agent').isVisible().catch(() => false), {
      timeout: 5000, label: 'Agent 播报阶段气泡切换为 is-agent（说话人=Agent）',
    })
    const agentPhase = await petWin.evaluate(() => {
      const b = document.querySelector('.pet-bubble')
      return { cls: b?.className || '', speaker: b?.getAttribute('data-speaker') || '', role: (b?.querySelector('.pet-bubble-role')?.textContent || '').trim() }
    })
    if (agentPhase.speaker === 'agent' && agentPhase.cls.includes('is-agent') && /Agent/.test(agentPhase.role)) {
      ok(`Agent 播报阶段气泡标为「${agentPhase.role}」+ is-agent 色调`)
    } else bad(`Agent 播报阶段气泡说话人标记不符: ${JSON.stringify(agentPhase)}`)

    // 等本轮回复结束（response.ended / turn.completed），再看最终气泡
    await waitFor(async () => {
      const l = await logSnapshot()
      return findEvt(l, (e) => e.k === 'ws' && (e.type === 'voice.response.ended' || e.type === 'voice.turn.completed'))
    }, { timeout: 15000, label: '本轮回复结束（response.ended / turn.completed）' }).catch((e) => { if (DEBUG) log('[debug] ' + e.message) })
    // 等 voice.latency（可能在 ended 之后一点到）
    await waitFor(async () => {
      const l = await logSnapshot()
      return findEvt(l, (e) => e.k === 'ws' && e.type === 'voice.latency')
    }, { timeout: 3000, label: 'voice.latency' }).catch(() => null)
    await sleep(600)

    const finalLog = await logSnapshot()
    const domEnd = await domSnapshot()
    if (DEBUG) {
      log('[debug] 全部 WS/播放事件:', finalLog.filter((e) => e.k !== 'ws-bin' && e.k !== 'ws-out-bin').map((e) => `${e.t}:${e.k === 'ws' ? e.type : e.k}${e.type === 'voice.response.chunk' ? '(' + (e.payload?.text || '') + ')' : ''}`).join(' | '))
      log('[debug] bin 帧数=', finalLog.filter((e) => e.k === 'ws-bin').length, 'out-bin 帧数=', finalLog.filter((e) => e.k === 'ws-out-bin').length, 'DOM:', JSON.stringify(domEnd))
    }
    const bubbleUser = domEnd.user
    const bubbleMain = domEnd.main
    const errStatus = domEnd.status
    if (!domEnd.speaker && !domEnd.bubbleClass.includes('is-user') && !domEnd.bubbleClass.includes('is-agent')) {
      ok('一轮结束后气泡回到中性（回放上一轮，不标说话人）')
    } else bad(`一轮结束后气泡仍标说话人: speaker=${domEnd.speaker} cls=${domEnd.bubbleClass}`)
    if (bubbleMain && !PLACEHOLDER.test(bubbleMain) && bubbleMain !== finalText) ok(`桌宠气泡显示回复：「${bubbleMain.slice(0, 80)}」`)
    else bad(`桌宠气泡未显示回复文本（bubbleMain=${JSON.stringify(bubbleMain.slice(0, 80))} status=${errStatus} micOn=${domEnd.micOn}）`)
    if (bubbleUser || (bubbleMain && bubbleMain === finalText)) ok(`桌宠气泡显示用户识别文本：「${(bubbleUser || bubbleMain).slice(0, 60)}」`)
    else bad(`桌宠气泡未显示用户识别文本（DOM: ${JSON.stringify(domEnd.text).slice(0, 200)}）`)

    const bins = finalLog.filter((e) => e.k === 'ws-bin')
    const plays = finalLog.filter((e) => e.k === 'audio-playing')
    if (bins.length > 0) ok(`收到真实 TTS 音频帧 ${bins.length} 个（首帧 ws-bin）`)
    else bad('未收到任何 TTS 音频帧（ws-bin）')
    if (plays.length > 0) ok(`真实音频已播放（audio-playing × ${plays.length}）`)
    else bad('未观察到音频实际播放（audio-playing）')
    const errEvt = findEvt(finalLog, (e) => e.k === 'ws' && e.type === 'voice.error')
    if (errEvt) bad(`语音链路报错：${JSON.stringify(errEvt.payload)}`)
    else ok('语音链路无 voice.error')

    // 4) 时延分解（相对 mic-click 的页面内相对时间）
    const tClick = findEvt(finalLog, (e) => e.k === 'mic-click')?.t ?? 0
    const t = (pred) => { const e = findEvt(finalLog, pred); return e ? e.t - tClick : null }
    const tSpeechStart = t((e) => e.k === 'ws' && e.type === 'voice.speech.started')
    const tSpeechEnd = t((e) => e.k === 'ws' && e.type === 'voice.speech.ended')
    const tTurnStart = t((e) => e.k === 'ws' && e.type === 'voice.turn.started')
    const tRespStart = t((e) => e.k === 'ws' && e.type === 'voice.response.started')
    const tFirstChunk = t((e) => e.k === 'ws' && e.type === 'voice.response.chunk')
    const tFirstBin = t((e) => e.k === 'ws-bin')
    const tFirstPlaying = t((e) => e.k === 'audio-playing')
    const tEnded = t((e) => e.k === 'ws' && e.type === 'voice.response.ended')
    const tTurnDone = t((e) => e.k === 'ws' && (e.type === 'voice.turn.completed' || e.type === 'voice.turn.failed'))
    const latencyEvts = finalLog.filter((e) => e.k === 'ws' && e.type === 'voice.latency')
    const latOf = (e) => (e && e.payload && e.payload.latency) ? e.payload.latency : null
    // 取最后一条（completed / first_audio 都会带完整 stages）
    const lat = latOf(latencyEvts[latencyEvts.length - 1]) || latOf(latencyEvts[0])
    const stage = (key) => (lat && Array.isArray(lat.stages) ? lat.stages.find((s) => s.key === key)?.duration_ms : undefined)

    log('—— 真实链路时延（ms，相对点击麦克风）——')
    log(`speech.started=${tSpeechStart} speech.ended=${tSpeechEnd} turn.started=${tTurnStart} response.started=${tRespStart}`)
    log(`first response.chunk=${tFirstChunk} first ws-bin=${tFirstBin} first audio playing=${tFirstPlaying} response.ended=${tEnded} turn.done=${tTurnDone}`)
    if (lat) {
      log(`voice.latency: server_total_ms=${lat.server_total_ms} status=${lat.status} anchor=${lat.anchor} stages=` +
        (lat.stages || []).map((s) => `${s.key}=${s.duration_ms}`).join(' '))
    } else log('voice.latency: 未收到')
    const metrics = {
      model: LLM_MODEL,
      transcript: finalText,
      reply: bubbleMain,
      speech_started_ms: tSpeechStart,
      speech_ended_ms: tSpeechEnd,
      turn_started_ms: tTurnStart,
      response_started_ms: tRespStart,
      first_chunk_ms: tFirstChunk,
      first_audio_frame_ms: tFirstBin,
      first_audio_playing_ms: tFirstPlaying,
      response_ended_ms: tEnded,
      turn_done_ms: tTurnDone,
      server_total_ms: lat?.server_total_ms ?? null,
      server_stages: lat ? Object.fromEntries((lat.stages || []).map((s) => [s.key, s.duration_ms])) : null,
      audio_frames: bins.length,
      playing_events: plays.length,
    }
    console.log('LIVE_METRICS=' + JSON.stringify(metrics))

    // 结束交互：静音并关闭
    await petWin.locator('[data-pet-action="mic"]').click()
    await sleep(300)

    if (errors.pet.length) bad(`桌宠 renderer 报错：\n    ${errors.pet.slice(0, 5).join('\n    ')}`)
    else ok('桌宠 renderer 无报错')
  } finally {
    try { if (app) await Promise.race([app.close(), sleep(4000)]) } catch { /* 已退出 */ }
    try {
      if ((process.env.VOICE_LIVE_KEEP || '').trim() === '1') log(`VOICE_LIVE_KEEP=1，保留临时目录: ${TMP_ROOT}`)
      else fs.rmSync(TMP_ROOT, { recursive: true, force: true })
    } catch { /* 尽力 */ }
  }
})()

run.catch((e) => {
  console.error('[e2e-pet-live] 失败:', e)
  failCount++
}).finally(() => {
  console.log(`[e2e-pet-live] 通过 ${pass} 项，失败 ${failCount} 项`)
  if (failCount > 0 || (process.env.VOICE_LIVE_TEST === '1' && KEY && pass === 0)) process.exitCode = 1
})
