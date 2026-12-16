// views.tsx —— 需要**本地态**或 hooks 的块组件（S2：Table 的排序/筛选/分页、Tabs 的切换、
// Image 的本地资源解析、Code 的高亮）。registry.ts 保持「数据 + 纯函数」，这些进 .tsx。
//
// 三条纪律：
//   1. **本地态不持久、不回传**（协议 §6）：Tabs 选中、Table 排序/筛选/翻页刷新即失；
//      它们也**绝不**发动作消息（S3 才开始有动作）。所以这里没有 props 回调。
//   2. **a11y 不在这里声明块根**：compound widget 的**内部** ARIA（tablist/tab/aria-selected/
//      aria-sort/aria-valuenow）属于组件结构，不是「第二套块声明」—— 块根仍然只由
//      a11y.ts 的 `withBlockA11y` 展开（scripts/test-block-spec.mjs 的反向钉子只钉块根）。
//   3. **只用设计 token**（blocks.css 负责长相）：这里不写颜色/字号，只写 DOM 与状态。
//   4. **块根不在这些组件里**：`registry.render` 包一层 DOM（.blk-table-wrap / .blk-tabs /
//      .blk-img / .blk-code），a11y.ts 的 `cloneElement` 才有真元素可挂 role/aria ——
//      挂在组件元素上会被 React 当 props 丢掉（首版就踩了，脚本的「块根缺 data-a11y」抓住）。
import { useId, useState, type ReactNode } from 'react'
import type { Translator } from './a11y'
import { CodeBlock, MarkdownImage } from '../markdown'
import { useHostWorkspace } from '../../host/panels'

/** 一行表格的窄化结果（校验已过；渲染只做防御性读取，不重写规则）。 */
export type TableCol = { key: string; label: string }
export type TableCols = TableCol[]
export type TableRows = string[][]

/** >50 行才分页，每页 20 行（§3.2；阈值只在这里改）。 */
export const TABLE_PAGINATE_OVER = 50
export const TABLE_PAGE_SIZE = 20

/**
 * cols 窄化：`[label]` 或 `[key,label]` → `{key,label}`（W15-S3）。
 *
 * `key` 在 S2 里**零消费者**（排序/筛选/渲染全按下标），却让每张表为它白付 ~9 token。
 * 现在它可选：省掉时用下标补（`key ?? String(index)`），两元组**继续收**（既有 fixture
 * 与用户会话回放里有大量旧写法）。`key` 的唯一消费者是 `<th data-col>`：调试/探针与
 * 「这一列是谁」的稳定标识 —— 它不参与排序与筛选，那是下标的活。
 */
export function narrowCols(v: unknown): TableCols {
  if (!Array.isArray(v)) return []
  return v.flatMap((p, i): TableCol[] => {
    if (!Array.isArray(p)) return []
    if (p.length === 1 && typeof p[0] === 'string') return [{ key: String(i), label: p[0] }]
    if (p.length === 2 && typeof p[0] === 'string' && typeof p[1] === 'string') return [{ key: p[0], label: p[1] }]
    return []
  })
}

export function narrowRows(v: unknown): TableRows {
  if (!Array.isArray(v)) return []
  return v.filter((r): r is string[] => Array.isArray(r) && r.every((c) => typeof c === 'string'))
}

/** 排序比较：两边都是数字就按数值（`10 < 9` 是字符串比较的经典错），否则按字典序。 */
function compareCells(a: string, b: string): number {
  const na = Number(a)
  const nb = Number(b)
  if (a.trim() !== '' && b.trim() !== '' && Number.isFinite(na) && Number.isFinite(nb)) return na - nb
  return a < b ? -1 : a > b ? 1 : 0
}

/** 数字列判据：整列（至少一格）都是数字（可带千分位 / 小数 / 百分号）→ 右对齐 + tabular-nums。 */
const NUMERIC_CELL = /^[-+]?[\d,]+(?:\.\d+)?%?$/
function numericCols(cols: TableCols, rows: TableRows): boolean[] {
  return cols.map((_, ci) => {
    let seen = false
    for (const row of rows) {
      const v = (row[ci] ?? '').trim()
      if (v === '') continue
      if (!NUMERIC_CELL.test(v)) return false
      seen = true
    }
    return seen
  })
}

interface TableViewProps {
  cols: TableCols
  rows: TableRows
  sortable: boolean
  filter: boolean
  caption: string
  t: Translator
}

/**
 * Table：排序/筛选/分页**全在本地**（不回传、不持久、不发动作）。
 *
 * 无障碍：`<caption>` 永远在（没有 caption 时视觉隐藏但语义仍在 —— 表必须有名字），
 * 表头是 `<button>`（可聚焦、回车/空格可点），`aria-sort` 说真话；排序的方向另有箭头
 * （颜色/图形不是唯一编码）。
 */
export function TableView({ cols, rows, sortable, filter, caption, t }: TableViewProps) {
  const [sort, setSort] = useState<{ col: number; dir: 1 | -1 } | null>(null)
  const [query, setQuery] = useState('')
  const [page, setPage] = useState(0)

  const needle = query.trim().toLowerCase()
  const filtered = needle ? rows.filter((r) => r.some((c) => c.toLowerCase().includes(needle))) : rows
  const sorted = sort
    ? [...filtered].sort((a, b) => compareCells(a[sort.col] ?? '', b[sort.col] ?? '') * sort.dir)
    : filtered
  const paginated = sorted.length > TABLE_PAGINATE_OVER
  const pages = paginated ? Math.max(1, Math.ceil(sorted.length / TABLE_PAGE_SIZE)) : 1
  const cur = Math.min(page, pages - 1)
  const shown = paginated ? sorted.slice(cur * TABLE_PAGE_SIZE, (cur + 1) * TABLE_PAGE_SIZE) : sorted
  const nums = numericCols(cols, rows)

  const header = (i: number, { key, label }: TableCol) => {
    const active = sort && sort.col === i ? sort.dir : 0
    const ariaSort = active === 1 ? 'ascending' : active === -1 ? 'descending' : 'none'
    const num = nums[i] ? '1' : undefined
    if (!sortable) {
      return (
        <th key={i} scope="col" data-col={key} data-num={num} aria-sort={ariaSort}>
          {label}
        </th>
      )
    }
    return (
      <th key={i} scope="col" data-col={key} data-num={num} aria-sort={ariaSort}>
        <button
          type="button"
          className="blk-th-btn"
          data-active={active ? 'true' : undefined}
          aria-label={t('blocks.table.sortAria').replace('{col}', label)}
          onClick={() => setSort(active === 0 ? { col: i, dir: 1 } : active === 1 ? { col: i, dir: -1 } : null)}
        >
          {label}
          <span className="blk-th-dir" aria-hidden="true">
            {active === 1 ? '↑' : active === -1 ? '↓' : '↕'}
          </span>
        </button>
      </th>
    )
  }

  return (
    <>
      {filter ? (
        <div className="blk-table-tools">
          <input
            type="search"
            className="blk-filter"
            value={query}
            placeholder={t('blocks.table.filterPlaceholder')}
            aria-label={t('blocks.table.filterAria')}
            onChange={(e) => {
              setQuery(e.target.value)
              setPage(0)
            }}
          />
        </div>
      ) : null}
      <div className="blk-table-scroll">
        <table className="blk-table">
          <caption className={caption ? 'blk-table-cap' : 'blk-table-cap blk-sr'}>{caption || t('blocks.table.caption')}</caption>
          <thead>
            <tr>{cols.map((col, i) => header(i, col))}</tr>
          </thead>
          <tbody>
            {shown.length ? (
              shown.map((row, ri) => (
                <tr key={ri}>
                  {cols.map((_, ci) => (
                    <td key={ci} data-num={nums[ci] ? '1' : undefined}>{row[ci] ?? ''}</td>
                  ))}
                </tr>
              ))
            ) : (
              <tr>
                <td className="blk-table-empty" colSpan={Math.max(1, cols.length)}>
                  {t('blocks.table.empty')}
                </td>
              </tr>
            )}
          </tbody>
        </table>
      </div>
      {paginated ? (
        <div className="blk-table-pager">
          <button type="button" className="blk-page-btn" disabled={cur <= 0} onClick={() => setPage(cur - 1)} aria-label={t('blocks.table.prevAria')}>
            ‹
          </button>
          <span className="blk-page-info">
            {t('blocks.table.page').replace('{page}', String(cur + 1)).replace('{pages}', String(pages))}
          </span>
          <button type="button" className="blk-page-btn" disabled={cur >= pages - 1} onClick={() => setPage(cur + 1)} aria-label={t('blocks.table.nextAria')}>
            ›
          </button>
          <span className="blk-page-total">{t('blocks.table.total').replace('{n}', String(sorted.length))}</span>
        </div>
      ) : null}
    </>
  )
}

interface TabItem {
  label: string
  content: ReactNode
}

/**
 * Tabs：本地切换态（不持久、不回传）。
 *
 * 面板语义（role=tabpanel + id + aria-labelledby + hidden）由**这一层**统一给：`Tab` 块的
 * 根是 `BlockView` 组件元素，`cloneElement` 只能把 props 传给组件（会被丢掉），挂不到 DOM 上。
 * 所以 `Tab` 自己刻意无角色（内容容器），一个 tabpanel 对应一个 wrapper —— 不重复声明。
 */
export function TabsView({ tabs, t }: { tabs: TabItem[]; t: Translator }) {
  const reactId = useId()
  const [active, setActive] = useState(0)
  const cur = Math.min(active, Math.max(0, tabs.length - 1))
  const tabId = (i: number) => `${reactId}-tab-${i}`
  const panelId = (i: number) => `${reactId}-panel-${i}`
  return (
    <>
      <div className="blk-tablist" role="tablist" aria-label={t('blocks.a11y.tabs')}>
        {tabs.map((tb, i) => (
          <button
            key={i}
            type="button"
            role="tab"
            id={tabId(i)}
            className="blk-tab"
            aria-selected={i === cur}
            aria-controls={panelId(i)}
            tabIndex={i === cur ? 0 : -1}
            data-active={i === cur ? 'true' : undefined}
            onClick={() => setActive(i)}
          >
            {tb.label}
          </button>
        ))}
      </div>
      <div className="blk-tabpanes">
        {tabs.map((tb, i) => (
          <div className="blk-tabwrap" key={i} id={panelId(i)} role="tabpanel" aria-labelledby={tabId(i)} hidden={i !== cur}>
            {tb.content}
          </div>
        ))}
      </div>
    </>
  )
}

/** Image：本地/远程判定与「读不到要说原因」的降级**全部复用 markdown 的既有策略**。 */
export function ImageView({ src, alt, title }: { src: string; alt: string; title?: string }) {
  const workspace = useHostWorkspace()
  return <MarkdownImage src={src} alt={alt} title={title} baseDir={workspace} workspace={workspace} />
}

/** Code：复用 markdown 的 CodeBlock（shiki 主题/缓存/复制按钮都在那一层，不新开引擎）。 */
export function CodeView({ code, language }: { code: string; language?: string }) {
  return <CodeBlock lang={language || 'text'} code={code} />
}
