// QuoteConfirmModal —— 「引用到会话」的二次确认弹窗：先让用户给这段引用写评论，
// 确认后才把它挂进输入框（Composer 只显示来源 chip，评论之后还能再点 chip 修改）。
//
// 为什么要有这一步：选中文本 → 右键 → 引用到会话 是「带着意图」的动作，用户多数时候
// 想说的就是「针对这段怎么改」；把评论放进第一次弹窗，比先挂一枚空 chip 再回来点开
// 少一步，也让「引用 + 评论」这个发送格式在入口处就成型。
// 这里只收集评论（不拼格式、不直接投递）：编码仍唯一走 lib/userQuote，投递仍由调用方
// emitUI('composer_quote', …) —— 与插件面板/终端同一条通道。
import { useEffect, useRef, useState } from 'react'
import { QuoteIcon } from './icons'
import { useT } from '../i18n'

export default function QuoteConfirmModal({
  text,
  sourceTitle,
  initialComment,
  onCancel,
  onConfirm,
}: {
  /** 选区原文（已规整，见 lib/selectionQuote 的 planSelectionQuote）。 */
  text: string
  /** 来源名（对话选中 / 终端 / 文件 · 路径）—— 与 composer_quote 的 source.title 同源。 */
  sourceTitle: string
  /** 预填评论（文件/编辑器「Ask Agent」的默认要求）；可改可清。 */
  initialComment?: string
  onCancel: () => void
  /** 确认时回传 trim 后的评论（空串 = 只引用、不写评论）。 */
  onConfirm: (comment: string) => void
}) {
  const t = useT()
  const [comment, setComment] = useState(initialComment ?? '')
  const inputRef = useRef<HTMLTextAreaElement>(null)

  // 打开即聚焦评论框：用户点「引用到会话」就是为了写一句，少一次点击。
  useEffect(() => {
    const el = inputRef.current
    if (!el) return
    el.focus()
    el.setSelectionRange(el.value.length, el.value.length)
  }, [])

  // Esc = 取消（不写评论、不挂 chip）。点背景同样取消（与 ConfirmModal 既有约定一致）。
  useEffect(() => {
    const onKey = (e: KeyboardEvent) => {
      if (e.key !== 'Escape') return
      e.preventDefault()
      onCancel()
    }
    document.addEventListener('keydown', onKey)
    return () => document.removeEventListener('keydown', onKey)
  }, [onCancel])

  const confirm = () => onConfirm(comment.trim())
  // 只有「按下与松开都在遮罩上」才算点背景取消 —— 在原文里拖选文字拖到卡片外松手
  // （click 的 target 会落在遮罩上）不能把用户刚写的评论一起丢掉。
  const downOnBackdrop = useRef(false)

  // 外层没有 onContextMenu 注释：父容器可能自己监听右键（终端面板的右键菜单），
  // 所以根节点显式 stopPropagation —— 弹窗内的右键不能把终端的菜单弹出来。
  return (
    <div
      className="modal-hint open"
      role="dialog"
      aria-modal="true"
      aria-label={t('selection.quoteDialogTitle')}
      data-quote-confirm-dialog="1"
      onContextMenu={(e) => e.stopPropagation()}
      onMouseDown={(e) => { downOnBackdrop.current = e.target === e.currentTarget }}
      onClick={(e) => { if (downOnBackdrop.current && e.target === e.currentTarget) onCancel() }}
    >
      <div className="card quote-confirm-card" onClick={(e) => e.stopPropagation()}>
        <div className="quote-confirm-head">
          <QuoteIcon size={13} className="quote-confirm-ico" />
          <span className="quote-confirm-title">{t('selection.quoteDialogTitle')}</span>
          <span className="quote-confirm-src">{sourceTitle}</span>
        </div>
        <div className="quote-confirm-text" tabIndex={0} data-quote-confirm-text="1">{text}</div>
        <textarea
          ref={inputRef}
          className="quote-confirm-comment"
          data-quote-confirm-input="1"
          rows={3}
          value={comment}
          onChange={(e) => setComment(e.target.value)}
          placeholder={t('composer.quote.commentPlaceholder')}
          onKeyDown={(e) => {
            if (e.key === 'Enter' && (e.metaKey || e.ctrlKey)) {
              e.preventDefault()
              confirm()
            }
          }}
        />
        <div className="quote-confirm-hint">{t('selection.quoteDialogHint')}</div>
        <div className="acts">
          <button type="button" className="btn" data-quote-confirm-cancel="1" onClick={onCancel}>
            {t('composer.quote.cancel')}
          </button>
          <button type="button" className="btn primary" data-quote-confirm-ok="1" onClick={confirm}>
            {t('selection.quoteConfirm')}
          </button>
        </div>
      </div>
    </div>
  )
}
