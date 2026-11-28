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

console.log(`\n全部通过（${pass} 条断言）`)
