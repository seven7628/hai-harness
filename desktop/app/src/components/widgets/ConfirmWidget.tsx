// ConfirmWidget.tsx —— `confirm` kind：两个按钮（是/否），`danger` 时否=危险色，
// `reason:true` 时允许读者在「否」下面附一行理由（协议 §2：`{"ok":false,"reason":"…"}`）。
//
// 为什么理由常驻而不是「选了否才出现」：这两个按钮**就是提交**（点一次即一条动作），
// 所以没有「先选再填再确认」的中间态。理由只在点「否」时被带上（点「是」时忽略）——
// 这一点写在 placeholder 里，不靠读者猜。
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
  reasonText,
  reasonAlwaysOpen,
  disabled,
  onPick,
  onReason,
}: ConfirmWidgetProps) {
  const t = useT()
  return (
    <>
      <div className="w-foot">
        <button
          type="button"
          className="w-btn primary"
          aria-pressed={pick === 'ok'}
          disabled={disabled}
          onClick={() => onPick('ok')}
        >
          {okLabel}
        </button>
        <button
          type="button"
          // danger 只上到「否」这一颗：危险的是那件事，不是这个对话框。
          className={`w-btn${danger ? ' danger' : ''}`}
          aria-pressed={pick === 'no'}
          disabled={disabled}
          onClick={() => onPick('no')}
        >
          {cancelLabel}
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
