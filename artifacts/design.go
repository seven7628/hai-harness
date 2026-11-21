package artifacts

// design.go —— Design Mode 的能力矩阵（§17.2 / §3，Design Mode 一期 D0）。
//
// 这个文件只回答一个问题：**这份产物能不能进设计模式，能到什么程度**。
// UI（按钮亮不亮、置灰时说什么）、工具（能不能 artifact_edit）、测试都调这里的
// 唯一实现，不允许第二处再写一遍 `if type == "html"`：
//
//	HTML / SVG 壳：full + partial → reference；其余类型 → none
//
// 三条容易写错的地方（改之前先读）：
//  1. **不要用 Artifact.Type 单独判**。InferType 对未知扩展名默认返回 TypeHTML
//     （model.go），于是 `.css` / `.png` 也会被标成 html。入口扩展名必须自己再看一眼
//     （IsHTMLDocument）。
//  2. **partial 只影响页面型入口**。SVG 在 D1 由预览宿主包成 HTML 壳，与 HTML 同一条
//     Inspector 链路；PDF/图片仍一律 none（Inspector 根本进不去那些文档，报 reference
//     会变成"能选中但改不了"的假能力，§3.1）。
//  3. **握手失败不能降级成 reference**。HTML+full 但没有 inspector_ready 时是
//     none(INSPECTOR_BLOCKED)：没有 Inspector 连选区都产生不了，reference 也不成立。
//     这一条由预览宿主调 DesignCapability 时把 mode 改成 none 实现（本文件的
//     DesignCapability 只看类型与注入结果，不看握手 —— 握手是运行时事实）。

import (
	"path"
	"strings"
)

// DesignMode 是 UI 与工具唯一认的能力档位（§3.1 的三档）。
type DesignMode string

const (
	// DesignFull 有可定位的 DOM 与源码：选中即可精确改。
	DesignFull DesignMode = "full"
	// DesignReference 能选中/引用，但没有可靠源码定位（HTML partial）。
	DesignReference DesignMode = "reference"
	// DesignNone 不具备 Design 能力：只能预览，按钮置灰并说明原因。
	DesignNone DesignMode = "none"
)

// DesignReason 是给 UI 的一句话（i18n 映射），**不是给模型的错误码**。
//
// 常量值与文案分开：文案在 i18n 表里按 `artifacts.design.reason.<REASON>` 查，
// 这样同一条能力判定能被三种语言说清楚，而 bridge/工具只搬常量。
type DesignReason string

const (
	ReasonHTMLOK             DesignReason = "HTML_OK"
	ReasonHTMLPartial        DesignReason = "HTML_PARTIAL"
	ReasonInspectorBlocked   DesignReason = "INSPECTOR_BLOCKED"
	ReasonSVGOK              DesignReason = "SVG_OK"
	ReasonSVGPartial         DesignReason = "SVG_PARTIAL"
	ReasonMarkdownUnrendered DesignReason = "MARKDOWN_UNRENDERED"
	ReasonPDFViewer          DesignReason = "PDF_VIEWER"
	ReasonImageDocument      DesignReason = "IMAGE_DOCUMENT"
	ReasonReactNoBuild       DesignReason = "REACT_NO_BUILD"
	ReasonNotAPage           DesignReason = "NOT_A_PAGE"
	ReasonCanvasDeferred     DesignReason = "DESIGN_CANVAS_DEFERRED"
	ReasonSlidesDeferred     DesignReason = "SLIDES_DEFERRED"
)

// DesignInfo 是 `artifact_cmd_preview` 返回的 `design` 对象（§3.3 的 JSON 形状）。
type DesignInfo struct {
	Mode        DesignMode   `json:"mode"`
	Reason      DesignReason `json:"reason"`
	Editable    bool         `json:"editable"`
	Entry       string       `json:"entry"`
	Type        string       `json:"type"`
	Partial     bool         `json:"partial"`
	MaxElements int          `json:"max_elements"`
}

// IsHTMLDocument 只看入口扩展名，不看 Artifact.Type（理由见文件头第 1 条）。
//
// `.xhtml` 一起算：它是 XML 序列化的 HTML，浏览器的 DOM 与 data-src 注入都成立。
func IsHTMLDocument(entry string) bool {
	switch strings.ToLower(path.Ext(entry)) {
	case ".html", ".htm", ".xhtml":
		return true
	}
	return false
}

// isImageDocument 位图入口（InferType 会把它们标成 html，所以单独判）。
func isImageDocument(entry string) bool {
	switch strings.ToLower(path.Ext(entry)) {
	case ".png", ".jpg", ".jpeg", ".webp", ".gif", ".avif":
		return true
	}
	return false
}

// DesignCapability 是能力矩阵的唯一实现（UI、工具、测试都调它）。
//
// partial 由预览宿主在读到入口 blob 时算：>2MB 或 frameset → true
// （与 InjectPreview 的第二个返回值同源，见 InjectionPartial）。
//
// 判定顺序（§3.3）：先看 Type（design/slides/react/markdown/pdf/svg 是"类型本身
// 不支持"，不是"页面不对"）→ 再看入口扩展名（.css/.png 也可能是 html type）→
// 最后看 partial。
func DesignCapability(a Artifact, v ArtifactVersion, partial bool) DesignInfo {
	info := DesignInfo{
		Entry:       v.Entry,
		Type:        a.Type,
		Partial:     partial,
		MaxElements: SelectionMaxPerSend,
	}
	// Type 层先判：design/slides 是"未实现"，不是"页面类型不对"。
	switch a.Type {
	case TypeDesign:
		info.Mode, info.Reason = DesignNone, ReasonCanvasDeferred
		return info
	case TypeSlides:
		info.Mode, info.Reason = DesignNone, ReasonSlidesDeferred
		return info
	case TypeReact:
		info.Mode, info.Reason = DesignNone, ReasonReactNoBuild
		return info
	case TypeMarkdown:
		info.Mode, info.Reason = DesignNone, ReasonMarkdownUnrendered
		return info
	case TypePDF:
		info.Mode, info.Reason = DesignNone, ReasonPDFViewer
		return info
	case TypeSVG:
		// D1：SVG 由预览宿主包成 HTML 壳后与页面同一条 Inspector 链路。
		// partial（>2MB）仍可选中，但没有 data-src → reference，不可编辑。
		if partial {
			info.Mode, info.Reason = DesignReference, ReasonSVGPartial
			return info
		}
		info.Mode, info.Reason, info.Editable = DesignFull, ReasonSVGOK, true
		return info
	}
	// 到这里 Type 是 html（或空：老 manifest 没写 type 时按 html 处理，与
	// InferType 的默认值一致）。扩展名才是它到底是不是页面的证据。
	if !IsHTMLDocument(v.Entry) {
		if isImageDocument(v.Entry) {
			info.Mode, info.Reason = DesignNone, ReasonImageDocument
		} else {
			info.Mode, info.Reason = DesignNone, ReasonNotAPage
		}
		return info
	}
	if partial {
		// reference：能选中/引用，但注入器没写 data-src（页面 >2MB 或含 frameset），
		// 所以没有源码行号，只能 source_find 兜底。
		info.Mode, info.Reason = DesignReference, ReasonHTMLPartial
		return info
	}
	info.Mode, info.Reason, info.Editable = DesignFull, ReasonHTMLOK, true
	return info
}

// DesignBlocked 把一次"本可以 full"的能力降成 none(INSPECTOR_BLOCKED)。
//
// 为什么单独一个函数而不是在调用点改 mode：握手失败只有一种正确结论（none），
// 而 reference 是给"注入成功但没有源码定位"的档位；两者混用会让 UI 对着一份
// 根本选不了的页面说"可以选中，只是没有行号"。非 full 的能力原样返回 —— 已经
// 更弱的结论不需要再降一次（也避免把 SVG_PARTIAL 之类的原因覆盖掉）。
func DesignBlocked(info DesignInfo) DesignInfo {
	if info.Mode != DesignFull {
		return info
	}
	info.Mode = DesignNone
	info.Reason = ReasonInspectorBlocked
	info.Editable = false
	return info
}
