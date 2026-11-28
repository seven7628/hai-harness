package sandbox

// releaseSandbox 必须把 inner 的可选能力（BackgroundStarter）转发出去。
//
// 回归：2026-11 桌面端所有 run_in_background 都报「当前执行后端不支持后台运行」，
// 根因是 WithRelease 的包装类型只实现了 Run —— 类型断言看外层动态类型，能力被
// 包装吃掉。这里用一个同时实现 Sandbox + BackgroundStarter 的 fake 钉住。

import (
	"context"
	"os"
	"strings"
	"testing"
	"time"
)

type fakeBackgroundSandbox struct {
	started bool
}

func (f *fakeBackgroundSandbox) Run(context.Context, ExecSpec) (string, error) {
	return "", nil
}

func (f *fakeBackgroundSandbox) StartBackground(context.Context, ExecSpec) (BackgroundProc, error) {
	f.started = true
	return fakeBackgroundProc{}, nil
}

type fakeBackgroundProc struct{}

func (fakeBackgroundProc) Pid() int    { return 42 }
func (fakeBackgroundProc) Kill() error { return nil }

func TestWithReleasePreservesBackgroundStarter(t *testing.T) {
	inner := &fakeBackgroundSandbox{}
	sb := WithRelease(inner, nil)
	bs, ok := sb.(BackgroundStarter)
	if !ok {
		t.Fatalf("WithRelease 丢了 BackgroundStarter：动态类型 %T", sb)
	}
	proc, err := bs.StartBackground(context.Background(), ExecSpec{Command: "true", BackgroundLog: "/tmp/x"})
	if err != nil {
		t.Fatalf("StartBackground 失败: %v", err)
	}
	if !inner.started {
		t.Fatal("StartBackground 没有转发到 inner")
	}
	if proc.Pid() != 42 {
		t.Fatalf("pid = %d, want 42", proc.Pid())
	}
}

func TestWithReleaseBackgroundUnsupported(t *testing.T) {
	sb := WithRelease(NoSandbox{}, nil)
	// NoSandbox 本身实现了 BackgroundStarter；换成只实现 Run 的 fake。
	sb = WithRelease(runOnlySandbox{}, nil)
	bs, ok := sb.(BackgroundStarter)
	if !ok {
		t.Fatalf("releaseSandbox 应始终实现 BackgroundStarter（不支持时返回明确错误）")
	}
	if _, err := bs.StartBackground(context.Background(), ExecSpec{Command: "true"}); err == nil {
		t.Fatal("inner 不支持后台时应返回错误")
	} else if !strings.Contains(err.Error(), "不支持后台") {
		t.Fatalf("错误文案应明确说明不支持后台: %v", err)
	}
}

type runOnlySandbox struct{}

func (runOnlySandbox) Run(context.Context, ExecSpec) (string, error) { return "", nil }

// TestWithReleaseActuallyStartsBackground 真实进程验证：WithRelease 包装后的
// StartBackground 不是只“类型断言通过”，而是真的把进程拉起来并写日志。
func TestWithReleaseActuallyStartsBackground(t *testing.T) {
	logPath := t.TempDir() + "/bg.log"
	sb := WithRelease(NoSandbox{}, nil)
	bs, ok := sb.(BackgroundStarter)
	if !ok {
		t.Fatal("WithRelease(NoSandbox) 丢了 BackgroundStarter")
	}
	proc, err := bs.StartBackground(context.Background(), ExecSpec{
		Command:       "printf bg-ok; sleep 0.2",
		Shell:         "sh",
		BackgroundLog: logPath,
	})
	if err != nil {
		t.Fatalf("StartBackground: %v", err)
	}
	defer proc.Kill()
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		b, _ := os.ReadFile(logPath)
		if strings.Contains(string(b), "bg-ok") {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	b, _ := os.ReadFile(logPath)
	t.Fatalf("后台日志未出现 bg-ok: %q", string(b))
}
