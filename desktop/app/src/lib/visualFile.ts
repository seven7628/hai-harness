// 可视类文件（二进制/富媒体）判定 —— 右侧文件栏预览入口与「产出后自动打开」共用的
// **单一事实源**。
//
// 为什么必须抽出来：同一批扩展名此前散在 components/ArtifactCard.tsx（BROWSER_EXTS /
// PDF_EXTS / XLSX_EXTS）与各处零散判定里。本次改动要让**三个消费方**（产出卡主按钮分派、
// 文件栏 binary 分支的预览入口、store 的自动打开）对「哪些算可视类」给出完全一致的答案 ——
// 三份各写一遍必然漂移，而后果是静默的：卡片能预览、文件栏没有入口、或者自动打开时
// 判定成文本而不打开，用户只会感到「有时行有时不行」。
//
// 边界（产品口径，2026-09 用户拍板；2026-11 办公三件套改纯前端渲染）：
//   - rgb/image/browser（html/svg）→ 应用内**能**渲染 → 自动打开 + 给预览入口。
//   - xlsx/docx/pptx → 应用内**有**预览通道：file{mode:'preview'} 里用 docx-preview /
//     pptxviewjs / SheetJS 直接解析（字节来自 fs:read-binary，见 useAppStore 的
//     openPreviewTab）→ 自动打开 + 给预览入口。旧版 .doc/.ppt 仍归入这一类，由渲染器
//     给出「纯前端读不了，用完整应用打开」的明确出口。
//   - zip 等**确实没有**通道的格式 → 不自动打开，文件栏给「用默认程序打开」这条真实出口
//     （而不是指一个不存在的按钮）。
//   - 文本类（md/go/txt/代码）→ **不**自动打开：每次改代码都抢视线会刷屏（用户明确要求）。

/** 扩展名（小写，不含点）。`foo`（无扩展名）与 `.gitignore`（点开头）都返回 ''。 */
export function extOf(name: string): string {
  const i = name.lastIndexOf('.')
  return i > 0 ? name.slice(i + 1).toLowerCase() : ''
}

/** 图片扩展名：与既有图片通道（ArtifactCard 的类型图标 / Go 侧 read_file 的图片分支）同集合。 */
export const IMAGE_EXTS = new Set(['png', 'jpg', 'jpeg', 'gif', 'webp', 'bmp'])
/** 浏览器可直接渲染的（html/svg → 内嵌浏览器 file://）。 */
export const BROWSER_EXTS = new Set(['html', 'htm', 'svg'])
/**
 * PDF：单列一类，语义与 browser 不同 —— 前者「预览文档」（Chromium 自带 PDF viewer），
 * 后者「打开网页」。渲染通道是同一条内嵌浏览器（见 store.openHtmlInBrowser），
 * 分开只为按钮文案与图标各走各的（后续给 PDF 加翻页/缩放也只动这一支）。
 */
export const PDF_EXTS = new Set(['pdf'])
/**
 * Excel 工作簿（.xlsx/.xlsm/.xls）：二进制容器（zip + XML），由预览注册表里的 xlsx 渲染器
 * 在渲染进程内用 SheetJS 解析（字节来自 fs:read-binary），不再经 bridge 转 HTML。
 * .xls 是 OLE2 老格式，SheetJS 能读；.xlsm 只是 macroEnabled 的同一个 OOXML 容器。
 */
export const XLSX_EXTS = new Set(['xlsx', 'xlsm', 'xls'])
/**
 * Word 文档（.docx/.docm）与 PowerPoint 演示文稿（.pptx/.pptm）：与 xlsx 同一条字节通道
 * （fs:read-binary → docx-preview / pptxviewjs），只是渲染器不同。
 *
 * .docm/.pptm 也列进来：它们是**同一个 OOXML 容器**（只是 content type 标了 macroEnabled），
 * docx-preview 与 pptxviewjs 都能直接读。.doc/.ppt 是 OLE2 老格式，纯前端库读不了 ——
 * 仍列进来，由渲染器给出明确的失败原因与「用完整应用打开」的出口。
 */
export const DOCX_EXTS = new Set(['docx', 'docm', 'doc'])
export const PPTX_EXTS = new Set(['pptx', 'pptm', 'ppt'])

/** 可视类文件的渲染通道（决定用哪个既有 store 动作打开）。 */
export type VisualKind = 'pdf' | 'xlsx' | 'docx' | 'pptx' | 'image' | 'browser'

/**
 * 可视类判定：返回渲染通道，非可视类（含文本类与无应用内预览的 zip/音视频等）返回 undefined。
 *
 * 注意 CSV/TSV 不在其中：它是**文本**，文件栏能内联渲染成表格（CsvPreview），
 * 故走既有产出卡/文件栏文本通道，不参与「自动打开」。
 */
export function visualKindOf(path: string): VisualKind | undefined {
  if (!path) return undefined
  const ext = extOf(path)
  if (!ext) return undefined
  if (PDF_EXTS.has(ext)) return 'pdf'
  if (XLSX_EXTS.has(ext)) return 'xlsx'
  if (DOCX_EXTS.has(ext)) return 'docx'
  if (PPTX_EXTS.has(ext)) return 'pptx'
  if (IMAGE_EXTS.has(ext)) return 'image'
  if (BROWSER_EXTS.has(ext)) return 'browser'
  return undefined
}

/** 是否可视类（规则 1 的判定入口；CSV 明确不算，见 visualKindOf 说明）。 */
export function isVisualPath(path: string): boolean {
  return visualKindOf(path) !== undefined
}
