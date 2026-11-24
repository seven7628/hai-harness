// 画布内单 hot live 的**控制器**（P1-C1）：把"用户点了哪张卡片"接到真实的
// preview → render:open → render:rect/hide/close 上，并负责唯一一份几何测量。
//
// 为什么是组件而不是 store action：
//   · 几何要 DOM（`.board-node-shot` 的 getBoundingClientRect）——store 里没有 DOM；
//   · rect 同步要 rAF + 节流（§4.5.4：rAF 合并、≤30Hz、变化 >1px 才发）——那是渲染生命周期；
//   · 遮罩/失焦/可见性都是 window/document 事件。
// store 只持有"意图 + 会话 + 世代"（谁在 live、会话 id、原因），所以徽标、Esc、e2e 都能
// 从 store 读到同一个事实（I1：一块板同时最多一个 live）。
//
// 三条不变量（都在这里收口）：
//   · I7：页面区屏幕尺寸 ≡ 设计视口才挂（窄/宽 2px 内）；不达标 ⇒ **销毁视图**退快照；
//   · I8：遮挡/失焦 ⇒ 只 hide（视图保活），不缩不挪；
//   · I11：任何失败都写 reason，绝不留在"看起来在加载"。
import { useCallback, useEffect, useRef } from 'react'
import { getTransport } from '../../transport'
import type { RenderOpenRequest, RenderStateEvent } from '../../transport/types'
import { useAppStore } from '../../store/useAppStore'
import { useBoardStore } from '../../store/useBoardStore'
import { isArtifactNode } from '../../lib/board'
import { scanOccluders } from '../../lib/boardOverlay'
import { snapshotSchemeNow } from '../../lib/boardSnapshotScheme'
import {
  LIVE_RECT_MIN_INTERVAL_MS,
  canvasLiveHoldsRestore,
  canvasLiveNativeEvent,
  canvasPageAreaOf,
  canvasLiveOf,
  liveRectChanged,
  liveRectWire,
  openCanvasLive,
  renderKeyOf,
  pageAreaFromDom,
  type CanvasLiveReason,
  type CanvasLiveView,
} from '../../lib/canvasLive'
import type { RenderRect } from '../../lib/renderSession'

/** 页面区回退几何（世界 → 屏幕）：与 board.css 的 .board-node / .board-node-head 同口径。
 *  只在 `.board-node-shot` 还没挂上时用（正常路径一律用 DOM 实测，CSS 改了不用同步改这里）。 */
const NODE_HEAD = { top: 1 + 26 + 1, bottom: 1, side: 1 }

/** 挂载失败后的重试间隔（只在矩形真的变了或过了这么久才再试，避免每帧打一次 IPC）。 */
const REMOUNT_RETRY_MS = 400

interface Props {
  /** 画布根（世界层 transform 的坐标系原点）。 */
  canvasRef: React.RefObject<HTMLDivElement | null>
}

/** 视口内 CSS px 的矩形是否完整落在窗口内容区（越界 ⇒ 主进程会裁，页面就会重排）。 */
function rectInsideWindow(r: RenderRect): boolean {
  if (typeof window === 'undefined') return true
  const w = Number(window.innerWidth)
  const h = Number(window.innerHeight)
  if (!(w > 0) || !(h > 0)) return true
  return r.x >= -0.5 && r.y >= -0.5 && r.x + r.w <= w + 0.5 && r.y + r.h <= h + 0.5
}

export default function BoardCanvasLive({ canvasRef }: Props): null {
  const nodeId = useBoardStore((s) => s.canvasLive.nodeId)
  const sessionId = useBoardStore((s) => s.canvasLive.sessionId)
  const epoch = useBoardStore((s) => s.canvasLive.epoch)
  const liveState = useBoardStore((s) => s.canvasLive.state)
  // 画布设计会话（P1-D1）：只读，不在这里改；它决定 ①版本推进后要不要换 URL ②视图没了怎么报。
  const designSession = useAppStore((s) => s.canvasDesign)

  /** 粘滞闸：窗口失焦/最小化之后**不许**自动恢复，必须等用户动作（P1-A 的纪律）。 */
  const holdRef = useRef<CanvasLiveReason | null>(null)
  /** 上一次真正发出去的矩形 + 可见性（节流的比较基准）。 */
  const sentRef = useRef<{ rect: RenderRect | null; visible: boolean }>({ rect: null, visible: false })
  /** 最近一次挂载尝试（防重入 + 重试节流）。 */
  const mountRef = useRef<{ at: number; rect: RenderRect | null; busy: boolean }>({ at: 0, rect: null, busy: false })
  /** `render:rect` 的单调序号（P1-A 按 seq 丢乱序）。 */
  const seqRef = useRef(0)
  /** 版本解析的重试节流（follow latest 且列表里没有 latest 时才会走到）。 */
  const resolveRef = useRef({ at: 0 })
  /**
   * 主进程报过 clipped 的那一版矩形。
   *
   * 为什么需要它：`clipped` 是主进程的结论（bounds 被裁 = 页面重排），而渲染层的
   * `rectInsideWindow` 只是估算（zoomFactor ≠ 1 时两者会不一致）。记下来之后，
   * 只要矩形没真的变过就不再发 IPC —— 否则每 33ms 发一次 rect + hide，纯烧 CPU。
   */
  const clippedRef = useRef<RenderRect | null>(null)
  /**
   * 挂载被"钉住"的原因：挂载失败 / 渲染进程崩溃之后**不自动重试**。
   *
   * 自动重试在"页面本身一直崩"的场景里表现为每 400ms 建一次渲染进程 —— 比失败更糟。
   * 解除只认用户的显式动作（点节点/画布 = 新世代或 pointerdown），与 P1-A 的
   * 「restore only when asked」同一口径。
   */
  const blockRef = useRef<CanvasLiveReason | null>(null)

  // —— 主进程状态事件：唯一的"native 说什么"入口 ——
  useEffect(() => {
    const t = getTransport()
    if (typeof t.onRenderState !== 'function') return
    return t.onRenderState((ev: RenderStateEvent) => {
      const st = useBoardStore.getState()
      const cur = st.canvasLive
      // 只接受**当前会话**的事件：切换目标之后旧会话的 closed/hidden 一律丢弃。
      if (!cur.sessionId || ev.sessionId !== cur.sessionId) return
      st.canvasLiveEvent(
        canvasLiveNativeEvent({
          epoch: cur.epoch,
          sessionId: ev.sessionId,
          state: ev.state,
          reason: ev.reason,
          rect: ev.bounds ? { x: ev.bounds.x, y: ev.bounds.y, w: ev.bounds.width, h: ev.bounds.height } : null,
        }),
      )
      if (ev.state === 'crashed') {
        // 渲染进程没了：钉住，别自动重建（用户点一下才重试）。
        blockRef.current = 'process-gone'
      }
      if (ev.state === 'hidden') {
        // 失焦/最小化：粘住，**不**自动恢复（恢复只认用户的显式动作，见 onGesture）。
        if (ev.reason === 'window-blur' || ev.reason === 'window-minimize') {
          holdRef.current = ev.reason === 'window-blur' ? 'window-blur' : 'window-minimize'
        }
      }
      // P1-A 的 I7 事实：bounds ≠ viewport（外观设置里的原生 zoom ≠ 1、或主进程裁过）——
      // 页面已经被**重排**了。这不是"藏一下"能解决的：关掉会话、退回快照、说清原因，
      // 并钉住（重试只会再重排一次；主进程的 window zoom 是持久条件）。
      if (ev.viewportMatch === false && (ev.state === 'live' || ev.state === 'mounting')) {
        blockRef.current = 'viewport-mismatch'
        sentRef.current = { rect: null, visible: false }
        useBoardStore.getState().canvasLiveEvent({ type: 'gate', epoch: cur.epoch, ok: false, reason: 'viewport-mismatch' })
      }
    })
    // 订阅只跟会话 id 无关：用 getState 在回调里读最新切片，避免反复重订阅。
  }, [])

  // —— 显式用户动作解除粘滞闸（失焦之后要用户"再碰一下"才回来）——
  useEffect(() => {
    const root = canvasRef.current
    if (!root) return
    const onGesture = (): void => {
      // 用户碰了画布 = 显式要求重来：崩溃/失败之后允许再挂一次（不是自己刷屏）。
      if (blockRef.current) {
        blockRef.current = null
        mountRef.current = { at: 0, rect: null, busy: false }
      }
      if (holdRef.current && canvasLiveHoldsRestore(holdRef.current)) {
        // 'unsupported'/'clipped' 不是用户能解除的：只解除失焦类。
        if (holdRef.current === 'window-blur' || holdRef.current === 'window-minimize' || holdRef.current === 'viewport-mismatch') {
          holdRef.current = null
        }
      }
    }
    root.addEventListener('pointerdown', onGesture, true)
    return () => root.removeEventListener('pointerdown', onGesture, true)
  }, [canvasRef])

  // —— 新目标/新世代：几何重来一次，粘滞闸归零 ——
  useEffect(() => {
    holdRef.current = null
    // 新目标/新世代 = 用户明确要重来：挂载失败/崩溃的"钉住"也一起解除。
    blockRef.current = null
    sentRef.current = { rect: null, visible: false }
    mountRef.current = { at: 0, rect: null, busy: false }
  }, [epoch])

  // —— 页面隐藏（最小化/切走）：立即 hide，不靠主进程的 window 事件 ——
  useEffect(() => {
    if (typeof document === 'undefined') return
    const onVis = (): void => {
      if (document.visibilityState !== 'hidden') return
      const st = useBoardStore.getState()
      const cur = st.canvasLive
      if (!cur.sessionId) return
      holdRef.current = 'window-minimize'
      sentRef.current = { rect: null, visible: false }
      void getTransport().renderHide?.({ sessionId: cur.sessionId, reason: 'window-minimize' })
    }
    document.addEventListener('visibilitychange', onVis)
    return () => document.removeEventListener('visibilitychange', onVis)
  }, [])

  /**
   * 量出页面区（窗口 client CSS px）。
   *
   * 唯一事实源是 `.board-node-shot` 的 getBoundingClientRect：它天然排除了卡头与描边，
   * CSS 改了也不会漂。元素还没挂上时才退回"世界坐标 → 屏幕"的算式。
   */
  const measurePageArea = useCallback((id: string): { pageArea: RenderRect | null; headerBottom: number } => {
    const root = canvasRef.current
    const st = useBoardStore.getState()
    const node = st.board.nodes.find((n) => n.id === id)
    if (!root || !node || !isArtifactNode(node)) return { pageArea: null, headerBottom: NaN }
    let host: Element | null = null
    try {
      const all = root.querySelectorAll('[data-board-node-id]')
      for (let i = 0; i < all.length; i++) {
        if (all[i].getAttribute('data-board-node-id') === id) {
          host = all[i]
          break
        }
      }
    } catch {
      host = null
    }
    const head = host?.querySelector('.board-node-head')
    const headerBottom = head ? head.getBoundingClientRect().bottom : NaN
    const shot = host?.querySelector('.board-node-shot')
    const dom = shot ? pageAreaFromDom(shot.getBoundingClientRect() as DOMRect) : null
    if (dom) return { pageArea: dom, headerBottom }
    const cr = root.getBoundingClientRect()
    return {
      pageArea: canvasPageAreaOf({
        canvas: { left: cr.left, top: cr.top },
        viewport: st.viewport,
        frame: node.frame,
        head: NODE_HEAD,
      }),
      headerBottom,
    }
  }, [canvasRef])

  /** 这一帧的决策（P1-B + I7 + 遮挡 + 粘滞闸）。 */
  const decide = useCallback((id: string): { view: CanvasLiveView | null } => {
    const st = useBoardStore.getState()
    const node = st.board.nodes.find((n) => n.id === id)
    if (!node || !isArtifactNode(node)) return { view: null }
    const { pageArea, headerBottom } = measurePageArea(id)
    const viewport = node.artifact.viewport
    const occl = scanOccluders(typeof document === 'undefined' ? null : document)
    const cur = st.canvasLive
    const version = st.canvasLiveVersionOf(id)
    // 配色必须与节点的快照键一致（ArtifactNodeView 用 useSnapshotScheme）：默认主题是
    // 深色，写死 'light' 会让键永远对不上 → 节点永远停在 snapshot-pending。
    const scheme = snapshotSchemeNow()
    // 与节点视图同一个缓存键（I3/I5）：有这张图才允许挂原生视图（I15）——
    // 直接读 renderKeyOf（= snapshotKeyFor），不新造一份键格式。
    const snapshotKey = renderKeyOf({
      artifactId: node.artifact.artifactId,
      version,
      entry: node.artifact.entry,
      viewport,
      scheme,
    })
    // 视图矩形被窗口裁掉时的判据在渲染层算：主进程也会裁（它照做），但那已经重排过了。
    const view = canvasLiveOf({
      target: true,
      nodeId: id,
      frame: node.frame,
      canvasK: st.viewport.k,
      pageArea,
      viewport,
      key: {
        artifactId: node.artifact.artifactId,
        // 必须是**解析后**的版本（I3）：0（follow latest 还没解析）会让 RenderKey 变空串，
        // P1-B 于是报 version-unresolved —— 那时不挂（先解析，见循环里的 resolve 分支）。
        version,
        entry: node.artifact.entry,
        viewport,
        scheme,
      },
      occluders: occl.rects,
      pendingOverlay: occl.pending,
      hold: holdRef.current,
      // I15：底下必须有这张整页快照才挂（键与 ArtifactNodeView 同一个 renderKeyOf）。
      snapshotReady: snapshotKey !== '' && !!st.snapshots[snapshotKey],
      session: cur.sessionId
        ? {
            exists: true,
            // 三态而不是"挂载中/不是"：crashed 会话保不活（liveAlive=false → rect=null →
            // 收会话），否则会拿着一个已经没有渲染进程的会话反复发 rect。
            state: cur.state === 'mounting' ? 'mounting' : cur.state === 'live' ? 'live' : 'degraded',
            reason: cur.reason,
          }
        : { exists: false },
    })
    // 矩形被窗口裁掉 = 主进程只会画交集（页面会重排）→ **不许有视图**（不是藏）。
    // 必须在 render:open 之前就判掉：主进程收到这个 rect 会立刻 setBounds(交集)，
    // 那一瞬间页面已经按裁过的 bounds 重排了。
    if (view.rect && !rectInsideWindow(view.rect)) {
      return { view: { ...view, rect: null, liveVisible: false, liveAlive: false, reason: 'clipped' } }
    }
    // 硬护栏：原生视图绝不许盖住卡头（卡头是 DOM 交互区：打开/版本/设备菜单）。
    // 页面区矩形本来就排除卡头；这条是防 CSS 漂移（改了卡头高度却忘了改几何）——
    // 宁可退快照，也不要一个盖住按钮的不透明窗口。
    if (view.rect && Number.isFinite(headerBottom) && view.rect.y < headerBottom - 0.5) {
      return { view: { ...view, rect: null, liveVisible: false, liveAlive: false, reason: 'viewport-mismatch' } }
    }
    return { view }
  }, [measurePageArea])

  /** 关闭当前会话（幂等；调用方负责推进世代/清切片）。 */
  const closeSession = useCallback((sessionId: string, reason: CanvasLiveReason): void => {
    const t = getTransport()
    sentRef.current = { rect: null, visible: false }
    void t.renderClose?.({ sessionId }).catch(() => undefined)
    const st = useBoardStore.getState()
    st.canvasLiveEvent({ type: 'released', epoch: st.canvasLive.epoch, reason })
  }, [])

  // —— 主循环（rAF，≤30Hz）：唯一的"该不该挂/该不该可见/该发什么矩形" ——
  useEffect(() => {
    const start = useBoardStore.getState().canvasLive
    // 目标没了但会话还在（关板/换板已经把 nodeId 清掉）→ 也要跑，否则没人发 render:close。
    if (!start.nodeId && !start.sessionId) return
    let raf = 0
    let last = 0
    let stopped = false

    const tick = (now: number): void => {
      if (stopped) return
      raf = requestAnimationFrame(tick)
      if (now - last < LIVE_RECT_MIN_INTERVAL_MS) return
      last = now
      const t = getTransport()
      const st = useBoardStore.getState()
      const cur = st.canvasLive
      // ⓪ 已经要求关闭（Esc / 关板 / 换板 / 删节点）：**先**把会话收掉，再管目标。
      //    顺序反了就会出现"nodeId 已经清空 → 循环提前 return → 原生视图没人关"。
      if (cur.state === 'closed' && cur.sessionId) {
        closeSession(cur.sessionId, cur.reason)
        return
      }
      // 世代/目标在跑的过程中被换掉：下一帧会用新切片重来，这一帧什么都不能做。
      if (!cur.nodeId || cur.nodeId !== nodeId) return
      if (typeof t.renderOpen !== 'function' || typeof t.renderRect !== 'function') {
        blockRef.current = 'unsupported'
        if (cur.reason !== 'unsupported') {
          st.canvasLiveEvent({ type: 'degrade', epoch: cur.epoch, reason: 'unsupported' })
        }
        return
      }

      // ① 目标没了（被删/被换板）：收会话。
      const node = st.board.nodes.find((n) => n.id === cur.nodeId)
      if (!node || !isArtifactNode(node)) {
        if (cur.sessionId) closeSession(cur.sessionId, 'node-gone')
        else st.canvasLiveEvent({ type: 'cleanup', epoch: st.canvasLive.epoch, reason: 'node-gone' })
        return
      }

      const { view } = decide(nodeId)
      if (!view) return
      const rect = view.rect

      // ③ 还没有会话：几何达标就挂，不达标就把原因写回去（快照 + 「放大到 100% 可交互」）。
      if (!cur.sessionId) {
        if (!rect) {
          if (cur.reason !== view.reason || (cur.state !== 'degraded' && cur.state !== 'idle')) {
            st.canvasLiveEvent({ type: 'gate', epoch: cur.epoch, ok: false, reason: view.reason })
          }
          // 跟随最新的节点还没解析出版本（I3）：这里补一次解析，成功后按新 key 重进。
          if (view.reason === 'version-unresolved' && Date.now() - resolveRef.current.at > REMOUNT_RETRY_MS) {
            resolveRef.current.at = Date.now()
            void st.resolveCanvasLiveTarget(nodeId).then((r) => {
              const latest = useBoardStore.getState().canvasLive
              if (!r.ok || latest.nodeId !== nodeId || latest.epoch !== cur.epoch) return
              useBoardStore.getState().enterCanvasLive(nodeId, { force: true })
            })
          }
          return
        }
        if (blockRef.current) return
        const now2 = Date.now()
        const changed = liveRectChanged(mountRef.current.rect, rect, 1)
        if (mountRef.current.busy) return
        if (!changed && now2 - mountRef.current.at < REMOUNT_RETRY_MS) return
        mountRef.current = { at: now2, rect, busy: true }
        void (async () => {
          const res = await openCanvasLive({
            resolve: () => st.resolveCanvasLiveTarget(nodeId),
            // URL 的唯一来源：主进程的 artifact:preview（`render:open` 会核对签发登记表）。
            preview: async (target) => {
              const r = await t.artifactPreview({
                workspace: target.workspace,
                id: target.artifactId,
                version: target.version,
                ...(target.entry ? { entry: target.entry } : {}),
                session_id: useAppStore.getState().activeSessionId,
              })
              return { ok: r.ok, url: r.url, version: r.version, code: r.code, error: r.error }
            },
            open: (req) => t.renderOpen!(req as RenderOpenRequest),
          }, { rect })
          mountRef.current.busy = false
          const latest = useBoardStore.getState().canvasLive
          if (latest.nodeId !== nodeId || latest.epoch !== cur.epoch) {
            // 迟到：目标已经换掉/退出。把刚建起来的会话关掉，不要留下一个没人管的视图。
            if (res.ok) void t.renderClose?.({ sessionId: res.sessionId }).catch(() => undefined)
            return
          }
          if (!res.ok) {
            // 失败要能重试，但不能自己刷屏：钉住原因，等用户动作（点节点/画布）。
            blockRef.current = res.reason
            useBoardStore.getState().canvasLiveEvent({ type: 'degrade', epoch: cur.epoch, reason: res.reason })
            return
          }
          sentRef.current = { rect, visible: true }
          useBoardStore.getState().canvasLiveEvent({ type: 'opened', epoch: cur.epoch, sessionId: res.sessionId })
          useBoardStore.getState().canvasLiveEvent({ type: 'rect', epoch: cur.epoch, rect })
        })()
        return
      }

      // ④ 有会话：几何不达标 ⇒ 销毁（不是藏：几何过了之后原地恢复会让页面按旧 bounds 重排）。
      if (!rect) {
        st.canvasLiveEvent({ type: 'gate', epoch: cur.epoch, ok: false, reason: view.reason })
        return
      }

      // 上一轮被主进程裁过、而几何没变：这一轮什么都不发（等用户把节点移回窗口内）。
      if (clippedRef.current && !liveRectChanged(clippedRef.current, rect, 1)) return
      clippedRef.current = null

      // 还在等首帧（state='mounting'）：只跟着几何走，**不许**发 hide。
      // 否则 open 里带的 visible:true 会被下一帧自己撤掉（页面还没提交就被藏了）。
      const settling = cur.state === 'mounting'
      const wantVisible = settling ? true : view.liveVisible
      if (!liveRectChanged(sentRef.current.rect, rect, 1) && sentRef.current.visible === wantVisible) return
      sentRef.current = { rect, visible: wantVisible }
      seqRef.current += 1
      const seq = seqRef.current
      const wire = liveRectWire(rect)
      if (!wire) return
      st.canvasLiveEvent({ type: 'rect', epoch: cur.epoch, rect })
      if (wantVisible) {
        void t.renderRect({ sessionId: cur.sessionId, rect: wire, seq, visible: true })
          .then((r) => {
            if (r.ok && !r.clipped) return
            // 被主进程裁过 = bounds ≠ viewport（I7 已经被破坏）：藏起来，等矩形回到窗口内。
            if (r.ok && r.clipped) {
              sentRef.current = { rect: null, visible: false }
              clippedRef.current = rect
              void t.renderHide?.({ sessionId: cur.sessionId!, reason: 'outside-window' })
              return
            }
            // 会话已经不在（换目标 / 被主进程关掉）：收干净，别停在一个永远失败的循环里。
            if (!r.ok) {
              const code = String(r.code ?? '')
              if (code === 'SESSION_MISMATCH' || code === 'NO_SESSION' || code === 'DISPOSED') {
                useBoardStore.getState().canvasLiveEvent({ type: 'gate', epoch: cur.epoch, ok: false, reason: 'clipped' })
              }
            }
          })
          .catch(() => undefined)
      } else {
        void t.renderHide?.({ sessionId: cur.sessionId, reason: view.reason }).catch(() => undefined)
      }
    }

    raf = requestAnimationFrame(tick)
    return () => {
      stopped = true
      if (raf) cancelAnimationFrame(raf)
    }
    // decide/closeSession 都是 useCallback（依赖 canvasRef）；nodeId 变了就重开循环。
  }, [nodeId, sessionId, decide, closeSession])

  // —— 画布内 Design Mode 的两个联动（P1-D1）——

  /** 已经处理过的 `canvasDesign.reload`（一次改稿只换一次 URL）。 */
  const designReloadRef = useRef(0)

  // ① 改稿成功 = 节点版本已前移：把**同一块** WebContentsView 就近导航到新版本 URL。
  //
  // 三个刻意选择：
  //   · `openCanvasLive` 的 `replace:true` —— 单视图、就地换 URL（§4.3.2，I1）。绝不
  //     exit + enter：那会先关视图再重开，中间是一次白屏 + 一次池操作。
  //   · URL 仍只来自 `artifact:preview`（主进程的签发登记表是唯一的 URL 真相）。
  //   · 开好之后立刻报 `canvasDesignViewReloaded`（reloading → enabling）：设计会话
  //     仍在，等新文档的 `inspector_ready` 自动重新注入。
  useEffect(() => {
    if (!designSession.nodeId || designSession.nodeId !== nodeId) return
    if (designSession.reload <= 0 || designSession.reload === designReloadRef.current) return
    designReloadRef.current = designSession.reload
    const cur = useBoardStore.getState().canvasLive
    if (!cur.sessionId || cur.nodeId !== nodeId) return
    const { view } = decide(nodeId)
    const t = getTransport()
    if (!view || !view.rect || typeof t.renderOpen !== 'function') {
      useAppStore.getState().canvasDesignReloadFailed(
        !view || !view.rect ? `geometry:${view ? view.reason : 'unknown'}` : 'render channel unavailable',
      )
      return
    }
    const rect = view.rect
    void (async () => {
      const res = await openCanvasLive({
        resolve: () => useBoardStore.getState().resolveCanvasLiveTarget(nodeId),
        preview: async (target) => {
          const r = await t.artifactPreview({
            workspace: target.workspace,
            id: target.artifactId,
            version: target.version,
            ...(target.entry ? { entry: target.entry } : {}),
            session_id: useAppStore.getState().activeSessionId,
          })
          return { ok: r.ok, url: r.url, version: r.version, code: r.code, error: r.error }
        },
        open: (req) => t.renderOpen!(req as RenderOpenRequest),
      }, { rect })
      const latest = useBoardStore.getState().canvasLive
      if (latest.nodeId !== nodeId || latest.epoch !== cur.epoch) {
        if (res.ok) void t.renderClose?.({ sessionId: res.sessionId }).catch(() => undefined)
        return
      }
      if (!res.ok) {
        useAppStore.getState().canvasDesignReloadFailed(String(res.code || '') || 'render:open failed')
        return
      }
      sentRef.current = { rect, visible: true }
      useBoardStore.getState().canvasLiveEvent({ type: 'opened', epoch: cur.epoch, sessionId: res.sessionId })
      useBoardStore.getState().canvasLiveEvent({ type: 'rect', epoch: cur.epoch, rect })
      useAppStore.getState().canvasDesignViewReloaded()
    })()
    // decide / nodeId 变化才需要重算；会话对象本身不参与依赖（它每次都换引用）。
  }, [designSession.reload, designSession.nodeId, nodeId, decide])

  // ② live 视图没了（几何越界 / 崩溃 / 被收）：设计会话**必须显式失败**（I11）。
  //    否则 dock 会挂着一个"已启用"的面板，而它指向的页面早就不在屏幕上了。
  useEffect(() => {
    if (!designSession.nodeId || designSession.nodeId !== nodeId) return
    if (designSession.state === 'idle' || designSession.state === 'blocked') return
    // reloading 期间视图**会**短暂没有 sessionId（replace:true 先关旧会话再记新会话）：
    // 那不是"live 没了"，是换版本本身。这一段的失败由换 URL 的回包 + reload 超时负责。
    if (designSession.state === 'reloading') return
    const cur = useBoardStore.getState().canvasLive
    const alive = !!cur.sessionId && cur.state !== 'degraded' && cur.state !== 'closed' && cur.state !== 'idle'
    if (!alive) useAppStore.getState().canvasDesignLiveLost()
  }, [designSession.nodeId, designSession.state, nodeId, sessionId, liveState])

  // —— 卸载/关板：会话必须释放（I12 无泄漏）——
  useEffect(() => {
    return () => {
      const cur = useBoardStore.getState().canvasLive
      if (!cur.sessionId) return
      // 卸载时组件树已经在拆：只发 IPC，不再回写 store（关板/换板已经清过切片）。
      void getTransport().renderClose?.({ sessionId: cur.sessionId }).catch(() => undefined)
    }
  }, [])

  return null
}
