import type { Transport, ExternalSkillsStatus, ExternalSkillsImportResult, FsBinaryResult, FsImageResult, OAuthStatus, OfficeKitStatus, PtyInfo } from './types'
import { bridge } from '../lib/bridge'

// [recovered] 依据 docs/TERMINAL_MODULE_SWEEP.md §3.1（bundle `src/transport/electron.ts` 切片）
// + docs/TERMINAL_BRIDGE_SPEC.md §1.3：pty_create 的 data 是 JSON 直通的 Record，字段名由
// bridge 决定。形状校验放这里（而不是让 store 收窄）：坏 data 与业务失败对面板是同一件事，
// 都该显示一句错误，绝不能把整个右栏炸掉。
function ptyInfoOf(data: unknown): PtyInfo | null {
  if (!data) return null
  const d = data as Partial<PtyInfo>
  if (typeof d.pty_id !== 'string' || d.pty_id === '') return null
  if (typeof d.cwd !== 'string' || typeof d.shell !== 'string') return null
  if (typeof d.pid !== 'number' || typeof d.cols !== 'number' || typeof d.rows !== 'number') return null
  return { pty_id: d.pty_id, cwd: d.cwd, shell: d.shell, pid: d.pid, cols: d.cols, rows: d.rows }
}

// Electron 真实 transport：走 preload 暴露的 IPC → 主进程 → Go bridge stdio
export function electronTransport(): Transport {
  const d = bridge! // 仅在存在宿主桥时被调用（getTransport 分流）
  return {
    start: () => d.startBridge(), // 幂等启动；workspace 随命令 payload 注入
    pickWorkspace: () => d.pickWorkspace(),
    homeDir: () => d.homeDir(),
    createWorkspaceFolder: (parent, name) => d.createWorkspaceFolder(parent, name),
    settingsGet: () => d.settingsGet(),
    settingsSet: (patch) => d.settingsSet(patch),
    // 兼容「renderer 已更新、主进程还是旧版」：preload 没这些方法时返回 unsupported，
    // 渲染层继续用 localStorage 镜像，绝不因为历史能力缺失炸掉主流程。
    inputHistoryGet: (scope) =>
      typeof d.inputHistoryGet === 'function'
        ? d.inputHistoryGet({ scope })
        : Promise.resolve({ ok: false, error: 'unsupported' }),
    inputHistorySet: (scope, items) =>
      typeof d.inputHistorySet === 'function'
        ? d.inputHistorySet({ scope, items })
        : Promise.resolve({ ok: false, error: 'unsupported' }),
    inputHistoryForget: (prefix, subtree) =>
      typeof d.inputHistoryForget === 'function'
        ? d.inputHistoryForget({ prefix, subtree })
        : Promise.resolve({ ok: false, error: 'unsupported' }),
    externalSkillsStatus: async (): Promise<ExternalSkillsStatus> => {
      const result = await d.externalSkillsStatus()
      if (!result.ok || !result.status) throw new Error(result.error ?? '检测外部 Skills 失败')
      return result.status
    },
    importExternalSkills: async (): Promise<{ ok: boolean; result?: ExternalSkillsImportResult; error?: string }> => d.importExternalSkills(),
    officeKitStatus: async (refresh?: boolean): Promise<OfficeKitStatus> => {
      const result = await d.officeKit({ refresh: refresh === true })
      if (!result.ok || !result.kit) throw new Error(result.error ?? '读取办公组件状态失败')
      return result.kit
    },
    pickApp: () => d.pickApp(),
    providerSave: (p) => d.providerSave(p),
    providerRemove: (provider) => d.providerRemove(provider),
    providerKeyStatus: (provider) => d.providerKeyStatus(provider),
    // 兼容「renderer 已更新、主进程还是旧版」：没有该方法时降级为空串（不预填、不炸主流程）。
    providerKey: (provider) => (typeof d.providerKey === 'function' ? d.providerKey(provider) : Promise.resolve('')),
    providerCopyKey: (from, to) =>
      typeof d.providerCopyKey === 'function'
        ? d.providerCopyKey({ from, to })
        : Promise.resolve({ ok: false, error: 'unsupported' }),
    // OAuth 订阅登录（2026-08 P2）：经主进程 IPC 转发 bridge 命令
    oauthLogin: async (provider) => {
      const r = await d.oauthLogin({ provider })
      return { ok: r.ok, error: r.error }
    },
    oauthLogout: async (provider) => {
      const r = await d.oauthLogout({ provider })
      return { ok: r.ok, error: r.error }
    },
    oauthStatus: async (provider) => {
      const r = await d.oauthStatus({ provider })
      if (!r.ok || !r.data) throw new Error(r.error ?? 'oauth_status 失败')
      return r.data as unknown as OAuthStatus
    },
    oauthPromptAnswer: (provider, value, requestId) => d.oauthPromptAnswer({ provider, value, ...(requestId ? { request_id: requestId } : {}) }),
    mcpSave: (servers) => d.mcpSave(servers),
    fsList: (dir) => d.fsList(dir) as Promise<{ ok: boolean; path: string; entries: { name: string; path: string; isDir: boolean; size?: number }[]; error?: string }>,
    fsReadRef: (req) => d.fsReadRef(req) as Promise<{ ok: boolean; content?: string; error?: string }>,
    fsReadImage: (req) => d.fsReadImage(req) as Promise<FsImageResult>,
    fsReadBinary: (req) => {
      // 兼容「renderer 已更新、主进程还是旧版」：缺方法时如实回 unsupported，让预览
      // 落到「这个桌面端版本没有字节通道」的占位，而不是抛异常炸掉整个标签。
      if (typeof d.fsReadBinary !== 'function') {
        return Promise.resolve({ ok: false, error: 'unsupported：当前桌面端没有 fs:read-binary 通道' })
      }
      return d.fsReadBinary(req) as Promise<FsBinaryResult>
    },
    fsStat: (p) => d.fsStat(p),
    // 文件树写操作：workspace 随 payload 注入（主进程据此限定作用域）。
    fsRename: (req) => d.fsRename(req),
    fsMove: (req) => d.fsMove(req),
    fsMkdir: (req) => d.fsMkdir(req),
    fsCreateFile: (req) => d.fsCreateFile(req),
    fsDuplicate: (req) => d.fsDuplicate(req),
    fsCopy: (req) => d.fsCopy(req),
    fsImport: (req) => d.fsImport(req),
    fsTrash: (req) => d.fsTrash(req),
    // 无参 → 主进程按 opts 缺省分支返回 string | null（既有单选语义）；显式 multi → string[]。
    pickFsFile: async () => {
      const r = await d.pickFsFile()
      return typeof r === 'string' ? r : null
    },
    pickFsFiles: async (opts) => {
      const r = await d.pickFsFile({ multi: true, ...(opts?.filters?.length ? { filters: opts.filters } : {}) })
      return Array.isArray(r) ? r : []
    },
    pickFsDir: () => d.pickFsDir(),
    getPathForFile: (file) => d.getPathForFile(file),
    // 产物管理页（§14.15）：五条命令都是「主进程直发 bridge artifact_cmd_* + data 平铺带回」。
    // 旧主进程（preload 未更新）没有这些方法时归成 unsupported（与其它可选能力同一口径）：
    // 页面显示错误 + 重试，而不是抛 TypeError 让整棵 React 树白屏。
    artifactList: (req) =>
      typeof d.artifactList === 'function' ? d.artifactList(req) : Promise.resolve({ ok: false, error: 'unsupported', code: 'UNSUPPORTED' }),
    artifactGet: (req) =>
      typeof d.artifactGet === 'function' ? d.artifactGet(req) : Promise.resolve({ ok: false, error: 'unsupported', code: 'UNSUPPORTED' }),
    artifactPreview: (req) =>
      typeof d.artifactPreview === 'function' ? d.artifactPreview(req) : Promise.resolve({ ok: false, error: 'unsupported', code: 'UNSUPPORTED' }),
    artifactWhiteboardGet: (req) =>
      typeof d.artifactWhiteboardGet === 'function' ? d.artifactWhiteboardGet(req) : Promise.resolve({ ok: false, error: 'unsupported', code: 'UNSUPPORTED' }),
    artifactWhiteboardSave: (req) =>
      typeof d.artifactWhiteboardSave === 'function' ? d.artifactWhiteboardSave(req) : Promise.resolve({ ok: false, error: 'unsupported', code: 'UNSUPPORTED' }),
    artifactBoardGet: (req) =>
      typeof d.artifactBoardGet === 'function' ? d.artifactBoardGet(req) : Promise.resolve({ ok: false, error: 'unsupported', code: 'UNSUPPORTED' }),
    artifactBoardSave: (req) =>
      typeof d.artifactBoardSave === 'function' ? d.artifactBoardSave(req) : Promise.resolve({ ok: false, error: 'unsupported', code: 'UNSUPPORTED' }),
    artifactBoardDuplicate: (req) =>
      typeof d.artifactBoardDuplicate === 'function' ? d.artifactBoardDuplicate(req) : Promise.resolve({ ok: false, error: 'unsupported', code: 'UNSUPPORTED' }),
    artifactBoardCreate: (req) =>
      typeof d.artifactBoardCreate === 'function' ? d.artifactBoardCreate(req) : Promise.resolve({ ok: false, error: 'unsupported', code: 'UNSUPPORTED' }),
    // P1-8：Board 导出（json/png/pdf）。旧 preload 没有它时归成 unsupported —— 顶栏的
    // 「导出」菜单据此给一句人话，而不是抛 TypeError 把整页炸掉。
    boardExport: (req) =>
      typeof d.boardExport === 'function' ? d.boardExport(req) : Promise.resolve({ ok: false, error: 'unsupported', code: 'UNSUPPORTED' }),
    artifactSelectionSet: (req) =>
      typeof d.artifactSelectionSet === 'function' ? d.artifactSelectionSet(req) : Promise.resolve({ ok: false, error: 'unsupported', code: 'UNSUPPORTED' }),
    artifactExport: (req) =>
      typeof d.artifactExport === 'function' ? d.artifactExport(req) : Promise.resolve({ ok: false, error: 'unsupported', code: 'UNSUPPORTED' }),
    artifactCover: (req) =>
      typeof d.artifactCover === 'function' ? d.artifactCover(req) : Promise.resolve({ ok: false, error: 'unsupported', code: 'UNSUPPORTED' }),
    // 画布整页快照（P0）：旧 preload 没有这三条 → UNSUPPORTED（画布显示占位，不是"截图失败"）。
    // 失败字段是 message（§4.6.5 的新口径），原样透传，渲染层只按 code 分支。
    artifactSnapshot: (req) =>
      typeof d.artifactSnapshot === 'function'
        ? d.artifactSnapshot(req)
        : Promise.resolve({ ok: false, code: 'UNSUPPORTED', message: '当前主进程没有整页快照通道' }),
    artifactSnapshotBatch: (req) =>
      typeof d.artifactSnapshotBatch === 'function'
        ? d.artifactSnapshotBatch(req)
        : Promise.resolve({ ok: false, code: 'UNSUPPORTED', message: '当前主进程没有整页快照通道' }),
    // 画布单 hot live（P1-A）：老 preload 没有这几条时回 UNSUPPORTED，渲染层据此留在快照档。
    renderOpen: (req) =>
      typeof d.renderOpen === 'function'
        ? d.renderOpen(req)
        : Promise.resolve({ ok: false, code: 'UNSUPPORTED', message: '当前主进程没有 live 视图通道' }),
    renderRect: (req) =>
      typeof d.renderRect === 'function' ? d.renderRect(req) : Promise.resolve({ ok: false, code: 'UNSUPPORTED', message: '当前主进程没有 live 视图通道' }),
    renderHide: (req) =>
      typeof d.renderHide === 'function' ? d.renderHide(req) : Promise.resolve({ ok: false, code: 'UNSUPPORTED', message: '当前主进程没有 live 视图通道' }),
    renderClose: (req) =>
      typeof d.renderClose === 'function' ? d.renderClose(req) : Promise.resolve({ ok: false, code: 'UNSUPPORTED', message: '当前主进程没有 live 视图通道' }),
    renderStatus: () => (typeof d.renderStatus === 'function' ? d.renderStatus() : Promise.resolve({ ok: false, code: 'UNSUPPORTED' })),
    onRenderState: (cb) => (typeof d.onRenderState === 'function' ? d.onRenderState(cb) : () => undefined),
    artifactSnapshotGc: (req) =>
      typeof d.artifactSnapshotGc === 'function'
        ? d.artifactSnapshotGc(req)
        : Promise.resolve({ ok: false, code: 'UNSUPPORTED', message: '当前主进程没有整页快照通道' }),
    artifactRename: (req) =>
      typeof d.artifactRename === 'function' ? d.artifactRename(req) : Promise.resolve({ ok: false, error: 'unsupported', code: 'UNSUPPORTED' }),
    artifactDelete: (req) =>
      typeof d.artifactDelete === 'function' ? d.artifactDelete(req) : Promise.resolve({ ok: false, error: 'unsupported', code: 'UNSUPPORTED' }),
    // §17.9：求值/截图都落在主进程的视图池里（渲染层不持有 WebContents，也不该有句柄）。
    // 旧 preload 缺方法时归成 unsupported —— 与上面几条同一口径：inspector 显示"不可用"，
    // 而不是抛 TypeError 把标签页整块炸掉。
    artifactEvaluate: (req) =>
      typeof d.artifactEvaluate === 'function' ? d.artifactEvaluate(req) : Promise.resolve({ ok: false, error: 'unsupported', code: 'UNSUPPORTED' }),
    artifactCapture: (req) =>
      typeof d.artifactCapture === 'function' ? d.artifactCapture(req) : Promise.resolve({ ok: false, error: 'unsupported', code: 'UNSUPPORTED' }),
    // D2-A：属性面板落盘。旧 preload 缺方法 → unsupported（面板提示不可用），绝不假装成功。
    artifactDesignApply: (req) =>
      typeof d.artifactDesignApply === 'function' ? d.artifactDesignApply(req) : Promise.resolve({ ok: false, error: 'unsupported', code: 'UNSUPPORTED' }),
    sttTranscribe: (audio, mimeType) => d.sttTranscribe({ audio, mimeType }),
    // 右栏终端（docs/TERMINAL_DESIGN.md §5.1）：控制面三条。这里只做「桥 data → 结构化
    // 结果」的映射；**不抛** —— 形状不对与业务失败对面板来说是同一件事。
    ptyCreate: async (input) => {
      // 能力探测（老 preload / 只更新了渲染层）：缺方法时 d.ptyCreate 是 undefined，
      // 直接调用会抛 TypeError → 调用方若不 catch 就永远停在「正在启动」。这里先归成业务错误。
      if (typeof d.ptyCreate !== 'function') {
        return { ok: false, error: '当前应用版本不支持终端（preload 未更新，请重启应用）' }
      }
      const r = await d.ptyCreate(input)
      if (!r.ok) return { ok: false, error: r.error ?? 'pty_create 失败' }
      const pty = ptyInfoOf(r.data)
      return pty ? { ok: true, pty } : { ok: false, error: 'pty_create 返回形状异常' }
    },
    ptyTicket: async (ptyId) => {
      if (typeof d.ptyTicket !== 'function') return { ok: false, error: '当前应用版本不支持终端（preload 未更新，请重启应用）' }
      const r = await d.ptyTicket({ pty_id: ptyId })
      if (!r.ok) return { ok: false, error: r.error ?? 'pty_ticket 失败' }
      const data = r.data
      if (
        !data
        || typeof data.url !== 'string'
        || typeof data.ticket !== 'string'
        || typeof data.expires_in !== 'number'
      ) {
        return { ok: false, error: 'pty_ticket 返回形状异常' }
      }
      return { ok: true, url: data.url, ticket: data.ticket, expiresIn: data.expires_in }
    },
    ptyClose: async (ptyId) => {
      if (typeof d.ptyClose !== 'function') return { ok: false, error: '当前应用版本不支持终端（preload 未更新，请重启应用）' }
      const r = await d.ptyClose({ pty_id: ptyId })
      return { ok: r.ok, error: r.error }
    },
    send: (cmd) => d.command(cmd),
    onEvent: (cb) =>
      d.onEvent((payload: string | { lines: string[] }) => {
        // 批量 IPC 解包（FIX_OPTIMIZATION 问题2②）：{ lines } 逐行回调（保序）；单行字符串直接回调
        if (typeof payload === 'object' && payload !== null && Array.isArray(payload.lines)) {
          for (const l of payload.lines) cb(l)
        } else if (typeof payload === 'string') {
          cb(payload)
        }
      }),
    onExit: (cb) => d.onExit(cb),
    // 协议深链：旧主进程/preload 没有这个方法时退化成空订阅（不因能力缺失炸主流程）。
    onHubDeepLink: (cb) =>
      typeof d.onHubDeepLink === 'function' ? d.onHubDeepLink(cb) : () => undefined,
    takeHubDeepLinks: () =>
      typeof d.hubTakeDeepLinks === 'function' ? d.hubTakeDeepLinks() : Promise.resolve([]),
  }
}
