// a11y.ts —— 块树无障碍属性的**唯一展开点**（2026-12 复核 B3）。
//
// 之前 `registry.ts` 有 9 处 `a11y` 定义却零读取：role 全在各块 `render` 里手写一遍，
// 两套声明各说各的（探针实测 Text tag=div role=null）。现在改成**一处定义、一处展开**：
//   · 每块的 `a11y(node, t)` 只描述「这块对读屏是什么」（role / 可访问名 / aria-level）；
//   · 本文件的 `withBlockA11y` 把这些属性挂到该块渲染出的**根元素**上，`render` 里不再
//     出现 role / aria-label / aria-level（`scripts/test-block-spec.mjs` 有一条反向钉子：
//     把 a11y 换成空声明后，DOM 里不得再有任何 role/aria 属性）。
//
// `data-a11y` 是**块根标记**：值 = 该块的 role，或 `none`（明确宣告「刻意无角色」）。
// 两个消费者：e2e 遍历块根核对「role 与声明一致」，以及单测核对「没有块逃过展开」。
// 为什么需要它：正文块（Text / 字符串子节点）**不该**有 role —— `role="generic"` 会让
// 读屏把每段正文当成一个独立区域来念，打断朗读节奏；但「没有 role」与「忘了给 role」
// 在 DOM 上是同一件事，所以刻意无角色必须显式写出来。
import { cloneElement, isValidElement, type ReactElement, type ReactNode } from 'react'

/** 翻译函数（与 i18n 的 `t` / `useT()` 同签名；registry 不 import i18n，由渲染层注入）。 */
export type Translator = (key: string) => string

/** 一个块的无障碍声明。字段全可选：`{}` = 刻意无角色（正文块）。 */
export interface BlockA11y {
  /** ARIA role。undefined = 刻意不给（见文件头：正文块不给 role）。 */
  role?: string
  /** 可访问名（aria-label）；空 = 由内容自己当名字。 */
  label?: string
  /** aria-level（只有 Heading 用：DOM 层级比语义层级低一档，这里说真话）。 */
  level?: number
  /** aria-valuenow/min/max（只有 Progress 用：进度必须被读屏念成「42%」而不是「一根条」）。 */
  valueNow?: number
  valueMin?: number
  valueMax?: number
}

/** 刻意无角色（正文块 / 降级块 / 未知类型）。e2e 按它宣告「这不是漏了」。 */
export const NO_A11Y = { 'data-a11y': 'none' } as const

/**
 * 声明 → DOM 属性。**永远**带 `data-a11y`（role 或 "none"），于是「块根」在 DOM 里可枚举。
 */
export function a11yProps(a: BlockA11y): Record<string, string> {
  const out: Record<string, string> = { 'data-a11y': a.role ?? 'none' }
  if (a.role) out.role = a.role
  if (a.label) out['aria-label'] = a.label
  if (typeof a.level === 'number' && Number.isFinite(a.level)) out['aria-level'] = String(a.level)
  if (typeof a.valueNow === 'number' && Number.isFinite(a.valueNow)) out['aria-valuenow'] = String(a.valueNow)
  if (typeof a.valueMin === 'number' && Number.isFinite(a.valueMin)) out['aria-valuemin'] = String(a.valueMin)
  if (typeof a.valueMax === 'number' && Number.isFinite(a.valueMax)) out['aria-valuemax'] = String(a.valueMax)
  return out
}

/** 把无障碍声明挂到该块渲染出的根元素上（`render` 只负责长相，不负责语义）。 */
export function withBlockA11y(el: ReactNode, a: BlockA11y): ReactNode {
  if (!isValidElement(el)) return el
  return cloneElement(el as ReactElement, a11yProps(a) as Partial<unknown>)
}
