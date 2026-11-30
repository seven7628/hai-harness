import { useState } from 'react'
import { cacheHit } from '../../../lib/cache'
import { fmtDuration } from '../../../lib/duration'
import { fmtClock } from '../../ui'
import './ledger.css'

/* The last line of a turn: what it cost. Four facts at rest — calls, tokens,
   cache, wall — plus the one clock reading a wall duration cannot give you:
   when the run closed (AgentEnd). The trace's three timings (average TTFT, the
   model's own time, and the rate those two imply) are the first thing a narrow
   column cannot hold, so they wait behind the pointer instead of fighting for
   the same 400px. A tap opens them too: a phone has no hover.

   口径（用户 2026-11，与 selectTurns.turnUsage 的注释同一份契约）：
   · calls   = LLM 调用次数（不是工具次数 —— 工具次数在轮头「N tool calls」）
   · tokens  = AgentStart→AgentEnd 的 tokens 总量
   · cache   = cacheRead / input（分母是总输入，含命中与写入；与状态栏/ctx 面板同一实现，
               见 lib/cache —— 无数据显示 —，网关把 input 报成未命中时夹到 100 并在悬停说明）
   · turn    = AgentEnd.DurationMS（真墙钟，不是可归因片段之和）
   · ended   = AgentEnd 的时刻：墙钟只说「跑了多久」，回答不了「回复几点到的」
   · TTFT    = 每次调用首字耗时的**平均**（含工具调用轮：那一轮的首字是 tool_call 增量，
               由 harness 量好随 llm_end 下来，见 events.LLMEnd.TTFTMs）；多次调用时报 avg，
               覆盖不全时报 (n/总次数)
   · LLM     = 所有 LLM 调用耗时之和（含首字等待；这是「调用了多久」）
   · tok/s   = Σ output（含 reasoning）/ **生成窗口**（Σ 调用耗时 − 首字等待）
               分母不用 LLM 总耗时：那是含等待的整体吞吐 —— 一次 14.6s 的调用里 14.06s
               在等首字，会把 200+ tok/s 的模型读成 17。摘要化思考的轮次不减首字（那些
               token 的生成时间在首字之前，见 store 的 genMsOf）。
   tokens 悬停是**每次调用**的账：工具调用轮也吃 token，加总之外要能核对。 */
export function Ledger({
  calls,
  tokens,
  cacheRead,
  cacheWrite = 0,
  input,
  wallMs,
  ttftMs,
  ttftN,
  llmMs,
  genMs,
  outputTokens,
  endedAt,
  perCall,
}: {
  /** LLM 调用次数（`turns[]` 里属于这一段的条数）—— 不是工具次数 */
  calls: number
  tokens: number
  cacheRead: number
  /** 本轮写入缓存量（Anthropic；其余协议 0）：区分「没命中」与「刚整段重写缓存」 */
  cacheWrite?: number
  input: number
  wallMs: number
  /** 每次调用首字耗时的平均（见 TurnUsage.ttftMs） */
  ttftMs?: number
  /** 这个平均覆盖了几次调用（< calls 时写进展开层：别把部分均值读成整段均值） */
  ttftN?: number
  llmMs?: number
  /** 生成窗口之和 = Σ(每次调用耗时 − 首字等待)：输出速度的分母（见 TurnUsage.genMs） */
  genMs?: number
  outputTokens?: number
  /** AgentEnd 的时刻（unix ms）：最后这条回复是什么时候到的 */
  endedAt?: number
  /** 每次调用的账（tokens 的悬停明细：工具调用轮也吃 token，加总之外要能核对） */
  perCall?: readonly { input: number; output: number; cacheRead?: number; cacheWrite?: number; durMs?: number; ttftMs?: number }[]
}) {
  const [open, setOpen] = useState(false)
  const fact = (v: string | number, k: string) => (<><b>{v}</b> {k}</>)
  // 命中率走唯一实现（lib/cache）：无数据 ≠ 命中 0%；cacheRead > input 的网关计数异常
  // 不输出 >100 的数，但要能在这里说明（口径见该文件头）。
  const hit = cacheHit(cacheRead, input)
  const hitText = hit.pct != null ? hit.pct.toFixed(1) + '%' : '\u2014'
  // a short turn is not "0.01M tokens": scale the unit, never print noise
  const tokText = (n: number) => n >= 1e6 ? (n / 1e6).toFixed(2) + 'M'
    : n >= 1e3 ? Math.round(n / 1e3) + 'k'
    : String(Math.round(n))
  // 命中率的悬停：分子/分母摊开（一个百分比永远说不清「这轮为什么掉下来」），
  // 写入量与异常计数也写在这里 —— 排查缓存时就靠这三行。
  const hitTip = [
    `cacheRead ${tokText(cacheRead)} / input ${tokText(input)}（分母是总输入：含命中与写入）`,
    cacheWrite > 0 ? `本轮写入缓存 ${tokText(cacheWrite)} —— 命中低 + 大额写入 = 前缀被重写，不是「缓存没生效」` : '',
    hit.overInput ? '上游把 input 报得比 cacheRead 还小（计数异常）—— 命中率按 100% 显示' : '',
  ].filter(Boolean).join('\n')
  // 每次 LLM 调用一行（悬停 tokens 看）：calls 里有几次是工具调用轮、各自吃多少 —— 用户
  // 2026-11 的疑问「function_call 那一轮的 tokens 算进去了吗」应该能当场核对，而不是靠加总相信。
  const detail = perCall && perCall.length
    ? [
      '每次 LLM 调用（含工具调用轮）',
      ...perCall.map((c, i) => {
        const ch = cacheHit(c.cacheRead, c.input)
        return `#${i + 1} in ${tokText(c.input)} / out ${tokText(c.output)}`
          + ` · cache ${ch.pct != null ? ch.pct.toFixed(1) + '%' : '\u2014'}`
          + (c.cacheWrite ? ` +write ${tokText(c.cacheWrite)}` : '')
          + (c.ttftMs ? ` · TTFT ${fmtDuration(c.ttftMs)}` : '')
          + (c.durMs ? ` · ${fmtDuration(c.durMs)}` : '')
      }),
    ].join('\n')
    : undefined
  // tok/s 的分子是这一段所有调用的输出（Output 含 Reasoning），分母是**生成窗口**
  // （Σ 调用耗时 − 首字等待）—— 等待不是生成。用 LLM 总耗时做分母是「含等待的整体吞吐」，
  // 会把 200+ tok/s 的模型读成十几（用户 2026-11 的疑问正是这个数）。
  const tps = genMs && outputTokens ? Math.round(outputTokens / (genMs / 1000)) : 0
  const tpsTip = tps
    ? `输出 ${tokText(outputTokens ?? 0)} tokens（含 reasoning）/ 生成窗口 ${fmtDuration(genMs)}`
      + `\n生成窗口 = Σ(每次调用耗时 − 首字等待)；LLM 总耗时 ${llmMs ? fmtDuration(llmMs) : '\u2014'}（含等待）`
    : undefined
  const stamp = (k: string, v: string) => (<><span className="rt-lg-k">{k}</span> <b>{v}</b></>)
  // 时刻只写时分秒（日期在 title 里）：轮头已经有完整时间，这里多一份日期只是噪音
  const clock = (ts: number) => {
    const d = new Date(ts)
    const p = (v: number) => String(v).padStart(2, '0')
    return `${p(d.getHours())}:${p(d.getMinutes())}:${p(d.getSeconds())}`
  }

  const more: React.ReactNode[] = []
  // under 50ms the number is measurement noise, not a first token
  if (ttftMs && ttftMs >= 50) {
    // 多次调用时明说 avg：一个数被读成「某一次的首字」就会像截图里那样自相矛盾。
    // 覆盖不全时把 (n/总次数) 写出来 —— 只覆盖末轮的均值不能被读成整段的均值。
    const partial = ttftN != null && ttftN > 0 && ttftN < calls ? ` (${ttftN}/${calls})` : ''
    more.push(stamp(calls > 1 ? 'TTFT avg' : 'TTFT', fmtDuration(ttftMs) + partial))
  }
  if (llmMs) more.push(stamp('LLM', fmtDuration(llmMs)))
  if (tps) more.push(<span title={tpsTip}>{fact(tps, 'tok/s')}</span>)

  return (
    <div
      className={'rt-ledger' + (open ? ' is-open' : '')}
      tabIndex={0}
      role="group"
      aria-label="turn cost"
      onClick={() => more.length && setOpen((v) => !v)}
      onKeyDown={(e) => {
        // 触屏/键盘都要能展开：设计把它当按钮（cursor:pointer + .is-open），
        // 只给 onClick 等于只给鼠标
        if (!more.length) return
        if (e.key === 'Enter' || e.key === ' ') {
          e.preventDefault()
          setOpen((v) => !v)
        }
      }}
    >
      {fact(calls, calls === 1 ? 'call' : 'calls')}
      {' \u00b7 '}<span title={detail}><b>{tokText(tokens)}</b> tokens</span>
      {' \u00b7 '}<span title={hitTip}><b>{hitText}</b> cache</span>
      {' \u00b7 '}{fact(fmtDuration(wallMs), 'turn')}
      {endedAt ? (
        <>
          {' \u00b7 '}
          <span title={fmtClock(endedAt)}>{stamp('ended', clock(endedAt))}</span>
        </>
      ) : null}
      {more.length ? (
        <span className="rt-lg-more">
          <span className="rt-lg-in">
            {'\u00a0\u00b7 '}
            {more.map((n, i) => (<span key={i}>{i ? ' \u00b7 ' : null}{n}</span>))}
          </span>
        </span>
      ) : null}
    </div>
  )
}
