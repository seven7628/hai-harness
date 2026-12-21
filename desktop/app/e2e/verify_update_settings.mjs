#!/usr/bin/env node
// 设置 → 软件更新 验收（2026-12-16）：真 SettingsModal + 真 store + 假宿主。
//
// 锁住的行为（都是「做错了用户会看见但测试不一定红」的点）：
//   ① 设置导航里真有「软件更新」入口，打开就显示当前版本（updateVersion），不是「—」；
//   ② 检查更新只显示目标版本 + 说明（不自动下载）：发现新版后 download 还没被调用；
//   ③ 「更新到 vX」才下载；下载中是**真**进度（progressbar aria-valuenow=50 / 条宽 50%），
//      字节能自己拼对；校验阶段不编百分比（换文案）；
//   ④ 下载完是 ready（不是自动重启）：必须再点「重启并安装」才会调 updateInstall；
//      「在 Finder 中显示」把 zip 路径交给 showItemInFolder；
//   ⑤ 安装中按阶段出文案（解压 → 重启并安装）；
//   ⑥ 失败都有 role=alert + 原因 + 稳定错误码 + 可执行的下一步（重试/重新检查/发布页）；
//   ⑦ 不能自动安装（开发构建）时不出下载按钮，给原因 + 打开发布页；
//   ⑧ 已是最新时给出最近发布版本 + 重新检查；
//   ⑨ 主按钮是实心强调色（.btn.primary 非透明底）、焦点/ARIA 到位。
//
// 用法：cd desktop/app && npm run e2e:update-settings
// 退出码：0 通过 / 1 断言失败 / 2 前置不满足。
import { chromium } from 'playwright'
import { spawn } from 'child_process'
import path from 'path'
import { fileURLToPath } from 'url'
import fs from 'fs'
import { freePort, waitProbePage } from './_serve.mjs'

const __dirname = path.dirname(fileURLToPath(import.meta.url))
const APP = path.resolve(__dirname, '..')
const PORT = Number(process.env.PORT) || (await freePort())
const PROBE_MARKER = '<title>update settings probe</title>'
const PROBE_DIR = path.join(__dirname, '_updateprobe_run')
const PROBE_URL = `http://localhost:${PORT}/e2e/_updateprobe_run/index.html`

fs.mkdirSync(PROBE_DIR, { recursive: true })
fs.writeFileSync(
  path.join(PROBE_DIR, 'index.html'),
  '<!doctype html><html lang="zh" data-theme="ink" data-skin="runtime"><head><meta charset="utf-8">'
    + '<title>update settings probe</title></head>'
    + '<body><div id="root"></div><script type="module" src="./main.tsx"></script></body></html>',
)
fs.writeFileSync(
  path.join(PROBE_DIR, 'main.tsx'),
  `import '../../src/index.css'

// —— 假宿主（fake window.desktop）——：L0 一次性交接，必须在动态 import 之前摆好。
type CheckMode = 'uptodate' | 'available' | 'dev' | 'error' | 'behind'
const cfg: { mode: CheckMode; failDownload: boolean; failInstall: boolean; holdDownload: boolean; holdInstall: boolean } = {
  mode: 'uptodate', failDownload: false, failInstall: false, holdDownload: false, holdInstall: false,
}
const calls: string[] = []
const revealed: string[] = []
let progressCb: ((p: unknown) => void) | null = null
let dlResolve: ((r: unknown) => void) | null = null
let installResolve: ((r: unknown) => void) | null = null

const RELEASE_UPTODATE = {
  version: '0.5.1', tag: 'v0.5.1', name: 'v0.5.1', notes: '',
  publishedAt: '2026-12-14T01:00:00Z', htmlUrl: 'https://github.com/seven7628/hai-harness/releases/tag/v0.5.1',
}
const RELEASE_BEHIND = {
  version: '0.2.0', tag: 'v0.2.0', name: 'v0.2.0', notes: '',
  publishedAt: '2026-11-15T13:52:29Z', htmlUrl: 'https://github.com/seven7628/hai-harness/releases/tag/v0.2.0',
}
const RELEASE_NEW = {
  version: '0.6.0', tag: 'v0.6.0', name: 'v0.6.0',
  notes: '### 新功能\\n- 图像输出：文生图 / 图生图\\n- 软件更新：检查更新并一键升级',
  publishedAt: '2026-12-20T02:00:00Z', htmlUrl: 'https://github.com/seven7628/hai-harness/releases/tag/v0.6.0',
}
const ASSET = {
  name: 'HAI-0.6.0-arm64.zip', size: 104857600, url: 'https://example.invalid/HAI-0.6.0-arm64.zip', sha256: 'a'.repeat(64),
}

const stub: Record<string, unknown> = {
  updateVersion: async () => '0.5.1',
  updateCheck: async () => {
    calls.push('check')
    if (cfg.mode === 'error') return { ok: false, code: 'network', error: '无法连接更新服务器：fetch failed', current: '0.5.1' }
    if (cfg.mode === 'available') {
      return { ok: true, current: '0.5.1', latest: '0.6.0', hasUpdate: true, canInstall: true, release: RELEASE_NEW, asset: ASSET }
    }
    if (cfg.mode === 'dev') {
      return {
        ok: true, current: '0.5.1', latest: '0.6.0', hasUpdate: true, canInstall: false,
        installBlock: 'dev_build', installBlockDetail: '当前是开发构建（v0.5.1），不能自动替换应用', release: RELEASE_NEW,
      }
    }
    if (cfg.mode === 'behind') {
      return { ok: true, current: '0.5.1', latest: '0.2.0', hasUpdate: false, releaseBehind: true, canInstall: false, release: RELEASE_BEHIND }
    }
    return { ok: true, current: '0.5.1', latest: '0.5.1', hasUpdate: false, canInstall: false, release: RELEASE_UPTODATE }
  },
  updateDownload: () => {
    calls.push('download')
    if (cfg.holdDownload) {
      return new Promise((resolve) => { dlResolve = resolve })
    }
    if (cfg.failDownload) return Promise.resolve({ ok: false, code: 'checksum_mismatch', error: '下载文件的校验和与发布公告不一致，已丢弃' })
    return Promise.resolve({ ok: true, path: '/Users/dev/Library/Application Support/hai-desktop/updates/HAI-0.6.0-arm64.zip', size: ASSET.size, sha256: ASSET.sha256 })
  },
  updateInstall: () => {
    calls.push('install')
    if (cfg.holdInstall) return new Promise((resolve) => { installResolve = resolve })
    if (cfg.failInstall) return Promise.resolve({ ok: false, code: 'install_not_writable', error: '没有写入 /Applications 的权限，无法替换 HAI.app' })
    return Promise.resolve({ ok: true })
  },
  updateOpenRelease: async () => {
    calls.push('openRelease')
    return { ok: true }
  },
  onUpdateProgress: (cb: (p: unknown) => void) => {
    progressCb = cb
    return () => { progressCb = null }
  },
  showItemInFolder: async (p: string) => {
    revealed.push(String(p))
    return { ok: true }
  },
  settingsGet: async () => ({}),
  settingsSet: async () => ({ ok: true }),
  onEvent: () => () => {},
  onExit: () => () => {},
  startBridge: async () => ({ ok: true }),
  command: async () => ({ ok: true }),
  startupMark: () => {},
  surfaceIndex: async () => ({ version: 1, items: [] }),
}
const fake = new Proxy(stub, {
  get(t: any, k) {
    if (typeof k === 'symbol') return undefined
    if (k === 'then' || k === 'toJSON') return undefined
    if (k in t) return t[k]
    return () => Promise.resolve({ ok: true, data: {} })
  },
  set(t: any, k, v) { t[k] = v; return true },
  deleteProperty(t: any, k) { delete t[k]; return true },
})
;(window as unknown as { desktop: unknown }).desktop = fake

const { createRoot } = await import('react-dom/client')
const [{ default: SettingsModal }, { useAppStore }] = await Promise.all([
  import('../../src/components/SettingsModal'),
  import('../../src/store/useAppStore'),
])

useAppStore.setState({ settings: { ...useAppStore.getState().settings, lang: 'zh' } })
// start() 里才调 wire()：注册 onUpdateProgress 等宿主事件订阅（真应用启动即走这条）。
// 不调它，主进程推的 update:progress 进度帧没有订阅者。
void useAppStore.getState().start('/tmp/probe-ws').catch(() => {})
;(window as unknown as { __probe: unknown }).__probe = {
  openUpdate: () => {
    useAppStore.setState({ inSettings: true })
    // 打开后点导航里的「软件更新」—— 走真实导航（不直接 setState tab）
    setTimeout(() => {
      const btns = [...document.querySelectorAll('.settings-nav-item')]
      const el = btns.find((b) => (b.textContent || '').includes('软件更新'))
      ;(el as HTMLElement | undefined)?.click()
    }, 30)
  },
  cfg,
  // 真机在 installing 后会退出重启；探针里把它复位回 idle 继续测失败面
  reset: () => useAppStore.setState({ update: { current: '0.5.1', phase: 'idle' } }),
  calls: () => calls,
  revealed: () => revealed,
  emit: (p: unknown) => progressCb?.(p),
  resolveDownload: (r: unknown) => { const f = dlResolve; dlResolve = null; f?.(r) },
  resolveInstall: (r: unknown) => { const f = installResolve; installResolve = null; f?.(r) },
  store: () => useAppStore.getState(),
}

createRoot(document.getElementById('root')!).render(<SettingsModal />)
`,
)
fs.writeFileSync(
  path.join(PROBE_DIR, 'vite.config.mts'),
  `
import { defineConfig } from 'vite'
import react from '@vitejs/plugin-react'
import tailwindcss from '@tailwindcss/vite'
import path from 'path'
const APP = path.resolve(__dirname, '../..')
export default defineConfig({ root: APP, plugins: [react(), tailwindcss()], server: { fs: { allow: [APP] } } })
`,
)

const server = spawn(
  'node',
  [path.join(APP, 'node_modules', 'vite', 'bin', 'vite.js'), '--port', String(PORT), '--strictPort', '--config', path.join(PROBE_DIR, 'vite.config.mts')],
  { cwd: APP, stdio: 'pipe' },
)
server.stderr.on('data', (d) => {
  const s = String(d)
  if (!/ready in|Local:/.test(s)) process.stderr.write(s)
})
const cleanup = () => {
  try { server.kill('SIGTERM') } catch { /* 已退出 */ }
  try { fs.rmSync(PROBE_DIR, { recursive: true, force: true }) } catch { /* 忽略 */ }
}
process.on('exit', cleanup)

const SHOT = process.env.UPDATE_PROBE_SHOT || ''
const shotOf = (name) => (SHOT ? `${SHOT}-${name}.png` : '')
const fails = []
function check(label, cond, detail = '') {
  if (cond) console.log(`  ✅ ${label}`)
  else { fails.push(label); console.log(`  ❌ ${label}${detail ? ' —— ' + detail : ''}`) }
}

async function main() {
  await waitProbePage(PROBE_URL, { marker: PROBE_MARKER, probe: 'e2e:update-settings', child: server })
  const browser = await chromium.launch({ headless: true, channel: 'chrome' })
  const page = await browser.newPage({ viewport: { width: 1180, height: 900 } })
  page.setDefaultTimeout(6000)
  const errs = []
  page.on('pageerror', (e) => errs.push('pageerror: ' + e.message))
  page.on('console', (m) => {
    const t = m.text()
    if (m.type() === 'error' && !/favicon|Failed to load resource/.test(t)) errs.push(t.slice(0, 200))
  })
  const snap = async (name) => {
    if (!SHOT) return
    await page.waitForTimeout(200)
    await page.screenshot({ path: shotOf(name) })
    console.log(`  📸 ${shotOf(name)}`)
  }
  await page.goto(PROBE_URL, { waitUntil: 'domcontentloaded' })
  await page.waitForFunction(() => !!window.__probe, null, { timeout: 30000 })
  await page.evaluate(() => window.__probe.openUpdate())
  await page.waitForFunction(() => (document.querySelector('.upd-ver')?.textContent || '').includes('v0.5.1'), null, { timeout: 8000 })

  console.log('\nT0 导航入口 + 当前版本')
  {
    const navText = await page.evaluate(() => [...document.querySelectorAll('.settings-nav-item')].map((e) => e.textContent).join('|'))
    check('导航里有「软件更新」', navText.includes('软件更新'), navText)
    check('导航里有「关于」分组标题', (await page.locator('.settings-nav-sec').allTextContents()).some((t) => t.includes('关于')))
    const ver = await page.locator('.upd-ver').textContent()
    check('当前版本显示 v0.5.1（updateVersion 已 hydrate）', (ver || '').trim() === 'v0.5.1', String(ver))
    check('页头有「检查更新」按钮', (await page.locator('.set-head-actions .btn').textContent() || '').includes('检查更新'))
  }

  console.log('\nT1 检查更新 → 已是最新')
  {
    await page.locator('.set-head-actions .btn').click()
    await page.waitForSelector('[data-upd="uptodate"]', { timeout: 6000 })
    const card = page.locator('[data-upd="uptodate"]')
    check('显示「已是最新版本」', ((await card.locator('.upd-title').textContent()) || '').includes('已是最新版本'))
    const meta = (await card.locator('.upd-meta').textContent()) || ''
    check('给出最近发布版本 + 日期', meta.includes('0.5.1') && meta.includes('2026'), meta)
  }

  console.log('\nT1b Release 落后于当前版本 → 不谎报「已是最新」')
  {
    await page.evaluate(() => { window.__probe.cfg.mode = 'behind' })
    await page.locator('.set-head-actions .btn').click()
    await page.waitForSelector('[data-upd="uptodate"][data-upd-behind="1"]', { timeout: 6000 })
    const card = page.locator('[data-upd="uptodate"]')
    check('标题为「没有比当前版本更新的发布」', ((await card.locator('.upd-title').textContent()) || '').includes('没有比当前版本更新的发布'))
    const meta = (await card.locator('.upd-meta').textContent()) || ''
    check('说明最近发布低于当前版本', meta.includes('v0.2.0') && meta.includes('低于当前运行的版本'), meta)
    check('不在旧版本上挂「已是最新」标签', (await card.locator('.upd-tag').count()) === 0)
  }

  console.log('\nT2 发现新版本 → 只显示目标版本与说明，不自动下载')
  {
    await page.evaluate(() => { window.__probe.cfg.mode = 'available' })
    await page.locator('.set-head-actions .btn').click()
    await page.waitForSelector('[data-upd="available"]', { timeout: 6000 })
    const card = page.locator('[data-upd="available"]')
    check('标题为 发现新版本 v0.6.0', ((await card.locator('.upd-title').textContent()) || '').includes('发现新版本 v0.6.0'))
    const notes = (await card.locator('.upd-notes').textContent()) || ''
    check('更新说明可见（图像输出 / 软件更新）', notes.includes('图像输出') && notes.includes('软件更新'), notes.slice(0, 60))
    const meta = (await card.locator('.upd-meta').textContent()) || ''
    check('元信息含发布日期与安装包大小', meta.includes('2026') && meta.includes('100.0MB'), meta)
    const primary = card.locator('.upd-actions .btn.primary')
    check('主按钮是「更新到 v0.6.0」', ((await primary.textContent()) || '').includes('更新到 v0.6.0'))
    const bg = await primary.evaluate((el) => getComputedStyle(el).backgroundColor)
    check('主按钮实心强调色（非透明底）', bg !== 'rgba(0, 0, 0, 0)' && bg !== 'transparent', bg)
    const calls = await page.evaluate(() => window.__probe.calls())
    check('此时还没调 download（确认版本在前）', !calls.includes('download'), JSON.stringify(calls))
    check('有「打开发布页」次按钮', (await card.locator('.upd-actions .btn.ghost').count()) >= 1)
    await snap('available')
  }

  console.log('\nT3 下载：真进度（50%）→ 校验中（不编百分比）')
  {
    await page.evaluate(() => { window.__probe.cfg.holdDownload = true })
    await page.locator('[data-upd="available"] .upd-actions .btn.primary').click()
    await page.waitForSelector('[data-upd="downloading"]', { timeout: 6000 })
    await page.evaluate(() => window.__probe.emit({ phase: 'downloading', received: 50 * 1024 * 1024, total: 100 * 1024 * 1024, pct: 50 }))
    await page.waitForFunction(() => document.querySelector('[data-upd="downloading"] .upd-bar')?.getAttribute('aria-valuenow') === '50', null, { timeout: 4000 })
    const card = page.locator('[data-upd="downloading"]')
    check('标题为 正在下载 v0.6.0…', ((await card.locator('.upd-title').textContent()) || '').includes('正在下载 v0.6.0'))
    const bar = card.locator('.upd-bar[role="progressbar"]')
    check('进度条 aria-valuenow=50 / aria-valuemax=100', (await bar.getAttribute('aria-valuenow')) === '50' && (await bar.getAttribute('aria-valuemax')) === '100')
    const width = await bar.locator('i').evaluate((el) => el.style.width)
    check('进度条宽 50%', width === '50%', width)
    const meta = (await card.locator('.upd-meta').textContent()) || ''
    check('字节文案 50.0MB / 100.0MB', meta.includes('50.0MB') && meta.includes('100.0MB'), meta)
    await snap('downloading')
    await page.evaluate(() => window.__probe.emit({ phase: 'verifying' }))
    await page.waitForFunction(() => (document.querySelector('[data-upd="downloading"] .upd-meta')?.textContent || '').includes('校验'), null, { timeout: 4000 })

  }

  console.log('\nT4 下载完成 → ready（不自动重启），在 Finder 中显示真的传路径')
  {
    await page.evaluate(() => window.__probe.resolveDownload({
      ok: true, path: '/Users/dev/Library/Application Support/hai-desktop/updates/HAI-0.6.0-arm64.zip', size: 104857600,
    }))
    await page.waitForSelector('[data-upd="ready"]', { timeout: 6000 })
    const card = page.locator('[data-upd="ready"]')
    const title = (await card.locator('.upd-title').textContent()) || ''
    check('显示已下载 + 校验通过 + 大小', title.includes('已下载 v0.6.0') && title.includes('校验通过') && title.includes('100.0MB'), title)
    check('提示「重启并安装」会退出并替换', ((await card.locator('.upd-meta').textContent()) || '').includes('重启并安装'))
    const calls0 = await page.evaluate(() => window.__probe.calls())
    check('下载完还没调 install（确认安装在后）', !calls0.includes('install'), JSON.stringify(calls0))
    await card.locator('.upd-actions .btn.ghost').first().click()
    await page.waitForTimeout(150)
    const revealed = await page.evaluate(() => window.__probe.revealed())
    check('在 Finder 中显示：收到 zip 绝对路径', revealed.length === 1 && revealed[0].endsWith('HAI-0.6.0-arm64.zip'), JSON.stringify(revealed))
    await snap('ready')
  }

  console.log('\nT5 重启并安装：解压 → 重启并安装')
  {
    await page.evaluate(() => { window.__probe.cfg.holdInstall = true })
    await page.locator('[data-upd="ready"] .upd-actions .btn.primary').click()
    await page.waitForSelector('[data-upd="installing"]', { timeout: 6000 })
    await page.evaluate(() => window.__probe.emit({ phase: 'extracting' }))
    await page.waitForFunction(() => (document.querySelector('[data-upd="installing"] .upd-title')?.textContent || '').includes('解压'), null, { timeout: 4000 })
    check('解压阶段文案（正在解压更新包…）', true)
    await page.evaluate(() => window.__probe.emit({ phase: 'installing' }))
    await page.waitForFunction(() => (document.querySelector('[data-upd="installing"] .upd-title')?.textContent || '').includes('重启并安装'), null, { timeout: 4000 })
    check('安装阶段文案（正在重启并安装…）', true)
    check('installing 是 role=status', (await page.locator('[data-upd="installing"]').getAttribute('role')) === 'status')
    await page.evaluate(() => window.__probe.resolveInstall({ ok: true }))
    await page.waitForTimeout(150)
    check('安装成功后仍停在 installing（等主进程退出重启）', (await page.locator('[data-upd="installing"]').count()) === 1)
  }

  console.log('\nT6 失败路径：检查失败 / 下载失败 / 安装失败 都带原因 + 错误码 + 下一步')
  {
    await page.evaluate(() => window.__probe.reset())
    await page.waitForFunction(() => !document.querySelector('.set-head-actions .btn')?.hasAttribute('disabled'), null, { timeout: 4000 })
    // 检查失败
    await page.evaluate(() => { window.__probe.cfg.mode = 'error'; window.__probe.cfg.holdDownload = false; window.__probe.cfg.holdInstall = false })
    await page.locator('.set-head-actions .btn').click()
    await page.waitForSelector('[data-upd="error"]', { timeout: 6000 })
    const card = page.locator('[data-upd="error"]')
    check('error 卡片 role=alert', (await card.getAttribute('role')) === 'alert')
    check('显示错误原因', ((await card.locator('.upd-meta').textContent()) || '').includes('无法连接更新服务器'))
    check('显示稳定错误码 network', ((await card.locator('.upd-tag').textContent()) || '').includes('network'))
    check('网络失败提示检查网络/代理', ((await card.locator('.upd-note').textContent()) || '').includes('代理'))
    check('网络失败也给「打开发布页」兜底', ((await card.locator('.upd-actions').textContent()) || '').includes('打开发布页'))
    check('给「重新检查」主按钮', ((await card.locator('.btn.primary').textContent()) || '').includes('重新检查'))
    await snap('error')

    // 下载失败（校验和不符）
    await page.evaluate(() => { window.__probe.cfg.mode = 'available'; window.__probe.cfg.failDownload = true })
    await page.locator('[data-upd="error"] .btn.primary').click() // 重新检查
    await page.waitForSelector('[data-upd="available"]', { timeout: 6000 })
    await page.locator('[data-upd="available"] .upd-actions .btn.primary').click()
    await page.waitForSelector('[data-upd="error"]', { timeout: 6000 })
    check('下载失败：错误码 checksum_mismatch', ((await page.locator('[data-upd="error"] .upd-tag').textContent()) || '').includes('checksum_mismatch'))
    check('下载失败：给「重试下载」', ((await page.locator('[data-upd="error"] .btn.primary').textContent()) || '').includes('重试下载'))

    // 安装失败（没有写权限）
    await page.evaluate(() => { window.__probe.cfg.failDownload = false; window.__probe.cfg.failInstall = true })
    await page.locator('[data-upd="error"] .btn.primary').click() // 重试下载
    await page.waitForSelector('[data-upd="ready"]', { timeout: 6000 })
    await page.locator('[data-upd="ready"] .upd-actions .btn.primary').click()
    await page.waitForSelector('[data-upd="error"]', { timeout: 6000 })
    const errText = (await page.locator('[data-upd="error"]').textContent()) || ''
    check('安装失败：错误码 install_not_writable + 原因', errText.includes('install_not_writable') && errText.includes('没有写入'))
    check('安装失败：给「重试安装」', ((await page.locator('[data-upd="error"] .btn.primary').textContent()) || '').includes('重试安装'))
    check('失败态也有「重新检查」次按钮', (await page.locator('[data-upd="error"] .upd-actions .btn.ghost').count()) >= 1)
  }

  console.log('\nT7 不能自动安装（开发构建）：不出下载按钮，给原因 + 打开发布页')
  {
    await page.evaluate(() => { window.__probe.cfg.mode = 'dev' })
    await page.locator('[data-upd="error"] .upd-actions .btn.ghost').first().click() // 重新检查
    await page.waitForSelector('[data-upd="available"]', { timeout: 6000 })
    const card = page.locator('[data-upd="available"]')
    check('没有主下载按钮（btn.primary = 0）', (await card.locator('.btn.primary').count()) === 0)
    const note = (await card.locator('.upd-note').textContent()) || ''
    check('说明为什么不能自动安装', note.includes('不能自动安装') && note.includes('开发构建'), note)
    await snap('dev')
    await card.locator('.upd-actions .btn.ghost').first().click()
    await page.waitForTimeout(100)
    const calls = await page.evaluate(() => window.__probe.calls())
    check('打开发布页调用 updateOpenRelease', calls.includes('openRelease'), JSON.stringify(calls))
  }

  console.log('\nT8 样式纪律：卡片用设计令牌、圆角 10 档、reduced-motion 有降级')
  {
    const info = await page.evaluate(() => {
      const card = document.querySelector('.upd-card')
      const cs = card ? getComputedStyle(card) : null
      return { radius: cs?.borderRadius || '', bg: cs?.backgroundColor || '' }
    })
    check('卡片圆角 10px', info.radius === '10px', info.radius)
    check('卡片底色为非透明（paper-2 令牌）', info.bg !== 'rgba(0, 0, 0, 0)' && info.bg !== 'transparent', info.bg)
    const css = await page.evaluate(async () => {
      const res = await fetch('/src/index.css')
      const text = await res.text()
      return text.includes('.upd-card') && text.includes('prefers-reduced-motion')
    })
    check('样式里有 prefers-reduced-motion 降级', css)
  }

  if (errs.length) {
    console.error('页面错误：\n  ' + errs.join('\n  '))
    fails.push('page errors')
  }
  await browser.close()
  if (fails.length) {
    console.error(`\n❌ ${fails.length} 项失败：\n  - ${fails.join('\n  - ')}`)
    process.exit(1)
  }
  console.log('\n✅ 全部通过')
  process.exit(0)
}

main().catch((e) => {
  console.error(e)
  process.exit(1)
})
