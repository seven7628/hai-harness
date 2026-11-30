import { useMemo } from 'react'
import { useAppStore, titleKey } from '../../store/useAppStore'
import { useT } from '../../i18n'

/**
 * 「Ask HAI」的目标选择：用哪个会话来聊这个产物。
 *
 * 为什么是选择器而不是自动跳转：产物**不是**只能绑一个会话。用户可能在 Session1 里打开
 * 一个别的会话做出来的产物，点 Ask HAI 是为了"就这个产物问一句"，不是让应用把他从正在
 * 写的会话里带走（2026-12 用户报「自动给我跳到该产物绑定的 session」「也没看到多个选项」）。
 *
 * 四个选项对应四种去处：
 *   · 就在当前会话问 —— 不动会话，把产物引用插进当前草稿（quote 通道，只插草稿不代发）；
 *   · 新建会话（基于项目）—— 在产物所在项目里开会话，并让它接手产物的对话；
 *   · 原会话 —— 产出这个产物的那个会话；
 *   · 产物专属会话 —— registry 里这个产物自己的会话（没有就地建一个，**唯一绑定**：
 *     一个产物只有一条产物会话记录，不提供"基于产物再新建"）。
 *
 * 样式复用 `.editor-confirm*`（同一个"必须给个答复"的模态层级）：它的 backdrop 是
 * `inset:0` 的 fixed 覆盖层，原生产物视图会被 lib/uiOverlay 的 DOM 命中判定让开。
 */
export function AskTargetDialog() {
  const t = useT()
  const ask = useAppStore((s) => s.askTarget)
  const close = useAppStore((s) => s.closeAskTarget)
  const choose = useAppStore((s) => s.chooseAskTarget)
  const projects = useAppStore((s) => s.projects)
  const titleOverrides = useAppStore((s) => s.titleOverrides)
  const artifactSessions = useAppStore((s) => s.artifactSessions)
  const activeSessionId = useAppStore((s) => s.activeSessionId)
  const workspace = useAppStore((s) => s.workspace)
  const sessionTitle = useMemo(() => {
    const of = (path: string, id: string): string => {
      if (!id) return ''
      const ov = titleOverrides[titleKey(path, id)]
      if (ov) return ov
      const meta = projects.find((p) => p.path === path)?.sessions.find((x) => x.id === id)
      if (meta?.title) return meta.title
      return id.length > 12 ? `…${id.slice(-10)}` : id
    }
    return of
  }, [projects, titleOverrides])

  if (!ask) return null
  const currentName = sessionTitle(workspace ?? '', activeSessionId ?? '') || t('artifact.ask.thisSession')
  const ownerName = ask.ownerSession
    ? sessionTitle(ask.ownerWorkspace, ask.ownerSession) || ask.ownerSession
    : ''
  const artifactSession = artifactSessions.find((x) => x.artifactId === ask.artifactId)
  const artifactName = artifactSession?.sessionId
    ? sessionTitle(artifactSession.root, artifactSession.sessionId) || artifactSession.sessionId
    : ''
  const projectName = ask.project ? ask.project.split('/').filter(Boolean).pop() ?? ask.project : ''
  const run = (choice: Parameters<typeof choose>[0]) => void choose(choice)

  return (
    <div className="editor-confirm-backdrop" onClick={close}>
      <div
        className="editor-confirm ask-target"
        role="dialog"
        aria-modal="true"
        aria-label={t('artifact.ask.title')}
        onClick={(e) => e.stopPropagation()}
        onKeyDown={(e) => {
          if (e.key === 'Escape') {
            e.stopPropagation()
            close()
          }
        }}
      >
        <div className="editor-confirm-title">{t('artifact.ask.title')}</div>
        <div className="editor-confirm-file mono">{ask.title}</div>

        <div className="ask-target-list" role="menu">
          <button className="ask-target-opt" role="menuitem" data-choice="current" onClick={() => run('current')}>
            <span className="ask-target-label">{t('artifact.ask.current')}</span>
            <span className="ask-target-hint">
              {t('artifact.ask.currentHint').replace('{name}', currentName)}
            </span>
          </button>
          <button
            className="ask-target-opt"
            role="menuitem"
            data-choice="new-project"
            disabled={!ask.project}
            onClick={() => run('new-project')}
          >
            <span className="ask-target-label">
              {t('artifact.ask.new')}
              {projectName ? <span className="ask-target-name">{projectName}</span> : null}
            </span>
            <span className="ask-target-hint">
              {ask.project ? t('artifact.ask.newHint') : t('artifact.ask.noProject')}
            </span>
          </button>
          <button
            className="ask-target-opt"
            role="menuitem"
            data-choice="owner"
            disabled={!ask.ownerSession || !ask.ownerWorkspace}
            onClick={() => run('owner')}
          >
            <span className="ask-target-label">
              {t('artifact.ask.owner')}
              {ownerName ? <span className="ask-target-name">{ownerName}</span> : null}
            </span>
            <span className="ask-target-hint">
              {ask.ownerSession ? t('artifact.ask.ownerHint') : t('artifact.ask.ownerMissing')}
            </span>
          </button>
          <button className="ask-target-opt" role="menuitem" data-choice="artifact" onClick={() => run('artifact')}>
            <span className="ask-target-label">
              {t('artifact.ask.artifact')}
              {artifactName ? <span className="ask-target-name">{artifactName}</span> : null}
            </span>
            <span className="ask-target-hint">
              {artifactName ? t('artifact.ask.artifactHint') : t('artifact.ask.artifactCreate')}
            </span>
          </button>
        </div>

        <div className="editor-confirm-acts">
          <button className="editor-btn" onClick={close} autoFocus>
            {t('artifact.ask.cancel')}
          </button>
        </div>
      </div>
    </div>
  )
}
