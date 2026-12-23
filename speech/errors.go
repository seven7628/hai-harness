package speech

import (
	"context"
	"errors"
	"fmt"
)

// ErrorCode TTS/Speech 分类错误码（05 §3.3）。失败必须带分类码，不静默。
type ErrorCode string

const (
	ErrCodeAuth         ErrorCode = "tts_auth"
	ErrCodeRateLimit    ErrorCode = "tts_rate_limit"
	ErrCodeTimeout      ErrorCode = "tts_timeout"
	ErrCodeUnsupported  ErrorCode = "tts_unsupported"
	ErrCodeInvalidInput ErrorCode = "tts_invalid_input"
	ErrCodeUnavailable  ErrorCode = "tts_upstream"
	ErrCodeCancelled    ErrorCode = "tts_cancelled"
	ErrCodeTooLarge     ErrorCode = "tts_audio_too_large"

	// Speech 运行时/宿主层错误码。
	ErrCodeEventBackpressure ErrorCode = "event_backpressure"
	ErrCodeQueueFull         ErrorCode = "speech_queue_full"
	ErrCodeAudioStore        ErrorCode = "audio_store_error"
	ErrCodeConfig            ErrorCode = "speech_config_invalid"
)

// Error 带分类码的 Speech 错误。
type Error struct {
	Code      ErrorCode
	Message   string
	Retryable bool
	Cause     error
}

func (e *Error) Error() string {
	if e == nil {
		return ""
	}
	if e.Message != "" {
		return fmt.Sprintf("%s: %s", e.Code, e.Message)
	}
	if e.Cause != nil {
		return fmt.Sprintf("%s: %v", e.Code, e.Cause)
	}
	return string(e.Code)
}

func (e *Error) Unwrap() error {
	if e == nil {
		return nil
	}
	return e.Cause
}

// NewError 构造分类错误。
func NewError(code ErrorCode, msg string, retryable bool, cause error) *Error {
	return &Error{Code: code, Message: msg, Retryable: retryable, Cause: cause}
}

// ErrorCodeOf 提取错误码；未知错误按 tts_upstream（可重试）归类，除非是取消。
func ErrorCodeOf(err error) ErrorCode {
	if err == nil {
		return ""
	}
	var se *Error
	if errors.As(err, &se) {
		return se.Code
	}
	if errors.Is(err, context.Canceled) {
		return ErrCodeCancelled
	}
	return ErrCodeUnavailable
}

// IsRetryable 是否可在尚未产出音频字节前重试。
func IsRetryable(err error) bool {
	if err == nil {
		return false
	}
	var se *Error
	if errors.As(err, &se) {
		return se.Retryable
	}
	return !errors.Is(err, context.Canceled)
}

// ErrorMessage 返回面向 UI 的简短消息（不含密钥/请求体）。
func ErrorMessage(err error) string {
	if err == nil {
		return ""
	}
	var se *Error
	if errors.As(err, &se) {
		if se.Message != "" {
			return se.Message
		}
		if se.Cause != nil {
			return se.Cause.Error()
		}
	}
	return err.Error()
}
