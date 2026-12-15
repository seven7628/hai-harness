// interactive.tsx —— S3 的 8 个交互原语（能点的那一层）。
//
// 为什么单独一个文件（不是塞进 registry.ts）：registry 是**纯数据 + createElement** 的
// 声明表（.ts，没有 JSX），而这一层需要 hooks（本地态、useId、context）。有状态的组件
// 从 S3 起就该进 .tsx —— 往声明表里长状态，最后会变成「注册表里有一半是组件」。
//
// 语义（docs/agentic-ui/40-blocks.md §7，先定死再实现）：
//   1. **只有 Button 出站**。7 个输入控件（Input/Textarea/Select/Checkbox/Radio/Slider/
//      Switch）的打字、拖动、勾选**只改本地态**（协议 §6：不持久、不回传）。它们连
//      `stage` 都不 import —— 让输入控件自己发消息，等于给模型开一条读者看不见的信道。
//   2. `Button` 的 `submit:"own"` 只发自己的 `payload`；`submit:"collect"` 把**同一棵树**里
//      所有带 `name` 的控件的当前值收集成 `data`（键 = `name`，见 ctx.ts 的 collectValues）。
//   3. `interactive=false`（只读面）= 控件 `disabled` + 点击不 stage + 不出现 pointer 光标。
//      不是「看起来能点、点了没反应」—— 那正是 S1 拒绝在只读面画块树的理由。
//
// 无障碍（每一条都是硬要求，e2e 逐条钉）：
//   · Button 用**原生** `<button>`（Tab 可达、Enter/Space 各触发一次 click）；
//   · Slider = `role=slider` + `aria-valuenow/min/max`（值随拖动更新 —— 静态 aria 会说谎）；
//   · Switch = `role=switch` + `aria-checked`（真值只有一处：state → DOM 属性）；
//   · Radio = `role=radiogroup` + 每个选项 `aria-checked`（组名由 `label` 提供，缺省用 t()）；
//   · Input/Textarea/Select 必须有 `<label>` 关联（`htmlFor` + `useId`，不是占位符冒充标签）。
//
// 样式：只用设计 token（blocks.css 的 .blk-* 类），不接受任何 style/width/color prop。
import { useId, useState } from 'react'
import { useT } from '../../i18n'
import { collectValues, useBlockTree } from './ctx'

const str = (v: unknown): string => (typeof v === 'string' ? v : '')
const num = (v: unknown, dflt: number): number => (typeof v === 'number' && Number.isFinite(v) ? v : dflt)

/** `[[value,label],…]` 的窄化（校验已过；这里只做防御性读取，不重写规则）。 */
function optionPairs(v: unknown): [string, string][] {
  if (!Array.isArray(v)) return []
  return v.filter((p): p is [string, string] => Array.isArray(p) && p.length === 2 && typeof p[0] === 'string' && typeof p[1] === 'string')
}

/** 控件的 `name` 相关属性：没有 name 就不带（空 name 会让 collect 里出现空键）。 */
function nameAttrs(name: string, kind: string): Record<string, string> {
  return name ? { 'data-blk-name': name, 'data-blk-kind': kind } : { 'data-blk-kind': kind }
}

/** 收集值的一行人类可读形式（待发送条的默认正文用它；编辑即与 data 脱钩，协议 §7）。 */
function collectLines(data: Record<string, unknown>): string {
  return Object.keys(data)
    .map((k) => `${k}: ${String(data[k])}`)
    .join('\n')
}

// ─────────────────────────── Button ───────────────────────────

export function ButtonView({ props }: { props: Record<string, unknown> }) {
  const { interactive, stage, rootRef } = useBlockTree()
  const label = str(props.label)
  const actionId = str(props.action)
  const collect = props.submit === 'collect'
  const variant = props.variant === 'primary' || props.variant === 'danger' ? props.variant : 'secondary'
  const payload = props.payload !== null && typeof props.payload === 'object' && !Array.isArray(props.payload)
    ? (props.payload as Record<string, unknown>)
    : undefined

  const onClick = () => {
    // 双保险：`disabled` 已经挡住原生 click，这里再判一次（程序化 click / 未来换标签）。
    if (!interactive || !actionId) return
    const data = collect ? collectValues(rootRef.current) : payload
    const body = collect ? [label, collectLines(data as Record<string, unknown>)].filter(Boolean).join('\n') : label
    stage({ action: actionId, data, text: body })
  }

  return (
    <button
      type="button"
      className="blk-btn"
      data-variant={variant}
      data-blk-action={actionId}
      disabled={!interactive}
      onClick={onClick}
    >
      {label}
    </button>
  )
}

// ─────────────────────────── 文本类 ───────────────────────────

function FieldLabel({ htmlFor, text }: { htmlFor: string; text: string }) {
  return (
    <label className="blk-field-label" htmlFor={htmlFor}>
      {text}
    </label>
  )
}

export function InputView({ props }: { props: Record<string, unknown> }) {
  const { interactive } = useBlockTree()
  const id = useId()
  const label = str(props.label)
  return (
    <div className="blk-field">
      <FieldLabel htmlFor={id} text={label} />
      <input
        id={id}
        className="blk-input"
        type="text"
        defaultValue={str(props.value)}
        placeholder={str(props.placeholder)}
        disabled={!interactive}
        {...nameAttrs(str(props.name), 'text')}
      />
    </div>
  )
}

export function TextareaView({ props }: { props: Record<string, unknown> }) {
  const { interactive } = useBlockTree()
  const id = useId()
  const label = str(props.label)
  const rows = Math.min(8, Math.max(2, Math.round(num(props.rows, 3))))
  return (
    <div className="blk-field">
      <FieldLabel htmlFor={id} text={label} />
      <textarea
        id={id}
        className="blk-input blk-textarea"
        rows={rows}
        defaultValue={str(props.value)}
        placeholder={str(props.placeholder)}
        disabled={!interactive}
        {...nameAttrs(str(props.name), 'textarea')}
      />
    </div>
  )
}

export function SelectView({ props }: { props: Record<string, unknown> }) {
  const { interactive } = useBlockTree()
  const id = useId()
  const label = str(props.label)
  const opts = optionPairs(props.options)
  const current = str(props.value) || (opts[0]?.[0] ?? '')
  return (
    <div className="blk-field">
      <FieldLabel htmlFor={id} text={label} />
      <select
        id={id}
        className="blk-input blk-select"
        defaultValue={current}
        disabled={!interactive}
        {...nameAttrs(str(props.name), 'select')}
      >
        {opts.map(([value, text]) => (
          <option key={value} value={value}>
            {text}
          </option>
        ))}
      </select>
    </div>
  )
}

// ─────────────────────────── 勾选类 ───────────────────────────

export function CheckboxView({ props }: { props: Record<string, unknown> }) {
  const { interactive } = useBlockTree()
  const label = str(props.label)
  return (
    <label className="blk-check">
      <input
        type="checkbox"
        className="blk-check-input"
        defaultChecked={props.checked === true}
        disabled={!interactive}
        {...nameAttrs(str(props.name), 'checkbox')}
      />
      <span className="blk-check-label">{label}</span>
    </label>
  )
}

/**
 * Switch：`role="switch"` 的**按钮**（不是 checkbox）。
 *
 * 为什么不用 `<input type=checkbox role=switch>`：原生 checkbox 的 checked 是 DOM 真相，
 * 而 `aria-checked` 必须另存一份 —— 两份状态一旦不同步，读屏念的就是错的。用 state 驱动
 * 一处真值（`aria-checked` 与视觉都由它算），`collect` 也从同一个属性读（ctx.collectValues）。
 */
export function SwitchView({ props }: { props: Record<string, unknown> }) {
  const { interactive } = useBlockTree()
  const label = str(props.label)
  const name = str(props.name)
  const [on, setOn] = useState(props.checked === true)
  return (
    <div className="blk-switch-row">
      <button
        type="button"
        role="switch"
        aria-checked={on}
        aria-label={label}
        className="blk-switch"
        data-on={on ? '1' : '0'}
        disabled={!interactive}
        onClick={() => setOn((v) => !v)}
        {...nameAttrs(name, 'switch')}
      >
        <span className="blk-switch-knob" aria-hidden="true" />
      </button>
      <span className="blk-switch-label">{label}</span>
    </div>
  )
}

/**
 * Radio 组：`role=radiogroup` + 每个选项 `aria-checked`。
 *
 * `name` 必填（校验层已拒）：没有组名的单选 = N 个互不相关的复选框。DOM 的 `name` 属性
 * 还要带**树 id 前缀** —— 同一页可能同时挂着两棵块树（主会话 + 只读面），同名的原生
 * radio 会被浏览器当成同一组，点一棵树会取消另一棵树的选择。
 */
export function RadioView({ props }: { props: Record<string, unknown> }) {
  const { interactive, treeId } = useBlockTree()
  const t = useT()
  const group = str(props.name)
  const label = str(props.label)
  const opts = optionPairs(props.options)
  const [picked, setPicked] = useState(() => str(props.value) || (opts[0]?.[0] ?? ''))
  const domName = `blk-radio-${treeId || 'x'}-${group || 'g'}`
  return (
    // 两层是刻意的：**块根**（a11y 的统一展开点，刻意无角色）外面一层，ARIA 的组语义在
    // 里面一层。合成一层会让「块根刻意无角色」这条纪律（a11y.ts / test-block-spec 的反向
    // 钉子）与「组必须有 role=radiogroup」互相打架，而两者都必须在。
    <div className="blk-radio">
      <div className="blk-radio-group" role="radiogroup" aria-label={label || t('blocks.a11y.radiogroup')} data-blk-name-group={group}>
        {opts.map(([value, text]) => (
          <label className="blk-radio-opt" key={value}>
            <input
              type="radio"
              className="blk-radio-input"
              name={domName}
              value={value}
              checked={picked === value}
              aria-checked={picked === value}
              disabled={!interactive}
              onChange={() => setPicked(value)}
              {...nameAttrs(group, 'radio')}
            />
            <span className="blk-radio-label">{text}</span>
          </label>
        ))}
      </div>
    </div>
  )
}

/**
 * Slider：原生 `input[type=range]` + `role=slider` + `aria-valuenow/min/max`。
 *
 * 值走 state（不是 defaultValue）：`aria-valuenow` 必须随拖动更新 —— 写死的 aria 比不写
 * 更糟（读屏会把「50」当成永远的值）。数值另一端由 `<output>` 显示，读者看得见。
 */
export function SliderView({ props }: { props: Record<string, unknown> }) {
  const { interactive } = useBlockTree()
  const id = useId()
  const label = str(props.label)
  const min = Math.round(num(props.min, 0))
  const max = Math.round(num(props.max, 100))
  const step = Math.max(1, Math.round(num(props.step, 1)))
  const fallback = Math.min(max, Math.max(min, Math.round(num(props.value, min))))
  const [value, setValue] = useState(fallback)
  return (
    <div className="blk-field">
      <div className="blk-slider-hd">
        <label className="blk-field-label" htmlFor={id}>
          {label}
        </label>
        <output className="blk-slider-out" htmlFor={id}>
          {value}
        </output>
      </div>
      <input
        id={id}
        className="blk-input blk-slider"
        type="range"
        role="slider"
        min={min}
        max={max}
        step={step}
        value={value}
        aria-valuenow={value}
        aria-valuemin={min}
        aria-valuemax={max}
        aria-label={label}
        disabled={!interactive}
        onChange={(e) => setValue(Number(e.target.value))}
        {...nameAttrs(str(props.name), 'slider')}
      />
    </div>
  )
}
