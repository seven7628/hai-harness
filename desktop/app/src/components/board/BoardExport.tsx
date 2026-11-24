// Board 导出 / 分享（P1-8）：顶栏「导出」菜单 + 三条落盘路径（json / png / pdf）。
//
// 三条格式的共同点：**只读导出** —— 不发布新版本、不写 board.json。用户拿走的应该是
// 眼前这块板（含还没保存的本地编辑），不是「上一次落盘的样子」。
//
// 各自的做法：
//   · json —— `boardToWire`（线上形状）交给主进程原样写盘。读回来就是一份可直接发布的
//     board.json，所以它同时是「分享给别人 / 手动入库」的载体。
//   · png  —— 截 `.board-canvas`。截图会把画布上的浮层一起拍进去，所以拍之前**临时**
//     清空选区、收起 Ask 与产物选择器，拍完原样还回去 —— 用户不该因为导出一张图就丢选区。
//   · pdf  —— 这里生成一份自包含 HTML（节点按 frame 绝对定位、ArtifactNode 用已缓存的
//     封面 dataUrl 或标题占位、连线用 SVG），主进程离屏窗口 loadURL(data:text/html) +
//     printToPDF。为什么不在渲染层直接画：打印要的是**纸**，不是画布视口 —— 整块板一页
//     装下，与用户当前的缩放/平移无关。
//
// 与「产物导出」（ArtifactDesignPanel 的 artifactExport）不是一回事：那条走 bridge 导出
// **已发布的某一版**；这条导出**画布当前状态**，不经过版本库，也不产生新版本。
import { useCallback, useEffect, useRef, useState } from 'react'
import { useLang } from '../../i18n'
import { useAppStore } from '../../store/useAppStore'
import { useBoardStore } from '../../store/useBoardStore'
import { getTransport } from '../../transport'
import { useOverlayOpen } from '../../lib/boardOverlay'
import { useMenuKeys } from './useMenuKeys'
import type { BoardExportFormat } from '../../transport/types'
import {
  boardToWire,
  coverKeyFor,
  isArtifactNode,
  isFollowLatest,
  latestVersionOf,
  resolvedArtifactVersion,
  type ArtifactNode,
  type BoardDoc,
  type BoardElement,
  type BoardNode,
  type BoardTone,
} from '../../lib/board'
import { ChevronDownIcon, ShareIcon } from '../whiteboard/icons'
import './boardExport.css'

// i18n 键写在组件里而不是 i18n.ts：这几个词只属于这块菜单，且 BoardPage 已有同款
// 「{zh,en} 小表 + useLang」的写法（ALIGN_LABEL 等），不必为一个按钮改全局词表。
const L = {
  export: { zh: '导出', en: 'Export' },
  busy: { zh: '导出中…', en: 'Exporting…' },
  json: { zh: 'Board JSON', en: 'Board JSON' },
  png: { zh: 'PNG 图片', en: 'PNG image' },
  pdf: { zh: 'PDF 文档', en: 'PDF document' },
  jsonHint: { zh: '文档本身（不发布新版本）', en: 'The document itself (no new version)' },
  pngHint: { zh: '当前画布截图', en: 'Screenshot of the current canvas' },
  pdfHint: { zh: '整块板，单页排版', en: 'Whole board, one page' },
  done: { zh: '已导出', en: 'Exported' },
  failed: { zh: '导出失败', en: 'Export failed' },
  notReady: { zh: '画布还没加载完，稍后再试', en: 'Canvas is not ready yet' },
  noCanvas: { zh: '找不到画布区域', en: 'Canvas area not found' },
  untitled: { zh: '未命名 Board', en: 'Untitled board' },
} as const

const FORMATS: readonly BoardExportFormat[] = ['json', 'png', 'pdf']

/** 菜单里每行的第二行小字（一句话说清「导出来的是什么」）。 */
const HINTS: Record<BoardExportFormat, { zh: string; en: string }> = {
  json: L.jsonHint,
  png: L.pngHint,
  pdf: L.pdfHint,
}

interface BoardExportProps {
  /**
   * 截图前要收起的、**不归 BoardExport 管**的浮层（产物选择器是 BoardPage 的局部 state）。
   * 只关闭、不负责恢复：选择器关掉是幂等的，恢复它没有意义（用户点导出时已经离开它了）。
   */
  onBeforeCapture?: () => void
}

/**
 * 把当前画布上的浮层临时收起来：返回「原样还回去」的函数。
 *
 * 收起 Ask 会顺带清掉它的收尾提示（store 的语义：关掉就不该再显示上次的结果），
 * 所以这里把 agentNote 也一起记下来 —— 用户不该因为导出一张图而丢掉一句「没有发布」。
 */
function stashCanvasUi(): () => void {
  const st = useBoardStore.getState()
  const selection = st.selection
  const askOpen = st.askOpen
  const agentNote = st.agentNote
  if (selection.length) st.clearSelection()
  if (askOpen) st.setAskOpen(false)
  return () => {
    const cur = useBoardStore.getState()
    // 只还回去还在板上的节点（setSelection 自己会剪掉失效 id，这里不必重复判断）。
    if (selection.length) cur.setSelection(selection)
    if (askOpen) {
      cur.setAskOpen(true)
      if (agentNote) cur.setAgentNote(agentNote)
    }
  }
}

/** 等两帧再让一拍：React 提交 → 浏览器绘制 → 合成器把干净的画布交上去，再截图。 */
function nextPaint(): Promise<void> {
  return new Promise((resolve) => {
    requestAnimationFrame(() => {
      requestAnimationFrame(() => {
        setTimeout(resolve, 48)
      })
    })
  })
}

/** `.board-canvas` 的视口内矩形（CSS px）。主进程按 zoom 换成 DIP 再 capturePage。 */
function canvasRect(): { x: number; y: number; width: number; height: number } | null {
  const el = document.querySelector('.board-canvas')
  if (!el) return null
  const r = el.getBoundingClientRect()
  if (!(r.width > 8) || !(r.height > 8)) return null
  return { x: r.left, y: r.top, width: r.width, height: r.height }
}

// —— PDF：自包含 HTML ——
//
// 这份 HTML 只在离屏窗口里被打印一次，所以它不引任何外部资源（没有字体文件、没有 CSS 变量、
// 没有脚本）：封面是 dataUrl，连线是内联 SVG。颜色是**字面值**而不是令牌 —— 打印窗口里没有
// 应用的样式表，var(--ink) 在那里等于「没有颜色」。
const PDF_PAPER = '#faf8f4'
const PDF_INK = '#1d1d1b'
const PDF_INK2 = '#4a4844'
const PDF_INK3 = '#8a8782'
const PDF_LINE = '#d8d4cc'
/** 板四周留白 / 顶部标题带高度（CSS px）。 */
const PDF_PAD = 44
const PDF_HEAD = 76
const PDF_MIN_W = 640
const PDF_MIN_H = 420

const PDF_TONE: Record<BoardTone, { fill: string; line: string }> = {
  neutral: { fill: '#f1efea', line: '#dcd8d0' },
  blue: { fill: '#e4e9f6', line: '#c3cde8' },
  green: { fill: '#e3efe4', line: '#c2dcc5' },
  orange: { fill: '#f6ecdd', line: '#e6d2b3' },
  red: { fill: '#f7e3e0', line: '#e8c3bd' },
  violet: { fill: '#efe4f6', line: '#d8c4e8' },
}

function esc(s: string): string {
  return s
    .replace(/&/g, '&amp;')
    .replace(/</g, '&lt;')
    .replace(/>/g, '&gt;')
    .replace(/"/g, '&quot;')
}

function px(n: number): string {
  return `${Math.round(n * 100) / 100}px`
}

/** 节点在世界层的矩形（与 BoardCanvas 同一口径：ArtifactNode 用 frame，元素平铺）。 */
function nodeRect(n: BoardNode): { x: number; y: number; w: number; h: number } {
  const r = isArtifactNode(n) ? n.frame : { x: n.x, y: n.y, w: n.w, h: n.h }
  // 坏数字不许污染整页：一个 NaN 会让包围盒变成 NaN，`@page` 跟着坏掉，打印出来的
  // 是一张空白纸。这里夹成 0 尺寸 —— 宁可少画一个节点，也不毁掉整份 PDF。
  const num = (v: number): number => (Number.isFinite(v) ? v : 0)
  return { x: num(r.x), y: num(r.y), w: Math.max(0, num(r.w)), h: Math.max(0, num(r.h)) }
}

/**
 * ArtifactNode 的标题：没有产物标题可用，用 entry 的文件名（比裸 id 更像人话）。
 * `.../board-page/index.html` 取目录名（`board-page`）—— `index` 对读者没有信息量。
 */
function artifactLabel(n: ArtifactNode): string {
  const parts = (n.artifact.entry || '').split('/').filter(Boolean)
  const file = parts.pop() ?? ''
  const stem = file.replace(/\.[a-z0-9]+$/i, '')
  if (stem && !/^(index|home|main|default)$/i.test(stem)) return stem
  const dir = parts.pop() ?? ''
  return dir || stem || n.artifact.artifactId
}

/**
 * 封面键：必须用 **effective version**（follow latest 时是产物当前最新版）。
 *
 * 用原始 `version` 拼会得到 `id@0` —— 那个槽位永远没有图，于是导出的 PDF 里
 * 跟随最新的节点全变成空占位，而画布上明明显示着封面。
 */
function coverKeyOf(n: ArtifactNode, resolveVersion: (artifactId: string) => number): string {
  return coverKeyFor(n.artifact.artifactId, resolvedArtifactVersion(n.artifact, resolveVersion(n.artifact.artifactId)))
}

/** 一个元素节点的 HTML（文字 / 色块；不是截图）。 */
function elementHtml(n: BoardElement): string {
  const tone = PDF_TONE[(n.tone ?? 'neutral') as BoardTone] ?? PDF_TONE.neutral
  const base = `left:${px(n.x)};top:${px(n.y)};width:${px(n.w)};height:${px(n.h)};`
  if (n.type === 'text') {
    const size = n.size ?? 18
    const weight = n.weight ?? 400
    const align = n.align === 'center' ? 'center' : 'left'
    return `<div class="el text" style="${base}font-size:${px(size)};font-weight:${weight};text-align:${align};">${esc(n.text)}</div>`
  }
  if (n.type === 'note') {
    return `<div class="el note" style="${base}background:${tone.fill};border-color:${tone.line};">`
      + `<div class="note-text">${esc(n.text)}</div>`
      + (n.author ? `<div class="note-author">${esc(n.author)}</div>` : '')
      + '</div>'
  }
  if (n.type === 'shape') {
    const fill = n.fill ? (PDF_TONE[n.fill] ?? tone).fill : 'transparent'
    const stroke = n.stroke === false ? 'none' : tone.line
    const radius = n.shape === 'ellipse' ? '50%' : '10px'
    return `<div class="el shape" style="${base}background:${fill};border-color:${stroke};border-radius:${radius};">`
      + (n.label ? `<span class="shape-label">${esc(n.label)}</span>` : '')
      + '</div>'
  }
  // card（默认分支）：标题 + 正文，背景取色调 —— 与画布上的卡片同一套语义。
  return `<div class="el card" style="${base}background:${tone.fill};border-color:${tone.line};">`
    + (n.title ? `<div class="card-title">${esc(n.title)}</div>` : '')
    + (n.body ? `<div class="card-body">${esc(n.body)}</div>` : '')
    + '</div>'
}

/**
 * ArtifactNode 的 HTML：**已缓存**的封面 dataUrl 就贴图，没有就退化成标题占位。
 *
 * 为什么用缓存而不是现拍：导出是用户点了才发生的同步动作，现拍要起离屏窗口、等页面加载，
 * 一块板上有几个产物就要等几秒。画布上已经显示出来的封面（store.covers）就是用户看到的
 * 那张，直接用它 —— 没有封面时也不假装有（占位写明 id + 版本，比空白诚实）。
 */
function artifactHtml(n: ArtifactNode, cover: string | undefined, versionText: string): string {
  const f = n.frame
  const base = `left:${px(f.x)};top:${px(f.y)};width:${px(f.w)};height:${px(f.h)};`
  const head = '<div class="art-head">'
    + `<span class="art-title">${esc(artifactLabel(n))}</span>`
    + `<span class="art-ver">${esc(versionText)}</span>`
    + '</div>'
  if (cover && /^data:image\//.test(cover)) {
    return `<div class="el art" style="${base}">${head}`
      + `<div class="art-cover"><img src="${esc(cover)}" alt=""></div></div>`
  }
  return `<div class="el art" style="${base}">${head}`
    + '<div class="art-cover is-empty">'
    + `<span class="art-empty-id">${esc(n.artifact.artifactId)}</span>`
    + `<span class="art-empty-ver">${esc(versionText)}</span>`
    + '</div></div>'
}

/** 连线：节点中心 → 节点中心，带箭头与标签（标签用纸色描边压住线，读得清）。 */
function edgesSvg(
  board: BoardDoc,
  centers: Map<string, { x: number; y: number }>,
  size: { w: number; h: number },
): string {
  const parts: string[] = []
  for (const e of board.edges) {
    const a = centers.get(e.from)
    const b = centers.get(e.to)
    if (!a || !b) continue
    const dashed = e.dashed ? ' stroke-dasharray="6 5"' : ''
    parts.push(`<line x1="${a.x}" y1="${a.y}" x2="${b.x}" y2="${b.y}" stroke="${PDF_INK3}" stroke-width="1.4" marker-end="url(#hai-arrow)"${dashed}/>`)
    if (e.label) {
      const mx = (a.x + b.x) / 2
      const my = (a.y + b.y) / 2
      parts.push(`<text x="${mx}" y="${my - 6}" text-anchor="middle" class="edge-label">${esc(e.label)}</text>`)
    }
  }
  if (!parts.length) return ''
  return `<svg class="edges" width="${size.w}" height="${size.h}" viewBox="0 0 ${size.w} ${size.h}" xmlns="http://www.w3.org/2000/svg">`
    + '<defs><marker id="hai-arrow" viewBox="0 0 10 10" refX="9" refY="5" markerWidth="7" markerHeight="7" orient="auto-start-reverse">'
    + `<path d="M0,0 L10,5 L0,10 z" fill="${PDF_INK3}"/></marker></defs>`
    + parts.join('')
    + '</svg>'
}

/**
 * 把 BoardDoc 摊成一份**单页**、自包含的 HTML。
 *
 * 布局：顶部一条标题带（标题 / 副标题 / 版本 / 节点数），下面是按 frame 绝对定位的节点区，
 * 四周留 PDF_PAD。页面尺寸由内容的包围盒决定 —— 板多大，纸多大（`@page size` 与 body
 * 完全一致，printToPDF 用 preferCSSPageSize 时不会缩放、不会裁切）。
 */
function boardExportHtml(
  board: BoardDoc,
  covers: Record<string, string>,
  opts: {
    title: string
    version?: number
    lang: 'zh' | 'en'
    /** follow latest 的节点要用哪个具体版本导出（缺省 0 = 解析不出来）。 */
    resolveVersion?: (artifactId: string) => number
  },
): string {
  const resolveVersion = opts.resolveVersion ?? (() => 0)
  /** 节点角标：pin 就是 vN；follow latest 要写清"跟随"，否则读者会把 vN 当成钉住的版本。 */
  const versionTextOf = (n: ArtifactNode): string => {
    if (!isFollowLatest(n.artifact)) return `v${n.artifact.version}`
    const eff = resolvedArtifactVersion(n.artifact, resolveVersion(n.artifact.artifactId))
    if (eff <= 0) return opts.lang === 'en' ? 'following latest' : '跟随最新'
    return opts.lang === 'en' ? `following · v${eff}` : `跟随最新 · v${eff}`
  }
  const rects = board.nodes.map(nodeRect)
  let minX = Infinity
  let minY = Infinity
  let maxX = -Infinity
  let maxY = -Infinity
  for (const r of rects) {
    minX = Math.min(minX, r.x)
    minY = Math.min(minY, r.y)
    maxX = Math.max(maxX, r.x + r.w)
    maxY = Math.max(maxY, r.y + r.h)
  }
  const empty = !Number.isFinite(minX)
  if (empty) {
    minX = 0
    minY = 0
    maxX = 0
    maxY = 0
  }
  const contentW = Math.max(0, maxX - minX)
  const contentH = Math.max(0, maxY - minY)
  const pageW = Math.max(PDF_MIN_W, Math.ceil(contentW) + PDF_PAD * 2)
  const pageH = Math.max(PDF_MIN_H, Math.ceil(contentH) + PDF_HEAD + PDF_PAD * 2)

  // 世界坐标 → 页面坐标：整体平移到留白内，并下移标题带。
  const ox = PDF_PAD - minX
  const oy = PDF_HEAD + PDF_PAD - minY
  const nodesHtml: string[] = []
  const centers = new Map<string, { x: number; y: number }>()
  for (const n of board.nodes) {
    const r = nodeRect(n)
    centers.set(n.id, { x: r.x + r.w / 2 + ox, y: r.y + r.h / 2 + oy })
    const shifted = isArtifactNode(n)
      ? { ...n, frame: { ...n.frame, x: n.frame.x + ox, y: n.frame.y + oy } }
      : { ...n, x: n.x + ox, y: n.y + oy }
    nodesHtml.push(isArtifactNode(shifted)
      ? artifactHtml(shifted, covers[coverKeyOf(shifted, resolveVersion)], versionTextOf(shifted))
      : elementHtml(shifted))
  }
  const svg = edgesSvg(board, centers, { w: pageW, h: pageH })
  const subtitle = board.subtitle ? `<div class="sub">${esc(board.subtitle)}</div>` : ''
  const meta = [
    opts.version && opts.version > 0 ? `v${opts.version}` : '',
    opts.lang === 'en' ? `${board.nodes.length} nodes · ${board.edges.length} links` : `${board.nodes.length} 个节点 · ${board.edges.length} 条连线`,
  ].filter(Boolean).join(' · ')
  const emptyNote = empty
    ? `<div class="empty">${opts.lang === 'en' ? 'This board has no nodes.' : '这块板还没有节点。'}</div>`
    : ''

  return `<!doctype html>
<html lang="${opts.lang}">
<head>
<meta charset="utf-8">
<title>${esc(opts.title)}</title>
<style>
  @page { size: ${pageW}px ${pageH}px; margin: 0; }
  * { box-sizing: border-box; }
  html, body { width: ${pageW}px; height: ${pageH}px; margin: 0; padding: 0; overflow: hidden; }
  body {
    background: ${PDF_PAPER}; color: ${PDF_INK};
    font-family: -apple-system, "PingFang SC", "Hiragino Sans GB", "Helvetica Neue", Arial, sans-serif;
    -webkit-print-color-adjust: exact; print-color-adjust: exact;
  }
  .head { position: absolute; left: ${PDF_PAD}px; top: 0; height: ${PDF_HEAD}px; padding-top: 22px; }
  .title { font-size: 21px; font-weight: 600; letter-spacing: -0.01em; }
  .sub { margin-top: 3px; color: ${PDF_INK2}; font-size: 12px; }
  .meta { margin-top: 3px; color: ${PDF_INK3}; font-size: 10.5px; letter-spacing: 0.02em; }
  .stage { position: absolute; inset: 0; }
  .edges { position: absolute; left: 0; top: 0; }
  .edge-label { fill: ${PDF_INK2}; font-size: 11px; paint-order: stroke; stroke: ${PDF_PAPER}; stroke-width: 3.5px; }
  .el { position: absolute; overflow: hidden; border: 1px solid ${PDF_LINE}; border-radius: 12px; background: #fff; }
  .card { padding: 12px 14px; }
  .card-title { font-size: 13.5px; font-weight: 600; line-height: 1.35; }
  .card-body { margin-top: 5px; color: ${PDF_INK2}; font-size: 11.5px; line-height: 1.5; white-space: pre-wrap; }
  .text { border: 0; background: transparent; padding: 0; line-height: 1.35; white-space: pre-wrap; }
  .note { padding: 12px 14px; border-radius: 10px; }
  .note-text { font-size: 12px; line-height: 1.5; white-space: pre-wrap; }
  .note-author { margin-top: 6px; color: ${PDF_INK3}; font-size: 10.5px; }
  .shape { display: flex; align-items: center; justify-content: center; padding: 8px; }
  .shape-label { font-size: 12px; color: ${PDF_INK2}; }
  .art { display: flex; flex-direction: column; background: #fff; }
  .art-head { display: flex; align-items: baseline; justify-content: space-between; gap: 8px; padding: 9px 11px 7px; border-bottom: 1px solid ${PDF_LINE}; }
  .art-title { font-size: 12.5px; font-weight: 600; overflow: hidden; text-overflow: ellipsis; white-space: nowrap; }
  .art-ver { flex: 0 0 auto; color: ${PDF_INK3}; font-size: 10.5px; }
  .art-cover { flex: 1 1 auto; min-height: 0; background: #f4f2ee; }
  .art-cover img { display: block; width: 100%; height: 100%; object-fit: cover; object-position: top center; }
  .art-cover.is-empty { display: flex; flex-direction: column; align-items: center; justify-content: center; gap: 4px; background: repeating-linear-gradient(135deg, #f4f2ee 0 10px, #efede8 10px 20px); }
  .art-empty-id { color: ${PDF_INK3}; font-size: 11px; font-family: ui-monospace, "SF Mono", Menlo, monospace; }
  .art-empty-ver { color: ${PDF_INK3}; font-size: 10.5px; }
  .empty { position: absolute; left: ${PDF_PAD}px; top: ${PDF_HEAD + PDF_PAD}px; color: ${PDF_INK3}; font-size: 12px; }
</style>
</head>
<body>
  <div class="head">
    <div class="title">${esc(opts.title)}</div>
    ${subtitle}
    <div class="meta">${esc(meta)}</div>
  </div>
  <div class="stage">
    ${svg}
    ${nodesHtml.join('\n    ')}
    ${emptyNote}
  </div>
</body>
</html>`
}

export default function BoardExport({ onBeforeCapture }: BoardExportProps) {
  const lang = useLang()
  const ready = useBoardStore((s) => s.ready)
  const [open, setOpen] = useState(false)
  const [busy, setBusy] = useState<BoardExportFormat | null>(null)
  const wrapRef = useRef<HTMLDivElement>(null)
  const menuRef = useRef<HTMLDivElement>(null)
  const btnRef = useRef<HTMLButtonElement>(null)
  // K4：菜单开着时画布不接管键盘。K5：↑↓/Home/End/Esc + 关闭还焦。
  useOverlayOpen(open)
  const menuKeys = useMenuKeys({ open, menuRef, onClose: () => setOpen(false), triggerRef: btnRef })
  /** 卸载/关板时不许再 setState（导出是异步的，回包可能晚于整页消失）。 */
  const aliveRef = useRef(true)
  useEffect(() => () => {
    aliveRef.current = false
  }, [])

  // 菜单的关闭口径与画布其它浮层一致：Esc 或点外部。
  //
  // Esc 必须**在捕获阶段**拦下：BoardCanvas 在 window 上挂了一个冒泡监听，把 Esc 当
  // 「清空选区」。菜单开着时 Esc 只该关菜单 —— 否则用户按一下 Esc，选区就没了。
  useEffect(() => {
    if (!open) return
    const onDown = (e: PointerEvent): void => {
      if (wrapRef.current?.contains(e.target as Node)) return
      setOpen(false)
    }
    const onKey = (e: KeyboardEvent): void => {
      if (e.key !== 'Escape') return
      e.preventDefault()
      e.stopPropagation()
      setOpen(false)
      // 捕获阶段的 Esc 先于菜单容器的 onKeyDown（那里也还焦），所以这里必须自己做一遍：
      // 键盘用户关掉菜单后焦点不该掉到 body。
      btnRef.current?.focus()
    }
    window.addEventListener('pointerdown', onDown, true)
    window.addEventListener('keydown', onKey, true)
    return () => {
      window.removeEventListener('pointerdown', onDown, true)
      window.removeEventListener('keydown', onKey, true)
    }
  }, [open])

  const fail = useCallback((msg: string) => {
    useAppStore.getState().showToast(msg, 'error')
  }, [])

  const run = useCallback(async (format: BoardExportFormat) => {
    const st = useBoardStore.getState()
    const src = st.source
    setOpen(false)
    if (!src || !st.ready) {
      fail(L.notReady[lang])
      return
    }
    if (busy) return
    setBusy(format)
    // PNG 要一张干净的画布：先收起选区/Ask/选择器，拍完（无论成败）原样还回去。
    const restore = format === 'png' ? stashCanvasUi() : null
    try {
      if (format === 'png') {
        onBeforeCapture?.()
        await nextPaint()
      }
      const title = st.board.title.trim() || src.title?.trim() || L.untitled[lang]
      const version = st.version ?? src.version
      const base = {
        workspace: src.workspace,
        id: src.artifactId,
        ...(version > 0 ? { version } : {}),
        title,
      }
      let res
      if (format === 'json') {
        // viewport 跟着文档走（与保存同口径）：导出的 JSON 重新导入时应该回到同一个视角。
        const wire = boardToWire({ ...st.board, viewport: st.viewport })
        res = await getTransport().boardExport({
          ...base,
          format,
          board: wire as unknown as Record<string, unknown>,
        })
      } else if (format === 'png') {
        const rect = canvasRect()
        if (!rect) {
          fail(L.noCanvas[lang])
          return
        }
        res = await getTransport().boardExport({ ...base, format, rect })
      } else {
        res = await getTransport().boardExport({
          ...base,
          format,
          html: boardExportHtml(st.board, st.covers, {
            title,
            version,
            lang,
            // 跟随最新的节点：导出也要拿到"当前最新"才能取到封面/写出真实版本。
            resolveVersion: (id) => latestVersionOf(useAppStore.getState().artifacts.items, id),
          }),
        })
      }
      if (!aliveRef.current) return
      if (!res.ok) {
        // 用户自己取消了「另存为」：那不是失败，不弹红条。
        if (!res.canceled) fail(`${L.failed[lang]}：${res.error ?? format}`)
        return
      }
      useAppStore.getState().showToast(`${L.done[lang]} ${format.toUpperCase()} · ${res.path ?? ''}`, 'ok')
    } catch (e) {
      if (aliveRef.current) fail(`${L.failed[lang]}：${e instanceof Error ? e.message : String(e)}`)
    } finally {
      restore?.()
      if (aliveRef.current) setBusy(null)
    }
  }, [busy, fail, lang, onBeforeCapture])

  const label = L.export[lang]
  return (
    <div className="board-export-wrap" ref={wrapRef}>
      <button
        ref={btnRef}
        type="button"
        className="wb-share-btn board-export-btn"
        data-board-export="1"
        title={label}
        aria-label={label}
        aria-haspopup="menu"
        aria-expanded={open}
        // 忙碌态既写 aria-busy 又禁用：屏幕阅读器与鼠标得到同一个事实。
        aria-busy={busy ? 'true' : 'false'}
        disabled={!ready || !!busy}
        onClick={() => setOpen((v) => !v)}
      >
        <ShareIcon size={14} />
        {busy ? L.busy[lang] : label}
        <ChevronDownIcon size={12} />
      </button>
      {open ? (
        // 菜单是顶栏的一部分（不是画布浮层）：指针事件落不到 .board-canvas 上，所以打开
        // 菜单不会触发平移/框选；这里再挡一层，避免将来把它挪到 stage 里时踩坑。
        <div
          ref={menuRef}
          className="board-menu"
          role="menu"
          data-board-export-menu="1"
          data-board-occluder="1"
          aria-label={label}
          onPointerDown={(e) => e.stopPropagation()}
          onKeyDown={menuKeys.onKeyDown}
        >
          {FORMATS.map((f) => (
            <button
              key={f}
              type="button"
              role="menuitem"
              className="board-menu-item"
              data-board-export-format={f}
              disabled={!!busy}
              onClick={() => void run(f)}
            >
              <span className="board-export-name">{L[f][lang]}</span>
              <span className="board-export-hint">{HINTS[f][lang]}</span>
            </button>
          ))}
        </div>
      ) : null}
    </div>
  )
}
