// 探针：**切换深/浅主题时，已经挂载的 widget iframe 会不会整帧重载。**
//
// 为什么量这个（docs/agentic-ui/20-perf.md §2.2 P2）：markdown.tsx 里 widget iframe 的
// srcDoc 走 `useMemo(..., [code, resolved])`，`resolved` 来自 `useResolvedTheme()`。
// 切主题 → resolved 变 → 每块 widget 的 srcDoc 都变 → iframe 整帧重载：填了一半的表单、
// 展开的折叠、滑块位置全丢，而且是 N 块**同时**重载。这不是性能优化项，是正确性问题。
//
// 目标（R1「主题走 postMessage，不重建 srcDoc」）：`frames_reloaded === 0`。
//
// **2026-12-14 现状：R1 已落地，本探针绿（`frames_reloaded=0`、原元素存活 8/8）。**
// 断言与测量口径**一行都没改** —— 这正是它存在的意义：仪器不迁就实现。
//
// 修复前（同一条命令，dev server，8 个 widget）：8 次重载、`切换后原元素存活 0/8`。
// 根因有两层，缺一不可（当时以为是 `parseMarkdown` 的 `dark` 缓存键，实测不是）：
//   ① **`components` 覆盖表每渲染新建一组箭头函数**（markdown.tsx 的 `code`/`pre`/
//      `img`/`a`/`table`）：React 按 type 身份决定复用，身份一变就整棵子树卸载重建 →
//      iframe 元素被换掉。修法：覆盖表进 `useMemo`（依赖只放值），并实测「切主题时
//      MarkdownBody 会重渲、覆盖表不再重算」。
//   ② 片段文档把主题烘进 `srcDoc`（`canvasCss(resolved)`）：元素身份修好之后它仍然
//      会让 srcdoc 变 → 整帧重载。修法：`doc` 的依赖去掉 `resolved`（首帧烘一次），
//      主题改走 `__haitheme` postMessage（在 iframe 内改写 :root 的内联变量）。
// 注意：本探针的 8 个 widget 都是**完整 `<html>` 文档**（不注入 canvasCss），所以它只
// 覆盖 ①；② 由 e2e/verify_html_preview_chrome.mjs 的 ⑨b（片段 + `__haitheme` 实测）
// 覆盖 —— 两条一起才算「切主题不重载」。
//
// 用法：
//   cd desktop/app && npx vite --port 5288 &
//   node lab/probe-widget-theme.mjs                 # 默认 8 个 widget
//   node lab/probe-widget-theme.mjs --blocks=12
//   LAB_URL=http://localhost:5173/ node lab/probe-widget-theme.mjs
//
// 输出：stdout 一行 JSON `{blocks, frames_reloaded, elapsed_ms}`（诊断走 stderr，
//       这样 `| jq` 之类不会被日志行污染）。
//   frames_reloaded = 计数窗口内**子 frame** 的导航次数（page.on('framenavigated')），
//   elapsed_ms      = `setTheme` 到 `<html data-theme>` 真的翻转的耗时；
//   之后仍然等满 1.5s，让重载事件落定再读数。
//
// 退出码：frames_reloaded === 0 且确实挂上了 widget → 0；否则 1。
//   「一个 widget 都没挂上」也算失败：0 次重载只有在**真的有 frame** 时才是好消息，
//   否则坏掉的仪器会伪装成一次通过（本项目最反感的失败形态）。
import { Browser } from './lib/browser.mjs'

const URL = process.env.LAB_URL || 'http://localhost:5288/'
const BLOCKS = Number((process.argv.find((a) => a.startsWith('--blocks=')) || '').split('=')[1] || 8)
const SETTLE_MS = 2000 // 挂载后的稳定窗口：等首帧 load、高度探针、字体全部落定
const AFTER_MS = 1500 // 切主题后等重载落定的窗口
const SID = 'widget-theme-1'

const wait = (ms) => new Promise((r) => setTimeout(r, ms))
const fail = (msg) => {
  process.stderr.write(`[probe-widget-theme] ${msg}\n`)
}

if (!Number.isFinite(BLOCKS) || BLOCKS < 1) {
  console.error('用法：node lab/probe-widget-theme.mjs [--blocks=8]（blocks 必须是正整数）')
  process.exit(1)
}

// 每个 widget 都带一点**只有活着才保留**的内部状态（输入框里的字 + 展开的折叠），
// 读数之外还能用肉眼确认「重载 = 状态丢」。探针本身不依赖这些元素。
function widgetFence(i) {
  return [
    '```html',
    '<!doctype html><html><body>',
    `<h3>widget ${i}</h3>`,
    `<label>填了一半 <input id="v" value="draft-${i}"></label>`,
    `<details open><summary>展开着的折叠</summary><p>内部状态 ${i}</p></details>`,
    '</body></html>',
    '```',
  ].join('\n')
}

// **一条消息，N 个 widget**（20-perf.md S3 的形态）：
// 分块的连续 assistant 块在简洁档会并进 Worked 盒子、只渲染最后一块 —— 那样量到的
// 不是「N 个 widget 同时重载」，而是「1 个」。同一个消息里的 N 个围栏才是 S3 的现场。
const cp = {
  schema_version: 1,
  blocks: [{
    kind: 'assistant',
    id: 1,
    text: `八个 widget：\n\n${Array.from({ length: BLOCKS }, (_, i) => widgetFence(i + 1)).join('\n\n---\n\n')}`,
    thinking: '',
  }],
  run_nodes: [],
  turns: [],
  usage: {},
}

/** 返回进程退出码：0 = 一次都没重载（R1 生效）；1 = 有重载 / 仪器无效 / 异常。 */
async function main() {
  const b = await Browser.launch({ width: 1280, height: 900 })
  try {
    const page = await b.newPage({ width: 1280, height: 900, reducedMotion: true })

    // 子 frame 的导航次数 = 浏览上下文真的重新加载了几次。
    // 只数子 frame：主 frame 的 framenavigated 是页面本身的导航，与 widget 无关。
    let navs = 0
    page.on('framenavigated', (f) => {
      if (f !== page.mainFrame()) navs++
    })

    const waitFor = async (fn, arg, label, timeout = 20_000, step = 100) => {
      const t0 = Date.now()
      while (Date.now() - t0 < timeout) {
        if (await page.eval(fn, arg)) return true
        await wait(step)
      }
      fail(`超时：${label}`)
      return false
    }

    const themeNow = () => page.eval(() => document.documentElement.getAttribute('data-theme'))
    const setTheme = (pref) => page.eval((p) => window.__store.getState().setTheme(p), pref)

    /** 让主题真的落到 <html data-theme>（'dark'→ink / 'light'→paper），返回是否成功。 */
    const ensureTheme = async (pref, want) => {
      for (let i = 0; i < 30; i++) {
        if ((await themeNow()) === want) return true
        await setTheme(pref)
        await wait(100)
      }
      return (await themeNow()) === want
    }

    await page.goto(URL, { settleMs: 3000 })
    // 找不到就说明「仪器没接上」，不是探针结论 —— 说清是哪一种，别让人猜。
    if (!(await waitFor(() => !!window.__store && !!window.__hydrate, undefined, 'dev 钩子 __store/__hydrate'))) {
      fail('页面没有 __store/__hydrate：确认跑的是 dev 构建（npx vite），生产构建不含这两个钩子')
      return 1
    }

    // 先在深色下建场景：这样「切到 light」才是一次真实翻转（默认就是 ink 时，
    // 直接切 light 会因为 resolved 没变而白测一场，读数 0 次重载等于假绿）。
    if (!(await ensureTheme('dark', 'ink'))) {
      fail('无法把主题切到深色（data-theme 没变成 ink），这次读数不作数')
      return 1
    }

    // 造会话：清掉同名视图 → hydrate → 把视图镜像到顶层（Narrative 读顶层 blocks）。
    await page.eval(({ sid, cp }) => {
      const st = window.__store.getState()
      const views = { ...st.views }
      delete views[sid]
      window.__store.setState({ views, activeSessionId: undefined, blocks: [], runNodes: [], runEnded: true })
      window.__hydrate(sid, cp, undefined, { live: true })
    }, { sid: SID, cp })
    await page.eval((sid) => window.__store.setState((s) => {
      const v = s.views[sid]
      return {
        activeSessionId: sid, workspace: '/mock/workspace',
        blocks: v.blocks, blocksTotal: v.blocksTotal, blocksCursor: v.blocksCursor, blocksHasMore: v.blocksHasMore,
        runNodes: v.runNodes, usage: v.usage, turns: v.turns, costUsd: v.costUsd, runEnded: true,
        turnsTotal: v.turnsTotal, todos: v.todos, diffs: v.diffs, agentDetached: v.agentDetached, approvals: v.approvals,
      }
    }), SID)

    // 等 widget 真的挂上：`iframe.pv-frame` 就是 HtmlPreviewBlock 的预览框。
    const mountedOk = await waitFor(
      (n) => document.querySelectorAll('iframe.pv-frame').length >= n, BLOCKS, 'widget iframe 挂载', 20_000, 120,
    )
    const mounted = await page.eval(() => document.querySelectorAll('iframe.pv-frame').length)
    if (!mountedOk || mounted === 0) {
      fail(`没有任何 widget iframe 挂上（mounted=${mounted}）：先确认 Narrative 有渲染（.narrative 存在）`)
      console.log(JSON.stringify({ blocks: BLOCKS, frames_reloaded: navs, elapsed_ms: 0 }))
      return 1
    }

    // 第二条**独立**信号：iframe 的 load 事件。iframe 的 load 不冒泡，但捕获路径会经过
    // document —— 所以即使主题切换把 iframe **元素本身**换掉（实测就是这样），新元素也能计到。
    // 与 framenavigated 对照，防止「计数器坏了 → 0 次重载 → 假绿」。
    await page.eval(() => {
      window.__labLoads = 0
      window.__labFramesBefore = [...document.querySelectorAll('iframe.pv-frame')]
      document.addEventListener('load', (e) => {
        if (e.target?.tagName === 'IFRAME') window.__labLoads++
      }, true)
    })

    // 稳定 2s 后清零，再切主题：窗口内只剩「切主题引起的重载」。
    await wait(SETTLE_MS)
    navs = 0
    await page.eval(() => { window.__labLoads = 0 })

    const t0 = Date.now()
    await setTheme('light')
    let elapsed = -1
    for (let i = 0; i < 75; i++) { // 1.5s 内每 20ms 看一次 data-theme 翻转
      if ((await themeNow()) === 'paper') { elapsed = Date.now() - t0; break }
      await wait(20)
    }
    await wait(Math.max(0, AFTER_MS - (Date.now() - t0)))

    const after = await themeNow()
    const loads = await page.eval(() => window.__labLoads ?? -1)
    const mountedAfter = await page.eval(() => document.querySelectorAll('iframe.pv-frame').length)
    // 元素身份：同一个 iframe 元素只换 srcDoc = 一次重载；元素被重建 = 浏览上下文直接销毁重建。
    // 两者对用户都是「状态全丢」，但修法不同（R1 的 srcDoc 依赖只是其中一半）。
    const survivors = await page.eval(() => {
      const before = new WeakSet(window.__labFramesBefore ?? [])
      return [...document.querySelectorAll('iframe.pv-frame')].filter((f) => before.has(f)).length
    })
    const elapsedMs = elapsed >= 0 ? elapsed : Date.now() - t0

    fail(`blocks=${BLOCKS} frames_mounted=${mounted}→${mountedAfter} theme ink→${after} elapsed=${elapsedMs}ms`)
    fail(`交叉校验：iframe load 事件 ${loads} 次（framenavigated ${navs} 次）；切换后原元素存活 ${survivors}/${mountedAfter}`)
    if (after !== 'paper') {
      fail('切换后 data-theme 不是 paper：主题没真的翻转，这次读数不作数')
      console.log(JSON.stringify({ blocks: BLOCKS, frames_reloaded: navs, elapsed_ms: elapsedMs }))
      return 1
    }

    console.log(JSON.stringify({ blocks: BLOCKS, frames_reloaded: navs, elapsed_ms: elapsedMs }))

    if (navs === 0) {
      fail(`PASS：切主题 ${elapsedMs}ms，已有 widget 一个都没有重载（R1 生效）`)
      return 0
    }
    fail(`FAIL（R1 未落地时这是**预期**结果）：${navs}/${mounted} 个 widget 整帧重载，内部状态全丢`)
    return 1
  } finally {
    // 关浏览器再退出：report 走 stdout，别让 process.exit 把未 flush 的管道截断。
    await b.close().catch(() => {})
  }
}

process.exitCode = await main().catch((err) => {
  fail(`探针异常：${err?.stack ?? err}`)
  return 1
})
