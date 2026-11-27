#!/usr/bin/env electron
// 产物视图池的 LRU（主进程侧契约，不依赖右栏 UI）：
//   · 超过 MAX_LIVE 就淘汰**最久没用**的视图，淘汰时发 `evicted` 事件（标签由渲染层保留）；
//   · `leaveLosesWork` 是红线：会丢编辑的视图永远不淘汰；
//   · 淘汰后同一个 artifact 再 open 会重新建视图（renderer 侧切回标签时走 platform:reopen）。
// 渲染层「标签不消失 + 切回来重新加载」由 scripts/test-platform-tabs.mjs（E/F 段）覆盖。
const { app: electronApp } = require('electron')
const path = require('node:path')
const { makeChecks, waitFor, boot, finish, sleep } = require('./_platform_e2e_harness.cjs')

const { fails, check } = makeChecks()
const VIEW_STATE = path.join(__dirname, '..', '..', 'dist-electron', 'platform', 'artifact-view.js')
const av = require(VIEW_STATE)
const { MAX_LIVE } = av

const ctx = boot({ title: 'lru', seed: () => {} })

electronApp.whenReady().then(async () => {
  let code = 1
  try {
    const win = await ctx.ready
    await ctx.listening
    const origin = `http://127.0.0.1:${ctx.server.address().port}`

    const evicted = []
    av.setArtifactSink((e) => {
      if (e.type === 'evicted') evicted.push(e.tabId)
    })

    const openOne = (n) => {
      const v = av.openArtifactView(win, {
        artifactId: `art_pool${n}`,
        viewId: `view_pool${n}`,
        embedUrl: `${origin}/a/art_pool${n}?oa_view=v${n}`,
      })
      // 除第一个外都当「已保存」：第一个要留着验证 LRU 顺序。
      if (n > 0) av.setArtifactSaved(v.id, 'saved', false)
      return v
    }

    const opened = []
    for (let i = 0; i < MAX_LIVE; i++) opened.push(openOne(i))
    eqLen(av.listArtifactViews(win).length, MAX_LIVE, `${MAX_LIVE} 个视图都在池里`)

    // 第 MAX_LIVE+1 个：淘汰最久没用的那个（opened[0]），并且要发 evicted。
    const extra = openOne(MAX_LIVE)
    const alive = av.listArtifactViews(win).map((v) => v.artifactId)
    eqLen(alive.length, MAX_LIVE, `再开一个后仍不超过 MAX_LIVE`)
    check('最久没用的视图被淘汰', !alive.includes('art_pool0'), JSON.stringify(alive))
    check('新开的进了池', alive.includes(`art_pool${MAX_LIVE}`), JSON.stringify(alive))
    check('淘汰会发 evicted 事件（渲染层据此保留标签）', evicted.includes(opened[0].id), JSON.stringify(evicted))
    check('被淘汰的视图已销毁', !av.artifactViewState(opened[0].id).ok, JSON.stringify(av.artifactViewState(opened[0].id)))

    // leaveLosesWork 红线：把最老的标成「关掉会丢工作」，它必须活下来。
    av.setArtifactSaved(opened[1].id, 'unsaved', true)
    av.openArtifactView(win, { artifactId: 'art_pool_extra2', viewId: 'view_pool_extra2', embedUrl: `${origin}/a/art_pool_extra2?oa_view=v2` })
    const alive2 = av.listArtifactViews(win).map((v) => v.id)
    check('leaveLosesWork 的视图不被淘汰（红线）', alive2.includes(opened[1].id), JSON.stringify(alive2))
    check('仍然不超过 MAX_LIVE', alive2.length <= MAX_LIVE, String(alive2.length))

    // 同一个 artifact 重新 open：新视图、同一 artifactId（切回标签时的路径）。
    const again = av.openArtifactView(win, { artifactId: 'art_pool0', viewId: 'view_pool0b', embedUrl: `${origin}/a/art_pool0?oa_view=v0b` })
    check('同一个 artifact 可以重新打开（切回时重新加载）', av.artifactViewState(again.id).ok, JSON.stringify(av.artifactViewState(again.id)))

    code = fails.length ? 1 : 0
    console.log(fails.length ? `\n❌ ${fails.length} failed` : '\n✅ platform lru e2e passed')
  } catch (e) {
    console.error(`\n❌ e2e 中断：${e?.stack ?? e}`)
  } finally {
    finish(ctx.server, code)
  }
})

function eqLen(actual, expected, label) {
  check(label, actual === expected, `actual=${actual} expected=${expected}`)
}
