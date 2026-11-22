// 一个 ArtifactNode：Board 上的「产物卡片」（Phase 2A 只读）。
//
// 为什么这里不自己实现拖动：拖动是**画布级**手势（pointer capture + rAF 合并 + 多选一起
// 移动），节点只上报起点。节点内部自己拖会让「选中多个一起拖」「拖到画布外继续跟手」
// 这两件事各写一遍，且每帧都写一次 React 历史。
import { useEffect } from 'react'
import { useT } from '../../i18n'
import { useBoardStore } from '../../store/useBoardStore'
import type { ArtifactNode } from '../../lib/board'

interface Props {
  node: ArtifactNode
  selected: boolean
  onPointerDown: (e: React.PointerEvent<HTMLDivElement>) => void
  /** 双击 = 进产物标签（Phase 2A 的 FocusView）。 */
  onOpen: () => void
}

export default function ArtifactNodeView({ node, selected, onPointerDown, onOpen }: Props) {
  const t = useT()
  const { artifactId, version, entry } = node.artifact
  // 封面按 (id, version) 缓存：同一产物不同版本是两张图，不能混用。
  const cover = useBoardStore((s) => s.covers[`${artifactId}@${version}`])

  useEffect(() => {
    // 失败保留占位（store 里只重试一次），组件不参与重试策略。
    void useBoardStore.getState().loadCover(artifactId, version)
  }, [artifactId, version])

  const label = entry.split('/').filter(Boolean).pop() || artifactId

  return (
    <div
      className={`board-node${selected ? ' is-selected' : ''}`}
      style={{ left: node.frame.x, top: node.frame.y, width: node.frame.w, height: node.frame.h }}
      data-board-node-id={node.id}
      data-artifact-id={artifactId}
      data-artifact-version={version}
      data-node-kind="artifact"
      role="button"
      tabIndex={0}
      aria-label={`${label} · ${t('bd.node.version').replace('{n}', String(version))}`}
      title={t('bd.node.open')}
      onPointerDown={onPointerDown}
      onDoubleClick={(e) => {
        e.stopPropagation()
        onOpen()
      }}
      onKeyDown={(e) => {
        // 键盘用户不用双击：Enter 就是「打开」。
        if (e.key === 'Enter') {
          e.preventDefault()
          onOpen()
        }
      }}
    >
      <div className="board-node-head">
        <span className="board-node-label">{label}</span>
        <span className="board-node-ver">{t('bd.node.version').replace('{n}', String(version))}</span>
      </div>
      <div className="board-node-shot">
        {cover ? (
          <img src={cover} alt="" draggable={false} />
        ) : (
          <div className="board-node-shot-empty">
            <span className="board-node-shot-entry">{entry || artifactId}</span>
            <span className="board-node-shot-note">{t('bd.node.coverFail')}</span>
          </div>
        )}
      </div>
    </div>
  )
}
