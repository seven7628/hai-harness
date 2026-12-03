// slashRef.ts —— 输入框「/」首词的两种判定（单一数据源）：
//   ① 「这个 token 是已知命令吗」→ 决定走 command 通道还是按普通文本发送（store.ask）；
//   ② 「这个 token 匹配当前输入前缀吗」→ 决定补全菜单里显示哪几行（Composer）。
//
// 为什么要抽出来：两边各写一份必然漂移 —— 菜单里能选中、回车却被当成普通文本发出去，
// 或者反过来（发得出去、菜单里看不见）都是用户看得见的错。MCP 引用的判定还要
// 「服务器是否存在且启用」这一层，重复写在组件里迟早漏掉一个分支。

/** MCP 引用的命名空间前缀：`/mcp:<server>`（与引擎内工具名 mcp__<server>__<tool> 同源）。 */
export const MCP_REF_PREFIX = 'mcp:'

/** 服务器的引用 token（菜单插入的就是它，后面跟正文）。 */
export function mcpRefToken(server: string): string {
  return `/${MCP_REF_PREFIX}${server}`
}

/** `/mcp:<server>` → server；不匹配（含空名字）→ null。大小写敏感（菜单恒小写前缀）。 */
export function parseMcpRef(tok: string): string | null {
  if (!tok.startsWith(`/${MCP_REF_PREFIX}`)) return null
  const server = tok.slice(MCP_REF_PREFIX.length + 1)
  if (!server || /\s/.test(server)) return null
  return server
}

/** 插件工具的命名空间前缀：`/plugin:<id>`（与模型侧工具名 plugin__<id>__<tool> 同源）。 */
export const PLUGIN_REF_PREFIX = 'plugin:'

/** 插件的引用 token（菜单插入的就是它，后面跟正文）。 */
export function pluginRefToken(surfaceID: string): string {
  return `/${PLUGIN_REF_PREFIX}${surfaceID}`
}

/** `/plugin:<id>` → id；不匹配（含空名字）→ null。大小写敏感（菜单恒小写前缀）。 */
export function parsePluginRef(tok: string): string | null {
  if (!tok.startsWith(`/${PLUGIN_REF_PREFIX}`)) return null
  const id = tok.slice(PLUGIN_REF_PREFIX.length + 1)
  if (!id || /\s/.test(id)) return null
  return id
}

/** 已知命令的判定输入：技能/服务器/插件只给**启用**的名字（禁用项不可选也不可发）。 */
export interface SlashRefCtx {
  builtin: readonly string[]
  skills: readonly string[]
  mcpServers: readonly string[]
  /** 声明了 scope=global 工具的插件 id（`/plugin:<id>`）。 */
  pluginSurfaces: readonly string[]
}

/**
 * 这个首词是不是已知命令（大小写不敏感）：
 * 内置命令、已启用技能、已启用的 MCP 服务器引用。
 *
 * 未命中 ≠ 错误：调用方按约定回退成普通文本（`/usr/bin` 这类路径不能被劫持进命令通道）。
 */
export function isKnownSlashToken(tok: string, ctx: SlashRefCtx): boolean {
  const t = tok.toLowerCase()
  if (ctx.builtin.some((c) => c.toLowerCase() === t)) return true
  if (ctx.skills.some((s) => `/${s}`.toLowerCase() === t)) return true
  const mcp = parseMcpRef(tok)
  if (mcp && ctx.mcpServers.some((s) => s === mcp)) return true
  const plugin = parsePluginRef(tok)
  if (plugin && ctx.pluginSurfaces.some((s) => s === plugin)) return true
  return false
}

/**
 * 补全候选是否匹配输入前缀。
 *
 * `alias` 是服务器的裸名字：打 `/git` 也要能找到 `/mcp:github` —— 用户脑子里记的是
 * 服务器名，不是我们插入的命名空间前缀。命中 alias 时插入的仍是完整 token。
 */
export function slashTokenMatches(cmd: string, alias: string | undefined, query: string): boolean {
  const q = query.toLowerCase()
  if (cmd.toLowerCase().startsWith(q)) return true
  const a = (alias ?? '').toLowerCase()
  // 两个命名空间前缀都剥掉：打 `/len` 要能找到 `/plugin:lens`，与 `/git` → `/mcp:github` 同理。
  const bare = q.replace(/^\/mcp:/, '').replace(/^\/plugin:/, '').replace(/^\//, '')
  return a !== '' && a.startsWith(bare)
}
