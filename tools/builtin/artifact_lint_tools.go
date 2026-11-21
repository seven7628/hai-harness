package builtin

// artifact_lint_tools.go —— tokens lint 工具（D3-A Slice 4，实施计划 §4）。
//
// 只有一条：`artifact_lint`。它**只读**（PlanSafe + ReadOnly_）：lint 的输入是版本库里
// 已经发布的一版字节，输出是一份报告，一个字节都不写。
//
// 三个刻意的选择：
//  1. **lint 的是版本，不是工作区源码**。模型问"这一版有没有硬编码颜色"，答案必须来自
//     这一版的字节；拿当前磁盘源码去判旧版本，会把"发布之后才改的"算到旧版本头上。
//  2. **报告就是返回值，`ok` 表示"没有问题"**（不是"调用成功"）。`ok:false` + issues
//     是一次成功的检查发现了问题；调用失败走 `{ok:false, code, message}`（§6.2）。
//     这两种 ok:false 靠有没有 `code` 区分，描述里写明。
//  3. **截断如实回报**（`truncated` + `warnings`）：200 条/单规则 40 条是给人看的量级，
//     模型需要知道"还有没列出来的"，否则会把"只报了 40 条"当成"只有 40 处"。

import (
	"context"
	"encoding/json"
	"errors"
	"strings"

	"github.com/seven7628/hai-harness/artifacts"
	"github.com/seven7628/hai-harness/tools"
)

type artifactLintTool struct {
	artifactTool
	s *artifactTools
}

func (s *artifactTools) lintBase() tools.BaseTool {
	return tools.BaseTool{
		Name_: "artifact_lint",
		Description_: "Lint a design artifact version for hard-coded tokens. Read-only; nothing is written. " +
			"Scans the flat boards (boards/<id>.html) of the given version (omit `version` for latest) and reports: " +
			"L1_COLOR_LITERAL (error: raw #hex/rgb()/hsl() in a style attribute or <style> block), " +
			"L2_HARDCODED_SIZE (warn: raw font-size/margin*/padding*/gap numbers), " +
			"L3_Z_INDEX (warn: raw z-index), L4_INLINE_STYLE (warn: style=\"…\" attribute), " +
			"L5_NID_MISSING (error: a board that was not stamped, so it has no data-nid), " +
			"L6_UNKNOWN_TOKEN (error: var(--x) that the artifact's design-system.json does not define). " +
			"Exact design-token values and var(--…) references are allowed. Without a design system, L6 collapses into one warning instead of one error per var. " +
			"Returns {ok, artifact_id, version, version_id, kind, boards, counts:{error,warn}, issues:[{rule,severity,file,line,col,message,snippet}], truncated, tokens, warnings}. " +
			"`ok` is false when the lint found errors — the call itself still succeeded. " +
			"Capped at 200 files / 2MB per file / 200 issues (40 per rule); `truncated:true` means results are incomplete. " +
			"Errors: ARTIFACT_NOT_FOUND, VERSION_GONE, UNSUPPORTED (not a design artifact), STORE_UNAVAILABLE.",
		Params_: tools.Obj(map[string]any{
			"artifact_id": tools.Str("Artifact id (\"art_…\"). Required."),
			"version": tools.Map{
				"type":        "integer",
				"minimum":     1,
				"description": "Version to lint. Omit for the latest version.",
			},
		}, "artifact_id"),
		CanParallel_: true,
		ReadOnly_:    true,
	}
}

func (t *artifactLintTool) Call(_ context.Context, _ string, arguments string) (string, error) {
	var args struct {
		ArtifactID string `json:"artifact_id"`
		Version    int    `json:"version"`
	}
	if err := json.Unmarshal([]byte(arguments), &args); err != nil {
		return fail(codeInvalidArg, "invalid arguments: "+err.Error()), nil
	}
	id := artifacts.ArtifactID(strings.TrimSpace(args.ArtifactID))
	if id == "" {
		return fail(codeInvalidArg, "artifact_id is required"), nil
	}
	if args.Version < 0 {
		return fail(codeInvalidArg, "version must be a positive integer (omit it for latest)"), nil
	}
	if t.s.d.Store == nil {
		return fail(codeStoreUnavailable, "artifact store is not available in this host"), nil
	}
	rep, err := t.s.d.Store.LintVersion(id, args.Version)
	if err != nil {
		switch {
		case errors.Is(err, artifacts.ErrArtifactNotFound):
			return fail(codeArtifactNotFound, "artifact not found: "+string(id)), nil
		case errors.Is(err, artifacts.ErrVersionNotFound):
			return fail(codeVersionGone, "version is no longer available: "+err.Error()), nil
		case errors.Is(err, artifacts.ErrLintNotDesign):
			return fail(codeUnsupported, "artifact_lint only applies to design artifacts: "+err.Error()), nil
		default:
			return fail(codeStoreUnavailable, "lint: "+err.Error()), nil
		}
	}
	// 报告自带 `ok`（= 没有 error），直接平铺返回：形状见 LintReport 的 json tag。
	return okView(rep), nil
}
