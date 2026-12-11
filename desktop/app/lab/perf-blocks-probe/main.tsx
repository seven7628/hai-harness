// S5 性能探针页 —— `lab/perf-blocks.mjs` 的唯一被测量对象。
//
// 为什么是**单独一张页**而不是跑真会话（对照 e2e/verify_blocks.mjs 的探针页）：
//   · 真会话带 store 订阅、滚动跟随、动画、字体加载，量出来的数是「应用」的不是「块层」的；
//   · 这里被 import 的是**产品代码本身**（同一份 BlockTree / RenderUiPanel / Markdown /
//     index.css / data-skin="runtime"），没有替身组件 —— 唯一的假东西是 window.desktop
//     （块层根本不读它，摆着只是防其它模块在求值时炸）。
//
// 四组读数（对应 docs/agentic-ui/40-blocks-baseline.md 的 S5 段）：
//   ① mount40：40 节点树「挂载 → 两帧之后」20 次（中位数 + p95）
//   ② streamBlocks / streamFence：200 次增量喂给**同一个**面板/同一个 Markdown
//      （块重挂次数、总耗时、每次更新 p95、首块 vs 整块出现时间）
//   ③ themeSwitch：切 data-theme 前后块树根节点的 identity 与重挂次数
//   ④ narrow：560px 下 Row 折列（既有断言的回归面）
//
// 页面上量的是「一次提交 + 一次绘制」：每个增量之后都 await 一次 rAF，所以 per-update
// 的口径包含 React 提交与浏览器布局/绘制调度，而不是只量 setState 的调用开销。
import { useState } from 'react'
import { createRoot } from 'react-dom/client'
import { BlockTree } from '../../src/components/blocks/BlockTree'
import { RenderUiPanel } from '../../src/components/blocks/RenderUiPanel'
import { Markdown } from '../../src/components/markdown'
import { canonicalJson, normalizeBlockTree, parsePartialBlockTree, type BlockNode } from '../../src/lib/blockSpec'
import '../../src/index.css'

// 块层不读 window.desktop，但 index.css / markdown 的传递依赖里有模块在求值期摸它（同
// e2e/verify_blocks.mjs 的判据）：给一个只会返回 {ok:true} 的桩，别让它变成「页面白屏」。
;(window as unknown as { desktop: unknown }).desktop = new Proxy(
  {},
  { get: () => () => Promise.resolve({ ok: true }) },
)

const raf = (): Promise<number> => new Promise((r) => requestAnimationFrame(r))
/** 两帧 = 浏览器真的画过一帧（渲染屏障，不是 sleep）。 */
const raf2 = async (): Promise<void> => {
  await raf()
  await raf()
}

// ─────────────────────────── 40 节点的固定树 ───────────────────────────
// 形状：Card[Row[KeyValue,Alert]] + 根层 12 个 Row[KeyValue,Alert]
// 节点数 = 1(Card) + 13(Row) + 13×2 = **40**；顶层 13 个根（= 首块/整块的观测面）。
// 选 Row 而不是更深的结构：深度 3 已覆盖「容器 + 两列」，40 个节点的成本主要来自节点数
// 与 KeyValue/Alert 的 DOM 体积，不是深度。
const row = (i: number): unknown[] => [
  'Row',
  {},
  ['KeyValue', { items: [['QPS', String(6120 + i)], ['P95', '42ms']] }],
  ['Alert', { level: i % 3 === 0 ? 'warn' : 'info' }, `第 ${i + 1} 行：正文用来把块量到 40，也用来占住真实的排版宽度。`],
]
const TREE40_RAW = {
  version: 1,
  blocks: [
    ['Card', { title: '40 节点基线', subtitle: '13 行 × (KeyValue + Alert)' }, row(0)],
    ...Array.from({ length: 12 }, (_, i) => row(i + 1)),
  ],
}
const TEXT40 = JSON.stringify(TREE40_RAW)
const ROOTS40 = 13

const tree40 = normalizeBlockTree(TREE40_RAW.blocks, { strict: false })
if (!tree40.ok) throw new Error(`40 节点 fixture 本身不合法：${tree40.code} ${tree40.message}`)
const NODES40: BlockNode[] = tree40.nodes
const STATS40 = tree40.stats

// ─────────────────────────── 测量脚手架 ───────────────────────────

/**
 * 每个容器只 `createRoot` 一次：同一个 container 二次 createRoot() 会 console.error
 * （探针把 console error 当失败），而这里要反复挂/卸同一个观测面。
 */
const roots = new WeakMap<HTMLElement, ReturnType<typeof createRoot>>()
const rootOf = (el: HTMLElement) => {
  let r = roots.get(el)
  if (!r) {
    r = createRoot(el)
    roots.set(el, r)
  }
  return r
}

const hostOf = (id: string): HTMLDivElement => {
  const el = document.getElementById(id)
  if (!el) throw new Error(`探针页缺少挂载点 #${id}`)
  return el as HTMLDivElement
}

/** 树根节点数（`.blk-tree` 的直接子节点 = 顶层块）。 */
const rootCount = (host: HTMLElement): number => host.querySelector('.blk-tree')?.children.length ?? 0

/**
 * 重挂计数器：观察 host 子树里新增的 `[data-block-tree-id]` 元素。
 *
 * 为什么按**属性**而不是按 class：`data-block-tree-id` 是块树的稳定身份（= 消息块 id，
 * 不随内容变），所以「同一个 id 第二次出现」= 读者屏幕上那棵树被卸载重建了。
 * 按 class 数只会得到「新增了几个 div」，那既可能是重挂也可能是正常增长。
 */
function watchTrees(host: HTMLElement): { added: () => number; remounts: () => number; stop: () => void } {
  const seen = new Set<string>()
  let added = 0
  let remounts = 0
  const count = (n: Node) => {
    if (!(n instanceof Element)) return
    const els = n.matches('[data-block-tree-id]') ? [n] : [...n.querySelectorAll('[data-block-tree-id]')]
    for (const el of els) {
      const id = el.getAttribute('data-block-tree-id') ?? ''
      added++
      if (seen.has(id)) remounts++
      else seen.add(id)
    }
  }
  const mo = new MutationObserver((muts) => {
    for (const m of muts) for (const n of m.addedNodes) count(n)
  })
  mo.observe(host, { childList: true, subtree: true })
  return { added: () => added, remounts: () => remounts, stop: () => mo.disconnect() }
}

/** 组件（`hai-ui` 围栏）的重挂计数：`.w-block` 根节点每次新增都算一次挂载。 */
function watchWidgets(host: HTMLElement): { mounts: () => number; stop: () => void } {
  let mounts = 0
  const mo = new MutationObserver((muts) => {
    for (const m of muts) withAdded(m.addedNodes, (el) => {
      if (el.matches('.w-block')) mounts++
      mounts += el.querySelectorAll('.w-block').length
    })
  })
  mo.observe(host, { childList: true, subtree: true })
  return { mounts: () => mounts, stop: () => mo.disconnect() }
}

function withAdded(nodes: NodeList, fn: (el: Element) => void): void {
  for (const n of nodes) if (n instanceof Element) fn(n)
}

const quantile = (sorted: number[], q: number): number => {
  if (!sorted.length) return 0
  const i = Math.min(sorted.length - 1, Math.max(0, Math.round((sorted.length - 1) * q)))
  return sorted[i]
}

const summarize = (samples: number[]) => {
  const s = [...samples].sort((a, b) => a - b)
  const sum = s.reduce((a, b) => a + b, 0)
  return {
    n: s.length,
    min: +(s[0] ?? 0).toFixed(2),
    median: +quantile(s, 0.5).toFixed(2),
    p95: +quantile(s, 0.95).toFixed(2),
    max: +(s[s.length - 1] ?? 0).toFixed(2),
    mean: +(sum / Math.max(1, s.length)).toFixed(2),
  }
}

// ─────────────────────────── ① 40 节点挂载 ───────────────────────────

async function mount40(reps = 20) {
  const host = hostOf('mount-reps')
  const samples: number[] = []
  for (let i = 0; i < reps; i++) {
    const el = document.createElement('div')
    host.appendChild(el)
    // 每轮一个**全新**容器 + 全新 root：量的是一次冷挂载，不是「同一个 root 换 props」。
    const root = createRoot(el)
    // 让上一次卸载先落一帧：卸载成本不该挤进下一次的计时窗口。
    await raf()
    const t0 = performance.now()
    root.render(<BlockTree nodes={NODES40} treeId="bt-perf40" blockId="perf-40" interactive={false} />)
    await raf2()
    samples.push(performance.now() - t0)
    root.unmount()
    el.remove()
  }
  return { ...summarize(samples), samples: samples.map((v) => +v.toFixed(2)), nodes: STATS40.nodes }
}

// ─────────────────────────── ② 流式增量 ───────────────────────────

/** 把一段正文切成 steps 段（末尾一段可能更短）。 */
function chunksOf(text: string, steps: number): string[] {
  const size = Math.max(1, Math.ceil(text.length / steps))
  const out: string[] = []
  for (let i = 0; i < text.length; i += size) out.push(text.slice(i, i + size))
  return out
}

const isCompleteJson = (text: string): boolean => {
  try {
    JSON.parse(text)
    return true
  } catch {
    return false
  }
}

let setStreamArgs: (fn: (prev: string) => string) => void = () => {}
let setFenceArgs: (fn: (prev: string) => string) => void = () => {}
/** 每轮一个新 key：同一个 root 上重跑时必须拿到**新的** useState（否则文本会接着上一轮长）。 */
let runSeq = 0

/** 流式面板：**一个** RenderUiPanel 实例（blockId 固定），args 逐次增长。 */
function StreamHost({ mode }: { mode: 'partial' | 'oneshot' }) {
  const [text, setText] = useState('')
  setStreamArgs = setText
  // oneshot = 对照组：文本没有成为完整 JSON 之前**不交给**面板（= 改造前「整棵树一次性出现」）。
  const shown = mode === 'oneshot' && !isCompleteJson(text) ? '' : text
  return (
    <div style={{ width: '900px' }}>
      <RenderUiPanel args={shown} status="running" blockId="perf-stream" sessionId="perf-session" interactive />
    </div>
  )
}

/** hai-ui 围栏：**一个** Markdown 实例，正文 = 不断增长的围栏（协议 §4 载体 B）。 */
function FenceHost() {
  const [text, setText] = useState('')
  setFenceArgs = setText
  return (
    <div style={{ width: '900px' }}>
      <Markdown text={text} streaming widgetBlockId="perf-fence-block" widgetSessionId="perf-session" widgetInteractive />
    </div>
  )
}

const FENCE_SPEC = {
  v: 1,
  id: 'perf-widget',
  component: {
    kind: 'choice',
    question: '流式把一个 hai-ui 围栏喂到闭合：组件应该在哪一刻出现？',
    detail: '这条组件的正文写得足够长，好让 200 次增量有东西可喂（围栏未闭合时只画骨架，闭合后一次成块）。',
    spec: {
      options: [
        { label: '闭合后', detail: '未闭合期间只有骨架' },
        { label: '每个增量都重画', detail: '这是要避免的形态' },
        { label: '不确定', detail: '再看一次' },
      ],
    },
    submit: { label: '就选它' },
  },
}
const FENCE_TEXT = '```hai-ui\n' + JSON.stringify(FENCE_SPEC) + '\n```'

async function drive(opts: {
  text: string
  steps: number
  set: (fn: (prev: string) => string) => void
  host: HTMLElement
  /** 首块出现的判据（读者真能看见一个块）。 */
  firstSeen: () => boolean
  /** 整块出现（全部顶层节点都在、且尾部没有骨架）。 */
  allSeen: () => boolean
}) {
  const chunks = chunksOf(opts.text, opts.steps)
  const per: number[] = []
  let firstAt: number | null = null
  let allAt: number | null = null
  const t0 = performance.now()
  for (const c of chunks) {
    const u0 = performance.now()
    opts.set((prev) => prev + c)
    await raf()
    per.push(performance.now() - u0)
    const at = performance.now() - t0
    if (firstAt == null && opts.firstSeen()) firstAt = at
    if (allAt == null && opts.allSeen()) allAt = at
  }
  await raf2()
  const total = performance.now() - t0
  return {
    steps: chunks.length,
    chars: opts.text.length,
    total: +total.toFixed(2),
    firstAt: firstAt == null ? null : +firstAt.toFixed(2),
    allAt: allAt == null ? null : +allAt.toFixed(2),
    perUpdate: summarize(per),
  }
}

async function streamBlocks(opts: { steps?: number; mode?: 'partial' | 'oneshot' } = {}) {
  const host = hostOf('stream-host-host')
  const mode = opts.mode ?? 'partial'
  const root = rootOf(host)
  root.render(<StreamHost key={++runSeq} mode={mode} />)
  await raf2()
  const watcher = watchTrees(host)
  const feed = await drive({
    text: TEXT40,
    steps: opts.steps ?? 200,
    set: (fn) => setStreamArgs(fn),
    host,
    // 首块：顶层出现了任何一个块根（不是「有 .blk-tree」—— 空树也有根容器）。
    firstSeen: () => rootCount(host) > 0,
    // 整块：13 个顶层根都在，且尾部骨架已消失。
    allSeen: () => rootCount(host) >= ROOTS40 && !host.querySelector('.blk-skeleton'),
  })
  const res = {
    mode,
    ...feed,
    mounts: watcher.added(),
    remounts: watcher.remounts(),
    roots: rootCount(host),
    skeletonLeft: Boolean(host.querySelector('.blk-skeleton')),
  }
  watcher.stop()
  // 不 unmount：root 卸载后再 render 不受支持（React 会报 "Cannot update an unmounted root"），
  // 而这里要把同一个 root 留给下一轮。render(null) 已经清掉子树。
  root.render(null)
  return res
}

async function streamFence(opts: { steps?: number } = {}) {
  const host = hostOf('fence-host-host')
  const root = rootOf(host)
  root.render(<FenceHost key={++runSeq} />)
  await raf2()
  const watcher = watchWidgets(host)
  const feed = await drive({
    text: FENCE_TEXT,
    steps: opts.steps ?? 200,
    set: (fn) => setFenceArgs(fn),
    host,
    firstSeen: () => Boolean(host.querySelector('.w-skeleton, .w-block')),
    allSeen: () => Boolean(host.querySelector('.w-block')),
  })
  const res = {
    ...feed,
    mounts: watcher.mounts(),
    remounts: Math.max(0, watcher.mounts() - 1),
    widget: Boolean(host.querySelector('.w-block')),
  }
  watcher.stop()
  root.render(null)
  return res
}

/**
 * 流式态 == 终态：闭合后的块树必须与「一次性把整段 args 喂进去」**逐字节相同**。
 *
 * 两层都测（任何一层不同，读者看到的就是闭合那一刻的重挂/闪烁）：
 *   ① 解析层：`parsePartialBlockTree(整段)` 的 nodes 与 `normalizeBlockTree(JSON.parse)` 的
 *      canonicalJson 相等；
 *   ② 渲染层：流式喂到闭合后的 `.blk-tree` outerHTML 与直接传整段 args 的 outerHTML 相等。
 */
async function parity() {
  const host = hostOf('stream-host-host')
  const root = rootOf(host)
  const one = normalizeBlockTree((JSON.parse(TEXT40) as { blocks: unknown[] }).blocks, { strict: false })
  const part = parsePartialBlockTree(TEXT40)
  const nodesEqual = one.ok && canonicalJson(one.nodes) === canonicalJson(part.nodes)
  const tailClosed = part.closed && !part.tailIncomplete

  root.render(<StreamHost key={++runSeq} mode="partial" />)
  await raf2()
  for (const c of chunksOf(TEXT40, 40)) {
    setStreamArgs((prev) => prev + c)
    await raf()
  }
  await raf2()
  const streamed = host.querySelector('.blk-tree')?.outerHTML ?? ''

  root.render(
    <div style={{ width: '900px' }}>
      <RenderUiPanel args={TEXT40} status="done" blockId="perf-stream" sessionId="perf-session" interactive />
    </div>,
  )
  await raf2()
  const direct = host.querySelector('.blk-tree')?.outerHTML ?? ''
  root.render(null)
  return {
    nodesEqual,
    tailClosed,
    htmlEqual: streamed.length > 0 && streamed === direct,
    streamedLen: streamed.length,
    directLen: direct.length,
    streamingFlagCleared: !document.querySelector('#stream-host-host [data-block-skeleton]'),
  }
}

// ─────────────────────────── ③ 主题切换 ───────────────────────────

let themeRoot: { root: ReturnType<typeof createRoot>; host: HTMLDivElement } | null = null

async function mountThemeTree() {
  const host = hostOf('theme-tree')
  const root = rootOf(host)
  root.render(<BlockTree nodes={NODES40} treeId="bt-perftheme" blockId="perf-theme" interactive={false} />)
  await raf2()
  themeRoot = { root, host }
  return rootCount(host)
}

async function themeSwitch(switches = 4) {
  const host = hostOf('theme-tree')
  if (!themeRoot) await mountThemeTree()
  const watcher = watchTrees(host)
  const before = host.querySelector('.blk-tree')
  const bgOf = () => {
    const card = host.querySelector('.blk-card')
    return card ? getComputedStyle(card).backgroundColor : ''
  }
  const beforeBg = bgOf()
  const themes = ['paper', 'ink']
  const bgs: string[] = [beforeBg]
  const t0 = performance.now()
  for (let i = 0; i < switches; i++) {
    document.documentElement.setAttribute('data-theme', themes[i % themes.length])
    await raf2()
    bgs.push(bgOf())
  }
  const ms = performance.now() - t0
  const after = host.querySelector('.blk-tree')
  document.documentElement.setAttribute('data-theme', 'ink')
  await raf2()
  const res = {
    switches,
    remounts: watcher.remounts(),
    added: watcher.added(),
    identityHeld: before !== null && before === after,
    // 主题**真的**换了：至少有一次切换让卡面底色变了。否则「identity 保持」是一句空话。
    // 比的是**相邻两次**而不是首尾：切换次数是偶数时首尾必然相同（那就是个假阴性）。
    bgChanged: bgs.some((c, i) => i > 0 && c !== bgs[i - 1] && c !== ''),
    bgs,
    ms: +ms.toFixed(2),
  }
  watcher.stop()
  return res
}

// ─────────────────────────── ④ 窄容器 ───────────────────────────

// 指标组（KpiCard 展开后的形态）：≤560px 折成 2 列 —— 与 e2e:blocks ⑮ 同一条断言。
const GRID_NODES = (() => {
  const r = normalizeBlockTree(
    [['KeyValue', { items: [['QPS', '6.2k'], ['命中率', '85%'], ['P95', '42ms'], ['错误率', '0.3%']], layout: 'grid' }]],
    { strict: false },
  )
  if (!r.ok) throw new Error(`grid fixture 不合法：${r.code}`)
  return r.nodes
})()

async function narrow() {
  const host = hostOf('narrow')
  const root = rootOf(host)
  const wrap = (w: number, nodes: BlockNode[], tag: string) => (
    <div style={{ width: `${w}px` }}>
      <BlockTree nodes={nodes} treeId={`bt-narrow-${tag}`} blockId={`perf-narrow-${tag}`} interactive={false} />
    </div>
  )
  const dirOf = () => {
    const row = host.querySelector('.blk-row')
    return row ? getComputedStyle(row).flexDirection : ''
  }
  const colsOf = () => {
    const kv = host.querySelector('.blk-kv')
    return kv ? getComputedStyle(kv).gridTemplateColumns.split(' ').length : 0
  }
  root.render(wrap(1200, NODES40, '40-wide'))
  await raf2()
  const wide = dirOf()
  root.render(wrap(560, NODES40, '40-560'))
  await raf2()
  const at560 = dirOf()
  root.render(wrap(420, NODES40, '40-420'))
  await raf2()
  const at420 = dirOf()
  root.render(wrap(1200, GRID_NODES, 'grid-wide'))
  await raf2()
  const kvWide = colsOf()
  root.render(wrap(560, GRID_NODES, 'grid-560'))
  await raf2()
  const kv560 = colsOf()
  root.render(null)
  return { wide, at560, at420, kvColsWide: kvWide, kvColsAt560: kv560 }
}

// ─────────────────────────── 暴露给探针 ───────────────────────────

const w = window as unknown as { __perf: unknown }
w.__perf = {
  ready: true,
  tree: { nodes: STATS40.nodes, types: STATS40.types, roots: ROOTS40, chars: TEXT40.length },
  mount40,
  streamBlocks,
  streamFence,
  parity,
  themeSwitch,
  mountThemeTree,
  narrow,
}

// 页面自检：40 节点树先画一次（themeSwitch 的观测面）。
void mountThemeTree()
