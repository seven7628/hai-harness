// Ask Agent 输入条：选区 chip → 拼 prompt → 走主会话 ask() → 监听回复里的 ```json ops → applyOps。
//
// 为什么在这里订阅（而不是在 Page 里）：输入条关掉后**仍在监听**（组件不卸载，只是返回 null）——
// Agent 跑完时用户可能已经把输入条收了，修改照样要落地。
import { useEffect, useRef, useState } from 'react'
import { t as i18nT, useT } from '../../i18n'
import { mainRunActive, useAppStore, type MsgBlock, type SessionView } from '../../store/useAppStore'
import { useWhiteboardStore } from '../../store/useWhiteboardStore'
import { buildAskPrompt, parseOpsFromText, type WhiteboardElement } from '../../lib/whiteboard'
import { SparkleIcon } from './icons'

type AssistantBlock = Extract<MsgBlock, { kind: 'assistant' }>

function lastAssistantId(view: SessionView | undefined): number {
  let id = -1
  for (const b of view?.blocks ?? []) if (b.kind === 'assistant' && b.id > id) id = b.id
  return id
}

function kindLabelOf(el: WhiteboardElement): string {
  return i18nT(`wb.kind.${el.type}`)
}

/** 起跑宽限：ask() 之后主 run 还没置位，太早判失败会把「刚发出」误判成「没返回」。 */
const FAIL_GRACE_MS = 1400
const FAIL_SETTLE_MS = 700

export default function WhiteboardAsk() {
  const t = useT()
  const open = useWhiteboardStore((s) => s.askOpen)
  const busy = useWhiteboardStore((s) => s.agentBusy)
  const note = useWhiteboardStore((s) => s.agentNote)
  const selection = useWhiteboardStore((s) => s.selection)

  const [input, setInput] = useState('')
  const inputRef = useRef<HTMLTextAreaElement>(null)
  const watchRef = useRef<{ sid: string | null; baseline: number; at: number; artifact: boolean } | null>(null)

  useEffect(() => {
    if (open) inputRef.current?.focus()
  }, [open])

  // 监听当前会话的 assistant 文本：出现 ops → 应用；run 结束仍没有 → 明确提示。
  useEffect(() => {
    let timer: ReturnType<typeof setTimeout> | undefined
    const unsub = useAppStore.subscribe((state) => {
      const w = useWhiteboardStore.getState()
      if (!w.agentBusy) return
      const watch = watchRef.current
      if (!watch) return

      let sid = watch.sid
      if (!sid) {
        sid = state.activeSessionId ?? null
        if (!sid) return
        // 会话是 ask() 顺手新建的：没有基线，任何新 assistant 块都算
        watch.sid = sid
        watch.baseline = -1
      }
      const view = state.views[sid]
      const fresh = (view?.blocks ?? []).filter(
        (b): b is AssistantBlock => b.kind === 'assistant' && b.id > watch.baseline,
      )
      if (!fresh.length) return

      for (const block of fresh) {
        const parsed = parseOpsFromText(block.text)
        if (!parsed.ops.length) continue
        // 先摘掉监听再写场景：applyOps 会同步触发一次订阅回调，否则会自我递归
        watchRef.current = null
        const res = w.applyOps(parsed.ops)
        if (res.applied > 0) {
          useAppStore.getState().showToast(i18nT('wb.ask.applied').replace('{n}', String(res.applied)), 'ok')
          w.setAgentBusy(false)
          w.setAgentNote('')
        } else {
          w.setAgentBusy(false)
          w.setAgentNote(i18nT('wb.ask.nothingApplied'))
          useAppStore.getState().showToast(i18nT('wb.ask.nothingApplied'), 'error')
        }
        return
      }

      // 还没结束 / 主 run 还在跑 → 继续等（Agent 常常先说话再动手）
      const last = fresh[fresh.length - 1]
      if (last.streaming || mainRunActive(view)) return
      if (Date.now() - watch.at < FAIL_GRACE_MS) return
      if (timer) clearTimeout(timer)
      timer = setTimeout(() => {
        const w2 = useWhiteboardStore.getState()
        if (!w2.agentBusy) return
        const app = useAppStore.getState()
        const sid2 = watchRef.current?.sid
        if (sid2 && mainRunActive(app.views[sid2])) return
        const artifactMode = watchRef.current?.artifact === true
        watchRef.current = null
        w2.setAgentBusy(false)
        const msg = artifactMode ? i18nT('wb.ask.noPublish') : i18nT('wb.ask.noOps')
        w2.setAgentNote(msg)
        app.showToast(msg, 'error')
      }, FAIL_SETTLE_MS)
    })
    return () => {
      unsub()
      if (timer) clearTimeout(timer)
    }
  }, [])

  const submit = (): void => {
    const instruction = input.trim()
    if (!instruction || busy) return
    const app = useAppStore.getState()
    if (!app.workspace) {
      app.showToast(t('wb.ask.noWorkspace'), 'error')
      return
    }
    const w = useWhiteboardStore.getState()
    const src = w.source
    const prompt = buildAskPrompt({
      scene: w.scene,
      selection: w.selection,
      instruction,
      ...(src ? { artifact: { artifactId: src.artifactId, entry: src.entry } } : {}),
    })
    const sid = app.activeSessionId ?? null
    watchRef.current = { sid, baseline: sid ? lastAssistantId(app.views[sid]) : -1, at: Date.now(), artifact: !!src }
    app.ask(prompt)
    w.setAgentBusy(true)
    w.setAgentNote('')
    setInput('')
  }

  if (!open) return null

  const picked = useWhiteboardStore.getState().scene.elements.filter((el) => selection.includes(el.id))
  const kinds = [...new Set(picked.map(kindLabelOf))].slice(0, 3).join(' / ')
  const chip = picked.length
    ? t('wb.ask.selected').replace('{n}', String(picked.length)).replace('{kinds}', kinds)
    : t('wb.ask.scopeAll')

  return (
    <div className="wb-ask" role="dialog" aria-label={t('wb.ask')}>
      <div className="wb-ask-top">
        <span className="wb-ask-chip" title={chip}>
          <SparkleIcon size={12} />
          {chip}
        </span>
        <span className="wb-ask-spacer" />
        {busy ? (
          <span className="wb-ask-busy">
            <span className="wb-pulse" aria-hidden="true" />
            {t('wb.ask.busy')}
          </span>
        ) : (
          <button
            type="button"
            className="wb-ico-btn"
            title={t('wb.ask.close')}
            aria-label={t('wb.ask.close')}
            onClick={() => useWhiteboardStore.getState().setAskOpen(false)}
          >
            ✕
          </button>
        )}
      </div>

      <div className="wb-ask-row">
        <textarea
          ref={inputRef}
          className="wb-ask-input"
          rows={2}
          value={input}
          placeholder={t('wb.ask.placeholder')}
          spellCheck={false}
          onChange={(e) => setInput(e.target.value)}
          onKeyDown={(e) => {
            if (e.key === 'Enter' && !e.shiftKey) {
              e.preventDefault()
              submit()
            }
            if (e.key === 'Escape') {
              e.preventDefault()
              useWhiteboardStore.getState().setAskOpen(false)
            }
          }}
        />
        <button
          type="button"
          className="wb-ask-send"
          title={t('wb.ask.send')}
          aria-label={t('wb.ask.send')}
          disabled={busy || !input.trim()}
          onClick={submit}
        >
          <SparkleIcon size={15} />
        </button>
      </div>

      {note ? <div className="wb-ask-note">{note}</div> : null}

      <div className="wb-ask-foot">
        <span><kbd>Enter</kbd> {t('wb.ask.send')}</span>
        <span><kbd>Shift</kbd>+<kbd>Enter</kbd> {t('wb.ask.newline')}</span>
        <span><kbd>Esc</kbd> {t('wb.ask.close')}</span>
      </div>
    </div>
  )
}
