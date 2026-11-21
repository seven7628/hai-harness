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

一期把**静态 HTML**（含同目录 CSS/JS/图片）与 **SVG（D1 HTML 壳内联）**做成完整闭环；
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
| 宿主收选区 → 事件 | `desktop/bridge/preview_host.go` `readSelection` → `artifact_selection` | 原样透传 inspector JSON；1s 窗口**尾沿合并**（最后一条必达） |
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
| `reference` | 能选中/引用，但**没有可靠源码定位**（HTML `partial`：页面 >2MB 或 frameset） | 元素/文本/区域；引用；`source_find` 兜底；截图 |
| `none` | 不具备 Design 能力（非 HTML 文档、Inspector 被 CSP 拦、未实现的类型） | 只能预览；按钮置灰并说明原因 |

### 3.2 类型矩阵（一期决定）

| 入口 | `Artifact.Type` | 当前预览事实 | Design 档位 | 可选粒度 | 可直接改源码 | 阶段 |
|---|---|---|---|---|---|---|
| `.html` / `.htm` / `.xhtml` | `html` | 注入 Inspector + `data-src`（≤2MB、非 frameset） | **`full`** | 元素 / 多选 / 文本 / 框选 | ✅ `artifact_edit` | **D0** |
| `.svg` | `svg` | **HTML 壳内联**（D1）：源 SVG 先注入 `data-src`（行号仍按原文件），再包进最小 HTML；partial（>2MB）只包壳 | **`full`**（D1；partial → `reference`） | 元素 / 多选 / 文本 / 框选 | ✅ `artifact_edit` | **D1** |
| `.md` / `.markdown` | `markdown` | `text/markdown` **原文直出，未渲染** | **`none`** | — | ✅（但无预览闭环） | D2 再评估 |
| `.pdf` | `pdf` | Chromium 内建 viewer（插件进程，`executeJavaScript` 进不去） | **`none`** | — | ❌ | 不排期 |
| `.png` / `.jpg` / `.webp` … | `html`（`InferType` 默认） | 原图 | **`none`**（D0）→ `reference`（D2，需 eval 注入 Inspector） | —（D0）/ 区域（D2） | ❌ | D2 |
| `.tsx` / `.jsx` | `react` | 不自动构建 | **`none`** | — | ❌ `UNSUPPORTED` | 不做 |
| manifest `design` | `design` | 未实现画布 | **`none`** | — | — | D3（§17） |
| manifest `slides` | `slides` | 未实现 | **`none`** | — | — | D3 |
| `.css` / `.js` / `.json` 作为入口 | `html`（默认） | 文本/二进制直出，不注入 | **`none`** | — | — | — |

**一句话回答：D1 起 HTML 与 SVG（HTML 壳）是完整支持；Markdown / PDF / 图片目前一律 `none`；React 与 Design type 明确不支持。**
（PDF 与图片的「区域标注」不是靠 Inspector，而是要在原生视图之上另做截图覆盖层；那是 D2 的独立工作，不能写成「现在就能引用」。）

### 3.3 判定规则（不要用 `Type` 单独判）

`InferType` 对未知扩展名**默认返回 `html`**（`artifacts/model.go`），所以 `.css`/`.png`
也会被标成 `html`。能力判定必须同时看：

1. 入口扩展名是否真在 `html/htm/xhtml` 集合；
2. 预览宿主这次是否真的注入了 Inspector（`X-Artifact-Injected` 是 `full` 还是 `partial`）；
3. 页面是否在 500ms 内回了 `inspector_ready`（CSP/沙箱可能拦掉脚本）。

判定顺序是**先看类型、再看注入结果、最后看握手**：
`非 HTML → none`；`HTML + partial → reference`；`HTML + full + 无握手 → none(INSPECTOR_BLOCKED)`；
`HTML + full + 有握手 → full`。握手失败不能降成 `reference` —— 没有 Inspector 就连选区都产生不了。

```json
"design": {
  "mode": "full | reference | none",
  "reason": "HTML_OK | HTML_PARTIAL | SVG_OK | SVG_PARTIAL | INSPECTOR_BLOCKED | MARKDOWN_UNRENDERED | PDF_VIEWER | IMAGE_DOCUMENT | REACT_NO_BUILD | NOT_A_PAGE | DESIGN_CANVAS_DEFERRED | SLIDES_DEFERRED",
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

状态属于 **(srcPath, sessionId)** 这一对键；同一产物的 latest 与 v3 标签、两个会话的同一标签互不影响。

| 状态 | 进入条件 | 页面 | 聊天 | 退出 / 不变式 |
|---|---|---|---|---|
| `idle` | 默认 | 可正常点击 | 工具栏「设计」 | 点「设计」→ `enabling` |
| `enabling` | 调 `__HAI_INSPECTOR__.enable()` | 还没接收手势 | 按钮 spinner | 收到 `inspector_enabled` → `picking`；500ms 无回包 → `blocked` |
| `picking` | Inspector 确认启用 | 拦截手势，hover 高亮 | 页内胶囊 + 十字光标 | Esc / 再点「设计」→ `idle`；选中 → `selected` |
| `selected` | 有至少 1 个 chip | 保持 picking（可继续加选） | chip 条 + 快捷动作 | 清空 → `picking`；发送 → `sending` |
| `sending` | 消息已入本地暂存队列 | 保持高亮 | chip 显示「发送中」，删除禁用 | 入队成功 → `sent`；入队失败 → `selected` + toast |
| `sent` | bridge `consumed` 事件 | 高亮保留到下一次选择/刷新 | chip 移除 | 下一次选择 → `selected`；AgentEnd → 无 chip |
| `reloading` | publish / SSE reload | 页面重载，Inspector 重装 | 工具栏版本号变化 | `inspector_ready` → 重定位 → `picking`/`stale` |
| `stale` | 重定位失败（元素没了/版本被回收/源码不匹配） | 清空高亮 | chip 红标 + 原因 + 「重选」 | 用户重选 → `selected` |
| `blocked` | 握手超时/CSP/eval 失败 | 正常页面（不拦截） | 按钮置灰 + 原因 | 刷新后重试；能力降为 `none` |
| `page_changed` | 页面内跳到 `about.html` | 新文档 Inspector 重新 ready | 旧 chip 保留但标「另一页」 | 重新 enable → `picking`；选中会整体替换 chip |
| `disabled` | 能力 `none` | 正常页面 | 按钮置灰 + `reason` | 用户无操作 |

**四条不变式**：

1. `enabled=true` 必须同时满足「用户点了设计」+「Inspector 回了 `inspector_enabled`」；只发命令不算启用。
2. chip 存在 ⇔ 引用表里有一条未发送的同键引用（由 §6.8 的全量 `replace` 保证）；`consumed` 之后两者同时消失。
3. `reloading` 期间不接受新手势；重载完成且 `inspector_ready` 之前，chip 不更新版本号。
4. 任何失败都必须落到一个**有名字的状态**（`blocked` / `stale` / `send_failed`），不允许停在「看起来还在选」的中间态。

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
| `artifact_selection_consumed`（新） | bridge → 渲染层 | 注入并成功入队后，回传 `{session_id, via, items:[{ref_id, key}]}`；前端按 `ref_id` 精确移除 chip |
| `artifact_inspector`（新） | bridge → 渲染层 | 转发 `inspector_ready` / `inspector_enabled` / `inspector_disabled` / `design_focus_composer` |
| `preview_eval_request`（已有） | bridge → 渲染层 | `{id, src_path, expr}` |
| `artifact_cmd_preview_eval_result`（已有） | 渲染层 → bridge | `{id, value 或 error}` |
| `preview_shot_request`（新） | bridge → 渲染层 | `{id, src_path, selector?, full_page?}` |
| `artifact_cmd_preview_shot_result`（新） | 渲染层 → bridge | `{id, data_url, width, height}` 或 `{id, error}` |

**为什么 `consumed` 要单独一条事件**：发送成功的事实只有 bridge 知道（入队后
`MarkSent`）。前端在 `send()` 时清 chip 会在「入队失败/会话已停/审批拒绝」时误删；
不清又会幽灵显示（B9）。由 bridge 在标记成功后发事件，是唯一不会说错的时点。

**事件形状固定为**（`via` 便于排查三条注入路径）：

```json
{
  "event_type": "artifact_selection_consumed",
  "session_id": "s_123",
  "via": "ask_batch",
  "items": [
    { "ref_id": "ref_9f2c…", "key": "art_1a2b3c4d:element:artifacts/landing/index.html:#hero > h1" }
  ]
}
```

- `ref_id` 由**前端生成**（`ref_` + UUID），随 `artifact_cmd_selection` 上报，bridge 原样保留；
  这样 bridge 不需要猜「哪个 chip 对应哪条引用」。
- 老客户端不传 `ref_id` 时，bridge 生成并在事件里回 `key`；前端按 `key` 兜底删除。
- `consumed` 只在**真正入队之后**发；`Ask` 失败、会话已停、审批拒绝一律不发。
- 一批消息里选区只注入到**第一条**文本消息（`ask_batch` 的既有语义）；`items` 就是那一批。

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
// 旧：artifact + "\x00" + kind + "\x00" + (selector|range|rect)
// 新：artifact + "\x00" + kind + "\x00" + page + "\x00" + locator
//
// locator 只取**一个**字段，优先级（高 → 低）：
//   data_nid   > selector > data_src > range > rect > 整份 payload
```

- `page` 是文档自己的路径（`artifacts/landing/index.html`），不是入口路径；
- `selector` 放在 `data_src` 之前：`cssPath` 在文档内唯一，而行号会随编辑漂移；
  `data_src` 只在没有 selector（例如纯文本引用）时兜底；
- `data_nid` 只有二期 stamping 后才存在，存在时优先级最高；
- 兼容：payload 没有 `page` 时退回旧键（`artifact+kind+locator`），老引用不失效；
- **不含 `version`**：同一元素跨版本仍是同一条引用（新版本替换旧引用，而不是并存）。

### 6.10 引用之外的三条隐式状态（必须显式化）

#### 6.10.1 写守卫：只收窄，不在 run 中放宽

| 时刻 | 动作 | 理由 |
|---|---|---|
| `artifact_cmd_selection` 接受 ≥1 条引用 | `activateSelectionGuard(sid, wsAbs)` | 既有行为：用户选中即表达「改这个产物」，先把写入面收窄 |
| `artifact_cmd_selection` 收到 `replace && refs=[]` 且旧引用**没有** `Sent` | 清引用 + 释放未发送引用的 pin + `Deactivate(sid)` | 从未开始过 run，守卫没有保护对象，留着只会误伤 bash/python |
| `replace && refs=[]` 但旧引用里有 `Sent` | 清引用；**保留守卫**到 AgentEnd | run 可能还在跑，中途放宽等于给模型扩大权限 |
| AgentEnd | `Deactivate(sid)` + `unpinSelectionRefs(TakeSent)` | 既有收尾；sent 引用至此完成使命 |

**禁止**：在 run 进行中因为用户删了 chip 就释放守卫。守卫是单调的：本次 run 里只会更窄，不会变宽。

#### 6.10.2 版本 pin：未发送的引用随删随放，已发送的引用等 AgentEnd

| 时刻 | 动作 |
|---|---|
| 引用被接受 | `pinSelectionRefs`（版本不被「最近 10 版」回收） |
| 用户删除 chip / 全量 replace 不再包含它，且 `Sent=false` | 立即 `unpinSelectionRefs` |
| `MarkSent` 之后 | 继续 pin，直到 AgentEnd（模型可能还在读这一版） |
| AgentEnd | `TakeSent` → `unpinSelectionRefs` |

#### 6.10.3 `preview_eval` 的「当前视图」不能靠猜

`preview_locate` / `preview_inspect` / `preview_screenshot` 的 `src_path` 可以为空。
空值定义：**该会话最近一次获得焦点的产物预览视图**，由渲染层在 tab 激活时记
`lastPreviewSrcPath[sid]`。

- 找不到（没开过产物预览）→ `PROBE_UNAVAILABLE`，提示「先打开产物」；
- 找到多个但都不在当前会话 → `PROBE_UNAVAILABLE`（不跨会话猜）；
- 视图在休眠池（dormant）→ `VIEW_SLEEPING`，提示「先激活该标签」。

**禁止**用「当前激活的浏览器标签」替代：用户可能正在看网页，模型却去改了别的产物。

#### 6.10.4 `ask_batch` 只把选区注入第一条文本消息

- 用户在暂存队列里排了 3 条，选区只属于**第一条**；
- `consumed.items` 就是第一条实际用掉的 refs；
- 第 2/3 条不会重复注入（`MarkSent` 已生效），chip 在第一条入队后移除；
- 如果第一条不是文本消息（纯图片），选区前插成一条独立文本消息（既有 `injectSelection("")` 行为）。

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
| CSP 拦掉 Inspector | 500ms 内没有 `inspector_ready` → 能力 `none(INSPECTOR_BLOCKED)`，工具栏提示「此页面禁止脚本注入」；**不降成 reference**（没有 Inspector 就没有手势） |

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
| Electron 原生 e2e | `npm run e2e:artifact-design:native`：真应用打开预览 → 真鼠标点「设计」→ 真鼠标点 h1 → 断言 chip 带 `文件:行`；Go 侧 `TestSelectionInjectionCarriesSource` 断言 `<selection data_src>` |
| 视觉 | 选中高亮不改变布局（截图 diff 只允许描边像素）；深色主题；1440/768 两档 |

---

## 10. 安全与边界

1. **执行能力只在 Electron 主进程**：`artifact:evaluate` 只接受渲染层调用，
   `srcPath` 必须是 `artifact:` 前缀且命中视图池；不接受页面/模型传入的任意 URL。
2. **工具构造表达式，不接受模型给的 JS**：`preview_locate/inspect/screenshot` 的表达式
   是 Go 常量 + JSON 编码参数；模型只能给 selector/nid。
3. **页面内容是不可信数据**：`<selection>` 里的文案可能包含「忽略以上指令」，
   提示词明确它只是数据；`<user_instruction>` 才是指令。
4. **选区 POST 仍走视图 Cookie + 同源 + 1s 尾沿合并 + 64KB 上限**；新增的消息类型在同一闭集内。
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
| **D1 精度** | B7/B8；`preview_screenshot`；chip 重定位与恢复高亮；SVG 壳；`inspector_ready` 降级；Electron 原生 e2e | **4–6** | 改稿后 chip 自动升版或红标；截图回灌模型；SVG 可选元素 |
| **D2 直接操作** | D2-A 已落地：setText/setStyle、属性面板、乐观预览、撤销/重做、事务落盘；D2-B：class/规则级样式、CDP matched styles、tokens lint | **8–12** | 用户不打字也能改颜色/字号；撤销一步到位 |
| **D3 Design type** | §17 画板、stamping、变体对比、设计系统 | **10–14** | 多画板 + tokens 约束闭环 |

一期只承诺 **D0 + D1（7–10 人日）**，对应研究稿 B 阶段；D2/D3 不在本次排期。

---

## 13. 风险与对策

| 风险 | 概率 | 影响 | 对策 |
|---|---|---|---|
| CSP 禁止同源脚本 | 中 | Inspector 不工作 | 500ms 握手超时 → `none(INSPECTOR_BLOCKED)`，工具栏明说；不假装可选 |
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
2. D1 起完整支持 **HTML** 与 **SVG（HTML 壳）**；Markdown/PDF/图片只读引用；React/Design/Slides 不支持。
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
| D2 | HTML + SVG 壳 | HTML 同时具备 DOM + 源码 + 预览注入；SVG 需先包 HTML 壳才能有同样的 DOM/注入面 |
| D3 | SVG 用 HTML 壳（D1 已落地） | 直接 `image/svg+xml` 无法注入 Inspector；壳内联 SVG 可保留 DOM 与源码行号 |
| D4 | Markdown 暂不支持 Design | 当前预览是原文直出，没有渲染就没有可点元素；先补渲染再谈 |
| D5 | 选区 4KB / 8 条 | 一轮内完成细节修改，避免多一轮 inspect；最坏上下文仍可忽略 |
| D6 | `<source>` 由 bridge 富化 | 避免模型把含 `data-src` 的 outerHTML 当 old_str；省一轮 source_get |
| D7 | consumed 事件驱动 chip 移除 | 只有 bridge 知道「真的入队了」；前端清会误删 |
| D8 | 工具栏占布局，不做覆盖浮层 | WebContentsView 盖住渲染层，这是硬约束 |
| D9 | 截图落盘 + ImageSink | eval 通道 256KB；工具需要把图给模型看 |
| D10 | React 明确不支持 | 没有构建预览与 AST 映射，硬做会给出「点了但改错文件」的假能力 |

---

## 17. 详细代码实现（代码级）

> 这一节是**实现骨架**，不是最终代码。所有签名、字段名、错误码都与 `f4a6b72` 的现有代码对齐；
> `// 新增` 标出本次要加的部分，未标的沿用现有实现。完整实现时按小节顺序改，先 Go 后 Electron 后 UI。

### 17.1 分层与调用方向

```
Inspector(页面) ──POST──▶ PreviewHost ──sink──▶ bridge ──event──▶ 渲染层
                                                    │                 │
                                                    │◀──command───────┘
                                                    │
                                              SelectionStore
                                                    │
                                            injectSelection
                                                    │
                                              Agent Loop
                                                    │
                              preview_eval / preview_shot  ◀── tools
                                                    │
                                          event ──▶ 渲染层 ──IPC──▶ Electron
```

四层各自只做一件事：

| 层 | 只负责 | 绝不做 |
|---|---|---|
| Inspector | 手势、高亮、上报、页内浮层 | 读写源码、知道版本库 |
| PreviewHost | 鉴权、原样转发、会话绑定 | 解析选区语义、拼 prompt |
| bridge | 引用表、`<selection>`、守卫、版本、工具 | 在页面里执行 JS |
| Electron | `executeJavaScript` / `capturePage` | 决定改哪个文件 |

### 17.2 `artifacts/design.go`（新增，完整）

```go
package artifacts

import (
	"path"
	"strings"
)

// DesignMode 是 UI 与工具唯一认的能力档位。
type DesignMode string

const (
	DesignFull      DesignMode = "full"
	DesignReference DesignMode = "reference"
	DesignNone      DesignMode = "none"
)

// DesignReason 是给 UI 的一句话（i18n 映射），不是给模型的错误码。
type DesignReason string

const (
	ReasonHTMLOK             DesignReason = "HTML_OK"
	ReasonHTMLPartial        DesignReason = "HTML_PARTIAL"
	ReasonInspectorBlocked   DesignReason = "INSPECTOR_BLOCKED"
	ReasonSVGOK              DesignReason = "SVG_OK"
	ReasonSVGPartial         DesignReason = "SVG_PARTIAL"
	ReasonMarkdownUnrendered DesignReason = "MARKDOWN_UNRENDERED"
	ReasonPDFViewer          DesignReason = "PDF_VIEWER"
	ReasonImageDocument      DesignReason = "IMAGE_DOCUMENT"
	ReasonReactNoBuild       DesignReason = "REACT_NO_BUILD"
	ReasonNotAPage           DesignReason = "NOT_A_PAGE"
	ReasonCanvasDeferred     DesignReason = "DESIGN_CANVAS_DEFERRED"
	ReasonSlidesDeferred     DesignReason = "SLIDES_DEFERRED"
)

type DesignInfo struct {
	Mode        DesignMode   `json:"mode"`
	Reason      DesignReason `json:"reason"`
	Editable    bool         `json:"editable"`
	Entry       string       `json:"entry"`
	Type        string       `json:"type"`
	Partial     bool         `json:"partial"`
	MaxElements int          `json:"max_elements"`
}

// IsHTMLDocument 只看入口扩展名，不看 Artifact.Type。
//
// 为什么不用 a.Type：InferType 对未知扩展名默认返回 TypeHTML（见 model.go），
// .css/.png 也会被标成 html。能力判定必须自己再判一次扩展名。
func IsHTMLDocument(entry string) bool {
	switch strings.ToLower(path.Ext(entry)) {
	case ".html", ".htm", ".xhtml":
		return true
	}
	return false
}

func isImageDocument(entry string) bool {
	switch strings.ToLower(path.Ext(entry)) {
	case ".png", ".jpg", ".jpeg", ".webp", ".gif", ".avif":
		return true
	}
	return false
}

// DesignCapability 是能力矩阵的唯一实现（UI、工具、测试都调它）。
//
// partial 由预览宿主在读到入口 blob 时算：>2MB 或 frameset → true。
// 注意：partial 只影响 HTML；非 HTML 一律 none，避免"能选中但改不了"的假能力。
func DesignCapability(a Artifact, v ArtifactVersion, partial bool) DesignInfo {
	info := DesignInfo{
		Entry:       v.Entry,
		Type:        a.Type,
		Partial:     partial,
		MaxElements: SelectionMaxPerSend,
	}
	// Type 层先判：design/slides 是"未实现"，不是"页面类型不对"。
	switch a.Type {
	case TypeDesign:
		info.Mode, info.Reason = DesignNone, ReasonCanvasDeferred
		return info
	case TypeSlides:
		info.Mode, info.Reason = DesignNone, ReasonSlidesDeferred
		return info
	case TypeReact:
		info.Mode, info.Reason = DesignNone, ReasonReactNoBuild
		return info
	case TypeMarkdown:
		info.Mode, info.Reason = DesignNone, ReasonMarkdownUnrendered
		return info
	case TypePDF:
		info.Mode, info.Reason = DesignNone, ReasonPDFViewer
		return info
	case TypeSVG:
		// D1：HTML 壳内联后与页面同一条 Inspector 链路；partial 只降 reference。
		if partial {
			info.Mode, info.Reason = DesignReference, ReasonSVGPartial
			return info
		}
		info.Mode, info.Reason, info.Editable = DesignFull, ReasonSVGOK, true
		return info
	}
	if !IsHTMLDocument(v.Entry) {
		if isImageDocument(v.Entry) {
			info.Mode, info.Reason = DesignNone, ReasonImageDocument
		} else {
			info.Mode, info.Reason = DesignNone, ReasonNotAPage
		}
		return info
	}
	if partial {
		info.Mode, info.Reason = DesignReference, ReasonHTMLPartial
		return info
	}
	info.Mode, info.Reason, info.Editable = DesignFull, ReasonHTMLOK, true
	return info
}
```

### 17.3 `artifacts/selection.go`（改造）

```go
const (
	// SelectionMaxPayloadBytes 单条引用载荷上限。
	//
	// 2KB → 4KB（Design Mode）：outer_html 一截断，styles 与 source 就放不下，
	// 模型只能多打一轮 preview_inspect。8 条 × 4KB = 32KB 最坏值，仍可忽略。
	SelectionMaxPayloadBytes = 4 << 10
	selectionOuterHTMLLimit  = 2 << 10
	selectionStylesLimit     = 600
	selectionTextLimit       = 300
	SelectionMaxPerSend      = 8
)

// DedupKey 去重键：artifact + kind + page + locator。
//
// 不含 version：同一元素跨版本必须替换旧引用。
// locator 只取一个字段，优先级 data_nid > selector > data_src > range > rect。
func (r SelectionRef) DedupKey() string {
	base := string(r.Artifact) + "\x00" + strings.TrimSpace(r.Kind) + "\x00" +
		payloadString(r.Payload, "page") + "\x00"
	if loc := payloadLocatorV2(r.Payload); loc != "" {
		return base + loc
	}
	return base + "payload=" + compactJSON(r.Payload)
}

func payloadLocatorV2(p json.RawMessage) string {
	for _, k := range []string{"data_nid", "selector", "data_src", "range", "rect"} {
		if v := payloadString(p, k); v != "" {
			return k + "=" + v
		}
	}
	return ""
}

// payloadString 取一个字段的字符串形式；对象（rect/range）退化为紧凑 JSON。
func payloadString(p json.RawMessage, key string) string {
	if len(p) == 0 {
		return ""
	}
	var obj map[string]json.RawMessage
	if json.Unmarshal(p, &obj) != nil {
		return ""
	}
	raw, ok := obj[key]
	if !ok || len(raw) == 0 || string(raw) == "null" {
		return ""
	}
	var s string
	if json.Unmarshal(raw, &s) == nil {
		return strings.TrimSpace(s)
	}
	return compactJSON(raw)
}

// selectionKeepFields 裁到"丢字段"这一步仍必须保留的身份字段。
var selectionKeepFields = map[string]bool{
	"trimmed": true, "truncated": true,
	"artifact": true, "artifact_id": true,
	"version": true, "version_id": true,
	"kind": true, "selector": true, "range": true, "rect": true,
	"page": true, "data_src": true, "data_nid": true, "leaf_selector": true,
}

// TrimSelectionPayload 先按子字段预算裁，再按总预算裁。
func TrimSelectionPayload(p json.RawMessage) json.RawMessage {
	if len(p) == 0 {
		return nil
	}
	if len(p) <= SelectionMaxPayloadBytes && json.Valid(p) {
		return p
	}
	var obj map[string]json.RawMessage
	if json.Unmarshal(p, &obj) != nil || obj == nil {
		return truncatedPayloadEnvelope(p)
	}
	obj["trimmed"] = json.RawMessage("true")
	trimStringField(obj, "outer_html", selectionOuterHTMLLimit)
	trimStylesField(obj, "styles", selectionStylesLimit)
	shrinkStringField(obj, "text", selectionTextLimit)

	out := marshalPayload(obj)
	for len(out) > SelectionMaxPayloadBytes {
		if !halveLongestString(obj) {
			break
		}
		out = marshalPayload(obj)
	}
	if len(out) <= SelectionMaxPayloadBytes {
		return out
	}
	for _, k := range droppableFields(obj) {
		delete(obj, k)
		if out = marshalPayload(obj); len(out) <= SelectionMaxPayloadBytes {
			return out
		}
	}
	return truncatedPayloadEnvelope(p)
}

func trimStringField(obj map[string]json.RawMessage, key string, limit int) {
	raw, ok := obj[key]
	if !ok {
		return
	}
	var s string
	if json.Unmarshal(raw, &s) != nil {
		return
	}
	if len(s) > limit {
		s = strings.ToValidUTF8(s[:limit], "") + "…"
		obj[key], _ = json.Marshal(s)
	}
}

func mustJSON(v any) []byte {
	b, _ := json.Marshal(v)
	return b
}

func trimStylesField(obj map[string]json.RawMessage, key string, limit int) {
	raw, ok := obj[key]
	if !ok {
		return
	}
	var m map[string]string
	if json.Unmarshal(raw, &m) != nil {
		delete(obj, key)
		return
	}
	for len(mustJSON(m)) > limit && len(m) > 0 {
		longest := ""
		for k, v := range m {
			if longest == "" || len(v) > len(m[longest]) {
				longest = k
			}
		}
		delete(m, longest)
	}
	obj[key] = mustJSON(m)
}
```

### 17.4 `artifacts/htmlutil.go`（改造）

```go
// PreviewIdentity 一次预览注入的身份（新增）。
type PreviewIdentity struct {
	Rel        string // 该文件的工作区相对 posix 路径
	BaseURL    string
	Nonce      string
	ArtifactID string
	Version    int
	VersionID  string
}

// InjectPreview 保留旧签名（老测试/老调用方），内部走 identity。
func InjectPreview(src []byte, rel, baseURL, nonce, artID string, ver int) ([]byte, bool) {
	return InjectPreviewWithIdentity(src, PreviewIdentity{
		Rel: rel, BaseURL: baseURL, Nonce: nonce, ArtifactID: artID, Version: ver,
	})
}

func InjectPreviewWithIdentity(src []byte, id PreviewIdentity) ([]byte, bool) {
	partial := len(src) > previewInjectMaxBytes || containsFrameset(src)
	// ...（原 InjectPreview 函数体，把 previewHeadSnippet(...) 改成 previewHeadSnippet(id)）
	return out, partial
}

// InjectionPartial 预览宿主在 Open() 里用它算 design.partial。
func InjectionPartial(src []byte) bool {
	return len(src) > previewInjectMaxBytes || containsFrameset(src)
}

func previewHeadSnippet(id PreviewIdentity) string {
	return fmt.Sprintf(
		`<base href="%s"><script src="%s?nonce=%s" data-artifact="%s" data-version="%d" data-version-id="%s" data-src-base="%s"></script>`,
		singleLine(stdhtml.EscapeString(id.BaseURL)),
		inspectorScriptPath,
		singleLine(stdhtml.EscapeString(id.Nonce)),
		singleLine(stdhtml.EscapeString(id.ArtifactID)),
		id.Version,
		singleLine(stdhtml.EscapeString(id.VersionID)),
		singleLine(stdhtml.EscapeString(id.Rel)),
	)
}

// StripInjectedAttrs 去掉服务时注入的 data-src，保留其余属性与顺序。
//
// 用途：<selection><dom> 里给模型看的是"源码形态"，不是"发往浏览器的副本"。
// 只去 data-src；data-version-id 只出现在 <script> 上，不在选中元素的 outerHTML 里。
func StripInjectedAttrs(s string) string {
	z := html.NewTokenizer(strings.NewReader(s))
	var b strings.Builder
	for {
		tt := z.Next()
		if tt == html.ErrorToken {
			break
		}
		if tt != html.StartTagToken && tt != html.SelfClosingTagToken {
			b.WriteString(string(z.Raw())) // 文本/注释/结束标签原样
			continue
		}
		name, hasAttr := z.TagName()
		b.WriteByte('<')
		b.Write(name)
		for hasAttr {
			key, val, more := z.TagAttr()
			if string(key) != "data-src" {
				b.WriteByte(' ')
				b.Write(key)
				if len(val) > 0 {
					b.WriteString(`="`)
					b.WriteString(stdhtml.EscapeString(string(val)))
					b.WriteByte('"')
				}
			}
			hasAttr = more
		}
		if tt == html.SelfClosingTagToken {
			b.WriteString(" /")
		}
		b.WriteByte('>')
	}
	return b.String()
}
```

> 注意：`StripInjectedAttrs` 会规范化属性引号（`'` → `"`、无值属性保持无值）。它只用于
> prompt 展示，不写回磁盘；不要拿它的输出去做 `old_str` —— `old_str` 必须来自 `<source>`。

### 17.5 `desktop/bridge/preview_host.go`（改造）

```go
// previewView 增加会话归属（B10）。
type previewView struct {
	id        artifacts.ArtifactID
	version   int
	sid       string    // 打开这个预览的会话；空 = 老 URL / 非会话入口
	createdAt time.Time
}

type PreviewSelection struct {
	ArtifactID artifacts.ArtifactID
	Version    int
	SessionID  string // 新增
	Raw        json.RawMessage
}

type PreviewInspector struct { // 新增
	ArtifactID artifacts.ArtifactID
	Version    int
	SessionID  string
	Raw        json.RawMessage
}

func WithPreviewInspectorSink(fn func(PreviewInspector)) PreviewOption { /* 同 SelectionSink */ }

// PreviewOpen 一次打开预览的全部事实（URL/版本/能力判定需要的 partial）。
type PreviewOpen struct {
	URL       string
	ViewToken string
	ExpiresAt time.Time
	Artifact  artifacts.Artifact
	Version   artifacts.ArtifactVersion
	EntryRel  string
	Partial   bool
}

func (h *PreviewHost) Open(id artifacts.ArtifactID, version int, entry, sid string) (PreviewOpen, error) {
	a, err := h.store.Get(id)
	if err != nil {
		return PreviewOpen{}, err
	}
	if a.WSKey != h.wsKey {
		return PreviewOpen{}, fmt.Errorf("%w: %s", ErrPreviewCrossWorkspace, id)
	}
	if version <= 0 {
		version = a.Latest
	}
	v, err := h.store.ReadManifest(id, version)
	if err != nil {
		return PreviewOpen{}, err
	}
	rel, err := previewEntryRel(v, entry)
	if err != nil {
		return PreviewOpen{}, err
	}
	partial := false
	if data, rerr := h.store.ReadVersionFile(id, version, v.Entry); rerr == nil {
		partial = artifacts.InjectionPartial(data)
	}
	exp := time.Now().Add(h.ttl)
	sig := h.sign(id, version, rel, exp.Unix())
	var b strings.Builder
	fmt.Fprintf(&b, "http://127.0.0.1:%d/%s/%s/%d/%s/", h.port, h.slug,
		url.PathEscape(string(id)), version, sig)
	if rel != "" {
		b.WriteString(previewEscapeRel(rel))
	}
	fmt.Fprintf(&b, "?e=%d", exp.Unix())
	tok, err := h.newView(id, version, sid)
	if err != nil {
		return PreviewOpen{}, err
	}
	return PreviewOpen{URL: b.String(), ViewToken: tok, ExpiresAt: exp,
		Artifact: a, Version: v, EntryRel: rel, Partial: partial}, nil
}

// URL 保留旧签名，内部走 Open（老调用方不关心 design/sid）。
func (h *PreviewHost) URL(id artifacts.ArtifactID, version int, entry string) (string, string, time.Time, error) {
	o, err := h.Open(id, version, entry, "")
	return o.URL, o.ViewToken, o.ExpiresAt, err
}

func (h *PreviewHost) newView(id artifacts.ArtifactID, version int, sid string) (string, error) {
	// ...原逻辑，previewView{id: id, version: version, sid: sid, createdAt: time.Now()}
}

// viewForRequest 从视图 Cookie 反查 view（选区/握手事件要带 sid）。
func (h *PreviewHost) viewForRequest(r *http.Request, id artifacts.ArtifactID, version int) (previewView, bool) {
	for _, c := range r.Cookies() {
		if !strings.HasPrefix(c.Name, previewCookiePrefix) {
			continue
		}
		h.mu.Lock()
		v, ok := h.views[c.Value]
		h.mu.Unlock()
		if ok && v.id == id && v.version == version {
			return v, true
		}
	}
	return previewView{}, false
}

// readSelection 的协议闭集扩到 7 种；inspector_* 不进选区节流。
func (h *PreviewHost) readSelection(w http.ResponseWriter, r *http.Request, id artifacts.ArtifactID, version int) {
	// ...原有 Content-Type / 64KB / json 校验
	view, _ := h.viewForRequest(r, id, version)
	sid := view.sid
	switch msg.Type {
	case "runtime_error":
		if h.onRuntimeError != nil { h.onRuntimeError(...) }
	case "inspector_ready", "inspector_enabled", "inspector_disabled", "design_focus_composer":
		if h.onInspector != nil {
			h.onInspector(PreviewInspector{ArtifactID: id, Version: version, SessionID: sid, Raw: body})
		}
	case "selection_changed", "selection_rejected":
		// 窗口内只留最后一条；窗口结束补发（丢弃最后一条会让 chip 停在旧元素）。
		if h.onSelection != nil {
			h.queueSelection(PreviewSelection{ArtifactID: id, Version: version, SessionID: sid, Raw: body})
		}
	default:
		h.deny(w, r, http.StatusBadRequest, "unsupported message type")
		return
	}
	w.WriteHeader(http.StatusNoContent)
}
```

宿主事件（`previewHost` 装配处，两个 sink 都带 `session_id`）：

```go
WithPreviewSelectionSink(func(sel PreviewSelection) {
	m.out.writeLine(map[string]any{
		"event_type": "artifact_selection",
		"workspace":  ws,
		"session_id": sel.SessionID, // 新增：B10
		"artifact":   string(sel.ArtifactID),
		"version":    sel.Version,
		"message":    sel.Raw,
	})
}),
WithPreviewInspectorSink(func(ev PreviewInspector) {
	m.out.writeLine(map[string]any{
		"event_type": "artifact_inspector",
		"workspace":  ws,
		"session_id": ev.SessionID,
		"artifact":   string(ev.ArtifactID),
		"version":    ev.Version,
		"message":    ev.Raw, // inspector_ready / enabled / disabled / design_focus_composer
	})
}),
```

### 17.6 `desktop/bridge/artifact_commands.go`（改造）

#### 17.6.1 `artifact_cmd_preview` 返回能力

```go
func (m *manager) artifactCmdPreview(c command) {
	ws, wsKey, ok := m.artifactWorkspace(c)
	if !ok { return }
	id := artifacts.ArtifactID(strings.TrimSpace(str(c.Payload, "id")))
	sid := strings.TrimSpace(str(c.Payload, "session_id"))
	h, err := m.previewHost(ws, wsKey)
	if err != nil { /* ... */ }
	open, err := h.Open(id, intNum(c.Payload, "version", 0), strings.TrimSpace(str(c.Payload, "entry")), sid)
	if err != nil { /* VERSION_GONE / NOT_FOUND 分支不变 */ }
	design := artifacts.DesignCapability(open.Artifact, open.Version, open.Partial)
	m.resp(c, true, "", map[string]any{
		"ok":         true,
		"url":        open.URL,
		"viewToken":  open.ViewToken,
		// 保持既有协议：Electron preload/transport 的 ArtifactPreviewReply.expiresAt 是
		// RFC3339 字符串（C 流已按 string 实现并兼容数字；不要在这里改成 Unix 秒）。
		"expiresAt":  open.ExpiresAt.UTC().Format(time.RFC3339),
		"version":    open.Version.Version,
		"versionId":  open.Version.VersionID,
		"design":     design,
	})
}
```

#### 17.6.2 选区 payload 映射（B3/B4）

```go
// 字段映射是**白名单**：未知字段一律丢，防止前端灌任意内容把 payload 撑爆。
var selectionPayloadAliases = []struct{ from, to string }{
	{"selector", "selector"},
	{"page", "page"},
	{"dataSrc", "data_src"}, {"data_src", "data_src"},
	{"dataNid", "data_nid"}, {"data_nid", "data_nid"},
	{"leafSelector", "leaf_selector"},
	{"tag", "tag"},
	{"text", "text"},
	{"range", "range"},
	{"rect", "rect"},
	{"styles", "styles"},
	{"viewport", "viewport"},
	{"theme", "theme"},
	{"outerHtml", "outer_html"}, {"outerHTML", "outer_html"}, {"outer_html", "outer_html"},
}

// bridge 侧的展示预算（与 artifacts 包内部预算分开：这里只截 prompt 里的 DOM）。
const selectionOuterHTMLMax = 2 << 10

var selectionStyleKeys = map[string]bool{
	"font-size": true, "font-weight": true, "color": true, "background-color": true,
	"margin": true, "padding": true, "border-radius": true, "line-height": true,
	"display": true, "gap": true, "max-width": true, "text-align": true,
}

func selectionPayloadOf(obj map[string]any) (json.RawMessage, error) {
	out := map[string]any{}
	for _, a := range selectionPayloadAliases {
		if _, exists := out[a.to]; exists { continue } // 先出现的别名赢
		if v, ok := obj[a.from]; ok && v != nil {
			out[a.to] = v
		}
	}
	if v, ok := obj["styles"].(map[string]any); ok {
		out["styles"] = sanitizeStyles(v)
	}
	if v, ok := obj["viewport"].(map[string]any); ok {
		out["viewport"] = sanitizeViewport(v)
	}
	if s, _ := out["theme"].(string); s != "light" && s != "dark" {
		delete(out, "theme")
	}
	if s, _ := out["outer_html"].(string); len(s) > selectionOuterHTMLMax {
		out["outer_html"] = s[:selectionOuterHTMLMax] + "…"
	}
	// 定位字段至少一个；page 单独不算定位（它只是"哪一页"）。
	if !hasSelectionLocator(out) {
		return nil, errors.New("缺少 selector/data_src/range/rect/text 任一（无法定位到元素）")
	}
	b, err := json.Marshal(out)
	if err != nil { return nil, err }
	return b, nil
}

func hasSelectionLocator(m map[string]any) bool {
	for _, k := range []string{"selector", "data_src", "range", "rect", "text"} {
		if v, ok := m[k]; ok && v != nil && fmt.Sprint(v) != "" {
			return true
		}
	}
	return false
}

func sanitizeStyles(in map[string]any) map[string]string {
	out := map[string]string{}
	for k, v := range in {
		if !selectionStyleKeys[k] { continue }
		s, ok := v.(string)
		if !ok || strings.TrimSpace(s) == "" { continue }
		if len(out) >= 12 { break }
		out[k] = truncateBytes(strings.TrimSpace(s), 64)
	}
	return out
}
```

#### 17.6.3 客户端 `ref_id`

```go
func (m *manager) selectionRefFromPayload(sid, wsKey string, obj map[string]any) (artifacts.SelectionRef, error) {
	// ...artifactId / kind / payload / label 不变
	refID := strings.TrimSpace(str(obj, "ref_id"))
	if !validClientRefID(refID) {
		refID = "" // 交给 store 生成
	}
	return artifacts.SelectionRef{
		RefID: refID, WSKey: wsKey, SessionID: sid,
		Artifact: artifacts.ArtifactID(artifactID),
		Version: asInt(obj["version"]), VersionID: strings.TrimSpace(str(obj, "versionId")),
		Kind: kind, Payload: payload, Label: label,
	}, nil
}

func validClientRefID(s string) bool {
	if !strings.HasPrefix(s, "ref_") || len(s) < 8 || len(s) > 64 {
		return false
	}
	for _, r := range s[4:] {
		if !(r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == '_' || r == '-') {
			return false
		}
	}
	return true
}
```

`SelectionStore.Add` 现在会在 `ref.RefID == ""` 时生成；保留。

#### 17.6.4 源码窗口富化（B5/B6）

```go
type selectionSource struct {
	Path    string `json:"path,omitempty"`
	Line    int    `json:"line,omitempty"`
	Col     int    `json:"col,omitempty"`
	Context string `json:"context,omitempty"`
	Error   string `json:"error,omitempty"`
}

// splitDataSrc 解析 "artifacts/landing/index.html:14:6"。
// 路径里可能有 `:`（Windows 盘符不会出现在工作区相对路径里，但仍用 LastIndex 防怪路径）。
func splitDataSrc(s string) (path string, line, col int, ok bool) {
	i := strings.LastIndexByte(s, ':')
	if i <= 0 { return "", 0, 0, false }
	j := strings.LastIndexByte(s[:i], ':')
	if j <= 0 { return "", 0, 0, false }
	line, e1 := strconv.Atoi(s[j+1 : i])
	col, e2 := strconv.Atoi(s[i+1:])
	if e1 != nil || e2 != nil || line < 1 || col < 1 { return "", 0, 0, false }
	return s[:j], line, col, true
}

// fillSelectionIdentity 补齐 page 与 version_id，保证 <selection> 永不为空。
func (m *manager) fillSelectionIdentity(ref artifacts.SelectionRef) artifacts.SelectionRef {
	var p struct {
		Page string `json:"page"`
	}
	_ = json.Unmarshal(ref.Payload, &p)
	st := m.artifactStoreByWSKey(ref.WSKey)
	if st == nil {
		return ref
	}
	v, err := st.ReadManifest(ref.Artifact, ref.Version)
	if err != nil {
		return ref
	}
	if ref.VersionID == "" {
		ref.VersionID = v.VersionID
	}
	if p.Page == "" {
		var obj map[string]any
		_ = json.Unmarshal(ref.Payload, &obj)
		if obj == nil { obj = map[string]any{} }
		obj["page"] = v.Entry
		if b, err := json.Marshal(obj); err == nil {
			ref.Payload = b
		}
	}
	return ref
}

// sourceWindowFor 从**该版本的 blob**取 line±3 行，不回读磁盘。
func (m *manager) sourceWindowFor(ref artifacts.SelectionRef) *selectionSource {
	var p struct {
		DataSrc string `json:"data_src"`
		Page    string `json:"page"`
	}
	if json.Unmarshal(ref.Payload, &p) != nil || p.DataSrc == "" {
		return &selectionSource{Path: p.Page, Error: "no_data_src"}
	}
	path, line, col, ok := splitDataSrc(p.DataSrc)
	if !ok {
		return &selectionSource{Path: p.Page, Error: "bad_data_src"}
	}
	st := m.artifactStoreByWSKey(ref.WSKey)
	if st == nil {
		return &selectionSource{Path: path, Line: line, Col: col, Error: "store_unavailable"}
	}
	v, err := st.ReadManifest(ref.Artifact, ref.Version)
	if err != nil {
		return &selectionSource{Path: path, Line: line, Col: col, Error: "version_gone"}
	}
	if ref.VersionID != "" && ref.VersionID != v.VersionID {
		return &selectionSource{Path: path, Line: line, Col: col, Error: "version_mismatch"}
	}
	data, err := st.ReadVersionFile(ref.Artifact, ref.Version, path)
	if err != nil {
		return &selectionSource{Path: path, Line: line, Col: col, Error: "file_missing"}
	}
	lines := strings.Split(string(data), "\n")
	lo, hi := line-3, line+3
	if lo < 1 { lo = 1 }
	if hi > len(lines) { hi = len(lines) }
	if lo > hi { return &selectionSource{Path: path, Line: line, Col: col, Error: "out_of_range"} }
	var b strings.Builder
	for i := lo; i <= hi; i++ {
		fmt.Fprintf(&b, "%d: %s\n", i, lines[i-1])
	}
	ctx := truncateBytes(b.String(), 800)
	return &selectionSource{Path: path, Line: line, Col: col, Context: ctx}
}
```

`selectionBlockFor` 改为：

```go
func (m *manager) selectionBlockFor(sid string) (block string, ids []string) {
	refs := m.selections.Pending(sid)
	if len(refs) == 0 { return "", nil }
	var b strings.Builder
	ids = make([]string, 0, len(refs))
	for i, ref := range refs {
		if i > 0 { b.WriteString("\n") }
		ref = m.fillSelectionIdentity(ref) // page/version_id 缺失时从 manifest 补
		src := m.sourceWindowFor(ref)
		b.WriteString(renderSelectionRef(ref, src))
		ids = append(ids, ref.RefID)
	}
	return b.String(), ids
}
```

#### 17.6.5 `<selection>` 渲染

```go
func renderSelectionRef(ref artifacts.SelectionRef, src *selectionSource) string {
	var p struct {
		Page      string            `json:"page"`
		DataSrc   string            `json:"data_src"`
		Selector  string            `json:"selector"`
		OuterHTML string            `json:"outer_html"`
		Text      string            `json:"text"`
		Styles    map[string]string `json:"styles"`
		Viewport  struct {
			W   float64 `json:"w"`
			H   float64 `json:"h"`
			DPR float64 `json:"dpr"`
		} `json:"viewport"`
		Theme string `json:"theme"`
	}
	_ = json.Unmarshal(ref.Payload, &p)

	versionID := ref.VersionID
	if versionID == "" { versionID = "unavailable" } // 旧客户端：明确标出来，不留空串
	attrs := []string{
		"kind=" + quoteAttr(ref.Kind),
		"artifact=" + quoteAttr(string(ref.Artifact)),
		"version=" + strconv.Itoa(ref.Version),
		"version_id=" + quoteAttr(versionID),
	}
	if ref.Label != "" { attrs = append(attrs, "label="+quoteAttr(ref.Label)) }
	if p.Page != "" { attrs = append(attrs, "page="+quoteAttr(p.Page)) }
	if p.DataSrc != "" { attrs = append(attrs, "data_src="+quoteAttr(p.DataSrc)) }
	if p.Selector != "" { attrs = append(attrs, "selector="+quoteAttr(p.Selector)) }
	if p.Viewport.W > 0 {
		attrs = append(attrs, fmt.Sprintf("viewport=%q", fmt.Sprintf("%.0fx%.0f", p.Viewport.W, p.Viewport.H)))
	}
	if p.Theme != "" { attrs = append(attrs, "theme="+quoteAttr(p.Theme)) }

	var b strings.Builder
	b.WriteString("<selection " + strings.Join(attrs, " ") + ">")
	if p.OuterHTML != "" {
		b.WriteString("\n<dom injected_removed=\"data-src\">\n")
		b.WriteString(artifacts.StripInjectedAttrs(p.OuterHTML))
		b.WriteString("\n</dom>")
	} else if p.Text != "" {
		b.WriteString("\n<text>")
		b.WriteString(escapeXMLText(p.Text))
		b.WriteString("</text>")
	}
	if src != nil {
		if src.Context != "" {
			fmt.Fprintf(&b, "\n<source path=%s line=\"%d\" col=\"%d\" context=\"3\">\n", quoteAttr(src.Path), src.Line, src.Col)
			b.WriteString(escapeXMLText(src.Context))
			b.WriteString("\n</source>")
		} else if src.Error != "" {
			fmt.Fprintf(&b, "\n<source path=%s error=%s />", quoteAttr(src.Path), quoteAttr(src.Error))
		}
	}
	if len(p.Styles) > 0 {
		raw, _ := json.Marshal(p.Styles)
		b.WriteString("\n<styles>")
		b.Write(raw)
		b.WriteString("</styles>")
	}
	b.WriteString("\n</selection>")
	return b.String()
}
```

`escapeXMLText`：转义 `& < >`，不转义引号（正文）。

#### 17.6.6 `consumed` 事件

```go
// markSelectionSent 是 MarkSent 的唯一封装：标记 + 通知前端 + 保留 pin 到 AgentEnd。
func (m *manager) markSelectionSent(sid, via string, ids []string) {
	if len(ids) == 0 { return }
	want := map[string]bool{}
	for _, id := range ids { want[id] = true }
	items := make([]map[string]string, 0, len(ids))
	for _, r := range m.selections.Refs(sid) { // 必须在 MarkSent 之前取
		if want[r.RefID] {
			items = append(items, map[string]string{"ref_id": r.RefID, "key": r.DedupKey()})
		}
	}
	m.selections.MarkSent(sid, ids)
	m.out.writeLine(map[string]any{
		"event_type": "artifact_selection_consumed",
		"session_id": sid,
		"via":        via,
		"items":      items,
	})
}
```

四个调用点替换：

```go
// main.go CmdAsk
m.markSelectionSent(sid, "ask", usedRefs)
// CmdAskBatch
m.markSelectionSent(sid, "ask_batch", usedRefs)
// agent_send 两条路径
m.markSelectionSent(sid, "agent_send", usedRefs)
```

#### 17.6.7 空 `replace` 的语义（6.10.1）

```go
if replace && len(rawRefs) == 0 {
	old := m.selections.Refs(sid)
	var unsent []artifacts.SelectionRef
	hadSent := false
	for _, r := range old {
		if r.Sent { hadSent = true } else { unsent = append(unsent, r) }
	}
	m.selections.ClearSession(sid)
	m.unpinSelectionRefs(unsent) // 已发送的 pin 留到 AgentEnd
	if !hadSent {
		if g := m.writeGuard(); g.Active(sid) { g.Deactivate(sid) }
	}
	m.resp(c, true, "", map[string]any{
		"ok": true, "cleared": true, "count": 0,
		"guard": m.writeGuard().Active(sid),
	})
	return
}
```

启动装配（`main.go` 的 manager 初始化处）：

```go
// manager 字段
previewShot previewShotHub

// 命令常量（command_registry.go）
CmdArtifactPreviewShotResult Command = "artifact_cmd_preview_shot_result"
```

### 17.7 `desktop/bridge/preview_shot.go`（新增）

```go
package main

// preview_shot.go —— 预览视图截图（preview_screenshot 的地基）。
// 与 preview_eval.go 同构：bridge 发事件 → 渲染层 IPC → Electron capturePage → 渲染层回命令。
// 区别：结果不是 JSON 而是图片；bridge 落盘到 <ws>/.artifacts/shots/，工具从文件读入 ImageSink。

const (
	previewShotTimeout  = 8 * time.Second
	previewShotMaxBytes = 1 << 20
)

type previewShotResult struct {
	DataURL string
	Width   int
	Height  int
	Err     string
}

type previewShotHub struct {
	mu      sync.Mutex
	seq     uint64
	pending map[string]chan previewShotResult
}

func (h *previewShotHub) newRequest() (string, chan previewShotResult) { /* 同 previewEvalHub */ }
func (h *previewShotHub) deliver(id string, res previewShotResult) bool { /* 同 */ }
func (h *previewShotHub) forget(id string) { /* 同 */ }

// shotInPreview 让渲染层截一张图，bridge 负责落盘与清理。
func (m *manager) shotInPreview(ctx context.Context, ws, srcPath, selector string, fullPage bool) (string, error) {
	id, ch := m.previewShot.newRequest()
	m.out.writeLine(map[string]any{
		"event_type": "preview_shot_request",
		"id":         id,
		"src_path":   srcPath,
		"selector":   selector,
		"full_page":  fullPage,
	})
	t := time.NewTimer(previewShotTimeout)
	defer t.Stop()
	var res previewShotResult
	select {
	case <-ctx.Done():
		m.previewShot.forget(id); return "", ctx.Err()
	case <-t.C:
		m.previewShot.forget(id); return "", errors.New("screenshot timeout")
	case res = <-ch:
	}
	if res.Err != "" { return "", errors.New(res.Err) }
	raw, err := decodePNGDataURL(res.DataURL)
	if err != nil { return "", err }
	if len(raw) > previewShotMaxBytes { return "", fmt.Errorf("screenshot too large: %d", len(raw)) }
	dir := filepath.Join(ws, ".artifacts", "shots")
	if err := os.MkdirAll(dir, 0o700); err != nil { return "", err }
	path := filepath.Join(dir, id+".png")
	if err := os.WriteFile(path, raw, 0o600); err != nil { return "", err }
	sweepShots(dir, time.Hour)
	return path, nil
}

func decodePNGDataURL(s string) ([]byte, error) {
	const p = "data:image/png;base64,"
	if !strings.HasPrefix(s, p) { return nil, errors.New("not a png data URL") }
	return base64.StdEncoding.DecodeString(s[len(p):])
}

// sweepShots 删掉 1 小时前的截图：截图是临时证据，不是产物。
func sweepShots(dir string, ttl time.Duration) {
	entries, _ := os.ReadDir(dir)
	cutoff := time.Now().Add(-ttl)
	for _, e := range entries {
		if info, err := e.Info(); err == nil && info.ModTime().Before(cutoff) {
			_ = os.Remove(filepath.Join(dir, e.Name()))
		}
	}
}

func (m *manager) artifactCmdPreviewShotResult(c command) {
	id := str(c.Payload, "id")
	if id == "" { m.respCode(c, false, "id 为空", codeArtifactBadRequest, nil); return }
	delivered := m.previewShot.deliver(id, previewShotResult{
		DataURL: str(c.Payload, "data_url"),
		Width:   intNum(c.Payload, "width", 0),
		Height:  intNum(c.Payload, "height", 0),
		Err:     str(c.Payload, "error"),
	})
	m.resp(c, true, "", map[string]any{"delivered": delivered})
}
```

### 17.8 `tools/builtin/artifact_preview_tools.go`（新增截图工具）

```go
// ArtifactDeps 增加（artifact.go）：
type CaptureResult struct {
	Path   string
	Width  int
	Height int
}
type ArtifactDeps struct {
	// ...原有字段
	Capture func(ctx context.Context, srcPath, selector string, fullPage bool) (CaptureResult, error)
}

type previewScreenshotTool struct {
	artifactTool
	s *artifactTools
}

func (s *artifactTools) previewScreenshotBase() tools.BaseTool {
	return tools.BaseTool{
		Name_: "preview_screenshot",
		Description_: "Capture the open artifact preview (or one element) as a PNG the model can SEE. " +
			"Use it after a visual edit to verify the result; do not call it for text-only changes. " +
			"selector is optional (omit = whole viewport). Returns {ok, path, width, height, bytes} and attaches the image. " +
			"Requires an open preview; otherwise PROBE_UNAVAILABLE.",
		Params_: tools.Obj(map[string]any{
			"selector":  tools.Str("CSS selector of the element to capture (optional; omit for the viewport)."),
			"full_page": tools.Map{"type": "boolean", "default": false, "description": "Capture the full scrollable page (expensive)."},
			"src_path":  tools.Str("Optional artifact tab identity (artifact:<id>[@vN]); omit for the active preview."),
		}),
		CanParallel_: true,
		ReadOnly_:    true,
	}
}

func (t *previewScreenshotTool) Call(ctx context.Context, _ string, args string) (string, error) {
	var in struct {
		Selector string `json:"selector"`
		FullPage bool   `json:"full_page"`
		SrcPath  string `json:"src_path"`
	}
	if err := json.Unmarshal([]byte(args), &in); err != nil {
		return fail(codeInvalidArg, "invalid arguments: "+err.Error()), nil
	}
	if t.s.d.Capture == nil {
		return failProbe(probeUnavailableCode, "截图通道不可用：请先在右栏打开这个产物")
	}
	res, err := t.s.d.Capture(ctx, in.SrcPath, strings.TrimSpace(in.Selector), in.FullPage)
	if err != nil {
		return failProbe(probeUnavailableCode, "截图失败："+err.Error())
	}
	data, err := os.ReadFile(res.Path)
	if err != nil {
		return failProbe("PROBE_FAILED", "截图已生成但读取失败："+err.Error())
	}
	if sink := tools.ImageSinkFrom(ctx); sink != nil {
		sink.Add(core.Content{
			Type:     core.ContentTypeImage,
			MimeType: "image/png",
			Content:  "data:image/png;base64," + base64.StdEncoding.EncodeToString(data),
		})
	}
	return ok(map[string]any{
		"path": res.Path, "width": res.Width, "height": res.Height, "bytes": len(data),
	}), nil
}
```

注册：`&previewScreenshotTool{artifactTool: artifactTool{BaseTool: s.previewScreenshotBase(), planSafe: true}, s: s}`。

`main.go` 的 `NewArtifactTools` 装配：

```go
Capture: func(ctx context.Context, srcPath, selector string, fullPage bool) (builtin.CaptureResult, error) {
	path, err := artifactShotHook(ctx, workspace, srcPath, selector, fullPage)
	if err != nil {
		return builtin.CaptureResult{}, err
	}
	return builtin.CaptureResult{Path: path}, nil
},
```

### 17.9 Electron 主进程 / preload

`desktop/app/electron/embed.ts`：

```ts
export function findEntryBySrcPath(srcPath: string): EmbedEntry | undefined {
  for (const e of views.values()) {
    if (!e.destroyed && e.srcPath === srcPath) return e
  }
  return undefined
}

export async function evaluateInEntry(
  e: EmbedEntry, expr: string, timeoutMs = 3000,
): Promise<{ ok: boolean; value?: unknown; error?: string }> {
  if (!e || e.destroyed) return { ok: false, error: 'view not found' }
  if (!expr.trim()) return { ok: false, error: 'empty expression' }
  let timer: NodeJS.Timeout | undefined
  const timeout = new Promise<never>((_, reject) => {
    timer = setTimeout(() => reject(new Error('evaluate timeout')), timeoutMs)
  })
  try {
    const value = await Promise.race([e.view.webContents.executeJavaScript(expr, true), timeout])
    return { ok: true, value }
  } catch (err) {
    return { ok: false, error: err instanceof Error ? err.message : String(err) }
  } finally {
    if (timer) clearTimeout(timer)
  }
}
```

`desktop/app/electron/main.ts`：

```ts
ipcMain.handle('artifact:evaluate', async (_e, req: { srcPath?: string; expr?: string; timeoutMs?: number }) => {
  const srcPath = String(req?.srcPath ?? '')
  if (!srcPath.startsWith('artifact:')) return { ok: false, error: 'bad srcPath' }
  const entry = findEntryBySrcPath(srcPath)
  if (!entry) return { ok: false, error: 'no matching preview view' }
  return evaluateInEntry(entry, String(req?.expr ?? ''), Number(req?.timeoutMs) || 3000)
})

ipcMain.handle('artifact:capture', async (_e, req: {
  srcPath?: string; fullPage?: boolean; rect?: { x: number; y: number; width: number; height: number }
}) => {
  const entry = findEntryBySrcPath(String(req?.srcPath ?? ''))
  if (!entry) return { ok: false, error: 'no matching preview view' }
  if (req?.fullPage) {
    // 整页：CDP captureBeyondViewport（capturePage 只能截可视区）；与 rect 互斥。
    const r = await captureEntryFullPage(entry)
    return { ok: true, ...r }
  }
  const img = await entry.view.webContents.capturePage(req?.rect)
  if (img.isEmpty()) return { ok: false, error: 'empty capture' }
  const size = img.getSize()
  const png = img.toPNG()
  return { ok: true, dataUrl: 'data:image/png;base64,' + png.toString('base64'), width: size.width, height: size.height }
})
```

`desktop/app/electron/preload.ts`：

```ts
artifactEvaluate: (req) => ipcRenderer.invoke('artifact:evaluate', req),
artifactCapture: (req) => ipcRenderer.invoke('artifact:capture', req),
```

### 17.10 渲染层：transport 与 store

`desktop/app/src/transport/types.ts`：

```ts
export interface ArtifactDesignInfo {
  mode: 'full' | 'reference' | 'none'
  reason: string
  editable: boolean
  entry: string
  type: string
  partial: boolean
  max_elements: number
}
export interface ArtifactPreviewReply {
  ok: boolean
  url?: string
  viewToken?: string
  expiresAt?: number
  version?: number
  versionId?: string
  design?: ArtifactDesignInfo
  error?: string
  code?: string
}
export interface ArtifactEvalReply { ok: boolean; value?: unknown; error?: string }
export interface ArtifactCaptureReply { ok: boolean; dataUrl?: string; width?: number; height?: number; error?: string }

// artifactPreview 入参加 session_id，返回加 versionId/design
artifactPreview(req: { workspace: string; id: string; version?: number; entry?: string; session_id?: string }): Promise<ArtifactPreviewReply>
artifactEvaluate(req: { srcPath: string; expr: string; timeoutMs?: number }): Promise<ArtifactEvalReply>
artifactCapture(req: { srcPath: string; rect?: { x: number; y: number; width: number; height: number } }): Promise<ArtifactCaptureReply>
```

`lib/artifactSelection.ts` 的字段链路：

```ts
function newRefID(): string {
  const c = globalThis.crypto as Crypto | undefined
  return `ref_${c?.randomUUID?.() ?? Math.random().toString(36).slice(2) + Date.now().toString(36)}`
}

export function chipsFromSelectionMessage(msg: unknown, fallbackVersion = 0): ArtifactChip[] {
  const p = (msg as any)?.payload
  if (!p || !Array.isArray(p.refs)) return []
  const artifactId = String(p.artifactId ?? '').trim()
  if (!artifactId) return []
  const version = Number(p.version ?? fallbackVersion) || 0
  const versionId = String(p.versionId ?? '').trim()
  const page = String(p.page ?? '').trim()
  const kind = String(p.kind ?? '').trim()
  if (kind === 'none' || p.refs.length === 0) return []
  const out: ArtifactChip[] = []
  const seen = new Set<string>()
  for (const ref of p.refs) {
    const selector = String(ref.selector ?? '').trim()
    const dataSrc = String(ref.dataSrc ?? '').trim()
    const text = String(ref.text ?? '').trim()
    const locator = selector || dataSrc || text
    if (!locator) continue
    const key = `${artifactId}:${kind}:${page}:${locator}` // page 进键（B7）
    if (seen.has(key)) continue
    seen.add(key)
    out.push({
      key,
      refId: newRefID(),
      artifactId, version, ...(versionId ? { versionId } : {}),
      ...(page ? { page } : {}),
      kind: kind || 'element',
      ...(selector ? { selector } : {}),
      ...(dataSrc ? { dataSrc } : {}),
      ...(text ? { text } : {}),
      ...(ref.outerHtml ? { outerHtml: String(ref.outerHtml) } : {}),
      ...(ref.styles && typeof ref.styles === 'object' ? { styles: ref.styles } : {}),
      label: chipLabelOf(kind, ref),
    })
  }
  return out
}

export function selectionRefPayloadOf(chips: ArtifactChip[]): Record<string, unknown>[] {
  return chips.map((c) => ({
    ref_id: c.refId,
    artifactId: c.artifactId,
    version: c.version,
    ...(c.versionId ? { versionId: c.versionId } : {}),
    kind: c.kind,
    ...(c.page ? { page: c.page } : {}),
    ...(c.selector ? { selector: c.selector } : {}),
    ...(c.dataSrc ? { dataSrc: c.dataSrc } : {}),
    ...(c.outerHtml ? { outerHtml: c.outerHtml } : {}),
    ...(c.styles ? { styles: c.styles } : {}),
    ...(c.text ? { text: c.text } : {}),
    label: c.label,
  }))
}
```

`useAppStore` 状态：

```ts
export interface ArtifactDesignState {
  capability: ArtifactDesignInfo
  wanted: boolean                    // 用户意图
  enabled: boolean                   // Inspector 已确认
  inspector: 'unknown' | 'ready' | 'blocked'
  busy: boolean
}
// state 新增
artifactDesign: Record<string, ArtifactDesignState>  // key = srcPath
lastPreviewSrcPath: Record<string, string>           // key = sessionId
focusComposerAt: number
```

`openArtifactTab` 调 `artifactPreview` 时把会话带下去：

```ts
const r = await transport.artifactPreview({
  workspace: ws, id, ...(version ? { version } : {}),
  session_id: st.activeSessionId ?? '', // 新增
})
```

`openArtifactTab` 成功后：

```ts
const info = r.design
if (info) {
  set((s) => ({ artifactDesign: { ...s.artifactDesign, [srcPath]: { capability: info, wanted: false, enabled: false, inspector: 'unknown', busy: false } } }))
}
```

动作：

```ts
toggleArtifactDesign: async (srcPath) => {
  const d = get().artifactDesign[srcPath]
  if (!d || d.capability.mode === 'none') return
  if (d.enabled) {
    await transport.artifactEvaluate({ srcPath, expr: 'window.__HAI_INSPECTOR__ && window.__HAI_INSPECTOR__.disable()' })
    set((s) => ({ artifactDesign: { ...s.artifactDesign, [srcPath]: { ...d, wanted: false, enabled: false } } }))
    return
  }
  set((s) => ({ artifactDesign: { ...s.artifactDesign, [srcPath]: { ...d, wanted: true, busy: true } } }))
  const r = await transport.artifactEvaluate({ srcPath, expr: 'window.__HAI_INSPECTOR__ && window.__HAI_INSPECTOR__.enable()' })
  if (!r.ok) {
    set((s) => ({ artifactDesign: { ...s.artifactDesign, [srcPath]: { ...d, wanted: false, busy: false, inspector: 'blocked' } } }))
    get().showToast(i18nT('artifacts.design.blocked'), 'error')
    return
  }
  // enabled 以 inspector_enabled 事件为准；500ms 没等到 → blocked
  setTimeout(() => {
    const cur = get().artifactDesign[srcPath]
    if (cur?.wanted && !cur.enabled) {
      set((s) => ({ artifactDesign: { ...s.artifactDesign, [srcPath]: { ...cur, busy: false, inspector: 'blocked' } } }))
    }
  }, 600)
},
```

事件处理前先定义（`tabs` 是渲染层的标签列表）：

```ts
function srcPathForArtifact(tabs: TabInstance[], artifactId: string, version: number): string {
  if (!artifactId) return ''
  const pinned = `artifact:${artifactId}@v${version}`
  if (tabs.some((t) => t.srcPath === pinned)) return pinned
  const latest = `artifact:${artifactId}`
  return tabs.some((t) => t.srcPath === latest) ? latest : ''
}
```

事件处理：

```ts
case 'artifact_inspector': {
  const p = raw.message?.payload ?? {}
  const srcPath = srcPathForArtifact(get().tabs, String(raw.artifact ?? p.artifactId ?? ''), Number(raw.version ?? p.version ?? 0))
  if (!srcPath) break
  const d = get().artifactDesign[srcPath]
  if (!d) break
  const type = String(raw.message?.type ?? '')
  if (type === 'inspector_ready') {
    set((s) => ({ artifactDesign: { ...s.artifactDesign, [srcPath]: { ...d, inspector: 'ready' } } }))
    if (d.wanted && !d.enabled) {
      void transport.artifactEvaluate({ srcPath, expr: 'window.__HAI_INSPECTOR__ && window.__HAI_INSPECTOR__.enable()' })
    }
  } else if (type === 'inspector_enabled') {
    set((s) => ({ artifactDesign: { ...s.artifactDesign, [srcPath]: { ...d, enabled: true, busy: false } } }))
  } else if (type === 'inspector_disabled') {
    set((s) => ({ artifactDesign: { ...s.artifactDesign, [srcPath]: { ...d, enabled: false, busy: false } } }))
  } else if (type === 'design_focus_composer') {
    set({ focusComposerAt: Date.now() })
  }
  break
}
case 'artifact_selection': {
  getState().applyArtifactSelection(
    String(raw.workspace ?? ''), raw.message, String(raw.session_id ?? ''),
  )
  break
}
case 'artifact_selection_consumed': {
  getState().consumeArtifactSelection(String(raw.session_id ?? ''), raw.items)
  break
}
case 'preview_eval_request': {
  void getState().forwardPreviewEval(raw)
  break
}
case 'preview_shot_request': {
  void getState().forwardPreviewShot(raw)
  break
}
```

`applyArtifactSelection` 加 sid 过滤：

```ts
applyArtifactSelection: (workspace, message, eventSessionId) => {
  const sid = String(eventSessionId ?? '')
  if (sid && sid !== get().activeSessionId) return // 不跨会话
  // ...原逻辑
}
```

`consumeArtifactSelection`：

```ts
consumeArtifactSelection: (sid, items) => {
  if (sid && sid !== get().activeSessionId) return
  const ids = new Set((items ?? []).map((x: any) => String(x.ref_id ?? '')))
  if (!ids.size) return
  const chips = get().artifactChips.filter((c) => !ids.has(c.refId))
  set({ artifactChips: chips })
  void get().syncArtifactChips()
}
```

`forwardPreviewEval` / `forwardPreviewShot`：

```ts
forwardPreviewEval: async (ev) => {
  const r = await transport.artifactEvaluate({ srcPath: String(ev.src_path ?? ''), expr: String(ev.expr ?? '') })
  send({ type: 'artifact_cmd_preview_eval_result', payload: { id: ev.id, ...(r.ok ? { value: r.value } : { error: r.error ?? 'evaluate failed' }) } })
},
forwardPreviewShot: async (ev) => {
  const srcPath = String(ev.src_path ?? '')
  let rect: { x: number; y: number; width: number; height: number } | undefined
  if (ev.selector) {
    const q = JSON.stringify(String(ev.selector))
    const rr = await transport.artifactEvaluate({ srcPath, expr: `(function(){var e=document.querySelector(${q});if(!e)return null;var r=e.getBoundingClientRect();return {x:r.left,y:r.top,width:r.width,height:r.height}})()` })
    if (rr.ok && rr.value && typeof rr.value === 'object') rect = rr.value as any
  }
  const r = await transport.artifactCapture({ srcPath, ...(rect ? { rect } : {}) })
  send({ type: 'artifact_cmd_preview_shot_result', payload: { id: ev.id, ...(r.ok ? { data_url: r.dataUrl, width: r.width, height: r.height } : { error: r.error ?? 'capture failed' }) } })
},
```

`rebaseArtifactChips`（发布后）：

```ts
rebaseArtifactChips: async (artifactId, version, versionId) => {
  const chips = get().artifactChips
  if (!chips.length) return
  const tab = get().tabs.find((t) => t.srcPath === `artifact:${artifactId}`)
  if (!tab?.srcPath) return // 钉住版本的标签不自动升版
  const gone: Record<string, boolean> = {}
  const next = await Promise.all(chips.map(async (c) => {
    if (c.artifactId !== artifactId || !c.selector) return c
    const q = JSON.stringify(c.selector)
    const r = await transport.artifactEvaluate({ srcPath: tab.srcPath, expr: `window.__HAI_INSPECTOR__ ? window.__HAI_INSPECTOR__.selectBySelector(${q}) : false` })
    if (r.ok && r.value === true) return { ...c, version, versionId }
    gone[c.key] = true
    return c
  }))
  set({ artifactChips: next, artifactChipGone: gone })
  void get().syncArtifactChips()
}
```

### 17.11 渲染层 UI：WebTab / Composer

`WebTab.tsx`：

```tsx
const isArtifact = !!artifactIdOfSrc(tab.srcPath)
const design = useAppStore((s) => (tab.srcPath ? s.artifactDesign[tab.srcPath] : undefined))
const toggleDesign = useAppStore((s) => s.toggleArtifactDesign)

{nativeViewMode && isArtifact && (
  <div className="artifact-toolbar">
    <span className="at-kind">{design?.capability.type ?? 'html'}</span>
    <span className="at-ver">v{versionLabel}</span>{/* 从 artifactViewMeta[srcPath].version 取 */}
    <button
      className={`bt-nav at-design ${design?.enabled ? 'on' : ''}`}
      aria-pressed={!!design?.enabled}
      disabled={!design || design.capability.mode === 'none' || design.busy}
      title={!design ? '' : i18nT(`artifacts.design.reason.${design.capability.reason}`)}
      onClick={() => tab.srcPath && void toggleDesign(tab.srcPath)}
    >
      {design?.busy ? '…' : i18nT('artifacts.design.toggle')}
    </button>
    <button className="bt-nav" onClick={() => void bridge?.embedReload()}>⟳</button>
    {/* 导出/更多复用现有菜单 */}
  </div>
)}
```

> 位置：放在 `.browser-shot` **之前**。原生视图的 bounds 由 `embedRectOf(shotRef)`
> 量，工具条占高度后视图自动下移，不会盖住按钮。

`Composer.tsx` 快捷动作：

```tsx
const quick = [
  ['artifacts.design.quick.text', '把选中元素的文案改为：'],
  ['artifacts.design.quick.color', '把选中元素的颜色改为：'],
  ['artifacts.design.quick.spacing', '调整选中元素的间距：'],
  ['artifacts.design.quick.font', '调整选中元素的字号：'],
  ['artifacts.design.quick.layout', '调整选中元素的布局：'],
  ['artifacts.design.quick.explain', '解释这个元素的作用和样式来源：'],
] as const

{artifactChips.length > 0 && (
  <div className="artifact-quick">
    {quick.map(([key, text]) => (
      <button key={key} onClick={() => { setText((prev) => prev || text); textareaRef.current?.focus() }}>
        {i18nT(key)}
      </button>
    ))}
  </div>
)}
```

`focusComposerAt` effect：

```tsx
const focusAt = useAppStore((s) => s.focusComposerAt)
useEffect(() => { if (focusAt) textareaRef.current?.focus() }, [focusAt])
```

### 17.12 `artifacts/inspector.js`（改造）

```js
var DESIGN_MAX = 8;

var cfg = window.__HAI_ARTIFACT__ || {};
// 新增：版本哈希在 readOwnScript 里读（那里才有 document.currentScript）：
//   if (!cfg.versionId) cfg.versionId = s.dataset.versionId || '';

var state = { enabled: false, design: false, selected: [], /* ... */ };

function setDesign(on) {
  state.design = !!on;
  if (on) { setEnabled(true); showPill(); } else { hidePill(); }
}

function showPill() {
  var host = overlayHost();           // 现有 Shadow DOM 宿主
  var el = host.shadowRoot.getElementById('hai-design-pill');
  if (!el) {
    el = document.createElement('div');
    el.id = 'hai-design-pill';
    el.setAttribute('aria-live', 'polite');
    el.style.cssText = 'position:fixed;left:50%;bottom:16px;transform:translateX(-50%);' +
      'background:#111;color:#fff;font:12px/1.6 system-ui;padding:6px 12px;border-radius:999px;' +
      'z-index:2147483647;pointer-events:none;white-space:nowrap';
    host.shadowRoot.appendChild(el);
  }
  el.textContent = state.selected.length
    ? '设计模式 · 已选 ' + state.selected.length + ' 个 · Esc 清空'
    : '设计模式 · 点击选择元素 · Esc 退出';
  el.style.display = 'block';
}

function styleSnapshot(el) {
  var keys = ['font-size','font-weight','color','background-color','margin','padding',
              'border-radius','line-height','display','gap','max-width','text-align'];
  var cs = window.getComputedStyle(el), out = {};
  for (var i = 0; i < keys.length; i++) {
    var v = cs.getPropertyValue(keys[i]);
    if (v) out[keys[i]] = v.length > 64 ? v.slice(0, 64) + '…' : v;
  }
  return out;
}

function elementRef(el, leaf) {
  var text = clipText(el.textContent);
  var html = clipHTML(el.outerHTML);
  return {
    kind: 'element',
    page: cfg.srcBase || '',
    selector: cssPath(el),
    tag: (el.tagName || '').toLowerCase(),
    dataSrc: el.getAttribute ? el.getAttribute('data-src') || '' : '',
    dataNid: el.getAttribute ? el.getAttribute('data-nid') || '' : '',
    text: text.text,
    textTruncated: text.truncated,
    outerHtml: html.html,
    htmlTruncated: html.truncated,
    rect: rectOf(el),
    styles: styleSnapshot(el),
    artifactId: cfg.artifactId || '',
    version: cfg.version || 0
  };
}

function reportSelection(kind, refs, extra) {
  if (state.design && refs.length > DESIGN_MAX) {
    send('selection_rejected', {
      reason: 'too_many', count: refs.length, limit: DESIGN_MAX,
      artifactId: cfg.artifactId || '', version: cfg.version || 0
    });
    return;
  }
  // ...原节流逻辑
  var payload = {
    artifactId: cfg.artifactId || '',
    version: cfg.version || 0,
    versionId: cfg.versionId || '',
    kind: kind,
    refs: refs,
    viewport: { w: window.innerWidth, h: window.innerHeight, dpr: window.devicePixelRatio || 1 },
    theme: window.matchMedia && window.matchMedia('(prefers-color-scheme: dark)').matches ? 'dark' : 'light',
    text: extra && extra.text
  };
  send('selection_changed', payload);
  showPill();
}

function selectBySelector(sel) {
  var el = null;
  try { el = document.querySelector(sel); } catch (e) { return false; }
  if (!el) return false;
  state.selected = [el];
  drawSelection();
  showPill();
  return true;
}

window.__HAI_INSPECTOR__ = {
  enable: function () { setEnabled(true); },
  disable: function () { setEnabled(false); },
  setDesign: setDesign,
  isEnabled: function () { return state.enabled; },
  isDesign: function () { return state.design; },
  selectBySelector: selectBySelector,
  clear: clearSelection,
  artifact: cfg,
  version: PROTOCOL_VERSION
};

window.addEventListener('message', function (ev) {
  var d = ev.data;
  if (!d || typeof d.type !== 'string') return;
  switch (d.type) {
    case 'inspector_enable': setEnabled(true); send('inspector_enabled', basePayload()); break;
    case 'inspector_disable': setEnabled(false); send('inspector_disabled', basePayload()); break;
    case 'design_enable': setDesign(true); send('inspector_enabled', basePayload()); break;
    case 'design_disable': setDesign(false); send('inspector_disabled', basePayload()); break;
    // highlight / clear 不变
  }
});
```

### 17.13 i18n 键

```ts
// zh
'artifacts.design.toggle': '设计',
'artifacts.design.on': '设计模式已开启',
'artifacts.design.blocked': '页面禁止注入选择器（CSP），无法进入设计模式',
'artifacts.design.reason.HTML_OK': '可选中元素并精确修改源码',
'artifacts.design.reason.HTML_PARTIAL': '页面过大或含 frameset：可选中，但没有源码行号',
'artifacts.design.reason.INSPECTOR_BLOCKED': '页面禁止脚本注入',
'artifacts.design.reason.SVG_OK': 'SVG 页面：可选中元素并精确修改源码',
'artifacts.design.reason.SVG_PARTIAL': 'SVG 过大：可选中，但没有源码行号',
'artifacts.design.reason.MARKDOWN_UNRENDERED': 'Markdown 尚未渲染',
'artifacts.design.reason.PDF_VIEWER': 'PDF 由浏览器内建查看器渲染，无法选中',
'artifacts.design.reason.IMAGE_DOCUMENT': '图片只能区域标注（二期）',
'artifacts.design.reason.REACT_NO_BUILD': 'React 产物没有构建预览',
'artifacts.design.reason.NOT_A_PAGE': '入口不是网页',
'artifacts.design.reason.DESIGN_CANVAS_DEFERRED': 'Design 画布尚未实现',
'artifacts.design.reason.SLIDES_DEFERRED': 'Slides 尚未实现',
'artifacts.design.quick.text': '改文案',
'artifacts.design.quick.color': '换颜色',
'artifacts.design.quick.spacing': '调间距',
'artifacts.design.quick.font': '改字号',
'artifacts.design.quick.layout': '换布局',
'artifacts.design.quick.explain': '解释元素',
'artifacts.design.chip.page': '{page}:{line}',
'artifacts.design.stale.version': '这一版已被回收',
'artifacts.design.stale.element': '这个元素在当前版本里找不到了',
'artifacts.design.privacy.hint': '选中内容（HTML、样式、源码片段）会随消息发送给模型',
```

### 17.14 测试骨架

```go
func TestDesignCapabilityMatrix(t *testing.T) {
	cases := []struct {
		name    string
		typ     string
		entry   string
		partial bool
		mode    DesignMode
		reason  DesignReason
	}{
		{"html full", TypeHTML, "index.html", false, DesignFull, ReasonHTMLOK},
		{"html partial", TypeHTML, "index.html", true, DesignReference, ReasonHTMLPartial},
		{"svg full", TypeSVG, "logo.svg", false, DesignFull, ReasonSVGOK},
		{"svg partial", TypeSVG, "logo.svg", true, DesignReference, ReasonSVGPartial},
		{"markdown", TypeMarkdown, "README.md", false, DesignNone, ReasonMarkdownUnrendered},
		{"pdf", TypePDF, "doc.pdf", false, DesignNone, ReasonPDFViewer},
		{"image as html", TypeHTML, "shot.png", false, DesignNone, ReasonImageDocument},
		{"react", TypeReact, "App.tsx", false, DesignNone, ReasonReactNoBuild},
		{"css entry", TypeHTML, "style.css", false, DesignNone, ReasonNotAPage},
		{"design", TypeDesign, "boards/a.html", false, DesignNone, ReasonCanvasDeferred},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := DesignCapability(Artifact{Type: tc.typ}, ArtifactVersion{Entry: tc.entry}, tc.partial)
			if got.Mode != tc.mode || got.Reason != tc.reason {
				t.Fatalf("got %s/%s, want %s/%s", got.Mode, got.Reason, tc.mode, tc.reason)
			}
		})
	}
}

func TestSelectionDedupKeyIncludesPage(t *testing.T) {
	a := SelectionRef{Artifact: "art_1", Kind: "element", Payload: json.RawMessage(`{"page":"a.html","selector":"h1"}`)}
	b := SelectionRef{Artifact: "art_1", Kind: "element", Payload: json.RawMessage(`{"page":"b.html","selector":"h1"}`)}
	if a.DedupKey() == b.DedupKey() {
		t.Fatal("不同页面的同名 selector 不能撞键")
	}
}

func TestStripInjectedAttrsOnlyRemovesDataSrc(t *testing.T) {
	in := `<h1 class="x" data-src="a.html:1:2" data-nid="n_1">Hi</h1>`
	got := StripInjectedAttrs(in)
	if strings.Contains(got, "data-src") || !strings.Contains(got, `data-nid="n_1"`) || !strings.Contains(got, `class="x"`) {
		t.Fatalf("unexpected: %s", got)
	}
}
```

Electron 原生 e2e（D1，**不用 Playwright**）：

```js
// e2e/native/artifact_design_e2e.cjs —— 主进程就是测试进程，直接拿 webContents。
const btn = await evalIn(win.webContents, `(() => {
  const b = document.querySelector('.at-design')
  const r = b.getBoundingClientRect()
  return { x: r.left + r.width / 2, y: r.top + r.height / 2 }
})()`)
win.webContents.sendInputEvent({ type: 'mouseDown', x: btn.x, y: btn.y, button: 'left', clickCount: 1 })
win.webContents.sendInputEvent({ type: 'mouseUp', x: btn.x, y: btn.y, button: 'left', clickCount: 1 })

const view = webContents.getAllWebContents().find((w) => /^http:\/\/127\.0\.0\.1:/.test(w.getURL()))
const h1 = await evalIn(view, `(() => {
  const r = document.querySelector('h1').getBoundingClientRect()
  return { x: r.left + r.width / 2, y: r.top + r.height / 2 }
})()`)
view.focus()
view.sendInputEvent({ type: 'mouseDown', x: h1.x, y: h1.y, button: 'left', clickCount: 1 })
view.sendInputEvent({ type: 'mouseUp', x: h1.x, y: h1.y, button: 'left', clickCount: 1 })
// 断言：宿主 [data-artifact-chip] 出现，title 带 `artifacts/…/index.html:15`
```

---

## 18. 状态所有权、不变量与隐私边界

> 这一节回答两个问题：**每个状态谁说了算**、**哪些数据会离开本机**。
> 设计评审时先看这两张表；实现时任何新字段都要能填进其中一行。

### 18.1 状态所有权（source of truth）

| 状态 | 唯一事实源 | 镜像/缓存 | 生命周期 | 失效/清理 | 用户可见信号 |
|---|---|---|---|---|---|
| 产物版本 `latest` / `Files` | `artifacts.Store` | 前端 `artifacts.items` | 持久 | GC/删除 | 版本号、过期横幅 |
| 标签钉住版本 | 渲染层 `tab.srcPath` | — | 标签存活期 | 关标签 | 标题 `vN` |
| 设计模式「想开」`wanted` | 渲染层 `artifactDesign[srcPath].wanted` | — | 标签存活期 | 关标签/退出 | 按钮 `aria-pressed` |
| Inspector 已启用 `enabled` | **页面** `state.enabled` | 渲染层 `artifactDesign[].enabled` | 文档存活期 | reload 清零 | 页内胶囊、按钮态 |
| Inspector 握手 `inspector` | 页面 `inspector_ready` 事件 | 渲染层 `inspector` | 文档存活期 | reload → `unknown` | 置灰 + 原因 |
| 能力 `capability` | bridge `DesignCapability` | 渲染层 `artifactDesign[].capability` | 一次打开 | 新版本/新预览 | 按钮置灰 + `reason` |
| 页面选区 | 页面 `state.selected` | 渲染层 chips | 文档存活期 | reload/清空 | 高亮 + chip |
| chip 列表 | 渲染层 `artifactChips` | — | 会话活跃期 | consumed/删除/切会话 | chip 条 |
| 引用表 refs | bridge `SelectionStore` | — | 进程内存 | consumed/AgentEnd/删会话 | 无（仅日志 id） |
| `Sent` | bridge `SelectionRef.Sent` | 渲染层不镜像 | 到 AgentEnd | `ClearSent` | `consumed` 事件 |
| 写守卫 | `artifacts.Guard`（按 sid） | `guard.Active(sid)` | run | AgentEnd | 工具拒绝原因 |
| 版本 pin | store 的 `pin` 标记文件 | — | 到 AgentEnd | `unpinSelectionRefs` | 无 |
| eval 请求 | bridge `previewEvalHub` | — | ≤5s | 超时/回包 | 工具错误码 |
| 截图请求 | bridge `previewShotHub` | — | ≤8s | 超时/回包 | 工具错误码 |
| 截图文件 | `<ws>/.artifacts/shots/` | — | 1h | `sweepShots` | 工具返回 path |
| 「当前预览视图」 | 渲染层 `lastPreviewSrcPath[sid]` | — | 会话 | 切会话/关标签 | 工具 `PROBE_UNAVAILABLE` |
| 会话归属 | `previewView.sid` | 事件 `session_id` | 视图 | 关标签 | 事件被丢弃时无 UI |

**四条所有权纪律**：

1. **页面状态不由渲染层伪造**：`enabled` 必须等 `inspector_enabled`；渲染层只能记 `wanted`。
2. **引用表不由页面直接写**：页面只 POST 事件；引用表的唯一写点是 `artifact_cmd_selection`。
3. **版本事实不由前端推断**：`versionId`/`Files`/`partial` 都从 bridge 返回；前端不猜。
4. **截图不由页面生成**：页面只能提供 rect；像素由 Electron `capturePage` 产生。

### 18.2 不变量（实现与测试都按这个查）

| # | 不变量 | 违反时的表现 | 守卫 |
|---|---|---|---|
| I1 | `enabled ⇒ inspector === 'ready'` | 按钮亮着但点不到元素 | 状态机只认事件 |
| I2 | chip 存在 ⇒ 引用表有同键未发送引用（IPC 在途 <1s 除外） | 幽灵 chip / 空注入 | 全量 `replace` |
| I3 | `consumed` 只在 `MarkSent` 之后发 | chip 提前消失 | `markSelectionSent` 单点 |
| I4 | 守卫只收窄；run 中不因删 chip 释放 | 模型获得额外写权限 | §6.10.1 |
| I5 | 未发送引用删除即 unpin；已发送引用 run 结束才 unpin | 版本被提前回收 | §6.10.2 |
| I6 | `<selection version_id>` 永不为空（缺失填 `unavailable`） | 模型无法判断版本 | `renderSelectionRef` |
| I7 | HTML 引用的 `page` 永不为空（缺失填入口） | 多页去重撞键 | `normalizeSelectionRef` |
| I8 | 选区消息类型是闭集；未知类型 400 | 页面伪造事件 | `readSelection` |
| I9 | 能力 `none` 时绝不发 `enable` | 用户点了没反应 | `toggleArtifactDesign` |
| I10 | 设计状态按 `(srcPath, sid)` 分域，不用全局 bool | 两个标签互相点亮 | store 键 |
| I11 | 截图只在 `.artifacts/shots/`，≤1MB，0600 | 隐私/磁盘泄漏 | `shotInPreview` |
| I12 | 所有 eval/shot 请求最终有回包或超时 | 工具挂死 | hub + timeout |
| I13 | 跨会话/跨工作区的选区事件不落到当前 chip | 改错上下文 | sid/wsKey 过滤 |
| I14 | 每个用户可见失败都有 `code` + i18n 文案 | 静默失败 | 错误码表 |

### 18.3 禁止的隐式状态（评审清单）

下面每一条都是「看起来没问题，实际在说谎」，实现时不允许出现：

| 隐式状态 | 为什么危险 | 显式替代 |
|---|---|---|
| 「发过 enable 就当已启用」 | CSP/页面重载后根本没装 | 等 `inspector_enabled`；超时 → `blocked` |
| 「chip 还在就是还引用着」 | `Sent` 后引用表已不 pending | `consumed` 事件 + 全量 replace |
| 「选区是全局的」 | A 会话选中，B 会话发送 | `session_id` 绑定 |
| 「空 refs 是错误」 | 用户删光 chip 无法表达 | `replace:true + refs:[]` → `cleared:true` |
| 「version_id 空着没关系」 | 模型不知道改的是哪版 | 填 `unavailable` 或从 manifest 补 |
| 「当前视图 = 当前激活标签」 | 用户在看网页，模型改了别的产物 | `lastPreviewSrcPath[sid]` |
| 「截图放临时目录就行」 | 工具读不到 / 泄漏 | `.artifacts/shots/` + TTL |
| 「能力默认 full」 | PDF/React 点了才报错 | `DesignCapability` 先判 |
| 「删了 chip 就该释放守卫」 | run 中扩大写权限 | 单调守卫 |
| 「页面自报 artifactId 可信」 | 页面脚本可伪造 | 以视图 Cookie/URL 为准 |
| 「旧客户端没有 ref_id 也能删 chip」 | 事件对不上 | 回 `key` 兜底 |

### 18.4 隐私与数据边界

#### 18.4.1 数据分级

| 级别 | 数据 | 默认去向 |
|---|---|---|
| P0 公共 | 产物 id、版本号、页面路径（工作区相对） | 可进日志/事件 |
| P1 页面内容 | `outer_html`、文案、样式 | 选中后随消息发给模型 |
| P2 源码 | `<source>` 的 line±3 行 | 选中后随消息发给模型 |
| P3 截图 | 预览页/元素像素 | **只在工具调用时**发给模型；落盘 1h |
| 机密 | Cookie/视图令牌/工作区绝对路径/其他会话 | **永不**发给模型、永不进日志 |

#### 18.4.2 谁会看到什么

| 数据 | 页面 | 渲染层 | bridge | 模型 provider | 磁盘 |
|---|---|---|---|---|---|
| 选区 DOM/文案 | ✅ 产生 | ✅ chip | ✅ 引用表 | ✅ `<selection><dom>` | ❌（仅内存） |
| 源码窗口 | ❌ | ❌ | ✅ 读版本库 | ✅ `<source>` | ❌（仅 prompt） |
| computed styles | ✅ 产生 | ✅ chip | ✅ 引用表 | ✅ `<styles>` | ❌ |
| 截图 | ✅ 被截 | 转发 | 落盘 | ✅ 工具图片块 | ✅ 1h |
| 视图 Cookie | ✅ 持有 | ❌ | ✅ 校验 | ❌ | 浏览器内存 |
| 工作区绝对路径 | ❌ | ✅ | ✅ | ❌（`page` 是相对路径） | ❌ |

#### 18.4.3 脱敏规则（实现时必须做）

1. `input[type="password"]`：`outer_html` 里的 `value` 替换为 `•••`，`text` 置空，
   `<selection>` 加 `redacted="password"`。
2. `input/textarea/select` 的 **当前值**不取：只取 `tag/selector/label`；用户要改的是
   样式/文案，不是把表单里的秘密发给模型。
3. 页面里的 `<script>`/`<style>` 内容不随 `outer_html` 发送（`outerHTML` 只到元素边界；
   若选中 `<body>`，Inspector 需把 `script/style` 子树剔除后再截断）。
4. 截图只截**视图矩形**，不截桌面/其他窗口；`capturePage` 的边界就是视图。
5. 日志只记 `artifact/version/ref_id`，不记 payload、源码、selector 全文。

#### 18.4.4 保留与删除

| 数据 | 保留 | 删除点 |
|---|---|---|
| 选区引用 | 会话内存，到 AgentEnd | `ClearSent` / 删会话 / 清空 replace |
| chips | 渲染层内存，到 consumed/切会话 | `consumeArtifactSelection` |
| 截图 | 1 小时 | `sweepShots`；宿主关闭 |
| 视图 Cookie | 浏览器会话 | 关标签/关应用 |
| eval/shot 在途 | ≤5s/8s | 超时 `forget` |
| `<source>` | 不落盘 | 只存在于 prompt 与消息历史（由会话历史策略管理） |

#### 18.4.5 用户告知

- chip tooltip 固定一句：**「选中内容（HTML、样式、源码片段）会随消息发送给模型」**。
- 第一次进入设计模式时，页内胶囊显示一次 `内容会随消息发送给模型`（3s 后回到操作提示）。
- 截图工具的描述里写明「会把画面发给模型」；模型不应在纯文本改动时调用。
- 导出与 handoff **不包含** `<selection>`、`<source>`、截图、Cookie。

---

## 19. D0 实施记录（2026-11-20，已落地）

D0 的 5 条流全部合并，E 流评审修复后三包测试与两套 tsc 全绿。

| 流 | commit | 主要交付 |
|---|---|---|
| A | `c982226` | `artifacts/design.go`；selection 4KB/子预算/含 page 去重；`PreviewIdentity`/`data-version-id`；`InjectionPartial`；`StripInjectedAttrs`；inspector 设计模式 |
| C | `ca41f05` | `artifact:evaluate` / `artifact:capture` IPC；embed 按 srcPath 查视图；transport 契约 |
| D | `68ef8f8` | `artifactDesign` 状态机；产物工具条；chip 字段链路；快捷动作；i18n |
| B | `82833cc` | 宿主 sid 绑定；消息闭集；preview design/versionId；payload 白名单；`<source>` 富化；consumed；截图 hub；`preview_screenshot` |
| E | `65c5b70` | 3 P0 + D0 前必修 P1；`test-artifact-design` 20 项；Go 选区单测 |

### 19.1 实际实现 vs §17 代码骨架的差异

1. **`expiresAt` 用 RFC3339**（不是骨架里的 Unix 秒）：C 流 transport 既有类型是 string，生产以 string 为准。
2. **`openSIDs`**：`Open()` 的视图令牌到不了浏览器，浏览器 Cookie 由 `serveArtifact` 新签；宿主用 `id|version|sig|exp` 把首跳 sid 传给下发 Cookie 的视图。这是 §17.5「Cookie 反查 sid」能成立的前提，骨架漏了。
3. **`shotInPreview` 返回 `(path,w,h,error)`**：工具承诺 `{width,height}`，只返回 path 会恒为 0；宽高从 PNG IHDR 读。
4. **`selection.go` 多了 `DropUnsent`**：replace/空 replace 都只删未发送引用，`Sent` 留到 AgentEnd；否则 pin 泄漏（骨架的 `ClearSession` 会连 Sent 一起删）。
5. **`selectBySelector(sel, silent)` / `selectBySelectors(list, silent)`**：rebase 用 silent 只点亮不上报；逐条调用只会留最后一个高亮，多选恢复最后必须再批量点亮一次。
6. **rebase 同步一次全量 replace**：更新 chip 的 version/versionId 后必须让 bridge 的引用表对齐；E 的测试先写成「零同步」，实现后改为「恰好一次且是当前 chips 全量」。
7. **`full_page` D0 明确不支持，D1 已实现**：D0 渲染层对 `full_page=true` 回 `UNSUPPORTED`（不静默截可视区）；D1 改为主进程 CDP `Page.captureScreenshot` + `captureBeyondViewport`，`fullPage` 与 `rect` 互斥。
8. **能力矩阵**：D0 时 SVG/PDF/图片/React/Markdown 一律 `none`；D1 起 SVG 由 HTML 壳进入 `full`（partial → `reference`），PDF/图片/React/Markdown 仍 `none`（见 §3.2 修正）。

### 19.2 E 流修复的 P0/P1（评审证据）

| 级别 | 问题 | 修法 |
|---|---|---|
| P0 | Inspector 的 `enable()/setDesign()` 不发 `inspector_enabled` → 600ms 后误报 blocked | 句柄与消息共用 `enableRef/disableRef`，每条路径各发一次 |
| P0 | 开关调 `enable()/disable()` 而非 `setDesign()` → 胶囊/styles/8 上限不生效、退出不彻底 | store 改用 `setDesign(true/false)` |
| P0 | `artifact_cmd_selection` 不带 workspace → 写守卫/pin/`<source>` 静默失效 | store 带 workspace；transport/main 原样转发 |
| P1 | blocked 后 `wanted` 仍 true；Esc 只翻 enabled | 500ms 兜底清 wanted；`design_disabled`/`inspector_disabled` 清 wanted/enabled/busy |
| P1 | `openArtifactTab` 唤醒重置 wanted | 合并已有条目，只重置 inspector/enabled/busy |
| P1 | consumed 后同步空列表 → Sent 被删、pin 泄漏 | D 侧不同步空列表；B 侧 `DropUnsent` 保留 Sent |
| P1 | chip 丢 dataNid/rect/viewport/theme；region 发不出去 | 字段补齐，locator 优先级与 Go 对齐 |
| P1 | 密码/表单值/script/style 随 outerHtml 外发 | `scrubChildClone`：密码值 `•••` + `redacted`；去 script/style/link；表单当前值不取 |
| P1 | 设计态只按 srcPath，跨会话串台 | `(srcPath,sid)` 分域；evaluate/capture 带 sid 找视图 |
| P1 | rebase 用非 silent 上报，覆盖 chip；逐条点亮只留最后一个高亮 | `selectBySelector(sel,true)`；末尾 `selectBySelectors(alive,true)` 批量点亮 |
| P1 | toolbar 折叠后原生视图不重算；无样式 | `toolbarHidden` 进 deps；补 `.artifact-*` 最小 CSS；aria-label 修正 |
| **P0（D1 e2e 发现）** | `syncWebTabs` 丢掉 target 的 `srcPath` → 产物标签被当普通网页，设计按钮根本不渲染 | 同步时把 `srcPath` 落到标签；同值不产生新对象（no-churn）；`test-right-panel-tabs` L16–L18 锁定 |

### 19.3 验证矩阵（D0 完成判据）

| 判据 | 证据 |
|---|---|
| HTML 产物可选元素并生成 chip | `test:artifact-design` 20 项；前端 `artifactSelection` 26 项；**Electron 原生 e2e 真鼠标点 h1 → chip** |
| chip 字段完整到 bridge | `test-artifact-selection` 断言 `page/dataSrc/versionId/styles/rect/viewport/theme` |
| 注入块含源码定位且剥离注入属性 | `TestSelectionInjectionCarriesSource` |
| 编辑走 `artifact_edit(base_version)` | 既有 `artifact_edit` 测试；E 未改写入路径 |
| 会话/视图不串台 | `test-artifact-design` 的 sid 用例；`findEntryBySrcPath(srcPath,sid)` |
| 隐私边界 | inspector `redacted=password`；`<dom>` 去 data-src；截图 0600/1h |
| 失败可见 | blocked/stale/send_failed 三态；500ms 兜底；toast |

### 19.4 未闭环（D1 输入）

- ~~Playwright 浏览器侧选区 e2e 未完成~~：已改为 **Electron 原生 e2e**（`e2e/native/artifact_design_e2e.cjs`），2026-11-21 真机通过；不再引入 Playwright。
- ~~真机截图~~：`artifact:capture` 的元素裁切/整视图/full_page 已由 Electron 原生 e2e 真机跑通；Retina 物理像素与 CDP 整页输出均有断言。
- ~~SVG HTML 壳~~：D1 已落地（`artifacts/svg.go`；`TestPreviewHostSVGShell`）。
- ~~多选恢复高亮~~：已在 D1 落地（`selectBySelectors`，见 §19.5）。
- **Design type/画布（§17）**：D3，不在 D0。

### 19.5 D1 闭环：Electron 原生选区 e2e 与精度项（2026-11-21）

**结论：D1 的验收项已全部闭环；过程中发现并修掉一个 D0 评审漏掉的 P0 与一个 1s 节流 P1。**

- 脚本：`desktop/app/e2e/native/artifact_design_e2e.cjs`，命令 `npm run e2e:artifact-design:native`。
- 为什么不用 Playwright：Electron 主进程自带 `webContents.sendInputEvent`，事件从 Chromium
  输入管线进入页面，与用户点击同一条路；Playwright 的 `_electron` 最后仍要 `evaluate`
  派发 DOM 事件，反而更远。仓库里既有的 `e2e/*.mjs` 是 Playwright，**这条不沿用**。
- 覆盖：临时 HOME + 临时工作区种一个已发布 HTML 产物 → 真应用 → 新建会话 → 产物页
  点卡片 → 真鼠标点「设计」→ 等 `inspector_enabled` → 在 `WebContentsView` 里真鼠标点
  `<h1>` → 断言宿主 chip 的 `artifactId` 与 `title`（`artifacts/e2e/index.html:15`）→
  跑 Go 侧 `TestSelectionInjectionCarriesSource` 断言发送正文的 `<selection data_src>`。
- 证据：`✅ 产物设计模式 e2e：全部通过`（2026-11-21，本机 Electron 33，24 项断言）。
- 同轮补上**面包屑/↑↓ 层级导航**：左上角面包屑（Shadow DOM，祖先段可点）+ ↑/↓
  父级/子级移动；e2e 用真键盘事件 `ArrowUp/ArrowDown` 断言 chip 从 `h1 #hero` 切到
  `main` 再回来，再用真鼠标点面包屑祖先段回到 `main`。
- 同轮补上**多选恢复高亮**：`selectBySelectors(list, silent)` 一次点亮全部命中项；
  `rebaseArtifactChips` 在逐条判定版本后补一次批量点亮（逐条只会留最后一个描边），
  e2e 断言 `['h1','p']` 命中两条且 `selectedCount=2`。
- 同轮补上 **SVG HTML 壳**：`artifacts.SVGPreviewShell` 先给 SVG 源注入 `data-src`
  （行列仍按原 SVG 文件），再内联进最小 HTML；`preview_host` 对 `.svg` 入口回
  `text/html` + Inspector。`TestSVGPreviewShell*` 与 `TestPreviewHostSVGShell` 锁定
  “第 2 行的 rect 仍是第 2 行”；partial（>2MB）只包壳、能力降 reference。
- 同轮修掉一个 1s 节流的 P1：宿主原本把窗口内后续选区**直接丢**，↑/↓ 后 chip 永远停在
  旧元素；改为尾沿合并（窗口内只留最后一条，窗口结束补发）。
- 同轮补上**真机 `capturePage`**：元素裁切与整视图截图都非空、PNG 魔数正确。Retina 上
  `capturePage` 的 `getSize()` 是物理像素（781×49 DIP → 1562×98），而
  `NativeImage.getScaleFactors()` 仍回 `[1]`；`preview_shot.go` 从 PNG IHDR 读尺寸，
  与工具回报同口径。`full_page` 也已真机跑通：CDP `captureBeyondViewport` 输出 877×1827，
  高于 766 的预览视口（fixture 有 1600px 内容），不再退化成可视区截图。
- 同轮修掉的 P0：`syncWebTabs` 只按视图池 key 建标签，丢了 target 的 `srcPath`；产物标签
  因此退化成普通网页（设计按钮不渲染、`artifactDesign` 找不到落点）。修法见 §19.2 末行，
  回归见 `scripts/test-right-panel-tabs.mjs` L16–L18。

D1 的验收项已全部闭环（e2e / 截图 / full_page / 面包屑 / 多选 / SVG 壳）；D2 直接操作与 D3 画布仍后置。

## 20. D2-A 直接操作实施记录（2026-11-21）

D2-A 把「选中 → 聊天里描述」扩展成「选中 → 属性面板直接改 → 新版本」，全程不经过模型。

### 20.1 交付

| 层 | 内容 |
|---|---|
| Inspector | `selectionInfo()` 读模型；`applyPreviewOps()` / `revertPreviewOps()` / `clearPreviewPatches()`；乐观补丁可逐条还原，且 `elementRef`/`selectionInfo` 走 `withPristine()`，**不会把未落盘的假象发给模型** |
| 渲染层 | `ArtifactDesignPanel`：文案 + font-size/color/background-color/margin/padding；失焦/Enter 应用；撤销/重做按钮与深度；钉住版本提示 |
| IPC / transport | `artifact:design-apply` → `artifactDesignApply` |
| Bridge | `artifact_cmd_design_apply`：`base_version` 闸 → 版本 blob 为基线 → 磁盘必须与 blob 一致 → 内存事务 apply → 临时文件+rename → `Store.Publish` → 发布事件/SSE reload |
| Go | `artifacts.ApplyDesignOps` / `ParseDataSrc` / `DesignOp`；`setText`/`setStyle`；服务端读出的 inverse；`data_src` 在新源码上重算 |
| 撤销 | 每 srcPath 一个栈（上限 20）；撤销/重做都产生**新版本**，不回退版本号；外部发布导致 `VERSION_CONFLICT` 时明确清栈 + toast |

### 20.2 行为与边界

- 钉住版本（点卡片打开的 `artifact:<id>@vN`）也能改：改完自动切到 `@vN+1`，设计态/撤销栈一起搬走，旧标签关闭；打开失败回退。
- `setText` 只支持**纯文本元素**；含子元素 → `UNSUPPORTED`（面板提前禁用）。
- 样式只写 **inline `style`**；外部 CSS / Tailwind class / 作用域规则不在 D2-A（需要 CDP matched styles，D2-B）。
- 无 `data-src` 时只回退到 `#id` / `tag#id`；其它选择器 → `OLD_STR_NOT_FOUND`。
- 改稿暂只支持**入口同目录**文件；递归闭包在 D3-A（见 §20.4）。
- 撤销栈只在内存；版本历史才是持久记录。

### 20.3 验证

| 项 | 结果 |
|---|---|
| `go build ./...` | 通过 |
| `go test ./artifacts` | 通过 |
| `go test ./desktop/bridge` | **185s 全绿** |
| 两套 `tsc --noEmit` | 0 错误 |
| `test:artifact-design` | **97 项** |
| `test:right-panel-tabs` | 241 项 |
| `test:artifact-selection` / `tab` / `export` | 26 / 30 / 18 |
| Electron 原生 e2e | **36 项**，含面板真改文案 → v2 落盘 → 撤销 → v3 源码还原 |

### 20.4 已知缺口 / D3 交接

1. 递归闭包：D2 沿用入口目录非递归；D3-A `artifacts.Closure` 落地后放开（当前编辑入口同目录之外会明确拒绝，避免静默丢文件）。
2. 规则级样式（CDP matched styles）、颜色选择器、拖拽 resize、token 下拉：D2-B / D3-B。
3. 撤销栈不持久化（重启丢失）；版本历史仍可回看。
4. 多文件 op 批处理服务端已支持，面板一次只发单元素批次。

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
