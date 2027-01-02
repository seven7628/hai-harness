// SelectionMenu —— 会话页「选中文本 → 右键：复制 / 引用到会话」。
//
// 只接管**会话正文**里的右键（容器带 `data-quote-scope`，见 Narrative 的根节点）：
//   · 输入框/可编辑区一律放行系统菜单 —— 粘贴/拼写/lookup 是那里的必需功能；
//   · 侧栏、工具栏、产物页不接管（那里的右键有自己的含义）。
// 判据与文本规整都在 lib/selectionQuote.ts（纯函数，有单测），这里只做 DOM 交互：
// 记下右键那一刻的选区（菜单弹出后 getSelection 可能已变），菜单关闭时清掉。
//
// 「引用到会话」走的是插件面板同一条通道：`emitUI('composer_quote', …)` → Composer 插进
// **当前草稿**并挂一枚可删的来源 chip，**绝不自动发送**（09-agent-bridge D7 的同一条红线）。
//
// 二次弹窗（QuoteConfirmModal）：点「引用到会话」先弹窗让用户写评论，确认后才挂进
// Composer；Composer 里的 chip 仍可再点开修改评论（同一份对象）。取消/关闭 = 什么都没发生。
import { useEffect, useRef, useState } from 'react'
import { emitUI } from '../lib/uiBus'
import { copyText } from '../lib/clipboard'
import { markdownFromFragment, planSelectionQuote, shouldOfferSelectionMenu } from '../lib/selectionQuote'
import { useAppStore } from '../store/useAppStore'
import { useT } from '../i18n'
import QuoteConfirmModal from './QuoteConfirmModal'

interface Pos {
  x: number
  y: number
  /** 选区原文（规整前）。 */
  text: string
  /** 右键那一刻的选中区间：复制时据此把 DOM 反推回 Markdown（选区在菜单弹出后可能已丢）。 */
  range: Range | null
}

/** 「引用到会话」的二次弹窗草稿：选区规整后的正文 + 来源（确认后才投 composer_quote）。 */
interface PendingQuote {
  text: string
  sourceId: string
  sourceTitle: string
}

/** 右键位置是否落在可编辑区（input/textarea/contenteditable）。 */
function isEditableTarget(el: Element | null): boolean {
  if (!el) return false
  const tag = el.tagName
  if (tag === 'INPUT' || tag === 'TEXTAREA' || tag === 'SELECT') return true
  if (el instanceof HTMLElement && el.isContentEditable) return true
  return !!el.closest('[contenteditable="true"]')
}

/** 右键位置是否在允许引用的容器里（会话正文）。 */
function isInQuoteScope(el: Element | null): boolean {
  return !!el?.closest('[data-quote-scope]')
}

export default function SelectionMenu() {
  const t = useT()
  const showToast = useAppStore((s) => s.showToast)
  const [pos, setPos] = useState<Pos | null>(null)
  const [pending, setPending] = useState<PendingQuote | null>(null)
  // 弹窗开着时不再接受新的右键菜单（ref 是为了让 [] 依赖的监听器读到最新值）。
  const pendingRef = useRef<PendingQuote | null>(null)
  pendingRef.current = pending
  const menuRef = useRef<HTMLDivElement | null>(null)

  useEffect(() => {
    const onContextMenu = (e: MouseEvent) => {
      if (pendingRef.current) return
      const target = e.target instanceof Element ? e.target : null
      const selection = window.getSelection()?.toString() ?? ''
      if (!shouldOfferSelectionMenu({
        selection,
        inScope: isInQuoteScope(target),
        editable: isEditableTarget(target),
      })) {
        // 不接管：让系统菜单照常出现（也顺手关掉我们自己的）。
        setPos(null)
        return
      }
      e.preventDefault()
      const text = selection
      const sel = window.getSelection()
      // 取**第一段**区间就够了：多段选区的 Markdown 还原没有可靠写法（中间可能跨块），
      // 引用/复制的正文本来就该是一段连续内容。
      const range = sel && sel.rangeCount > 0 ? sel.getRangeAt(0).cloneRange() : null
      // 贴边右击时把菜单翻到指针左上方，别跑出窗口。
      const w = 186
      const h = 84
      setPos({
        x: Math.min(e.clientX, window.innerWidth - w - 8),
        y: Math.min(e.clientY, window.innerHeight - h - 8),
        text,
        range,
      })
    }
    const onDown = (e: MouseEvent) => {
      if (menuRef.current && e.target instanceof Node && menuRef.current.contains(e.target)) return
      setPos(null)
    }
    const onKey = (e: KeyboardEvent) => { if (e.key === 'Escape') setPos(null) }
    document.addEventListener('contextmenu', onContextMenu)
    document.addEventListener('mousedown', onDown, true)
    document.addEventListener('keydown', onKey, true)
    return () => {
      document.removeEventListener('contextmenu', onContextMenu)
      document.removeEventListener('mousedown', onDown, true)
      document.removeEventListener('keydown', onKey, true)
    }
  }, [])

  // 复制：把选区**反推回 Markdown**（会话正文就是 Markdown 流式输出，扁平文字会把加粗/
  // 列表/代码围栏全丢掉）。同时带一份 text/html：散文场景（Word/邮件）粘进去还是富文本，
  // 纯文本场景（编辑器/另一个对话）得到的是 Markdown。两条都失败再退回纯文本。
  const copy = async () => {
    if (!pos) return
    const plan = planSelectionQuote(pos.text)
    const range = pos.range
    setPos(null)
    if (!plan.ok) {
      showToast(t('selection.tooLarge'), 'error')
      return
    }
    let md = ''
    let html = ''
    if (range) {
      try {
        const frag = range.cloneContents()
        md = markdownFromFragment(frag as unknown as { nodeType: number; childNodes?: ArrayLike<never> })
        const div = document.createElement('div')
        div.appendChild(range.cloneContents())
        html = div.innerHTML
      } catch { /* 选区已失效：下面退回纯文本 */ }
    }
    const plain = md || plan.text
    const writeRich = async (): Promise<boolean> => {
      const nav = navigator.clipboard as Clipboard | undefined
      if (!nav?.write || typeof ClipboardItem === 'undefined' || !html) return false
      try {
        await nav.write([new ClipboardItem({
          'text/plain': new Blob([plain], { type: 'text/plain' }),
          'text/html': new Blob([html], { type: 'text/html' }),
        })])
        return true
      } catch {
        return false
      }
    }
    const ok = (await writeRich()) || (await copyText(plain))
    showToast(ok ? (md ? t('selection.copiedMarkdown') : t('selection.copied')) : t('selection.copyFailed'), ok ? 'ok' : 'error')
  }

  // 「引用到会话」→ 先开二次弹窗写评论（用户 2027-01 建议），确认后才真的投递。
  const quote = () => {
    if (!pos) return
    const plan = planSelectionQuote(pos.text)
    setPos(null)
    if (!plan.ok) {
      showToast(t('selection.tooLarge'), 'error')
      return
    }
    setPending({ text: plan.text, sourceId: 'chat-selection', sourceTitle: t('selection.quoteSource') })
  }

  const confirmQuote = (comment: string) => {
    const q = pending
    setPending(null)
    if (!q) return
    // 与插件面板引用同一条通道：插进草稿 + 来源 chip（带评论），不自动发送。
    emitUI('composer_quote', {
      text: q.text,
      ...(comment ? { comment } : {}),
      source: { id: q.sourceId, title: q.sourceTitle },
    })
    showToast(t('selection.quoted'), 'ok')
    // 确认后把焦点还给输入框（Composer 的 quoteRef 在同一帧里也会 focus，双保险）。
    requestAnimationFrame(() => document.querySelector<HTMLTextAreaElement>('textarea.input')?.focus())
  }

  const cancelQuote = () => {
    setPending(null)
    requestAnimationFrame(() => document.querySelector<HTMLTextAreaElement>('textarea.input')?.focus())
  }

  return (
    <>
      {pos && (
        <div
          ref={menuRef}
          className="ctx-menu selection-menu"
          style={{ left: pos.x, top: pos.y }}
          role="menu"
          data-selection-menu="1"
        >
          <button className="ctx-item" role="menuitem" data-sel-copy="1" onClick={() => void copy()}>
            {t('selection.copy')}
          </button>
          <button className="ctx-item" role="menuitem" data-sel-quote="1" onClick={quote}>
            {t('selection.quote')}
          </button>
        </div>
      )}
      {pending && (
        <QuoteConfirmModal
          text={pending.text}
          sourceTitle={pending.sourceTitle}
          onCancel={cancelQuote}
          onConfirm={confirmQuote}
        />
      )}
    </>
  )
}
