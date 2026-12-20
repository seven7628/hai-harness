// WidgetActionChip.tsx —— 动作消息在转录里的一枚 chip（协议 §7 / 30-p0-spec §4）。
//
// user 消息里的结构化附注长这样（读者看到的正文 + 一份机器可读的围栏）：
//
//     用方案 B：一次性切换
//     ```json
//     {"ui_id":"w-plan","action":"submit","kind":"choice","data":{"option":"b"}}
//     ```
//
// 把那段 JSON 原样摊在对话里，等于让读者读一份自己刚点的按钮的序列化结果 ——
// 所以渲染成「已选择 · 方案 B」。**模型侧看到的仍是原文**（渲染层不改消息），
// 解析失败/不是动作消息时照常走普通代码块（绝不吞掉读者能看到的内容）。
//
// 摘要尽量回到**标签**：`data` 里存的是 option id（`b`），不是「方案 B」。声明还在
// 会话记录里（`deriveWidgetState` 重放出来的 spec）就查表换成标签，查不到就显示 id ——
// 显示 id 比显示空白好，但绝不编造一个标签。
import type { WidgetAction } from '../../lib/widgetSpec'
import { useT } from '../../i18n'
import { useWidgetInstanceState } from './widgetStateContext'
import { widgetActionSummary } from './widgetState'
import './widgets.css'

export function WidgetActionChip({ action }: { action: WidgetAction }) {
  const t = useT()
  const inst = useWidgetInstanceState(action.uiId)
  const summary = widgetActionSummary(action, inst?.spec, t)
  const prefix = action.action === 'submit' ? t('widget.chipSubmit') : action.action
  // v2 §F3：chip 不再把内部实例 / 树 id 印在 tooltip 上（title 去掉 `submit: uiId`）。
  return (
    <span className="w-action">
      <b>{prefix}</b>
      <span aria-hidden="true">·</span>
      <span>{summary}</span>
    </span>
  )
}
