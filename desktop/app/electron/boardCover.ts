// boardCover.ts —— 结构化文档（Board / 白板）的**示意封面**（纯函数，不 import electron）。
//
// 为什么需要：board.json / whiteboard.json 交给 Chromium 只会得到一张 JSON 查看器
//（深色 "Pretty-print" 工具栏 + 空白页）—— 那不是封面，是"坏了"的观感（用户反馈的
// 「Board 画布没有封面」）。
//
// 为什么不在离屏窗口里跑真画布：Board 渲染器是应用 renderer 的 React 组件，依赖 store /
// bridge / 原生视图，主进程的离屏窗口里没有这些。折中是按 frame 画一张示意 SVG：
// 卡片/文本/形状 + 标签，等比适配到 640×400。不追求像素还原，只保证「一眼认出是哪块板」；
// 点开后仍然是真正的画布。
//

/** 封面要渲染的最小形状（board node 与 whiteboard element 归一后的结果）。 */
interface CoverShape {
  x: number
  y: number
  w: number
  h: number
  label: string
  kind: string
}

function asRecord(v: unknown): Record<string, unknown> | null {
  return v && typeof v === 'object' && !Array.isArray(v) ? (v as Record<string, unknown>) : null
}

function numOf(v: unknown): number {
  const n = typeof v === 'number' ? v : Number(v)
  return Number.isFinite(n) ? n : 0
}

function escHtml(s: string): string {
  return s.replace(/[&<>"']/g, (c) => ({ '&': '&amp;', '<': '&lt;', '>': '&gt;', '"': '&quot;', "'": '&#39;' } as Record<string, string>)[c] as string)
}

/** 从 BoardDoc / 白板场景里抽出统一形状（frame 或平铺 x/y/w/h 都认）。 */
export function coverShapesOf(doc: unknown): CoverShape[] {
  const d = asRecord(doc)
  if (!d) return []
  const raw = Array.isArray(d.nodes) ? d.nodes : Array.isArray(d.elements) ? d.elements : []
  const out: CoverShape[] = []
  for (const item of raw) {
    const n = asRecord(item)
    if (!n) continue
    const f = asRecord(n.frame) ?? n
    const w = numOf(f.w)
    const h = numOf(f.h)
    if (!(w > 0) || !(h > 0)) continue
    const label = String(n.label ?? n.title ?? n.text ?? n.body ?? '').replace(/\s+/g, ' ').trim()
    out.push({
      x: numOf(f.x),
      y: numOf(f.y),
      w,
      h,
      label: label.length > 48 ? `${label.slice(0, 48)}…` : label,
      kind: String(n.kind ?? n.type ?? ''),
    })
  }
  return out
}

/** 反色板（封面是浅色）：把形状的 kind 映射到一个稳定的浅色填充。 */
const COVER_FILLS: Record<string, string> = {
  artifact: '#ffffff',
  card: '#ffffff',
  text: '#f2f2ef',
  note: '#fff6d8',
  shape: '#eef3f7',
  rect: '#ffffff',
  sticky: '#fff6d8',
}

/**
 * boardCoverHtml 把结构化文档渲染成一张可截图的 HTML（纯函数：主进程与单测共用）。
 *
 * 空文档也返回一张合法的白板面（而不是空字符串）：调用方拿它截图，得到的是"空白板"
 * 而不是一次失败 —— 新建画布本来就没有内容。
 */
export function boardCoverHtml(doc: unknown, opts?: { width?: number; height?: number; title?: string }): string {
  const W = Math.max(160, Math.round(opts?.width ?? 640))
  const H = Math.max(100, Math.round(opts?.height ?? 400))
  const pad = 18
  const shapes = coverShapesOf(doc)
  const title = escHtml(String(opts?.title ?? '').trim())

  let sx = 0
  let sy = 0
  let k = 1
  if (shapes.length) {
    const minX = Math.min(...shapes.map((s) => s.x))
    const minY = Math.min(...shapes.map((s) => s.y))
    const maxX = Math.max(...shapes.map((s) => s.x + s.w))
    const maxY = Math.max(...shapes.map((s) => s.y + s.h))
    const bw = Math.max(1, maxX - minX)
    const bh = Math.max(1, maxY - minY)
    k = Math.min((W - pad * 2) / bw, (H - pad * 2) / bh)
    sx = (W - bw * k) / 2 - minX * k
    sy = (H - bh * k) / 2 - minY * k
    // 统一用 <g transform="translate(...) scale(k)"> 表达：文本字号也跟着缩放，
    // 与真实画布的"缩放看整块板"一致。
    const parts: string[] = []
    for (const s of shapes) {
      const fill = COVER_FILLS[s.kind] ?? '#ffffff'
      parts.push(
        `<rect x="${s.x.toFixed(1)}" y="${s.y.toFixed(1)}" width="${s.w.toFixed(1)}" height="${s.h.toFixed(1)}" ` +
        `rx="4" fill="${fill}" stroke="#d6d6d0" stroke-width="1"/>`,
      )
      if (s.label) {
        // 字号按屏幕像素区间夹紧（11~40px），再换回板坐标：缩放后仍然可读。
        const fs = Math.min(Math.max(s.h * 0.24, 11 / k), 40 / k)
        parts.push(
          `<text x="${(s.x + 8 / k).toFixed(1)}" y="${(s.y + 8 / k + fs).toFixed(1)}" font-size="${fs.toFixed(1)}" ` +
          `fill="#3a3a38" font-family="-apple-system,Segoe UI,Helvetica,Arial,sans-serif">${escHtml(s.label)}</text>`,
        )
      }
    }
    return `<!doctype html><html><head><meta charset="utf-8"><style>
      html,body{margin:0;padding:0;width:${W}px;height:${H}px;background:#faf9f7;overflow:hidden}
      body{font-family:-apple-system,Segoe UI,Helvetica,Arial,sans-serif}
    </style></head><body>
      <div style="position:absolute;left:14px;top:12px;font-size:12px;color:#6b6b66;letter-spacing:.02em">${title || 'Board'}</div>
      <svg width="${W}" height="${H}" viewBox="0 0 ${W} ${H}" xmlns="http://www.w3.org/2000/svg">
        <g transform="translate(${sx.toFixed(2)},${sy.toFixed(2)}) scale(${k.toFixed(4)})">${parts.join('')}</g>
      </svg>
    </body></html>`
  }
  return `<!doctype html><html><head><meta charset="utf-8"><style>
    html,body{margin:0;padding:0;width:${W}px;height:${H}px;background:#faf9f7;overflow:hidden}
  </style></head><body>
    <div style="position:absolute;left:14px;top:12px;font-size:12px;color:#6b6b66">${title || 'Board'}</div>
    <div style="position:absolute;inset:0;display:flex;align-items:center;justify-content:center;color:#b8b8b2;font-size:13px">empty board</div>
  </body></html>`
}
