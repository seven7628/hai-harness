// 菜单键盘模式（P2-12 K5）：↑↓ 循环 / Home / End / Esc 关闭并把焦点还给触发按钮。
//
// Board 里有四处 `role="menu"`（缩放菜单、版本菜单、选择画板、导出），四处都要同一套
// 键盘语义。写四遍的结果必然是"其中一处忘了还焦" —— 键盘用户按 Esc 之后焦点掉到 body，
// 再按 Tab 就从头开始走整页。所以抽成 hook：菜单容器挂 `onKeyDown={onKeyDown}`，
// 打开时自动聚焦第一项，Esc 走 `onClose()` 由调用方关菜单，hook 负责还焦。
//
// 不接管 Tab：菜单项都是真 <button>，Tab 天然可用（比 role=menu 的 roving tabindex 更
// 宽容 —— 这一步先保证"到得了、走得掉"，roving 留给后续）。
import { useCallback, useEffect, type RefObject } from 'react'

const ITEM_SELECTOR = '[role="menuitem"],[role="menuitemradio"]'

/** 菜单里当前可聚焦的项（跳过硬禁用项；DOM 顺序 = 视觉顺序）。 */
export function menuItemsOf(menu: HTMLElement | null): HTMLElement[] {
  if (!menu) return []
  return Array.from(menu.querySelectorAll<HTMLElement>(ITEM_SELECTOR)).filter(
    (el) => !el.hasAttribute('disabled') && el.getAttribute('aria-disabled') !== 'true',
  )
}

export interface MenuKeysOptions {
  /** 菜单是否打开（关闭时 hook 什么都不做）。 */
  open: boolean
  menuRef: RefObject<HTMLElement | null>
  /** 关菜单（Esc / 外部点）—— hook 只负责还焦，关不关由调用方决定。 */
  onClose: () => void
  /** 触发按钮：还焦目标。缺省时按菜单的 parentElement 找第一个 button。 */
  triggerRef?: RefObject<HTMLElement | null>
  /** 打开时是否自动把焦点放到第一项（默认 true；弹窗型浮层自己管焦点时传 false）。 */
  autoFocus?: boolean
}

export interface MenuKeys {
  onKeyDown: (e: React.KeyboardEvent<HTMLElement>) => void
  /** 关菜单并把焦点还给触发按钮（点菜单项关菜单时也调它）。 */
  closeAndRestore: () => void
}

export function useMenuKeys({ open, menuRef, onClose, triggerRef, autoFocus = true }: MenuKeysOptions): MenuKeys {
  const focusTrigger = useCallback((): void => {
    const trigger = triggerRef?.current ?? menuRef.current?.parentElement?.querySelector('button') ?? null
    trigger?.focus()
  }, [menuRef, triggerRef])

  const closeAndRestore = useCallback((): void => {
    onClose()
    focusTrigger()
  }, [onClose, focusTrigger])

  // 打开：焦点进菜单。不这样做的话键盘用户点开菜单后按 ↑↓ 什么都不会发生（焦点还在
  // 触发按钮上，菜单容器的 onKeyDown 收不到）。
  useEffect(() => {
    if (!open || !autoFocus) return
    const items = menuItemsOf(menuRef.current)
    ;(items[0] ?? menuRef.current)?.focus()
  }, [open, autoFocus, menuRef])

  const onKeyDown = useCallback((e: React.KeyboardEvent<HTMLElement>): void => {
    const items = menuItemsOf(menuRef.current)
    if (e.key === 'Escape') {
      e.preventDefault()
      e.stopPropagation()
      closeAndRestore()
      return
    }
    if (!items.length) return
    const active = document.activeElement as HTMLElement | null
    const at = active ? items.indexOf(active) : -1
    if (e.key === 'ArrowDown' || e.key === 'ArrowUp') {
      e.preventDefault()
      e.stopPropagation()
      const dir = e.key === 'ArrowDown' ? 1 : -1
      const next = at < 0
        ? (dir > 0 ? 0 : items.length - 1)
        : (at + dir + items.length) % items.length
      items[next].focus()
      return
    }
    if (e.key === 'Home' || e.key === 'End') {
      e.preventDefault()
      e.stopPropagation()
      ;(e.key === 'Home' ? items[0] : items[items.length - 1]).focus()
    }
  }, [menuRef, closeAndRestore])

  return { onKeyDown, closeAndRestore }
}
