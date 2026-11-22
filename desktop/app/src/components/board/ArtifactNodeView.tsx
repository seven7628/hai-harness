// 一个 ArtifactNode：Board 上的「产物卡片」（Phase 2A 只读 + P1-6 生命周期）。
//
// 为什么这里不自己实现拖动：拖动是**画布级**手势（pointer capture + rAF 合并 + 多选一起
// 移动），节点只上报起点。节点内部自己拖会让「选中多个一起拖」「拖到画布外继续跟手」
// 这两件事各写一遍，且每帧都写一次 React 历史。
//
// 生命周期（P1-6）：卡片是"这条引用现在还能不能用"的唯一可见处 ——
//   · 版本已回收 → 不再显示旧封面（静默显示旧画面比报错更误导），给「切到最新 / 移除节点」；
//   · 入口已失效 → 给「打开默认入口 / 选择画板」（用 bridge 回来的那一版画板清单）；
//   · 快照过期 → 给「刷新」（只重取封面/元数据，不改 board.json、不发布）。
// 三个角标都来自 store 的 artifactNodeHealth（不在这里发请求）：渲染可能每帧发生，
// 判定必须发生在"板加载 / 版本列表变化 / 发布 / 用户点刷新"这几个时刻。
import { memo, useEffect, useRef, useState } from 'react'
import { useT } from '../../i18n'
import { useOverlayOpen } from '../../lib/boardOverlay'
import { useMenuKeys } from './useMenuKeys'
import { useBoardStore } from '../../store/useBoardStore'
import { liveBadgeOf } from '../../lib/liveView'
import { useAppStore } from '../../store/useAppStore'
import {
  coverKeyFor,
  isFollowLatest,
  latestVersionOf,
  nodeHealthIssues,
  resolvedArtifactVersion,
  UNKNOWN_NODE_HEALTH,
  type ArtifactNode,
  type NodeHealthIssue,
} from '../../lib/board'

interface Props {
  node: ArtifactNode
  selected: boolean
  onPointerDown: (e: React.PointerEvent<HTMLDivElement>) => void
  /** 双击 = 进产物标签（Phase 2A 的 FocusView）。 */
  onOpen: () => void
}

/**
 * `memo`：拖一个节点时画布每帧重渲，其余 499 张卡片不该跟着重算。
 *
 * 生效的前提是父级给的 props 稳定（node / selected 是值，onPointerDown / onOpen 由
 * BoardCanvas 的按 id dispatcher 缓存）—— 每帧新建闭包会让 memo 直接失效。
 */
function ArtifactNodeView({ node, selected, onPointerDown, onOpen }: Props) {
  const t = useT()
  const { artifactId, version, entry } = node.artifact
  // follow latest（version=0）时，卡片上显示/取图的都是**解析后的**版本：
  //   · 直接拿 0 去拼缓存键会得到 `id@0` —— 那不是真实版本，永远取不到图；
  //   · 直接渲染 "v0" 会让用户以为产物只有第 0 版。
  // latest 来自产物列表（只带 latest，不花 IPC）；列表没拉到时退回健康检查带回来的
  // latest（同一份事实的另一个来源），未知才是 0 → 显示"等待最新版本"。
  const latest = useAppStore((s) => latestVersionOf(s.artifacts.items, artifactId))
  const meta = useBoardStore((s) => s.artifactNodeMeta[node.id])
  // 没查过 = 三个 unknown（不显示角标）：默认值放在这里，组件里就不用到处判 undefined。
  const health = useBoardStore((s) => s.artifactNodeHealth[node.id]) ?? UNKNOWN_NODE_HEALTH
  const busy = useBoardStore((s) => s.healthBusy[node.id]) === true
  const effectiveLatest = latest || meta?.latest || 0
  const following = isFollowLatest(node.artifact)
  const effective = resolvedArtifactVersion(node.artifact, effectiveLatest)
  const issues = nodeHealthIssues(health)
  // 版本被回收 = 卡片上那张图**不是**这条引用指向的那一版：宁可不显示，也不静默拿旧画面
  // 冒充当前状态（计划 §4.4「版本被回收显示占位」）。
  const pruned = health.version === 'pruned'
  // —— A1：LiveView 的节点态（计划 §9 的 live-active / loading / stale / pruned / error）——
  // 会话只认「当前 live 目标的这个节点」：同一块板上别的节点不该跟着亮 LIVE。
  const live = useBoardStore((s) => (s.live && s.live.target.nodeId === node.id ? s.live : undefined))
  const liveBadge = liveBadgeOf(live?.state)
  // 「打开中」：mounting/loading/reloading —— 双击要去抖，不许再发一次 enterLive。
  const liveOpening = liveBadge === 'opening'
  const liveActive = liveBadge === 'live'
  // 有新版本（Q2：别处发布了更新的一版，但**不自动跳**）：只有 pinned 节点需要提示
  //（follow latest 的 effective 自己会走）。
  const newerVersion = live?.error?.code === 'NEW_VERSION' && !following
    ? Math.floor(Number(live.error.message) || 0)
    : 0
  // 封面按 (id, effective version) 缓存：同一产物不同版本是两张图，不能混用。
  const coverKey = coverKeyFor(artifactId, effective)
  const cover = useBoardStore((s) => (coverKey ? s.covers[coverKey] : undefined))
  // 标题是产物自己的名字，文件名只是副信息：多页面产物里两个 index.html 靠它区分。
  const title = useAppStore((s) => s.artifacts.items.find((a) => a.id === artifactId)?.title ?? '')
  const file = entry.split('/').filter(Boolean).pop() || artifactId
  const label = title.trim() || file
  // 版本徽标的三态：固定 / 跟随（已解析到 effective）/ 跟随（还不知道 latest）。
  const versionText = !following
    ? t('bd.ver.pinned').replace('{n}', String(version))
    : effective > 0
      ? t('bd.ver.followWith').replace('{n}', String(effective))
      : t('bd.ver.followPending')
  // 封面三态：loading 骨架 / ok 图 / fail 说明。store 只缓存成功结果，失败不重试；
  // 这里等一次 loadCover 的 Promise 再判，避免把「还没回来」误报成「不可用」。
  const [coverState, setCoverState] = useState<'loading' | 'ok' | 'fail'>('loading')
  const [boardMenuOpen, setBoardMenuOpen] = useState(false)
  const menuRef = useRef<HTMLDivElement>(null)
  const menuBtnRef = useRef<HTMLButtonElement>(null)
  // K4/K5：选画板菜单是 role=menu —— 打开时画布不接管键盘，↑↓/Home/End/Esc 一套语义。
  useOverlayOpen(boardMenuOpen)
  const menuKeys = useMenuKeys({
    open: boardMenuOpen,
    menuRef,
    onClose: () => setBoardMenuOpen(false),
    triggerRef: menuBtnRef,
  })

  useEffect(() => {
    // 版本已回收：不取图（那一版没有封面可读），直接进占位分支。
    if (pruned) {
      setCoverState('fail')
      return
    }
    if (cover) {
      setCoverState('ok')
      return
    }
    // effective 未知（follow latest 但还没拿到 latest）时不发请求：那会打一次必然失败的
    // IPC，还会把失败写进 coverFailed 让之后的真请求不再重试。
    if (!coverKey) {
      setCoverState('loading')
      return
    }
    let alive = true
    setCoverState('loading')
    void useBoardStore.getState().loadCover(artifactId, effective).then(() => {
      if (!alive) return
      setCoverState(useBoardStore.getState().covers[coverKey] ? 'ok' : 'fail')
    })
    return () => { alive = false }
  }, [artifactId, effective, coverKey, cover, pruned])

  // 「选择画板」是节点内的小浮层（不是新的大菜单）：点外面收起，Esc 收起。
  useEffect(() => {
    if (!boardMenuOpen) return
    const onDown = (e: PointerEvent): void => {
      if (menuRef.current?.contains(e.target as Node)) return
      setBoardMenuOpen(false)
    }
    // Esc 收起：浮层在画布的世界层里，键盘用户不该被迫去点外面才关得掉。
    const onKey = (e: KeyboardEvent): void => {
      if (e.key === 'Escape') setBoardMenuOpen(false)
    }
    window.addEventListener('pointerdown', onDown, true)
    window.addEventListener('keydown', onKey)
    return () => {
      window.removeEventListener('pointerdown', onDown, true)
      window.removeEventListener('keydown', onKey)
    }
  }, [boardMenuOpen])

  /** 节点内的按钮都不许把 pointer 事件漏给画布（否则点一下就开始拖）。 */
  const swallow = (e: React.PointerEvent | React.MouseEvent): void => {
    e.stopPropagation()
  }

  const badge: Record<NodeHealthIssue, { text: string; hint: string }> = {
    pruned: { text: t('bd.health.pruned'), hint: t('bd.health.prunedHint') },
    entry: { text: t('bd.health.entry'), hint: t('bd.health.entryHint') },
    stale: { text: t('bd.health.stale'), hint: t('bd.health.staleHint') },
  }

  const defaultEntry = meta?.defaultEntry ?? ''
  const boards = meta?.boards ?? []
  const canSwitchLatest = pruned && (meta?.latest ?? 0) > 0 && (meta?.latest ?? 0) !== version

  return (
    <div
      className={`board-node${selected ? ' is-selected' : ''}${following ? ' is-following' : ''}${issues.length ? ' has-health' : ''}${pruned ? ' is-pruned' : ''}${liveActive ? ' is-live' : ''}${liveOpening ? ' is-loading' : ''}${liveBadge === 'crashed' ? ' is-error' : ''}`}
      style={{ left: node.frame.x, top: node.frame.y, width: node.frame.w, height: node.frame.h }}
      data-board-node-id={node.id}
      data-artifact-id={artifactId}
      // 线上/文档里的原始引用（0 = follow latest）：既有 e2e 断言的是这个值。
      data-artifact-version={version}
      data-artifact-effective-version={effective || undefined}
      data-board-follow-latest={following ? '1' : undefined}
      // 测试钩子：`pruned` / `entry` / `stale`（空格分隔），健康时就是 `ok` ——
      // e2e 既要能断言"出了角标"，也要能断言"没有误报"。
      data-board-node-health={issues.length ? issues.join(' ') : 'ok'}
      data-board-node-busy={busy ? '1' : undefined}
      // A1：节点上的会话态（live / opening / stale / pruned / crashed）。e2e 的 L1/L5/L7
      // 直接读它；没有会话时不写（= 没进过 LiveView 的普通卡片）。
      data-live-state={live?.state}
      data-board-node-live={liveActive ? '1' : undefined}
      data-board-node-newer={newerVersion > 0 ? newerVersion : undefined}
      data-node-kind="artifact"
      // P2-12 K3：根不再是 role=button —— 卡片里已经有「刷新 / 切到最新 / 移除 / 选择画板」
      // 这些真按钮，再套一层 button 是嵌套可交互元素（屏幕阅读器会把子按钮读成按钮里的
      // 文字）。根是 group（可聚焦、可整体朗读），「打开」交给卡头的真 <button>。
      role="group"
      tabIndex={0}
      aria-label={`${label} · ${versionText}${issues.length ? ` · ${issues.map((i) => badge[i].text).join(' / ')}` : ''}`}
      aria-busy={busy || liveOpening || undefined}
      // §9：live-active 读成「当前」；pruned 读成「不可用但仍可聚焦读原因」。
      {...(liveActive ? { 'aria-current': true as const } : {})}
      {...(pruned ? { 'aria-disabled': true as const } : {})}
      title={`${entry || artifactId}\n${t('bd.node.open')}`}
      onPointerDown={onPointerDown}
      // 焦点即选中（K1）：Tab 到卡片 = 告诉屏幕阅读器「当前对象是它」，也让随后的
      // Delete / 方向键有明确目标。只读选区，不进历史。
      //
      // 但焦点事件有两个来源不能当成「用户选了这个节点」，否则多选会被收拢成单选：
      //   · 卡片里的按钮拿到焦点（onFocus 会冒泡上来）：子按钮不该改选区；
      //   · 卡片已经在选区里（Shift 追加 / 多选里点其中一个 / 整组拖动）：保持整组。
      // 这里读 store 的实时选区而不是 `selected` prop —— 鼠标按下到焦点事件是同一个
      // 任务，React 还没重渲，prop 可能是旧的（Shift 刚追加的那个 id 会读不到）。
      onFocus={(e) => {
        if (e.target !== e.currentTarget) return
        const st = useBoardStore.getState()
        if (st.selection.includes(node.id)) return
        st.select(node.id)
      }}
      onDoubleClick={(e) => {
        e.stopPropagation()
        onOpen()
      }}
      onKeyDown={(e) => {
        // K3：卡片里的按钮（打开 / 刷新 / 切到最新 / 移除 / 选择画板）自己就是键盘目标 ——
        // 回车 = 按下按钮、空格 = 点击按钮。根的 Enter/Space/Delete 只在焦点**就是根**
        // 时生效，否则 Tab 到「刷新」按空格会变成选中整张卡片，按钮永远点不动。
        if (e.target !== e.currentTarget) return
        // 键盘用户不用双击：Enter 就是「打开」，Shift+Enter 是「追加选中」。
        if (e.key === 'Enter') {
          e.preventDefault()
          e.stopPropagation()
          if (e.shiftKey) useBoardStore.getState().select(node.id, true)
          else onOpen()
          return
        }
        if (e.key === ' ') {
          // 空格 = 切换选中。stopPropagation 让画布的「空格抓手」收不到这一下。
          e.preventDefault()
          e.stopPropagation()
          useBoardStore.getState().select(node.id, true)
          return
        }
        if (e.key === 'Delete' || e.key === 'Backspace') {
          e.preventDefault()
          e.stopPropagation()
          const st = useBoardStore.getState()
          st.removeNodes(st.selection.includes(node.id) ? st.selection : [node.id])
        }
      }}
    >
      <div className="board-node-head">
        {/* 卡头 = 真按钮（K3）：点它打开产物，键盘 Enter/Space 也走这里。 */}
        <button
          type="button"
          className="board-node-open board-node-label"
          data-board-node-open="1"
          title={entry || artifactId}
          aria-label={`${t('bd.node.openBtn')}：${label}`}
          onPointerDown={swallow}
          onDoubleClick={swallow}
          onClick={(e) => {
            e.stopPropagation()
            onOpen()
          }}
        >
          {label}
        </button>
        {issues.length ? (
          <button
            type="button"
            className="board-node-refresh"
            data-board-node-refresh="1"
            aria-label={busy ? t('bd.health.refreshing') : t('bd.health.refresh')}
            title={t('bd.health.refresh')}
            disabled={busy}
            onPointerDown={swallow}
            onDoubleClick={swallow}
            onClick={(e) => {
              e.stopPropagation()
              void useBoardStore.getState().refreshNode(node.id)
            }}
          >
            {busy ? <span className="board-node-spin" aria-hidden="true" /> : '↻'}
          </button>
        ) : null}
        {liveOpening ? <span className="board-node-spin" aria-hidden="true" data-board-node-spin="1" /> : null}
        <span
          className={`board-node-ver${following ? ' is-follow' : ''}`}
          data-board-node-version-label={versionText}
        >
          {versionText}
        </span>
      </div>
      <div className="board-node-shot">
        {pruned ? (
          <div className="board-node-shot-empty is-bad" data-board-node-placeholder="pruned">
            <span className="board-node-shot-entry">{entry || artifactId}</span>
            <span className="board-node-shot-note">{t('bd.health.prunedHint')}</span>
          </div>
        ) : coverState === 'ok' && cover ? (
          <img src={cover} alt="" draggable={false} />
        ) : coverState === 'loading' ? (
          <div className="board-node-shot-skeleton" aria-hidden="true">
            <span /><span />
          </div>
        ) : (
          <div className="board-node-shot-empty">
            <span className="board-node-shot-entry">{entry || artifactId}</span>
            <span className="board-node-shot-note">{t('bd.node.coverFail')}</span>
          </div>
        )}
        {liveBadge === 'live' || liveBadge === 'opening' ? (
          // 左上「● LIVE」胶囊（打开中换文案、不呼吸）。不吃 pointer：拖动/双击照旧。
          <span
            className={`board-node-live${liveOpening ? ' is-opening' : ''}`}
            data-board-node-live-badge={liveBadge}
          >
            {liveOpening ? null : <span className="board-node-live-dot" aria-hidden="true" />}
            {liveOpening ? t('bd.live.opening') : t('bd.live.badge')}
          </span>
        ) : null}
        {liveBadge === 'crashed' ? (
          <div className="board-node-error-line" role="alert" data-board-node-live-error="1">
            {t('bd.live.crashedTitle')}
          </div>
        ) : null}
        {newerVersion > 0 ? (
          <div className="board-node-badges" role="group" aria-label={t('bd.health.aria')}>
            <span className="board-node-badge is-newer" data-board-node-newer-badge="1">
              {t('bd.live.newVersion').replace('{v}', String(newerVersion))}
            </span>
          </div>
        ) : null}
        {issues.length ? (
          <div className="board-node-badges" role="group" aria-label={t('bd.health.aria')}>
            {issues.map((issue) => (
              <span key={issue} className={`board-node-badge is-${issue}`} title={badge[issue].hint}>
                {badge[issue].text}
              </span>
            ))}
          </div>
        ) : null}
      </div>
      {issues.length ? (
        <div className="board-node-acts" role="group" aria-label={t('bd.health.aria')} onPointerDown={swallow}>
          {pruned ? (
            <>
              {canSwitchLatest ? (
                <button
                  type="button"
                  className="board-node-act is-primary"
                  data-board-node-switch-latest="1"
                  onClick={(e) => {
                    e.stopPropagation()
                    useBoardStore.getState().pinNodeToLatest(node.id)
                  }}
                >
                  {t('bd.health.switchLatest')}
                </button>
              ) : null}
              <button
                type="button"
                className="board-node-act is-danger"
                data-board-node-remove="1"
                onClick={(e) => {
                  e.stopPropagation()
                  useBoardStore.getState().removeNodes([node.id])
                }}
              >
                {t('bd.health.removeNode')}
              </button>
            </>
          ) : null}
          {health.entry === 'missing' ? (
            <>
              <button
                type="button"
                className="board-node-act is-primary"
                data-board-node-open-default="1"
                disabled={!defaultEntry}
                onClick={(e) => {
                  e.stopPropagation()
                  useBoardStore.getState().focusNode(node.id, { entry: defaultEntry })
                }}
              >
                {t('bd.health.openDefault')}
              </button>
              <div className="board-node-boardpick" ref={menuRef}>
                <button
                  ref={menuBtnRef}
                  type="button"
                  className="board-node-act"
                  data-board-node-choose-board="1"
                  aria-haspopup="menu"
                  aria-expanded={boardMenuOpen}
                  disabled={boards.length === 0}
                  title={boards.length === 0 ? t('bd.health.noBoard') : t('bd.health.chooseBoard')}
                  onClick={(e) => {
                    e.stopPropagation()
                    setBoardMenuOpen((v) => !v)
                  }}
                >
                  {t('bd.health.chooseBoard')}
                </button>
                {boardMenuOpen ? (
                  <div
                    className="board-node-boardlist"
                    role="menu"
                    aria-label={t('bd.health.chooseBoard')}
                    onKeyDown={menuKeys.onKeyDown}
                  >
                    {boards.map((b) => (
                      <button
                        key={b.id}
                        type="button"
                        className={`board-node-boardrow${b.entry === entry ? ' on' : ''}`}
                        role="menuitem"
                        data-board-node-board-entry={b.entry}
                        title={b.entry}
                        onClick={(e) => {
                          e.stopPropagation()
                          setBoardMenuOpen(false)
                          // 换板 = 改文档（进历史、走正常保存）+ 立刻打开这一块：
                          // 只改不打开，用户还得再点一次才能确认选对了。
                          useBoardStore.getState().setNodeEntry(node.id, b.entry)
                          useBoardStore.getState().focusNode(node.id, { entry: b.entry })
                        }}
                      >
                        <span className="board-node-boardname">{b.title || b.id}</span>
                        <span className="board-node-boardfile">{b.entry.split('/').pop() || b.entry}</span>
                      </button>
                    ))}
                  </div>
                ) : null}
              </div>
            </>
          ) : null}
          {health.cover === 'stale' ? (
            <button
              type="button"
              className="board-node-act"
              data-board-node-refresh-cover="1"
              disabled={busy}
              onClick={(e) => {
                e.stopPropagation()
                void useBoardStore.getState().refreshNode(node.id)
              }}
            >
              {busy ? t('bd.health.refreshing') : t('bd.health.refresh')}
            </button>
          ) : null}
        </div>
      ) : null}
    </div>
  )
}

export default memo(ArtifactNodeView)
