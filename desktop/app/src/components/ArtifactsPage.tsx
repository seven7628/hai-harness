import { useCallback, useEffect, useMemo, useRef, useState } from 'react'
import { useAppStore } from '../store/useAppStore'
import type { ArtifactListItem, ArtifactSort, ArtifactGetReply } from '../transport/types'
import { useT, useLang } from '../i18n'
import { bridge } from '../lib/bridge'
import { copyText } from '../lib/clipboard'
import { BOARD_ARTIFACT_MIME, encodeBoardDrag } from '../lib/boardDrag'
import { createCanvas, shouldCloseArtifactsAfterCreate } from '../lib/boardCreate'
import { fmtBytesShort } from '../lib/format'
import { artifactAbsPath, artifactSourceName } from '../lib/artifactPath'
import PageHead from './PageHead'
import ConfirmModal from './ConfirmModal'
import {
  LayersIcon,
  MoreIcon,
  SearchIcon,
  RefreshIcon,
  TrashIcon,
  CopyIcon,
  PencilIcon,
  ImageIcon,
  EyeIcon,
  AlertIcon,
  FileIcon,
  ArchiveIcon,
  ChevronDown,
  Plus,
} from './icons'
import './artifacts-page.css'

// 产物管理页（Artifacts，§14.15）—— v2.7 的第四个用户面。
//
// 三条口径先写在最前面，改这个文件之前先读：
//   ① **一个产物一个 id**：卡片、详情抽屉、打开动作只认 id，标题可改、路径不可改（§27-20）。
//   ② **列表是缓存的**：任何写动作（重命名/删除/重拍封面）都只在本地就地更新那一条，
//      绝不整页重拉 —— 重拉会把网格闪一次、把手动滚动到的位置打回顶部（§14.15.6）。
//   ③ **卡片点击 = 回会话并打开入口**（§27-17：不在这里起第二套原生视图）。
//      见 openCard 的 DEVIATION 注释：右栏 artifact 标签的宿主（W2-1）还没就绪。
//
// 组件只通过 store 的 action 说话（不直接碰 transport）：mock / 桌面 / 手机三条 transport
// 的差异全部留在 store 里，页面本身在任何一个环境下都能渲染。

const SORTS: ArtifactSort[] = ['updated', 'created', 'title', 'version']
// 类型筛选的固定顺序（§6.8 的 type 枚举）。用固定表而不是「从当前 items 里现算」：
// 现算的结果会随筛选结果变化 —— 选到 image 后下拉里就只剩 image，用户再也换不回来。
const TYPES = ['html', 'pdf', 'image', 'markdown', 'data', 'text']

/** 路径中间省略：入口路径的尾段（文件名）比首段有用得多，截中间才能同时看见两头。 */
function midEllipsis(s: string, max: number): string {
  if (s.length <= max) return s
  const head = Math.ceil((max - 1) / 2)
  const tail = max - 1 - head
  return `${s.slice(0, head)}…${s.slice(s.length - tail)}`
}

function typeLabel(type: string): string {
  return type ? type.toUpperCase() : '—'
}

export default function ArtifactsPage() {
  const t = useT()
  const lang = useLang()
  const artifacts = useAppStore((s) => s.artifacts)
  const covers = useAppStore((s) => s.artifactCovers)
  const refreshArtifacts = useAppStore((s) => s.refreshArtifacts)
  const setArtifactsQuery = useAppStore((s) => s.setArtifactsQuery)
  const loadArtifactCover = useAppStore((s) => s.loadArtifactCover)
  const renameArtifact = useAppStore((s) => s.renameArtifact)
  const deleteArtifact = useAppStore((s) => s.deleteArtifact)
  const regenerateArtifactCover = useAppStore((s) => s.regenerateArtifactCover)
  const getArtifact = useAppStore((s) => s.getArtifact)
  const openArtifactTab = useAppStore((s) => s.openArtifactTab)
  const exportArtifact = useAppStore((s) => s.exportArtifact)
  const closeArtifacts = useAppStore((s) => s.closeArtifacts)
  const showToast = useAppStore((s) => s.showToast)

  const [qInput, setQInput] = useState(artifacts.q)
  const [menuId, setMenuId] = useState<string | null>(null)
  const [renamingId, setRenamingId] = useState<string | null>(null)
  const [renameValue, setRenameValue] = useState('')
  const [deleteTarget, setDeleteTarget] = useState<ArtifactListItem | null>(null)
  const [deleteFiles, setDeleteFiles] = useState(false)
  const [detailId, setDetailId] = useState<string | null>(null)
  const [detail, setDetail] = useState<ArtifactGetReply | null>(null)
  const [detailError, setDetailError] = useState('')
  const [coverBusyId, setCoverBusyId] = useState<string | null>(null)
  // 键盘游标（j/k、↑↓ 移动；Enter 打开）。用 id 而不是下标：列表会在事件里插入/删除条目，
  // 下标会指向「另一条卡片」，用户按 Enter 打开的就成了别的东西。
  const [cursorId, setCursorId] = useState<string | null>(null)
  // 新建画布（多画布 MVP）：一次点击 = 建产物 + 打开 Board，按钮自己防重入。
  const [canvasBusy, setCanvasBusy] = useState(false)

  // 本次进页已请求过的封面（`${id}@${hash}@v${version}`）：见下面预取 effect 的"循环保险"。
  // 用 ref 而不是 state：它不该参与渲染；页面重新挂载（再次进页）时自然重置 = 允许重试一次。
  const coverAttempted = useRef(new Set<string>())
  const searchRef = useRef<HTMLInputElement | null>(null)
  const cardRefs = useRef(new Map<string, HTMLElement>())
  // 重命名输入框的「本次提交已被取消 / 已保存」标记：Esc 会触发 blur，若 blur 也提交，
  // 用户按 Esc 反而把新标题存了下去。
  const renameDoneRef = useRef(false)

  const items = artifacts.items
  const visible = artifacts.loading && items.length === 0
  const filtering = artifacts.q !== '' || artifacts.type !== ''

  useEffect(() => {
    refreshArtifacts()
  }, [refreshArtifacts])

  const newCanvas = async (): Promise<void> => {
    // 只读工作区：按钮已 disabled，这里再挡一次（键盘/脚本也不该发出必被拒的写命令）。
    if (canvasBusy || artifacts.readonly) return
    setCanvasBusy(true)
    try {
      const r = await createCanvas()
      // 成功才关页：Board 是在产物页**下面**打开的（openArtifactTab），不关页就永远被
      // 全屏的产物页盖住，用户以为"点了没反应"。失败留在原页 —— 用户还有上下文和重试入口。
      // 判定在 lib/boardCreate（那条分支有 Node 测试钉着）。
      if (shouldCloseArtifactsAfterCreate(r)) closeArtifacts()
    } finally {
      setCanvasBusy(false)
    }
  }

  // 搜索框 → store：250ms 去抖。逐字重拉在真实桥上是每条一次索引查询，打字时完全没有必要，
  // 且响应乱序会让列表闪回（store 侧另有序号丢弃，但去抖从源头减少了大半）。
  useEffect(() => {
    if (qInput === artifacts.q) return
    const timer = window.setTimeout(() => setArtifactsQuery({ q: qInput }), 250)
    return () => window.clearTimeout(timer)
  }, [qInput, artifacts.q, setArtifactsQuery])

  // 封面按**并发 1**预取（§14.15.4）：一屏可能 60 张，同时发 60 个 IPC 会把（首次进页时
  // 还会懒生成的）封面串成一条长队；顺序取还能让第一屏早点亮起来。
  //
  // **coverHash 为空也要请求**（本次修复的核心）：空 = 这个旧产物还没有封面，而"没有"
  // 正是懒生成的触发条件 —— 主进程会截图、写库，再把 hash/dataUrl/version 一起回来。
  // 以前这里 `if (!it.coverHash) continue` 等于把懒生成整条链掐断：captureArtifactCover
  // 在主进程里没有任何调用者，卡片就永远停在 DESIGN 占位。
  //
  // 请求的 version 一律取 **latest**：coverVersion < latest（"封面待更新"）要的是新版的图，
  // 拿 coverVersion 去请求只会把旧图原样取回来，角标永远不消失。
  //
  // 失败由 store 的 artifactCoverFailed 记住（§27-19 不重试），这里不需要额外判断 ——
  // 重试会让"每来一张好图就把那张坏页面重截一次"。
  useEffect(() => {
    let cancelled = false
    const run = async () => {
      for (const it of items) {
        if (cancelled) return
        // 源码入口都没了：截不出图（主进程会回 ENTRY_MISSING），留占位即可。
        if (it.entryMissing) continue
        // react 产物 Phase 1 不预览也不截图（§6.8）：类型占位就是它的封面。
        if (it.type === 'react') continue
        // 白板入口是 whiteboard.json，不是 HTML 页面：离屏窗口截出来只会是空白 JSON。
        // 它的封面应由场景缩略图生成（Slice 2），现在先保留类型占位，别截一张白图。
        if (it.type === 'whiteboard') continue
        const wantVersion = it.latest > 0 ? it.latest : 0
        // 已有**当前版本**的封面且缓存命中：连一次 IPC 都不发（滚动一次网格会命中几十次）。
        const current = it.coverHash !== '' && it.coverVersion >= it.latest
        if (current && covers.has(`${it.id}@${it.coverHash}`)) continue
        // 本次进页已经为"这张卡的这个状态"请求过：不再发（§27-19 失败不重试）。
        // 这道闸是**循环保险**：即使 store 侧因为别的原因反复改 covers/items，
        // 也不会把同一张封面请求成无限循环（每次都真的开一个离屏窗口）。
        const attempt = `${it.id}@${it.coverHash}@v${wantVersion}`
        if (coverAttempted.current.has(attempt)) continue
        coverAttempted.current.add(attempt)
        await loadArtifactCover(it.id, it.coverHash || undefined, wantVersion || undefined)
      }
    }
    void run()
    return () => {
      cancelled = true
    }
  }, [items, covers, loadArtifactCover])

  // ⋯ 菜单：点页面任何地方收起（菜单内的点击自己 stopPropagation）。
  useEffect(() => {
    if (!menuId) return
    const close = () => setMenuId(null)
    window.addEventListener('click', close)
    return () => window.removeEventListener('click', close)
  }, [menuId])

  // 详情抽屉：打开时取一次详情（版本 / 文件 / 自检）；关掉就丢弃 —— 陈旧副本比没有更糟。
  useEffect(() => {
    if (!detailId) {
      setDetail(null)
      setDetailError('')
      return
    }
    let cancelled = false
    setDetail(null)
    setDetailError('')
    void getArtifact(detailId).then((r) => {
      if (cancelled) return
      if (!r.ok) {
        setDetailError(r.error || 'unknown')
        return
      }
      setDetail(r)
    })
    return () => {
      cancelled = true
    }
  }, [detailId, getArtifact])

  // 绝对源码路径 = **全局根** + entry（entry 是全局根相对的 `<slug>/...`，迁移后不再带
  // `artifacts/` 前缀）。拼接与"root 缺失怎么办"的口径都在 lib/artifactPath（纯测钉住）：
  // 缺 root 时返回 entry 本身，**绝不**拿当前 workspace 拼一条假路径。
  const rootDir = artifacts.root
  const absOf = useCallback((entry: string) => artifactAbsPath(rootDir, entry), [rootDir])

  /**
   * 打开卡片（§27-17：退出管理页 + 在右栏打开这一版）。
   *
   * U1 起走 `openArtifactTab`（预览宿主 / 签名 URL / 注入 / SSE reload 都在这条路上），
   * 不再用 `openFile(entry)` 降级 —— 那会打开**源码**（html 产物于是看到的是 HTML 文本），
   * 与"产物是渲染后的页面"直接矛盾。
   *
   * 钉住 `item.latest` 而不是跟随 latest：卡片上写的是 vN，用户点开必须是 vN（跟随会让
   * 标签在他点击的瞬间跳到更新的版本 —— 那个更新可能是别的会话刚发布的）。
   * entryMissing 仍然优先拦：入口文件被删时预览宿主会 404，提前给可行动的文案。
   */
  const openCard = useCallback(
    (item: ArtifactListItem) => {
      if (item.entryMissing) {
        showToast(t('artifacts.page.openMissing'), 'error')
        return
      }
      closeArtifacts()
      void openArtifactTab(item.id, { version: item.latest, title: item.title })
    },
    [closeArtifacts, openArtifactTab, showToast, t],
  )

  const startRename = (item: ArtifactListItem) => {
    setMenuId(null)
    renameDoneRef.current = false
    setRenameValue(item.title)
    setRenamingId(item.id)
  }

  const commitRename = async (item: ArtifactListItem) => {
    if (renameDoneRef.current) return
    renameDoneRef.current = true
    const next = renameValue.trim()
    setRenamingId(null)
    if (!next || next === item.title) return
    const r = await renameArtifact(item.id, next)
    if (!r.ok) showToast(t('artifacts.page.renameFailed').replace('{err}', r.error ?? ''), 'error')
  }

  const confirmDelete = async () => {
    if (!deleteTarget) return
    const target = deleteTarget
    setDeleteTarget(null)
    const r = await deleteArtifact(target.id, deleteFiles)
    setDeleteFiles(false)
    if (!r.ok) showToast(t('artifacts.page.deleteFailed').replace('{err}', r.error ?? ''), 'error')
    if (detailId === target.id) setDetailId(null)
  }

  const refreshCover = async (item: ArtifactListItem) => {
    // 白板入口是 whiteboard.json：离屏窗口截出来是 JSON 文本，不是白板缩略图（P2-6）。
    if (item.type === 'whiteboard') return
    setMenuId(null)
    setCoverBusyId(item.id)
    const r = await regenerateArtifactCover(item.id)
    setCoverBusyId(null)
    if (!r.ok) showToast(t('artifacts.page.coverFailed').replace('{err}', r.error ?? ''), 'error')
  }

  const revealInFolder = (item: ArtifactListItem) => {
    setMenuId(null)
    void bridge?.showItemInFolder?.(absOf(item.entry))
  }

  const copyPath = async (item: ArtifactListItem) => {
    setMenuId(null)
    const ok = await copyText(absOf(item.entry))
    showToast(ok ? t('artifacts.page.copied') : t('artifacts.page.copyFailed'), ok ? 'ok' : 'error')
  }

  // —— 键盘（§14.15.8）—— `/` 聚焦搜索、j/k 或 ↑↓ 移动、Enter 打开、Esc 关抽屉。
  // 只在焦点不在输入框/下拉时才接管按键：搜索框里打 "j" 必须还是打字母。
  useEffect(() => {
    const onKey = (e: KeyboardEvent) => {
      const el = e.target as HTMLElement | null
      const inField = !!el && (el.tagName === 'INPUT' || el.tagName === 'TEXTAREA' || el.tagName === 'SELECT' || el.isContentEditable)
      if (e.key === 'Escape') {
        if (detailId) {
          setDetailId(null)
          return
        }
        if (menuId) setMenuId(null)
        return
      }
      if (inField) return
      if (e.key === '/') {
        e.preventDefault()
        searchRef.current?.focus()
        return
      }
      if (e.key === 'j' || e.key === 'ArrowDown' || e.key === 'k' || e.key === 'ArrowUp') {
        if (items.length === 0) return
        e.preventDefault()
        const step = e.key === 'j' || e.key === 'ArrowDown' ? 1 : -1
        const at = cursorId ? items.findIndex((it) => it.id === cursorId) : -1
        const next = at < 0 ? (step > 0 ? 0 : items.length - 1) : Math.min(items.length - 1, Math.max(0, at + step))
        const id = items[next]?.id ?? null
        setCursorId(id)
        if (id) {
          const node = cardRefs.current.get(id)
          node?.focus()
          node?.scrollIntoView({ block: 'nearest' })
        }
        return
      }
      if (e.key === 'Enter' && cursorId) {
        const item = items.find((it) => it.id === cursorId)
        if (item) {
          e.preventDefault()
          openCard(item)
        }
      }
    }
    window.addEventListener('keydown', onKey)
    return () => window.removeEventListener('keydown', onKey)
  }, [items, cursorId, detailId, menuId, openCard])

  // 相对时间：用 Intl 而不是自己拼「N 分钟前」，中英切换时不用同步两份文案。
  const rel = useMemo(() => {
    const rtf = new Intl.RelativeTimeFormat(lang === 'en' ? 'en' : 'zh-CN', { numeric: 'auto' })
    return (iso: string): string => {
      const at = Date.parse(iso)
      if (!Number.isFinite(at)) return ''
      const secs = Math.round((at - Date.now()) / 1000)
      const abs = Math.abs(secs)
      if (abs < 60) return rtf.format(Math.round(secs), 'second')
      if (abs < 3600) return rtf.format(Math.round(secs / 60), 'minute')
      if (abs < 86400) return rtf.format(Math.round(secs / 3600), 'hour')
      return rtf.format(Math.round(secs / 86400), 'day')
    }
  }, [lang])

  const detailItem = detailId ? (items.find((it) => it.id === detailId) ?? detail?.artifact ?? null) : null
  const detailCover = detailItem && detailItem.coverHash ? covers.get(`${detailItem.id}@${detailItem.coverHash}`) : undefined

  return (
    <div className="artifacts-page" role="region" aria-label={t('artifacts.page.title')}>
      <PageHead
        className="ap-head"
        backLabel={t('artifacts.page.close')}
        onBack={closeArtifacts}
        icon={<LayersIcon size={15} />}
        title={t('artifacts.page.title')}
        subtitle={t('artifacts.page.subtitle')}
        right={
          <>
            <button
              className="btn ap-new-canvas"
              data-artifacts-new-canvas="1"
              title={t('bd.canvas.blank')}
              aria-busy={canvasBusy || undefined}
              disabled={canvasBusy || artifacts.readonly}
              onClick={() => void newCanvas()}
            >
              <Plus size={13} />
              {t('bd.canvas.new')}
            </button>
            <label className="ap-search">
              <SearchIcon size={13} />
              <input
                ref={searchRef}
                type="search"
                value={qInput}
                aria-label={t('artifacts.page.search')}
                placeholder={t('artifacts.page.searchPlaceholder')}
                onChange={(e) => setQInput(e.target.value)}
              />
            </label>
            <label className="ap-select" title={t('artifacts.page.sort')}>
              <select
                aria-label={t('artifacts.page.sort')}
                value={artifacts.sort}
                onChange={(e) => setArtifactsQuery({ sort: e.target.value as ArtifactSort })}
              >
                {SORTS.map((s) => (
                  <option key={s} value={s}>
                    {t(`artifacts.page.sort.${s}`)}
                  </option>
                ))}
              </select>
              <ChevronDown size={12} />
            </label>
            <label className="ap-select" title={t('artifacts.page.type')}>
              <select
                aria-label={t('artifacts.page.type')}
                value={artifacts.type}
                onChange={(e) => setArtifactsQuery({ type: e.target.value })}
              >
                <option value="">{t('artifacts.page.type.all')}</option>
                {TYPES.map((ty) => (
                  <option key={ty} value={ty}>
                    {typeLabel(ty)}
                  </option>
                ))}
              </select>
              <ChevronDown size={12} />
            </label>
            <button className="ap-icon-btn" title={t('artifacts.page.retry')} aria-label={t('artifacts.page.retry')} onClick={refreshArtifacts}>
              <RefreshIcon size={13} />
            </button>
          </>
        }
      />

      {artifacts.readonly && (
        <div className="ap-readonly" role="status">
          <AlertIcon size={12} />
          {t('artifacts.page.readonly')}
        </div>
      )}

      {artifacts.error !== '' && (
        <div className="ap-error" role="alert">
          <AlertIcon size={12} />
          <span>{t('artifacts.page.error')}</span>
          <span className="ap-error-msg">{artifacts.error}</span>
          <button className="btn" onClick={refreshArtifacts}>
            {t('artifacts.page.retry')}
          </button>
        </div>
      )}

      <div className="ap-body">
        {visible ? (
          <div className="ap-grid" aria-busy="true" aria-label={t('artifacts.page.loading')}>
            {Array.from({ length: 12 }, (_, i) => (
              <div className="art-card art-skel" key={i}>
                <div className="art-card-cover" />
                <div className="art-card-body">
                  <span className="skel-line w70" />
                  <span className="skel-line w45" />
                  <span className="skel-line w30" />
                </div>
              </div>
            ))}
          </div>
        ) : items.length === 0 ? (
          <div className="ap-empty">
            <LayersIcon size={26} />
            {filtering ? (
              <>
                <h3>{t('artifacts.page.noResults')}</h3>
                <p>{t('artifacts.page.noResultsHint')}</p>
                <button
                  className="btn"
                  onClick={() => {
                    setQInput('')
                    setArtifactsQuery({ q: '', type: '' })
                  }}
                >
                  {t('artifacts.page.clearFilters')}
                </button>
              </>
            ) : (
              <>
                <h3>{t('artifacts.page.empty')}</h3>
                <p>{t('artifacts.page.emptyHint')}</p>
                <button className="btn" onClick={closeArtifacts}>
                  {t('common.backToSession')}
                </button>
              </>
            )}
          </div>
        ) : (
          <div className="ap-grid" role="list">
            {items.map((item) => {
              const cover = item.coverHash ? covers.get(`${item.id}@${item.coverHash}`) : undefined
              // 白板没有"封面过期"这回事：它的封面是场景缩略图（Slice 2 才做），
              // 按 HTML 截图只会得到一张 JSON 文本，角标永远消不掉（P2-6）。
              const stale = item.type !== 'whiteboard' && item.coverVersion < item.latest
              const highlighted = artifacts.highlightId === item.id
              return (
                <article
                  key={item.id}
                  role="listitem"
                  ref={(node) => {
                    if (node) cardRefs.current.set(item.id, node)
                    else cardRefs.current.delete(item.id)
                  }}
                  tabIndex={0}
                  data-artifact-id={item.id}
                  className={`art-card${highlighted ? ' highlight' : ''}${cursorId === item.id ? ' cursor' : ''}`}
                  aria-label={item.title}
                  // 拖到 Board（P1-5）：载荷协议与 Board 选择器完全一致（lib/boardDrag），
                  // 所以同屏的 Board 画布能直接接收。跨标签拖拽目前不硬做「悬停切 tab」：
                  // 产物页是整页形态，Board 打开时它不在同屏，drop 不会发生。
                  draggable={!item.entryMissing}
                  onDragStart={(e) => {
                    // 重命名输入框 / 卡片菜单里的拖拽是文本选择与按钮，不该变成"拖产物"。
                    const t = e.target as HTMLElement | null
                    if (t && t.closest('input, textarea, .art-menu')) {
                      e.preventDefault()
                      return
                    }
                    if (item.entryMissing) {
                      e.preventDefault()
                      return
                    }
                    e.dataTransfer.setData(BOARD_ARTIFACT_MIME, encodeBoardDrag({
                      artifactId: item.id,
                      version: item.latest,
                      entry: item.entry,
                      title: item.title,
                    }))
                    e.dataTransfer.setData('text/plain', item.title || item.entry)
                    e.dataTransfer.effectAllowed = 'copy'
                  }}
                  onClick={() => openCard(item)}
                  onKeyDown={(e) => {
                    // 卡片自身可聚焦（键盘可达）：Enter/Space 等于点击。输入中的 Enter
                    // 属于重命名框，这里先排除掉。
                    if (e.key === 'Enter' || e.key === ' ') {
                      if ((e.target as HTMLElement).tagName === 'INPUT') return
                      e.preventDefault()
                      openCard(item)
                    }
                  }}
                >
                  <div className="art-card-cover">
                    {cover ? (
                      <img src={cover} alt="" draggable={false} />
                    ) : (
                      <span className="art-cover-placeholder">
                        <ImageIcon size={18} />
                        {typeLabel(item.type)}
                      </span>
                    )}
                    <span className="art-badges">
                      <span className="art-badge">{typeLabel(item.type)}</span>
                      <span className="art-badge ver">v{item.latest}</span>
                    </span>
                    {item.entryMissing && (
                      <span className="art-dot warn" title={t('artifacts.page.entryMissing')} aria-label={t('artifacts.page.entryMissing')} />
                    )}
                    {stale && (
                      <span
                        className="art-dot stale"
                        title={t('artifacts.page.coverStale').replace('{version}', String(item.latest))}
                      />
                    )}
                    <span className="art-acts">
                      <button
                        className="art-act"
                        onClick={(e) => {
                          e.stopPropagation()
                          openCard(item)
                        }}
                      >
                        <EyeIcon size={12} /> {t('artifacts.page.open')}
                      </button>
                      <button
                        className="art-act icon"
                        aria-label={t('artifacts.page.more')}
                        title={t('artifacts.page.more')}
                        onClick={(e) => {
                          e.stopPropagation()
                          setMenuId((cur) => (cur === item.id ? null : item.id))
                        }}
                      >
                        <MoreIcon size={13} />
                      </button>
                    </span>
                    {coverBusyId === item.id && <span className="art-cover-busy" aria-hidden="true" />}
                  </div>
                  <div className="art-card-body">
                    {renamingId === item.id ? (
                      <input
                        className="art-rename"
                        autoFocus
                        value={renameValue}
                        placeholder={t('artifacts.page.renameHint')}
                        aria-label={t('artifacts.page.rename')}
                        onClick={(e) => e.stopPropagation()}
                        onChange={(e) => setRenameValue(e.target.value)}
                        onBlur={() => void commitRename(item)}
                        onKeyDown={(e) => {
                          if (e.key === 'Enter') {
                            e.preventDefault()
                            void commitRename(item)
                          } else if (e.key === 'Escape') {
                            e.preventDefault()
                            renameDoneRef.current = true
                            setRenamingId(null)
                          }
                        }}
                      />
                    ) : (
                      <h3 className="art-card-title" title={item.title}>
                        {item.title}
                      </h3>
                    )}
                    <p className="art-card-entry" title={absOf(item.entry)}>
                      {midEllipsis(item.entry, 38)}
                    </p>
                    {/* 来源工作区（Phase 3）：列表是跨工作区的，卡片必须说清"这条是谁做的"。
                        空 workspace = 老库里的产物（没有来源记录）→ 显示「全局库」而不是猜一个。 */}
                    <p
                      className={`art-src${item.workspace ? '' : ' unknown'}`}
                      data-artifact-source={item.workspace ?? ''}
                      title={item.workspace
                        ? `${t('artifacts.sourceWorkspace')}: ${item.workspace}`
                        : t('artifacts.sourceUnknown')}
                    >
                      <LayersIcon size={10} />
                      <span className="art-src-name">{artifactSourceName(item.workspace) || t('artifacts.global')}</span>
                    </p>
                    <p className="art-card-meta">
                      {t('artifacts.page.meta').replace('{files}', String(item.fileCount)).replace('{size}', fmtBytesShort(item.totalBytes))}
                      {item.updatedAt ? <span className="art-card-ago"> · {rel(item.updatedAt)}</span> : null}
                    </p>
                  </div>
                  {menuId === item.id && (
                    <div className="art-menu" role="menu" onClick={(e) => e.stopPropagation()}>
                      <button role="menuitem" onClick={() => { setMenuId(null); setDetailId(item.id) }}>
                        <LayersIcon size={12} /> {t('artifacts.page.details')}
                      </button>
                      <button
                        role="menuitem"
                        disabled={artifacts.readonly}
                        onClick={() => startRename(item)}
                      >
                        <PencilIcon size={12} /> {t('artifacts.page.rename')}
                      </button>
                      {item.type !== 'whiteboard' && (
                        <button
                          role="menuitem"
                          disabled={artifacts.readonly || coverBusyId === item.id}
                          onClick={() => void refreshCover(item)}
                        >
                          <ImageIcon size={12} /> {t('artifacts.page.regenerateCover')}
                        </button>
                      )}
                      {/* 导出（§6.6 / §27-21）：只读版本快照 + 写独立 exports 目录 + 原子 rename，
                          不写版本库索引 ⇒ **不随 artifacts.readonly 禁用**。另一个窗口持锁时
                          用户仍然要能把产物拿出去（§12.2.2 的导出口径）。 */}
                      <button
                        role="menuitem"
                        onClick={() => { setMenuId(null); void exportArtifact(item.id, 'html', item.latest) }}
                      >
                        <LayersIcon size={12} /> {t('artifacts.page.exportHtml')}
                      </button>
                      <button
                        role="menuitem"
                        onClick={() => { setMenuId(null); void exportArtifact(item.id, 'markdown', item.latest) }}
                      >
                        <FileIcon size={12} /> {t('artifacts.page.exportMarkdown')}
                      </button>
                      <button
                        role="menuitem"
                        onClick={() => { setMenuId(null); void exportArtifact(item.id, 'zip', item.latest) }}
                      >
                        <ArchiveIcon size={12} /> {t('artifacts.page.exportZip')}
                      </button>
                      <button role="menuitem" onClick={() => revealInFolder(item)}>
                        <LayersIcon size={12} /> {t('artifacts.page.reveal')}
                      </button>
                      <button role="menuitem" onClick={() => void copyPath(item)}>
                        <CopyIcon size={12} /> {t('artifacts.page.copyPath')}
                      </button>
                      <button
                        role="menuitem"
                        className="danger"
                        disabled={artifacts.readonly}
                        onClick={() => {
                          setMenuId(null)
                          setDeleteFiles(false)
                          setDeleteTarget(item)
                        }}
                      >
                        <TrashIcon size={12} /> {t('artifacts.page.delete')}
                      </button>
                    </div>
                  )}
                </article>
              )
            })}
          </div>
        )}
      </div>

      {detailId && (
        <aside className="ap-drawer" role="dialog" aria-label={t('artifacts.page.drawerTitle')}>
          <header className="ap-drawer-head">
            <div className="ap-drawer-title">
              <h2>{detailItem?.title ?? t('artifacts.page.drawerTitle')}</h2>
              {/* 来源工作区（Phase 3）：抽屉里同样要能看出"这条产物不是本项目做的" ——
                  用户在这里点「重拍封面 / 删除」，越界动作的后果比他以为的大。 */}
              <span
                className={`art-src${detailItem?.workspace ? '' : ' unknown'}`}
                data-artifact-source={detailItem?.workspace ?? ''}
                title={detailItem?.workspace
                  ? `${t('artifacts.sourceWorkspace')}: ${detailItem.workspace}`
                  : t('artifacts.sourceUnknown')}
              >
                <LayersIcon size={10} />
                <span className="art-src-name">{artifactSourceName(detailItem?.workspace) || t('artifacts.global')}</span>
              </span>
            </div>
            <button className="ap-icon-btn" aria-label={t('artifacts.page.drawerClose')} onClick={() => setDetailId(null)}>
              ✕
            </button>
          </header>
          <div className="ap-drawer-body">
            {detailError !== '' ? (
              <p className="ap-drawer-err">{t('artifacts.page.detailFailed').replace('{err}', detailError)}</p>
            ) : !detail ? (
              <p className="ap-drawer-loading">{t('artifacts.page.loading')}</p>
            ) : (
              <>
                {/* 自检截图位：契约里 verify 只有 status/warnings（截图走 bridge 侧另存），
                    没有图时用封面大图顶上，并把「这不是截图」说清楚，避免误读为自检结果。 */}
                <div className="ap-drawer-shot">
                  {detailCover ? (
                    <img src={detailCover} alt="" draggable={false} />
                  ) : (
                    <span className="ap-drawer-shot-empty">{t('artifacts.page.verifyNoShot')}</span>
                  )}
                </div>
                <section className="ap-drawer-sec">
                  <h3>{t('artifacts.page.verify')}</h3>
                  <p className={`ap-verify ${detail.verify?.status ?? 'unknown'}`}>
                    {detail.verify?.status === 'pass'
                      ? t('artifacts.page.verifyPass')
                      : detail.verify?.status === 'warn'
                        ? t('artifacts.page.verifyWarn')
                        : t('artifacts.page.verifyFail')}
                  </p>
                  {(detail.verify?.warnings ?? []).map((w) => (
                    <p className="ap-verify-warn" key={w}>
                      <AlertIcon size={11} /> {w}
                    </p>
                  ))}
                </section>
                {/* 自检采集（§15）：预览页跑出来的运行时报错。只在**老 bridge 缺字段**时
                    整块隐藏；空数组也渲染（"0 条"是结论，不是未知 —— 用户要能确认
                    "这一版我预览过、没报错"）。 */}
                {detail.runtimeErrors !== undefined && (
                  <section className="ap-drawer-sec" data-runtime-errors={detail.runtimeErrors.length}>
                    <h3>{t('artifacts.page.runtimeErrors')}</h3>
                    {detail.runtimeErrors.length === 0 ? (
                      <p className="ap-verify pass">{t('artifacts.page.runtimeErrorsNone')}</p>
                    ) : (
                      <ul className="ap-runtime-errors">
                        {detail.runtimeErrors.map((e) => (
                          <li key={`${e.kind}:${e.message}`} className="ap-runtime-error">
                            <AlertIcon size={11} />
                            <span className="ap-runtime-kind">{e.kind}</span>
                            <span className="ap-runtime-msg" title={e.message}>{e.message}</span>
                          </li>
                        ))}
                      </ul>
                    )}
                  </section>
                )}
                <section className="ap-drawer-sec">
                  <h3>{t('artifacts.page.versions')}</h3>
                  <ul className="ap-version-list">
                    {(detail.versions ?? []).map((v) => (
                      <li key={v.version}>
                        <span className="ap-version-no">{t('artifacts.page.versionN').replace('{n}', String(v.version))}</span>
                        {v.version === detailItem?.latest && <span className="ap-version-latest">{t('artifacts.page.latestVersion')}</span>}
                        <span className="ap-version-meta">{fmtBytesShort(v.bytes)}</span>
                        <span className="ap-version-meta">{rel(v.createdAt)}</span>
                      </li>
                    ))}
                  </ul>
                </section>
                <section className="ap-drawer-sec">
                  <h3>{t('artifacts.page.files')}</h3>
                  <ul className="ap-file-list">
                    {(detail.files ?? []).map((f) => (
                      <li key={f.path}>
                        <span className="ap-file-path" title={f.path}>
                          {f.path}
                        </span>
                        <span className="ap-version-meta">{fmtBytesShort(f.size)}</span>
                      </li>
                    ))}
                  </ul>
                </section>
              </>
            )}
          </div>
        </aside>
      )}

      {deleteTarget && (
        <ConfirmModal
          title={t('artifacts.page.deleteTitle')}
          message={t('artifacts.page.deleteMessage').replace('{entry}', deleteTarget.entry)}
          confirmLabel={t('artifacts.page.deleteConfirm')}
          cancelLabel={t('common.cancel')}
          danger
          extra={
            <label className="ap-check">
              <input type="checkbox" checked={deleteFiles} onChange={(e) => setDeleteFiles(e.target.checked)} />
              {t('artifacts.page.deleteWithFiles')}
            </label>
          }
          onConfirm={() => void confirmDelete()}
          onCancel={() => {
            setDeleteFiles(false)
            setDeleteTarget(null)
          }}
        />
      )}
    </div>
  )
}
