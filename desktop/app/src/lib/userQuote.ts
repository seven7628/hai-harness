// userQuote —— 「引用（quote）+ 评论（comment）」在输入框 → 发送 → 对话回显之间的**唯一**编解码口径。
//
// 为什么走消息正文而不是新增 core.Content 块类型：
//   消息正文是唯一同时满足三件事的载体 —— ① 模型读得到；② 事件日志 / checkpoint 原样持久化，
//   刷新、切会话、跨重启都能还原；③ 恢复路径（UserInputsConsumed 的 user_contents）不需要改
//   Go 侧公开契约。core.Content 只有 text/image，加新块类型要动 core / events / provider /
//   checkpoint 一整条链，而这条链的消费者远比这里多。
//
// 传输格式（稳定契约，改动等于改历史消息的读法）：
//
//   <quote source="对话选中">
//   引用内容……
//   </quote>
//   <comment>
//   我对这段引用的评论
//   </comment>
//
//   <用户自己打的字>
//
// · 多个引用按 chips 顺序排列，引用块之间单换行，最后一个引用块与正文之间空一行；
// · 没有评论时不写 comment 块（模型与回显都不该看到空标签）；
// · 引用正文/评论里若出现标签样式的文本（终端输出、代码里的 </quote> 之类），在 `<` 前加一个
//   反斜杠转义；解码只去掉这一个反斜杠 —— 不把代码里的 <div> 等实体化，模型看到的仍是原文。
//
// 纯函数、无 DOM/i18n 依赖：Node 单测见 scripts/test-user-quote.mjs；UI 侧由 Composer 组装、
// UserBlock 解析回显。

/** 一条引用（发送形态）。comment 为空 = 没有评论。 */
export interface MessageQuote {
  title: string
  text: string
  comment?: string
}

export interface ParsedMessage {
  quotes: MessageQuote[]
  /** 引用块之后的用户正文（没有引用时 = 原文）。 */
  rest: string
}

const OPEN_QUOTE = '<quote source="'

/** 引用来源标题进 HTML 属性：压缩空白、转义 & " < >（标题可能来自插件/产物名）。 */
function escapeAttr(raw: string): string {
  return String(raw ?? '')
    .replace(/\s+/g, ' ')
    .trim()
    .replace(/&/g, '&amp;')
    .replace(/"/g, '&quot;')
    .replace(/</g, '&lt;')
    .replace(/>/g, '&gt;')
}

function unescapeAttr(s: string): string {
  return s
    .replace(/&quot;/g, '"')
    .replace(/&lt;/g, '<')
    .replace(/&gt;/g, '>')
    .replace(/&amp;/g, '&')
}

/** 正文里的标签样式文本加一个反斜杠（只动 <quote/<comment 这四种）。 */
function escapeBody(s: string): string {
  return s.replace(/<(\/?)(quote|comment)\b/g, '\\<$1$2')
}

function unescapeBody(s: string): string {
  return s.replace(/\\<(\/?)(quote|comment)\b/g, '<$1$2')
}

function normalizeText(s: unknown): string {
  return String(s ?? '').replace(/\r\n?/g, '\n')
}

/** 引用（含评论）→ 消息正文前缀。正文为空的引用直接跳过（绝不发空标签）。 */
export function formatMessageQuotes(quotes: readonly MessageQuote[]): string {
  const blocks: string[] = []
  for (const q of quotes ?? []) {
    const text = normalizeText(q?.text).replace(/^\n+|\n+$/g, '')
    if (!text.trim()) continue
    const title = escapeAttr(q?.title ?? '')
    let block = `${OPEN_QUOTE}${title}">\n${escapeBody(text)}\n</quote>`
    const comment = normalizeText(q?.comment).trim()
    if (comment) block += `\n<comment>\n${escapeBody(comment)}\n</comment>`
    blocks.push(block)
  }
  return blocks.join('\n')
}

/**
 * 消息正文 → 引用列表 + 剩余正文。
 *
 * 只解析**开头连续的**引用块：用户自己打的字里哪怕出现 `<quote source="…">` 也绝不吞掉
 * （开头块不完整 / 属性含未转义引号 → 立刻停下，剩下整段当正文）。没有引用时原样返回。
 */
export function parseMessageQuotes(input: string): ParsedMessage {
  const text = String(input ?? '')
  const quotes: MessageQuote[] = []
  let i = 0
  while (text.startsWith(OPEN_QUOTE, i)) {
    const lineEnd = text.indexOf('\n', i)
    if (lineEnd < 0) break
    const head = text.slice(i, lineEnd)
    if (!head.endsWith('">')) break
    const attr = head.slice(OPEN_QUOTE.length, -2)
    // 编码器会把 " 转成 &quot;；裸引号说明不是我们写的，停止解析（避免把用户原文吞成引用）
    if (attr.includes('"')) break
    const bodyStart = lineEnd + 1
    const closeIdx = text.indexOf('\n</quote>', bodyStart)
    if (closeIdx < 0) break
    let j = closeIdx + '\n</quote>'.length
    const body = unescapeBody(text.slice(bodyStart, closeIdx))
    let comment: string | undefined
    if (text.startsWith('\n<comment>\n', j)) {
      const cStart = j + '\n<comment>\n'.length
      const cClose = text.indexOf('\n</comment>', cStart)
      if (cClose >= 0) {
        const c = unescapeBody(text.slice(cStart, cClose))
        if (c.trim()) comment = c
        j = cClose + '\n</comment>'.length
      }
    }
    quotes.push({ title: unescapeAttr(attr), text: body, ...(comment ? { comment } : {}) })
    i = j
    // 下一个引用块与上一个之间恰好一个换行（formatMessageQuotes 的 join）
    if (text.startsWith(`\n${OPEN_QUOTE}`, i)) {
      i += 1
      continue
    }
    break
  }
  if (!quotes.length) return { quotes: [], rest: text }
  // 引用块与正文之间的空行是格式分隔符，不属于用户正文
  let rest = text.slice(i)
  if (rest.startsWith('\n')) rest = rest.replace(/^\n{1,2}/, '')
  return { quotes, rest }
}

/** 发送时的完整正文 = 引用块（+评论）+ 用户自己的字。没有引用时只返回 trim 后的正文。 */
export function composeUserMessage(quotes: readonly MessageQuote[] | undefined, text: string): string {
  const body = String(text ?? '').trim()
  const q = formatMessageQuotes(quotes ?? [])
  if (!q) return body
  return body ? `${q}\n\n${body}` : q
}

/**
 * 给「整段消息」用的单行预览（暂存队列 / 压缩头等展示场景，不要拿去改写存储内容）。
 * 引用折成 `【引用·来源】评论/首行`，再跟用户正文。
 */
export function messagePreview(
  input: string,
  labels: { quote?: string; comment?: string } = {},
): string {
  const raw = String(input ?? '')
  const { quotes, rest } = parseMessageQuotes(raw)
  if (!quotes.length) return raw.trim()
  const quoteWord = labels.quote ?? '引用'
  const commentWord = labels.comment ?? '评论'
  const parts: string[] = []
  for (const q of quotes) {
    const title = q.title.trim() || quoteWord
    const body = q.comment
      ? `${commentWord}：${q.comment.replace(/\s+/g, ' ').trim()}`
      : (q.text.split('\n').find((l) => l.trim()) ?? '').trim()
    parts.push(`【${quoteWord}·${title}】${body}`)
  }
  const r = rest.trim()
  if (r) parts.push(r)
  return parts.join(' ')
}

/** 引用列表的稳定签名（历史导航的「用户是否改过」判据 / React key 用）。 */
export function quotesSignature(quotes: readonly MessageQuote[]): string {
  return JSON.stringify((quotes ?? []).map((q) => [q.title, q.text, q.comment ?? '']))
}
