// ctx.ts —— 块树的**上下文 + 取值**（S3 交互原语的唯一协作面）。
//
// 为什么需要它：动作的语义是「按钮 → 待发送条」，而**待发送条属于宿主**（store/宿主 seam），
// 不属于 registry（registry 是纯数据表，见 registry.ts 的头注释）。同时 `submit:"collect"`
// 要读**同一棵树**里其它控件的当前值 —— 那两个需求都跨组件，只能用一个 context 递下去。
//
// 三条纪律（改之前先读）：
//   1. **本地态不持久、不回传**（协议 §6）：输入控件的当前值就是 DOM 的 `value`/`checked`
//      —— 这也是 `collect` 的读法。不另建一份 React state 镜像（两套状态必然分叉：
//      一套在输入法组合态里更新、另一套不更新，收集出来的值就和读者看到的不一样）。
//   2. **只有 Button 出站**：7 个输入控件**永远**不调 `stage`（连 onChange 里也不调）。
//      让输入控件自己发消息等于给模型造一条读者看不见的信道（协议 §1 红线）。
//   3. **没有 provider 就是只读**：`useBlockTree()` 的缺省值 `interactive:false`，于是任何
//      漏挂 provider 的渲染点（单测、playground、未来某个只读面）都是「看得见、点不动」，
//      绝不会出现「悄悄能发消息」。默认安全。
import { createContext, useContext, type RefObject } from 'react'
import { BLOCK_NAMED_CONTROLS } from '../../lib/blockSpec'

/** `stage` 的形状：一次动作（id + data + 读者看到的正文）。 */
export interface BlockStageRequest {
  /** 动作 id（`Button.action`，`[a-z0-9-]{1,40}`）。 */
  action: string
  /** 结构化 payload（own = `Button.payload`，collect = 整棵树的控件值）。 */
  data?: unknown
  /** 给读者看的正文（待发送条可编辑，默认就是这个；编辑即与 data 脱钩）。 */
  text: string
}

export interface BlockTreeCtx {
  /** 块树实例 id（`deriveBlockTreeId`）：动作消息的 `ui_id`（**树**的 id，不是 blockId）。 */
  treeId: string
  /** 这块界面能不能交互（缺省 false = 只读面 → 控件 disabled、点击不 stage）。 */
  interactive: boolean
  /** 会话归属（动作落点；空 = 没有落点，照样 disabled）。 */
  sessionId?: string
  /** 消息块 id（待发送条上「来自哪一块」）。 */
  blockId?: string
  /** 树根 DOM（`collect` 读当前值的入口）。 */
  rootRef: RefObject<HTMLElement | null>
  /** 把一次动作交给宿主（**只会进待发送条**，绝不自动发送）。 */
  stage: (req: BlockStageRequest) => void
}

/** 缺省 = 只读 + 无落点（见文件头纪律 3）。 */
const DEFAULT_CTX: BlockTreeCtx = {
  treeId: '',
  interactive: false,
  rootRef: { current: null },
  stage: () => {},
}

export const BlockTreeContext = createContext<BlockTreeCtx>(DEFAULT_CTX)

export function useBlockTree(): BlockTreeCtx {
  return useContext(BlockTreeContext)
}

/**
 * 收集同一棵树里所有**带 `name`** 的控件的当前值（`submit:"collect"` 的唯一实现）。
 *
 * 键 = `props.name`，值按控件种类取（与读者看到的一致）：
 *   · Input/Textarea/Select/Radio → 字符串（Radio = 选中项的 `value`，未选中则跳过）
 *   · Checkbox/Switch            → 布尔值
 *   · Slider                     → 数字
 *
 * 键**排序**：`data` 会进动作消息、也参与去重键 `(会话, 实例, 动作, data)` 的 JSON 比较，
 * 插入序不同会让「同样的值」被当成两条不同动作（去重失效）或相反（误判重复）。
 *
 * 读 DOM 而不是读 state 是刻意的（文件头纪律 1）：读者的输入法组合态、拖拽中的滑块、
 * 没受控的原生控件，全都以 DOM 为准。
 */
export function collectValues(root: HTMLElement | null | undefined): Record<string, unknown> {
  const out: Record<string, unknown> = {}
  if (!root || typeof root.querySelectorAll !== 'function') return out
  const nodes = root.querySelectorAll<HTMLElement>('[data-blk-name]')
  for (const el of nodes) {
    const name = el.getAttribute('data-blk-name') ?? ''
    if (!name) continue
    const kind = el.getAttribute('data-blk-kind') ?? ''
    if (kind === 'checkbox') {
      out[name] = (el as HTMLInputElement).checked === true
      continue
    }
    if (kind === 'switch') {
      // Switch 是 `role=switch` 的按钮（不是 input）：真值在 aria-checked 上。
      out[name] = el.getAttribute('aria-checked') === 'true'
      continue
    }
    if (kind === 'radio') {
      // 同一组的每个 radio 都带同一个 name；只有被选中的那个写值
      // （写最后一个会把「没选中」变成「选中最后一项」）。
      if ((el as HTMLInputElement).checked) out[name] = (el as HTMLInputElement).value
      continue
    }
    if (kind === 'slider') {
      const n = Number((el as HTMLInputElement).value)
      out[name] = Number.isFinite(n) ? n : 0
      continue
    }
    out[name] = (el as HTMLInputElement | HTMLSelectElement).value
  }
  const sorted: Record<string, unknown> = {}
  for (const k of Object.keys(out).sort()) sorted[k] = out[k]
  return sorted
}

/** 这个类型是不是 `collect` 的数据源（渲染层/e2e 共用一张表，见 blockSpec）。 */
export function isNamedControl(type: string): boolean {
  return BLOCK_NAMED_CONTROLS.includes(type)
}
