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
import { memo, useEffect, useMemo, useRef, useState } from 'react'
import { useT } from '../../i18n'
import { useOverlayOpen } from '../../lib/boardOverlay'
import { useMenuKeys } from './useMenuKeys'
import { useBoardStore } from '../../store/useBoardStore'
import { liveBadgeOf } from '../../lib/liveView'
import { canvasLiveHintsZoom, canvasLiveReasonKey, type CanvasLiveBadge } from '../../lib/canvasLive'
import { useAppStore } from '../../store/useAppStore'
import {
  coverKeyFor,
  deviceNameOf,
  effectiveArtifactViewport,
  isFollowLatest,
  latestVersionOf,
  nodeHealthIssues,
  resolvedArtifactVersion,
  snapshotKeyFor,
  UNKNOWN_NODE_HEALTH,
  viewportSizeInfo,
  type ArtifactNode,
  type NodeHealthIssue,
} from '../../lib/board'
import { useSnapshotScheme } from '../../lib/boardSnapshotScheme'
import { variantChipText } from '../../lib/variantGroup'
import { boardNodeState, nodeStateAlert, nodeStateAttributes, nodeStateBusy, nodeStateChipKey } from '../../lib/nodeState'
import DeviceMenu from './DeviceMenu'

/** 卡头一行放得下「标题 + 版本 + 尺寸 + 取景」的最小宽度（世界 px）。 */
const FIT_BADGE_MIN_W = 300

interface Props {
  node: ArtifactNode
  selected: boolean
  onPointerDown: (e: React.PointerEvent<HTMLDivElement>) => void
  /** 双击卡头 = 进产物标签（Phase 2A 的 FocusView）。 */
  onOpen: () => void
  /** 双击页面区 = 回到 100% 并热切换（P1-C1，§3.1.5 第 2 条）。 */
  onLive: () => void
  /** 对比模式（P2-A）：这个节点属于正在对比的组（保留原样，其余降 30%）。 */
  compareMember?: boolean
  /** 对比条 hover 到的高亮目标。 */
  compareHover?: boolean
}

/**
 * `memo`：拖一个节点时画布每帧重渲，其余 499 张卡片不该跟着重算。
 *
 * 生效的前提是父级给的 props 稳定（node / selected 是值，onPointerDown / onOpen 由
 * BoardCanvas 的按 id dispatcher 缓存）—— 每帧新建闭包会让 memo 直接失效。
 */
function ArtifactNodeView({ node, selected, onPointerDown, onOpen, onLive, compareMember = false, compareHover = false }: Props) {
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
  // —— P1-C1：画布内 hot live 的节点态 ——
  //
  // 两个 selector 都只返回**字符串**：`canvasLive.rect` 是 30Hz 的诊断字段，把它带进
  // 组件会让 500 张卡片在每次平移时全部重渲（与 moveNode 的纪律同一条）。
  // 注意：本层的 ready/live 与 `liveView.ts` 的 LiveView 会话（上面那三个）是**两套**，
  // 徽标只认本层（P1-B 验收里的注意事项）。
  const canvasLiveState = useBoardStore((s) => (s.canvasLive.nodeId === node.id ? s.canvasLive.state : 'idle'))
  const canvasLiveReason = useBoardStore((s) => (s.canvasLive.nodeId === node.id ? s.canvasLive.reason : 'idle'))
  const canvasLiveTarget = canvasLiveState !== 'idle'
  // 四态角标（计划 §3.4.3）：hidden 也算"已降级"（视图还在，但此刻看不见）。
  const canvasBadge: CanvasLiveBadge = canvasLiveState === 'live'
    ? 'live'
    : canvasLiveState === 'mounting'
      ? 'mounting'
      : canvasLiveState === 'degraded' || canvasLiveState === 'hidden' || canvasLiveState === 'closed'
        ? 'degraded'
        : 'snapshot'
  // 画布设计会话（P1-D1）：只读两个原始值（订阅对象会让 500 张卡片跟着改稿重渲）。
  const canvasDesignNode = useAppStore((s) => s.canvasDesign.nodeId)
  const canvasDesignState = useAppStore((s) => s.canvasDesign.state)
  const canvasDesignHere = canvasDesignNode === node.id && canvasDesignState !== 'idle'
  const canvasHintZoom = canvasBadge === 'snapshot' && canvasLiveHintsZoom(canvasLiveReason)
  const canvasBadgeText = t(`bd.canvasLive.badge.${canvasBadge}`)
  const canvasReasonText = t(`bd.canvasLive.reason.${canvasLiveReasonKey(canvasLiveReason)}`)
  // 「打开中」：mounting/loading/reloading —— 双击要去抖，不许再发一次 enterLive。
  const liveOpening = liveBadge === 'opening'
  const liveActive = liveBadge === 'live'
  // 有新版本（Q2：别处发布了更新的一版，但**不自动跳**）：只有 pinned 节点需要提示
  //（follow latest 的 effective 自己会走）。
  const newerVersion = live?.error?.code === 'NEW_VERSION' && !following
    ? Math.floor(Number(live.error.message) || 0)
    : 0
  // —— 整页快照（P0-C1）——
  //
  // 节点显示的是**整页**图，不是 640×400 的封面：cover 只在快照失败时兜底。
  //   · viewport 是页面按多宽渲染（显式视图；旧文档 = frame 尺寸），frame 只决定卡片多大；
  //   · 键里带 effective version + 视口 + 配色：换版本/换预设/换主题都落新键，旧图不串；
  //   · effective=0（follow latest 但还不知道 latest）时 snapshotKey=''，不发请求。
  const scheme = useSnapshotScheme()
  // frame 拖动时每帧都是新对象，只认尺寸；artifact.viewport 的引用在未编辑时稳定。
  const { w: frameW, h: frameH } = node.frame
  const viewport = useMemo(
    () => effectiveArtifactViewport(node.artifact.viewport, { w: frameW, h: frameH }),
    [node.artifact.viewport, frameW, frameH],
  )
  const snapshotKey = snapshotKeyFor({ artifactId, version: effective, entry, viewport, scheme })
  const snapshot = useBoardStore((s) => (snapshotKey ? s.snapshots[snapshotKey] : undefined))
  const snapshotError = useBoardStore((s) => (snapshotKey ? s.snapshotErrors[snapshotKey] : undefined))
  // 头部尺寸信息（计划 §3.1.2）：宽 = viewport.w，高 = **documentHeight**（不是 frame.h、
  // 也不是 viewport.h）；快照还没回来时退回设计视口高，且不写「整页」。
  const sizeInfo = viewportSizeInfo(viewport, snapshot?.documentHeight)
  const deviceName = deviceNameOf(viewport) || t('bd.device.custom')
  // 例：`iPhone 16 · 393×3000 · 整页`（不含 frame 尺寸 —— 用户关心的是页面多宽）。
  const sizeText = `${deviceName} · ${sizeInfo.w}×${sizeInfo.h}${sizeInfo.fullPage ? ` · ${t('bd.fit.fullPage')}` : ''}`
  const fitText = t(`bd.fit.${viewport.fit}`)
  // 给 DeviceMenu 的 ids 只在 id 变化时换引用（否则菜单里的 useMemo 每帧重算一遍）。
  const deviceIds = useMemo(() => [node.id], [node.id])
  const [snapshotState, setSnapshotState] = useState<'loading' | 'ok' | 'fail'>('loading')
  // 渲染判据以"缓存里有图"为准：store 先落图、effect 再改 state，中间那一帧不该闪骨架。
  const shotState = snapshot ? 'ok' : snapshotState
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
  // —— P0-F1 装饰轴的两个**本地**事实 ——
  // 悬停不进 store（那是每帧都可能变的一次性事实）；焦点也不进文档历史（只影响这一张卡）。
  // 只订阅 `selection.length` 这一个数字：多选修饰位要它，订阅整个数组会让每次框选重渲 500 张卡。
  const [hovered, setHovered] = useState(false)
  const [focused, setFocused] = useState(false)
  const selectionLength = useBoardStore((s) => s.selection.length)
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

  // 快照三态：loading 骨架 / ok 整页图 / fail（兜底封面 + 「快照失败」）。
  // store 只缓存成功结果与失败原因；失败不自动重试，否则一个坏页面会每帧打一次 IPC。
  useEffect(() => {
    // 版本已回收：那一版没有图可读，直接进占位分支（不发任何请求）。
    if (pruned) {
      setSnapshotState('fail')
      return
    }
    if (snapshot) {
      setSnapshotState('ok')
      return
    }
    // effective 未知（follow latest 但还没拿到 latest）时不发请求：必然失败的那次请求
    // 会把失败记到一个将来不会用到的键上，还会让用户看到假的「快照失败」。
    if (!snapshotKey) {
      setSnapshotState('loading')
      return
    }
    // 失败过就不再自动重试（刷新按钮会清掉这一项）；避免失败/请求的无限循环。
    if (snapshotError) {
      setSnapshotState('fail')
      return
    }
    let alive = true
    setSnapshotState('loading')
    void useBoardStore.getState().loadSnapshot({
      artifactId,
      version: effective,
      entry,
      viewport,
      scheme,
    }).then((snap) => {
      if (!alive) return
      setSnapshotState(snap ? 'ok' : 'fail')
    })
    return () => { alive = false }
  }, [artifactId, effective, entry, snapshotKey, snapshot, snapshotError, pruned, viewport, scheme])

  // 第一张整页图回来后把"仍是自动首帧"的节点调成整页比例（store 里判据 + 不改手缩过的）。
  // 放在 effect 而不是 load 的回调里：命中缓存时也要生效（例如关板重开后）。
  useEffect(() => {
    if (!snapshot || !snapshot.documentHeight) return
    useBoardStore.getState().applyInitialSnapshotAspect(node.id, snapshot.documentHeight)
  }, [node.id, snapshot])

  // 封面兜底：**只在快照失败后**才取。以前每个节点都取一张 640×400 缩略图，现在它只是
  // 坏页面的证据（用户至少能看到"这条引用当时长什么样"），不能抢整页图的带宽。
  useEffect(() => {
    if (pruned || snapshotState !== 'fail') return
    if (cover) {
      setCoverState('ok')
      return
    }
    // effective 未知时没有封面可读：保持 loading，等 latest 到了这条 effect 会重跑。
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
  }, [artifactId, effective, coverKey, cover, pruned, snapshotState])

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

  // —— 状态轴（P0-F1）——
  //
  // 17 个基态 / 3 个装饰的裁决全在 `lib/nodeState.ts`（纯函数，逐格有测试）；这里只负责
  // 把**当前已有的数据源**喂进去，再把结论展开成 data-* 与 a11y 属性。组件里不再有第二份
  // "什么算坏 / 什么该红"的判断，否则样式与 e2e 迟早各说一套。
  //
  // 两个映射值得单独说：
  //   · 快照失败算不算 error 看**有没有兜底封面**：封面还在 = 占位画面（placeholder），
  //     封面也没了 = 真错误（error）。`coverState==='loading'` 时按"可能有"处理，
  //     否则每次快照失败都会先红一下再变回来。
  //   · `pruned` 的版本已回收：既没有画面也不该去取图，一律按 fail 喂给判定层
  //     （health=pruned 本身就会压过任何渲染态 → version-gone）。
  const nodeState = boardNodeState({
    version: health.version,
    entry: health.entry,
    cover: health.cover,
    newerVersion,
    snapshot: pruned ? 'fail' : shotState,
    hasFallback: !pruned && coverState !== 'fail',
    liveState: live?.state ?? null,
    canvasLiveState,
    canvasDesignState: canvasDesignHere ? canvasDesignState : null,
    selected,
    hover: hovered,
    focused,
    multi: selected && selectionLength > 1,
  })
  // 状态胶囊：只有"现有骨架/角标/徽标说不清"的基态才出（见 nodeStateChipKey）。
  // 文案同时进 aria-label：屏幕阅读器聚焦卡片时就能听到状态，不必去旁边找徽标。
  const stateChipKey = nodeStateChipKey(nodeState.state)
  const stateChipText = stateChipKey ? t(stateChipKey) : ''
  const nodeAriaLabel = `${label} · ${versionText}${issues.length ? ` · ${issues.map((i) => badge[i].text).join(' / ')}` : ''}${stateChipText ? ` · ${stateChipText}` : ''}`

  return (
    <div
      className={`board-node${selected ? ' is-selected' : ''}${following ? ' is-following' : ''}${issues.length ? ' has-health' : ''}${pruned ? ' is-pruned' : ''}${liveActive ? ' is-live' : ''}${liveOpening ? ' is-loading' : ''}${liveBadge === 'crashed' ? ' is-error' : ''}${canvasBadge === 'live' ? ' is-canvas-live' : ''}`}
      // P0-F1：状态轴契约（data-state / data-render-mode / data-activity / data-health /
      // data-decoration / data-multi）。只由 lib/nodeState 拼，组件与 e2e 共用一份。
      // 旧的 class（is-selected / is-pruned / has-health …）与 data-board-* 全部保留：
      // 既有样式与原生 e2e 断言靠它们，删掉等于把所有回归都变成"选择器找不到"。
      {...nodeStateAttributes(nodeState)}
      style={{ left: node.frame.x, top: node.frame.y, width: node.frame.w, height: node.frame.h }}
      data-board-node-id={node.id}
      data-board-compare-member={compareMember ? '1' : undefined}
      data-board-compare-hover={compareHover ? '1' : undefined}
      data-artifact-id={artifactId}
      // 线上/文档里的原始引用（0 = follow latest）：既有 e2e 断言的是这个值。
      data-artifact-version={version}
      data-artifact-effective-version={effective || undefined}
      data-board-follow-latest={following ? '1' : undefined}
      // 测试钩子：`pruned` / `entry` / `stale`（空格分隔），健康时就是 `ok` ——
      // e2e 既要能断言"出了角标"，也要能断言"没有误报"。
      data-board-node-health={issues.length ? issues.join(' ') : 'ok'}
      // 画面来源：e2e 用它断言"整页图 / 骨架 / 兜底封面 / 版本已回收"四态，
      // 不用去猜 <img> 的 naturalWidth（那种断言在 Retina 下不稳）。
      data-board-node-snapshot={pruned ? 'pruned' : shotState}
      data-board-node-busy={busy ? '1' : undefined}
      // A1：节点上的会话态（live / opening / stale / pruned / crashed）。e2e 的 L1/L5/L7
      // 直接读它；没有会话时不写（= 没进过 LiveView 的普通卡片）。
      data-live-state={live?.state}
      // P1-C1：画布内 live 的可见状态（快照 / 挂载中 / LIVE / 已降级）+ 原因。
      // 非目标节点写 `snapshot`（它本来就该是快照，不是降级）。
      data-canvas-live={canvasBadge}
      data-canvas-live-reason={canvasLiveReason}
      data-canvas-live-target={canvasLiveTarget ? '1' : undefined}
      data-board-node-live={liveActive ? '1' : undefined}
      data-board-node-newer={newerVersion > 0 ? newerVersion : undefined}
      data-node-kind="artifact"
      // P0-C2：尺寸信息与取景方式（e2e / CSS 都读这两个）——
      // size 是高 = documentHeight 的那两个数，不是 frame 尺寸。
      data-board-node-size={`${sizeInfo.w}x${sizeInfo.h}`}
      data-board-node-fit={viewport.fit}
      // P2-12 K3：根不再是 role=button —— 卡片里已经有「刷新 / 切到最新 / 移除 / 选择画板」
      // 这些真按钮，再套一层 button 是嵌套可交互元素（屏幕阅读器会把子按钮读成按钮里的
      // 文字）。根是 group（可聚焦、可整体朗读），「打开」交给卡头的真 <button>。
      role="group"
      tabIndex={0}
      aria-label={nodeAriaLabel}
      // P0-F1 a11y：正在取画面 / 生成 / 发布 = busy（§3.4.3 的 a11y 列）。
      // 原有的 busy（健康刷新在途）与 liveOpening 继续叠加，语义一致。
      aria-busy={busy || liveOpening || nodeStateBusy(nodeState) || undefined}
      // §9：live-active 或选中都读成「当前」；pruned 读成「不可用但仍可聚焦读原因」。
      // 不用 aria-selected：根节点是 role=group，ARIA 不允许 group 带 aria-selected
      // （axe aria-allowed-attr）；aria-current 是全局属性，且与「画布上的当前对象」语义一致。
      {...(liveActive || selected ? { 'aria-current': true as const } : {})}
      {...(pruned || nodeState.health === 'read-only' ? { 'aria-disabled': true as const } : {})}
      title={`${entry || artifactId}\n${t('bd.node.open')}`}
      onPointerDown={onPointerDown}
      // 装饰轴：hover / focus 只改这一张卡的属性，不进 store、不进历史。
      // 用 enter/leave 而不是 over/out：指针捕获期间（拖动中）不该在几百张卡之间来回抖。
      onPointerEnter={() => setHovered(true)}
      onPointerLeave={() => setHovered(false)}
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
        // 装饰轴 focused：只认**键盘可见**焦点（`:focus-visible`），鼠标点进来不画焦点环
        // —— 与 CSS 的 `:focus-visible` 同一判据，否则鼠标点一下会同时出现选中环与焦点环。
        setFocused((e.currentTarget as HTMLElement).matches?.(':focus-visible') ?? true)
        const st = useBoardStore.getState()
        if (st.selection.includes(node.id)) return
        st.select(node.id)
      }}
      onBlur={(e) => {
        if (e.target !== e.currentTarget) return
        setFocused(false)
      }}
      onDoubleClick={(e) => {
        e.stopPropagation()
        // §3.6.1：双击**页面区**= 回到 100% 并热切换；双击卡头仍是打开产物（FocusView）。
        // 判据用事件目标而不是坐标：卡头/描边/手柄都是 DOM，天然分得开。
        const el = e.target as HTMLElement | null
        if (el?.closest?.('.board-node-shot')) onLive()
        else onOpen()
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
        {/* P1-C1 角标：只有**当前 live 目标**才显示（其它卡片一律快照，全都标一遍是噪音）。
            四态：快照 / 挂载中… / LIVE / 已降级；`title` 永远带原因（I11）。 */}
        {canvasLiveTarget ? (
          <span
            className={`board-node-canvas-live is-${canvasBadge}`}
            data-canvas-live-badge={canvasBadge}
            title={canvasReasonText}
            role="status"
          >
            {canvasBadgeText}
          </span>
        ) : null}
        {/* 画布内设计入口（P1-D1）：只在**这个节点已经 live** 时出现 —— 设计模式要往
            原生视图里注入 Inspector，没有视图就没有可设计的东西（不是"先开面板再挂视图"）。
            设计会话开着时按钮变成"退出设计"（再点一次 = 收起），与选区条同一个动作。 */}
        {canvasBadge === 'live' || canvasDesignHere ? (
          <button
            type="button"
            className={`board-node-design${canvasDesignHere ? ' on' : ''}`}
            data-board-node-design="1"
            data-canvas-design-state={canvasDesignHere ? canvasDesignState : undefined}
            aria-pressed={canvasDesignHere}
            aria-label={canvasDesignHere ? t('bd.sel.designCanvas.exit') : t('bd.sel.designCanvas')}
            title={canvasDesignHere ? t('bd.sel.designCanvas.exit') : t('bd.sel.designCanvas.hint')}
            onPointerDown={swallow}
            onDoubleClick={swallow}
            onClick={(e) => {
              e.stopPropagation()
              if (canvasDesignHere) useAppStore.getState().exitCanvasDesign('node-chip')
              else void useBoardStore.getState().requestCanvasDesign(node.id)
            }}
          >
            {canvasDesignHere ? t('bd.sel.designCanvas.exitShort') : t('bd.sel.designCanvas')}
          </button>
        ) : null}
        <span
          className={`board-node-ver${following ? ' is-follow' : ''}`}
          data-board-node-version-label={versionText}
        >
          {versionText}
        </span>
        {/* 设备 / 尺寸 / 取景（P0-C2，计划 §3.1.2）：宽来自 viewport，高来自整页快照。 */}
        <DeviceMenu
          ids={deviceIds}
          variant="chip"
          sizeText={sizeText}
          className="board-node-device"
        />
        {/* 取景徽标：窄卡片上放不下（版本徽标与尺寸胶囊优先），设备菜单里仍能看到当前值。 */}
        {node.frame.w >= FIT_BADGE_MIN_W ? (
          <span
            className={`board-node-fit is-${viewport.fit}`}
            data-board-node-fit-label={viewport.fit}
            title={t(`bd.fit.hint.${viewport.fit}`)}
          >
            {fitText}
          </span>
        ) : null}
      </div>
      <div className="board-node-shot" data-fit={viewport.fit}>
        {/* 变体坐标（P0-F2，计划 §3.2.4）：style 或 @390。
            放在页面区左上角而不是卡头：卡头已有标题 + 版本 + 设备 + 取景四组信息，
            再塞一个胶囊会把 360px 卡片的标题压成「Ca...」（P0-F2 原生截图发现）。
            pointer-events:none，不吃页面/拖拽手势；live 时被原生视图盖住是预期的。 */}
        {node.variant ? (
          <span
            className="board-node-variant"
            data-board-node-variant={variantChipText(node.variant)}
            data-board-node-group={node.variant.groupId}
            title={t('cv.variant.chipHint')}
          >
            {variantChipText(node.variant)}
          </span>
        ) : null}
        {/* 「放大到 100% 可交互」：几何不达标时**必须**给出口（§3.1.4 / I11），
            否则用户只知道"点不动"。双击页面区就是那条出口；这里只是提示。
            pointer-events:none —— 提示不能吃掉拖动手势。 */}
        {canvasHintZoom ? (
          <span className="board-node-live-hint" data-canvas-live-hint="zoom" title={canvasReasonText}>
            {t('bd.canvasLive.hintZoom')}
          </span>
        ) : null}
        {pruned ? (
          <div className="board-node-shot-empty is-bad" data-board-node-placeholder="pruned">
            <span className="board-node-shot-entry">{entry || artifactId}</span>
            <span className="board-node-shot-note">{t('bd.health.prunedHint')}</span>
          </div>
        ) : shotState === 'ok' && snapshot ? (
          <img
            src={snapshot.dataUrl}
            alt=""
            draggable={false}
            data-board-node-snapshot-img="1"
            {...(snapshot.scaled ? { 'data-board-node-snapshot-scaled': '1' } : {})}
          />
        ) : shotState === 'loading' ? (
          <div className="board-node-shot-skeleton" aria-hidden="true">
            <span /><span />
          </div>
        ) : coverState === 'ok' && cover ? (
          // 快照失败：退回那张 640×400 的封面，并在角上明确说"这不是整页图"。
          // 静默显示封面会让人以为页面只有这么长；空白卡片则是"这张卡坏了"。
          <>
            <img src={cover} alt="" draggable={false} data-board-node-cover-img="1" />
            <span
              className="board-node-shot-fail"
              data-board-node-snapshot-fail="1"
              title={snapshotError || ''}
            >
              {t('bd.node.snapshotFail')}
            </span>
          </>
        ) : coverState === 'loading' ? (
          <div className="board-node-shot-skeleton" aria-hidden="true">
            <span /><span />
          </div>
        ) : (
          <div className="board-node-shot-empty is-bad" data-board-node-placeholder="snapshot-fail">
            <span className="board-node-shot-entry">{entry || artifactId}</span>
            <span className="board-node-shot-note" title={snapshotError || ''}>{t('bd.node.snapshotFail')}</span>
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
        {/* 状态胶囊（P0-F1）：只给"现有骨架/角标/徽标说不清"的基态（生成中 / 设计 / 发布 /
            已更新 / 离线 / 只读 / 帧流）。贴左下、不吃指针：拖动手势与双击照旧落到页面区。 */}
        {stateChipText ? (
          <span
            className="board-node-state-chip"
            data-board-node-state-chip={nodeState.state}
            role={nodeStateAlert(nodeState) ? 'alert' : undefined}
            aria-hidden={nodeStateAlert(nodeState) ? undefined : true}
            title={stateChipText}
          >
            {stateChipText}
          </span>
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
              <div className="board-node-boardpick" ref={menuRef} data-board-occluder="1">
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
