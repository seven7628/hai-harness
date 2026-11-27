import { useCallback, useEffect, useState } from 'react'
import { bridge } from '../../lib/bridge'
import type { LibraryItem } from '../../platform/types'
import { useAppStore } from '../../store/useAppStore'
import { LibraryPage } from './LibraryPage'

/** P0 原生产物页：读 main 的扫描结果，不再走旧 artifact store。 */
export function PlatformLibraryPage() {
  const closeArtifacts = useAppStore((s) => s.closeArtifacts)
  const openPlatformArtifactTab = useAppStore((s) => s.openPlatformArtifactTab)
  const showToast = useAppStore((s) => s.showToast)
  const [items, setItems] = useState<LibraryItem[]>([])
  const [loading, setLoading] = useState(true)
  const [error, setError] = useState<string | null>(null)

  const load = useCallback(async () => {
    const p = bridge?.platform
    if (!p) {
      setError('当前主进程没有产物平台通道')
      setLoading(false)
      return
    }
    const r = await p.libraryList()
    if (!r.ok) {
      setError(r.error ?? r.code ?? '扫描失败')
      setLoading(false)
      return
    }
    setItems(((r.data?.items ?? []) as LibraryItem[]).filter((x) => x && typeof x.id === 'string'))
    setError(null)
    setLoading(false)
  }, [])

  useEffect(() => {
    void load()
    const off = bridge?.platform?.onEvent((e) => {
      if (e.type === 'library:changed') void load()
    })
    return () => off?.()
  }, [load])

  return (
    <LibraryPage
      items={items}
      loading={loading}
      error={error}
      onOpen={(item) => {
        // 文件夹丢了就没有可打开的 view：硬开会得到一个 404 的空白 Shell，
        // 用户只会以为「产物坏了」。这里说清楚，等恢复（P1 回收站）再开放。
        if (item.folderMissing) {
          showToast('产物文件夹已丢失，无法打开', 'error')
          return
        }
        openPlatformArtifactTab({ id: item.id, key: item.key, title: item.title, type: item.type })
        closeArtifacts()
      }}
      onReveal={(item) => {
        if (bridge?.showItemInFolder) void bridge.showItemInFolder(item.root)
      }}
      onClose={closeArtifacts}
      onOpenPlatformHome={() => showToast('平台首页在 P1 接入', 'ok')}
    />
  )
}
