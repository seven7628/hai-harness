import { useEffect, useRef } from 'react'
import { useAppStore, type WebTabInstance } from '../../store/useAppStore'
import { embedRectOf } from '../../lib/embedRect'
import { showNativeViewGuarded } from '../../lib/nativeViewGate'
import { uiModalOpenOf, useDomOverlayOpen } from '../../lib/uiOverlay'
import type { PlatformApi } from '../../platform/types'
import { ArtifactStatus } from './ArtifactStatus'
import './artifact.css'

/**
 * 产物 Shell 的挂载点。
 *
 * 这里**不渲染**产物内容：真正的 WebContentsView 在 main 的 artifact-view 池里，
 * 本组件只负责量矩形、激活、显隐和浮层 gate。与 WebTab 的边界一致：
 * DOM 只提供一个准确的坑位，原生视图浮在它上面。
 */
export function ArtifactSurface({
  tab,
  maximized,
  platform,
}: {
  tab: WebTabInstance
  maximized: boolean
  platform: PlatformApi
}) {
  const ref = useRef<HTMLDivElement>(null)
  const rightExpanded = useAppStore((s) => s.rightExpanded)
  const modalOpen = useAppStore((s) =>
    uiModalOpenOf({
      inSettings: s.inSettings,
      inSkills: s.inSkills,
      inCron: s.inCron,
      inArtifacts: s.inArtifacts,
      showNewWsModal: s.showNewWsModal,
      askQuestion: s.questions.length > 0,
      askRelease: !!s.release,
    }),
  )
  // 右栏面板级菜单（⌄ / ＋ / 标签右键）由 store 镜像（RightPanel 的 panelMenuOpen）。
  // 原生视图恒在 DOM 之上，菜单不隐藏就会被产物画面盖住（2026-11-27 用户报「右键标签，
  // 弹框内容被遮挡」）。DOM 覆盖层（其它右键菜单 / 选择浮层…）再问一次 DOM 兜底。
  const menuOpen = useAppStore((s) => s.panelMenuOpen)
  const domOverlayOpen = useDomOverlayOpen(ref, !!tab.viewId)
  const suppressed = !rightExpanded || modalOpen || menuOpen || domOverlayOpen

  // 激活 + 可见性：切标签、panel↔max、浮层 gate 都走这里。
  useEffect(() => {
    if (!tab.viewId) return
    let alive = true
    void (async () => {
      if (!alive) return
      await platform.activate(tab.id)
      const r = ref.current ? embedRectOf(ref.current) : undefined
      if (r) await platform.rect(tab.id, r)
      await showNativeViewGuarded(
        {
          show: async (rect) => {
            if (rect) await platform.rect(tab.id, rect)
            return platform.visible(tab.id, true)
          },
          hide: () => platform.visible(tab.id, false),
        },
        () => suppressed,
      )
    })()
    return () => {
      alive = false
      void platform.visible(tab.id, false)
    }
  }, [tab.id, tab.viewId, suppressed, maximized, platform])

  // 只量、不猜：量不到（卸载/0×0）什么都不发，避免把原生视图缩成 80×80。
  //
  // 但「只有 ResizeObserver」是不够的（2026-11-27 用户截图：左边/上边露底、底部压住 statusbar）：
  // 坑位可以**只平移不改尺寸**，此时 ResizeObserver 一次都不响，视图永远停在旧位置：
  //   · `.right-body` 入场动画 slideRight：transform: translateX(18px)，首帧量到的 x 偏右 18px；
  //   · 主区顶部 banner/布局在启动后 ~360ms 收掉：整个右栏上移 10px，尺寸不变。
  // 这两条都发生在「打开产物」的头 400ms 内，正好撞上第一次量测。
  // 处置：开一个**有界**的逐帧观察窗（动画结束 + 连续 3 帧不变就停），并由位置变化的
  // 信号（animationend / transitionend / 捕获阶段 scroll / 窗口 resize）续窗 —— 不做常驻轮询。
  useEffect(() => {
    const el = ref.current
    if (!el || !tab.viewId) return
    let alive = true
    let raf = 0
    let last = ''
    let stable = 0
    let until = performance.now() + 700

    const send = () => {
      if (!alive) return
      const r = embedRectOf(el)
      if (r) {
        const key = `${r.x},${r.y},${r.width},${r.height}`
        if (key !== last) {
          last = key
          stable = 0
          void platform.rect(tab.id, r)
        } else {
          stable++
        }
      }
      if (performance.now() < until || stable < 3) raf = requestAnimationFrame(send)
    }
    const kick = () => {
      if (!alive) return
      until = Math.max(until, performance.now() + 320)
      if (!raf) raf = requestAnimationFrame(send)
    }
    const ro = new ResizeObserver(kick)
    ro.observe(el)
    // transform 动画不改 size → 只能靠这些事件续窗；scroll 用捕获，祖先滚动也能收到。
    const doc = el.ownerDocument
    doc.addEventListener('animationend', kick, true)
    doc.addEventListener('transitionend', kick, true)
    doc.addEventListener('scroll', kick, true)
    window.addEventListener('resize', kick)
    // 恢复路径（刷新渲染层）时面板宽度/左栏宽度可能晚于首帧才落定，且**只平移**。
    // 几个一次性补测点把这段尾巴兜住，仍然不做常驻轮询。
    const tail = [800, 1600, 3000].map((ms) => window.setTimeout(kick, ms))
    kick()
    return () => {
      alive = false
      ro.disconnect()
      for (const t of tail) window.clearTimeout(t)
      doc.removeEventListener('animationend', kick, true)
      doc.removeEventListener('transitionend', kick, true)
      doc.removeEventListener('scroll', kick, true)
      window.removeEventListener('resize', kick)
      if (raf) cancelAnimationFrame(raf)
    }
  }, [tab.id, tab.viewId, platform])

  if (tab.status === 'error') {
    return <ArtifactStatus tab={tab} platform={platform} />
  }

  return (
    <div
      ref={ref}
      className="artifact-surface"
      data-artifact-id={tab.artifactId}
      data-view-id={tab.viewId ?? ''}
    >
      {tab.status === 'opening' || tab.status === 'loading' ? (
        <div className="artifact-surface__loading">正在打开产物…</div>
      ) : null}
    </div>
  )
}
