# 带服务的网页插件示例

这个目录同时是 **manifest** 和 **前端服务**：没有 `panel.js`，宿主按 `web.start` 拉起
`node server.mjs`，就绪后用原生视图打开 `http://127.0.0.1:5235`，一个 entry 一个标签。

## 运行

```bash
# 只需要 Node >= 18，没有 npm install
node server.mjs
# 浏览器打开 http://127.0.0.1:5235 —— 此时没有 window.haiHost，页面会降级
```

把整个目录交给 CreateMode 安装（`surface_install({ target: "<绝对路径>" })`），或者：

```bash
bash desktop/vendor/create-mode-skills/create-mode/scripts/install-smoke.sh "$PWD/templates/surface-web-server"
```

然后在应用右栏 `＋ → 面板插件 → 带服务的网页示例` 打开。**不需要先手动启动 server**：
第一次打开标签时宿主会探活，没起才 spawn；关标签不杀服务，关插件/退出应用才停。

> 如果应用是从 Finder 启动的，`PATH` 里可能没有 `node`；把 `web.start.command` 改成
> `which node` 的绝对路径（例如 `/opt/homebrew/bin/node`）。

## 验证点

- 打开首页 → 满幅（没有右栏内边距/第二层滚动条），地址是 `http://127.0.0.1:5235/`。
- 打开「后台」→ 第二个标签；两个标签各自保活，切回来页面状态还在。
- 首页的「问 Agent」→ 走 `window.haiHost.command('agent.session')` + `agent.run`；
  会话出现在左栏插件分组，不属于用户当前对话。
- 杀掉 server 进程 → 宿主错误态 + 重试；点重试会重新 spawn。
- 改 `surface.json` / `server.mjs`（dev 安装）→ 插件热重载，不需要重启应用。

## 全局工具（`web.tool_api`）

manifest 里加 `web.tool_api`（相对 `web.url` 的路径，如 `/api/tool`）后，声明
`"scope": "global"` 的工具就由**宿主直连这个服务**执行，不需要面板在场、也不需要插件
自己发起 `agent.run`：

```
POST <web.url><tool_api>          {"tool":"<manifest 里的 name>","args":{...}}
200                               {"ok":true,"result":"<给模型的文本>"}
200                               {"ok":false,"error":"<给人看的原因>"}
```

宿主侧的行为（`desktop/bridge/surface_web_server.go`）：

- 服务没起时按 `web.start` 拉起并轮询 `health`（上限 `timeout_ms`，缺省 20s），退出时
  整组杀掉；已经在跑的服务只探活复用（Electron 的 `ensurePluginServer` 也是同一口径）；
- 结果超过 64 KiB 截断并留标记；非 200 / `ok:false` 都变成工具错误（模型看得到原因）；
- 只连 `web.url` 的 origin —— `tool_api` 安装期已判成单斜杠相对路径，不能填第二个 URL。

### 省上下文：`exposure`

`tools[].exposure` 决定工具进不进模型工具表（`direct` 缺省 / `codemode` / `deferred`）。
`deferred` = 不进工具表、不进描述，由 codemode 的 `searchTools()` 现查（引擎里仍可直呼）。
工具多、用得少的插件（如 Lens 的 17 个）应该用它：常驻 schema 每轮都要付 token。
`codemode.enabled=false` 时这两档自动退回 `direct` —— 否则工具既不声明也查不到。

没有 `web.tool_api` 的插件保持老通道（`tool.call` 事件 → 插件页面 → `tool.result`），
那条路要求「插件自己发起的 run + 面板在场」；`scope: global` 的工具在项目会话里会因此
报 `no active plugin run`。

## 自动验证（真 Electron）

```bash
cd desktop/app
npm run build:electron
npx vite build
(cd ../.. && go build -o desktop/app/dist/hai-bridge ./desktop/bridge)
npm run e2e:web-server-surface
```

探针会把本目录复制到临时目录、改成空闲端口，并在**应用已经启动之后**安装它，验证：
外部安装 → index watcher → surfaces_changed（不重启应用）→ 首次打开自动起服务 → 满幅 →
两个标签共享同一进程 → kill/重试 → 关标签不杀服务、关应用杀服务。
