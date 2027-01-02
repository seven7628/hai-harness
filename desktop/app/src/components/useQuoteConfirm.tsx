// useQuoteConfirm —— 「引用到会话」的统一两步流：先弹 QuoteConfirmModal 写评论，
// 确认后才 emitUI('composer_quote', …) 挂进输入框。
//
// 所有**人工触发**的引用入口（会话正文右键 / 终端选区与当前屏 / 文件预览与编辑器「Ask Agent」）
// 都走这一个 hook —— 行为必须一致：Esc / 点背景 = 取消、什么都不挂；确认才挂 chip；
// 输入框里的 chip 仍可再点开改评论（Composer 的既有编辑器）；绝不自动发送。
// 插件面板经 host.command('composer.quote') 的投递是程序化入口（可自带 comment），不经过弹窗。
import { useCallback, useRef, useState } from 'react'
import type { ReactNode } from 'react'
import QuoteConfirmModal from './QuoteConfirmModal'
import { emitUI } from '../lib/uiBus'
import { useAppStore } from '../store/useAppStore'
import { useT } from '../i18n'

export interface QuoteRequestInput {
  /** 选区/屏幕规整后的正文（非空）。 */
  text: string
  /** composer_quote 的 source.id：同一来源 + 同一段文本只挂一枚 chip。 */
  sourceId: string
  /** 来源 chip 文案（对话选中 / 终端 / 文件 · 路径）。 */
  sourceTitle: string
  /** 弹窗里预填的评论（文件/编辑器「Ask Agent」的默认要求）；用户可改可清。 */
  initialComment?: string
  /** 确认成功后的调用方反馈（终端按钮「已引用」闪烁）。 */
  onQuoted?: () => void
  /** 弹窗关闭后的焦点安排；confirmed=false 表示取消。 */
  onClose?: (confirmed: boolean) => void
}

export function useQuoteConfirm(): {
  requestQuote: (q: QuoteRequestInput) => void
  hasPending: boolean
  dialog: ReactNode
} {
  const t = useT()
  const showToast = useAppStore((s) => s.showToast)
  const [pending, setPending] = useState<QuoteRequestInput | null>(null)
  // ref 让 close/confirm 保持稳定身份（弹窗的 Esc effect 依赖 onCancel），又总能读到最新对象。
  const pendingRef = useRef<QuoteRequestInput | null>(null)
  pendingRef.current = pending

  const requestQuote = useCallback((q: QuoteRequestInput) => setPending(q), [])
  const cancelQuote = useCallback(() => {
    const q = pendingRef.current
    pendingRef.current = null
    setPending(null)
    q?.onClose?.(false)
  }, [])
  const confirmQuote = useCallback((comment: string) => {
    const q = pendingRef.current
    if (!q) return
    // 先清 ref：连点确认不会把同一条引用投两次（state 更新是异步的）。
    pendingRef.current = null
    setPending(null)
    // 编码仍唯一走 lib/userQuote（Composer 收到后挂 chip，发送时拼 <quote>/<comment>）。
    emitUI('composer_quote', {
      text: q.text,
      ...(comment ? { comment } : {}),
      source: { id: q.sourceId, title: q.sourceTitle },
    })
    showToast(t('selection.quoted'), 'ok')
    q.onQuoted?.()
    q.onClose?.(true)
  }, [showToast, t])

  const dialog = pending ? (
    <QuoteConfirmModal
      text={pending.text}
      sourceTitle={pending.sourceTitle}
      initialComment={pending.initialComment}
      onCancel={cancelQuote}
      onConfirm={confirmQuote}
    />
  ) : null
  return { requestQuote, hasPending: pending != null, dialog }
}
