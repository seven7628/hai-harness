import { memo, useEffect, useLayoutEffect, useMemo, useRef, useState } from 'react'
import type { ReactNode } from 'react'
import type { Components } from 'react-markdown'
import remarkGfm from 'remark-gfm'
import remarkMath from 'remark-math'
import remarkFrontmatter from 'remark-frontmatter'
import remarkGemoji from 'remark-gemoji'
import rehypeKatex from 'rehype-katex'
import { fromHtml } from 'hast-util-from-html'
import { defaultSchema, sanitize } from 'hast-util-sanitize'
import type { Schema } from 'hast-util-sanitize'
import type { Element, ElementContent, Nodes, Root, RootContent } from 'hast'
import GithubSlugger from 'github-slugger'
import 'katex/dist/katex.min.css'
import { codeToHtml } from './highlight'
import { useHostCapabilities, useHostPanelsActions, useHostWorkspace } from '../host/panels'
import { useResolvedTheme } from '../lib/useTheme'
import { useAppearance } from '../lib/appearance'
import { copyText } from '../lib/clipboard'
import { displayPath, isLocalAssetSrc, resolveLocalAssetPath, useLocalAsset } from '../lib/localAsset'
import { markTableNumbers } from '../lib/tableNumbers'
import { t as tStatic, useLang, useT } from '../i18n'
import { splitStreamingMarkdown } from '../lib/mdSplit'
import { hastToElements, makeKey, parseMarkdown } from '../lib/mdPipeline'
import {
  FRAME_NEAR_SCREENS,
  newFrameId,
  registerLiveFrame,
  scheduleFrameBudget,
  type FrameHost,
} from '../store/viewBudget'
import { bridge } from '../lib/bridge'
// 原生组件（```hai-ui 围栏）：词表/校验/派生全部复用 W1 的协议库，这里只做渲染与分发。
import { decodeWidgetAction, deriveWidgetId, parseHaiUiBlock, WIDGET_ACTION_KIND } from '../lib/widgetSpec'
import { WidgetBlock } from './widgets/WidgetBlock'
import { WidgetActionChip } from './widgets/WidgetActionChip'
import { widgetActionSummary } from './widgets/widgetState'
import { buildFinalDoc, buildShellDoc } from './livewidget/doc'
import { liveWidgetMeta, resolveLiveWidgetId } from './livewidget/identity'
import {
  fixPrompt,
  isHttpUrl,
  sanitizeDownloadName,
  validateActInput,
  validateHaiError,
  validateHaiState,
} from './livewidget/protocol'
import { parseLivePartial } from './livewidget/streamingHtml'
import { readLiveTokens } from './livewidget/tokenBridge'
import './widgets/widgets.css'

// 沙箱 UI 回复协议的校验常量 —— 与 vendor/visual-skills/visual-ui/references/reply-protocol.md
// 的「Receiving」一节逐条对应。改这里必须同步改协议文档，反之亦然：
// 两边漂移的表现是「widget 发了、宿主静默丢弃」，不报错，极难查。
// 无 zod 依赖（本仓不新增前端校验库），手写足够 —— 规则只有 5 条。
const REPLY_ID_RE = /^[A-Za-z0-9_-]{1,64}$/
const WIDGET_REPLY_KINDS: ReadonlySet<string> = new Set([
  'choice',
  'submit',
  'rate',
  'confirm',
  'custom',
])
const WIDGET_REPLY_MAX_TEXT = 2000 // 单条回复正文上限（字符）
const WIDGET_REPLY_MAX_DATA = 4096 // data 序列化后上限（字节）

/**
 * 围栏在原文里是否已闭合（86-live-widget-v2-plan.md §3.6：流式 settle 的触发条件）。
 * 从 `startLine`（1-based，围栏起始行）往下找同字符、不短于开启标记的闭合行。
 */
function isFenceClosedAt(text: string, startLine: number): boolean {
  if (!Number.isFinite(startLine) || startLine <= 0) return false
  const lines = text.replace(/\r\n?/g, '\n').split('\n')
  const open = /^ {0,3}(`{3,}|~{3,})/.exec(lines[startLine - 1] ?? '')
  if (!open) return false
  const marker = open[1][0]
  const len = open[1].length
  for (let i = startLine; i < lines.length; i++) {
    const m = /^ {0,3}(`{3,}|~{3,})\s*$/.exec(lines[i])
    if (m && m[1][0] === marker && m[1].length >= len) return true
  }
  return false
}

// mermaid 懒加载单例（与 shiki 同策略）：首次出现 mermaid 块才动态 import。
// 避免初始 bundle 拖入 mermaid 本体（体积大，走独立 chunk）。
let mermaidP: Promise<typeof import('mermaid')> | null = null
function getMermaid(): Promise<typeof import('mermaid')> {
  if (!mermaidP) mermaidP = import('mermaid')
  return mermaidP
}

// 行内数学 $...$ 的假阳性收严（remark 插件：需在 remarkMath 之后运行）。
// 背景：micromark 的行内数学允许定界符内侧带空白，于是散文里的美元符号会被吃成公式，
// 且**正文会被吞进公式**（实测，肉眼可见错乱）：
//   「成本 $5 到 $10 之间。」   → 渲染成 成本 [5 到]10 之间。
//   「echo $PATH 与 $HOME。」  → 渲染成 echo [PATH 与]HOME。
//   「脚本参数 $1 $2 和 $@。」  → 渲染成 [1] [2]…
// 规则：定界符**紧邻内侧为空白** → 判为散文中的 $，还原成纯文本（沿用语料里常见的
// 数学扩展约定：$ 后不紧跟空白、$ 前不紧接空白）。
// 影响：`$E=mc^2$` / `$$…$$` 块级公式不受影响；`$ x $`（人为留空格）这类写法会变纯文本
// ——这是有意取舍（宁可少认公式，不可吞正文）。
// 残余：`$PATH:$HOME`（内侧无空白）仍会被当公式（渲染为等宽数学体，但不吞正文）。
type MdNode = { type?: string; value?: string; children?: MdNode[]; data?: Record<string, unknown>; position?: { start?: { offset?: number }; end?: { offset?: number } } }
function remarkMathGuard(source: string) {
  return (tree: MdNode) => {
    const walk = (node: MdNode) => {
      if (!Array.isArray(node.children)) return
      for (let i = 0; i < node.children.length; i++) {
        const child = node.children[i]
        if (child.type === 'inlineMath') {
          const s = child.position?.start?.offset
          const e = child.position?.end?.offset
          if (typeof s !== 'number' || typeof e !== 'number') continue
          const raw = source.slice(s, e) // 含两侧定界符
          const inner = raw.slice(1, -1)
          if (inner !== inner.trim()) {
            node.children[i] = { type: 'text', value: raw } // 假阳性：还原为原文
          }
        } else {
          walk(child)
        }
      }
    }
    walk(tree)
  }
}

// ==================== 内联 HTML（README 的常态写法） ====================
// 背景（用户实测缺陷）：markdown 里直接写 HTML 是 README 的常态——居中标题、<picture>
// 双主题 logo、<br>、<details>、徽标 <img>。react-markdown 不接 rehype-raw 时会把这些
// **转义成文本**显示，于是「预览」出来的是一屏 `<p align="center">…` 源码（不渲染、也不报错）。
//
// 为什么不是直接上 rehype-raw：它把解析结果与 markdown 自己生成的节点混进同一棵 hast 树，
// 之后就再也分不清「哪段来自原始 HTML」。而两者必须区别对待：
//   · 原始 HTML 是不可信内容（模型产出、clone 下来的任意仓库都算）→ 必须过白名单 sanitize；
//   · markdown 生成的节点不能被 sanitize 波及：KaTeX 靠 `.math-inline` 认公式、围栏靠
//     `language-*` 认语言、GFM 脚注靠 id 互链——整树 sanitize 会把这些剥掉（功能静默失效），
//     而放宽 schema 到「什么都不剥」等于没 sanitize。
// 所以这里只做「raw 节点 → 解析 → sanitize → 就地替换」，其余节点一个字节不碰。

// 白名单：以 hast-util-sanitize 的 GitHub 默认 schema 为底（**未显式给出的键自动沿用默认值**，
// 所以这里只写默认不含、而 README 真用得上的部分）。默认已含且够用的：p/div/span/h1-h6/br/hr/
// a/img/picture/source/table 全家/ul/ol/li/dl/details/summary/kbd/ruby/sub/sup/ins/del…
const HTML_SCHEMA: Schema = {
  // 占位注释必须留下（整篇重解析的拼回靠它们，见 rehypeRawHtml）；作者自己写的注释会在拼回时
  // 被丢掉，不会进 DOM。
  allowComments: true,
  tagNames: [
    ...(defaultSchema.tagNames ?? []),
    'figure', 'figcaption', 'mark', 'small', 'u', 'abbr', 'time', 'caption', 'col', 'colgroup', 'wbr',
    // 内联 SVG（仓库自画的 logo / 示意图）。只放结构标签：不放 <foreignObject>（能把 HTML 塞回
    // SVG，等于给白名单开后门）、不放 <use>/<image>（可引用外部资源）、不放 <animate*>（可改属性）。
    'svg', 'g', 'path', 'circle', 'ellipse', 'rect', 'line', 'polyline', 'polygon',
    'text', 'tspan', 'defs', 'linearGradient', 'radialGradient', 'stop', 'clipPath', 'title', 'desc',
  ],
  attributes: {
    ...defaultSchema.attributes,
    // img：默认只放 src（宽度靠 `*` 里的 width/height 是够的，但 srcset/loading/decoding 要显式开）
    img: [...(defaultSchema.attributes?.img ?? []), 'srcSet', 'loading', 'decoding'],
    // source：默认只有 srcSet（<picture> 的 media 是挑图依据，必须留）
    source: ['srcSet', 'media', 'type', 'width', 'height'],
    svg: ['xmlns', 'viewBox', 'width', 'height', 'fill', 'stroke', 'role', 'ariaLabel', 'ariaHidden', 'focusable'],
    g: ['fill', 'stroke', 'strokeWidth', 'transform', 'opacity', 'clipPath'],
    path: ['d', 'fill', 'stroke', 'strokeWidth', 'strokeLinecap', 'strokeLinejoin', 'fillRule', 'clipRule', 'fillOpacity', 'strokeOpacity', 'opacity', 'transform'],
    circle: ['cx', 'cy', 'r', 'fill', 'stroke', 'strokeWidth', 'fillOpacity', 'opacity'],
    ellipse: ['cx', 'cy', 'rx', 'ry', 'fill', 'stroke', 'strokeWidth', 'opacity'],
    rect: ['x', 'y', 'width', 'height', 'rx', 'ry', 'fill', 'stroke', 'strokeWidth', 'opacity'],
    line: ['x1', 'y1', 'x2', 'y2', 'stroke', 'strokeWidth'],
    polyline: ['points', 'fill', 'stroke', 'strokeWidth'],
    polygon: ['points', 'fill', 'stroke', 'strokeWidth'],
    text: ['x', 'y', 'dx', 'dy', 'fontSize', 'fontFamily', 'fontWeight', 'fill', 'textAnchor', 'transform'],
    tspan: ['x', 'y', 'dx', 'dy', 'fill', 'fontSize'],
    stop: ['offset', 'stopColor', 'stopOpacity'],
    linearGradient: ['id', 'x1', 'y1', 'x2', 'y2', 'gradientUnits', 'gradientTransform'],
    radialGradient: ['id', 'cx', 'cy', 'r', 'fx', 'fy', 'gradientUnits', 'gradientTransform'],
    clipPath: ['id'],
  },
  protocols: {
    ...defaultSchema.protocols,
    // data: 是**条件**放行的：protocols 只按 scheme 判定，分辨不出 data:image/png 与
    // data:text/html（后者在 <img> 里虽不执行，但别留这个口子）→ 见 stripUnsafeDataUrls。
    src: [...(defaultSchema.protocols?.src ?? []), 'data'],
    href: [...(defaultSchema.protocols?.href ?? []), 'tel'],
  },
  // strip = 连内容一起删。默认只有 script；style 必须显式加（否则 CSS 会以**文本**形式留在
  // 正文里，白占篇幅还容易误导）。iframe/object/embed/form 等不在白名单里 → 会被降级成
  // 「留子节点、去标签」，这对它们是安全的（脚本/表单能力来自标签本身）。
  strip: ['script', 'style', 'iframe', 'object', 'embed', 'form', 'meta', 'link', 'base', 'template', 'noscript', 'textarea', 'button', 'select', 'option', 'audio', 'video', 'canvas'],
}

// src/srcSet 上的 data: 逐条过筛（protocols 只认单个 URL，srcSet 是逗号分隔的候选列表）。
function stripUnsafeDataUrls(node: Element) {
  for (const key of ['src', 'srcSet'] as const) {
    const raw = node.properties?.[key]
    if (typeof raw !== 'string') continue
    const parts = raw.split(',').map((s) => s.trim()).filter(Boolean)
    const kept = parts.filter((p) => !/^data:/i.test(p) || /^data:image\//i.test(p))
    if (kept.length === parts.length) continue
    if (!kept.length) delete node.properties?.[key]
    else node.properties[key] = kept.join(', ')
  }
}

// firstUrl：srcset 里第一个候选的 URL（`a.png 1x, b.png 2x` → a.png）。
function firstUrl(srcset: unknown): string | undefined {
  const first = String(srcset ?? '').split(',')[0]?.trim().split(/\s+/)[0]
  return first || undefined
}

// <picture> 的主题选择：README 用
//   <source media="(prefers-color-scheme: dark)" srcset="logo-dark.svg"><img src="logo-light.svg">
// 让 logo 跟随深色偏好。但应用的深/亮主题与系统的 prefers-color-scheme 是两回事（系统亮色下
// 照样可以选深色主题），照媒体查询走会挑到与周围底色打架的那一张。这里按**应用当前主题**挑定
// 一张，退化成普通 <img>：往后就没有「媒体查询」这回事了。
function pickPicture(pic: Element, dark: boolean): Element | null {
  const kids = pic.children.filter((c): c is Element => c.type === 'element')
  const img = kids.find((c) => c.tagName === 'img')
  let src: string | undefined
  for (const s of kids.filter((c) => c.tagName === 'source')) {
    const media = String(s.properties?.media ?? '')
    if (!/prefers-color-scheme/i.test(media)) continue // 尺寸/方向类媒体查询不表态：跳过
    // `(prefers-color-scheme: dark)` 命中深色；`not (... dark)` 命中浅色
    const matchesDark = /dark/i.test(media) !== /\bnot\b/i.test(media)
    if (matchesDark === dark) {
      src = firstUrl(s.properties?.srcSet)
      break
    }
  }
  if (!img && !src) return null // 既没有 <img> 兜底也没有 <source>：整块丢掉（渲染不出任何东西）
  return {
    type: 'element',
    tagName: 'img',
    properties: { ...(img?.properties ?? {}), ...(src ? { src } : {}) },
    children: [],
  }
}

// 原始 HTML 的 <pre>/<code> 打标记：组件层据此区分「原始 HTML 的预排版」与「markdown 围栏」
//（围栏要走高亮 + 复制按钮 + 解包 <pre>，原始 <pre> 恰恰要保留它自己那层）。标记必须在
// sanitize **之后**加：白名单里没有它，加在前面会被剥掉。
function markRawHtml(node: Element) {
  if (node.tagName === 'pre' || node.tagName === 'code') node.properties = { ...(node.properties ?? {}), dataHaiHtml: '1' }
}

// transformRaw：**原始 HTML 派生**节点的收尾（<picture> 定型 + data: 过筛 + 打标记）。
//   · skip：从 markdown 子树原样拼回来的节点 —— 一个字节都不碰（它们不该被这条通路的规则碰到，
//     例如围栏的 <pre> 一旦被当成「原始 HTML 的 pre」就会丢掉高亮与复制按钮）。
//   · descend：**容器**是 markdown 节点、但子节点里有原始 HTML（单行 `<p align=center>…</p>`
//     那种拆标签写法）→ 容器本身不碰，只继续往下处理子节点。
function transformRaw(
  node: RootContent,
  dark: boolean,
  skip: Set<Nodes>,
  descend: Set<Nodes>,
): RootContent | null {
  if (node.type !== 'element') return node
  if (skip.has(node)) return node
  if (descend.has(node)) {
    node.children = node.children
      .map((c) => transformRaw(c as RootContent, dark, skip, descend))
      .filter((c): c is ElementContent => c !== null)
    return node
  }
  if (node.tagName === 'picture') {
    const img = pickPicture(node, dark)
    return img ? transformRaw(img, dark, skip, descend) : null
  }
  markRawHtml(node)
  stripUnsafeDataUrls(node)
  node.children = node.children
    .map((c) => transformRaw(c as RootContent, dark, skip, descend))
    .filter((c): c is ElementContent => c !== null)
  return node
}

// 占位注释的取值：`md-3` 单个 markdown 节点；`md-o3` / `md-c3` 包住「内部还有行内 HTML」的
// markdown 节点。前缀带 md- 是为了与作者自己写的注释区分开。
const PH_SINGLE = /^md-(\d+)$/
const PH_OPEN = /^md-o(\d+)$/
const PH_CLOSE = /^md-c(\d+)$/
const commentValue = (n: RootContent) => (n.type === 'comment' ? String(n.value ?? '').trim() : '')

// rehypeRawHtml：把 markdown 里的内联/块级 HTML 变成真实元素（含白名单 sanitize）。
// 主题变化要重跑（<picture> 挑图），故做成 options 形式由组件传 dark。
//
// 为什么要**整篇重解析**、而不是「一个 raw 节点单独解析一次」：markdown 的**行内** HTML 在
// remark 里是**按标签拆开**的 —— `<p align="center"><b>标题</b></p>` 是 raw(`<p …>`) + raw(`<b>`)
// + text(标题) + raw(`</b>`) + raw(`</p>`) 五个兄弟节点。逐个解析只会得到三个各自闭合的残片：
// 居中丢了、粗体丢了（README 里单行写法的居中块正好踩这条，实测过）。
// 思路与 rehype-raw 一致（非 raw 节点换成占位符 → 整段重新解析 → 拼回），多出来的那一层信息是
// 「哪些节点是从 markdown 拼回来的」：sanitize 只该落在原始 HTML 上（理由见本节开头）。
function rehypeRawHtml(options: { dark: boolean }) {
  return (tree: Root) => {
    const stash: RootContent[] = []
    const parts: string[] = []
    let hasRaw = false
    const emit = (nodes: RootContent[]) => {
      for (const n of nodes) {
        if (n.type === 'raw') {
          hasRaw = true
          parts.push(String(n.value ?? '')) // 原文照抄：配对由解析器一次完成
          continue
        }
        const kids = Array.isArray((n as Element).children) ? (n as Element).children as RootContent[] : undefined
        const id = stash.push(n) - 1
        if (kids?.some((k) => k.type === 'raw')) {
          // 子树里还有 raw（拆标签那种）→ 用开/闭占位符包住，让里面的标签参与同一次解析
          parts.push(`<!--md-o${id}-->`)
          emit(kids)
          parts.push(`<!--md-c${id}-->`)
        } else {
          parts.push(`<!--md-${id}-->`) // 整块占位：markdown 的块级结构不卷进 HTML 解析
        }
      }
    }
    emit(tree.children as RootContent[])
    if (!hasRaw) return // 没有内联 HTML（绝大多数正文）：一个字节都不动
    const parsed = fromHtml(parts.join(''), { fragment: true })
    // 此刻树里只有原始 HTML + 占位注释 → 正好可以整树 sanitize（占位注释要留：allowComments）
    const clean = sanitize(parsed as Nodes, HTML_SCHEMA) as Root
    const skip = new Set<Nodes>() // 原样拼回的 markdown 子树
    const descend = new Set<Nodes>() // 容器是 markdown、子节点里有原始 HTML
    // 拼回：占位注释 → 原子树；其余（原始 HTML 派生）留在树上等 transformRaw 收尾。
    const rebuild = (nodes: RootContent[]): RootContent[] => {
      const out: RootContent[] = []
      for (let i = 0; i < nodes.length; i++) {
        const n = nodes[i]
        const v = commentValue(n)
        const open = PH_OPEN.exec(v)
        if (open) {
          // 收集到配对的 md-cN（含嵌套）
          let depth = 1
          const inner: RootContent[] = []
          for (i++; i < nodes.length; i++) {
            const d = nodes[i]
            const dv = commentValue(d)
            if (PH_OPEN.test(dv)) depth++
            else if (PH_CLOSE.test(dv) && --depth === 0) break
            inner.push(d)
          }
          const original = stash[Number(open[1])]
          const merged = { ...original, children: rebuild(inner) } as RootContent
          descend.add(merged)
          out.push(merged)
          continue
        }
        const single = PH_SINGLE.exec(v)
        if (single) {
          const original = stash[Number(single[1])]
          skip.add(original)
          out.push(original)
          continue
        }
        if (n.type === 'comment') continue // 作者自己写的注释：纯噪音，不留
        if (n.type === 'element') {
          out.push({
            ...n,
            children: rebuild(n.children as RootContent[]).filter((c) => c.type === 'element' || c.type === 'text'),
          } as ElementContent as RootContent)
          continue
        }
        out.push(n)
      }
      return out
    }
    tree.children = rebuild(clean.children as RootContent[]) as Root['children']
    tree.children = (tree.children as RootContent[])
      .map((c) => transformRaw(c, options.dark, skip, descend))
      .filter((c): c is RootContent => c !== null)
  }
}

// ==================== 标题锚点 / GitHub alerts / frontmatter ====================

// 标题 id：README 的目录（`[架构](#架构)`）要能点得动，脚注回链之外的锚点也得有落点。
// 前缀 `user-content-` 与 GitHub 一致，也正是 hast-util-sanitize 的 clobber 前缀——于是
// 「markdown 标题」「原始 HTML 里手写的 id」落在同一个命名空间里，也不会撞上应用自己的 DOM id
//（如 React 挂载点 #root）。链接侧的改写见组件里的 a 覆盖。
function rehypeHeadingIds() {
  return (tree: Root) => {
    const slugger = new GithubSlugger()
    const walk = (node: Root | Element) => {
      if (node.type === 'element' && /^h[1-6]$/.test(node.tagName)) {
        const id = node.properties?.id
        if (typeof id !== 'string' || !id) {
          node.properties = { ...(node.properties ?? {}), id: 'user-content-' + slugger.slug(headingText(node)) }
        }
      }
      for (const child of node.children) if (child.type === 'element') walk(child)
    }
    walk(tree)
  }
}

// 表格的数字列：设计 `.bl-table .n` 是手写类名（ui.components.css:1509-1525），
// markdown 里没有对应的语法，只能按列内容推断（判定规则见 lib/tableNumbers.ts）。
// 在这里做而不是在 table 组件里：组件的 children 此时已经渲染成 React 元素，
// 改 AST 来不及；rehype 阶段改元素的 className 才会落到 th/td 上。
function rehypeTableNumbers() {
  return (tree: Root) => {
    const walk = (node: Root | Element) => {
      if (node.type === 'element' && node.tagName === 'table') {
        markTableNumbers(node)
        return
      }
      for (const child of node.children) if (child.type === 'element') walk(child)
    }
    walk(tree)
  }
}

// headingText：标题的纯文本（含行内 code 与图片 alt —— GitHub 的 slug 也把 alt 算进去）。
function headingText(node: Nodes): string {
  let s = node.type === 'text' ? node.value : ''
  if (node.type === 'element' && typeof node.properties?.alt === 'string') s += ' ' + node.properties.alt
  for (const c of 'children' in node ? node.children : []) {
    if (c.type === 'text' || c.type === 'element') s += headingText(c)
  }
  return s
}

const ALERT_KINDS = ['note', 'tip', 'important', 'warning', 'caution']

// GitHub alerts（`> [!NOTE]` 起头的引用块）→ 带类型标题的提示块。
// 自写而不引插件包：标题文案要跟界面语言走（i18n），配色要落在既有主题 token 上——引一个包
// 这两件仍得自己做，不如把那 30 行留在本地。
// 结构走 mdast 的 data.hName/hProperties（mdast-util-to-hast 的官方逃生口），**不拼 HTML 字符串**：
// 拼字符串就得自己转义，那正是 XSS 的老入口。
function remarkGithubAlerts(labels: Record<string, string>) {
  return (tree: MdNode) => {
    const walk = (node: MdNode) => {
      node.children?.forEach(walk)
      if (node.type !== 'blockquote' || !node.children?.length) return
      const first = node.children[0]
      if (first.type !== 'paragraph' || !first.children?.length) return
      const head = first.children[0]
      if (head.type !== 'text' || typeof head.value !== 'string') return
      const m = /^\[!([a-zA-Z]+)\][ \t]*\r?\n?/.exec(head.value)
      const kind = m ? m[1].toLowerCase() : ''
      if (!m || !ALERT_KINDS.includes(kind)) return
      // 标记行整行吃掉；其后若是软换行也一并去掉（否则标题下会多一个空行）
      const rest = head.value.slice(m[0].length)
      if (rest) head.value = rest
      else {
        first.children.shift()
        if (first.children[0]?.type === 'break') first.children.shift()
      }
      if (!first.children.length) node.children.shift()
      node.data = { ...(node.data ?? {}), hName: 'div', hProperties: { className: ['md-alert', 'md-alert-' + kind] } }
      node.children.unshift({
        type: 'paragraph',
        data: { hName: 'div', hProperties: { className: ['md-alert-hd'] } },
        children: [{ type: 'text', value: labels[kind] || kind }],
      })
    }
    walk(tree)
  }
}

// frontmatter 解析（只认顶层 `键: 值`）。列表/多行标量/注释混排 → 返回空，调用方退回原样代码块：
// 元信息不是正文，宁可少加工，也不要把用户没写的 JSON 塞进页面（GitHub 的表格会序列化嵌套值，
// 这里选择原样显示）。
function parseFrontmatterRows(raw: string): [string, string][] {
  const rows: [string, string][] = []
  let cur: [string, string] | null = null
  const unquote = (s: string) => (/^(['"]).*\1$/.test(s.trim()) ? s.trim().slice(1, -1) : s.trim())
  for (const line of raw.replace(/\r\n?/g, '\n').split('\n')) {
    if (!line.trim() || /^\s*#/.test(line)) continue
    const m = /^([A-Za-z0-9_.$-]+)\s*:\s*(.*)$/.exec(line)
    if (m) {
      if (cur) rows.push(cur)
      cur = [m[1], unquote(m[2])]
      continue
    }
    if (cur && /^\s+\S/.test(line)) {
      cur[1] += (cur[1] ? '\n' : '') + line.trim() // 嵌套块：整块保留，不展开
      continue
    }
    return [] // 出现归不了类的行：整体放弃解析
  }
  if (cur) rows.push(cur)
  return rows
}

// frontmatter（YAML）→ 卡片。不接 remark-frontmatter 的后果是实打实的：`---\ntitle: x\n---`
// 会被当成「分隔线 + setext 标题」，README 开头的元信息直接变成正文里一行加粗大字。
function remarkFrontmatterCard(labels: Record<string, string>) {
  return (tree: MdNode) => {
    const walk = (children: MdNode[]) => {
      for (let i = 0; i < children.length; i++) {
        const node = children[i]
        if (node.type === 'yaml' || node.type === 'toml') {
          children[i] = frontmatterCard(String(node.value ?? ''), labels)
          continue
        }
        if (node.children) walk(node.children)
      }
    }
    walk(tree.children ?? [])
  }
}

function frontmatterCard(raw: string, labels: Record<string, string>): MdNode {
  const rows = parseFrontmatterRows(raw)
  const body: MdNode[] = rows.length
    ? rows.map(([k, v]) => ({
      type: 'paragraph',
      data: { hName: 'div', hProperties: { className: ['md-fm-row'] } },
      children: [
        { type: 'text', value: k, data: { hName: 'span', hProperties: { className: ['md-fm-k'] } } },
        { type: 'text', value: v, data: { hName: 'span', hProperties: { className: ['md-fm-v'] } } },
      ],
    }))
    : [{ type: 'code', value: raw.replace(/\n+$/, '') }] // 解析不出键值：原样代码块（带复制按钮）
  return {
    type: 'paragraph',
    data: { hName: 'div', hProperties: { className: ['md-fm'] } },
    children: [
      {
        type: 'paragraph',
        data: { hName: 'div', hProperties: { className: ['md-fm-hd'] } },
        children: [{ type: 'text', value: labels.frontmatter || 'frontmatter' }],
      },
      ...body,
    ],
  }
}


// Mermaid 图表（flowchart / 时序图 / 类图 / 甘特图 / 饼图 / ER / 思维导图…）。
// 识别 ```mermaid 围栏 → 渲染为 SVG；语法错误回退显示源码（+ 错误提示）。
// 主题随应用深/亮切换重渲；mermaid 要求 id 全局唯一 → 每次渲染用递增计数器。
let mermaidSeq = 0
function MermaidBlock({ code }: { code: string }) {
  const t = useT()
  const resolved = useResolvedTheme()
  const [svg, setSvg] = useState('')
  const [error, setError] = useState('')
  const idRef = useRef(`mermaid-${++mermaidSeq}`)

  useEffect(() => {
    let alive = true
    setSvg('')
    setError('')
    // mermaid 渲染是异步的（内部走 worker/布局），失败（语法错误/超时）回退源码
    getMermaid().then(async (m) => {
      if (!alive) return
      try {
        const mm = m.default || m
        // 首次使用时初始化（主题跟随；后续 render 复用配置）
        const isDark = resolved === 'ink'
        mm.initialize({
          startOnLoad: false,
          theme: isDark ? 'dark' : 'default',
          securityLevel: 'loose', // 允许 flowchart 中的 HTML 标签（常用）
          fontFamily: 'var(--font-mono)',
        })
        const { svg } = await mm.render(idRef.current, code)
        if (alive) setSvg(svg)
      } catch (e) {
        if (alive) setError(e instanceof Error ? e.message : String(e))
      }
    })
    return () => {
      alive = false
    }
  }, [code, resolved])

  if (error) {
    return (
      <div className="mermaid-block mermaid-error">
        <div className="mermaid-err-hd">{t('md.mermaidError')}</div>
        <pre className="cb-body cb-plain"><code>{code}</code></pre>
      </div>
    )
  }
  if (svg) {
    return <div className="mermaid-block" dangerouslySetInnerHTML={{ __html: svg }} />
  }
  // 渲染中：先显示源码，避免空白闪烁
  return (
    <div className="codeblock">
      <div className="cb-hd"><span className="cb-lang">mermaid</span></div>
      <pre className="cb-body cb-plain"><code>{code}</code></pre>
    </div>
  )
}

// 复制到剪贴板 + 结果反馈（三处代码块头部共用：mermaid / html / 普通代码块）。
// 为什么不能静默失败（2026-09-13 实测教训）：复制失败必须让用户看得见，否则无法区分
// 「没点上」与「坏了」——曾出现各处 catch{} 吞错、用户只看到「点了没反应」。
// 为什么走 copyText 而不是裸 navigator.clipboard（2026-09-15 实测更正）：Electron 下写剪贴板
// 的权限名随「是否用户手势」漂移（真实点击 → clipboard-sanitized-write），只放行
// clipboard-read 时点击必抛 NotAllowedError；copyText 内含主进程兜底，失败也是真失败。
type CopyState = 'idle' | 'ok' | 'fail'
function useCopy(text: string): { state: CopyState; copy: () => Promise<void> } {
  const [state, setState] = useState<CopyState>('idle')
  const timerRef = useRef<number | undefined>(undefined)
  useEffect(() => () => window.clearTimeout(timerRef.current), [])
  const copy = async () => {
    const ok = await copyText(text)
    setState(ok ? 'ok' : 'fail')
    window.clearTimeout(timerRef.current)
    timerRef.current = window.setTimeout(() => setState('idle'), 1600)
  }
  return { state, copy }
}

/** 复制按钮文案：统一三态（idle / 已复制 / 复制失败），三处代码块头部共用。 */
function copyLabel(t: (k: string) => string, state: CopyState, idleKey = 'md.copy'): string {
  if (state === 'ok') return t('md.copied')
  if (state === 'fail') return t('md.copyFail')
  return t(idleKey)
}

// 注入骨架的「主题画布」：iframe 内拿不到应用的 CSS 变量，所以按当前解析出的主题
// 烘一份最小样式进去。做三件事，都是**低侵入**的：
//   ① 画布：body 底色/文字色/字体栈 = 与应用对话区同源（深色主题不再是一块刺眼白底，
//      正是用户反馈的「不贴合主题」）；未写样式的裸产出也因此读得下去。
//   ② 设计令牌：把应用主题映射成 --hai-* 变量暴露给内容（bg/surface/text/text-2/line/
//      accent）。模型只要用 var(--hai-*) 写样式，**深/亮两套主题都自动成立** —— 这是
//      「贴合系统主题」能真正成立的关键：模型无法在 iframe 里读到应用主题，只能靠这层。
//   ③ color-scheme：让原生控件/滚动条跟随主题（否则深色下内容里的滚动条仍是亮色）。
// 只落在 :root/body 与「完全没样式时的 table 兜底」上；模型自己的规则在同优先级下
// 后声明即覆盖（我们不使用 !important，也不碰任何后代元素）。
// readHaiTokens：把应用当前主题的 token 读成预览 iframe 用的那一组。
// 只在浏览器里读得到（getComputedStyle）；读不到就用兜底（测试/SSR）。
const HAI_TOKEN_FALLBACK: Record<'dark' | 'light', Record<'bg' | 'surface' | 'text' | 'text2' | 'line' | 'accent', string>> = {
  dark: { bg: '#1a1614', surface: '#231d1a', text: '#f0e9e4', text2: '#ada19a', line: '#42382f', accent: '#d97a66' },
  light: { bg: '#fdfcfb', surface: '#ffffff', text: '#1b1917', text2: '#5e5955', line: '#d9d2cc', accent: '#b23a2c' },
}
function readHaiTokens(dark: boolean) {
  const fb = HAI_TOKEN_FALLBACK[dark ? 'dark' : 'light']
  if (typeof document === 'undefined') return fb
  const cs = getComputedStyle(document.documentElement)
  const read = (name: string, fallback: string) => cs.getPropertyValue(name).trim() || fallback
  return {
    bg: read('--paper', fb.bg),
    surface: read('--paper-2', fb.surface),
    text: read('--ink', fb.text),
    text2: read('--ink-2', fb.text2),
    line: read('--ink-line-2', fb.line),
    accent: read('--cinnabar-2', fb.accent),
  }
}

function canvasCss(theme: 'ink' | 'paper'): string {
  const dark = theme !== 'paper'
  // 色值**读当前真实 token**（--paper/--paper-2/--ink/--ink-2/--ink-line-2/--cinnabar-2），
  // 不再抄一份 hex：抄的那份必然随主题改动整体过期 —— 2026-09-21 换朱砂主题时它就过期了一次
  //（抄的是旧的黄褐 + 砖红）。读计算值还顺带覆盖"用户自定义亮色底色"这条路径。
  // 兜底值只用于 SSR/测试这类没有 document 的场景。
  const t = readHaiTokens(dark)
  return `:root{color-scheme:${dark ? 'dark' : 'light'};` +
    `--hai-bg:${t.bg};--hai-surface:${t.surface};--hai-text:${t.text};` +
    `--hai-text-2:${t.text2};--hai-line:${t.line};--hai-accent:${t.accent};}` +
    `body{margin:8px;background:var(--hai-bg);color:var(--hai-text);` +
    `font-family:system-ui,-apple-system,"PingFang SC",sans-serif;line-height:1.6;}` +
    // 裸 <table>（模型完全不写样式时最常见）至少有线、有内边距；有样式时会被覆盖。
    `table{border-collapse:collapse;}` +
    `th,td{border:1px solid var(--hai-line);padding:6px 10px;text-align:left;}`
}

// HTML 代码块「高级渲染」：iframe 沙箱实时预览（小型 CodePen）。
// 安全设计：sandbox="allow-scripts"（无 allow-same-origin）→ 脚本在隔离 origin
// 运行，访问不到主应用 DOM/localStorage/cookie；无 allow-top-navigation → 不能
// 跳转父页面。与「直接 dangerouslySetInnerHTML 执行 HTML」相比，这是唯一安全的
// 实时预览方式（直接注入会让任意 <script> 摸到应用内部）。
// UI：卡片头「渲染 / 源码」切换；默认渲染；**默认无壳**（不描边框、不显工具条，
// 悬停才浮出，见 index.css .htmlblock 段）。高度自适应：srcdoc 注入探针脚本
// （ResizeObserver + postMessage 上报 body 高度）→ 矮内容自然收缩、高内容封顶
// 560px 内滚（完整可滚动查看；如需右侧浏览器独立加载，见 write_file 工具卡的
// 「打开」——只有真实落盘文件才提供，代码块本身不猜路径）。
//
// 悬停为何不能只用 CSS（实测结论，别改回纯 CSS）：隔离 origin 的 iframe 是独立
// 进程（OOPIF），**指针在其上方时父文档收不到任何指针事件、父容器 :hover 也不命中**
// （普通同源 iframe 会命中）。而这块区域 99% 的时间被预览 iframe 占满 → 纯 CSS
// 悬停等于「永远不浮出」。故复用已有的探针通道：子文档 mousemove → postMessage
// 上报 → 父组件置 frameHover；「移出」则由父文档侧反推（能收到父文档指针事件 =
// 指针已不在 iframe 上）。回归见 e2e/verify_html_preview_chrome.mjs。
// streaming：本次 Markdown 仍在增长（assistant 块未结束）。
//
// **流式中不挂 iframe**（2026-10 真机事故）。原因不是"性能"，是正确性：
//   - 流式时 code 每来一个 token 就变 → doc 重算 → srcDoc 变化 → iframe **整帧重载**。
//     重载瞬间是空白（.htmlblock-frame 的底色），用户看到的就是"白板 + 闪烁"；
//   - 更糟的是**半截 HTML 会被执行**：模型还没写完 `<script>` 时，浏览器把这段
//     不完整的 JS 当脚本跑，抛 `Unexpected end of input`；而我们在末尾追加的探针
//     `<script>` 会被那个未闭合的 `<script>` 吞进去一起解析 → about:srcdoc 上刷出
//     十几条 SyntaxError（实测一次流式 12 条）。这不是"警告"，是模型代码真的被执行坏了。
//
// 故流式中只渲染与主题一致的骨架（高度固定，避免布局跳动），等围栏闭合/流结束后
// 一次性挂 iframe。用户感知：先看到"正在生成"，结束后看到完整成品 —— 与修复前
// "最后才显示完整 UI" 的观感一致，但过程不再闪、不再报错。
function HtmlPreviewBlock({
  code,
  streaming,
  path,
  fenceClosed,
  widgetBlockId,
  widgetSessionId,
  widgetInteractive,
}: {
  code: string
  streaming?: boolean
  path?: string
  /** 围栏在原文里是否已闭合（流式期 settle 的触发条件；缺省 = 只认 `streaming`）。 */
  fenceClosed?: boolean
  widgetBlockId?: string
  widgetSessionId?: string
  widgetInteractive?: boolean
}) {
  const t = useT()
  // 通道 ② 的回传能力（协议 §12）：手机上是 false（没有草稿区）。此时组件照常渲染
  //（预览还是要能看），但**明说**「需要回到桌面端交互」，并且不接 iframe 的回复。
  const caps = useHostCapabilities()
  const capsRef = useRef(caps)
  capsRef.current = caps
  // 宿主动作走 host seam（P8-01b）：widget 回复 / 右侧浏览器打开都不再直接读桌面 store。
  // 用 ref 是为了不动下面那条 [] 依赖的 postMessage 监听（动作对象本身是稳定的，
  // 但把 effect 的依赖列表扩开会让「换 provider 就重挂监听」这种隐式契约冒出来）。
  const host = useHostPanelsActions()
  const hostRef = useRef(host)
  hostRef.current = host
  const resolved = useResolvedTheme()
  const [mode, setMode] = useState<'preview' | 'source'>('preview')
  const [height, setHeight] = useState<number | undefined>(undefined) // iframe 实测高度（未测前 undefined → CSS 兜底 240px）
  const [frameHover, setFrameHover] = useState(false) // 指针在预览 iframe 内容上方（子探针上报）
  const frameRef = useRef<HTMLIFrameElement>(null)
  const blockRef = useRef<HTMLDivElement>(null)
  /* —— live frame 预算（R2/R3，20-perf §3）——
     这块是**真浏览上下文**：`sandbox="allow-scripts"` 无 allow-same-origin ⇒ opaque origin
     ⇒ Chromium 走 OOPIF（独立渲染进程）。一个会话几十个 widget 时它会一直涨，而 roughSize
     只量数据、量不到它。所以：① 每会话最多 LIVE_FRAME_CAP 个挂载；② 离屏超 2 屏 → 卸成
     **等高占位**（高度取卸载前实测值，所以版面不塌、滚动位置不动）；③ 回到 1 屏以内 →
     重新挂（IntersectionObserver 提前一屏唤醒，见下面的 IO effect）。 */
  const frameIdRef = useRef('')
  if (!frameIdRef.current) frameIdRef.current = newFrameId()
  const [suspended, setSuspended] = useState(false) // true = iframe 已卸载，挂着等高占位
  const [suspendedH, setSuspendedH] = useState(0) // 占位高度 = 卸载前实测高度（px）
  const suspendedRef = useRef(false)
  suspendedRef.current = suspended
  const lastFrameHRef = useRef(0) // 最后一次实测 iframe 高度（占位高度的兜底来源）
  /* 探针**报过一次**真实高度没有。
     为什么必须单独记：`.pv-frame` 的 CSS 兜底是 240px，探针回报前量到的 240 是**假的**。
     若这时把它卸成占位，占位就永远停在 240（iframe 没了，探针再也没机会纠正）—— 高内容
     被压扁 180px，而且是永久的。所以「没量到真高度」= 不许卸（见 host.height）。 */
  const measuredRef = useRef(false)
  const hoverRef = useRef(false)
  hoverRef.current = frameHover
  const docCharsRef = useRef(0)
  /* doc 是「挂载那一刻的画面」，不跟着主题重算（R1）；所以主题值走 ref 读最新，
     避免把它塞进 useMemo 的依赖里又变成"每切一次主题重造 srcDoc"。 */
  const resolvedRef = useRef(resolved)
  resolvedRef.current = resolved
  /* —— Live widget v2（86-live-widget-v2-plan.md）——
     流式期挂「shell iframe」只加载一次（无模型脚本）+ 节流 patch 去脚本 HTML/CSS；
     围栏闭合（fenceClosed）或消息结束（streaming=false）后一次性重挂 finalDoc（脚本才执行）。
     身份 = `<meta name="hai-id">` 或内容寻址 `hw-<8hex>`（deriveLiveWidgetId）。 */
  const live = Boolean(streaming) && !fenceClosed
  const showSkeleton = live && !code.trim()
  const liveRef = useRef(live)
  liveRef.current = live
  const meta = useMemo(() => liveWidgetMeta(code), [code])
  const uiId = useMemo(() => resolveLiveWidgetId(widgetBlockId, code), [widgetBlockId, code])
  const uiIdRef = useRef(uiId)
  uiIdRef.current = uiId
  const scopeRef = useRef({ sessionId: widgetSessionId ?? '', blockId: widgetBlockId ?? '', interactive: Boolean(widgetInteractive) })
  scopeRef.current = { sessionId: widgetSessionId ?? '', blockId: widgetBlockId ?? '', interactive: Boolean(widgetInteractive) }
  const [errors, setErrors] = useState<string[]>([])

  // shell 文档只构建一次（主题初始值烘进去；切主题走 __haitheme，不重建 srcDoc）。
  const shellDoc = useMemo(() => buildShellDoc(resolvedRef.current), [])

  // 最终文档（settle）：模型原文 + CSP + base/theme 样式 + 探针（脚本此时才执行）。
  // 依赖里**没有 resolved**（R1）：主题不进 srcDoc 的键，否则每切一次主题整帧重载。
  // 流式期不构建（`live` 时用 shellDoc）——避免每个 chunk 重算一次完整文档。
  const doc = useMemo(() => (live ? '' : buildFinalDoc(code, { uiId, theme: resolvedRef.current })), [code, uiId, live])


  // 代码变化 → 重置高度等待重新测量。
  // 注意不动 frameHover：流式下 srcDoc 会反复重载，若跟着复位，指针停在预览上时
  // 工具条会跟着闪。
  useEffect(() => {
    // 流式 patch 期间高度由探针持续回报；这里不重置（否则每 chunk 掉回 240 兜底 → 跳）。
    if (liveRef.current) return
    measuredRef.current = false // 新文档要重新量（见 measuredRef 的注释）
    setHeight(undefined)
  }, [code])

  /* 计量口径（R3）：srcdoc 字符数随 code 变（含注入的骨架/探针），[budget] 那行据此
     算 frame 的估算字节。放 ref 而不是 effect 的依赖：注册只做一次，值随时读最新。 */
  docCharsRef.current = live ? shellDoc.length : doc.length

  /* 注册到帧预算（每会话一个注册表，见 store/viewBudget 的 registerLiveFrame）。
     `host` 里的闭包全部读 ref，所以注册只做一次 —— 若跟着 code/theme 重注册，每次
     流式 chunk 都会把这块从「已注册」里摘掉再塞回去，决策器就会把它当成新块。
     streaming 期间没有 iframe（见组件头注释），不注册；等围栏闭合再进账。 */
  useEffect(() => {
    if (showSkeleton) return
    const host: FrameHost = {
      id: frameIdRef.current,
      rect: () => blockRef.current?.getBoundingClientRect() ?? null,
      // 探针点亮的 hover + CSS 命中（指针在占位/动作条上时 iframe 根本不存在）。
      hovered: () => hoverRef.current || Boolean(blockRef.current?.matches(':hover')),
      // 含「焦点在 iframe 元素自身」：焦点进了子文档时，父文档的 activeElement 就是 iframe。
      focused: () => {
        const a = typeof document === 'undefined' ? null : document.activeElement
        return Boolean(a && blockRef.current?.contains(a))
      },
      live: () => !suspendedRef.current,
      height: () => {
        if (!measuredRef.current) return 0 // 探针还没报过 → 现在的 240 是 CSS 兜底，不是内容高度
        const px = frameRef.current?.getBoundingClientRect().height ?? 0
        if (px > 0) lastFrameHRef.current = px
        return px > 0 ? px : lastFrameHRef.current
      },
      docChars: () => docCharsRef.current,
      // 卸载：height 是**卸载前实测高度**，原样当占位高度（误差 0 —— 同一个盒子换了内容）。
      suspend: (px) => {
        lastFrameHRef.current = px
        setSuspendedH(px)
        setSuspended(true)
        setFrameHover(false) // 探针已不在，别再留一个常驻动作条
      },
      resume: () => setSuspended(false),
    }
    const off = registerLiveFrame(host)
    return off
  }, [showSkeleton])

  /* 回到视口 → 重新挂载。rootMargin 提前一屏（与 FRAME_NEAR_SCREENS 同一个数）：
     滚到眼前才唤醒已经来不及了，那会是一块白。这里只负责**唤醒**，判定仍在
     runFrameBudget 里（一条决策路径，避免「IO 说挂、planner 说卸」的拉锯）。 */
  useEffect(() => {
    if (showSkeleton) return
    const el = blockRef.current
    if (!el || typeof IntersectionObserver === 'undefined') return
    const m = `${FRAME_NEAR_SCREENS * 100}% 0px ${FRAME_NEAR_SCREENS * 100}% 0px`
    const io = new IntersectionObserver(() => scheduleFrameBudget(), { rootMargin: m })
    io.observe(el)
    return () => io.disconnect()
  }, [showSkeleton])

  // 切到源码 / 切回预览也是「用户在看这块」的信号：让决策器重算一次。
  useEffect(() => {
    scheduleFrameBudget()
  }, [mode, showSkeleton])

  /* —— 流式 patch（86-live-widget-v2-plan.md §3.4/§3.5）——
     每 chunk 解析 partial（DOMParser + 去脚本/事件/远程资源），≤80ms 合并一次，
     用 postMessage 写进 shell iframe 的 `#hai-style` / `#hai-root`（root inert）。
     文本没变不发；settle 后走 finalDoc 重挂（脚本此时才执行）。 */
  const patchRef = useRef({ style: '', html: '' })
  const lastPatchRef = useRef('')
  const patchTimerRef = useRef<number | null>(null)
  const flushPatch = () => {
    const cur = patchRef.current
    const key = cur.style + '\u0000' + cur.html
    if (key === lastPatchRef.current) return
    lastPatchRef.current = key
    try {
      frameRef.current?.contentWindow?.postMessage({ __hai: 1, t: 'patch', style: cur.style, html: cur.html }, '*')
    } catch {
      /* iframe 没了 */
    }
  }
  useEffect(() => {
    if (!live) return
    const p = parseLivePartial(code)
    if (p.tooLarge) return
    patchRef.current = { style: p.style, html: p.html }
    if (patchTimerRef.current != null) return
    patchTimerRef.current = window.setTimeout(() => {
      patchTimerRef.current = null
      flushPatch()
    }, 80)
  }, [code, live])
  useEffect(
    () => () => {
      if (patchTimerRef.current != null) {
        window.clearTimeout(patchTimerRef.current)
        patchTimerRef.current = null
      }
    },
    [],
  )

  // 接收 iframe 内探针上报：高度 + 悬停 + 「把这句话发回会话」。
  //
  // 校验分三层，缺一不可：
  //  ① e.source —— 只认**本组件这个** iframe 的 window。沙箱是 opaque origin，
  //     e.origin 恒为 "null"，用它判来源等于没判；页面里若有多块 UI，靠 source
  //     才能区分「哪一块发的」（否则 A 块能冒充 B 块）。
  //  ② __haireply === 1 —— 版本闸。未来协议升级时旧宿主自然丢弃新消息。
  //  ③ shape —— id/kind/text/data 逐个校验，形状不对就丢，不做任何纠正/截断
  //     （"尽力修复"会把畸形输入变成看似合法的输入）。
  //
  // 语义：**只写进草稿，绝不自动发送**。回复绕过 composer 就等于给生成代码开了
  // 一条读者看不见的对模型信道（prompt injection）。文本一律当纯文本进 textarea，
  // 这里不做任何 HTML 渲染。
  useEffect(() => {
    const onMsg = (e: MessageEvent) => {
      if (e.source !== frameRef.current?.contentWindow) return
      const d = e.data as {
        __htmlh?: number
        __htmlhover?: number
        __haireply?: number
        __haiact?: number
        __hai?: number
        t?: unknown
        height?: unknown
        id?: unknown
        kind?: unknown
        text?: unknown
        data?: unknown
        ui_id?: unknown
        action?: unknown
        payload?: unknown
        message?: unknown
        values?: unknown
      } | null
      if (!d || typeof d !== 'object') return

      if (d.__haireply === 1) {
        // 宿主没有回传落点（手机）：直接不接。界面上那行说明已经告诉读者该去哪。
        if (!capsRef.current.supportsWidgetReply) return
        const id = d.id
        const kind = d.kind
        const text = d.text
        if (typeof id !== 'string' || !REPLY_ID_RE.test(id)) return
        if (typeof kind !== 'string' || !WIDGET_REPLY_KINDS.has(kind)) return
        if (typeof text !== 'string') return
        const body = text.trim()
        if (!body || text.length > WIDGET_REPLY_MAX_TEXT) return
        if (d.data !== undefined) {
          if (typeof d.data !== 'object' || d.data === null || Array.isArray(d.data)) return
          try {
            if (JSON.stringify(d.data).length > WIDGET_REPLY_MAX_DATA) return
          } catch {
            return
          }
        }
        hostRef.current.receiveWidgetReply(body, id)
        return
      }

      // v2：`__hai` 子类型（错误 / 状态 / resize / ack / ready）
      if (d.__hai === 1) {
        const sub = d.t
        if (sub === 'error') {
          const err = validateHaiError(d)
          if (err && !liveRef.current) {
            setErrors((prev) => (prev.includes(err.message) ? prev : [...prev, err.message].slice(-3)))
          }
          return
        }
        if (sub === 'state') {
          const st = validateHaiState(d)
          if (st) {
            const sc = scopeRef.current
            hostRef.current.setWidgetState(sc.sessionId, uiIdRef.current, st.values)
          }
          return
        }
        if (sub === 'resize') {
          const h = d.height
          if (typeof h === 'number' && h > 0 && h <= 4000) {
            measuredRef.current = true
            setHeight(Math.max(h + 2, 40))
          }
          return
        }
        return
      }

      // v2：`__haiact`（window.hai 的动作）。四道闸：e.source（上方）→ 版本 → 形状 →
      // 幂等（stageWidgetAction 的去重键）；状态门（流式/只读/无会话归属一律拒）。
      if (d.__haiact === 1) {
        const sc = scopeRef.current
        const ack = (status: string, id?: unknown) => {
          try {
            frameRef.current?.contentWindow?.postMessage(
              { __hai: 1, t: 'ack', id: typeof id === 'string' ? id : '', status },
              '*',
            )
          } catch {
            /* noop */
          }
        }
        const res = validateActInput(d, uiIdRef.current)
        if (!res.ok) return
        const act = res.act
        if (liveRef.current || !sc.sessionId || !sc.interactive) {
          ack('rejected', act.id)
          return
        }
        const stage = (action: 'prompt' | 'submit', text: string) =>
          hostRef.current.stageWidgetAction({
            sessionId: sc.sessionId,
            blockId: sc.blockId,
            uiId: uiIdRef.current,
            kind: WIDGET_ACTION_KIND,
            action,
            text,
            ...(act.payload === undefined ? {} : { data: act.payload }),
          })
        if (act.action === 'prompt') {
          const text = (act.text ?? '').trim()
          if (!text) {
            ack('rejected', act.id)
            return
          }
          const r = stage('prompt', text)
          ack(r === 'staged' ? 'staged' : r === 'duplicate' ? 'duplicate' : 'rejected', act.id)
          return
        }
        if (act.action === 'submit') {
          const values = act.payload
          if (!values || typeof values !== 'object' || Array.isArray(values)) {
            ack('rejected', act.id)
            return
          }
          const text = (act.text ?? '').trim() || tStatic('livewidget.submitLabel')
          const r = stage('submit', text)
          ack(r === 'staged' ? 'staged' : r === 'duplicate' ? 'duplicate' : 'rejected', act.id)
          return
        }
        if (act.action === 'link') {
          const url = (act.payload as { url?: unknown } | undefined)?.url
          if (!isHttpUrl(url)) {
            ack('rejected', act.id)
            return
          }
          hostRef.current.openExternal(url)
          ack('done', act.id)
          return
        }
        if (act.action === 'notify') {
          const p = (act.payload ?? {}) as { text?: unknown; level?: unknown }
          const msg = typeof p.text === 'string' ? p.text.slice(0, 300) : ''
          if (msg) hostRef.current.showToast(msg, p.level === 'error' ? 'error' : 'ok')
          ack('done', act.id)
          return
        }
        if (act.action === 'resize') {
          const h = (act.payload as { height?: unknown } | undefined)?.height
          if (typeof h === 'number' && h > 0 && h <= 4000) {
            measuredRef.current = true
            setHeight(Math.max(h + 2, 40))
          }
          ack('done', act.id)
          return
        }
        if (act.action === 'download') {
          const p = (act.payload ?? {}) as { name?: unknown; mime?: unknown; dataBase64?: unknown }
          const name = sanitizeDownloadName(p.name)
          const mime = typeof p.mime === 'string' && p.mime ? p.mime.slice(0, 100) : 'application/octet-stream'
          const b64 = typeof p.dataBase64 === 'string' ? p.dataBase64 : ''
          if (!b64) {
            ack('rejected', act.id)
            return
          }
          void hostRef.current.saveFile(name, mime, b64).then((r) => {
            if (!r.ok && r.error && r.error !== '已取消') hostRef.current.showToast(r.error, 'error')
          })
          ack('done', act.id)
          return
        }
        ack('rejected', act.id)
        return
      }

      if (d.__htmlh === undefined && d.__htmlhover === undefined) return
      const h = d.__htmlh
      // 不在这里截断：这块要按内容**完整**渲染（预览没有高度上限，超出由 iframe 内滚）
      if (typeof h === 'number' && h > 0) {
        measuredRef.current = true
        setHeight(Math.max(h + 2, 40))
      }
      if (d.__htmlhover === 1) setFrameHover(true)
    }
    window.addEventListener('message', onMsg)
    return () => window.removeEventListener('message', onMsg)
  }, [])

  // 悬停「退出」的判定：指针在 iframe 上方时父文档收不到任何指针事件，所以
  // **能收到**父文档指针事件 == 指针已不在 iframe 上；此时若已移出整块（工具条浮层
  // 之外）→ 收起。只在浮出期间挂监听（无悬停时零开销）。
  // 另外三处兜底：① 滚动会把整块从指针下挪走却不产生指针事件；② 指针移出应用窗口
  // （最后一个指针事件仍在块内，之后就没有事件了）；③ 窗口失焦。若指针其实还在预览
  // 上，下一次移动会由子探针重新点亮（宁可短暂消失，也不留一个悬空的工具条）。
  useEffect(() => {
    if (mode !== 'preview' || !frameHover) return
    const onMove = (e: PointerEvent) => {
      const r = blockRef.current?.getBoundingClientRect()
      if (!r) return
      const inside = e.clientX >= r.left && e.clientX <= r.right && e.clientY >= r.top && e.clientY <= r.bottom
      if (!inside) setFrameHover(false)
    }
    const off = () => setFrameHover(false)
    window.addEventListener('pointermove', onMove, true)
    window.addEventListener('scroll', off, true)
    document.addEventListener('mouseleave', off) // 指针离开文档（含移出窗口）
    window.addEventListener('blur', off)
    return () => {
      window.removeEventListener('pointermove', onMove, true)
      window.removeEventListener('scroll', off, true)
      document.removeEventListener('mouseleave', off)
      window.removeEventListener('blur', off)
    }
  }, [mode, frameHover])

  // 离开预览模式 → 清掉悬停态：否则从源码切回渲染时，浮层会「无悬停自显」。
  useEffect(() => {
    if (mode !== 'preview') setFrameHover(false)
  }, [mode])

  // 右侧侧边栏展示用的干净文档：与 doc 同构但**不含探针脚本**（探针只为对话内
  // 自适应高度服务，侧边栏全尺寸展示不需要，避免 postMessage 干扰）。
  const cleanDoc = useMemo(() => {
    return /<html[\s>]/i.test(code)
      ? code
      : `<!doctype html><html><head><meta charset="utf-8"><style>${canvasCss(resolved)}</style></head><body>${code}</body></html>`
  }, [code, resolved])
  /* 主题消息（R1）：切主题 → 发一条消息 → iframe 内的 __haitheme 处理器改写 :root 变量。
     已挂载的浏览上下文因此**一次都不重载**：填了一半的表单、展开的折叠、滑块位置都在。 */
  const themeMsg = useMemo(() => {
    const darkNow = resolved !== 'paper'
    return {
      __haitheme: 1,
      colorScheme: darkNow ? 'dark' : 'light',
      vars: readLiveTokens(darkNow),
    }
  }, [resolved])
  const postTheme = () => {
    try {
      frameRef.current?.contentWindow?.postMessage(themeMsg, '*')
    } catch {
      /* iframe 已卸载：没有落点，也就没有副作用 */
    }
  }
  // 主题变化 → 就地改写；切回预览模式 → 补一次（源码模式下 iframe 不在，消息没人接）。
  useEffect(() => {
    if (mode === 'preview') postTheme()
    // postTheme 每次渲染都是新函数，但它读的只有 themeMsg/frameRef —— 依赖就是 themeMsg
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [themeMsg, mode])

  // `__haistate` 广播（§5.6）：iframe load 后发一次（恢复 answered/values 外观）。
  const postState = () => {
    try {
      const sc = scopeRef.current
      const st = hostRef.current.getWidgetState(sc.sessionId, uiIdRef.current)
      frameRef.current?.contentWindow?.postMessage(
        {
          __haistate: 1,
          ui_id: uiIdRef.current,
          answered: Boolean(st?.answered),
          ...(st?.values ? { values: st.values } : {}),
        },
        '*',
      )
    } catch {
      /* iframe 已卸载 */
    }
  }
  const onFrameLoad = () => {
    postTheme()
    if (liveRef.current) {
      // shell 刚加载完：补发最后一帧 patch（加载前发的消息没人接）
      lastPatchRef.current = ''
      flushPatch()
    } else {
      postState()
    }
  }
  const interactiveLive = Boolean(widgetInteractive && widgetSessionId && caps.supportsWidgetReply)
  const onFixError = () => {
    const msg = errors[0]
    if (!msg || !interactiveLive) return
    hostRef.current.sendUserMessage(fixPrompt(meta.title ?? '', uiIdRef.current, msg))
    setErrors([])
  }

  const openInBrowser = () => {
    // 未落盘的纯展示代码块：内容本身即展示对象 → 右侧侧边栏（web tab）展示。
    // 有落盘文件的场景由 write_file 工具卡「打开」负责（file://），此处不猜路径。
    hostRef.current.openHtmlContentInBrowser(cleanDoc)
  }

  // 流式中且还没有任何内容：渲染与主题一致的骨架（高度固定，避免布局跳动）。
  // 有内容后走 shell iframe 的流式 patch（§3.3）。
  if (showSkeleton) {
    return (
      <div ref={blockRef} className="htmlblock htmlblock-streaming">
        <div className="htmlblock-hd hd-on">
          <span className="htmlblock-tabs">
            <span className="mono" style={{ fontSize: 11.5, color: 'var(--text-3)' }}>{t('md.htmlGenerating')}</span>
          </span>
          <span className="grow" />
        </div>
        <div className="htmlblock-skeleton" aria-busy="true" aria-live="polite">
          <span className="mono">{t('md.htmlGeneratingHint')}</span>
        </div>
      </div>
    )
  }

  // 这块**不折叠**，直接按内容完整渲染（高度由 iframe 内探针上报）；指针移上来才
  // 浮出三个动作：预览 / 源码 / 在访达中打开（没有落盘路径时那一位是「在浏览器
  // 打开」—— 同一个位置、说真话，不冒充访达）。
  const revealLabel = path ? t('md.htmlReveal') : t('md.htmlOpenBrowserBtn')
  const onReveal = () => {
    if (path && bridge?.showItemInFolder) {
      void bridge.showItemInFolder(path)
      return
    }
    openInBrowser()
  }
  return (
    // blockRef 必须挂在这块**预览**分支的根元素上（与上面的 streaming 骨架同一个语义）：
    // 父文档侧那套「指针移出即收起」的反推（见上面 pointermove 的 effect）全靠它的
    // 矩形做命中测试，`blockRef.current === null` 会让处理器在 `if (!r) return` 处早退 ——
    // 表现就是「悬停过一次之后动作条常驻，再也不消失」（e2e:html-preview 第 ③ 项）。
    <div ref={blockRef} className="cy-frame" data-slot="artifact">
      <div className={`pv${frameHover ? ' hd-on' : ''}`}>
        <div className="pv-bar" role="group" aria-label={t('md.htmlTabsAria')}>
          <button className="pv-btn" aria-pressed={mode === 'preview'} onClick={() => setMode('preview')}>
            {t('md.htmlPreviewAction')}
          </button>
          <button className="pv-btn" aria-pressed={mode === 'source'} onClick={() => setMode('source')}>
            {t('md.htmlSource')}
          </button>
          <button className="pv-btn" onClick={onReveal}>{revealLabel}</button>
        </div>
        <div className="pv-body">
          {/* 每次（重新）加载都补一条主题消息（onLoad）：srcDoc 只会在 code 变化时换，
              那时首帧已按 resolvedRef 烘过底色；这条让「首帧」与「主题热更新」共用同一口径。 */}
          {mode === 'preview' ? (
            suspended ? (
              /* 离屏占位：高度 = **卸载前实测高度**（getBoundingClientRect，见 host.height）。
                 用同一个 .pv-frame 尺寸盒（display:block;width:100%）而不是新盒子，版式、
                 外边距、圆角全部由既有的 .pv-body 承担 ⇒ 换内容不换几何，scrollTop 不动。
                 `data-frame-suspended` 是 e2e/verify_frame_cap.mjs 的判据，别改名字。 */
              <div
                className="pv-frame pv-suspended"
                data-frame-suspended="1"
                data-frame-height={Math.round(suspendedH)}
                style={{ height: suspendedH }}
                role="note"
              >
                <span className="pv-suspended-hint">{t('md.htmlSuspended')}</span>
              </div>
            ) : (
              <iframe
                ref={frameRef}
                className="pv-frame"
                sandbox="allow-scripts"
                srcDoc={live ? shellDoc : doc}
                onLoad={onFrameLoad}
                style={height != null ? { height } : undefined}
                title={t('md.htmlPreview')}
              />
            )
          ) : (
            <pre className="pv-code">{code}</pre>
          )}
        </div>
        {/* 运行时错误条（§5.5）：iframe 的 error/unhandledrejection 上报 → 宿主 UI。
            「让 AI 修复」是**宿主按钮的点击**（用户手势），iframe 自己不能触发发送。 */}
        {mode === 'preview' && errors.length > 0 && !live ? (
          <div className="hai-errbar" role="alert">
            <span className="hai-errbar-text">{t('md.htmlRuntimeError')}: {errors[0]}</span>
            {interactiveLive ? (
              <button className="pv-btn" onClick={onFixError}>{t('md.htmlFixWithAi')}</button>
            ) : null}
            <button className="pv-btn" onClick={() => setErrors([])} aria-label={t('md.htmlErrorDismiss')}>×</button>
          </div>
        ) : null}
      </div>
      {/* 手机（或任何没有草稿区的宿主）：widget 的「发送」在这里没有落点。
          以前是静默 no-op —— 读者点了按钮，什么都没发生，也不知道为什么（协议 §12
          的反面教材）。现在把话说在前面。 */}
      {!caps.supportsWidgetReply ? (
        <div className="w-error" role="note">
          {t('widget.needsDesktop')}
        </div>
      ) : null}
    </div>
  )
}

// 高亮结果缓存（模块级，跨组件实例存活）。
// 为什么必须放在模块级而不是组件里：流式中 CodeBlock 会被 react-markdown 反复重建
// （实测 133 次挂载/67 次卸载，见下面 CodeBlock 的注释）。缓存若跟着组件实例走，
// 每次重建都从「未高亮原文」重新等 shiki —— 那正是用户看到的抖动。
//
// key 带 lang 与主题命中码：shiki 产物里烘死了主题色（inline style="color:#..."），
// 换主题必须重算，否则深浅主题串色。行号与否也进 key（≥2 行才加 gutter，
// 同一份 code 在行数跨越阈值时产物不同）。
const HL_CACHE_MAX = 60
const hlCache = new Map<string, string>()
let lastRunAt = 0

function hlKey(code: string, lang: string, themeKey: string, lineNumbers: boolean): string {
  return `${lang}\u0000${themeKey}\u0000${lineNumbers ? 'L' : '-'}\u0000${code}`
}

function cacheGet(code: string, lang: string, themeKey: string, lineNumbers: boolean): string {
  return hlCache.get(hlKey(code, lang, themeKey, lineNumbers)) ?? ''
}

/* 流式里跟到底过的代码块（键 = 语言 + 正文前 48 字）。见 CodeBlock 里 followKey 的注释。 */
const followedBlocks = new Set<string>()

function cacheSet(code: string, lang: string, themeKey: string, lineNumbers: boolean, html: string): void {
  // 简单 LRU：超限时先淘汰最早写入的一批（Map 保插入序，re-insert 即刷新顺序）
  if (hlCache.size >= HL_CACHE_MAX) {
    const drop = Math.max(1, Math.floor(HL_CACHE_MAX / 4))
    let n = 0
    for (const k of hlCache.keys()) {
      hlCache.delete(k)
      if (++n >= drop) break
    }
  }
  hlCache.set(hlKey(code, lang, themeKey, lineNumbers), html)
}

// 代码块：语言标签 + 复制按钮 + shiki 高亮（异步加载，先出原文再替换为高亮）；
// 随主题切换重渲（深/亮用不同 shiki 主题，见 highlight.ts）。
//
// 流式去抖（2026-10-09，用户实测「带代码块的回答流式输出时页面抖动」）：
// 根治两个叠加的原因，缺一不可：
//   ① **组件被反复重建**：react-markdown 每次 text 变化都重建整棵组件树，而 pre 覆盖返回
//      `<>{children}</>`（Fragment 不构成复用边界）→ CodeBlock 实例随之重建，其 useMemo/
//      useState 全部从零开始。实测一个 200 行代码块在一次流式里被挂载 133 次、卸载 67 次。
//      修法：把高亮结果 **提升到模块级缓存**，按 code+lang+theme 命中。重建后首次渲染
//      即命中缓存 → 同步拿到已高亮 HTML，不再有「plain → shiki」的形态跳变。
//   ② **高亮风暴**：code 每 32ms 变一次（store 的 flushChunkBuf 合批节拍）→ 原实现在
//      effect 里直接 codeToHtml，200 行块单次 18-21ms，流式全程累计约占主线程 30%
//      （定量分析见 docs/NARRATIVE_STYLE_DESIGN_2026-09-18.md §6.2 P1）。
//      修法：150ms 稳定期去抖 + 250ms 最小高亮间隔。等待期间**不清空已有高亮**
//      （沿用上一个稳定态），因此不会闪回未高亮原文。
// 回归：e2e/verify_codeblock_stream_jitter.mjs（该目录不入库，本地/CI 手工跑）——
// 锁住「流式全程形态切换 ≤1 次」与「plain/shiki 版式高度逐像素一致」两条不变量。
// S2 导出给块树的 `Code` 原语复用（同一套 shiki/主题/缓存/流式去抖，**不新开高亮引擎**）。
export function CodeBlock({ lang, code, streaming }: { lang: string; code: string; streaming?: boolean }) {
  const t = useT()
  const resolved = useResolvedTheme()
  const ap = useAppearance()
  const codeTheme = resolved === 'paper' ? ap.codeThemeLight : ap.codeThemeDark
  // 行号：≥2 行的块才加 gutter（单行片段挂个「1」是噪音，参考稿是带行号的多行块）。
  const codeLines = code.split('\n')
  const lineNumbers = codeLines.length >= 2
  /* ## 流式期间只铺尾部窗口（用户 2026-11：「大量文本流式时卡顿/抖动」）
     实测（lab/probe-stream-long.mjs，真实 27k 语料）：`.cb-body` 有 max-height 480px，
     但浏览器仍要为**整段**算行框 —— 568 个 chunk 摊到 1,520 次 layout、2,500+ 次样式重算，
     单次最长卡顿 400ms~2s。块内既然跟到底部，用户看到的本来就只有最后那二十来行，
     所以流式期间只渲染尾部 WINDOW_LINES 行，落定后再整段渲染（一次）。
     ⚠️ 窗口化只发生在 streaming 且行数超过阈值时；历史块/落定块一律整段。 */
  const WIN_LINES = 240
  const windowed = Boolean(streaming) && codeLines.length > WIN_LINES
  const hiddenLines = windowed ? codeLines.length - WIN_LINES : 0
  const shownCode = windowed ? codeLines.slice(-WIN_LINES).join('\n') : code
  // 主题命中码：解析后的主题名 + 深浅。**必须包含具体主题名** —— 外观设置里可换
  // shiki 主题（见 highlight.ts 的 themeOverride），同名深浅但主题不同时要重算。
  const themeKey = `${resolved}:${codeTheme}`
  // 初值就读缓存：组件被重建时（流式中的常态）第一帧就是已高亮结果，不闪回原文
  const [html, setHtml] = useState(() => cacheGet(code, lang, themeKey, lineNumbers))
  const { state: copyState, copy } = useCopy(code)
  /* ## 流式时块内自己跟到底部（用户 2026-11：「超出展示框限制范围的内容没能自动下滑」）
     `.codeblock { max-height: 480px }` + `.cb-body { overflow: auto }` 意味着长围栏
     根本不撑高页面 —— 它是**块内**滚动。叙述区跟得再好，块里也永远停在第一屏，
     用户看到的是这段 system prompt 的开头，而新内容全在下面。
     判据与叙述区一致：用户上滑就不再拽回来（stickRef）。 */
  const bodyRef = useRef<HTMLElement | null>(null)
  const cbStickRef = useRef(true)
  // 程序性滚动的目标值：scroll 事件分不清「我滚的」和「用户滚的」，
  // 只知道我自己把 top 写成了多少（与叙述区 tick 的 expectedTop 同一套判据）。
  const cbExpectRef = useRef(-1)
  const cbNodeRef = useRef<HTMLElement | null>(null)
  const cbWasBottomRef = useRef(false)
  /* 这块是不是「流式时一路被跟到底」的那一块 —— 要跨组件实例记，因为流式里
     react-markdown 每个 chunk 都会重建 CodeBlock（见文件头注释），实例级的 ref 留不住。
     键取「语言 + 正文前 48 字」：正文在长，前缀不动，所以整段流式是同一个键。 */
  const followKey = `${lang}\u0000${code.slice(0, 48)}`
  useLayoutEffect(() => {
    const el = bodyRef.current
    if (!el) return
    /* 换节点（plain <pre> → shiki div）或是**换了实例**：新节点 scrollTop 从 0 起，
       且第一帧就派发一个 top=0 的 scroll 事件（会被当成「用户拉到顶」）。
       三种情形要接力到底：
         ① streaming 中且没被用户上翻 → 跟到底；
         ② 刚从 streaming 落定（settle）→ 保持刚才的位置，不要弹回第一行；
         ③ 其它（历史块第一次挂载）→ 停在开头，符合「代码块默认读第一行」。 */
    const wasFollowed = followedBlocks.has(followKey)
    if (streaming && cbStickRef.current) {
      el.scrollTop = el.scrollHeight
      cbExpectRef.current = el.scrollTop
      followedBlocks.add(followKey)
      if (followedBlocks.size > 200) followedBlocks.delete(followedBlocks.values().next().value as string)
    } else if (!streaming && wasFollowed) {
      // 落定这一帧：接着停在底部（此时节点可能刚换过）。
      // 标记**不能立刻删**：落定与 shiki 高亮落地是两次提交（判题实测：删早了会在
      // 第二次提交时把块弹回第一行，落后 11913px）。留 5s 覆盖这两次换节点再清。
      el.scrollTop = el.scrollHeight
      cbExpectRef.current = el.scrollTop
      const key = followKey
      setTimeout(() => followedBlocks.delete(key), 5000)
    }
    cbWasBottomRef.current = el.scrollHeight - el.scrollTop - el.clientHeight < 24
    // html 也要在依赖里：plain → shiki 换的是一个**新节点**（div 替掉 pre）。
  }, [code, streaming, html, followKey])
  const onBodyScroll = () => {
    const el = bodyRef.current
    if (!el) return
    if (Math.abs(el.scrollTop - cbExpectRef.current) <= 2) return // 我自己滚的，不算用户意图
    cbStickRef.current = el.scrollHeight - el.scrollTop - el.clientHeight < 24
    cbWasBottomRef.current = cbStickRef.current
  }

  useEffect(() => {
    let alive = true
    /* 窗口化期间不排高亮：整段 shiki 在 27k 字时单次 ≈400ms，而这段时间用户看到的是
       未高亮的尾部窗口 —— 高亮等落定后再一次性做。 */
    if (windowed) return () => { alive = false }
    // 缓存命中（重建 / 切主题又切回 / 同内容重复渲染）→ 同步用，不排高亮
    const hit = cacheGet(code, lang, themeKey, lineNumbers)
    if (hit) {
      setHtml(hit)
      return
    }
    const timers: number[] = []
    // 稳定期去抖：code 持续变化就不断重置计时；只有它安静 150ms 才认为「暂时定型」
    const run = () => {
      lastRunAt = Date.now()
      codeToHtml(code, lang, resolved, lineNumbers)
        .then((h) => { if (alive) { cacheSet(code, lang, themeKey, lineNumbers, h); setHtml(h) } })
        .catch(() => { /* shiki 不可用：保留当前内容（不白屏、不吞异常） */ })
    }
    timers.push(window.setTimeout(() => {
      // 最小间隔兜底：距上次高亮不足 250ms 时顺延，避免短时间连续重排
      const wait = Math.max(0, 250 - (Date.now() - lastRunAt))
      if (wait > 0) {
        timers.push(window.setTimeout(run, wait))
        return
      }
      run()
    }, 150))
    return () => {
      timers.forEach((id) => window.clearTimeout(id))
      alive = false
    }
  }, [code, lang, resolved, codeTheme, themeKey, lineNumbers])

  return (
    <div className="codeblock">
      <div className="cb-hd">
        <span className="cb-lang">{lang || 'text'}</span>
        <button className="cb-copy" onClick={copy} aria-label={t('md.copyAria')}>
          {copyLabel(t, copyState)}
        </button>
      </div>
      {windowed ? (
        <pre className="cb-body cb-plain cb-windowed" ref={(el) => { bodyRef.current = el }} onScroll={onBodyScroll}>
          <span className="cb-more mono">{t('md.streamWindow').replace('{n}', String(hiddenLines))}</span>
          <code>{shownCode}</code>
        </pre>
      ) : html ? (
        <div className="cb-body" ref={(el) => { bodyRef.current = el }} onScroll={onBodyScroll} dangerouslySetInnerHTML={{ __html: html }} />
      ) : (
        <pre className="cb-body cb-plain" ref={(el) => { bodyRef.current = el }} onScroll={onBodyScroll}>
          <code>{code}</code>
        </pre>
      )}
    </div>
  )
}
// 失败态要能**自证原因**：只写一句「无法显示」，用户和排查者都只能猜。实测踩过——应用没重启时
// 主进程里没有 fs:read-image，界面上与「文件不存在」长得一模一样（都要靠 hover 看 title 才知道）。
// 这里把主进程/transport 的报错压成一句人话。
function shortReason(error: string | undefined, t: (k: string) => string): string {
  const e = String(error ?? '')
  // Electron 侧「没有这条通道」的两种典型报错：主进程没注册 handler / preload 里没这个方法
  if (/No handler registered|is not a function|Cannot read propert/i.test(e)) return t('md.imgNoChannel')
  if (/工作区外/.test(e)) return t('md.imgOutside')
  if (/不存在/.test(e)) return t('md.imgMissing')
  if (/不是图片文件/.test(e)) return t('md.imgNotImage')
  if (/过大/.test(e)) return t('md.imgTooBig')
  if (/受保护/.test(e)) return t('md.imgProtected')
  return t('md.imgUnavailable')
}

// MarkdownImage：图片渲染（本地相对路径的解析见 lib/localAsset.ts）。
// 为什么单独成组件而不是写在 components.img 里：本地图要发 IPC 取 data URL（有状态、有缓存），
// 而 components 里的覆盖是**无状态**的普通函数——hooks 不能写在那里。
// S2 导出给块树的 `Image` 原语复用（同一套本地/远程判定与「读不到要说原因」的降级）。
export function MarkdownImage({ src, alt, baseDir, workspace, ...rest }: {
  src?: string
  alt?: string
  baseDir?: string
  workspace?: string
} & Record<string, unknown>) {
  const t = useT()
  const raw = String(src ?? '')
  const local = useLocalAsset(isLocalAssetSrc(raw) ? raw : undefined, baseDir, workspace)
  if (!isLocalAssetSrc(raw)) return <img src={raw} alt={alt} {...rest} /> // 远程 / 内联：原样
  const shown = alt || displayPath(local.abs, workspace) || raw
  if (local.url) return <img src={local.url} alt={alt} data-local-path={local.abs ?? ''} {...rest} />
  if (!local.abs) return <span className="md-img-missing" title={raw}>{shown}<span className="md-img-missing-hint">{t('md.imgUnresolved')}</span></span>
  if (!local.error) return <span className="md-img-pending" title={displayPath(local.abs, workspace)}>{alt || ''}</span>
  // 读不到（不存在 / 越界 / 非图片 / 过大）：把**路径与原因**摆出来。只显示一张破图，用户
  // 既不知道它是本地图、也不知道去哪找它——那等于把「预览不全」换成了「预览静默失败」。
  return (
    <span className="md-img-missing" title={`${local.abs}\n${local.error}`}>
      {shown}<span className="md-img-missing-hint">{shortReason(local.error, t)}</span>
    </span>
  )
}

// Markdown：assistant 文本渲染（GFM 表格/删除线/任务列表 + 代码高亮/复制 +
// mermaid 图表 + KaTeX 数学公式 $...$ / $$...$$ + 内联 HTML + 标题锚点 + alerts/emoji/frontmatter）。
// 流式中也实时渲染（未闭合围栏暂时按行内处理，闭合后升级为代码块）。
// memo（问题3）：流的合并渲染下，只有「正在增长的那一条」assistant 块 text 变化才重 parse。
// baseDir：引用本文的**文件所在目录**（「最终文件」预览传；对话区不传 → 本地图锚到工作区根）。
export interface MarkdownProps {
  text: string
  baseDir?: string
  streaming?: boolean
  /**
   * 把 `#mention=<id>` 站内链接换成自定义节点（Hub 的 @ 徽章）。
   * 不传 = 现状（普通锚点）；只有 Hub 群消息传，DM/文件预览完全不受影响。
   */
  renderMention?: (id: string, children: ReactNode) => ReactNode
  // ── 组件作用域（协议 §10）──────────────────────────────────────────────
  // 这三个必须是**原始值**：`Markdown` 是 memo 的，且一条长转录里每个正文块一个。
  // 传对象/内联回调 = 每次渲染都是新身份 → memo 全失效 → 整段转录跟着每个 stream
  // chunk 重解析（20-perf §3）。所以作用域拆成三个标量，缺省（都不传）= **只读**。
  //
  // 渲染作用域矩阵（协议 §10）：
  //   主会话助手段 → 三个都传，interactive=true（唯一可交互）；
  //   子 agent 转录 → interactive=false（AgentSessionView）；
  //   任务结果 / 文件预览 / Hub → 不传（只读，降级为代码块以外一律禁用）。
  /** 归属会话 id（回传时再校验一次「就是当前活跃会话」，见 store.stageWidgetAction）。 */
  widgetSessionId?: string
  /** 消息块 id：派生实例 id 的种子（`hai-ui` 没写 id 时）与待发送条的来源定位。 */
  widgetBlockId?: string
  /** 是否可交互。缺省/false = 只读（组件显示「只读」，动作不可发）。 */
  widgetInteractive?: boolean
}

/* 正文的**渲染体**：不含 .md 外层（分段渲染时多个片段共用一个 .md 包装，
   这样 DOM 结构与整段渲染完全一致）。memo 是分段的收益来源：已完成的片段
   text 不变 → 连渲染都不进，只有尾部还在长的那一块重新解析。 */
const MarkdownBody = memo(function MarkdownBody({
  text,
  baseDir,
  streaming,
  renderMention,
  widgetSessionId,
  widgetBlockId,
  widgetInteractive,
}: MarkdownProps) {
  const lang = useLang()
  const host = useHostPanelsActions()
  const hostRef = useRef(host)
  hostRef.current = host
  const resolved = useResolvedTheme()
  // 工作区是本地相对图的兜底锚点（对话区没有文件可锚）；它也是主进程侧的合法性判定依据。
  // 工作区根走 host seam（P8-01b）：markdown.tsx 是 Hub 消息渲染的一部分，
  // 直接读 useAppStore 会把整个桌面 store 拖进手机包。
  const workspace = useHostWorkspace()
  // text 每 chunk 都变，但 components 是 useMemo 的（依赖里故意不放 text，避免每次
  // chunk 重建整棵组件表）。围栏闭合判定要读**最新**原文 → 经 ref 读。
  const textRef = useRef(text)
  textRef.current = text
  const dark = resolved !== 'paper'
  // 相对图片/链接的锚点目录：优先「文件所在目录」（文件预览传 baseDir），对话区退回工作区根。
  // 注意别把它叫成 anchor —— a 覆盖里已有一个「页内锚点 href」的同名局部变量，遮蔽过一次
  //（表现为相对链接不被解析：传进去的 base 是 undefined）。
  const assetBase = baseDir ?? workspace
  // 插件文案随语言：用 useLang 的稳定值做依赖，而不是 useT() 每次新建的函数
  //（否则 remark 插件数组每次渲染都是新身份 → 每次渲染都全量重 parse）。
  const labels = useMemo(() => ({
    note: tStatic('md.alertNote'),
    tip: tStatic('md.alertTip'),
    important: tStatic('md.alertImportant'),
    warning: tStatic('md.alertWarning'),
    caution: tStatic('md.alertCaution'),
    frontmatter: tStatic('md.frontmatter'),
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }), [lang])
  // remarkMathGuard 需拿到原文切片（定界符内侧空白判定）→ 依赖 text
  const remarkPlugins = useMemo(
    () => [
      remarkGfm,
      remarkFrontmatter, // --- YAML --- → yaml 节点（否则会被当成分隔线 + setext 标题）
      [remarkFrontmatterCard, labels],
      remarkMath,
      [remarkMathGuard, text],
      [remarkGithubAlerts, labels],
      remarkGemoji, // :rocket: → 🚀
    ] as const,
    [text, labels],
  )
  // 顺序有意：raw HTML 先定型（<picture> 要按主题挑图 + 打标记），再补标题 id，最后 KaTeX
  //（KaTeX 会产出一棵自己的元素树，排在最后就不会被前面的遍历碰到）。
  const rehypePlugins = useMemo(
    () => [[rehypeRawHtml, { dark }], rehypeHeadingIds, rehypeTableNumbers, rehypeKatex] as const,
    [dark],
  )
  /* 解析走自建管线（见 lib/mdPipeline.ts）：非流式时 hast 树按「语言 + 主题 + 文本」缓存，
     切会话/刷新回来只重建元素、不重新解析；流式不缓存（文本每 chunk 都在变）。 */
  const tree = parseMarkdown(text, {
    key: streaming ? null : makeKey([lang, dark], text),
    remarkPlugins,
    rehypePlugins,
  })
  /* chip 去重（v2 §F3）：用户消息正文已经写明答案时，不再重复画一枚「已选择 · 答案」chip。
     只解码动作围栏（形状走 decodeWidgetAction 单一真相源），摘要取 data.label 等已带
     字段（回答值始终带 label，协议 §2），不需要订阅 WidgetStateContext —— 避免为了一个
     去重让整条转录的每个 MarkdownBody 都跟着「已回答」表变化重渲染。 */
  const suppressChipId = useMemo(() => {
    if (!text.includes('ui_id')) return ''
    const re = /```json\n([\s\S]*?)\n```/g
    let m: RegExpExecArray | null
    let id = ''
    while ((m = re.exec(text))) {
      const act = decodeWidgetAction(m[0])
      if (!act) continue
      const rest = text.replace(m[0], '').trim()
      const summary = widgetActionSummary(act, undefined, tStatic).trim()
      if (summary && rest === summary) id = act.uiId
    }
    return id
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [text, lang])
  /* 实例 id 的 seed **只有块 id**：派生收敛在 `lib/widgetSpec.deriveWidgetId`（按围栏内容寻址），
     这里不拼 seed、也不自己数序号 —— 序号是渲染期累加量，StrictMode 双调用 / 流式切分都会让它漂，
     而重放侧（`deriveWidgetState`）根本数不到同样的序号（2026-12 阻塞项 B-2）。 */
  /* 组件覆盖表**必须跨渲染保持身份**（20-perf §3 的 R1 一半，2026-12 实测确认）。
     每一项都是一个内联组件，React 按 type 身份决定「复用」还是「卸载重建」：每次渲染给一组
     新的箭头函数 = 每个代码块 / 图片 / 链接 / 表格的整棵子树都被重挂。实测后果两个：
       ① 切主题时预览 iframe 的**元素**被重建（不只是 srcDoc 变）→ 内部状态全丢
         （lab/probe-widget-theme.mjs 打印「切换后原元素存活 0/8」）；
       ② 流式中每个 chunk 重挂一次代码块 —— CodeBlock 注释里「133 次挂载 / 67 次卸载」
         说的就是这台机器。
     依赖只放**值**（字符串/布尔）：`components` 里用到的每个闭包变量都在下面列表里，
     漏一个的后果是「渲染出上一次的 streaming / 作用域」，比不 memo 更糟。 */
  const components = useMemo<Components>(() => ({
          code({ className, children, node }) {
            // 原始 HTML 的 <code>（sanitize 后打了标记）：不是 markdown 围栏，不套高亮/复制/行号
            // ——它通常嵌在原始 <pre> 里，那块 <pre> 才是版式主体（见下面的 pre 覆盖）。
            if (node?.properties?.dataHaiHtml) return <code className={className}>{children as ReactNode}</code>
            /* 语言标记允许连字符：`language-hai-ui` / `language-html-preview` 都是带连字符的。
               旧的 `\w+` 只吃到第一个 `-` 之前（`hai`），于是这两条分支**永远不命中**，
               围栏被当成普通代码块静静渲染 —— 表现就是「组件不出现」，且不报错。 */
            const match = /language-([\w-]+)/.exec(className || '')
            const raw = String(children ?? '')
            // 是否「围栏/缩进代码块」（块级）——必须在剥掉尾部换行前判断：
            // remark 给块级围栏的 value 恒以 \n 结尾（单行围栏 ``` \n ls -la \n ``` 也是），
            // 而行内 code 永不含换行（remark 把行内换行折叠成空格）。
            // 旧实现先 strip 再判 \n → 单行围栏被误判成行内代码（丢复制按钮/高亮/横滚容器）。
            const isBlock = raw.includes('\n')
            const code = raw.replace(/\n$/, '')
            // mermaid 图表：```mermaid 围栏 → 渲染为 SVG（而非高亮源码）
            if (match && match[1] === 'mermaid') return <MermaidBlock code={code} />
            // HTML：iframe 沙箱实时预览（渲染/源码可切换，见 HtmlPreviewBlock）
            if (match && (match[1] === 'html' || match[1] === 'html-preview')) {
              const pos = (node as { position?: { start?: { line?: number } } } | undefined)?.position?.start?.line ?? 0
              const fenceClosed = !streaming || isFenceClosedAt(textRef.current, pos)
              return (
                <HtmlPreviewBlock
                  code={code}
                  streaming={streaming}
                  fenceClosed={fenceClosed}
                  widgetBlockId={widgetBlockId}
                  widgetSessionId={widgetSessionId}
                  widgetInteractive={widgetInteractive}
                />
              )
            }
            // ── ```hai-ui：原生组件（协议 §4 载体 B）────────────────────────────
            // 三条出路，一条都不能吞内容：
            //   · 合法 → 原生组件（可交互与否由 widgetInteractive 决定）；
            //   · 流式中（半截 JSON）→ 骨架，**不解析**（与 HtmlPreviewBlock 同一条纪律）；
            //   · 非法/超限/未知 kind → 普通代码块 + 一行「组件格式有误」。
            if (match && match[1] === 'hai-ui') {
              /* 作用域缺失 = 不是对话正文（任务结果卡、文件预览、Hub 消息都不传
                 `widgetBlockId`）：**整块降级为代码块**（30-p0-spec §5、S-9）。
                 以前这几处会渲染出只读组件 —— 一个在文件预览里既点不动、也说不清
                 「谁在等答案」的卡片，比原文更难读。主会话/子智能体转录照旧渲染。 */
              if (!widgetBlockId) return <CodeBlock lang="hai-ui" code={code} streaming={streaming} />
              const parsed = parseHaiUiBlock(code)
              if (parsed.ok) {
                /* id 缺省时由 `(块 id, 围栏内容)` 派生 —— 纯函数、无随机，且**与重放侧同一个
                   函数同一个 seed**：刷新/重放/两个进程算出同一个 id（否则「已回答」态会漂，协议 §6）。 */
                const instanceId = parsed.id ?? deriveWidgetId(widgetBlockId ?? '', code)
                return (
                  <WidgetBlock
                    spec={parsed.value}
                    instanceId={instanceId}
                    sessionId={widgetSessionId}
                    blockId={widgetBlockId}
                    interactive={Boolean(widgetInteractive)}
                  />
                )
              }
              if (streaming) {
                return (
                  <div className="w-skeleton" aria-busy="true" aria-live="polite">
                    <span>{tStatic('widget.generating')}</span>
                    <span>{tStatic('widget.generatingHint')}</span>
                  </div>
                )
              }
              return (
                <>
                  <CodeBlock lang="hai-ui" code={code} streaming={streaming} />
                  {/* 不猜测、不纠正：原样给读者看，并说明它为什么不是一个组件（协议 §4）。 */}
                  <div className="w-error" role="note">
                    {tStatic('widget.badFormat')}
                    {' — '}
                    {parsed.message}
                  </div>
                </>
              )
            }
            // ── 动作消息的 JSON 附注 → 一枚 chip（协议 §7）────────────────────
            // 判定复用 W1 的 `decodeWidgetAction`（形状只有一个真相源）：能解析成
            // `{ui_id, action}` 才接管，否则照常显示代码块。
            if (match && match[1] === 'json' && code.includes('ui_id')) {
              const act = decodeWidgetAction('```json\n' + code + '\n```')
              if (act) {
                // 正文已经写明同一个答案 → 不画重复的 chip（v2 §F3 去重）。
                if (suppressChipId && act.uiId === suppressChipId) return null
                return <WidgetActionChip action={act} />
              }
            }
            if (match) return <CodeBlock lang={match[1]} code={code} streaming={streaming} />
            if (isBlock) return <CodeBlock lang="text" code={code} streaming={streaming} />
            return <code className={className}>{children as ReactNode}</code>
          },
          img: ({ node: _node, src, alt, ...props }) => (
            <MarkdownImage src={src} alt={alt} baseDir={assetBase} workspace={workspace} {...props} />
          ),
          // 链接：node 是 react-markdown 注入的 hast 节点（非 DOM 属性，透传会渲染
          // node="[object Object]"）→ 解构丢弃。
          // 外链（http/https）新窗口打开；站内锚点（#footnote 等）保持同页跳转——
          // target="_blank" 会把锚点也送到新窗口（Electron 下即"开裸窗口"）。
          a: ({ node: _node, href, children, ...props }) => {
            const h = String(href ?? '')
            // Hub @ 徽章：只认 Hub 自己生成的 `#mention=<id>`，且只在调用方传了
            // renderMention 时接管；其余场景保持下面的原逻辑（锚点/文件/外链）。
            if (renderMention) {
              const m = /^#mention=(.+)$/.exec(h)
              if (m) {
                let id = m[1]
                try {
                  id = decodeURIComponent(id)
                } catch {
                  // 保留原样：坏 href 交给调用方显示占位，不要整段渲染失败
                }
                return <>{renderMention(id, children)}</>
              }
            }
            const isExternal = /^https?:\/\//i.test(h)
            // 站内锚点：标题 id 带 user-content- 前缀（见 rehypeHeadingIds）→ href 同参才命中；
            // 已经带前缀的（GFM 脚注回链）原样保留。
            const anchor = h.startsWith('#') && h.length > 1
              ? '#' + (h.slice(1).startsWith('user-content-') ? h.slice(1) : 'user-content-' + h.slice(1))
              : undefined
            // 相对链接 = 工作区 / 同目录里的文件（README 的「文档」「示例」链接）：点开走既有的
            // 文件面板。此前这种链接会让渲染进程去导航一个不存在的 URL —— 被主进程的
            // will-navigate 拦掉，表现为「点了没反应」。
            const target = !isExternal && !anchor && !/^[a-z][a-z0-9+.-]*:/i.test(h)
              ? resolveLocalAssetPath(h, assetBase)
              : null
            const open = target
              ? {
                href: target,
                title: target,
                onClick: (e: React.MouseEvent) => {
                  e.preventDefault()
                  hostRef.current.openFile(target)
                },
              }
              : { href: anchor ?? href }
            return (
              <a
                {...props}
                {...open}
                {...(isExternal ? { target: '_blank', rel: 'noreferrer' } : {})}
              >
                {children}
              </a>
            )
          },
          // 围栏块外层 <pre>：CodeBlock 自带 <pre class="cb-body">，react-markdown 再套一层
          // 会得到 <pre><div class="codeblock">…（pre 的内容模型是 phrasing content，嵌 div
          // 非法；且整段选中/全选复制时会把头部「语言标签 + 复制」一起选进剪贴板）。
          // 这里解包：块级结构由 CodeBlock 自己负责。
          // 例外：**原始 HTML 的 <pre>**（ASCII 图、手工排版）要留住它自己那层预排版 ——
          // 解包会把它的换行与等宽字体一起丢掉（见 transformRaw 里的打标记）。
          pre: ({ children, node }) => (
            node?.properties?.dataHaiHtml ? <pre>{children}</pre> : <>{children}</>
          ),
          // 表格：包一层横向滚动容器。宽表（列多 / 单元格里是不可断的长 token，
          // min-content 宽度超过对话列宽）此前会撑破 .md 后被 .narrative
          // {overflow-x:hidden} 裁掉——既滑不动也看不全；现在溢出交给表格自身横滚
          // （与代码块 .cb-body / mermaid .mermaid-block 同策略），窄表仍占满列宽。
          // node 同上：解构丢弃。
          table: ({ children, node: _node, ...props }) => (
            <div className="md-table-wrap">
              <table {...props}>{children}</table>
            </div>
          ),
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }), [assetBase, workspace, renderMention, streaming, widgetBlockId, widgetSessionId, widgetInteractive, suppressChipId])
  return <>{hastToElements(tree, components)}</>
})

/* 流式切分（2026-11）：结构化长回答每个 chunk 都要重解析整段（8.2k 字时单次 24ms，
   占一次渲染的 93%，整段流式因此是 O(n²)）。把正文切成「已完成的整块」+「尾部还在
   长的一块」，已完成的块各自 memo，只有尾部重新解析。
   只在 streaming 且够长时走这条路；**落定后仍由原来的整段渲染**，所以最终 DOM
   与改动前逐字节相同（切分器保证拼回去逐字等于原文，见 lib/mdSplit-test.ts）。 */
export const Markdown = memo(function Markdown({
  text,
  baseDir,
  streaming,
  renderMention,
  widgetSessionId,
  widgetBlockId,
  widgetInteractive,
}: MarkdownProps) {
  const split = streaming ? splitStreamingMarkdown(text) : null
  // 作用域三个标量原样往下传（**不要**在这里拼对象：MarkdownBody 是 memo 的）。
  const scope = { widgetSessionId, widgetBlockId, widgetInteractive }
  if (!split) {
    return (
      <div className="md">
        <MarkdownBody text={text} baseDir={baseDir} streaming={streaming} renderMention={renderMention} {...scope} />
      </div>
    )
  }
  return (
    <div className="md">
      {split.head.map((t, i) => (
        <MarkdownBody key={i} text={t} baseDir={baseDir} renderMention={renderMention} {...scope} />
      ))}
      <MarkdownBody key={split.head.length} text={split.tail} baseDir={baseDir} streaming renderMention={renderMention} {...scope} />
    </div>
  )
})
