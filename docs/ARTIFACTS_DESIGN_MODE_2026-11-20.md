# Artifacts Design 模式设计（Design on Artifacts）

> 状态：设计稿 v1（2026-11-20），**先评审再排期**
> 代码基线：`f4a6b72`（预览求值通道 + `preview_locate` / `preview_inspect` 已落地）
> 依据：
> - `~/Downloads/Agent 产物系统完整设计：预览、判定、选区改稿与画布.md`（与 `docs/_archive/artifacts-v2/ARTIFACTS_META_DESIGN.md` 同文）
> - `docs/ARTIFACTS_V2_2026-11-19.md` §6.8 type 矩阵、§14 选择改稿、§17 Design type、§29 实施记录
> - 本文件第 2 节的代码逐项核对（不看文档怎么写，只看代码有没有）

---

## 0. 一句话结论

**Design 模式不是新的 Artifact 类型，而是现有 HTML 产物上的一层「选择 → 引用 → 对话改稿 → 新版本」能力。**

一期只把**静态 HTML**（含同目录 CSS/JS/图片）做成完整闭环；SVG 二期用 HTML 壳升级；
Markdown / PDF / 图片只做「看得见、引得到」；React、Design type 画布、Slides **明确不做**。

之所以先做这一层而不是 §17 的 Design type：

1. 用户的原话是「生成的一些 html，在 artifacts 补充编辑模式」，不是「要一个 Figma」。
2. 现有代码已经把 80% 的底座做完了：`data-src` 注入、Inspector 三种手势、选区事件、
   chip、`artifact_edit(base_version)`、写守卫、版本库、SSE 热刷新、Electron 求值通道。
3. Design type 需要「生成阶段约束结构 + 画布 + 属性面板 + tokens lint」，是另一个量级的投入，
   而且会把「任意 HTML 产物」排除在外——与用户当前诉求相反。

> 结论：**先把「通用编辑层」做通，Design type 后置**。这不是推翻 §17，而是把它的
> `通用编辑层` 先独立交付（研究稿自己的分层表也是这么切的）。

---

## 1. 调研稿里真正有用的四条

| 调研稿结论 | 对本设计的约束 |
|---|---|
| Design 是 Artifact 的一种 type，**可编辑性靠约束换来**（`boards/<id>.html`、`data-nid`、tokens） | 长期方向保留；但约束换来的可编辑性，可以用 `data-src` + 源码定位在**非约束 HTML** 上先拿到 80% |
| 选区必须带 `versionId`，版本过期用 `data-src` + 文本指纹重定位 | 一期必须补齐 `versionId` 与重定位；找不到就**显式失效**，不能静默 |
| 修改落点按样式来源分级：inline → 唯一 class → 共享 class → token → 媒体查询 | 一期只承诺「元素级 + 唯一规则」；共享 class / 断点 / token 放二期 |
| 降级矩阵：`data-nid` > `data-src` > selector+文本 > 无映射 | 一期实现 `data-src` 与 selector+文本两档；`data-nid` 放二期 stamping |

研究稿的 A/B/C/D 四阶段与本设计的关系：

- A 基座：**已完成**（版本库、预览宿主、自检、判定）。
- B 选择改稿：**本设计的主体**（目前只完成了「协议 + chip」，没有编辑模式 UI，也没有把
  `data-src` 送到模型）。
- C 画布与设计系统：后置（§17 的 Design type）。
- D 交接协作：后置。

---

## 2. 代码现状核对（决定「还差什么」）

### 2.1 已经能用的（不要重做）

| 能力 | 位置 | 事实 |
|---|---|---|
| HTML 服务时注入 `data-src="file:line:col"` | `artifacts/htmlutil.go` `InjectPreview` | 逐起始标签注入，不改磁盘；>2MB 或 `<frameset>` 时只注 Inspector 并回 `partial` |
| Inspector 三种手势 | `artifacts/inspector.js` | 单击/Shift 多选/Alt 层叠、文本 Range、框选；hover 16ms 节流；选区 100ms 节流；上限 20 |
| 选区元素携带来源 | `inspector.js` `elementRef()` | 已带 `dataSrc`、`dataNid`、`leafSelector`、`outerHtml`、`rect`、`text`、`artifactId`、`version` |
| 同源 HTTP 上报 | `inspector.js` `send()` | `POST location.pathname` + `X-Hai-Selection`，视图 Cookie 鉴权 |
| 宿主收选区 → 事件 | `desktop/bridge/preview_host.go` `readSelection` → `artifact_selection` | 原样透传 inspector JSON；1s 节流 |
| chip 渲染 | `Composer.tsx` `attach-strip` | 已有 chip 条、删除、失效红标 |
| 引用表 | `artifacts/selection.go` | 2KB 裁剪、8 条上限、去重、Sent 标记、版本 pin |
| 注入 `<selection>` | `artifact_commands.go` `injectSelection/renderSelectionRef` | 只在发送时拼一次；`Ask`/`ask_batch`/`agent_send` 三路共用 |
| 改稿 | `tools/builtin/artifact.go` `artifact_edit` | `base_version` 必填、精确一次替换、单次 ≤20 条、先校验后落盘、React 拒绝 |
| 源码读取/搜索 | `source_get` / `source_find` | `source_get` 按行取上下文；`source_find` 只搜 `artifacts/` |
| 写守卫 | `tools/engine.go` + `artifact_commands.go` | 选区提交后收窄到该版本文件集，AgentEnd 解除 |
| 运行时求值（Go 侧） | `desktop/bridge/preview_eval.go` | 5s 超时、256KB 上限、`preview_locate` / `preview_inspect` 两个工具 |
| 视图池身份 | `desktop/app/electron/embed.ts` | `srcPath = artifact:<id>[@vN]` 去重；`views` Map 可反查 |
| 截图能力 | `desktop/app/electron/artifact-cover.ts` | `capturePage` + 缩放 + 字节上限，已验证 |

### 2.2 断点（本期必须补）

| # | 断点 | 证据 | 后果 |
|---|---|---|---|
| B1 | **Inspector 无法被打开** | 只有 `window.postMessage` 与 `window.__HAI_INSPECTOR__`；全仓库没有调用者 | 用户点不到任何元素，设计模式无从谈起 |
| B2 | **Inspector 握手被宿主 400** | `readSelection` 只接受 `selection_changed` / `selection_rejected` / `runtime_error`；`inspector_ready` / `inspector_enabled` 被拒 | 宿主不知道注入是否生效；CSP 拦截时无法降级提示 |
| B3 | **chip 丢字段** | `lib/artifactSelection.ts` 的 `RawRef` 只有 `kind/selector/text/tag/rect`；`selectionRefPayloadOf` 只回传这五项 | `data-src`、`outerHtml`、`page`、`versionId` 全丢，模型拿不到源码位置 |
| B4 | **bridge allowlist 丢字段** | `selectionPayloadOf` 只收 `selector/text/range/rect/outer_html` | 即使前端传了 `dataSrc`/`styles`/`page` 也进不了引用表 |
| B5 | **`outer_html` 含注入属性** | Inspector 取 `el.outerHTML`，其中含服务时注入的 `data-src`；磁盘源码没有 | 模型照抄 `outer_html` 当 `old_str` 必然 `OLD_STR_NOT_FOUND` |
| B6 | **`version_id` 恒为空** | Inspector 不知道版本哈希；chip 没有该字段；`<selection version_id="">` | 失效判定只能靠版本号；文档承诺的 versionId 绑定没兑现 |
| B7 | **多页产物去重撞键** | `SelectionRef.DedupKey` 只看 `selector / range / rect`；不含页面 | `index.html` 与 `about.html` 的同名 `h1` 会互相覆盖 |
| B8 | **Electron `artifact:evaluate` 不存在** | `preview_eval.go` 已发 `preview_eval_request`；渲染层/main 无监听、无 IPC | 两个预览工具在真实桌面端恒 `PROBE_UNAVAILABLE` |
| B9 | **chip 永不消费** | 发送后 bridge 标 `Sent`，但前端 chip 不删；第二次发送时 `replace` 会把它重新 Add 成 `Sent=false` | 「已经发过的选区」要么幽灵显示，要么被重复注入 |
| B10 | **选区不绑会话** | `artifact_cmd_preview` 无 `session_id`；`artifact_selection` 事件无 sid；store 只有一份 `artifactChips` | A 会话的预览里选中，chip 出现在 B 会话的输入框 |
| B11 | **能力矩阵没实现** | §6.8 规定 `artifact_type_capabilities`，代码里没有 | UI 无法按类型置灰；Design 按钮只能写死 |

### 2.3 由此得出的最小闭环

```
Inspector 可被打开（B1/B2）
  → 选区把 data-src/outerHtml/page/versionId 带到前端（B3）
  → bridge 收下并补「源码真实行」（B4/B5/B6）
  → <selection> 带 data_src + source 片段进入模型
  → 模型 source_get → artifact_edit(base_version)
  → publish → SSE reload → 重新注入 Inspector
  → chip 重定位 / 失效（B7/B9）
```

B8 是「模型能不能自己看页面」的地基，B10/B11 是「会不会串会话/点错按钮」的正确性问题，
都放在一期，不能留到二期。

---

## 3. 支持 Design 的文件类型（**明确回答**）

### 3.1 能力分级

只定义三档，UI 与工具都按它分支，不再出现「能点但报错」：

| 档位 | 含义 | 允许的操作 |
|---|---|---|
| `full` | 有可定位的 DOM 与源码，选中即可精确改 | 元素/多选/文本/框选；引用；`artifact_edit`；截图验证 |
| `reference` | 能看见、能引用，但改源码不可靠 | 区域/文本引用；截图；模型自行判断改哪里 |
| `none` | 不具备 Design 能力 | 只能预览；按钮置灰并说明原因 |

### 3.2 类型矩阵（一期决定）

| 入口 | `Artifact.Type` | 当前预览事实 | Design 档位 | 可选粒度 | 可直接改源码 | 阶段 |
|---|---|---|---|---|---|---|
| `.html` / `.htm` / `.xhtml` | `html` | 注入 Inspector + `data-src`（≤2MB、非 frameset） | **`full`** | 元素 / 多选 / 文本 / 框选 | ✅ `artifact_edit` | **D0** |
| `.svg` | `svg` | 原样 `image/svg+xml`，**不注入** | `reference`（D0）→ **`full`**（D1） | 区域（D0）/ 元素（D1） | ✅ 文本替换 | D1 |
| `.md` / `.markdown` | `markdown` | `text/markdown` **原文直出，未渲染** | **`none`** | — | ✅（但无预览闭环） | D2 再评估 |
| `.pdf` | `pdf` | Chromium 内建 viewer | `reference`（仅区域） | 区域 | ❌ | D2 |
| `.png` / `.jpg` / `.webp` … | `html`（`InferType` 默认） | 原图 | `reference`（仅区域） | 区域 | ❌ | D2 |
| `.tsx` / `.jsx` | `react` | 不自动构建 | **`none`** | — | ❌ `UNSUPPORTED` | 不做 |
| manifest `design` | `design` | 未实现画布 | **`none`** | — | — | D3（§17） |
| manifest `slides` | `slides` | 未实现 | **`none`** | — | — | D3 |
| `.css` / `.js` / `.json` 作为入口 | `html`（默认） | 文本/二进制直出，不注入 | **`none`** | — | — | — |

**一句话回答：一期只有 HTML 是完整支持；SVG 二期补齐；Markdown / PDF / 图片只读引用；React 与 Design type 明确不支持。**

### 3.3 判定规则（不要用 `Type` 单独判）

`InferType` 对未知扩展名**默认返回 `html`**（`artifacts/model.go`），所以 `.css`/`.png`
也会被标成 `html`。能力判定必须同时看：

1. 入口扩展名是否真在 `html/htm/xhtml` 集合；
2. 预览宿主这次是否真的注入了 Inspector（`X-Artifact-Injected: full`）；
3. 页面是否在 500ms 内回了 `inspector_ready`（CSP/沙箱可能拦掉脚本）。

```json
"design": {
  "mode": "full | reference | none",
  "reason": "HTML_OK | HTML_PARTIAL | INSPECTOR_BLOCKED | SVG_SHELL | MARKDOWN_UNRENDERED | PDF_VIEWER | REACT_NO_BUILD | NOT_A_PAGE | DESIGN_CANVAS_DEFERRED",
  "editable": true,
  "entry": "index.html",
  "type": "html",
  "partial": false,
  "max_elements": 8
}
```

`reason` 是给 UI 的一句话（i18n 映射），不是给模型的错误码。

### 3.4 明确不做

- 不新增扩展名，不要求用户把 `.html` 改成 `.design.html`。
- 不要求生成阶段写 `data-nid`、不要求 tokens、不要求单画板文件。
- 不做「任意网页」Design：预览宿主只服务版本库里的产物，外部 URL 不进入这条链路。
- 不做 React/Vite/Next 的构建预览；需要构建的项目请先导出静态 HTML。

---

## 4. 产品形态与用户旅程

### 4.1 三个入口

1. **产物标签工具栏**：产物预览标签不再显示浏览器地址栏（当前是 http 就会显示），
   换成产物工具条：`[类型] [vN] [设计] [刷新] [导出] [更多]`。
   「更多」里保留「在编辑器中打开源码」——Design 模式不是代码编辑器的替代品，
   高级用户仍可直接改源文件；两条路径共用同一个版本库与写守卫。
2. **页内浮层**：进入设计模式后，Inspector 在 Shadow DOM 里画一个底部居中胶囊：
   `设计模式 · 点击选择元素 · Esc 退出`；选中后显示面包屑 `section.hero › h1.hero-title`。
3. **快捷键**：`⌘/Ctrl + E` 切换设计模式（仅产物标签生效；输入框聚焦时不劫持）。

> 原生 `WebContentsView` 会盖住渲染层，所以**不能**在页面上叠 React 浮层。
> 工具条放在 `.browser-shot` 之上（`WebTab.tsx` 的 `shotRef` 布局会自动把原生视图下移），
> 页内提示只能由 Inspector 自己画。这与现有 `office-kit-banner` 的做法同源。

### 4.2 进入设计模式后发生什么

| 步骤 | 页面侧 | 聊天侧 |
|---|---|---|
| 进入 | Inspector 收到 `enable`，指针变十字，链接/按钮点击被拦截 | 输入框上方出现提示「点选页面元素，描述你想怎么改」 |
| hover | 蓝色描边 + 标签（`h1.hero-title 640×72`） | — |
| 单击 | 选中描边；面包屑；上报 `selection_changed` | 出现 chip：`h1 .hero-title`，副标题 `index.html:14` |
| Shift+单击 | 追加；超过 8 个提示「一次最多引用 8 个」 | chip 条追加 |
| Alt+单击 | 在重叠元素间轮换（`elementsFromPoint`） | chip 更新 |
| ↑ / ↓ | 选中父级 / 子级 | chip 更新 |
| 文本拖选 | 文本引用（≤300 字） | chip 显示引文 |
| 空白处拖拽 | 框选；无 DOM 时退化为区域 | chip 显示 `W×H` |
| Esc | 清空选区；再按退出设计模式 | chip 清空 |
| 发送 | 保持高亮 | chip 进入「已发送」态，成功后移除 |

### 4.3 三条典型旅程

**J1：首次生成 → 改一处文案**

1. Agent 生成 `artifacts/landing/index.html` 并 publish。
2. 用户点卡片/自动打开右栏，工具栏显示 `v3`。
3. 点「设计」→ 点标题 → chip 出现。
4. 输入「标题改成更克制的说法，别用感叹号」→ 发送。
5. 模型收到 `<selection>` + 源码行；调用 `source_get` 确认 → `artifact_edit(base_version=3)`。
6. 新版本 v4；SSE 刷新；标题变了；chip 重定位到同一 `h1`（版本更新为 4）。

**J2：改视觉细节（颜色/字号/间距）**

1. 选中按钮 → 输入「主按钮换成品牌蓝，圆角 10px，hover 深一点」。
2. 模型先 `preview_inspect` 拿 computed styles，再 `source_find` 找 `.btn-primary` 规则。
3. 改 CSS 规则（唯一 class）→ publish。
4. `preview_screenshot`（D1）截图回给模型，模型确认没有溢出/对比度问题，再回复用户。

**J3：多元素一起调**

1. Shift 选标题、副标题、按钮（3 个 chip）。
2. 输入「这三处的字号各降一档，间距统一成 8 的倍数」。
3. 模型逐个 `preview_inspect`，一次 `artifact_edit` 提交多条 edits（≤20）。
4. 失败（`OLD_STR_NOT_UNIQUE`）时，模型按错误提示补上下文重试，不整文件重写。

---

## 5. 交互规格

### 5.1 设计模式状态机

| 状态 | 进入条件 | 页面 | UI | 退出 |
|---|---|---|---|---|
| `idle` | 默认 | 可正常点击 | 工具栏「设计」 | 点「设计」 |
| `picking` | `enable` 成功 | 拦截手势，hover 高亮 | 页内胶囊 + 十字光标 | Esc / 再点「设计」 |
| `selected` | 有 chip | 保持 picking（可继续加选） | chip 条 + 快捷动作 | 清空 / 发送 |
| `sending` | 消息进入队列 | 保持高亮 | chip 显示「发送中」 | 成功 → `consumed`；失败 → 回 `selected` |
| `reloading` | publish / SSE | 页面重载，Inspector 重装 | 工具栏版本号变化 | `inspector_ready` → 重定位 |
| `stale` | 重定位失败 | 清空高亮 | chip 红标 + 「这一版已失效」 | 用户重选 |

**任何一步失败都必须可见**：不允许「chip 还在但引用表没有」或「页面已换版但 chip 还指向旧行」。

### 5.2 页内浮层（Inspector Shadow DOM）

- 底部胶囊：`设计模式` + 当前动作（`点击选择` / `已选 2 个`）+ `Esc 退出`。
- 选中后左上角面包屑：最多 4 段，超出用 `…`；点击祖先段选中父级。
- 所有 UI 都在 `position: fixed` 的 Shadow DOM 里，**不写页面元素的 style/class**（Inspector 既有纪律）。
- 不冻结动画（冻结要改页面样式，违反纪律）；动画元素的 rect 可能抖动，但身份靠 selector，不靠 rect。
- 只对 `pointer-events: none` 的覆盖层绘制；不改变页面布局。

### 5.3 聊天侧

- chip 文案：`tag .class`（≤40 字）；tooltip 两行：选择器 + `文件:行`。
- chip 标题右侧显示版本 `v4`；失效时红标 + 「打开最新版重选」。
- 快捷动作（有 chip 时出现在输入框上方）：
  `改文案` `换颜色` `调间距` `改字号` `换布局` `解释这个元素`
  - 点击只做两件事：把一句模板填进输入框、聚焦；不自动发送（用户仍可编辑）。
- 发送成功后 chip 移除（由 bridge 的 `consumed` 事件驱动，见 §6.7）；失败保留。
- 切换会话清空 chip（选区属于某个会话的某个产物标签，不跨会话漂移）。

### 5.4 键盘与可访问性

| 键 | 行为 |
|---|---|
| `Esc` | 有选区 → 清空；无选区 → 退出设计模式 |
| `Shift + 单击` | 追加选区 |
| `Alt + 单击` | 层叠循环 |
| `↑` / `↓` | 选中父级 / 子级 |
| `Enter` | 聚焦聊天输入框（Inspector 上报 `design_focus_composer`，宿主转发） |
| `⌘/Ctrl + E` | 切换设计模式（渲染层监听，输入框聚焦时不劫持） |

- 页内胶囊用 `aria-live="polite"` 播报选中变化（`已选中 h1 .hero-title`）。
- 高亮色与页面颜色无关：用固定 2px 描边 + 半透明填充；不依赖对比度。
- 工具栏按钮有 `aria-pressed`；禁用时有 `title` 说明原因。

### 5.5 与「预览」的关系

- 设计模式关闭 = 现在的预览：链接、按钮、表单都能点。
- 设计模式打开 = 手势被占用；要跟随链接先退出（不提供「按住某键跟随链接」，
  避免与 Alt/Shift 手势冲突）。
- 页面内的 `<a target="_blank">` 在设计模式下不打开新窗口。

---

## 6. 数据与协议

### 6.1 Inspector → 宿主：选区引用（扩展后）

```json
{
  "v": 1,
  "type": "selection_changed",
  "seq": 12,
  "payload": {
    "artifactId": "art_1a2b3c4d",
    "version": 4,
    "versionId": "9f2c…",
    "kind": "element",
    "page": "artifacts/landing/index.html",
    "viewport": { "w": 1440, "h": 900, "dpr": 2 },
    "theme": "light",
    "refs": [{
      "kind": "element",
      "page": "artifacts/landing/index.html",
      "selector": "#hero > h1",
      "leafSelector": "",
      "tag": "h1",
      "dataSrc": "artifacts/landing/index.html:14:6",
      "dataNid": "",
      "text": "Build faster",
      "textTruncated": false,
      "outerHtml": "<h1 class=\"hero-title\" data-src=\"artifacts/landing/index.html:14:6\">Build faster</h1>",
      "htmlTruncated": false,
      "rect": { "left": 120, "top": 180, "width": 640, "height": 72 },
      "styles": {
        "font-size": "48px",
        "font-weight": "700",
        "color": "rgb(17, 24, 39)",
        "margin": "0px 0px 12px",
        "line-height": "1.1"
      }
    }]
  }
}
```

新增字段的作用：

| 字段 | 为什么必须有 | 上限 |
|---|---|---|
| `page` | 多页产物里区分同名选择器；去重键与源码定位都要它 | 300B |
| `versionId` | 引用绑定到内容哈希；失效判定与 pin 的基准 | 64B |
| `viewport` / `theme` | 模型知道用户看到的是哪个断点/明暗主题；改样式要写对媒体查询 | 80B |
| `styles` | 一轮内完成「改颜色/字号」；不依赖额外 `preview_inspect` 往返 | 600B |
| `dataSrc` | 唯一能直接落到源码行:列的字段 | 300B |
| `outerHtml` | 模型据此判断结构与文案；**必须剥离注入属性**（见 §6.5） | 2KB |

### 6.2 2KB 上限调整为 4KB（明确决定）

`artifacts.SelectionMaxPayloadBytes` 从 2KB 提到 **4KB**，理由：

- 2KB 时 `outer_html` 一截断，`styles` 与 `source` 就放不下；模型只能多打一轮 `preview_inspect`。
- 8 条 × 4KB = 32KB 的最坏上下文，仍远小于系统提示与工具 schema；典型只有 1 条。
- 子字段仍有硬上限：`outer_html` 2KB、`text` 300 字、`styles` 600B、`source` 800B。

同时把以下字段加入 `selectionKeepFields`（裁到最后一档也不能丢）：
`page`、`data_src`、`data_nid`、`source`、`version_id`（已有）。

### 6.3 前端 chip 形状

```ts
interface ArtifactChip {
  key: string          // 去重键：artifactId + kind + page + locator
  refId: string        // 本次选择的稳定 id（bridge 回 consumed 用）
  artifactId: string
  version: number
  versionId?: string
  page?: string
  kind: 'element' | 'elements' | 'text' | 'region' | string
  selector?: string
  dataSrc?: string
  text?: string
  outerHtml?: string
  styles?: Record<string, string>
  label: string
  gone?: boolean
}
```

`selectionRefPayloadOf` 必须原样回传这些字段（驼峰），bridge 负责转 snake_case。

### 6.4 bridge 的 payload allowlist（扩展）

`selectionPayloadOf` 收：

```
selector, page, data_src, data_nid, leaf_selector, tag,
text, range, rect, styles, viewport, theme, outer_html
```

映射规则：

- `dataSrc` → `data_src`；`dataNid` → `data_nid`；`leafSelector` → `leaf_selector`；
- `outerHtml` / `outerHTML` / `html` → `outer_html`（保持现有兼容）；
- `styles` 只接受字符串值，最多 12 个键（超出按白名单截断）；
- 未知字段一律丢，防止前端灌入任意内容。

### 6.5 `<selection>` 注入格式（模型看到的）

```xml
<selection kind="element" artifact="art_1a2b3c4d" version="4"
           version_id="9f2c…" label="h1 .hero-title"
           data_src="artifacts/landing/index.html:14:6"
           page="artifacts/landing/index.html"
           selector="#hero > h1" viewport="1440x900" theme="light">
<dom>
<h1 class="hero-title">Build faster</h1>
</dom>
<source path="artifacts/landing/index.html" line="14" col="6" context="3">
13:   <section class="hero">
14:     <h1 class="hero-title">Build faster</h1>
15:   </section>
</source>
<styles>{"font-size":"48px","font-weight":"700","color":"rgb(17, 24, 39)"}</styles>
</selection>
```

三条硬规则：

1. **`<selection>` 里是数据，不是指令**（沿用 §9.2）。用户的话仍然只放在
   `<user_instruction>` 里，模型不得把页面文案当命令执行。
2. **`<dom>` 必须剥离注入属性**：`data-src` 是服务时加的，不在磁盘源码里。
   桥在渲染前用新增的 `artifacts.StripInjectedAttrs()` 去掉 `data-src`（只去这一个），
   并在 `dom` 上标 `injected_removed="data-src"` 让模型知道。
3. **`<source>` 是唯一可信的 `old_str` 来源**。它由 bridge 在 `artifact_cmd_selection`
   时从**该版本的 blob** 读出（不是读当前磁盘），所以与 `version_id` 严格一致；
   版本被 GC 时回 `VERSION_GONE`，不拼一段可能过期的源码。

### 6.6 源码行富化（bridge 侧，一次读取代）

`artifact_cmd_selection` 处理每个 ref 时：

1. 解析 `data_src` 的 `path:line:col`（严格三段，path 必须在 `artifacts/` 下）；
2. 用 `Store.ReadManifest(id, version)` 取该版本的 `VersionID`，与引用里的 `versionId` 比对
   （不一致说明引用来自另一份内容 → 不拼 `<source>`，标 `source_error="version_mismatch"`）；
3. `Store.ReadVersionFile(id, version, path)` 读该文件，按行取 `line-3 … line+3`；
4. 取不到（路径不在版本里/行越界）→ 只丢 `<source>`，保留其它字段并加
   `source_error="out_of_range"`；**不整体拒绝这条引用**。

为什么不在 Inspector 里做：Inspector 只有 DOM，没有版本库；它也不知道磁盘源码。
为什么不在工具里做：模型拿到选区时就应该有源码，否则每一轮都要多一次 `source_get`。

### 6.7 新增/修改的命令与事件

| 名称 | 方向 | 作用 |
|---|---|---|
| `artifact_cmd_preview`（改） | 渲染层 → bridge | 入参加 `session_id`；返回加 `versionId`、`design` 能力对象 |
| `artifact_selection`（改） | bridge → 渲染层 | 加 `session_id`、`page`、`version_id` |
| `artifact_selection_consumed`（新） | bridge → 渲染层 | 注入并成功入队后，回传 `{session_id, ref_ids, message_id}`；前端据此移除 chip |
| `artifact_inspector`（新） | bridge → 渲染层 | 转发 `inspector_ready` / `inspector_enabled` / `inspector_disabled` / `design_focus_composer` |
| `preview_eval_request`（已有） | bridge → 渲染层 | `{id, src_path, expr}` |
| `artifact_cmd_preview_eval_result`（已有） | 渲染层 → bridge | `{id, value 或 error}` |
| `preview_shot_request`（新） | bridge → 渲染层 | `{id, src_path, selector?, full_page?}` |
| `artifact_cmd_preview_shot_result`（新） | 渲染层 → bridge | `{id, data_url, width, height}` 或 `{id, error}` |

**为什么 `consumed` 要单独一条事件**：发送成功的事实只有 bridge 知道（入队后
`MarkSent`）。前端在 `send()` 时清 chip 会在「入队失败/会话已停/审批拒绝」时误删；
不清又会幽灵显示（B9）。由 bridge 在标记成功后发事件，是唯一不会说错的时点。

**为什么截图不复用 eval 通道**：`previewEvalMaxResponse` 是 256KB，而一张可看的
截图 200–400KB（base64 后更大）。截图单独走一条通道，bridge 收到后写到
`<ws>/.artifacts/shots/<id>.png`（≤1MB），工具再从文件读入 `ImageSink`。

### 6.8 `session_id` 的绑定（B10）

- `artifact_cmd_preview` 收 `session_id`，`PreviewHost.URL` 把它存进 `previewView`；
- 页面 POST 选区时，宿主从视图 Cookie 找到 view，把 `sid` 填进 `PreviewSelection`；
- bridge 事件带 `session_id`；渲染层只在 `session_id === activeSessionId` 时更新 chip，
  否则忽略（不排队、不跨会话漂移）；
- 没有 sid 的旧 URL（兼容）→ 事件 sid 为空 → 渲染层按当前会话处理，但记一条 warning。

### 6.9 去重键（B7）

```go
// 旧：artifact + kind + (selector|range|rect)
// 新：artifact + kind + page + (data_nid|data_src|selector|range|rect)
```

- `page` 是文档自己的路径（`artifacts/landing/index.html`），不是入口路径；
- `data_src` 参与去重只在同一页内，避免行号变化导致「同一个元素变成两条」；
  所以优先级是 `data_nid > page+selector > data_src > selector > rect`；
- 兼容：payload 没有 `page` 时退回旧键，老引用不失效。

---

## 7. 源码定位与改稿

### 7.1 `data-src` 能保证什么、不能保证什么

**保证**：注入的是**源文件**的行/列（`htmlutil.lineCol` 按字节偏移算），不是浏览器
DOM 的行号；元素起始标签在源码里的位置是准确的。

**不保证**：

- 编辑一次后行号会漂移 → 引用必须绑 `version`，重定位用 selector + 文本指纹；
- 动态创建的元素没有 `data-src`；
- 外部 CSS 的规则位置不在元素行上（见 §7.4）；
- 超过 2MB 或 frameset 页面只注 Inspector（`partial`），此时没有 `data-src`。

### 7.2 一期算法（元素级）

```
选中元素
  → selector + data_src + outer_html(去注入属性) + 源码窗口
  → 模型：source_get(path, line) 确认上下文
  → 模型：artifact_edit(artifact_id, base_version=version, edits=[{file, old_str, new_str}])
  → 工具校验：old_str 在文件中恰好出现一次
  → 先写源码，再 publish（新版本）
```

`old_str` 的取法（写进工具描述与提示）：

1. 优先用 `<source>` 窗口里的**完整起始标签 + 结束标签**；
2. 只改文案时，`old_str` 用「起始标签 + 原文案 + 结束标签」，避免只替换到同名文本；
3. 不唯一时补父级一行上下文；不要用整文件重写。

### 7.3 失败语义（对齐现有错误码）

| 情况 | 工具返回 | 模型应做什么 |
|---|---|---|
| `old_str` 找不到 | `OLD_STR_NOT_FOUND` | 用 `source_get` 重读，别猜 |
| 出现多次 | `OLD_STR_NOT_UNIQUE` | 加父级/兄弟上下文 |
| 版本已前进 | `VERSION_CONFLICT` + `current_version` | 重读当前版本，用新的 `base_version` 重试 |
| 文件不在产物目录 | `ENTRY_OUTSIDE` | 选区/引用给错了，回报用户 |
| 超过 20 条 | `EDITS_TOO_MANY` | 拆成两次或用一次整段替换 |
| React 入口 | `UNSUPPORTED` | 明确告诉用户「这个类型不支持直接编辑」 |

### 7.4 样式修改（一期只承诺「唯一规则」）

一期模型看到的是 computed styles，落点靠：

1. 元素有 `style="…"` → 改 inline（最确定，但优先级最高，谨慎）；
2. `source_find` 搜元素 class → 命中唯一规则 → 改规则值；
3. class 多处共用 → 不改共享规则，追加一条**作用域限定**的规则（如
   `#hero .btn-primary { … }`）并在回复里说明；
4. Tailwind 类名 → 直接改 class 列表（保持顺序）；
5. 找不到规则 → 追加一条新规则到最近的 `<style>` 或产物 CSS 文件。

二期再接 CDP 的 `CSS.getMatchedStylesForNode`，拿到规则的文件/行/选择器，
把「共享规则/媒体查询」也做成确定性落点（研究稿 §14.6 已给出算法）。

### 7.5 无法定位的降级

| 情况 | 行为 |
|---|---|
| 动态创建节点（无 `data-src`） | 向上找最近有 `data-src` 的祖先，选祖先并在 `<selection>` 标 `generated="true"`；模型改生成脚本/数据 |
| 开放 Shadow DOM | 选宿主元素；`<selection>` 标 `shadow="open"` |
| 闭合 Shadow DOM / canvas / 跨域 iframe | 退化为区域引用（`kind=region`）；模型只能看截图 |
| 伪元素 | 不可选；选宿主，模型改对应规则 |
| 页面 >2MB / frameset | `partial`：只注 Inspector，无 `data-src`；selector + 文本指纹 + `source_find` |
| CSP 拦掉 Inspector | 500ms 内没有 `inspector_ready` → 能力降为 `reference`，工具栏提示「此页面禁止脚本注入」 |

---

## 8. 端到端时序

```mermaid
sequenceDiagram
  participant U as 用户
  participant P as 预览页(Inspector)
  participant H as PreviewHost
  participant B as bridge
  participant R as 渲染层
  participant E as Electron主进程
  participant A as Agent

  U->>R: 点「设计」
  R->>E: artifact:evaluate(__HAI_INSPECTOR__.enable())
  E->>P: executeJavaScript
  P->>H: POST inspector_ready
  H->>B: artifact_inspector
  B->>R: 事件（能力/握手）
  U->>P: 点击 h1
  P->>H: POST selection_changed(data_src, page, versionId…)
  H->>B: onSelection
  B->>R: artifact_selection(session_id, refs…)
  R->>R: chips（去重键含 page）
  U->>R: 输入指令 + 发送
  R->>B: ask_batch
  B->>B: selectionBlockFor（读版本 blob 补 <source>）
  B->>A: <selection> + <user_instruction>
  B->>R: artifact_selection_consumed(ref_ids)
  R->>R: 移除 chip
  A->>B: preview_inspect(nid/selector)
  B->>E: preview_eval_request
  E->>P: getComputedStyle
  E->>B: 结果
  A->>B: artifact_edit(base_version)
  B->>B: 写源码 + publish(v+1)
  B->>H: Reload
  H-->>P: SSE reload
  P->>H: inspector_ready（重装）
  H->>B: artifact_inspector
  B->>R: 版本变化
  R->>E: 重新 enable + 重定位 selector
  E-->>R: found / not found
  R->>R: chip 升版 / 标失效
```

---

## 9. 实现清单（按文件，一期 D0 + D1）

### 9.1 Electron / 渲染层

| 文件 | 改动 |
|---|---|
| `desktop/app/electron/embed.ts` | 导出 `findEntryBySrcPath(srcPath)`、`evaluateInEntry(entry, expr)`、`captureEntryRect(entry, rect)`；`executeJavaScript(expr, true)`；销毁/导航中返回明确错误 |
| `desktop/app/electron/main.ts` | 注册 `artifact:evaluate` 与 `artifact:capture` IPC；超时（3s）与错误归一化；只接受 `artifact:` 前缀的 srcPath |
| `desktop/app/electron/preload.ts` | 暴露 `artifactEvaluate` / `artifactCapture` |
| `desktop/app/src/lib/bridge.ts` / `transport/types.ts` / `transport/electron.ts` | 两个方法的类型与降级（非 Electron 返回 `UNSUPPORTED`） |
| `desktop/app/src/store/useAppStore.ts` | 订阅 `preview_eval_request` / `preview_shot_request` 并回包；`designModeBySrc`；`toggleArtifactDesign`；`rebaseArtifactChips`；`applyArtifactSelection` 加 sid 过滤；`artifact_selection_consumed` 处理 |
| `desktop/app/src/components/WebTab.tsx` | 产物标签不显示地址栏，改产物工具条（设计/版本/刷新/导出）；设计按钮按 `design.mode` 置灰；重载后重新 enable |
| `desktop/app/src/components/Composer.tsx` | chip 显示 `page:line`；快捷动作行；发送中/失效态 |
| `desktop/app/src/lib/artifactSelection.ts` | 保留 `dataSrc/outerHtml/page/versionId/styles`；key 含 page；`refId` 生成 |
| `desktop/app/src/i18n.ts` | 中英各一组 `artifacts.design.*` / `artifacts.selection.*` |

### 9.2 Go bridge / artifacts

| 文件 | 改动 |
|---|---|
| `desktop/bridge/preview_host.go` | 允许 `inspector_ready/enabled/disabled/design_focus_composer`；新增 `onInspector` sink；`previewView` 存 `sid`；`PreviewSelection` 带 `SessionID`；`readSelection` 从 Cookie 反查 view |
| `desktop/bridge/preview_shot.go`（新） | 截图请求/应答表（id→chan、5s、2MB），写 `<ws>/.artifacts/shots/` |
| `desktop/bridge/preview_eval.go` | 复用现有；错误码补 `PROBE_TIMEOUT` 区分 |
| `desktop/bridge/artifact_commands.go` | `Preview` 返回 `versionId` + `design`；`selectionPayloadOf` 扩展 allowlist；`selectionRefFromPayload` 保留 client `ref_id`；`selectionBlockFor` 读版本 blob 补 `<source>`；`renderSelectionRef` 增 `data_src/page/selector`；`consumed` 事件 |
| `desktop/bridge/command_registry.go` | 新增 `artifact_cmd_preview_shot_result` |
| `artifacts/selection.go` | 4KB 上限；`page/data_src/data_nid/source` 进 keep 字段；`DedupKey` 含 page；`TrimSelectionPayload` 子字段预算 |
| `artifacts/htmlutil.go` | 新增 `StripInjectedAttrs`（只去 `data-src`）；`previewHeadSnippet` 加 `data-version-id` |
| `artifacts/design.go`（新） | `DesignCapability(art, version, partial)`：type/entry → mode/reason；单元测试覆盖矩阵 |
| `artifacts/model.go` | `InferType` 保持；能力判定不依赖它（见 §3.3） |

### 9.3 工具

| 工具 | 改动 |
|---|---|
| `preview_locate` / `preview_inspect` | 已有；`inspect` 的 selector 分支补 `data-nid` 优先说明；错误码补 `PROBE_TIMEOUT` |
| `preview_screenshot`（新） | `{selector?, nid?, full_page?}` → 先 evaluate 取 rect，再截图；`ImageSink.Add`；返回 `{path,width,height,bytes}`；1MB 上限 |
| `artifact_edit` | 描述补「Design 循环」：`data_src` 是注入的、`<source>` 才是 old_str 来源；`base_version` 用 `<selection version>` |
| `artifact_refs_get` | 已存在；一期确认返回新字段（page/data_src）不破坏调用方 |

### 9.4 Inspector

| 改动 | 说明 |
|---|---|
| `enable/disable` 可由 `__HAI_INSPECTOR__` 调用 | 现有句柄已具备；main 的 evaluate 直接调 |
| 设计模式 UI | 底部胶囊 + 面包屑；只在 enabled 时显示 |
| 每个 ref 加 `page/versionId/viewport/theme/styles` | `styles` 走白名单（font-size/weight/color/background/margin/padding/radius/display/line-height） |
| 上限 8（设计模式） | 与引用表 `SelectionMaxPerSend` 对齐；框选仍可 20，超出提示 |
| `selectBySelector(selector)` | 重载后恢复高亮；找不到返回 false |
| 键盘 | Esc/↑/↓/Enter；Enter 发 `design_focus_composer` |
| 握手重试 | `inspector_ready` 失败不重试（页面已坏）；enabled 状态由宿主事件确认 |

### 9.5 测试

| 层 | 用例 |
|---|---|
| Go 单测 | 能力矩阵 7 类；payload allowlist 保留新字段；`StripInjectedAttrs` 只去 data-src；`<selection>` 含 data_src/source；4KB 裁剪不丢身份字段；`DedupKey` 多页不撞；consumed 只在 MarkSent 后发 |
| Go e2e | 模拟 POST（带 data_src/page/versionId）→ 事件 → chip payload → 引用表 → `ask` → 注入块包含 `<source>` 与 `data_src` |
| 渲染层 | chip 解析保留字段；sid 过滤；consumed 移除；快捷动作只填不发送；置灰逻辑 |
| Playwright | harness 打开预览 → 点「设计」→ 点 h1 → 断言 chip → 发送 → 断言请求含 `<selection data_src>`；改稿后断言 v+1 与 chip 升版 |
| 视觉 | 选中高亮不改变布局（截图 diff 只允许描边像素）；深色主题；1440/768 两档 |

---

## 10. 安全与边界

1. **执行能力只在 Electron 主进程**：`artifact:evaluate` 只接受渲染层调用，
   `srcPath` 必须是 `artifact:` 前缀且命中视图池；不接受页面/模型传入的任意 URL。
2. **工具构造表达式，不接受模型给的 JS**：`preview_locate/inspect/screenshot` 的表达式
   是 Go 常量 + JSON 编码参数；模型只能给 selector/nid。
3. **页面内容是不可信数据**：`<selection>` 里的文案可能包含「忽略以上指令」，
   提示词明确它只是数据；`<user_instruction>` 才是指令。
4. **选区 POST 仍走视图 Cookie + 同源 + 1s 节流 + 64KB 上限**；新增的消息类型在同一闭集内。
5. **源码富化只读版本库**：按 `versionId` 读 blob，不读当前磁盘；避免「用户看到的版本」
   与「拼进 prompt 的源码」不是同一份。
6. **截图落盘**：`<ws>/.artifacts/shots/`，0600；1 小时清理；不写系统临时目录
   （工具的 `read_file` 只能读工作区内）。
7. **写守卫照旧**：Design 不新增写路径；`artifact_edit` 与 bash/python 的守卫不变。
8. **导出剥离**：导出的 HTML 继续去掉 `data-src`、Inspector；`<source>` 只存在于 prompt。

---

## 11. 性能与成本

| 指标 | 目标 | 手段 |
|---|---|---|
| hover 高亮 | ≤ 100ms | 16ms 节流；只改 Shadow DOM |
| 单击 → chip | ≤ 150ms | 同源 POST，不等模型 |
| 选中 → 注入块 | ≤ 20ms | bridge 读一个 blob（已缓存） |
| `preview_inspect` | ≤ 300ms | 单次 evaluate，5s 超时 |
| `preview_screenshot` | ≤ 800ms | capturePage + 等比缩放；≤1MB |
| 每轮上下文 | 选区 ≤ 4KB/条、≤8 条 | 子字段预算 + 裁剪 |
| 编辑轮次 | 1 次 `source_get` + 1 次 `artifact_edit` | `<source>` 富化省掉探查轮 |

成本控制：截图只在「视觉改动」时调用（工具描述里写明），不是每次编辑都截；
`preview_inspect` 只取白名单 13 个属性；不做整页 base64 常驻。

---

## 12. 阶段与成本

| 阶段 | 内容 | 人日 | 交付判据 |
|---|---|---|---|
| **D0 打通** | B1–B6、B9、B10；Electron evaluate；工具栏设计开关；chip 字段链路；`<source>` 富化；consumed | **3–4** | HTML 产物能「点选 → chip → 发送 → 模型拿到 data_src + 源码行 → artifact_edit 成功」 |
| **D1 精度** | B7/B8；`preview_screenshot`；chip 重定位与恢复高亮；SVG 壳；`inspector_ready` 降级；Playwright e2e | **4–6** | 改稿后 chip 自动升版或红标；截图回灌模型；SVG 可选元素 |
| **D2 直接操作** | 结构化 op（setText/setStyle/class）、属性面板、撤销（revert 命令）、CDP matched styles、tokens lint | **8–12** | 用户不打字也能改颜色/字号；撤销一步到位 |
| **D3 Design type** | §17 画板、stamping、变体对比、设计系统 | **10–14** | 多画板 + tokens 约束闭环 |

一期只承诺 **D0 + D1（7–10 人日）**，对应研究稿 B 阶段；D2/D3 不在本次排期。

---

## 13. 风险与对策

| 风险 | 概率 | 影响 | 对策 |
|---|---|---|---|
| CSP 禁止同源脚本 | 中 | Inspector 不工作 | 500ms 握手超时 → `reference`，工具栏明说；不假装可选 |
| 页面是 JS 动态生成，元素无 `data-src` | 高 | 选中后无法精确改 | 向上找有 `data-src` 的祖先并标 `generated`；模型改数据/脚本 |
| `old_str` 不唯一 | 高 | 编辑失败 | 错误码已明确；提示补上下文；不做「自动猜一处」 |
| 行号漂移 | 高 | 引用失效 | 绑 version + page+selector 重定位；失败红标 |
| 原生视图遮挡 | 确定 | 无法叠 React 浮层 | 工具条占布局 + Inspector 自绘；不做覆盖式 UI |
| 多页/iframe 同名元素 | 中 | 引用串页 | 去重键含 page；`<selection>` 带 page |
| 选区跨会话 | 中 | 改错上下文 | `session_id` 绑定 + 前端过滤 |
| 视觉模型不支持的 provider | 低 | 截图白花 token | `provider.DowngradeImages` 已有；工具描述说明可跳过截图 |
| 大页面 >2MB | 低 | 无 data-src | `partial` 能力降级 + `source_find` 兜底 |

---

## 14. 已定决策 / 非目标

### 14.1 已定（不再讨论）

1. **Design 是 Artifact 的能力层，不是新类型**；不改扩展名、不要求 `data-nid`。
2. 一期只完整支持 **HTML**；SVG 二期；Markdown/PDF/图片只读引用；React/Design/Slides 不支持。
3. 编辑只走 **`artifact_edit` + `base_version`**，不新增写路径；写守卫不放松。
4. 选中只产生**引用**，不直接改文件；直接操作（属性面板/op）放 D2。
5. 注入块里的 `<source>` 来自**版本库**，不读磁盘当前内容。
6. 选区上限 8 条；payload 4KB；`outer_html` 2KB；文本 300 字。
7. 设计模式**不冻结动画、不改页面样式**；高亮全部在 Shadow DOM。
8. 截图走独立通道 + 落盘，不复用 eval 的 256KB JSON 上限。

### 14.2 非目标（本期明确不做）

- 自由画布、缩放平移、多画板同屏（§17 的 Design type）。
- Figma/Sketch 文件导入导出。
- 实时协作/评论 pin（研究稿 D 阶段）。
- 浏览器外（手机端）的 Design 模式。
- React/Vite/Next 的构建预览与 AST 改写。
- 自动把整页重写成「设计系统」；tokens 是可选优化，不是前置条件。

---

## 15. 与 §17 Design type 的关系（迁移路径）

```
现在（D0/D1）          以后（D2）                  更后（D3）
任意 HTML              结构化 op + 撤销             boards/*.html + data-nid
data-src 定位          CSS matched styles          stamping 版本
选区 → 对话改          属性面板（可选打字）         画布/变体/设计系统
```

- §17.1–17.3 的「Design 是 Artifact 的一种 type」仍然成立，但**不是唯一路径**；
  本设计把它的「通用编辑层」提前，让 Design type 未来可以复用同一套选区/版本/工具。
- §17.5 的 stamping 在 D3 才需要；届时 `<selection>` 增加 `data_nid` 优先级即可，
  不需要改注入块的整体形状。
- §17.6 的 op 协议在 D2 落地，直接复用本设计的 `SelectionRef` 与 `version_id`。

---

## 16. 决策记录（本轮）

| # | 决策 | 理由 |
|---|---|---|
| D1 | 先做通用编辑层，Design type 后置 | 用户要的是改现有 HTML，不是画布；底座已具备 |
| D2 | 一期 HTML-only | 只有 HTML 同时具备 DOM + 源码 + 预览注入 |
| D3 | SVG 用 HTML 壳升级 | 直接 `image/svg+xml` 无法注入 Inspector；壳内联 SVG 可保留 DOM |
| D4 | Markdown 暂不支持 Design | 当前预览是原文直出，没有渲染就没有可点元素；先补渲染再谈 |
| D5 | 选区 4KB / 8 条 | 一轮内完成细节修改，避免多一轮 inspect；最坏上下文仍可忽略 |
| D6 | `<source>` 由 bridge 富化 | 避免模型把含 `data-src` 的 outerHTML 当 old_str；省一轮 source_get |
| D7 | consumed 事件驱动 chip 移除 | 只有 bridge 知道「真的入队了」；前端清会误删 |
| D8 | 工具栏占布局，不做覆盖浮层 | WebContentsView 盖住渲染层，这是硬约束 |
| D9 | 截图落盘 + ImageSink | eval 通道 256KB；工具需要把图给模型看 |
| D10 | React 明确不支持 | 没有构建预览与 AST 映射，硬做会给出「点了但改错文件」的假能力 |

---

## 附录 A：一期完成后的用户可见变化

- 产物标签不再是一条地址栏，而是「设计 / 版本 / 刷新 / 导出」。
- 点「设计」后，页面上的元素可以 hover、点选、Shift 多选、拖选文本/区域。
- 选中的元素变成输入框上方的 chip，带文件名与行号。
- 发一句话，模型改的是**那一行源码**，不是整页重写；失败会明确说原因。
- 新版本自动刷新，chip 要么跟着升版，要么红标告诉你「这个元素没了，重选」。
- 不支持的类型（React/PDF/Markdown）按钮是灰的，鼠标悬停能看到原因。

## 附录 B：一期不承诺但值得记住的坑

1. `outer_html` 永远不是源码：注入属性、浏览器补全的标签、实体转义都会让字符串对不上。
2. `data-src` 的行号只在**该版本**内有效；跨版本必须重定位，不能拿旧行号去读。
3. `selector` 不是身份：页面结构一变就变；所以去重键要带 page，重定位要带文本指纹。
4. 共享 class 的样式改动会影响所有实例；一期宁可追加作用域规则，也不悄悄改共享规则。
5. 页面里的 `window.__HAI_INSPECTOR__` 可以被页面脚本改写；宿主只信 HTTP 上报与视图 Cookie，
   不信页面自报的 artifactId/version（以 URL/视图记录为准）。
