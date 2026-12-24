#!/usr/bin/env node
// 话筒（Composer 语音输入）**边说边出字**的端到端验收（2026-12 用户报障）。
//
// 报障：「点击话筒进行 ASR 识别的时候，对话窗口还是没有流式输出。而是关闭话筒按钮的时候
// 才进行识别渲染」。要求：打开话筒就边说话边把识别文本显示在输入框区域（但**不发送**）。
//
// 本脚本判的是**真渲染 + 真麦克风采集**（Chromium 假音频设备），STT 端点用假 transport：
//   ① 点话筒 → 录音中（.mic-btn.recording），**还没停止**就已经出现回显条并有识别文本；
//   ② 回显文本会随说话推进而变化（≥2 次不同的增量），不是等停止才来一发；
//   ③ 录音中草稿框（textarea.input）是空的 —— 增量只回显，不写草稿、不发送；
//   ④ 停止话筒 → 整段转写落进草稿（原有行为），回显条消失；
//   ⑤ 全程没有任何消息发出去（无 ask_batch / 无新轮次）。
//
// 用法：cd desktop/app && node e2e/verify_composer_mic_stream.mjs
// 退出码：全通过 0；断言失败 1；前置不满足 2。
import { spawn } from 'node:child_process'
import fs from 'node:fs'
import path from 'node:path'
import { fileURLToPath } from 'node:url'
import { chromium } from 'playwright'
import { freePort, waitProbePage } from './_serve.mjs'

const __dirname = path.dirname(fileURLToPath(import.meta.url))
const APP = path.resolve(__dirname, '..')
const PORT = await freePort()
const PROBE_DIR = path.join(__dirname, `_micstream_run_${process.pid}`)
const PROBE_MARKER = '<title>composer mic stream probe</title>'
const PROBE_URL = `http://localhost:${PORT}/e2e/${path.basename(PROBE_DIR)}/index.html`
const WS = '/mock/mic-stream'

fs.mkdirSync(PROBE_DIR, { recursive: true })
fs.writeFileSync(path.join(PROBE_DIR, 'index.html'),
  '<!doctype html><html lang="zh" data-theme="ink"><head><meta charset="utf-8">'
  + `<title>composer mic stream probe</title></head>`
  + '<body><div id="root" style="height:100vh"></div>'
  + '<script type="module" src="./main.tsx"></script></body></html>')

fs.writeFileSync(path.join(PROBE_DIR, 'main.tsx'), `
import '../../src/index.css'

// 假 STT：每次调用回一句不同的文本（计数），用来判「录音中有多发出字」。
// 延迟 40ms 模拟真实端点，避免增量请求与停止撞在同一帧。
let sttCalls = 0
const sent: Array<Record<string, unknown>> = []
const feeds: Array<(line: string) => void> = []
const stub: Record<string, unknown> = {
  startBridge: async () => ({ ok: true }),
  command: async (cmd: unknown) => {
    const c = cmd as Record<string, unknown>
    sent.push(c)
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
  sttTranscribe: async (p: { audio: ArrayBuffer; mimeType: string }) => {
    sttCalls++
    const n = sttCalls
    await new Promise((r) => setTimeout(r, 40))
    return { ok: true, text: '流式识别第' + n + '句', mime: p?.mimeType ?? '' }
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
w.__probe = {
  store: useAppStore,
  // 话筒只有在设置里配好 STT 才显示（本机 mlx_audio：无密钥）
  setStt: () => useAppStore.setState((s) => ({
    settings: {
      ...s.settings,
      stt: { enabled: true, base_url: 'http://127.0.0.1:8000', model: 'e2e-asr', vendor: 'mlx_audio' },
    },
  })),
  newSession: () => useAppStore.getState().newSession(),
  draft: () => (document.querySelector('textarea.input') as HTMLTextAreaElement | null)?.value ?? '',
  echoText: () => (document.querySelector('.voice-echo .voice-echo-text')?.textContent ?? '').trim(),
  echoLive: () => !!document.querySelector('.voice-echo.live'),
  recording: () => !!document.querySelector('.mic-btn.recording'),
  sttCalls: () => sttCalls,
  sentTypes: () => sent.map((c) => c.type),
  turns: () => useAppStore.getState().turns.length,
}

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
const sleep = (ms) => new Promise((r) => setTimeout(r, ms))

try {
  await waitProbePage(PROBE_URL, { marker: PROBE_MARKER, probe: 'e2e:mic-stream', child: server })
  const browser = await chromium.launch({
    headless: true,
    channel: 'chrome',
    // 假麦克风：Chromium 会持续输出一段音频，getUserMedia / MediaRecorder / AudioContext 全都能跑
    args: ['--use-fake-device-for-media-stream', '--use-fake-ui-for-media-stream', '--autoplay-policy=no-user-gesture-required'],
  })
  const page = await browser.newPage({ viewport: { width: 1100, height: 800 } })
  page.setDefaultTimeout(8000)
  const errs = []
  page.on('pageerror', (e) => errs.push('pageerror: ' + e.message))
  await page.goto(PROBE_URL, { waitUntil: 'domcontentloaded' })
  await page.waitForFunction(() => !!window.__probe, null, { timeout: 30000 })

  console.log('\nT1 配好 STT → 话筒出现')
  await page.evaluate(() => window.__probe.setStt())
  await page.waitForSelector('.mic-btn', { timeout: 8000 })
  check('话筒按钮可见', await page.locator('.mic-btn').isVisible())

  console.log('\nT2 点话筒开始录音：还没停止就已经有识别文本（回显）')
  await page.locator('.mic-btn').click()
  await page.waitForFunction(() => window.__probe.recording(), null, { timeout: 8000 })
  check('进入录音态（.mic-btn.recording）', await page.evaluate(() => window.__probe.recording()))
  await page.waitForFunction(() => window.__probe.echoText().length > 0, null, { timeout: 8000 }).catch(() => null)
  const firstText = await page.evaluate(() => window.__probe.echoText())
  check('录音中就有回显文本', firstText.length > 0, JSON.stringify(firstText))
  check('回显条是 live（呼吸点）', await page.evaluate(() => window.__probe.echoLive()))

  console.log('\nT3 增量是「流式」的：录音期间文本会更新（≥2 发不同文本）')
  const changed = await page.waitForFunction(
    (prev) => {
      const t = window.__probe.echoText()
      return t.length > 0 && t !== prev
    },
    firstText,
    { timeout: 10000 },
  ).then(() => true).catch(() => false)
  check('录音中回显文本发生变化（≥2 次增量）', changed, JSON.stringify(await page.evaluate(() => window.__probe.echoText())))
  const callsWhileRecording = await page.evaluate(() => window.__probe.sttCalls())
  check('录音中已经发出 ≥2 次 STT 请求', callsWhileRecording >= 2, String(callsWhileRecording))
  check('仍然在录音（没被停止）', await page.evaluate(() => window.__probe.recording()))

  console.log('\nT4 增量只回显：不写草稿、不发送')
  check('草稿框仍是空的', (await page.evaluate(() => window.__probe.draft())) === '',
    JSON.stringify(await page.evaluate(() => window.__probe.draft())))
  const sentTypes = await page.evaluate(() => window.__probe.sentTypes())
  check('没有发出任何消息命令', !sentTypes.includes('ask_batch'), JSON.stringify(sentTypes))
  check('会话没有多出轮次', (await page.evaluate(() => window.__probe.turns())) === 0)

  console.log('\nT5 停止话筒 → 整段转写落进草稿（原有行为），回显条收起')
  await page.locator('.mic-btn').click()
  await page.waitForFunction(() => window.__probe.draft().length > 0, null, { timeout: 10000 }).catch(() => null)
  const draft = await page.evaluate(() => window.__probe.draft())
  check('停止后文本进了草稿', draft.includes('流式识别第'), JSON.stringify(draft))
  await page.waitForFunction(() => !window.__probe.echoText(), null, { timeout: 5000 }).catch(() => null)
  check('回显条已消失', (await page.evaluate(() => window.__probe.echoText())) === '',
    JSON.stringify(await page.evaluate(() => window.__probe.echoText())))
  check('停止后不再录音', !(await page.evaluate(() => window.__probe.recording())))
  const sentAfter = await page.evaluate(() => window.__probe.sentTypes())
  check('停止后也没有自动发送', !sentAfter.includes('ask_batch'), JSON.stringify(sentAfter))
  check('没有未捕获的页面错误', errs.length === 0, errs.join(' | '))

  await browser.close()
} catch (e) {
  fails.push('运行异常: ' + (e instanceof Error ? e.message : String(e)))
  console.log('  ❌ 运行异常 —— ' + (e instanceof Error ? e.stack : String(e)))
}

console.log(`\n[e2e-mic-stream] ${fails.length === 0 ? '全部通过' : `失败 ${fails.length} 项`}`)
// vite 子进程的管道句柄会让事件循环不退出（打印完了还挂着）——显式收尾。
cleanup()
process.exit(fails.length > 0 ? 1 : 0)
