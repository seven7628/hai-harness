package builtin

// artifact.go：产物 Agent 工具的 Phase 1 实现（Artifacts V2 §6.1 / §6.3 / §6.4 /
// §6.5 / §6.8 / §28.2-1）。
//
// 六个工具分两类，界限来自「能不能改磁盘」：
//
//	写：artifact_publish / artifact_promote / artifact_edit
//	读：artifact_refs_get / source_get / source_find
//
// 这条界限**不是审美**：plan 模式的可见性（agents.PlanMode → isReadOnly）与 CodeMode
// 的可编排性都以它为准 —— 写类在 plan 模式必须不可见，读类必须可见。所以 ReadOnly_
// 与 PlanSafe() 的取值按上面这张表落，任何一处写反都会表现为「plan 模式能写盘」或
// 「规划时看不到产物」。
//
// 另一条贯穿全文件的约定是 §6.2：**永不抛异常**。失败一律返回
// `{ok:false, code, message}` 对象而不是 Go error —— 模型读 message，脚本读 code 分流
// （`if (r.code === "VERSION_CONFLICT") …`）。混用 error 会让 CodeMode 脚本里的
// try/catch 成为唯一路径，而脚本层拿不到机器可读的失败原因。
//
// 读取路径的一个刻意选择：整个文件只用 os.ReadFile 读产物区**源码**
// （`artifacts/<name>/**`），不读版本库 blob。理由见 §5.3 —— 产物区是源码、版本库是
// 快照，二者会分叉且「磁盘领先」是正常状态；edit/source_* 的语义是对**当前源码**动手，
// 读快照会让模型改到一个已经被用户手改过的旧版本上。

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/seven7628/hai-harness/artifacts"
	"github.com/seven7628/hai-harness/tools"
)

// 草稿区目录名（§13.5）。产物**源码**不再在工作区里：全局根 `<root>/<slug>/...`
// 由 ArtifactDeps.ArtifactsRoot 给，entry 是全局根相对 posix
// （docs/GLOBAL_ARTIFACTS_MIGRATION_2026-11-24.md §1/§5）。
const artifactScratchDir = ".scratch"

// 工具级硬限制。全部是**模型可控输入**的上限（内存放大与轮次浪费的口子）。
const (
	// maxArtifactEditOps edits[] 上限（§6.4 / §6.1 EDITS_TOO_MANY）。
	maxArtifactEditOps = 20
	// maxArtifactContextLines source_get 的 context_lines 上限（§6.1）。
	maxArtifactContextLines = 20
	// defaultArtifactContextLines source_get 未传 context_lines 时的默认上下文行数。
	defaultArtifactContextLines = 3
	// maxArtifactSourceFindCandidates source_find 候选上限（§6.1：≤5）。
	maxArtifactSourceFindCandidates = 5
	// maxArtifactFileBytes 单文件上限（§20.3 表「单文件 50MB」）。
	maxArtifactFileBytes = 50 << 20
	// maxArtifactTotalBytes 单产物总字节上限（§20.3 表「单产物 200MB」）。
	maxArtifactTotalBytes = 200 << 20
	// maxArtifactSourceLine source_find 单行命中文本的截断长度（候选是给人扫一眼的）。
	maxArtifactSourceLine = 240
)

// 错误码（§6.7 总表；本文件实现 Phase 1 的七个工具会返回的那些）。
const (
	codeEntryMissing     = "ENTRY_MISSING"
	codeEntryOutside     = "ENTRY_OUTSIDE"
	codeNotInScratch     = "NOT_IN_SCRATCH"
	codeTargetExists     = "TARGET_EXISTS"
	codeVersionConflict  = "VERSION_CONFLICT"
	codeVersionGone      = "VERSION_GONE"
	codeVersionCorrupt   = "VERSION_CORRUPT"
	codeOldStrNotFound   = "OLD_STR_NOT_FOUND"
	codeOldStrNotUnique  = "OLD_STR_NOT_UNIQUE"
	codeEditsTooMany     = "EDITS_TOO_MANY"
	codeUnsupported      = "UNSUPPORTED"
	codeOutOfRange       = "OUT_OF_RANGE"
	codeTooLarge         = "TOO_LARGE"
	codeInvalidArg       = "INVALID_ARG"
	codeArtifactNotFound = "ARTIFACT_NOT_FOUND"
	// codeStoreUnavailable 宿主没有给版本库（SDK / 测试直接装配工具集）。
	// 这个码不属于协议表：协议表假定工具已挂载（挂载条件含「文件系统模式」），
	// 缺 store 是装配问题，不能伪装成用户的输入错误。
	codeStoreUnavailable = "STORE_UNAVAILABLE"
	// codePublishFailed 版本库写入失败（磁盘满 / 权限 / 索引损坏）。协议表的
	// 三类失败码都是「输入问题」，落盘失败不在此列，给一个能解释清楚的独立码。
	codePublishFailed = "PUBLISH_FAILED"
	// codeExportFailed 导出落盘失败（磁盘满 / 权限 / 输出目录不可写）。
	// 与 codePublishFailed 同一个理由：输入没问题，是宿主环境的问题。
	codeExportFailed = "EXPORT_FAILED"
)

// SelectionRef 选区引用的**最小投影**（§5.4 / §6.1 artifact_refs_get 的响应形态）。
//
// 为什么不直接用 artifacts.SelectionRef：该类型属于 W2-1 泳道（artifacts/read.go +
// guard.go）的落地范围，当前 artifacts 包里还没有它。这里按协议原文取需要的字段，
// 宿主注入的 Ref 只要满足这套字段即可接线；等 artifacts.SelectionRef 落地后只需把
// ArtifactDeps.Refs 的返回类型换掉（本文件的 JSON 形状不变，模型与前端无感）。
type SelectionRef struct {
	RefID      string    `json:"ref_id,omitempty"`
	ArtifactID string    `json:"artifact_id"`
	Version    int       `json:"version,omitempty"`
	VersionID  string    `json:"version_id"`
	Kind       string    `json:"kind"`
	Selector   string    `json:"selector,omitempty"`
	Text       string    `json:"text,omitempty"`
	Label      string    `json:"label,omitempty"`
	CreatedAt  time.Time `json:"created_at"`
}

// ArtifactDeps 产物工具的注入依赖（避免 tools/builtin ←→ artifacts 包循环）。
//
//   - Root         工作区根（绝对路径）：**只**用于 `.scratch`（promote 的来源）。
//   - ArtifactsRoot 全局产物根（绝对路径，`$HOME/.go-code/artifacts` 或
//     `$HAI_ARTIFACTS_DIR`）：产物源码与版本库都在它下面，entry 是全局根相对。
//   - WSKey        来源工作区键（publish 时写进 Artifact.WSKey 做审计/badge；不再参与 id）。
//   - Store        版本库实例（进程内**全局唯一**，见 desktop/bridge 的 artifactStore）。
//   - Refs         本会话**未发送**的选区引用（宿主提供）；nil = 没有选区（返回空列表）。
//   - Session      当前会话 id（Refs 的入参）；nil = 无会话。
type ArtifactDeps struct {
	Root          string
	ArtifactsRoot string
	WSKey         string
	Store         *artifacts.Store
	Refs          func(sid string) []SelectionRef
	Session       func() string
	// OnPublished 发布成功后的宿主回调（可选）：bridge 用它推 artifact_published 事件，
	// 前端据此在**别的会话**发布时只出未读点、不抢视线（§20.3 会话作用域）。
	// 参数：sessionID、artifactID、version。nil = 不通知（SDK/测试装配）。
	OnPublished func(sid, artifactID string, version int)
	// Eval 在预览视图里执行 JS（preview_locate / preview_inspect 的地基）。
	// nil = 没有运行时通道（SDK/测试装配），两个工具会明确回 PROBE_UNAVAILABLE，
	// 而不是静默返回空结果。
	Eval func(ctx context.Context, srcPath, expr string) (json.RawMessage, error)
	// Capture 把预览视图（或其中一个元素）截成 PNG 并**落盘**，返回路径与像素尺寸
	// （preview_screenshot 的地基）。nil = 没有截图通道 → 工具回 PROBE_UNAVAILABLE。
	//
	// 为什么返回路径而不是字节：bridge 侧的临时文件有生命周期（1h 清扫）与权限
	// （0600），工具只需读一次交给 ImageSink；把几百 KB 塞进工具返回值会让事件日志
	// 与会话文件一起变大。
	Capture func(ctx context.Context, srcPath, selector string, fullPage bool) (CaptureResult, error)
}

// CaptureResult 一次截图的落盘结果（Path 是绝对路径）。
type CaptureResult struct {
	Path   string
	Width  int
	Height int
}

// NewArtifactTools 造产物 Agent 工具（注册顺序与 §6.1 表一致；Phase 4 加了 board_apply，
// P0-3 加了只读的 board_propose —— 同一组 op，但只算不写）。
//
// 写类（publish/promote/edit/board_apply）PlanSafe 恒 false：plan 模式下它们必须不可见，
// 否则"先规划、再执行"会变成"规划时就写盘"。读类（含 board_propose）显式声明 planSafe: true。
func NewArtifactTools(d ArtifactDeps) []tools.Tool {
	s := &artifactTools{d: d}
	return []tools.Tool{
		&artifactPublishTool{artifactTool: artifactTool{BaseTool: s.publishBase()}, s: s},
		&artifactPromoteTool{artifactTool: artifactTool{BaseTool: s.promoteBase()}, s: s},
		&artifactEditTool{artifactTool: artifactTool{BaseTool: s.editBase()}, s: s},
		&artifactExportTool{artifactTool: artifactTool{BaseTool: s.exportBase(), planSafe: true}, s: s},
		&artifactRefsGetTool{artifactTool: artifactTool{BaseTool: s.refsGetBase(), planSafe: true}, s: s},
		&previewLocateTool{artifactTool: artifactTool{BaseTool: s.previewLocateBase(), planSafe: true}, s: s},
		&previewInspectTool{artifactTool: artifactTool{BaseTool: s.previewInspectBase(), planSafe: true}, s: s},
		&previewScreenshotTool{artifactTool: artifactTool{BaseTool: s.previewScreenshotBase(), planSafe: true}, s: s},
		&sourceGetTool{artifactTool: artifactTool{BaseTool: s.sourceGetBase(), planSafe: true}, s: s},
		&sourceFindTool{artifactTool: artifactTool{BaseTool: s.sourceFindBase(), planSafe: true}, s: s},
		// D3-A Slice 3：设计系统只读（§17.4 / §17.9）。
		&designSystemGetTool{artifactTool: artifactTool{BaseTool: s.designSystemGetBase(), planSafe: true}, s: s},
		// D3-A Slice 4：tokens lint（只读，§4）。
		&artifactLintTool{artifactTool: artifactTool{BaseTool: s.lintBase(), planSafe: true}, s: s},
		// Design Workbench Phase 4：Board 的结构化编辑（§6.1）。写类，plan 不可见。
		&boardApplyTool{artifactTool: artifactTool{BaseTool: s.boardApplyBase()}, s: s},
		// P0-3：Board 的**提案**（同一组 op，只算不写）。读类：plan 模式可见 ——
		// 它不产生版本、不碰磁盘，把它藏起来只会让 plan 模式无法预览布局改动。
		&boardProposeTool{artifactTool: artifactTool{BaseTool: s.boardProposeBase(), planSafe: true}, s: s},
	}
}

// artifactTool 七个工具的共用底座。
//
// 三件事都在这里一次说清，避免每个工具各写一份而漂移：
//   - ValidParams：引擎的参数校验钩子（本文件的解析足够严格，校验交给 Call）；
//   - Exposure：显式声明 direct —— 七者都**可被 CodeMode 脚本调用**（§6.5 第 4 道闸门）。
//     未实现 ExposureProvider 时默认就是 direct，这里写明是为了让「可编排」成为被
//     测试钉住的**声明**而不是依赖默认值的巧合；
//   - PlanSafe：读类四个的 plan 白名单声明（§6.5 第 3 道闸门）。写类恒 false。
type artifactTool struct {
	tools.BaseTool
	planSafe bool
}

func (a *artifactTool) ValidParams(context.Context, string, string) error { return nil }

// Exposure 七者都声明 direct（声明给模型 + 可编排）。
func (a *artifactTool) Exposure() tools.ToolExposure { return tools.ExposureDirect }

// PlanSafe plan 模式可见性声明：只有只读的四个为 true。
func (a *artifactTool) PlanSafe() bool { return a.planSafe }

// artifactTools 七个工具共享的路径/落盘/闭包逻辑。
type artifactTools struct{ d ArtifactDeps }

func (s *artifactTools) root() string {
	if s.d.Root == "" {
		return "."
	}
	return s.d.Root
}

// rel 把入参归一化成「工作区根相对 + posix」路径（§1.4 / D5 的路径契约）。
//
// 接受绝对路径（在 Root 之下）与工作区相对路径两种写法：模型从宿主拿到的路径有时是
// 绝对的（选区引用里的 path 就是工作区相对，但模型会照着 read_file 的返回值写绝对路径）。
// 两种写法归一后必须落在工作区内，否则 ErrInvalidPath —— 越界在这里就挡住，
// 后面的存储层不必再做一次判断。
func (s *artifactTools) rel(raw string) (string, error) {
	p := strings.TrimSpace(raw)
	if p == "" {
		return "", artifacts.ErrInvalidPath
	}
	if filepath.IsAbs(p) {
		root := s.root()
		if abs, err := filepath.Abs(root); err == nil {
			root = abs
		}
		r, err := filepath.Rel(root, filepath.Clean(p))
		if err != nil {
			return "", artifacts.ErrInvalidPath
		}
		p = r
	}
	return artifacts.NormalizeRel(p)
}

// abs 工作区相对路径 → 绝对路径（只用于 `.scratch`；产物源码走 entryAbs）。
func (s *artifactTools) abs(rel string) string {
	return filepath.Join(s.root(), filepath.FromSlash(rel))
}

// artifactsRoot 全局产物根（绝对路径）；空 = 宿主没接线。
func (s *artifactTools) artifactsRoot() string { return strings.TrimSpace(s.d.ArtifactsRoot) }

// entryRel 把入参归一化成「**全局根相对** + posix」的产物 entry（`<slug>/...`）。
//
// 两种写法都收（迁移契约 §5）：绝对路径（必须在全局根下）与全局相对。出口一律过
// artifacts.ValidateArtifactEntry —— 至少两段、slug 合规、不占用 index.json / idx /
// blobs / scratch / exports / LOCK / art_* 这些库内部名字。这是所有写入口的唯一闸门。
func (s *artifactTools) entryRel(raw string) (string, error) {
	root := s.artifactsRoot()
	if root == "" {
		return "", artifacts.ErrInvalidEntry
	}
	p := strings.TrimSpace(strings.ReplaceAll(raw, `\`, "/"))
	if p == "" {
		return "", artifacts.ErrInvalidEntry
	}
	if filepath.IsAbs(filepath.FromSlash(p)) {
		base := filepath.Clean(root)
		abs := filepath.Clean(filepath.FromSlash(p))
		realBase, realAbs := resolveRealTarget(base), resolveRealTarget(abs)
		if realAbs != realBase && !strings.HasPrefix(realAbs, realBase+string(os.PathSeparator)) {
			return "", fmt.Errorf("%w: %q is outside the artifacts root %s", artifacts.ErrInvalidEntry, raw, root)
		}
		rel, err := filepath.Rel(base, abs)
		if err != nil {
			return "", fmt.Errorf("%w: %w", artifacts.ErrInvalidEntry, err)
		}
		p = filepath.ToSlash(rel)
	}
	if err := artifacts.ValidateArtifactEntry(p); err != nil {
		return "", err
	}
	return artifacts.NormalizeRel(p)
}

// entryAbs 全局相对 entry → 绝对路径。
func (s *artifactTools) entryAbs(rel string) string {
	return filepath.Join(s.artifactsRoot(), filepath.FromSlash(rel))
}

// resolveArtifactFile 把 artifact_edit 的 file 参数解析成**全局相对** entry。
//
// 三种写法都收：全局相对（"landing/index.html"）、**入口目录相对**（"index.html"）
// 与**产物根相对**（design 的 "boards/home.html"）。后两种是模型最自然的写法
// （它刚看过 source_get 的 path 或 refs 的 selector），只支持第一种会让它每次都写
// 长前缀、写错一次就浪费一轮。
//
// 入口目录优先、产物根兜底：非 design 时两者相同（零变化）；design 时入口目录是
// `boards/`，模型写 "home.html" 与 "boards/home.html" 都该落到同一块板上。
func (s *artifactTools) resolveArtifactFile(raw, entryDir, artifactRoot string) (string, error) {
	// ① 先按**全局相对**解释：`landing/index.html` 这种写法在磁盘上真的存在时优先。
	if rel, err := s.entryRel(raw); err == nil {
		if _, statErr := os.Stat(s.entryAbs(rel)); statErr == nil {
			return rel, nil
		}
	}
	// ② 再按入口目录 / 产物根相对解释：`boards/home.html` 与 `home.html` 都是模型
	// 最自然的写法（它刚看过 source_get 的 path 或 selector）。
	raw = strings.TrimSpace(raw)
	first, ferr := s.entryRel(path.Join(entryDir, raw))
	if ferr != nil {
		// 入口目录相对也非法：退回全局解释的结果（错误信息里能看到真实原因）。
		return s.entryRel(raw)
	}
	if artifactRoot != "" && artifactRoot != entryDir {
		if second, serr := s.entryRel(path.Join(artifactRoot, raw)); serr == nil {
			if _, statErr := os.Stat(s.entryAbs(second)); statErr == nil {
				return second, nil
			}
		}
	}
	return first, nil
}

// isArtifactEntry 是否是一条合法的全局产物 entry（`<slug>/...`）。
func isArtifactEntry(rel string) bool { return artifacts.ValidateArtifactEntry(rel) == nil }

// fail 失败结果（§6.2：永不抛异常 —— 返回对象，不返回 error）。
func fail(code, message string) string {
	return artifactJSON(map[string]any{"ok": false, "code": code, "message": message})
}

// failWith 失败结果 + 附加字段（如 VERSION_CONFLICT 的 current_version / hint）。
func failWith(code, message string, extra map[string]any) string {
	out := map[string]any{"ok": false, "code": code, "message": message}
	for k, v := range extra {
		out[k] = v
	}
	return artifactJSON(out)
}

// ok 成功结果。
func ok(fields map[string]any) string {
	out := map[string]any{"ok": true}
	for k, v := range fields {
		out[k] = v
	}
	return artifactJSON(out)
}

func artifactJSON(v any) string {
	b, err := json.Marshal(v)
	if err != nil {
		// 不该发生（只含基础类型）；真发生了也要给模型一句人话而不是空串。
		return `{"ok":false,"code":"INTERNAL","message":"result encoding failed"}`
	}
	return string(b)
}

// artifactNoiseDir 隐藏/临时/噪声目录（promote 复制草稿时跳过）。
//
// 判定本身在 artifacts.IsClosureNoiseDir：闭包收集与"复制草稿"必须用同一份规则，
// 否则会出现"复制进来一个 .bak、发布时又被跳过"的怪异中间态。
func artifactNoiseDir(name string) bool { return artifacts.IsClosureNoiseDir(name) }

// artifactNoiseFile 隐藏/临时/噪声文件（promote 复制草稿时跳过；闭包侧同源）。
func artifactNoiseFile(name string) bool { return artifacts.IsClosureNoiseFile(name) }

// collectClosure 收集一次发布的闭包（唯一实现在 artifacts/closure.go）。
//
// 为什么不再在工具里自己读目录：闭包的口径（design 递归产物根、非 design 只收入口
// 目录、200 文件/50MB/200MB 上限）现在同时被 Agent 工具与 bridge 命令使用。两处各写
// 一份的话，"工具发布的产物少一个文件"这种差异只会在用户点发布时暴露。
func (s *artifactTools) collectClosure(entryRel, typ string) (map[string][]byte, artifacts.ClosureInfo, error) {
	return artifacts.CollectClosure(s.artifactsRoot(), entryRel, typ)
}

// publishFiles 调版本库发布（三个写工具共用：publish / promote / edit 最后一步都是它）。
//
// 返回 (结果 JSON, 是否成功)。失败时结果已是 §6.2 形态的对象。
func (s *artifactTools) publishFiles(entry string, files map[string][]byte, closure artifacts.ClosureInfo, title, typ string) (string, bool) {
	if s.d.Store == nil {
		return fail(codeStoreUnavailable, "artifact store is not wired in this host"), false
	}
	// PublishCollected 按 type 选写路径：design 先 stamping（补 data-nid），其余快照。
	art, ver, err := s.d.Store.PublishCollected(artifacts.PublishRequest{
		WSKey:      s.d.WSKey,
		Scope:      artifacts.ScopeGlobal,
		Entry:      entry,
		Type:       typ,
		Title:      title,
		Files:      files,
		DeclaredBy: artifacts.DeclaredByTool,
	}, closure.Root)
	if err != nil {
		switch {
		case errors.Is(err, artifacts.ErrEntryMissing):
			return fail(codeEntryMissing, "entry "+entry+" is not in the published file set"), false
		case errors.Is(err, artifacts.ErrInvalidPath):
			return fail(codeEntryOutside, "path is outside the artifacts root: "+err.Error()), false
		case errors.Is(err, artifacts.ErrDesignSystemInvalid):
			// D3-A Slice 3：design-system.json 坏了就整次发布失败（fail closed）。模型
			// 需要稳定码才能分流（"去修文件"），而不是把 PUBLISH_FAILED 当成磁盘问题重试。
			return fail(codeDesignSystemInvalid, "design system invalid: "+err.Error()), false
		default:
			return fail(codePublishFailed, "publish failed: "+err.Error()), false
		}
	}
	// 通知宿主（§20.3）：把"谁发布的、哪一版"交给 bridge，让它在非当前会话时只出未读点。
	if s.d.OnPublished != nil {
		s.d.OnPublished(s.d.Session(), string(art.ID), art.Latest)
	}
	fields := map[string]any{
		"artifact_id": string(art.ID),
		"version":     ver.Version,
		"version_id":  ver.VersionID,
		"files":       len(ver.Files),
		"total_bytes": ver.TotalBytes,
		// closure 是契约的一部分：调用方据此知道这次收的是入口目录还是整个产物根。
		"closure": closure.Kind,
		"kind":    ver.Kind,
	}
	// D3-A Slice 4：design 发布附一份 lint 摘要（advisory）。发布已经落盘，lint 只是
	// "顺手告诉你这一版有几处硬编码"——它失败（读盘/版本竞态）绝不能让发布看起来失败。
	if art.Type == artifacts.TypeDesign {
		if rep, lerr := s.d.Store.LintVersion(art.ID, ver.Version); lerr == nil {
			fields["lint"] = rep.Summary()
		}
	}
	return ok(fields), true
}

// —————————————————————————— artifact_publish ——————————————————————————

type artifactPublishTool struct {
	artifactTool
	s *artifactTools
}

func (s *artifactTools) publishBase() tools.BaseTool {
	return tools.BaseTool{
		Name_: "artifact_publish",
		Description_: "Publish a file under the GLOBAL artifacts root as an artifact version (snapshot of its directory). " +
			"entry is globally relative (`<slug>/...`, e.g. landing/index.html) or an absolute path under the artifacts root; it must exist on disk. " +
			"The published file set is, for Phase 1, every regular file in the entry's own directory (hidden/temp/node_modules noise is skipped; cross-directory dependencies are not followed) — the response reports closure:\"phase1-dir\" so callers can tell. " +
			"For type=design the closure is the whole artifact root (the directory containing boards/), recursively: boards/, boards/assets/ and design.json must land in the same version; the response reports closure:\"design-recursive\". " +
			"Design versions are stamped (each board element gets a stable data-nid) and the response reports kind:\"stamp\" when new ids were allocated, \"snapshot\" when only existing ids were reused. " +
			"For type=whiteboard the entry must be named whiteboard.json and contain a scene JSON: {schema:1, elements:[{id,type,x,y,w,h,...}], arrows?:[...]}. elements is required; title and arrows may be omitted (title defaults to \"\", arrows to []). It is a structured board, NOT an HTML page — it has no HTML preview, and the desktop app reads/saves it through artifact_cmd_whiteboard_get/save. Publishing whiteboard.json with any other type is rejected. " +
			"For type=board the entry must be named board.json and contain a BoardDoc JSON: {schema:1|2, nodes:[{id,kind,frame:{x,y,w,h},...}], groups?:[...], edges?:[...]}. nodes is required (may be empty); title, edges, viewport and groups may be omitted. kind is artifact|card|text|note|shape; artifact nodes must carry artifact:{artifactId,version>=0,entry} (0 = follow latest); artifact.viewport ({w,h,dpr?,fit?,capture?,scrollY?}) and artifact.label are schema 2; edges must reference existing node ids; every group member must exist and carry a matching variant. It is a canvas document, NOT an HTML page — the desktop app reads/saves it through artifact_cmd_board_get/save. Publishing board.json with any other type, or type=board with another entry name, is rejected, and an invalid BoardDoc is never published. " +
			"Publishing identical content again is a no-op and does NOT create a new version (idempotent, so scripts can call it freely). " +
			"Returns {ok, artifact_id, version, version_id, files, total_bytes, closure, kind}. Failures return {ok:false, code, message} with code ENTRY_MISSING / ENTRY_OUTSIDE / TOO_LARGE.",
		Params_: tools.Obj(map[string]any{
			"entry": tools.Str("Entry file path, globally relative to the artifacts root (e.g. \"landing/index.html\") or absolute under that root."),
			"title": tools.Str("Optional human title for the artifact card. Omitted on later publishes keeps the existing title."),
			"type": tools.Map{
				"type":        "string",
				"enum":        []string{artifacts.TypeHTML, artifacts.TypeMarkdown, artifacts.TypeSVG, artifacts.TypePDF, artifacts.TypeSlides, artifacts.TypeDesign, artifacts.TypeReact, artifacts.TypeWhiteboard, artifacts.TypeBoard},
				"description": "Optional artifact type (§6.8 enum). Omit to infer from the entry (board.json → board, whiteboard.json → whiteboard, otherwise the entry extension; html by default).",
			},
		}, "entry"),
		CanParallel_: true,
		ReadOnly_:    false,
	}
}

func (t *artifactPublishTool) Call(_ context.Context, _ string, arguments string) (string, error) {
	var args struct {
		Entry string `json:"entry"`
		Title string `json:"title"`
		Type  string `json:"type"`
	}
	if err := json.Unmarshal([]byte(arguments), &args); err != nil {
		return fail(codeInvalidArg, "invalid arguments: "+err.Error()), nil
	}
	rel, err := t.s.entryRel(args.Entry)
	if err != nil {
		return fail(codeEntryOutside, "entry must be <slug>/... under the global artifacts root: "+args.Entry), nil
	}
	entryAbs := t.s.entryAbs(rel)
	info, serr := os.Stat(entryAbs)
	if serr != nil || !info.Mode().IsRegular() {
		return fail(codeEntryMissing, "entry file not found: "+rel), nil
	}
	if typ := strings.TrimSpace(args.Type); typ != "" && !artifacts.ValidType(typ) {
		return fail(codeInvalidArg, "type "+typ+" is not in the artifact type enum"), nil
	}
	// 没带 type 时沿用**已有产物**的类型再收集闭包：否则一次"没写 type"的重发布会
	// 把 design 的闭包退回入口目录，其他画板直接从新版本里消失（store 侧同一条兜底）。
	typ := strings.TrimSpace(args.Type)
	if typ == "" && t.s.d.Store != nil {
		if cur, gerr := t.s.d.Store.Get(artifacts.NewArtifactIDForEntry(rel)); gerr == nil {
			typ = cur.Type
		}
	}
	// 新产物没带 type：按入口推断（whiteboard.json → whiteboard；其余沿用扩展名）。
	// 这一步也是白板校验的开关：typ 为空时下面的 Validate 会被跳过。
	if typ == "" {
		typ = artifacts.InferType(rel)
	}
	files, closure, cerr := t.s.collectClosure(rel, typ)
	if cerr != nil {
		if errors.Is(cerr, artifacts.ErrClosureTooLarge) {
			return fail(codeTooLarge, cerr.Error()), nil
		}
		return fail(codePublishFailed, cerr.Error()), nil
	}
	// 白板闸门看**入口文件名**，不只 type（P2-8）：模型传 type=html 但写的是
	// whiteboard.json 时，版本库里会留下一份没校验过的"HTML 白板"——前端按 type 分流，
	// 打开只会得到一块空板。反过来 type=whiteboard 的入口不是 whiteboard.json 也不行：
	// artifact_cmd_whiteboard_get/save 按文件名找场景，发布出去就是个打不开的产物。
	if artifacts.IsWhiteboardEntry(rel) {
		if typ != artifacts.TypeWhiteboard {
			return fail(codeInvalidArg, "entry "+rel+" is a whiteboard scene and must be published with type="+artifacts.TypeWhiteboard+" (got "+typ+")"), nil
		}
	} else if typ == artifacts.TypeWhiteboard {
		return fail(codeInvalidArg, "type="+artifacts.TypeWhiteboard+" requires the entry to be named "+artifacts.WhiteboardFile), nil
	}
	// Board 闸门同理（Phase 1）：type 与入口文件名必须互相印证。只认 type 的话，
	// 模型写 board.json 却传 type=html，版本库里会留下一份没校验过的"HTML Board"；
	// 反过来 type=board 但入口是 index.html，artifact_cmd_board_get/save 按
	// board.json 找文档，发布出去就是个打不开的卡片。
	if artifacts.IsBoardEntry(rel) {
		if typ != artifacts.TypeBoard {
			return fail(codeInvalidArg, "entry "+rel+" is a board doc and must be published with type="+artifacts.TypeBoard+" (got "+typ+")"), nil
		}
	} else if typ == artifacts.TypeBoard {
		return fail(codeInvalidArg, "type="+artifacts.TypeBoard+" requires the entry to be named "+artifacts.BoardFile), nil
	}
	// 白板场景必须 fail closed：模型可以直接 write_file 出一份 elements:null 的 JSON，
	// 若放它进版本库，桌面端打开只会得到一块空板。校验与 artifact_cmd_whiteboard_save
	// 共用同一个 ValidateWhiteboardScene（错误文案也一致）。
	if typ == artifacts.TypeWhiteboard {
		raw, rerr := os.ReadFile(entryAbs)
		if rerr != nil {
			return fail(codePublishFailed, "读取 whiteboard.json 失败: "+rerr.Error()), nil
		}
		if verr := artifacts.ValidateWhiteboardScene(raw); verr != nil {
			return fail(codeInvalidArg, verr.Error()), nil
		}
	}
	// Board 文档同样 fail closed：board.json 是 nodes+edges 的结构化文档，一份 schema
	// 不对/悬空引用的文档进版本库，桌面端画布会静默少东西。校验与
	// artifact_cmd_board_save 共用同一个 ValidateBoardDoc（错误文案也一致）。
	if typ == artifacts.TypeBoard {
		raw, rerr := os.ReadFile(entryAbs)
		if rerr != nil {
			return fail(codePublishFailed, "读取 board.json 失败: "+rerr.Error()), nil
		}
		if verr := artifacts.ValidateBoardDoc(raw); verr != nil {
			return fail(codeInvalidArg, verr.Error()), nil
		}
	}
	out, _ := t.s.publishFiles(rel, files, closure, args.Title, typ)
	return out, nil
}

// —————————————————————————— artifact_promote ——————————————————————————

type artifactPromoteTool struct {
	artifactTool
	s *artifactTools
}

func (s *artifactTools) promoteBase() tools.BaseTool {
	return tools.BaseTool{
		Name_: "artifact_promote",
		Description_: "Promote a draft under the workspace's .scratch/ into a real artifact: copies .scratch/<name>/ to `<artifacts root>/<slug>/` (globally unique) and publishes it. " +
			"from must be inside the workspace's .scratch/ (drafts are scratch work, not artifacts yet). " +
			"Fails with TARGET_EXISTS when `<artifacts root>/<slug>` already exists — promotion never overwrites an existing artifact (delete or rename first). " +
			"Returns the same shape as artifact_publish: {ok, artifact_id, version, version_id, files, total_bytes}.",
		Params_: tools.Obj(map[string]any{
			"from":  tools.Str("Draft path inside .scratch/ (a directory such as \".scratch/landing\" or a single file such as \".scratch/draft.html\")."),
			"title": tools.Str("Optional human title for the new artifact card."),
		}, "from"),
		CanParallel_: false, // 复制目录有副作用（可能撞 TARGET_EXISTS），不并行
		ReadOnly_:    false,
	}
}

func (t *artifactPromoteTool) Call(_ context.Context, _ string, arguments string) (string, error) {
	var args struct {
		From  string `json:"from"`
		Title string `json:"title"`
	}
	if err := json.Unmarshal([]byte(arguments), &args); err != nil {
		return fail(codeInvalidArg, "invalid arguments: "+err.Error()), nil
	}
	fromRel, err := t.s.rel(args.From)
	if err != nil {
		return fail(codeNotInScratch, "from must be a path inside .scratch/"), nil
	}
	if fromRel != artifactScratchDir && !strings.HasPrefix(fromRel, artifactScratchDir+"/") {
		return fail(codeNotInScratch, "from must be inside .scratch/ (got "+fromRel+")"), nil
	}
	if fromRel == artifactScratchDir {
		return fail(codeNotInScratch, "from must point at a draft inside .scratch/, not the directory itself"), nil
	}
	fromAbs := t.s.abs(fromRel)
	info, serr := os.Stat(fromAbs)
	if serr != nil {
		return fail(codeEntryMissing, "draft not found: "+fromRel), nil
	}
	name := path.Base(fromRel)
	if !info.IsDir() {
		name = strings.TrimSuffix(name, path.Ext(name))
	}
	if name == "" || name == "." || name == "/" {
		return fail(codeInvalidArg, "cannot derive an artifact name from "+fromRel), nil
	}
	if t.s.artifactsRoot() == "" {
		return fail(codeStoreUnavailable, "artifacts root is not wired in this host"), nil
	}
	// 目标 slug 必须满足全局根的命名规则（保留名/art_ 前缀/大小写都不能占）：
	// 草稿目录名是模型随手起的，`My Report`、`index.json` 这类名字到这里就要拒绝，
	// 而不是事后发现"发布成功但写文件时被拒"。
	if err := artifacts.ValidateArtifactEntry(name + "/x"); err != nil {
		return fail(codeInvalidArg, "cannot promote "+fromRel+" to slug "+name+": "+err.Error()), nil
	}
	targetRel := name
	targetAbs := t.s.entryAbs(targetRel)
	if _, err := os.Stat(targetAbs); err == nil {
		return fail(codeTargetExists, targetRel+" already exists; promotion never overwrites"), nil
	}
	if err := copyDraft(fromAbs, targetAbs, info.IsDir()); err != nil {
		return fail(codePublishFailed, "copy draft: "+err.Error()), nil
	}
	// 失败即回滚被复制出来的目录：promote 的语义是「要么出现一个新产物，要么什么都没
	// 发生」；留下半成品目录会让下一次 promote 撞 TARGET_EXISTS（用户卡死）。
	rollback := true
	defer func() {
		if rollback {
			_ = os.RemoveAll(targetAbs)
		}
	}()
	entryRel, eerr := pickEntry(targetAbs, targetRel, info.IsDir(), path.Base(fromRel))
	if eerr != nil {
		return fail(codeEntryMissing, eerr.Error()), nil
	}
	// promote 没有 type 参数：用草稿目录的结构判定 design。只看 design.json 不够
	// （模型可能只建了 boards/），两处任一存在就按 design 收递归闭包；否则提升一个
	// 设计稿会只带走入口目录，boards/ 下的画板全部消失。
	typ := ""
	if fi, err := os.Stat(filepath.Join(targetAbs, "design.json")); err == nil && !fi.IsDir() {
		typ = artifacts.TypeDesign
	} else if fi, err := os.Stat(filepath.Join(targetAbs, "boards")); err == nil && fi.IsDir() {
		typ = artifacts.TypeDesign
	}
	files, closure, cerr := t.s.collectClosure(entryRel, typ)
	if cerr != nil {
		if errors.Is(cerr, artifacts.ErrClosureTooLarge) {
			return fail(codeTooLarge, cerr.Error()), nil
		}
		return fail(codePublishFailed, cerr.Error()), nil
	}
	out, published := t.s.publishFiles(entryRel, files, closure, args.Title, typ)
	if !published {
		return out, nil
	}
	rollback = false
	return out, nil
}

// copyDraft 把草稿复制到目标路径（目录递归，文件单拷）。噪声文件同样跳过：
// 复制一份 node_modules 进产物区既慢又会被下一次 publish 忽略，纯亏。
func copyDraft(src, dst string, isDir bool) error {
	if !isDir {
		if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
			return err
		}
		return copyRegularFile(src, dst)
	}
	return filepath.WalkDir(src, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, rerr := filepath.Rel(src, p)
		if rerr != nil {
			return rerr
		}
		if rel == "." {
			return os.MkdirAll(dst, 0o755)
		}
		if d.IsDir() {
			if artifactNoiseDir(d.Name()) {
				return fs.SkipDir
			}
			return os.MkdirAll(filepath.Join(dst, rel), 0o755)
		}
		if artifactNoiseFile(d.Name()) {
			return nil
		}
		return copyRegularFile(p, filepath.Join(dst, rel))
	})
}

func copyRegularFile(src, dst string) error {
	data, err := os.ReadFile(src)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
		return err
	}
	return os.WriteFile(dst, data, 0o644)
}

// pickEntry 在复制完成的产物目录里定入口（目录名/文件名优先，否则 index.html，再否则
// 按扩展名优先级取第一个常规文件）。目录里一个可发布文件都没有 → 错误。
func pickEntry(targetAbs, targetRel string, fromIsDir bool, fromBase string) (string, error) {
	if !fromIsDir {
		// 单文件草稿：入口就是它自己（可能被改成去掉扩展名的目录里的同名文件）。
		cand := targetRel + "/" + fromBase
		if _, err := os.Stat(filepath.Join(targetAbs, fromBase)); err == nil {
			return cand, nil
		}
	}
	index := targetRel + "/index.html"
	if info, err := os.Stat(filepath.Join(targetAbs, "index.html")); err == nil && info.Mode().IsRegular() {
		return index, nil
	}
	ents, err := os.ReadDir(targetAbs)
	if err != nil {
		return "", fmt.Errorf("read promoted dir: %w", err)
	}
	var names []string
	for _, e := range ents {
		if e.IsDir() || artifactNoiseFile(e.Name()) || !e.Type().IsRegular() {
			continue
		}
		names = append(names, e.Name())
	}
	if len(names) == 0 {
		return "", errors.New("draft has no publishable files")
	}
	sort.Slice(names, func(i, j int) bool {
		pi, pj := entryPriority(names[i]), entryPriority(names[j])
		if pi != pj {
			return pi < pj
		}
		return names[i] < names[j]
	})
	return targetRel + "/" + names[0], nil
}

// entryPriority 入口候选的扩展名优先级（§13.3 的入口选择：html 优先，其次 md/svg/pdf）。
func entryPriority(name string) int {
	switch strings.ToLower(path.Ext(name)) {
	case ".html", ".htm":
		return 0
	case ".md", ".markdown":
		return 1
	case ".svg":
		return 2
	case ".pdf":
		return 3
	}
	return 4
}

// —————————————————————————— artifact_edit ——————————————————————————

type artifactEditTool struct {
	artifactTool
	s *artifactTools
}

type artifactEditOp struct {
	File   string `json:"file"`
	OldStr string `json:"old_str"`
	NewStr string `json:"new_str"`
}

func (s *artifactTools) editBase() tools.BaseTool {
	return tools.BaseTool{
		Name_: "artifact_edit",
		Description_: "Edit an artifact's source files by exact string replacement, then publish a new version. " +
			"base_version is REQUIRED: it is the version you read. If the artifact has moved on since then you get VERSION_CONFLICT with the current version — re-read (source_get) and retry instead of guessing. " +
			"Each edit's old_str must match EXACTLY ONCE in its file: 0 matches → OLD_STR_NOT_FOUND, more than 1 → OLD_STR_NOT_UNIQUE (include more surrounding context). " +
			"At most 20 edits per call (EDITS_TOO_MANY). Files are written first, then published (the version is created only if every edit applied). " +
			"React artifacts (*.tsx/*.jsx entries) cannot be edited this way: UNSUPPORTED. " +
			"Returns {ok, artifact_id, version, version_id, files} on success.",
		Params_: tools.Obj(map[string]any{
			"artifact_id": tools.Str("Artifact id from artifact_publish / artifact_refs_get (e.g. \"art_1a2b3c4d\")."),
			"base_version": tools.Map{
				"type":        "integer",
				"minimum":     1,
				"description": "The artifact version your edits are based on (required). Stale values are rejected with VERSION_CONFLICT unless the content is unchanged.",
			},
			"edits": tools.Map{
				"type":        "array",
				"minItems":    1,
				"maxItems":    maxArtifactEditOps,
				"description": "Ordered string replacements (at most 20). Each old_str must be unique in its file.",
				"items": tools.Map{
					"type": "object",
					"properties": map[string]any{
						"file":    tools.Str("File to edit: globally relative to the artifacts root (\"landing/index.html\"), relative to the entry directory (\"index.html\"), or relative to the artifact root (\"boards/home.html\" for design artifacts). Absolute paths under the artifacts root are accepted too."),
						"old_str": tools.Str("Exact text to replace; must appear exactly once in the file."),
						"new_str": tools.Str("Replacement text (may be empty to delete old_str)."),
					},
					"required":             []string{"file", "old_str", "new_str"},
					"additionalProperties": false,
				},
			},
		}, "artifact_id", "base_version", "edits"),
		CanParallel_: false, // 同产物串行（§11.2）
		ReadOnly_:    false,
	}
}

func (t *artifactEditTool) Call(_ context.Context, _ string, arguments string) (string, error) {
	var args struct {
		ArtifactID  string           `json:"artifact_id"`
		BaseVersion int              `json:"base_version"`
		Edits       []artifactEditOp `json:"edits"`
	}
	if err := json.Unmarshal([]byte(arguments), &args); err != nil {
		return fail(codeInvalidArg, "invalid arguments: "+err.Error()), nil
	}
	if strings.TrimSpace(args.ArtifactID) == "" {
		return fail(codeInvalidArg, "artifact_id is required"), nil
	}
	if args.BaseVersion < 1 {
		return fail(codeInvalidArg, "base_version is required (the version you read)"), nil
	}
	if len(args.Edits) == 0 {
		return fail(codeInvalidArg, "edits is empty"), nil
	}
	if len(args.Edits) > maxArtifactEditOps {
		return fail(codeEditsTooMany, fmt.Sprintf("at most %d edits per call (got %d)", maxArtifactEditOps, len(args.Edits))), nil
	}
	if t.s.d.Store == nil {
		return fail(codeStoreUnavailable, "artifact store is not wired in this host"), nil
	}
	art, err := t.s.d.Store.Get(artifacts.ArtifactID(args.ArtifactID))
	if err != nil {
		return fail(codeArtifactNotFound, "artifact not found: "+args.ArtifactID), nil
	}
	if isReactEntry(art.Entry) {
		return fail(codeUnsupported, "React artifacts ("+art.Entry+") cannot be edited by string replacement"), nil
	}
	// §6.4 冲突判定：base 与 latest 不同 → 只有「内容一字不差」才放行。
	latestVer, lerr := t.s.d.Store.ReadManifest(art.ID, art.Latest)
	if lerr != nil {
		return failWith(codeVersionConflict, "cannot read current version "+fmt.Sprint(art.Latest)+": "+lerr.Error(),
			map[string]any{"current_version": art.Latest}), nil
	}
	if args.BaseVersion != art.Latest {
		baseVer, berr := t.s.d.Store.ReadManifest(art.ID, args.BaseVersion)
		if berr != nil || baseVer.VersionID != latestVer.VersionID {
			return failWith(codeVersionConflict,
				fmt.Sprintf("artifact moved on: you edited v%d but the latest is v%d", args.BaseVersion, art.Latest),
				map[string]any{
					"current_version":    art.Latest,
					"current_version_id": latestVer.VersionID,
					"hint":               "re-read the current source with source_get, then retry with base_version=" + fmt.Sprint(art.Latest),
				}), nil
		}
		// 内容未变（例如刚被重新 publish 成新版本号）→ 放行。
	}
	entryDir := path.Dir(art.Entry)
	// 编辑范围 = 产物根（与闭包/改稿命令同一个 ArtifactRootFor）：design 的根是
	// boards/ 的父目录，入口可能是产物根的 index.html —— 用入口目录当范围会让
	// "模型能改封面、不能改画板"，而用户在面板里恰恰只能改画板。
	editRoot := artifacts.ArtifactRootFor(art.Entry, art.Type)
	pending := map[string][]byte{}
	var order []string
	for i, op := range args.Edits {
		fileRel, rerr := t.s.resolveArtifactFile(op.File, entryDir, editRoot)
		if rerr != nil || !isArtifactEntry(fileRel) {
			return fail(codeEntryOutside, fmt.Sprintf("edits[%d].file must be <slug>/... under the global artifacts root", i)), nil
		}
		if !artifacts.RelUnderRoot(fileRel, editRoot) {
			return fail(codeEntryOutside, fmt.Sprintf("edits[%d].file %s is outside the artifact root %s", i, fileRel, editRoot)), nil
		}
		if strings.TrimSpace(op.OldStr) == "" {
			return fail(codeInvalidArg, fmt.Sprintf("edits[%d].old_str is empty", i)), nil
		}
		if isReactEntry(fileRel) {
			return fail(codeUnsupported, "React artifacts ("+fileRel+") cannot be edited by string replacement"), nil
		}
		cur, seen := pending[fileRel]
		if !seen {
			data, rerr2 := os.ReadFile(t.s.entryAbs(fileRel))
			if rerr2 != nil {
				return fail(codeEntryMissing, "cannot read "+fileRel+": "+rerr2.Error()), nil
			}
			if int64(len(data)) > maxArtifactFileBytes {
				return fail(codeTooLarge, fileRel+" is larger than the edit limit"), nil
			}
			cur = data
		}
		n := strings.Count(string(cur), op.OldStr)
		switch {
		case n == 0:
			return fail(codeOldStrNotFound, fmt.Sprintf("edits[%d]: old_str not found in %s", i, fileRel)), nil
		case n > 1:
			return fail(codeOldStrNotUnique, fmt.Sprintf("edits[%d]: old_str matches %d times in %s (add surrounding context)", i, n, fileRel)), nil
		}
		next := strings.Replace(string(cur), op.OldStr, op.NewStr, 1)
		pending[fileRel] = []byte(next)
		if !seen {
			order = append(order, fileRel)
		}
	}
	// §5.7 写序：先源码、后版本库。全部 edit 已校验通过才落盘（校验阶段纯内存）。
	for _, fileRel := range order {
		if werr := writeFileAtomic(t.s.entryAbs(fileRel), pending[fileRel]); werr != nil {
			return fail(codePublishFailed, "write "+fileRel+": "+werr.Error()), nil
		}
	}
	files, closure, cerr := t.s.collectClosure(art.Entry, art.Type)
	if cerr != nil {
		if errors.Is(cerr, artifacts.ErrClosureTooLarge) {
			return fail(codeTooLarge, cerr.Error()), nil
		}
		return fail(codePublishFailed, cerr.Error()), nil
	}
	out, published := t.s.publishFiles(art.Entry, files, closure, "", art.Type)
	if !published {
		return out, nil
	}
	// 把「改了哪些文件」补进成功结果：脚本常要据此决定下一步（与 publish 的 files 语义
	// 不同 —— 那是文件总数，这里是本次改动的文件清单）。
	var decoded map[string]any
	if err := json.Unmarshal([]byte(out), &decoded); err == nil {
		decoded["edited"] = order
		return artifactJSON(decoded), nil
	}
	return out, nil
}

// isReactEntry 入口/文件是否为 React（§6.4 例外：*.tsx / *.jsx 不走字符串替换）。
func isReactEntry(p string) bool {
	switch strings.ToLower(path.Ext(p)) {
	case ".tsx", ".jsx":
		return true
	}
	return false
}

// writeFileAtomic tmp + rename（§5.7：绝不留下写一半的源码文件）。
func writeFileAtomic(abs string, data []byte) error {
	dir := filepath.Dir(abs)
	mode := fs.FileMode(0o644)
	if info, err := os.Stat(abs); err == nil {
		mode = info.Mode().Perm()
	}
	tmp, err := os.CreateTemp(dir, ".artifact-edit-*")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	if _, err := tmp.Write(data); err != nil {
		tmp.Close()
		os.Remove(tmpName)
		return err
	}
	if err := tmp.Close(); err != nil {
		os.Remove(tmpName)
		return err
	}
	if err := os.Chmod(tmpName, mode); err != nil {
		os.Remove(tmpName)
		return err
	}
	if err := os.Rename(tmpName, abs); err != nil {
		os.Remove(tmpName)
		return err
	}
	return nil
}

// —————————————————————————— artifact_export ——————————————————————————

type artifactExportTool struct {
	artifactTool
	s *artifactTools
}

func (s *artifactTools) exportBase() tools.BaseTool {
	return tools.BaseTool{
		Name_: "artifact_export",
		Description_: "Export a stored artifact VERSION to a file under the global artifacts root's exports/ directory and return its absolute path. " +
			"Read-only: it works from the version snapshot, never from the workspace source (edits on disk after publish do not appear). " +
			"format=html gives one self-contained file with local assets inlined; format=markdown is lossy for non-Markdown entries and reports why in warnings; " +
			"format=zip packs exactly the snapshot files (no verify screenshots or cover). " +
			"Returns {ok, artifact_id, version, format, path, bytes, warnings}; unknown format → UNSUPPORTED, pruned version → VERSION_GONE, oversize file → TOO_LARGE.",
		Params_: tools.Obj(map[string]any{
			"artifact_id": tools.Str("Artifact id (art_…), as returned by artifact_publish."),
			"version": tools.Map{
				"type":        "integer",
				"minimum":     1,
				"description": "Version to export (default: the artifact's latest version).",
			},
			"format": tools.Str("Export format: html | markdown | zip."),
		}, "artifact_id", "format"),
		CanParallel_: true,
		ReadOnly_:    true,
	}
}

func (t *artifactExportTool) Call(_ context.Context, _ string, arguments string) (string, error) {
	var args struct {
		ArtifactID string `json:"artifact_id"`
		Version    int    `json:"version"`
		Format     string `json:"format"`
	}
	if err := json.Unmarshal([]byte(arguments), &args); err != nil {
		return fail(codeInvalidArg, "invalid arguments: "+err.Error()), nil
	}
	id := strings.TrimSpace(args.ArtifactID)
	if id == "" {
		return fail(codeInvalidArg, "artifact_id is required"), nil
	}
	rawFormat := strings.TrimSpace(args.Format)
	if rawFormat == "" {
		return fail(codeInvalidArg, "format is required (html | markdown | zip)"), nil
	}
	format, known := artifacts.ParseExportFormat(rawFormat)
	if !known {
		return fail(codeUnsupported, fmt.Sprintf("unsupported export format %q (use html, markdown or zip)", rawFormat)), nil
	}
	if t.s.d.Store == nil {
		return fail(codeStoreUnavailable, "artifact store is not wired in this host"), nil
	}
	st := t.s.d.Store
	art, err := st.Get(artifacts.ArtifactID(id))
	if err != nil {
		return fail(codeArtifactNotFound, "artifact not found: "+id), nil
	}
	version := args.Version
	if version <= 0 {
		version = art.Latest
	}
	ver, err := st.ReadManifest(art.ID, version)
	if err != nil {
		switch {
		case errors.Is(err, artifacts.ErrVersionNotFound):
			return fail(codeVersionGone, fmt.Sprintf("version %d of %s is gone (only the latest versions are kept)", version, id)), nil
		case errors.Is(err, artifacts.ErrVersionCorrupt):
			return fail(codeVersionCorrupt, "version data is corrupt, republish to fix: "+err.Error()), nil
		default:
			return fail(codeExportFailed, "read version "+fmt.Sprint(version)+": "+err.Error()), nil
		}
	}
	// 与 bridge 的 artifact_cmd_export 同一落点：`exports/<id>-v<N>/`（全局库之后标题
	// 不再带工作区前缀，同名产物会撞文件名）。
	res, err := artifacts.ExportSnapshot(st, art, ver, format,
		filepath.Join(st.ExportDir(), fmt.Sprintf("%s-v%d", art.ID, ver.Version)))
	if err != nil {
		switch {
		case errors.Is(err, artifacts.ErrUnsupported):
			return fail(codeUnsupported, err.Error()), nil
		case errors.Is(err, artifacts.ErrTooLarge):
			return fail(codeTooLarge, err.Error()), nil
		case errors.Is(err, artifacts.ErrVersionNotFound):
			return fail(codeVersionGone, err.Error()), nil
		case errors.Is(err, artifacts.ErrVersionCorrupt):
			return fail(codeVersionCorrupt, "version data is corrupt, republish to fix: "+err.Error()), nil
		case errors.Is(err, artifacts.ErrEntryMissing), errors.Is(err, artifacts.ErrFileNotFound):
			return fail(codeEntryMissing, err.Error()), nil
		default:
			return fail(codeExportFailed, "export failed: "+err.Error()), nil
		}
	}
	return ok(map[string]any{
		"artifact_id": string(art.ID),
		"version":     ver.Version,
		"format":      string(format),
		"path":        res.Path,
		"bytes":       res.Bytes,
		// warnings 恒为数组（空数组而不是 null）：脚本里直接 .length 不会崩。
		"warnings": res.Warnings,
	}), nil
}

// —————————————————————————— artifact_refs_get ——————————————————————————

type artifactRefsGetTool struct {
	artifactTool
	s *artifactTools
}

func (s *artifactTools) refsGetBase() tools.BaseTool {
	return tools.BaseTool{
		Name_: "artifact_refs_get",
		Description_: "Get the selection references the user made in artifact previews that this session has NOT sent yet (pending refs). " +
			"Use it before editing to learn which artifact, version and node the user is pointing at — without it you can only guess what they mean by \"this\". " +
			"Returns {ok, refs:[{artifact_id, version_id, kind, selector?, text?, created_at}]}; an empty list means no pending selection.",
		Params_:      tools.Obj(map[string]any{}),
		CanParallel_: true,
		ReadOnly_:    true,
	}
}

func (t *artifactRefsGetTool) Call(_ context.Context, _ string, _ string) (string, error) {
	sid := ""
	if t.s.d.Session != nil {
		sid = t.s.d.Session()
	}
	var refs []SelectionRef
	if t.s.d.Refs != nil {
		refs = t.s.d.Refs(sid)
	}
	out := make([]SelectionRef, 0, len(refs))
	out = append(out, refs...)
	return ok(map[string]any{"refs": out}), nil
}

// —————————————————————————— source_get ——————————————————————————

type sourceGetTool struct {
	artifactTool
	s *artifactTools
}

func (s *artifactTools) sourceGetBase() tools.BaseTool {
	return tools.BaseTool{
		Name_: "source_get",
		Description_: "Read a snippet of an artifact's SOURCE file (under the global artifacts root) around a line — the source on disk, not a stored version. " +
			"Line numbers are 1-based; context_lines is capped at 20 (default 3). A line outside the file returns OUT_OF_RANGE. " +
			"Returns {ok, path, line, start_line, end_line, total_lines, snippet}.",
		Params_: tools.Obj(map[string]any{
			"path": tools.Str("Source file path, globally relative to the artifacts root (e.g. \"landing/index.html\") or absolute under that root."),
			"line": tools.Map{
				"type":        "integer",
				"minimum":     1,
				"description": "1-based line number to centre the snippet on.",
			},
			"context_lines": tools.Map{
				"type":        "integer",
				"minimum":     0,
				"maximum":     maxArtifactContextLines,
				"default":     defaultArtifactContextLines,
				"description": "Lines of context before and after the target line (0-20, default 3).",
			},
		}, "path", "line"),
		CanParallel_: true,
		ReadOnly_:    true,
	}
}

func (t *sourceGetTool) Call(_ context.Context, _ string, arguments string) (string, error) {
	var args struct {
		Path         string `json:"path"`
		Line         int    `json:"line"`
		ContextLines int    `json:"context_lines"`
	}
	if err := json.Unmarshal([]byte(arguments), &args); err != nil {
		return fail(codeInvalidArg, "invalid arguments: "+err.Error()), nil
	}
	rel, err := t.s.entryRel(args.Path)
	if err != nil {
		return fail(codeEntryOutside, "path must be <slug>/... under the global artifacts root"), nil
	}
	abs := t.s.entryAbs(rel)
	info, serr := os.Stat(abs)
	if serr != nil || !info.Mode().IsRegular() {
		return fail(codeEntryMissing, "source file not found: "+rel), nil
	}
	if info.Size() > maxArtifactFileBytes {
		return fail(codeTooLarge, rel+" is larger than the read limit"), nil
	}
	data, rerr := os.ReadFile(abs)
	if rerr != nil {
		return fail(codeEntryMissing, "cannot read "+rel+": "+rerr.Error()), nil
	}
	lines := artifactSourceLines(data)
	if args.Line < 1 || args.Line > len(lines) {
		return fail(codeOutOfRange, fmt.Sprintf("line %d is outside %s (1-%d)", args.Line, rel, len(lines))), nil
	}
	ctxn := args.ContextLines
	if ctxn < 0 {
		ctxn = 0
	}
	if ctxn > maxArtifactContextLines {
		ctxn = maxArtifactContextLines
	}
	if ctxn == 0 && args.ContextLines == 0 {
		ctxn = defaultArtifactContextLines
	}
	start := args.Line - ctxn
	if start < 1 {
		start = 1
	}
	end := args.Line + ctxn
	if end > len(lines) {
		end = len(lines)
	}
	return ok(map[string]any{
		"path":        rel,
		"line":        args.Line,
		"start_line":  start,
		"end_line":    end,
		"total_lines": len(lines),
		"snippet":     strings.Join(lines[start-1:end], "\n"),
	}), nil
}

// artifactSourceLines 按行切分（\n 与 \r\n 都是行尾；末尾换行不产生空行）。
func artifactSourceLines(data []byte) []string {
	s := strings.ReplaceAll(string(data), "\r\n", "\n")
	s = strings.TrimSuffix(s, "\n")
	if s == "" {
		return nil
	}
	return strings.Split(s, "\n")
}

// —————————————————————————— source_find ——————————————————————————

type sourceFindTool struct {
	artifactTool
	s *artifactTools
}

func (s *artifactTools) sourceFindBase() tools.BaseTool {
	return tools.BaseTool{
		Name_: "source_find",
		Description_: "Case-insensitive text search across the artifact SOURCE files (under the global artifacts root), returning at most 5 candidates. " +
			"Use it to locate where something lives before source_get/artifact_edit — it answers \"which artifact file contains this text\" without scanning the whole workspace. " +
			"Returns {ok, candidates:[{path, line, text}], truncated}; an empty candidate list means no match.",
		Params_: tools.Obj(map[string]any{
			"query": tools.Str("Text to look for (case-insensitive substring match)."),
		}, "query"),
		CanParallel_: true,
		ReadOnly_:    true,
	}
}

func (t *sourceFindTool) Call(_ context.Context, _ string, arguments string) (string, error) {
	var args struct {
		Query string `json:"query"`
	}
	if err := json.Unmarshal([]byte(arguments), &args); err != nil {
		return fail(codeInvalidArg, "invalid arguments: "+err.Error()), nil
	}
	query := strings.TrimSpace(args.Query)
	if query == "" {
		return fail(codeInvalidArg, "query is required"), nil
	}
	needle := strings.ToLower(query)
	root := t.s.artifactsRoot()
	if root == "" {
		return fail(codeStoreUnavailable, "artifacts root is not wired in this host"), nil
	}
	if info, err := os.Stat(root); err != nil || !info.IsDir() {
		return ok(map[string]any{"candidates": []map[string]any{}, "truncated": false}), nil
	}
	type candidate struct {
		Path string `json:"path"`
		Line int    `json:"line"`
		Text string `json:"text"`
	}
	candidates := make([]candidate, 0, maxArtifactSourceFindCandidates)
	truncated := false
	walkErr := filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			// 单个不可读条目不该让整次搜索失败（噪声目录/权限），跳过。
			if d != nil && d.IsDir() {
				return fs.SkipDir
			}
			return nil
		}
		if d.IsDir() {
			if p != root {
				// 全局根的第一层是**产物源码**目录；版本库内部（index.json / idx /
				// blobs / scratch / exports / art_*）不是产物，也不该被扫。
				if filepath.Dir(p) == root && !isArtifactEntry(d.Name()+"/x") {
					return fs.SkipDir
				}
				if artifactNoiseDir(d.Name()) {
					return fs.SkipDir
				}
			}
			return nil
		}
		if !d.Type().IsRegular() || artifactNoiseFile(d.Name()) {
			return nil
		}
		if info, ierr := d.Info(); ierr == nil && info.Size() > maxArtifactFileBytes {
			return nil
		}
		data, rerr := os.ReadFile(p)
		if rerr != nil {
			return nil
		}
		if !utf8.Valid(data) {
			return nil // 二进制不参与文本搜索
		}
		rel, rerr := artifacts.RelFromRoot(t.s.artifactsRoot(), p)
		if rerr != nil || !isArtifactEntry(rel) {
			return nil
		}
		if rerr != nil {
			return nil
		}
		for i, line := range artifactSourceLines(data) {
			if !strings.Contains(strings.ToLower(line), needle) {
				continue
			}
			text := strings.TrimSpace(line)
			if len([]rune(text)) > maxArtifactSourceLine {
				text = string([]rune(text)[:maxArtifactSourceLine]) + "…"
			}
			candidates = append(candidates, candidate{Path: rel, Line: i + 1, Text: text})
			if len(candidates) >= maxArtifactSourceFindCandidates {
				truncated = true
				return fs.SkipAll
			}
		}
		return nil
	})
	if walkErr != nil && !errors.Is(walkErr, fs.SkipAll) {
		return fail(codeEntryMissing, "search failed: "+walkErr.Error()), nil
	}
	return ok(map[string]any{"candidates": candidates, "truncated": truncated}), nil
}
