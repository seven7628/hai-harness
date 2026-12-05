package hooks

import (
	"strings"
	"testing"
	"time"
)

// TestAnchorDefaultsMatchClaude 超时默认值对齐 Claude Code（2026-12 reference）：
// command hook 600s；提交类事件 30s；硬上限 3600s。
func TestAnchorDefaultsMatchClaude(t *testing.T) {
	for ev, a := range Anchors {
		want := 600 * time.Second
		switch ev {
		case EventUserPromptSubmit:
			want = 30 * time.Second
		case EventSessionEnd:
			want = 1500 * time.Millisecond
		}
		if a.DefaultTimeout != want {
			t.Errorf("%s default timeout = %v, want %v", ev, a.DefaultTimeout, want)
		}
	}
	if maxTimeout != 3600*time.Second {
		t.Errorf("maxTimeout = %v, want 3600s", maxTimeout)
	}
}

// TestAsyncAllowedMatrix async 只允许在 Context 事件上。
func TestAsyncAllowedMatrix(t *testing.T) {
	allowed := map[Event]bool{
		EventSessionStart:       true,
		EventUserPromptSubmit:   false,
		EventPreToolUse:         false,
		EventPostToolUse:        true,
		EventPostToolUseFailure: true,
		EventPostToolBatch:      true,
		EventPreCompact:         false,
		EventPostCompact:        true,
		EventStop:               false,
		EventStopFailure:        true,
		EventNotification:       true,
		EventSessionEnd:         false,
	}
	for ev, want := range allowed {
		a, ok := ev.Anchor()
		if !ok {
			t.Fatalf("%s missing anchor", ev)
		}
		if a.AsyncAllowed != want {
			t.Errorf("%s AsyncAllowed = %v, want %v", ev, a.AsyncAllowed, want)
		}
		if want && a.Authority != AuthorityContext {
			t.Errorf("%s async-allowed but authority = %v", ev, a.Authority)
		}
	}
}

// TestTimeoutDurationAlwaysSeconds v2 起 timeout 一律按秒（旧版 >=1000 当毫秒的启发式取消）。
func TestTimeoutDurationAlwaysSeconds(t *testing.T) {
	a, _ := EventPostToolUse.Anchor()
	cases := []struct {
		in   float64
		want time.Duration
	}{
		{0, 600 * time.Second}, // 事件默认
		{2.5, 2500 * time.Millisecond},
		{600, 600 * time.Second},
		{1000, 1000 * time.Second}, // 不再是 1s
		{5000, maxTimeout},         // 超上限截断
		{-1, 0},                    // 非法
	}
	for _, c := range cases {
		got, ok := Handler{Timeout: c.in}.TimeoutDuration(a)
		if c.in < 0 {
			if ok {
				t.Errorf("timeout %v should be invalid", c.in)
			}
			continue
		}
		if !ok || got != c.want {
			t.Errorf("timeout %v → %v (ok=%v), want %v", c.in, got, ok, c.want)
		}
	}
}

// TestValidateDowngradesAsyncOnDecisionEvent 第三方配置里的决策类 async 降级为同步并告警。
func TestValidateDowngradesAsyncOnDecisionEvent(t *testing.T) {
	cfg := &Config{Events: map[Event][]Group{
		EventPreToolUse: {{Matcher: "", Hooks: []Handler{{Type: "command", Command: "echo hi", Async: true}}}},
	}}
	var warnings []string
	validate(cfg, &warnings)
	h := cfg.Events[EventPreToolUse][0].Hooks[0]
	if h.Async {
		t.Fatal("async on PreToolUse must be downgraded to sync")
	}
	if !warnContaining(warnings, "async 不支持 PreToolUse") {
		t.Fatalf("missing downgrade warning, got %v", warnings)
	}
}

// TestValidateDeliverRequiresAsync deliver 只在 async 下生效；同步配置里的 deliver 被清掉。
func TestValidateDeliverRequiresAsync(t *testing.T) {
	cfg := &Config{Events: map[Event][]Group{
		EventPostToolUse: {{Hooks: []Handler{{Type: "command", Command: "echo hi", Deliver: DeliverContext}}}},
		EventSessionStart: {{Hooks: []Handler{
			{Type: "command", Command: "echo a", Async: true, Deliver: DeliverContext},
		}}},
	}}
	var warnings []string
	validate(cfg, &warnings)
	if got := cfg.Events[EventPostToolUse][0].Hooks[0].Deliver; got != "" {
		t.Fatalf("sync handler deliver = %q, want cleared", got)
	}
	if got := cfg.Events[EventSessionStart][0].Hooks[0].Deliver; got != DeliverContext {
		t.Fatalf("async handler deliver = %q, want context", got)
	}
	if !warnContaining(warnings, "deliver 仅在 async 下生效") {
		t.Fatalf("missing deliver warning, got %v", warnings)
	}
}

// TestValidateStatusMessageTruncated statusMessage 超限截断（80 字符 + 省略号）。
func TestValidateStatusMessageTruncated(t *testing.T) {
	long := strings.Repeat("慢", 100)
	cfg := &Config{Events: map[Event][]Group{
		EventPostToolUse: {{Hooks: []Handler{{Type: "command", Command: "echo hi", StatusMessage: long}}}},
	}}
	var warnings []string
	validate(cfg, &warnings)
	got := cfg.Events[EventPostToolUse][0].Hooks[0].StatusMessage
	if n := len([]rune(got)); n != maxStatusMessageRunes+1 { // 80 + …
		t.Fatalf("statusMessage runes = %d, want %d", n, maxStatusMessageRunes+1)
	}
}

// TestValidateSectionRejectsAsyncOnDecisionEvent 保存时（hooks_set）直接拒绝，不留给运行期降级。
func TestValidateSectionRejectsAsyncOnDecisionEvent(t *testing.T) {
	sec := &Section{Events: map[string][]Group{
		"PreToolUse": {{Hooks: []Handler{{Type: "command", Command: "echo hi", Async: true}}}},
	}}
	if _, err := validateSection(sec); err == nil || !strings.Contains(err.Error(), "不支持异步") {
		t.Fatalf("want async rejection, got %v", err)
	}
}

// TestValidateSectionAcceptsAsyncContextEvent PostToolUse 的 async + deliver=context 合法。
func TestValidateSectionAcceptsAsyncContextEvent(t *testing.T) {
	sec := &Section{Events: map[string][]Group{
		"PostToolUse": {{Hooks: []Handler{{
			Type: "command", Command: "echo hi", Async: true, Deliver: DeliverContext,
			StatusMessage: "格式化中…", Timeout: 600,
		}}}},
	}}
	out, err := validateSection(sec)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	h := out.Events["PostToolUse"][0].Hooks[0]
	if !h.Async || h.Deliver != DeliverContext || h.Timeout != 600 {
		t.Fatalf("round-trip lost fields: %+v", h)
	}
}

// TestValidateSectionRejectsBadTimeout 超时上限/负数在保存时拒绝。
func TestValidateSectionRejectsBadTimeout(t *testing.T) {
	for _, timeout := range []float64{3601, 100000} {
		sec := &Section{Events: map[string][]Group{
			"PostToolUse": {{Hooks: []Handler{{Type: "command", Command: "echo hi", Timeout: timeout}}}},
		}}
		if _, err := validateSection(sec); err == nil || !strings.Contains(err.Error(), "超过上限") {
			t.Fatalf("timeout %v: want rejection, got %v", timeout, err)
		}
	}
}

// TestValidateSectionRejectsDeliverWithoutAsync / 未知 deliver / 超长 statusMessage。
func TestValidateSectionDeliverAndStatusMessage(t *testing.T) {
	cases := []struct {
		name string
		h    Handler
		want string
	}{
		{"deliver-without-async", Handler{Type: "command", Command: "echo", Deliver: DeliverContext}, "deliver 需要同时打开 async"},
		{"unknown-deliver", Handler{Type: "command", Command: "echo", Async: true, Deliver: "later"}, "deliver 只能是"},
		{"long-status", Handler{Type: "command", Command: "echo", StatusMessage: strings.Repeat("x", 81)}, "statusMessage 最多"},
	}
	for _, c := range cases {
		sec := &Section{Events: map[string][]Group{
			"PostToolUse": {{Hooks: []Handler{c.h}}},
		}}
		if _, err := validateSection(sec); err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: want %q, got %v", c.name, c.want, err)
		}
	}
}

func warnContaining(warnings []string, sub string) bool {
	for _, w := range warnings {
		if strings.Contains(w, sub) {
			return true
		}
	}
	return false
}

// TestV3Anchors SessionEnd 默认 1.5s、Notification 强制异步；其余新事件可 async。
func TestV3Anchors(t *testing.T) {
	if a, _ := EventSessionEnd.Anchor(); a.DefaultTimeout != 1500*time.Millisecond || a.AsyncAllowed {
		t.Fatalf("SessionEnd anchor = %+v", a)
	}
	if a, _ := EventNotification.Anchor(); !a.ForceAsync || !a.AsyncAllowed {
		t.Fatalf("Notification must be forced async: %+v", a)
	}
	for _, ev := range []Event{EventPostToolUseFailure, EventStopFailure, EventPostCompact} {
		a, ok := ev.Anchor()
		if !ok || !a.AsyncAllowed {
			t.Fatalf("%s anchor = %+v, ok=%v", ev, a, ok)
		}
	}
}

// TestSessionEndTimeoutCap SessionEnd 单条最多 60s：关闭不能被清理脚本挂住。
func TestSessionEndTimeoutCap(t *testing.T) {
	cfg := &Config{Events: map[Event][]Group{
		EventSessionEnd: {{scope: scopeUser, Hooks: []Handler{{Type: "command", Command: "true", Timeout: 120}}}},
	}}
	var warnings []string
	validate(cfg, &warnings)
	if got := cfg.Events[EventSessionEnd][0].Hooks[0].Timeout; got != sessionEndMaxTimeoutSeconds {
		t.Fatalf("SessionEnd timeout = %v, want %d", got, sessionEndMaxTimeoutSeconds)
	}
	if len(warnings) == 0 {
		t.Fatal("cap must warn, not silently truncate")
	}
}
