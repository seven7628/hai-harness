// 设置 → 外部智能体（External Agents）管理面板。
//
// 结构（docs/EXTERNAL_AGENT_AND_ACP_PLAN_2026-12-28.md §6.2）：
//   · 已检测：每行 = 图标 + 名称 +「外部」胶囊 + 来源标签 + 版本 + 状态（点 + 文字，双编码）
//     + 启用开关 + 展开详情（命令/参数/env/审批策略/状态详情 + 复制命令）。
//   · 添加 / 编辑：自定义智能体表单（名称 / 命令 / 参数 / 环境变量 / 启用 / 自动批准）。
//   · 空态 / 加载 / 错误（可重试）都可见，绝不静默。
//
// 数据源：externalAgents / externalAgentsLoading / externalAgentsError（store 顶层，
// 全局不按工作区）；写操作走 external_agents_set（command_response 回填完整清单）。
// 样式只用设计 token（--paper-* / --ink* / --ink-line* / --bamboo/--ochre/--crimson /
// --radius / --ease / --focus-ring）；见 src/index.css 的「外部智能体」段。
import { useEffect, useMemo, useState } from 'react'
import { useAppStore } from '../store/useAppStore'
import { useT } from '../i18n'
import SetHead from './SetHead'
import { Switch } from './SettingsGroups'
import ConfirmModal from './ConfirmModal'
import { Bot, CheckCircleIcon, ChevronDown, ChevronRight, CopyIcon, PencilIcon, Plus, RefreshIcon, TrashIcon } from './icons'
import { AgentGlyph } from './agents/AgentGlyph'
import { ExternalAgentBadge } from './agents/ExternalAgentBadge'
import { copyText } from '../lib/clipboard'
import {
  agentUnavailableReasonKey,
  customAgentId,
  formatArgsInput,
  formatEnvInput,
  parseArgsInput,
  parseEnvInput,
  statusMetaOf,
  type ExternalAgentInfo,
  type ExternalAgentPatch,
} from '../lib/externalAgents'

interface AgentFormState {
  name: string
  description: string
  command: string
  argsText: string
  envText: string
  enabled: boolean
  autoApprove: boolean
}

const EMPTY_FORM: AgentFormState = {
  name: '',
  description: '',
  command: '',
  argsText: '',
  envText: '',
  enabled: true,
  autoApprove: false,
}

function formFromAgent(a: ExternalAgentInfo): AgentFormState {
  return {
    name: a.name,
    description: a.description ?? '',
    command: a.command,
    argsText: formatArgsInput(a.args),
    envText: formatEnvInput(a.env),
    enabled: a.enabled,
    autoApprove: a.auto_approve === true,
  }
}

/** 状态显示（双编码：点 + 文案；颜色不是唯一信号）。 */
function AgentStatusText({ agent }: { agent: ExternalAgentInfo }) {
  const t = useT()
  const meta = statusMetaOf(agent)
  return (
    <span className="agent-status" title={t(meta.actionKey)}>
      <span className={`agent-status-dot is-${meta.dot}`} aria-hidden="true" />
      <span>{t(meta.labelKey)}</span>
    </span>
  )
}

/** 命令行展示文本（复制与详情共用）：command + args 以空格连接。 */
function cmdLineOf(a: Pick<ExternalAgentInfo, 'command' | 'args'>): string {
  return [a.command, ...(a.args ?? [])].filter(Boolean).join(' ')
}

export function ExternalAgentsTab() {
  const t = useT()
  const agents = useAppStore((s) => s.externalAgents)
  const loading = useAppStore((s) => s.externalAgentsLoading)
  const error = useAppStore((s) => s.externalAgentsError)
  const fetchAgents = useAppStore((s) => s.fetchExternalAgents)
  const refreshAgents = useAppStore((s) => s.refreshExternalAgents)
  const setExternalAgent = useAppStore((s) => s.setExternalAgent)
  const showToast = useAppStore((s) => s.showToast)

  // 展开详情（按 id 记；纯 UI 偏好，不落盘）
  const [expanded, setExpanded] = useState<Record<string, boolean>>({})
  // 正在保存的 id（禁点防重复提交）
  const [busyIds, setBusyIds] = useState<Record<string, boolean>>({})
  // 复制反馈（显示 1.5s「已复制」）
  const [copiedKey, setCopiedKey] = useState<string | null>(null)
  // 表单：null = 关闭；editingId='' = 新建；否则 = 编辑该 id
  const [editingId, setEditingId] = useState<string | null>(null)
  const [form, setForm] = useState<AgentFormState>(EMPTY_FORM)
  const [formErr, setFormErr] = useState<string | null>(null)
  const [saving, setSaving] = useState(false)
  // 删除确认（仅自定义智能体；复用 ConfirmModal：Esc / 点背景取消、danger 主按钮）
  const [pendingDelete, setPendingDelete] = useState<ExternalAgentInfo | null>(null)
  const [deleting, setDeleting] = useState(false)

  useEffect(() => {
    fetchAgents()
  }, [fetchAgents])

  const editingAgent = useMemo(() => (editingId ? agents.find((a) => a.id === editingId) : undefined), [editingId, agents])
  const openCreate = () => {
    setEditingId('')
    setForm(EMPTY_FORM)
    setFormErr(null)
  }
  const openEdit = (a: ExternalAgentInfo) => {
    setEditingId(a.id)
    setForm(formFromAgent(a))
    setFormErr(null)
  }
  const closeForm = () => {
    setEditingId(null)
    setFormErr(null)
    setSaving(false)
  }

  const copyCmd = async (key: string, text: string) => {
    const ok = await copyText(text)
    if (!ok) {
      showToast(t('common.copyFail'), 'error')
      return
    }
    setCopiedKey(key)
    window.setTimeout(() => setCopiedKey((cur) => (cur === key ? null : cur)), 1500)
  }

  const patchAgent = async (id: string, patch: Omit<ExternalAgentPatch, 'id'> & { id?: string }) => {
    setBusyIds((m) => ({ ...m, [id]: true }))
    try {
      const r = await setExternalAgent({ ...patch, id })
      if (!r.ok) {
        showToast(t('externalAgents.error.save').replace('{err}', r.error || ''), 'error')
        return false
      }
      return true
    } finally {
      setBusyIds((m) => {
        const next = { ...m }
        delete next[id]
        return next
      })
    }
  }

  const confirmDelete = async () => {
    const target = pendingDelete
    if (!target || deleting) return
    setDeleting(true)
    try {
      const r = await setExternalAgent({ id: target.id, remove: true })
      if (!r.ok) {
        showToast(t('externalAgents.error.delete').replace('{err}', r.error || ''), 'error')
        return
      }
      showToast(t('externalAgents.deleted'), 'ok')
      setPendingDelete(null)
      setExpanded((m) => {
        if (!(target.id in m)) return m
        const next = { ...m }
        delete next[target.id]
        return next
      })
      if (editingId === target.id) closeForm()
    } finally {
      setDeleting(false)
    }
  }

  const submitForm = async () => {
    if (saving) return
    const name = form.name.trim()
    const command = form.command.trim()
    if (!name) {
      setFormErr(t('externalAgents.error.nameRequired'))
      return
    }
    if (!command) {
      setFormErr(t('externalAgents.error.commandRequired'))
      return
    }
    const envParsed = parseEnvInput(form.envText)
    if (envParsed.invalid.length) {
      setFormErr(t('externalAgents.error.envInvalid').replace('{lines}', envParsed.invalid.join(', ')))
      return
    }
    const patch: Omit<ExternalAgentPatch, 'id'> & { id?: string } = {
      name,
      ...(form.description.trim() ? { description: form.description.trim() } : {}),
      command,
      args: parseArgsInput(form.argsText),
      env: envParsed.env,
      enabled: form.enabled,
      auto_approve: form.autoApprove,
    }
    // 编辑：带 id；新建：**省略 id**（契约：省略 id 即新建自定义智能体，桥回完整清单）。
    if (editingId) patch.id = editingId
    setSaving(true)
    setFormErr(null)
    try {
      const r = await setExternalAgent(patch)
      if (!r.ok) {
        setFormErr(t('externalAgents.error.save').replace('{err}', r.error || ''))
        return
      }
      showToast(t('externalAgents.saved'), 'ok')
      closeForm()
    } finally {
      setSaving(false)
    }
  }

  const hasAgents = agents.length > 0
  const createPreviewId = editingId === '' && form.name.trim() ? customAgentId(form.name) : ''

  return (
    <div className="ext-agents-tab">
      <SetHead
        title={t('settings.externalAgents')}
        subtitle={t('settings.externalAgents.sub')}
        icon={<Bot size={15} />}
        actions={
          <>
            <button
              type="button"
              className="btn"
              onClick={() => refreshAgents()}
              disabled={loading}
              aria-label={t('externalAgents.btn.refresh')}
              title={t('externalAgents.btn.refresh')}
            >
              <RefreshIcon size={13} />
              {loading ? t('externalAgents.btn.refreshing') : t('externalAgents.btn.refresh')}
            </button>
            <button
              type="button"
              className="btn primary"
              onClick={openCreate}
              aria-label={t('externalAgents.btn.addCustom')}
              title={t('externalAgents.btn.addCustom')}
            >
              <Plus size={13} />
              {t('externalAgents.btn.addCustom')}
            </button>
          </>
        }
      />

      {error && (
        <div className="ext-agent-errorbar" role="alert">
          <span className="ext-agent-error">{t('externalAgents.error.load').replace('{err}', error)}</span>
          <button
            type="button"
            className="ext-agent-linkbtn"
            onClick={() => refreshAgents()}
            disabled={loading}
          >
            {t('externalAgents.btn.retry')}
          </button>
        </div>
      )}

      {/* —— 表单（新建 / 编辑）—— */}
      {editingId !== null && (
        <section className="ext-agent-form" aria-label={editingId ? t('externalAgents.form.titleEdit').replace('{name}', editingAgent?.name ?? editingId) : t('externalAgents.form.titleCreate')}>
          <div className="ext-agent-form-title">
            {editingId
              ? t('externalAgents.form.titleEdit').replace('{name}', editingAgent?.name ?? editingId)
              : t('externalAgents.form.titleCreate')}
          </div>
          {editingId !== '' && editingAgent && (
            <div className="ext-agent-field-hint">{t('externalAgents.form.editingBuiltinHint')}</div>
          )}
          <div className="ext-agent-field">
            <label htmlFor="ext-agent-form-name">{t('externalAgents.form.name')}</label>
            <input
              id="ext-agent-form-name"
              type="text"
              value={form.name}
              placeholder={t('externalAgents.form.namePlaceholder')}
              onChange={(e) => setForm((f) => ({ ...f, name: e.target.value }))}
              autoComplete="off"
            />
            {createPreviewId && (
              <div className="ext-agent-field-hint mono">{t('externalAgents.form.idPreview').replace('{id}', createPreviewId)}</div>
            )}
          </div>
          <div className="ext-agent-field">
            <label htmlFor="ext-agent-form-command">{t('externalAgents.form.command')}</label>
            <input
              id="ext-agent-form-command"
              type="text"
              value={form.command}
              placeholder={t('externalAgents.form.commandPlaceholder')}
              onChange={(e) => setForm((f) => ({ ...f, command: e.target.value }))}
              autoComplete="off"
              spellCheck={false}
            />
          </div>
          <div className="ext-agent-field">
            <label htmlFor="ext-agent-form-args">{t('externalAgents.form.args')}</label>
            <textarea
              id="ext-agent-form-args"
              value={form.argsText}
              placeholder={t('externalAgents.form.argsPlaceholder')}
              onChange={(e) => setForm((f) => ({ ...f, argsText: e.target.value }))}
              spellCheck={false}
            />
            <div className="ext-agent-field-hint">{t('externalAgents.form.argsHint')}</div>
          </div>
          <div className="ext-agent-field">
            <label htmlFor="ext-agent-form-env">{t('externalAgents.form.env')}</label>
            <textarea
              id="ext-agent-form-env"
              value={form.envText}
              placeholder={t('externalAgents.form.envPlaceholder')}
              onChange={(e) => setForm((f) => ({ ...f, envText: e.target.value }))}
              spellCheck={false}
            />
            <div className="ext-agent-field-hint">{t('externalAgents.form.envHint')}</div>
          </div>
          <div className="ext-agent-switch-row">
            <div className="ext-agent-switch-text">
              <div className="ext-agent-switch-label">{t('externalAgents.form.enabled')}</div>
            </div>
            <Switch
              on={form.enabled}
              onChange={(next) => setForm((f) => ({ ...f, enabled: next }))}
              label={t('externalAgents.form.enabled')}
            />
          </div>
          <div className="ext-agent-switch-row">
            <div className="ext-agent-switch-text">
              <div className="ext-agent-switch-label">{t('externalAgents.detail.autoApprove')}</div>
              <div className="ext-agent-field-hint">{t('externalAgents.detail.autoApproveHint')}</div>
            </div>
            <Switch
              on={form.autoApprove}
              onChange={(next) => setForm((f) => ({ ...f, autoApprove: next }))}
              label={t('externalAgents.detail.autoApprove')}
            />
          </div>
          {formErr && <div className="ext-agent-error" role="alert">{formErr}</div>}
          <div className="ext-agent-form-actions">
            <button type="button" className="btn" onClick={closeForm} disabled={saving}>
              {t('externalAgents.btn.cancel')}
            </button>
            <button type="button" className="btn primary" onClick={() => void submitForm()} disabled={saving}>
              {saving ? t('externalAgents.btn.saving') : t('externalAgents.btn.save')}
            </button>
          </div>
        </section>
      )}

      {/* —— 已检测 —— */}
      <section aria-label={t('externalAgents.sec.detected')}>
        <div className="ext-sec-label">{t('externalAgents.sec.detected')}</div>
        {loading && !hasAgents && (
          <div className="ext-agent-empty" role="status" aria-live="polite">{t('externalAgents.loading')}</div>
        )}
        {!loading && !hasAgents && !error && (
          <div className="ext-agent-empty">
            <span>{t('externalAgents.empty')}</span>
            <span>{t('externalAgents.emptyHint')}</span>
          </div>
        )}
        {hasAgents && (
          <div className="ext-agents-list">
            {agents.map((a) => {
              const isOpen = expanded[a.id] === true
              const busy = busyIds[a.id] === true || saving
              const meta = statusMetaOf(a)
              const copyKey = `cmd:${a.id}`
              const cmdLine = cmdLineOf(a)
              const envKeys = Object.keys(a.env ?? {})
              const unavailable = agentUnavailableReasonKey(a)
              return (
                <div key={a.id} className={`ext-agent-row${meta.status === 'error' || meta.status === 'auth_required' ? ' is-error' : ''}`} data-agent-id={a.id}>
                  <div className="ext-agent-row-main">
                    <AgentGlyph id={a.id} name={a.name} icon={a.icon} size={18} />
                    <div className="ext-agent-row-body">
                      <div className="ext-agent-row-id">
                        <span className="ext-agent-row-name">{a.name}</span>
                        <ExternalAgentBadge variant="pill" agentId={a.id} name={a.name} />
                        <span className="ext-agent-tag">
                          {a.source === 'custom' ? t('externalAgents.source.custom') : t('externalAgents.source.builtin')}
                        </span>
                        {a.version && <span className="ext-agent-version mono">v{a.version}</span>}
                      </div>
                      {a.description && <div className="ext-agent-row-desc">{a.description}</div>}
                    </div>
                    <div className="ext-agent-row-side">
                      <AgentStatusText agent={a} />
                      <Switch
                        on={a.enabled}
                        onChange={(next) => void patchAgent(a.id, { enabled: next })}
                        label={`${t('externalAgents.form.enabled')} · ${a.name}`}
                        disabled={busy}
                      />
                      <button
                        type="button"
                        className="ext-agent-iconbtn"
                        onClick={() => openEdit(a)}
                        aria-label={`${t('externalAgents.btn.edit')} · ${a.name}`}
                        title={t('externalAgents.btn.edit')}
                        disabled={busy}
                      >
                        <PencilIcon size={13} />
                      </button>
                      {a.source === 'custom' && (
                        <button
                          type="button"
                          className="ext-agent-iconbtn is-danger"
                          onClick={() => setPendingDelete(a)}
                          aria-label={`${t('externalAgents.btn.delete')} · ${a.name}`}
                          title={t('externalAgents.btn.delete')}
                          disabled={busy}
                        >
                          <TrashIcon size={13} />
                        </button>
                      )}
                      <button
                        type="button"
                        className="ext-agent-iconbtn"
                        onClick={() => setExpanded((m) => ({ ...m, [a.id]: !isOpen }))}
                        aria-expanded={isOpen}
                        aria-label={`${isOpen ? t('externalAgents.detail.collapse') : t('externalAgents.detail.expand')} · ${a.name}`}
                        title={isOpen ? t('externalAgents.detail.collapse') : t('externalAgents.detail.expand')}
                      >
                        {isOpen ? <ChevronDown size={13} /> : <ChevronRight size={13} />}
                      </button>
                    </div>
                  </div>

                  {/* 状态详情 / 登录提示：不折叠也可以看到（失败/需登录不能被藏进详情里）。 */}
                  {a.status_detail && (
                    <div className={`ext-agent-status-detail${meta.dot === 'warn' || meta.dot === 'error' ? ' is-warn' : ''}`}>
                      <span>{a.status_detail}</span>
                      {meta.status === 'auth_required' && (
                        <span className="ext-agent-status-hint">{t('externalAgents.action.login')}</span>
                      )}
                    </div>
                  )}

                  {isOpen && (
                    <div className="ext-agent-row-detail">
                      <div className="ext-agent-kv">
                        <span className="ext-agent-kv-label">{t('externalAgents.detail.command')}</span>
                        <div className="ext-agent-cmdline">
                          <code className="ext-agent-cmd">{cmdLine || '—'}</code>
                          <button
                            type="button"
                            className="ext-agent-detail-btn"
                            onClick={() => void copyCmd(copyKey, cmdLine)}
                            aria-label={t('externalAgents.btn.copyCommand')}
                            title={t('externalAgents.btn.copyCommand')}
                          >
                            {copiedKey === copyKey ? <CheckCircleIcon size={12} /> : <CopyIcon size={12} />}
                            <span>{copiedKey === copyKey ? t('externalAgents.btn.copied') : t('externalAgents.btn.copyCommand')}</span>
                          </button>
                        </div>
                      </div>
                      <div className="ext-agent-kv">
                        <span className="ext-agent-kv-label">{t('externalAgents.detail.args')}</span>
                        <span className="ext-agent-kv-value mono">{a.args.length ? a.args.join(' ') : t('externalAgents.detail.none')}</span>
                      </div>
                      <div className="ext-agent-kv">
                        <span className="ext-agent-kv-label">{t('externalAgents.detail.env')}</span>
                        <span className="ext-agent-kv-value mono">
                          {envKeys.length ? envKeys.join(', ') : t('externalAgents.detail.none')}
                        </span>
                      </div>
                      {a.installed === false && (
                        <div className="ext-agent-kv">
                          <span className="ext-agent-kv-label">{t('externalAgents.detail.install')}</span>
                          <span className="ext-agent-kv-value">{t('externalAgents.action.install')}</span>
                        </div>
                      )}
                      {unavailable && !a.enabled && (
                        <div className="ext-agent-kv">
                          <span className="ext-agent-kv-label">{t('externalAgents.detail.next')}</span>
                          <span className="ext-agent-kv-value">{t(meta.actionKey)}</span>
                        </div>
                      )}
                      <div className="ext-agent-switch-row">
                        <div className="ext-agent-switch-text">
                          <div className="ext-agent-switch-label">{t('externalAgents.detail.autoApprove')}</div>
                          <div className="ext-agent-field-hint">{t('externalAgents.detail.autoApproveHint')}</div>
                        </div>
                        <Switch
                          on={a.auto_approve === true}
                          onChange={(next) => void patchAgent(a.id, { auto_approve: next })}
                          label={`${t('externalAgents.detail.autoApprove')} · ${a.name}`}
                          disabled={busy}
                        />
                      </div>
                    </div>
                  )}
                </div>
              )
            })}
          </div>
        )}
      </section>

      <div className="ext-agent-footnote">{t('externalAgents.footnote')}</div>

      {pendingDelete && (
        <ConfirmModal
          title={t('externalAgents.delete.title')}
          message={t('externalAgents.delete.message').replace('{name}', pendingDelete.name)}
          confirmLabel={t('externalAgents.delete.confirm')}
          cancelLabel={t('externalAgents.btn.cancel')}
          danger
          onConfirm={() => void confirmDelete()}
          onCancel={() => {
            if (!deleting) setPendingDelete(null)
          }}
        />
      )}
    </div>
  )
}

export default ExternalAgentsTab
