// 统一编辑适配器（Design Workbench Phase 3，计划 §5.3 / 规格 §6.1）。
//
// **唯一**的写入口：UI 手势与 Ask Agent 都调 `applyEditOps`，谁都不许直接改 store 的
// board、更不许直接改 DOM 或写文件（规格 §12 不变量 4 / 8）。三个分支：
//
//   BoardOp / BoardElementOp → BoardStore.applyOps（纯函数 applyBoardOps + 历史 + 落盘）
//   DesignOp                 → artifact_cmd_design_apply（HTML/SVG 元素级），成功后把
//                              ArtifactNode 钉到新版本
//
// 失败语义（"不静默"是这一层的核心，不是附属）：
//   · 缺 nodeId / artifactId / baseVersion → 明确报错，不猜一个版本去改；
//   · Board 与 boardId 不一致、Board 还没加载完 → 拒绝，不把 op 写到别的板上；
//   · design 的前置（预览标签停在该版本）不满足 → 拒绝，并说清差在哪；
//   · **混合批次部分成功时**：applied 记的是真的生效了的那一截，error 说明后半截为什么
//     没成。绝不返回 applied=0（调用方会以为什么都没发生，界面上却已经变了）。

import { useAppStore } from '../store/useAppStore'
import { useBoardStore } from '../store/useBoardStore'
import { artifactSrcPath } from './artifactTab'
import { isArtifactNode, isFollowLatest, latestVersionOf, resolvedArtifactVersion } from './board'
import { describeSkipped } from './boardOps'
import { splitEditOps, type ApplyEditResult, type EditOp } from './editOps'
import type { ArtifactDesignOp } from '../transport/types'

export interface EditContext {
  /** Board artifact id（不是 BoardNode id）：跨板不共享，用来确认 op 落到哪块板上。 */
  boardId: string
  /** design 分支必填：改哪个 ArtifactNode（它的引用决定 artifactId / version）。 */
  nodeId?: string
  artifactId?: string
  /** design 的 CAS 基准版本：必须 > 0，且要等于预览标签当前显示的版本。 */
  baseVersion?: number
}

function fail(applied: number, error: string, code: string, skipped?: ApplyEditResult['skipped']): ApplyEditResult {
  return { ok: false, applied, error, code, ...(skipped ? { skipped } : {}) }
}

/**
 * 应用一批编辑操作。
 *
 * 顺序是刻意的：**Board 先、design 后**。Board 部分全部被跳过时直接失败，不发设计改稿
 * —— 用户/Agent 说"把卡挪到这儿、再把标题改了"，卡都没挪成却改了稿，是两个半截状态。
 */
export async function applyEditOps(ops: EditOp[], ctx: EditContext): Promise<ApplyEditResult> {
  if (!Array.isArray(ops) || !ops.length) return fail(0, '没有可应用的编辑操作', 'EMPTY')

  const bs = useBoardStore.getState()
  if (!bs.source) return fail(0, '还没有打开任何 Board', 'NO_BOARD')
  if (bs.source.artifactId !== ctx.boardId) {
    // 板已经被换掉了（用户切到别的板 / 标签被关）：op 里只有节点 id，落到新板上就是改错人。
    return fail(0, `当前打开的 Board 是 ${bs.source.artifactId}，不是 ${ctx.boardId}`, 'BOARD_MISMATCH')
  }
  if (!bs.ready) return fail(0, 'Board 还没加载完成，稍后再试', 'NOT_READY')

  const { board: boardOps, design: designOps } = splitEditOps(ops)
  let applied = 0
  let skipped: ApplyEditResult['skipped']

  if (boardOps.length) {
    const r = bs.applyOps(boardOps)
    applied = r.applied
    skipped = r.skipped.length ? r.skipped : undefined
    if (!r.applied) {
      const why = describeSkipped(r.skipped)
      return fail(0, `没有可应用的 Board 操作${why ? `（${why}）` : ''}`, 'NO_BOARD_OP', skipped)
    }
  }

  // 只有 Board 那一段：成功（skipped 照实带回，调用方可提示"其中 N 条没生效"）。
  if (!designOps.length) return { ok: true, applied, ...(skipped ? { skipped } : {}) }

  const { nodeId, artifactId } = ctx
  if (!nodeId || !artifactId) {
    return fail(applied, 'DesignOp 缺少 nodeId/artifactId/baseVersion', 'MISSING_CTX', skipped)
  }

  // 节点必须存在、是 ArtifactNode、且引用的正是这次要改的产物：三者任一不成立，
  // "改稿 → 把新版本写回节点"就会写到另一张卡上（看起来成功，实际改错了地方）。
  const node = useBoardStore.getState().board.nodes.find((n) => n.id === nodeId)
  if (!node || !isArtifactNode(node)) return fail(applied, `DesignOp 的节点 ${nodeId} 不是 ArtifactNode`, 'NODE_MISSING', skipped)
  if (node.artifact.artifactId !== artifactId) {
    return fail(applied, `节点 ${nodeId} 引用的是 ${node.artifact.artifactId}，不是 ${artifactId}`, 'NODE_MISMATCH', skipped)
  }

  // 基准版本：pin 的节点只认调用方给的（缺了就是 MISSING_CTX，既有契约不变）；
  // **follow latest 的节点**引用里没有具体版本（0），这里解析成当前 latest ——
  // 调用方拿节点引用去填 baseVersion 时只会得到 0，那不是"缺参数"，是"跟随最新"。
  // 解析不出来（列表没拉/产物已删）仍然 MISSING_CTX：没有基准就不许改稿。
  const baseVersion = ctx.baseVersion && ctx.baseVersion > 0
    ? ctx.baseVersion
    : isFollowLatest(node.artifact)
      ? resolvedArtifactVersion(node.artifact, latestVersionOf(useAppStore.getState().artifacts.items, artifactId))
      : 0
  if (!(baseVersion > 0)) {
    return fail(applied, 'DesignOp 缺少 nodeId/artifactId/baseVersion', 'MISSING_CTX', skipped)
  }

  const srcPath = artifactSrcPath(artifactId, baseVersion)
  if (!srcPath) return fail(applied, 'DesignOp 的 artifactId 为空，算不出预览 srcPath', 'BAD_SRCPATH', skipped)

  // 设计改稿的基准版本来自**标签当前显示的版本**（store 的 designBaseVersion），不是我们
  // 传进去的 baseVersion。两者不一致时继续发下去，服务端会拿错的基准做 CAS —— 结果是
  // "改到了别的版本"或一条看不懂的 VERSION_CONFLICT。这里先对齐，把话说清楚。
  const meta = useAppStore.getState().artifactViewMeta[srcPath]
  if (!meta || !(meta.version > 0)) {
    return fail(
      applied,
      `DesignOp 需要先在该版本打开预览（${srcPath}）；没有打开的预览就没有基准版本`,
      'PREVIEW_NOT_OPEN',
      skipped,
    )
  }
  if (meta.version !== baseVersion) {
    return fail(
      applied,
      `预览标签停在 v${meta.version}，与 DesignOp 的 baseVersion v${baseVersion} 不一致`,
      'VERSION_MISMATCH',
      skipped,
    )
  }

  const elementOps = designOps.flatMap((o) => o.ops)
  if (!elementOps.length) return fail(applied, 'DesignOp 的 ops 为空', 'EMPTY_DESIGN_OPS', skipped)
  if (elementOps.some((o) => !o || typeof o !== 'object')) {
    return fail(applied, 'DesignOp 的 ops 必须是对象数组', 'BAD_DESIGN_OP', skipped)
  }

  // `unknown[]` → `ArtifactDesignOp[]`：合法形状由服务端裁决（它是唯一的校验者），
  // 这里只做粗筛。用 unknown 中转是刻意的 —— 直接 as 会让类型层假装"已经校验过了"。
  const r = await useAppStore.getState().applyArtifactDesignOps(srcPath, elementOps as unknown as ArtifactDesignOp[])
  if (!r.ok) return fail(applied, r.error ?? '设计改稿失败', r.code ?? 'DESIGN_FAILED', skipped)

  // 改稿成功 = 发布了一个新版本（changed:false 时 version === baseVersion，下面这步是空操作）。
  const version = Number(r.version ?? 0) || baseVersion
  useBoardStore.getState().updateArtifactNodeVersion(nodeId, version)
  return { ok: true, applied: applied + elementOps.length, version, ...(skipped ? { skipped } : {}) }
}
