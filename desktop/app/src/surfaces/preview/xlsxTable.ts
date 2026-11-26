// SheetJS 工作表 → 可放进 DOM 的 <table> 片段（纯函数，可单测）。
//
// 从 xlsx.tsx 抽出来的理由：截断/合并单元格/空表这三条是**数据边界**，不该只能靠
// 浏览器 e2e 的一条正常样本证明。这里只接收 xlsx 模块实例，不 import React/DOM。
import type * as XlsxNS from 'xlsx'

export type XlsxModule = typeof XlsxNS
export type TableResult =
  | { empty: true }
  | { empty?: false; html: string; truncated: boolean; rows: number; cols: number }

/** 单表最多渲染这么多行/列；超出只画左上角并如实告知（避免 10 万行塞 DOM 卡死）。 */
export const MAX_ROWS = 200
export const MAX_COLS = 40

/** 从 sheet_to_html 的整页 HTML 里取 <table> 片段（库会用 <html><head> 包一层）。 */
export function extractTable(html: string): string {
  const start = html.indexOf('<table')
  const end = html.indexOf('</table>')
  if (start < 0 || end < 0) return ''
  return html.slice(start, end + '</table>'.length)
}

export function sheetTable(mod: XlsxModule, ws: unknown): TableResult {
  const sheet = ws as { '!ref'?: string } | undefined
  if (!sheet || !sheet['!ref']) return { empty: true }
  const range = mod.utils.decode_range(sheet['!ref'])
  const rows = range.e.r - range.s.r + 1
  const cols = range.e.c - range.s.c + 1
  const truncated = rows > MAX_ROWS || cols > MAX_COLS
  if (!truncated) {
    return { html: extractTable(mod.utils.sheet_to_html(sheet)), truncated: false, rows, cols }
  }
  // 截断视图：先把可见区域转成 AOA 再建一张临时表（sheet_to_html 的 range 选项在 0.18.5
  // 里不生效，实测只会输出全表 —— 不能靠它）。代价是这一块不保留合并单元格，已如实告知。
  const aoa = mod.utils.sheet_to_json(sheet, {
    header: 1,
    raw: false,
    defval: '',
    range: { s: range.s, e: { r: range.s.r + MAX_ROWS - 1, c: range.s.c + MAX_COLS - 1 } },
  }) as unknown[][]
  const sub = mod.utils.aoa_to_sheet(aoa)
  return { html: extractTable(mod.utils.sheet_to_html(sub)), truncated: true, rows: MAX_ROWS, cols: MAX_COLS }
}
