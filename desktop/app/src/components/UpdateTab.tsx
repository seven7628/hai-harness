import { useEffect } from 'react'
import { useAppStore } from '../store/useAppStore'
import { useT, useLang } from '../i18n'
import { bridge } from '../lib/bridge'
import { fmtBytes } from '../lib/imageAttach'
import SetHead from './SetHead'
import { RefreshIcon } from './icons'

// 设置 → 软件更新（2026-12-16）。
//
// 三步都要用户**自己点**（检查 → 更新到 vX → 重启并安装）：更新会替换正在运行的 .app
// 并退出进程，不能做成「点一次自动跑完」。状态全部来自 store.update（唯一写者），
// 本组件只按 phase 画对应的那一段 —— 不在两处各判一套进度/文案。
//
// 两条纪律：
//   · 进度要么真、要么不画：只有主进程给了总字节数才写百分比/进度宽度；
//     校验、解压、替换是分阶段文案，不编「99%」。
//   · 不能自动安装的环境（开发构建 / 非 mac arm64 / 发布缺 zip）必须把原因说出来，
//     并给「打开发布页」这个可执行的下一步（AGENTS：绝不静默失败）。
function fmtDate(iso: string | undefined, lang: string): string {
  if (!iso) return ''
  const d = new Date(iso)
  if (Number.isNaN(d.getTime())) return ''
  try {
    return d.toLocaleDateString(lang === 'zh' ? 'zh-CN' : 'en-US', { year: 'numeric', month: 'short', day: 'numeric' })
  } catch {
    return d.toISOString().slice(0, 10)
  }
}

export default function UpdateTab() {
  const t = useT()
  const lang = useLang()
  const update = useAppStore((s) => s.update)
  const hydrate = useAppStore((s) => s.hydrateUpdateVersion)
  const check = useAppStore((s) => s.checkUpdate)
  const download = useAppStore((s) => s.downloadUpdate)
  const install = useAppStore((s) => s.installUpdate)
  const openRelease = useAppStore((s) => s.openUpdateRelease)
  const showToast = useAppStore((s) => s.showToast)

  const supported = typeof bridge?.updateCheck === 'function'
  const { phase, current, latest, release } = update

  useEffect(() => {
    void hydrate()
  }, [hydrate])

  const busy = phase === 'checking' || phase === 'downloading' || phase === 'installing'
  const checkLabel =
    phase === 'checking' ? t('settings.update.checking') : phase === 'idle' ? t('settings.update.check') : t('settings.update.recheck')

  const reveal = async () => {
    if (!update.zipPath) return
    const r = await bridge?.showItemInFolder?.(update.zipPath)
    if (r && r.ok === false) showToast(t('settings.update.revealFail'), 'error')
  }

  const blockText =
    update.installBlockDetail || (update.installBlock ? t('settings.update.block.' + update.installBlock) : '')

  const released = fmtDate(release?.publishedAt, lang)
  const metaParts = [
    released ? t('settings.update.meta').replace('{date}', released).replace('{size}', fmtBytes(update.asset?.size ?? 0)) : '',
  ].filter(Boolean)

  // 发布页按钮不依赖 release 对象：检查失败（network 等）时没有 htmlUrl，但主进程
  // 会退到仓库 Releases 页面 —— 这是网络不可达时用户唯一能手动下载的出路。
  const openBtn = supported ? (
    <button className="btn ghost" type="button" onClick={() => void openRelease()}>
      {t('settings.update.openRelease')}
    </button>
  ) : null

  // 下载进度（真字节数；没有总数 = 不确定条，不编百分比）
  const prog = update.progress
  const verifying = phase === 'downloading' && prog?.phase === 'verifying'
  const total = prog?.total ?? update.asset?.size ?? 0
  const received = prog?.received ?? 0
  const pct = total > 0 ? Math.min(100, Math.floor((received / total) * 100)) : undefined

  return (
    <>
      <SetHead
        title={t('settings.update.title')}
        subtitle={t('settings.update.desc')}
        icon={<RefreshIcon size={14} />}
        actions={
          supported ? (
            <button className="btn" type="button" onClick={() => void check()} disabled={busy}>
              {checkLabel}
            </button>
          ) : undefined
        }
      />
      <div className="set-row">
        <div>
          <div className="set-label">{t('settings.update.current')}</div>
          <div className="set-desc">{supported ? t('settings.update.currentDesc') : t('settings.update.unsupported')}</div>
        </div>
        <span className="upd-ver" data-upd-version={current || ''}>
          v{current || '—'}
        </span>
      </div>

      {phase === 'checking' ? (
        <div className="upd-card" data-upd="checking" role="status" aria-live="polite">
          <div className="upd-hd">
            <span className="upd-title">
              <span className="upd-dot" aria-hidden="true" />
              {t('settings.update.checkingBody')}
            </span>
          </div>
        </div>
      ) : null}

      {phase === 'uptodate' ? (
        <div className="upd-card" data-upd="uptodate" data-upd-behind={update.releaseBehind ? '1' : undefined} role="status">
          <div className="upd-hd">
            <span className="upd-title">
              {t(update.releaseBehind ? 'settings.update.noNewerRelease' : 'settings.update.uptodate')}
            </span>
            {latest && !update.releaseBehind ? <span className="upd-tag">v{latest}</span> : null}
          </div>
          {release?.version && released ? (
            <div className="upd-meta">
              {t(update.releaseBehind ? 'settings.update.releaseBehindLatest' : 'settings.update.uptodateLatest')
                .replace('{version}', release.version)
                .replace('{date}', released)}
            </div>
          ) : null}
          {openBtn ? <div className="upd-actions">{openBtn}</div> : null}
        </div>
      ) : null}

      {phase === 'available' && latest ? (
        <div className="upd-card" data-upd="available">
          <div className="upd-hd">
            <span className="upd-title">{t('settings.update.found').replace('{version}', latest)}</span>
            <span className="upd-tag">
              {t('settings.update.foundFrom').replace('{current}', current || '—').replace('{version}', latest)}
            </span>
          </div>
          {metaParts.length > 0 ? <div className="upd-meta">{metaParts.join('')}</div> : null}
          {update.canInstall ? (
            <>
              {release?.notes ? (
                <div className="upd-notes-wrap">
                  <div className="upd-notes-hd">{t('settings.update.notes')}</div>
                  <div className="upd-notes" tabIndex={0}>
                    {release.notes}
                  </div>
                </div>
              ) : null}
              <div className="upd-actions">
                <button className="btn primary" type="button" onClick={() => void download()}>
                  {t('settings.update.install').replace('{version}', latest)}
                </button>
                {openBtn}
              </div>
            </>
          ) : (
            <>
              {blockText ? (
                <div className="upd-note">
                  {t('settings.update.cannotInstall')}：{blockText}
                </div>
              ) : null}
              {openBtn ? <div className="upd-actions">{openBtn}</div> : null}
            </>
          )}
        </div>
      ) : null}

      {phase === 'downloading' && latest ? (
        <div className="upd-card" data-upd="downloading" role="status" aria-live="polite">
          <div className="upd-hd">
            <span className="upd-title">{t('settings.update.downloading').replace('{version}', latest)}</span>
          </div>
          {verifying ? (
            <div className="upd-meta">{t('settings.update.verifying')}</div>
          ) : (
            <>
              <div
                className="upd-bar"
                role="progressbar"
                aria-valuemin={0}
                aria-valuemax={100}
                aria-valuenow={pct}
                aria-valuetext={pct === undefined ? 'downloading' : undefined}
                data-indeterminate={pct === undefined ? '1' : undefined}
              >
                <i style={pct === undefined ? undefined : { width: pct + '%' }} />
              </div>
              <div className="upd-meta mono">
                {total > 0
                  ? t('settings.update.downloadingBytes')
                      .replace('{received}', fmtBytes(received))
                      .replace('{total}', fmtBytes(total))
                  : received > 0
                    ? t('settings.update.downloadingUnknown').replace('{received}', fmtBytes(received))
                    : ''}
                {pct !== undefined ? ' · ' + pct + '%' : ''}
              </div>
            </>
          )}
        </div>
      ) : null}

      {phase === 'ready' && latest ? (
        <div className="upd-card" data-upd="ready">
          <div className="upd-hd">
            <span className="upd-title">
              {t('settings.update.ready').replace('{version}', latest).replace('{size}', fmtBytes(update.zipSize ?? 0))}
            </span>
          </div>
          <div className="upd-meta">{t('settings.update.readyDesc')}</div>
          <div className="upd-actions">
            <button className="btn primary" type="button" onClick={() => void install()}>
              {t('settings.update.installNow')}
            </button>
            {update.zipPath ? (
              <button className="btn ghost" type="button" onClick={() => void reveal()}>
                {t('settings.update.revealFile')}
              </button>
            ) : null}
            {openBtn}
          </div>
        </div>
      ) : null}

      {phase === 'installing' ? (
        <div className="upd-card" data-upd="installing" role="status" aria-live="assertive">
          <div className="upd-hd">
            <span className="upd-title">
              <span className="upd-dot" aria-hidden="true" />
              {prog?.phase === 'installing' ? t('settings.update.installing') : t('settings.update.extracting')}
            </span>
          </div>
        </div>
      ) : null}

      {phase === 'error' ? (
        <div className="upd-card upd-err" data-upd="error" role="alert">
          <div className="upd-hd">
            <span className="upd-title">{t('settings.update.failed')}</span>
            {update.errorCode ? <span className="upd-tag">{update.errorCode}</span> : null}
          </div>
          {update.error ? <div className="upd-meta">{update.error}</div> : null}
          {update.errorCode === 'network' ? (
            <div className="upd-note">{t('settings.update.networkHint')}</div>
          ) : null}
          <div className="upd-actions">
            {update.canInstall ? (
              update.zipPath ? (
                <button className="btn primary" type="button" onClick={() => void install()}>
                  {t('settings.update.retryInstall')}
                </button>
              ) : (
                <button className="btn primary" type="button" onClick={() => void download()}>
                  {t('settings.update.retryDownload')}
                </button>
              )
            ) : (
              <button className="btn primary" type="button" onClick={() => void check()}>
                {t('settings.update.retryCheck')}
              </button>
            )}
            {update.canInstall ? (
              <button className="btn ghost" type="button" onClick={() => void check()}>
                {t('settings.update.retryCheck')}
              </button>
            ) : null}
            {openBtn}
          </div>
        </div>
      ) : null}
    </>
  )
}
