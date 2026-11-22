// 统一编辑模型的词汇表（Design Workbench Phase 3，计划 §5.2 / 规格 §6）。
//
// 三层各自的职责，别混：
//   · boardOps.ts  —— BoardOp / BoardElementOp 的**类型与纯函数实现**（可脱离浏览器验证）；
//   · editOps.ts   —— 把 Board 编辑与 design 改稿合成**一个** EditOp（本文件，纯类型 + 纯函数）；
//   · editAdapter.ts —— 唯一的分发器：Board 的走 store.applyOps，design 的走
//     artifact_cmd_design_apply，然后把新版本写回 ArtifactNode。
//
// 为什么 design 也塞进 EditOp：规格 §6 的硬约束是「一次用户动作 = 一次事务」「所有写路径
// 走同一个入口」。一次动作里可能既有 Board 变更又有设计改稿（"把这张卡的标题改成 X，
// 顺便把 h1 换成 X"），两个入口意味着两次历史、两种失败语义 —— 调用方要自己拼事务。

import type { BoardDoc } from './board'
import type { BoardElementOp, BoardOp, BoardOpSkipped } from './boardOps'

export type { BoardElementOp, BoardOp, BoardOpSkipped }

/**
 * 元素级改稿（HTML/SVG）：ops 原样透传给 `artifact_cmd_design_apply`（setText/setStyle…）。
 *
 * 这里用 `unknown[]` 而不是 `ArtifactDesignOp[]`：op 的合法形状由服务端说了算（它是唯一
 * 的校验者），前端只做"是不是对象"的粗筛。类型层钉死会让加一种新 op 变成两次改动，
 * 而且会让纯模型文件反向依赖 transport 类型。
 */
export interface DesignOp {
  op: 'design'
  ops: unknown[]
}

export type EditOp = BoardOp | BoardElementOp | DesignOp

/** `applyBoardOps` 的结果投影（计划 §5.2 的 EditResult；board 只有生效时才有意义）。 */
export interface EditResult {
  board?: BoardDoc
  applied: number
  error?: string
}

/**
 * `applyEditOps` 的结果。
 *
 * **applied 是"已经真的生效"的数量，不是"尝试过的数量"**：混合批次里 Board 部分成功、
 * design 部分失败时，applied 记的是 Board 那一截（调用方据此知道板已经变了、要刷新 UI），
 * error 说明后半截为什么没成 —— 不许把失败报成 0 让调用方以为什么都没发生。
 *
 * 计数口径：Board 段按 op 条数；design 段按**元素级 op 条数**（一次 setText 算一条），
 * 所以混合批次里 applied 可能大于 Board op 条数 —— 它数的是"改了几处"，与 toast 一致。
 */
export interface ApplyEditResult {
  ok: boolean
  applied: number
  error?: string
  /** 失败类别（BOARD_MISMATCH / MISSING_CTX / PREVIEW_NOT_OPEN / …），调用方据此选文案。 */
  code?: string
  /** Board 那一段没生效的 op（部分成功时也带上，便于提示"其中 2 条没生效"）。 */
  skipped?: BoardOpSkipped[]
  /** design 成功后 ArtifactNode 钉住的新版本。 */
  version?: number
}

export function isDesignOp(op: EditOp | undefined): op is DesignOp {
  return !!op && op.op === 'design'
}

/** 一次事务里两段 ops 的分流（顺序保留：Board 先应用，design 后应用）。 */
export function splitEditOps(ops: readonly EditOp[]): {
  board: (BoardOp | BoardElementOp)[]
  design: DesignOp[]
} {
  const board: (BoardOp | BoardElementOp)[] = []
  const design: DesignOp[] = []
  for (const op of ops) {
    if (isDesignOp(op)) design.push(op)
    else if (op) board.push(op)
  }
  return { board, design }
}
