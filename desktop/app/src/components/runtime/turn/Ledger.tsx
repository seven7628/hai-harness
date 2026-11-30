import { useState } from 'react'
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
   · cache   = cacheRead / input
   · turn    = AgentEnd.DurationMS（真墙钟，不是可归因片段之和）
   · ended   = AgentEnd 的时刻：墙钟只说「跑了多久」，回答不了「回复几点到的」
   · TTFT    = 每次调用首字耗时的**平均**（含工具调用轮：那一轮的首字是 tool_call 增量，
               由 harness 量好随 llm_end 下来，见 events.LLMEnd.TTFTMs）；多次调用时报 avg，
               覆盖不全时报 (n/总次数)
   · LLM     = 所有 LLM 调用耗时之和
   · tok/s   = Σ output（含 reasoning）/ LLM 耗时
   tokens 悬停是**每次调用**的账：工具调用轮也吃 token，加总之外要能核对。 */
export function Ledger({
  calls,
  tokens,
  cacheRead,
  input,
  wallMs,
  ttftMs,
  ttftN,
  llmMs,
  outputTokens,
  endedAt,
  perCall,
}: {
  /** LLM 调用次数（`turns[]` 里属于这一段的条数）—— 不是工具次数 */
  calls: number
  tokens: number
  cacheRead: number
  input: number
  wallMs: number
  /** 每次调用首字耗时的平均（见 TurnUsage.ttftMs） */
  ttftMs?: number
  /** 这个平均覆盖了几次调用（< calls 时写进展开层：别把部分均值读成整段均值） */
  ttftN?: number
  llmMs?: number
  outputTokens?: number
  /** AgentEnd 的时刻（unix ms）：最后这条回复是什么时候到的 */
  endedAt?: number
  /** 每次调用的账（tokens 的悬停明细：工具调用轮也吃 token，加总之外要能核对） */
  perCall?: readonly { input: number; output: number; durMs?: number; ttftMs?: number }[]
}) {
  const [open, setOpen] = useState(false)
  const fact = (v: string | number, k: string) => (<><b>{v}</b> {k}</>)
  const hit = input ? ((cacheRead / input) * 100).toFixed(1) + '%' : '\u2014'
  // a short turn is not "0.01M tokens": scale the unit, never print noise
  const tokText = (n: number) => n >= 1e6 ? (n / 1e6).toFixed(2) + 'M'
    : n >= 1e3 ? Math.round(n / 1e3) + 'k'
    : String(Math.round(n))
  // 每次 LLM 调用一行（悬停 tokens 看）：calls 里有几次是工具调用轮、各自吃多少 —— 用户
  // 2026-11 的疑问「function_call 那一轮的 tokens 算进去了吗」应该能当场核对，而不是靠加总相信。
  const detail = perCall && perCall.length
    ? [
      '每次 LLM 调用（含工具调用轮）',
      ...perCall.map((c, i) =>
        `#${i + 1} in ${tokText(c.input)} / out ${tokText(c.output)}`
        + (c.ttftMs ? ` · TTFT ${fmtDuration(c.ttftMs)}` : '')
        + (c.durMs ? ` · ${fmtDuration(c.durMs)}` : '')),
    ].join('\n')
    : undefined
  // tok/s 的分子是这一段所有调用的输出（Output 含 Reasoning），分母是它们自己的耗时 ——
  // 不是墙钟：工具行、等待用户回答都不产生 token。
  const tps = llmMs && outputTokens ? Math.round(outputTokens / (llmMs / 1000)) : 0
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
  if (tps) more.push(fact(tps, 'tok/s'))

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
      {' \u00b7 '}{fact(hit, 'cache')}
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
