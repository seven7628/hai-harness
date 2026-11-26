import { BrowserWindow, nativeImage } from 'electron'
import { mkdir, stat, writeFile } from 'fs/promises'
import path from 'path'
import { pathToFileURL } from 'url'
// 结构化文档（board / whiteboard）的示意封面：纯函数放 lib（不 import electron，
// 可以直接在 Node 单测里跑）。captureArtifactCover 只负责把它当 HTML 加载截图。
import { boardCoverHtml } from './boardCover'
export { boardCoverHtml, coverShapesOf } from './boardCover'

// 产物封面渲染（§14.15.4 / §27-18）：离屏 BrowserWindow 打开入口文件 → 冻结动画 → 截图。
//
// 为什么必须在主进程做：封面 = 「页面**真的渲染出来**长什么样」。任何拿 DOM/HTML 源头重画
// 一遍的方案（缩略 HTML、文字卡片）都会在图表、canvas、webfont 上失真 —— 用户看到的封面
// 和点开后的页面不是同一个东西，那比没有封面更糟。
//
// 三条硬约束：
//   ① **无交互、无网络身份**：offscreen + sandbox + 无 nodeIntegration + contextIsolation，
//      页面里没有 bridge 能力，也没有任何签名 URL（截图不经过预览服务）；
//   ② **冻结动画**再截：CSS 动画/过渡会让同一页面每次截出不同的封面（哈希抖动 → 缓存失效
//      → 每次进页都重新生成）；
//   ③ 失败**不抛**：封面是装饰，产物列表的主路径不因为它失败而中断（返回 {ok:false,error}）。
//
// DEVIATION（§27-18 写的是 640×400 **webp q80 ≤120KB**）：Electron 的 nativeImage **不支持
// 编码 webp**（只有 toPNG / toJPEG）。本实现按优先级降级：
//   PNG（无损，首选）→ 仍然超预算则按比例二分缩小后再编码 PNG → 仍超预算才退回 toJPEG(80)。
// 返回体里带 mime，让读盘方（bridge）能按真实字节给 dataUrl，不用扩展名猜。

export const COVER_MAX_BYTES = 120 * 1024
const COVER_DEFAULT_WIDTH = 640
const COVER_DEFAULT_HEIGHT = 400
// 页面打开后等一拍的时长（ms）：字体/Flex 布局/首帧合成都在这之后稳定。
// 150ms 是「够用但不拖慢批量生成」的折中（§14.15.4 给的参考值）。
const SETTLE_MS = 150
const LOAD_TIMEOUT_MS = 15_000

export type CoverResult =
  | { ok: true; path: string; bytes: number; width: number; height: number; mime: 'image/png' | 'image/jpeg' }
  | { ok: false; error: string }

/** 冻结动画 + 回到顶部：截图必须**可复现**（同内容 → 同哈希 → 缓存命中）。 */
const FREEZE_CSS = '*{animation:none!important;transition:none!important;caret-color:transparent!important}' +
  '::-webkit-scrollbar{display:none!important}html,body{overflow:hidden!important;background:#fff}'

async function exists(p: string): Promise<boolean> {
  try {
    await stat(p)
    return true
  } catch {
    return false
  }
}

/**
 * captureArtifactCover 把一个产物的入口页面截成封面写进 outPath。
 *
 * outPath 必须由调用方给（`<globalRoot>/<id>/v<N>/cover.png`，见 artifact-paths.ts）：
 * 主进程**不猜**产物 id 与版本号，那双份事实源迟早会漂（§5.3 的目录语义只认 Go 侧的
 * 版本库）。迁移 §1 后版本库在全局根，不在工作区里 —— outPath 的落点也跟着走。
 */
export async function captureArtifactCover(req: {
  entryPath: string
  outPath: string
  width?: number
  height?: number
  /**
   * 直接渲染这份 HTML（data URL）而不是入口文件。
   *
   * 结构化文档（board / whiteboard）走这条：入口是 .json，交给 Chromium 只会得到一张
   * JSON 查看器页（用户反馈的「Board 没有封面」）。HTML 由 boardCoverHtml 生成，
   * 仍然在同一个离屏窗口里截图 —— 沙箱/冻结动画/字节预算三条约束一个字都不变。
   */
  html?: string
}): Promise<CoverResult> {
  const entryPath = String(req?.entryPath ?? '')
  const outPath = String(req?.outPath ?? '')
  const html = String(req?.html ?? '')
  const width = Math.max(160, Math.round(req?.width ?? COVER_DEFAULT_WIDTH))
  const height = Math.max(100, Math.round(req?.height ?? COVER_DEFAULT_HEIGHT))
  if (!outPath) return { ok: false, error: 'outPath 不能为空' }
  if (!path.isAbsolute(outPath)) return { ok: false, error: 'outPath 必须是绝对路径' }
  if (!html) {
    if (!entryPath) return { ok: false, error: 'entryPath / outPath 不能为空' }
    if (!path.isAbsolute(entryPath)) return { ok: false, error: 'entryPath / outPath 必须是绝对路径' }
    if (!(await exists(entryPath))) return { ok: false, error: `入口文件不存在：${entryPath}` }
  }

  let win: BrowserWindow | null = null
  try {
    win = new BrowserWindow({
      show: false,
      width,
      height,
      // useContentSize：窗口尺寸 = **内容**尺寸（不含标题栏/边框）。少了它截到的是
      // 「视口比目标小一圈」的画面，缩放后整张图发虚。
      useContentSize: true,
      webPreferences: {
        offscreen: true,
        sandbox: true,
        nodeIntegration: false,
        contextIsolation: true,
        // 封面渲染不需要任何持久化身份；关掉背景节流，否则隐藏窗口里的首帧可能不合成。
        backgroundThrottling: false,
        images: true,
        webSecurity: true,
        allowRunningInsecureContent: false,
      },
    })
    // 页面里的 window.open / 导航一律拦掉：封面只应加载它自己的入口（§10.4 的 deny 口径）。
    const targetUrl = html
      ? `data:text/html;charset=utf-8,${encodeURIComponent(html)}`
      : pathToFileURL(entryPath).toString()
    win.webContents.setWindowOpenHandler(() => ({ action: 'deny' }))
    win.webContents.on('will-navigate', (e, url) => {
      if (url !== targetUrl) e.preventDefault()
    })

    const loaded = new Promise<void>((resolve, reject) => {
      const timer = setTimeout(() => reject(new Error('页面加载超时')), LOAD_TIMEOUT_MS)
      win!.webContents.once('did-finish-load', () => {
        clearTimeout(timer)
        resolve()
      })
      win!.webContents.once('did-fail-load', (_e, code, desc) => {
        clearTimeout(timer)
        reject(new Error(`页面加载失败（${code} ${desc}）`))
      })
    })
    void win.loadURL(targetUrl)
    await loaded

    // 冻结动画 + 回到顶部：先注入样式再滚，顺序反了会截到「滚动后还在播动画」的一帧。
    await win.webContents.insertCSS(FREEZE_CSS)
    await win.webContents.executeJavaScript('window.scrollTo(0, 0)', true)
    await new Promise((r) => setTimeout(r, SETTLE_MS))

    const shot = await win.webContents.capturePage()
    if (shot.isEmpty()) return { ok: false, error: '截图失败（空图）' }

    const resized = shot.resize({ width, height, quality: 'good' })
    let bytes = resized.toPNG()
    let mime: 'image/png' | 'image/jpeg' = 'image/png'
    let finalWidth = width
    let finalHeight = height

    if (bytes.byteLength > COVER_MAX_BYTES) {
      // 二分降比例（0.5×–0.95×）**仍用 PNG**：先保住「字节与扩展名一致」，宁可小一点也不写
      // 一份扩展名是 .png、内容是 JPEG 的文件 —— 读盘方按扩展名给 mime，浏览器就会拒渲染。
      let lo = 0.5
      let hi = 0.95
      let best: Buffer | null = null
      let bestScale = 0
      for (let i = 0; i < 5 && lo <= hi; i++) {
        const mid = (lo + hi) / 2
        const w = Math.max(160, Math.round(width * mid))
        const h = Math.max(100, Math.round(height * mid))
        const png = shot.resize({ width: w, height: h, quality: 'good' }).toPNG()
        if (png.byteLength <= COVER_MAX_BYTES) {
          best = png
          bestScale = mid
          lo = mid + 0.02 // 还能更大些？继续往上试
        } else {
          hi = mid - 0.02
        }
      }
      if (best) {
        bytes = best
        finalWidth = Math.max(160, Math.round(width * bestScale))
        finalHeight = Math.max(100, Math.round(height * bestScale))
      } else {
        // 最后的降级：JPEG q80（nativeImage 没有 webp 编码，见文件头 DEVIATION）。
        const jpeg = nativeImage.createFromBuffer(resized.toPNG()).toJPEG(80)
        if (jpeg.byteLength > 0) {
          bytes = jpeg
          mime = 'image/jpeg'
        }
      }
    }

    await mkdir(path.dirname(outPath), { recursive: true })
    await writeFile(outPath, bytes)
    return { ok: true, path: outPath, bytes: bytes.byteLength, width: finalWidth, height: finalHeight, mime }
  } catch (e) {
    return { ok: false, error: e instanceof Error ? e.message : String(e) }
  } finally {
    // 离屏窗口必须显式销毁：不 destroy 的话每个封面都在主进程里留下一棵渲染树
    //（批量生成 60 个 = 60 份内存常驻，直到应用退出）。
    if (win && !win.isDestroyed()) win.destroy()
  }
}
