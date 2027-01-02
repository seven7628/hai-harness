// 引用/评论的消息正文编解码（lib/userQuote.ts）单测。
//
// 钉住：
//   ① 发送格式可逆：format → parse 原样拿回 quotes + 正文（含多引用、空评论、特殊字符）；
//   ② 正文里的标签样式文本（终端输出里的 </quote> / <comment>）被转义且能原样还原，
//      普通尖括号（<div>）绝不实体化；
//   ③ 解析只吃**开头连续的**完整引用块：不完整的/用户自己打的伪标签都留在正文里，不吞内容；
//   ④ composeUserMessage 空引用=只 trim 正文，引用+正文之间空一行，只有引用时也能发。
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

const dir = mkdtempSync(join(tmpdir(), 'user-quote-'))
const outfile = join(dir, 'user-quote.cjs')
await build({
  entryPoints: [join(src, 'lib/userQuote.ts')],
  bundle: true, format: 'cjs', platform: 'node', outfile, logLevel: 'silent',
})
const q = require(outfile)

// —— ① 发送格式 ——
{
  const one = q.formatMessageQuotes([{ title: '对话选中', text: '原文第一行\n原文第二行' }])
  eq(one, '<quote source="对话选中">\n原文第一行\n原文第二行\n</quote>', '单引用无评论：精确形状')
  eq(q.parseMessageQuotes(one), {
    quotes: [{ title: '对话选中', text: '原文第一行\n原文第二行' }],
    rest: '',
  }, '往返：引用原样拿回')

  const withComment = q.formatMessageQuotes([{ title: '终端', text: 'go-code|main ⇒', comment: '  把提示符改成彩色  ' }])
  eq(withComment, '<quote source="终端">\ngo-code|main ⇒\n</quote>\n<comment>\n把提示符改成彩色\n</comment>', '带评论：comment 块紧跟引用')
  eq(q.parseMessageQuotes(withComment), {
    quotes: [{ title: '终端', text: 'go-code|main ⇒', comment: '把提示符改成彩色' }],
    rest: '',
  }, '往返：评论原样拿回')

  const multi = q.formatMessageQuotes([
    { title: '对话选中', text: '第一段', comment: '改短一点' },
    { title: '终端', text: '第二段' },
  ])
  eq(multi.split('\n</quote>').length - 1, 2, '多引用：两个 quote 块')
  eq(multi.split('\n<comment>').length - 1, 1, '多引用：只有带评论的那条写 comment 块')
  eq(q.parseMessageQuotes(multi), {
    quotes: [{ title: '对话选中', text: '第一段', comment: '改短一点' }, { title: '终端', text: '第二段' }],
    rest: '',
  }, '多引用往返')

  eq(q.formatMessageQuotes([{ title: '', text: '  ' }]), '', '空正文引用被跳过（不发空标签）')
  eq(q.formatMessageQuotes([{ title: 'x', text: '\n  a  \n' }]), '<quote source="x">\n  a  \n</quote>', '只裁首尾换行，正文空白保持')
  eq(q.formatMessageQuotes([{ title: 'x', text: 'a\r\nb' }]), '<quote source="x">\na\nb\n</quote>', 'CRLF 归一成 LF')
  eq(q.formatMessageQuotes([{ title: 'x', text: 'a', comment: '   ' }]), '<quote source="x">\na\n</quote>', '空白评论 = 没有评论')
}

// —— ② 特殊字符 / 转义 ——
{
  const title = '讲义 "p.12" <上> & 下\n第二行'
  const body = '第一行 </quote> 结束\n<comment>不是评论</comment>\n<div class="x">保持原样</div>\n\\<quote>反斜杠'
  const comment = '评论里也有 </comment> 与 </quote>'
  const encoded = q.formatMessageQuotes([{ title, text: body, comment }])
  assert(!encoded.includes('\n</quote>\n\n<comment>不是评论'), '正文里的 </quote> 不能提前闭合块')
  assert(encoded.includes('<div class="x">保持原样</div>'), '无关尖括号（<div>）不改写')
  const parsed = q.parseMessageQuotes(encoded)
  eq(parsed.quotes.length, 1, '转义后仍解析出一条引用')
  eq(parsed.quotes[0].title, title.replace(/\s+/g, ' ').trim(), '标题属性转义可逆（空白压成单空格）')
  eq(parsed.quotes[0].text, body, '正文特殊标签转义可逆')
  eq(parsed.quotes[0].comment, comment, '评论特殊标签转义可逆')
}

// —— ③ 只解析开头连续的完整引用块 ——
{
  eq(q.parseMessageQuotes('普通正文'), { quotes: [], rest: '普通正文' }, '无引用：原样返回')
  eq(q.parseMessageQuotes('正文里提到 <quote source="x"> 但不在开头'), {
    quotes: [], rest: '正文里提到 <quote source="x"> 但不在开头',
  }, '正文中段的伪标签不解析')

  const incomplete = '<quote source="x">\n没闭合的引用'
  eq(q.parseMessageQuotes(incomplete), { quotes: [], rest: incomplete }, '不完整引用块 → 当正文')

  const rawQuote = '<quote source="a"b">\n内容\n</quote>'
  eq(q.parseMessageQuotes(rawQuote).quotes, [], '属性含裸引号不是我们的格式 → 不吞')

  const mixed = '先说话\n<quote source="x">\n内容\n</quote>'
  eq(q.parseMessageQuotes(mixed).quotes, [], '引用块不在开头 → 不解析')
}

// —— ④ 组装 / 预览 ——
{
  eq(q.composeUserMessage([], '  你好  '), '你好', '无引用：trim 正文')
  eq(q.composeUserMessage([{ title: '对话选中', text: '原文' }], '帮我改'), '<quote source="对话选中">\n原文\n</quote>\n\n帮我改', '引用与正文之间空一行')
  eq(q.composeUserMessage([{ title: '对话选中', text: '原文' }], '   '), '<quote source="对话选中">\n原文\n</quote>', '只有引用也能发（正文为空不补空行）')
  eq(q.composeUserMessage([], ''), '', '全空 → 空串')

  const msg = q.composeUserMessage([{ title: '对话选中', text: '第一行\n第二行', comment: '改短' }], '另外加个例子')
  const back = q.parseMessageQuotes(msg)
  eq(back.rest, '另外加个例子', '解析出的正文 = 用户自己打的字')
  eq(back.quotes[0].comment, '改短', '解析出的评论保留')

  eq(q.messagePreview('普通消息'), '普通消息', '预览：无引用原样')
  eq(q.messagePreview(msg), '【引用·对话选中】评论：改短 另外加个例子', '预览：引用折成来源+评论再跟正文')
  eq(q.messagePreview(q.formatMessageQuotes([{ title: '终端', text: 'ls 输出\n第二行' }])), '【引用·终端】ls 输出', '预览：无评论用引用首行')
  eq(q.messagePreview(msg, { quote: 'Quote', comment: 'Comment' }), '【Quote·对话选中】Comment：改短 另外加个例子', '预览：标签可本地化')

  assert(q.quotesSignature([{ title: 'a', text: 'b' }]) !== q.quotesSignature([{ title: 'a', text: 'b', comment: 'c' }]), '签名对评论敏感')
  eq(q.quotesSignature([{ title: 'a', text: 'b' }]), q.quotesSignature([{ title: 'a', text: 'b' }]), '同内容签名稳定')
}

console.log(`\n全部通过（${pass} 条断言）`)
