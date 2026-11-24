// 画布内 Design Mode 的**右侧 dock**（P1-D1）。
//
// 为什么是 dock 而不是浮层：原生 live 视图是独立窗口，恒合成在 DOM **之上**（I8 / §4.5.2）——
// 任何盖在它上面的面板都会被页面挡住（点击也点不到）。所以面板只能占自己的宽度，把画布让窄
// 一点；`BoardPage` 把 `.wb-stage` 与它并排放在一行 flex 里，二者永不重叠。
//
// 复用而不是重写：真正改稿的界面是既有的 `ArtifactDesignPanel`（读模型/草稿/批量/冲突/
// 撤销全在里面）。这里只补画布多出来的四件事：
//   1. 会话身份与版本（哪个节点、v 几、reloading）；
//   2. 失败态（blocked + code + 重试）：I11 不允许停在"看起来在开"；
//   3. 页内工具条的宿主动作（design_action）：退出 / 改文案 / 重载；
//   4. 打开时把 live 节点挪进剩余画布区域（避免节点落在 dock 底下被遮挡仲裁藏掉）。
//
// 设计源键 = `board:<boardId>:<nodeId>`（lib/designSource.ts）。面板不知道这件事，也不需要。
import { useEffect, useMemo, useRef } from 'react'
import { useT } from '../../i18n'
import { useAppStore } from '../../store/useAppStore'
import { useBoardStore } from '../../store/useBoardStore'
import {
  canvasDesignActive,
  canvasDesignCodeKey,
  canvasDesignWaiting,
} from '../../lib/canvasDesign'
import { ArtifactDesignPanel } from '../ArtifactDesignPanel'
import { effectiveArtifactViewport } from '../../lib/board'

/**
 * 把 live 节点的**首屏页面区**挪进剩余画布区域（只在 dock 打开时做一次）。
 *
 * 为什么只平移：缩放会改变 I7 的 100% 闸（页面区宽 ≠ 设计视口宽），等于把 live 自己
 * 关掉。所以这里只写 `viewport.x/y`。
 *
 * 为什么用"首屏"而不是整张卡片：卡片可以有几千 px 高（整页快照），原生视图只盖首屏
 * （§4.3 的 live budget）。底部的选区工具条（`data-board-occluder`）会与首屏相交 ——
 * 那时 I8 的仲裁会**隐藏**视图（正确，但用户什么都看不到）。把首屏推到工具条上方，
 * 才是"看得见、点得到"的设计现场。
 */
function ensureLiveNodeVisible(nodeId: string): void {
  if (!nodeId || typeof document === 'undefined') return
  const canvas = document.querySelector('.board-canvas')
  const node = document.querySelector(`[data-board-node-id="${nodeId.replace(/"/g, '\\"')}"]`)
  if (!canvas || !node) return
  const cr = canvas.getBoundingClientRect()
  const nodeEl = node.getBoundingClientRect()
  // 原生视图盖的是**页面区**（`.board-node-shot`，不含卡头/描边），不是整个卡片。
  // 用卡片的 top 会少算一个卡头高度，平移后仍然被底部工具条挡住（这就是第一版的实际症状）。
  const shotEl = node.querySelector('.board-node-shot')
  const shot = shotEl ? shotEl.getBoundingClientRect() : nodeEl
  if (!(cr.width > 0) || !(shot.width > 0)) return
  const st = useBoardStore.getState()
  const vp = st.viewport
  if (!(vp.k > 0)) return
  const boardNode = st.board.nodes.find((n) => n.id === nodeId)
  const designViewport = boardNode && boardNode.kind === 'artifact'
    ? effectiveArtifactViewport(boardNode.artifact.viewport, boardNode.frame)
    : null
  // 原生视图矩形 = 页面区左上角 + **设计视口尺寸**（canvasLiveGateOf 的口径：宽度必须
  // ≡ viewport.w，高度就是 viewport.h —— 不是 viewport.h × k）。
  const liveW = designViewport ? designViewport.w : shot.width
  const liveH = designViewport ? designViewport.h : Math.min(shot.height, cr.height)
  const nr = { left: shot.left, top: shot.top }
  const pad = 16
  let dx = 0
  let dy = 0
  // 横向：dock 占走右侧 340px，首屏页面区必须整体在剩余宽度内。
  const overflowRight = (nr.left + liveW) - (cr.right - pad)
  if (overflowRight > 0) dx = overflowRight
  // 纵向：底部浮动的选区工具条（occluder）与首屏相交时，原生视图会被 I8 隐藏。
  const bar = document.querySelector('.board-selbar')
  const br = bar ? bar.getBoundingClientRect() : null
  if (br && br.height > 0) {
    const overflowBottom = (nr.top + liveH) - (br.top - pad)
    if (overflowBottom > 0) dy = overflowBottom
  }
  // 首屏比剩余区域还大时（k > 1）：不放弃平移，而是把**左上角**对齐到画布内 ——
  // 至少首屏的上半部分可见可点（整块可见做不到，那是缩放档位的责任，不是这里的）。
  dx = Math.max(0, Math.min(dx, nr.left - cr.left - pad))
  dy = Math.max(0, Math.min(dy, nr.top - cr.top - pad))
  if (!dx && !dy) return
  st.setViewport({ ...vp, x: vp.x - dx, y: vp.y - dy })
}

export default function BoardDesignDock() {
  const t = useT()
  const design = useAppStore((s) => s.canvasDesign)
  const info = useAppStore((s) => s.artifactSelectionInfo[design.srcPath])
  const uiAction = useAppStore((s) => s.artifactDesignUiAction[design.srcPath])
  const retry = useAppStore((s) => s.retryCanvasDesign)
  const exit = useAppStore((s) => s.exitCanvasDesign)
  const focusField = useAppStore((s) => s.focusArtifactDesignField)
  const consumeAction = useAppStore((s) => s.consumeArtifactDesignUiAction)
  const showToast = useAppStore((s) => s.showToast)
  // 只有任务目标这个节点此刻还在 live（面板才有可注入的视图）。Retry 只在有视图时给。
  const liveReady = useBoardStore((s) => s.canvasLive.nodeId === design.nodeId && s.canvasLive.state === 'live' && !!s.canvasLive.sessionId)

  const active = canvasDesignActive(design)
  const waiting = canvasDesignWaiting(design)
  const count = info?.count ?? (info ? 1 : 0)
  const lastAtRef = useRef(0)

  // 画布页面被卸载（切到白板/别的整页形态、窗口收尾）：设计会话必须收 —— 控制器随
  // BoardCanvasLive 一起卸载，没有别的东西会再替这条会话发 render:close / setDesign(false)。
  useEffect(() => () => {
    if (canvasDesignActive(useAppStore.getState().canvasDesign)) useAppStore.getState().exitCanvasDesign('dock-unmount')
  }, [])

  // 打开时把 live 节点挪进剩余区域（一次）。依赖里不放 viewport：setViewport 会重渲染，
  // 放进来就成了"每次平移都再挪一次"的死循环。
  useEffect(() => {
    if (!active) return
    const raf = requestAnimationFrame(() => ensureLiveNodeVisible(design.nodeId))
    return () => cancelAnimationFrame(raf)
  }, [active, design.nodeId])

  // 页内工具条 / 右键菜单的宿主动作（design_action 队列）。
  useEffect(() => {
    if (!active || !uiAction || uiAction.at <= lastAtRef.current) return
    lastAtRef.current = uiAction.at
    consumeAction(design.srcPath)
    const action = uiAction.action
    if (action === 'exit') {
      exit('page-exit')
      return
    }
    if (action === 'text') {
      focusField(design.srcPath, 'text')
      return
    }
    if (action === 'reload') {
      useAppStore.getState().reloadCanvasDesignView()
      return
    }
    if (action === 'ask' || action === 'comment') {
      // 画布内设计的 Ask/Comment 需要 BoardAsk 的节点投影，本期不做（P1-D1 范围外）。
      // 明说一句，而不是让按钮看起来"点了没反应"。
      showToast(t('bd.canvasDesign.askUnsupported'), 'error')
      return
    }
    // select / hand / properties：面板常驻，不需要展开/收起 —— 这三条在画布上没有副作用。
  }, [active, uiAction, design.srcPath, consumeAction, exit, focusField, showToast, t])

  const stateText = useMemo(() => {
    switch (design.state) {
      case 'enabling': return t('bd.canvasDesign.state.enabling')
      case 'reloading': return t('bd.canvasDesign.state.reloading').replace('{v}', String(design.version))
      case 'enabled': return t('bd.canvasDesign.state.enabled').replace('{v}', String(design.version))
      case 'blocked': return t(`bd.canvasDesign.code.${canvasDesignCodeKey(design.code)}`)
      default: return ''
    }
  }, [design.state, design.version, design.code, t])

  if (!active) return null

  return (
    <aside
      className={`board-design-dock is-${design.state}`}
      data-board-design-dock="1"
      data-canvas-design={design.state}
      data-canvas-design-src={design.srcPath}
      data-canvas-design-version={design.version}
      data-canvas-design-code={design.code || undefined}
      // I8：与原生视图相交时必须让它**藏起来**（不是盖上去）。dock 是 flex 兄弟节点，
      // 正常情况下永不重叠；这条标注是给"节点被平移/缩放推到 dock 底下"的兜底。
      data-board-occluder="1"
      aria-label={t('bd.canvasDesign.aria')}
    >
      <header className="board-design-dock-head">
        <span className="board-design-dock-title">{t('bd.canvasDesign.title')}</span>
        <span className="board-design-dock-ver">v{design.version || '?'}</span>
        <span
          className={`board-design-dock-state is-${design.state}`}
          data-canvas-design-state-text="1"
          role="status"
          aria-live="polite"
        >
          {stateText}
        </span>
        <button
          type="button"
          className="board-design-dock-close"
          data-canvas-design-exit="1"
          title={t('bd.canvasDesign.exit')}
          aria-label={t('bd.canvasDesign.exit')}
          onClick={() => exit('dock-close')}
        >
          ×
        </button>
      </header>

      {waiting ? (
        <div className="board-design-dock-body is-waiting" data-canvas-design-waiting="1" role="status">
          <span className="board-node-spin" aria-hidden="true" />
          <span>{design.state === 'reloading' ? t('bd.canvasDesign.hint.reloading') : t('bd.canvasDesign.hint.enabling')}</span>
        </div>
      ) : design.state === 'blocked' ? (
        <div className="board-design-dock-body is-blocked" data-canvas-design-blocked="1" role="alert">
          <p className="board-design-dock-error">{design.reason || t(`bd.canvasDesign.code.${canvasDesignCodeKey(design.code)}`)}</p>
          <p className="board-design-dock-code mono">{design.code || 'INSPECTOR_BLOCKED'}</p>
          <div className="board-design-dock-actions">
            <button
              type="button"
              className="hai-toolbar-btn"
              data-canvas-design-retry="1"
              disabled={!liveReady}
              title={liveReady ? t('bd.canvasDesign.retry') : t('bd.canvasDesign.code.liveGone')}
              onClick={() => void retry()}
            >
              {t('bd.canvasDesign.retry')}
            </button>
            <button
              type="button"
              className="hai-toolbar-btn"
              data-canvas-design-leave="1"
              onClick={() => exit('blocked-leave')}
            >
              {t('bd.canvasDesign.exit')}
            </button>
          </div>
        </div>
      ) : (
        <div className="board-design-dock-body">
          <p className="board-design-dock-hint" data-canvas-design-hint="1">
            {count > 0
              ? t('bd.canvasDesign.hint.selection').replace('{n}', String(count))
              : t('bd.canvasDesign.hint.pick')}
          </p>
          {/* 既有面板：单选读模型 → 属性表单；多选（count≥2）→ 字号/文字色/背景色批量。
              一次提交 = 一个版本 + 一个撤销组（applyArtifactDesignOps 的 canvas 分支）。 */}
          <ArtifactDesignPanel srcPath={design.srcPath} onClose={() => exit('panel-close')} />
        </div>
      )}
    </aside>
  )
}
