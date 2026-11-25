// 全局产物库的**路径口径**（docs/GLOBAL_ARTIFACTS_MIGRATION_2026-11-24.md Phase 3a）。
//
// 迁移之后有两件事同时变了，而且都是"错了也不会报错，只会显示一条不存在的路径"：
//   ① `entry` 从"工作区相对"（`artifacts/<slug>/...`）变成"**全局根相对**"
//      （`<slug>/...`）；
//   ② 唯一的绝对路径来源是回执里的 `root`（全局根），**不是**当前 workspace ——
//      列表跨工作区，别的项目做的产物拼上当前 workspace 就是错的。
//
// 所以拼接只留这一个纯函数：组件里再写一遍 `workspace + '/' + entry` 就是分叉的开始。
// 放 lib 而不是组件里，是为了能被 Node 纯测钉住（见 scripts/test-artifact-path.mjs）。

/**
 * 产物源码的绝对路径：`root + '/' + entry`。
 *
 * 三种退化都必须**如实**，不许猜：
 *   · `root` 缺失（老 bridge / 列表还没到）→ 返回 `entry` 本身。拿当前 workspace 顶上
 *     会拼出一条不存在的路径，还会把"来源未知"伪装成本项目的产物；
 *   · `entry` 已经是绝对路径（Board 节点 / 老数据可能这么存）→ 原样返回，不重复拼；
 *   · `entry` 为空 → 空串（调用方据此不显示"复制路径"之类必失败的动作）。
 */
export function artifactAbsPath(root: string | undefined, entry: string): string {
  const rel = (entry ?? '').trim()
  if (!rel) return ''
  if (rel.startsWith('/')) return rel
  const base = (root ?? '').trim().replace(/\/+$/, '')
  return base ? `${base}/${rel}` : rel
}

/**
 * 来源工作区的显示名：**basename**（`/Users/x/proj-billing` → `proj-billing`）。
 *
 * 只显示末段：卡片宽度放不下整条绝对路径，而用户认项目靠的就是目录名；完整路径留在
 * 元素的 title 里。空串 = 来源未知（老库里的产物没有 workspace 记录），由调用方决定
 * 显示成什么（管理页显示"全局库"）。
 */
export function artifactSourceName(workspace: string | undefined): string {
  const p = (workspace ?? '').trim().replace(/\/+$/, '')
  if (!p) return ''
  return p.split('/').filter(Boolean).pop() || p
}
