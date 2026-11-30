// priceRules.ts —— 条件定价规则的**人话**描述（分时 / 限期 / 服务档位 / 上下文阶梯）。
//
// 只用于展示：真正的求值在 provider（Go，provider/price_schedule.go 的 Select → Adjust），
// 这里**不参与任何计算** —— 两套数学是账单对不上的经典来源。
//
// 为什么需要它：徽标只写「此刻 ×2」时，用户判断不了这个倍率什么时候消失（分时？限期？
// 档位？），也看不出长上下文会跳到哪一档。规则明细本身是数据（`priceMapAt` 下发的
// `rules`），这里只负责把它排版成一行。
export interface PriceRuleMatch {
  // 0=周日 … 6=周六（Go time.Weekday 的数值，直接来自 JSON）
  days?: number[]
  // 一天内的半开区间 [from, to)（分钟，UTC）；-1 = 该端不限；from > to = 跨零点
  hours?: { from: number; to: number }[]
  date_from?: string
  date_to?: string
  service_tier?: string
  min_prompt_tokens?: number
  // 中国工作日（含调休上班的周末、排除法定节假日）—— 见 provider/price_calendar.go
  cn_workday?: boolean
}

export interface PriceRuleTier {
  input: number
  cache_read?: number
  cache_write?: number
  output: number
}

export interface PriceRule {
  match?: PriceRuleMatch
  factor?: number
  tier?: PriceRuleTier
  // 此刻是否生效（只有倍率规则带：阶梯取决于本次输入规模，服务端不下结论）
  active?: boolean
}

const DAY_NAMES = ['Sun', 'Mon', 'Tue', 'Wed', 'Thu', 'Fri', 'Sat']

/** 分钟 → "HH:MM"（-1 = 不限 → 空串，由调用方决定怎么表达「起/止」）。 */
export function fmtHour(minute: number): string {
  if (minute < 0) return ''
  const h = Math.floor(minute / 60) % 24
  const m = minute % 60
  return `${String(h).padStart(2, '0')}:${String(m).padStart(2, '0')}`
}

/** 时段列表 → "01:00–04:00, 06:00–10:00"（跨零点用 "22:00–次日 02:00" 不好排版，用 "22:00–02:00"）。 */
export function fmtHours(ranges: { from: number; to: number }[]): string {
  return ranges
    .map((r) => {
      const from = fmtHour(r.from)
      const to = fmtHour(r.to)
      if (!from && !to) return ''
      if (!from) return `≤${to}`
      if (!to) return `≥${from}`
      return `${from}–${to}`
    })
    .filter(Boolean)
    .join(', ')
}

/** 星期列表 → 连续区间折叠："Mon–Fri"、"Mon, Wed"、"Sat–Sun"。 */
export function fmtDays(days: number[]): string {
  const set = [...new Set(days)].filter((d) => d >= 0 && d <= 6).sort((a, b) => a - b)
  if (set.length === 0) return ''
  const runs: number[][] = []
  for (const d of set) {
    const last = runs[runs.length - 1]
    if (last && d === last[last.length - 1] + 1) last.push(d)
    else runs.push([d])
  }
  return runs
    .map((run) => (run.length >= 3 ? `${DAY_NAMES[run[0]]}–${DAY_NAMES[run[run.length - 1]]}` : run.map((d) => DAY_NAMES[d]).join(', ')))
    .join(', ')
}

/**
 * 条件 → 一句话（片段用 " · " 连接）。返回空串表示「无条件」（基础价）。
 *
 * 顺序固定：先「哪一天」（工作日/星期/日期），再「哪个时段」，最后「什么档位/规模」——
 * 与官方文档的读法一致，用户对照文档时不用重排。
 */
export function describeMatch(m: PriceRuleMatch | undefined): string {
  if (!m) return ''
  const parts: string[] = []
  if (m.cn_workday) parts.push('workdays')
  if (m.days?.length) parts.push(fmtDays(m.days))
  if (m.date_from || m.date_to) {
    if (m.date_from && m.date_to) parts.push(`${m.date_from}→${m.date_to}`)
    else if (m.date_from) parts.push(`≥${m.date_from}`)
    else parts.push(`<${m.date_to}`)
  }
  if (m.hours?.length) {
    const h = fmtHours(m.hours)
    if (h) parts.push(`${h} UTC`)
  }
  if (m.service_tier) parts.push(`tier=${m.service_tier}`)
  if (m.min_prompt_tokens) parts.push(`≥${m.min_prompt_tokens} tok`)
  return parts.join(' · ')
}

/**
 * 规则 → 一行说明。倍率规则给 `条件 ×N`；阶梯规则给 `≥阈值 tok → $输入/$输出`
 * （阶梯是**整单改价**，不是增量加价，所以写「→ 换成这套价」而不是「超出部分 ×N」）。
 */
export function describeRule(r: PriceRule): string {
  const cond = describeMatch(r.match)
  if (r.tier) {
    const t = r.tier
    const price = `$${trimNum(t.input)}/$${trimNum(t.output)}`
    return cond ? `${cond} → ${price}` : price
  }
  const factor = typeof r.factor === 'number' && r.factor > 0 ? trimNum(r.factor) : ''
  if (factor) return cond ? `${cond} ×${factor}` : `×${factor}`
  return cond
}

function trimNum(n: number): string {
  return Number.isFinite(n) ? String(Number(n.toFixed(4))) : '0'
}
