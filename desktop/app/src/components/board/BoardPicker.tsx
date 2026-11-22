// 产物选择器（P1-5）：搜索 / 选版本 / 拖到画布。
//
// 为什么从 BoardPage 里拆出来：picker 自己有一小套状态（查询、每行的版本选择、
// 版本菜单的懒加载），塞回 BoardPage 会让"顶栏 + 画布 + 选择器"共处一个组件，
// 而它们之间只通过 store 交互。拆出来后 BoardPage 只负责「开/关」。
//
// 三条约束：
//   ① 点击添加的语义不变：默认固定 latest（并排对照才有意义）；「跟随最新」必须由用户
//      在版本菜单里显式选择（P0-4 的 version=0）；
//   ② 拖拽载荷走 lib/boardDrag 的协议（自定义 MIME + JSON），不在这里拼第二套；
//   ③ 所有异步失败都要说出来（版本列表拉不到 → toast + 菜单内文案），不许静默。
import { useEffect, useMemo, useRef, useState } from 'react'
import { useT } from '../../i18n'
import { useAppStore } from '../../store/useAppStore'
import { useBoardStore } from '../../store/useBoardStore'
import { screenToWorld } from '../../lib/whiteboard'
import { BOARD_ARTIFACT_MIME, encodeBoardDrag, filterBoardArtifacts } from '../../lib/boardDrag'
import type { ArtifactListItem } from '../../transport/types'
import { ChevronDownIcon } from '../whiteboard/icons'

/** 画布中心的世界坐标（点「添加」时的默认落点；画布还没量出尺寸时退回固定值）。 */
function canvasCenter(): { x: number; y: number } {
  const st = useBoardStore.getState()
  return st.size.w > 40
    ? screenToWorld(st.viewport, { x: st.size.w / 2, y: st.size.h / 2 })
    : { x: 320, y: 260 }
}

/**
 * 可添加的产物：Board / 白板自己不能嵌进 Board（会形成"画板里再开画板"），入口文件
 * 丢了的产物也不加（加进去必然是个打不开的节点）。
 */
function addable(items: ArtifactListItem[]): ArtifactListItem[] {
  return items.filter((a) => a.type !== 'board' && a.type !== 'whiteboard' && !a.entryMissing)
}

export default function BoardPicker({ onClose }: { onClose: () => void }) {
  const t = useT()
  const items = useAppStore((s) => s.artifacts.items)
  const ready = useBoardStore((s) => s.ready)
  const [query, setQuery] = useState('')
  // artifactId → 选择的版本（0 = 跟随最新）。缺省 = latest（点击添加的老行为）。
  const [pins, setPins] = useState<Record<string, number>>({})
  const [menuId, setMenuId] = useState<string | null>(null)
  const [versions, setVersions] = useState<Record<string, number[]>>({})
  const [verBusy, setVerBusy] = useState<string | null>(null)
  const [verErr, setVerErr] = useState('')
  const searchRef = useRef<HTMLInputElement>(null)
  const rootRef = useRef<HTMLDivElement>(null)

  const list = useMemo(() => addable(items), [items])
  const filtered = useMemo(() => filterBoardArtifacts(list, query), [list, query])

  // 自动聚焦搜索框：比绑一个全局 `/` 快捷键温和（不抢别的输入框的按键），
  // 打开选择器的目的就是"找一份产物"，焦点放在搜索框是最短路径。
  useEffect(() => {
    searchRef.current?.focus()
  }, [])

  // 点外面 / Esc 关闭：capture 阶段监听，避免画布自己的 pointerdown 先接管。
  useEffect(() => {
    const onDown = (e: PointerEvent): void => {
      if (rootRef.current?.contains(e.target as Node)) return
      onClose()
    }
    const onKey = (e: KeyboardEvent): void => {
      if (e.key !== 'Escape') return
      e.stopPropagation()
      if (menuId) {
        setMenuId(null)
        return
      }
      onClose()
    }
    window.addEventListener('pointerdown', onDown, true)
    window.addEventListener('keydown', onKey, true)
    return () => {
      window.removeEventListener('pointerdown', onDown, true)
      window.removeEventListener('keydown', onKey, true)
    }
  }, [menuId, onClose])

  const versionOf = (a: ArtifactListItem): number => {
    const pin = pins[a.id]
    return typeof pin === 'number' ? pin : a.latest
  }

  const versionLabel = (a: ArtifactListItem): string => {
    const v = versionOf(a)
    return v > 0 ? `v${v}` : t('bd.ver.follow')
  }

  const add = (a: ArtifactListItem): void => {
    const v = versionOf(a)
    const id = useBoardStore.getState().addArtifactNode({ artifactId: a.id, version: v, entry: a.entry }, canvasCenter())
    if (!id) {
      useAppStore.getState().showToast(t('bd.picker.addFail'), 'error')
      return
    }
    onClose()
  }

  const dragStart = (a: ArtifactListItem) => (e: React.DragEvent<HTMLDivElement>): void => {
    // 只写协议字段：drop 侧按 MIME 读，不认 text/plain 里的任意内容。
    e.dataTransfer.setData(BOARD_ARTIFACT_MIME, encodeBoardDrag({
      artifactId: a.id,
      version: versionOf(a),
      entry: a.entry,
      title: a.title,
    }))
    // 兼容外部工具/调试：真实读取仍然只认自定义 MIME。
    e.dataTransfer.setData('text/plain', a.title || a.entry)
    e.dataTransfer.effectAllowed = 'copy'
  }

  /** 打开版本菜单：第一次打开才拉历史版本（每行一次，失败可重试）。 */
  const toggleMenu = async (a: ArtifactListItem): Promise<void> => {
    if (menuId === a.id) {
      setMenuId(null)
      return
    }
    setMenuId(a.id)
    setVerErr('')
    if (versions[a.id]) return
    setVerBusy(a.id)
    const r = await useAppStore.getState().getArtifact(a.id)
    setVerBusy(null)
    if (!r.ok || !r.versions) {
      const msg = t('bd.ver.fail')
      setVerErr(msg)
      useAppStore.getState().showToast(msg, 'error')
      return
    }
    setVersions((cur) => ({ ...cur, [a.id]: r.versions!.map((v) => v.version).sort((x, y) => y - x) }))
  }

  const pick = (a: ArtifactListItem, v: number): void => {
    setPins((cur) => ({ ...cur, [a.id]: v }))
    setMenuId(null)
  }

  return (
    <div className="board-picker" data-board-picker="1" role="dialog" aria-label={t('bd.addArtifact')} ref={rootRef}>
      <div className="board-picker-head">
        <span>{t('bd.addArtifact')}</span>
        <button type="button" className="board-picker-close" onClick={onClose} aria-label={t('bd.close')}>✕</button>
      </div>
      <div className="board-picker-search-wrap">
        <input
          ref={searchRef}
          type="search"
          className="board-picker-search"
          data-board-picker-search="1"
          value={query}
          placeholder={t('bd.picker.search')}
          aria-label={t('bd.picker.search')}
          onChange={(e) => setQuery(e.target.value)}
          onKeyDown={(e) => {
            // 键盘可达：Enter 添加当前第一条匹配（与点第一行同义），Esc 由外层关闭。
            if (e.key === 'Enter' && filtered.length) {
              e.preventDefault()
              add(filtered[0])
            }
          }}
        />
      </div>
      {filtered.length ? (
        <div className="board-picker-list" role="list">
          {filtered.map((a) => {
            const open = menuId === a.id
            const label = versionLabel(a)
            return (
              <div
                key={a.id}
                role="listitem"
                className="board-picker-item"
                data-board-picker-item={a.id}
                data-board-picker-version-selected={versionOf(a)}
                draggable
                onDragStart={dragStart(a)}
                title={t('bd.picker.dragHint')}
              >
                <button
                  type="button"
                  className="board-picker-main"
                  data-board-picker-add={a.id}
                  disabled={!ready}
                  onClick={() => add(a)}
                  aria-label={`${t('bd.addArtifact')} · ${a.title || a.entry}`}
                >
                  <span className="board-picker-title">{a.title || a.entry}</span>
                  <span className="board-picker-meta">{a.type} · {a.entry}</span>
                </button>
                <div className="board-picker-ver">
                  <button
                    type="button"
                    className={`board-picker-ver-btn${open ? ' on' : ''}`}
                    data-board-picker-version={a.id}
                    aria-haspopup="menu"
                    aria-expanded={open}
                    aria-label={`${t('bd.picker.version')} · ${label}`}
                    title={`${t('bd.picker.version')} · ${label}`}
                    onClick={(e) => { e.stopPropagation(); void toggleMenu(a) }}
                  >
                    {label}
                    <ChevronDownIcon size={10} />
                  </button>
                  {open && (
                    <div className="board-picker-ver-menu" role="menu" aria-label={t('bd.picker.version')}>
                      {verBusy === a.id ? (
                        <div className="board-picker-ver-note">{t('bd.ver.loading')}</div>
                      ) : verErr && !versions[a.id] ? (
                        <div className="board-picker-ver-note is-error">{verErr}</div>
                      ) : (
                        <>
                          <button
                            type="button"
                            role="menuitemradio"
                            aria-checked={versionOf(a) === 0}
                            className={`board-picker-ver-item${versionOf(a) === 0 ? ' on' : ''}`}
                            data-board-picker-version-opt="0"
                            title={t('bd.ver.followHint')}
                            onClick={() => pick(a, 0)}
                          >
                            {t('bd.ver.follow')}
                          </button>
                          <div className="board-picker-ver-sep" aria-hidden="true" />
                          {(versions[a.id] ?? [a.latest]).map((v) => (
                            <button
                              key={v}
                              type="button"
                              role="menuitemradio"
                              aria-checked={versionOf(a) === v}
                              className={`board-picker-ver-item${versionOf(a) === v ? ' on' : ''}`}
                              data-board-picker-version-opt={v}
                              onClick={() => pick(a, v)}
                            >
                              v{v}
                              {v === a.latest ? <span className="board-picker-ver-tag">{t('bd.ver.latest')}</span> : null}
                            </button>
                          ))}
                        </>
                      )}
                    </div>
                  )}
                </div>
              </div>
            )
          })}
        </div>
      ) : (
        <div className="board-picker-empty" data-board-picker-empty="1">
          {list.length ? t('bd.picker.noMatch') : t('bd.picker.empty')}
        </div>
      )}
    </div>
  )
}
