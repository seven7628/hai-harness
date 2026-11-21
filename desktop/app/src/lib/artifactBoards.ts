// 设计画板的切换（D3-A Slice 6a）：判定与浮层定位的**纯函数**。
//
// 为什么单独提一份而不是写在组件里：画板切换的失败模式全是"看起来没坏"——
//   · 请求没带 entry → 预览回到默认板，用户以为"切了但没生效"（数据还在，只是看错板）；
//   · 只有一块板也渲染成切换器 → 工具条多一个点开只有一项的菜单；
//   · 浮层算错位置 → 右侧栏贴右边缘时菜单跑到窗口外（原生视图之上只剩空白）。
// 三条都能在 Node 里钉住，不需要浏览器（见 scripts/test-artifact-tab.mjs）。
//
// 坐标口径：`ArtifactBoard.entry` 与 `artifactPreview({entry})` 都是**工作区相对**路径
// （如 `artifacts/studio/boards/pricing.html`），这里只做字符串比较与归一化，不解析磁盘。
import type { ArtifactBoard } from '../transport/types'

/** 入口路径归一化：反斜杠→斜杠、去 `./`、合并重复斜杠、去尾斜杠。 */
export function normalizeEntry(path: string): string {
  let p = String(path ?? '').trim().replace(/\\/g, '/')
  while (p.startsWith('./')) p = p.slice(2)
  p = p.replace(/\/{2,}/g, '/')
  if (p.length > 1 && p.endsWith('/')) p = p.replace(/\/+$/, '')
  return p
}

/** 两个入口是否指向同一个文件（`artifacts/x/boards/a.html` vs `./artifacts/x/boards/a.html`）。 */
export function sameEntry(a: string, b: string): boolean {
  const x = normalizeEntry(a)
  return !!x && x === normalizeEntry(b)
}

/** 画板显示名：design.json 给了标题就用标题，否则用 id（板在 = 能显示，标题是标注）。 */
export function boardLabel(board: ArtifactBoard | undefined): string {
  if (!board) return ''
  return String(board.title ?? '').trim() || String(board.id ?? '')
}

/** 入口路径的兜底显示名（画板列表里找不到这块板时用）：文件名去扩展名。 */
export function entryLabel(entry: string): string {
  const p = normalizeEntry(entry)
  if (!p) return ''
  const file = p.slice(p.lastIndexOf('/') + 1)
  const dot = file.lastIndexOf('.')
  return dot > 0 ? file.slice(0, dot) : file
}

/** 画板列表里找入口对应的那一块（找不到 → undefined）。 */
export function boardOfEntry(boards: ArtifactBoard[] | undefined, entry: string): ArtifactBoard | undefined {
  if (!entry || !boards?.length) return undefined
  return boards.find((b) => sameEntry(b.entry, entry))
}

export interface BoardSelection {
  /** 当前真正打开的那块板（entry 命中优先，其次 bridge 给的 boardId）。 */
  active?: ArtifactBoard
  /**
   * 记着的入口不在这份画板列表里 = 那块板被删/改名/移走了。
   *
   * 只在"有入口 + 有画板列表"时成立：老 bridge 不回 boards（undefined/空）时
   * 说"板没了"是瞎猜 —— 那种情况下预览自己会以 404 暴露。
   */
  missing: boolean
}

/**
 * 当前画板选择。
 *
 * 判定顺序是刻意的：**entry 优先于 boardId**。同一个 srcPath 上，用户刚点的 entry
 * 是意图，bridge 回的 board 是上一次打开的结果；两者不一致时（切换在途）显示意图，
 * 避免菜单里的勾先跳回去再跳过来。
 */
export function boardSelectionOf(
  boards: ArtifactBoard[] | undefined,
  entry: string,
  boardId?: string,
): BoardSelection {
  const list = boards ?? []
  const byEntry = boardOfEntry(list, entry)
  const byId = boardId ? list.find((b) => b.id === boardId) : undefined
  const active = byEntry ?? byId
  const missing = !!normalizeEntry(entry) && list.length > 0 && !byEntry
  return { active, missing }
}

/** 工具条上的形态：0 块板什么都不画，1 块板只放静态 chip，2 块以上才给切换器。 */
export type BoardSwitcherMode = 'none' | 'chip' | 'menu'

export function boardSwitcherMode(boards: ArtifactBoard[] | undefined): BoardSwitcherMode {
  const n = boards?.length ?? 0
  if (n <= 0) return 'none'
  return n === 1 ? 'chip' : 'menu'
}

export interface PopoverPlacement {
  /** 浮层在锚点下方还是上方（空间不够时翻上去）。 */
  placement: 'down' | 'up'
  left: number
  top: number
  /** 可用高度（超出即在浮层内部滚动，绝不溢出视口）。 */
  maxHeight: number
}

export interface RectLike {
  left: number
  top: number
  right: number
  bottom: number
}

/**
 * 浮层定位（fixed 坐标系 = 视口）。
 *
 * 规则（每条都对应一种真实窗口形态）：
 *   · 优先向下（工具条在顶部，菜单自然往下长）；
 *   · 下方放不下且上方更宽裕 → 翻到上方（面板被压矮 / 窗口很小时）；
 *   · 左右贴边 → 夹回视口内（右侧栏默认贴右边缘，锚点对齐会让菜单出界）；
 *   · 高度按可用空间钳制（宁可菜单内部滚动，也不要一半在窗口外）。
 */
export function placeBoardPopover(
  anchor: RectLike,
  size: { width: number; height: number },
  viewport: { width: number; height: number },
  gap = 6,
  margin = 8,
): PopoverPlacement {
  const availDown = Math.max(0, viewport.height - margin - (anchor.bottom + gap))
  const availUp = Math.max(0, anchor.top - gap - margin)
  const fitsDown = size.height <= availDown
  const fitsUp = size.height <= availUp
  const down = fitsDown || (!fitsUp && availDown >= availUp)
  const avail = down ? availDown : availUp
  const height = Math.min(size.height, avail)
  const top = down ? anchor.bottom + gap : Math.max(margin, anchor.top - gap - height)
  const width = Math.min(size.width, Math.max(0, viewport.width - margin * 2))
  const maxLeft = Math.max(margin, viewport.width - margin - width)
  const left = Math.min(Math.max(anchor.left, margin), maxLeft)
  return { placement: down ? 'down' : 'up', left, top, maxHeight: height }
}
