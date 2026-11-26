// 文件路径 → shiki 语言 id（**唯一判据**：右栏编辑器、最终文件、独立预览共用）。
//
// 为什么单独一层而不是留在 useCodeHtml 里：同一份扩展名映射此前只服务预览，编辑器
// 要加高亮时再抄一份必然漂移（`.vue` 在一处是 vue、另一处落 text 这类）。这里只做
// 纯函数，可单测，不依赖 React / DOM / shiki 运行时。
//
// 判据顺序：**文件名**（Dockerfile / Makefile / .gitignore）→ 扩展名 → 兜底 'text'。
// 未知扩展名不是错误：text 仍然有等宽样式与主题前景色，只是没有语法色。
import { extOf } from './visualFile'

/** 无需扩展名、按整名识别的文件（小写比较）。 */
const BASE_NAMES: Record<string, string> = {
  dockerfile: 'dockerfile',
  'dockerfile.dev': 'dockerfile',
  'dockerfile.prod': 'dockerfile',
  makefile: 'makefile',
  'gnumakefile': 'makefile',
  'cmakelists.txt': 'cmake',
  rakefile: 'ruby',
  gemfile: 'ruby',
  'gemfile.lock': 'ruby',
  'brewfile': 'ruby',
  vagrantfile: 'ruby',
  procfile: 'text',
  'go.mod': 'text',
  'go.sum': 'text',
  'cargo.lock': 'toml',
  '.gitignore': 'text',
  '.gitattributes': 'text',
  '.dockerignore': 'text',
  '.npmignore': 'text',
  '.npmrc': 'ini',
  '.editorconfig': 'ini',
  '.prettierrc': 'json',
  '.eslintrc': 'json',
  '.babelrc': 'json',
}

const EXT_LANG: Record<string, string> = {
  // —— 语言 ——
  go: 'go',
  ts: 'typescript', mts: 'typescript', cts: 'typescript', tsx: 'tsx',
  js: 'javascript', mjs: 'javascript', cjs: 'javascript', jsx: 'jsx',
  py: 'python', pyi: 'python', pyw: 'python',
  rb: 'ruby', rake: 'ruby', gemspec: 'ruby',
  php: 'php', java: 'java',
  c: 'c', h: 'c',
  cc: 'cpp', cpp: 'cpp', cxx: 'cpp', 'c++': 'cpp', hpp: 'cpp', hh: 'cpp', hxx: 'cpp', ipp: 'cpp',
  cs: 'csharp', fs: 'fsharp', fsx: 'fsharp', fsi: 'fsharp',
  rs: 'rust',
  swift: 'swift', kt: 'kotlin', kts: 'kotlin',
  scala: 'scala', sc: 'scala',
  lua: 'lua', r: 'r', dart: 'dart',
  pl: 'perl', pm: 'perl', t: 'perl',
  ex: 'elixir', exs: 'elixir', erl: 'erlang', hrl: 'erlang',
  hs: 'haskell', lhs: 'haskell',
  clj: 'clojure', cljs: 'clojure', cljc: 'clojure', edn: 'clojure',
  ml: 'ocaml', mli: 'ocaml',
  groovy: 'groovy', gradle: 'groovy',
  jl: 'julia', zig: 'zig', nim: 'nim', sol: 'solidity',
  v: 'v', sv: 'verilog', svh: 'verilog', vhd: 'vhdl', vhdl: 'vhdl',
  // —— Web ——
  html: 'html', htm: 'html', xhtml: 'html',
  vue: 'vue', svelte: 'svelte', astro: 'astro',
  css: 'css', scss: 'scss', sass: 'sass', less: 'less', styl: 'stylus',
  // —— 数据 / 配置 ——
  json: 'json', jsonc: 'jsonc', json5: 'json5',
  yaml: 'yaml', yml: 'yaml',
  toml: 'toml',
  ini: 'ini', cfg: 'ini', conf: 'ini', properties: 'properties',
  xml: 'xml', svg: 'xml', plist: 'xml', xsl: 'xml', xslt: 'xml', rss: 'xml',
  sql: 'sql',
  graphql: 'graphql', gql: 'graphql',
  proto: 'protobuf',
  // —— 文档 / 脚本 ——
  md: 'markdown', markdown: 'markdown', mdx: 'mdx', rst: 'rst',
  tex: 'latex', latex: 'latex', sty: 'latex', cls: 'latex',
  sh: 'shellscript', bash: 'shellscript', zsh: 'shellscript', ksh: 'shellscript',
  fish: 'fish',
  ps1: 'powershell', psm1: 'powershell', psd1: 'powershell',
  bat: 'bat', cmd: 'bat',
  diff: 'diff', patch: 'diff',
  // —— 构建 / 服务配置 ——
  nginx: 'nginx',
  // —— 纯文本（仍走等宽视图）——
  txt: 'text', log: 'text', text: 'text', out: 'text', err: 'text',
}

/** 按文件名识别（.env / .env.local / tsconfig.json 这类带点的特例也在这里）。 */
function langOfBaseName(lower: string): string | undefined {
  const exact = BASE_NAMES[lower]
  if (exact) return exact
  if (lower === '.env' || lower.startsWith('.env.')) return 'dotenv'
  if (lower.startsWith('tsconfig') && lower.endsWith('.json')) return 'jsonc'
  if (lower.startsWith('jsconfig') && lower.endsWith('.json')) return 'jsonc'
  if (lower.endsWith('.dockerfile')) return 'dockerfile'
  if (lower.endsWith('.mk')) return 'makefile'
  if (lower.endsWith('.cmake')) return 'cmake'
  // 隐藏的 rc/profile 文件：.bashrc / .zshrc / .profile / .bash_profile
  if (/^\.(bash|zsh|ksh|sh)?(rc|profile)$/.test(lower) || lower === '.profile') return 'shellscript'
  return undefined
}

/**
 * 路径 → shiki 语言 id。永远有值（未知 → 'text'）。
 *
 * 入参可以是绝对路径、工作区相对路径或裸文件名；只取最后一段，不做文件系统访问。
 */
export function langFromPath(p: string): string {
  const base = String(p ?? '').split(/[\\/]/).pop() || ''
  const lower = base.toLowerCase()
  const byName = langOfBaseName(lower)
  if (byName) return byName
  return EXT_LANG[extOf(lower)] ?? 'text'
}
