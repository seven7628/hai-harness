// 底部悬浮工具条（参考图：玻璃底 + 圆角 + 分组竖线 + 右端 Ask Agent）。
// 选中时上方浮出色板条（neutral/blue/green/orange/red/violet + 复制 + 删除）。
import { useEffect, useRef, useState } from 'react'
import { useT } from '../../i18n'
import { useWhiteboardStore } from '../../store/useWhiteboardStore'
import { copyText } from '../../lib/clipboard'
import { useAppStore } from '../../store/useAppStore'
import { TONES, type WhiteboardTone, type WhiteboardTool } from '../../lib/whiteboard'
import {
  ArrowIcon,
  CardIcon,
  CommentIcon,
  CopyIcon,
  CursorIcon,
  HandIcon,
  MoreIcon,
  NoteIcon,
  ShapeIcon,
  SparkleIcon,
  TextIcon,
  TrashIcon,
} from './icons'

const TOOL_DEFS: { tool: WhiteboardTool; key: string; Icon: typeof CursorIcon }[] = [
  { tool: 'select', key: 'wb.tool.select', Icon: CursorIcon },
  { tool: 'hand', key: 'wb.tool.hand', Icon: HandIcon },
  { tool: 'text', key: 'wb.tool.text', Icon: TextIcon },
  { tool: 'card', key: 'wb.tool.card', Icon: CardIcon },
  { tool: 'note', key: 'wb.tool.note', Icon: NoteIcon },
  { tool: 'shape', key: 'wb.tool.shape', Icon: ShapeIcon },
  { tool: 'arrow', key: 'wb.tool.arrow', Icon: ArrowIcon },
  { tool: 'comment', key: 'wb.tool.comment', Icon: CommentIcon },
]

/** 分组竖线：选择/手 | 内容 | 连接/注释（与参考图的四组一致）。 */
const SEPARATOR_AFTER: WhiteboardTool[] = ['hand', 'comment']

export default function WhiteboardToolbar() {
  const t = useT()
  const tool = useWhiteboardStore((s) => s.tool)
  const selection = useWhiteboardStore((s) => s.selection)
  const scene = useWhiteboardStore((s) => s.scene)
  const askOpen = useWhiteboardStore((s) => s.askOpen)
  const canUndo = useWhiteboardStore((s) => s.past.length > 0)
  const canRedo = useWhiteboardStore((s) => s.future.length > 0)

  const [menuOpen, setMenuOpen] = useState(false)
  const menuRef = useRef<HTMLDivElement>(null)

  useEffect(() => {
    if (!menuOpen) return
    const onDown = (e: PointerEvent): void => {
      if (menuRef.current?.contains(e.target as Node)) return
      setMenuOpen(false)
    }
    window.addEventListener('pointerdown', onDown, true)
    return () => window.removeEventListener('pointerdown', onDown, true)
  }, [menuOpen])

  const selectedEls = scene.elements.filter((el) => selection.includes(el.id))
  const tone = selectedEls.length && selectedEls.every((el) => (el.tone ?? 'neutral') === (selectedEls[0].tone ?? 'neutral'))
    ? (selectedEls[0].tone ?? 'neutral')
    : null

  const st = useWhiteboardStore.getState()

  const copyJson = async (): Promise<void> => {
    const ok = await copyText(JSON.stringify(useWhiteboardStore.getState().scene, null, 2))
    useAppStore.getState().showToast(t(ok ? 'wb.shareCopied' : 'wb.shareFailed'), ok ? 'ok' : 'error')
    setMenuOpen(false)
  }

  return (
    <>
      {selection.length > 0 && !askOpen && (
        <div className="wb-selbar hai-toolbar" role="group" aria-label={t('wb.selectionBar')}>
          <span className="wb-sel-count hai-toolbar-label">{t('wb.selected').replace('{n}', String(selection.length))}</span>
          <div className="wb-swatches" role="group" aria-label={t('wb.tone')}>
            {TONES.map((toneName) => (
              <button
                key={toneName}
                type="button"
                className={`wb-swatch tone-${toneName}${tone === toneName ? ' on' : ''}`}
                title={t(`wb.tone.${toneName}`)}
                aria-label={t(`wb.tone.${toneName}`)}
                aria-pressed={tone === toneName}
                onClick={() => useWhiteboardStore.getState().setTone(toneName as WhiteboardTone)}
              />
            ))}
          </div>
          <span className="hai-toolbar-sep" aria-hidden="true" />
          <button
            type="button"
            className="hai-toolbar-btn hai-toolbar-icon"
            title={t('wb.duplicate')}
            aria-label={t('wb.duplicate')}
            onClick={() => useWhiteboardStore.getState().duplicateSelected()}
          >
            <CopyIcon size={15} />
          </button>
          <button
            type="button"
            className="hai-toolbar-btn hai-toolbar-icon"
            title={t('wb.delete')}
            aria-label={t('wb.delete')}
            onClick={() => useWhiteboardStore.getState().removeSelected()}
          >
            <TrashIcon size={15} />
          </button>
        </div>
      )}

      <div className="wb-toolbar hai-toolbar" role="toolbar" aria-label={t('wb.toolbar')}>
        {TOOL_DEFS.map(({ tool: name, key, Icon }) => (
          <span key={name} style={{ display: 'contents' }}>
            <button
              type="button"
              className={`wb-tool hai-toolbar-btn hai-toolbar-icon${tool === name ? ' on' : ''}`}
              title={t(key)}
              aria-label={t(key)}
              aria-pressed={tool === name}
              onClick={() => useWhiteboardStore.getState().setTool(name)}
            >
              <Icon size={17} />
            </button>
            {SEPARATOR_AFTER.includes(name) && <span className="hai-toolbar-sep" aria-hidden="true" />}
          </span>
        ))}

        <div className="wb-more-wrap" ref={menuRef}>
          <button
            type="button"
            className={`wb-tool hai-toolbar-btn hai-toolbar-icon${menuOpen ? ' on' : ''}`}
            title={t('wb.tool.more')}
            aria-label={t('wb.tool.more')}
            aria-haspopup="menu"
            aria-expanded={menuOpen}
            onClick={() => setMenuOpen((v) => !v)}
          >
            <MoreIcon size={17} />
          </button>
          {menuOpen && (
            <div className="wb-menu" role="menu">
              <button type="button" className="wb-menu-item" role="menuitem" disabled={!canUndo} onClick={() => { st.undo(); setMenuOpen(false) }}>
                {t('wb.undo')}<span className="wb-menu-kbd">⌘Z</span>
              </button>
              <button type="button" className="wb-menu-item" role="menuitem" disabled={!canRedo} onClick={() => { st.redo(); setMenuOpen(false) }}>
                {t('wb.redo')}<span className="wb-menu-kbd">⇧⌘Z</span>
              </button>
              <div className="wb-menu-sep" />
              <button type="button" className="wb-menu-item" role="menuitem" disabled={!selection.length} onClick={() => { st.duplicateSelected(); setMenuOpen(false) }}>
                {t('wb.duplicate')}<span className="wb-menu-kbd">⌘D</span>
              </button>
              <button type="button" className="wb-menu-item danger" role="menuitem" disabled={!selection.length} onClick={() => { st.removeSelected(); setMenuOpen(false) }}>
                {t('wb.delete')}<span className="wb-menu-kbd">⌫</span>
              </button>
              <div className="wb-menu-sep" />
              <button
                type="button"
                className="wb-menu-item"
                role="menuitem"
                onClick={() => {
                  const s = useWhiteboardStore.getState()
                  // 示例是整板替换，不是追加：非空场景先确认；空板直接插入。
                  if (s.scene.elements.length > 0 && !window.confirm(t('wb.insertExampleConfirm'))) return
                  s.insertExampleTemplate()
                  setMenuOpen(false)
                }}
              >
                {t('wb.insertExample')}
              </button>
              <button type="button" className="wb-menu-item" role="menuitem" onClick={() => void copyJson()}>
                {t('wb.copyJson')}
              </button>
            </div>
          )}
        </div>

        <button
          type="button"
          className={`wb-ask-btn hai-toolbar-btn${askOpen ? ' on' : ''}`}
          aria-pressed={askOpen}
          onClick={() => useWhiteboardStore.getState().setAskOpen(!askOpen)}
        >
          <SparkleIcon size={15} />
          {t('wb.ask')}
        </button>
      </div>
    </>
  )
}
