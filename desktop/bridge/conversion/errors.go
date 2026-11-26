package conversion

// 稳定错误码（R08a，01-design §4.7「限额与口径」）。
//
// 为什么带码而不是只给一句话：前端只有 error 字符串，分支只能猜（"超时"还是"文件坏了"？
// 前者该重试、后者重试没用）。码进响应信封的 code 字段（复用 bridge 的 respCode），
// error 文本保持人话 —— 两条信息，互不替代。
//
// 2026-11：HTML 转换删除后，这些码只服务 office kit 的 PDF/PNG 转换。
const (
	// CodeTimeout soffice / PDFium 超过时限被终止。
	CodeTimeout = "timeout"
	// CodeCanceled 调用方取消（工作区关闭/应用退出）；与 timeout 分开，前端说法不同。
	CodeCanceled = "canceled"
	// CodeQueueTimeout 排队等待超过上界：机器上同时有别的 office 转换在跑，
	// 本次**还没开始转**就被放弃。与 timeout 分开：前者「重试就行」，后者「这份文件转不动」。
	CodeQueueTimeout = "queue_timeout"
	// CodeFailed 转换失败（soffice 异常、产物缺失、解析不了这份文件……）。
	CodeFailed = "failed"
)

// Error 带稳定码的转换错误。Message 原样进响应信封的 error（人话）。
type Error struct {
	Code    string
	Message string
}

func (e *Error) Error() string { return e.Message }

// NewError 构造带码错误。
func NewError(code, message string) *Error { return &Error{Code: code, Message: message} }
