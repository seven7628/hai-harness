#!/usr/bin/env node
// 右栏编辑器的**代码面 + 语法高亮**回归（2026-11 用户报障「编辑文件的时候变黑了」）。
//
// 这条 e2e 锁的是两个在单测里看不见的事实：
//   ① 代码面底色是主题的 --code-block-bg（= --paper-3），不是 runtime 皮肤给**行内代码**
//      的 --code-bg 暖色底纹。后者铺到整块编辑区上，深色主题就是一块近黑的褐板，亮色
//      主题是一块橙板 —— 两种都会被读成「主题坏了」。
//   ② textarea 上面真的盖着一层 shiki 高亮（同一份代码主题设置），且滚动同步；
//      不是「把 textarea 的字设成透明然后什么都不画」。
//
// 另外锁住输入法路径：composition 期间高亮层让位、textarea 自己的文字可见 —— 否则中文
// 输入的过程字会被 color:transparent 一起藏掉。
//
// 用法：cd desktop/app && node e2e/verify_editor_highlight.mjs
// 可选 HAI_E2E_SHOTS=/tmp/xxx 留截图。
// 退出码：0 通过 / 1 断言失败 / 2 前置不满足。
import { chromium } from 'playwright'
import { spawn } from 'node:child_process'
import fs from 'node:fs'
import path from 'node:path'
import { fileURLToPath } from 'node:url'
import { freePort, isPrecondition, waitProbePage } from './_serve.mjs'

const APP = path.resolve(path.dirname(fileURLToPath(import.meta.url)), '..')
const PROBE_DIR = path.join(APP, 'e2e', '_editorprobe_run')
const SHOT_DIR = process.env.HAI_E2E_SHOTS || ''

let pass = 0
const ok = (m) => { pass++; console.log(`  ✅ ${m}`) }
const assert = (cond, m) => { if (!cond) throw new Error(`断言失败: ${m}`); ok(m) }

function writeProbe() {
  fs.mkdirSync(PROBE_DIR, { recursive: true })
  fs.writeFileSync(path.join(PROBE_DIR, 'index.html'),
    '<!doctype html><html lang="zh" data-theme="ink" data-skin="runtime"><head><meta charset="utf-8"><title>editor highlight probe</title></head>'
    + '<body><div id="root"></div><script type="module" src="./main.tsx"></script></body></html>')
  fs.writeFileSync(path.join(PROBE_DIR, 'main.tsx'), `
import { createRoot } from 'react-dom/client'
import { Editor } from '../../src/components/Editor'
import { PreviewHost } from '../../src/surfaces/preview/PreviewHost'
import { fileRefOf } from '../../src/surfaces/preview/registry'
import { useAppStore } from '../../src/store/useAppStore'
import '../../src/index.css'
import '../../src/runtime-tokens.css'

const GO_SAMPLE = [
  'package auth', '', 'import "errors"', '', '// 解析 Bearer header',
  '// 长行样例（宽度契约用）：这一行必须比编辑器容器宽得多，才能验出「长行被窄容器硬切」—— 所以这里继续把注释写长，长到 12px 等宽 + 中文字宽下也一定超过 700px，否则断言会在「刚好装得下」时假绿。',
  'func Parse(h string) (string, error) {', '\\tif h == "" {',
  '\\t\\treturn "", errors.New("unauthorized")', '\\t}', '\\treturn h, nil', '}', '',
].join('\\n')

void useAppStore.getState().start('/mock/workspace')
useAppStore.setState({ workspace: '/mock/workspace', rightExpanded: true, settings: { editor: true } as never })
const tab = { id: 't1', kind: 'file', path: '/mock/workspace/auth.go', mode: 'edit' } as never
createRoot(document.getElementById('root')!).render(
  // 纵向排：两块各 760px。早期版本是横向两块 760 塞进 820 视口 —— 两块一起被挤成
  // 几十像素，几何断言于是在「全都 0」上假绿（宽度契约必须能真的量到 740）。
  <div style={{ height: '100vh', display: 'flex', flexDirection: 'column', padding: 12, gap: 12 }}>
    {/* 真实宿主形状：RightPanel 给编辑标签的就是 .right-body.file-mode（flex row）。
        以前这里是个手写的 column 容器，于是「编辑器在 flex row 里按内容收缩」这个
        宽度契约缺陷在 e2e 里永远不可见（见 ⑦ 的断言）。 */}
    <div data-pane="real" className="right-body file-mode" style={{ width: 760, height: 520, flex: '0 0 auto', border: '1px solid #555', boxSizing: 'border-box' }}>
      <Editor tab={tab} />
    </div>
    <div data-pane="preview" style={{ width: 760, height: 360, flex: '0 0 auto', border: '1px solid #555', boxSizing: 'border-box', display: 'flex', flexDirection: 'column' }}>
      <PreviewHost file={fileRefOf('/mock/workspace/auth.go', GO_SAMPLE.length)} content={GO_SAMPLE} />
    </div>
  </div>,
)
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
  const url = `http://localhost:${PORT}/e2e/_editorprobe_run/index.html`
  try {
    await waitProbePage(url, { marker: '<title>editor highlight probe</title>', child: server })
    const browser = await chromium.launch()
    try {
      const page = await browser.newPage({ viewport: { width: 820, height: 620 }, deviceScaleFactor: 2 })
      const errors = []
      page.on('console', (m) => { if (m.type() === 'error') errors.push(m.text()) })
      page.on('pageerror', (e) => errors.push('pageerror: ' + e.message))
      await page.goto(url, { waitUntil: 'networkidle' })
      try {
        await page.waitForSelector('.editor-hl .shiki', { timeout: 30_000 })
      } catch (e) {
        // 编译失败时 overlay 在 shadow DOM 里，pageerror 只有一条 500 —— 把真实原因打出来，
        // 否则这条 e2e 失败时只会看到「等选择器超时」。
        console.error('页面错误：', errors)
        console.error('Vite 错误：', await page.evaluate(() => document.querySelector('vite-error-overlay')?.shadowRoot?.textContent?.slice(0, 3000) ?? 'no overlay'))
        throw e
      }
      await page.waitForTimeout(900)

      // ① 底板 = 主题凹陷层（--paper-3），不是透明/暖色行内代码底纹
      const themePaper3 = await page.evaluate(() => {
        const d = document.createElement('div')
        d.style.background = 'var(--paper-3)'
        document.body.appendChild(d)
        const c = getComputedStyle(d).backgroundColor
        d.remove()
        return c
      })
      const bodyBg = await page.$eval('.editor-body', (e) => getComputedStyle(e).backgroundColor)
      assert(bodyBg === themePaper3, `编辑器底色 = --paper-3（${bodyBg}）——不是 --code-bg 的暖色底纹`)
      assert(bodyBg !== 'rgba(0, 0, 0, 0)' && bodyBg !== 'transparent', '编辑器底色不透明（不会透出下层变成黑块）')
      // 同一个 token 也服务「最终文件/预览」的 .fp-code（用户报障的另一半）。
      await page.waitForSelector('[data-pane="preview"] .fp-code .shiki', { timeout: 30_000 })
      const fpBg = await page.$eval('[data-pane="preview"] .fp-code', (e) => getComputedStyle(e).backgroundColor)
      assert(fpBg === themePaper3, `.fp-code 底色 = --paper-3（${fpBg}）`)
      const gutterBg = await page.$eval('[data-pane="preview"] .fp-code .fp-ln', (e) => getComputedStyle(e).backgroundColor)
      assert(gutterBg === themePaper3, '.fp-code 行号列与代码面同底色（横滚不穿帮）')

      // ② 高亮层真的存在，且不是单色（至少 2 种语法色）
      const colors = await page.$$eval('.editor-hl .shiki span', (els) => [...new Set(els.map((e) => getComputedStyle(e).color))])
      assert(colors.length >= 2, `shiki 语法色生效（${colors.length} 种颜色）`)
      assert((await page.$eval('.editor-hl', (e) => e.innerText)).includes('package auth'), '高亮层内容是同一份代码')
      const areaColor = await page.$eval('.editor-area', (e) => getComputedStyle(e).color)
      assert(areaColor === 'rgba(0, 0, 0, 0)', 'textarea 文字透明（只留光标，避免与高亮层重影）')

      // ③ 代码主题跟随设置：深色主题下是高亮的 foreground，不是浏览器默认色
      const shikiColor = await page.$eval('.editor-hl .shiki', (e) => getComputedStyle(e).color)
      assert(shikiColor !== 'rgb(0, 0, 0)' && shikiColor !== 'rgb(240, 233, 228)', `高亮层前景来自代码主题（${shikiColor}）`)

      // ⑦ 宽度契约（2026-11 用户报障「编辑文件时长行看不全」的根因）：
      //    .right-body.file-mode 是 flex row，编辑器若不声明 flex 就会按**内容固有宽度**
      //    收缩成一条窄缝（textarea 默认 20 列 ≈ 150px）：长行在窄缝右边缘被硬切，
      //    右栏右侧留一条死白。这里量真几何，不看类名。
      // 先把一条**超长行**灌进编辑器（走真实输入路径：受控 textarea 的 onChange →
      // editorDocs.change → 高亮层重算）。样例里的 line 只在 PreviewHost 那侧，编辑器
      // 的内容来自 mock 的 file_open，不灌一条就量不到「长行」。
      const longLine = '// ' + 'long-line-width-contract-'.repeat(8) + 'END'
      await page.evaluate(async (text) => {
        const ta = document.querySelector('.editor-area')
        ta.focus()
        const setter = Object.getOwnPropertyDescriptor(HTMLTextAreaElement.prototype, 'value').set
        setter.call(ta, text)
        ta.dispatchEvent(new Event('input', { bubbles: true }))
      }, ['package auth', '', '// 贴进来的长行用于几何断言', longLine,
        ...Array.from({ length: 60 }, (_, i) => `// filler ${i + 1}`)].join('\n'))
      await page.waitForFunction(
        (needle) => (document.querySelector('.editor-hl')?.textContent || '').includes(needle),
        longLine.slice(0, 40),
        { timeout: 15_000 },
      )

      const layout = await page.evaluate(() => {
        const body = document.querySelector('[data-pane="real"]')
        const root = body.querySelector('.editor-root')
        const area = body.querySelector('.editor-area')
        const pre = body.querySelector('.editor-hl pre')
        const cs = getComputedStyle(body)
        const inner = body.clientWidth - parseFloat(cs.paddingLeft) - parseFloat(cs.paddingRight)
        return {
          inner: Math.round(inner),
          root: Math.round(root.getBoundingClientRect().width),
          area: area.clientWidth,
          pre: pre.scrollWidth,
          areaScroll: area.scrollWidth,
          gutter: body.querySelector('.editor-gutter').getBoundingClientRect().width,
        }
      })
      // 先证明「这块面板真的宽」——否则 760/20 一起塌成 0 时，下面的相等断言会假绿。
      assert(layout.inner >= 700, `探针面板真的有宽度（右栏内容宽=${layout.inner}px）`)
      assert(Math.abs(layout.root - layout.inner) <= 1, `编辑器吃满右栏（root=${layout.root}px / 右栏内容宽=${layout.inner}px）`)
      assert(layout.area > 600, `正文区跟着吃满（area=${layout.area}px，行号栏=${Math.round(layout.gutter)}px）`)
      // 「长行看不全」的真正反面不是「一定要换行」，而是**能滚到**：textarea 自己
      // 有横向溢出（scrollWidth > clientWidth），高亮层按同一宽度铺开（pre 不窄于正文区）。
      assert(layout.areaScroll > layout.area + 200, `长行在正文区里是横向溢出可滚（scrollW=${layout.areaScroll} > clientW=${layout.area}）`)
      assert(layout.pre >= layout.areaScroll - 20, `高亮层跟着铺到同一宽度（pre=${layout.pre} / areaScroll=${layout.areaScroll}）`)

      if (SHOT_DIR) {
        fs.mkdirSync(SHOT_DIR, { recursive: true })
        await page.screenshot({ path: path.join(SHOT_DIR, 'editor-dark.png') })
      }

      // ④ 滚动同步（行号 / 高亮层 / textarea 三者同一条 scrollTop）
      await page.evaluate(() => { const a = document.querySelector('.editor-area'); a.scrollTop = 140; a.dispatchEvent(new Event('scroll')) })
      await page.waitForTimeout(150)
      const scroll = await page.evaluate(() => ({
        area: document.querySelector('.editor-area').scrollTop,
        hl: document.querySelector('.editor-hl').scrollTop,
        gutter: document.querySelector('.editor-gutter').scrollTop,
      }))
      assert(scroll.area > 0 && scroll.hl === scroll.area && scroll.gutter === scroll.area, `滚动同步：area=${scroll.area} hl=${scroll.hl} gutter=${scroll.gutter}`)

      // ⑤ 亮色主题：底板换成亮色 --paper-3，高亮仍在
      await page.evaluate(() => document.documentElement.setAttribute('data-theme', 'paper'))
      await page.waitForTimeout(600)
      const lightBg = await page.$eval('.editor-body', (e) => getComputedStyle(e).backgroundColor)
      const lightPaper3 = await page.evaluate(() => {
        const d = document.createElement('div')
        d.style.background = 'var(--paper-3)'
        document.body.appendChild(d)
        const c = getComputedStyle(d).backgroundColor
        d.remove()
        return c
      })
      assert(lightBg === lightPaper3 && lightBg !== bodyBg, `亮色主题底色跟随 --paper-3（${lightBg}）`)
      assert(await page.$$eval('.editor-hl .shiki span', (els) => els.length) > 10, '亮色主题下高亮层仍在')

      // ⑥ 输入法组合态：高亮层让位，textarea 文字可见
      await page.evaluate(() => {
        const a = document.querySelector('.editor-area')
        a.dispatchEvent(new CompositionEvent('compositionstart', { bubbles: true }))
      })
      await page.waitForTimeout(80)
      const composing = await page.evaluate(() => ({
        hlHidden: document.querySelector('.editor-hl').getAttribute('data-hidden'),
        areaColor: getComputedStyle(document.querySelector('.editor-area')).color,
        dataHl: document.querySelector('.editor-area').getAttribute('data-hl'),
      }))
      assert(composing.hlHidden === '1' && composing.dataHl === '0' && composing.areaColor !== 'rgba(0, 0, 0, 0)', '组合态：高亮层隐藏、textarea 文字恢复可见')
      await page.evaluate(() => document.querySelector('.editor-area').dispatchEvent(new CompositionEvent('compositionend', { bubbles: true })))
      await page.waitForTimeout(120)
      assert(await page.$eval('.editor-hl', (e) => e.getAttribute('data-hidden')) === '0', '组合结束后高亮层恢复')

      if (SHOT_DIR) await page.screenshot({ path: path.join(SHOT_DIR, 'editor-light.png') })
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
  console.log(`\n编辑器高亮 e2e：${pass} 项通过`)
}).catch((e) => {
  console.error(`\n❌ ${e.message}`)
  process.exitCode = 1
}).finally(() => {
  try { fs.rmSync(PROBE_DIR, { recursive: true, force: true }) } catch { /* 忽略 */ }
})
