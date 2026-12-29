#!/usr/bin/env node
// 外部智能体（External Agents）端到端验收 —— 真组件 + 浏览器 mock transport。
//
// 验的是「实现错了会静默退化」的几处：
//   ① 设置 → 外部智能体：入口存在，mock 的三个智能体按状态渲染（**点 + 文字双编码**），
//      启停开关写回 mock 清单后状态跟着变；
//   ② 自定义智能体：表单新建 → 列表出现（来源「自定义」）→ 删除按钮 → ConfirmModal 确认 →
//      条目消失（内置条目没有删除按钮）；i18n 文案不泄漏 raw key；
//   ③ Composer 选择器（AgentPickerChip）：role=listbox/option、↑↓ 跳过不可选项、Home/End、
//      Esc 关闭并把焦点还给触发器；键盘选中 Codex 后 chip 显示「Codex · 外部」、
//      HAI 的模型芯片换成只读「由 Codex 管理」；
//   ④ 提交走 external_agent_task：mock 发 task_started/agent_start/... → 任务卡显示
//      AgentGlyph + 「外部」pill + 标签 `Codex · <title>`；切回 HAI 后提交不再走外部任务；
//   ⑤ 外部审批归属：用 dev 接缝 __mockEmit 注入 tool_approval_requested（带任务 id/run_id）→
//      审批卡显示外部归属（徽标 +「外部」pill + 说明）；无 run_id 推断时的标签兜底由 store 单测覆盖；
//   ⑥ 选择持久化：选 Codex 后刷新页面 → Composer 仍是 Codex（localStorage 水合 + 启动拉清单）；
//      在设置里停用 Codex → 清单回执把选择夹回 HAI（不把幽灵 id 留在输入区）。
//
// 用法：cd desktop/app && node e2e/verify_external_agents.mjs
// 退出码：全通过 0；任一断言失败非 0。
import { chromium } from 'playwright'
import { spawn } from 'node:child_process'
import path from 'node:path'
import { fileURLToPath } from 'node:url'
import { freePort, waitHttp } from './_serve.mjs'

const __dirname = path.dirname(fileURLToPath(import.meta.url))
const APP = path.resolve(__dirname, '..')
const PORT = Number(process.env.PORT) || await freePort()
const URL_BASE = `http://127.0.0.1:${PORT}/`

let pass = 0
const ok = (m) => { pass++; console.log(`  ✅ ${m}`) }
const assert = (cond, m) => { if (!cond) throw new Error(`断言失败: ${m}`); ok(m) }
const sleep = (ms) => new Promise((r) => setTimeout(r, ms))

// vite dev server（不是 preview）：dev 档才有 window.__mockEmit 接缝（mock.ts 只在 DEV 暴露）。
const server = spawn(
  process.execPath,
  [path.join(APP, 'node_modules', 'vite', 'bin', 'vite.js'), '--port', String(PORT), '--strictPort', '--host', '127.0.0.1'],
  { cwd: APP, stdio: 'pipe' },
)
let serverErr = ''
server.stderr.on('data', (d) => { serverErr += String(d) })
server.stdout.on('data', () => { /* 保持管道不阻塞 */ })
const stopServer = () => { try { server.kill('SIGTERM') } catch { /* 已退出 */ } }
process.on('exit', stopServer)

const watchdog = setTimeout(() => {
  console.error('\n❌ 超时（180s）：vite / chromium 未按预期完成')
  stopServer()
  process.exit(1)
}, 180_000)
watchdog.unref()

const browser = await chromium.launch({ headless: true })
let failed = false
try {
  await waitHttp(URL_BASE, { child: server, timeoutMs: 60_000 }).catch((e) => {
    throw new Error(`${e instanceof Error ? e.message : String(e)}\n--- vite stderr ---\n${serverErr.slice(-1200)}`)
  })

  const page = await browser.newPage({ viewport: { width: 1440, height: 900 } })
  const pageErrors = []
  page.on('pageerror', (e) => pageErrors.push(String(e)))

  // 预置一个 mock 工作区（浏览器下 mock transport 的 BootScreen 判定与 composer 都靠它）。
  await page.addInitScript((projects) => {
    if (!localStorage.getItem('go-code.projects')) {
      localStorage.setItem('go-code.projects', JSON.stringify(projects))
    }
  }, { paths: ['/mock/proj-auth'], active: '/mock/proj-auth' })

  // 页面内读真实 store（vite dev 模块缓存同一实例）。
  const storeState = () => page.evaluate(async () => {
    const m = await import('/src/store/useAppStore.ts')
    const s = m.useAppStore.getState()
    return {
      pick: s.externalAgentPick,
      agents: s.externalAgents.map((a) => ({ id: a.id, name: a.name, enabled: a.enabled, status: a.status })),
      taskMap: s.externalAgentTaskMap,
      taskCount: s.externalAgentTasks.length,
      activeSessionId: s.activeSessionId ?? '',
      focused: s.focusedAgent ?? null,
    }
  })
  const waitStore = (predSrc, msg, timeout = 15000) => page.waitForFunction(async (src) => {
    const m = await import('/src/store/useAppStore.ts')
    const s = m.useAppStore.getState()
    // eslint-disable-next-line no-new-func
    return Boolean(new Function('s', `return (${src})`)(s))
  }, predSrc, { timeout }).catch((e) => { throw new Error(`等待 store 条件失败（${msg}）：${e.message}`) })

  await page.goto(URL_BASE, { waitUntil: 'domcontentloaded' })
  // 选中外部智能体后 placeholder 会变成「交给 X 执行（外部智能体）…」，用类名定位更稳。
  const composer = page.locator('.composer textarea.input')
  await composer.waitFor({ state: 'visible', timeout: 30000 })
  // 建一个会话（与 verify_composer_issues 同一条路：浏览器 mock 的会话由新建按钮创建）。
  await page.getByRole('button', { name: '新建会话' }).first().click()
  await waitStore('Boolean(s.activeSessionId)', '新建会话后 activeSessionId 就位')
  await sleep(300)

  // ────────────────────────── ① 设置 → 外部智能体 ──────────────────────────
  await page.locator('aside.left button[aria-label="设置"], .left button[aria-label="设置"]').first().click()
  await page.waitForSelector('.settings-card', { timeout: 10000 })
  const nav = page.locator('.settings-nav-item', { hasText: '外部智能体' })
  assert(await nav.count() === 1, '设置导航里有「外部智能体」入口')
  await nav.click()
  await page.waitForSelector('.ext-agent-row[data-agent-id="codex"]', { timeout: 10000 })
  // i18n：面板里不出现 raw key（externalAgents.xxx 字面量）
  const tabText = await page.locator('.ext-agents-tab').innerText()
  assert(!/externalAgents\.[a-zA-Z]/.test(tabText), '设置面板文案全部本地化（无 raw i18n key 泄漏）')

  const rowOf = (id) => page.locator(`.ext-agent-row[data-agent-id="${id}"]`)
  assert(await page.locator('.ext-agent-row').count() === 3, 'mock 的三个智能体都渲染出来（Claude Code / Codex / Antigravity）')
  assert((await rowOf('codex').locator('.ext-agent-row-name').innerText()).trim() === 'Codex', 'Codex 行显示名称')
  // 双编码：每行同时有点（.agent-status-dot.is-*）与文案（.agent-status 文本）
  const statusOf = async (id) => {
    const row = rowOf(id)
    const dot = row.locator('.agent-status-dot')
    const label = row.locator('.agent-status')
    return {
      cls: (await dot.getAttribute('class')) ?? '',
      text: (await label.innerText()).trim(),
      hasDot: (await dot.count()) === 1,
    }
  }
  const stCodex = await statusOf('codex')
  assert(stCodex.hasDot && stCodex.cls.includes('is-ok') && stCodex.text === '已就绪', `Codex 状态双编码：点(ok) + 已就绪（实得 ${stCodex.cls} / ${stCodex.text}）`)
  const stClaude = await statusOf('claude')
  assert(stClaude.hasDot && stClaude.cls.includes('is-muted') && stClaude.text === '未启用', `Claude Code 状态双编码：点(muted) + 未启用（实得 ${stClaude.cls} / ${stClaude.text}）`)
  const stAgy = await statusOf('antigravity')
  assert(stAgy.hasDot && stAgy.cls.includes('is-muted') && stAgy.text === '未启用', `Antigravity 状态：未启用（实得 ${stAgy.text}）`)
  assert((await rowOf('antigravity').locator('.ext-agent-status-detail').innerText()).includes('未找到命令 agy'), '未安装原因不被藏进详情（status_detail 直接可见）')
  assert((await rowOf('codex').locator('.ext-agent-pill').innerText()).trim() === '外部', '设置行名旁有「外部」胶囊')
  assert(await rowOf('claude').locator('button.ext-agent-iconbtn.is-danger').count() === 0, '内置智能体不提供删除按钮')

  // 启停开关：claude 未启用 → 开 → 状态变已就绪 → 关 → 回未启用
  const claudeSwitch = rowOf('claude').locator('button[role="switch"]').first()
  assert(await claudeSwitch.getAttribute('aria-checked') === 'false', 'Claude Code 开关初始为关')
  await claudeSwitch.click()
  await page.waitForFunction(
    () => document.querySelector('.ext-agent-row[data-agent-id="claude"] .agent-status')?.textContent?.trim() === '已就绪',
    null, { timeout: 8000 },
  )
  assert((await statusOf('claude')).cls.includes('is-ok'), '启用后状态点转为 ok + 文案「已就绪」')
  await rowOf('claude').locator('button[role="switch"]').first().click()
  await page.waitForFunction(
    () => document.querySelector('.ext-agent-row[data-agent-id="claude"] .agent-status')?.textContent?.trim() === '未启用',
    null, { timeout: 8000 },
  )
  ok('开关关掉后状态回到「未启用」')

  // ────────────────────────── ② 自定义智能体：新建 → 删除（ConfirmModal）──────────────────
  await page.locator('.ext-agents-tab .btn.primary', { hasText: '添加自定义智能体' }).click()
  await page.waitForSelector('#ext-agent-form-name', { timeout: 5000 })
  await page.fill('#ext-agent-form-name', 'My Test Agent')
  await page.fill('#ext-agent-form-command', 'my-agent')
  await page.locator('.ext-agent-form-actions .btn.primary').click()
  await page.waitForSelector('.ext-agent-row[data-agent-id="custom-my-test-agent"]', { timeout: 8000 })
  const customRow = rowOf('custom-my-test-agent')
  assert((await customRow.innerText()).includes('自定义'), '新建的自定义智能体来源标「自定义」')
  const delBtn = customRow.locator('button.ext-agent-iconbtn.is-danger')
  assert(await delBtn.count() === 1, '自定义智能体有删除按钮')
  await delBtn.click()
  await page.waitForSelector('.confirm-card', { timeout: 5000 })
  const confirmText = await page.locator('.confirm-card').innerText()
  assert(confirmText.includes('删除自定义智能体') && confirmText.includes('My Test Agent'), '确认弹窗标题与对象名称正确')
  await page.locator('.confirm-card .btn.danger').click()
  await page.waitForFunction(
    () => !document.querySelector('.ext-agent-row[data-agent-id="custom-my-test-agent"]'),
    null, { timeout: 8000 },
  )
  ok('确认后自定义智能体从列表消失')
  assert(await rowOf('codex').count() === 1, '删除自定义条目不影响内置条目')
  const toastText = await page.locator('.toast-view').innerText().catch(() => '')
  assert(toastText.includes('已删除'), `删除成功有 toast 反馈（实得「${toastText.trim()}」）`)

  // 关闭设置
  await page.locator('.settings-close').click()
  await page.waitForSelector('.settings-card', { state: 'detached', timeout: 5000 })

  // ────────────────────────── ③ 选择器 keyboard 交互 ──────────────────────────
  const chip = page.locator('.agent-pick-chip')
  await chip.waitFor({ state: 'visible', timeout: 5000 })
  assert((await chip.innerText()).includes('HAI'), '初始 chip 是内置 HAI')
  // 打开：点触发器 → listbox；检查 aria 契约 + 不可选项 aria-disabled
  await chip.click()
  await page.waitForSelector('#agent-pick-listbox', { timeout: 5000 })
  assert(await chip.getAttribute('aria-expanded') === 'true', '展开时 aria-expanded=true')
  assert(await page.locator('#agent-pick-listbox [role="option"]').count() === 4, '选项 = 内置 HAI + 3 个外部智能体')
  const optionIdByText = async (label) => page.evaluate((lbl) => {
    const el = [...document.querySelectorAll('#agent-pick-listbox [role="option"]')].find((o) => (o.textContent ?? '').includes(lbl))
    return el?.id ?? ''
  }, label)
  const idHai = await optionIdByText('HAI')
  const idCodex = await optionIdByText('Codex')
  const idAgy = await optionIdByText('Antigravity')
  assert(Boolean(idHai && idCodex && idAgy), '三个关键选项都有 id（aria-activedescendant 可指向）')
  const agyOpt = page.locator(`#${idAgy}`)
  assert(await agyOpt.getAttribute('aria-disabled') === 'true', '未安装项 aria-disabled（原因写在副文案，不静默消失）')
  assert((await agyOpt.innerText()).includes('未安装'), '不可选项副文案给出原因（未安装）')
  // Esc 关闭 + 焦点回到触发器
  await page.keyboard.press('Escape')
  await page.waitForSelector('#agent-pick-listbox', { state: 'detached', timeout: 5000 })
  const focusedIsChip = await page.evaluate(() => document.activeElement?.classList.contains('agent-pick-chip') === true)
  assert(focusedIsChip, 'Esc 关闭菜单后焦点回到触发器')

  // 键盘：↑↓ 跳过不可选（claude 停用）→ Home/End → Enter 选中 Codex
  await chip.focus()
  await page.keyboard.press('ArrowDown') // 打开并把 active 放到当前选择（HAI）
  await page.waitForSelector('#agent-pick-listbox', { timeout: 5000 })
  assert(await chip.getAttribute('aria-activedescendant') === idHai, '打开时 active 指向当前选择 HAI')
  await page.keyboard.press('ArrowDown')
  assert(await chip.getAttribute('aria-activedescendant') === idCodex, '↓ 跳过停用项，落到 Codex')
  await page.keyboard.press('Home')
  assert(await chip.getAttribute('aria-activedescendant') === idHai, 'Home 回到 HAI')
  await page.keyboard.press('End')
  assert(await chip.getAttribute('aria-activedescendant') === idCodex, 'End 落到最后一个可选（Codex）')
  await page.keyboard.press('Enter')
  await page.waitForSelector('#agent-pick-listbox', { state: 'detached', timeout: 5000 })
  assert((await chip.innerText()).includes('Codex') && (await chip.innerText()).includes('外部'), 'chip 显示「Codex · 外部」')
  assert(await page.locator('.agent-managed-chip').count() === 1, 'HAI 的模型芯片换成只读「由 Codex 管理」')
  assert((await page.locator('.agent-managed-chip').innerText()).includes('由 Codex 管理'), '只读芯片文案带外部智能体名')
  let st = await storeState()
  assert(st.pick === 'codex', 'store.externalAgentPick = codex')
  assert(JSON.parse(await page.evaluate(() => localStorage.getItem('go-code.externalAgentPick') ?? 'null')) === 'codex', '选择写入 localStorage')

  // ────────────────────────── ④ 提交 → external_agent_task → 车道/任务卡 ──────────────────────────
  await composer.fill('修一下构建')
  await composer.press('Enter')
  // 默认（简洁档）运行时皮肤会把这一轮的工作折成一行 `.rt-act`（「Worked · 1 subagent」），
  // 子智能体在展开体的车道行里 —— 先等折行出现，点开后断言归属展示（AgentGlyph + 外部 pill + 标签）。
  await page.waitForSelector('.narrative .rt-act, .narrative .la-row', { timeout: 15000 })
  if (await page.locator('.narrative .la-row').count() === 0) {
    await page.locator('.narrative .rt-act').first().click()
  }
  await page.waitForSelector('.narrative .la-row', { timeout: 10000 })
  const laneRow = page.locator('.narrative .la-row', { hasText: 'Codex · 修一下构建' }).first()
  assert(await laneRow.count() === 1, '车道行出现且标签为 `Codex · 修一下构建`')
  assert((await laneRow.locator('.la-name').innerText()).trim() === 'Codex · 修一下构建', '行标签保持 `<Agent> · <title>` 格式')
  assert((await laneRow.locator('.ext-agent-pill').innerText()).trim() === '外部', '车道行有「外部」pill')
  assert(await laneRow.locator('.la-ico [data-agent-glyph="codex"]').count() === 1, '行首图标是 Codex 的 AgentGlyph')
  st = await storeState()
  assert(Object.keys(st.taskMap).length === 1 && Object.values(st.taskMap)[0] === 'codex', 'store 登记 task_id → codex 映射')
  // 等任务收尾（mock 280ms 发 task_end）→ 车道行 data-s="done"
  await page.waitForFunction(() => {
    const rows = [...document.querySelectorAll('.narrative .la-row')]
    return rows.some((r) => (r.textContent ?? '').includes('Codex · 修一下构建') && r.getAttribute('data-s') === 'done')
  }, null, { timeout: 10000 })
  ok('任务结束后车道行进入 done 态')

  // ────────────────────────── ⑤ 切回 HAI，提交不再走外部任务 ──────────────────────────
  await chip.click()
  await page.waitForSelector('#agent-pick-listbox', { timeout: 5000 })
  await page.keyboard.press('Home')
  await page.keyboard.press('Enter')
  await page.waitForSelector('#agent-pick-listbox', { state: 'detached', timeout: 5000 })
  assert((await chip.innerText()).includes('HAI'), '切回 HAI 后 chip 显示 HAI')
  assert(await page.locator('.agent-managed-chip').count() === 0, '只读「由 X 管理」芯片消失，HAI 模型芯片回来')
  st = await storeState()
  assert(st.pick === 'hai', 'store.externalAgentPick = hai')
  assert(await page.evaluate(() => localStorage.getItem('go-code.externalAgentPick')) === null, '选回 HAI 清掉持久化键')
  await composer.fill('普通消息 123')
  await composer.press('Enter')
  await waitStore("s.views[s.activeSessionId]?.blocks.some((b) => b.kind === 'user' && (b.text ?? '').includes('普通消息 123'))", 'HAI 普通消息进会话')
  st = await storeState()
  assert(Object.keys(st.taskMap).length === 1 && st.taskCount === 1, '切回 HAI 后没有再发 external_agent_task')

  // 再选回 Codex（为持久化与审批归属铺路）
  await chip.click()
  await page.waitForSelector('#agent-pick-listbox', { timeout: 5000 })
  await page.keyboard.press('End')
  await page.keyboard.press('Enter')
  await page.waitForSelector('#agent-pick-listbox', { state: 'detached', timeout: 5000 })
  st = await storeState()
  assert(st.pick === 'codex', '再次选中 Codex')

  // ────────────────────────── ⑥ 外部审批归属（mock 接缝注入）──────────────────────────
  const taskInfo = await page.evaluate(async () => {
    const m = await import('/src/store/useAppStore.ts')
    const s = m.useAppStore.getState()
    const sid = s.activeSessionId ?? ''
    const view = s.views[sid]
    const card = view?.blocks.find((b) => b.kind === 'agent' && b.taskId)
    const taskId = card && card.kind === 'agent' ? card.taskId ?? '' : ''
    const runId = card && card.kind === 'agent' ? card.runId ?? '' : ''
    return { sid, taskId, runId }
  })
  assert(Boolean(taskInfo.taskId && taskInfo.runId), '找到外部任务的 taskId / runId')
  assert(await page.evaluate(() => typeof window.__mockEmit) === 'function', 'dev 接缝 __mockEmit 可用')
  await page.evaluate(({ sid, taskId, runId }) => {
    window.__mockEmit({
      event_type: 'tool_approval_requested',
      session_id: sid,
      id: 'ext-apr-1',
      run_id: runId,
      agent_task_id: taskId,
      name: 'external.codex.bash',
      arguments: '{"command":"ls"}',
      index: 0,
      timeout_ms: 60000,
    })
  }, taskInfo)
  await page.waitForSelector('.appr-dock .appr-ext-badge', { timeout: 10000 })
  const apprText = await page.locator('.appr-dock').innerText()
  assert(apprText.includes('Codex') && apprText.includes('外部'), '审批卡显示「Codex · 外部」归属徽标')
  assert(apprText.includes('外部智能体自行执行，HAI 仅代为确认'), '审批卡给出外部智能体的确认说明')
  ok('审批卡外部归属可见（tool_approval_requested 带任务归属 → 自动聚焦子会话并展示）')

  // ────────────────────────── ⑦ 选择持久化（刷新页面）+ 停用后夹回 HAI ──────────────────────────
  await page.reload({ waitUntil: 'domcontentloaded' })
  await page.waitForSelector('.agent-pick-chip', { timeout: 30000 })
  await chip.waitFor({ state: 'visible', timeout: 30000 })
  // 启动时因持久选择是外部 id 会自动拉一次 external_agents_list（否则重启后显示裸 id）
  await waitStore("s.externalAgentPick === 'codex' && s.externalAgents.some((a) => a.id === 'codex' && a.enabled)", '刷新后水合 codex 并拉回清单')
  await page.waitForFunction(() => {
    const c = document.querySelector('.agent-pick-chip')
    return Boolean(c && (c.textContent ?? '').includes('Codex') && (c.textContent ?? '').includes('外部'))
  }, null, { timeout: 10000 })
  ok('刷新后 Composer 仍显示「Codex · 外部」（localStorage 水合 + 启动拉清单）')

  // 设置里停用 Codex → external_agents_set 回执把选择夹回 HAI
  await page.locator('aside.left button[aria-label="设置"], .left button[aria-label="设置"]').first().click()
  await page.waitForSelector('.settings-card', { timeout: 10000 })
  await page.locator('.settings-nav-item', { hasText: '外部智能体' }).click()
  await page.waitForSelector('.ext-agent-row[data-agent-id="codex"]', { timeout: 10000 })
  await rowOf('codex').locator('button[role="switch"]').first().click()
  await waitStore("s.externalAgentPick === 'hai'", '停用 codex 后选择夹回 hai')
  await page.locator('.settings-close').click()
  await page.waitForSelector('.settings-card', { state: 'detached', timeout: 5000 })
  await page.waitForFunction(() => {
    const c = document.querySelector('.agent-pick-chip')
    return Boolean(c && (c.textContent ?? '').includes('HAI'))
  }, null, { timeout: 10000 })
  assert(await page.evaluate(() => localStorage.getItem('go-code.externalAgentPick')) === null, '停用后持久化键被清掉')
  ok('停用已选中的外部智能体 → Composer 自动回落内置 HAI')

  assert(pageErrors.length === 0, `页面无未捕获异常（实得 ${pageErrors.slice(0, 3).join(' | ')}）`)

  console.log(`\n[verify] 外部智能体端到端验收全部通过（${pass} 项断言）`)
} catch (e) {
  failed = true
  console.error('\n❌ FAIL', e instanceof Error ? e.message : e)
} finally {
  await browser.close().catch(() => {})
  stopServer()
  clearTimeout(watchdog)
}
process.exit(failed ? 1 : 0)
