package core

import (
	"errors"
	"fmt"
	"strings"
)

// 媒体（本阶段只有图像）的**唯一身份**与 wire 形态。
//
// ## 为什么需要这一层（2026-12-10）
//
// 在此之前，图片在这条链上只有一个表示：`Content{Type:"image", Content:"data:..."}`——
// 字节直接内联在消息里。对**输入**够用（一张附件、一次工具结果），对**模型产出**不够：
//
//   - 事件日志是会话的唯一事实来源，实测单会话 1126MB / 44 万行
//     （desktop/bridge/events_strip.go:1-20）；一张 3MB 图 = 一条 4MB 的行；
//   - 一张图在磁盘上有**四份**副本：session jsonl 的 state 行、record.sdk_state、
//     record.view_checkpoint（→ sidecar）、事件日志的 tool_run_end.images；
//   - 视图内存预算按块算（viewBudget.ts:42，256MB），内联大图会把历史挤出内存。
//
// 所以：**存储永远用引用（sha 寻址），线上形态由消息自己记住**。
//
// ## 两个不变量（改这个文件前先读）
//
//  1. `MediaRef` 里**没有路径**。路径会变（工作区移动 / 沙盒重映射 / 换机器），
//     只有内容摘要是身份。要路径时由 media.Store 按 sha 解析。
//  2. `Alt` **必填**。Hub / 导出 / TUI / 第三方客户端不认识媒体块时，至少有一句话可渲染；
//     渲染成空白是这类功能最常见的翻车方式。
const (
	MediaKindImage = "image"
	// MediaKindAudio / MediaKindVideo 是**预留常量**：本阶段的 media.Store 收到它们
	// 一律 ErrUnsupportedKind（显式失败，不静默丢弃）。留着是为了将来加能力时
	// 不需要改历史消息的序列化形状。
	MediaKindAudio = "audio"
	MediaKindVideo = "video"
)

// Content.Wire 取值：这条消息在**请求里**长什么样。
//
// 为什么要写进消息而不是每次请求算：provider 的前缀缓存认的是线上字节。
// 「最近 N 张带字节、更早的只发占位符」这种策略会让第 k 条消息的字节随对话增长
// 反复改变 —— 从 k 往后每次全断，等于永久没有缓存。
const (
	// WireInline 请求时从 media.Store 读出字节发出去（模型要真的看见像素）。
	WireInline = "inline"
	// WireRef 只发 Placeholder 文本，不发字节。
	WireRef = "ref"
)

// MediaRef 一个媒体资产的引用。**不是文件路径，也不是 URL。**
type MediaRef struct {
	// ID = "med_" + SHA256 前 16 位。与摘要同源：id 对不对永远可以离线校验，
	// 不需要一张 id→sha 的映射表（映射表会漂、会丢、会在 GC 时被误删）。
	ID     string `json:"id"`
	SHA256 string `json:"sha256"`
	Kind   string `json:"kind"` // image（本阶段唯一可用）
	Mime   string `json:"mime"`
	Bytes  int64  `json:"bytes"`
	Width  int    `json:"width,omitempty"`
	Height int    `json:"height,omitempty"`
	// DurationMs 只对音视频有意义；图像恒 0（保留字段，避免将来加字段改历史形状）。
	DurationMs int64 `json:"duration_ms,omitempty"`
	// Thumb 缩略图的 sha（图像可空 = 直接用原图）。
	Thumb string `json:"thumb,omitempty"`
	// Alt 人可读的一句话。**必填**（NewMediaRef 会拒绝空串）。
	Alt string `json:"alt"`

	Origin   *MediaOrigin      `json:"origin,omitempty"`
	Provider *ProviderMediaRef `json:"provider,omitempty"`
}

// MediaOrigin 这个资产是怎么来的。三个用途：UI 角落的来源标注、
// 「重新生成」要用的参数、以及审计（谁在什么时候花了多少钱产出了它）。
type MediaOrigin struct {
	// Source generated（模型/工具生成）| derived（在图生图里由另一张图派生）|
	// uploaded（用户上传）| tool（工具产出，非生成）
	Source string `json:"source"`
	Tool   string `json:"tool,omitempty"` // image_gen / read_file / mcp:<server>
	// Provider / Model 产出它的端点与模型（空 = 本地后端，如 ComfyUI）。
	Provider string `json:"provider,omitempty"`
	Model    string `json:"model,omitempty"`
	// Prompt 用户原始诉求；RevisedPrompt 上游改写后的（OpenAI 的 revised_prompt）。
	// 两个都留：重新生成要用前者（用户的意图），展示要用后者（实际画的是什么）。
	Prompt        string `json:"prompt,omitempty"`
	RevisedPrompt string `json:"revised_prompt,omitempty"`
	// Params size/quality/background/format/seed…（原样记录，重新生成时回填）
	Params map[string]string `json:"params,omitempty"`
	// Reference 图生图的原图 sha（Source=derived 时非空）。
	Reference string `json:"reference,omitempty"`
	RunID     string `json:"run_id,omitempty"`
	// CostUSDMicros 这一张的实收金额（µUSD）。0 = 不知道（≠ 免费）。
	CostUSDMicros int64 `json:"cost_usd_micros,omitempty"`
	At            int64 `json:"at,omitempty"` // unix ms
}

// ProviderMediaRef 上游侧的**回声凭据**，存在的唯一理由是多轮继续编辑。
//
// provider/responses 恒发 store:false（responses.go:128）——服务端不留历史。
// 想「把刚才那张图再改一下」，要么回显 image_generation_call 的 item id，
// 要么把像素重新发一遍。这里存前者。
type ProviderMediaRef struct {
	Protocol string `json:"protocol"`          // responses | chat_completions | images
	ItemID   string `json:"item_id,omitempty"` // image_generation_call.id
	Status   string `json:"status,omitempty"`  // completed | failed
	// Raw 需要整项回传的协议保留原始 item JSON（当前没有这种协议，留位）。
	Raw string `json:"raw,omitempty"`
}

// 媒体相关的错误分类。宿主据此给用户不同的动作（重试 / 换模型 / 调参数），
// 而不是一句笼统的「生成失败」。
var (
	ErrMediaNoAlt          = errors.New("media: alt text is required")
	ErrMediaBadSHA         = errors.New("media: sha256 must be 64 lowercase hex chars")
	ErrUnsupportedKind     = errors.New("media: kind not supported in this phase")
	ErrUnsupportedMime     = errors.New("media: mime not supported in this phase")
	ErrMediaTooLarge       = errors.New("media: asset exceeds the per-asset size cap")
	ErrMediaMissing        = errors.New("media: referenced asset is not on disk")
	ErrMediaRefused        = errors.New("media: upstream refused to generate")
	ErrMediaQuota          = errors.New("media: quota or billing rejected the request")
	ErrMediaTimeout        = errors.New("media: generation timed out")
	ErrMediaUnsupportedMod = errors.New("media: model declares no image output")
)

// NewMediaRef 构造引用并做**入口校验**（这是唯一允许构造 MediaRef 的路径，
// 保证「Alt 必填 / sha 合法 / 本阶段只收图像」三条不变量不会在调用点各写一遍）。
//
// 返回错误而不是静默兜底：Alt 空串在 UI 上表现为一个没有描述的空块，
// 在导出里表现为一行空白 —— 那是发现不了的坏。
func NewMediaRef(sha256, mime string, bytes int64, alt string) (MediaRef, error) {
	sha256 = strings.ToLower(strings.TrimSpace(sha256))
	if !isSHA256Hex(sha256) {
		return MediaRef{}, fmt.Errorf("%w: %q", ErrMediaBadSHA, sha256)
	}
	alt = strings.TrimSpace(alt)
	if alt == "" {
		return MediaRef{}, ErrMediaNoAlt
	}
	mime = strings.ToLower(strings.TrimSpace(mime))
	kind, ok := mediaKindOfMime(mime)
	if !ok {
		return MediaRef{}, fmt.Errorf("%w: %q", ErrUnsupportedMime, mime)
	}
	return MediaRef{
		ID:     MediaIDOf(sha256),
		SHA256: sha256,
		Kind:   kind,
		Mime:   mime,
		Bytes:  bytes,
		Alt:    alt,
	}, nil
}

// MediaIDOf 摘要 → 对外 id（"med_" + 前 16 位）。纯函数，幂等。
func MediaIDOf(sha256 string) string {
	s := strings.ToLower(strings.TrimSpace(sha256))
	if len(s) < 16 {
		return "med_" + s
	}
	return "med_" + s[:16]
}

// isSHA256Hex 64 位小写十六进制。
func isSHA256Hex(s string) bool {
	if len(s) != 64 {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		if (c < '0' || c > '9') && (c < 'a' || c > 'f') {
			return false
		}
	}
	return true
}

// NewAudioRef 构造音频资产引用（语音 Speech 流水线用）。与 NewMediaRef 分开：
// media.Store/MediaExt 仍然只收图像（audio 必须继续被 media.Store 拒绝），
// 音频字节由 speech 的 AudioStore 按同一套 sha 内容寻址保存。
// 不变量与 NewMediaRef 一致：sha 合法、Alt 必填、mime 必须是 audio/*。
func NewAudioRef(sha256, mime string, bytes, durationMs int64, alt string) (MediaRef, error) {
	sha256 = strings.ToLower(strings.TrimSpace(sha256))
	if !isSHA256Hex(sha256) {
		return MediaRef{}, fmt.Errorf("%w: %q", ErrMediaBadSHA, sha256)
	}
	alt = strings.TrimSpace(alt)
	if alt == "" {
		return MediaRef{}, ErrMediaNoAlt
	}
	mime = strings.ToLower(strings.TrimSpace(mime))
	if !isAudioMime(mime) {
		return MediaRef{}, fmt.Errorf("%w: %q", ErrUnsupportedMime, mime)
	}
	if bytes < 0 || durationMs < 0 {
		return MediaRef{}, fmt.Errorf("media: negative audio size/duration")
	}
	return MediaRef{
		ID:         MediaIDOf(sha256),
		SHA256:     sha256,
		Kind:       MediaKindAudio,
		Mime:       mime,
		Bytes:      bytes,
		DurationMs: durationMs,
		Alt:        alt,
	}, nil
}

// isAudioMime 音频 mime 白名单（与 media.Store 的图像白名单互不混用）。
func isAudioMime(mime string) bool {
	switch mime {
	case "audio/ogg", "audio/opus", "audio/mpeg", "audio/mp3", "audio/wav", "audio/x-wav", "audio/pcm", "audio/aac", "audio/flac", "audio/webm":
		return true
	}
	return false
}

// IsAudioMime 供 speech/audio 与适配器复用的音频 mime 判定。
func IsAudioMime(mime string) bool { return isAudioMime(strings.ToLower(strings.TrimSpace(mime))) }

// IsAudioRef 该引用是否是音频资产（Kind=audio + audio mime）。
func IsAudioRef(ref MediaRef) bool {
	return ref.Kind == MediaKindAudio && isAudioMime(strings.ToLower(strings.TrimSpace(ref.Mime)))
}

// mediaKindOfMime 本阶段只认图像；音视频返回 false（调用方报 ErrUnsupportedMime）。
func mediaKindOfMime(mime string) (string, bool) {
	switch mime {
	case "image/png", "image/jpeg", "image/webp", "image/gif":
		return MediaKindImage, true
	}
	return "", false
}

// MediaExt mime → 落盘扩展名（内容寻址存储的文件名后缀）。
// 白名单与 mediaKindOfMime 同源：不认识就返回 ""，调用方拒绝。
func MediaExt(mime string) string {
	switch strings.ToLower(strings.TrimSpace(mime)) {
	case "image/png":
		return "png"
	case "image/jpeg":
		return "jpg"
	case "image/webp":
		return "webp"
	case "image/gif":
		return "gif"
	}
	return ""
}

// WireOf 这条内容块在请求里应该发字节还是发占位符。
//
// 空值按 Type 推导（**旧消息兼容的唯一实现**）：旧消息没有 Wire 字段，
// 而它们全是内联 data URL，所以推导成 WireInline 与今天逐字节一致。
func WireOf(c Content) string {
	if c.Wire != "" {
		return c.Wire
	}
	if c.Type == ContentTypeImage {
		return WireInline
	}
	return ""
}

// IsMediaType 这个 Content.Type 是不是媒体块（image/audio/video）。
func IsMediaType(t string) bool {
	switch t {
	case MediaKindImage, MediaKindAudio, MediaKindVideo:
		return true
	}
	return false
}
