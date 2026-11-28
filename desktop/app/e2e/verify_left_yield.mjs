#!/usr/bin/env node
// 右栏让位（右栏太宽 → 左栏自动收成图标条）的真浏览器验证。
//
// 为什么要 e2e：规则的纯逻辑有单测（src/lib/layout-test.ts），但「右栏占比」这个输入来自
// react-resizable-panels 的 onLayoutChanged —— 什么时候回调（拖拽中还是拖拽结束）、
// layout 百分比的分母是什么、collapse() 之后被收回来的空间怎么再分配，都只有真跑一遍
// 三栏布局才能确认。判据一旦搞错，规则就是**静默失效**（永远不触发 / 触发后立刻弹回）。
//
// 探针挂的是**生产同一份** useLeftYield + 真的 Group/Panel/Separator，只把 App 里的
// applyLeftPanelState / restoreLeftPanel 换成等价的两步（写镜像 + 命令式 expand/collapse
// + 下一帧回写核对）。所以本脚本钉住的是「接线 + 库行为」，不是一份照抄的复制品。
//
// 覆盖：
//   A 右栏程序化撑宽（rightSize / 内嵌 viewport 路径）达到 60% → 左栏收成 44px
//   B 收起后**不弹回**：左栏保持图标条，右栏也没被后续事件打回去
//   C 回落到 ≤52% → 左栏自动恢复展开
//   D 用户手动展开不被顶掉（右栏仍 ≥60% 时按 ⌘B 必须有效，不会 100ms 后又收）
//   E 左栏「固定」（pin）时达线也不收
//   F 休眠（Hub / 最大化）期间不动手；退出休眠按当前宽度重判（仍在宽区就补一次让位）
//   G 鼠标真拖「中|右」分隔条拉到 60% 以上 → 同样让位（用户路径，isUserInteraction=true）
//
// 用法：cd desktop/app && npm run e2e:left-yield
// 退出码：全通过 0；断言失败 1；前置不满足（探针服务起不来）2；缺浏览器 → E2E-SKIPPED、0。
import { chromium } from 'playwright'
import { spawn } from 'child_process'
import path from 'path'
import { fileURLToPath } from 'url'
import fs from 'fs'
import { exitCodeOf, isPrecondition, waitProbePage, freePort } from './_serve.mjs'

const __dirname = path.dirname(fileURLToPath(import.meta.url))
const APP = path.resolve(__dirname, '..')

let pass = 0
const ok = (m) => {
  pass++
  console.log(`  ✅ ${m}`)
}
const assert = (cond, m) => {
  if (!cond) throw new Error(`断言失败: ${m}`)
  ok(m)
}

const PROBE_MARKER = '<title>left yield probe</title>'
const PROBE_DIR = path.join(__dirname, '_leftyield_run')
fs.rmSync(PROBE_DIR, { recursive: true, force: true })
fs.mkdirSync(PROBE_DIR, { recursive: true })
fs.writeFileSync(
  path.join(PROBE_DIR, 'index.html'),
  '<!doctype html><html lang="zh" data-theme="ink"><head><meta charset="utf-8"><title>left yield probe</title></head>'
    + '<body><div id="root"></div><script type="module" src="./main.tsx"></script></body></html>',
)
// 探针 = 真三栏 + 真 useLeftYield。左栏 236/44、中栏 min 300、右栏 min 200/max 80% 与 App 一致，
// 否则「60% 到底能不能达到」会变成靠猜的（中栏 300px 下限就是右栏的上限来源）。
fs.writeFileSync(
  path.join(PROBE_DIR, 'main.tsx'),
  `
import { createRoot } from 'react-dom/client'
import { useCallback, useEffect, useState } from 'react'
import { Group, Panel, Separator, usePanelCallbackRef } from 'react-resizable-panels'
import { useLeftYield } from '../../src/lib/leftYield'
import '../../src/index.css'

const LEFT = 'left'
const RIGHT = 'right'

function Probe() {
  const leftRef = usePanelCallbackRef()
  const rightRef = usePanelCallbackRef()
  // 与 App 同源：leftCollapsed 是面板**真实**状态的镜像（库在空间不足时会拒绝 expand）。
  const [leftCollapsed, setLeftCollapsed] = useState(false)
  const [pinned, setPinned] = useState(false)
  const [suppressed, setSuppressed] = useState(false)

  const applyLeftPanelState = useCallback((collapsed: boolean) => setLeftCollapsed(collapsed), [])
  // App 的 restoreLeftPanel：store 可能已经是 true（库把面板收成 44px 时回写过），
  // 只改 state 不会触发面板 effect，必须自己 expand 并回写核对真实宽度。
  const restoreLeftPanel = useCallback((expanded: boolean): void => {
    setLeftCollapsed(!expanded)
    const h = leftRef[0]
    if (!h) return
    if (expanded && h.isCollapsed()) h.expand()
    if (!expanded && !h.isCollapsed()) h.collapse()
    requestAnimationFrame(() => applyLeftPanelState(h.isCollapsed()))
  }, [leftRef[0], applyLeftPanelState])
  const collapseLeft = useCallback(() => applyLeftPanelState(true), [applyLeftPanelState])
  const restoreLeft = useCallback(() => restoreLeftPanel(true), [restoreLeftPanel])
  // 与 App 同一份换算：右栏真实像素 ÷ 窗口宽（在 effect 阶段量，回调里还是旧宽度）。
  const measureRightPx = useCallback((): number => rightRef[0]?.getSize().inPixels ?? 0, [rightRef[0]])
  const note = useLeftYield({
    suppressed,
    pinned,
    leftExpanded: !leftCollapsed,
    rightPx: measureRightPx,
    collapse: collapseLeft,
    restore: restoreLeft,
  })

  // App 的「store 意图 → 命令式 collapse/expand」effect
  useEffect(() => {
    const h = leftRef[0]
    if (!h) return
    if (leftCollapsed && !h.isCollapsed()) h.collapse()
    if (!leftCollapsed && h.isCollapsed()) h.expand()
  }, [leftCollapsed, leftRef[0]])

  // 探针控制口：只做「用户会做的事」（展开/收起左栏、拖右栏、pin、进 Hub），不直接改规则状态。
  useEffect(() => {
    ;(window as unknown as { __probe: unknown }).__probe = {
      resizeRight: (v: string) => rightRef[0]?.resize(v),
      // 用户手动展开/收起左栏（App 里是 ⌘B / rail 按钮 → store.toggleLeft）
      toggleLeft: () => setLeftCollapsed((v) => !v),
      setPinned: (b: boolean) => setPinned(b),
      setSuppressed: (b: boolean) => setSuppressed(b),
    }
  }, [rightRef[0], leftRef[0]])

  return (
    <Group
      orientation="horizontal"
      className="main-group"
      style={{ height: '100vh' }}
      onLayoutChanged={() => note()}
    >
      <Panel
        id={LEFT}
        panelRef={leftRef[1]}
        collapsible
        collapsedSize={44}
        defaultSize={236}
        minSize={140}
        maxSize={360}
        onResize={(_size, _id, prev) => {
          if (!prev) return // 挂载首报不覆盖初始态（与 App 一致）
          const h = leftRef[0]
          if (h) applyLeftPanelState(h.isCollapsed())
        }}
      >
        <div className="probe-left" data-on={!leftCollapsed} style={{ overflow: 'hidden', height: '100%' }}>
          {leftCollapsed ? 'R' : '左栏'}
        </div>
      </Panel>
      <Separator className="resize-handle" />
      <Panel id="mid" minSize={300}>
        <div className="probe-mid" style={{ height: '100%' }}>中栏</div>
      </Panel>
      <Separator className="resize-handle" />
      <Panel
        id={RIGHT}
        panelRef={rightRef[1]}
        collapsible
        collapsedSize={44}
        defaultSize={360}
        minSize={200}
        maxSize="80%"
      >
        <div className="probe-right" style={{ height: '100%', overflow: 'hidden' }}>右栏</div>
      </Panel>
    </Group>
  )
}

createRoot(document.getElementById('root')!).render(<Probe />)
`,
)
fs.writeFileSync(
  path.join(PROBE_DIR, 'vite.config.mts'),
  `
import { defineConfig } from 'vite'
import react from '@vitejs/plugin-react'
import path from 'path'
const APP = path.resolve(__dirname, '../..')
export default defineConfig({ root: APP, plugins: [react()], server: { fs: { allow: [APP] } } })
`,
)

let server = null
const cleanup = () => {
  try {
    server?.kill('SIGTERM')
  } catch {
    /* 已退出 */
  }
  try {
    fs.rmSync(PROBE_DIR, { recursive: true, force: true })
  } catch {
    /* 忽略 */
  }
}

// 几何量：三栏真实像素 + 右栏占窗口百分比。判据与规则同源，但用的是 DOM（不是库给的 %），
// 这样「规则算的和眼睛看到的是不是一回事」也能对上。
const metrics = (page) => page.evaluate(() => {
  const panels = [...document.querySelectorAll('[data-panel]')]
  const w = (el) => Math.round(el.getBoundingClientRect().width)
  const right = w(panels[2])
  return {
    left: w(panels[0]),
    mid: w(panels[1]),
    right,
    win: window.innerWidth,
    share: Math.round((right / window.innerWidth) * 1000) / 10,
  }
})

const settle = async (page, ms = 250) => page.waitForTimeout(ms)

async function main() {
  const port = await freePort()
  const url = `http://localhost:${port}/e2e/_leftyield_run/index.html`
  server = spawn(
    'node',
    [path.join(APP, 'node_modules', 'vite', 'bin', 'vite.js'), '--port', String(port), '--strictPort', '--config', path.join(PROBE_DIR, 'vite.config.mts')],
    { cwd: APP, stdio: 'pipe' },
  )
  server.stderr.on('data', (d) => {
    const s = String(d)
    if (!/ready in|Local:|postcss/.test(s)) process.stderr.write(s)
  })
  await waitProbePage(url, { marker: PROBE_MARKER, probe: 'e2e:left-yield', child: server })

  let browser
  try {
    browser = await chromium.launch({ headless: true })
  } catch {
    let lastErr = ''
    for (const channel of ['chrome', 'msedge']) {
      try {
        browser = await chromium.launch({ headless: true, channel })
        break
      } catch (e) {
        lastErr = e instanceof Error ? e.message.split('\n')[0] : String(e)
      }
    }
    if (!browser) {
      console.log(`E2E-SKIPPED 缺浏览器环境：${lastErr}`)
      console.log('（安装 playwright chromium：npx playwright install chromium；或安装本机 Google Chrome）')
      cleanup()
      process.exit(0)
    }
  }

  // 视口 1440×900 = Electron 默认窗口（主进程 width:1440）。窗口再窄，中栏 300px 下限会让
  // 右栏根本到不了 60%（1280 下上限 57.9%），那验的就不是这条规则了。
  const page = await browser.newPage({ viewport: { width: 1440, height: 900 } })
  const errs = []
  page.on('pageerror', (e) => errs.push(String(e)))
  if (process.env.DBG) page.on('console', (m) => console.log('[page]', m.text()))
  await page.goto(url)
  await page.waitForSelector('.probe-right')
  await settle(page, 400)

  const start = await metrics(page)
  assert(start.left === 236 && start.right === 360, `初始三栏：左 ${start.left} / 右 ${start.right}`)
  assert(start.share < 60, `初始右栏占比 ${start.share}% 在阈值下（不出手）`)

  // ── A 程序化撑宽到 60% 以上 → 左栏让位（内嵌浏览器 viewport / rightSize 走的就是这条） ──
  await page.evaluate(() => window.__probe.resizeRight('70%'))
  await settle(page)
  const wide = await metrics(page)
  assert(wide.left === 44, `右栏 ${wide.share}% 时左栏收成图标条（${wide.left}px）`)
  assert(wide.share >= 60, `让位后右栏占比 ${wide.share}% 稳稳在线外`)

  // ── B 不弹回：再等几帧仍是图标条（规则没被后续 layout 事件反复触发） ──
  await settle(page, 500)
  const held = await metrics(page)
  assert(held.left === 44, '左栏稳定停在图标条（没有收/放抖动）')
  assert(held.right === wide.right, `右栏宽度没被后续事件改写（${held.right} = ${wide.right}）`)

  // ── C 用户手动展开不被顶掉（🔑 最容易被写错的一条） ──
  // 此刻右栏仍 ≥60%：按水平判会「立刻再收」，只有死区（Schmitt）才留得住。
  // 注意展开后可能是 **部分宽度**（140 而不是 236）：中栏 300px 下限 + 右栏不让宽，
  // 库按 allowPartialSize 给多少算多少 —— 这不是缺陷，只要没被收成 44 就算「展开成立」。
  await page.evaluate(() => window.__probe.toggleLeft())
  await settle(page, 600)
  const manual = await metrics(page)
  assert(manual.left > 44, `右栏 ${manual.share}%（>60%）时手动展开左栏保持展开（${manual.left}px，没被顶回 44）`)
  assert(
    (await page.$eval('.probe-left', (el) => el.getAttribute('data-on'))) === 'true',
    '左栏镜像与真实状态一致（data-on=true）',
  )

  // ── D 回落到 ≤52% 自动恢复；但「用户自己收的」永不自动恢复 ──
  await page.evaluate(() => window.__probe.resizeRight('40%'))
  await settle(page, 200)
  await page.evaluate(() => window.__probe.resizeRight('70%')) // 新的越线 → 规则收
  await settle(page)
  const relaid = await metrics(page)
  assert(relaid.left === 44, `再次达线 → 再次让位（右栏 ${relaid.share}%）`)
  await page.evaluate(() => window.__probe.resizeRight('40%'))
  await settle(page)
  const restored = await metrics(page)
  // 恢复回到「收起前的展开宽度」而不是写死 236：库 expand() 用的是记下来的 expanded 尺寸，
  // 上一次展开如果发生在右栏很大时只拿到部分宽度（见 C），这里就跟它一致。
  assert(
    restored.left === manual.left,
    `右栏回落到 ${restored.share}% → 左栏自动恢复到收起前的 ${manual.left}px（实得 ${restored.left}）`,
  )

  // 用户自己收：回落后不许自动弹开（auto 只能标记规则自己收的那次）
  await page.evaluate(() => window.__probe.toggleLeft())
  await settle(page, 200)
  await page.evaluate(() => window.__probe.resizeRight('70%'))
  await settle(page, 250)
  await page.evaluate(() => window.__probe.resizeRight('40%'))
  await settle(page)
  assert((await metrics(page)).left === 44, '用户自己收的左栏，右栏回落后仍收着（不自动恢复）')

  // ── E pin：固定后不自动折叠 ──
  await page.evaluate(() => window.__probe.toggleLeft()) // 先展开，pin 按钮在展开态
  await settle(page, 200)
  await page.evaluate(() => window.__probe.setPinned(true))
  await settle(page, 120)
  await page.evaluate(() => window.__probe.resizeRight('70%'))
  await settle(page)
  const pinned = await metrics(page)
  assert(pinned.left === manual.left, `固定（pin）时右栏 ${pinned.share}% 也不收左栏（仍是 ${pinned.left}px）`)
  await page.evaluate(() => window.__probe.setPinned(false))
  await settle(page, 150)

  // ── F 休眠（Hub / 最大化）：期间不动手；退出后按当前宽度重新判 ──
  await page.evaluate(() => window.__probe.resizeRight('40%'))
  await settle(page, 200)
  const calm = await metrics(page)
  await page.evaluate(() => { window.__probe.setSuppressed(true); window.__probe.resizeRight('70%') })
  await settle(page)
  const asleep = await metrics(page)
  assert(asleep.left === calm.left, `休眠期间右栏 ${asleep.share}% 不收左栏（仍是 ${asleep.left}px）`)
  await page.evaluate(() => window.__probe.setSuppressed(false))
  await settle(page, 400)
  assert(
    (await metrics(page)).left === 44,
    `退出休眠按当前宽度重判：右栏 ${asleep.share}% 仍在宽区 → 让位（不是延时补刀）`,
  )

  // ── G 鼠标真拖「中|右」分隔条拉到 60% 以上（用户路径，isUserInteraction=true） ──
  await page.evaluate(() => window.__probe.resizeRight('40%'))
  await settle(page, 200)
  const handles = await page.$$('.resize-handle')
  const box = await handles[1].boundingBox() // 0 = 左|中，1 = 中|右（与 JSX 顺序一致）
  if (!box) throw new Error('中|右 分隔条没有命中盒')
  const y = box.y + box.height / 2
  await page.mouse.move(box.x + box.width / 2, y)
  await page.mouse.down()
  // 左移 420px：中栏先到 300px 下限，右栏停在 ~62%（>60%）—— 不依赖像素级落点。
  for (let i = 1; i <= 12; i++) await page.mouse.move(box.x - (420 * i) / 12, y, { steps: 1 })
  const during = await metrics(page)
  assert(
    during.left === manual.left,
    `拖拽过程中不收左栏（松手后才动作，否则分隔条会被抽走；此刻 ${during.left}px）`,
  )
  await page.mouse.up()
  await settle(page, 400)
  const dragged = await metrics(page)
  assert(dragged.share >= 60, `拖拽把右栏拉到 ${dragged.share}%（≥60%）`)
  assert(dragged.left === 44, `鼠标拖拽达线后左栏同样让位（${dragged.left}px）`)

  assert(errs.length === 0, `无页面脚本错误（${errs.length ? errs.join(' | ') : 'clean'}）`)

  await browser.close()
  console.log(`\n✅ 右栏让位：${pass} 项全部通过`)
}

main()
  .then(() => {
    // 成功也必须显式退出：vite 子进程（stdio:'pipe'）持有事件循环。
    cleanup()
    process.exit(0)
  })
  .catch((e) => {
    const pre = isPrecondition(e)
    console.error(`\n${pre ? '⛔ 前置不满足（退出码 2，不是测试失败）' : '❌'} ` + (e?.message ?? e))
    cleanup()
    process.exit(exitCodeOf(e))
  })
