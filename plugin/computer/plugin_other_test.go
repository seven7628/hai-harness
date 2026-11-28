//go:build !darwin

package computer

// 非 macOS 的**降级契约**：Computer Use 不可用是「平台不支持」，不是「组件损坏」。
//
// 两者在 UI 上的差别是操作性的：error 会给「重试」按钮（用户会反复点一个必然失败
// 的动作），unsupported 只展示原因、不提供安装/启用。截图工具（computer_screenshot）
// 随插件一起缺席 —— Executor 永远 nil，宿主不会注册视觉工具。

import (
	"context"
	"testing"

	"github.com/seven7628/hai-harness/plugin"
)

func TestStateUnsupportedOffDarwin(t *testing.T) {
	p := New(Config{PluginsDir: t.TempDir()})

	st := p.State(context.Background())
	if st.Status != plugin.StatusUnsupported {
		t.Fatalf("Status = %q, want %q", st.Status, plugin.StatusUnsupported)
	}
	if st.Reason == "" {
		t.Fatal("Reason 必须说明为什么不可用（UI 直接展示这句话）")
	}
	if p.IsEnabled() {
		t.Fatal("非 macOS 不应处于启用态")
	}
	if _, err := p.Enable(context.Background()); err == nil {
		t.Fatal("Enable 应明确失败（工具不会被注册）")
	}
	if exec := p.Executor(); exec != nil {
		t.Fatal("Executor 必须为 nil（computer_screenshot 等视觉工具不得注册）")
	}
}
