// [recovered] from /private/tmp/builtin-surfaces.test.cjs —— 回译（back-translation）：
// 原文件是 esbuild 产出的 `jsxDEV(...)` 编译形态；本文件按同一逻辑回译成更接近原始 TSX 的写法，
// **不改变任何行为**。仅此一个文件回译，其余同级模块仍保留编译形态（顶部标「未回译」）。
//
// 注意：同级 ./frame ./writer ./paneMachine ./theme ./formatSelection 目前仍是编译产物，
// 其导出名是 bundle 内联的（next/terminalWriter/encodeCtrl/decodeFrame/...）。下面 import 的名字
// 是据其逻辑推出的**期望导出名**，属「推断」；若后续把这些模块也回译，以此为准对齐即可。
/* eslint-disable @typescript-eslint/no-explicit-any */
import { useCallback, useEffect, useRef, useState } from 'react'
import { Terminal } from '@xterm/xterm'
import { FitAddon } from '@xterm/addon-fit'
import type { Terminal as XTerm } from '@xterm/xterm'
import '@xterm/xterm/css/xterm.css'

import { useT } from '../../i18n'
import { useAppStore } from '../../store/useAppStore'
import { getTransport } from '../../transport'
import { copyText } from '../../lib/clipboard'
import { useQuoteConfirm } from '../useQuoteConfirm'
import { next, type PaneState, type PaneEvent } from './paneMachine'
import { terminalWriter } from './writer'
import { encodeCtrl, decodeFrame, encodeData } from './frame'
import { formatSelection } from './formatSelection'
import { readTermTheme, watchTheme } from './theme'

const RESIZE_DEBOUNCE_MS = 100
// replaying 的静默兜底：reset 之后桥会先回放历史，但历史可能一个字节都没有
//（刚建的 PTY 还没打印提示符）。等这么久还没输出就认定「已接上」，把终端显示出来 ——
// 否则 panel 会永久停在「恢复中…」（2026-11-23 用户报的那个状态）。
const REPLAY_SETTLE_MS = 800

type MenuPos = { x: number; y: number }

export function TerminalPane({ tabId, ptyId }: { tabId: string; ptyId: string }) {
  const t = useT()
  const tRef = useRef(t)
  tRef.current = t

  const hostRef = useRef<HTMLDivElement | null>(null)
  const termRef = useRef<XTerm | null>(null)
  const sockRef = useRef<WebSocket | null>(null)
  const sendRef = useRef<(data: string) => void>(() => {})

  const stateRef = useRef<PaneState>({ s: 'connecting', ptyId })
  const [state, setState] = useState<PaneState>(stateRef.current)
  const [selection, setSelection] = useState('')
  const [inserted, setInserted] = useState(false)
  const [menu, setMenu] = useState<MenuPos | null>(null)
  // 引用到对话 = 统一两步流：先弹窗写评论 → 确认才挂到输入框（与正文右键/Ask Agent 一致）。
  const { requestQuote, dialog: quoteDialog } = useQuoteConfirm()

  // 回放兜底计时器（进入 replaying 时起，离开即清）。用 ref 而已，不必触发渲染。
  const settleRef = useRef<ReturnType<typeof setTimeout> | null>(null)
  const applyRef = useRef<(ev: PaneEvent) => void>(() => {})
  const stopSettle = useCallback(() => {
    if (settleRef.current) {
      clearTimeout(settleRef.current)
      settleRef.current = null
    }
  }, [])

  const apply = useCallback((ev: PaneEvent) => {
    const { state: ns, fx } = next(stateRef.current, ev)
    // 埋点：状态机每次转移都留一行。终端「不动了」时，只看这一串就能知道卡在哪一跳
    //（User → xterm → socket → shell 四段，每段都有各自的日志前缀）。
    if (ns !== stateRef.current) console.log('[term] state', (stateRef.current as { s: string }).s, '→', ns.s, '<-', ev.t)
    stateRef.current = ns
    for (const f of fx) {
      if (f.k === 'reset-term') termRef.current?.reset()
      if (f.k === 'close-socket') {
        sockRef.current?.close()
        sockRef.current = null
      }
    }
    setState(ns)
    // replaying 不能是终态：静默超时后补一条 settle（见 paneMachine 的 case 'settle'）。
    if (ns.s === 'replaying') {
      if (!settleRef.current) {
        settleRef.current = setTimeout(() => {
          settleRef.current = null
          applyRef.current({ t: 'settle' })
        }, REPLAY_SETTLE_MS)
      }
    } else {
      stopSettle()
    }
  }, [stopSettle])
  applyRef.current = apply

  const quote = useCallback(
    (raw: string) => {
      const text = formatSelection(raw).slice(0, 8 << 10)
      if (!text) return false
      requestQuote({
        text,
        sourceId: `term:${tabId}`,
        sourceTitle: tRef.current('term.quoteSource'),
        // 确认成功才闪「已引用」（弹窗取消 = 什么都没发生）。
        onQuoted: () => {
          setInserted(true)
          window.setTimeout(() => setInserted(false), 800)
        },
        // 取消后焦点回到终端（确认时 Composer 自己会把焦点给输入框）。
        onClose: (confirmed) => {
          if (!confirmed) requestAnimationFrame(() => termRef.current?.focus())
        },
      })
      return true
    },
    [requestQuote, tabId],
  )

  const quoteSelection = useCallback(
    () => quote(termRef.current?.getSelection() ?? ''),
    [quote],
  )

  const quoteScreen = useCallback(() => {
    const term = termRef.current
    if (!term) return false
    const buf = term.buffer.active
    const lines: string[] = []
    for (let i = 0; i < term.rows; i++) {
      lines.push(buf.getLine(buf.viewportY + i)?.translateToString(true) ?? '')
    }
    while (lines.length && lines[lines.length - 1].trim() === '') lines.pop()
    return quote(lines.join('\n'))
  }, [quote])

  const quoteSmart = useCallback(() => {
    if (!quoteSelection()) quoteScreen()
  }, [quoteSelection, quoteScreen])

  const openMenu = useCallback((e: React.MouseEvent) => {
    e.preventDefault()
    setMenu({ x: e.clientX, y: e.clientY })
  }, [])

  const paste = useCallback(async () => {
    try {
      const text = await navigator.clipboard.readText()
      if (text) termRef.current?.paste(text)
    } catch {
      /* 剪贴板不可用：静默 */
    }
  }, [])

  useEffect(() => {
    if (!menu) return
    const close = () => setMenu(null)
    const onKey = (e: KeyboardEvent) => {
      if (e.key === 'Escape') setMenu(null)
    }
    window.addEventListener('mousedown', close)
    window.addEventListener('wheel', close, { passive: true })
    window.addEventListener('keydown', onKey)
    return () => {
      window.removeEventListener('mousedown', close)
      window.removeEventListener('wheel', close)
      window.removeEventListener('keydown', onKey)
    }
  }, [menu])

  useEffect(() => {
    const host = hostRef.current
    if (!host) return
    let disposed = false

    const term = new Terminal({
      // Nerd Font 优先（p10k 的 powerline/图标都在私用区）；没装则退等宽字体。
      fontFamily:
        "'MesloLGL Nerd Font Mono','Meslo LG L','JetBrains Mono','IBM Plex Mono',monospace",
      fontSize: 12,
      lineHeight: 1, // powerline 分隔符要上下无缝
      letterSpacing: 0,
      scrollback: 5e3,
      cursorBlink: true,
      allowProposedApi: true,
      theme: readTermTheme(),
    })
    const fit = new FitAddon()
    term.loadAddon(fit)
    term.open(host)
    // 必须显式聚焦：xterm 的输入走内部 textarea，不聚焦时按键**全部丢弃**（不报错、不提示）。
    // 2026-11-20 用户报「开了终端不能打字」就是这个：面板画得出来、提示符也在，但输不进去。
    //
    // 两次聚焦是必要的：第一次在 open 之后（此时容器尺寸可能还是 0，xterm 内部会重排），
    // 下一帧再聚焦一次兜住「布局定型把焦点打掉」的情况。focus() 是幂等的。
    const focusTerm = (why: string) => {
      try {
        term.focus()
      } catch (e) {
        console.warn('[term] focus 失败', why, e)
      }
      console.log(
        '[term] focus(' + why + ') → active=',
        document.activeElement?.tagName,
        (document.activeElement as HTMLElement | null)?.className,
        '| textarea=', !!term.textarea,
      )
    }
    focusTerm('open')
    requestAnimationFrame(() => { if (!disposed) focusTerm('raf') })
    termRef.current = term
    // 点到面板的呼吸边距也回到输入态（padding 在 term-pane 上、不在 host 上，
    // 否则 FitAddon 按含 padding 的外高算行数，最底一行会被裁）。
    // host 内（xterm 屏幕/滚动条）交给 xterm 自己（选区、focus 都靠它）；边距上
    // 必须 preventDefault，否则 mousedown 的默认动作会在我们 focus 之后把焦点打回 body。
    const pane = host.parentElement ?? host
    const onMouseDown = (e: MouseEvent) => {
      if (host.contains(e.target as Node)) return
      // 引用确认弹窗（.modal-hint）挂在本 pane 内：在弹窗里点输入框/拖选文字不能被
      // 这里 preventDefault + 抢焦点（否则评论框根本聚焦不了）。
      if ((e.target as Element | null)?.closest?.('.modal-hint')) return
      e.preventDefault()
      focusTerm('mousedown')
    }
    pane.addEventListener('mousedown', onMouseDown)

    const writer = terminalWriter((data: Uint8Array, done: () => void) => term.write(data, done))

    const doFit = () => {
      if (!host.clientWidth || !host.clientHeight) return
      try {
        fit.fit()
      } catch {
        /* 容器尺寸为 0 时 fit 会抛，忽略 */
      }
    }
    doFit()
    void document.fonts?.ready?.then(() => {
      if (!disposed) doFit()
    })

    let timer: ReturnType<typeof setTimeout> | null = null
    const scheduleFit = () => {
      if (timer) clearTimeout(timer)
      timer = setTimeout(() => {
        timer = null
        if (disposed) return
        doFit()
        const sock = sockRef.current
        if (sock && sock.readyState === WebSocket.OPEN) {
          sock.send(encodeCtrl({ t: 'resize', cols: term.cols, rows: term.rows }))
        }
      }, RESIZE_DEBOUNCE_MS)
    }
    const ro = new ResizeObserver(scheduleFit)
    ro.observe(host)

    const offTheme = watchTheme(() => {
      term.options.theme = readTermTheme()
    })

    // 不在这里打日志：这是**每次按键**都走的路径，留日志会把控制台刷满。
    // 键盘→xterm 这一跳是否通，看 focus 埋点（activeElement 是不是 xterm 的 textarea）即可。
    term.onData((d) => sendRef.current(d))
    term.onSelectionChange(() => setSelection(term.getSelection()))

    term.attachCustomKeyEventHandler((e) => {
      if (e.type !== 'keydown') return true
      const mod = e.metaKey || e.ctrlKey
      if (mod && e.shiftKey && e.key === 'Enter') {
        quoteSmart()
        return false
      }
      if (mod && !e.shiftKey && e.key.toLowerCase() === 'c') {
        if (term.getSelection()) return false // 有选区交给浏览器复制
        sendRef.current('\x03') // 无选区 = SIGINT
        return false
      }
      if (mod && !e.shiftKey && e.key.toLowerCase() === 'v') return false // 交给 paste 事件
      return true
    })

    const onKeyDown = (e: KeyboardEvent) => e.stopPropagation()
    host.addEventListener('keydown', onKeyDown)

    void (async () => {
      const r = await getTransport().ptyTicket(ptyId)
      if (disposed) return
      // 形状校验在 transport（ptyTicket 已经把 data 收窄成 {url, ticket, expiresIn}），
      // 所以这里只判 ok —— 回译前的 `!r.url || !r.ticket` 是同一件事的更啰嗦写法。
      if (!r.ok) {
        apply({
          t: 'error',
          error: r.error ?? tRef.current('term.failed').replace('{error}', 'ticket'),
        })
        return
      }
      apply({ t: 'ticket', ticket: r.ticket })
      const sock = new WebSocket(`${r.url}?ticket=${encodeURIComponent(r.ticket)}`)
      sock.binaryType = 'arraybuffer'
      sockRef.current = sock
      sendRef.current = (d) => {
        // 必须发**二进制**帧：服务端只认 MessageBinary，发 string 会被整段丢弃（见 frame.ts 的
        // encodeData 注释）。这条曾经让「键盘有反应、shell 不回显」查了很久。
        if (sock.readyState === WebSocket.OPEN) sock.send(encodeData(d))
      }
      sock.onopen = () => {
        console.log('[term] ws open')
        apply({ t: 'ws-open' })
        focusTerm('ws-open') // 建连期间焦点可能被别处抢走，连上再收一次
      }
      sock.onerror = () => {
        console.warn('[term] ws error')
        if (!disposed) {
          apply({ t: 'error', error: tRef.current('term.failed').replace('{error}', 'socket') })
        }
      }
      sock.onmessage = (ev) => {
        const { ctrl, data } = decodeFrame(ev.data)
        if (ctrl) {
          switch (ctrl.t) {
            case 'hello':
              apply({ t: 'hello' })
              break
            case 'reset':
              apply({ t: 'reset' })
              break
            case 'gap':
              term.writeln(`\x1b[2m${tRef.current('term.truncated')}\x1b[0m`)
              break
            case 'exit':
              // ctrl 是 JSON 直通的 Record：exit_code 只在 status=exited 的 pty_changed 里有，
              // WS 的 exit 帧带 code（可能是 null）→ 只认数字，其余当「码未知」。
              apply({ t: 'exit', code: typeof ctrl.code === 'number' ? ctrl.code : undefined })
              break
            default:
              break
          }
          return
        }
        if (data && data.length) {
          writer.push(data)
          apply({ t: 'output' })
        }
      }
      // onerror 的埋点已在上方绑定（同一事件）；这里只做状态收敛。
      sock.onclose = () => {
        if (disposed) return
        if (stateRef.current.s === 'exited') return
        apply({ t: 'error', error: tRef.current('term.failed').replace('{error}', 'closed') })
      }
    })()

    return () => {
      disposed = true
      if (timer) clearTimeout(timer)
      stopSettle()
      ro.disconnect()
      offTheme()
      host.removeEventListener('keydown', onKeyDown)
      pane.removeEventListener('mousedown', onMouseDown)
      writer.clear()
      sockRef.current?.close()
      sockRef.current = null
      term.dispose()
      termRef.current = null
    }
  }, [ptyId, apply, quoteSmart, stopSettle])

  const reopen = useCallback(() => {
    useAppStore.getState().termClose(tabId)
    useAppStore.getState().termEnsure(tabId)
  }, [tabId])

  const overlay =
    state.s === 'failed'
      ? { kind: 'failed' as const, text: state.error }
      : state.s === 'exited'
        ? { kind: 'exited' as const, text: t('term.exit').replace('{code}', String(state.code ?? '?')) }
        : state.s === 'live'
          ? null
          : {
              kind: 'loading' as const,
              text: state.s === 'replaying' ? t('term.replaying') : t('term.starting'),
            }

  return (
    <div
      className="term-pane"
      data-tab={tabId}
      data-state={state.s}
      onContextMenu={openMenu}
    >
      <div className="term-host" ref={hostRef} />

      {selection.trim() !== '' && state.s === 'live' && (
        <button type="button" className="term-insert" onClick={quoteSelection}>
          {inserted ? t('term.inserted') : t('term.insert')}
          <kbd>⌘⇧↵</kbd>
        </button>
      )}

      {quoteDialog}

      {menu && (
        <div
          className="term-menu"
          role="menu"
          style={{ left: menu.x, top: menu.y }}
          onMouseDown={(e) => e.stopPropagation()}
        >
          <button
            role="menuitem"
            disabled={!selection.trim()}
            onClick={() => {
              setMenu(null)
              quoteSelection()
            }}
          >
            {t('term.menu.selection')}
            <kbd>⌘⇧↵</kbd>
          </button>
          <button
            role="menuitem"
            onClick={() => {
              setMenu(null)
              quoteScreen()
            }}
          >
            {t('term.menu.screen')}
          </button>
          <div className="term-menu-sep" role="separator" />
          <button
            role="menuitem"
            onClick={() => {
              setMenu(null)
              // 诊断「我们这条 PTY 到底加载了什么」：答案只能在 shell 内部取（登录/交互标志、
              // 是否读到 rc、PATH 里有没有 brew、Nerd 字体是否可用），所以在当前会话里直接跑。
              // 输出留在终端里，用户可以直接选中引给 Agent。
              const q = (s: string) => `$([ -${s} ] && echo yes || echo no)`
              const script = [
                'echo "── 终端环境诊断 ──"',
                'echo "shell      : $0"',
                `echo "login      : ${q('o login')}   interactive: ${q('o interactive')}"`,
                'echo "TERM       : $TERM   COLORTERM: $COLORTERM"',
                'echo "LANG/CTYPE : $LANG / $LC_CTYPE"',
                'echo "TERM_PROGRAM: $TERM_PROGRAM"',
                'echo "PATH       : $PATH"',
                'echo "brew/git   : $(command -v brew || echo 缺失) / $(command -v git || echo 缺失)"',
                'echo ".zshrc     : $([ -r ~/.zshrc ] && echo 存在 || echo 缺失)   .zprofile: $([ -r ~/.zprofile ] && echo 存在 || echo 缺失)"',
                'echo ".p10k.zsh  : $([ -r ~/.p10k.zsh ] && echo 存在 || echo 缺失)   ZSH_THEME: ${ZSH_THEME:-（未设置）}"',
                'echo "p10k 已加载: $(typeset -f p10k >/dev/null 2>&1 && echo yes || echo no)"',
                'echo "字体(私用区):   （若显示为方框=缺 Nerd Font）"',
                'echo "── 完 ──"',
              ].join('; ')
              sendRef.current(script + '\n')
            }}
          >
            {t('term.menu.diag')}
          </button>
          <div className="term-menu-sep" role="separator" />
          <button
            role="menuitem"
            disabled={!selection.trim()}
            onClick={() => {
              setMenu(null)
              void copyText(selection)
            }}
          >
            {t('term.menu.copy')}
          </button>
          <button
            role="menuitem"
            onClick={() => {
              setMenu(null)
              void paste()
            }}
          >
            {t('term.menu.paste')}
          </button>
          <button
            role="menuitem"
            onClick={() => {
              setMenu(null)
              termRef.current?.clear()
            }}
          >
            {t('term.menu.clear')}
          </button>
          <button
            role="menuitem"
            onClick={() => {
              setMenu(null)
              reopen()
            }}
          >
            {t('term.menu.reopen')}
          </button>
        </div>
      )}

      {overlay && (
        <div className={`term-overlay ${overlay.kind}`} role="status">
          <span className="term-overlay-text">{overlay.text}</span>
          {(overlay.kind === 'exited' || overlay.kind === 'failed') && (
            <button type="button" className="btn btn-xs" onClick={reopen}>
              {t('term.reopen')}
            </button>
          )}
        </div>
      )}
    </div>
  )
}
