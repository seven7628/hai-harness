import './library.css'

export function LibraryToolbar({
  query,
  type,
  types,
  count,
  onQuery,
  onType,
}: {
  query: string
  type: string
  types: string[]
  count: number
  onQuery: (v: string) => void
  onType: (v: string) => void
}) {
  return (
    <div className="library-toolbar">
      <div className="library-toolbar__head">
        <div>
          <div className="library-toolbar__title">产物</div>
          <div className="library-toolbar__sub">所有工作区落盘的成果 · 入口、版本与封面</div>
        </div>
        <div className="library-toolbar__count">{count} 个</div>
      </div>
      <div className="library-toolbar__filters">
        <input
          value={query}
          onChange={(e) => onQuery(e.target.value)}
          placeholder="搜索标题或项目…"
          aria-label="搜索产物"
        />
        <select value={type} onChange={(e) => onType(e.target.value)} aria-label="按类型筛选">
          <option value="">全部类型</option>
          {types.map((t) => (
            <option key={t} value={t}>
              {t}
            </option>
          ))}
        </select>
      </div>
    </div>
  )
}
