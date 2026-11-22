// 一个 ArtifactNode：Board 上的「产物卡片」（Phase 2A 只读）。
//
// 为什么这里不自己实现拖动：拖动是**画布级**手势（pointer capture + rAF 合并 + 多选一起
// 移动），节点只上报起点。节点内部自己拖会让「选中多个一起拖」「拖到画布外继续跟手」
// 这两件事各写一遍，且每帧都写一次 React 历史。
import { useEffect, useState } from 'react'
import { useT } from '../../i18n'
import { useBoardStore } from '../../store/useBoardStore'
import { useAppStore } from '../../store/useAppStore'
import {
  coverKeyFor,
  isFollowLatest,
  latestVersionOf,
  resolvedArtifactVersion,
  type ArtifactNode,
} from '../../lib/board'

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
  // follow latest（version=0）时，卡片上显示/取图的都是**解析后的**版本：
  //   · 直接拿 0 去拼缓存键会得到 `id@0` —— 那不是真实版本，永远取不到图；
  //   · 直接渲染 "v0" 会让用户以为产物只有第 0 版。
  // latest 来自产物列表（只带 latest，不花 IPC）；未知时 effective=0 → 显示"等待最新版本"。
  const latest = useAppStore((s) => latestVersionOf(s.artifacts.items, artifactId))
  const following = isFollowLatest(node.artifact)
  const effective = resolvedArtifactVersion(node.artifact, latest)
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

  useEffect(() => {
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
  }, [artifactId, effective, coverKey, cover])

  return (
    <div
      className={`board-node${selected ? ' is-selected' : ''}${following ? ' is-following' : ''}`}
      style={{ left: node.frame.x, top: node.frame.y, width: node.frame.w, height: node.frame.h }}
      data-board-node-id={node.id}
      data-artifact-id={artifactId}
      // 线上/文档里的原始引用（0 = follow latest）：既有 e2e 断言的是这个值。
      data-artifact-version={version}
      data-artifact-effective-version={effective || undefined}
      data-board-follow-latest={following ? '1' : undefined}
      data-node-kind="artifact"
      role="button"
      tabIndex={0}
      aria-label={`${label} · ${versionText}`}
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
        <span
          className={`board-node-ver${following ? ' is-follow' : ''}`}
          data-board-node-version-label={versionText}
        >
          {versionText}
        </span>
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
