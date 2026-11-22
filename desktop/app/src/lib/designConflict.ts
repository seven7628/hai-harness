// designConflict.ts —— 改稿冲突（VERSION_CONFLICT）的**纯模型**（P1-9）。
//
// 为什么单独一个模块：冲突面板是**临时面板**（不常驻 dock），它要展示的一切都能由
// 三个输入算出来 —— 本地 ops、服务端回的最新值详情、用户勾了哪几行。把这三件事放进
// 组件会和 React 状态缠在一起（组件单测不了），放进 store 又会被 transport 绑住
// （store 的单测要 mock 整个 IPC）。所以这里是纯函数三件套：
//
//   ① 行构造（conflictRowsOf）：一条 op = 一行，local/latest 并排，默认**全勾**；
//   ② 勾选（setAllConflictRows / toggleConflictRow）：全选、全不选、单行；
//   ③ rebase（conflictBaseVersionOf / conflictOpsOf）：选中的 ops + 以 latest 为 base。
//
// 三条纪律（改之前先读）：
//  1. **不丢用户的输入**。冲突行的 `op` 是本地原文，取消勾选只是不提交，不删行 ——
//     用户再勾回来必须还是原来那条（否则"部分应用"会退化成"只剩勾过的"）。
//  2. **默认全勾**。用户的改动是他自己刚打的字，冲突不是他的错；默认丢弃等于替他做
//     决定。反过来"最新版"的值必须能看见，让他自己判断要不要覆盖。
//  3. **latest 读不到 ≠ 元素没了**。前者是"服务端没给详情/读不到这一版"，后者是
//     "最新版里定位不到这个元素"（latest_found=false）。两种情况的文案完全不同：
//     说错一次，用户就会去改一个已经不存在的元素。

import type { ArtifactDesignOp } from '../transport/types'

/**
 * 一条 op 的"最新值"详情（bridge `artifact_cmd_design_apply` 的 `conflict.rows[i]`）。
 *
 * 为什么线上形状写在这里而不是 transport/types.ts：这是**追加**字段（老 bridge 不回），
 * 只有冲突面板用得到。store 侧用 `ArtifactDesignApplyReply & { conflict?: ... }` 收窄，
 * 不动那份共享契约，改动面最小。
 */
export interface ArtifactDesignConflictDetail {
  /** op 在请求里的下标；缺省时按数组顺序对齐。 */
  index?: number
  op?: string
  selector?: string
  tag?: string
  prop?: string
  /** setStyle 的最新值（最新版里这条 inline 声明的现值）。 */
  latest_value?: string
  /** setText 的最新值。 */
  latest_text?: string
  /** 最新版里还能定位到这个元素（false = 元素被删/结构改了/读不到）。 */
  latest_found?: boolean
  /** 最新版里本来就没有这条 inline 声明（不是"空值"）。 */
  latest_absent?: boolean
  /** 定位失败的原因（读不到这一版的文件 / 元素不在这一版里）。 */
  latest_error?: string
}

/** 带冲突详情的 design_apply 回执（老 bridge 没有 `conflict` 字段）。 */
export type DesignApplyReplyWithConflict = {
  conflict?: { latest_version?: number; rows?: ArtifactDesignConflictDetail[] }
}

/** 冲突面板的一行（= 一条本地 op）。 */
export interface ArtifactDesignConflictRow {
  /** 稳定行键：`index:op:prop`。重试后仍用它保住勾选状态。 */
  key: string
  index: number
  /** 本地 op 原文（不裁剪、不改写：提交时要原样发回去）。 */
  op: ArtifactDesignOp
  selector: string
  tag: string
  kind: 'text' | 'style'
  /** style 行的属性名；text 行为空串。 */
  prop: string
  /** 本地值（setText = text；setStyle = value）。 */
  local: string
  /** 最新值。latestFound=false 时无意义。 */
  latest: string
  /** 最新版里能不能定位到这个元素。 */
  latestFound: boolean
  /** 最新版里没有这条 inline 声明（本地是"新增一条"，不是"改一条"）。 */
  latestAbsent: boolean
  /** 最新值读不到的原因（服务端没给详情时为空）。 */
  latestError: string
  /** 是否勾选（默认 true = 默认应用本地改动）。 */
  checked: boolean
}

/** 冲突面板的完整状态（store 里按 srcPath 存一份；面板只读它）。 */
export interface ArtifactDesignConflict {
  srcPath: string
  artifactId: string
  /** 本地改动基于的那一版（用户眼前看到的版本）。 */
  baseVersion: number
  /** 服务端当前最新版（重试时作为新的 base_version）。 */
  latestVersion: number
  code: string
  /** 服务端原话（冲突原因）；面板原样展示，不自己编。 */
  reason: string
  rows: ArtifactDesignConflictRow[]
  /** 已经重试过一次（只给一次机会；再失败只能放弃本地）。 */
  rebaseTried: boolean
  /** 上一次重试失败的原因（面板保留 + 显示）。 */
  error: string
  at: number
}

/** 行键：下标 + op 类型 + 属性。下标保证同一批里唯一，后两项让日志/测试可读。 */
export function conflictRowKey(index: number, op: ArtifactDesignOp): string {
  return `${index}:${op.op}:${op.prop ?? ''}`
}

/**
 * 由本地 ops + 服务端详情构造冲突行。
 *
 * ops 是**权威**（行数 = 本地改动条数，绝不因为服务端少回几条就少显示几条 —— 少显示
 * 就是静默丢掉用户输入）；详情按下标对齐，缺一条就如实标"读不到"。
 */
export function conflictRowsOf(
  ops: readonly ArtifactDesignOp[],
  details?: readonly ArtifactDesignConflictDetail[] | null,
): ArtifactDesignConflictRow[] {
  const byIndex = new Map<number, ArtifactDesignConflictDetail>()
  ;(details ?? []).forEach((d, i) => {
    const at = Number.isInteger(d?.index) ? Number(d.index) : i
    byIndex.set(at, d)
  })
  return ops.map((op, i) => {
    const d = byIndex.get(i)
    const kind: 'text' | 'style' = op.op === 'setText' ? 'text' : 'style'
    const prop = kind === 'style' ? String(op.prop ?? '') : ''
    const latest = kind === 'text' ? String(d?.latest_text ?? '') : String(d?.latest_value ?? '')
    return {
      key: conflictRowKey(i, op),
      index: i,
      op,
      selector: String(op.selector ?? ''),
      tag: String(op.tag ?? ''),
      kind,
      prop,
      local: kind === 'text' ? String(op.text ?? '') : String(op.value ?? ''),
      latest,
      // 没有详情 ≠ 元素没了：只有服务端明确说找到了才算找到。
      latestFound: d?.latest_found === true,
      latestAbsent: d?.latest_absent === true,
      latestError: String(d?.latest_error ?? ''),
      checked: true,
    }
  })
}

/** 全选 / 全不选。 */
export function setAllConflictRows(rows: readonly ArtifactDesignConflictRow[], checked: boolean): ArtifactDesignConflictRow[] {
  return rows.map((r) => (r.checked === checked ? r : { ...r, checked }))
}

/** 单行勾选（checked 缺省 = 取反）。 */
export function toggleConflictRow(
  rows: readonly ArtifactDesignConflictRow[],
  key: string,
  checked?: boolean,
): ArtifactDesignConflictRow[] {
  return rows.map((r) => (r.key === key ? { ...r, checked: checked ?? !r.checked } : r))
}

/** 勾选统计（`已选 2/3`）。 */
export function conflictSelectionOf(rows: readonly ArtifactDesignConflictRow[]): { selected: number; total: number } {
  return { selected: rows.filter((r) => r.checked).length, total: rows.length }
}

/** 选中的 ops（按原顺序；空数组 = 什么都不提交）。 */
export function conflictOpsOf(rows: readonly ArtifactDesignConflictRow[]): ArtifactDesignOp[] {
  return rows.filter((r) => r.checked).map((r) => r.op)
}

/**
 * 重试用的 base_version。
 *
 * 必须是**最新版**（服务端的 current_version），不是本地 base：用本地 base 重发等于
 * 把同一个冲突再撞一次（bridge 的判据就是 base != Latest → VERSION_CONFLICT）。
 * latestVersion 拿不到（0）时退回 base —— 让请求照发、由服务端回错误，比前端编一个
 * 版本号去撞别的版本安全。
 */
export function conflictBaseVersionOf(c: { baseVersion: number; latestVersion: number }): number {
  const latest = Number(c.latestVersion) || 0
  return latest > 0 ? latest : Number(c.baseVersion) || 0
}

/**
 * 第二次冲突时保住用户的勾选。
 *
 * 重试失败会带着新的详情回来（最新值可能又变了）：行要重建（值要新），但**勾选状态
 * 必须沿用** —— 用户刚点掉两行，失败一次就把它们勾回来，等于让"部分应用"变得不可用。
 * 按行键对齐，新出现的行默认勾上。
 */
export function carryConflictChecks(
  prev: readonly ArtifactDesignConflictRow[] | undefined,
  next: readonly ArtifactDesignConflictRow[],
): ArtifactDesignConflictRow[] {
  if (!prev?.length) return [...next]
  const was = new Map(prev.map((r) => [r.key, r.checked]))
  return next.map((r) => (was.has(r.key) ? { ...r, checked: was.get(r.key) === true } : r))
}
