// 内置预览渲染器的**接线**冒烟测试（R08a 三个 + R08b 四个 + R08c 一个 + 2026-11 补 html）
//
// 为什么单测注册表之后还要这一份：注册表测试用的是假渲染器，证明不了「真渲染器被注册了」
// 与「load() 真的解出一个组件」。后者正是 04-review F45/F48 那一类静默失败 ——
// default 导出写错时 Host 会渲染空白，任何像素断言都不会红。故这里当场把组件解出来。
//
// 后缀是 .ts 不是 .tsx（同 builtin/index-test.ts）：esbuild 按扩展名选 loader，这里不写 JSX。
import test from 'node:test'
import assert from 'node:assert/strict'
import './renderers'
import { fileRefOf, listRenderers, pickRenderer } from './registry'

test('renderers/index 的副作用注册了 9 个渲染器（id 即 data-renderer）', () => {
  assert.deepEqual(listRenderers().map((r) => r.id), ['csv', 'image', 'text', 'pdf', 'docx', 'pptx', 'xlsx', 'media', 'html'])
})

test('weight 口径：专用格式(100) > media(90) > image(80) > html(70) > csv(60) > text(10)，与 types.PreviewRenderer 注释一致', () => {
  const w: Record<string, number> = Object.fromEntries(listRenderers().map((r) => [r.id, r.weight]))
  assert.ok(w.pdf > w.media && w.media > w.image && w.image > w.html && w.html > w.csv && w.csv > w.text, '顺序变了就等于换了赢家，必须显式钉住')
  for (const id of ['pdf', 'docx', 'pptx', 'xlsx', 'html']) {
    assert.ok(w[id] > w.text, `${id} 必须压过文本兜底（否则会被渲染成空代码面）`)
  }
  // 字面量断言放最后：@types/node 的 deepStrictEqual 是 `asserts actual is T`，写在前面会把
  // w 的类型收窄成那个字面量对象，后面的 w[id] 就索引不动了（TS7053）。
  assert.deepEqual(w, { csv: 60, image: 80, text: 10, pdf: 100, docx: 100, pptx: 100, xlsx: 100, media: 90, html: 70 })
})

test('requires：pdf→embed，docx/pptx/xlsx→files，media→media（挂载前拦截，写明缺什么）', () => {
  const req = Object.fromEntries(listRenderers().map((r) => [r.id, r.requires]))
  assert.deepEqual(req.pdf, ['embed'])
  assert.deepEqual(req.docx, ['files'], 'docx 走渲染进程内 docx-preview，需要字节通道')
  assert.deepEqual(req.pptx, ['files'], 'pptx 走渲染进程内 pptxviewjs，需要字节通道')
  assert.deepEqual(req.xlsx, ['files'], 'xlsx 走渲染进程内 SheetJS，需要字节通道')
  assert.deepEqual(req.media, ['media'], '音视频要 hai-media:// 通道（Range），缺了不该渲染黑着的 <video>')
  assert.equal(req.text, undefined, '文本兜底无依赖')
})

test('按扩展名命中正确的渲染器（大小写不敏感 / .tsv 也是表格）', () => {
  assert.equal(pickRenderer(fileRefOf('out/sales.csv'))?.id, 'csv')
  assert.equal(pickRenderer(fileRefOf('report.pdf', 0, true))?.id, 'pdf')
  assert.equal(pickRenderer(fileRefOf('REPORT.PDF', 0, true))?.id, 'pdf')
  assert.equal(pickRenderer(fileRefOf('a/spec.docx', 0, true))?.id, 'docx')
  assert.equal(pickRenderer(fileRefOf('a/spec.docm', 0, true))?.id, 'docx')
  assert.equal(pickRenderer(fileRefOf('a/spec.doc', 0, true))?.id, 'docx', '老格式仍归 docx，由渲染器在读字节前给出「纯前端读不了」的明确原因')
  assert.equal(pickRenderer(fileRefOf('a/deck.pptx', 0, true))?.id, 'pptx')
  assert.equal(pickRenderer(fileRefOf('a/book.xlsx', 0, true))?.id, 'xlsx')
  assert.equal(pickRenderer(fileRefOf('a/book.xls', 0, true))?.id, 'xlsx')
  assert.equal(pickRenderer(fileRefOf('out/REPORT.TSV'))?.id, 'csv')
  assert.equal(pickRenderer(fileRefOf('brand/screenshot-main.png'))?.id, 'image')
  assert.equal(pickRenderer(fileRefOf('a/photo.JPEG'))?.id, 'image')
  assert.equal(pickRenderer(fileRefOf('auth.go'))?.id, 'text')
  assert.equal(pickRenderer(fileRefOf('Makefile'))?.id, 'text', '无扩展名文本仍要能看')
  assert.equal(pickRenderer(fileRefOf('README.md'))?.id, 'text', 'markdown 渲染器不在本轮：落 text')
})

test('html/htm/svg 命中 html 渲染器（与默认通道同一份 BROWSER_EXTS）', () => {
  // 用户报的回归：这三个扩展名此前落到 text → 面板里是源码。默认通道（内嵌浏览器）与这里的
  // match 必须同源，否则会出现「打开是浏览器、预览还是源码」的半修状态。
  for (const p of ['out/demo.html', 'INDEX.HTM', 'brand/logo.svg']) {
    assert.equal(pickRenderer(fileRefOf(p, 512))?.id, 'html', `${p} 必须落到 html 渲染器`)
  }
  // 二进制判定也不该把它推走：html 的 match 只看扩展名（内容读不回时由渲染器自己说明）
  assert.equal(pickRenderer(fileRefOf('demo.html', 0, true))?.id, 'html')
  // 反向：非浏览器扩展名不许被它抢走
  assert.equal(pickRenderer(fileRefOf('main.go'))?.id, 'text')
  assert.equal(pickRenderer(fileRefOf('page.html.bak'))?.id, 'text', '扩展名以最后一段为准，.bak 不是 html')
})

test('R08c：音视频命中 media（mp4/mp3/mkv 都是），未知二进制仍无渲染器', () => {
  // binary=true 是 bridge 对这几类格式的真实判定（file_preview 回 binary + 空 content）
  for (const p of ['a.mp4', 'a.mp3', 'a.mkv', 'a.wav', 'CAMERA.MOV']) {
    assert.equal(pickRenderer(fileRefOf(p, 0, true))?.id, 'media', `${p} 必须落到 media 渲染器`)
  }
  assert.equal(pickRenderer(fileRefOf('a.zip', 0, true)), undefined, '未知二进制仍给 unavailable 占位')
  assert.equal(pickRenderer(fileRefOf('a.zip'))?.id, 'text', '同样的扩展名但 bridge 判成文本 → text 接得住')
})

test('.pdf 不会被 text 抢走（哪怕 bridge 把它判成文本、size>0）', () => {
  // 变异口径：把 pdf 的 weight 调到 5 就会红在这里 —— 那是「容器还在、内容没了」的经典退化。
  assert.equal(pickRenderer(fileRefOf('a.pdf', 999))?.id, 'pdf')
  assert.equal(pickRenderer(fileRefOf('a.pdf', 999, true))?.id, 'pdf')
})

test('markdown 仍是 R08a 的临时态：.md 走 text（R08b 不改，报告里确认它仍可读）', () => {
  assert.equal(pickRenderer(fileRefOf('docs/README.md'))?.id, 'text')
  assert.equal(pickRenderer(fileRefOf('docs/README.MD'))?.id, 'text')
})

test('每个 load() 都解出组件（default 导出接错时这里当场红，而不是白屏）', async () => {
  for (const r of listRenderers()) {
    const C = await r.load()
    assert.equal(typeof C, 'function', `${r.id}.load() 没给出组件`)
  }
})
// —— 「高亮失败/还没好不许变成一块空白代码面」（2026-11 用户报障：点预览右侧看不到内容）——
//
// 症状的成因有两处，都是「空串被当成有效内容」：
//   ① components/highlight.ts 把**失败**的 shiki 初始化缓存进了模块级 promise → 本场会话之后
//      每次 highlighter 都 reject，调用方只挂 then → 一个字都不渲染（且没有提示）；
//   ② text 渲染器用 `html == null` 判断「上游给没给高亮」，而上游在「还没算好/算失败」时给的
//      是**空串** → 既不用上游的（空），也不自己算（enabled=false）→ 空白。
//
// 这里钉住降级产物本身（纯函数，不用起浏览器）：有字可读、HTML 被转义、按行分。
test('高亮失败降级：plainCodeHtml 仍给出可读的原文（逐行 + 转义 + 非空）', async () => {
  const { plainCodeHtml } = await import('../../components/highlight')
  const html = plainCodeHtml('package auth\n\nif a < b && c > d {}\n')
  assert.ok(html.length > 0, '降级产物不能是空串（空串 = 面板空白）')
  assert.ok(html.includes('package auth'), '原文必须出现（高亮失败不等于内容丢失）')
  assert.ok(html.includes('&lt;') && html.includes('&amp;'), '尖括号与 & 必须转义（否则 innerHTML 会吞掉/误解析）')
  assert.ok(!html.includes('a < b'), '原始 < 不得原样出现')
  assert.equal((html.match(/class="line"/g) ?? []).length, 4, '按行分包（空行也在内，行数不变形）')
  assert.ok(plainCodeHtml('').length > 0, '空文件也给一个盒子，而不是 undefined/空串')
})

test('空串 html 视为「上游没给」→ 渲染器自己算（旧判据 html == null 会让面板空白）', async () => {
  const { hasProvidedHtml } = await import('./useCodeHtml')
  assert.equal(hasProvidedHtml(undefined), false, '没给 → 自算')
  assert.equal(hasProvidedHtml(''), false, '空串（还没算好 / 算失败）→ 必须自算，这是本次缺陷的判据')
  assert.equal(hasProvidedHtml('<pre>x</pre>'), true, '有内容 → 用上游那份（文件面板要拿它当定位锚）')
})
// —— 文件类型 → 高亮语言：右栏编辑器/最终文件/独立预览共用同一判据 ——
//
// 用户报障「没有对代码文件能够进行一个有效的渲染」：预览的扩展名表只认 15 种，
// .c/.java/.toml/.env 这类全落 text（无语法色）。这张表扩大后必须有单测钉住，
// 否则新增扩展名时又是「某一种文件在编辑器里有色、在预览里没色」。
test('codeLang：文件名特例优先于扩展名', async () => {
  const { langFromPath } = await import('../../lib/codeLang')
  assert.equal(langFromPath('/w/Dockerfile'), 'dockerfile')
  assert.equal(langFromPath('/w/Dockerfile.dev'), 'dockerfile')
  assert.equal(langFromPath('/w/Makefile'), 'makefile')
  assert.equal(langFromPath('/w/CMakeLists.txt'), 'cmake')
  assert.equal(langFromPath('/w/Rakefile'), 'ruby')
  assert.equal(langFromPath('/w/.env'), 'dotenv')
  assert.equal(langFromPath('/w/.env.local'), 'dotenv')
  assert.equal(langFromPath('/w/tsconfig.json'), 'jsonc', 'tsconfig 允许注释，不能按严格 JSON 高亮')
  assert.equal(langFromPath('/w/.bashrc'), 'shellscript')
  assert.equal(langFromPath('/w/.zshrc'), 'shellscript')
})

test('codeLang：扩展名覆盖常见代码/配置类型（大小写不敏感）', async () => {
  const { langFromPath } = await import('../../lib/codeLang')
  const cases: Array<[string, string]> = [
    ['main.go', 'go'], ['App.TSX', 'tsx'], ['a.py', 'python'], ['a.rs', 'rust'],
    ['a.c', 'c'], ['a.cpp', 'cpp'], ['a.cs', 'csharp'], ['A.JAVA', 'java'],
    ['a.rb', 'ruby'], ['a.php', 'php'], ['a.swift', 'swift'], ['a.kt', 'kotlin'],
    ['a.toml', 'toml'], ['a.ini', 'ini'], ['a.xml', 'xml'], ['a.sh', 'shellscript'],
    ['a.ps1', 'powershell'], ['a.sql', 'sql'], ['a.proto', 'protobuf'],
    ['a.graphql', 'graphql'], ['a.md', 'markdown'], ['a.scss', 'scss'],
    ['a.vue', 'vue'], ['a.svelte', 'svelte'], ['a.diff', 'diff'],
  ]
  for (const [p, want] of cases) assert.equal(langFromPath(p), want, `${p} 应识别为 ${want}`)
})

test('codeLang：未知/无扩展名回退 text，路径边界不抛', async () => {
  const { langFromPath } = await import('../../lib/codeLang')
  for (const p of ['', 'LICENSE', 'a.unknownext', 'a.html.bak']) {
    assert.equal(langFromPath(p), 'text', `${p || '(空)'} 必须回退 text`)
  }
})
// —— SheetJS 工作表 → <table>：数据边界（合并 / 空 / 超大截断） ——
//
// 浏览器 e2e 只能证明「一份正常样本能画」；这三条边界必须用纯函数钉住：
// 空表不许渲染成空白（要有 empty 让 UI 说清楚）、合并单元格要保留 colspan、
// 超大表必须截到 MAX_ROWS×MAX_COLS 并置 truncated（否则 10 万行直接进 DOM）。
test('xlsxTable：合并单元格 / 空表 / 超大截断', async () => {
  const XLSX = await import('xlsx')
  const { sheetTable, MAX_ROWS, MAX_COLS } = await import('./xlsxTable')

  const merged = XLSX.utils.aoa_to_sheet([['合并表头', '', 'C'], ['a', 'b', 'c']])
  merged['!merges'] = [{ s: { r: 0, c: 0 }, e: { r: 0, c: 1 } }]
  const m = sheetTable(XLSX, merged)
  assert.equal(m.empty, undefined)
  assert.ok(!m.empty && m.html.includes('colspan="2"'), '合并单元格保留 colspan')
  assert.ok(!m.empty && m.html.startsWith('<table'), '只输出 <table> 片段（不带 <html><head>）')

  assert.deepEqual(sheetTable(XLSX, XLSX.utils.aoa_to_sheet([])), { empty: true }, '空表 → empty（UI 才能说「这个工作表是空的」）')
  assert.deepEqual(sheetTable(XLSX, undefined), { empty: true }, '无工作表 → empty')

  const big = XLSX.utils.aoa_to_sheet(Array.from({ length: MAX_ROWS + 20 }, (_, r) => Array.from({ length: MAX_COLS + 10 }, (_, c) => `${r}:${c}`)))
  const t = sheetTable(XLSX, big)
  assert.ok(!t.empty && t.truncated, '超过 MAX_ROWS×MAX_COLS → truncated=true')
  assert.equal(!t.empty && t.rows, MAX_ROWS)
  assert.equal(!t.empty && t.cols, MAX_COLS)
  const rowCount = !t.empty ? (t.html.match(/<tr>/g) || []).length : 0
  assert.equal(rowCount, MAX_ROWS, `截断后只渲染 ${MAX_ROWS} 行`)
})
// —— shiki：LANGS 之外的语言按需加载，未知语言回退 text ——
//
// codeLang.ts 能识别几十种扩展名，但 createHighlighter 只预载 17 种。按需 loadLanguage
// 这条路径如果坏了，表现是「打开 .toml/.java 没有语法色」，而文件本身仍能读 —— 用户只会
// 觉得「有些文件类型没渲染」。未知 id 必须回退 text 而不是抛错（否则整个预览空白）。
test('codeToHtml：按需语言加载 / 未知语言回退', async () => {
  const { codeToHtml } = await import('../../components/highlight')
  const toml = await codeToHtml('title = "x"\n[owner]\nname = "y"', 'toml', 'ink', false)
  assert.match(toml, /class="shiki/, 'TOML 被 shiki 渲染（不是异常）')
  assert.match(toml, /<span style="color:/, 'TOML 有语法色（说明语言真的载入了）')
  const unknown = await codeToHtml('plain text', 'not-a-real-language', 'ink', false)
  assert.match(unknown, /class="shiki/, '未知语言回退 text（仍有代码面样式）')
  assert.doesNotMatch(unknown, /<span style="color:[^"]*">plain text<\/span>\s*<\/code>/, '未知语言不假装有语法色')
})
// —— Electron 33 兼容：Response.prototype.bytes 垫片 ——
//
// shiki 的 wasm-inlined 在模块顶层调用 Response.bytes()。Electron 33 / Chromium 130 没有
// 这个方法，没有垫片时 import('shiki') 直接 reject —— 所有代码面静默降级成无高亮原文。
// 浏览器探针（更新版 Chromium）自带 bytes，所以只有桌面端会坏；这条单测把垫片本身钉住。
test('ensureResponseBytes：缺失时补上，语义与标准一致，幂等', async () => {
  const { ensureResponseBytes } = await import('../../components/highlight')
  const proto = Response.prototype as unknown as { bytes?: () => Promise<Uint8Array> }
  const orig = proto.bytes
  try {
    delete proto.bytes
    ensureResponseBytes()
    assert.equal(typeof proto.bytes, 'function', '缺失时补上 bytes()')
    const bytes = await (new Response('x') as Response & { bytes: () => Promise<Uint8Array> }).bytes()
    assert.equal(bytes.length, 1)
    assert.equal(bytes[0], 120, '语义 = arrayBuffer → Uint8Array（"x" = 120）')
    const fn = proto.bytes
    ensureResponseBytes()
    assert.equal(proto.bytes, fn, '幂等：不覆盖已有实现')
  } finally {
    if (orig) proto.bytes = orig
    else delete proto.bytes
  }
})
