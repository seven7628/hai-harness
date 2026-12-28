// Hub 活动摘要的 React 订阅层（纯逻辑在 hubActivity.ts）。
//
// 订阅原则：Zustand 选择器只返回**稳定引用**（某个会话的 tracker / needs 数组 /
// running map），再在 useMemo 里合成 ActivitySummary —— 选择器里现造对象会让每次
// store 通知都触发重渲染（甚至无限循环）。
import { useMemo } from 'react'
import type { ActivitySummary } from '../lib/agentActivity'
import { useHubStore } from './useHubStore'
import {
  groupActivitySummary,
  hubActivitySummary,
  hubSessionKey,
  pendingNeedsForScope,
} from './hubActivity'
import type { HubGroupMember } from './types'

/** DM（hub.<agent>.dm）：tracker + 该 DM 的等待 need + running 兜底。 */
export function useDmActivitySummary(
  agentId: string | null | undefined,
  running = false,
): ActivitySummary | undefined {
  const tracker = useHubStore((s) => (agentId ? s.hubActivity[hubSessionKey(agentId)] : undefined))
  const needs = useHubStore((s) => s.needs)
  return useMemo(() => {
    if (!agentId) return undefined
    return hubActivitySummary(
      tracker,
      pendingNeedsForScope(needs, { agentId, groupId: '' }),
      { running },
    )
  }, [agentId, tracker, needs, running])
}

/** 群成员（hub.<agent>.g.<group>）：tracker + 该群/该成员的等待 need。
 *  不用全局 running 兜底（成员可能在 DM/别的群里跑，不能在本群冒充「思考中」）。 */
export function useGroupMemberActivitySummary(
  groupId: string | null | undefined,
  agentId: string | null | undefined,
): ActivitySummary | undefined {
  const tracker = useHubStore((s) => (
    groupId && agentId ? s.hubActivity[hubSessionKey(agentId, groupId)] : undefined
  ))
  const needs = useHubStore((s) => s.needs)
  return useMemo(() => {
    if (!groupId || !agentId) return undefined
    return hubActivitySummary(tracker, pendingNeedsForScope(needs, { agentId, groupId }))
  }, [groupId, agentId, tracker, needs])
}

/** 群聚合（左栏群行 / 群头）：取成员里最高优先级的活动。 */
export function useGroupActivitySummary(
  groupId: string | null | undefined,
  members: readonly HubGroupMember[] | undefined,
): ActivitySummary | undefined {
  const map = useHubStore((s) => s.hubActivity)
  const needs = useHubStore((s) => s.needs)
  const memberIds = useMemo(
    () => (members ?? []).map((m) => m.agent_id).filter((id) => !!id),
    [members],
  )
  return useMemo(() => {
    if (!groupId || memberIds.length === 0) return undefined
    return groupActivitySummary(map, needs, groupId, memberIds)
  }, [map, needs, groupId, memberIds])
}
