package platform

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"strings"
)

// Code 是平台错误的稳定分类。UI 只按 Code 分支，不解析英文文案。
type Code string

// 错误码（P0_IMPL §1.2）。
const (
	// CodeStarting daemon 正在启动（supervisor 还在轮询 daemon.json）。
	CodeStarting Code = "PLATFORM_STARTING"
	// CodeDown 连接不可用：未 hello、连接关闭、拨号失败。
	CodeDown Code = "PLATFORM_DOWN"
	// CodeUnsupported 方法不在 caps 里（-32601），调用方应关闭该功能。
	CodeUnsupported Code = "PLATFORM_UNSUPPORTED"
	// CodeAuth token 不对/未授权：重读 daemon.json，仍失败 = token 损坏。
	CodeAuth Code = "PLATFORM_AUTH"
	// CodeNotFound 产物/view 不存在（renderer 关标签、标记已删除）。
	CodeNotFound Code = "NOT_FOUND"
	// CodeTypeMissing 产物类型未安装/不可运行。
	CodeTypeMissing Code = "TYPE_MISSING"
	// CodeNewer 产物/daemon 更新：提示升级 App。
	CodeNewer Code = "NEWER_RELEASE"
	// CodeTimeout 请求超时（可重试，保留标签）。
	CodeTimeout Code = "TIMEOUT"
	// CodeNeedClose 关闭前需要用户确认（保存中/未保存）。
	CodeNeedClose Code = "NEED_CLOSE"
	// CodeUnknown 未分类；文案可以给人看，但不得作为分支依据。
	CodeUnknown Code = "UNKNOWN"
)

// 以下码由平台数据面返回/适配层内部产生，取值与文档字面一致（不擅自改大小写，
// 否则 data.code 原样透传的承诺就破了）。
const (
	// CodeInvalidArg 参数不合法（缺 url、action 不认识）。
	CodeInvalidArg Code = "invalid_argument"
	// CodeOwnedByOther 产物已被别的会话（通常是项目会话）拥有，不抢。
	CodeOwnedByOther Code = "OWNED_BY_OTHER"
	// CodeUnavailable 平台暂不可用（Shell/type server 还没起好），可重试。
	CodeUnavailable Code = "unavailable"
	// CodeCancelled 调用被取消（ctx.Canceled），与超时分开。
	CodeCancelled Code = "CANCELLED"
)

// Error 是平台的分类错误。Cause 保留底层错误（errors.Is/As 可穿透）。
type Error struct {
	Code  Code
	Msg   string
	Fix   string
	Cause error
}

func (e *Error) Error() string {
	if e == nil {
		return ""
	}
	msg := e.Msg
	if msg == "" && e.Cause != nil {
		msg = e.Cause.Error()
	}
	if msg == "" {
		msg = string(e.Code)
	}
	s := fmt.Sprintf("%s: %s", e.Code, msg)
	if e.Fix != "" {
		s += " (fix: " + e.Fix + ")"
	}
	return s
}

func (e *Error) Unwrap() error { return e.Cause }

// NewError 构造一个无底层原因的分类错误。
func NewError(code Code, msg string) *Error { return &Error{Code: code, Msg: msg} }

// Errorf 构造带格式化的分类错误。
func Errorf(code Code, format string, args ...any) *Error {
	return &Error{Code: code, Msg: fmt.Sprintf(format, args...)}
}

// WrapError 把底层错误包成分类错误（Cause 保留）。
func WrapError(code Code, msg string, cause error) *Error {
	return &Error{Code: code, Msg: msg, Cause: cause}
}

// CodeOf 取错误的分类。未知错误按 CodeUnknown；ctx/网络错误映射到
// 超时/取消/不可用，这样 UI 只认 Code 也能正确分支。
func CodeOf(err error) Code {
	if err == nil {
		return ""
	}
	var pe *Error
	if errors.As(err, &pe) {
		if pe.Code != "" {
			return pe.Code
		}
		return CodeUnknown
	}
	switch {
	case errors.Is(err, context.DeadlineExceeded):
		return CodeTimeout
	case errors.Is(err, context.Canceled):
		return CodeCancelled
	case errors.Is(err, io.EOF), errors.Is(err, io.ErrUnexpectedEOF):
		return CodeDown
	case errors.Is(err, net.ErrClosed):
		return CodeDown
	}
	var ne net.Error
	if errors.As(err, &ne) {
		return CodeDown
	}
	return CodeUnknown
}

// IsCode 判断错误分类是否等于 code（CodeOf 的语义，含 Unwrap 穿透）。
func IsCode(err error, code Code) bool { return CodeOf(err) == code }

// rpcCodeUnsupported 是 JSON-RPC 的 method not found：方法不在 caps。
const (
	rpcParseError     = -32700
	rpcInvalidRequest = -32600
	rpcMethodNotFound = -32601
	rpcInvalidParams  = -32602
	rpcInternalError  = -32603
	// rpcAppError 是平台自定义错误的通用区间起点。
	rpcAppError = -32000
)

// rpcToError 把 JSON-RPC 错误映射成分类型错误。
//
// 规则（P0_IMPL §1.2）：
//   - data.code 原样放进 Code（字符串）；
//   - -32601 → PLATFORM_UNSUPPORTED（调用方据此关闭功能）；
//   - -32602 → invalid_argument；
//   - 其余按 CodeUnknown，但保留原始错误码与文案。
func rpcToError(e *rpcError) *Error {
	if e == nil {
		return &Error{Code: CodeUnknown, Msg: "unknown rpc error"}
	}
	code := Code(e.Data.Code)
	if code == "" {
		switch e.Code {
		case rpcMethodNotFound:
			code = CodeUnsupported
		case rpcInvalidParams:
			code = CodeInvalidArg
		case rpcParseError, rpcInvalidRequest, rpcInternalError:
			code = CodeUnknown
		default:
			code = CodeUnknown
		}
	}
	msg := e.Data.Message
	if msg == "" {
		msg = e.Message
	}
	if msg == "" {
		msg = fmt.Sprintf("rpc error %d", e.Code)
	}
	return &Error{Code: code, Msg: msg, Fix: e.Data.Fix}
}

// asRPCError 是反向调用的错误序列化：把 Go 错误还原成 JSON-RPC 错误体。
// 分类错误保留 data.code/message/fix（平台侧按 code 分支），其它按 internal 处理。
func asRPCError(err error) *rpcError {
	if err == nil {
		return nil
	}
	out := &rpcError{Code: rpcAppError, Message: err.Error()}
	var pe *Error
	if errors.As(err, &pe) {
		out.Message = pe.Error()
		out.Data = rpcErrorData{Code: string(pe.Code), Message: pe.Msg, Fix: pe.Fix}
		if out.Data.Message == "" {
			out.Data.Message = pe.Error()
		}
		return out
	}
	switch CodeOf(err) {
	case CodeTimeout:
		out.Code = rpcAppError
		out.Data = rpcErrorData{Code: string(CodeTimeout), Message: err.Error()}
	case CodeCancelled:
		out.Data = rpcErrorData{Code: string(CodeCancelled), Message: err.Error()}
	default:
		out.Data = rpcErrorData{Code: string(CodeUnknown), Message: err.Error()}
	}
	return out
}

// errorMentionsAuth 是给 Dial 的兜底分类：daemon 的未授权错误可能只有文案
// （连接还没到 JSON-RPC 层，或者 hello 回的是纯文本 401）。
func errorMentionsAuth(err error) bool {
	if err == nil {
		return false
	}
	msg := strings.ToLower(err.Error())
	return strings.Contains(msg, "unauthorized") || strings.Contains(msg, "forbidden") ||
		strings.Contains(msg, "401") || strings.Contains(msg, "403") || strings.Contains(msg, "token")
}
