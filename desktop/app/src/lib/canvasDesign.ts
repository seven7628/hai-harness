// 画布内 Design Mode 的**纯**会话模型（P1-D1）。
//
// 分工（与 P1-C1 的 canvasLive / renderSession 同一条纪律）：
//   · 本文件只算「会话现在是什么态、下一步该显示什么」——不碰 React / IPC / DOM；
//   · 真正的副作用（setDesign 求值、render:open 换版本、桥调用）在
//     `useAppStore.enterCanvasDesign/exitCanvasDesign` 与 `BoardCanvasLive` 里；
//   · `artifactDesign[srcPath]` 仍是 Inspector 的**唯一**真相（wanted/enabled/inspector），
//     本会话只是"它在画布上的那一条"的补充：哪个板/哪个节点、哪一版、哪一份文档（nonce）。
//
// 状态（复用 ARTIFACTS_DESIGN_MODE §5.1 的语义，但这里只保留画布需要的 5 个；
// 不新增一套 `editing` 布尔 —— 面板的 dirty/busy 仍读 artifactDesign）：
//   idle      —— 没有画布设计会话（面板不挂载）
//   enabling  —— 已发 setDesign(true)，等 inspector_enabled（I11：不许停在"看起来在开"）
//   enabled   —— Inspector 已确认，可选元素、可批量改
//   reloading —— 改稿成功、版本已推进：原生视图正换成新版本 URL，等新文档的 inspector
//   blocked   —— 失败（注入被拦 / live 没了 / 重载超时）：必须带 code + 原因，UI 显式报错

export type CanvasDesignState = 'idle' | 'enabling' | 'enabled' | 'reloading' | 'blocked'

/** 失败码（I11：每种失败都要能显示成一句人话，且 e2e 可断言）。 */
export type CanvasDesignCode =
  | ''
  | 'NOT_LIVE'          // 目标节点不在 live（没有原生视图可注入）
  | 'NO_NODE'           // 节点不存在 / 不是产物节点
  | 'NO_VERSION'        // 版本还没解析出来（follow latest 首次进入）
  | 'DESIGN_BUSY'       // 已有另一个 DesignSession（一块板同时只允许一个，I2）
  | 'INSPECTOR_BLOCKED' // setDesign 求值失败（注入被拦 / 视图不在了）
  | 'INSPECTOR_TIMEOUT' // 发了命令但 500ms 内没有 inspector_enabled
  | 'LIVE_GONE'         // 编辑期间 live 视图消失（几何越界 / 崩溃 / 被收）
  | 'RELOAD_TIMEOUT'    // 改稿后新版本视图没在预期时间内重新接上 Inspector
  | 'RELOAD_FAILED'     // 换版本时 preview/render:open 失败（带主进程错误码）
  | 'STALE'             // 迟到的回调（世代对不上）
  | 'OFFLINE'           // 当前 preload 没有 render/evaluate 通道

export interface CanvasDesignSession {
  /** 合成设计源键 `board:<boardId>:<nodeId>`；空串 = idle。 */
  srcPath: string
  boardId: string
  nodeId: string
  artifactId: string
  /** 进入设计时那一版（改稿的 base_version 起点）。 */
  baseVersion: number
  /** 最近一次成功提交后的版本（`applied` 推进）。 */
  version: number
  /** 归属会话（与 artifactDesign 的分域口径一致，§6.8）。 */
  sid: string
  /**
   * live 文档的 Inspector nonce（注入脚本的 `?nonce=`）。
   *
   * 为什么必须记它：`artifact_inspector` 事件只带 (artifact, version)，而同一产物的
   * FocusView 标签与画布 live 是**两块视口**。nonce 是文档级身份 —— 用它可以精确判断
   * "这条事件来自画布上那块视图"，而不靠"谁最后打开"的时序猜测。
   */
  nonce: string
  state: CanvasDesignState
  code: CanvasDesignCode
  /** 人话原因（失败时必填；成功的态通常为空）。 */
  reason: string
  /** 会话世代：退出/换节点后迟到的回调一律丢弃。 */
  epoch: number
  /** 改稿成功次数：`BoardCanvasLive` 见到它变化就把原生视图换到新版本 URL。 */
  reload: number
}

export function initialCanvasDesign(): CanvasDesignSession {
  return {
    srcPath: '',
    boardId: '',
    nodeId: '',
    artifactId: '',
    baseVersion: 0,
    version: 0,
    sid: '',
    nonce: '',
    state: 'idle',
    code: '',
    reason: '',
    epoch: 0,
    reload: 0,
  }
}

/** 会话是否占据"当前的设计会话"名额（enabling/enabled/reloading/blocked 都算 —— I2）。 */
export function canvasDesignActive(s: CanvasDesignSession | null | undefined): boolean {
  return !!s && s.state !== 'idle' && !!s.srcPath
}

/** 等 Inspector 的态（UI 显示"正在启用/正在重载"）。 */
export function canvasDesignWaiting(s: CanvasDesignSession | null | undefined): boolean {
  return !!s && (s.state === 'enabling' || s.state === 'reloading')
}

export type CanvasDesignEvent =
  /** 记下 live 文档的 nonce（进设计的第一步：先取 nonce，再 setDesign）。 */
  | { type: 'nonce'; epoch: number; nonce: string }
  /** `inspector_ready`（新文档接上了 Inspector）。 */
  | { type: 'ready'; epoch: number; nonce?: string }
  /** `inspector_enabled`：唯一能把设计置为"已开"的事件（§5.1 不变式 1）。 */
  | { type: 'enabled'; epoch: number; nonce?: string; version?: number }
  /** 改稿成功（一次提交 = 一个新版本）：进入 reloading，`reload` +1。 */
  | { type: 'applied'; epoch: number; version: number }
  /** 原生视图已按新版本 URL 重开：回到"等 Inspector"的 enabling 态。 */
  | { type: 'reloaded'; epoch: number; nonce?: string }
  /** 失败（必须带 code）。 */
  | { type: 'blocked'; epoch: number; code: CanvasDesignCode; reason: string }
  /** 退出/收尾：回 idle（`reload` 一起归零 —— 新会话不该继承旧的换版本信号）。 */
  | { type: 'close'; epoch: number; reason?: string }

/** 迟到事件判定：世代对不上 = 丢弃（与 canvasLive 的 isCanvasLiveStale 同一条纪律）。 */
export function isCanvasDesignStale(s: CanvasDesignSession | null | undefined, epoch: number): boolean {
  if (!s) return true
  return Math.floor(Number(epoch)) !== s.epoch
}

/**
 * 会话转移（纯函数）。
 *
 * 三条不允许含糊的地方：
 *  1. `enabled` 只认 `inspector_enabled`（`ready` 只说明脚本装好了）；
 *  2. `applied` 之后**不再**相信旧文档的任何事件（旧 nonce 的 disabled 会迟到）——
 *     reloading 期间只接受 ready/enabled（新文档）与 blocked；
 *  3. `close` 一定回 idle 且清 code/reason（退出不是失败）。
 */
export function applyCanvasDesignEvent(cur: CanvasDesignSession, ev: CanvasDesignEvent): CanvasDesignSession {
  if (ev.type === 'close') {
    // close 不做过期判定：调用方（exit）可能已经推进了世代，它就是要关。
    if (cur.state === 'idle' && !cur.srcPath) return cur
    return { ...cur, srcPath: '', boardId: '', nodeId: '', artifactId: '', baseVersion: 0, version: 0, nonce: '', state: 'idle', code: '', reason: ev.reason ?? '', reload: 0 }
  }
  if (isCanvasDesignStale(cur, ev.epoch)) return cur
  switch (ev.type) {
    case 'nonce':
      return ev.nonce === cur.nonce ? cur : { ...cur, nonce: ev.nonce }
    case 'ready':
      return ev.nonce && ev.nonce !== cur.nonce ? { ...cur, nonce: ev.nonce } : cur
    case 'enabled':
      return {
        ...cur,
        ...(ev.nonce ? { nonce: ev.nonce } : {}),
        state: 'enabled',
        code: '',
        reason: '',
        ...(ev.version && ev.version > 0 ? { version: ev.version, baseVersion: ev.version } : {}),
      }
    case 'applied': {
      const v = Math.floor(Number(ev.version) || 0)
      if (v <= 0) return cur
      return { ...cur, state: 'reloading', code: '', reason: '', version: v, baseVersion: v, reload: cur.reload + 1 }
    }
    case 'reloaded':
      return {
        ...cur,
        state: 'enabling',
        code: '',
        reason: '',
        ...(ev.nonce ? { nonce: ev.nonce } : {}),
      }
    case 'blocked':
      return { ...cur, state: 'blocked', code: ev.code || 'INSPECTOR_BLOCKED', reason: ev.reason || '' }
    default:
      return cur
  }
}

/** 失败码 → i18n 键后缀（每个码都必须有文案：I11 不许只亮一个红点）。 */
export function canvasDesignCodeKey(code: CanvasDesignCode): string {
  switch (code) {
    case 'NOT_LIVE': return 'notLive'
    case 'NO_NODE': return 'noNode'
    case 'NO_VERSION': return 'noVersion'
    case 'DESIGN_BUSY': return 'designBusy'
    case 'INSPECTOR_BLOCKED': return 'inspectorBlocked'
    case 'INSPECTOR_TIMEOUT': return 'inspectorTimeout'
    case 'LIVE_GONE': return 'liveGone'
    case 'RELOAD_TIMEOUT': return 'reloadTimeout'
    case 'RELOAD_FAILED': return 'reloadFailed'
    case 'STALE': return 'stale'
    case 'OFFLINE': return 'offline'
    default: return 'inspectorBlocked'
  }
}

/** 这条 `artifact_inspector` 事件该不该算到画布会话上（store 的路由判据）。 */
export function canvasDesignAcceptsInspectorEvent(input: {
  session: CanvasDesignSession | null | undefined
  type: string
  eventArtifact: string
  eventVersion: number
  nonce: string
}): boolean {
  const s = input.session
  if (!canvasDesignActive(s) || !s) return false
  if (input.eventArtifact && s.artifactId && input.eventArtifact !== s.artifactId) return false
  if (input.eventVersion > 0 && s.version > 0 && input.eventVersion !== s.version) return false
  const t = input.type
  // 以下几个类型只可能由"我们发了 setDesign"引起：在握手窗口里允许按 (artifact, version)
  // 认领 —— 新文档的 nonce 还没读到，事件可能先到（HTTP POST 与 evaluate 回包是两条路）。
  const handshake = t === 'inspector_ready' || t === 'inspector_enabled'
  if (input.nonce && s.nonce && input.nonce === s.nonce) return true
  if (handshake && (s.state === 'enabling' || s.state === 'reloading')) return true
  // 其余事件（design_action / context_action / disabled…）必须靠 nonce 证明来自这块视图：
  // 按 (artifact, version) 认领会把 FocusView 标签上的同类事件吞掉。
  return false
}

