package builtin

// image_gen 内置工具（2026-12-10，图像输出 P1；2026-12-16 P2 加图生图/编辑）。
//
// 它是 chat_completions / anthropic 模型「也能生图」的唯一形态（Responses 走
// hosted `image_generation`，那条路不经过这个工具）。
//
// ## 结果长什么样
//
//   - **媒体块**（经 tools.MediaSink 交回引擎）：`core.Content{Type:"image", Ref:&ref,
//     MimeType, Placeholder, Wire:inline}` —— 字节在 media.Store，块里只有引用。
//     Wire=inline 表示「请求时把字节读出来发给模型」（模型要真的看见它刚画的图）；
//     历史里这条 tool 消息只存引用（零字节）。
//   - **文本**：一行人可读摘要，带 `med_<sha16>`，**绝不含绝对路径**（文本进模型上下文、
//     进缓存前缀；换台机器/换个工作区根，字节就变了 —— 设计文档 §5.6）。
//
// ## 图生图 / 编辑（reference 参数）
//
// `reference: ["med_ab12…", "assets/cat.png"]`：
//   - `med_<sha16>`：媒体库里的图（上一轮 image_gen 的结果，或用户上传图在线上
//     占位符里给出的 id —— 见 agents/media_wire.go 的 user 占位符注入）；
//   - 工作区相对路径 / 工作区内绝对路径：模型明确指名的文件（`..` 与软链逃逸拒绝）。
// 后端容量由 media.MaxReferences 声明（ComfyUI=1；gpt-image=16；dall-e-2=1；
// dall-e-3=0）：参数层就报「最多几张」或 media_unsupported，不拿上游 400 当正常路径。
// 产出块的 Origin.Source = "derived"、Origin.Reference = 首张参考图的 sha。
//
// ## 失败面
//
// 一律 TOOL_ERROR 信封 + 分类码（media_refused / media_quota / media_timeout /
// media_too_large / media_unsupported / media_generation_failed / invalid_arguments），
// 模型能看到原因，据此改参数重试或如实告诉用户 —— 不静默、不抛一句笼统的「生成失败」。
//
// ## 进度
//
// 经 events.ToolOutput（尾部帧，替换语义）报阶段：submitted → sampling → saving。
// 有真实 step 数（ComfyUI）时带上 Value/Max；没有就只报阶段 —— 不编百分比。

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/seven7628/hai-harness/core"
	"github.com/seven7628/hai-harness/events"
	"github.com/seven7628/hai-harness/media"
	"github.com/seven7628/hai-harness/tools"
)

const (
	imageGenToolName       = "image_gen"
	defaultImageGenTimeout = 3 * time.Minute
	imageGenMaxCount       = 4
	// imageGenMaxReferences 工具 schema 层的参考图上限（成本/上下文预算；后端容量
	// 可能更小，由 media.MaxReferences 决定，二者取小）。
	imageGenMaxReferences = 4
)

// ImageMediaStore 是 image_gen 对媒体库的最小依赖（*media.Store 满足）。
type ImageMediaStore interface {
	Put(ctx context.Context, data []byte, mime, alt string, origin *core.MediaOrigin) (core.MediaRef, error)
	LookupID(id string) (media.Record, bool)
	Read(sha string) ([]byte, error)
}

// ImageGenTool 文生图 / 图生图工具。
type ImageGenTool struct {
	tools.BaseTool
	store         ImageMediaStore
	backend       media.ImageBackend
	timeout       time.Duration
	now           func() time.Time
	workspaceRoot string // reference 的路径锚点（空 = 只接受 med_ id）
}

// NewImageGenTool 构造 image_gen 工具。store/backend 任一为 nil 时工具仍可注册，
// 但调用会以 media_unsupported 失败（不静默返回空图）。
func NewImageGenTool(store ImageMediaStore, backend media.ImageBackend) *ImageGenTool {
	t := &ImageGenTool{store: store, backend: backend, timeout: defaultImageGenTimeout}
	t.BaseTool = tools.BaseTool{
		Name_: imageGenToolName,
		Description_: "Generate an image from a text prompt (text-to-image), or edit/build on existing image(s) when `reference` is given (image-to-image). " +
			"Use this when the user asks you to draw, paint, design, generate, edit or restyle a picture, illustration, icon or photo. " +
			"Returns the generated image (you will see it) plus a `med_<id>` reference; the image is stored locally in the media library.",
		Params_: tools.Obj(map[string]any{
			"prompt": tools.Str("Detailed description of the image to generate (subject, style, composition, lighting), or of the edit to apply when `reference` is given."),
			"size": tools.Map{
				"type":        "string",
				"description": "Image size as WIDTHxHEIGHT (e.g. 1024x1024, 1536x1024, 1024x1536) or auto.",
				"enum":        []string{"auto", "1024x1024", "1536x1024", "1024x1536"},
			},
			"quality": tools.Map{
				"type":        "string",
				"description": "Quality tier: low is faster/cheaper, high is more detailed.",
				"enum":        []string{"auto", "low", "medium", "high"},
			},
			"n": tools.Map{
				"type":        "integer",
				"description": "How many images to generate (1-4, default 1).",
				"minimum":     1,
				"maximum":     imageGenMaxCount,
			},
			"reference": tools.Map{
				"type":        "array",
				"maxItems":    imageGenMaxReferences,
				"items":       map[string]any{"type": "string"},
				"description": "Optional reference image(s) to edit or build on (image-to-image). Each entry is a media id like `med_ab12cd34ef56` (from a previous image_gen result or an `[uploaded image · med_…]` label), or an image path inside the workspace (e.g. `assets/cat.png`). Omit for text-to-image.",
			},
		}, "prompt"),
		CanParallel_: true,
	}
	return t
}

// WithWorkspaceRoot 设定参考图路径解析的工作区根（相对路径锚点；空 = 拒绝路径引用）。
// 链式返回自身，便于装配点一行写完。
func (t *ImageGenTool) WithWorkspaceRoot(root string) *ImageGenTool {
	t.workspaceRoot = strings.TrimSpace(root)
	return t
}

// ToolTimeout 实现 tools.ToolTimeoutProvider：图像生成 30-120s，低于引擎 5min 兜底，
// 但高于旧 30s 默认（否则大图会固定被掐断）。掐断时按 media_timeout 失败。
func (t *ImageGenTool) ToolTimeout() time.Duration { return t.timeout }

type imageGenArgs struct {
	Prompt    string   `json:"prompt"`
	Size      string   `json:"size"`
	Quality   string   `json:"quality"`
	N         int      `json:"n"`
	Reference []string `json:"reference"`
}

func (t *ImageGenTool) ValidParams(_ context.Context, _, arguments string) error {
	var a imageGenArgs
	if err := json.Unmarshal([]byte(arguments), &a); err != nil {
		return invalidJSON(imageGenToolName, err.Error())
	}
	if strings.TrimSpace(a.Prompt) == "" {
		return requiredArgument(imageGenToolName, "prompt")
	}
	if a.N < 0 || a.N > imageGenMaxCount {
		return recoveryError("invalid_arguments", "correct_arguments",
			fmt.Sprintf("n must be between 1 and %d", imageGenMaxCount),
			"Set n to a value between 1 and 4 and retry.")
	}
	if s := strings.TrimSpace(a.Size); s != "" && s != "auto" {
		if _, _, ok := splitImageSize(s); !ok {
			return recoveryError("invalid_arguments", "correct_arguments",
				"size must look like 1024x1024 (WIDTHxHEIGHT) or auto",
				"Use one of auto / 1024x1024 / 1536x1024 / 1024x1536.")
		}
	}
	switch strings.TrimSpace(a.Quality) {
	case "", "auto", "low", "medium", "high":
	default:
		return recoveryError("invalid_arguments", "correct_arguments",
			"quality must be auto, low, medium or high",
			"Use one of auto / low / medium / high.")
	}
	if len(a.Reference) > imageGenMaxReferences {
		return recoveryError("invalid_arguments", "correct_arguments",
			fmt.Sprintf("at most %d reference images are supported", imageGenMaxReferences),
			fmt.Sprintf("Pass at most %d reference image(s) and retry.", imageGenMaxReferences))
	}
	for i, r := range a.Reference {
		if strings.TrimSpace(r) == "" {
			return recoveryError("invalid_arguments", "correct_arguments",
				fmt.Sprintf("reference[%d] is empty", i),
				"Each reference must be a med_<id> or a workspace image path.")
		}
	}
	if err := t.checkReferenceCapacity(len(a.Reference)); err != nil {
		return err
	}
	return nil
}

// checkReferenceCapacity 参数层的容量闸：后端不支持编辑 / 张数超过后端容量都在
// 发请求之前给出可行动错误（不拿上游 400 当正常路径）。
func (t *ImageGenTool) checkReferenceCapacity(n int) error {
	if n == 0 || t.backend == nil {
		return nil
	}
	capN := media.MaxReferences(t.backend)
	if capN <= 0 {
		return recoveryError("media_unsupported", "none",
			fmt.Sprintf("the configured image backend (%s / %s) does not support reference images (image editing)", t.backend.Name(), t.backend.Model()),
			"Omit `reference` to generate a new image from text, or switch to a reference-capable backend (gpt-image-* / dall-e-2 / ComfyUI).")
	}
	if n > capN {
		return recoveryError("invalid_arguments", "correct_arguments",
			fmt.Sprintf("the configured image backend (%s / %s) accepts at most %d reference image(s), got %d", t.backend.Name(), t.backend.Model(), capN, n),
			fmt.Sprintf("Pass at most %d reference image(s) and retry.", capN))
	}
	return nil
}

// Call 执行生成：解析参考图 → 后端 → 落库 → 媒体块进 MediaSink → 文本摘要回传模型。
func (t *ImageGenTool) Call(ctx context.Context, _, arguments string) (string, error) {
	var a imageGenArgs
	if err := json.Unmarshal([]byte(arguments), &a); err != nil {
		return "", invalidJSON(imageGenToolName, err.Error())
	}
	if strings.TrimSpace(a.Prompt) == "" {
		return "", requiredArgument(imageGenToolName, "prompt")
	}
	if t.backend == nil || t.store == nil {
		return "", recoveryError("media_unsupported", "none",
			"no image generation backend is configured",
			"Tell the user to configure an image-capable provider/model (or a ComfyUI endpoint) in the Provider settings.")
	}
	if len(a.Reference) > imageGenMaxReferences {
		return "", recoveryError("invalid_arguments", "correct_arguments",
			fmt.Sprintf("at most %d reference images are supported", imageGenMaxReferences),
			fmt.Sprintf("Pass at most %d reference image(s) and retry.", imageGenMaxReferences))
	}
	if err := t.checkReferenceCapacity(len(a.Reference)); err != nil {
		return "", err
	}
	refs, refIDs, err := t.resolveReferences(ctx, a.Reference)
	if err != nil {
		return "", err
	}
	req := media.ImageGenerateRequest{Prompt: a.Prompt, Size: a.Size, Quality: a.Quality, N: a.N, References: refs}
	imgs, err := t.backend.Generate(ctx, req, imageGenProgressEmitter(ctx))
	if err != nil {
		return "", imageGenFailure(err, ctx)
	}
	if len(imgs) == 0 {
		return "", imageGenFailure(errors.New("backend returned no images"), ctx)
	}
	sink := tools.MediaSinkFrom(ctx)
	now := time.Now
	if t.now != nil {
		now = t.now
	}
	source := "generated"
	var refSHA string
	if len(refs) > 0 {
		source = "derived"
		refSHA = sha256Hex(refs[0].Data)
	}
	var lines []string
	for _, img := range imgs {
		if len(img.Data) == 0 {
			continue
		}
		mime := strings.TrimSpace(img.Mime)
		if mime == "" {
			mime = "image/png"
		}
		alt := strings.TrimSpace(img.RevisedPrompt)
		if alt == "" {
			alt = strings.TrimSpace(a.Prompt)
		}
		if alt == "" {
			alt = "generated image"
		}
		origin := core.MediaOrigin{
			Source:        source,
			Tool:          imageGenToolName,
			Model:         t.backend.Model(),
			Prompt:        a.Prompt,
			RevisedPrompt: strings.TrimSpace(img.RevisedPrompt),
			Reference:     refSHA,
			Params:        imageGenParams(a, t.workspaceRoot),
			At:            now().UnixMilli(),
		}
		if n := t.backend.Name(); n != "" && n != "comfyui" {
			origin.Provider = n // 本地后端留空（MediaOrigin.Provider 的约定）
		}
		ref, err := t.store.Put(ctx, img.Data, mime, alt, &origin)
		if err != nil {
			return "", imageGenFailure(err, ctx)
		}
		block := core.Content{
			Type:        ref.Kind,
			Ref:         &ref,
			MimeType:    ref.Mime,
			Placeholder: media.RenderPlaceholder(ref),
			Wire:        core.WireInline, // 工具产出的图：模型要能看见（§5.4 表）
		}
		sink.Add(block)
		dim := ""
		if ref.Width > 0 && ref.Height > 0 {
			dim = fmt.Sprintf("%dx%d, ", ref.Width, ref.Height)
		}
		lines = append(lines, fmt.Sprintf("%s (%s%s, %s)", ref.ID, dim, ref.Mime, t.backend.Name()))
	}
	if len(lines) == 0 {
		return "", imageGenFailure(errors.New("backend returned only empty images"), ctx)
	}
	head := fmt.Sprintf("Generated %d image(s).", len(lines))
	if len(refIDs) > 0 {
		head = fmt.Sprintf("Edited %d image(s) using reference %s.", len(lines), strings.Join(refIDs, ", "))
	}
	// 文本里只出现 med_<id> 与尺寸/格式，**绝不出现路径**（见文件头注释）。
	return head + "\n" + strings.Join(lines, "\n"), nil
}

// resolvedRef 一张解析完的参考图 + 它的对外标识（进 origin/摘要；不是路径）。
type resolvedRef struct {
	img media.ReferenceImage
	id  string // med_xxx（路径引用按内容摘要算同一个 id）
}

// resolveReferences 把 `reference` 参数解析成字节：med_ id（媒体库）或工作区内图片路径。
// 找不到/不是图片 → invalid_arguments（模型可改正）；读取失败/超限 → 分类错误。
func (t *ImageGenTool) resolveReferences(ctx context.Context, raw []string) ([]media.ReferenceImage, []string, error) {
	if len(raw) == 0 {
		return nil, nil, nil
	}
	out := make([]media.ReferenceImage, 0, len(raw))
	ids := make([]string, 0, len(raw))
	for _, item := range raw {
		r, err := t.resolveOneReference(ctx, strings.TrimSpace(item))
		if err != nil {
			return nil, nil, err
		}
		out = append(out, r.img)
		ids = append(ids, r.id)
	}
	return out, ids, nil
}

func (t *ImageGenTool) resolveOneReference(ctx context.Context, raw string) (resolvedRef, error) {
	if raw == "" {
		return resolvedRef{}, recoveryError("invalid_arguments", "correct_arguments",
			"reference entry is empty", "Each reference must be a med_<id> or a workspace image path.")
	}
	if strings.HasPrefix(strings.ToLower(raw), "med_") {
		rec, ok := t.store.LookupID(raw)
		if !ok {
			return resolvedRef{}, recoveryError("invalid_arguments", "correct_arguments",
				fmt.Sprintf("unknown media reference %q", raw),
				"Use a med_<id> shown in an image placeholder or a previous image_gen result, or a workspace image path.")
		}
		data, err := t.store.Read(rec.SHA)
		if err != nil || len(data) == 0 {
			return resolvedRef{}, recoveryError("media_missing", "none",
				fmt.Sprintf("the reference image %s is missing from the media library", raw),
				"The referenced image is no longer on disk. Tell the user it cannot be edited; generate from text or ask for another image.")
		}
		mime := rec.Mime
		if mime == "" {
			// 记录里没写 mime（索引兜底扫描的旧行）：按字节重新嗅探。
			mime = media.SniffImageMime(data)
		}
		return resolvedRef{img: media.ReferenceImage{Data: data, Mime: mime}, id: core.MediaIDOf(rec.SHA)}, nil
	}
	data, err := t.readWorkspaceImage(raw)
	if err != nil {
		return resolvedRef{}, err
	}
	return resolvedRef{
		img: media.ReferenceImage{Data: data, Mime: media.MimeOfExt(filepath.Ext(raw))},
		id:  core.MediaIDOf(sha256Hex(data)),
	}, nil
}

// readWorkspaceImage 读工作区内的图片文件（拒绝逃逸：`..`、绝对路径出界、软链出界）。
// 返回错误是已带分类码的 TOOL_ERROR（模型可行动）。
func (t *ImageGenTool) readWorkspaceImage(raw string) ([]byte, error) {
	if t.workspaceRoot == "" {
		return nil, recoveryError("invalid_arguments", "correct_arguments",
			"workspace image paths are not available in this session",
			"Pass a med_<id> instead of a file path.")
	}
	root := t.workspaceRoot
	if !filepath.IsAbs(root) {
		abs, err := filepath.Abs(root)
		if err != nil {
			return nil, recoveryError("invalid_arguments", "correct_arguments", "workspace root is not usable", "Pass a med_<id> instead.")
		}
		root = abs
	}
	realRoot, err := filepath.EvalSymlinks(root)
	if err != nil {
		return nil, recoveryError("invalid_arguments", "correct_arguments", "workspace root is not readable", "Pass a med_<id> instead.")
	}
	cand := raw
	if !filepath.IsAbs(cand) {
		cand = filepath.Join(realRoot, cand)
	}
	real, err := filepath.EvalSymlinks(cand)
	if err != nil {
		return nil, recoveryError("invalid_arguments", "correct_arguments",
			fmt.Sprintf("reference image %q was not found in the workspace", raw),
			"Check the path (relative to the workspace root) or pass a med_<id>.")
	}
	rel, err := filepath.Rel(realRoot, real)
	if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) || filepath.IsAbs(rel) {
		return nil, recoveryError("invalid_arguments", "correct_arguments",
			fmt.Sprintf("reference image %q is outside the workspace", raw),
			"Only images inside the workspace (or med_<id> references) can be used.")
	}
	st, err := os.Stat(real)
	if err != nil || st.IsDir() {
		return nil, recoveryError("invalid_arguments", "correct_arguments",
			fmt.Sprintf("reference image %q is not a file", raw),
			"Point at an image file inside the workspace.")
	}
	if st.Size() > media.MaxAssetBytes {
		return nil, recoveryError("media_too_large", "correct_arguments",
			fmt.Sprintf("reference image %q is %d bytes, over the %d-byte cap", raw, st.Size(), int64(media.MaxAssetBytes)),
			"Use a smaller reference image (under 32MB) and retry.")
	}
	data, err := os.ReadFile(real)
	if err != nil {
		return nil, recoveryError("invalid_arguments", "correct_arguments",
			fmt.Sprintf("could not read reference image %q: %v", raw, err),
			"Check the path or pass a med_<id>.")
	}
	if len(data) == 0 {
		return nil, recoveryError("invalid_arguments", "correct_arguments",
			fmt.Sprintf("reference image %q is empty", raw),
			"Point at a non-empty image file.")
	}
	return data, nil
}

func sha256Hex(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

// imageGenParams 记录可回填的生成参数（重新生成时用）。
func imageGenParams(a imageGenArgs, workspaceRoot string) map[string]string {
	params := map[string]string{}
	if s := strings.TrimSpace(a.Size); s != "" {
		params["size"] = s
	}
	if q := strings.TrimSpace(a.Quality); q != "" {
		params["quality"] = q
	}
	if a.N > 0 {
		params["n"] = fmt.Sprintf("%d", a.N)
	}
	if len(a.Reference) > 0 {
		// 只记对外标识（med_ id / 工作区相对写法），不记绝对路径：
		// Origin 会进事件与会话（跨机器可读）。
		refs := make([]string, 0, len(a.Reference))
		for _, r := range a.Reference {
			refs = append(refs, displayReference(strings.TrimSpace(r), workspaceRoot))
		}
		params["reference"] = strings.Join(refs, ",")
	}
	if len(params) == 0 {
		return nil
	}
	return params
}

// displayReference 把 reference 参数归一成可跨机器记录的形态：med_ id 原样；
// 工作区内的绝对路径折算成相对工作区的斜杠路径（界外/无法折算只留文件名，
// 绝不把本机绝对路径写进 Origin）。
func displayReference(raw, workspaceRoot string) string {
	if raw == "" || !filepath.IsAbs(raw) {
		return raw
	}
	root := strings.TrimSpace(workspaceRoot)
	if root != "" && !filepath.IsAbs(root) {
		if abs, err := filepath.Abs(root); err == nil {
			root = abs
		}
	}
	if root != "" {
		realRoot, err1 := filepath.EvalSymlinks(root)
		real, err2 := filepath.EvalSymlinks(raw)
		if err1 == nil && err2 == nil {
			if rel, err := filepath.Rel(realRoot, real); err == nil &&
				rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)) && !filepath.IsAbs(rel) {
				return filepath.ToSlash(rel)
			}
		}
	}
	return filepath.Base(raw)
}

// splitImageSize 解析 "WxH"（只做语法与范围检查；值由后端决定怎么用）。
func splitImageSize(s string) (int, int, bool) {
	parts := strings.SplitN(strings.ToLower(strings.TrimSpace(s)), "x", 2)
	if len(parts) != 2 {
		return 0, 0, false
	}
	var w, h int
	if _, err := fmt.Sscanf(parts[0], "%d", &w); err != nil {
		return 0, 0, false
	}
	if _, err := fmt.Sscanf(parts[1], "%d", &h); err != nil {
		return 0, 0, false
	}
	if w <= 0 || h <= 0 || w > 8192 || h > 8192 {
		return 0, 0, false
	}
	return w, h, true
}

// imageGenFailure 把后端/存储错误翻译成带分类码的 TOOL_ERROR 信封。
// detail 压成单行：信封是逐行 key: value 解析的（tools/engine.go parseToolError）。
func imageGenFailure(err error, ctx context.Context) error {
	detail := singleLine(err.Error())
	switch {
	case errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded):
		if ctx.Err() != nil && errors.Is(ctx.Err(), context.DeadlineExceeded) {
			return recoveryError("media_timeout", "retry", detail,
				"Generation timed out. Retry once with a smaller size or lower quality; if it times out again, tell the user.")
		}
		return recoveryError("canceled", "none", detail, "The call was cancelled; do not retry unless the user asks.")
	case errors.Is(err, core.ErrMediaRefused):
		return recoveryError("media_refused", "none", detail,
			"The upstream provider refused this prompt (content policy). Do not repeat the same prompt; change the subject or tell the user.")
	case errors.Is(err, core.ErrMediaQuota):
		return recoveryError("media_quota", "none", detail,
			"Quota or billing rejected the request. Tell the user to check the provider's quota/billing; do not retry in a loop.")
	case errors.Is(err, core.ErrMediaTooLarge):
		return recoveryError("media_too_large", "correct_arguments", detail,
			"The image exceeds the local 32MB cap. Ask for a smaller size or lower quality.")
	case errors.Is(err, core.ErrMediaTimeout):
		return recoveryError("media_timeout", "retry", detail,
			"Generation timed out. Retry once with a smaller size or lower quality; if it times out again, tell the user.")
	case errors.Is(err, core.ErrMediaMissing):
		return recoveryError("media_missing", "none", detail,
			"Referenced media is missing from the local media library. Tell the user; do not retry blindly.")
	case errors.Is(err, core.ErrUnsupportedMime), errors.Is(err, core.ErrUnsupportedKind), errors.Is(err, core.ErrMediaUnsupportedMod):
		return recoveryError("media_unsupported", "none", detail,
			"The configured backend/model does not support this request; tell the user.")
	default:
		return recoveryError("media_generation_failed", "retry", detail,
			"Image generation failed. Retry once; if it fails again, report the message to the user.")
	}
}

// singleLine 把多行错误压成一行（TOOL_ERROR 信封按行解析）。
func singleLine(s string) string {
	s = strings.ReplaceAll(s, "\r", " ")
	s = strings.ReplaceAll(s, "\n", " ")
	s = strings.TrimSpace(s)
	if s == "" {
		return "unknown error"
	}
	if len(s) > 500 {
		s = s[:500] + "…"
	}
	return s
}

// imageGenProgressEmitter 把后端进度转成 ToolOutput 尾部帧（替换语义）。
// 没有 ToolContext（直接调用/单测/嵌套工具）时返回 nil —— 调用方会判 nil。
func imageGenProgressEmitter(ctx context.Context) func(media.ImageGenProgress) {
	tc := events.ToolContextFrom(ctx)
	if tc == nil || tc.Handler == nil || tc.CallId == "" {
		return nil
	}
	var seq int64
	return func(p media.ImageGenProgress) {
		seq++
		line := imageGenProgressLine(p)
		tc.Handler(ctx, events.WithAgentTaskID(ctx, &events.ToolOutput{
			RunId:      tc.RunId,
			Id:         tc.CallId,
			Seq:        seq,
			Tail:       line,
			TotalBytes: int64(len(line)),
			Timestamp:  time.Now(),
			EventType:  events.ToolOutputType,
		}))
	}
}

// imageGenProgressLine 一行阶段文案（真数据才带计数；不编百分比）。
func imageGenProgressLine(p media.ImageGenProgress) string {
	switch {
	case p.Max > 0 && p.Value > 0:
		return fmt.Sprintf("%s (%d/%d)", p.Stage, p.Value, p.Max)
	case p.Message != "":
		return p.Stage + ": " + p.Message
	default:
		return p.Stage
	}
}
