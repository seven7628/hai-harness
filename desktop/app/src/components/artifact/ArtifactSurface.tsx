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
  // 「只有 ResizeObserver」是不够的（2026-11-27 用户截图：左边/上边露底、底部压住 statusbar）：
  // 坑位可以**只平移不改尺寸**，此时 ResizeObserver 一次都不响；反过来，拖分隔条时布局可能
  // 在**指针抬起后**才提交，而那一刻没有任何事件能叫醒一个已经停下来的观察窗。
  // 所以这里是「逐帧追动画 + 事件 + 常驻低频兜底」：
  //   · RO / animationend / transitionend / 捕获 scroll / window resize → 逐帧追 300ms
  //     （transform 动画期间 RO 不响，只有逐帧才能跟住位移）；
  //   · 150ms 兜底量一次（只在矩形变化时下发）：拖拽、祖先 style 变化、指针抬起后才落定的
  //     宽度都靠它收敛；后台窗口 rAF 被暂停时也只有它还在工作。
  //   一次 getBoundingClientRect 是微秒级，且不发 IPC 就没有任何副作用。
  useEffect(() => {
    const el = ref.current
    if (!el || !tab.viewId) return
    let alive = true
    let raf = 0
    let last = ''
    let until = 0

    const measure = () => {
      const r = embedRectOf(el)
      if (!r) return
      const key = `${r.x},${r.y},${r.width},${r.height}`
      if (key === last) return
      last = key
      void platform.rect(tab.id, r)
    }
    const frame = () => {
      // 先归零：`kick` 用 `if (!raf)` 判断「有没有在飞」，不归零会让后续事件全部哑掉。
      raf = 0
      if (!alive) return
      measure()
      if (performance.now() < until) raf = requestAnimationFrame(frame)
    }
    const kick = () => {
      if (!alive) return
      // 同步量一次：RO 回调本身就跑在布局之后，这里拿到的已是新矩形。不能只靠 rAF ——
      // 窗口被遮挡/在后台时 Chromium 会暂停 rAF、把定时器节流到秒级，那样「拖动后视图
      // 不跟」会一直停在那里（2026-11-27 用户报，e2e 在后台窗口里必现）。
      measure()
      until = Math.max(until, performance.now() + 300)
      if (!raf) raf = requestAnimationFrame(frame)
    }
    const ro = new ResizeObserver(kick)
    ro.observe(el)
    // transform 动画不改 size → 只能靠这些事件；scroll 用捕获，祖先滚动也能收到。
    const doc = el.ownerDocument
    doc.addEventListener('animationend', kick, true)
    doc.addEventListener('transitionend', kick, true)
    doc.addEventListener('scroll', kick, true)
    window.addEventListener('resize', kick)
    const poll = window.setInterval(measure, 150)
    kick()
    return () => {
      alive = false
      ro.disconnect()
      window.clearInterval(poll)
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
      {tab.status === 'evicted' ? (
        <div className="artifact-surface__loading">产物页已暂时卸载（切回这个标签时会重新加载）</div>
      ) : null}
    </div>
  )
}
