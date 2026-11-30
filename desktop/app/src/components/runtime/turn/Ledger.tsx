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
   · TTFT    = 每次调用首字耗时的**平均**（多次调用时报 avg）
   · LLM     = 所有 LLM 调用耗时之和
   · tok/s   = Σ output（含 reasoning）/ LLM 耗时 */
export function Ledger({
  calls,
  tokens,
  cacheRead,
  input,
  wallMs,
  ttftMs,
  llmMs,
  outputTokens,
  endedAt,
}: {
  /** LLM 调用次数（`turns[]` 里属于这一段的条数）—— 不是工具次数 */
  calls: number
  tokens: number
  cacheRead: number
  input: number
  wallMs: number
  /** 每次调用首字耗时的平均（见 TurnUsage.ttftMs） */
  ttftMs?: number
  llmMs?: number
  outputTokens?: number
  /** AgentEnd 的时刻（unix ms）：最后这条回复是什么时候到的 */
  endedAt?: number
}) {
  const [open, setOpen] = useState(false)
  const fact = (v: string | number, k: string) => (<><b>{v}</b> {k}</>)
  const hit = input ? ((cacheRead / input) * 100).toFixed(1) + '%' : '\u2014'
  // a short turn is not "0.01M tokens": scale the unit, never print noise
  const tok = tokens >= 1e6 ? (tokens / 1e6).toFixed(2) + 'M'
    : tokens >= 1e3 ? Math.round(tokens / 1e3) + 'k'
    : String(Math.round(tokens))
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
    // 多次调用时明说 avg：一个数被读成「某一次的首字」就会像截图里那样自相矛盾
    more.push(stamp(calls > 1 ? 'TTFT avg' : 'TTFT', fmtDuration(ttftMs)))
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
      {' \u00b7 '}{fact(tok, 'tokens')}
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
