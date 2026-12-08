#!/usr/bin/env node
// 样式表完整性：**注释必须闭合**。
//
// 为什么值得一条脚本（2026-10 用户报障「这个左侧样式不是没有，而是被影响了」）：
// 多写一个注释结束符，后面几行就变成游离的 CSS 记号 —— 浏览器把它们当成一个**无效
// 选择器**，紧跟着的那条规则（连同它的所有声明）整块被丢弃。表现极难定位：
//   · DOM 结构完全正常（e2e 的选择器断言全绿）；
//   · 只有那几条样式静默消失（实测：.agent-tree 丢掉 margin 与 --atree-step →
//     连线列塌成 0 宽，树看起来"平"在会话行同一层）；
//   · 编辑器/TS/ESLint 都不报。
//
// 判据：解析后若出现「选择器里带中文」的规则，几乎一定是这种情况 ——
// 正文跑到注释外面了。真实的英文选择器集合是白名单式的稳定集合。
import { readFileSync } from 'fs'
import path from 'path'
import { fileURLToPath } from 'url'
import postcss from 'postcss'

const APP = path.resolve(path.dirname(fileURLToPath(import.meta.url)), '..')
const FILES = [
  'src/index.css',
  // runtime 皮肤层（唯一的一套皮肤；current/v3 已移除，narrative-skin.css 不再存在）
  'src/runtime-palette.css',
  'src/runtime-skin.css',
  'src/runtime-tokens.css',
  'src/hub/hub.css',
  'src/hub/HubInlineTodos.css',
  // 长正文折叠壳：会话页用户块与 Hub 共用（2026-12 从 src/hub/ 提出）
  'src/components/collapse/collapse.css',
  'src/mobile/mobile.css',
  // 组件级样式（随组件 import）：原生产物管理页 —— 网格/卡片/抽屉全在这一份里。
  'src/components/library/library.css',
]

let bad = 0
for (const rel of FILES) {
  const css = readFileSync(path.join(APP, rel), 'utf8')
  let root
  try {
    root = postcss.parse(css)
  } catch (e) {
    console.error(`❌ ${rel}: 解析失败 —— ${e.message}`)
    bad++
    continue
  }
  const offenders = []
  root.walkRules((r) => {
    if (/[\u3000-\u9fff\uff00-\uffef]/.test(r.selector)) offenders.push(r.selector.replace(/\s+/g, ' ').slice(0, 100))
  })
  if (offenders.length) {
    bad += offenders.length
    console.error(`❌ ${rel}: ${offenders.length} 条规则的选择器里带中文（= 注释没闭合，正文档到外面去了）`)
    for (const o of offenders) console.error(`   · ${o}`)
  } else {
    console.log(`  ✅ ${rel}: 注释闭合正常（${root.nodes.length} 个顶层节点）`)
  }
}

// 已删除的皮肤层不许偷偷回来：文件不存在，且 index.css 不再 @import 它
// （残留的 @import 会在 vite 构建时直接失败，dev 下则静默丢样式 —— 两种都难查）。
{
  const gone = 'src/narrative-skin.css'
  try {
    readFileSync(path.join(APP, gone), 'utf8')
    console.error(`❌ ${gone}: 文件仍然存在（current/v3 皮肤已移除，该层不该再出现）`)
    bad++
  } catch {
    console.log(`  ✅ ${gone}: 已移除`)
  }
  const index = readFileSync(path.join(APP, 'src/index.css'), 'utf8')
  if (index.includes('narrative-skin.css')) {
    console.error('❌ src/index.css: 仍在 @import narrative-skin.css')
    bad++
  } else {
    console.log('  ✅ src/index.css: 不再引用 narrative-skin.css')
  }
}

// 全屏子页（技能 / 定时任务 / 产物管理）必须让聊天层让位。
//
// 为什么值得一条静态断言：这些页是 `.app-root` 上的另一个子层，聊天（.main）仍在 DOM 里，
// 而 composer / 「加载更早的记录」/ Working… 这些是**带层级**的浮动元素 —— 少一条
// `display:none`，它们就会浮在新页面上（用户 2026-11-27 截图报障：产物页盖不住输入框）。
// 新加一个全屏子页时，这条断言会强制你把让位规则一起写上。
{
  const index = readFileSync(path.join(APP, 'src/index.css'), 'utf8')
  const root = postcss.parse(index)
  const hides = (page) => {
    let ok = false
    root.walkRules((r) => {
      const sel = r.selector.replace(/\s+/g, ' ')
      if (!sel.includes(`.app-root.${page} .main`)) return
      r.walkDecls((d) => {
        if (d.prop === 'display' && d.value.trim() === 'none') ok = true
      })
    })
    return ok
  }
  for (const page of ['in-skills', 'in-cron', 'in-artifacts']) {
    if (hides(page)) {
      console.log(`  ✅ .app-root.${page}: 全屏子页隐藏了 .main`)
    } else {
      console.error(`❌ .app-root.${page}: 没有隐藏 .main —— 聊天层会浮在子页上面（composer/加载更早/Working…）`)
      bad++
    }
  }
}

if (bad) {
  console.error('\n修复方式：把漏写的那条注释真正闭合，正文留在注释里。')
  process.exit(1)
}
console.log('\nCSS_SANITY_TEST_PASS')
