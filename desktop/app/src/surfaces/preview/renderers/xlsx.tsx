// xlsx 渲染器：SheetJS 在渲染进程内读工作簿，逐工作表渲染成 HTML 表格（2026-11 办公预览纯前端化）。
//
// 为什么用 SheetJS：它是唯一同时覆盖 .xlsx/.xlsm/.xls 的成熟纯前端库（MIT/Apache-2.0 双许可），
// 体积也比「转 HTML 的受管 Python」可控；代价是样式不还原（只保留值 + 合并单元格 + 数字格式），
// 面板顶部固定一条能力提示。
//
// 性能闸：一张 10 万行的表直接塞 DOM 会卡死面板。超过 MAX_ROWS × MAX_COLS 时只渲染左上角
// 一块并在 bar 里如实说「仅显示前 N 行 × M 列」—— 不静默截断，也不假装完整。
import { useEffect, useMemo, useState } from 'react'
import { useT } from '../../../i18n'
import { bridge } from '../../../lib/bridge'
import { displayPath } from '../../../lib/localAsset'
import { useAppStore } from '../../../store/useAppStore'
import type { PreviewProps } from '../types'
import { useOfficeBytes } from '../useOfficeBytes'
import OfficeStatus from './OfficeStatus'

import { sheetTable } from '../xlsxTable'
import type { TableResult, XlsxModule } from '../xlsxTable'

type Workbook = {
  SheetNames: string[]
  Sheets: Record<string, unknown>
}
type Loaded = { mod: XlsxModule; wb: Workbook; names: string[] }

export default function XlsxPreview({ file, reloadKey }: PreviewProps) {
  const t = useT()
  const workspace = useAppStore((s) => s.workspace) ?? ''
  const { phase, reload } = useOfficeBytes(file, reloadKey)
  const [loaded, setLoaded] = useState<Loaded | null>(null)
  const [active, setActive] = useState(0)
  const [parseError, setParseError] = useState('')

  useEffect(() => {
    if (phase.kind !== 'ready') return
    let alive = true
    setLoaded(null)
    setActive(0)
    setParseError('')
    ;(async () => {
      const mod = await import('xlsx')
      const wb = mod.read(phase.bytes, { type: 'array', cellDates: true, cellNF: true }) as unknown as Workbook
      if (!alive) return
      if (!wb.SheetNames?.length) throw new Error('工作簿里没有工作表')
      setLoaded({ mod, wb, names: wb.SheetNames })
    })().catch((e: unknown) => {
      if (alive) setParseError(e instanceof Error ? e.message : String(e))
    })
    return () => { alive = false }
  }, [phase])

  const name = loaded?.names[active] ?? ''
  const table = useMemo<TableResult | null>(() => {
    if (!loaded || !name) return null
    try {
      return sheetTable(loaded.mod, loaded.wb.Sheets[name])
    } catch {
      // 单张表读不出来（定义损坏）不该把整个工作簿变成失败态：其它表仍可切换查看。
      return { empty: true }
    }
  }, [loaded, name])

  const openFull = () => { void bridge?.openPath?.(file.path) }

  if (phase.kind === 'reading') {
    return <OfficeStatus kind="xlsx" state="reading" filePath={file.path} />
  }
  if (phase.kind === 'failed') {
    return <OfficeStatus kind="xlsx" state="failed" filePath={file.path} reason={phase.reason} onRetry={reload} onOpenFull={openFull} />
  }
  if (parseError) {
    return <OfficeStatus kind="xlsx" state="failed" filePath={file.path} reason={parseError} onRetry={reload} onOpenFull={openFull} />
  }
  if (!loaded) {
    return <OfficeStatus kind="xlsx" state="rendering" filePath={file.path} />
  }

  return (
    <div className="pv-office" data-office-kind="xlsx" data-office-state="ready" data-office-sheet={name} data-office-sheets={loaded.names.length}>
      <div className="pv-office-bar">
        <span>{t('rp.preview.officeApprox.xlsx')}</span>
        <span className="pv-office-path mono" title={file.path}>{displayPath(file.path, workspace)}</span>
        <span className="pv-xlsx-count">{t('rp.preview.xlsxSheetCount').replace('{n}', String(loaded.names.length))}</span>
      </div>
      <div className="pv-xlsx-tabs" role="tablist" aria-label={t('rp.preview.xlsxSheetCount').replace('{n}', String(loaded.names.length))}>
        {loaded.names.map((n, i) => (
          <button
            key={`${n}-${i}`}
            type="button"
            role="tab"
            aria-selected={i === active}
            className="pv-xlsx-tab"
            data-active={i === active ? '1' : '0'}
            onClick={() => setActive(i)}
          >{n}</button>
        ))}
      </div>
      {table?.empty ? (
        <div className="pv-office-hint">{t('rp.preview.xlsxEmpty')}</div>
      ) : (
        <>
          {table?.truncated && (
            <div className="pv-office-hint pv-office-warn">
              {t('rp.preview.xlsxTruncated').replace('{rows}', String(table.rows)).replace('{cols}', String(table.cols))}
            </div>
          )}
          <div className="pv-xlsx-scroll">
            <div className="pv-xlsx-table" dangerouslySetInnerHTML={{ __html: table?.html ?? '' }} />
          </div>
        </>
      )}
    </div>
  )
}
