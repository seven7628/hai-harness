package builtin

// artifact_design_tools.go —— 设计系统的读工具（D3-A Slice 3，实施计划 §5 / §17.4 / §17.9）。
//
// 只有一条：`designsystem_get`。它是**只读**的（PlanSafe + ReadOnly_），因为它做的事
// 就是"把产物根下的 design-system.json 读出来交给模型"——写这个文件走 write_file /
// artifact_edit，这里不提供第二条写路径（两条写路径 = 两份校验）。
//
// 三个刻意的选择：
//  1. **没有选择器时给全量 + 预算**。§17.9 的 2K token 摘要靠截断实现，而不是靠"只给
//     前 N 个"：截断会如实回报 `truncated` + `warnings`，模型知道还有东西没看到，可以
//     用 token/component 精确取（这是唯一能"取回被截掉的部分"的路径）。
//  2. **错误码与 bridge 一致**（DESIGN_SYSTEM_INVALID / TOKEN_NOT_FOUND /
//     COMPONENT_NOT_FOUND / NOT_FOUND）：同一份文件，工具与命令给出的失败原因必须能
//     对得上，否则"模型看到的"和"用户看到的"是两个世界。
//  3. **NOT_FOUND 同时覆盖"产物不存在"与"没有设计系统"**（§17.4 原文：缺文件时返回
//     NOT_FOUND）。两者修法不同（前者去发布、后者去建文件），所以文案必须说清是哪一种。

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"strings"

	"github.com/seven7628/hai-harness/artifacts"
	"github.com/seven7628/hai-harness/tools"
)

// 设计系统读路径的错误码（与 desktop/bridge 的 artifact_cmd_design_get 同一组字符串）。
const (
	codeDesignSystemInvalid = "DESIGN_SYSTEM_INVALID"
	codeTokenNotFound       = "TOKEN_NOT_FOUND"
	codeComponentNotFound   = "COMPONENT_NOT_FOUND"
	// codeNotFound "没有设计系统"（§17.4）。与 codeArtifactNotFound 分开：后者的语义是
	// "这个产物不存在"，而本工具的 NOT_FOUND 还包含"产物在、但没有 design-system.json"。
	codeNotFound = "NOT_FOUND"
)

type designSystemGetTool struct {
	artifactTool
	s *artifactTools
}

func (s *artifactTools) designSystemGetBase() tools.BaseTool {
	return tools.BaseTool{
		Name_: "designsystem_get",
		Description_: "Read an artifact's design system (design-system.json at the artifact root: colors, spacing, radius, font, shadow, z tokens + components). " +
			"Read-only; nothing is written. " +
			"With no selector it returns every token and component, trimmed to a ~2K-token budget with `truncated` and `warnings` telling you what was cut. " +
			"Pass `token` (\"color.fg\", \"--color-fg\", or a bare name that is unique across categories) or `component` (id, e.g. \"card\") to get just that entry. " +
			"Errors: NOT_FOUND (no artifact / no design system), DESIGN_SYSTEM_INVALID (file exists but does not parse), TOKEN_NOT_FOUND, COMPONENT_NOT_FOUND, INVALID_ARG (ambiguous bare token name).",
		Params_: tools.Obj(map[string]any{
			"artifact_id": tools.Str("Artifact id (\"art_…\"). Required."),
			"token": tools.Str("Optional token selector: \"color.fg\" (category.name), \"--color-fg\" (CSS variable), " +
				"or a bare name when it is unique across categories. Returns just that token."),
			"component": tools.Str("Optional component id (e.g. \"card\"). Returns just that component."),
		}, "artifact_id"),
		CanParallel_: true,
		ReadOnly_:    true,
	}
}

func (t *designSystemGetTool) Call(_ context.Context, _ string, arguments string) (string, error) {
	var args struct {
		ArtifactID string `json:"artifact_id"`
		Token      string `json:"token"`
		Component  string `json:"component"`
	}
	if err := json.Unmarshal([]byte(arguments), &args); err != nil {
		return fail(codeInvalidArg, "invalid arguments: "+err.Error()), nil
	}
	id := artifacts.ArtifactID(strings.TrimSpace(args.ArtifactID))
	if id == "" {
		return fail(codeInvalidArg, "artifact_id is required"), nil
	}
	token := strings.TrimSpace(args.Token)
	component := strings.TrimSpace(args.Component)
	if token != "" && component != "" {
		return fail(codeInvalidArg, "pass token or component, not both"), nil
	}
	if t.s.d.Store == nil {
		return fail(codeStoreUnavailable, "artifact store is not available in this host"), nil
	}
	a, err := t.s.d.Store.Get(id)
	if err != nil {
		if errors.Is(err, artifacts.ErrArtifactNotFound) {
			return fail(codeNotFound, "artifact not found: "+string(id)), nil
		}
		return fail(codeStoreUnavailable, "read artifact: "+err.Error()), nil
	}
	// 源码优先、镜像兜底（唯一实现在 artifacts.LoadDesignSystem）：工具的语义是对
	// **当前产物区**读，磁盘领先是正常状态。
	ds, src, lerr := artifacts.LoadDesignSystem(t.s.d.ArtifactsRoot, t.s.d.Store, a)
	if lerr != nil {
		switch {
		case errors.Is(lerr, artifacts.ErrDesignSystemInvalid):
			return fail(codeDesignSystemInvalid, lerr.Error()), nil
		case errors.Is(lerr, artifacts.ErrDesignSystemNotFound):
			return fail(codeNotFound, lerr.Error()), nil
		default:
			return fail(codeStoreUnavailable, "read design system: "+lerr.Error()), nil
		}
	}
	if token != "" {
		lk := ds.LookupToken(token)
		if !lk.Found {
			if len(lk.Candidates) > 0 {
				return failWith(codeInvalidArg,
					"token name \""+token+"\" is ambiguous; use one of: "+strings.Join(lk.Candidates, ", "),
					map[string]any{"candidates": lk.Candidates}), nil
			}
			return fail(codeTokenNotFound, "token not found: "+token), nil
		}
		return okView(artifacts.BuildDesignSystemTokenResult(id, src, ds, lk.Token)), nil
	}
	if component != "" {
		c, found := ds.Component(component)
		if !found {
			return fail(codeComponentNotFound, "component not found: "+component), nil
		}
		return okView(artifacts.BuildDesignSystemComponentResult(id, src, ds, c)), nil
	}
	return okView(artifacts.BuildDesignSystemSnapshot(id, src, ds, artifacts.DesignSystemBudgetChars)), nil
}

// okView 把一个读模型结构体包成 `{ok:true, ...字段}`。
//
// 为什么不用 ok(map[...]any)：三种读模型（全量/单 token/单组件）共享信封，手抄一遍
// 字段名就等于维护三份会漂移的 JSON 契约；这里让结构体的 tag 做唯一事实。
func okView(v any) string {
	b, err := json.Marshal(v)
	if err != nil {
		return fail(codeInvalidArg, "encode result: "+err.Error())
	}
	out := map[string]any{"ok": true}
	// UseNumber：token 值里可能有大整数（z 分类），走 float64 会改掉它的字面量。
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.UseNumber()
	if err := dec.Decode(&out); err != nil {
		return fail(codeInvalidArg, "encode result: "+err.Error())
	}
	b, err = json.Marshal(out)
	if err != nil {
		return fail(codeInvalidArg, "encode result: "+err.Error())
	}
	return string(b)
}
