// slashRef-test.ts —— `/` 首词判定（isKnownSlashToken / slashTokenMatches / parseMcpRef）的单测。
//
// 为什么钉这些：这两条判定分别决定「回车之后这条消息去哪」和「菜单里看得见几行」，
// 一处判错就是用户侧的具体故障（菜单里有、回车却当成普通文本发出；或服务器停用后
// 菜单还挂着、发了只得到一条文本回显）。
import { test } from 'node:test'
import assert from 'node:assert/strict'
import {
  isKnownSlashToken,
  mcpRefToken,
  parseMcpRef,
  parsePluginRef,
  pluginRefToken,
  slashTokenMatches,
} from './slashRef'

const ctx = {
  builtin: ['/summary', '/clear', '/reload_skills'],
  skills: ['anysearch', 'code-review'],
  mcpServers: ['github', 'repo-tools'],
  pluginSurfaces: ['lens'],
}

test('引用 token 的构造与解析往返一致', () => {
  assert.equal(mcpRefToken('github'), '/mcp:github')
  assert.equal(parseMcpRef('/mcp:github'), 'github')
  assert.equal(parseMcpRef('/mcp:repo-tools'), 'repo-tools')
  // 不是引用：裸前缀、别的命令、带空白（`/mcp:a b` 是命令+正文，不是名字）
  assert.equal(parseMcpRef('/mcp:'), null)
  assert.equal(parseMcpRef('/anysearch'), null)
  assert.equal(parseMcpRef('/mcp:a b'), null)
  assert.equal(parseMcpRef('mcp:github'), null)
})

test('插件引用：/plugin:<id> 与 MCP 同构，但命名空间独立', () => {
  assert.equal(pluginRefToken('lens'), '/plugin:lens')
  assert.equal(parsePluginRef('/plugin:lens'), 'lens')
  assert.equal(parsePluginRef('/plugin:'), null)
  assert.equal(parsePluginRef('/plugin:a b'), null, '带空白是命令+正文，不是名字')
  assert.equal(parsePluginRef('/lens'), null)
  assert.equal(isKnownSlashToken('/plugin:lens', ctx), true)
  assert.equal(isKnownSlashToken('/plugin:gone', ctx), false, '没有全局工具的插件必须回退成文本')
  // 打裸名字也要能找到（菜单的 alias 匹配）：/len → /plugin:lens
  assert.equal(slashTokenMatches('/plugin:lens', 'lens', '/len'), true)
  assert.equal(slashTokenMatches('/plugin:lens', 'lens', '/plugin:le'), true)
})

test('已知命令：内置 / 技能 / 启用的 MCP 服务器', () => {
  assert.equal(isKnownSlashToken('/summary', ctx), true)
  assert.equal(isKnownSlashToken('/SUMMARY', ctx), true, '内置命令大小写不敏感')
  assert.equal(isKnownSlashToken('/anysearch', ctx), true)
  assert.equal(isKnownSlashToken('/mcp:github', ctx), true)
  assert.equal(isKnownSlashToken('/mcp:repo-tools', ctx), true)
})

test('未命中：未知技能、未启用/不存在的服务器、路径', () => {
  assert.equal(isKnownSlashToken('/nope', ctx), false)
  assert.equal(isKnownSlashToken('/mcp:unknown', ctx), false, '不存在的服务器必须回退成文本，不能进命令通道')
  assert.equal(isKnownSlashToken('/usr/bin', ctx), false, '绝对路径不能被劫持成命令')
  assert.equal(
    isKnownSlashToken('/mcp:off', { ...ctx, mcpServers: ['github'] }),
    false,
    '禁用/未列出的服务器同样回退',
  )
})

test('前缀匹配：完整 token 能命中，裸服务器名也能命中', () => {
  assert.equal(slashTokenMatches('/mcp:github', 'github', '/mcp:gi'), true)
  assert.equal(slashTokenMatches('/mcp:github', 'github', '/git'), true, '用户记的是服务器名')
  assert.equal(slashTokenMatches('/mcp:github', 'github', '/'), true, '刚打 / 时全部列出')
  assert.equal(slashTokenMatches('/mcp:github', 'github', '/mcp:gx'), false)
  assert.equal(slashTokenMatches('/mcp:github', 'github', '/gitx'), false)
  // 技能行没有 alias：只按 token 前缀匹配
  assert.equal(slashTokenMatches('/anysearch', undefined, '/any'), true)
  assert.equal(slashTokenMatches('/anysearch', undefined, '/search'), false)
})
