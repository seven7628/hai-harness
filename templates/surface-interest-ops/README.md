# 兴趣卡运营台（interest-ops）

HAI 右栏的 Surface 插件：把你账号下的抖音兴趣卡放在一张表里看运营数据，能下钻到单卡、
能做发布/审核相关的快捷动作。

**一个右栏入口，页内三个 tab**：总览 / 对比 / 观察本。

| tab | 数据来自 | 回答什么 |
|---|---|---|
| 总览 | `interest-card-cli` 的 `list` + `data metrics` | 我哪张卡热、哪天爆、卡面质量有没有问题 |
| 对比 | 同上 + **你打的主题标签** | 哪一类主题表现更好 |
| 观察本 | **只有你写的内容** | 别人的卡在起什么风（平台不提供） |

后两个 tab 里凡是「手写」的东西，界面上都标了来源：标签是你打的，观察是你记的。
CLI 拿不到「别人卡的数据」，也没有「平台热门榜」这种接口——这一层不允许伪造。

## 为什么是「带服务的网页插件」而不是 ESM 面板

ESM 面板跑在应用页面里，只有 `host.command` 一条通道，没有 shell、没有文件写。这个看板
要做两件面板做不到的事：

1. 跑 `interest-card-cli`（子进程）拿 `list` / `data metrics` / `review status`；
2. 每天把运营数据落一份快照 —— CLI 只保留 181 天，不落盘就没法做「这版上线后比上一版好多少」。

所以用 `web` + `web.start`（和 `desktop/vendor/builtin-surfaces/context-insights`、`lens` 同一形态）：宿主在第一次
打开标签时 `spawn node server.mjs`，服务只监听 `127.0.0.1:5403`。manifest 不声明任何宿主
命令，`commands` / `data` 都是空数组 —— 最小能力面。

## 数据口径（别把估算说成事实）

- **唯一来源是 CLI 的 `--json`**。服务端不补零、不估算、不推算增长率。
- `data metrics` 的指标按 `group` 分三组（interaction / experience / landing），
  `value` 缺失即「暂无数据」，不是 0。
- **环比 `contrast` 只表示涨跌，不表示好坏**：`2秒跳过率`、`不感兴趣率` 上涨是变差，
  这条判断在 `METRIC_META[].riseIsGood` 里定一次，前端只查表。
- `|contrast| > 10`（1000%）视为「上一时段几乎没有数据，无法比较」，不报那个百分比。
- 落地页承接 = 落地页用户数 / 曝光用户数，只有两个数都有时才算。
- 快照写在 `~/.go-code/interest-card-ops/snapshots.json`（按北京日期分桶）。当天反复刷新
  覆盖当天那条，历史日期不再改。

## 接口

| 方法 | 路径 | 说明 |
|---|---|---|
| GET | `/health` | 探活；顺带回报解析到的 CLI 路径 |
| GET | `/api/overview?range=1d\|7d\|30d\|180d` | 列表 + 每张卡的关键指标 + 提醒 |
| GET | `/api/card/:id?range=…` | 单卡：三组指标 + 趋势 + 审核状态 + 发布信息 |
| POST | `/api/refresh` | 清缓存 + 落一次今日快照 |
| POST | `/api/action` | 动作白名单，见下 |
| GET/POST | `/api/labels` | 每张卡的主题标签（本地标注） |
| GET/POST | `/api/observations` | 观察本列表 / 新增一条 |
| POST | `/api/observations/delete` | 删除一条观察（连同它的截图） |
| GET | `/api/compare?range=…` | 按标签聚合的横向对比 |
| GET | `/shots/<file>` | 观察本里的截图（只读回放） |

加 `?demo=1` 走内存里的示例数据（响应带 `demo:true`，页面画横幅）——用于没有卡时验收界面。

## 动作与安全

| action | 做什么 | 风险 |
|---|---|---|
| `open` | 用系统打开器打开创作者中心项目页 | 只读 |
| `pull` | `interest-card-cli pull <id> <dir>` 把工程拉到本地 | 只读远端，写本地目录 |
| `publish-check` | `publish check`，不提交 | 只读 |
| `publish-submit` | `publish submit --type card --code-version …` | **对外**：进入平台审核 |
| `review-withdraw` | `review withdraw` | **对外**：撤回在审版本 |
| `share` | `publish share` 拿线上分享二维码 | 只读 |

- 前四个之后的两条不可逆动作，前端弹确认框，服务端还要求 `confirm: true`，缺了回
  `CONFIRM_REQUIRED`。
- 动作名走白名单（`ACTIONS`），不做通配转发。
- 登录态用「读 `~/.douyin-ai-cli/config-creator.json` 的过期时间」判断，**不调
  `login --json`** 探活 —— 那条命令一跑就签发新的授权链接，有副作用。

## CLI 定位

宿主用 `spawn(..., { shell: false })` 拉起服务，环境是最小环境 + `start.env`，GUI 启动时
`PATH` 里通常没有 `/opt/homebrew/bin`。所以 `resolveCli()` 按绝对路径逐个探测
（`~/.interest-card-cli/bin`、`~/.local/bin`、`~/.npm-global/bin`、`/opt/homebrew/bin`、
`/usr/local/bin`），都不行才退回 `PATH`。可用环境变量 `INTEREST_CARD_CLI` 指定。

## 装 / 验

```bash
node ../../../.agents/skills/create-mode/scripts/validate-plugin.mjs .
HAI_REPO=../../.. bash ../../../.agents/skills/create-mode/scripts/install-smoke.sh .
node --test server.test.mjs
```

真机：`surface_install({ target: "<此目录>" })` 返回 `status: "applied"` 后，右栏 `＋` → 面板插件
→ 「总览」。`dev: true` 安装是软链，改文件约 250ms 自动重载；但 **`server.mjs` 是进程级代码，
改了要重开标签**（宿主按内容修订号判断服务是否过期）。

## 本地标注层（为什么必须存在）

- **主题标签**：CLI 只知道项目名，不知道「这是测试类还是运势类」。标签由用户在「对比」页打，
  存 `~/.go-code/interest-card-ops/labels.json`。聚合时**按曝光用户数加权**，不是算术平均
  ——一张 100 曝光的卡和一张 10 万曝光的卡取平均，结论会被前者带偏。
- **观察本**：别人的卡、平台正在推荐什么，任何接口都不给。所以只能人看人记：
  标题 + 备注 + 标签 + 可选截图（png/jpeg/webp，≤6MB），存
  `~/.go-code/interest-card-ops/observations.json` 与 `shots/`。每条都带 `source: "manual"`。
- 两者都不参与 `/api/overview` / `/api/action`，不会混进运营数字。

## 已知边界

- 只有你自己账号下、且已上线并产生曝光的卡才有数（T+1，今天还在累积）。
- 没有「全站什么内容火」这类数据 —— 平台没有这个接口，插件也不会编。
- 平台级「热门」在本插件里等于三件事：跨卡排行、单卡逐日峰值、同卡版本前后的环比。
- 卡片数量多时 `/api/overview` 会对每张卡各调一次 CLI；已有 60s 缓存，但 20 张以上会变慢。
- **看得到别人的卡吗**：看不到。CLI 的 28 条命令全是「你自己的项目」语义，它只调
  `listApps`（`isCurrentUserApp` 只会收窄到「我的」）、`QueryStatData`（必填 agentId）、
  `dy_card/data`（当前会话）三个业务接口，没有 rank / hot / recommend 一类入口。
  观察本就是给这件事留的手工位。
