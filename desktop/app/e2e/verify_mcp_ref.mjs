#!/usr/bin/env node
// `/mcp:<server>` 引用回归（用户 2026-11 需求：`/` 菜单里也要能点名一台 MCP 服务器）。
//
// 要验的四件事，都是"看着对但其实错"那一类：
//   ① 菜单第三组 = MCP 服务器（与技能/内置并列），行文本是 `/mcp:<server>`；
//   ② 匹配走服务器的**裸名字**：打 `/git` 要能找到 `/mcp:github`（用户记的是 github，
//      不是我们插入的命名空间前缀）；打错的名字（`/mcp:nope`）必须**回落成普通文本**，
//      不能被命令通道吞掉（吞掉的后果是消息发出去毫无反应）；
//   ③ 插入的 token 后面带一个分隔空格 —— `/mcp:github帮我查` 里的服务器名会变成
//      「github帮我查」→ 查不到 → 静默退化成普通文本。这条是解析契约，钉死它；
//   ④ 发出后转录里有一行 **MCP(github)**（模型面提示块的同形呈现）+ 用户气泡上的
//      MCP 徽章（.rt-tok[data-kind="mcp"]）—— 用户要能看见"引用挂上了"。
//
// 走真实的浏览器 + mock transport（不经 bridge）：菜单/插入/块渲染全在前端，
// 服务端那一半（工具名提示文本）在 Go 侧的 mcp_ref_test.go 里钉。
//
// 用法：cd desktop/app && node e2e/verify_mcp_ref.mjs（不需要先 build：起 vite dev）
// 退出码：全通过 0；任一断言失败非 0。
import { chromium } from 'playwright'
import { spawn } from 'child_process'
import path from 'path'
import { fileURLToPath } from 'url'
import { freePort, waitHttp, isPrecondition, exitCodeOf } from './_serve.mjs'

const __dirname = path.dirname(fileURLToPath(import.meta.url))
const APP = path.resolve(__dirname, '..')

let pass = 0
const ok = (m) => { pass++; console.log(`  ✅ ${m}`) }
const assert = (cond, m) => { if (!cond) throw new Error(`断言失败: ${m}`); ok(m) }

const PORT = await freePort()
const server = spawn('node', [path.join(APP, 'node_modules', 'vite', 'bin', 'vite.js'), '--port', String(PORT), '--strictPort'], { cwd: APP, stdio: 'ignore' })
const stopServer = () => { try { server.kill('SIGTERM') } catch { /* already gone */ } }
process.on('exit', stopServer)

/** 菜单当前可见的命令 token（分组无关，按行序）。 */
const menuTokens = (page) => page.locator('[data-pop="cmd"] .pop-row .k').allInnerTexts()
/** 展开转录里折叠的一轮（简洁档把整轮收成 Worked…），返回工具行文本。 */
async function toolRowsOf(page) {
  const act = page.locator('.narrative .rt-act').first()
  if (await act.count()) { await act.click(); await page.waitForTimeout(300) }
  return page.locator('.tool-row').allInnerTexts()
}

async function main() {
  await waitHttp(`http://localhost:${PORT}/`, { child: server, timeoutMs: 120000 })
  const browser = await chromium.launch({ headless: true, channel: 'chrome' })
  try {
    const page = await browser.newPage({ viewport: { width: 1440, height: 900 } })
    page.on('pageerror', (e) => console.error('[pageerror]', e.message))
    await page.addInitScript(() => localStorage.setItem('go-code.projects', JSON.stringify({ paths: ['/mock/proj-auth'], active: '/mock/proj-auth' })))
    await page.goto(`http://localhost:${PORT}/`, { waitUntil: 'domcontentloaded' })
    const composer = page.locator('textarea[placeholder*="输入消息"]')
    await composer.waitFor({ timeout: 30000 })
    await page.waitForTimeout(600)

    // —— ① 第三组：MCP 服务器 ——
    await composer.fill('/')
    await page.waitForTimeout(600) // 首开拉 skills + mcp_list
    const groups = await page.locator('[data-pop="cmd"] .pop-label').allInnerTexts()
    assert(groups.some((g) => g.includes('MCP')), `菜单出现 MCP 分组（实得 ${JSON.stringify(groups)}）`)
    const all = await menuTokens(page)
    assert(all.includes('/mcp:github'), `MCP 行用 /mcp:<server> 形态（实得 ${JSON.stringify(all)}）`)

    // —— ② 裸名字匹配 + 前缀匹配 ——
    await composer.fill('/mcp:gi')
    await page.waitForTimeout(300)
    const byPrefix = await menuTokens(page)
    assert(byPrefix.includes('/mcp:github') && !byPrefix.includes('/mcp:memory'), `按前缀过滤（实得 ${JSON.stringify(byPrefix)}）`)
    await composer.fill('/git')
    await page.waitForTimeout(300)
    const byAlias = await menuTokens(page)
    assert(byAlias.includes('/mcp:github'), `打服务器裸名字也能找到（实得 ${JSON.stringify(byAlias)}）`)

    // —— ③ 点选插入：token + 分隔空格 ——
    await composer.fill('/mcp:gi')
    await page.waitForTimeout(300)
    await page.locator('[data-pop="cmd"] .pop-row', { hasText: '/mcp:github' }).first().click()
    await page.waitForTimeout(200)
    const inserted = await composer.inputValue()
    assert(inserted === '/mcp:github ', `插入 token 且带分隔空格（实际 ${JSON.stringify(inserted)}）`)
    assert(await page.locator('[data-pop="cmd"]').count() === 0, '插入后菜单关闭')

    // —— ④ 发送 → MCP 块 + 用户气泡徽章 ——
    await composer.pressSequentially('帮我查一下 issue 42', { delay: 5 })
    await composer.press('Enter')
    await page.waitForTimeout(1200)
    const rows = await toolRowsOf(page)
    assert(rows.some((r) => r.includes('MCP(github)')), `转录出现 MCP(github) 块（实得 ${JSON.stringify(rows)}）`)
    const chips = await page.locator('.rt-tok[data-kind="mcp"]').allInnerTexts()
    assert(chips.includes('/mcp:github'), `用户气泡带 MCP 徽章（实得 ${JSON.stringify(chips)}）`)
    // 徽章与块都只是"引用"，不是新的用户输入：原文一个字都不许被改写或吃掉
    const bubble = (await page.locator('.rt-you').allInnerTexts()).join('\n')
    assert(bubble.includes('/mcp:github 帮我查一下 issue 42'), `气泡保留用户原话（实得 ${JSON.stringify(bubble)}）`)

    // —— 未配置的服务器：回落成普通文本，绝不静默 ——
    await composer.fill('/mcp:nope 这台没配')
    await page.waitForTimeout(200)
    assert(await page.locator('[data-pop="cmd"]').count() === 0, '未知服务器不弹菜单')
    await composer.press('Enter')
    await page.waitForTimeout(1200)
    const fallbackBubble = (await page.locator('.rt-you').allInnerTexts()).join('\n')
    assert(fallbackBubble.includes('/mcp:nope 这台没配'), `未知引用按普通文本发出（实得 ${JSON.stringify(fallbackBubble)}）`)
    const rows2 = await page.locator('.tool-row', { hasText: 'MCP(nope)' }).count()
    assert(rows2 === 0, '未知引用不产生 MCP 块（不做假承诺）')

    // —— ⑤ 能力弹层里的 MCP 行：与 `/` 菜单同一套插入语义（点一行「就用它」）——
    // 两个入口各写一份插入逻辑迟早漂移（一个带空格一个不带，MCP 的名字立刻被撑坏），
    // 所以这里验的是「点它写进输入框的东西，和菜单选中写进去的一模一样」。
    await composer.fill('')
    await page.locator('.caps-btn').click()
    await page.waitForTimeout(400)
    const capsRows = page.locator('.caps-pop .acc-row', { hasText: 'MCP' })
    assert(await capsRows.count() === 1, '能力弹层里有 MCP 分组')
    await capsRows.first().click()
    await page.waitForTimeout(200)
    await page.locator('.caps-pop .pop-row', { hasText: 'github' }).first().click()
    await page.waitForTimeout(200)
    assert((await composer.inputValue()) === '/mcp:github ', `能力弹层插入与菜单一致（实际 ${JSON.stringify(await composer.inputValue())}）`)
  } finally {
    await browser.close()
    stopServer()
  }
  console.log(`\n[verify] /mcp:<server> 引用回归全部通过（${pass} 项断言）`)
}

main().catch((e) => {
  if (isPrecondition(e)) console.error(`\n❌ 前置不满足：${e.message}`)
  else console.error('\nFAIL', e)
  stopServer()
  process.exit(exitCodeOf(e))
})
