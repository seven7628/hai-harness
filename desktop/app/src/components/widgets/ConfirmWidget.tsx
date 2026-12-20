// ConfirmWidget.tsx —— `confirm` kind：两个按钮（是/否），`danger` 时否=危险色，
// `reason:true` 时允许读者在「否」下面附一行理由（协议 §2：`{"ok":false,"reason":"…"}`）。
//
// 为什么理由常驻而不是「选了否才出现」：这两个按钮**就是提交**（点一次即一条动作），
// 所以没有「先选再填再确认」的中间态。理由只在点「否」时被带上（点「是」时忽略）——
// 这一点写在 placeholder 里，不靠读者猜。
import { useEffect, useRef } from 'react'
import { useT } from '../../i18n'

export interface ConfirmWidgetProps {
  okLabel: string
  cancelLabel: string
  danger?: boolean
  /** 是否允许附理由（`spec.reason`）。 */
  reason?: boolean
  /** 理由输入框是否**常驻**（=`spec.reason`：点「否」时一起带上，不必两步）。 */
  reasonAlwaysOpen?: boolean
  pick: 'ok' | 'no' | null
  /** 已回答（重放出来的 `answered.data.ok`，审计 F2）：那颗按钮要留下「你选的」。
   *  **只有它**决定视觉留痕（data-answered / 「你选的」）；`pick` 只是本次草稿的
   *  aria-pressed，丢弃待发送条后不能继续把按钮画成已回答。 */
  answeredPick?: 'ok' | 'no' | null
  reasonText: string
  disabled?: boolean
  onPick(p: 'ok' | 'no'): void
  onReason(text: string): void
}

export function ConfirmWidget({
  okLabel,
  cancelLabel,
  danger,
  reason,
  pick,
  answeredPick,
  reasonText,
  reasonAlwaysOpen,
  disabled,
  onPick,
  onReason,
}: ConfirmWidgetProps) {
  const t = useT()
  const safeRef = useRef<HTMLButtonElement>(null)
  /* 默认焦点在**安全项**（审计 F7）：confirm 的两颗按钮都是「一次点击 = 一次动作」，
     焦点落在「删掉」上等于把回车键接到危险动作上。DOM 顺序保持「确定在前」（既有断言与
     习惯都按这个顺序读），所以用挂载时的一次 focus 表达「默认」。
     两个不接管的场合：① 读者正在输入控件里打字（抢焦点比默认焦点更糟）；
     ② 只读/已回答（没有可选的动作）。preventScroll 保证回放历史不跳滚动位置。 */
  useEffect(() => {
    const ae = document.activeElement as HTMLElement | null
    const typing = !!ae && (ae.tagName === 'INPUT' || ae.tagName === 'TEXTAREA' || ae.isContentEditable)
    if (typing || disabled || pick) return
    safeRef.current?.focus({ preventScroll: true })
    // 只在挂载时决定一次：之后读者点去哪儿是他自己的事。
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [])
  return (
    <>
      <div className="w-foot">
        <button
          type="button"
          // danger 上到**这一颗**（危险的是会被执行的那件事），不再是 accent 实心主 CTA。
          className={`w-btn${danger ? ' danger' : ' primary'}`}
          {...(danger ? { 'data-danger': '1' } : {})}
          {...(answeredPick === 'ok' ? { 'data-answered': '1' } : {})}
          aria-pressed={pick === 'ok'}
          disabled={disabled}
          onClick={() => onPick('ok')}
        >
          {okLabel}
          {answeredPick === 'ok' ? <span className="w-opt-ans">{t('widget.youPicked')}</span> : null}
        </button>
        <button
          type="button"
          ref={safeRef}
          // 安全项恒为中性 ghost（不穿 danger 色）；它是默认焦点。
          className="w-btn"
          data-default-focus="1"
          {...(answeredPick === 'no' ? { 'data-answered': '1' } : {})}
          aria-pressed={pick === 'no'}
          disabled={disabled}
          onClick={() => onPick('no')}
        >
          {cancelLabel}
          {answeredPick === 'no' ? <span className="w-opt-ans">{t('widget.youPicked')}</span> : null}
        </button>
      </div>
      {reason && reasonAlwaysOpen ? (
        <input
          className="w-input"
          value={reasonText}
          disabled={disabled}
          // 500 是协议 §2 的 form 字段值上限；确认理由同一条口径（不是新上限）。
          maxLength={500}
          placeholder={t('widget.reasonPlaceholder')}
          aria-label={t('widget.reasonAria')}
          onChange={(e) => onReason(e.target.value)}
        />
      ) : null}
    </>
  )
}
