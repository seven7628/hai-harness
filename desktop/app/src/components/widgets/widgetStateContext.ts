// widgetStateContext.ts —— 「已回答」态从消息块下发给组件的唯一通道。
//
// 为什么是 context 而不是 props：`Markdown` 的 props 只有三个**原始值**
// （`widgetSessionId` / `widgetBlockId` / `widgetInteractive`）。它是 1,600 块的转录里
// 每个正文块一个的 memo 组件 —— 传一个对象字面量进来，`memo` 每次都被打破，
// 整段转录会跟着每个 stream chunk 全量重渲染（20-perf §3）。所以重放出来的状态
// 走 context：**只有真正读它的组件**（WidgetBlock，叶子）重渲染。
//
// 提供方是 Narrative（`deriveWidgetState` 的唯一调用点，它手上有 blocks）；
// 没有 provider 的地方（Hub、文件预览、任务结果）拿到空表 = 没有已回答态，
// 它们本来也是只读作用域。
import { createContext, useContext } from 'react'
import type { WidgetInstanceState } from '../../lib/widgetSpec'

const EMPTY = new Map<string, WidgetInstanceState>()

/** ui_id → 实例（声明 + 已回答）。`Narrative` 用 `<WidgetStateContext.Provider>` 下发。 */
export const WidgetStateContext = createContext<ReadonlyMap<string, WidgetInstanceState>>(EMPTY)

/** 某个实例的重放状态（没有 provider / 没这个 id → undefined）。 */
export function useWidgetInstanceState(uiId: string): WidgetInstanceState | undefined {
  return useContext(WidgetStateContext).get(uiId)
}
