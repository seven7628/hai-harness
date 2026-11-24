// 模板菜单（P1-10）：空白板 / 产品评审 / 知识地图。
//
// 三条口径：
//   ① 应用模板 = **整份替换** nodes/edges（保留标题），走 store 的 commitBoard ——
//      因此它进撤销栈、走正常保存，不直接发布新版本；
//   ② 板上有内容时先确认：一次误点会把整块板换掉（虽然能 undo，但确认比"事后撤销"便宜）；
//   ③ 菜单挂在顶栏（与导出菜单同一套视觉/交互），不做底部悬浮工具条 —— 顶栏才是
//      "文档级动作"的位置。
import { useEffect, useRef, useState } from 'react'
import { useT } from '../../i18n'
import { useAppStore } from '../../store/useAppStore'
import { useBoardStore } from '../../store/useBoardStore'
import { BOARD_TEMPLATES, boardIsEmpty, type BoardTemplateId } from '../../lib/boardTemplates'
import { useOverlayOpen } from '../../lib/boardOverlay'
import { useMenuKeys } from './useMenuKeys'
import ConfirmModal from '../ConfirmModal'
import { ChevronDownIcon, ShapeIcon } from '../whiteboard/icons'

export default function BoardTemplates() {
  const t = useT()
  const ready = useBoardStore((s) => s.ready)
  const [open, setOpen] = useState(false)
  /** 待确认的模板：板非空时先问，空板直接应用。 */
  const [pending, setPending] = useState<BoardTemplateId | null>(null)
  const wrapRef = useRef<HTMLDivElement>(null)
  // K4：模板菜单与确认弹窗都是浮层 —— 打开时画布不接管键盘（否则 ↑↓ 会微移节点、
  // Delete 会删节点、Esc 会先清画布选区而不是关菜单）。确认框算第二个状态，一起登记。
  useOverlayOpen(open || !!pending)
  // K5：与导出菜单同一套键盘语义（↑↓ 循环 / Home / End / Esc 关闭并还焦）。
  const menuRef = useRef<HTMLDivElement>(null)
  const btnRef = useRef<HTMLButtonElement>(null)
  const menuKeys = useMenuKeys({ open, menuRef, onClose: () => setOpen(false), triggerRef: btnRef })

  // 点外面 / Esc 关闭菜单（capture：画布自己的 pointerdown 不该先吃掉这一下）。
  useEffect(() => {
    if (!open) return
    const onDown = (e: PointerEvent): void => {
      if (wrapRef.current?.contains(e.target as Node)) return
      setOpen(false)
    }
    const onKey = (e: KeyboardEvent): void => {
      if (e.key !== 'Escape') return
      e.stopPropagation()
      setOpen(false)
      // 捕获阶段的 Esc 先于菜单容器的 onKeyDown：还焦在这里做（否则焦点掉到 body）。
      btnRef.current?.focus()
    }
    window.addEventListener('pointerdown', onDown, true)
    window.addEventListener('keydown', onKey, true)
    return () => {
      window.removeEventListener('pointerdown', onDown, true)
      window.removeEventListener('keydown', onKey, true)
    }
  }, [open])

  const apply = (id: BoardTemplateId): void => {
    const st = useBoardStore.getState()
    if (!st.ready) {
      useAppStore.getState().showToast(t('bd.tpl.applyFail'), 'error')
      return
    }
    if (!st.applyTemplate(id)) {
      useAppStore.getState().showToast(t('bd.tpl.applyFail'), 'error')
      return
    }
    // 成功提示里带「可撤销」：模板是整份替换，用户需要知道反悔成本很低。
    useAppStore.getState().showToast(t('bd.tpl.applied'), 'ok')
  }

  const choose = (id: BoardTemplateId): void => {
    setOpen(false)
    const st = useBoardStore.getState()
    if (!st.ready) {
      useAppStore.getState().showToast(t('bd.tpl.applyFail'), 'error')
      return
    }
    // 空白板没有内容可丢：不弹确认（"清空一个空板"问一遍只会让人以为出了什么事）。
    if (boardIsEmpty(st.board)) {
      apply(id)
      return
    }
    setPending(id)
  }

  const label = t('bd.tpl')
  return (
    <div className="board-menu-wrap" ref={wrapRef}>
      <button
        ref={btnRef}
        type="button"
        className="wb-share-btn"
        data-board-templates="1"
        title={label}
        aria-label={label}
        aria-haspopup="menu"
        aria-expanded={open}
        disabled={!ready}
        onClick={() => setOpen((v) => !v)}
      >
        <ShapeIcon size={14} />
        {label}
        <ChevronDownIcon size={12} />
      </button>
      {open && (
        <div
          ref={menuRef}
          className="board-menu"
          role="menu"
          aria-label={label}
          data-board-template-menu="1"
          data-board-occluder="1"
          onKeyDown={menuKeys.onKeyDown}
        >
          {BOARD_TEMPLATES.map((tpl) => (
            <button
              key={tpl.id}
              type="button"
              role="menuitem"
              className="board-menu-item"
              data-board-template={tpl.id}
              onClick={() => choose(tpl.id)}
            >
              <span className="board-menu-title">{t(tpl.nameKey)}</span>
              <span className="board-menu-desc">{t(tpl.descKey)}</span>
            </button>
          ))}
        </div>
      )}
      {pending && (
        <ConfirmModal
          title={t('bd.tpl.confirmTitle')}
          message={t('bd.tpl.confirmBody')}
          confirmLabel={t('bd.tpl.confirm')}
          cancelLabel={t('bd.tpl.cancel')}
          danger
          onConfirm={() => { apply(pending); setPending(null) }}
          onCancel={() => setPending(null)}
        />
      )}
    </div>
  )
}
