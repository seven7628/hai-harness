import { useCallback, useEffect, useId, useLayoutEffect, useRef, useState, type CSSProperties, type ReactNode } from 'react'
import { createPortal } from 'react-dom'
import { useT } from '../../i18n'
import { collapsePlan } from '../../lib/collapse'
import './collapse.css'

// 消息正文的「超长限高 + 查看完整详情」壳：会话页的用户块与 Hub 的单聊/群聊共用。
//
// 为什么是壳而不是改正文：Markdown / 用户块都是全局组件（叙述区、文件预览、产物
// 弹窗都在用），「这条消息太长要收起来」只是**消息区**的产品口径，不能下沉成全局
// 语义。这里只包一层，正文仍是调用方给的那棵树。
//
// 五个刻意的取舍：
//   · 折叠判定只看**真实布局高度**（ResizeObserver 观察未裁剪的内层），不按字符数
//     猜：一段 3 行的表格/代码块可能比 40 行短句还高，图片和 iframe 还是晚到的高度。
//   · 行数口径按元素**自身的 computed line-height** 换算（见 lib/collapse.ts）：字号
//     缩放、手机窄列、各面不同的行高都不需要第二套阈值。
//   · streaming 时不折叠：流式每来一个 token 高度就变，折叠/展开会跟着抽搐。
//   · 折叠只裁**视觉**（overflow + mask），DOM 里仍是全文：选中复制、Ctrl-F、读屏
//     都还拿得到没显示的那几行 —— 「收起」不是「丢掉」。
//   · 折叠用 mask 渐隐而不是渐变遮罩块：气泡底色是 --hub-user-bubble / --user-bubble，
//     纸底是 --bg —— 遮罩块要么选错色，要么每个调用点再覆盖一次变量。

/** 对话框内可 Tab 到的元素（iframe = visual-ui 的 html 预览，也要进环）。 */
const FOCUSABLE = [
  'a[href]',
  'button:not([disabled])',
  'input:not([disabled])',
  'select:not([disabled])',
  'textarea:not([disabled])',
  'iframe',
  '[tabindex]:not([tabindex="-1"])',
].join(',')

/** 行高探针：优先取**真正承载行盒**的块级元素（p/li/…），而不是外壳 —— 外壳的
 *  line-height 可能是继承值，与正文规则不一定一致（会话页 `.rt-turn .md p` 会另给
 *  一个行高，两套皮肤下谁赢取决于样式表顺序）。一个都找不到时退回元素自身的值。 */
const LINE_PROBE = 'p, li, blockquote, h1, h2, h3, h4, pre, td'

function lineHeightOf(el: HTMLElement): number {
  const probe = el.querySelector<HTMLElement>(LINE_PROBE) ?? el
  const cs = getComputedStyle(probe)
  const lh = parseFloat(cs.lineHeight)
  if (Number.isFinite(lh) && lh > 0) return lh
  const fs = parseFloat(cs.fontSize)
  return (Number.isFinite(fs) && fs > 0 ? fs : 14) * 1.6
}

/** 渐隐高度：按行折时 1.5 行（8 行的块里糊掉最后一行半就够），按像素折沿用 56px。 */
function fadePx(lineHeight: number, byLines: boolean): number {
  if (!byLines) return 56
  return Math.min(56, Math.max(24, Math.round(lineHeight * 1.5)))
}

export interface CollapsibleBodyProps {
  children: ReactNode
  /** 完整内容（弹窗正文）。缺省 = 同一份 children 再渲染一次；
   *  流式正文要显式给一份**不带 streaming** 的，否则弹窗里会出现流式骨架。 */
  full?: ReactNode
  /** 收起时最多展示的**行数**（按元素自身的 line-height 换算成 px）。用户输入走这条。 */
  maxLines?: number
  /** 收起时的高度上限（px）。智能体长回答走这条（沿用固定值，不按行）。 */
  maxHeightPx?: number
  /** 至少还要藏几行才值得折（防「只藏 1 行」的按钮）。默认 0 = 只要超就折。 */
  minExtraLines?: number
  /** 流式增长中：不折叠（高度每帧都在变），也不测量。 */
  streaming?: boolean
  className?: string
  /** 弹窗正文容器的附加 class（例如用户输入要 .cm-pre 保留单个换行）。 */
  fullClassName?: string
  /** 触发按钮的无障碍名字（作者名）：一屏有多条折叠消息时能分清是哪一条。 */
  ariaLabel?: string
}

export default function CollapsibleBody({
  children,
  full,
  maxLines,
  maxHeightPx,
  minExtraLines = 0,
  streaming = false,
  className = '',
  fullClassName = '',
  ariaLabel,
}: CollapsibleBodyProps) {
  const t = useT()
  const innerRef = useRef<HTMLDivElement | null>(null)
  const triggerRef = useRef<HTMLButtonElement | null>(null)
  const dialogRef = useRef<HTMLDivElement | null>(null)
  const closeRef = useRef<HTMLButtonElement | null>(null)
  const [plan, setPlan] = useState({ limit: 0, fade: 56, collapse: false })
  const [open, setOpen] = useState(false)
  const titleId = useId()

  const measure = useCallback(() => {
    const el = innerRef.current
    if (!el) return
    const height = el.getBoundingClientRect().height
    const byLines = typeof maxLines === 'number' && maxLines > 0
    const lh = lineHeightOf(el)
    const next = byLines
      ? { ...collapsePlan(height, lh, maxLines, minExtraLines), fade: fadePx(lh, true) }
      : {
        limit: typeof maxHeightPx === 'number' && maxHeightPx > 0 ? maxHeightPx : 0,
        collapse: typeof maxHeightPx === 'number' && maxHeightPx > 0 && height > maxHeightPx,
        fade: fadePx(lh, false),
      }
    // 同一个结果不 setState：ResizeObserver 会在滚动/动画里反复回调，别让父级重渲染。
    setPlan((prev) => (
      prev.limit === next.limit && prev.collapse === next.collapse && prev.fade === next.fade ? prev : next
    ))
  }, [maxLines, maxHeightPx, minExtraLines])

  // 量「未裁剪的内层」：外层折叠后高度被钉在阈值上，内层仍是真实内容高度，
  // 所以图片晚加载、字体晚就位、iframe 探针上报、宽度变化（右栏挤压）都还能
  // 把折叠态修正过来。
  useLayoutEffect(() => {
    if (streaming) return
    measure()
    const el = innerRef.current
    if (!el || typeof ResizeObserver === 'undefined') return
    const ro = new ResizeObserver(measure)
    ro.observe(el)
    return () => ro.disconnect()
  }, [measure, streaming])

  const collapsed = !streaming && plan.collapse

  // 打开：锁背景滚动 + 聚焦关闭按钮 + Esc 关闭 + Tab 环不外逃；关闭：焦点回触发按钮。
  useEffect(() => {
    if (!open) return
    const root = document.documentElement
    const prevOverflow = root.style.overflow
    // 关闭时要回到的那个按钮：在 effect 体里取一次（cleanup 里读 ref 会拿到已变化的节点）。
    const returnTo = triggerRef.current
    root.style.overflow = 'hidden'
    closeRef.current?.focus()
    const onKey = (e: KeyboardEvent) => {
      if (e.key === 'Escape') {
        e.preventDefault()
        e.stopPropagation()
        setOpen(false)
        return
      }
      if (e.key !== 'Tab') return
      const dialog = dialogRef.current
      if (!dialog) return
      const items = focusablesIn(dialog)
      if (items.length === 0) {
        e.preventDefault()
        dialog.focus()
        return
      }
      const first = items[0]
      const last = items[items.length - 1]
      const active = document.activeElement
      const inside = active instanceof Node && dialog.contains(active)
      if (e.shiftKey && (!inside || active === first)) {
        e.preventDefault()
        last.focus()
      } else if (!e.shiftKey && (!inside || active === last)) {
        e.preventDefault()
        first.focus()
      }
    }
    // Tab 环的第二道闸：正文里有 html 预览的 iframe，焦点进了子文档后 Tab 就不再经过
    // 本文档的 keydown（浏览器直接跳到 iframe 之后的下一个节点）。所以再加一条 focusin：
    // 焦点一旦落到对话框外就拉回关闭按钮 —— 键盘用户不会「掉」到背景里。
    const onFocusIn = (e: FocusEvent) => {
      const dialog = dialogRef.current
      if (!dialog) return
      if (e.target instanceof Node && dialog.contains(e.target)) return
      closeRef.current?.focus()
    }
    // capture：宿主自己也有 window 级 keydown（Hub 的 Esc 关面板、会话页的 Esc 收起），
    // 先吃这一层。
    document.addEventListener('keydown', onKey, true)
    document.addEventListener('focusin', onFocusIn, true)
    return () => {
      root.style.overflow = prevOverflow
      document.removeEventListener('keydown', onKey, true)
      document.removeEventListener('focusin', onFocusIn, true)
      // 先把监听摘干净再回焦，否则这条 focusin 会把自己拉回关闭按钮。
      if (returnTo && document.documentElement.contains(returnTo)) returnTo.focus()
    }
  }, [open])

  return (
    <div className={`cm${className ? ` ${className}` : ''}${collapsed ? ' cm-collapsed' : ''}`}>
      <div
        className={`cm-clip${collapsed ? ' is-clipped' : ''}`}
        style={collapsed
          ? ({ maxHeight: plan.limit, '--cm-fade': `${plan.fade}px` } as CSSProperties)
          : undefined}
      >
        <div className="cm-inner" ref={innerRef}>
          {children}
        </div>
      </div>
      {collapsed ? (
        <div className="cm-more">
          <button
            ref={triggerRef}
            type="button"
            className="cm-more-btn"
            aria-haspopup="dialog"
            aria-label={ariaLabel ? t('collapse.moreFor').replace('{name}', ariaLabel) : undefined}
            onClick={() => setOpen(true)}
          >
            {t('collapse.more')}
          </button>
        </div>
      ) : null}
      {open
        ? createPortal(
            <div
              className="cm-scrim"
              role="presentation"
              onClick={(e) => {
                if (e.target === e.currentTarget) setOpen(false)
              }}
            >
              <div
                ref={dialogRef}
                className="cm-dialog"
                role="dialog"
                aria-modal="true"
                aria-labelledby={titleId}
                tabIndex={-1}
                onClick={(e) => e.stopPropagation()}
              >
                <header className="cm-dialog-head">
                  <h2 id={titleId} className="cm-dialog-title">{t('collapse.title')}</h2>
                  {ariaLabel ? <span className="cm-dialog-sub">{ariaLabel}</span> : null}
                  <button
                    ref={closeRef}
                    type="button"
                    className="cm-dialog-close"
                    aria-label={t('collapse.close')}
                    title={t('collapse.close')}
                    onClick={() => setOpen(false)}
                  >
                    <span aria-hidden="true">✕</span>
                  </button>
                </header>
                <div className={`cm-dialog-body${fullClassName ? ` ${fullClassName}` : ''}`}>
                  {full ?? children}
                </div>
              </div>
            </div>,
            document.body,
          )
        : null}
    </div>
  )
}

function focusablesIn(root: HTMLElement): HTMLElement[] {
  // offsetParent 过滤掉 display:none 的（例如 html 预览切到「源码」后的 iframe 壳）。
  return Array.from(root.querySelectorAll<HTMLElement>(FOCUSABLE)).filter((el) => el.offsetParent !== null)
}
