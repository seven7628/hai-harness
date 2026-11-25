// 板级评论层（P2-D，契约 §2.3）：世界坐标钉点 + 新建气泡 + 评论卡 + 面板。
//
// 挂载点只有一个：BoardCanvas 的**世界层**里一个 `<BoardComments />`（契约 §0 的并行
// 边界）。为什么必须在世界层：钉点存的是世界坐标，而画布用一次
// `translate(viewport) scale(k)` 变换世界层 —— 挂在外面就得自己算一遍平移缩放，两套
// 数学迟早会错开。
//
// 但"面板"是**屏幕坐标**的东西（它贴在画布右上角，不该跟着画布缩放）。所以这里有两种
// 定位：
//   · 钉点 / 气泡 / 评论卡：世界坐标（`left/top` = 世界坐标），尺寸靠 `scale(1/k)` 反
//     缩放，屏幕大小恒定（与节点缩放手柄同一条纪律）；
//   · 面板：把屏幕坐标反解回世界坐标（`(screen - viewport) / k`）+ `scale(1/k)`，
//     视觉上钉在画布右上角。
//
// 数据纪律：组件**不写文档**。每个文档动作都是一次 store action（一次 commitBoard =
// 一条历史 + 一次保存）；草稿正文只进临时态（`commentDraft`），绝不因为"打了几个字"
// 就往撤销栈里塞东西。
import { useEffect, useMemo, useRef, useState } from 'react'
import { useLang, useT } from '../../i18n'
import { useBoardStore } from '../../store/useBoardStore'
import { useOverlayOpen } from '../../lib/boardOverlay'
import {
  commentCounts,
  commentNumbering,
  formatCommentTime,
  sortCommentsForPanel,
  visibleComments,
} from '../../lib/boardComments'
import './boardComments.css'

/** 面板宽（屏幕 px）。 */
const PANEL_W = 296
/** 面板距画布右上角的边距（屏幕 px）。 */
const PANEL_MARGIN = 12
/** 面板的顶边：让开顶部的对比条（它也是屏幕坐标，顶部居中）。 */
const PANEL_TOP = 56
/** 评论卡的宽（屏幕 px）。 */
const CARD_W = 268

/**
 * 评论错误码 → 文案。未知码走 unknown：静默失败比报错更难查（用户会以为点了没反应）。
 */
function errorText(code: string, t: (k: string) => string): string {
  if (!code) return ''
  const known = [
    'empty-body', 'body-too-long', 'author-too-long', 'too-many',
    'invalid-coord', 'invalid-id', 'invalid-time', 'not-found',
  ]
  return known.includes(code) ? t(`bd.cm.err.${code}`) : t('bd.cm.err.unknown')
}

/** 面板里的一行：编号 + 正文 + 作者/时间 + 动作（解决/重开、删除两步确认）。 */
function CommentRow(props: {
  id: string
  no: number
  body: string
  author: string
  time: string
  resolved: boolean
  active: boolean
}) {
  const t = useT()
  const { id, no, body, author, time, resolved, active } = props
  const [confirming, setConfirming] = useState(false)
  // 二次确认不落盘也不进 store：它只是"这个按钮现在是不是红色"，换板/换筛选就该复位。
  useEffect(() => {
    if (!active) setConfirming(false)
  }, [active])

  return (
    <li className={`board-cm-row${resolved ? ' is-resolved' : ''}${active ? ' is-active' : ''}`}>
      <button
        type="button"
        className="board-cm-row-main"
        data-board-comment-item={id}
        title={t('bd.cm.focusHint')}
        onClick={() => {
          const st = useBoardStore.getState()
          st.setActiveComment(id)
          st.focusBoardComment(id)
        }}
      >
        <span className="board-cm-no" aria-hidden="true">{no}</span>
        <span className="board-cm-row-text">
          <span className="board-cm-row-body">{body}</span>
          <span className="board-cm-row-meta">
            {author ? <span className="board-cm-author">{author}</span> : null}
            <span className="board-cm-time">{time}</span>
            {resolved ? <span className="board-cm-badge">{t('bd.cm.resolved')}</span> : null}
          </span>
        </span>
      </button>
      <div className="board-cm-row-acts">
        {resolved ? (
          <button
            type="button"
            className="board-cm-act"
            data-board-comment-reopen={id}
            title={t('bd.cm.reopenHint')}
            onClick={() => useBoardStore.getState().reopenBoardComment(id)}
          >
            {t('bd.cm.reopen')}
          </button>
        ) : (
          <button
            type="button"
            className="board-cm-act"
            data-board-comment-resolve={id}
            title={t('bd.cm.resolveHint')}
            onClick={() => useBoardStore.getState().resolveBoardComment(id)}
          >
            {t('bd.cm.resolve')}
          </button>
        )}
        {confirming ? (
          <>
            <button
              type="button"
              className="board-cm-act is-danger"
              data-board-comment-delete-confirm={id}
              onClick={() => {
                setConfirming(false)
                useBoardStore.getState().deleteBoardComment(id)
              }}
            >
              {t('bd.cm.deleteConfirm')}
            </button>
            <button
              type="button"
              className="board-cm-act"
              data-board-comment-delete-cancel={id}
              onClick={() => setConfirming(false)}
            >
              {t('bd.cm.cancel')}
            </button>
          </>
        ) : (
          <button
            type="button"
            className="board-cm-act is-quiet"
            data-board-comment-delete={id}
            title={t('bd.cm.deleteHint')}
            onClick={() => setConfirming(true)}
          >
            {t('bd.cm.delete')}
          </button>
        )}
      </div>
    </li>
  )
}

export default function BoardComments() {
  const t = useT()
  const lang = useLang()
  const ready = useBoardStore((s) => s.ready)
  const comments = useBoardStore((s) => s.board.comments)
  const mode = useBoardStore((s) => s.commentMode)
  const draft = useBoardStore((s) => s.commentDraft)
  const activeId = useBoardStore((s) => s.activeCommentId)
  const panelOpen = useBoardStore((s) => s.commentsPanelOpen)
  const showResolved = useBoardStore((s) => s.showResolvedComments)
  const viewport = useBoardStore((s) => s.viewport)
  const size = useBoardStore((s) => s.size)
  const error = useBoardStore((s) => s.commentError)
  const inputRef = useRef<HTMLTextAreaElement>(null)

  // 评论模式 = 画布键盘让位（Esc / 方向键 / Delete 都归这一层）。面板不登记：它是
  // 非模态的（开着也能继续编辑画布），与 Ask 条同一条纪律。
  useOverlayOpen(mode)

  // —— 快捷键：c 进/出评论模式，Esc 按层级退出（草稿 → 评论卡 → 模式）——
  //
  // 用**捕获**阶段挂在 window：画布自己的 keydown 也在 window（冒泡），捕获先跑，
  // 才能保证"评论模式下按 Esc"先关评论而不是先清选区。
  useEffect(() => {
    const onKey = (e: KeyboardEvent): void => {
      const el = e.target as HTMLElement | null
      const typing = !!el && (el.tagName === 'INPUT' || el.tagName === 'TEXTAREA' ||
        el.isContentEditable || !!el.closest('input, textarea, [contenteditable="true"]'))
      const st = useBoardStore.getState()
      if (e.key === 'Escape') {
        if (st.commentDraft) {
          e.preventDefault()
          e.stopPropagation()
          st.cancelCommentDraft()
          return
        }
        if (st.activeCommentId) {
          e.preventDefault()
          e.stopPropagation()
          st.setActiveComment(undefined)
          return
        }
        if (st.commentMode) {
          e.preventDefault()
          e.stopPropagation()
          st.setCommentMode(false)
        }
        return
      }
      // 输入框里的 c 是文字；带修饰键的 c（Cmd+C 复制）也不是模式开关。
      if (typing || e.metaKey || e.ctrlKey || e.altKey) return
      if (e.key !== 'c' && e.key !== 'C') return
      if (!st.ready) return
      e.preventDefault()
      e.stopPropagation()
      st.toggleCommentMode()
    }
    window.addEventListener('keydown', onKey, true)
    return () => window.removeEventListener('keydown', onKey, true)
  }, [])

  // 草稿出现就把焦点交给输入框（键盘用户不必再 Tab 一次）。位置变化也要重新聚焦：
  // 在别处点一下只是"换个钉点"，正文还要接着写。依赖整个 draft 而不是 x/y：
  // 它每次都是新对象，重复 focus() 是幂等的，比手工拆依赖更不容易漏。
  useEffect(() => {
    if (!draft) return
    const id = window.setTimeout(() => inputRef.current?.focus(), 0)
    return () => window.clearTimeout(id)
  }, [draft])

  const list = useMemo(() => comments ?? [], [comments])
  const numbering = useMemo(() => commentNumbering(list), [list])
  const counts = commentCounts(list)
  const pins = visibleComments(list, showResolved)
  const active = activeId ? list.find((c) => c.id === activeId) : undefined
  const sorted = sortCommentsForPanel(list)
  const openRows = sorted.filter((c) => c.resolvedAt === undefined)
  const resolvedRows = sorted.filter((c) => c.resolvedAt !== undefined)

  // 反缩放系数：世界层整体 scale(k)，钉点/卡片/面板要保持屏幕尺寸就得乘 1/k。
  const k = viewport.k > 0 ? viewport.k : 1
  const inv = 1 / k

  // 面板的屏幕 → 世界反解（见文件头注释）。
  const panelStyle = {
    left: (size.w - PANEL_W - PANEL_MARGIN - viewport.x) * inv,
    top: (PANEL_TOP - viewport.y) * inv,
    width: PANEL_W,
    transform: `scale(${inv})`,
    transformOrigin: 'top left',
  } as const

  if (!ready) return null

  return (
    <>
      {/* —— 钉点（世界坐标，屏幕尺寸恒定）—— */}
      {pins.map((c) => {
        const no = numbering.get(c.id) ?? 0
        const resolved = c.resolvedAt !== undefined
        return (
          <button
            key={`pin_${c.id}`}
            type="button"
            className={`board-cm-pin${resolved ? ' is-resolved' : ''}${c.id === activeId ? ' is-active' : ''}`}
            data-board-comment-pin={c.id}
            {...(resolved ? { 'data-board-comment-pin-resolved': '1' } : {})}
            style={{ left: c.x, top: c.y, transform: `translate(-50%, -50%) scale(${inv})` }}
            title={`${no}. ${c.body}`}
            aria-label={t('bd.cm.pinAria').replace('{n}', String(no))}
            aria-pressed={c.id === activeId}
            // 钉点在画布根节点内部：不拦指针的话，点钉点会顺带开始框选/新建草稿。
            onPointerDown={(e) => e.stopPropagation()}
            onClick={(e) => {
              e.stopPropagation()
              const st = useBoardStore.getState()
              st.setActiveComment(st.activeCommentId === c.id ? undefined : c.id)
            }}
          >
            <span className="board-cm-pin-no" aria-hidden="true">{no}</span>
          </button>
        )
      })}

      {/* —— 评论卡（点钉点打开；世界坐标 + 反缩放）—— */}
      {active ? (
        <div
          className={`board-cm-card${active.resolvedAt !== undefined ? ' is-resolved' : ''}`}
          data-board-comment-card={active.id}
          data-board-occluder="1"
          role="dialog"
          aria-label={t('bd.cm.cardAria').replace('{n}', String(numbering.get(active.id) ?? 0))}
          style={{
            left: active.x,
            top: active.y,
            width: CARD_W,
            transform: `translate(14px, 14px) scale(${inv})`,
            transformOrigin: 'top left',
          }}
          onPointerDown={(e) => e.stopPropagation()}
        >
          <div className="board-cm-card-head">
            <span className="board-cm-no" aria-hidden="true">{numbering.get(active.id) ?? 0}</span>
            <span className="board-cm-card-meta">
              {active.author ? <span className="board-cm-author">{active.author}</span> : null}
              <span className="board-cm-time">{formatCommentTime(active.createdAt, lang)}</span>
            </span>
            <button
              type="button"
              className="board-cm-x"
              data-board-comment-card-close="1"
              title={t('bd.cm.close')}
              aria-label={t('bd.cm.close')}
              onClick={() => useBoardStore.getState().setActiveComment(undefined)}
            >
              ×
            </button>
          </div>
          <p className="board-cm-card-body" data-board-comment-body={active.id}>{active.body}</p>
          {active.resolvedAt !== undefined ? (
            <div className="board-cm-card-resolved" data-board-comment-card-resolved="1">
              {t('bd.cm.resolvedAt').replace('{time}', formatCommentTime(active.resolvedAt, lang))}
            </div>
          ) : null}
          <div className="board-cm-card-acts">
            {active.resolvedAt !== undefined ? (
              <button
                type="button"
                className="board-cm-btn"
                data-board-comment-card-reopen="1"
                onClick={() => useBoardStore.getState().reopenBoardComment(active.id)}
              >
                {t('bd.cm.reopen')}
              </button>
            ) : (
              <button
                type="button"
                className="board-cm-btn"
                data-board-comment-card-resolve="1"
                onClick={() => useBoardStore.getState().resolveBoardComment(active.id)}
              >
                {t('bd.cm.resolve')}
              </button>
            )}
            <CardDelete id={active.id} />
          </div>
        </div>
      ) : null}

      {/* —— 新建气泡（草稿；Cmd/Ctrl+Enter 保存，Esc 取消）—— */}
      {draft ? (
        <div
          className="board-cm-draft"
          data-board-comment-draft="1"
          data-board-occluder="1"
          style={{
            left: draft.x,
            top: draft.y,
            width: CARD_W,
            transform: `translate(14px, 14px) scale(${inv})`,
            transformOrigin: 'top left',
          }}
          onPointerDown={(e) => e.stopPropagation()}
        >
          <textarea
            ref={inputRef}
            className="board-cm-input"
            data-board-comment-input="1"
            value={draft.body}
            placeholder={t('bd.cm.placeholder')}
            aria-label={t('bd.cm.new')}
            rows={3}
            onChange={(e) => useBoardStore.getState().setCommentDraftBody(e.target.value)}
            onKeyDown={(e) => {
              if (e.key === 'Enter' && (e.metaKey || e.ctrlKey)) {
                e.preventDefault()
                e.stopPropagation()
                useBoardStore.getState().saveCommentDraft()
                return
              }
              // 输入框里的 Esc = 取消草稿（不然它会冒到画布去清选区）。
              if (e.key === 'Escape') {
                e.preventDefault()
                e.stopPropagation()
                useBoardStore.getState().cancelCommentDraft()
              }
            }}
          />
          {error ? (
            <div className="board-cm-err" data-board-comment-error="1" role="alert">
              {errorText(error, t)}
            </div>
          ) : null}
          <div className="board-cm-draft-foot">
            <span className="board-cm-hint">{t('bd.cm.saveHint')}</span>
            <button
              type="button"
              className="board-cm-btn"
              data-board-comment-cancel="1"
              onClick={() => useBoardStore.getState().cancelCommentDraft()}
            >
              {t('bd.cm.cancel')}
            </button>
            <button
              type="button"
              className="board-cm-btn is-primary"
              data-board-comment-save="1"
              onClick={() => useBoardStore.getState().saveCommentDraft()}
            >
              {t('bd.cm.save')}
            </button>
          </div>
        </div>
      ) : null}

      {/* —— 面板（屏幕坐标：反解回世界坐标 + 反缩放）—— */}
      {panelOpen ? (
        <div
          className="board-cm-panel"
          data-board-comments-panel="1"
          data-board-occluder="1"
          style={panelStyle}
          role="region"
          aria-label={t('bd.cm.panelAria')}
          onPointerDown={(e) => e.stopPropagation()}
        >
          <div className="board-cm-panel-head">
            <span className="board-cm-panel-title">{t('bd.cm.panel')}</span>
            <span className="board-cm-panel-count" data-board-comments-count={counts.open}>
              {t('bd.cm.openCount').replace('{n}', String(counts.open))}
            </span>
            <span className="board-cm-panel-count is-resolved" data-board-comment-resolved-count={counts.resolved}>
              {t('bd.cm.resolvedCount').replace('{n}', String(counts.resolved))}
            </span>
            <button
              type="button"
              className="board-cm-x"
              data-board-comments-close="1"
              title={t('bd.cm.closePanel')}
              aria-label={t('bd.cm.closePanel')}
              onClick={() => useBoardStore.getState().setCommentsPanelOpen(false)}
            >
              ×
            </button>
          </div>
          <label className="board-cm-filter">
            <input
              type="checkbox"
              data-board-comments-show-resolved="1"
              checked={showResolved}
              onChange={(e) => useBoardStore.getState().setShowResolvedComments(e.target.checked)}
            />
            <span>{t('bd.cm.showResolved')}</span>
          </label>
          {sorted.length === 0 ? (
            <p className="board-cm-empty" data-board-comments-empty="1">{t('bd.cm.empty')}</p>
          ) : (
            // 两段（契约 §2.3）：未解决 / 已解决 各有自己的小标题与计数，中间不混排 ——
            // 单列表加徽标在"已解决"多了以后要靠读每一行的徽标才知道自己在看哪一段。
            // 「显示已解决」关掉时只留未解决那一段（已解决的数量仍由顶部计数说明）。
            <div className="board-cm-list" data-board-comments-list="1">
              <div className="board-cm-sec" data-board-comment-section="open">
                {t('bd.cm.openCount').replace('{n}', String(counts.open))}
              </div>
              {openRows.length === 0 ? (
                <p className="board-cm-sec-empty" data-board-comment-section-empty="open">
                  {t('bd.cm.noOpen')}
                </p>
              ) : (
                <ul className="board-cm-sec-list">
                  {openRows.map((c) => (
                    <CommentRow
                      key={c.id}
                      id={c.id}
                      no={numbering.get(c.id) ?? 0}
                      body={c.body}
                      author={c.author ?? ''}
                      time={formatCommentTime(c.createdAt, lang)}
                      resolved={false}
                      active={c.id === activeId}
                    />
                  ))}
                </ul>
              )}
              {showResolved && counts.resolved > 0 ? (
                <>
                  <div className="board-cm-sec" data-board-comment-section="resolved">
                    {t('bd.cm.resolvedCount').replace('{n}', String(counts.resolved))}
                  </div>
                  <ul className="board-cm-sec-list">
                    {resolvedRows.map((c) => (
                      <CommentRow
                        key={c.id}
                        id={c.id}
                        no={numbering.get(c.id) ?? 0}
                        body={c.body}
                        author={c.author ?? ''}
                        time={formatCommentTime(c.createdAt, lang)}
                        resolved
                        active={c.id === activeId}
                      />
                    ))}
                  </ul>
                </>
              ) : null}
            </div>
          )}
          {!mode ? (
            <button
              type="button"
              className="board-cm-new"
              data-board-comments-new="1"
              onClick={() => useBoardStore.getState().setCommentMode(true)}
            >
              {t('bd.cm.new')}
            </button>
          ) : null}
        </div>
      ) : null}
    </>
  )
}

/** 评论卡里的删除（两步确认）：与面板条目同一套语义，只是动作在卡片上。 */
function CardDelete({ id }: { id: string }) {
  const t = useT()
  const [confirming, setConfirming] = useState(false)
  if (confirming) {
    return (
      <>
        <button
          type="button"
          className="board-cm-btn is-danger"
          data-board-comment-card-delete-confirm="1"
          onClick={() => {
            setConfirming(false)
            useBoardStore.getState().deleteBoardComment(id)
          }}
        >
          {t('bd.cm.deleteConfirm')}
        </button>
        <button type="button" className="board-cm-btn" onClick={() => setConfirming(false)}>
          {t('bd.cm.cancel')}
        </button>
      </>
    )
  }
  return (
    <button
      type="button"
      className="board-cm-btn is-quiet"
      data-board-comment-card-delete="1"
      title={t('bd.cm.deleteHint')}
      onClick={() => setConfirming(true)}
    >
      {t('bd.cm.delete')}
    </button>
  )
}
