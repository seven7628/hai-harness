import { useAppStore, modelWindowOf, isSubAgentRun } from '../store/useAppStore'
import { ctxTokensOf, ctxWindowOf } from '../lib/ctxScope'
import { cacheHit, currentContextHit } from '../lib/cache'
import { fmtTokens, fmtUsd } from './ui'
import { useT } from '../i18n'
import { bridge } from '../lib/bridge'

// 窄窗分档（HUB-STATUS-01）：固定 26px 的单行底栏里，段太多时内容会把行高撑到 30/39px
//（scrollHeight > clientHeight，视觉上被裁一行、叠字）。≤900 先隐藏诊断类读数
//（cache/ctx/cost），≤700 再隐藏 in/out；其余段一律可压缩 + 省略号兜底，
// 验收口径是 scrollHeight <= clientHeight 且 document 无横向溢出。
export default function Statusbar() {
  const t = useT()
  const usage = useAppStore((s) => s.usage)
  const turns = useAppStore((s) => s.turns)
  const view = useAppStore((s) => (s.activeSessionId ? s.views[s.activeSessionId] : undefined))
  const turnsTotal = useAppStore((s) => s.turnsTotal)
  // 上下文读数跟着「正在看谁」走（聚焦子智能体 = 那个 run 自己的分子/分母）
  const ctxTokens = useAppStore(ctxTokensOf)
  const costUsd = useAppStore((s) => s.costUsd)
  const listCostUsd = useAppStore((s) => s.listCostUsd)
  // 只显示一个数字（用户 2026-11-30 拍板）：实收 > 0 就是实收；实收为 0（订阅/额度内）
  // 显示**清单价** —— 否则这一栏对配额用户永远是 $0，配的价目等于白填。
  // 判据由 store 按**逐笔**回落算好（见 store/cost.ts）：按会话累计值求值会在中途换基准，
  // 一笔本地折算的失败轮（$0.0418）就能把 $23 清单价换成 $0.04 并卡住 —— 用户读到的是
  // 「切换 Provider/模型后 cost 从 0 开始计费」（2026-12-14 报障）。
  // 两个数的区别放 tooltip，不占用 26px 的状态栏。
  const shownCost = useAppStore((s) => s.shownCostUsd)
  const costDiffers = Math.abs(listCostUsd - costUsd) > 1e-9
  const streaming = useAppStore((s) => s.streaming)
  const bridgeStatus = useAppStore((s) => s.bridgeStatus)
  const mode = useAppStore((s) => s.mode)
  const model = useAppStore((s) => s.model)
  const settings = useAppStore((s) => s.settings)
  const contextWindow = useAppStore(ctxWindowOf)
  const git = useAppStore((s) => (s.git.is_repo ? s.git : s.wsGit ?? s.git))
  const openTab = useAppStore((s) => s.openTab)
  const setRightExpanded = useAppStore((s) => s.setRightExpanded)
  const window = modelWindowOf(settings, model, contextWindow) // 分母优先 harness 上报（问题六）
  const lastTurn = turns.length > 0 ? turns[turns.length - 1] : undefined
  const totalTokens = usage.input + usage.output
  // 命中率：与轮尾账/ctx 面板同一实现（lib/cache）。无数据写「—」，不写 0.00% ——
  // 「没有数据」和「缓存完全没命中」是两件事。
  const hit = cacheHit(usage.cacheRead, usage.input)
  const cachePct = hit.pct != null ? hit.pct.toFixed(2) : '\u2014'
  // 悬停明细：命中/输入/写入三件套（写入只有 Anthropic 协议会上报，其余协议恒 0）。
  // 命中率是比例，写入量才是「前缀是否被整段重写」的直接证据 —— 排查缓存问题时按它看。
  // 1h 档写入量（2026-09-23 补齐维度）：Anthropic 长缓存独有 —— 5m/1h 两种缓存规模的
  // 成本差近一倍（1h 写入价 2× 输入价），tooltip 里能区分才看得懂「重写量」的含义。
  const cache1h = usage.cacheWrite1h > 0 ? t('status.cache1h').replace('{write1h}', fmtTokens(usage.cacheWrite1h)) : ''
  // 旁边那个数是**会话累计**（和 in/out、total、cost、回合同族），会被历史轮次稀释；
  // 「现在这个上下文缓存还灵不灵」是另一个数（最近一轮主调用）—— 悬停里两个都给，
  // 否则 93.3% 和 ctx 面板的 99.9% 会被读成「同一个数算错了」。
  const nowHit = currentContextHit(turns, (runId) => (view ? isSubAgentRun(view, runId ?? '') : false))
  const cacheTitle = t('status.cacheTitle')
    .replace('{hit}', `${fmtTokens(usage.cacheRead)}`)
    .replace('{input}', `${fmtTokens(usage.input)}`)
    .replace('{write}', `${fmtTokens(usage.cacheWrite)}`) + cache1h
    + (nowHit != null ? t('status.cacheNow').replace('{pct}', nowHit.toFixed(2)) : '')
  return (
    <footer className="statusbar">
      <span className="sb-run">{streaming ? 'running' : 'idle'} · run0</span>
      {/* 回合数取 turnsTotal（bridge 权威），不能直接 turns.length：
          打开长会话时 turns 只带尾部若干条（见 bridge MarshalTail），
          用数组长度会把「2 万多回合」显示成「200」。
          取 max 兜住两种情况：实时流式时 turnsTotal 尚未被事件更新（数组已长）；
          正常加载后 turnsTotal 是真实总数（数组可能被截断）。 */}
      <span className="sb-turns">{t('status.turns')} <span className="mono">{Math.max(turnsTotal, turns.length)}</span></span>
      <span className="sb-io">in/out <span className="mono" style={{ color: 'var(--text-2)' }}>{fmtTokens(usage.input)}/{fmtTokens(usage.output)}</span></span>
      <span className="sb-total">total <span className="mono">{fmtTokens(totalTokens)}</span></span>
      <span className="sb-cache" title={cacheTitle}>{t('status.cache')} <span style={{ color: 'var(--success)' }}>{hit.pct != null ? cachePct + '%' : cachePct}</span></span>
      <span className="sb-ctx">ctx <span style={{ color: 'var(--running)' }}>{fmtTokens(ctxTokens ?? 0)}/{fmtTokens(window)}</span></span>
      <span
        className="sb-cost"
        title={costDiffers ? t('status.costList').replace('{paid}', fmtUsd(costUsd)).replace('{list}', fmtUsd(listCostUsd)) : undefined}
      >
        cost <span style={{ color: 'var(--warning)' }}>{fmtUsd(shownCost)}</span>
      </span>
      <span
        className={`status-git ${git.is_repo && git.clean ? 'clean' : ''}`}
        title={git.is_repo ? `${git.branch}${t('status.clickViewChanges')}` : t('status.notRepo')}
        role="button"
        onClick={() => { openTab({ kind: 'git' }); setRightExpanded(true) }}
      >⑂ <span className="mono">{git.is_repo ? (git.branch || 'detached') : 'no git'}</span>{git.is_repo && !git.clean && <span className="git-modified"> M {git.modified + git.untracked}</span>}</span>
      <span className="grow" />
      {bridge?.petToggle ? (
        <button
          type="button"
          className="status-pet"
          onClick={() => { void bridge?.petToggle?.() }}
          title={t('status.petTitle')}
        >
          {t('status.pet')}
        </button>
      ) : null}
      <span className="sb-bridge" style={{ color: 'var(--text-3)' }}>{bridgeStatus === 'running' ? `Code · ${model} · ${t('status.mode.' + mode) ?? mode}` : bridgeStatus}</span>
    </footer>
  )
}
