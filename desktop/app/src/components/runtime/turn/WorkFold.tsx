import { Face } from '../Face'
import { FoldIcon } from '../FoldIcon'
import { durText, type TurnStats } from './selectTurns'
import { RichStats } from './RichStats'
import './work-fold.css'

/* One dim line that answers "did it do anything, and how much" without opening
   the working phase. The face carries the state: running while the turn is
   live, engaged when the row is open, done when it is folded shut. */
export function WorkFold({
  stats,
  running,
  open,
  onToggle,
  label = 'Worked for',
}: {
  stats: TurnStats
  running: boolean
  open: boolean
  onToggle: () => void
  label?: string
}) {
  // 结算后优先用**真墙钟**（stats.wallMs = AgentEnd.DurationMS）；未结算（还在跑）
  // 或旧数据没有墙钟时回落到 workedMs 的滚动值。
  const settledMs = stats.wallMs ?? stats.workedMs
  const dur = running ? '…' : durText(settledMs)
  const parts: string[] = []
  // 这里的 calls 是**工具调用次数**（工具块个数）：「干了多少活」。轮尾账里的 calls 是
  // LLM 调用次数（「花了多少」）—— 两个数本来就不等，标签必须说清是哪一种，
  // 否则同一段运行上下两行都写「calls」却给出不同的数（用户 2026-11 报障）。
  if (stats.calls) parts.push(stats.calls + (stats.calls === 1 ? ' tool call' : ' tool calls'))
  if (stats.agents) parts.push(stats.agents + (stats.agents === 1 ? ' subagent' : ' subagents'))
  if (stats.compressions) parts.push(stats.compressions + (stats.compressions === 1 ? ' compress' : ' compresses'))
  // hook 耗时：≥300ms 或 ≥5% 墙钟才单列 —— 20ms 的 formatter 不该占一行。
  const hookMs = stats.hooksMs ?? 0
  if (hookMs >= 300 || (settledMs > 0 && hookMs / settledMs >= 0.05)) {
    parts.push('hooks ' + durText(hookMs))
  }
  if (stats.files) {
    parts.push(
      (stats.files === 1 ? 'Edited 1 file' : 'Edited ' + stats.files + ' files') +
        ' +' + stats.added + ' \u2212' + stats.removed,
    )
  }
  return (
    <button
      className="rt-act"
      type="button"
      aria-expanded={open}
      onClick={onToggle}
      data-running={running ? '1' : undefined}
    >
      <Face state={running ? 'run' : open ? 'engaged' : 'done'} />
      <span className="rt-act-t">
        {dur ? <><span className="rt-act-k">{label}</span> <b className="rt-time">{dur}</b></> : <span className="rt-act-k">{running ? 'Working' : 'Worked'}</span>}
        {parts.length ? <span className="rt-act-rest"><RichStats text={' \u00b7 ' + parts.join(' \u00b7 ')} /></span> : null}
      </span>
      <FoldIcon open={open} />
    </button>
  )
}
