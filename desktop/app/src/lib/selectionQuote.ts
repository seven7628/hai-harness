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
