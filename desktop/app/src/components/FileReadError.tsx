import { useT } from '../i18n'
import { displayPath } from '../lib/localAsset'
import { useAppStore } from '../store/useAppStore'

// 「这个文件读不出来」的落点（file_preview 回了错误）。
//
// 为什么值得一个组件：file 标签与 preview 标签此前都把「读取失败」画成
// 「正在读取文件…」—— 于是用户看到的是**永远转圈**，而且没有任何提示（2026-12 报障：
// AgentEnd 产出卡里点预览，右侧侧边栏一直 loading）。读取是真的会失败的（文件被移走、
// 路径不在当前工作区、桥侧越界拒绝），失败就必须说出来，并留一个重试的出口。
//
// 重试直接复用 refreshFilePreview：它清掉这次失败标记、再发一次 file_preview ——
// 与面板头部的 ↻ 是同一条动作，不新开命令。
export function FileReadError({ path, err }: { path: string; err: string }) {
  const t = useT()
  const workspace = useAppStore((s) => s.workspace)
  const refresh = useAppStore((s) => s.refreshFilePreview)
  return (
    <div className="file-activity-empty file-read-error" role="alert">
      <div className="file-read-error-t">{t('rp.file.readFailed')}</div>
      <div className="file-read-error-p mono" title={path}>{displayPath(path, workspace)}</div>
      {err ? <div className="file-read-error-e">{err}</div> : null}
      <div className="file-read-error-h">{t('rp.file.readFailedHint')}</div>
      <button type="button" className="file-read-error-retry" onClick={() => refresh(path)}>
        {t('rp.file.retry')}
      </button>
    </div>
  )
}
