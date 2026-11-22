// Board 的屏幕阅读器播报通道（P2-12 K7）。
//
// 为什么不让每个动作各自 `announce()`：Board 有十几处写文档的入口（手柄、端口、Ask 提案、
// 模板、复制、上下文菜单、快捷键……），逐个插播报必然漏。这里改成**从 store 派生**：
// 选区长度、节点数、连线数、saving 四条状态各自与上一帧比一次，变化才播报。写入口再多，
// 播报也只有一处，不会出现"某个入口忘了播"。
//
// 三条口径：
//   ① 只有**减少**才播"删除 N 个"（增加是新建/粘贴，语义不同，不播）；
//   ② 选区播报要防抖（框选时每帧都在变），350ms 后只念最后那个数字；
//   ③ 同一句话要能被**再播一次**（屏幕阅读器只念 DOM 变化）：重复时补一个零宽字符。
import { useEffect, useRef, useState } from 'react'
import { useT } from '../../i18n'
import { useBoardStore } from '../../store/useBoardStore'

/** 选区播报的合并窗口：框选时每帧都变，逐帧播报等于噪音。 */
const SELECT_DEBOUNCE = 350

export default function BoardLive() {
  const t = useT()
  const selectionLen = useBoardStore((s) => s.selection.length)
  const nodeCount = useBoardStore((s) => s.board.nodes.length)
  const edgeCount = useBoardStore((s) => s.board.edges.length)
  const saving = useBoardStore((s) => s.saving)
  const dirty = useBoardStore((s) => s.dirty)

  const [msg, setMsg] = useState('')
  const prev = useRef({ nodes: nodeCount, edges: edgeCount, saving: false, ready: false })
  const tick = useRef(false)

  /** 写播报文本：内容相同时补零宽字符，强制屏幕阅读器再念一遍。 */
  const announce = (text: string): void => {
    tick.current = !tick.current
    setMsg(tick.current ? `${text}\u200b` : text)
  }

  // 选中 N 个（防抖：框选过程不播，停下来说最终数字）。
  useEffect(() => {
    if (!selectionLen) return
    const timer = setTimeout(() => {
      announce(t('bd.live.selected').replace('{n}', String(selectionLen)))
    }, SELECT_DEBOUNCE)
    return () => clearTimeout(timer)
    // announce 只写本地 state，不参与依赖（每次渲染都是新闭包，写进去会无限循环）。
  }, [selectionLen, t])

  // 删除 / 连线：与上一帧的数量比（只在 store 真的变了之后跑）。
  useEffect(() => {
    const p = prev.current
    const first = !p.ready
    prev.current = { ...p, nodes: nodeCount, edges: edgeCount, ready: true }
    if (first) return
    if (nodeCount < p.nodes) {
      announce(t('bd.live.deleted').replace('{n}', String(p.nodes - nodeCount)))
      return
    }
    if (edgeCount > p.edges) announce(t('bd.live.connected'))
  }, [nodeCount, edgeCount, t])

  // 已保存：saving true → false 且没有未保存修改（失败时 dirty 仍是 true，不播"已保存"）。
  useEffect(() => {
    const wasSaving = prev.current.saving
    prev.current.saving = saving
    if (wasSaving && !saving && !dirty) announce(t('bd.live.saved'))
  }, [saving, dirty, t])

  return (
    <div className="board-sr-only" role="status" aria-live="polite" aria-atomic="true" data-board-live="1">
      {msg}
    </div>
  )
}
