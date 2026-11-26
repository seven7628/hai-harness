#!/usr/bin/env node
// Board / 白板的示意封面（纯函数，Node 直接跑）。
//
// 为什么单独钉：用户报障「Board 画布没有封面」—— 根因是封面拍的是 board.json 本身，
// Chromium 给了一张 JSON 查看器页。这里的断言守住「结构化文档永远不拍 JSON」：
//   ① 节点形状被画出来（rect + 标签），不是空页；
//   ② 白板 scene 同口径（elements 而不是 nodes）；
//   ③ 空板也要返回一张合法页面（截图得到"空白板"而不是一次失败）；
//   ④ 标签要转义（板标题来自用户输入，直接塞进 HTML 就是注入面）。
import { build } from 'esbuild'
import { createRequire } from 'node:module'
import { fileURLToPath } from 'node:url'
import { join } from 'node:path'

const __dirname = fileURLToPath(new URL('.', import.meta.url))
const require = createRequire(import.meta.url)

let pass = 0
const ok = (m) => { pass++; console.log(`  ✅ ${m}`) }
const assert = (cond, m) => { if (!cond) throw new Error(`断言失败: ${m}`); ok(m) }

const out = await build({
  entryPoints: [join(__dirname, '..', 'electron', 'boardCover.ts')],
  bundle: true, platform: 'node', format: 'cjs', write: false,
})
const mod = { exports: {} }
new Function('module', 'exports', 'require', out.outputFiles[0].text)(mod, mod.exports, require)
const { boardCoverHtml, coverShapesOf } = mod.exports

// ① BoardDoc：nodes + frame
const board = {
  schema: 1,
  title: '产品评审',
  nodes: [
    { id: 'a', kind: 'card', title: '需求', frame: { x: 0, y: 0, w: 240, h: 160 } },
    { id: 'b', kind: 'artifact', frame: { x: 320, y: 40, w: 240, h: 160 }, artifact: { artifactId: 'art_1', version: 3, entry: 'landing/index.html' } },
  ],
  edges: [],
}
const shapes = coverShapesOf(board)
assert(shapes.length === 2, `BoardDoc 应抽出 2 个形状：实际 ${shapes.length}`)
const html = boardCoverHtml(board, { title: '产品评审' })
assert(html.includes('<rect'), '封面必须画出节点矩形（否则又退化成白页）')
assert(html.includes('需求'), '节点标签要出现在封面上')
assert(html.includes('产品评审'), '标题要出现在封面上')
assert(!/Pretty-print/i.test(html), '封面不许是 JSON 查看器页')

// ② 白板：elements + 平铺坐标
const wb = {
  schema: 1,
  title: '白板',
  elements: [{ id: 'e1', type: 'text', x: 10, y: 20, w: 200, h: 80, text: '一句话' }],
  arrows: [],
}
assert(coverShapesOf(wb).length === 1, '白板 elements 也要被抽出')
assert(boardCoverHtml(wb).includes('一句话'), '白板文本要画出来')

// ③ 空板
const empty = boardCoverHtml({ schema: 1, nodes: [] })
assert(empty.includes('empty board'), '空板返回占位页（不是空串）')

// ④ 转义
const esc = boardCoverHtml({ schema: 1, nodes: [{ id: 'x', kind: 'card', title: '<img src=x onerror=alert(1)>', frame: { x: 0, y: 0, w: 120, h: 80 } }] })
assert(!esc.includes('<img src=x'), '标签必须转义（不能把用户文本当 HTML）')

console.log(`\n${pass} 项通过`)
