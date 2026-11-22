// ArtifactLintBadge.tsx —— 设计产物的 tokens lint 徽标 + 问题浮层（D3-A Slice 6b）。
//
// 位置：产物工具条里、画板切换之后（WebTab 渲染）。只在 **design** 产物 + **有版本号** 时
// 出现 —— 非 design 由 bridge 回 UNSUPPORTED，没有版本号就不知道检查的是哪一版。
//
// 四个可见状态（判定全在 lib/artifactLint.ts 的 lintBadgeModel，组件只按 kind 渲染）：
//   · loading —— 两根安静的骨架条（不转 spinner：这不是"在等用户"，是"后台在算"）；
//   · issues  —— 错误点 + 数量、提醒点 + 数量（为 0 的那一档不占位置）；
//   · clean   —— 一个低调的勾（没有数字可看时，勾本身就是结论）；
//   · error   —— 紧凑的错误入口（"!" + 原因在 title 里），点开浮层看原因并重试。
// 能力缺失（旧 preload / 本切片尚未接通 IPC）→ **不渲染**：那是"这个构建没有 lint"，
// 不是"lint 失败"，给每个设计标签挂一个永远打不开的坏徽标比不显示更糟。
//
// 为什么是浮层而不是内联展开：工具条高度固定（`.artifact-toolbar` 44px），内联展开会把
// `.browser-shot` 往下推 —— 原生视图的 rect 是**外部**状态，一次推挤就跟着重排，开合会
// 让预览画面抖一下。浮层不动布局。
//
// 为什么浮层 portal 到 body：工具条在右栏里，祖先有 overflow 与原生视图的层叠；
// portal + position: fixed 才能保证不被裁切。**原生视图恒合成在 DOM 之上**，所以打开
// 期间由 WebTab 先隐藏视图（与 boardMenuOpen / menuOpen 同一道闸门）。
//
// 交互纪律（与画板切换器同一套，键盘用户不该学第二套）：
//   · Enter/Space/↑↓ 打开；↑↓/Home/End 在问题之间移动；Enter/Space 复制该行位置
//     （读列表最常做的下一步就是"去那一行看看"，而这里**不导航** —— 不打断预览）；
//   · Esc 关闭并回焦触发钮，Tab 关闭（不困住焦点），外部点击关闭；
//   · 焦点环用 box-shadow 内描边（与 .at-board-item 一致），不靠浏览器默认 outline。
import { useCallback, useEffect, useId, useLayoutEffect, useMemo, useRef, useState } from 'react'
import { createPortal } from 'react-dom'
import { useT } from '../i18n'
import { copyText } from '../lib/clipboard'
import { placeBoardPopover } from '../lib/artifactBoards'
import {
  LINT_ISSUE_LIMIT,
  lintBadgeModel,
  lintCountsOf,
  lintIssueLocation,
  lintIssueRows,
  lintIssueWhere,
  lintRuleLabel,
  lintSnippetText,
  type LintBadgeModel,
  type LintIssueRows,
} from '../lib/artifactLint'
import type { ArtifactLintReport } from '../transport/types'
import { artifactIdOfSrc } from '../lib/artifactTab'
import { useAppStore } from '../store/useAppStore'

/** 浮层宽度（与 index.css 的 `.at-lint-pop` 保持一致；定位要提前知道宽度才能夹边）。 */
const POP_W = 348

export function ArtifactLintBadge({
  srcPath,
  onOpenChange,
}: {
  srcPath: string
  /** 浮层开合（WebTab 用它隐藏原生视图：视图恒在 DOM 之上，不隐藏会盖住浮层）。 */
  onOpenChange?: (open: boolean) => void
}) {
  const t = useT()
  const designType = useAppStore((s) => s.artifactDesign[srcPath]?.capability.type ?? '')
  const listedType = useAppStore((s) => {
    const id = artifactIdOfSrc(srcPath)?.id
    return id ? s.artifacts.items.find((it) => it.id === id)?.type ?? '' : ''
  })
  const viewVersion = useAppStore((s) => Number(s.artifactViewMeta[srcPath]?.version ?? 0) || 0)
  const publishing = useAppStore((s) => s.artifactDesignBusy[srcPath] === true)
  const entry = useAppStore((s) => s.artifactLint[srcPath])
  const fetchLint = useAppStore((s) => s.fetchArtifactLint)

  const [open, setOpen] = useState(false)
  const [pos, setPos] = useState<{ placement: 'down' | 'up'; left: number; top: number; maxHeight: number } | null>(null)
  const [activeIdx, setActiveIdx] = useState(0)
  const [copiedIdx, setCopiedIdx] = useState(-1)
  const triggerRef = useRef<HTMLButtonElement>(null)
  const popRef = useRef<HTMLDivElement>(null)
  const rowRefs = useRef<(HTMLDivElement | null)[]>([])
  const copyTimer = useRef<ReturnType<typeof setTimeout> | null>(null)
  const popId = useId()

  const art = artifactIdOfSrc(srcPath)
  // 版本：钉住的版本优先（`artifact:<id>@vN`），否则用预览回执写下的那一版。
  const version = art?.version && art.version > 0 ? art.version : viewVersion
  // 类型：preview 回执的 capability.type 是能力事实，列表里的 type 只是兜底。
  const type = String(designType || listedType)
  const isDesign = type === 'design'
  const model = lintBadgeModel({ isDesign, version, entry })
  const report = entry?.version === version ? entry.report : undefined
  // 排序/截断只在报告换了一份时才重算：工具条上的其它状态变化（选区、草稿、忙闲）
  // 不该带着 200 条问题重排一遍。
  const counts = useMemo(() => lintCountsOf(report), [report])
  const rows = useMemo(() => lintIssueRows(report, LINT_ISSUE_LIMIT), [report])

  // —— 拉取：挂在"设计产物 + 版本"上，每版一次（store 里按版本缓存 + 在途去重）——
  useEffect(() => {
    if (!isDesign || !(version > 0)) return
    // 改稿在途（publish in flight）：现在拉到的报告会在版本前移后立刻作废，等新版本
    // 出来再拉（版本变化会再次触发这个 effect）。store 里也有一道同样的闸门。
    if (publishing) return
    void fetchLint(srcPath)
  }, [srcPath, isDesign, version, publishing, fetchLint])

  // 开合状态外发（WebTab → 隐藏原生视图）。卸载也要复位：工具条折叠时组件会卸载，
  // 只发 true 不发 false 会让预览画面一直黑着。
  useEffect(() => {
    onOpenChange?.(open)
  }, [open, onOpenChange])
  useEffect(() => () => onOpenChange?.(false), [onOpenChange])
  useEffect(() => () => {
    if (copyTimer.current) clearTimeout(copyTimer.current)
  }, [])

  const close = useCallback((refocus = false) => {
    setOpen(false)
    setPos(null)
    setCopiedIdx(-1)
    if (refocus) triggerRef.current?.focus()
  }, [])

  // 徽标退场（版本没了 / 变成非 design）：浮层留着就是一个没有锚点的孤儿。
  useEffect(() => {
    if ((model.kind === 'hidden' || model.kind === 'unsupported') && open) {
      setOpen(false)
      setPos(null)
    }
  }, [model.kind, open])

  // 浮层定位：先量再画（layout effect 在 paint 之前跑，用户看不到 0,0 那一帧）。
  useLayoutEffect(() => {
    if (!open) return
    const measure = () => {
      const btn = triggerRef.current
      const pop = popRef.current
      if (!btn || !pop) return
      const a = btn.getBoundingClientRect()
      const r = pop.getBoundingClientRect()
      setPos(placeBoardPopover(
        { left: a.left, top: a.top, right: a.right, bottom: a.bottom },
        { width: Math.max(POP_W, r.width), height: r.height },
        { width: window.innerWidth, height: window.innerHeight },
      ))
    }
    measure()
    // 窗口尺寸变化 / 祖先滚动（右栏可以滚）→ 重新贴回锚点，而不是关掉浮层：
    // 用户滚一下就把浮层弄没，比浮层跟着动更像 bug。
    const onScroll = (e: Event) => {
      if (popRef.current && e.target instanceof Node && popRef.current.contains(e.target)) return
      measure()
    }
    window.addEventListener('resize', measure)
    window.addEventListener('scroll', onScroll, true)
    return () => {
      window.removeEventListener('resize', measure)
      window.removeEventListener('scroll', onScroll, true)
    }
  }, [open, model.kind, rows.total])

  // 外部点击关闭（capture：右栏自己有 pointerdown 处理，冒泡阶段可能被 stopPropagation）。
  useEffect(() => {
    if (!open) return
    const onDown = (e: PointerEvent) => {
      const target = e.target instanceof Node ? e.target : null
      if (!target) return
      if (popRef.current?.contains(target) || triggerRef.current?.contains(target)) return
      close()
    }
    document.addEventListener('pointerdown', onDown, true)
    return () => document.removeEventListener('pointerdown', onDown, true)
  }, [open, close])

  // 打开时把焦点放到第一行（没有行 → 浮层本体）。roving tabindex：只有当前行是 Tab 位，
  // 方向键移动的是**焦点**而不是一个 aria 指针 —— 读屏会自然播报行内容，也省掉
  // "listbox 没被聚焦时 aria-activedescendant 不生效"这个坑。
  // 用 rows.total 而不是 rows.rows 做依赖：加载完变成 ready 时列表才出现，那时要补一次聚焦。
  useEffect(() => {
    if (!open) return
    setActiveIdx(0)
    const raf = requestAnimationFrame(() => {
      if (rows.total > 0) rowRefs.current[0]?.focus()
      else popRef.current?.focus()
    })
    return () => cancelAnimationFrame(raf)
  }, [open, rows.total])

  if (model.kind === 'hidden' || model.kind === 'unsupported') return null

  // vNum 是裸版本号（文案模板自己带 `v{v}`），vLabel 是显示用的 `v3` —— 两者分开，
  // 否则模板里的 v 会跟这里的前缀叠成 "vv3"（SSR 渲染测试钉住过这一条）。
  const vNum = String(model.version || version)
  const vLabel = `v${vNum}`
  const metaText = t('artifacts.lint.meta')
    .replace('{boards}', String(report?.boards?.length ?? 0))
    .replace('{tokens}', String(Object.keys(report?.tokens ?? {}).length))
  const countsText = t('artifacts.lint.badgeIssues')
    .replace('{e}', String(counts.error))
    .replace('{w}', String(counts.warn))

  // 触发钮的可读文本（aria + title 同一份口径：两处不一致会让读屏与悬停说两件事）。
  const badgeLabel =
    model.kind === 'loading'
      ? t('artifacts.lint.loading')
      : model.kind === 'clean'
        ? t('artifacts.lint.badgeAriaClean').replace('{v}', vNum)
        : model.kind === 'error'
          ? t('artifacts.lint.badgeAriaError').replace('{err}', model.error || t('artifacts.lint.errorFallback'))
          : t('artifacts.lint.badgeAriaIssues').replace('{v}', vNum).replace('{e}', String(counts.error)).replace('{w}', String(counts.warn))
  const badgeTitle =
    model.kind === 'loading'
      ? t('artifacts.lint.loading')
      : model.kind === 'clean'
        ? `${t('artifacts.lint.badgeClean').replace('{v}', vNum)} · ${metaText}`
        : model.kind === 'error'
          ? t('artifacts.lint.badgeErrorTitle').replace('{err}', model.error || t('artifacts.lint.errorFallback'))
          : `${vLabel} · ${countsText}`

  const copyRow = (i: number) => {
    const row = rows.rows[i]
    if (!row) return
    const text = lintIssueLocation(row)
    void copyText(text).then((ok) => {
      setCopiedIdx(ok ? i : -2)
      if (copyTimer.current) clearTimeout(copyTimer.current)
      copyTimer.current = setTimeout(() => setCopiedIdx(-1), 1400)
    })
  }

  const onTriggerKey = (e: React.KeyboardEvent<HTMLButtonElement>) => {
    if (e.key === 'ArrowDown' || e.key === 'ArrowUp') {
      e.preventDefault()
      if (!open) setOpen(true)
    }
  }

  const onPopKey = (e: React.KeyboardEvent<HTMLDivElement>) => {
    if (e.key === 'Escape') {
      e.preventDefault()
      e.stopPropagation()
      close(true)
      return
    }
    if (e.key === 'Tab') {
      // Tab 不困住焦点：这是一份只读报告，用户想顺着工具条走下去是合理的。
      close()
      return
    }
    if (e.key === 'ArrowDown' || e.key === 'ArrowUp' || e.key === 'Home' || e.key === 'End') {
      const n = rows.rows.length
      if (!n) return
      e.preventDefault()
      let next: number
      if (e.key === 'Home') next = 0
      else if (e.key === 'End') next = n - 1
      else if (e.key === 'ArrowDown') next = (activeIdx + 1) % n
      else next = (activeIdx - 1 + n) % n
      setActiveIdx(next)
      rowRefs.current[next]?.focus()
      return
    }
    if (e.key === 'Enter' || e.key === ' ') {
      if (!rows.rows.length) return
      e.preventDefault()
      copyRow(activeIdx)
    }
  }

  const clean = model.kind === 'clean'

  return (
    <>
      <button
        ref={triggerRef}
        type="button"
        className={`at-lint ${model.kind}${open ? ' open' : ''}`}
        aria-haspopup="dialog"
        aria-expanded={open}
        aria-controls={open ? popId : undefined}
        aria-busy={model.kind === 'loading' || undefined}
        aria-label={badgeLabel}
        title={badgeTitle}
        onClick={() => {
          if (open) close()
          else setOpen(true)
        }}
        onKeyDown={onTriggerKey}
        data-at-lint=""
      >
        {model.kind === 'loading' ? (
          <>
            <span className="at-lint-skel" aria-hidden="true" />
            <span className="at-lint-skel short" aria-hidden="true" />
          </>
        ) : clean ? (
          <svg className="at-lint-check" viewBox="0 0 16 16" width="12" height="12" aria-hidden="true">
            <path d="m3.5 8.5 3 3 6-6.5" fill="none" stroke="currentColor" strokeWidth="1.8" strokeLinecap="round" strokeLinejoin="round" />
          </svg>
        ) : model.kind === 'error' ? (
          <svg className="at-lint-bang" viewBox="0 0 16 16" width="12" height="12" aria-hidden="true">
            <path d="M8 2.2 14.4 13H1.6L8 2.2Z" fill="none" stroke="currentColor" strokeWidth="1.4" strokeLinejoin="round" />
            <path d="M8 6v3.2" stroke="currentColor" strokeWidth="1.4" strokeLinecap="round" />
            <circle cx="8" cy="11.3" r="0.75" fill="currentColor" />
          </svg>
        ) : (
          <>
            {counts.error > 0 ? (
              <span className="at-lint-count">
                <span className="at-lint-dot err" aria-hidden="true" />
                <span className="at-lint-num">{counts.error}</span>
              </span>
            ) : null}
            {counts.warn > 0 ? (
              <span className="at-lint-count">
                <span className="at-lint-dot warn" aria-hidden="true" />
                <span className="at-lint-num">{counts.warn}</span>
              </span>
            ) : null}
          </>
        )}
      </button>
      {open
        ? createPortal(
            <div
              ref={popRef}
              id={popId}
              className={`at-lint-pop${pos ? ` ${pos.placement}` : ''}`}
              role="dialog"
              aria-label={t('artifacts.lint.title')}
              tabIndex={-1}
              onKeyDown={onPopKey}
              style={pos
                ? { left: pos.left, top: pos.top, maxHeight: pos.maxHeight }
                // 第一帧（还没量）先藏起来，避免出现在左上角再跳过去。
                : { left: 0, top: 0, visibility: 'hidden' }}
            >
              <ArtifactLintPopoverBody
                model={model}
                report={report}
                rows={rows}
                activeIdx={activeIdx}
                copiedIdx={copiedIdx}
                popId={popId}
                onActive={setActiveIdx}
                rowRef={(i, el) => { rowRefs.current[i] = el }}
                onCopy={copyRow}
                onRetry={() => void fetchLint(srcPath, { force: true })}
                onClose={() => close(true)}
              />
            </div>,
            document.body,
          )
        : null}
    </>
  )
}

/**
 * 浮层内容（头部 + 计数 + 问题列表 + 说明 + 脚注）。
 *
 * 为什么单独拆成导出的组件：这是**唯一**能被 SSR 渲染测试覆盖的部分（浮层本身是
 * portal + 只在 open 时渲染，SSR 里两样都不成立）。列表的截断/说明/空态恰好是最容易
 * "看起来没坏"的地方（少列 15 条却不说 = 用户以为只有 30 处）。
 * 纯展示：状态与回调全部由父组件传入，自己不读 store。
 */
export function ArtifactLintPopoverBody({
  model,
  report,
  rows,
  activeIdx,
  copiedIdx,
  popId,
  onActive,
  rowRef,
  onCopy,
  onRetry,
  onClose,
}: {
  model: LintBadgeModel
  report?: ArtifactLintReport
  rows: LintIssueRows
  activeIdx: number
  copiedIdx: number
  popId: string
  onActive: (i: number) => void
  rowRef: (i: number, el: HTMLDivElement | null) => void
  onCopy: (i: number) => void
  onRetry: () => void
  onClose: () => void
}) {
  const t = useT()
  const counts = lintCountsOf(report)
  const vLabel = `v${model.version}`
  const metaText = t('artifacts.lint.meta')
    .replace('{boards}', String(report?.boards?.length ?? 0))
    .replace('{tokens}', String(Object.keys(report?.tokens ?? {}).length))

  return (
    <>
    <div className="at-lint-pop-head">
      <span className="at-lint-pop-title">{t('artifacts.lint.title')}</span>
      <span className="at-lint-pop-ver mono">{vLabel}</span>
      <span className="at-lint-pop-spacer" />
      <button
        type="button"
        className="at-lint-pop-x"
        aria-label={t('artifacts.lint.close')}
        title={t('artifacts.lint.close')}
        onClick={onClose}
      >
        <svg viewBox="0 0 16 16" width="11" height="11" aria-hidden="true">
          <path d="m4 4 8 8M12 4l-8 8" fill="none" stroke="currentColor" strokeWidth="1.6" strokeLinecap="round" />
        </svg>
      </button>
    </div>

    {model.kind === 'loading' ? (
      <div className="at-lint-pop-loading" role="status" aria-busy="true">
        <span className="at-lint-skel" aria-hidden="true" />
        <span className="at-lint-skel" aria-hidden="true" />
        <span className="at-lint-skel short" aria-hidden="true" />
        <span className="at-lint-pop-note">{t('artifacts.lint.loading')}</span>
      </div>
    ) : model.kind === 'error' ? (
      <div className="at-lint-pop-error" role="alert">
        <div className="at-lint-pop-error-msg">{model.error || t('artifacts.lint.errorFallback')}</div>
        <div className="at-lint-pop-note">{t('artifacts.lint.errorHint')}</div>
        <button type="button" className="at-lint-retry" onClick={onRetry}>
          {t('artifacts.lint.retry')}
        </button>
      </div>
    ) : (
      <>
        <div className="at-lint-pop-counts">
          <span className={`at-lint-pill${counts.error > 0 ? ' err' : ''}`}>
            <span className="at-lint-dot err" aria-hidden="true" />
            {t('artifacts.lint.countsError').replace('{n}', String(counts.error))}
          </span>
          <span className={`at-lint-pill${counts.warn > 0 ? ' warn' : ''}`}>
            <span className="at-lint-dot warn" aria-hidden="true" />
            {t('artifacts.lint.countsWarn').replace('{n}', String(counts.warn))}
          </span>
          <button
            type="button"
            className="at-lint-refresh"
            title={t('artifacts.lint.retry')}
            aria-label={t('artifacts.lint.retry')}
            onClick={onRetry}
          >
            <svg viewBox="0 0 16 16" width="12" height="12" aria-hidden="true">
              <path d="M13 8a5 5 0 1 1-1.6-3.7M13 2.6V5h-2.4" fill="none" stroke="currentColor" strokeWidth="1.5" strokeLinecap="round" strokeLinejoin="round" />
            </svg>
          </button>
        </div>

        {rows.total === 0 ? (
          <div className="at-lint-empty">
            <svg viewBox="0 0 16 16" width="14" height="14" aria-hidden="true">
              <path d="m3.5 8.5 3 3 6-6.5" fill="none" stroke="currentColor" strokeWidth="1.8" strokeLinecap="round" strokeLinejoin="round" />
            </svg>
            <span>{t('artifacts.lint.clean')}</span>
          </div>
        ) : (
          <div className="at-lint-issues" role="listbox" aria-label={t('artifacts.lint.title')}>
            {rows.rows.map((it, i) => {
              const where = lintIssueWhere(it)
              const severity = it.severity === 'error' ? t('artifacts.lint.severityError') : t('artifacts.lint.severityWarn')
              const snip = lintSnippetText(it.snippet)
              return (
                <div
                  key={`${it.file}:${it.line}:${it.col}:${it.rule}:${i}`}
                  ref={(el) => rowRef(i, el)}
                  id={`${popId}-row-${i}`}
                  role="option"
                  aria-selected={i === activeIdx}
                  aria-label={t('artifacts.lint.issueAria')
                    .replace('{severity}', severity)
                    .replace('{rule}', lintRuleLabel(it.rule, t))
                    .replace('{where}', where)
                    .replace('{message}', it.message)}
                  tabIndex={i === activeIdx ? 0 : -1}
                  className={`at-lint-issue ${it.severity}${i === activeIdx ? ' on' : ''}`}
                  title={`${lintIssueLocation(it)}\n${t('artifacts.lint.copyHint')}`}
                  onMouseEnter={() => onActive(i)}
                  onFocus={() => onActive(i)}
                  onClick={() => onCopy(i)}
                >
                  <span className="at-lint-issue-top">
                    <span className="at-lint-dot" aria-hidden="true" />
                    <span className="at-lint-rule">{lintRuleLabel(it.rule, t)}</span>
                    <span className="at-lint-where mono">{where}</span>
                    {copiedIdx === i ? <span className="at-lint-copied">{t('artifacts.lint.copied')}</span> : null}
                  </span>
                  <span className="at-lint-msg">{it.message}</span>
                  {snip ? <span className="at-lint-snip mono">{snip}</span> : null}
                </div>
              )
            })}
          </div>
        )}

        {rows.hidden > 0 ? (
          <div className="at-lint-pop-note">{t('artifacts.lint.more').replace('{n}', String(rows.hidden))}</div>
        ) : null}
        {report?.truncated ? (
          <div className="at-lint-pop-note warn">{t('artifacts.lint.truncated')}</div>
        ) : null}
        {report?.warnings?.length ? (
          <div className="at-lint-warnings">
            <div className="at-lint-warnings-head">{t('artifacts.lint.warnings')}</div>
            {report.warnings.map((w, i) => (
              <div className="at-lint-warn" key={i}>{w}</div>
            ))}
          </div>
        ) : null}
        <div className="at-lint-pop-foot">
          <span>{metaText}</span>
          {copiedIdx === -2 ? <span className="at-lint-copied bad">{t('artifacts.lint.copyFail')}</span> : null}
        </div>
      </>
    )}
    </>
  )
}
