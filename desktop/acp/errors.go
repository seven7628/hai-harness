package acp

import (
	"context"
	"errors"
	"strings"
)

// JSON-RPC 2.0 标准错误码 + 服务端自定义区间（-32000..-32099）。
// 数值对齐 docs/acp-schema.json 的 ErrorCode（schema 是权威）：
//   - -32000 Authentication required（原计划文档写的 -32002 与 schema 冲突，已改齐）
//   - -32002 Resource not found（会话不存在；原 -32004 是 schema 未定义值）
//   - 其余未在 schema 枚举里的业务错误落在自定义区间，靠 data.code 区分。
const (
	rpcParseError     = -32700
	rpcInvalidRequest = -32600
	rpcMethodNotFound = -32601
	rpcInvalidParams  = -32602
	rpcInternalError  = -32603

	rpcAuthRequired    = -32000 // schema: Authentication required
	rpcSessionLocked   = -32001 // 会话被另一个 HAI 进程占用（flock）
	rpcSessionNotFound = -32002 // schema: Resource not found（会话不存在）
	rpcDenied          = -32003 // 权限/插件拒绝
	rpcRunError        = -32004 // 运行期失败：data.code 携带 ErrorKind
)

// 稳定的业务码（data.code）：客户端据此分支，不解析文案。
const (
	codeParseError              = "parse_error"
	codeInvalidRequest          = "invalid_request"
	codeMethodNotFound          = "method_not_found"
	codeInvalidParams           = "invalid_params"
	codeInternalError           = "internal_error"
	codeUnknownSession          = "unknown_session"
	codeInvalidCwd              = "invalid_cwd"
	codeCwdRequired             = "cwd_required"
	codeMCPServersUnsupported   = "mcp_servers_unsupported"
	codeInvalidMode             = "invalid_mode"
	codeSessionLocked           = "session_locked"
	codeAuthRequired            = "auth_required"
	codeDenied                  = "denied"
	codeBridgeUnavailable       = "bridge_unavailable"
	codeBridgeTimeout           = "bridge_timeout"
	codeUnsupportedContentBlock = "unsupported_content_block"
	codePromptTooLarge          = "prompt_too_large"
	codeUnsupportedParameter    = "unsupported_parameter"
	codeClientTimeout           = "client_timeout"
	codeBridgeError             = "bridge_error"
	codeBudgetExceeded          = "budget_exceeded"
	codeInvalidCursor           = "invalid_cursor"
)

// errClientRequestCancelled 是适配器内部哨兵：客户端请求（权限/elicitation）
// 在等待期间被 bridge 事件/关闭收口。它不是协议错误，不会发给客户端。
var errClientRequestCancelled = errors.New("client request cancelled by adapter")

func newRPCError(code int, dataCode, message string) *rpcError {
	return &rpcError{
		Code:    code,
		Message: message,
		Data:    map[string]any{"code": dataCode},
	}
}

func errParseError(message string) *rpcError {
	return newRPCError(rpcParseError, codeParseError, message)
}

func errInvalidRequest(message string) *rpcError {
	return newRPCError(rpcInvalidRequest, codeInvalidRequest, message)
}

func errMethodNotFound(method string) *rpcError {
	msg := "method not found"
	if method != "" {
		msg = "method not found: " + method
	}
	return newRPCError(rpcMethodNotFound, codeMethodNotFound, msg)
}

func errInvalidParams(message string) *rpcError {
	return newRPCError(rpcInvalidParams, codeInvalidParams, message)
}

func errInvalidParamsCode(dataCode, message string) *rpcError {
	return newRPCError(rpcInvalidParams, dataCode, message)
}

func errUnknownSession(sessionID string) *rpcError {
	msg := "unknown session"
	if sessionID != "" {
		msg = "unknown session: " + sessionID + " (call session/new or session/load first)"
	}
	return withSessionID(newRPCError(rpcSessionNotFound, codeUnknownSession, msg), sessionID)
}

// errSessionNotFound 是会话生命周期方法（load / resume / set_title）在指定工作区
// 找不到会话时的错误：-32002 Resource not found + data.sessionId（schema 推荐形态）。
func errSessionNotFound(sessionID, cwd string) *rpcError {
	msg := "session not found: " + sessionID
	if cwd != "" {
		msg += " (workspace " + cwd + ")"
	}
	return withSessionID(newRPCError(rpcSessionNotFound, codeUnknownSession, msg), sessionID)
}

// withSessionID 按 ACP unknown-sessions 约定把 data.sessionId 附在错误上。
func withSessionID(e *rpcError, sessionID string) *rpcError {
	if e == nil || sessionID == "" {
		return e
	}
	m, ok := e.Data.(map[string]any)
	if !ok || m == nil {
		m = map[string]any{}
	}
	m["sessionId"] = sessionID
	e.Data = m
	return e
}

func errInvalidCursor(cursor string) *rpcError {
	return newRPCError(rpcInvalidParams, codeInvalidCursor, "invalid cursor "+quote(cursor))
}

func errInvalidCwd(message string) *rpcError {
	return newRPCError(rpcInvalidParams, codeInvalidCwd, message)
}

func errInvalidMode(mode string) *rpcError {
	msg := "invalid mode"
	if mode != "" {
		msg = "unknown mode " + quote(mode)
	}
	return newRPCError(rpcInvalidParams, codeInvalidMode, msg+" (available modes: hitl, auto, full-access)")
}

func errUnsupportedContentBlock(blockType, detail string) *rpcError {
	msg := "unsupported content block"
	if blockType != "" {
		msg = "unsupported content block type " + quote(blockType)
	}
	if detail != "" {
		msg += ": " + detail
	}
	return newRPCError(rpcInvalidParams, codeUnsupportedContentBlock, msg)
}

func errBridgeUnavailable(message string) *rpcError {
	return newRPCError(rpcInternalError, codeBridgeUnavailable, message)
}

func errBridgeTimeout(message string) *rpcError {
	return newRPCError(rpcInternalError, codeBridgeTimeout, message)
}

// mapRunError 把终态运行错误映射为 JSON-RPC 错误（不伪造 stopReason）。
func mapRunError(message, errorKind string) *rpcError {
	if errorKind == "" {
		errorKind = "generic"
	}
	if message == "" {
		message = "agent run failed"
	}
	return newRPCError(rpcRunError, errorKind, message)
}

// mapBridgeError 把 bridge 调用错误映射为 ACP JSON-RPC 错误。
// bridge 很多错误只有文案没有 code，因此先按 code 精确匹配，再按文案兜底。
func mapBridgeError(err error, fallbackCode string) *rpcError {
	if err == nil {
		return nil
	}
	code := fallbackCode
	msg := err.Error()
	var be *BridgeError
	if errors.As(err, &be) {
		if be.Code != "" {
			code = be.Code
		}
		if be.Message != "" {
			msg = be.Message
		}
	} else {
		// 非 *BridgeError 的上下文错误（注入的 bridge / 测试替身）也按同一口径归类。
		switch {
		case errors.Is(err, context.DeadlineExceeded):
			code = codeBridgeTimeout
		case errors.Is(err, context.Canceled):
			code = codeBridgeUnavailable
		}
	}
	switch code {
	case "session_not_found":
		return newRPCError(rpcSessionNotFound, codeUnknownSession, msg)
	case "invalid_mode":
		return newRPCError(rpcInvalidParams, codeInvalidMode, msg+" (available modes: hitl, auto, full-access)")
	case "provider_no_key", "provider_oauth_not_logged_in", "unauthorized", "auth_required":
		return newRPCError(rpcAuthRequired, codeAuthRequired, authRequiredMessage(msg))
	case "plugin_workspace_invalid", "denied":
		return newRPCError(rpcDenied, codeDenied, msg)
	case "session_locked":
		return newRPCError(rpcSessionLocked, codeSessionLocked, sessionLockedMessage(msg))
	case "interrupt_fallback":
		return newRPCError(rpcInternalError, "interrupt_fallback", msg)
	case "bridge_timeout":
		return errBridgeTimeout(msg)
	case "bridge_unavailable":
		return errBridgeUnavailable(msg)
	case "command_too_large":
		return newRPCError(rpcInvalidParams, codePromptTooLarge, msg)
	case "image_too_large", "bad_request", "invalid_argument", "invalid_params":
		return newRPCError(rpcInvalidParams, codeInvalidParams, msg)
	}

	lower := strings.ToLower(msg)
	switch {
	case strings.Contains(lower, "locked by another instance") || strings.Contains(lower, "session is locked"):
		return newRPCError(rpcSessionLocked, codeSessionLocked, sessionLockedMessage(msg))
	case strings.Contains(lower, "session not found"):
		return newRPCError(rpcSessionNotFound, codeUnknownSession, msg)
	case strings.Contains(lower, "no api key") || strings.Contains(lower, "oauth") || strings.Contains(lower, "unauthorized"):
		return newRPCError(rpcAuthRequired, codeAuthRequired, authRequiredMessage(msg))
	case strings.Contains(msg, "插件已停用") || strings.Contains(lower, "permission denied") || strings.Contains(lower, "denied"):
		return newRPCError(rpcDenied, codeDenied, msg)
	case strings.Contains(msg, "unknown mode") || strings.Contains(msg, "invalid mode"):
		return newRPCError(rpcInvalidParams, codeInvalidMode, msg+" (available modes: hitl, auto, full-access)")
	case strings.Contains(msg, "workspace 为空") || strings.Contains(msg, "标题过长") || strings.Contains(msg, "must be an array"):
		return newRPCError(rpcInvalidParams, codeInvalidParams, msg)
	}
	if code != "" {
		return newRPCError(rpcInternalError, code, msg)
	}
	return newRPCError(rpcInternalError, codeBridgeError, msg)
}

func authRequiredMessage(msg string) string {
	return "HAI provider is not configured: " + msg +
		". Configure a provider in HAI settings (or run `hai setup`), then retry."
}

func sessionLockedMessage(msg string) string {
	return msg + " — this session is in use by another HAI process (desktop app or another editor); " +
		"close it there or start a new session."
}

func quote(s string) string {
	return `"` + s + `"`
}
