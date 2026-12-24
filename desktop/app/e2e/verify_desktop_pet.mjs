#!/usr/bin/env node
// 桌宠悬浮窗 + 实时语音（点击说话/静音）+ ASR/TTS/音色设置 的真 Electron E2E。
//
// 覆盖：
//   ① 启动后出现独立桌宠窗口（?pet=1，无边框透明置顶，紧凑宠物图标尺寸）
//   ③ 桌宠里点「启用实时语音」→ settings.json voice.mode=realtime_voice，
//      出现「点击说话 / 静音」按钮（不是按住说话）
//   ④ 点击宠物图标 / 静音按钮切换麦克风；宠物图标可拖动移动窗口
//   ⑤ 右键打开设置面板（主界面不是设置版面），可改 ASR/TTS/音色/端点/密钥；
//      保存后 settings.json 落盘正确字段，密钥只在 keys.json（不进 settings.json）
//   ⑥ 隐藏按钮 + 主窗口状态栏「桌宠」按钮可隐藏/恢复悬浮窗；隐藏时停麦
//   ⑦ 桌宠界面无未翻译 i18n key / renderer 无相关报错
//   ⑧ 主窗口关闭后桌宠仍能收发命令（bridge stdout 不再被 mainWindow=null 丢弃）
//
// 隔离：HOME / HAI_DATA_DIR 指向独立临时目录；退出清理。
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
const TMP_ROOT = fs.mkdtempSync(path.join(os.tmpdir(), 'go-code-e2e-pet-'))
const DATA = path.join(TMP_ROOT, 'data')
const WS = path.join(TMP_ROOT, 'ws')
const GOMODCACHE = execSync('go env GOMODCACHE').toString().trim()
const SECRET = 'sk-e2e-pet-secret-xyz'
const sleep = (ms) => new Promise((r) => setTimeout(r, ms))

let pass = 0
let failCount = 0
const log = (...a) => console.log('[e2e-pet]', ...a)
function ok(label) { pass++; console.log(`  ✅ ${label}`) }
function bad(msg) { failCount++; console.error(`  ❌ ${msg}`); process.exitCode = 1 }

async function waitFor(fn, { timeout = 30000, interval = 250, label = '条件' } = {}) {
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
  const r = spawnSync('go', ['build', '-o', 'desktop/app/dist/hai-bridge', './desktop/bridge'], {
    cwd: REPO, encoding: 'utf8',
  })
  if (r.status !== 0) throw new Error(`go build bridge 失败:\n${r.stderr}`)
}

const settingsFile = () => path.join(DATA, '.go-code', 'settings.json')
const keysFile = () => path.join(DATA, '.go-code', 'keys.json')
const readSettings = () => JSON.parse(fs.readFileSync(settingsFile(), 'utf8'))

const run = (async () => {
  ensureBuild()
  fs.mkdirSync(DATA, { recursive: true })
  fs.mkdirSync(WS, { recursive: true })

  log(`启动 Electron（HAI_DATA_DIR=${DATA}）…`)
  const app = await _electron.launch({
    executablePath: ELECTRON,
    // --use-mock-keychain：E2E 的 HOME 是临时目录，真实 macOS 钥匙串会对
    // safeStorage.encryptString 弹系统授权框，阻塞主进程（点击/保存永久挂起）。
    args: ['.', '--use-mock-keychain'],
    cwd: APP,
    env: { ...process.env, HOME: DATA, HAI_DATA_DIR: DATA, GOMODCACHE },
  })
  let mainWin = null
  let petWin = null
  const errors = { main: [], pet: [] }
  try {
    await waitFor(() => app.windows().length >= 2, { timeout: 30000, label: '主窗口 + 桌宠窗口' })
    for (const w of app.windows()) {
      if (w.url().includes('pet=1')) petWin = w
      else mainWin = w
    }
    if (!petWin || !mainWin) throw new Error(`窗口识别失败：${app.windows().map((w) => w.url()).join(', ')}`)
    ok('启动后出现主窗口与独立桌宠窗口（?pet=1）')

    mainWin.on('console', (m) => { if (m.type() === 'error') errors.main.push(m.text()) })
    mainWin.on('pageerror', (e) => errors.main.push(String(e)))
    petWin.on('console', (m) => { if (m.type() === 'error') errors.pet.push(m.text()) })
    petWin.on('pageerror', (e) => errors.pet.push(String(e)))

    const petWindowInfo = () => app.evaluate(({ BrowserWindow }) => {
      const w = BrowserWindow.getAllWindows().find((x) => x.webContents.getURL().includes('pet=1'))
      if (!w) return null
      return { bounds: w.getBounds(), alwaysOnTop: w.isAlwaysOnTop(), movable: w.isMovable() }
    })

    const info0 = await petWindowInfo()
    if (!info0) bad('未找到桌宠窗口')
    else {
      const b = info0.bounds
      if (b.width > 220 || b.height > 220) bad(`桌宠紧凑窗口过大（${b.width}×${b.height}），应是悬浮宠物图标`)
      else ok(`桌宠窗口紧凑悬浮：${b.width}×${b.height}`)
      if (!info0.alwaysOnTop) bad('桌宠窗口不是置顶')
      else ok('桌宠窗口置顶（alwaysOnTop）')
      if (!info0.movable) bad('桌宠窗口不可移动')
      else ok('桌宠窗口可移动')
    }

    await mainWin.waitForLoadState('domcontentloaded')
    await mainWin.evaluate(([ws]) => {
      localStorage.setItem('go-code.projects', JSON.stringify({ paths: [ws], active: ws }))
    }, [WS])
    await mainWin.reload()
    await waitFor(() => mainWin.locator('.nav-item:has-text("设置")').isVisible(), {
      timeout: 30000, label: '主界面挂载',
    })
    ok('主界面挂载')

    await petWin.waitForLoadState('domcontentloaded')
    await waitFor(() => petWin.locator('.pet-app').isVisible(), { timeout: 15000, label: '桌宠 UI' })
    await waitFor(() => petWin.locator('.pet-avatar').isVisible(), { timeout: 10000, label: '宠物图标' })
    if (await petWin.locator('.pet-settings').isVisible().catch(() => false)) bad('桌宠主界面不应默认显示设置面板')
    else ok('桌宠主界面只显示悬浮宠物图标（不是设置版面）')

    // 实时语音智能体是全局的：不新建任何项目会话，桌宠也应直接出现「启用实时语音」。
    await waitFor(() => petWin.locator('[data-pet-action="enable-realtime"]').isVisible(), {
      timeout: 30000, label: '无项目会话时桌宠也可启用实时语音（全局智能体）',
    })
    ok('桌宠不依赖项目会话/workspace（全局实时语音智能体）')

    // ③ 启用实时语音
    await petWin.locator('[data-pet-action="enable-realtime"]').click()
    await waitFor(() => petWin.locator('[data-pet-action="mic"]').isVisible(), { timeout: 20000, label: '点击说话按钮' })
    const s1 = await waitFor(() => {
      if (!fs.existsSync(settingsFile())) return false
      const s = readSettings()
      return s?.voice?.mode === 'realtime_voice' ? s : false
    }, { timeout: 10000, label: 'settings.json voice.mode=realtime_voice' })
    if (s1.voice.barge_in !== true) bad(`voice.barge_in 应为 true，实际 ${s1.voice.barge_in}`)
    else ok('启用实时语音：settings.json mode=realtime_voice / barge_in=true（全双工）')

    const micBtn = petWin.locator('[data-pet-action="mic"]')
    const micText = ((await micBtn.textContent()) ?? '').trim()
    if (micText !== '点击说话') bad(`麦克风按钮默认文案应为「点击说话」，实际 ${JSON.stringify(micText)}`)
    else ok('麦克风按钮默认「点击说话」（无需按住）')
    const petText = (await petWin.locator('.pet-app').textContent()) ?? ''
    if (petText.includes('按住')) bad('桌宠界面仍出现「按住」说话文案')
    else ok('桌宠界面没有按住说话')

    // 点击说话 → 静音（stub getUserMedia 成未决 Promise，避免 E2E 依赖真实麦克风设备）
    await petWin.evaluate(() => {
      if (navigator.mediaDevices) {
        navigator.mediaDevices.getUserMedia = () => new Promise(() => {})
      }
    })
    await micBtn.click()
    await waitFor(async () => (await micBtn.getAttribute('data-mic-on')) === '1', {
      timeout: 5000, label: '点击说话后进入麦克风开启状态',
    })
    if (((await micBtn.textContent()) ?? '').trim() !== '静音') bad('麦克风开启后按钮应变成「静音」')
    else ok('点击说话 → 麦克风开启，按钮变为「静音」')
    await micBtn.click()
    await waitFor(async () => (await micBtn.getAttribute('data-mic-on')) === '0', {
      timeout: 5000, label: '点击静音后关闭麦克风',
    })
    if (((await micBtn.textContent()) ?? '').trim() !== '点击说话') bad('静音后按钮应回到「点击说话」')
    else ok('点击静音 → 关闭麦克风，按钮回到「点击说话」')

    // ④ 拖动宠物图标移动悬浮窗
    const beforeDrag = (await petWindowInfo()).bounds
    const box = await petWin.locator('.pet-avatar').boundingBox()
    if (!box) bad('无法获取宠物图标位置')
    else {
      await petWin.mouse.move(box.x + box.width / 2, box.y + box.height / 2)
      await petWin.mouse.down()
      // steps: 1：Playwright 的鼠标坐标是页面坐标，而拖拽用 screenX 算位移；窗口跟随移动后
      // 多步合成会在「同一页面坐标 → 新 screenX」之间形成反馈放大（每步都再加一次位移），
      // 结果取决于 rAF 合并了多少步 → 偶发把窗口甩到别的角落。一步移动 = 精确 (-70,-50)。
      await petWin.mouse.move(box.x + box.width / 2 - 70, box.y + box.height / 2 - 50, { steps: 1 })
      await petWin.mouse.up()
      await sleep(300)
      const afterDrag = (await petWindowInfo()).bounds
      if (afterDrag.x === beforeDrag.x && afterDrag.y === beforeDrag.y) {
        bad(`拖动宠物图标后窗口位置未变化（${beforeDrag.x},${beforeDrag.y}）`)
      } else {
        ok(`拖动宠物图标移动悬浮窗：(${beforeDrag.x},${beforeDrag.y}) → (${afterDrag.x},${afterDrag.y})`)
      }
    }

    // 拖动结束应持久化「右下角锚点」（right/bottom），而不是当前展开窗口的左上角。
    const boundsFile = path.join(DATA, '.go-code', 'pet-window.json')
    if (!fs.existsSync(boundsFile)) bad('拖动后未写入 pet-window.json')
    else {
      const saved = JSON.parse(fs.readFileSync(boundsFile, 'utf8'))
      if (!Number.isFinite(saved.right) || !Number.isFinite(saved.bottom) || saved.x !== undefined || saved.y !== undefined) {
        bad(`pet-window.json 应存 right/bottom 锚点，实际 ${JSON.stringify(saved)}`)
      } else ok('桌宠位置持久化为右下角锚点（right/bottom）')
    }
    const compactBefore = (await petWindowInfo()).bounds
    const compactRight = compactBefore.x + compactBefore.width
    const compactBottom = compactBefore.y + compactBefore.height

    // ⑤ 右键打开设置面板
    await petWin.locator('.pet-avatar').click({ button: 'right' })
    await waitFor(() => petWin.locator('.pet-settings').isVisible(), { timeout: 10000, label: '右键打开桌宠设置面板' })
    ok('右键宠物图标打开设置面板')
    await waitFor(async () => {
      const b = (await petWindowInfo()).bounds
      return b.width >= 360 && b.height >= 560
    }, { timeout: 5000, label: '设置面板展开窗口' })
    const expanded = (await petWindowInfo()).bounds
    if (Math.abs((expanded.x + expanded.width) - compactRight) > 2 || Math.abs((expanded.y + expanded.height) - compactBottom) > 2) {
      bad(`展开设置时右下角锚点漂移：compact(${compactRight},${compactBottom}) expanded(${expanded.x + expanded.width},${expanded.y + expanded.height})`)
    } else ok('展开设置面板以右下角为锚点（宠物图标位置不跳）')
    await petWin.locator('[data-pet-field="asr-provider"]').fill('aliyun_dashscope')
    await waitFor(async () => (await petWin.locator('[data-pet-field="asr-model"]').inputValue()) === 'qwen3-asr-flash', {
      timeout: 5000, label: 'ASR 模型自动填充',
    })
    await petWin.locator('[data-pet-field="asr-base-url"]').fill('https://dashscope.aliyuncs.com')
    await petWin.locator('[data-pet-field="asr-workspace-id"]').fill('ws_asr_e2e')
    // 音色下拉：mlx_audio 预设 9 个 Qwen3-TTS 音色；切换供应商时落到默认音色 Vivian
    await petWin.locator('[data-pet-field="tts-provider"]').fill('mlx_audio')
    await waitFor(async () => (await petWin.locator('[data-pet-field="tts-voice"]').inputValue()) === 'Vivian', {
      timeout: 5000, label: 'mlx_audio 默认音色 Vivian',
    })
    const mlxVoices = await petWin.locator('[data-pet-field="tts-voice"] option').evaluateAll((els) => els.map((e) => e.value))
    if (mlxVoices.length === 9 && mlxVoices.includes('Vivian') && mlxVoices.includes('Serena') && mlxVoices.includes('Uncle_Fu')) {
      ok('音色下拉：mlx_audio 9 个预设音色（默认 Vivian）')
    } else bad(`音色下拉 mlx_audio 选项异常: ${JSON.stringify(mlxVoices)}`)
    await petWin.locator('[data-pet-field="tts-provider"]').fill('aliyun_dashscope')
    await waitFor(async () => (await petWin.locator('[data-pet-field="tts-model"]').inputValue()) === 'qwen3-tts-flash', {
      timeout: 5000, label: 'TTS 模型自动填充',
    })
    await waitFor(async () => (await petWin.locator('[data-pet-field="tts-voice"]').inputValue()) === 'Cherry', {
      timeout: 5000, label: '切到 aliyun 后音色回到默认 Cherry',
    })
    await petWin.locator('[data-pet-field="tts-voice"]').selectOption('Ethan')
    await petWin.locator('[data-pet-field="tts-base-url"]').fill('https://dashscope-intl.aliyuncs.com')
    await petWin.locator('[data-pet-field="tts-workspace-id"]').fill('ws_tts_e2e')
    await petWin.locator('[data-pet-field="api-key"]').fill(SECRET)
    ok('桌宠设置面板可编辑 ASR/TTS/音色/端点/密钥')

    await petWin.locator('[data-pet-action="save"]').click({ timeout: 15000 })
    await waitFor(() => petWin.locator('.pet-notice').isVisible(), { timeout: 18000, label: '保存成功提示' })
    const s2 = readSettings()
    const v2 = s2.voice ?? {}
    const checks = [
      ['speech.provider', v2.speech?.provider, 'aliyun_dashscope'],
      ['speech.model', v2.speech?.model, 'qwen3-tts-flash'],
      ['speech.voice_id', v2.speech?.voice_id, 'Ethan'],
      ['speech.base_url', v2.speech?.base_url, 'https://dashscope-intl.aliyuncs.com'],
      ['speech.workspace_id', v2.speech?.workspace_id, 'ws_tts_e2e'],
      ['asr.provider', v2.asr?.provider, 'aliyun_dashscope'],
      ['asr.model', v2.asr?.model, 'qwen3-asr-flash'],
      ['asr.base_url', v2.asr?.base_url, 'https://dashscope.aliyuncs.com'],
      ['asr.workspace_id', v2.asr?.workspace_id, 'ws_asr_e2e'],
      ['mode', v2.mode, 'realtime_voice'],
    ]
    for (const [label, got, want] of checks) {
      if (got !== want) bad(`settings.json ${label} = ${JSON.stringify(got)}，期望 ${JSON.stringify(want)}`)
      else ok(`settings.json ${label} = ${want}`)
    }
    const settingsRaw = fs.readFileSync(settingsFile(), 'utf8')
    if (settingsRaw.includes(SECRET)) bad('API key 被写进了 settings.json')
    else ok('API key 未写入 settings.json')
    if (!fs.existsSync(keysFile())) bad('keys.json 不存在（密钥未持久化）')
    else {
      const keys = JSON.parse(fs.readFileSync(keysFile(), 'utf8'))
      if (!keys.voice_speech) bad('keys.json 缺少 voice_speech 槽')
      else ok('密钥已写入 keys.json 的 voice_speech 槽')
      if (fs.readFileSync(keysFile(), 'utf8').includes(SECRET)) {
        bad('keys.json 里出现明文密钥（safeStorage 未生效）')
      } else ok('keys.json 不含明文密钥')
    }
    if ((await petWin.locator('[data-pet-field="api-key"]').inputValue()) !== '') bad('保存后 API key 输入框未清空')
    else ok('保存后 API key 输入框已清空')

    // 关闭设置面板 → 回到宠物图标
    await petWin.locator('.pet-settings-head .pet-icon-btn').click()
    await waitFor(() => petWin.locator('.pet-avatar').isVisible(), { timeout: 10000, label: '关闭设置后回到宠物图标' })
    ok('关闭设置面板后回到悬浮宠物图标')
    await waitFor(async () => {
      const b = (await petWindowInfo()).bounds
      return b.width === compactBefore.width && b.height === compactBefore.height
    }, { timeout: 5000, label: '收起后恢复紧凑尺寸' })
    const compactAfter = (await petWindowInfo()).bounds
    if (Math.abs(compactAfter.x - compactBefore.x) > 2 || Math.abs(compactAfter.y - compactBefore.y) > 2) {
      bad(`展开/收起后宠物图标位置漂移：(${compactBefore.x},${compactBefore.y}) → (${compactAfter.x},${compactAfter.y})`)
    } else ok('设置面板展开/收起后宠物图标位置不变')

    // 无未翻译 i18n key
    const leafTexts = await petWin.locator('.pet-app *').evaluateAll((els) =>
      els.filter((e) => e.children.length === 0).map((e) => (e.textContent || '').trim()),
    )
    const keyRe = /^(?:pet|settings|voice|status|speech)\.[a-zA-Z][\w.]*$/
    const untranslated = [...new Set(leafTexts.filter((x) => keyRe.test(x)))]
    if (untranslated.length) bad(`桌宠出现未翻译 i18n key：${untranslated.join(', ')}`)
    else ok('桌宠界面无未翻译 i18n key')

    // ⑥ 隐藏 / 状态栏恢复（隐藏时停麦克风）
    const petVisible = () => app.evaluate(({ BrowserWindow }) => {
      const w = BrowserWindow.getAllWindows().find((x) => x.webContents.getURL().includes('pet=1'))
      return w ? w.isVisible() : false
    })
    await micBtn.click()
    await waitFor(async () => (await micBtn.getAttribute('data-mic-on')) === '1', {
      timeout: 5000, label: '隐藏前重新开启麦克风',
    })
    await petWin.locator('.pet-avatar').click({ button: 'right' })
    await waitFor(() => petWin.locator('[data-pet-action="hide"]').isVisible(), { timeout: 5000, label: '再次打开设置' })
    await petWin.locator('[data-pet-action="hide"]').click()
    await waitFor(async () => !(await petVisible()), { timeout: 5000, label: '桌宠隐藏' })
    ok('桌宠隐藏按钮生效')
    await waitFor(async () => await petWin.locator('.pet-app').evaluate((el) => !el.classList.contains('is-mic-on')), {
      timeout: 5000, label: '隐藏后自动停麦',
    })
    ok('桌宠隐藏后自动静音（不留下热麦克风）')
    await mainWin.locator('.status-pet').click()
    await waitFor(async () => await petVisible(), { timeout: 5000, label: '状态栏按钮恢复桌宠' })
    ok('主窗口状态栏「桌宠」按钮可恢复悬浮窗')
    if (await petWin.locator('.pet-settings').isVisible().catch(() => false)) {
      await petWin.locator('.pet-settings-head .pet-icon-btn').click()
      await waitFor(() => petWin.locator('.pet-avatar').isVisible(), { timeout: 5000, label: '恢复后关闭设置回到宠物图标' })
    }

    // ⑧ 关闭主窗口后桌宠仍可收发命令（bridge stdout 路由不依赖 mainWindow）。
    await app.evaluate(({ BrowserWindow }) => {
      const w = BrowserWindow.getAllWindows().find((x) => !x.webContents.getURL().includes('pet=1'))
      if (w) w.close()
    })
    await waitFor(async () => app.windows().length === 1, { timeout: 8000, label: '主窗口关闭、仅剩桌宠' })
    await petWin.locator('.pet-avatar').click({ button: 'right' })
    await waitFor(() => petWin.locator('.pet-settings').isVisible(), { timeout: 5000, label: '主窗关闭后打开设置' })
    await petWin.locator('.pet-settings-head .pet-icon-btn').click()
    await waitFor(() => petWin.locator('[data-pet-action="mic"]').isVisible(), { timeout: 5000, label: '主窗关闭后回到麦克风按钮' })
    await petWin.locator('[data-pet-action="mic"]').click()
    await waitFor(async () => (await petWin.locator('[data-pet-action="mic"]').getAttribute('data-mic-on')) === '1', {
      timeout: 12000, label: '主窗关闭后桌宠语音命令仍能完成',
    })
    ok('关闭主窗口后桌宠仍能收发 voice 命令（不再 15s 超时）')
    await petWin.locator('[data-pet-action="mic"]').click()
    await waitFor(async () => (await petWin.locator('[data-pet-action="mic"]').getAttribute('data-mic-on')) === '0', {
      timeout: 5000, label: '主窗关闭后静音',
    })

    const relevant = errors.pet.filter((e) => !/DevTools|Autofill/i.test(e))
    if (relevant.length) bad(`桌宠 renderer 报错：\n    ${relevant.slice(0, 5).join('\n    ')}`)
    else ok('桌宠 renderer 无报错')
    const relevantMain = errors.main.filter((e) => /pet|voice|speech/i.test(e))
    if (relevantMain.length) bad(`主窗口相关报错：\n    ${relevantMain.slice(0, 5).join('\n    ')}`)
    else ok('主窗口无桌宠/语音相关报错')
  } finally {
    // app.close() 在窗口被关闭/进程挂起时可能无限等待；E2E 收尾必须有界。
    try { await Promise.race([app.close(), sleep(4000)]) } catch { /* 已退出 */ }
  }
})()

run.catch((e) => {
  console.error('[e2e-pet] 失败:', e)
  process.exitCode = 1
}).finally(() => {
  try { fs.rmSync(TMP_ROOT, { recursive: true, force: true }) } catch { /* 尽力 */ }
  console.log(`[e2e-pet] 通过 ${pass} 项，失败 ${failCount} 项`)
})
