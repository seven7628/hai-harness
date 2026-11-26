#!/usr/bin/env node
// 办公三件套渲染器（docx / pptx / xlsx）的浏览器级回归：真实夹具、真实渲染库、真实 DOM。
//
// 为什么需要它（单测证明不了的部分）：
//   · docx-preview 是不是真的把 OOXML 排成了页面（而不是空白容器）；
//   · pptxviewjs 是不是真的把幻灯片画到了 canvas（而不是一张全白画布）；
//   · SheetJS 的表格是不是真的进了 DOM、工作表能不能切；
//   · 三者共用的状态壳（读取中 / 失败 / 重试 / 用完整应用打开）是否按注册表挂载。
// 这些失败在单元测试里都表现为「函数返回了」，在用户那里却是**一块空白**。
//
// 夹具为什么是 `.fixture` 后缀：仓库根 `.gitignore` 把 *.docx/*.pptx 当生成物忽略；
// 测试输入用 `.fixture` 入库，运行时复制成真实扩展名（见 e2e/fixtures/office/README.md）。
//
// 用法：cd desktop/app && node e2e/verify_office_renderers.mjs
// 可选 HAI_E2E_SHOTS=/tmp/xxx 留截图。
// 退出码：0 通过 / 1 断言失败 / 2 前置不满足（vite 起不来 / 端口被占）。
import { chromium } from 'playwright'
import { spawn } from 'node:child_process'
import fs from 'node:fs'
import path from 'node:path'
import { fileURLToPath } from 'node:url'
import { freePort, isPrecondition, waitProbePage } from './_serve.mjs'

const APP = path.resolve(path.dirname(fileURLToPath(import.meta.url)), '..')
const FIXTURES = path.join(APP, 'e2e', 'fixtures', 'office')
const PROBE_DIR = path.join(APP, 'e2e', '_officeprobe_run')
const SHOT_DIR = process.env.HAI_E2E_SHOTS || ''

let pass = 0
const ok = (m) => { pass++; console.log(`  ✅ ${m}`) }
const assert = (cond, m) => { if (!cond) throw new Error(`断言失败: ${m}`); ok(m) }

function writeProbe() {
  fs.mkdirSync(path.join(PROBE_DIR, 'samples'), { recursive: true })
  for (const name of ['sample.docx', 'sample.pptx', 'sample.xlsx']) {
    // .fixture → 真实扩展名：渲染库按扩展名/MIME 判格式，不能让它们看到 .fixture。
    fs.copyFileSync(path.join(FIXTURES, name + '.fixture'), path.join(PROBE_DIR, 'samples', name))
  }
  fs.writeFileSync(path.join(PROBE_DIR, 'index.html'),
    '<!doctype html><html lang="zh" data-theme="ink" data-skin="runtime"><head><meta charset="utf-8"><title>office renderers probe</title></head>'
    + '<body><div id="root"></div><script type="module" src="./main.tsx"></script></body></html>')
  fs.writeFileSync(path.join(PROBE_DIR, 'main.tsx'), `
import { createRoot } from 'react-dom/client'
import { PreviewHost } from '../../src/surfaces/preview/PreviewHost'
import { fileRefOf, setDependencyStatus } from '../../src/surfaces/preview/registry'
import { getTransport } from '../../src/transport'
import '../../src/index.css'

const SAMPLES = [
  { path: '/probe/sample.docx', name: 'sample.docx', mime: 'application/vnd.openxmlformats-officedocument.wordprocessingml.document' },
  { path: '/probe/sample.pptx', name: 'sample.pptx', mime: 'application/vnd.openxmlformats-officedocument.presentationml.presentation' },
  { path: '/probe/sample.xlsx', name: 'sample.xlsx', mime: 'application/vnd.openxmlformats-officedocument.spreadsheetml.sheet' },
]
const cache = new Map<string, string>()
async function dataUrlFor(name: string, mime: string): Promise<string> {
  const hit = cache.get(name)
  if (hit) return hit
  const bytes = new Uint8Array(await (await fetch('./samples/' + name)).arrayBuffer())
  let bin = ''
  for (let i = 0; i < bytes.length; i += 0x8000) bin += String.fromCharCode(...bytes.subarray(i, i + 0x8000))
  const url = 'data:' + mime + ';base64,' + btoa(bin)
  cache.set(name, url)
  return url
}
// 浏览器里没有主进程：替换 mock transport 的字节通道。只替换这一个方法，其余能力保持
// 与真实浏览器预览一致（office 渲染器只认 fsReadBinary）。
const transport = getTransport() as unknown as { fsReadBinary?: unknown }
transport.fsReadBinary = async (req: { path: string }) => {
  const s = SAMPLES.find((x) => req.path.endsWith(x.name))!
  return { ok: true, dataUrl: await dataUrlFor(s.name, s.mime), mime: s.mime }
}
setDependencyStatus('files', { ok: true })

function App() {
  return <div style={{ display: 'flex', flexDirection: 'column', gap: 12, padding: 12, width: 760 }}>
    {SAMPLES.map((s) => (
      <div key={s.path} data-pane={s.path} style={{ height: s.name.endsWith('.pptx') ? 560 : 480, border: '1px solid #444', display: 'flex', flexDirection: 'column' }}>
        <PreviewHost file={fileRefOf(s.path, 0, true)} content="" />
      </div>
    ))}
  </div>
}
createRoot(document.getElementById('root')!).render(<App />)
`)
  fs.writeFileSync(path.join(PROBE_DIR, 'vite.config.mts'), `
import { defineConfig } from 'vite'
import react from '@vitejs/plugin-react'
import path from 'path'
const APP = path.resolve(__dirname, '../..')
export default defineConfig({ root: APP, plugins: [react()], server: { fs: { allow: [APP] } } })
`)
}

async function main() {
  writeProbe()
  const PORT = await freePort()
  const server = spawn('node', [path.join(APP, 'node_modules', 'vite', 'bin', 'vite.js'), '--port', String(PORT), '--strictPort', '--config', path.join(PROBE_DIR, 'vite.config.mts')], { cwd: APP, stdio: ['ignore', 'pipe', 'pipe'] })
  let stderr = ''
  server.stderr.on('data', (d) => { stderr += d })
  const cleanup = () => {
    try { server.kill('SIGTERM') } catch { /* 已退出 */ }
    try { fs.rmSync(PROBE_DIR, { recursive: true, force: true }) } catch { /* 忽略 */ }
  }
  process.on('exit', cleanup)
  const url = `http://localhost:${PORT}/e2e/_officeprobe_run/index.html`
  try {
    await waitProbePage(url, { marker: '<title>office renderers probe</title>', child: server })
    const browser = await chromium.launch()
    try {
      const page = await browser.newPage({ viewport: { width: 820, height: 1120 }, deviceScaleFactor: 2 })
      const errors = []
      page.on('console', (m) => { if (m.type() === 'error') errors.push(m.text()) })
      page.on('pageerror', (e) => errors.push('pageerror: ' + e.message))
      await page.goto(url, { waitUntil: 'networkidle' })

      // ① 三个渲染器都按扩展名选中并进入 ready（不是 unavailable / failed）
      await page.waitForFunction(
        () => document.querySelectorAll('[data-office-state="ready"]').length === 3,
        null, { timeout: 60_000 },
      )
      ok('docx / pptx / xlsx 三个渲染器都挂载完成（ready）')
      const renderers = await page.$$eval('[data-renderer]', (els) => els.map((e) => e.getAttribute('data-renderer')))
      assert(renderers.join(',') === 'docx,pptx,xlsx', `注册表分派正确：${renderers.join(',')}`)

      // ② docx：真实页面 + 正文 + 表格 + 分页
      const docxPages = await page.$$eval('.pv-docx-host section.docx', (els) => els.length)
      assert(docxPages >= 2, `docx-preview 排出了 ${docxPages} 页（夹具含分页符）`)
      const docxText = await page.$eval('.pv-docx-host', (e) => e.innerText)
      assert(docxText.includes('HAI Office Preview') && docxText.includes('R2C2'), 'docx 正文与表格内容进入 DOM')
      assert((await page.$$eval('.pv-docx-host table td', (els) => els.length)) >= 9, 'docx 表格是真实 <table> 结构')

      // ③ pptx：页数 + canvas 真的画了东西（不是全白）
      assert(await page.getAttribute('[data-office-kind="pptx"]', 'data-office-total') === '3', 'pptx 读出 3 页')
      const canvas = await page.$eval('.pv-pptx-canvas', (c) => ({ w: c.width, h: c.height, cssW: c.clientWidth }))
      assert(canvas.w > 0 && canvas.h > 0 && canvas.cssW > 0, `canvas 有真实尺寸 ${canvas.w}×${canvas.h}`)
      const painted = await page.$eval('.pv-pptx-canvas', (c) => {
        const ctx = c.getContext('2d')
        const d = ctx.getImageData(0, 0, c.width, c.height).data
        let nonWhite = 0
        for (let i = 0; i < d.length; i += 4 * 97) if (d[i] < 245 || d[i + 1] < 245 || d[i + 2] < 245) nonWhite++
        return nonWhite
      })
      assert(painted > 20, `pptx canvas 有实际像素（采样非白点 ${painted}）`)
      await page.click('[data-office-kind="pptx"] .pv-pptx-nav button:nth-of-type(2)')
      await page.waitForTimeout(800)
      assert(await page.getAttribute('[data-office-kind="pptx"]', 'data-office-slide') === '1', 'pptx 下一页 → 第 2 页')

      // ④ xlsx：工作表、单元格、切表
      assert(await page.getAttribute('[data-office-kind="xlsx"]', 'data-office-sheets') === '2', 'xlsx 读出 2 个工作表')
      const cells = await page.$$eval('.pv-xlsx-table td', (els) => els.slice(0, 10).map((e) => e.textContent))
      assert(cells.includes('120,000') && cells.includes('12.0%'), `xlsx 值 + 数字格式进入 DOM（${cells.slice(0, 5).join(' / ')}）`)
      await page.click('.pv-xlsx-tab:nth-child(2)')
      await page.waitForTimeout(300)
      const sheet2 = await page.$eval('.pv-xlsx-table', (e) => e.innerText)
      assert(sheet2.includes('Second sheet'), 'xlsx 切到 Notes 工作表后内容更新')

      // ⑤ 亮色主题：渲染不因主题切换而消失
      await page.evaluate(() => document.documentElement.setAttribute('data-theme', 'paper'))
      await page.waitForTimeout(600)
      assert(await page.$$eval('.pv-docx-host section.docx', (els) => els.length) >= 2, '亮色主题下 docx 页面仍在')
      assert(await page.$$eval('.pv-xlsx-table td', (els) => els.length) > 0, '亮色主题下 xlsx 表格仍在')

      if (SHOT_DIR) {
        fs.mkdirSync(SHOT_DIR, { recursive: true })
        for (const kind of ['docx', 'pptx', 'xlsx']) {
          await page.locator(`.pv-office[data-office-kind="${kind}"]`).screenshot({ path: path.join(SHOT_DIR, `${kind}.png`) })
        }
      }
      assert(errors.length === 0, `console / page 无错误${errors.length ? `：${errors.slice(0, 3).join(' | ')}` : ''}`)
    } finally {
      await browser.close()
    }
  } catch (e) {
    if (isPrecondition(e)) {
      console.error(`\n⚠ 前置不满足：${e.message}`)
      if (stderr.trim()) console.error(stderr.trim().split('\n').slice(-8).join('\n'))
      process.exitCode = 2
      return
    }
    throw e
  } finally {
    // 必须在这里停掉 vite：只靠 process.on('exit') 的 cleanup 不够 —— 子进程还活着时
    // 事件循环不会退出，脚本会永远挂着（e2e 在 CI 上表现为超时而不是失败）。
    cleanup()
  }
}

main().then(() => {
  console.log(`\n办公渲染器 e2e：${pass} 项通过`)
}).catch((e) => {
  console.error(`\n❌ ${e.message}`)
  process.exitCode = 1
}).finally(() => {
  try { fs.rmSync(PROBE_DIR, { recursive: true, force: true }) } catch { /* 忽略 */ }
})
