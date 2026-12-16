// WidgetBlock.tsx —— ```hai-ui 围栏渲染成的原生组件（协议 §4 载体 B）。
//
// ## 它**不是**一次工具调用
// 通道 ② 的红线（协议 §1）：读者的任何交互都只能进「待发送条」，**绝不推进回合**。
// 所以这个组件里没有任何 `ask()` / `answer_question` / 网络调用 —— 唯一的出口是
// `host.stageWidgetAction(...)`（宿主 seam），由读者自己按「发送」。
//
// ## 状态三分（见 widgets/widgetState.ts 的长注释）
//   · 已回答（重放消息块，跨刷新）→ `answered` prop / WidgetStateContext
//   · 待发送（在条上等读者）→ 运行期信号 `pending`
//   · 只读（子 agent 转录 / Hub / 任务结果 / 手机）→ `interactive === false`
// 三者任一成立都禁用交互，但**文案不同**：「已发送」「待发送」「只读」是三种不同的
// 事实，用同一句话概括会让读者以为自己的动作丢了。
//
// ## 校验不在这里
// 声明已经过 `lib/widgetSpec.parseHaiUiBlock`（W1，唯一词表）。这里只做**窄化读取**，
// 不重写任何上限/形状判断 —— 两套校验器漂移一次就是「工具收了、组件渲染不了」。
import { useMemo, useState } from 'react'
import { DEFAULT_SUBMIT_LABEL, type ComponentSpec } from '../../lib/widgetSpec'
import { useHostCapabilities, useHostPanelsActions } from '../../host/panels'
import { useT } from '../../i18n'
import { ChoiceWidget } from './ChoiceWidget'
import { ConfirmWidget } from './ConfirmWidget'
import { useWidgetInstanceState } from './widgetStateContext'
import { fieldsOf, optionsOf, useWidgetRuntime } from './widgetState'
import './widgets.css'

export interface WidgetBlockProps {
  /** 已校验的组件声明（`parseHaiUiBlock` 的 value）。 */
  spec: ComponentSpec
  /** 实例 id（`hai-ui` 的 `id`，缺省由 `deriveWidgetId` 派生）。 */
  instanceId: string
  /** 归属会话：回传时校验「就是当前活跃会话」，也是运行期信号的键。 */
  sessionId?: string
  /** 消息块 id（来源定位：待发送条上写「来自哪一块」）。 */
  blockId?: string
  /** 只有主会话助手段是 true（协议 §10）；缺省 = 只读。 */
  interactive: boolean
  /** 重放出来的回答（`deriveWidgetState`）；缺省时读 context / 运行期信号。 */
  answered?: { action: string; data?: unknown }
}

export function WidgetBlock({
  spec,
  instanceId,
  sessionId,
  blockId,
  interactive,
  answered: answeredProp,
}: WidgetBlockProps) {
  const t = useT()
  const host = useHostPanelsActions()
  const caps = useHostCapabilities()
  const replayed = useWidgetInstanceState(instanceId)
  const runtime = useWidgetRuntime(sessionId, instanceId)
  const answered = answeredProp ?? replayed?.answered ?? runtime.sent

  // 逐 kind 的本地作答态（都是读者还没提交的草稿，刷新即失 —— 协议 §6 明确不恢复这些）。
  const [picked, setPicked] = useState<string[]>([])
  const [confirmPick, setConfirmPick] = useState<'ok' | 'no' | null>(null)
  const [reason, setReason] = useState('')
  const [text, setText] = useState('')
  const [form, setForm] = useState<Record<string, string>>({})
  // 播报：提交后必须让屏幕阅读器/视觉用户都听见结果（30-p0-spec §2 的 aria-live）。
  const [notice, setNotice] = useState('')

  const opts = useMemo(() => optionsOf(spec), [spec])
  const fields = useMemo(() => fieldsOf(spec), [spec])
  /* 已回答的**投影**（审计 F2）：`answered.data` 是唯一持久事实（协议 §6 的会话记录），
     choice:`option` / multi:`options` / confirm:`ok`。把它投影成「哪几项被读者发出去过」，
     选项行与确认按钮据此画**持久**标记 —— 不是本地 state，所以重挂/刷新后仍在。
     老消息里声明可能已被压缩掉，只剩 `label/labels`：按标签反查一次 id（绝不因此丢标记）。 */
  const answeredIds = useMemo(() => {
    const data = (answered?.data && typeof answered.data === 'object' ? answered.data : {}) as Record<string, unknown>
    const out: string[] = []
    if (typeof data.option === 'string') out.push(data.option)
    if (Array.isArray(data.options)) for (const v of data.options) if (typeof v === 'string') out.push(v)
    // id 与当前声明对不上（声明被压缩掉/重生成成别的 id）时不算命中，走下面的 label 反查 ——
    // 「标记不出来」比「按标签猜错了」更容易被当成 bug。
    const known = out.filter((id) => opts.some((o) => o.id === id))
    if (known.length) return known
    const labels = Array.isArray(data.labels)
      ? data.labels.filter((v): v is string => typeof v === 'string')
      : typeof data.label === 'string' ? [data.label] : []
    const byLabel: string[] = []
    for (const l of labels) {
      const hit = opts.find((o) => o.label === l)
      if (hit) byLabel.push(hit.id)
    }
    return byLabel
  }, [answered, opts])
  /* confirm 的已回答同样要回显：`{ok:true}` / `{ok:false,reason}` 决定是哪一颗按钮。 */
  const answeredPick = useMemo((): 'ok' | 'no' | null => {
    const data = (answered?.data && typeof answered.data === 'object' ? answered.data : {}) as Record<string, unknown>
    return data.ok === true ? 'ok' : data.ok === false ? 'no' : null
  }, [answered])
  // 单选上限/下限只对 multi 有意义（校验层已保证 min<=max<=n）。
  const min = spec.kind === 'multi' ? (typeof spec.spec.min === 'number' ? spec.spec.min : 1) : 1
  const max = spec.kind === 'multi' ? (typeof spec.spec.max === 'number' ? spec.spec.max : opts.length) : 1

  /* 只读的四条来源，全部收敛到这一处：
     ① 调用点说不可交互（子 agent 转录 / 任务结果 / Hub / 文件预览）；
     ② 没有会话归属 —— 动作无处可去（协议 §10「没有 scope 就按只读处理」）；
     ③ 宿主没有回传能力（手机：没有草稿区，`supportsWidgetReply=false`）；
     ④ 重放出来的**已回答**。 */
  const readonly = !interactive || !sessionId || !caps.supportsWidgetReply
  const locked = readonly || Boolean(answered) || runtime.pending
  const submitLabel = spec.submit?.label ?? DEFAULT_SUBMIT_LABEL
  // `submit.mode = host`（宿主副作用）在 P0 不做（30-p0-spec §8）：说明白，而不是
  // 偷偷按 draft 发一条消息 —— 那会让读者以为点的是「打开链接」。
  const hostMode = spec.submit?.mode === 'host'

  /** 真正的出口：一条动作进待发送条（**绝不发送**，通道 ② 红线）。 */
  const stage = (data: unknown, text: string) => {
    const res = host.stageWidgetAction({
      sessionId,
      blockId,
      uiId: instanceId,
      kind: spec.kind,
      text,
      data,
    })
    setNotice(
      res === 'staged'
        ? t('widget.staged')
        : res === 'duplicate'
          ? t('widget.duplicate')
          : t('widget.rejected'),
    )
  }

  /** 当前作答是否构成一个可提交的值（各 kind 一条口径）。confirm 不走这里 —— 它的
   *  两颗按钮就是提交（见 pickConfirm），没有第三个「确定」。 */
  const value = useMemo((): { data: unknown; text: string } | null => {
    switch (spec.kind) {
      case 'choice': {
        const hit = opts.find((o) => o.id === picked[0])
        // 回答值**始终带 label**（协议 §2 的 2026-12 裁定：选项 id 可选、label 必填）：
        // `option` 是机器可读的那一半，`label` 是人读的那一半。压缩把旧声明删掉之后，
        // 只剩这条动作消息里的 label 还能证明「读者当时选的是哪一项」。
        return hit ? { data: { option: hit.id, label: hit.label }, text: hit.label } : null
      }
      case 'multi': {
        const hit = opts.filter((o) => picked.includes(o.id))
        if (hit.length < min || hit.length > max) return null
        return {
          data: { options: hit.map((o) => o.id), labels: hit.map((o) => o.label) },
          text: hit.map((o) => o.label).join('、'),
        }
      }
      case 'confirm':
        // 是/否本身就是提交（见 pickConfirm）：这里恒返回 null，footer 也不画「确定」。
        return null
      case 'form': {
        const out: Record<string, string | number> = {}
        for (const f of fields) {
          const raw = (form[f.id] ?? '').trim()
          if (!raw) {
            if (f.required) return null
            continue
          }
          if (f.type === 'number') {
            const n = Number(raw)
            if (!Number.isFinite(n)) return null
            out[f.id] = n
          } else {
            out[f.id] = raw.slice(0, 500) // 值上限 500（校验层同一条，这里只是防粘贴）
          }
        }
        if (Object.keys(out).length === 0) return null
        const text = fields
          .filter((f) => out[f.id] !== undefined)
          .map((f) => `${f.label}：${String(out[f.id])}`)
          .join('；')
        return { data: out, text }
      }
      default: {
        const body = text.trim()
        return body ? { data: { text: body }, text: body } : null
      }
    }
    // 依赖只用**真正读到的**那些：`confirmPick`/`reason`/`t` 是 pickConfirm 的事，
    // 放进这里会让 memo 每次渲染都白算一遍（exhaustive-deps 也会指出来）。
  }, [spec, opts, picked, min, max, form, fields, text])

  const submit = () => {
    if (locked || hostMode || !value) return
    stage(value.data, value.text)
  }

  /**
   * confirm：**点一颗按钮 = 一次动作**（协议 §2 的 confirm 只有两个操作）。
   * 理由（`spec.reason`）在按钮上方常驻可填，点了「否」就一起带上 —— 不必先点「否」
   * 再点「确定」：那会把一个两值判断题做成两步表单，而读者以为自己已经答复了。
   */
  const pickConfirm = (pick: 'ok' | 'no') => {
    if (locked || hostMode) return
    setConfirmPick(pick)
    const why = reason.trim()
    const okLabel = (spec.spec.okLabel as string | undefined) ?? t('widget.yes')
    const noLabel = (spec.spec.cancelLabel as string | undefined) ?? t('widget.no')
    if (pick === 'ok') {
      stage({ ok: true }, okLabel)
      return
    }
    // reason 只有在声明允许时才有意义（`spec.reason:true`）；没声明就只发 {ok:false}。
    const withReason = spec.spec.reason === true && why
    stage(withReason ? { ok: false, reason: why } : { ok: false }, withReason ? `${noLabel}：${why}` : noLabel)
  }

  const stateBadge = answered
    ? t('widget.answered')
    : runtime.pending
      ? t('widget.pending')
      : readonly
        ? t('widget.readonly')
        : ''

  const kindLabel = t(`widget.kind.${spec.kind}`)

  return (
    <div
      className="w-block"
      {...(readonly ? { 'data-readonly': '1' } : {})}
      role="group"
      aria-label={t('widget.blockAria').replace('{kind}', kindLabel)}
    >
      <div className="w-hd">
        <span className="w-q">{spec.question}</span>
        {/* v2 §F1：来源徽标「组件 · 单选」删掉；只留一枚 12px 状态胶囊（已发送/待发送/只读）。 */}
        {stateBadge ? <span className="w-badge">{stateBadge}</span> : null}
      </div>
      {spec.detail ? <div className="w-detail">{spec.detail}</div> : null}

      {(spec.kind === 'choice' || spec.kind === 'multi') && opts.length > 0 ? (
        <ChoiceWidget
          options={opts}
          {...(spec.kind === 'multi' ? { multi: true } : {})}
          selected={picked}
          answered={answeredIds}
          disabled={locked}
          ariaLabel={spec.question}
          onChange={(ids) => {
            // 多选按 max 截断（再多点就静默不生效会让读者困惑 → 直接不加入，且有提示）
            if (spec.kind === 'multi' && ids.length > max) return
            setPicked(ids)
          }}
        />
      ) : null}

      {spec.kind === 'confirm' ? (
        <ConfirmWidget
          okLabel={(spec.spec.okLabel as string | undefined) ?? t('widget.yes')}
          cancelLabel={(spec.spec.cancelLabel as string | undefined) ?? t('widget.no')}
          {...(spec.spec.danger === true ? { danger: true } : {})}
          {...(spec.spec.reason === true ? { reason: true } : {})}
          pick={confirmPick}
          answeredPick={answeredPick}
          reasonText={reason}
          disabled={locked || hostMode}
          // 一次点击就是一次动作；理由在上方常驻可填（见 pickConfirm）。
          reasonAlwaysOpen={spec.spec.reason === true}
          onPick={pickConfirm}
          onReason={setReason}
        />
      ) : null}

      {spec.kind === 'form' ? (
        <div className="w-fields">
          {fields.map((f) => (
            <label key={f.id} className="w-field">
              <span className="w-field-lab">
                {f.label}
                {f.required ? <span className="w-req" aria-hidden="true">*</span> : null}
              </span>
              {f.type === 'select' ? (
                <select
                  className="w-input w-select"
                  value={form[f.id] ?? ''}
                  disabled={locked}
                  onChange={(e) => setForm((m) => ({ ...m, [f.id]: e.target.value }))}
                >
                  <option value="">{f.placeholder ?? '—'}</option>
                  {(f.options ?? []).map((o) => (
                    <option key={o} value={o}>
                      {o}
                    </option>
                  ))}
                </select>
              ) : f.type === 'textarea' ? (
                <textarea
                  className="w-input"
                  rows={3}
                  value={form[f.id] ?? ''}
                  disabled={locked}
                  maxLength={f.max ?? 500}
                  placeholder={f.placeholder}
                  onChange={(e) => setForm((m) => ({ ...m, [f.id]: e.target.value }))}
                />
              ) : (
                <input
                  className="w-input"
                  type={f.type === 'number' ? 'number' : 'text'}
                  value={form[f.id] ?? ''}
                  disabled={locked}
                  // number 的 max 是**业务上界**（不是字符数），交给原生 input 校验；
                  // 文本类的 max 才是「最多几个字符」（协议 §2，校验层同一个口径）。
                  {...(f.type === 'number' && f.max != null ? { max: f.max } : {})}
                  maxLength={f.type === 'number' ? undefined : (f.max ?? 500)}
                  placeholder={f.placeholder}
                  onChange={(e) => setForm((m) => ({ ...m, [f.id]: e.target.value }))}
                />
              )}
            </label>
          ))}
        </div>
      ) : null}

      {spec.kind === 'text' ? (
        <input
          className="w-input"
          value={text}
          disabled={locked}
          maxLength={500}
          placeholder={t('widget.textPlaceholderFor').replace('{label}', submitLabel)}
          aria-label={spec.question}
          onChange={(e) => setText(e.target.value)}
          onKeyDown={(e) => {
            if (e.key !== 'Enter') return
            // 输入法组合态（中文 Enter 上屏）不得提交
            if (e.nativeEvent.isComposing || e.keyCode === 229) return
            e.preventDefault()
            submit()
          }}
        />
      ) : null}

      {/* v2 §F2：已回答后隐藏 footer（提交按钮 + note），只留选中行 +「你选的」+ 状态胶囊。 */}
      {answered ? null : (
        <div className="w-foot">
          <span className="w-note" role="note">
            {hostMode
              ? t('widget.hostModeUnsupported')
              : readonly
                ? t('widget.readonlyNote')
                : runtime.pending
                  ? t('widget.pendingNote')
                  : spec.kind === 'multi'
                    ? t('widget.multiHint').replace('{min}', String(min)).replace('{max}', String(max))
                    : ''}
          </span>
          {spec.kind === 'confirm' ? null : (
            <button
              type="button"
              className="w-btn primary"
              disabled={locked || hostMode || !value}
              onClick={submit}
            >
              {submitLabel}
            </button>
          )}
        </div>
      )}
      {/* 提交后的播报：aria-live 必须常驻（先有区域再改文案才会被读出来）。 */}
      <div aria-live="polite" className="w-note" style={{ minHeight: 0 }}>
        {notice}
      </div>
    </div>
  )
}
