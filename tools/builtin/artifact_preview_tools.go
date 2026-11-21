package builtin

// artifact_preview_tools.go —— 预览运行时的读工具（preview_locate / preview_inspect /
// preview_screenshot）。
//
// 它们读的是**运行时**事实，静态解析 HTML 得不到：selector 命中哪个元素（受脚本改 DOM 影响）、
// 元素此刻的 computed styles 与 rect（受布局/继承影响）。执行能力来自宿主注入的
// `ArtifactDeps.Eval`（bridge → 渲染层 → Electron executeJavaScript）；本文件只负责
// 构造**受控的**表达式（参数一律经 JSON 编码，不做字符串拼接拼进代码）与裁剪结果。
// preview_screenshot 走另一条通道（`ArtifactDeps.Capture`：图不是 JSON，塞不进 Eval 的
// 256KB 预算），但同一族纪律：通道缺失 → PROBE_UNAVAILABLE，绝不静默回空结果。

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"os"
	"strings"

	"github.com/seven7628/hai-harness/core"
	"github.com/seven7628/hai-harness/tools"
)

// probeUnavailableCode 没有运行时通道时的稳定错误码（与 STORE_UNAVAILABLE 同一族）。
//
// 为什么不静默返回空结果：模型会以为"页面上没有这个元素"，进而去改一个它根本没看到的页面。
const probeUnavailableCode = "PROBE_UNAVAILABLE"

// previewLocateScript 按 selector 找第一个元素，返回身份与几何。
//
// 返回字段刻意只有"能行动"的那几个：nid（精确编辑的钥匙）、tag/selector（人可读）、
// text（前 120 字，用来确认是不是那个元素）、rect（画布/截图对齐用）。
const previewLocateScript = `(function(sel){
  var el = null;
  try { el = document.querySelector(sel); } catch (e) { return { ok:false, error:'bad selector: ' + e.message }; }
  if (!el) return { ok:true, found:false };
  var r = el.getBoundingClientRect();
  var t = (el.textContent || '').replace(/\s+/g, ' ').trim();
  if (t.length > 120) t = t.slice(0, 120) + '…';
  return { ok:true, found:true,
    nid: el.getAttribute('data-nid') || '',
    tag: (el.tagName || '').toLowerCase(),
    text: t,
    selector: sel,
    rect: { x: Math.round(r.left), y: Math.round(r.top), width: Math.round(r.width), height: Math.round(r.height) }
  };
})`

// previewInspectScript 取某个元素的 computed styles（白名单字段）与几何。
//
// 只取白名单而不是整个 CSSStyleDeclaration：几百个属性塞进上下文既贵又没用，
// 而且会诱导模型去改与设计系统无关的属性。
const previewInspectScript = `(function(target){
  var el = null;
  try {
    el = target.nid ? document.querySelector('[data-nid="' + target.nid + '"]') : document.querySelector(target.selector);
  } catch (e) { return { ok:false, error:'bad selector: ' + e.message }; }
  if (!el) return { ok:true, found:false };
  var cs = window.getComputedStyle(el);
  var keys = ['display','color','background-color','font-size','font-weight','line-height',
              'margin','padding','border-radius','box-shadow','position','z-index','opacity'];
  var styles = {};
  for (var i = 0; i < keys.length; i++) { styles[keys[i]] = cs.getPropertyValue(keys[i]); }
  var r = el.getBoundingClientRect();
  var t = (el.textContent || '').replace(/\s+/g, ' ').trim();
  if (t.length > 120) t = t.slice(0, 120) + '…';
  return { ok:true, found:true, nid: el.getAttribute('data-nid') || '',
    tag: (el.tagName || '').toLowerCase(), text: t,
    rect: { x: Math.round(r.left), y: Math.round(r.top), width: Math.round(r.width), height: Math.round(r.height) },
    styles: styles };
})`

// probeResult 一次运行时求值的结果（工具响应的统一形状）。
type probeResult struct {
	OK     bool            `json:"ok"`
	Found  bool            `json:"found"`
	Code   string          `json:"code,omitempty"`
	Error  string          `json:"error,omitempty"`
	NID    string          `json:"nid,omitempty"`
	Tag    string          `json:"tag,omitempty"`
	Text   string          `json:"text,omitempty"`
	Rect   json.RawMessage `json:"rect,omitempty"`
	Styles json.RawMessage `json:"styles,omitempty"`
}

// failProbe 失败结果（与既有 fail/failWith 同一 JSON 形状：ok/code/message）。
func failProbe(code, message string) (string, error) {
	return fail(code, message), nil
}

// runProbe 调一次宿主求值通道，并把错误翻译成模型能行动的形状。
func (s *artifactTools) runProbe(ctx context.Context, srcPath, script string) (string, error) {
	if s.d.Eval == nil {
		return failProbe(probeUnavailableCode,
			"运行时通道不可用：请先在右栏打开这个产物（预览标签）后重试；若仍失败，说明宿主未装配 artifact:evaluate")
	}
	raw, err := s.d.Eval(ctx, srcPath, script)
	if err != nil {
		// 视图没打开是最常见的失败：明确告诉模型"先让用户在右栏打开这个产物"。
		low := strings.ToLower(err.Error())
		// 宿主用两种措辞表达"没有视图"：bridge 的 ErrPreviewEvalUnavailable 与渲染层的
		// "no matching preview view"。两者都该翻译成同一条行动建议。
		if errors.Is(err, errProbeNoView) || strings.Contains(low, "unavailable") || strings.Contains(low, "no matching preview view") {
			return failProbe(probeUnavailableCode,
				"没有可读取的预览视图：请先在右栏打开这个产物（预览标签），再调用本工具")
		}
		// 其余（JS 抛错/超时）原样回给模型：它需要知道是表达式错了还是页面卡住。
		return failProbe("PROBE_FAILED", err.Error())
	}
	return string(raw), nil
}

// errProbeNoView 宿主侧"找不到视图"的哨兵（由 bridge 的求值通道返回）。
var errProbeNoView = errors.New("no matching preview view")

// ---------- preview_locate ----------

type previewLocateTool struct {
	artifactTool
	s *artifactTools
}

func (s *artifactTools) previewLocateBase() tools.BaseTool {
	return tools.BaseTool{
		Name_: "preview_locate",
		Description_: "Locate an element in the user's currently open artifact preview by CSS selector. " +
			"Returns {ok, found, nid?, tag?, text?, rect?} where nid is the stable element id used by artifact_edit. " +
			"Use it when the user refers to something on the page (\"这个标题\") and you need its exact identity. " +
			"Requires the artifact preview to be open; otherwise returns PROBE_UNAVAILABLE.",
		Params_: tools.Obj(map[string]any{
			"selector": map[string]any{"type": "string", "description": "CSS selector, e.g. '#hero > h1' or '.card .title'"},
			"src_path": map[string]any{"type": "string", "description": "Optional artifact tab identity (artifact:<id>[@vN]); omit for the active preview"},
		}, "selector"),
		CanParallel_: true,
		ReadOnly_:    true,
	}
}

func (t *previewLocateTool) Call(ctx context.Context, _ string, args string) (string, error) {
	var in struct {
		Selector string `json:"selector"`
		SrcPath  string `json:"src_path"`
	}
	if err := json.Unmarshal([]byte(args), &in); err != nil {
		return failProbe(codeOutOfRange, "参数不是合法 JSON: "+err.Error())
	}
	sel := strings.TrimSpace(in.Selector)
	if sel == "" {
		return failProbe(codeOutOfRange, "selector 不能为空")
	}
	selJSON, _ := json.Marshal(sel) // 参数一律 JSON 编码后拼进表达式（防注入/引号问题）
	return t.s.runProbe(ctx, in.SrcPath, previewLocateScript+"("+string(selJSON)+");")
}

// ---------- preview_inspect ----------

type previewInspectTool struct {
	artifactTool
	s *artifactTools
}

func (s *artifactTools) previewInspectBase() tools.BaseTool {
	return tools.BaseTool{
		Name_: "preview_inspect",
		Description_: "Read computed styles (color/background/font/spacing/radius/position…) and the box of ONE element in the open artifact preview. " +
			"Identify it by data-nid (preferred, from preview_locate) or by CSS selector. " +
			"Returns {ok, found, nid, tag, text, rect, styles}. Use it before changing visual properties so you match the design system.",
		Params_: tools.Obj(map[string]any{
			"nid":      map[string]any{"type": "string", "description": "data-nid of the element (preferred)"},
			"selector": map[string]any{"type": "string", "description": "CSS selector (used when nid is empty)"},
			"src_path": map[string]any{"type": "string", "description": "Optional artifact tab identity; omit for the active preview"},
		}),
		CanParallel_: true,
		ReadOnly_:    true,
	}
}

func (t *previewInspectTool) Call(ctx context.Context, _ string, args string) (string, error) {
	var in struct {
		NID      string `json:"nid"`
		Selector string `json:"selector"`
		SrcPath  string `json:"src_path"`
	}
	if err := json.Unmarshal([]byte(args), &in); err != nil {
		return failProbe(codeOutOfRange, "参数不是合法 JSON: "+err.Error())
	}
	nid := strings.TrimSpace(in.NID)
	sel := strings.TrimSpace(in.Selector)
	if nid == "" && sel == "" {
		return failProbe(codeOutOfRange, "nid 与 selector 至少给一个")
	}
	target, _ := json.Marshal(map[string]string{"nid": nid, "selector": sel})
	return t.s.runProbe(ctx, in.SrcPath, previewInspectScript+"("+string(target)+");")
}

// ---------- preview_screenshot ----------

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
			"full_page": map[string]any{"type": "boolean", "default": false, "description": "Capture the full scrollable page (expensive)."},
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
	// 没有截图通道（SDK 直接装配 / 宿主未接 artifact:capture）：告诉模型下一步怎么走，
	// 而不是回一张空白图 —— 后者会让它"看图确认"一个根本没看到的页面。
	if t.s.d.Capture == nil {
		return failProbe(probeUnavailableCode, "截图通道不可用：请先在右栏打开这个产物（预览标签）后重试")
	}
	res, err := t.s.d.Capture(ctx, in.SrcPath, strings.TrimSpace(in.Selector), in.FullPage)
	if err != nil {
		return failProbe(probeUnavailableCode, "截图失败："+err.Error())
	}
	data, err := os.ReadFile(res.Path)
	if err != nil {
		// 图已经生成了（Capture 成功）但读不动：这是宿主环境问题，不是模型参数问题。
		return failProbe("PROBE_FAILED", "截图已生成但读取失败："+err.Error())
	}
	// 模型"看见"的入口：图片块（ImageSink 由引擎在每次调用前注入，nil 安全）。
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
