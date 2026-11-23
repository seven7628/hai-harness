import { useEffect, useLayoutEffect, useRef, useState } from 'react'
import { createPortal } from 'react-dom'
import { useAppStore } from '../store/useAppStore'

// 全局 Toast（轻提示：保存成功/失败等）。
// 渲染在 App 根部覆盖层；store.showToast 弹新 Toast（覆盖旧），2.5s 自动消失。
// 样式对齐纸墨双主题（--surface 卡片 + --success/--error 语义色）。
//
// 两条位置纪律（2026-09 用户报障「右栏打开时 toast 被遮住一部分」）：
//  ① **portal 到 document.body**：toast 原先挂在 `.app-root` 里，祖先的 overflow /
//     transform / stacking context 都可能把它裁掉或压到别的层下面。挂到 body 上，
//     z-index 才真的是"跟谁比都最高"（9999 仍是全表最大，见 index.css）。
//  ② **让开右栏**：右栏里的产物预览/PDF/网页是 **原生 WebContentsView** —— 原生视图
//     恒合成在宿主 DOM 之上，z-index 再高也盖不住它。右栏默认占「除左栏外」的 64%，
//     视口中线往往就落在右栏里，于是居中的 toast 被预览画面切掉一截。所以居中点在
//     「窗口左边 → 右栏左边界」这段可用区域里取：放得下就仍然居中，放不下才左移
//     （而不是无条件左移 —— 右栏收起时位置与以前逐像素一致）。
//     右栏最大化到只剩一条窄边时可用区域会很窄：这里保底 200px 宽，宁可压住一条边，
//     也不把提示缩成读不出来的竖条。
const TOAST_MAX_W = 420
const TOAST_MIN_W = 200
const TOAST_GAP = 16

/** 右栏（含其中的原生视图）的左边界；量不到就是整条视口。 */
function availableRight(): number {
  const el = document.querySelector('.right')
  if (!el) return window.innerWidth
  const r = el.getBoundingClientRect()
  // display:none（Hub 模式下工作区被藏起来）时宽度为 0：当作没有右栏。
  return r.width > 0 ? r.left : window.innerWidth
}

export default function ToastView() {
  const toast = useAppStore((s) => s.toast)
  const [visible, setVisible] = useState(false)
  const [leaving, setLeaving] = useState(false)
  const ref = useRef<HTMLDivElement>(null)
  // 居中点（px）与宽度上限：由 useLayoutEffect 量出来，首帧渲染用 CSS 的默认值。
  const [geom, setGeom] = useState<{ left: number; maxWidth: number } | null>(null)

  // toast.id 变化 → 进入可见 + 自动消失计时；旧 Toast 被覆盖时重新计时
  useEffect(() => {
    if (!toast) return
    setLeaving(false)
    setVisible(true)
    const t = window.setTimeout(() => setLeaving(true), 2200)
    const t2 = window.setTimeout(() => setVisible(false), 2600)
    return () => {
      window.clearTimeout(t)
      window.clearTimeout(t2)
    }
  }, [toast?.id]) // eslint-disable-line react-hooks/exhaustive-deps

  // 定位：layout effect（画之前）算好，避免"先居中再跳走"的闪一下。
  // 右栏拖拽改变宽度时也要跟着重算 —— 所以既听 window.resize 也观察 `.right` 的尺寸。
  useLayoutEffect(() => {
    if (!toast || !visible) return
    const place = () => {
      const vw = window.innerWidth
      // limit = 右栏左边界再往里让一个间距：toast 的右边缘不许越过它。
      const limit = availableRight() - TOAST_GAP
      const maxWidth = Math.max(TOAST_MIN_W, Math.min(TOAST_MAX_W, limit - TOAST_GAP))
      // 用"受 maxWidth 约束后"的宽度算半宽：一次量测就够，不需要等重排再量一次。
      const half = Math.min(ref.current?.offsetWidth ?? maxWidth, maxWidth) / 2
      const lo = half + TOAST_GAP
      const hi = Math.max(lo, limit - half)
      setGeom({ left: Math.min(Math.max(vw / 2, lo), hi), maxWidth })
    }
    place()
    window.addEventListener('resize', place)
    const target = document.querySelector('.right')
    const ro = typeof ResizeObserver === 'function' ? new ResizeObserver(place) : null
    if (ro && target) ro.observe(target)
    return () => {
      window.removeEventListener('resize', place)
      ro?.disconnect()
    }
  }, [toast, visible])

  const dismiss = () => {
    setLeaving(true)
    window.setTimeout(() => setVisible(false), 200)
  }

  if (!toast || !visible) return null
  return createPortal(
    <div
      ref={ref}
      className={`toast-view ${leaving ? 'leaving' : ''} ${toast.kind === 'error' ? 'error' : ''}`}
      role="status"
      onClick={dismiss}
      style={geom ? { left: `${geom.left}px`, maxWidth: `${geom.maxWidth}px` } : undefined}
    >
      <span className={`toast-dot ${toast.kind === 'error' ? 'error' : ''}`} />
      <span className="toast-msg">{toast.msg}</span>
    </div>,
    document.body,
  )
}
