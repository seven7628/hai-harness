// Ask Agent 输入条：选区 chip → 拼 prompt → 走主会话 ask() → 等结果。
//
// 两种模式（P1-6）：
//   · 本地 demo：解析回复里的 ```json ops → applyOps（store 是唯一写入口）；
//   · artifact：**不解析 ops**，只等 store 的 artifact_published 重载；Agent 只回 JSON
//     不发布时提示 wb.ask.noPublish，绝不本地写文件（那会和 Agent 抢同一个 whiteboard.json）。
//
// 为什么在这里订阅（而不是在 Page 里）：输入条关掉后**仍在监听**（组件不卸载，只是返回 null）——
// Agent 跑完时用户可能已经把输入条收了，修改照样要落地。
import { useEffect, useRef, useState } from 'react'
import { t as i18nT, useT } from '../../i18n'
import { mainRunActive, useAppStore, type MsgBlock, type SessionView } from '../../store/useAppStore'
import { useWhiteboardStore } from '../../store/useWhiteboardStore'
import { buildAskPrompt, parseOpsFromText, type WhiteboardElement } from '../../lib/whiteboard'
import { canvasSessionTitle } from '../../lib/canvasSession'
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
/**
 * Ask 的硬超时（P1-5）。
 *
 * 只靠"出现新的 assistant 块"来装失败定时器是不够的：纯工具轮（Agent 只调工具、
 * 一句 assistant 都没回）或会话切换会让 agentBusy 永久为真，输入条再也发不出去。
 * submit() 时就装一个绝对上限，收到 ops / 发布 / run 收尾时清掉。
 */
const ASK_HARD_TIMEOUT_MS = 90_000

/** 清掉一个 ref 里的定时器（模块级：effect 依赖里不必再列一个每次渲染都新建的函数）。 */
function clearTimer(ref: { current: ReturnType<typeof setTimeout> | undefined }): void {
  if (!ref.current) return
  clearTimeout(ref.current)
  ref.current = undefined
}

export default function WhiteboardAsk() {
  const t = useT()
  const open = useWhiteboardStore((s) => s.askOpen)
  const busy = useWhiteboardStore((s) => s.agentBusy)
  const note = useWhiteboardStore((s) => s.agentNote)
  const selection = useWhiteboardStore((s) => s.selection)

  const [input, setInput] = useState('')
  const inputRef = useRef<HTMLTextAreaElement>(null)
  const watchRef = useRef<{ sid: string | null; baseline: number; at: number; artifact: boolean } | null>(null)
  const hardRef = useRef<ReturnType<typeof setTimeout> | undefined>(undefined)

  useEffect(() => {
    if (open) inputRef.current?.focus()
  }, [open])

  // 监听当前会话的 assistant 文本：本地 demo 应用 ops；artifact 模式只等发布事件。
  useEffect(() => {
    let timer: ReturnType<typeof setTimeout> | undefined
    const unsub = useAppStore.subscribe((state) => {
      const w = useWhiteboardStore.getState()
      if (!w.agentBusy) {
        // Ask 已经有结果（ops 应用 / 发布重载 / store 兜底）：硬超时不必再响。
        clearTimer(hardRef)
        return
      }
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

      if (watch.artifact) {
        // P1-6：artifact 版的唯一写入路径是 Agent 的 write_file + artifact_publish。
        // 这里**不解析 JSON ops**（那会和 Agent 抢同一个 whiteboard.json，形成双写）。
        // 发布事件由 store 的 published handler 负责重载并清 busy；这里只处理
        // "run 已经结束、Agent 却只回了文本/JSON 没发布"的提示。
        if (mainRunActive(view)) return
        if (fresh.length && fresh[fresh.length - 1].streaming) return
        if (Date.now() - watch.at < FAIL_GRACE_MS) return
        if (timer) clearTimeout(timer)
        timer = setTimeout(() => {
          const w2 = useWhiteboardStore.getState()
          if (!w2.agentBusy || watchRef.current !== watch) return
          const app = useAppStore.getState()
          if (watch.sid && mainRunActive(app.views[watch.sid])) return
          watchRef.current = null
          w2.setAgentBusy(false)
          w2.setAgentNote(i18nT('wb.ask.noPublish'))
          app.showToast(i18nT('wb.ask.noPublish'), 'error')
        }, FAIL_SETTLE_MS)
        return
      }

      if (!fresh.length) return

      for (const block of fresh) {
        const parsed = parseOpsFromText(block.text)
        if (!parsed.ops.length) continue
        // 先摘掉监听再写场景：applyOps 会同步触发一次订阅回调，否则会自我递归
        watchRef.current = null
        clearTimer(hardRef)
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
        clearTimer(hardRef)
        w2.setAgentBusy(false)
        const msg = artifactMode ? i18nT('wb.ask.noPublish') : i18nT('wb.ask.noOps')
        w2.setAgentNote(msg)
        app.showToast(msg, 'error')
      }, FAIL_SETTLE_MS)
    })
    return () => {
      unsub()
      if (timer) clearTimeout(timer)
      clearTimer(hardRef)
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
    // —— 会话归属与 Board 同一条纪律：**有产物就归产物** ——
    //
    // 旧实现 `app.ask(prompt)` 把白板请求写进用户当前选中的项目会话（会话历史被污染，
    // 白板自己的改稿历史却散在别处）。artifact 模式（有 source）一律走该产物的
    // 画布会话；只有本地 demo 模式（没有产物、ops 靠聊天文本回传）才退回主会话 ——
    // 那种模式本来就没有"文档"可归属。
    const watch = { sid: null as string | null, baseline: -1, at: Date.now(), artifact: !!src }
    watchRef.current = watch
    w.setAgentBusy(true)
    w.setAgentNote('')
    setInput('')
    if (src) {
      void (async () => {
        const sess = await useAppStore.getState().canvasSessionFor(src.artifactId, {
          workspace: app.workspace ?? '',
          title: canvasSessionTitle(src.title, src.artifactId),
        })
        if (watchRef.current !== watch) return
        if (!sess) {
          watchRef.current = null
          clearTimer(hardRef)
          const cur = useWhiteboardStore.getState()
          cur.setAgentBusy(false)
          cur.setAgentNote(i18nT('wb.ask.noSession'))
          useAppStore.getState().showToast(i18nT('wb.ask.noSession'), 'error')
          return
        }
        watch.sid = sess.sid
        watch.baseline = lastAssistantId(useAppStore.getState().views[sess.sid])
        useAppStore.getState().askTo(sess.sid, prompt)
      })()
    } else {
      const sid = app.activeSessionId ?? null
      watch.sid = sid
      watch.baseline = sid ? lastAssistantId(app.views[sid]) : -1
      app.ask(prompt)
    }
    // 绝对上限：无论监听是否收到收尾信号，busy 都会在 90s 后解除。
    clearTimer(hardRef)
    hardRef.current = setTimeout(() => {
      hardRef.current = undefined
      const cur = useWhiteboardStore.getState()
      if (!cur.agentBusy || watchRef.current !== watch) return
      watchRef.current = null
      cur.setAgentBusy(false)
      const msg = watch.artifact ? i18nT('wb.ask.noPublish') : i18nT('wb.ask.noOps')
      cur.setAgentNote(msg)
      useAppStore.getState().showToast(msg, 'error')
    }, ASK_HARD_TIMEOUT_MS)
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
        ) : null}
        {/* P1-5：busy 时关闭按钮**仍然在**（以前被脉冲整体替换，Agent 卡住就关不掉输入条）。 */}
        <button
          type="button"
          className="wb-ico-btn"
          title={t('wb.ask.close')}
          aria-label={t('wb.ask.close')}
          onClick={() => useWhiteboardStore.getState().setAskOpen(false)}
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
