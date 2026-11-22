#!/usr/bin/env node
// Board 的键盘意图真值表（P2-12 K1 / K4 / K5）。
//
// 为什么只测纯函数：键盘语义是这一轮唯一"看不见"的东西 —— 焦点在哪、浮层开没开、选中
// 几个，三者的组合在浏览器里要真键盘 + 真焦点才能复现，而判定本身是纯组合逻辑。
// `lib/boardKeys.ts` 是画布 window 监听与视图 onKeyDown 共用的那份判定，钉住它就等于
// 钉住了"空格是抓手还是选中""浮层期间画布会不会抢键"这些最容易回归的点。
//
// 覆盖：
//   ① 空格：节点/元素 = 切换选中；画布 = 不接管（仍是临时抓手）；带 Cmd/Ctrl = 不管；
//   ② Enter：节点 = 打开；Shift+Enter = 追加选中；画布上 = 不管；
//   ③ Delete/Backspace：有选中才删；没选中不产生动作；
//   ④ 方向键：1px / Shift 10px，且只在有选中时接管；
//   ⑤ Esc 永远报出去（浮层自己关）；浮层打开时**除 Esc 外全部 null**。
//
// 用法：cd desktop/app && node scripts/test-board-a11y.mjs
// 退出码：全通过 0；任一断言失败非 0。
import { build } from 'esbuild'
import { mkdtempSync } from 'node:fs'
import { tmpdir } from 'node:os'
import { join } from 'node:path'
import { createRequire } from 'node:module'
import { fileURLToPath } from 'node:url'

const __dirname = fileURLToPath(new URL('.', import.meta.url))
const require = createRequire(import.meta.url)

let pass = 0
const ok = (m) => { pass++; console.log(`  ✅ ${m}`) }
const assert = (cond, m) => { if (!cond) throw new Error(`断言失败: ${m}`); ok(m) }

const dir = mkdtempSync(join(tmpdir(), 'board-a11y-'))
await build({
  entryPoints: [join(__dirname, '../src/lib/boardKeys.ts')],
  bundle: true,
  format: 'cjs',
  platform: 'node',
  outdir: dir,
  outExtension: { '.js': '.cjs' },
  logLevel: 'silent',
})
const { keyIntentOf, NUDGE_STEP, NUDGE_STEP_SHIFT } = require(join(dir, 'boardKeys.cjs'))

/** 简写：只关心 kind / dx / dy / additive。 */
const at = (input) => {
  const r = keyIntentOf(input)
  return { kind: r.kind, dx: r.dx, dy: r.dy, additive: r.additive }
}

console.log('boardKeys：步长常量')
assert(NUDGE_STEP === 1, '方向键步长 1px')
assert(NUDGE_STEP_SHIFT === 10, 'Shift+方向键步长 10px')

console.log('boardKeys：空格（K1 —— 别让 Space 抢画布抓手）')
assert(at({ key: ' ', focusKind: 'node', selectionLen: 1 }).kind === 'select', '节点上的空格 = 切换选中')
assert(at({ key: ' ', focusKind: 'element', selectionLen: 1 }).kind === 'select', '元素上的空格 = 切换选中')
assert(at({ key: ' ', focusKind: 'node' }).additive === false, '空格是"替换"语义，不是追加')
assert(at({ key: ' ', focusKind: 'canvas', selectionLen: 3 }).kind === null, '画布上的空格不产生意图（留给抓手）')
assert(at({ key: ' ', focusKind: 'edge' }).kind === null, '连线自己处理空格（role=button）')
assert(at({ key: ' ', focusKind: 'node', metaKey: true }).kind === null, 'Cmd+空格交给系统/输入法')

console.log('boardKeys：回车（K1 —— 打开 / Shift 追加）')
assert(at({ key: 'Enter', focusKind: 'node' }).kind === 'open', '节点回车 = 打开')
assert(at({ key: 'Enter', focusKind: 'element' }).kind === 'open', '元素回车 = 就地编辑')
assert(at({ key: 'Enter', focusKind: 'canvas' }).kind === null, '画布回车不产生意图')
const shiftEnter = at({ key: 'Enter', shiftKey: true, focusKind: 'node' })
assert(shiftEnter.kind === 'select' && shiftEnter.additive === true, 'Shift+回车 = 追加选中（不误开新标签）')

console.log('boardKeys：删除')
assert(at({ key: 'Delete', selectionLen: 2 }).kind === 'delete', 'Delete + 有选中 = 删除')
assert(at({ key: 'Backspace', selectionLen: 1 }).kind === 'delete', 'Backspace 同 Delete')
assert(at({ key: 'Delete', selectionLen: 0 }).kind === null, '没有选中时不删任何东西')

console.log('boardKeys：方向键微移（1px / Shift 10px）')
const left = at({ key: 'ArrowLeft', selectionLen: 1 })
assert(left.kind === 'nudge' && left.dx === -1 && left.dy === 0, '← 微移 1px')
const down = at({ key: 'ArrowDown', selectionLen: 1 })
assert(down.kind === 'nudge' && down.dx === 0 && down.dy === 1, '↓ 微移 1px')
const rightShift = at({ key: 'ArrowRight', shiftKey: true, selectionLen: 3 })
assert(rightShift.kind === 'nudge' && rightShift.dx === 10, 'Shift+→ 微移 10px')
const upShift = at({ key: 'ArrowUp', shiftKey: true, selectionLen: 1 })
assert(upShift.kind === 'nudge' && upShift.dy === -10, 'Shift+↑ 微移 10px')
assert(at({ key: 'ArrowLeft', selectionLen: 0 }).kind === null, '没有选中时方向键不接管（滚动/焦点导航照常）')

console.log('boardKeys：Esc')
assert(at({ key: 'Escape', selectionLen: 3 }).kind === 'escape', 'Esc 报出去（画布按自己的顺序清：线 → 框选 → 边 → 选区）')

console.log('boardKeys：浮层打开（K4 —— 画布一条键都不接）')
for (const key of [' ', 'Enter', 'Delete', 'Backspace', 'ArrowLeft', 'ArrowUp', 'a', 'z']) {
  assert(at({ key, focusKind: 'node', selectionLen: 2, overlayOpen: true }).kind === null,
    `浮层打开时 ${JSON.stringify(key)} 不产生意图`)
}
assert(at({ key: 'Escape', selectionLen: 2, overlayOpen: true }).kind === 'escape',
  '浮层打开时 Esc 仍报出去（浮层自己关，画布不执行）')

console.log('boardKeys：修饰键')
assert(at({ key: 'Delete', metaKey: true, selectionLen: 2 }).kind === null, 'Cmd+Delete 不删节点')
assert(at({ key: 'ArrowLeft', ctrlKey: true, selectionLen: 2 }).kind === null, 'Ctrl+方向键留给系统（Mission Control 等）')

console.log('boardKeys：未知键')
assert(at({ key: 'F5', selectionLen: 1 }).kind === null, '没接的键返回 null')

console.log(`\n全部通过：${pass} 项`)
