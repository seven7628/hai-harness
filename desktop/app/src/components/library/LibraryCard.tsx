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
  return (
    <button
      type="button"
      className={`library-card${item.folderMissing ? ' library-card--missing' : ''}`}
      onClick={() => onOpen(item)}
      title={item.folderMissing ? '产物文件夹已丢失' : item.root}
    >
      <div className="library-card__cover">
        {item.coverUrl ? (
          <img src={item.coverUrl} alt="" loading="lazy" draggable={false} />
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
        </div>
        <div className="library-card__entry" title={item.entry ?? ''}>
          {item.entry ?? '入口未知'}
        </div>
        {item.folderMissing ? <div className="library-card__missing">文件夹丢失</div> : null}
      </div>
    </button>
  )
}
