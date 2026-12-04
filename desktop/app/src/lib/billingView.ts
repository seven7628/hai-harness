// billingView —— 余额/配额的**展示口径**（纯函数，可单测）。
//
// 为什么单独一层：同一个快照要在列表行（168px 车位）、详情块、hover 提示三处出现，
// 三处的判断必须一致；尤其这两条错了用户会读反：
//   · 上游给了窗口但没给读数（percent 缺失）→ **不能**当 0%（0% = 明确「没用过」）；
//   · 余额为负 / 剩余 0 → 必须落到 danger，而不是「正常的 0 元」。
import type { BillingMoney, BillingSnapshot, BillingWindow } from '../transport/types'

export type MeterTone = 'ok' | 'warn' | 'danger' | 'muted'

// LIMITED_STATUS 上游用 status 表达「这个窗口已经用满、请求会被挡」：OpenCode Go 的 rate-limited。
// 它和 percent=100 **不是一回事**（99.6 四舍五入也能显示成 100%），所以状态要单独带出来：
// 只按颜色/数字判断「满额」，用户会分不清「真满」和「差一点」。
export const LIMITED_STATUS = 'rate-limited'

export function windowLimited(w?: BillingWindow): boolean {
  return w?.status === LIMITED_STATUS
}

// 阈值：<70 中性、70–90 警告、>=90 危险。与设计稿一致（docs/PROVIDER_MANAGEMENT_REDESIGN.md §7）。
export function toneOfPercent(p: number): MeterTone {
  if (!Number.isFinite(p)) return 'muted'
  if (p >= 90) return 'danger'
  if (p >= 70) return 'warn'
  return 'ok'
}

// worstWindow 最紧的那个窗口（已用百分比最大）。
// percent 缺失的窗口**不参与**比较（读数缺失 ≠ 0%），全缺失返回 undefined。
export function worstWindow(snap?: BillingSnapshot): BillingWindow | undefined {
  const ws = snap?.windows ?? []
  let best: BillingWindow | undefined
  for (const w of ws) {
    if (typeof w.percent !== 'number' || !Number.isFinite(w.percent)) continue
    if (!best || (w.percent ?? 0) > (best.percent ?? 0)) best = w
  }
  return best
}

// fmtMoney 金额格式化：币种符号 + 两位小数。
// CNY 用 ¥（DeepSeek 实测返回 CNY），USD 用 $，其它币种回退「代码 + 金额」。
export function fmtMoney(m?: BillingMoney): string {
  if (!m || !Number.isFinite(m.amount)) return ''
  const cur = (m.currency || 'USD').toUpperCase()
  const sym = cur === 'USD' ? '$' : cur === 'CNY' ? '¥' : cur + ' '
  const n = Math.abs(m.amount) >= 1000 ? m.amount.toFixed(0) : m.amount.toFixed(2)
  return sym + n
}

export interface MeterView {
  // text 空字符串 = 这一行不画计量（无能力 / 未连接 / 出错都不占视觉）
  text: string
  percent?: number
  tone: MeterTone
  // limited 上游说「已用满」（不是「快到 100%」）；组件据此画「已达上限」
  limited: boolean
  hint: string
  // hasData 供 hover/详情判断（true 才显示刷新按钮的「有值」态）
  hasData: boolean
}

// meterOf 列表行 chip 的唯一口径。
// detail 文案（原因/重置时间）走 hint，不放进行内——行只有 168px。
export function meterOf(snap?: BillingSnapshot): MeterView {
  if (!snap) return { text: '', tone: 'muted', limited: false, hint: '', hasData: false }
  if (snap.not_connected || snap.error_code === 'billing_no_key') {
    return { text: '', tone: 'muted', limited: false, hint: 'no-key', hasData: false }
  }
  // 刷新失败但保留着上次成功的读数：照样显示数字（灰 + 角标），不要让好数据变空白。
  const staleWithData = Boolean(snap.stale) && Boolean(snap.balance || snap.used || (snap.windows ?? []).length)
  if (snap.error_code && !staleWithData) {
    return { text: '', tone: 'muted', limited: false, hint: snap.error_code, hasData: false }
  }
  if (snap.kind === 'quota') {
    const w = worstWindow(snap)
    if (!w || typeof w.percent !== 'number') {
      // 窗口上报了但没有读数：给一个明确的文字，而不是 0%。
      return { text: '—', tone: 'muted', limited: false, hint: 'no-reading', hasData: false }
    }
    const pct = Math.round(w.percent)
    return {
      text: `${w.label ?? w.key} ${pct}%`,
      percent: w.percent,
      tone: snap.stale ? 'muted' : toneOfPercent(w.percent),
      limited: windowLimited(w),
      hint: w.resets_at ?? '',
      hasData: true,
    }
  }
  if (snap.kind === 'balance') {
    const bal = snap.balance
    if (bal) {
      const tone: MeterTone = snap.stale ? 'muted' : bal.amount <= 0 ? 'danger' : 'ok'
      return { text: fmtMoney(bal), tone, limited: false, hint: '', hasData: true }
    }
    // 只有用量没有余额（new-api 哨兵额度）：显示本期用量。
    if (snap.used) {
      return { text: fmtMoney(snap.used), tone: snap.stale ? 'muted' : 'ok', limited: false, hint: 'used-only', hasData: true }
    }
  }
  return { text: '', tone: 'muted', limited: false, hint: '', hasData: false }
}

// —— 列表行口径 ——
//
// 行内只放一条主读数 + 至多两个次要窗口，**全部信息**走悬停提示（title）。
// 这样 16 家一眼能扫（同 x 同宽的一列），又不用为看「还有多少」点进详情。
// MeterLine 计量列里的一行 = 一个配额窗口。列表与「用量与余额」用同一套读法：
// 窗口名 / 条 / 百分比 / 已满 / 还剩多久重置 —— 不再有「主读数 + 副行」的混排。
export interface MeterLine {
  key: string
  label: string
  percent?: number
  tone: MeterTone
  limited: boolean
  // reset 还剩多久重置（'32h 52m'）；空 = 上游没给时间，或已经过了重置点
  reset: string
}

export interface RowMeterView {
  kind: 'none' | 'quota' | 'balance' | 'used' | 'error' | 'noReading'
  // primary 余额 / 仅已用的金额（不带「余额」前缀，组件补）；配额行不用
  primary: string
  tone: MeterTone
  // lines 配额窗口，一个窗口一行。顺序按**窗口长短**（5h → week → month）而不是按用量：
  // 顺序稳定，竖着扫 16 行时每家的 week 都在同一行位置上，能横向比。
  lines: MeterLine[]
  hasData: boolean
}

// WINDOW_ORDER 已知窗口的固定顺序；不认识的 key 排在后面（保持后端给的顺序）。
// 多窗口行（MiniMax model_remains 的 5h:general / weekly:video）按 ':' 前缀查表。
const WINDOW_ORDER: Record<string, number> = { rolling: 0, '5h': 0, weekly: 1, monthly: 2 }

export function windowsInOrder(windows: BillingWindow[] = []): BillingWindow[] {
  const rank = (k: string) => {
    const i = k.indexOf(':')
    const base = i >= 0 ? k.slice(0, i) : k
    return WINDOW_ORDER[base] ?? 9
  }
  return [...windows].sort((a, b) => rank(a.key) - rank(b.key)) // ES2019 起 sort 稳定
}

// rowMeterOf 列表行的唯一口径：
//   · 配额型 = 每个窗口一行（最多 3 行），行内读数缺失留 '—'，不拿 0% 冒充；
//   · 出错 / 无能力分开：无能力整块留空（16 行里大半是这种，出现标记只会变噪声），
//     出错给一个 muted 的「—」，原因在悬停提示里。
export function rowMeterOf(snap?: BillingSnapshot, now: Date = new Date()): RowMeterView {
  const empty: RowMeterView = { kind: 'none', primary: '', tone: 'muted', lines: [], hasData: false }
  if (!snap || snap.not_connected || snap.error_code === 'billing_no_key') return empty
  if (snap.error_code === 'billing_unsupported') return empty
  const staleWithData = Boolean(snap.stale) && Boolean(snap.balance || snap.used || (snap.windows ?? []).length)
  if (snap.error_code && !staleWithData) return { ...empty, kind: 'error' }

  if (snap.kind === 'quota') {
    const windows = windowsInOrder(snap.windows)
    if (windows.length === 0) return { ...empty, kind: 'noReading' }
    const lines: MeterLine[] = windows.slice(0, 3).map((w) => {
      const pct = typeof w.percent === 'number' && Number.isFinite(w.percent) ? w.percent : undefined
      return {
        key: w.key,
        label: w.label ?? w.key,
        percent: pct,
        tone: snap.stale || pct === undefined ? 'muted' : toneOfPercent(pct),
        limited: windowLimited(w),
        reset: resetIn(w.resets_at, now),
      }
    })
    return { kind: 'quota', primary: '', tone: 'muted', lines, hasData: true }
  }
  if (snap.kind === 'balance') {
    if (snap.balance) {
      return {
        kind: 'balance',
        primary: fmtMoney(snap.balance),
        tone: snap.stale ? 'muted' : snap.balance.amount <= 0 ? 'danger' : 'ok',
        lines: [],
        hasData: true,
      }
    }
    // 只有用量没有余额（new-api 哨兵额度）：金额是「已用」，组件按 kind 决定标签。
    if (snap.used) {
      return {
        kind: 'used',
        primary: fmtMoney(snap.used),
        tone: snap.stale ? 'muted' : 'ok',
        lines: [],
        hasData: true,
      }
    }
  }
  return empty
}

export interface LocalSpend {
  todayUsd: number
  monthUsd: number
}

// localSpendAll 本地记账（E 形状）一次扫完：ByDayModel 是「天 × 模型」的行数组，
// 列表要按 provider 分组显示，逐家扫一遍是 N×16 的无谓开销。
// ByDayModel[].Model = "provider/model"（无 provider 时是裸模型名 → 不计入任何 provider）。
// 日界用本地时区的 YYYY-MM-DD —— metrics 的 Day 也是按本地日聚合的。
export function localSpendAll(
  byDayModel: { Day: string; Model: string; CostUsd: number }[] | undefined,
  now: Date = new Date(),
): Map<string, LocalSpend> {
  const pad = (n: number) => String(n).padStart(2, '0')
  const today = `${now.getFullYear()}-${pad(now.getMonth() + 1)}-${pad(now.getDate())}`
  const monthStart = `${now.getFullYear()}-${pad(now.getMonth() + 1)}-01`
  const out = new Map<string, LocalSpend>()
  for (const row of byDayModel ?? []) {
    const slash = row.Model.indexOf('/')
    if (slash <= 0) continue
    const provider = row.Model.slice(0, slash)
    const cur = out.get(provider) ?? { todayUsd: 0, monthUsd: 0 }
    if (row.Day >= monthStart) cur.monthUsd += row.CostUsd
    if (row.Day === today) cur.todayUsd += row.CostUsd
    out.set(provider, cur)
  }
  return out
}

// localSpendOf 单个 provider 的今日/本月花费（详情页用：只关心一家）。
export function localSpendOf(
  byDayModel: { Day: string; Model: string; CostUsd: number }[] | undefined,
  provider: string,
  now: Date = new Date(),
): LocalSpend {
  return localSpendAll(byDayModel, now).get(provider) ?? { todayUsd: 0, monthUsd: 0 }
}

// sortedWindows 详情块用：已用百分比降序，读数缺失的排最后（不让它们占视觉首位）。
export function sortedWindows(snap?: BillingSnapshot): BillingWindow[] {
  const ws = [...(snap?.windows ?? [])]
  return ws.sort((a, b) => {
    const av = typeof a.percent === 'number' ? a.percent : -1
    const bv = typeof b.percent === 'number' ? b.percent : -1
    return bv - av
  })
}

// resetIn 重置时间的相对说法（详情块用；null = 不显示）。
export function resetIn(resetsAt?: string, now: Date = new Date()): string {
  if (!resetsAt) return ''
  const t = new Date(resetsAt)
  if (Number.isNaN(t.getTime())) return ''
  const ms = t.getTime() - now.getTime()
  if (ms <= 0) return ''
  const min = Math.round(ms / 60000)
  if (min < 60) return `${min}m`
  const h = Math.floor(min / 60)
  if (h < 48) return `${h}h${min % 60 ? ' ' + (min % 60) + 'm' : ''}`
  return `${Math.floor(h / 24)}d`
}
