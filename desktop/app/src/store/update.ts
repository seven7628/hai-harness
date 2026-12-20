// 应用自更新的渲染层状态形状（设置 → 软件更新）。
//
// 为什么单独一个文件：状态机要让 ① store 的 action、② 设置页组件、③ 单测/探针
// 三处读同一份「phase 有哪些、check 结果怎么映射进状态」，而不是各写一套 if。
// 真正的决定（版本比较、校验和、换包）都在主进程（electron/updater.ts）——
// 这里只表达「屏幕上现在该显示哪一段」。
import type { UpdateCheckResult, UpdateProgress } from '../transport/types'

export type UpdatePhase =
  | 'idle' // 还没检查过
  | 'checking' // 正在问更新服务器
  | 'uptodate' // 已是最新
  | 'available' // 有新版本，等用户确认（「更新到 vX」）
  | 'downloading' // 正在下载（progress 来自主进程的真实字节数）
  | 'ready' // 下载完 + 校验通过，等用户确认「重启并安装」
  | 'installing' // 正在解压 / 重启换包
  | 'error' // 任何一步失败（errorCode 说明是哪一步）

export interface UpdateState {
  /** 当前版本（打开页面时由 update:version 填；检查结果里也会带回来）。 */
  current: string
  phase: UpdatePhase
  latest?: string
  /** 最近发布比当前版本旧（不是「已是最新」的同一件事，UI 文案要区分）。 */
  releaseBehind?: boolean
  release?: UpdateCheckResult['release']
  asset?: UpdateCheckResult['asset']
  /** false = 有新版但当前环境装不了（dev 构建 / 非 mac arm64 / 发布缺 zip）。 */
  canInstall?: boolean
  installBlock?: UpdateCheckResult['installBlock']
  installBlockDetail?: string
  /** 下载/解压的真实进度；没有总数时不带 pct（不编百分比）。 */
  progress?: UpdateProgress
  /** 已下载并校验通过的更新包路径（「在 Finder 中显示」用）。 */
  zipPath?: string
  zipSize?: number
  error?: string
  errorCode?: string
  /** 最近一次检查完成的时刻（ms）。区分「检查失败」与「下载/安装失败」用。 */
  checkedAt?: number
}

export const initialUpdateState: UpdateState = { current: '', phase: 'idle' }

/** 检查结果 → 状态。失败保留 current 并在 error/errorCode 里说清原因。 */
export function updateStateFromCheck(res: UpdateCheckResult, at = Date.now()): UpdateState {
  if (!res || !res.ok) {
    return {
      current: res?.current || '',
      phase: 'error',
      error: res?.error || 'check failed',
      errorCode: res?.code || 'check_failed',
      checkedAt: at,
    }
  }
  return {
    current: res.current,
    phase: res.hasUpdate ? 'available' : 'uptodate',
    latest: res.latest,
    releaseBehind: res.releaseBehind === true,
    release: res.release,
    asset: res.asset,
    canInstall: res.canInstall === true,
    installBlock: res.installBlock,
    installBlockDetail: res.installBlockDetail,
    checkedAt: at,
  }
}

/** 进度帧的文案阶段（extracting / installing 在「正在安装」这一段里）。 */
export function progressPercentText(received: number, total: number): string {
  if (!(total > 0)) return ''
  return `${Math.min(100, Math.floor((received / total) * 100))}%`
}
