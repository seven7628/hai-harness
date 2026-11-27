import { useMemo, useState } from 'react'
import type { LibraryItem } from '../../platform/types'
import { LibraryCard } from './LibraryCard'
import { LibraryToolbar } from './LibraryToolbar'
import './library.css'

export function LibraryPage({
  items,
  loading,
  error,
  onOpen,
  onReveal,
  onClose,
  onOpenPlatformHome,
}: {
  items: LibraryItem[]
  loading: boolean
  error: string | null
  onOpen: (item: LibraryItem) => void
  onReveal: (item: LibraryItem) => void
  onClose: () => void
  onOpenPlatformHome: () => void
}) {
  const [query, setQuery] = useState('')
  const [type, setType] = useState('')

  const types = useMemo(() => [...new Set(items.map((i) => i.type))].sort(), [items])
  const filtered = useMemo(() => {
    const q = query.trim().toLowerCase()
    return items.filter((i) => {
      if (type && i.type !== type) return false
      if (!q) return true
      return `${i.title} ${i.project ?? ''} ${i.type}`.toLowerCase().includes(q)
    })
  }, [items, query, type])

  return (
    <div className="library-page">
      <header className="library-page__bar">
        <button type="button" className="library-page__back" onClick={onClose}>
          ‹ 关闭
        </button>
        <span className="library-page__title">产物</span>
        <span className="library-page__spacer" />
        <button type="button" className="library-page__ghost" onClick={onOpenPlatformHome}>
          平台首页
        </button>
      </header>

      <LibraryToolbar
        query={query}
        type={type}
        types={types}
        count={filtered.length}
        onQuery={setQuery}
        onType={setType}
      />

      {error ? <div className="library-page__error">{error}</div> : null}
      {loading ? <div className="library-page__empty">正在扫描产物…</div> : null}
      {!loading && !error && filtered.length === 0 ? (
        <div className="library-page__empty">
          还没有产物。在对话里让 Agent 做一个，或打开平台首页。
        </div>
      ) : null}

      <div className="library-grid">
        {filtered.map((item) => (
          <div
            key={item.id}
            onContextMenu={(e) => {
              e.preventDefault()
              onReveal(item)
            }}
          >
            <LibraryCard item={item} onOpen={onOpen} />
          </div>
        ))}
      </div>
    </div>
  )
}
