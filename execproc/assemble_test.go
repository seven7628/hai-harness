package execproc

import (
	"strings"
	"testing"
)

// TestAssembleNoHandshakeKeepsOutcome 握手前的超时/取消不能被误报成「运行时坏了」。
// 全量并发下 prelude 还没发出 hello 就被 kill 是真实竞态；此时模型最需要知道的是
// 结局（CANCELLED / TIMEOUT）与输出不可回收，而不是一句「没有握手」。
func TestAssembleNoHandshakeKeepsOutcome(t *testing.T) {
	tests := []struct {
		name string
		res  RunResult
		want string
	}{
		{"canceled", RunResult{Canceled: true, Timeout: -1}, "[CANCELLED"},
		{"timedout", RunResult{TimedOut: true, Timeout: 1500 * 1e6}, "[TIMEOUT after 1.5s"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			_, text := assembleParts(frameParts{}, "[exit: context canceled]", tc.res)
			if !strings.HasPrefix(text, tc.want) {
				t.Fatalf("text = %q, want prefix %q", text, tc.want)
			}
			if !strings.Contains(text, "nothing could be recovered") {
				t.Fatalf("no-handshake 结局必须说明输出不可回收: %q", text)
			}
			if strings.Contains(text, "no handshake") {
				t.Fatalf("有明确结局时不应退化成握手失败: %q", text)
			}
		})
	}

	// 没有结局信号时才走真正的握手失败文案。
	_, text := assembleParts(frameParts{}, "boom", RunResult{})
	if !strings.Contains(text, "no handshake") {
		t.Fatalf("无结局时仍应报握手失败: %q", text)
	}
}

// TestAssembleTimeoutWithPartialOutput 已有 result 帧时标 PARTIAL，不得声称无输出。
func TestAssembleTimeoutWithPartialOutput(t *testing.T) {
	_, text := assembleParts(frameParts{sawHello: true, out: "before-the-hang"}, "[exit: context deadline exceeded]", RunResult{TimedOut: true, Timeout: 1500 * 1e6})
	if !strings.Contains(text, "the output below is PARTIAL") || !strings.Contains(text, "before-the-hang") {
		t.Fatalf("partial output 必须标 PARTIAL 并保留输出: %q", text)
	}
}
