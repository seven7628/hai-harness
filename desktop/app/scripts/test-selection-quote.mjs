// 会话页「选中文本 → 右键引用/复制」的判定与规整（lib/selectionQuote.ts）。
//
// 钉住两条：① 右键什么时候归我们（选中了文本 + 在会话正文里 + 不在输入框里）；
// ② 引用出去的文本长什么样（去行尾空白、整体左移缩进、空行压成一段、超 8 KiB 拒绝）。
import { mkdtempSync } from 'node:fs'
import { tmpdir } from 'node:os'
import { join } from 'node:path'
import { createRequire } from 'node:module'
import { fileURLToPath } from 'node:url'
import { build } from 'esbuild'

const __dirname = fileURLToPath(new URL('.', import.meta.url))
const require = createRequire(import.meta.url)
const src = join(__dirname, '..', 'src')

let pass = 0
const ok = (m) => { pass++; console.log(`  ✅ ${m}`) }
const assert = (cond, m) => { if (!cond) throw new Error(`断言失败: ${m}`); ok(m) }
const eq = (a, b, m) => assert(JSON.stringify(a) === JSON.stringify(b), `${m}（实际 ${JSON.stringify(a)}）`)

const dir = mkdtempSync(join(tmpdir(), 'selquote-'))
const outfile = join(dir, 'selection-quote.cjs')
await build({
  entryPoints: [join(src, 'lib/selectionQuote.ts')],
  bundle: true, format: 'cjs', platform: 'node', outfile, logLevel: 'silent',
})
const q = require(outfile)

// —— ① 规整 ——
eq(q.normalizeSelection(''), '', '空串 → 空串')
eq(q.normalizeSelection('  \n\t \n'), '', '纯空白 → 空串')
eq(q.normalizeSelection('  第一行  \n第二行\t\n'), '  第一行\n第二行', '去行尾空白（缩进按最小行决定，这里第二行是顶格的）')
eq(q.normalizeSelection('    const a = 1\n    const b = 2\n'), 'const a = 1\nconst b = 2', '整体左移最小缩进（引用代码不整段缩进）')
eq(q.normalizeSelection('      a\n    b\n'), '  a\nb', '只移最小缩进，相对结构保留')
eq(q.normalizeSelection('a\n\n\n\n\nb'), 'a\n\nb', '连续空行压成一段')
eq(q.normalizeSelection('\n\na\n\n'), 'a', '首尾空行去掉')
eq(q.normalizeSelection('a\r\nb'), 'a\nb', 'CRLF 归一成 LF')

// —— ② 字节上限 ——
eq(q.utf8Bytes('abc'), 3, 'ASCII 3 字节')
eq(q.utf8Bytes('中'), 3, '汉字 3 字节')
eq(q.SELECTION_QUOTE_MAX_BYTES, 8 * 1024, '上限与 composer.quote 同口径（8 KiB）')
eq(q.planSelectionQuote(''), { ok: false, reason: 'empty' }, '空文本不引用')
eq(q.planSelectionQuote('  '), { ok: false, reason: 'empty' }, '空白不引用')
{
  const huge = 'a'.repeat(8 * 1024 + 1)
  eq(q.planSelectionQuote(huge), { ok: false, reason: 'too_large' }, '超 8 KiB 拒绝（不静默截断）')
  const exact = 'a'.repeat(8 * 1024)
  eq(q.planSelectionQuote(exact).ok, true, '正好 8 KiB 可以引用')
}
eq(q.planSelectionQuote('  你好\n'), { ok: true, text: '你好' }, '引用前先规整')

// —— ③ 右键接管判据 ——
eq(q.shouldOfferSelectionMenu({ selection: '你好', inScope: true, editable: false }), true, '正文里选中文本 → 接管')
eq(q.shouldOfferSelectionMenu({ selection: '   ', inScope: true, editable: false }), false, '没选中 → 不接管（放行系统菜单）')
eq(q.shouldOfferSelectionMenu({ selection: '你好', inScope: false, editable: false }), false, '不在会话正文（侧栏/工具栏）→ 不接管')
eq(q.shouldOfferSelectionMenu({ selection: '你好', inScope: true, editable: true }), false, '输入框里 → 不接管（粘贴菜单不能没）')
eq(q.shouldOfferSelectionMenu({ selection: '', inScope: false, editable: true }), false, '三样都不满足 → 不接管')


// —— ④ DOM → Markdown（复制保留格式）——
// 鸭子类型的假节点：与真实 DOM 走同一条实现（见 lib/selectionQuote.ts 的注释）。
const txt = (text) => ({ nodeType: 3, textContent: text })
const el = (tagName, childNodes = [], attrs = {}, className = '') => {
  const textContent = childNodes.map((c) => c.textContent ?? '').join('')
  return { nodeType: 1, tagName, childNodes, className, textContent, getAttribute: (n) => (n in attrs ? attrs[n] : null) }
}
const frag = (...kids) => ({ nodeType: 9, childNodes: kids })

eq(q.markdownFromFragment(frag(el('p', [txt('a '), el('strong', [txt('b')]), txt(' c')]))), 'a **b** c', '加粗 → **…**')
eq(q.markdownFromFragment(frag(el('p', [el('em', [txt('斜')]), txt(' / '), el('del', [txt('删')])]))), '*斜* / ~~删~~', '斜体/删除线')
eq(q.markdownFromFragment(frag(el('h3', [txt('标题')]))), '### 标题', '标题 → ###')
eq(q.markdownFromFragment(frag(el('p', [txt('看 '), el('code', [txt('a.ts')]), txt(' 这里')]))), '看 `a.ts` 这里', '行内代码 → `…`')
eq(q.markdownFromFragment(frag(el('p', [el('code', [txt('a`b')])]))), '``a`b``', '内容含反引号 → 加长围栏')
eq(q.markdownFromFragment(frag(el('ul', [el('li', [txt('甲')]), el('li', [txt('乙')])]))), '- 甲\n- 乙', '无序列表 → -')
eq(q.markdownFromFragment(frag(el('ol', [el('li', [txt('一')]), el('li', [txt('二')])]))), '1. 一\n2. 二', '有序列表 → 1.')
eq(q.markdownFromFragment(frag(el('ul', [el('li', [txt('甲'), el('ul', [el('li', [txt('子')])])])]))), '- 甲\n  - 子', '嵌套列表按层级缩进（缩进是语法，不能左移）')
eq(q.markdownFromFragment(frag(el('p', [el('a', [txt('文档')], { href: 'https://x.dev' })]))), '[文档](https://x.dev)', '链接 → [文字](url)')
eq(q.markdownFromFragment(frag(el('p', [el('a', [txt('锚点')], { href: '#s' })]))), '锚点', '页内锚点只保留文字')
eq(q.markdownFromFragment(frag(el('p', [el('img', [], { alt: '架构图', src: 'data:image/png;base64,AAA' })]))), '![架构图]()', 'data: 图片只留说明（base64 贴进别处没意义）')
eq(q.markdownFromFragment(frag(el('blockquote', [el('p', [txt('引用')])]))), '> 引用', '引用块 → >')
{
  const code = el('code', [txt('const a = 1\n  const b = 2')], {}, 'language-ts')
  const out = q.markdownFromFragment(frag(el('pre', [code])))
  eq(out, '```ts\nconst a = 1\n  const b = 2\n```', '代码块 → 围栏 + 语言 + **逐字**保留缩进')
}
{
  const tr = (cells) => el('tr', cells.map((c) => el('td', [txt(c)])))
  const table = el('table', [el('thead', [tr(['列A', '列B'])]), el('tbody', [tr(['1', '2'])])])
  eq(q.markdownFromFragment(frag(table)), '| 列A | 列B |\n| --- | --- |\n| 1 | 2 |', '表格 → GFM 管道表')
}
eq(q.markdownFromFragment(frag(el('p', [txt('第一行'), el('br'), txt('第二行')]))), '第一行\n第二行', '<br> → 换行')
eq(q.markdownFromFragment(frag(el('p', [txt('a')]), el('p', [txt('b')]))), 'a\n\nb', '段落之间一个空行')
eq(q.markdownFromFragment(frag(el('p', [txt('a  \n\n\n\n b')]))), 'a b', '文本节点里的换行按 HTML 语义压成空格（块级结构才产生换行）')
eq(q.markdownFromFragment(frag(el('p', [txt('a   ')]), el('p', [txt('b')]))), 'a\n\nb', '行尾空白去掉、段落之间恰好一个空行')
eq(q.markdownFromFragment(null), '', '空片段 → 空串')

console.log(`\n全部通过（${pass} 条断言）`)
