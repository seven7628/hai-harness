// AgentPickerChip —— Composer 输入区左下角的智能体选择器（内置 HAI / 外部智能体）。
//
// 规范（docs/EXTERNAL_AGENT_AND_ACP_PLAN_2026-12-28.md §6.2）：
//   · 触发器：`[图标] HAI（内置）` 或 `[图标] Codex · 外部`（窄档只保留图标 ——
//     与 .mode-chip 同一套 .chip-full-label / .compact-chip-icon 结构）；
//   · 菜单：role=listbox，分两组（内置 / 外部智能体），选项 role=option + aria-selected；
//     ↑↓ / Home / End / Enter / Esc，外点关闭；:focus-visible 用 --focus-ring；
//   · 外部项：图标 + 名称 + 状态副文案（点 + 文字，双编码）；未启用/未安装/出错的项
//     置灰 aria-disabled 且不可选（原因写在副文案，不静默消失）；
//   · 底部：`管理外部智能体…`（设置 → 外部智能体）+ `重新检测`。
//
// 选择只改 store 的 externalAgentPick（持久到下一次任务，不自动切回 HAI）；真正的
// external_agent_task 在 Composer.submit 里发。
import { useEffect, useMemo, useRef, useState } from 'react'
import { useAppStore } from '../store/useAppStore'
import { useT } from '../i18n'
import { ChevronDown } from './icons'
import { AgentGlyph } from './agents/AgentGlyph'
import { ExternalAgentBadge } from './agents/ExternalAgentBadge'
import {
  BUILTIN_AGENT_ID,
  agentDisplayName,
  agentUnavailableReasonKey,
  isAgentSelectable,
  statusMetaOf,
  type ExternalAgentInfo,
} from '../lib/externalAgents'

type PickOption =
  | { kind: 'builtin'; key: string }
  | { kind: 'agent'; key: string; agent: ExternalAgentInfo }

export function AgentPickerChip({ disabled = false, title }: { disabled?: boolean; title?: string }) {
  const t = useT()
  const agents = useAppStore((s) => s.externalAgents)
  const pick = useAppStore((s) => s.externalAgentPick)
  const setPick = useAppStore((s) => s.setExternalAgentPick)
  const fetchAgents = useAppStore((s) => s.fetchExternalAgents)
  const refreshAgents = useAppStore((s) => s.refreshExternalAgents)
  const loading = useAppStore((s) => s.externalAgentsLoading)
  const listError = useAppStore((s) => s.externalAgentsError)
  const openSettingsTab = useAppStore((s) => s.openSettingsTab)
  const activeSessionId = useAppStore((s) => s.activeSessionId)

  const [open, setOpen] = useState(false)
  const [activeIdx, setActiveIdx] = useState(0)
  const rootRef = useRef<HTMLDivElement>(null)
  const triggerRef = useRef<HTMLButtonElement>(null)

  const isExternal = pick !== BUILTIN_AGENT_ID
  const pickedAgent = isExternal ? agents.find((a) => a.id === pick) : undefined
  const pickedName = isExternal ? (pickedAgent ? agentDisplayName(pickedAgent) : pick) : 'HAI'

  const options = useMemo<PickOption[]>(() => {
    const list: PickOption[] = [{ kind: 'builtin', key: BUILTIN_AGENT_ID }]
    for (const a of agents) list.push({ kind: 'agent', key: a.id, agent: a })
    return list
  }, [agents])

  const selectableOf = (opt: PickOption | undefined): boolean => {
    if (!opt) return false
    if (opt.kind === 'builtin') return true
    return isAgentSelectable(opt.agent)
  }
  const firstSelectable = (): number => {
    const i = options.findIndex((o) => selectableOf(o))
    return i >= 0 ? i : 0
  }
  const lastSelectable = (): number => {
    for (let i = options.length - 1; i >= 0; i--) if (selectableOf(options[i])) return i
    return 0
  }
  const currentIndexOf = (): number => {
    const i = options.findIndex((o) => (o.kind === 'builtin' ? pick === BUILTIN_AGENT_ID : o.key === pick))
    if (i >= 0 && selectableOf(options[i])) return i
    return firstSelectable()
  }
  const moveActive = (delta: 1 | -1) => {
    if (options.length === 0) return
    let i = activeIdx
    for (let step = 0; step < options.length; step++) {
      i = (i + delta + options.length) % options.length
      if (selectableOf(options[i])) {
        setActiveIdx(i)
        return
      }
    }
  }

  const openMenu = () => {
    if (disabled) return
    setActiveIdx(currentIndexOf())
    setOpen(true)
    if (agents.length === 0 && !loading) fetchAgents()
  }
  const closeAndFocus = () => {
    setOpen(false)
    requestAnimationFrame(() => triggerRef.current?.focus())
  }
  const choose = (opt: PickOption | undefined) => {
    if (!selectableOf(opt)) return
    if (opt!.kind === 'builtin') setPick(BUILTIN_AGENT_ID)
    else setPick(opt!.key)
    closeAndFocus()
  }

  // 外点关闭（ChipMenu 同款：mousedown 命中外部即关）
  useEffect(() => {
    if (!open) return
    const onDown = (e: MouseEvent) => {
      if (rootRef.current && !rootRef.current.contains(e.target as Node)) setOpen(false)
    }
    document.addEventListener('mousedown', onDown)
    return () => document.removeEventListener('mousedown', onDown)
  }, [open])

  // 切到子会话（disabled）时收起菜单，避免回主会话又自己弹出来
  useEffect(() => {
    if (disabled) setOpen(false)
  }, [disabled])

  // 列表刷新后 activeIdx 可能越界
  useEffect(() => {
    if (activeIdx >= options.length) setActiveIdx(firstSelectable())
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [options.length])

  const onTriggerKeyDown = (e: React.KeyboardEvent) => {
    if (e.target !== triggerRef.current) {
      // 焦点在菜单底部按钮上：只处理 Esc（回到触发器）
      if (e.key === 'Escape' && open) {
        e.preventDefault()
        e.stopPropagation()
        closeAndFocus()
      }
      return
    }
    if (!open) {
      if (e.key === 'ArrowDown' || e.key === 'ArrowUp' || e.key === 'Enter' || e.key === ' ') {
        if (disabled) return
        e.preventDefault()
        openMenu()
      }
      return
    }
    switch (e.key) {
      case 'ArrowDown':
        e.preventDefault()
        moveActive(1)
        break
      case 'ArrowUp':
        e.preventDefault()
        moveActive(-1)
        break
      case 'Home':
        e.preventDefault()
        setActiveIdx(firstSelectable())
        break
      case 'End':
        e.preventDefault()
        setActiveIdx(lastSelectable())
        break
      case 'Enter':
      case ' ': {
        e.preventDefault()
        choose(options[activeIdx])
        break
      }
      case 'Escape':
        e.preventDefault()
        e.stopPropagation()
        closeAndFocus()
        break
      case 'Tab':
        setOpen(false)
        break
      default:
        break
    }
  }

  const optionId = (i: number) => `agent-pick-opt-${i}`

  return (
    <div className="agent-pick-wrap" ref={rootRef} onKeyDown={onTriggerKeyDown}>
      <button
        type="button"
        ref={triggerRef}
        className={`model-chip agent-pick-chip${disabled ? ' is-disabled' : ''}`}
        role="combobox"
        aria-haspopup="listbox"
        aria-expanded={open && !disabled}
        aria-controls={open && !disabled ? 'agent-pick-listbox' : undefined}
        aria-activedescendant={open && !disabled ? optionId(activeIdx) : undefined}
        aria-disabled={disabled || undefined}
        aria-label={`${t('composer.agentPicker.label')} · ${pickedName}`}
        title={title ?? `${t('composer.agentPicker.label')} · ${pickedName}`}
        disabled={disabled}
        onClick={() => {
          if (disabled) return
          if (open) setOpen(false)
          else openMenu()
        }}
      >
        <span className="compact-chip-icon">
          <AgentGlyph
            id={isExternal ? (pickedAgent?.icon ? pickedAgent.icon : pick) : BUILTIN_AGENT_ID}
            name={pickedName}
            size={14}
          />
        </span>
        <span className="chip-full-label agent-pick-full">
          <AgentGlyph
            id={isExternal ? (pickedAgent?.icon ? pickedAgent.icon : pick) : BUILTIN_AGENT_ID}
            name={pickedName}
            size={14}
          />
          <span className="agent-pick-name">{pickedName}</span>
          {isExternal ? (
            <ExternalAgentBadge variant="pill" agentId={pick} name={pickedName} />
          ) : (
            <span className="agent-pick-sub">{t('composer.agentPicker.builtinSub')}</span>
          )}
        </span>
        <ChevronDown size={12} />
      </button>

      {open && !disabled && (
        <div
          className="popup open agent-pick-pop"
          role="listbox"
          id="agent-pick-listbox"
          aria-label={t('composer.agentPicker.label')}
          onClick={(e) => e.stopPropagation()}
        >
          <div className="agent-pick-group-hd">{t('composer.agentPicker.group.builtin')}</div>
          {options.filter((o) => o.kind === 'builtin').map((opt) => {
            const i = options.indexOf(opt)
            const selected = pick === BUILTIN_AGENT_ID
            return (
              <div
                key={opt.key}
                id={optionId(i)}
                role="option"
                aria-selected={selected}
                className={`agent-pick-opt${selected ? ' is-selected' : ''}${i === activeIdx ? ' is-active' : ''}`}
                onMouseEnter={() => setActiveIdx(i)}
                onClick={() => choose(opt)}
              >
                <AgentGlyph id={BUILTIN_AGENT_ID} name="HAI" size={15} />
                <span className="agent-pick-opt-name">HAI</span>
                <span className="agent-pick-meta">
                  <span>{t('composer.agentPicker.builtinSub')}</span>
                </span>
              </div>
            )
          })}
          <div className="agent-pick-group-hd">{t('composer.agentPicker.group.external')}</div>
          {agents.length === 0 && (
            <div className="agent-pick-empty" role={listError && !loading ? 'alert' : undefined}>
              {loading
                ? t('composer.agentPicker.loading')
                : listError
                  ? t('externalAgents.error.load').replace('{err}', listError)
                  : t('composer.agentPicker.empty')}
            </div>
          )}
          {agents.map((a) => {
            const opt: PickOption = { kind: 'agent', key: a.id, agent: a }
            const i = options.findIndex((o) => o.kind === 'agent' && o.key === a.id)
            const selectable = isAgentSelectable(a)
            const selected = pick === a.id
            const meta = statusMetaOf(a)
            const reasonKey = agentUnavailableReasonKey(a)
            const sub = selectable
              ? `${t(meta.labelKey)}${a.version ? ` · v${a.version}` : ''}`
              : t(reasonKey ?? meta.labelKey)
            return (
              <div
                key={a.id}
                id={optionId(i)}
                role="option"
                aria-selected={selected}
                aria-disabled={!selectable || undefined}
                className={`agent-pick-opt${selected ? ' is-selected' : ''}${i === activeIdx ? ' is-active' : ''}${selectable ? '' : ' is-disabled'}`}
                onMouseEnter={() => {
                  if (selectable) setActiveIdx(i)
                }}
                onClick={() => choose(opt)}
              >
                <AgentGlyph id={a.id} name={a.name} icon={a.icon} size={15} />
                <span className="agent-pick-opt-name">{a.name}</span>
                <span className="agent-pick-meta">
                  <span className={`agent-status-dot is-${meta.dot}`} aria-hidden="true" />
                  <span>{sub}</span>
                </span>
              </div>
            )
          })}
          {!activeSessionId && (
            <div className="agent-pick-hint">{t('composer.agentPicker.needSession')}</div>
          )}
          <div className="agent-pick-foot">
            <button
              type="button"
              className="agent-pick-foot-btn"
              onClick={() => {
                setOpen(false)
                openSettingsTab('externalAgents')
              }}
            >
              {t('composer.agentPicker.manage')}
            </button>
            <button
              type="button"
              className="agent-pick-foot-btn"
              onClick={() => refreshAgents()}
              disabled={loading}
            >
              {loading ? t('composer.agentPicker.loading') : t('composer.agentPicker.redetect')}
            </button>
          </div>
        </div>
      )}
    </div>
  )
}

export default AgentPickerChip
