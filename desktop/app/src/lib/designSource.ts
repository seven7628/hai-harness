// 画布内 Design Mode 的**设计源键**（P1-D1，计划 docs/CANVAS_LIVE_ARTIFACTS_PLAN_2026-11-23.md
// §3.1.5「多元素」/ §4.9「ArtifactDesignPanel 不改，只加 boardNodeId」、不变量 I2/I14）。
//
// 为什么需要一把新键：`artifactDesign` / `artifactSelectionInfo` / 改稿撤销栈全部按
// `srcPath`（`artifact:<id>[@vN]`）存，而那块键同时属于右栏的产物标签（FocusView）。
// 画布里的 hot live 是**同一个产物的另一块视图**：如果复用 `artifact:<id>@vN`，
// 两边会互相覆盖 enabled/选区/撤销栈（用户会在 FocusView 里看到画布上的选区）。
//
// 所以画布设计会话用一把**合成键**：`board:<boardId>:<nodeId>`。
//   · 它只属于「一块板的某一个节点」，与标签的 srcPath 永不相交；
//   · `ArtifactDesignPanel` 完全不用改 —— 它只认一个字符串 srcPath；
//   · 主进程用同一个格式把求值路由到 live 视图（`electron/live-layer.ts` 的
//     `liveDesignSrcPath` 是同一份合同的另一半，改这里必须同步改那里）。
//
// 为什么 id 里不许有冒号：这把键要能被**无歧义拆开**（板 id + 节点 id）。板 id 是
// `art_xxx`、节点 id 是 `n_xxx`，都不含冒号；一旦含冒号就拒绝生成（宁可报错，也不造
// 一把拆不开的键 —— 拆不开意味着求值路由会指到不存在的视图）。
const PREFIX = 'board:'

/** 画布设计源键的前缀（主进程白名单用同一份字符串）。 */
export const CANVAS_DESIGN_PREFIX = PREFIX

/** 板 id / 节点 id 的合法形状：非空、不含冒号（拆分无歧义）。 */
function keyPart(v: string | undefined): string {
  const s = String(v ?? '').trim()
  if (!s || s.includes(':')) return ''
  return s
}

/** 画布节点的设计源键；任一 id 不合法 → 空串（调用方按"进不了设计"处理）。 */
export function canvasDesignSrcPath(boardId: string, nodeId: string): string {
  const b = keyPart(boardId)
  const n = keyPart(nodeId)
  if (!b || !n) return ''
  return `${PREFIX}${b}:${n}`
}

/** 拆解画布设计源键；不是这个形状 → null（普通产物标签原样走 `artifactIdOfSrc`）。 */
export function parseCanvasDesignSrc(srcPath: string | undefined): { boardId: string; nodeId: string } | null {
  const s = String(srcPath ?? '')
  if (!s.startsWith(PREFIX)) return null
  const rest = s.slice(PREFIX.length)
  const parts = rest.split(':')
  if (parts.length !== 2) return null
  const [boardId, nodeId] = parts
  if (!boardId || !nodeId) return null
  return { boardId, nodeId }
}

/** 是不是画布设计源键（只判形状，不判它此刻是否活跃）。 */
export function isCanvasDesignSrc(srcPath: string | undefined): boolean {
  return parseCanvasDesignSrc(srcPath) !== null
}
