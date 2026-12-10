// ChoiceWidget.tsx —— `choice` / `multi` 两种 kind 的选项组（同一份渲染，只差语义）。
//
// 为什么单选与多选共用一个组件：协议 §2 里两者的 `spec` 只差 `min/max`，渲染出来
// 也是一列同样的行；分成两个组件的结果是「多选少了一个 focus 环」这类只有一处修的分叉。
// 差别收在 `multi` 这一个布尔里：role、标记形状、方向键语义（单选 = 移动即选中）。
//
// 键盘（30-p0-spec §2：↑↓ + Enter）：选项是原生 <button>，Enter/Space 天生可用；
// 方向键按 radiogroup 的惯例在选项之间移动焦点 —— 单选时移动**即**选中（原生 radio 的
// 行为），多选只移动焦点（选中要显式按空格，否则一按方向键就多勾一项，用户没法浏览）。
import { useRef } from 'react'
import { useT } from '../../i18n'

/**
 * 选项的**渲染形态**：`id` 已经补齐（声明里没有 id 时由 `optionsOf` 用下标字符串填）。
 * 不直接用 `lib/widgetSpec.WidgetOption`：那个类型的 `id` 是可选的（协议 §2 的裁定），
 * 而渲染/回传两侧都必须有一个确定的 id —— 在这里把它补完，下游就不必到处判空。
 */
export interface ChoiceOption {
  id: string
  label: string
  detail?: string
  preview?: string
}

export interface ChoiceWidgetProps {
  options: readonly ChoiceOption[]
  multi?: boolean
  /** 已选 option id（单选 0/1 个，多选 0..n 个）。读者**还没提交**的草稿。 */
  selected: readonly string[]
  /** 已回答（重放出来的 `answered.data` 投影，审计 F2）：勾选态必须留在行上，
   *  而不是只剩下面那枚 chip。与 `selected` 分开：前者是「读者发出去的事实」，后者是草稿。 */
  answered?: readonly string[]
  disabled?: boolean
  onChange(ids: string[]): void
  /** 选项列的 aria-label（题目已由外层渲染，这里给屏幕阅读器一个分组名）。 */
  ariaLabel: string
}

export function ChoiceWidget({ options, multi, selected, answered, disabled, onChange, ariaLabel }: ChoiceWidgetProps) {
  const t = useT()
  const refs = useRef<(HTMLButtonElement | null)[]>([])

  const move = (from: number, delta: number) => {
    const n = options.length
    if (!n) return
    const next = (from + delta + n) % n
    refs.current[next]?.focus()
    if (!multi) onChange([options[next].id])
  }

  const onKeyDown = (e: React.KeyboardEvent<HTMLButtonElement>, i: number) => {
    if (e.metaKey || e.ctrlKey || e.altKey) return
    const n = options.length
    if (e.key === 'ArrowDown' || e.key === 'ArrowRight') {
      e.preventDefault()
      move(i, 1)
      return
    }
    if (e.key === 'ArrowUp' || e.key === 'ArrowLeft') {
      e.preventDefault()
      move(i, -1)
      return
    }
    if (e.key === 'Home' || e.key === 'End') {
      e.preventDefault()
      const to = e.key === 'Home' ? 0 : n - 1
      refs.current[to]?.focus()
      if (!multi) onChange([options[to].id])
    }
  }

  const toggle = (id: string) => {
    if (multi) onChange(selected.includes(id) ? selected.filter((x) => x !== id) : [...selected, id])
    else onChange([id])
  }

  return (
    <div
      className="w-opts"
      role={multi ? 'group' : 'radiogroup'}
      aria-label={ariaLabel}
    >
      {options.map((o, i) => {
        // answered 与 selected 都算「勾上」：前者跨刷新/重挂（来自消息重放），后者是本次草稿。
        const wasAnswered = !!answered?.includes(o.id)
        const on = wasAnswered || selected.includes(o.id)
        return (
          <button
            type="button"
            key={o.id}
            ref={(el) => { refs.current[i] = el }}
            className="w-opt"
            {...(multi ? { 'data-multi': '1' } : {})}
            {...(wasAnswered ? { 'data-answered': '1' } : {})}
            role={multi ? 'checkbox' : 'radio'}
            aria-checked={on}
            disabled={disabled}
            // 单选组用 roving tabindex（原生 radiogroup 的习惯）：整组只占一个 Tab 位，
            // 否则 8 个选项要按 8 次 Tab 才能走到提交按钮。
            tabIndex={multi ? 0 : (on || (selected.length === 0 && i === 0) ? 0 : -1)}
            onClick={() => toggle(o.id)}
            onKeyDown={(e) => onKeyDown(e, i)}
          >
            <span className="w-mark" aria-hidden="true" />
            <span className="w-opt-body">
              <span className="w-opt-lab">{o.label}</span>
              {/* 「你选的」——已回答的第二重编码（颜色之外的文字），见 widgets.css 的同段注释。 */}
              {wasAnswered ? <span className="w-opt-ans">{t('widget.youPicked')}</span> : null}
              {o.detail ? <span className="w-opt-detail">{o.detail}</span> : null}
              {/* 预览是「必须看见才能选」的并排内容（协议 §2 保留了 ask_user 的这个能力）：
                  原生组件里没有并排第二列的空间，就地展开在选项下面，仍是纯文本 pre。 */}
              {on && o.preview ? <pre className="w-opt-preview">{o.preview}</pre> : null}
            </span>
          </button>
        )
      })}
    </div>
  )
}
