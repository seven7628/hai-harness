import HubActivityChip from './HubActivityChip'
import { useGroupActivitySummary, useGroupMemberActivitySummary } from './useHubActivity'
import type { HubGroupMember } from './types'

// 群聊成员活动条：在群头下方列出此刻有活动的成员（等待审批 / 运行 Python / 思考中…）。
// 没有活动的成员不占位；整条为空时 CSS :empty 隐藏。只读展示，不阻塞 TypingIndicator
// 与流式草稿标签（两者照旧表达「正在输入」）。
export default function GroupActivityStrip({
  groupId,
  members,
  names,
}: {
  groupId: string
  members: readonly HubGroupMember[]
  names: Record<string, string>
}) {
  const any = useGroupActivitySummary(groupId, members)
  if (!any) return null
  return (
    <div className="group-activity-strip" aria-label="成员活动">
      {members.map((m) => (
        <GroupActivityMember
          key={m.agent_id}
          groupId={groupId}
          agentId={m.agent_id}
          name={names[m.agent_id] ?? m.agent_id}
        />
      ))}
    </div>
  )
}

function GroupActivityMember({
  groupId,
  agentId,
  name,
}: {
  groupId: string
  agentId: string
  name: string
}) {
  const summary = useGroupMemberActivitySummary(groupId, agentId)
  if (!summary) return null
  return (
    <span className="group-activity-member">
      <span className="group-activity-name">{name}</span>
      <HubActivityChip summary={summary} size={16} short detail className="group-activity-chip" />
    </span>
  )
}
