package builtin

// image_gen 内置工具（2026-12-10，图像输出 P1）。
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
// ## 失败面
//
// 一律 TOOL_ERROR 信封 + 分类码（media_refused / media_quota / media_timeout /
// media_too_large / media_unsupported / media_generation_failed），模型能看到原因，
// 据此改参数重试或如实告诉用户 —— 不静默、不抛一句笼统的「生成失败」。
//
// ## 进度
//
// 经 events.ToolOutput（尾部帧，替换语义）报阶段：submitted → sampling → saving。
// 有真实 step 数（ComfyUI）时带上 Value/Max；没有就只报阶段 —— 不编百分比。

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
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
)

// ImageMediaStore 是 image_gen 对媒体库的最小依赖（*media.Store 满足）。
type ImageMediaStore interface {
	Put(ctx context.Context, data []byte, mime, alt string, origin *core.MediaOrigin) (core.MediaRef, error)
}

// ImageGenTool 文生图工具。
type ImageGenTool struct {
	tools.BaseTool
	store   ImageMediaStore
	backend media.ImageBackend
	timeout time.Duration
	now     func() time.Time
}

// NewImageGenTool 构造 image_gen 工具。store/backend 任一为 nil 时工具仍可注册，
// 但调用会以 media_unsupported 失败（不静默返回空图）。
func NewImageGenTool(store ImageMediaStore, backend media.ImageBackend) *ImageGenTool {
	t := &ImageGenTool{store: store, backend: backend, timeout: defaultImageGenTimeout}
	t.BaseTool = tools.BaseTool{
		Name_: imageGenToolName,
		Description_: "Generate an image from a text prompt (text-to-image) and attach it to the result. " +
			"Use this when the user asks you to draw, paint, design or generate a picture, illustration, icon or photo. " +
			"Returns the generated image (you will see it) plus a `med_<id>` reference; the image is stored locally in the media library.",
		Params_: tools.Obj(map[string]any{
			"prompt": tools.Str("Detailed description of the image to generate (subject, style, composition, lighting)."),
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
		}, "prompt"),
		CanParallel_: true,
	}
	return t
}

// ToolTimeout 实现 tools.ToolTimeoutProvider：图像生成 30-120s，低于引擎 5min 兜底，
// 但高于旧 30s 默认（否则大图会固定被掐断）。掐断时按 media_timeout 失败。
func (t *ImageGenTool) ToolTimeout() time.Duration { return t.timeout }

type imageGenArgs struct {
	Prompt  string `json:"prompt"`
	Size    string `json:"size"`
	Quality string `json:"quality"`
	N       int    `json:"n"`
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
	return nil
}

// Call 执行生成：后端 → 落库 → 媒体块进 MediaSink → 文本摘要回传模型。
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
	req := media.ImageGenerateRequest{Prompt: a.Prompt, Size: a.Size, Quality: a.Quality, N: a.N}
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
			Source:        "generated",
			Tool:          imageGenToolName,
			Model:         t.backend.Model(),
			Prompt:        a.Prompt,
			RevisedPrompt: strings.TrimSpace(img.RevisedPrompt),
			Params:        imageGenParams(a),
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
	// 文本里只出现 med_<id> 与尺寸/格式，**绝不出现路径**（见文件头注释）。
	return head + "\n" + strings.Join(lines, "\n"), nil
}

// imageGenParams 记录可回填的生成参数（重新生成时用）。
func imageGenParams(a imageGenArgs) map[string]string {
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
	if len(params) == 0 {
		return nil
	}
	return params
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
