import { useState } from 'react'
import type { LibraryItem } from '../../platform/types'
import './library.css'

function basename(p: string | null): string {
  if (!p) return '未归属项目'
  const parts = p.split(/[\\/]/).filter(Boolean)
  return parts[parts.length - 1] ?? p
}

function ago(iso: string): string {
  const t = Date.parse(iso)
  if (!Number.isFinite(t)) return ''
  const s = Math.max(0, Math.round((Date.now() - t) / 1000))
  if (s < 60) return `${s} 秒前`
  if (s < 3600) return `${Math.round(s / 60)} 分钟前`
  if (s < 86400) return `${Math.round(s / 3600)} 小时前`
  return `${Math.round(s / 86400)} 天前`
}

export function LibraryCard({ item, onOpen }: { item: LibraryItem; onOpen: (item: LibraryItem) => void }) {
  // 封面可能还没截（新产物）或文件被删：碎图比占位更糟。记住失败的 URL 而不是布尔值 ——
  // 封面重截后 URL 的 ?v= 会变，新的 URL 自动再试一次。
  const [failedCover, setFailedCover] = useState<string | null>(null)
  const showCover = !!item.coverUrl && failedCover !== item.coverUrl
  return (
    <button
      type="button"
      className={`library-card${item.folderMissing ? ' library-card--missing' : ''}`}
      onClick={() => onOpen(item)}
      title={item.folderMissing ? '产物文件夹已丢失' : item.root}
    >
      <div className="library-card__cover">
        {showCover ? (
          <img
            src={item.coverUrl!}
            alt=""
            loading="lazy"
            draggable={false}
            onError={() => setFailedCover(item.coverUrl)}
          />
        ) : (
          <div className="library-card__placeholder" aria-hidden="true">
            {item.type}
          </div>
        )}
        <span className="library-card__type">{item.typeTitle || item.type}</span>
        <span className="library-card__version">v{item.version}</span>
      </div>
      <div className="library-card__body">
        <div className="library-card__title">{item.title || item.id}</div>
        <div className="library-card__meta">
          <span>{basename(item.project)}</span>
          <span className="library-card__dot">·</span>
          <span>{ago(item.updatedAt)}</span>
          {/* 对话归属（P1）：Ask/评论只投给 owner 会话，用户得看得见它是否还在线。 */}
          <span className="library-card__dot">·</span>
          <span className={`library-card__owner${item.owner?.live ? '' : ' library-card__owner--offline'}`}>
            {item.owner
              ? `对话 ${item.owner.live ? '在线' : '离线'}`
              : '无对话会话'}
          </span>
        </div>
        <div className="library-card__entry" title={item.entry ?? ''}>
          {item.entry ?? '入口未知'}
        </div>
        {item.folderMissing ? <div className="library-card__missing">文件夹丢失</div> : null}
      </div>
    </button>
  )
}
