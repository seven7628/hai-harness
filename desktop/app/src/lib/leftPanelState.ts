// leftPanelState —— 左栏折叠状态的持久化（纯函数 + localStorage，可脱离 React 单测）。
//
// 为什么需要它：`open`（工作区展开）与 `more`（展开更多）一直是组件 state ——
// 刷新/重启就丢，而且「折叠再展开」会把「展开更多」重置回 5 条（代码里明确写过这个
// 重置）。用户报障原话是"每次都要重新点开、刚展开的又收起来了"。
//
// 三条口径（与 AGENTS.md §4 的第 4 条一致）：
//   ① 折叠状态 **持久化**（按工作区路径 / 分组 id 分别记）；
//   ② 「展开更多」与折叠 **正交** —— 存两份表，互不覆盖；
//   ③ 读坏了一律 **回退空表**（localStorage 可能是用户的旧版本、手改、或隐私模式写不进）。
//
// 键带版本号（v1）：将来状态形状变了，老键失效而不是被误读成新语义。

export interface LeftPanelState {
  /** 工作区路径 → 是否展开（缺省 = 活跃工作区展开，见 LeftPanel 的 isOpen） */
  open: Record<string, boolean>
  /** 工作区路径 → 是否「展开更多」（与 open 正交） */
  more: Record<string, boolean>
  /** 分组 id（plugins / artifacts …）→ 是否展开 */
  groups: Record<string, boolean>
}

export const LEFT_PANEL_STATE_KEY = 'hai.left.panel.v1'

const EMPTY: LeftPanelState = { open: {}, more: {}, groups: {} }

/** 只保留 boolean 值：旧版本/手改留下的数字、null、对象一律丢掉（避免 `open[x] ?? ...` 被真值污染）。 */
function boolMap(v: unknown): Record<string, boolean> {
  const out: Record<string, boolean> = {}
  if (!v || typeof v !== 'object' || Array.isArray(v)) return out
  for (const [k, val] of Object.entries(v as Record<string, unknown>)) {
    if (k && typeof val === 'boolean') out[k] = val
  }
  return out
}

/** 读左栏状态；任何异常（无 localStorage / JSON 坏 / 形状不对）都回退空表。 */
export function loadLeftPanelState(): LeftPanelState {
  try {
    const raw = globalThis.localStorage?.getItem(LEFT_PANEL_STATE_KEY) ?? ''
    if (!raw) return { ...EMPTY }
    const parsed: unknown = JSON.parse(raw)
    if (!parsed || typeof parsed !== 'object') return { ...EMPTY }
    const o = parsed as Record<string, unknown>
    return { open: boolMap(o.open), more: boolMap(o.more), groups: boolMap(o.groups) }
  } catch {
    return { ...EMPTY }
  }
}

/** 读某个分组的展开态（没记过 → 用调用方给的缺省值）。 */
export function groupOpen(id: string, fallback = false): boolean {
  return loadLeftPanelState().groups[id] ?? fallback
}

/** 写某个分组的展开态（其余分组的记录保持不动）。 */
export function setGroupOpen(id: string, open: boolean): void {
  const st = loadLeftPanelState()
  st.groups = { ...st.groups, [id]: open }
  saveLeftPanelState({ groups: st.groups })
}

/** 合并写入（只覆盖传入的三张表，其余保持）。写失败静默：折叠状态是体验增强，不是数据。 */
export function saveLeftPanelState(patch: Partial<LeftPanelState>): void {
  try {
    const cur = loadLeftPanelState()
    const next: LeftPanelState = {
      open: patch.open ?? cur.open,
      more: patch.more ?? cur.more,
      groups: patch.groups ?? cur.groups,
    }
    globalThis.localStorage?.setItem(LEFT_PANEL_STATE_KEY, JSON.stringify(next))
  } catch {
    /* 私密模式/配额满：静默（下次照样回退空表，不会让左栏点不动） */
  }
}

/**
 * 会话列表的一次投影：普通会话 vs 产物（画布）会话。
 *
 * 为什么在左栏做这个切分：产物会话属于**文档**（一个产物 = 一个会话），它们的入口是
 * 画布本身，不该和项目里的对话抢同一份「最近 5 条」。分组后两者互不挤占。
 */
export interface SessionRowLike {
  id: string
  title?: string
  updatedAt?: number
  pinned?: boolean
  canvasArtifact?: string
}

export interface GroupedSessions<T extends SessionRowLike> {
  plain: T[]
  canvas: T[]
}

export function groupSessionsByKind<T extends SessionRowLike>(list: readonly T[]): GroupedSessions<T> {
  const plain: T[] = []
  const canvas: T[] = []
  for (const s of list ?? []) (s.canvasArtifact ? canvas : plain).push(s)
  return { plain, canvas }
}

/** 最近活跃优先（缺失 updatedAt 的排后面；同刻按 id 倒序，与 store 的排序口径一致）。 */
export function byRecentDesc<T extends SessionRowLike>(list: readonly T[]): T[] {
  return [...(list ?? [])].sort((a, b) => {
    const ta = a.updatedAt ?? 0
    const tb = b.updatedAt ?? 0
    if (ta !== tb) return tb - ta
    return a.id === b.id ? 0 : a.id < b.id ? 1 : -1
  })
}

/**
 * 上区抽屉的手风琴切换（纯函数）：同一时间**只允许一个**分组的 body 展开。
 *
 * 为什么必须手风琴：插件与产物会话各自可以塞几十行会话，两个抽屉同时展开就会一起
 * 抢高度，工作区树被压到只剩一个会话行（用户报障"工作区被顶没了"）。改成手风琴后，
 * 最坏情况 = 一个抽屉的内容区高度（有上限），工作区的下限就永远成立。
 *
 * 语义：点已展开的分组 = 收起它（全部关闭）；点未展开的 = 开它、关掉其它。
 */
export function toggleGroupAccordion(groups: Record<string, boolean>, id: string): Record<string, boolean> {
  if (groups[id] === true) {
    const next: Record<string, boolean> = {}
    for (const [k, v] of Object.entries(groups)) next[k] = v === true ? false : v
    next[id] = false
    return next
  }
  const next: Record<string, boolean> = {}
  // 其它分组一律置 false（显式写 false 而不是删键：与"没记过"的缺省值区分开）
  for (const k of Object.keys(groups)) next[k] = false
  next[id] = true
  return next
}

/**
 * 把持久化的分组表收敛成"最多一个展开"（手风琴不变量）。
 *
 * 为什么需要：手风琴只在**点击时**生效，而持久化的表可能是旧版本/手改留下的
 * `{plugins:true, artifactSessions:true}` —— 下次启动就会两个抽屉同时展开，
 * 又回到"工作区被顶没"的老问题。加载时收敛一次，不变量就与历史数据无关。
 */
export function singleOpenGroup(groups: Record<string, boolean>): Record<string, boolean> {
  const openIds = Object.keys(groups ?? {}).filter((k) => groups[k] === true)
  const keep = openIds.slice(0, 1)
  const out: Record<string, boolean> = {}
  for (const k of Object.keys(groups ?? {})) out[k] = keep.includes(k)
  return out
}
