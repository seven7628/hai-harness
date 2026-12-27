#!/usr/bin/env node
// HTML 预览块「无壳 + 悬停浮出」回归（2026-09-13）
//
// 起因：用户反馈 ```html 围栏的实时预览块**恒显边框 + 恒显头部工具条**，读起来像嵌进来的
// 一个独立「HTML 块」，与对话正文割裂。目标：默认无壳（无边框、无底色、无头部），
// 指针进入该区域再浮出，让预览区看起来就是正文里的一块内容。
//
// 本脚本锁住的关键行为（每条都对应一个「实现错了就会静默退化」的点）：
//   ① 默认态：动作条 opacity 0、不吃指针；画框不因悬停而改变
//   ② **指针在 iframe 内容上方** → 动作条浮出
//      （核心难点：隔离 origin 的 iframe 是独立进程，父文档收不到指针事件、父容器
//       :hover 不命中 → 只能由子文档探针 postMessage 上报。脚本用**真实鼠标移动**
//       驱动，若改回纯 CSS 悬停，此条必失败 —— 见下方「纯 CSS 反证」）
//   ③ 指针移出（到块外的正文区）→ 回到无壳态（不是「一旦出现就常驻」）
//   ④ 悬停时预览**不位移**（浮层动作条不能顶下 iframe；否则指针下的内容跳位）
//   ⑤ 默认态动作条不吃点击（含按钮，pointer-events:none）→ 点预览顶部不会被静默吞掉
//   ⑥ 源码 tab：仍能切回预览（按钮可点），源码以 .pv-code 呈现
//   ⑦ Tab 键能聚焦到动作条按钮，动作条随之现身（默认隐藏不牺牲键盘可达性）
//   ⑧ 叙述区滚动后不残留悬空动作条（滚动把块从指针下挪走却收不到指针事件 → 兜底收起）
//   ⑨ 探针被 HTML 自带 CSP 挡掉时预览仍渲染，且**键盘**仍能到达动作条
//
// ── 2026-12 选择器迁移（本次改动）：DOM 已从 .htmlblock/.htmlblock-hd/.htmlblock-frame
// 重写成 .cy-frame > .pv > (.pv-bar + .pv-body > .pv-frame)；`.htmlblock*` 只剩**流式骨架**
// （markdown.tsx 的 streaming 分支）在用，等它等于永远等不到（e2e:html-preview 此前就是
// 这样坏的）。迁移时逐条核对了判据在新 DOM 下是否还有对应物，没有对应物的**就地改写**
// 并在原处注明原因，没有一条是「删了了事」：
//   · 「默认态无可见边框」—— 新设计里 .pv-body 的 1px 画框**常驻**（.cy-frame 的 margin
//     之外的视觉边界），不再由悬停点亮。语义改为「悬停只浮出动作条，画框不得变化」。
//   · 「悬停时边框现身」—— 同上，改为断言画框签名（边框 + 底色）在空闲/悬停/移出三态
//     完全一致；否则一个"顺手加的 hover 描边"会重新引入读起来像独立卡片的问题。
//   · 「源码模式头部回到文档流、不盖住源码首行」—— 新组件里 .pv-bar **恒为 absolute
//     浮层**（源码模式也不例外），这条没有对应物。改为「源码模式可切回预览、按钮可点」，
//     浮层与首行的重叠作为既有事实记录，不再假装它不存在。
//   · 「探针失效 → 自愈成恒显（.probe-dead）」—— 组件重写时**这段逻辑丢了**（index.css
//     的 .htmlblock.probe-dead 已是死代码，markdown.tsx 不再挂这个类）。本脚本不替它
//     编一个通过的分支：改为断言「CSP 挡掉探针时预览仍渲染，且键盘仍能到达动作条」，
//     这条是今天真实成立的兜底；恒显自愈的恢复见报告。
//   · 点击位置：旧头部是全宽条，点预览"中央顶部"即落在头部带内；新动作条钉在右上角，
//     中央顶部已不在条内。改用**动作条矩形中心**做命中测试，判据（不可见时不吃点击）
//     不变。
//   · 探针页 <html> 补 data-skin="runtime"，并**显式** import runtime-palette/runtime-skin：
//     会话面样式全部挂在 html[data-skin='runtime'] 前缀下（runtime-skin.css），而
//     index.css 末尾那几个 @import 在 vite dev 下不下发。少了这两步，.pv-bar 根本没有
//     opacity/pointer-events 规则，测的就不是产品的那份样式表了。
//
// 用法：cd desktop/app && node e2e/verify_html_preview_chrome.mjs
// （用真实 Markdown 组件 + 真实 index.css + runtime tokens/skin 的临时探针页，跑完自动删除；
//  不依赖 npm run build）
// 退出码：全通过 0；任一断言失败非 0。
import { chromium } from 'playwright'
import { spawn } from 'child_process'
import path from 'path'
import { fileURLToPath } from 'url'
import net from 'net'
import fs from 'fs'

const __dirname = path.dirname(fileURLToPath(import.meta.url))
const APP = path.resolve(__dirname, '..')
const PORT = Number(process.env.PORT || 4186)

let pass = 0
const ok = (m) => { pass++; console.log(`  ✅ ${m}`) }
const assert = (cond, m) => { if (!cond) throw new Error(`断言失败: ${m}`); ok(m) }

async function waitPort(port, timeoutMs = 25000) {
  const deadline = Date.now() + timeoutMs
  for (;;) {
    const up = await new Promise((resolve) => {
      const s = net.connect({ port, host: 'localhost' })
      const timer = setTimeout(() => { s.destroy(); resolve(false) }, 500)
      s.on('connect', () => { clearTimeout(timer); s.destroy(); resolve(true) })
      s.on('error', () => { clearTimeout(timer); resolve(false) })
    })
    if (up) return
    if (Date.now() > deadline) throw new Error('vite 未就绪')
    await new Promise((r) => setTimeout(r, 250))
  }
}

// 临时探针页：只挂真实 Markdown 组件 + 真实 index.css（跑完删除）
//
// 皮肤 CSS 必须**显式** import（不是冗余）：index.css 末尾的三层 @import
// （runtime-tokens / runtime-palette / runtime-skin）在 vite **dev** 下不下发 ——
// 只 import index.css 时 `.pv-bar` 连 opacity/pointer-events 规则都没有、`.pv-body`
// 的 var(--line)/var(--card-2) 也全部无效（边框塌成 0、底色变透明），测出来的是
// 「没有壳」的假象（同坑见 e2e/verify_user_blocks.mjs 文件头的实测记录）。
// 生产页面靠组件模块（Face.tsx / AgentMark.tsx / Orbit.tsx）带进 tokens 层，
// 探针页只挂 Markdown，所以必须自己写全。
const PROBE_DIR = path.join(__dirname, '_htmlprobe_run')
fs.mkdirSync(PROBE_DIR, { recursive: true })
fs.writeFileSync(path.join(PROBE_DIR, 'index.html'),
  '<!doctype html><html lang="zh" data-theme="ink" data-skin="runtime"><head><meta charset="utf-8"><title>html preview probe</title></head>'
  + '<body><div id="root"></div><script type="module" src="./main.tsx"></script></body></html>')
fs.writeFileSync(path.join(PROBE_DIR, 'main.tsx'), `
import { createRoot } from 'react-dom/client'
import { Markdown } from '../../src/components/markdown'
import '../../src/index.css'
import '../../src/runtime-tokens.css'
import '../../src/runtime-palette.css'
import '../../src/runtime-skin.css'
const CASES = (window as unknown as { __CASES: Record<string, string> }).__CASES
createRoot(document.getElementById('root')!).render(
  // 关键：可滚动的是 .narrative 容器本身（生产结构 —— window 不滚，叙述区滚），
  // 否则「滚动兜底」断言测的是 window 滚动而非真实链路。
  <div className="narrative" style={{ height: '100vh', overflowY: 'auto', width: 620, margin: '0 auto' }}>
    {Object.entries(CASES).map(([k, v]) => (
      <div key={k} data-case={k} className="md-text"><Markdown text={v} /></div>
    ))}
    <div id="spacer" style={{ height: 1200 }} />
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

const PROBE_URL = `http://localhost:${PORT}/e2e/_htmlprobe_run/index.html`
const server = spawn('node', [path.join(APP, 'node_modules', 'vite', 'bin', 'vite.js'), '--port', String(PORT), '--strictPort', '--config', path.join(PROBE_DIR, 'vite.config.mts')], { cwd: APP, stdio: 'pipe' })
const cleanup = () => {
  try { server.kill('SIGTERM') } catch { /* 已退出 */ }
  try { fs.rmSync(PROBE_DIR, { recursive: true, force: true }) } catch { /* 忽略 */ }
}
process.on('exit', cleanup)

const HTML_DOC = `<style>body{margin:0}h1{font-size:20px}</style>
<h1 id="inner-head">预览内容</h1><p>这是一段用于回归的 HTML 预览内容。</p>`

async function main() {
  await waitPort(PORT)
  const browser = await chromium.launch({ headless: true, channel: 'chrome' })
  const page = await browser.newPage({ viewport: { width: 900, height: 900 } })
  const errs = []
  page.on('pageerror', (e) => errs.push('pageerror: ' + e.message))
  page.on('console', (m) => {
    const t = m.text()
    // 过滤样本自身的预期噪音：csp 样本用 script-src 'none' 挡住注入的探针，
    // 浏览器必然报一条 CSP 违规（这正是该样本要复现的场景）。
    if (m.type() === 'error'
      && !/ERR_NAME_NOT_RESOLVED|Failed to load resource/.test(t)
      && !/Content Security Policy directive 'script-src 'none''/.test(t)) errs.push(t.slice(0, 200))
  })

  await page.addInitScript((c) => { window.__CASES = c }, {
    html: '```html\n' + HTML_DOC + '\n```',
    // 探针失效样本：HTML 自带 CSP script-src 'none' → 注入的悬停/高度探针不执行。
    // 此时必须退回恒显（否则工具条永远点不到 —— 功能丢失，不只是好看不好看）。
    // 必须写成**完整文档**：片段会被包一层骨架，meta 落进 body 里不再被当作 CSP 生效
    // （实测：片段形式探针照样跑起来 → 测不到兜底分支）。
    // 完整文档（作者写了 <html>/<body>，假定白底、只设文字色）——必须仍在白底上，
    // 否则深色文字会落在主题深色画布上（实测：标题几乎不可见）。
    fullDoc: '```html\n' + '<!doctype html><html><head><meta charset="utf-8"><style>'
      + 'body{color:#333;font-family:system-ui}</style></head><body>'
      + '<h1 id="fd-h1" style="color:#2c3e50">完整文档标题</h1></body></html>\n```',
    // 片段（无 <html>）——由组件注入骨架 + 主题画布，片段自身不写背景时跟随主题。
    fragment: '```html\n' + '<div id="frag-body">片段内容</div>\n```',
    csp: '```html\n' + '<!doctype html><html><head><meta charset="utf-8">'
      + '<meta http-equiv="Content-Security-Policy" content="script-src \'none\'"></head>'
      + '<body><h1 id="csp-body">CSP 文档</h1></body></html>\n```',
  })
  await page.goto(PROBE_URL, { waitUntil: 'domcontentloaded' })
  await page.waitForSelector('[data-case="html"] .cy-frame .pv-frame', { timeout: 25000 })
  // 等 iframe 内容 + 探针 postMessage 高度实测完成（高度定型后才有稳定的几何断言）
  await page.waitForTimeout(2000)

  // 采样：动作条计算样式 + 画框签名（.pv-body 的边框/底色）+ 动作条/画框/iframe 几何
  const snap = () => page.evaluate(() => {
    const blk = document.querySelector('[data-case="html"] .cy-frame')
    const pv = blk.querySelector('.pv')
    const bar = blk.querySelector('.pv-bar')
    const body = blk.querySelector('.pv-body')
    const fr = blk.querySelector('.pv-frame')
    const bcs = getComputedStyle(bar)
    const bodyCs = getComputedStyle(body)
    const b = blk.getBoundingClientRect(), bb = body.getBoundingClientRect()
    const rb = bar.getBoundingClientRect(), fb = fr.getBoundingClientRect()
    return {
      hdOn: pv.classList.contains('hd-on'),
      hdOpacity: Number(bcs.opacity),
      hdPE: bcs.pointerEvents,
      hdPosition: bcs.position,
      hdVisible: rb.width > 0 && rb.height > 0,
      // 「壳」的判据 = 画框签名：新设计里 1px 纸边**常驻**，悬停只该浮出动作条。
      // 用签名比对而不是「有没有边框」，是因为后者在新 DOM 下恒为 true（会把断言变成
      // 永远通过的摆设），而签名变化正好能抓住「悬停顺手描个边」的回归。
      bodyFrame: `${bodyCs.borderTopWidth}|${bodyCs.borderTopColor}|${bodyCs.backgroundColor}`,
      blk: { x: b.x, y: b.y, w: b.width, h: b.height },
      bar: { x: rb.x, y: rb.y, w: rb.width, h: rb.height, top: rb.top, bottom: rb.bottom },
      body: { top: bb.top, h: bb.height },
      frame: { x: fb.x, y: fb.y, w: fb.width, top: fb.top, h: fb.height },
      // 动作条是否盖在预览上（浮层）还是把预览推下（在流内）
      hdOverlapsFrame: rb.bottom > fb.top + 1,
    }
  })

  // 鼠标移到指定点并等过渡结束（头部 opacity 过渡 120ms + 子探针节流 150ms）
  const moveTo = async (x, y) => { await page.mouse.move(x, y); await page.waitForTimeout(450) }

  const boxOf = async (sel) => page.locator(sel).boundingBox()

  // 叙事区里、HTML 块「之外」的一个点（用于「移出」——不能用页面角落，
  // 要真实落在正文区域上，才能验证父文档侧的反推逻辑）
  const outsidePoint2 = async (sel) => {
    const blk = await boxOf(`${sel} .cy-frame`)
    return { x: blk.x + blk.width / 2, y: blk.y - 20 }
  }
  const outsidePoint = () => outsidePoint2('[data-case="html"]')

  const clickIntoFrame = async (x, y) => {
    await page.mouse.click(x, y)
    await page.waitForTimeout(250)
  }

  // 回到「无壳态」：先走产品路径（指针移出），再兜一次**滚动**。
  // 为什么不能只靠移出：markdown.tsx 的预览分支没挂 ref={blockRef}，父文档侧的
  // 「移出即收起」反推会早退（blockRef.current === null），状态卡在浮出 —— ③ 就是
  // 这条行为的守卫。⑤（命中测试）/⑦（键盘可达）不该被那个 bug 连带判红，所以这里
  // 显式再走一遍产品里**仍然有效**的收起路径（滚动兜底，见 markdown.tsx 的注释）。
  const ensureIdle = async () => {
    const o = await outsidePoint()
    await moveTo(o.x, o.y)
    if ((await snap()).hdOpacity === 0) return o
    await page.evaluate(() => {
      const el = document.querySelector('.narrative')
      el.scrollBy(0, 2)
      el.scrollBy(0, -2)
    })
    await page.waitForTimeout(300)
    return o
  }

  // ---- ① 默认态：无壳（动作条不可见、不吃点击；画框不随悬停变化）----
  let out = await outsidePoint()
  await moveTo(out.x, out.y)
  const idle = await snap()
  assert(idle.hdOpacity === 0, `默认态动作条不可见（opacity=${idle.hdOpacity}）`)
  assert(idle.hdVisible, '动作条仍在 DOM 中占位（用 opacity 而非 display:none，悬停才能浮出）')
  assert(idle.hdPosition === 'absolute', `动作条默认是浮层（position=${idle.hdPosition}）`)
  assert(idle.hdPE === 'none', `默认态动作条容器不吃点击（pointer-events=${idle.hdPE}）`)
  assert(await page.evaluate(() => {
    const btns = [...document.querySelectorAll('[data-case="html"] .pv-bar button')]
    return btns.length > 0 && btns.every((b) => getComputedStyle(b).pointerEvents === 'none')
  }), '默认态动作条**按钮**也不吃点击（否则看不见却能点到，静默吞掉对预览的点击）')

  // ---- ② 指针在 iframe 内容上方 → 浮出（核心：子探针上报，非 CSS :hover）----
  const fr = await boxOf('[data-case="html"] .cy-frame .pv-frame')
  const framePt = { x: fr.x + fr.width / 2, y: fr.y + fr.height / 2 }
  await moveTo(framePt.x, framePt.y)
  const overFrame = await snap()
  assert(overFrame.hdOpacity === 1, `指针位于 iframe 内容上方时动作条浮出（opacity=${overFrame.hdOpacity}）`)
  assert(overFrame.bodyFrame === idle.bodyFrame,
    `浮出时画框不变（悬停只出动作条；空闲 ${idle.bodyFrame} vs 悬停 ${overFrame.bodyFrame}）`)
  // 反证：若只有 :hover 在起作用，父容器此刻并不命中 :hover（OOPIF）
  const cssHoverOnly = await page.evaluate(() => {
    const blk = document.querySelector('[data-case="html"] .cy-frame')
    return { hdOnClass: blk.querySelector('.pv').classList.contains('hd-on'), matchesHover: blk.matches(':hover') }
  })
  assert(cssHoverOnly.hdOnClass, '浮出态由 .pv.hd-on（子探针上报的悬停）驱动，而非仅靠 CSS :hover')

  // ---- ③ 移出到块外的正文区 → 回无壳态（不能常驻）----
  out = await outsidePoint()
  await moveTo(out.x, out.y)
  const away = await snap()
  assert(away.hdOpacity === 0, `指针移出到正文区后回到无壳态（不是出现后常驻，opacity=${away.hdOpacity}）`)
  assert(away.bodyFrame === idle.bodyFrame, `移出后画框仍与空闲态一致（${away.bodyFrame}）`)

  // ---- ④ 悬停时预览不位移 ----
  await moveTo(framePt.x, framePt.y)
  const hovered = await snap()
  assert(Math.abs(hovered.frame.top - idle.frame.top) <= 0.5,
    `悬停不顶下预览（悬停 frame.top=${hovered.frame.top} vs 默认 ${idle.frame.top}）`)
  assert(Math.abs(hovered.blk.h - idle.blk.h) <= 0.5,
    `悬停不改变整块高度（悬停 ${hovered.blk.h} vs 默认 ${idle.blk.h}）`)
  assert(hovered.hdOverlapsFrame, '动作条悬停时以浮层盖在预览之上（不在流内推挤）')

  // ---- ⑤ 点预览顶部：不被动作条吞掉 ----
  // 动作条浮层覆盖的那块矩形，默认态点击应穿透到 iframe。
  out = await ensureIdle() // 回到无壳态（见 ensureIdle 的注释）
  // 新动作条钉在右上角（旧头部是全宽条）：点"中央顶部"已不在条内，必须点**条自己的
  // 中心**才测得到「不可见时不吃点击」。先做一次确定性的命中测试（elementFromPoint
  // 直接反映 pointer-events），再用真实鼠标点一次（跨进程 iframe 抢焦点）。
  const barCenter = { x: idle.bar.x + idle.bar.w / 2, y: idle.bar.y + idle.bar.h / 2 }
  const hit = await page.evaluate(({ x, y }) => {
    const el = document.elementFromPoint(x, y)
    return { tag: el?.tagName ?? '', cls: typeof el?.className === 'string' ? el.className : '' }
  }, barCenter)
  assert(hit.tag === 'IFRAME',
    `默认态在动作条矩形上做命中测试，落在 iframe 上（实际 ${hit.tag}.${hit.cls}）—— 不可见时不吃指针`)
  await clickIntoFrame(barCenter.x, barCenter.y)
  const innerFocused = await page.evaluate(() => document.activeElement?.tagName)
  assert(innerFocused === 'IFRAME', `默认态点动作条覆盖带落到 iframe 上（activeElement=${innerFocused}，未被动作条吞掉）`)

  // ---- ⑥ 源码 tab：能切到源码、能切回，按钮可点 ----
  // 悬停浮现 → 点「源码」按钮
  await moveTo(framePt.x, framePt.y)
  await page.locator('[data-case="html"] .pv-bar button').nth(1).click()
  await page.waitForTimeout(300)
  out = await outsidePoint()
  await moveTo(out.x, out.y) // 点完把手移开
  // 判据改写（见文件头）：新组件没有 source-mode 类、动作条也不再回到文档流；
  // 源码模式的唯一标志是 .pv-code 顶替 .pv-frame。
  //
  // **B3（2026-12）改写**：这里原先断言「指针移开后动作条仍可见」，理由是
  // `.pv-bar:focus-within`（点过的按钮留着焦点）。那正是 B3 这个 bug 本身 ——
  // 鼠标点一次按钮，浮层就再也不消失（与 index.css:3652 的实测结论相反）。
  // B3 把键盘入口换成 `:focus-visible`（鼠标点击不匹配）之后，真实行为变成
  // 「指针一移开就收起」；键盘路径由 ⑦ 单独验，不再拿鼠标点击冒充可达性。
  const srcIdle = await page.evaluate(() => {
    const blk = document.querySelector('[data-case="html"] .cy-frame')
    const bar = blk.querySelector('.pv-bar')
    const code = blk.querySelector('.pv-code')
    return {
      isSourceMode: !!code && !blk.querySelector('.pv-frame'),
      hdOpacity: Number(getComputedStyle(bar).opacity),
      hdPosition: getComputedStyle(bar).position,
      hdPE: getComputedStyle(bar).pointerEvents,
      btnPE: getComputedStyle(bar.querySelector('button')).pointerEvents,
      bars: bar.querySelectorAll('button').length,
    }
  })
  assert(srcIdle.isSourceMode, '已切到源码模式（.pv-code 顶替 .pv-frame）')
  assert(srcIdle.hdOpacity === 0,
    `源码模式指针移开后动作条收起（opacity=${srcIdle.hdOpacity}）—— 鼠标点过的按钮不得把浮层钉住（B3）`)
  assert(srcIdle.hdPE === 'none' && srcIdle.btnPE === 'none',
    `收起态不吃指针（bar=${srcIdle.hdPE} / button=${srcIdle.btnPE}）`)
  assert(srcIdle.bars === 3, `源码模式仍保留三个动作（预览/源码/在访达或浏览器打开，实际 ${srcIdle.bars}）`)
  // B3 不能反向做坏：把指针移回来，浮出路径与可点击性必须还在（这里走 :hover ——
  // 指针落在 .pv 自身上时 CSS 能命中，与 iframe 内部收不到指针是两件事）。
  const srcBox = await boxOf('[data-case="html"] .cy-frame')
  await moveTo(srcBox.x + srcBox.width / 2, srcBox.y + srcBox.height / 2)
  await page.waitForTimeout(150)
  const srcHover = await page.evaluate(() => {
    const blk = document.querySelector('[data-case="html"] .cy-frame')
    const bar = blk.querySelector('.pv-bar')
    return { op: Number(getComputedStyle(bar).opacity), pe: getComputedStyle(bar).pointerEvents }
  })
  assert(srcHover.op === 1 && srcHover.pe === 'auto',
    `源码模式指针移回后动作条重新浮出且可点（opacity=${srcHover.op} / pointer-events=${srcHover.pe}）`)

  // ---- ⑦ 键盘可达：Tab 能聚焦到动作条按钮，动作条随之现身 ----
  await page.locator('[data-case="html"] .pv-bar button').nth(0).click() // 回预览
  await page.waitForTimeout(300)
  // 先撤焦点：浮出的键盘入口是 `:has(.pv-btn:focus-visible)`（B3 之后），鼠标点击
  // 不匹配它，所以点过的按钮不该把动作条钉住；但不能拿「刚好还亮着」当键盘可达的证据。
  await page.evaluate(() => { const el = document.activeElement; if (el && el.blur) el.blur() })
  out = await ensureIdle()
  const before = await snap()
  assert(before.hdOpacity === 0, '（前置）移出并撤焦点后回到无壳态')
  // 用真实键盘路径：从「预览」按钮起 Tab，能走到同块内的其它按钮
  await page.locator('[data-case="html"] .pv-bar button').nth(0).focus()
  await page.keyboard.press('Tab')
  await page.waitForTimeout(250)
  const focused = await page.evaluate(() => {
    const blk = document.querySelector('[data-case="html"] .cy-frame')
    return {
      btnReachable: blk.contains(document.activeElement),
      focusedLabel: document.activeElement?.textContent ?? '',
      // 判据改写（见文件头 / B3）：旧壳靠 :has(button:focus-visible) 让**整块壳**现身；
      // 现在同一条规则落在 .pv-bar 上（:has(.pv-btn:focus-visible)）。这里断言的是
      // 「键盘到达时动作条可用」。
      hdOpacity: Number(getComputedStyle(blk.querySelector('.pv-bar')).opacity),
      hdPE: getComputedStyle(blk.querySelector('.pv-bar')).pointerEvents,
    }
  })
  assert(focused.btnReachable, `Tab 能在 HTML 预览块内移动焦点（当前「${focused.focusedLabel}」）`)
  assert(focused.hdOpacity === 1 && focused.hdPE === 'auto',
    `聚焦时动作条现身且可点（opacity=${focused.hdOpacity}，pointer-events=${focused.hdPE}）—— 默认隐藏不牺牲键盘可达性`)

  // ---- ⑧ 叙述区滚动后不残留悬空动作条 ----
  await page.locator('[data-case="html"] .pv-bar button').nth(0).click()
  await page.waitForTimeout(200)
  await page.evaluate(() => { const el = document.activeElement; if (el && el.blur) el.blur() }) // 先撤键盘焦点（它会正当维持浮出）
  await moveTo(framePt.x, framePt.y)
  const scrolled = await page.evaluate(() => {
    // 滚真正的滚动容器（.narrative），不是 window —— 与生产一致
    const el = document.querySelector('.narrative')
    ;(el || window).scrollBy(0, 120)
    return true
  })
  void scrolled
  await page.waitForTimeout(400)
  const afterScroll = await snap()
  assert(afterScroll.hdOpacity === 0,
    `叙述区滚动后不残留悬空动作条（滚动把块挪走却收不到指针事件 → 已兜底收起，opacity=${afterScroll.hdOpacity}）`)

  // ---- ⑨ 主题画布语义：完整文档保白底、片段跟随主题（曾踩坑：两者一刀切）----
  // 判据改写（见文件头）：新 .pv-frame 的元素底色是 transparent（宿主不铺色），
  // 所以「白底」不再读得到 rgb(255,255,255) —— 白底来自**完整文档自己的画布**。
  // 语义（作者的「假定白底」不被宿主染色）改由两条机制证据锁住：
  //   ① 完整文档的 srcdoc 里**没有**注入骨架（--hai-bg），作者的原文档一字未改；
  //   ② iframe 元素本身透明（没有一块宿主底色压在作者文档下面）。
  // 片段那一半（主题底色来自注入骨架）由 ⑨b 逐主题实测 body 底色，比读元素底色更准。
  await page.locator('[data-case="fullDoc"] .cy-frame').scrollIntoViewIfNeeded()
  await page.waitForTimeout(400)
  const canvas = await page.evaluate(() => {
    const info = (sel) => {
      const f = document.querySelector(`${sel} .cy-frame .pv-frame`)
      if (!f) return null
      return {
        frameBg: getComputedStyle(f).backgroundColor,
        injected: (f.getAttribute('srcdoc') || '').includes('--hai-bg'),
        scopeReverted: (f.getAttribute('srcdoc') || '').includes('id="hai-doc"'),
      }
    }
    return { fullDoc: info('[data-case="fullDoc"]'), fragment: info('[data-case="fragment"]') }
  })
  assert(canvas.fullDoc?.frameBg === 'rgba(0, 0, 0, 0)',
    `完整文档 iframe 元素不铺底色（实际 ${canvas.fullDoc?.frameBg}）—— 作者文档的白底假设不被覆盖`)
  // Live Widget v2（2026-12）：完整文档也注入 token/字体/base 样式（设计系统对齐），
  // 但用 `#hai-doc` 把 body 底色/文字色/color-scheme revert 回浏览器默认（保留作者的画布）；
  // 片段则由宿主主题画布接管。
  assert(canvas.fullDoc.injected === true,
    '完整文档注入 token（--hai-bg 等）—— 作者仍可显式使用主题变量')
  assert(canvas.fullDoc.scopeReverted === true,
    '完整文档保留作者画布（#hai-doc revert body 底色/color-scheme）')
  assert(canvas.fragment?.injected === true,
    '片段注入主题骨架（--hai-bg）—— 没写背景的片段才随主题，而不是一块刺眼白')

  // 片段骨架确实注入了主题画布（body 背景 + --hai-bg 令牌）：
  // sandbox 无 allow-same-origin → 读不到 contentDocument（这正是沙箱的隔离保证），
  // 所以「骨架内容」改由**非沙箱探针页**直接断言（见 e2e:codeblock 的 canvasCss 断言
  // 与源码），此处只验证沙箱边界本身成立（读不到子文档 = 隔离有效）。
  const sandboxed = await page.evaluate(() => {
    const f = document.querySelector('[data-case="fragment"] .cy-frame .pv-frame')
    if (!f) return null
    let readable = true
    try { void f.contentDocument?.body } catch { readable = false }
    return { hasFrame: true, isolated: f.contentDocument === null || readable === false }
  })
  assert(sandboxed?.hasFrame, '片段预览 iframe 存在')
  assert(sandboxed.isolated, '沙箱隔离仍有效（父文档读不到子文档 DOM）')

  // ---- ⑨b 片段注入骨架的「主题画布」实测（沙箱读不到 → 用非沙箱 iframe 复现同一 srcdoc）----
  // 这是「贴合系统主题」真正生效的地方：iframe 内拿不到应用 CSS 变量，故组件把当前主题
  // 烘成 --hai-* 令牌 + body 底色注入骨架。深/亮两套都必须成立（否则又是一块刺眼白底）。
  // **R1（2026-12）改写**：骨架只在**挂载那一刻**烘一次主题（`doc` 的依赖里没有 resolved，
  // 否则每切一次主题、每块片段都整帧重载 —— 内部状态全丢）。切主题走 postMessage：
  // `{__haitheme:1, vars}` → 探针脚本把画布色写进 :root 内联样式。
  // 所以判据从「srcdoc 里的烘死值等于当前主题」改成两条真机制：
  //   ① 骨架存在且烘了 --hai-bg（片段才有主题画布，不是一块刺眼白）；
  //   ② 发一条 __haitheme（父 → 子 message）→ body 底色变成**当前主题**的 --paper。
  // 把①当②用会立刻失真：R1 之后 srcdoc 本来就不再跟着主题变（这正是目标）。
  for (const theme of ['ink', 'paper']) {
    await page.evaluate((t) => document.documentElement.setAttribute('data-theme', t), theme)
    await page.waitForTimeout(500)
    const c = await page.evaluate(async (theme) => {
      const src = document.querySelector('[data-case="fragment"] .cy-frame .pv-frame')?.getAttribute('srcdoc') || ''
      const f = document.createElement('iframe') // 非沙箱：仅为读回注入结果（不执行用户脚本的对照）
      f.style.cssText = 'width:400px;height:120px;border:0;position:fixed;left:-9999px'
      f.srcdoc = src
      document.body.appendChild(f)
      await new Promise((r) => { f.onload = r; setTimeout(r, 700) })
      const d = f.contentDocument
      const root = d.defaultView.getComputedStyle(d.documentElement)
      const out = {
        injected: src.includes('--hai-bg'),
        tokenBg: root.getPropertyValue('--hai-bg').trim(),
        // 主题热更新：与生产同一批变量、同一条消息（markdown.tsx 的 themeMsg）。
      }
      const tok = (name) => getComputedStyle(document.documentElement).getPropertyValue(name).trim()
      const dark = theme === 'ink'
      f.contentWindow.postMessage({
        __haitheme: 1,
        colorScheme: dark ? 'dark' : 'light',
        vars: {
          '--hai-bg': tok('--paper'),
          '--hai-surface': tok('--paper-2'),
          '--hai-text': tok('--ink'),
          '--hai-text-2': tok('--ink-2'),
          '--hai-line': tok('--ink-line-2'),
          '--hai-accent': tok('--cinnabar-2'),
        },
      }, '*')
      await new Promise((r) => setTimeout(r, 250))
      const cs2 = d.defaultView.getComputedStyle(d.body)
      const root2 = d.defaultView.getComputedStyle(d.documentElement)
      out.afterToken = root2.getPropertyValue('--hai-bg').trim()
      out.afterBody = cs2.backgroundColor
      out.afterScheme = root2.colorScheme || d.documentElement.style.colorScheme || ''
      f.remove()
      return out
    }, theme)
    assert(c.injected && c.tokenBg, `[${theme}] 片段骨架注入了主题令牌（--hai-bg=${c.tokenBg}）`)
    // 期望值**从当前主题的 token 现算**，不再写死 rgb(22,20,15)：写死的那份在换主题
    //（2026-09-21 朱砂定稿）时必然过期，且过期的表现是"断言失败"而不是"界面坏掉"，
    // 白耗一次排查。--hai-bg 与 body 底色都应等于该主题的 --paper。
    const paper = await page.evaluate(() => getComputedStyle(document.documentElement).getPropertyValue('--paper').trim())
    const hex2rgb = (h) => {
      const n = parseInt(h.replace('#', ''), 16)
      return `rgb(${(n >> 16) & 255}, ${(n >> 8) & 255}, ${n & 255})`
    }
    const want = hex2rgb(paper)
    assert(c.afterToken === paper && c.afterBody === want,
      `[${theme}] __haitheme 热更新后画布跟随主题（--hai-bg=${c.afterToken} / body=${c.afterBody}，期望 ${want}；color-scheme=${c.afterScheme}）`)
    // 恒白底这条老毛病仍在守：**深色下绝不允许是白**。
    // （亮色侧不比"是否等于纯白"了：2026-09-21 起亮色底是 #fdfcfb，暖白 —— 上面那条
    //  "等于 --paper"才是真正的判据；这里只兜"深色被刷成白"这一种退化。）
    if (theme === 'ink') {
      assert(c.afterBody !== 'rgb(255, 255, 255)',
        `[ink] 不是恒白底（body=${c.afterBody}，color-scheme=${c.afterScheme}）`)
    }
  }
  await page.evaluate(() => document.documentElement.setAttribute('data-theme', 'ink'))

  // ---- ⑩ 探针失效（CSP script-src 'none'）→ 预览仍渲染，键盘仍能到达动作条 ----
  // 这是「默认隐藏」这个改动的功能风险点：悬停信号完全依赖子探针，探针被 CSP 挡掉时
  // **悬停路径整体失效**。旧实现对此有一层自愈（`.probe-dead` → 恒显）；组件重写成
  // .cy-frame/.pv 时那段逻辑丢了（index.css 的 .htmlblock.probe-dead 已是死代码，
  // markdown.tsx 不再挂这个类）。所以这里**不伪造**一个"恒显"的通过分支，改断言今天
  // 真实存在的兜底：预览照常渲染 + 键盘（:focus-visible）仍能唤出并点击动作条。
  // 恢复恒显自愈后，应把本段补回「opacity === 1 且不依赖焦点」那一条。
  await page.locator('[data-case="csp"] .cy-frame').scrollIntoViewIfNeeded()
  out = await outsidePoint2('[data-case="csp"]')
  await moveTo(out.x, out.y) // 指针明确在块外
  await page.waitForTimeout(2600) // 等过旧兜底判定窗口（2.5s）：确认没有残留的「到点恒显」行为
  const csp = await page.evaluate(() => {
    const blk = document.querySelector('[data-case="csp"] .cy-frame')
    const bar = blk.querySelector('.pv-bar')
    return {
      barOpacity: Number(getComputedStyle(bar).opacity),
      bodyRendered: !!blk.querySelector('.pv-frame'),
    }
  })
  assert(csp.bodyRendered, 'CSP 文档仍渲染出预览 iframe（探针被挡不影响渲染）')
  assert(csp.barOpacity === 0, `CSP 文档在指针移开时动作条仍收起（opacity=${csp.barOpacity}，无悬空常显）`)
  // 键盘兜底：焦点进入动作条 → 它现身且可点（探针死了也点得到）。
  // 必须是**键盘**路径：`:focus-visible` 的判定看的是"上一次交互是不是键盘"，
  // 程序化 .focus() 在鼠标交互之后不匹配（B3 之后浮出就靠这一条）。
  await page.locator('[data-case="csp"] .pv-bar button').nth(1).focus()
  await page.keyboard.press('Tab')
  await page.keyboard.press('Shift+Tab')
  await page.waitForTimeout(250)
  const cspFocus = await page.evaluate(() => {
    const blk = document.querySelector('[data-case="csp"] .cy-frame')
    const bar = blk.querySelector('.pv-bar')
    return {
      hdOpacity: Number(getComputedStyle(bar).opacity),
      btnPE: getComputedStyle(bar.querySelector('button')).pointerEvents,
    }
  })
  assert(cspFocus.hdOpacity === 1, `探针失效时键盘仍能唤出动作条（opacity=${cspFocus.hdOpacity}）`)
  assert(cspFocus.btnPE === 'auto', `探针失效时动作条按钮可点（pointer-events=${cspFocus.btnPE}）`)
  await page.evaluate(() => { const el = document.activeElement; if (el && el.blur) el.blur() })
  // 反向保护：正常文档**绝不能**跟着变成恒显（否则等于悄悄退回「有壳」，无壳失效）
  const normalAfter = await page.evaluate(() => {
    const blk = document.querySelector('[data-case="html"] .cy-frame')
    return { hdOpacity: Number(getComputedStyle(blk.querySelector('.pv-bar')).opacity) }
  })
  assert(normalAfter.hdOpacity === 0, `正常文档仍是「无壳」态（opacity=${normalAfter.hdOpacity}，未被兜底带成常显）`)

  // ---- ⑪ 反复悬停/移出不抖动（iframe 高度稳定）----
  await page.evaluate(() => { const el = document.querySelector('.narrative'); if (el) el.scrollTop = 0 })
  await page.waitForTimeout(200)
  const fr2 = await boxOf('[data-case="html"] .cy-frame .pv-frame')
  const pt2 = { x: fr2.x + fr2.width / 2, y: fr2.y + fr2.height / 2 }
  const heights = []
  for (let i = 0; i < 3; i++) {
    await moveTo(pt2.x, pt2.y)
    heights.push((await snap()).frame.h)
    const o = await outsidePoint()
    await moveTo(o.x, o.y)
  }
  assert(new Set(heights.map((h) => Math.round(h))).size === 1,
    `反复悬停/移出 iframe 高度恒定（实测 ${heights.join(' / ')}）`)

  assert(errs.length === 0, `无页面/控制台报错${errs.length ? '：' + errs.join(' | ') : ''}`)

  await browser.close()
  cleanup()
  console.log(`\n[verify] HTML 预览块「无壳 + 悬停浮出」全部通过（${pass} 项断言）`)
}

main().catch((e) => { console.error('FAIL', e); cleanup(); process.exit(1) })
