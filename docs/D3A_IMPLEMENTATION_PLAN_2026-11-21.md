# D3-A 实施计划（Design type 结构层）

> 来源：子智能体 `task-xuycfb6p` 只读分析（2026-11-21），主会话整理。
> 范围：D3-A 结构层；画布/变体（D3-B）不在本轮。

## 1. 范围

D3-A 交付：
- `Type design` 成为一等可发布类型：`boards/*.html`、递归闭包、`design.json`、`design-system.json`。
- publish 时 host 侧 stamping：`data-nid` 注册表 + 墓碑 + `kind:"stamp"` 版本 + 每版 `nidmap.json`。
- `DesignCapability(TypeDesign)` → `full`（board entry）/ `reference`（partial），board 可在现有 Design Mode 中选中。
- `design-system.json` 解析/校验/镜像 + `designsystem_get` 工具 + tokens lint L1–L6。
- design `zip` 导出；`html`/`markdown` 明确 `UNSUPPORTED`。

D3-A 不做（D3-B）：
- 多画板 iframe、平移缩放、`?canvas=1`、`kind:"board"` 标签、变体对比。
- `artifact_edit` 的 design op 协议（`setText/setStyle/move/resize/reorder`）。
- 属性面板 token 下拉、PNG 逐板导出、handoff、设计系统摘要进 system prompt。

## 2. 数据模型

磁盘布局：
```
artifacts/<name>/
  design.json
  design-system.json
  boards/
    home.html
    pricing.html
    assets/tokens.css
```

- `Artifact` 增：`Boards []Board`、`DesignSystem *DesignSystemRef`、`SourceVersionID string`。
- `ArtifactVersion` 增：`SourceVersionID string`、`Stamp *StampInfo`。
- `StampInfo{Allocated,Reused,Tombstoned int; Skipped []string; Files int}`。
- `design.json`：`{schema, default_board, boards:[{id,title,order,size:{w,h}}]}`；缺文件时从 `boards/*.html` 派生。
- `design-system.json`：`{schema, tokens:{color,spacing,radius,font,shadow,z}, components:[...]}`；token 名 `^[a-z][a-z0-9-]{0,31}$`，单值。
- 规范位置：`artifacts/<name>/design-system.json`（模型可写、进快照/导出）；store 镜像 `.artifacts/<id>/design-system.json`（版本无关、原子写、不 GC）。
- `nid.json`：版本无关注册表；每版 `v<N>/nidmap.json` 为 nid→file:line:col sidecar。

## 3. Stamping

- 字节保真：`html.Tokenizer` + `withAttr`，只追加属性，不重新序列化；不插入换行。
- 指纹：`sha256(tag + "\x00" + sorted(k=v, 去掉 data-nid) + "\x00" + structuralPath)[:16]`；structuralPath 只用同标签兄弟序号，忽略 class。
- 已有合法 `data-nid` 尊重；新 nid `n_` + 6 位 base36。
- 墓碑：同文件本次未出现的注册表 nid 标 `Deleted`，永不复用。
- 上限：单文件 2MB、2000 元素、200 文件；超限进 `StampInfo.Skipped`。
- 版本 kind：本次分配 ≥1 个 nid → `stamp`；否则 `snapshot`。幂等比较 `SourceVersionID`，不是 `VersionID`。
- Publish 顺序：内存 stamp → 写注册表 → blob → manifest → nidmap → meta → journal/L1 → 墓碑；失败不留版本，注册表预留 id 无害。
- 注册表丢失：从 Latest board blob 的 `data-nid` 重建后再分配。
- `<source>` 必须去 stamp：`StripStampedAttrs` 只去 `data-nid`；`sourceWindowFor` 在 stamp 版本上剥离，并标 `destamped="data-nid"`。

## 4. Tokens lint L1–L6

| # | 规则 | 级别 |
|---|---|---|
| L1 | 颜色字面量（`#rgb/rgba()/hsl()/命名色`） | error |
| L2 | `font-size/margin*/padding*/gap` 非 token 数值 | warn |
| L3 | `z-index` 字面量 | warn |
| L4 | 内联 `style` 属性 | warn |
| L5 | nid 缺失（stamping 跳过；定义改为 “NID_MISSING (stamp skipped)”） | error |
| L6 | `var(--x)` 不在 `design-system.json` | error |

输出：`{ok, artifact_id, version, version_id, kind, boards, counts:{error,warn}, issues:[...], truncated, tokens:{...}, warnings}`；issues 上限 200（每规则 40），空数组不是 null。

入口：`artifact_cmd_lint`（bridge，只读）、`artifact_lint` 工具、publish 响应附带 counts、`artifact_cmd_get` 附带 lint 摘要、WebTab badge。

## 5. designsystem_get

参数：`artifact_id`（必填）、`token?`、`component?`。只读 + PlanSafe。

- 无文件 → `NOT_FOUND`；解析失败 → `DESIGN_SYSTEM_INVALID`；token/component 不存在 → `TOKEN_NOT_FOUND`/`COMPONENT_NOT_FOUND`。
- 无参数 → 完整 tokens + components，2K token 预算，`truncated`。
- 注册：`NewArtifactTools` 追加；bridge 已注册 slice；mobile 默认 deny。

## 6. 导出

- design `zip`：包含 `boards/**` + `design-system.json` + 生成 `boards.json`；HTML 条目导出时剥 `data-nid`/`data-src`。
- design `html` → `UNSUPPORTED`，提示用 zip。
- markdown 保持 UNSUPPORTED。
- PNG/handoff 后置。

## 7. 文件清单

新增 Go：
`artifacts/nid.go`、`artifacts/stamp.go`、`artifacts/stamp_publish.go`、`artifacts/design_manifest.go`、`artifacts/designsystem.go`、`artifacts/lint.go`、`artifacts/closure.go`、`tools/builtin/artifact_design_tools.go`、`desktop/bridge/artifact_design_commands.go`。

新增前端/e2e：
`desktop/app/src/components/ArtifactLintBadge.tsx`、`desktop/app/scripts/test-artifact-design-lint.mjs`、`desktop/app/e2e/native/artifact_design_nid_e2e.cjs`。

修改：
`artifacts/model.go`、`store.go`、`design.go`、`htmlutil.go`、`export.go`、`export_format.go`、`tools/builtin/artifact.go`、`desktop/bridge/artifact_commands.go`、`command_registry.go`、`WebTab.tsx`、`useAppStore.ts`、`i18n.ts`、`package.json`、三份 docs。

## 8. 命令 / IPC

- 修改：`artifact_cmd_publish`（design/lint/kind）、`artifact_cmd_preview`（design.boards/canvas/board/stamp）、`artifact_cmd_get`（lint/design）。
- 新增：`artifact_cmd_lint`、`artifact_cmd_design_get`（可选）。
- 不新增事件。

## 9. 实施顺序

| 步 | 内容 | 依赖 | 人日 |
|---|---|---|---|
| S0 | `nid.go` + `stamp.go` + 测试（纯、不接线） | — | 2 |
| S1 | `Publish`→`publishWith` 重构 + `PublishStamped` + 保留策略 + `StripStampedAttrs` + de-stamp | S0 | 2.5 |
| S2 | `design_manifest.go` + `closure.go` + `ArtifactRootFor` + 4 个发布点 + capability | S1 | 2 |
| S3 | `designsystem.go` + `designsystem_get` + mirror | S2 | 1.5 |
| S4 | `lint.go` L1–L6 + 命令/工具 + 自检 | S3 | 3 |
| S5 | design zip + boards.json + strip | S2 | 1 |
| S6 | UI：board switcher + lint badge + i18n + npm test | S4 | 1.5 |
| S7 | Electron-native e2e + docs | S6 | 1.5 |

## 10. 风险 / 冲突

- **闭包两套实现**：必须抽 `artifacts.Closure`，两处发布点共用；非 design 仍 entry-dir-only。
- **`<source>` 去 stamp 忘记**：design 编辑必现 OLD_STR_NOT_FOUND；`StripStampedAttrs` 与 stamping 同 commit。
- **stamp 保留策略**：每次 design publish 都 stamp 会只剩 3 版；必须 `kind=stamp ⟺ allocated>0`。
- **幂等**：比较 `SourceVersionID`，不是 stamp 后的 `VersionID`。
- **D2-A 冲突**：`store.go` 的 `publishWith` 重构、`artifact_commands.go` switch、`design.go`/`useAppStore` 字段。D3 新命令放独立文件，共享 switch 只加一行；D2 先合并再 D3 接线。
- **设计系统位置偏差**：canonical 在 `artifacts/<name>/`，store 镜像；需文档记录。
- **L5 在 stamping 后不可达**：重定义为 “stamp skipped”。
- **boards 运行时资源**：页面资源必须在 `boards/` 下；`design-system.json` 只给工具/lint/UI。

## 11. 最小可交付切片

- **Slice 0**：`nid.go` + `stamp.go` + 测试，纯新文件、不接线。
- **Slice 1**：publishWith + PublishStamped + capability + de-stamp + closure，design board 可选中且 nid 稳定。

## 12. 待确认（主会话决定）

1. Type design capability 从 `none` 翻成 `full`：用户已要求推进 D3，按计划执行。
2. design-system canonical 放 `artifacts/<name>/` + store 镜像：按计划执行，文档记录偏差。
3. stamping 用 tokenizer 而非 DOM parse+render：按计划执行，文档记录偏差。

## 13. 进度（2026-11-21）

| 切片 | 状态 | 提交 |
|---|---|---|
| S0 stamping/nid 纯核心 | 完成 | `1e62a54` 之前 |
| S1 publishWith/PublishStamped + closure + capability + de-stamp | 完成 | `2d5fd26` |
| S2 design manifest/closure/capability | 并入 S1 | `2d5fd26` |
| S3 design-system + designsystem_get + mirror | 完成 | `9a9fcc1` |
| S5 design zip + boards.json | 完成 | `ddafaec` |
| S4 tokens lint L1–L6 | 完成 | `160344a` |
| S6a board switcher + design.json titles | 完成 | `2064620` |
| S6b lint badge | 完成 | `aa7568d` |
| S7 Electron-native e2e + docs | 完成 | `953f7b2`（e2e）/ `9ee6a27`（boards 修复） |

S7 验证（2026-11-21，真实 Electron，无 Playwright）：
- 种子：`e2e/native/seed_design` 发布两块 stamping 画板（Home/Pricing）+ design-system + 一处故意的 L1/L4。
- 命令：`GO_CODE_DESKTOP_BIN="$PWD/dist/hai-bridge" HAI_E2E_SHOTS=/tmp/hai-board-e2e npm run e2e:artifact-board:native`。
- 覆盖：真鼠标切板（菜单 → Pricing → Home）、预览页 `data-board` 跟随、属性面板源码跟随、lint 徽标 → 浮层、原生视图让位/恢复、Esc/外部点击关闭；全部通过。
- 过程中发现并修复：`electron/main.ts` 的设计能力白名单漏搬 `boards/board/canvas`，导致真实应用里切换器无数据（store 单测 mock 看不到）。已补 `9ee6a27`，e2e 覆盖整条链路。

定稿偏差：
- `design-system.json` canonical 在 `artifacts/<name>/`，store 镜像在 `.artifacts/<id>/`；§17.4 已同步。
- design zip 根是产物根，包含 `boards/**`、`design.json`、`design-system.json` 和生成的
  `boards.json`；根 `index.html` 不进入画板包。
- `designsystem_get` 的 token 值是单标量；`rgba(...)` / 字体栈里的逗号合法。
