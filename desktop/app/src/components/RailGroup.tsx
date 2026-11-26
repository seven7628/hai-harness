// RailGroup —— 左栏的可折叠分组（"新增对象类型 = 一个分组头"，见 AGENTS.md §4 第 5 条）。
//
// 为什么单独成组件：插件、产物会话、将来任何新对象类型都走同一个壳（箭头 + 标题 + 计数
// 徽标 + 内部滚动的内容区）。以前每加一类对象就要在 LeftPanel 里再写一段手写的
// `<div className="left-sub-title">` + 一堆条件渲染，结果是「每类对象都独占一段纵向空间」。
//
// 四条纪律：
//   ① 展开态由**父组件**持有（受控）：上区抽屉是"同一时间只开一个"的手风琴，
//      单开一个抽屉才保证工作区树不会被两个抽屉一起顶掉（见 LeftPanel 的 toggleGroup）；
//   ② 收起时只有一行（~30px），把高度还给工作区树；
//   ③ 展开后的内容区**内部滚动**（CSS 里限高 + overflow-y）—— 抽屉是"窗口"，不是第二张列表；
//      自己滚自己的，永远不挤压下面的工作区。
//   ④ 计数 + 运行点双编码，不只靠颜色。
import type { ReactNode } from 'react'
import { ChevronDown } from './icons'

export default function RailGroup({
  title,
  count,
  open,
  onToggle,
  /** 有东西在跑（运行点）：与计数一起做双编码，不只靠颜色 */
  running = false,
  /** 计数用强调色（产物会话这类"需要看见"的组） */
  accent = false,
  children,
}: {
  title: string
  count?: number
  open: boolean
  onToggle: () => void
  running?: boolean
  accent?: boolean
  children: ReactNode
}) {
  return (
    <section className={`rail-group${open ? ' open' : ''}`}>
      <button
        type="button"
        className="rail-group-head"
        aria-expanded={open}
        onClick={onToggle}
      >
        <ChevronDown className="chev" size={11} />
        <span className="rail-group-title">{title}</span>
        {running ? <span className="rail-dot" aria-hidden="true" /> : null}
        {typeof count === 'number' && count > 0 ? (
          <span className={`rail-pill${accent ? ' accent' : ''}`}>{count}</span>
        ) : null}
      </button>
      {open ? <div className="rail-group-body">{children}</div> : null}
    </section>
  )
}
