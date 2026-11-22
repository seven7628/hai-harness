// Board 的 Ask Agent 输入条（Design Workbench Phase 4，计划 §6.3 / 规格 §7、§16.7）。
//
// 与白板 Ask 的产品口径一致（硬超时 / 可关闭 / 失败不静默），但**只保留 artifact 模式**：
// Board 的写入口是 bridge 工具 `board_apply` / `artifact_design_apply`，前端不解析回复里的
// JSON ops（那会和 Agent 抢同一个 board.json，形成双写 —— P1-6 的结论）。
//
// 闭环信号有两个，缺一不可：
//   ① `artifact_published`（store 的 published handler 清 busy）：Agent 真的落地了；
//   ② run 收尾仍没发布：提示「没有发布新版本」并弹 toast，不许静默。
//
// 订阅放在这里而不是 Page：输入条收起时组件仍挂载（返回 null），Agent 跑完时用户可能已经
// 把条子收了，结果照样要落到 store 上。
import { useEffect, useRef, useState } from 'react'
import { t as i18nT, useT } from '../../i18n'
import { mainRunActive, useAppStore, type MsgBlock, type SessionView } from '../../store/useAppStore'
import { useBoardStore } from '../../store/useBoardStore'
import { buildBoardAskPrompt, type BoardAskArtifactMeta } from '../../lib/boardAsk'
import { selectionRefsForBoard, type SelectionRef } from '../../lib/boardSelection'
import { isArtifactNode } from '../../lib/board'
import { SparkleIcon } from '../whiteboard/icons'

type AssistantBlock = Extract<MsgBlock, { kind: 'assistant' }>

function lastAssistantId(view: SessionView | undefined): number {
  let id = -1
  for (const b of view?.blocks ?? []) if (b.kind === 'assistant' && b.id > id) id = b.id
  return id
}

/** 起跑宽限：ask() 之后主 run 还没置位，太早判失败会把「刚发出」误判成「没返回」。 */
const FAIL_GRACE_MS = 1400
const FAIL_SETTLE_MS = 700
/** 硬超时（与白板同一口径）：纯工具轮/会话切换可能永远等不到收尾信号。 */
const ASK_HARD_TIMEOUT_MS = 90_000

function clearTimer(ref: { current: ReturnType<typeof setTimeout> | undefined }): void {
  if (!ref.current) return
  clearTimeout(ref.current)
  ref.current = undefined
}

/** 板上引用到的产物元数据（type/editable 决定 Agent 能不能走元素级改稿）。 */
function artifactMetaOf(): BoardAskArtifactMeta[] {
  const board = useBoardStore.getState().board
  const items = useAppStore.getState().artifacts.items
  const byId = new Map(items.map((it) => [it.id, it]))
  const out = new Map<string, BoardAskArtifactMeta>()
  for (const node of board.nodes) {
    if (!isArtifactNode(node)) continue
    const id = node.artifact.artifactId
    if (!id || out.has(id)) continue
    const it = byId.get(id)
    // editable 只认 html/svg：其余类型（pdf/image/react/board/whiteboard）元素级改稿没有意义，
    // 让 prompt 直接告诉 Agent「不可编辑」，比让它试一次失败再解释省一轮。
    const type = it?.type || ''
    out.set(id, {
      artifactId: id,
      ...(it?.latest ? { version: it.latest } : {}),
      ...(type ? { type } : {}),
      editable: type === 'html' || type === 'svg',
      ...(node.artifact.entry ? { entry: node.artifact.entry } : {}),
      ...(it?.title ? { title: it.title } : {}),
    })
  }
  return [...out.values()]
}

export default function BoardAsk({ dock = false }: { dock?: boolean } = {}) {
  const t = useT()
  const open = useBoardStore((s) => s.askOpen)
  const busy = useBoardStore((s) => s.agentBusy)
  const note = useBoardStore((s) => s.agentNote)
  const selection = useBoardStore((s) => s.selection)
  const board = useBoardStore((s) => s.board)
  const source = useBoardStore((s) => s.source)
  // FocusView 里的 DOM 选区（Phase 3 接线）：有它就优先 —— 那是用户"眼前的元素"。
  const htmlRefs = useAppStore((s) => s.boardSelectionRefs)

  const [input, setInput] = useState('')
  const inputRef = useRef<HTMLTextAreaElement>(null)
  const watchRef = useRef<{ sid: string | null; baseline: number; at: number } | null>(null)
  const hardRef = useRef<ReturnType<typeof setTimeout> | undefined>(undefined)

  useEffect(() => {
    if (open) inputRef.current?.focus()
  }, [open])

  // 收尾监听：只处理「run 结束了但没有任何发布」这一种失败，发布由 store 的 handler 清 busy。
  useEffect(() => {
    let timer: ReturnType<typeof setTimeout> | undefined
    const unsub = useAppStore.subscribe((state) => {
      const b = useBoardStore.getState()
      if (!b.agentBusy) {
        // 已经有结果（published / 硬超时 / 关闭）：不再判失败。
        clearTimer(hardRef)
        return
      }
      const watch = watchRef.current
      if (!watch) return
      let sid = watch.sid
      if (!sid) {
        sid = state.activeSessionId ?? null
        if (!sid) return
        watch.sid = sid
        watch.baseline = -1
      }
      const view = state.views[sid]
      if (mainRunActive(view)) return
      const fresh = (view?.blocks ?? []).filter(
        (bl): bl is AssistantBlock => bl.kind === 'assistant' && bl.id > watch.baseline,
      )
      if (fresh.length && fresh[fresh.length - 1].streaming) return
      if (Date.now() - watch.at < FAIL_GRACE_MS) return
      if (timer) clearTimeout(timer)
      timer = setTimeout(() => {
        const cur = useBoardStore.getState()
        if (!cur.agentBusy || watchRef.current !== watch) return
        const app = useAppStore.getState()
        if (watch.sid && mainRunActive(app.views[watch.sid])) return
        watchRef.current = null
        clearTimer(hardRef)
        cur.setAgentBusy(false)
        cur.setAgentNote(i18nT('bd.ask.noPublish'))
        app.showToast(i18nT('bd.ask.noPublish'), 'error')
      }, FAIL_SETTLE_MS)
    })
    return () => {
      unsub()
      if (timer) clearTimeout(timer)
      clearTimer(hardRef)
    }
  }, [])

  const refs: SelectionRef[] = htmlRefs.length
    ? htmlRefs
    : selectionRefsForBoard(board, selection, source?.artifactId ?? '')

  const submit = (): void => {
    const instruction = input.trim()
    if (!instruction || busy) return
    const app = useAppStore.getState()
    if (!app.workspace) {
      app.showToast(t('bd.ask.noWorkspace'), 'error')
      return
    }
    const b = useBoardStore.getState()
    const src = b.source
    if (!src) {
      app.showToast(t('bd.notLoaded'), 'error')
      return
    }
    const prompt = buildBoardAskPrompt({
      board: b.board,
      boardId: src.artifactId,
      selection: refs,
      artifacts: artifactMetaOf(),
      instruction,
    })
    const sid = app.activeSessionId ?? null
    const watch = { sid, baseline: sid ? lastAssistantId(app.views[sid]) : -1, at: Date.now() }
    watchRef.current = watch
    app.ask(prompt)
    b.setAgentBusy(true)
    b.setAgentNote('')
    setInput('')
    clearTimer(hardRef)
    hardRef.current = setTimeout(() => {
      hardRef.current = undefined
      const cur = useBoardStore.getState()
      if (!cur.agentBusy || watchRef.current !== watch) return
      watchRef.current = null
      cur.setAgentBusy(false)
      cur.setAgentNote(i18nT('bd.ask.noPublish'))
      useAppStore.getState().showToast(i18nT('bd.ask.noPublish'), 'error')
    }, ASK_HARD_TIMEOUT_MS)
  }

  if (!open) return null

  // chip 文案：ArtifactNode 显示「Artifact vN」，普通元素显示 BoardElement，未选中显示整块板。
  const byId = new Map(board.nodes.map((n) => [n.id, n]))
  const picked = selection.map((id) => byId.get(id)).filter((n) => !!n)
  const artifactNodes = picked.filter((n) => n && isArtifactNode(n))
  const chip = htmlRefs.length
    ? t('bd.ask.selectedHtml').replace('{n}', String(htmlRefs.length))
    : artifactNodes.length && artifactNodes.length === picked.length
      ? t('bd.ask.selectedArtifact')
          .replace('{n}', String(artifactNodes.length))
          .replace('{version}', artifactNodes.map((n) => (isArtifactNode(n!) ? `v${n.artifact.version}` : '')).join(' / '))
      : picked.length
        ? t('bd.ask.selectedElement').replace('{n}', String(picked.length))
        : t('bd.ask.scopeAll')
  const scope = htmlRefs.length
    ? 'html_element'
    : artifactNodes.length && artifactNodes.length === picked.length
      ? 'artifact'
      : picked.length
        ? 'element'
        : 'board'

  return (
    <div
      className={`wb-ask board-ask${dock ? ' is-dock' : ''}`}
      role="dialog"
      aria-label={t('bd.ask')}
      data-board-ask-panel="1"
      style={dock ? { position: 'static', width: 'auto', margin: '8px 12px', transform: 'none', flex: '0 0 auto' } : undefined}
    >
      <div className="wb-ask-top">
        <span className="wb-ask-chip" title={chip} data-board-ask-chip={scope}>
          <SparkleIcon size={12} />
          {chip}
        </span>
        <span className="wb-ask-spacer" />
        {busy ? (
          <span className="wb-ask-busy">
            <span className="wb-pulse" aria-hidden="true" />
            {t('bd.ask.busy')}
          </span>
        ) : null}
        {/* busy 时关闭按钮仍在：Agent 卡住也要能收条子（P1-5）。 */}
        <button
          type="button"
          className="wb-ico-btn"
          data-board-ask-close="1"
          title={t('bd.ask.close')}
          aria-label={t('bd.ask.close')}
          onClick={() => useBoardStore.getState().setAskOpen(false)}
        >
          ✕
        </button>
      </div>

      <div className="wb-ask-row">
        <textarea
          ref={inputRef}
          className="wb-ask-input"
          rows={2}
          value={input}
          placeholder={t('bd.ask.placeholder')}
          spellCheck={false}
          onChange={(e) => setInput(e.target.value)}
          onKeyDown={(e) => {
            if (e.key === 'Enter' && !e.shiftKey) {
              e.preventDefault()
              submit()
            }
            if (e.key === 'Escape') {
              e.preventDefault()
              useBoardStore.getState().setAskOpen(false)
            }
          }}
        />
        <button
          type="button"
          className="wb-ask-send"
          title={t('bd.ask.send')}
          aria-label={t('bd.ask.send')}
          data-board-ask-send="1"
          disabled={busy || !input.trim()}
          onClick={submit}
        >
          <SparkleIcon size={15} />
        </button>
      </div>

      {note ? <div className="wb-ask-note">{note}</div> : null}

      <div className="wb-ask-foot">
        <span><kbd>Enter</kbd> {t('bd.ask.send')}</span>
        <span><kbd>Shift</kbd>+<kbd>Enter</kbd> {t('bd.ask.newline')}</span>
        <span><kbd>Esc</kbd> {t('bd.ask.close')}</span>
      </div>
    </div>
  )
}
