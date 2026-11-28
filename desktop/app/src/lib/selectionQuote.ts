// selectionQuote —— 会话页「选中文本 → 右键引用 / 复制」的**判定与规整**（纯函数）。
//
// 为什么单独成文件：这条交互有两个容易做错又很难在浏览器里复现的点 ——
//   ① 什么时候该接管右键：选中了文本、选区落在允许引用的容器里、且不在输入框里。
//      判据错了的两种表现都很烦人：接管了聊天输入框的右键（粘贴菜单没了）、
//      或者选中代码块右键却被系统菜单吃掉（用户以为没这个功能）。
//   ② 引用出去的那段文本长什么样：整段缩进/行尾空白/连续空行必须规整，
//      否则贴进 composer 的是一坨带缩进的代码（用户每次都要手动删）。
// 两条都是纯判定，放进 lib 才能在 Node 里钉住（用 `npm run test:selection-quote`）。

/** 引用的文本上限（字节，与 `composer.quote` 的 8 KiB 同口径）：超了不引用，不静默截断。 */
export const SELECTION_QUOTE_MAX_BYTES = 8 * 1024

/**
 * 规整选中文本：
 *  · 去掉每行行尾空白、行首多余缩进（整体左移最小缩进，保留相对结构 —— 代码块引用才有意义）；
 *  · 3 行以上连续空行压成 1 行（聊天里视觉噪音）；
 *  · 首尾空行去掉。空/纯空白 → 空串。
 */
export function normalizeSelection(raw: string): string {
  const text = String(raw ?? '').replace(/\r\n?/g, '\n')
  if (!text.trim()) return ''
  const lines = text.split('\n').map((l) => l.replace(/[ \t]+$/, ''))
  // 整体左移最小缩进（只算非空行）：选中一段带缩进的代码，引用后不该整段缩进。
  let indent = Number.POSITIVE_INFINITY
  for (const l of lines) {
    if (!l.trim()) continue
    const m = /^[ \t]*/.exec(l)
    indent = Math.min(indent, m ? m[0].length : 0)
  }
  const dedented = Number.isFinite(indent) && indent > 0 ? lines.map((l) => (l.trim() ? l.slice(indent) : l)) : lines
  const out: string[] = []
  let blanks = 0
  for (const l of dedented) {
    if (!l.trim()) {
      blanks++
      continue
    }
    if (out.length > 0) {
      // 段落之间最多一个空行（blanks>=1 就当一段分隔）。
      if (blanks > 0) out.push('')
    }
    blanks = 0
    out.push(l)
  }
  return out.join('\n')
}

/** UTF-8 字节数（与 `composer.quote` 的 8 KiB 判据同口径，不用 TextEncoder 也能在 Node 里算）。 */
export function utf8Bytes(s: string): number {
  let n = 0
  for (const ch of s) {
    const cp = ch.codePointAt(0) ?? 0
    n += cp <= 0x7f ? 1 : cp <= 0x7ff ? 2 : cp <= 0xffff ? 3 : 4
  }
  return n
}

/** 右键该不该由我们接管（而不是放给系统菜单）。 */
export function shouldOfferSelectionMenu(input: {
  /** window.getSelection().toString() 的原文 */
  selection: string
  /** 选区是否落在允许引用的容器里（会话正文，不是输入框/侧栏） */
  inScope: boolean
  /** 右键位置是不是可编辑区（input/textarea/contenteditable）—— 是就必须放行系统菜单 */
  editable: boolean
}): boolean {
  if (input.editable) return false
  if (!input.inScope) return false
  return normalizeSelection(input.selection) !== ''
}

/** 结果：可以引用就给出规整后的文本，否则说明为什么不行（调用方据此决定提示/禁用）。 */
export type SelectionQuotePlan =
  | { ok: true; text: string }
  | { ok: false; reason: 'empty' | 'too_large' }

export function planSelectionQuote(raw: string): SelectionQuotePlan {
  const text = normalizeSelection(raw)
  if (!text) return { ok: false, reason: 'empty' }
  if (utf8Bytes(text) > SELECTION_QUOTE_MAX_BYTES) return { ok: false, reason: 'too_large' }
  return { ok: true, text }
}
// —— DOM → Markdown（复制时保留格式）——
//
// 为什么需要：会话正文是 Markdown 流式输出，渲染成 DOM 之后 `getSelection().toString()`
// 只剩**扁平文字** —— 复制出去加粗没了、列表变成一行、代码块丢了围栏。用户要的是
// 「复制出来还是那份 Markdown」。这里按 DOM 反推回 Markdown：结构从标签来、正文从
// 文本节点来，代码块里的内容**逐字保留**（不重新排版、不转义）。
//
// 为了能在 Node 里钉住判据，节点用**鸭子类型**（nodeType/tagName/childNodes/getAttribute），
// 真实 DOM 与测试里的假节点走同一条实现。

/** 只依赖 DOM 的最小形状（真实 Node 天然满足；单测可以手搓）。 */
export interface MdNodeLike {
  nodeType: number
  tagName?: string
  textContent?: string | null
  childNodes?: ArrayLike<MdNodeLike>
  getAttribute?: (name: string) => string | null
  className?: string
}

const ELEMENT_NODE = 1
const TEXT_NODE = 3

/** 行内元素的 Markdown 包装：`**加粗**`、`*斜体*`、`` `代码` ``、`[文字](链接)`。 */
function wrapInline(md: string, before: string, after = before): string {
  const body = md.trim()
  if (!body) return ''
  return `${before}${body}${after}`
}

/** 多行内容每行加前缀（引用块用）。 */
function prefixLines(md: string, prefix: string): string {
  return md
    .split('\n')
    .map((l) => (l.trim() ? prefix + l : prefix.trimEnd()))
    .join('\n')
}

function walkChildren(node: MdNodeLike, ctx: MdCtx): string {
  const kids = node.childNodes ? Array.from(node.childNodes) : []
  return kids.map((k) => nodeToMarkdown(k, ctx)).join('')
}

interface MdCtx {
  /** 列表深度（缩进层级，从 1 开始） */
  listDepth: number
  /** 当前所处的列表是否有序（li 的前缀用） */
  ordered: boolean
  /** 在 <pre> 里：内容逐字保留，不再解释行内标记 */
  pre: boolean
}

const ROOT_CTX: MdCtx = { listDepth: 0, ordered: false, pre: false }

/** 一个节点 → Markdown 片段。块级元素自带前后空行，调用方最后统一规整。 */
export function nodeToMarkdown(node: MdNodeLike, ctx: MdCtx = ROOT_CTX): string {
  if (!node) return ''
  if (node.nodeType === TEXT_NODE) {
    const text = node.textContent ?? ''
    if (ctx.pre) return text
    // 行内文本里的连续空白压成一个（HTML 语义），换行交给块级结构决定。
    return text.replace(/\s+/g, ' ')
  }
  if (node.nodeType !== ELEMENT_NODE) return ''
  const tag = (node.tagName ?? '').toLowerCase()
  const attr = (name: string): string => node.getAttribute?.(name) ?? ''

  if (tag === 'pre') {
    // 代码块：内容逐字（含缩进/换行），语言名从 <code class="language-xxx"> 取。
    const code = node.childNodes ? Array.from(node.childNodes).find((c) => (c.tagName ?? '').toLowerCase() === 'code') : undefined
    const cls = `${code?.className ?? ''} ${attr('class')}`
    const lang = /language-([\w+-]+)/.exec(cls)?.[1] ?? ''
    const body = (code?.textContent ?? node.textContent ?? '').replace(/\n+$/, '')
    return `\n\n\`\`\`${lang}\n${body}\n\`\`\`\n\n`
  }
  if (tag === 'code') {
    const body = node.textContent ?? ''
    if (!body) return ''
    // 内容里有反引号就加长围栏（CommonMark 的写法），否则会被当成代码结束。
    const fence = body.includes('`') ? '``' : '`'
    return `${fence}${body}${fence}`
  }
  if (tag === 'br') return '\n'
  if (tag === 'hr') return '\n\n---\n\n'
  if (tag === 'strong' || tag === 'b') return wrapInline(walkChildren(node, ctx), '**')
  if (tag === 'em' || tag === 'i') return wrapInline(walkChildren(node, ctx), '*')
  if (tag === 'del' || tag === 's' || tag === 'strike') return wrapInline(walkChildren(node, ctx), '~~')
  if (tag === 'a') {
    const text = walkChildren(node, ctx).trim()
    const href = attr('href')
    if (!href || href.startsWith('#')) return text
    return `[${text || href}](${href})`
  }
  if (tag === 'img') {
    const alt = attr('alt')
    const src = attr('src')
    // data: URL 是一坨几千字符的 base64，贴进别处毫无意义 —— 只留说明文字。
    if (!src || src.startsWith('data:')) return alt ? `![${alt}]()` : ''
    return `![${alt}](${src})`
  }
  if (/^h[1-6]$/.test(tag)) {
    const level = Number(tag.slice(1))
    return `\n\n${'#'.repeat(level)} ${walkChildren(node, ctx).trim()}\n\n`
  }
  if (tag === 'blockquote') {
    const inner = walkChildren(node, ctx).trim()
    return inner ? `\n\n${prefixLines(inner, '> ')}\n\n` : ''
  }
  if (tag === 'ul' || tag === 'ol') {
    const depth = ctx.listDepth + 1
    const items = (node.childNodes ? Array.from(node.childNodes) : [])
      .filter((c) => (c.tagName ?? '').toLowerCase() === 'li')
    const ordered = tag === 'ol'
    const lines = items.map((li, i) => {
      // 一个 li 里可能既有正文又有**子列表**：子列表是语法（缩进），不能被压成一行。
      const kids = Array.from(li.childNodes ?? [])
      const isList = (c: MdNodeLike): boolean => /^(ul|ol)$/i.test(c.tagName ?? '')
      const body = kids
        .filter((c) => !isList(c))
        .map((c) => nodeToMarkdown(c, { listDepth: depth, ordered, pre: false }))
        .join('')
        .trim()
        .replace(/\n+/g, ' ')
      const nested = kids
        .filter(isList)
        // 只去首尾空行：**不能 trim 行首空格** —— 子列表的缩进就是它的语法。
        .map((c) => nodeToMarkdown(c, { listDepth: depth, ordered, pre: false }).replace(/^\n+/, '').replace(/\s+$/, ''))
        .filter(Boolean)
        .join('\n')
      const marker = ordered ? `${i + 1}. ` : '- '
      const indent = '  '.repeat(depth - 1)
      const head = `${indent}${marker}${body}`
      return nested ? `${head}\n${nested}` : head
    })
    return `\n\n${lines.join('\n')}\n\n`
  }
  if (tag === 'table') {
    const rows = Array.from(node.childNodes ?? []).filter((r) => /^(thead|tbody)$/i.test(r.tagName ?? '') || /^tr$/i.test(r.tagName ?? ''))
    const trs: MdNodeLike[] = []
    for (const r of rows) {
      if (/^tr$/i.test(r.tagName ?? '')) trs.push(r)
      else for (const tr of Array.from(r.childNodes ?? [])) if (/^tr$/i.test(tr.tagName ?? '')) trs.push(tr)
    }
    const cellText = (tr: MdNodeLike): string[] =>
      (Array.from(tr.childNodes ?? []).filter((c) => /^(td|th)$/i.test(c.tagName ?? '')))
        .map((c) => walkChildren(c, ctx).trim().replace(/\|/g, '\\|'))
    const body = trs.map(cellText).filter((cells) => cells.length > 0)
    if (body.length === 0) return ''
    const width = Math.max(...body.map((r) => r.length))
    const line = (cells: string[]): string => `| ${Array.from({ length: width }, (_, i) => cells[i] ?? '').join(' | ')} |`
    const out = [line(body[0]), `| ${Array.from({ length: width }, () => '---').join(' | ')} |`, ...body.slice(1).map(line)]
    return `\n\n${out.join('\n')}\n\n`
  }
  if (tag === 'p' || tag === 'div' || tag === 'section' || tag === 'article' || tag === 'li') {
    const inner = walkChildren(node, ctx).trim()
    if (tag === 'li') {
      // 兜底：没有 ul/ol 包裹的 li（极少见），按无序项目处理。
      return inner ? `\n${'- '.padEnd(2)}${inner}\n` : ''
    }
    return inner ? `\n\n${inner}\n\n` : ''
  }
  // 其它标签（span/font/mark/sup…）：只保留内容。
  return walkChildren(node, ctx)
}

/**
 * 从一个 DOM 片段（Range.cloneContents()）得到 Markdown。
 *
 * 与 `normalizeSelection` 的分工：这里**不做**整体左移缩进 —— 列表/引用的缩进是语法，
 * 移掉就不是同一份 Markdown 了。只去行尾空白、把 3 行以上空行压成 1 行、去掉首尾空行。
 */
export function markdownFromFragment(fragment: MdNodeLike | null | undefined): string {
  if (!fragment) return ''
  const raw = walkChildren(fragment, ROOT_CTX)
  const lines = raw.replace(/\r\n?/g, '\n').split('\n').map((l) => l.replace(/[ \t]+$/, ''))
  const out: string[] = []
  let blanks = 0
  for (const l of lines) {
    if (!l.trim()) {
      blanks++
      continue
    }
    if (out.length > 0 && blanks > 0) out.push('')
    blanks = 0
    out.push(l)
  }
  return out.join('\n')
}
