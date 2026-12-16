import type { CheckpointMediaRef } from '../store/checkpoint'
import { MediaGroup } from '../components/runtime/blocks/MediaCard'
import type { MsgBlock } from '../store/useAppStore'
import '../components/runtime/blocks/media-card.css'

// Hub 时间线的媒体卡片（P3，2026-12-16）：与主对话页共用 MediaRef + 同一张卡片
// （MediaCard 的只读形态：图片/灯箱/元信息，不挂「用这张图继续改」等写动作 ——
// 那些动作属于主对话页的 Composer，Hub 有自己的输入框）。
//
// 不认识 media 字段的旧消息（或没有产出的消息）由调用方判空；这里空数组返回 null。

export default function HubMedia({ media }: { media?: CheckpointMediaRef[] | null }) {
  const list = (media ?? []).filter((r) => r && r.sha256)
  if (list.length === 0) return null
  const blocks: Extract<MsgBlock, { kind: 'media' }>[] = list.map((ref, i) => ({
    kind: 'media',
    id: i,
    part: 0,
    status: 'done',
    ref,
    startedAt: 0,
  }))
  return (
    <div className="hub-media">
      <MediaGroup blocks={blocks} readOnly />
    </div>
  )
}
