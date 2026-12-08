// WidgetActionStrip.tsx —— 原生组件的动作「待发送条」（协议 §7）。
//
// 三段（缺一不可）：
//   1. 来源：`组件 · 单选`（哪一块、哪个 kind）—— 读者必须知道自己将要发的这句话
//      是**哪个组件**产出的，否则一个滚过去的卡片就能借它的名义写消息；
//   2. 正文：一段**可编辑**文本（默认由 `submit.label` + 选项标签生成）；
//   3. payload：折叠区，默认收起，展开是 JSON 原文。
//
// 两条红线：
//   · **绝不自动发送**（通道 ②）。这个组件只做展示与编辑，唯一的发送动作是读者按按钮。
//   · **编辑即脱钩**：正文改过之后不再附带 payload（否则正文与 data 会各说各话，
//     而模型看到的是两样东西）。文案上必须写清楚，不能只在代码里"知道"。
//
// 发送由 Composer 实现（它才有 `ask()`、文档引用、输入历史那一条完整链路）；这里只收
// 两个回调，不 import store —— 手机包复用同一套渲染时不会被拖进来。
import { useId } from 'react'
import type { StagedWidgetAction } from '../store/useAppStore'
import { useT } from '../i18n'
import './widgets/widgets.css'

export interface WidgetActionStripProps {
  action: StagedWidgetAction
  /** 正文编辑（store 侧记 edited） */
  onEdit(text: string): void
  /** 读者按「发送」 */
  onSend(): void
  /** 读者按「丢弃」 */
  onDiscard(): void
  disabled?: boolean
}

export function WidgetActionStrip({ action, onEdit, onSend, onDiscard, disabled }: WidgetActionStripProps) {
  const t = useT()
  const payloadId = useId()
  const kindLabel = t(`widget.kind.${action.kind}`)
  const canSend = !disabled && action.text.trim().length > 0
  return (
    <div className="w-strip" role="group" aria-label={t('widget.stripAria')}>
      <div className="w-strip-hd">
        <b>{t('widget.stripSource').replace('{kind}', kindLabel)}</b>
        {action.blockId ? <span className="mono">{action.blockId}</span> : null}
        <span className="grow" />
        <span>{t('widget.stripHint')}</span>
      </div>
      <textarea
        className="w-strip-body"
        rows={2}
        value={action.text}
        aria-label={t('widget.stripBodyAria')}
        onChange={(e) => onEdit(e.target.value)}
        onKeyDown={(e) => {
          // Enter 发送（Shift+Enter 换行）：与输入框同一条习惯，但**只在这里**，
          // 且必须排除输入法组合态（中文 Enter 上屏不是提交）。
          if (e.key !== 'Enter' || e.shiftKey) return
          if (e.nativeEvent.isComposing || e.keyCode === 229) return
          e.preventDefault()
          if (canSend) onSend()
        }}
      />
      <details className="w-strip-payload">
        <summary aria-controls={payloadId}>
          {action.edited
            ? t('widget.stripEdited')
            : action.data === undefined
              ? t('widget.stripNoPayload')
              : t('widget.stripPayload')}
        </summary>
        <pre id={payloadId}>{JSON.stringify(action.data ?? null, null, 2)}</pre>
      </details>
      <div className="w-strip-acts">
        <span className="w-strip-hint">
          {!canSend
            ? t('widget.stripEmpty')
            : action.edited
              ? t('widget.stripEditedNote')
              : t('widget.stripSendNote')}
        </span>
        <button type="button" className="w-btn" onClick={onDiscard}>
          {t('widget.discard')}
        </button>
        <button type="button" className="w-btn primary" disabled={!canSend} onClick={onSend}>
          {t('widget.send')}
        </button>
      </div>
    </div>
  )
}
