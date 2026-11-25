// Board 的「生成 N 个风格」意图（P2-C，契约 §1）。
//
// 纯函数模块：不 import React / DOM / store / bridge。槽位规划、下一个槽、落位节点构造、
// 生成模式的 prompt 都在这里，所以 scripts/test-board-generate.mjs 能脱离浏览器逐条打。
//
// 为什么是"意图 + 槽位"而不是"直接放 N 个空节点"：
//   · 占位格是**临时态**，不是文档内容。写进 board.json 就要考虑 schema、撤销、协作、
//     保存，而它最多活 90 秒；所以它只活在 store 里，由画布画成覆盖层。
//   · Agent 每发布一个**同 artifactId 的新版本**，才把下一个槽落成真节点 —— 落位是
//     文档动作（进历史、进保存），占位不是。两者的生命周期必须分开。
//
// 三条硬约束（都对应一条回归）：
//   ① 一次意图只占**一条**撤销历史：第一个落位用正常 commit，后续落位与最后建组都
//      沿用同一条入口（不新增 past），Cmd+Z 一次回到生成前；
//   ② 落位节点的 `artifact.version` **pin 到发布版本**（>0）。version=0 是 follow latest，
//      会让"这一版就是生成结果"在下一次发布时当场消失；
//   ③ 落位节点的 `artifact.label` 必须唯一（`风格 i`）：变体组的 style 坐标取 label，
//      复制源节点的 label 会 duplicate-style，整组建不起来。

import { buildBoardAskPrompt, type BoardAskPromptInput } from './boardAsk'
import {
  isArtifactNode,
  type ArtifactNode,
  type ArtifactViewport,
  type BoardArtifactRef,
  type BoardDoc,
  type BoardFrame,
} from './board'

/** 生成数量区间与默认值（契约 §1.2：2/3/4，默认 3）。 */
export const GEN_COUNT_MIN = 2
export const GEN_COUNT_MAX = 4
export const GEN_COUNT_DEFAULT = 3

/** 占位格与源节点、占位格之间的世界坐标间距（与建组的 row/gap 同一口径）。 */
export const GEN_SLOT_GAP = 24
/** 变体组的 layout.gap：与占位格的间距一致，落位后位置不会突然跳一格。 */
export const GEN_GROUP_GAP = 24

/**
 * 硬超时（与 Ask 的 90s 同一口径，契约 §1.2）。
 *
 * 为什么生成意图自己也要一条：Ask 的 busy 可能被提案回执、会话切换、用户关条子提前
 * 收掉，而占位格是**画布上的东西** —— 没人收就会一直挂着。两条互不依赖的兜底更稳。
 */
export const GEN_TIMEOUT_MS = 90_000

/** 风格文案模板：落位节点的 label 与变体组的 style 坐标共用它。 */
export const GEN_STYLE_TEMPLATE = '风格 {n}'

/** 风格名（1 起）：`风格 1` / `风格 2` … */
export function generationStyleLabel(index: number, template: string = GEN_STYLE_TEMPLATE): string {
  const n = Number.isFinite(index) ? Math.floor(index) + 1 : 1
  return template.replace('{n}', String(Math.max(1, n)))
}

/** 数量归一化：非法值回落默认，合法值夹到 [MIN, MAX] 的整数。 */
export function clampGenCount(n: unknown): number {
  const v = typeof n === 'number' && Number.isFinite(n) ? Math.floor(n) : GEN_COUNT_DEFAULT
  if (!(v > 0)) return GEN_COUNT_DEFAULT
  return Math.min(GEN_COUNT_MAX, Math.max(GEN_COUNT_MIN, v))
}

/** 一个占位格：世界坐标 + 序号（0 起）+ 文案。 */
export interface GenerationSlot {
  /** 0 起；节点 id 与风格名都按它编号。 */
  index: number
  frame: BoardFrame
  /** 占位格与落位节点共用的名字（`风格 1`）。 */
  label: string
}

/** 已落位的一格。 */
export interface GenerationLanded {
  index: number
  nodeId: string
  /** 落位时 pin 的版本（>0）。 */
  version: number
}

/**
 * 一次生成意图的完整状态（store 的临时态）。
 *
 * `boardId` / `sourceNodeId` 是**校验键**：发布事件只带 artifactId，落位前必须确认
 * 这块板、这个源节点还在（换板/删节点之后迟到的发布不许落到新板上）。
 */
export interface GenerationIntent {
  /** 意图 id（节点 id 前缀）：`gen_<intentId>_<i>`。 */
  id: string
  boardId: string
  sourceNodeId: string
  artifactId: string
  /** 源节点当时的有效版本：只消费 **> 它** 的发布。 */
  baseVersion: number
  entry: string
  display?: BoardArtifactRef['display']
  viewport?: ArtifactViewport
  count: number
  slots: GenerationSlot[]
  landed: GenerationLanded[]
  /** 用户填的风格 brief（原话，可空）。 */
  brief: string
  startedAt: number
}

export type GenerationErrorCode =
  | 'not-ready'
  | 'busy'
  | 'need-source'
  | 'no-version'
  | 'self-reference'

export type GenerationFinishReason =
  /** 全部到齐 */
  | 'complete'
  /** 90s 硬超时 */
  | 'timeout'
  /** Ask 结束（clearAgentBusy） */
  | 'ask-end'
  /** 用户点「取消生成」 */
  | 'cancel'
  /** 源节点被删除 */
  | 'source-gone'
  /** 换板/关板：只丢临时态（已落位的节点早已各自落盘） */
  | 'board-closed'

/** 占位格的 id 前缀：`gen_<intentId>_<i>`（契约 §1.4）。 */
export function generationNodeId(intentId: string, index: number): string {
  return `gen_${intentId}_${Math.max(0, Math.floor(index))}`
}

/**
 * 槽位规划：源节点**右侧** 24px 起排 N 个同尺寸格，横向一行。
 *
 * 为什么横排而不是竖排：落位后建的是 `axis=style` 组（row / gap 24），横排意味着
 * 落位时位置与占位时**完全一致** —— 用户不会看到节点"跳一下"再被 fit 一次。
 */
export function planGenerationSlots(
  source: BoardFrame,
  count: number,
  styleLabel: (index: number) => string = (i) => generationStyleLabel(i),
): GenerationSlot[] {
  const n = clampGenCount(count)
  const w = Math.max(1, Math.round(source.w))
  const h = Math.max(1, Math.round(source.h))
  const x0 = Math.round(source.x + source.w + GEN_SLOT_GAP)
  const y = Math.round(source.y)
  const slots: GenerationSlot[] = []
  for (let i = 0; i < n; i++) {
    slots.push({
      index: i,
      frame: { x: x0 + i * (w + GEN_SLOT_GAP), y, w, h },
      label: styleLabel(i),
    })
  }
  return slots
}

/** 还没落位的槽（画布只画这些；落位后由真节点接管同一块位置）。 */
export function pendingSlots(intent: GenerationIntent | null | undefined): GenerationSlot[] {
  if (!intent) return []
  const used = new Set(intent.landed.map((l) => l.index))
  return intent.slots.filter((s) => !used.has(s.index))
}

/**
 * 下一个该落的槽：`null` = 这次发布不属于本意图。
 *
 * 四条判据缺一不可（每条都有对应回归）：
 *   ① 版本必须是**新**的（> baseVersion）：Agent 发布的旧版本 / follow latest 节点的
 *      历史版本不该落位；
 *   ② 同一版本只落一次（重复事件 / 重连补发）；
 *   ③ 槽位还有剩余（到齐之后的发布一律忽略，不许把第 4 个版本塞进第 1 格）；
 *   ④ 版本是正整数（0 = follow latest 的哨兵值，不能当版本号）。
 */
export function nextGenerationSlot(intent: GenerationIntent, version: number): GenerationSlot | null {
  const v = typeof version === 'number' && Number.isFinite(version) ? Math.floor(version) : 0
  if (!(v > 0)) return null
  if (!(v > intent.baseVersion)) return null
  if (intent.landed.some((l) => l.version === v)) return null
  return pendingSlots(intent)[0] ?? null
}

/**
 * 落位节点：从槽位 + 发布版本构造一个 ArtifactNode。
 *
 * 复制源节点的 entry/display/viewport（同一份页面，只是风格不同），但**不复制**
 * `artifact.label` —— 生成节点的名字是 `风格 i`（见文件头 ③）。
 */
export function buildGeneratedNode(
  intent: GenerationIntent,
  slot: GenerationSlot,
  version: number,
  opts: { label?: string } = {},
): ArtifactNode {
  const v = typeof version === 'number' && Number.isFinite(version) ? Math.floor(version) : 0
  const artifact: BoardArtifactRef = {
    artifactId: intent.artifactId,
    version: v > 0 ? v : 1,
    entry: intent.entry,
    ...(intent.display ? { display: intent.display } : {}),
    ...(intent.viewport ? { viewport: { ...intent.viewport } } : {}),
    label: opts.label ?? slot.label,
  }
  return {
    id: generationNodeId(intent.id, slot.index),
    kind: 'artifact',
    frame: { ...slot.frame },
    artifact,
  }
}

/** 落位节点里**还在板上**的那些 id（用户可能中途删掉/撤销掉一两个）。 */
export function landedNodeIds(intent: GenerationIntent, board: BoardDoc): string[] {
  const byId = new Map(board.nodes.map((n) => [n.id, n]))
  const out: string[] = []
  for (const l of intent.landed) {
    const node = byId.get(l.nodeId)
    if (node && isArtifactNode(node) && !out.includes(node.id)) out.push(node.id)
  }
  return out
}

// ————————————————————————— 生成模式的 prompt —————————————————————————
//
// 普通 Ask 的 prompt **一个字都不改**（契约 §1.3）：生成模式 = 原有 prompt + 追加一段
// 说明。这样两件事同时成立：模型仍然拿到完整的板级上下文；回归测试仍然只钉原来那份
// 文本（scripts/test-board-ask.mjs 的断言一条都不动）。

export interface BoardGeneratePromptInput extends BoardAskPromptInput {
  intent: GenerationIntent
}

/** brief 为空时的兜底要求：不给方向也必须"彼此明显不同"，否则 N 个版本没有意义。 */
const BRIEF_FALLBACK = '（用户没有写具体风格：由你决定，但各版本必须彼此明显不同）'

/**
 * 拼一条「生成 N 个风格」的 prompt。
 *
 * 关键的一句是"不要用 board_propose 加节点"：宿主已经排好 N 个占位格，节点由发布
 * 事件驱动落位。模型如果自己 add_node，就会和落位抢同一块画布，出现 2N 个节点。
 */
export function buildGenerationPrompt(input: BoardGeneratePromptInput): string {
  const { intent } = input
  const brief = (input.instruction ?? '').trim()
  const base = buildBoardAskPrompt({
    ...input,
    instruction: brief || BRIEF_FALLBACK,
  })
  const first = intent.slots[0]?.frame
  const viewport = intent.viewport
  const target = [
    `产物：${intent.artifactId}（Board 上引用的是 v${intent.baseVersion}）`,
    `入口：${intent.entry || '(默认入口)'}`,
    first ? `源卡片尺寸：${first.w}×${first.h}` : '',
    viewport
      ? `设计视口：${viewport.w}×${viewport.h} · dpr=${viewport.dpr} · fit=${viewport.fit} · capture=${viewport.capture}`
      : '',
  ].filter(Boolean)

  const lines = [
    '',
    `## 生成模式（本轮唯一任务：同一个产物出 ${intent.count} 个风格版本）`,
    ...target.map((l) => `- ${l}`),
    '',
    `按下面的顺序做 ${intent.count} 轮，每轮**发布一个新版本**（工具 \`artifact_publish\`，\`type\` 与原产物一致，`
      + 'entry 与上面一致；先改源码再发布，不要新建产物 id）：',
    ...intent.slots.map((s) => `- 第 ${s.index + 1} 轮 → ${s.label}`),
    '',
    '纪律：',
    '- **不要**调用 `board_propose` / `board_apply` 添加或移动节点：宿主已经为这次生成排好了'
      + `${intent.count} 个占位格，每次发布都会按顺序把新版本落到下一格。自己加节点会变成 2 倍的卡片。`,
    '- 不要改 board.json，也不要碰板上其它节点：这次只产出同一产物的新版本。',
    '- 每个版本都保持同一块页面宽度与同一套内容结构（文案/区块），只改视觉风格'
      + '（配色、字体、间距、圆角、阴影、层级），否则 N 个版本无法对照。',
    `- 只发布 **比 v${intent.baseVersion} 更新** 的版本；已经存在的版本不要重发。`,
    '- 发布失败就如实说原因，不要声称已经生成。',
  ]
  return `${base}\n${lines.join('\n')}`
}
