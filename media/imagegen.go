package media

// 图像生成后端契约（2026-12-10，图像输出 P1）。
//
// 为什么放在 media 包而不是 tools/builtin：后端是「从上游拿回一张图」的能力，
// 与「工具怎么把图交回给引擎」是两件事。放在这里，`image_gen` 工具、将来的
// 后台任务（promote）、以及未来其它入口可以共用同一份适配器；
// tools 层只负责参数、闸门与结果块。
//
// 两个实现：OpenAIImagesBackend（云，POST /images/generations）与
// ComfyUIBackend（本地，POST /prompt + 轮询 /history）。二者都不碰 core.MediaRef：
// 落盘由调用方经 Store.Put 完成 —— 后端只负责「拿到字节」。

import (
	"context"
	"fmt"

	"github.com/seven7628/hai-harness/core"
)

// ImageGenerateRequest 一次图像生成/编辑请求。
//
// 尺寸/质量/张数都按「模型给的参数」原样传给后端；后端不支持的值由后端自己
// 忽略或报错（各厂商枚举不同，不在这一层裁剪，否则会误伤自定义端点）。
type ImageGenerateRequest struct {
	Prompt  string
	Size    string // "1024x1024" / "1536x1024" / "auto"；空 = 后端默认
	Quality string // "low" / "medium" / "high" / "auto"；空 = 后端默认
	N       int    // 张数；0 当 1
	// References 图生图/编辑的输入图（空 = 文生图）。
	//
	// 这是「输入」，与产出走两套预算（输入侧已有 3MiB/张 的附件压缩闸门）：
	// 后端按自己的能力决定收几张（见 ReferenceCapacity）—— 不支持就显式报
	// ErrMediaUnsupportedMod，绝不悄悄退回文生图。
	References []ReferenceImage
}

// ReferenceImage 一张参考图（字节 + mime）。Mime 空时由后端按魔数嗅探。
type ReferenceImage struct {
	Data []byte
	Mime string
}

// GeneratedImage 后端返回的一张图。
type GeneratedImage struct {
	Data          []byte
	Mime          string
	RevisedPrompt string
	// ProviderRef 上游回声凭据（如 Responses 的 image_generation_call.id）。
	// OpenAI Images 不返回，留 nil。
	ProviderRef *core.ProviderMediaRef
}

// ImageGenProgress 后端进度（阶段 + 可选真实进度）。
//
// Value/Max 只在后端**真的知道**总数时填（ComfyUI 的 step 进度）；不知道就是 0/0
// —— UI 据此画不确定态，绝不编百分比（设计文档 §7.3.3）。
type ImageGenProgress struct {
	Stage   string // submitted | sampling | saving
	Value   int
	Max     int
	Message string
}

// ImageBackend 图像生成后端。
type ImageBackend interface {
	// Name 后端标识（openai | comfyui），进 MediaOrigin / 错误文案。
	Name() string
	// Model 本次产出用的模型名（进 MediaOrigin.Model；本地后端可返回 checkpoint 名）。
	Model() string
	// Generate 生成图像。onProgress 可为 nil；实现可在任意时刻调用它（同步安全）。
	Generate(ctx context.Context, req ImageGenerateRequest, onProgress func(ImageGenProgress)) ([]GeneratedImage, error)
}

// ReferenceCapacity 可选接口：后端最多接受多少张参考图（0 = 不支持图生图/编辑）。
//
// 为什么是可选接口而不是 ImageBackend 的必选方法：容量是「这个模型/端点当下
// 能不能编辑」的事实（dall-e-3 没有 edits 端点、ComfyUI 适配器只做单图
// img2img），工具据此在**参数层**给出可行动错误（少传几张 / 换模型），而不是
// 等上游 400。未实现该接口一律按 0（不支持）处理 —— 不猜。
type ReferenceCapacity interface {
	MaxReferences() int
}

// MaxReferences 后端参考图容量；未实现 ReferenceCapacity 或返回 <=0 视为 0。
func MaxReferences(b ImageBackend) int {
	if b == nil {
		return 0
	}
	if c, ok := b.(ReferenceCapacity); ok {
		if n := c.MaxReferences(); n > 0 {
			return n
		}
	}
	return 0
}

// ImageBackendError 后端的分类错误（errors.Is 仍可命中包装的哨兵）。
//
// 为什么要单独包一层：后端各自的语言（HTTP 状态码、ComfyUI 的 node_errors）要
// 翻译成宿主能给人看的一句话 + 分类码（media_refused / media_quota / …）。
type ImageBackendError struct {
	Backend string
	Status  int    // HTTP 状态码（0 = 无）
	Body    string // 上游原始错误（截断；不丢原因）
	Sentry  error  // core.ErrMedia* 之一（nil = 未分类）
}

func (e *ImageBackendError) Error() string {
	switch {
	case e.Status > 0 && e.Body != "":
		return fmt.Sprintf("%s: HTTP %d: %s", e.Backend, e.Status, e.Body)
	case e.Status > 0:
		return fmt.Sprintf("%s: HTTP %d", e.Backend, e.Status)
	case e.Body != "":
		return fmt.Sprintf("%s: %s", e.Backend, e.Body)
	default:
		return e.Backend + ": request failed"
	}
}

func (e *ImageBackendError) Unwrap() error { return e.Sentry }
