// [recovered] from /private/tmp/builtin-surfaces.test.cjs（模块标记 `// src/components/terminal/TerminalTab.tsx`）
// 回译（back-translation）：原文是 esbuild 的 `jsxDEV(...)` 编译形态，本文件按同一逻辑回译成
// TSX，**不改变行为**；补上真实 import（bundle 里这些符号是包内变量，源码里必须自己取）。
// 移除 @ts-nocheck（已被 tsc 覆盖）。
//
// 职责只有三件（把「进程生命周期」与「渲染」分开）：
//   ① 挂载时 termEnsure(tabId) —— 让 store 去 fork/复用 PTY；
//   ② PTY **还活着**（status=running）→ 交给 TerminalPane（它只管连接与像素）；
//   ③ 其余状态（creating / exited / failed）→ 状态覆盖层；failed/exited 给「重开」按钮。
//      已死的 ptyId **不能**再拿去建连：取票必然失败，面板只会显示一句与事实无关的
//      「终端启动失败：ticket」（2026-11-23：切会话回来复现的正是这条死路）。
// 为什么不用 sessionStorage 之类记账：PTY 是进程级身份，页面刷新后必然重建，
// 唯一真相只能是 AppState.term（见 store 的 TermRuntime 注释）。
import { useEffect } from 'react'

import { useT } from '../../i18n'
import { useAppStore } from '../../store/useAppStore'
import { TerminalPane } from './TerminalPane'

export function TerminalTab({ tabId }: { tabId: string }) {
  const t = useT()
  const rt = useAppStore((s) => s.term[tabId])
  const termEnsure = useAppStore((s) => s.termEnsure)

  useEffect(() => {
    termEnsure(tabId)
  }, [tabId, termEnsure])

  // 进程活着才挂 Pane。ptyId 只是「上次建过的那个进程」的引用，pty_changed 标成
  // exited/failed 之后它已经是死引用（桥侧 remove 了会话，取票会被拒）。
  if (rt?.status === 'running' && rt.ptyId) return <TerminalPane tabId={tabId} ptyId={rt.ptyId} />

  if (rt?.status === 'failed') {
    return (
      <div className="term-pane" data-state="failed">
        <div className="term-overlay failed" role="status">
          <span className="term-overlay-text">{t('term.failed').replace('{error}', rt.error ?? '')}</span>
          <button type="button" className="btn btn-xs" onClick={() => termEnsure(tabId)}>
            {t('term.reopen')}
          </button>
        </div>
      </div>
    )
  }

  if (rt?.status === 'exited') {
    // 只在 termEnsure 还没把新进程建出来的那一帧出现；点「重新打开」= 同一个入口。
    return (
      <div className="term-pane" data-state="exited">
        <div className="term-overlay exited" role="status">
          <span className="term-overlay-text">
            {t('term.exit').replace('{code}', String(rt.exitCode ?? '?'))}
          </span>
          <button type="button" className="btn btn-xs" onClick={() => termEnsure(tabId)}>
            {t('term.reopen')}
          </button>
        </div>
      </div>
    )
  }

  return (
    <div className="term-pane" data-state="loading">
      <div className="term-overlay loading" role="status">
        <span className="term-overlay-text">{t('term.starting')}</span>
      </div>
    </div>
  )
}
