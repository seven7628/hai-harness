// 一个 ArtifactNode：Board 上的「产物卡片」（Phase 2A 只读）。
//
// 为什么这里不自己实现拖动：拖动是**画布级**手势（pointer capture + rAF 合并 + 多选一起
// 移动），节点只上报起点。节点内部自己拖会让「选中多个一起拖」「拖到画布外继续跟手」
// 这两件事各写一遍，且每帧都写一次 React 历史。
import { useEffect, useState } from 'react'
import { useT } from '../../i18n'
import { useBoardStore } from '../../store/useBoardStore'
import { useAppStore } from '../../store/useAppStore'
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
  const coverKey = `${artifactId}@${version}`
  const cover = useBoardStore((s) => s.covers[coverKey])
  // 标题是产物自己的名字，文件名只是副信息：多页面产物里两个 index.html 靠它区分。
  const title = useAppStore((s) => s.artifacts.items.find((a) => a.id === artifactId)?.title ?? '')
  const file = entry.split('/').filter(Boolean).pop() || artifactId
  const label = title.trim() || file
  // 封面三态：loading 骨架 / ok 图 / fail 说明。store 只缓存成功结果，失败不重试；
  // 这里等一次 loadCover 的 Promise 再判，避免把「还没回来」误报成「不可用」。
  const [coverState, setCoverState] = useState<'loading' | 'ok' | 'fail'>('loading')

  useEffect(() => {
    if (cover) {
      setCoverState('ok')
      return
    }
    let alive = true
    setCoverState('loading')
    void useBoardStore.getState().loadCover(artifactId, version).then(() => {
      if (!alive) return
      setCoverState(useBoardStore.getState().covers[coverKey] ? 'ok' : 'fail')
    })
    return () => { alive = false }
  }, [artifactId, version, coverKey, cover])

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
      title={`${entry || artifactId}\n${t('bd.node.open')}`}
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
        <span className="board-node-label" title={entry || artifactId}>{label}</span>
        <span className="board-node-ver">{t('bd.node.version').replace('{n}', String(version))}</span>
      </div>
      <div className="board-node-shot">
        {coverState === 'ok' && cover ? (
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
      </div>
    </div>
  )
}
