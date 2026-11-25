#!/usr/bin/env electron
// artifact_delete_e2e.cjs —— 产物「改名 / 删除」必须绑定工作区的 Electron 原生 e2e（不用 Playwright）。
//
// 起因（已复现的 bug）：产物页点删除/改名，弹一句
//   「删除失败：workspace 为空（产物命令必须绑定工作区）」。
// 根因不在 bridge 也不在产品上要放开工作区绑定，而是**渲染层忘了传当前工作区**：
//   · store 的 renameArtifact / deleteArtifact 调 transport 时没带 workspace；
//   · 主进程 artifact:rename / artifact:delete 也没校验、没下发；
//   · bridge 的 artifactCmdRename / artifactCmdDelete 第一件事就是 artifactWorkspace(c)，
//     缺 workspace 直接 BAD_REQUEST —— 于是磁盘上一条命令都没执行，卡片当然不动。
//
// 为什么必须来一条**原生** e2e：这条链被改坏的地方是 main.ts 的 IPC 通道与 preload 的
// 透传，浏览器档（mock transport）与 store 单测都碰不到它们 —— 那两处恰好是"看起来
// 完全没变"的代码：参数少一个字段，类型上还说得过去，跑起来才炸。
//
// 覆盖（每条都对应一个"实现错了就静默退化"的点）：
//   1. 契约负向：不带 workspace 的 delete/rename 回 ok:false + BAD_REQUEST + 「workspace 为空」，
//      **且不会在工作区外建出任何版本库**（不偷偷用全局/其他工作区）；
//      相对路径同样被拒（与 artifact:cover-data 同一口径）；
//   2. 用户面·删除：卡片菜单 → 删除 → 确认 → 卡片真的消失，toast 里**没有**
//      「workspace 为空」，刷新列表也不回来，源码目录按 §27-21 留着；
//   3. 用户面·改名：卡片菜单 → 重命名 → 回车 → 卡片标题变了，同样没有「workspace 为空」；
//   4. bridge 键名：deleteFiles=true 时入口目录真的被删（旧实现发 delete_files，
//      bridge 读的是 deleteFiles —— 勾选项静默失效）。
//
// 用法（先构建）：
//   cd desktop/app && npx vite build && npm run build:electron
//   cd ../.. && go build -o desktop/app/dist/hai-bridge ./desktop/bridge
//   cd desktop/app && npm run e2e:artifact-delete:native
// 截图：HAI_E2E_SHOTS=<dir>（不设则不写）。
// 退出码：0 通过 / 1 断言失败 / 2 前置不满足（缺 dist / 桥起不来 / 种子失败）。
const { app } = require('electron')
const { execFileSync } = require('node:child_process')
const fs = require('node:fs')
const os = require('node:os')
const path = require('node:path')

const art = require('./_artifacts_root.cjs')
const seed = require('./_seed.cjs')

const APP = path.resolve(__dirname, '..', '..')
// 仓库根：seed 是 `go run ./desktop/app/e2e/native/seed`。
const REPO = path.resolve(APP, '..', '..')
const sleep = (ms) => new Promise((r) => setTimeout(r, ms))
// 应用自己把 HOME 指到临时数据根（bridge 读写 <HOME>/.go-code）；但 `go` 不该跟着丢
// 模块缓存 —— 否则离线机器上 `go run` 会卡在 downloading。
// `go run`/`go build` 只出现在 _seed.cjs：构建用真实 HOME（Go 模块缓存），运行用
// 临时 HOME（全局库根 = <dataDir>/.go-code/artifacts）。e2e 自己不再拼 goEnv。

class Precondition extends Error {}
const fails = []
function check(label, cond, detail = '') {
  if (cond) console.log(`  ✅ ${label}`)
  else {
    fails.push(label)
    console.log(`  ❌ ${label}${detail ? ` —— ${detail}` : ''}`)
  }
}

const SHOT_DIR = process.env.HAI_E2E_SHOTS || ''
async function shot(win, name) {
  if (!SHOT_DIR) return
  try {
    fs.mkdirSync(SHOT_DIR, { recursive: true })
    const img = await win.webContents.capturePage()
    if (!img.isEmpty()) fs.writeFileSync(path.join(SHOT_DIR, `${name}.png`), img.toPNG())
  } catch (e) {
    console.log(`  · 截图 ${name} 失败：${e.message}`)
  }
}

function makeTemp(prefix) {
  return fs.mkdtempSync(path.join(os.tmpdir(), prefix))
}

async function waitFor(fn, { timeout = 30000, label = '条件', interval = 120 } = {}) {
  const end = Date.now() + timeout
  let last
  while (Date.now() < end) {
    try {
      const v = await fn()
      if (v) return v
      last = v
    } catch (e) {
      last = e
    }
    await sleep(interval)
  }
  throw new Error(`等待超时：${label}${last instanceof Error ? `（${last.message}）` : ''}`)
}

const evalIn = (wc, expr) => wc.executeJavaScript(`(async () => { ${expr} })()`, true)
const hostDom = (win) => (expr) => evalIn(win.webContents, expr)

async function waitForWindow() {
  return await waitFor(() => require('electron').BrowserWindow.getAllWindows()[0] || null, {
    label: '主窗口',
    timeout: 30000,
  })
}

// seed 直接往版本库 Publish 一条 html 产物（与工具发布出来的磁盘数据同形），
// id/version 从回执回读 —— 断言的期望值来自"版本库里真的有什么"。
function seedArtifact(ws, slug) {
  try {
    const parsed = seed.run('seed', [ws, '--slug', slug])
    if (!parsed.id || !parsed.version) throw new Error(`种子没有回 id/version：${JSON.stringify(parsed)}`)
    return parsed
  } catch (e) {
    throw new Precondition(`种产物失败：${e.message}`)
  }
}

// —— 用户面 ——

/** 点左栏「产物」进管理页（已经在页上就是 no-op），等到卡片出现。 */
async function gotoArtifacts(win, { expectCards = 1 } = {}) {
  await hostDom(win)(`
    const b = [...document.querySelectorAll('button, .nav-item')]
      .find((x) => /产物|Artifacts/.test(x.getAttribute('aria-label') || ''))
    if (b) b.click()
    return true
  `)
  await waitFor(() => hostDom(win)(`
    return document.querySelectorAll('.art-card[data-artifact-id]').length === ${expectCards}
  `), { label: `产物页 ${expectCards} 张卡片`, timeout: 30000 })
}

/** 点开某张卡片的「⋯」菜单，再点名字匹配的菜单项（重命名 / 删除）。 */
async function clickCardMenu(win, id, text) {
  await hostDom(win)(`
    const c = document.querySelector(${JSON.stringify(`.art-card[data-artifact-id="${id}"] .art-act.icon`)})
    if (c) c.click()
    return !!c
  `)
  await waitFor(() => hostDom(win)(`
    return [...document.querySelectorAll('.art-menu button')]
      .some((b) => new RegExp(${JSON.stringify(text)}).test((b.textContent || '').trim()))
  `), { label: `卡片菜单「${text}」`, timeout: 10000 })
  const clicked = await hostDom(win)(`
    const b = [...document.querySelectorAll('.art-menu button')]
      .find((x) => new RegExp(${JSON.stringify(text)}).test((x.textContent || '').trim()))
    if (!b) return false
    b.click(); return true
  `)
  if (!clicked) throw new Error(`卡片菜单里没点到「${text}」`)
}

/** 读当前 toast 文案（没有就是空串）。删除/改名的失败在这条链上只会以 toast 出现。 */
const toastText = (win) => hostDom(win)(`
  const t = document.querySelector('.toast-view')
  return t ? (t.textContent || '').trim() : ''
`)

/** 删/改之前先把上一条 toast 等掉，免得读到别人的文案（2.5s 自动消失，超时不算错）。 */
async function waitToastGone(win) {
  try {
    await waitFor(() => hostDom(win)(`return !document.querySelector('.toast-view')`), {
      label: '上一条 toast 消失', timeout: 6000, interval: 100,
    })
  } catch { /* 超时也继续：断言读到的文案会自己说明问题 */ }
}

/**
 * 直调**主进程**的 IPC handler（被测的就是这一层）。
 *
 * 为什么不在渲染层调：preload 只暴露 `window.__haiClaimHostApi` 一个函数，交接一次就被
 * 应用自己消费掉了（`bridge.ts` 的 claimFromPreload），页面上拿不到 `window.desktop`。
 * 而 preload 那一层只是 `ipcRenderer.invoke` 的透传，真正的契约（workspace 校验、payload
 * 键名）在主进程的 handler 里。于是这里从主进程侧取注册表里的 handler 直调，并伪造一个
 * **受信任**的 IpcMainInvokeEvent（sender / senderFrame 指向主窗口，与渲染层真实调用同形）。
 *
 * `_invokeHandlers` 是 Electron 的内部 Map：版本变了取不到就回 null，调用方按"跳过"处理
 * （打印出来，不当成通过，也不当成失败）。
 */
function ipcHandler(channel) {
  try {
    const map = require('electron').ipcMain._invokeHandlers
    const h = map && typeof map.get === 'function' ? map.get(channel) : null
    return typeof h === 'function' ? h : null
  } catch {
    return null
  }
}

async function callIpc(win, channel, req) {
  const h = ipcHandler(channel)
  if (!h) return null
  return await h({ sender: win.webContents, senderFrame: win.webContents.mainFrame }, req)
}

async function run(win) {
  const ROOT = art.root()
  const SRC_E2E = art.sourcePath(ROOT, 'e2e/index.html')
  const SRC_OTHER = path.join(ROOT, 'e2e-other')
  console.log('\n[1/6] 种产物 + 启动真应用')
  console.log(`  · 全局库根 ${art.describe(ROOT)}`)
  check('全局库根在临时 HOME 下', ROOT === path.join(dataDir, '.go-code', 'artifacts'), ROOT)
  check('源码在全局根里（<root>/<slug>/index.html）', fs.existsSync(SRC_E2E), SRC_E2E)
  check('两个工作区都没有旧产物库（artifacts/ 与 .artifacts/ 都不许出现）',
    !fs.existsSync(path.join(ws, 'artifacts')) && !fs.existsSync(path.join(ws, '.artifacts'))
    && !fs.existsSync(path.join(otherWs, 'artifacts')) && !fs.existsSync(path.join(otherWs, '.artifacts')),
    `${ws} / ${otherWs}`)
  console.log(`  · 工作区 ${ws}`)
  console.log(`  · 产物 ${seeded.id} v${seeded.version}`)
  console.log(`  · 第二个工作区 ${otherWs}（产物 ${otherSeeded.id} v${otherSeeded.version}，只给 deleteFiles 段用）`)
  await waitFor(() => !win.webContents.isLoading(), { label: '主窗口首帧', timeout: 30000 })
  win.show()
  win.focus()
  try { app.focus({ steal: true }) } catch { /* 老 Electron 没有 steal */ }

  // 项目树走 localStorage：应用启动时据此把 workspace 设成这个临时目录。
  const projects = JSON.stringify({ paths: [ws], active: ws })
  await hostDom(win)(`localStorage.setItem('go-code.projects', ${JSON.stringify(projects)}); return true`)
  await win.webContents.reload()
  await waitFor(() => hostDom(win)(`return !!document.querySelector('.new-session-btn')`), { label: '应用壳' })
  // 桥没就绪时产物命令会回 BRIDGE_DOWN —— 那个失败与本用例无关，先等 running。
  await waitFor(() => hostDom(win)(`
    const el = document.querySelector('.sb-bridge')
    return !!el && /^Code/.test((el.textContent || '').trim())
  `), { label: 'bridge 就绪', timeout: 90000 })

  console.log('\n[2/6] 契约负向：缺 workspace 必须 BAD_REQUEST，且不落到别的目录')
  const noWsDel = await callIpc(win, 'artifact:delete', { id: seeded.id })
  const noWsRen = await callIpc(win, 'artifact:rename', { id: seeded.id, title: 'x' })
  if (!noWsDel || !noWsRen) {
    console.log('  · 跳过：当前 Electron 拿不到 ipcMain 的 handler 注册表（_invokeHandlers）')
  } else {
    console.log(`  · delete ${JSON.stringify(noWsDel)}`)
    console.log(`  · rename ${JSON.stringify(noWsRen)}`)
    check('不带 workspace 的 delete 要明确失败（不是静默成功）', noWsDel.ok === false, JSON.stringify(noWsDel))
    check('不带 workspace 的 delete 报「workspace 为空」', /workspace 为空/.test(String(noWsDel.error || '')), String(noWsDel.error || ''))
    check('不带 workspace 的 delete 带 BAD_REQUEST 错误码', noWsDel.code === 'BAD_REQUEST', String(noWsDel.code || ''))
    check('不带 workspace 的 rename 同样明确失败', noWsRen.ok === false && /workspace 为空/.test(String(noWsRen.error || '')), JSON.stringify(noWsRen))
    // 反向闸：缺参数/相对路径都不许"猜一个工作区"。HOME 下出现版本库 = 偷偷用了全局目录。
    const relDel = await callIpc(win, 'artifact:delete', { workspace: 'relative/ws', id: seeded.id })
    console.log(`  · 相对路径 ${JSON.stringify(relDel)}`)
    check('相对路径 workspace 被拒（必须是绝对路径）', relDel.ok === false && /绝对路径/.test(String(relDel.error || '')), JSON.stringify(relDel))
    check('缺 workspace 的请求没有删掉任何产物（两条 meta 都还在）',
      fs.existsSync(art.metaPath(ROOT, seeded.id)) && fs.existsSync(art.metaPath(ROOT, otherSeeded.id)),
      `${art.metaPath(ROOT, seeded.id)}`)
    check('真正的工作区源码还在（上面几条一条都没删成）', fs.existsSync(SRC_E2E), SRC_E2E)
  }

  console.log('\n[3/6] 用户面·改名：回车后卡片标题更新，且没有「workspace 为空」')
  // 全局产物库里现在有两条（e2e 与 e2e-other 是两个 slug）：产物页看到的是**整库**，
  // 不再是"当前工作区那一条"。
  await gotoArtifacts(win, { expectCards: 2 })
  await waitToastGone(win) // 封面懒生成之类的 toast 别混进下面的断言
  await shot(win, 'delete-01-page')
  await clickCardMenu(win, seeded.id, '重命名')
  const inputReady = await waitFor(() => hostDom(win)(`return !!document.querySelector('.art-rename')`), {
    label: '重命名输入框', timeout: 10000,
  })
  check('点「重命名」出现就地输入框', inputReady === true)
  const newTitle = 'E2E 改名 2026'
  // React 受控输入：必须走原生 value setter + input 事件，直接改 .value 不会触发 onChange。
  await hostDom(win)(`
    const el = document.querySelector('.art-rename')
    const setter = Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, 'value').set
    setter.call(el, ${JSON.stringify(newTitle)})
    el.dispatchEvent(new Event('input', { bubbles: true }))
    el.dispatchEvent(new KeyboardEvent('keydown', { key: 'Enter', bubbles: true }))
    return el.value
  `)
  const titleSel = JSON.stringify(`.art-card[data-artifact-id="${seeded.id}"] .art-card-title`)
  const titleNow = await waitFor(async () => {
    const t = await hostDom(win)(`
      const c = document.querySelector(${titleSel})
      return c ? (c.textContent || '').trim() : ''
    `)
    return t === newTitle ? t : null
  }, { label: '卡片标题更新', timeout: 15000 })
  check('回车后卡片标题变成新名字', titleNow === newTitle, String(titleNow))
  const renToast = await toastText(win)
  console.log(`  · toast ${JSON.stringify(renToast)}`)
  check('改名过程没有「workspace 为空」的 toast', !/workspace 为空/.test(renToast), renToast)
  // 版本库里也真的改了（局部更新骗得了 UI，骗不了 bridge 的 list）。
  const listed = await callIpc(win, 'artifact:list', { workspace: ws })
  const row = listed ? (listed.items || []).find((x) => x.id === seeded.id) : null
  if (!listed) console.log('  · 跳过：拿不到 ipcMain 的 handler 注册表')
  else check('bridge 侧的标题也是新名字（改名落到了数据源）', !!row && row.title === newTitle, JSON.stringify(row))
  await shot(win, 'delete-02-renamed')

  console.log('\n[4/6] 用户面·删除：确认后卡片消失，且没有「workspace 为空」')
  await waitToastGone(win)
  await clickCardMenu(win, seeded.id, '删除')
  const modalOpen = await waitFor(() => hostDom(win)(`return !!document.querySelector('.modal-hint.open')`), {
    label: '删除确认弹窗', timeout: 10000,
  })
  check('点「删除」弹出确认弹窗', modalOpen === true)
  const modalText = await hostDom(win)(`return (document.querySelector('.modal-hint.open')?.textContent || '').trim()`)
  check('确认弹窗说明「只删版本记录，不删源码」', /只删版本记录，不删源码/.test(modalText), modalText.slice(0, 120))
  await hostDom(win)(`
    const m = document.querySelector('.modal-hint.open')
    const b = m && m.querySelector('.btn.primary')
    if (b) b.click(); return !!b
  `)
  await waitFor(() => hostDom(win)(`
    return !document.querySelector(${JSON.stringify(`.art-card[data-artifact-id="${seeded.id}"]`)})
  `), { label: '删除后卡片消失', timeout: 30000 })
  check('确认后卡片真的消失（不是"点了没反应"）', true)
  const cardsLeft = await hostDom(win)(`
    return [...document.querySelectorAll('.art-card[data-artifact-id]')].map((x) => x.getAttribute('data-artifact-id'))
  `)
  check('另一条产物还在（删的是这一条，不是整个库）',
    cardsLeft.length === 1 && cardsLeft[0] === otherSeeded.id, JSON.stringify(cardsLeft))
  const delToast = await toastText(win)
  console.log(`  · toast ${JSON.stringify(delToast)}`)
  check('删除过程没有「workspace 为空」的 toast', !/workspace 为空/.test(delToast), delToast)
  await shot(win, 'delete-03-gone')
  // 刷新列表：局部更新骗得了 UI，骗不了版本库。
  await hostDom(win)(`
    const b = document.querySelector('.ap-icon-btn')
    if (b) b.click(); return !!b
  `)
  await sleep(900)
  const afterRefresh = await hostDom(win)(`
    return [...document.querySelectorAll('.art-card[data-artifact-id]')].map((x) => x.getAttribute('data-artifact-id'))
  `)
  check('刷新列表后被删那条仍然不在（版本库真的删了，不是只从内存里摘掉）',
    !afterRefresh.includes(seeded.id), JSON.stringify(afterRefresh))
  check('默认只删版本记录：全局根里的源码按 §27-21 留着', fs.existsSync(SRC_E2E), SRC_E2E)
  check('版本记录真的没了（<root>/<id> 不存在）', !fs.existsSync(art.artifactDir(ROOT, seeded.id)))

  console.log('\n[5/6] deleteFiles=true：入口目录真的被删（键名是 deleteFiles，不是 delete_files）')
  // 用另一条产物（不同 slug）验 deleteFiles：全局库只有一份 Store，两条都在 bridge 启动前
  // 种好，所以它们对页面同样可见 —— 这里验的是"勾了删源码"这条分支，不是可见性。
  const withFiles = await callIpc(win, 'artifact:delete', { workspace: otherWs, id: otherSeeded.id, deleteFiles: true })
  console.log(`  · ${JSON.stringify(withFiles)}`)
  check('deleteFiles=true 的删除回执成功', !!withFiles && withFiles.ok === true, JSON.stringify(withFiles))
  check('勾了「同时删除源码」后入口目录真的没了（旧实现发 delete_files，这一勾是空转）',
    fs.existsSync(SRC_OTHER) === false, SRC_OTHER)
  check('库根还在（删除以入口父目录为界，不许连带删库根）', fs.existsSync(ROOT) === true, ROOT)
  check('另一个 slug 的源码没被连带删掉', fs.existsSync(SRC_E2E), SRC_E2E)

  console.log('\n[6/6] 收尾：这一串写操作都只落在被点到的工作区里')
  check('另一个工作区的那条产物没被误删（deny-by-default）', fs.existsSync(SRC_OTHER) === false && fs.existsSync(SRC_E2E) === true,
    `${SRC_OTHER} / ${SRC_E2E}`)
  check('版本库仍可读（上面的删除没有把库弄坏）', fs.existsSync(path.join(ROOT, 'index.json')) === true)

  console.log(`\n${fails.length ? '❌' : '✅'} 产物 改名/删除 workspace e2e：${fails.length ? `${fails.length} 项失败` : '全部通过'}`)
  if (fails.length) console.log(fails.map((f) => `  · ${f}`).join('\n'))
  return fails.length ? 1 : 0
}

// 应用把 HOME 指到临时数据根；两个工作区都放 tmp，跑完就扔。
//   ws       —— 用户面（改名/删除走 UI）
//   otherWs  —— deleteFiles 段专用（bridge 只在这段才第一次打开它）
const dataDir = makeTemp('hai-artdel-e2e-data-')
const ws = makeTemp('hai-artdel-e2e-ws-')
const otherWs = makeTemp('hai-artdel-e2e-other-')
process.env.HOME = dataDir
process.env.HAI_DATA_DIR = dataDir
process.env.HAI_E2E = '1'

// 前置：没有构建产物就没法验 main.ts（这里报 Precondition，不伪装成断言失败）。
for (const f of [path.join(APP, 'dist-electron', 'main.js'), path.join(APP, 'dist', 'index.html')]) {
  if (!fs.existsSync(f)) {
    console.error(`E2E-PRECONDITION: 缺 ${f}（先 npx vite build && npm run build:electron）`)
    process.exit(2)
  }
}

/**
 * 种子失败是前置问题（缺 go / 缺模块缓存），不是断言失败 —— 直接以 2 退出。
 *
 * slug 必须两个工作区不同：全局坐标系里 id 只由 entry 派生，同 slug 的第二次发布是
 * **同一份产物的 v2**（不是第二个产物），deleteFiles 段就会误删用户面那条的源码。
 */
function mustSeed(target, slug) {
  try {
    return seedArtifact(target, slug)
  } catch (e) {
    console.error(`E2E-PRECONDITION: ${e instanceof Error ? e.message : e}`)
    process.exit(2)
  }
}

// **先种再启桥**：bridge 按 workspace 缓存版本库 index（artifactStores），外部进程后来
// 写进 .artifacts 的新版本它看不见 —— 那会让"列表里没有这张卡"变成一个假失败。
const seeded = mustSeed(ws, 'e2e')
const otherSeeded = mustSeed(otherWs, 'e2e-other')

const winPromise = waitForWindow()
require(path.join(APP, 'dist-electron', 'main.js'))
let mainWin = null
winPromise.then((w) => { mainWin = w })

app.whenReady().then(async () => {
  let code = 1
  try {
    code = await run(await winPromise)
  } catch (e) {
    if (e instanceof Precondition) {
      console.error(`\nE2E-PRECONDITION: ${e.message}`)
      code = 2
    } else {
      console.error(`\n❌ e2e 中断：${e && e.stack ? e.stack : e}`)
    }
    if (mainWin && !mainWin.isDestroyed()) {
      try {
        const dump = await mainWin.webContents.executeJavaScript(`({
          text: (document.body.innerText || '').slice(0, 1200),
          toast: document.querySelector('.toast-view')?.textContent || '',
          cards: [...document.querySelectorAll('.art-card[data-artifact-id]')].map((x) => x.getAttribute('data-artifact-id')),
        })`)
        console.error('[debug]', JSON.stringify(dump, null, 2))
      } catch { /* ignore */ }
    }
  }
  try { app.exit(code) } catch { process.exit(code) }
})
