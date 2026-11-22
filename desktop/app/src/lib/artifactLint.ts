// 设计产物 tokens lint 的**展示层纯函数**（D3-A Slice 6b）。
//
// 为什么单独提一份（与 lib/artifactBoards.ts 同一条理由）：lint 徽标的失败模式全是
// "看起来没坏"，浏览器里也很难一眼看出：
//   · 报告里的 `ok` 是"没有 error 级问题"（Go `rep.OK = counts.Error == 0`），**不是**
//     命令成功 —— 把它当命令成败，一份有 3 个错误但成功返回的报告会被显示成"检查失败"；
//   · 旧版本的响应晚到，盖掉新版本的报告 —— 用户看到的是上一版的错误数，且没有任何提示；
//   · 截断（200 条 / 单规则 40 条 / 200 文件）被当成"只有这么多" —— 少报比不报更危险；
//   · 非 design 产物也去发 lint —— bridge 回 UNSUPPORTED，工具条上多一个红点。
// 四条都能在 Node 里钉住（见 scripts/test-artifact-lint.mjs），不需要浏览器。
//
// 这里**不判定问题**：规则（L1–L6）只有一份实现（artifacts/lint.go），前端只做
// 「规则 id → 文案」查表与排序/截断/计数的展示口径。
import type { ArtifactLintCounts, ArtifactLintIssue, ArtifactLintReply, ArtifactLintReport } from '../transport/types'
import { artifactIdOfSrc } from './artifactTab'

/**
 * 浮层里一次最多列多少条问题。
 *
 * 30 而不是 200（Go 的上限）：报告是给人扫一眼"先修哪几处"的，滚动 200 行既读不完也
 * 挡不住信息 —— 其余折成「还有 N 条」，并保留 Go 的 truncated 说明（两者不是一回事：
 * 前者是我们没列，后者是 bridge 没扫完）。
 */
export const LINT_ISSUE_LIMIT = 30

/** 六条规则 id（协议；改名字等于改协议，见 artifacts/lint.go 的常量表）。 */
export const LINT_RULES = [
  'L1_COLOR_LITERAL',
  'L2_HARDCODED_SIZE',
  'L3_Z_INDEX',
  'L4_INLINE_STYLE',
  'L5_NID_MISSING',
  'L6_UNKNOWN_TOKEN',
] as const

/** 一次 lint 的生命周期（store 的缓存条目状态）。 */
export type LintStatus = 'idle' | 'loading' | 'ready' | 'error' | 'unsupported'

/**
 * 一个产物标签的 lint 缓存条目（store `artifactLint[srcPath]`）。
 *
 * `version` 是**这份结果对应的版本**：srcPath 上的版本会前移（改稿/发布），旧报告不能
 * 冒充新版本（徽标据此退回骨架屏）。`seq` 是请求序号，store 用它挡"旧响应晚到"。
 */
export interface ArtifactLintEntry {
  status: LintStatus
  version: number
  seq: number
  report?: ArtifactLintReport
  error?: string
  code?: string
}

/** 不跑 lint 的原因（每一种都对应一种"不发请求"的正当理由）。 */
export type LintSkipReason = 'not-artifact' | 'not-design' | 'no-version' | 'publishing'

export type LintTarget = { ok: true; id: string; version: number } | { ok: false; reason: LintSkipReason }

/**
 * 该不该为这个标签跑 lint，以及跑哪一版。
 *
 * 判定顺序是刻意的：
 *  1. 不是产物标签 → 不跑（普通网页/文件预览没有版本库）；
 *  2. 不是 design 类型 → 不跑（bridge 会回 UNSUPPORTED；先判能省一次往返，也避免
 *     工具条上出现一个永远红的徽标）；
 *  3. 没有版本号 → 不跑（lint 是**按版本**的：没有版本就不知道检查的是哪一版，
 *     而"跟随 latest"的标签在拿到预览回执前也没有版本可钉）；
 *  4. 改稿在途（publish in flight）→ 不跑：现在拉到的报告 300ms 后就会因为版本前移
 *     而作废，等新版本出来再拉（store 的 fetchArtifactLint 会在版本变化时被再次调用）。
 */
export function lintTargetOf(input: {
  srcPath: string
  /** 产物类型（design/html/slides/…；来自 preview 回执的 capability.type，缺省用列表）。 */
  type?: string
  /** 标签钉住的版本（srcPath 里的 @vN）；0/undefined = 跟随 latest。 */
  pinned?: number
  /** 预览回执写下的版本（artifactViewMeta[srcPath].version）。 */
  viewVersion?: number
  /** 属性面板的改稿是否在途（artifactDesignBusy[srcPath]）。 */
  publishing?: boolean
}): LintTarget {
  const art = artifactIdOfSrc(input.srcPath)
  if (!art) return { ok: false, reason: 'not-artifact' }
  if (String(input.type ?? '').trim() !== 'design') return { ok: false, reason: 'not-design' }
  const pinned = Number(input.pinned ?? 0) || 0
  const viewed = Number(input.viewVersion ?? 0) || 0
  const version = pinned > 0 ? pinned : viewed
  if (!(version > 0)) return { ok: false, reason: 'no-version' }
  if (input.publishing) return { ok: false, reason: 'publishing' }
  return { ok: true, id: art.id, version }
}

/**
 * 回执是不是一份**报告**（而不是失败回执）。
 *
 * 为什么不看 `ok`：报告自带的 ok 是"没有 error 级问题"，主进程的转发层会把 data 摊平进
 * 回执 —— 一份有 3 个 error 的报告会带着 `ok:false` 到达。用 ok 判成败会把"检查出问题"
 * 显示成"检查失败"，这是这个切片最容易踩的一脚。
 */
export function lintReplyLooksLikeReport(reply: ArtifactLintReply | null | undefined): boolean {
  if (!reply || typeof reply !== 'object') return false
  const counts = (reply as { counts?: unknown }).counts
  if (counts && typeof counts === 'object') return true
  if (Array.isArray(reply.issues)) return true
  return typeof reply.artifact_id === 'string' && reply.artifact_id !== '' && typeof reply.version === 'number'
}

function num(v: unknown): number {
  const n = Number(v)
  return Number.isFinite(n) && n > 0 ? Math.floor(n) : 0
}

function str(v: unknown): string {
  return typeof v === 'string' ? v : v == null ? '' : String(v)
}

/** 一条问题归一化：坏字段一律降级成安全值，绝不让一条脏数据炸掉整个列表。 */
export function normalizeLintIssue(raw: unknown): ArtifactLintIssue {
  const r = (raw && typeof raw === 'object' ? raw : {}) as Record<string, unknown>
  return {
    rule: str(r.rule).trim(),
    severity: str(r.severity).trim() === 'error' ? 'error' : 'warn',
    file: str(r.file).trim(),
    line: num(r.line),
    col: num(r.col),
    message: str(r.message),
    snippet: str(r.snippet),
  }
}

/** 问题计数：以报告给的 counts 为准，缺失时从 issues 现算（两者在 Go 侧永远对得上）。 */
export function lintCountsOf(report: ArtifactLintReport | undefined | null): ArtifactLintCounts {
  if (!report) return { error: 0, warn: 0 }
  const c = report.counts as ArtifactLintCounts | undefined
  if (c && typeof c === 'object' && Number.isFinite(Number(c.error)) && Number.isFinite(Number(c.warn))) {
    return { error: Math.max(0, Math.floor(Number(c.error) || 0)), warn: Math.max(0, Math.floor(Number(c.warn) || 0)) }
  }
  return lintCountsFromIssues(report.issues)
}

export function lintCountsFromIssues(issues: ArtifactLintIssue[] | undefined): ArtifactLintCounts {
  const out = { error: 0, warn: 0 }
  for (const it of issues ?? []) {
    if (it.severity === 'error') out.error++
    else out.warn++
  }
  return out
}

/**
 * 回执 → 完整报告（形状补齐 + 计数重算 + 版本兜底）。
 *
 * `fallbackVersion` 是**这次请求要的那一版**：回执没带版本时用它，否则"报告的版本"会变成
 * 0，徽标就会一直以为"这份结果不是当前版本的"而永远显示骨架屏。
 */
export function normalizeLintReply(
  reply: ArtifactLintReply | null | undefined,
  fallbackVersion: number,
): ArtifactLintReport {
  const rawIssues = reply?.issues
  const issues = Array.isArray(rawIssues) ? rawIssues.map(normalizeLintIssue) : []
  const declared = reply?.counts
  const counts: ArtifactLintCounts =
    declared && Number.isFinite(Number(declared.error)) && Number.isFinite(Number(declared.warn))
      ? { error: Math.max(0, Math.floor(Number(declared.error) || 0)), warn: Math.max(0, Math.floor(Number(declared.warn) || 0)) }
      : lintCountsFromIssues(issues)
  const tokens: Record<string, number> = {}
  const rawTokens = reply?.tokens
  if (rawTokens && typeof rawTokens === 'object') {
    for (const [k, v] of Object.entries(rawTokens)) {
      const n = Number(v)
      if (Number.isFinite(n)) tokens[String(k)] = n
    }
  }
  return {
    // 报告自己的 ok 只有一条判据（与 Go 一致）：没有 error 级问题。
    ok: counts.error === 0,
    artifact_id: str(reply?.artifact_id).trim(),
    version: num(reply?.version) || num(fallbackVersion),
    version_id: str(reply?.version_id),
    kind: str(reply?.kind),
    boards: Array.isArray(reply?.boards) ? (reply?.boards ?? []).map((b) => str(b)).filter(Boolean) : [],
    counts,
    issues,
    truncated: reply?.truncated === true,
    tokens,
    warnings: Array.isArray(reply?.warnings) ? (reply?.warnings ?? []).map((w) => str(w).trim()).filter(Boolean) : [],
  }
}

/**
 * 问题排序：**错误优先**，其次按文件/行/列/规则（字典序）。
 *
 * Go 已经按 (file, offset, rule) 排好，这里重排的唯一目的是把 error 提到前面 —— 报告
 * 可能被截断，用户在 30 行里先看到能挡住发布的那几条。
 */
export function sortLintIssues(issues: ArtifactLintIssue[] | undefined): ArtifactLintIssue[] {
  const rank = (s: string) => (s === 'error' ? 0 : 1)
  return [...(issues ?? [])].sort(
    (a, b) =>
      rank(a.severity) - rank(b.severity) ||
      a.file.localeCompare(b.file) ||
      a.line - b.line ||
      a.col - b.col ||
      a.rule.localeCompare(b.rule),
  )
}

export interface LintIssueRows {
  /** 要列出来的那几行（已排序、已截到 limit）。 */
  rows: ArtifactLintIssue[]
  /** 报告里一共有多少条。 */
  total: number
  /** 因为 limit 没列出来的条数。 */
  hidden: number
  /** 结果不完整（bridge 截断，或我们没列完）。 */
  truncated: boolean
}

export function lintIssueRows(report: ArtifactLintReport | undefined, limit = LINT_ISSUE_LIMIT): LintIssueRows {
  const all = sortLintIssues(report?.issues)
  const cap = Math.max(0, Math.floor(limit))
  const rows = all.slice(0, cap)
  const hidden = Math.max(0, all.length - rows.length)
  return { rows, total: all.length, hidden, truncated: report?.truncated === true || hidden > 0 }
}

/** `file:line[:col]`（工作区相对路径，与 data-src 同一口径）。 */
export function lintIssueLocation(issue: ArtifactLintIssue): string {
  const file = String(issue.file ?? '').trim()
  const line = Number(issue.line) || 0
  const col = Number(issue.col) || 0
  if (!file) return line > 0 ? `:${line}` : ''
  if (line <= 0) return file
  return col > 0 ? `${file}:${line}:${col}` : `${file}:${line}`
}

/** 行内短位置（浮层只有 ~320px：完整路径放 title，行内只留文件名）。 */
export function lintIssueWhere(issue: ArtifactLintIssue): string {
  const file = String(issue.file ?? '').trim()
  const line = Number(issue.line) || 0
  const base = file ? file.slice(file.lastIndexOf('/') + 1) : ''
  if (!base) return line > 0 ? `:${line}` : ''
  return line > 0 ? `${base}:${line}` : base
}

/** 规则 id → 文案（未知规则原样显示 id：它是协议常量，比一句"未知问题"更有用）。 */
export function lintRuleLabel(rule: string, t: (key: string) => string): string {
  const r = String(rule ?? '').trim()
  if (!r) return ''
  return (LINT_RULES as readonly string[]).includes(r) ? t(`artifacts.lint.rule.${r}`) : r
}

/** snippet 折成一行并限长：报告里的 snippet 可能带换行/大段空白，直接渲染会把行高撑爆。 */
export function lintSnippetText(snippet: string, max = 140): string {
  const s = String(snippet ?? '').replace(/\s+/g, ' ').trim()
  if (!s) return ''
  const cap = Math.max(1, Math.floor(max))
  return s.length > cap ? `${s.slice(0, cap - 1)}…` : s
}

export type LintBadgeKind = 'hidden' | 'loading' | 'clean' | 'issues' | 'error' | 'unsupported'

export interface LintBadgeModel {
  kind: LintBadgeKind
  errors: number
  warns: number
  /** 模型对应的版本（kind = clean/issues 时就是报告的那一版）。 */
  version: number
  error?: string
}

/**
 * 徽标该长什么样（唯一的判定处，组件只按 kind 渲染）。
 *
 * 两条硬规则：
 *  · 非 design / 没有版本 → hidden（工具条不是放"不可用"提示的地方）；
 *  · 缓存条目的版本 ≠ 当前版本 → loading（旧报告不能冒充新版本：宁可一秒钟的骨架屏，
 *    也不要一个"2 个错误"其实是上一版的数字）。
 */
export function lintBadgeModel(input: {
  isDesign: boolean
  version: number
  entry?: ArtifactLintEntry
}): LintBadgeModel {
  const version = Number(input.version) || 0
  const hidden: LintBadgeModel = { kind: 'hidden', errors: 0, warns: 0, version }
  if (!input.isDesign || !(version > 0)) return hidden
  const entry = input.entry
  if (!entry || entry.status === 'idle') return { ...hidden, kind: 'loading' }
  if (entry.status === 'unsupported') return { ...hidden, kind: 'unsupported' }
  if (entry.version !== version) return { ...hidden, kind: 'loading' }
  if (entry.status === 'loading') return { ...hidden, kind: 'loading' }
  if (entry.status === 'error') return { ...hidden, kind: 'error', error: entry.error ?? '' }
  const report = entry.report
  if (!report) return { ...hidden, kind: 'error', error: entry.error ?? '' }
  const counts = lintCountsOf(report)
  return {
    kind: counts.error > 0 || counts.warn > 0 ? 'issues' : 'clean',
    errors: counts.error,
    warns: counts.warn,
    version: entry.version,
  }
}
