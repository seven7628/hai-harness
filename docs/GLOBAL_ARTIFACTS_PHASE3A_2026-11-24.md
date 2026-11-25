# 全局产物库 · Phase 3a：渲染层跨工作区列表 / 来源标记 / 路径

**分支**：`global-artifacts-frontend`（基于 main `7496e06`）
**上游**：`docs/GLOBAL_ARTIFACTS_MIGRATION_2026-11-24.md`（已拍板**源码也全局**）
**范围**：只改渲染层 + 类型 + mock + 纯测。Go 与 Electron 主进程/preload 由
Phase 2 / Electron 分支负责，本分支**未改**。

## 1. 契约（本分支落地的那一半）

| 面 | 迁移前 | 迁移后 |
| --- | --- | --- |
| `artifact_cmd_list` 的 `workspace` | 必填，= "只看这个工作区" | 可选，= **来源筛选**；不给 = 全量 |
| `ArtifactListItem.entry` | `artifacts/<slug>/...`（工作区相对） | `<slug>/...`（**全局根相对**） |
| `ArtifactListItem.workspace` | 无 | 来源工作区绝对路径，可空 |
| `ArtifactListReply.root` / `ArtifactGetReply.root` | 无 | 全局根绝对路径（可缺省 = 老 bridge） |
| 绝对源码路径 | `workspace + '/' + entry` | `root + '/' + entry` |

## 2. 关键读点

- **列表请求 payload**：`{ q?, type?, sort, limit }` —— **不带 workspace**。
  没有活动工作区也照发（以前会停在 `'未选择工作区'`）。
- **来源 badge**：`artifactSourceName(item.workspace)` = basename（`/Users/x/proj-billing`
  → `proj-billing`），title 里给全路径；`workspace` 空 → 显示 i18n 的
  `artifacts.global`（"全局库"），title 是 `artifacts.sourceUnknown`（说清"旧库没有来源
  记录"，而不是看起来像加载失败）。卡片正文与详情抽屉共用一套 `.art-src`，
  带 `data-artifact-source` 供 e2e/Phase 3b 断言。
- **root 缺失时**（老 bridge / 列表还没到）：`artifactAbsPath` 返回 `entry` 本身，
  **绝不**退回"当前 workspace + entry" —— 那会拼出一条不存在的路径，还会把"来源未知"
  伪装成本项目。
- **打开跨工作区条目**：`openArtifactTab` 仍用当前 workspace 做预览宿主 / session 归属
  （bridge 按全局 id 查找，不按来源拒绝）；**不**用列表项的 workspace 覆盖当前 host。
- **切换工作区不清 `artifacts.items`**：`resetView()` 只重置会话视图镜像，全局列表与
  当前工作区无关。清掉就成了"切完空着、要手动重进才重拉"的未定义态（纯测钉住）。

## 3. 文件

| 文件 | 改动 |
| --- | --- |
| `desktop/app/src/transport/types.ts` | `ArtifactListItem.workspace`、`ArtifactListReply.root`、`ArtifactGetReply.root`、请求 `workspace` 可选 |
| `desktop/app/src/transport/mock.ts` | 全量 + 来源筛选 + `root`；entry 去前缀；三种来源种子；导出落全局根 |
| `desktop/app/src/store/useAppStore.ts` | `refreshArtifacts` 不带 ws；`artifacts.root`；切 ws / openArtifactTab 的注释与纪律 |
| `desktop/app/src/lib/artifactPath.ts` | `artifactAbsPath` / `artifactSourceName`（纯函数，唯一拼接点） |
| `desktop/app/src/components/ArtifactsPage.tsx` | `absOf` 改用 root；卡片/抽屉来源 badge |
| `desktop/app/src/components/artifacts-page.css` | `.art-src` / `.art-src.unknown` / `.ap-drawer-title` |
| `desktop/app/src/i18n.ts` | `artifacts.sourceWorkspace` / `artifacts.global` / `artifacts.sourceUnknown`（中英齐平）+ 空态/副标题改口 |
| `desktop/app/scripts/test-artifact-path.mjs` | 24 条纯测（路径口径 / 来源名 / 列表 payload / 无 ws / 老 bridge / 切 ws） |

## 4. 验收

- `npx tsc --noEmit`、`npx tsc -p tsconfig.electron.json --noEmit`、`npx vite build`：通过
- `test:artifact-path` 24、`test:artifact-tab` 84、`test:artifact-cover` 23、
  `test:artifact-lint` 108、`test:store` `STORE_TEST_PASS`、`test:css` `CSS_SANITY_TEST_PASS`
- 未跑原生 e2e（路径属 Phase 3b 统一改）

## 5. 已知偏差 / 未做

1. **Electron 主进程与 preload 未改**（约定由 Phase 2/Electron 分支负责）：
   `electron/main.ts` 的 `artifact:list` 目前仍要求 workspace 并把 `items[].workspace` /
   回执 `root` 丢掉。**合并顺序**：Electron 分支的透传先落地（或同时），否则桌面档的
   产物页会收到 `artifact_list: 缺少 workspace`，来源 badge 也永远显示"全局库"。
2. `e2e/` 未改（seed / JS 路径留给 Phase 3b）。已知会失败的两处（改法明确）：
   · `e2e/verify_artifacts_page.mjs:252-254`：导出落点从 `<ws>/.artifacts/exports/` 改到
     `<root>/exports/`（mock 不再写死 `<ws>/.artifacts`），断言里的正则要同步；
   · 同文件的卡片入口断言（`:185-193`）只校验"非空"，条目改名后仍能过，但 seed 若换成
     全局相对 entry 也要一起看。
3. `BoardCanvasSwitcher` 仍按当前 workspace 过滤 board 列表（不是本轮范围，行为未变）。
4. 列表分页（`nextCursor`）未接"滚动加载"：与迁移前一致，不因全局库变化。
