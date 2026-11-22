// 上下文菜单的落点（P2-4）：纯函数，Node 里可直接钉住边界。
//
// 为什么不能直接用指针坐标：`.board-ctx` 是 `.wb-canvas` 的子元素，而画布是
// `overflow: hidden`。在右/下边缘右键（或长按）时，菜单有一半落在画布外被裁掉 ——
// 剩下的半边里往往正好没有「删除」，用户看到菜单弹出来却点不中。
//
// 夹取的尺寸是**估算值**（菜单宽度由内容决定，量不到时只能按 min-width 估）：
// 估大一点是安全的（菜单只是离边缘远几像素），估小了才会被裁。
export interface BoardMenuRect {
  left: number
  top: number
  width: number
  height: number
}

export interface BoardMenuSize {
  width: number
  height: number
}

/** `.board-ctx` 的 min-width 132 + 内边距/边框（估大一点，宁可离边远些）。 */
export const CTX_MENU_W = 140
/** 4 个菜单项：粗指针下 4×32 + 内边距/边框。 */
export const CTX_MENU_H = 140
/** 与画布边缘的留白：贴边会让焦点环和圆角被裁掉。 */
export const CTX_MENU_MARGIN = 6

function clamp(v: number, lo: number, hi: number): number {
  return Math.min(Math.max(v, lo), hi)
}

/**
 * 指针的 client 坐标 → 菜单在**画布内**的左上角（画布相对屏幕 px）。
 *
 * 画布还没量到尺寸（rect 缺失/为 0）时退回旧的「client 减原点」行为：这时没有可夹的
 * 边界，硬夹到 0,0 反而会把菜单塞到左上角。
 */
export function ctxMenuPoint(
  rect: BoardMenuRect | null | undefined,
  client: { x: number; y: number },
  size: BoardMenuSize = { width: CTX_MENU_W, height: CTX_MENU_H },
): { x: number; y: number } {
  const x = client.x - (rect?.left ?? 0)
  const y = client.y - (rect?.top ?? 0)
  if (!rect || !(rect.width > 0) || !(rect.height > 0)) return { x, y }
  // 画布比菜单还窄/矮时 max 会小于 margin：取 margin（菜单溢出不可避免，至少左上角可见）。
  return {
    x: clamp(x, CTX_MENU_MARGIN, Math.max(CTX_MENU_MARGIN, rect.width - size.width - CTX_MENU_MARGIN)),
    y: clamp(y, CTX_MENU_MARGIN, Math.max(CTX_MENU_MARGIN, rect.height - size.height - CTX_MENU_MARGIN)),
  }
}
