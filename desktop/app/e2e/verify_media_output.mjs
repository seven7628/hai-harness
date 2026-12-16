#!/usr/bin/env node
// 图像输出卡片 / 动作回归（P2/P3，2026-12-16）
//
// 探针页：**真** MediaCard / MediaGroup / HubMedia / Composer + **真** store，
// 假宿主（fake window.desktop）只回命令回执与媒体 URL（data URL 夹具）。
//
// 锁住的行为：
//   ① 生成中（确定态）：骨架 + role=status + aria-busy、进度 2/4（role=progressbar
//      aria-valuenow=2/aria-valuemax=4，条宽 50%）、已用时、停止按钮；骨架按 sizeHint
//      保持 1:1（出图不跳版）。
//   ② 生成中（不确定态）：data-indeterminate=1、不编百分比/计数。
//   ③ 失败态：role=alert + 原因 + 分类码（media_refused）原位显示、无动作按钮。
//   ④ 完成态：真 <img> 加载成功 + 元信息（模型/尺寸/med_id）+ 动作条（主按钮
//      --accent-solid、次按钮 ghost outline）+ 灯箱（Esc 关闭）。
//   ⑤ 多图组：4 张 → 网格（data-n=4）。
//   ⑥ 缺文件：media_path 失败 → 原位 role=alert「产物文件已不在本地」+ 写动作禁用。
//   ⑦ Hub 只读形态：HubMedia 渲染卡片但不出现写动作；空数组不渲染。
//   ⑧ 「用这张图继续改」：抓取 → 附件进 Composer 草稿 + 预填一句；**不自动发送**；
//      再点一次不重复（图/文都只一份）；焦点回输入框；composerInject 已消费。
//   ⑨ 「重新生成」：发 ask_batch，正文含原 prompt + size/quality/n 参数；没有
//      reference= 时不得凭空加。
//   ⑩ 「保存到工作区」：发 media_save{sha} → 成功 toast 带保存路径；失败 toast
//      带原因（不静默）。
//   ⑪ 「保存为产物」：发 media_save_artifact{sha, session_id} → 成功 toast；失败
//      toast 带 daemon 原因。
//   ⑫ 复制提示词：剪贴板真的写入 prompt（或回退主进程 clipboardWrite）。
//   ⑬ 在 Finder 中显示：showItemInFolder 收到媒体库绝对路径。
//   ⑭ 键盘 focus-visible：outline 可见（不丢焦点环）。
//
// 用法：cd desktop/app && npm run e2e:media-output
// 退出码：0 通过 / 1 断言失败 / 2 前置不满足（端口/探针服务）。
import { chromium } from 'playwright'
import { spawn } from 'child_process'
import path from 'path'
import { fileURLToPath } from 'url'
import fs from 'fs'
import { freePort, isPrecondition, waitProbePage } from './_serve.mjs'

const __dirname = path.dirname(fileURLToPath(import.meta.url))
const APP = path.resolve(__dirname, '..')
const PORT = Number(process.env.PORT) || (await freePort())

const PROBE_MARKER = '<title>media output probe</title>'
const WS = '/Users/dev/ws'
const TINY_PNG =
  'data:image/png;base64,iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAYAAAAfFcSJAAAADUlEQVR42mP8z8BQDwAEhQGAhKmMIQAAAABJRU5ErkJggg=='
const SHA = 'ab12cd34ef560000' + '0'.repeat(48)
const MED_ID = 'med_ab12cd34ef560000'
const MISSING_SHA = 'ffff' + '0'.repeat(60)

// 临时探针页（跑完删除）
const PROBE_DIR = path.join(__dirname, '_mediaoutput_run')
fs.mkdirSync(PROBE_DIR, { recursive: true })
fs.writeFileSync(path.join(PROBE_DIR, 'index.html'),
  '<!doctype html><html lang="zh" data-theme="ink" data-skin="runtime"><head><meta charset="utf-8">'
  + `<title>media output probe</title></head>`
  + '<body><div id="root"></div><script type="module" src="./main.tsx"></script></body></html>')
fs.writeFileSync(path.join(PROBE_DIR, 'main.tsx'), `
import '../../src/index.css'

// —— 假宿主（fake window.desktop）——
// L0 一次性交接：宿主在 src 模块求值时消费 window.desktop ⇒ 必须在动态 import 之前摆好。
const WS = ${JSON.stringify(WS)}
const TINY_PNG = ${JSON.stringify(TINY_PNG)}
const sent: Array<Record<string, unknown>> = []
const feeds: Array<(line: string) => void> = []
const revealed: string[] = []
let clip = ''
const flags: Record<string, unknown> = { failSave: false, failArtifact: false }
const respond = (cmd: any, res: any) => {
  setTimeout(() => {
    const line = JSON.stringify({
      event_type: 'command_response', id: cmd?.id, ok: res?.ok !== false,
      ...(res?.error ? { error: res.error } : {}),
      ...(res?.code ? { code: res.code } : {}),
      data: res?.data ?? {}, workspace: WS,
    })
    for (const f of [...feeds]) {
      try { f(line) } catch { /* 订阅方自己炸不该带崩 fake */ }
    }
  }, 0)
}
let sessionSeq = 0
const stub: Record<string, unknown> = {
  startBridge: async () => ({ ok: true }),
  command: async (cmd: any) => {
    sent.push(cmd)
    const type = cmd?.type
    const p = cmd?.payload ?? {}
    if (type === 'new_session') {
      const sid = 'probe-s' + (++sessionSeq)
      respond(cmd, { data: { session_id: sid, sessions: [{ id: sid, title: 'probe ' + sessionSeq }], todos: [], live: false } })
      return { ok: true }
    }
    if (type === 'media_path') {
      const sha = String(p.sha || '')
      if (sha.startsWith('ffff')) {
        respond(cmd, { ok: false, error: 'media not found', code: 'media_missing' })
        return { ok: true }
      }
      respond(cmd, { data: { path: '/Users/dev/.go-code/media/' + sha.slice(0, 2) + '/' + sha + '.png' } })
      return { ok: true }
    }
    if (type === 'media_save') {
      if (flags.failSave) {
        respond(cmd, { ok: false, error: 'disk full', code: 'media_save_failed' })
        return { ok: true }
      }
      respond(cmd, { data: { path: WS + '/assets/image-ab12cd34ef560000.png', rel: 'assets/image-ab12cd34ef560000.png' } })
      return { ok: true }
    }
    if (type === 'media_save_artifact') {
      if (flags.failArtifact) {
        respond(cmd, { ok: false, error: 'Open Artifact daemon not connected', code: 'platform_unavailable' })
        return { ok: true }
      }
      respond(cmd, { data: { url: 'open-artifact://artifact/art_1', view_url: 'http://127.0.0.1:9/artifact/art_1' } })
      return { ok: true }
    }
    respond(cmd, { data: {} })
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
  surfaceIndex: async () => ({ version: 1, items: [] }),
  surfaceCommand: async () => ({ ok: true, data: {} }),
  surfaceAgentToken: async (id: string) => ({ ok: true, token: 'probe-token-' + id }),
  surfaceAgent: async () => ({ ok: true, data: {} }),
  onSurfaceAgentEvent: () => () => {},
  // 媒体 URL：真应用里是主进程签 hai-media://；探针用 data URL 当字节源（同一条
  // resolveMediaUrl → <img>/fetch 的消费路径）。
  mediaUrl: async (arg: any) => {
    const p = String(arg?.path || '')
    return { ok: true, url: TINY_PNG, abs: p }
  },
  showItemInFolder: async (p: string) => {
    revealed.push(String(p))
    return { ok: true }
  },
  clipboardWrite: async (t: string) => {
    clip = String(t)
    return { ok: true }
  },
}
const fake = new Proxy(stub, {
  get(t: any, k) {
    if (typeof k === 'symbol') return undefined
    if (k === 'then' || k === 'toJSON') return undefined
    if (k in t) return t[k]
    return () => Promise.resolve({ ok: true })
  },
  set(t: any, k, v) { t[k] = v; return true },
  deleteProperty(t: any, k) { delete t[k]; return true },
})
;(window as unknown as { __fake: unknown }).__fake = fake
;(window as unknown as { desktop: unknown }).desktop = fake

const { createRoot } = await import('react-dom/client')
const [{ default: Composer }, { MediaCard, MediaGroup }, { default: HubMedia }, { useAppStore }] = await Promise.all([
  import('../../src/components/Composer'),
  import('../../src/components/runtime/blocks/MediaCard'),
  import('../../src/hub/HubMedia'),
  import('../../src/store/useAppStore'),
])

const SHA = ${JSON.stringify(SHA)}
const MISSING_SHA = ${JSON.stringify(MISSING_SHA)}
const now = Date.now()
const REF = {
  id: ${JSON.stringify(MED_ID)}, sha256: SHA, kind: 'image', mime: 'image/png', bytes: 1234,
  width: 1024, height: 1024, alt: 'a watercolor cat',
  origin: {
    source: 'generated', tool: 'image_gen', provider: 'openai', model: 'gpt-image-1',
    prompt: 'a watercolor cat', revised_prompt: 'a watercolor cat sitting',
    params: { size: '1024x1024', quality: 'high', n: '1' },
  },
}
const block = (over: Record<string, unknown>) => ({
  kind: 'media', id: 0, part: 0, status: 'done', startedAt: now - 2000, mediaKind: 'image', ...over,
})
const blocks = {
  genDet: block({ id: 1, status: 'generating', previewTotal: 4, previewIndex: 1, startedAt: now - 4200, sizeHint: '1024x1024' }),
  genInd: block({ id: 2, status: 'generating', startedAt: now - 1200 }),
  failed: block({ id: 3, status: 'failed', error: 'the provider refused this prompt', errorCode: 'media_refused' }),
  done: block({ id: 4, ref: REF }),
  missing: block({ id: 5, ref: { ...REF, id: 'med_ffff000000000000', sha256: MISSING_SHA, alt: 'missing image' } }),
  group: [0, 1, 2, 3].map((i) => block({
    id: 10 + i,
    ref: {
      ...REF,
      id: 'med_ab12cd34ef5' + i,
      sha256: 'ab12cd34ef5' + String(i) + '0'.repeat(49),
      alt: 'cat ' + (i + 1),
    },
  })),
}

createRoot(document.getElementById('root')!).render(
  <div style={{ display: 'flex', flexDirection: 'column', minHeight: '100vh', background: 'var(--bg)' }}>
    <div style={{ flex: '1 1 auto', padding: 16, display: 'flex', flexWrap: 'wrap', gap: 16, alignItems: 'flex-start' }}>
      <section data-case="gen-determinate" style={{ width: 292 }}><MediaCard b={blocks.genDet as any} workspace={WS} /></section>
      <section data-case="gen-indeterminate" style={{ width: 292 }}><MediaCard b={blocks.genInd as any} workspace={WS} /></section>
      <section data-case="failed" style={{ width: 292 }}><MediaCard b={blocks.failed as any} workspace={WS} /></section>
      <section data-case="done" style={{ width: 292 }}><MediaCard b={blocks.done as any} workspace={WS} /></section>
      <section data-case="missing" style={{ width: 292 }}><MediaCard b={blocks.missing as any} workspace={WS} /></section>
      <section data-case="group" style={{ width: 572 }}><MediaGroup blocks={blocks.group as any} workspace={WS} /></section>
      <section data-case="hub" style={{ width: 292 }}><HubMedia media={[REF] as any} /></section>
      <section data-case="hub-empty" style={{ width: 292 }}><HubMedia media={[]} /></section>
    </div>
    <Composer />
  </div>,
)

const w = window as unknown as Record<string, unknown>
w.__probe = {
  store: useAppStore,
  sent: () => sent,
  sentTypes: () => sent.map((c: any) => c.type),
  revealed: () => revealed,
  clipboard: () => clip,
  flags,
  ref: REF,
  newSession: () => useAppStore.getState().newSession(),
  sessionId: () => useAppStore.getState().activeSessionId ?? '',
}
void useAppStore.getState().start(WS)
`)
fs.writeFileSync(path.join(PROBE_DIR, 'vite.config.mts'), `
import { defineConfig } from 'vite'
import react from '@vitejs/plugin-react'
import tailwindcss from '@tailwindcss/vite'
import path from 'path'
const APP = path.resolve(__dirname, '../..')
export default defineConfig({ root: APP, plugins: [react(), tailwindcss()], server: { fs: { allow: [APP] } } })
`)

const PROBE_URL = `http://localhost:${PORT}/e2e/_mediaoutput_run/index.html`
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

async function main() {
  await waitProbePage(PROBE_URL, { marker: PROBE_MARKER, probe: 'e2e:media-output', child: server })
  const browser = await chromium.launch({ headless: true, channel: 'chrome' })
  const page = await browser.newPage({ viewport: { width: 1180, height: 900 } })
  page.setDefaultTimeout(6000)
  const errs = []
  page.on('pageerror', (e) => errs.push('pageerror: ' + e.message))
  page.on('console', (m) => {
    const t = m.text()
    if (m.type() === 'error' && !/favicon|Failed to load resource/.test(t)) errs.push(t.slice(0, 200))
  })
  await page.context().grantPermissions(['clipboard-read', 'clipboard-write']).catch(() => {})
  await page.goto(PROBE_URL, { waitUntil: 'domcontentloaded' })
  await page.waitForFunction(() => !!window.__probe && !!document.querySelector('[data-case="done"] .mc-card'), null, { timeout: 30000 })
  // 可选的视觉取证：MEDIA_E2E_SHOT=/tmp/out.png 时在卡片与 Composer 就绪后留一张全页截图。
  const shotPath = process.env.MEDIA_E2E_SHOT || ''
  if (shotPath) {
    await page.waitForTimeout(400)
    await page.screenshot({ path: shotPath, fullPage: true })
    console.log(`  📸 ${shotPath}`)
  }

  console.log('\nT0 仪器自检：宿主一次性交接 fake（不是绕开真实加载顺序）')
  {
    const b = await page.evaluate(() => ({
      desktop: typeof window.desktop,
      hasKey: Object.prototype.hasOwnProperty.call(window, 'desktop'),
      testBridgeIsFake: window.__haiTestBridge === window.__fake,
    }))
    check('window.desktop 已被宿主消费（属性不存在）', b.desktop === 'undefined' && b.hasKey === false, JSON.stringify(b))
    check('宿主持有的就是探针 fake（__haiTestBridge === __fake）', b.testBridgeIsFake === true)
  }

  // 建会话（Composer 的 draftKey 需要 activeSessionId；同时拿 session_id 断言保存为产物）
  console.log('\nT1 建会话')
  await page.evaluate(() => window.__probe.newSession())
  await page.waitForFunction(() => !!window.__probe.sessionId(), null, { timeout: 8000 })
  const SID = await page.evaluate(() => window.__probe.sessionId())
  check('activeSessionId 已就位', typeof SID === 'string' && SID.length > 0, String(SID))
  check('Composer 输入框可见', (await page.locator('textarea.input').count()) === 1)

  console.log('\nT2 生成中（确定态）：骨架 + 真进度 2/4 + 已用时 + 停止')
  {
    const card = page.locator('[data-case="gen-determinate"] .mc-card')
    check('data-status=generating', (await card.getAttribute('data-status')) === 'generating')
    const skel = card.locator('.mc-skel')
    const status = skel.locator('[role="status"][aria-busy="true"]')
    check('骨架内 role=status / aria-busy=true', (await skel.count()) === 1 && (await status.count()) === 1)
    const bar = card.locator('.mc-bar')
    check('进度条 role=progressbar', (await bar.getAttribute('role')) === 'progressbar')
    check('aria-valuenow=2 / aria-valuemax=4', (await bar.getAttribute('aria-valuenow')) === '2'
      && (await bar.getAttribute('aria-valuemax')) === '4')
    const width = await bar.locator('i').evaluate((el) => el.style.width)
    check('进度条宽 50%（2/4）', width === '50%', width)
    const barBox = await bar.boundingBox()
    check('进度条真的可见（非零宽）', !!barBox && barBox.width >= 40, JSON.stringify(barBox))
    const ptext = (await card.locator('.mc-prog-text').textContent()) ?? ''
    check('进度文案含 2/4', ptext.includes('2/4'), JSON.stringify(ptext))
    const box = await skel.boundingBox()
    check('骨架按 sizeHint 保持 1:1（不跳版）', !!box && Math.abs(box.width - box.height) <= 2,
      JSON.stringify(box))
    check('显示已用时', ((await card.locator('.mc-elapsed').textContent()) ?? '').trim().length > 0)
    check('停止按钮存在', (await card.locator('.mc-stop').count()) === 1)
  }

  console.log('\nT3 生成中（不确定态）：不编百分比')
  {
    const card = page.locator('[data-case="gen-indeterminate"] .mc-card')
    check('data-indeterminate=1', (await card.locator('.mc-bar[data-indeterminate="1"]').count()) === 1)
    check('没有计数进度文案', (await card.locator('.mc-prog-text').count()) === 0)
    check('aria-valuetext=running', (await card.locator('.mc-bar').getAttribute('aria-valuetext')) === 'running')
  }

  console.log('\nT4 失败态：role=alert + 原因 + 分类码')
  {
    const card = page.locator('[data-case="failed"] .mc-card')
    check('data-status=failed', (await card.getAttribute('data-status')) === 'failed')
    check('失败态 role=alert', (await card.locator('.mc-failed[role="alert"]').count()) === 1)
    check('显示原因', ((await card.locator('.mc-fail-msg').textContent()) ?? '').includes('refused this prompt'))
    check('显示分类码 media_refused', (await card.locator('.mc-fail-code').textContent()) === 'media_refused')
    check('失败态无动作条', (await card.locator('.mc-actions').count()) === 0)
  }

  console.log('\nT5 完成态：真图 + 元信息 + 动作条 + 主按钮色')
  const done = page.locator('[data-case="done"] .mc-card')
  {
    await page.waitForFunction(() => {
      const img = document.querySelector('[data-case="done"] .mc-thumb img')
      return !!img && img.complete && img.naturalWidth > 0
    }, null, { timeout: 8000 })
    check('缩略图 <img> 已加载', true)
    const meta = (await done.locator('.mc-meta').textContent()) ?? ''
    check('元信息含模型 / 尺寸 / med_id', meta.includes('gpt-image-1') && meta.includes('1024×1024') && meta.includes(MED_ID), meta)
    const acts = done.locator('.mc-actions .mc-act')
    check('动作条 6 个动作（改/重生成/存工作区/存产物/复制/定位）', (await acts.count()) === 6, String(await acts.count()))
    const primary = acts.first()
    check('第一动作是主按钮（.mc-act-primary）', (await primary.evaluate((el) => el.classList.contains('mc-act-primary'))) === true)
    const colors = await primary.evaluate((el) => {
      const s = getComputedStyle(el)
      return { bg: s.backgroundColor, color: s.color }
    })
    check('主按钮实心色（非透明）', colors.bg !== 'rgba(0, 0, 0, 0)' && colors.bg !== 'transparent', JSON.stringify(colors))
    const ghost = await acts.nth(1).evaluate((el) => getComputedStyle(el).backgroundColor)
    check('次按钮 ghost（透明底）', ghost === 'rgba(0, 0, 0, 0)' || ghost === 'transparent', ghost)
  }

  console.log('\nT6 灯箱：点图打开 → Esc 关闭')
  {
    await done.locator('.mc-thumb').click()
    const lb = page.locator('.rt-lb[role="dialog"]')
    await lb.waitFor({ state: 'visible', timeout: 4000 })
    check('灯箱打开且 caption = alt', ((await lb.locator('figcaption').textContent()) ?? '') === 'a watercolor cat')
    await page.keyboard.press('Escape')
    await lb.waitFor({ state: 'detached', timeout: 4000 })
    check('Esc 关闭灯箱', true)
  }

  console.log('\nT7 多图组：4 张网格')
  {
    check('.mc-group[data-n="4"]', (await page.locator('[data-case="group"] .mc-group[data-n="4"]').count()) === 1)
    check('组内 4 张卡', (await page.locator('[data-case="group"] .mc-card').count()) === 4)
  }

  console.log('\nT8 缺文件：原位 alert + 写动作禁用')
  {
    const card = page.locator('[data-case="missing"] .mc-card')
    await card.locator('.mc-missing[role="alert"]').waitFor({ state: 'visible', timeout: 8000 })
    check('缺文件提示 role=alert', true)
    check('提示文案非空', ((await card.locator('.mc-fail-title').textContent()) ?? '').trim().length > 0)
    const primaryDisabled = await card.locator('.mc-act-primary').isDisabled()
    check('主按钮禁用（读不到图不能继续改）', primaryDisabled)
    check('保存动作被禁用', await card.locator('.mc-act').nth(2).isDisabled() && await card.locator('.mc-act').nth(3).isDisabled())
  }

  console.log('\nT9 Hub 只读形态：有卡片、无写动作')
  {
    const hub = page.locator('[data-case="hub"] .hub-media')
    check('HubMedia 渲染卡片', (await hub.locator('.mc-card').count()) === 1)
    check('只读形态没有动作条', (await hub.locator('.mc-actions').count()) === 0)
    check('空媒体数组不渲染（hub-empty 无 .hub-media）',
      (await page.locator('[data-case="hub-empty"] .hub-media').count()) === 0)
    await page.waitForFunction(() => {
      const img = document.querySelector('[data-case="hub"] .mc-thumb img')
      return !!img && img.complete && img.naturalWidth > 0
    }, null, { timeout: 8000 })
    check('Hub 卡片图也加载出来（不依赖 workspace 参数）', true)
  }

  console.log('\nT10 「用这张图继续改」→ 注入 Composer（不自动发送、重复点击不叠加）')
  {
    const before = await page.evaluate(() => window.__probe.sentTypes())
    check('点击前没有 ask_batch', !before.includes('ask_batch'), JSON.stringify(before))
    const editLabel = ((await done.locator('.mc-act-primary').textContent()) ?? '').trim()
    await done.locator('.mc-act-primary').click()
    await page.waitForFunction(() => (document.querySelector('textarea.input')?.value ?? '').length > 0, null, { timeout: 8000 })
    await page.waitForFunction(() => document.querySelectorAll('.cy-imgs .cy-im').length === 1, null, { timeout: 8000 })
    const draft1 = await page.evaluate(() => document.querySelector('textarea.input').value)
    check('草稿预填「用这张图继续改」提示', draft1.includes(editLabel), JSON.stringify(draft1))
    const attachSrc = await page.locator('.cy-imgs .cy-im img').first().getAttribute('src')
    check('附件图片进了 Composer（data URL）', String(attachSrc).startsWith('data:image/'), String(attachSrc).slice(0, 40))
    const focused = await page.evaluate(() => document.activeElement?.tagName)
    check('焦点回到输入框', focused === 'TEXTAREA', String(focused))
    check('没有自动发送 ask_batch', !(await page.evaluate(() => window.__probe.sentTypes())).includes('ask_batch'))
    check('composerInject 已消费清空', await page.evaluate(() => window.__probe.store.getState().composerInject === undefined))
    // 再点一次：同图同文案不叠加
    await done.locator('.mc-act-primary').click()
    await page.waitForTimeout(600)
    const count = await page.evaluate(() => document.querySelectorAll('.cy-imgs .cy-im').length)
    const draft2 = await page.evaluate(() => document.querySelector('textarea.input').value)
    check('再点一次附件仍只有 1 张', count === 1, String(count))
    check('再点一次文案不重复', draft2.split(editLabel).length - 1 === 1, JSON.stringify(draft2))
    check('仍然没有自动发送', !(await page.evaluate(() => window.__probe.sentTypes())).includes('ask_batch'))
    if (shotPath) {
      await page.locator('.composer-wrap').screenshot({ path: shotPath.replace(/\.png$/, '-composer.png') })
    }
  }

  console.log('\nT11 「重新生成」→ ask_batch 带原 prompt + 参数')
  {
    await done.locator('.mc-act').nth(1).click()
    await page.waitForFunction(() => window.__probe.sentTypes().includes('ask_batch'), null, { timeout: 8000 })
    const msg = await page.evaluate(() => {
      const batch = window.__probe.sent().filter((c) => c.type === 'ask_batch').pop()
      const m = batch?.payload?.messages?.[0]?.content?.[0]?.content ?? ''
      return String(m)
    })
    check('ask_batch 含原 prompt', msg.includes('a watercolor cat'), JSON.stringify(msg))
    check('ask_batch 含 size=1024x1024', msg.includes('size=1024x1024'), JSON.stringify(msg))
    check('ask_batch 含 quality=high', msg.includes('quality=high'), JSON.stringify(msg))
    check('ask_batch 含 n=1', msg.includes('n=1'), JSON.stringify(msg))
    check('没有凭空加 reference=', !msg.includes('reference='), JSON.stringify(msg))
  }

  console.log('\nT12 「保存到工作区」→ media_save + toast（成功 / 失败）')
  {
    const before = await page.evaluate(() => window.__probe.sent().filter((c) => c.type === 'media_save').length)
    await done.locator('.mc-act').nth(2).click()
    await page.waitForFunction((n) => window.__probe.sent().filter((c) => c.type === 'media_save').length > n, before, { timeout: 8000 })
    const cmd = await page.evaluate(() => window.__probe.sent().filter((c) => c.type === 'media_save').pop())
    check('media_save 带 sha', cmd?.payload?.sha === SHA, JSON.stringify(cmd?.payload))
    await page.waitForFunction(() => window.__probe.store.getState().toast?.msg?.includes('assets/image-ab12cd34ef560000.png'), null, { timeout: 8000 })
    check('成功 toast 带保存路径', true)
    // 失败：磁盘满 → error toast（不静默）
    await page.evaluate(() => { window.__probe.flags.failSave = true })
    await done.locator('.mc-act').nth(2).click()
    await page.waitForFunction(() => window.__probe.store.getState().toast?.kind === 'error'
      && window.__probe.store.getState().toast?.msg?.includes('disk full'), null, { timeout: 8000 })
    check('失败 toast 带原因（disk full）', true)
    await page.evaluate(() => { window.__probe.flags.failSave = false })
  }

  console.log('\nT13 「保存为产物」→ media_save_artifact{sha, session_id} + toast（成功 / 失败）')
  {
    const before = await page.evaluate(() => window.__probe.sent().filter((c) => c.type === 'media_save_artifact').length)
    await done.locator('.mc-act').nth(3).click()
    await page.waitForFunction((n) => window.__probe.sent().filter((c) => c.type === 'media_save_artifact').length > n, before, { timeout: 8000 })
    const cmd = await page.evaluate(() => window.__probe.sent().filter((c) => c.type === 'media_save_artifact').pop())
    check('media_save_artifact 带 sha', cmd?.payload?.sha === SHA, JSON.stringify(cmd?.payload))
    check('media_save_artifact 带当前 session_id', cmd?.payload?.session_id === SID, JSON.stringify(cmd?.payload))
    await page.waitForFunction(() => window.__probe.store.getState().toast?.kind === 'ok', null, { timeout: 8000 })
    check('成功 toast', true)
    await page.evaluate(() => { window.__probe.flags.failArtifact = true })
    await done.locator('.mc-act').nth(3).click()
    await page.waitForFunction(() => window.__probe.store.getState().toast?.kind === 'error'
      && window.__probe.store.getState().toast?.msg?.includes('daemon'), null, { timeout: 8000 })
    check('失败 toast 带 daemon 原因', true)
    await page.evaluate(() => { window.__probe.flags.failArtifact = false })
  }

  console.log('\nT14 复制提示词 / 在 Finder 中显示')
  {
    const copyBtn = done.locator('.mc-act').nth(4)
    const copyLabel = ((await copyBtn.textContent()) ?? '').trim()
    await copyBtn.click()
    await page.waitForTimeout(250)
    const copied = await page.evaluate(async () => {
      try { return await navigator.clipboard.readText() } catch { return '' }
    })
    const fallback = await page.evaluate(() => window.__probe.clipboard())
    check('剪贴板写入原 prompt', copied === 'a watercolor cat' || fallback === 'a watercolor cat',
      JSON.stringify({ copied, fallback }))
    check('按钮切到已复制文案', ((await copyBtn.textContent()) ?? '').trim() !== copyLabel)
    const revealBtn = done.locator('.mc-act').nth(5)
    await revealBtn.click()
    await page.waitForTimeout(150)
    const revealed = await page.evaluate(() => window.__probe.revealed())
    check('showItemInFolder 收到媒体库绝对路径',
      revealed.length > 0 && revealed[revealed.length - 1] === `/Users/dev/.go-code/media/ab/${SHA}.png`, JSON.stringify(revealed))
  }

  console.log('\nT15 键盘 focus-visible 焦点环')
  {
    await done.locator('.mc-thumb').focus()
    await page.keyboard.press('Tab')
    const st = await page.evaluate(() => {
      const el = document.activeElement
      const s = el ? getComputedStyle(el) : null
      return {
        cls: el ? el.className : '',
        outlineStyle: s ? s.outlineStyle : '',
        outlineWidth: s ? s.outlineWidth : '',
      }
    })
    check('Tab 到主按钮', String(st.cls).includes('mc-act-primary'), JSON.stringify(st))
    check('主按钮 focus-visible 有可见焦点环',
      st.outlineStyle !== 'none' && parseFloat(st.outlineWidth) >= 2, JSON.stringify(st))
  }

  console.log('\nT16 页面无异常')
  check('无 pageerror / console.error', errs.length === 0, JSON.stringify(errs.slice(0, 4)))

  await browser.close()
  console.log(`\n${fails.length === 0 ? '✅ 全部通过' : `❌ ${fails.length} 条断言失败`}: ${fails.join(' | ')}`)
  cleanup()
  process.exit(fails.length === 0 ? 0 : 1)
}

main().catch((e) => {
  if (isPrecondition(e)) { cleanup(); process.exit(2) }
  console.error('  ❌ E2E 失败：', e)
  cleanup()
  process.exit(1)
})
