//go:build darwin

package sandbox

import (
	"path/filepath"
	"strings"
	"testing"
)

// 产物版本库（<ws>/.artifacts）在沙箱侧必须「读开、写关」（§12.2 M18）。
//
// 为什么这一条不能只靠文件工具闸：`.artifacts/` 是 V2 的唯一事实源，而
// `bash "rm -rf .artifacts"` / `python` 直接写盘都**不经过** tools/builtin 的路径闸。
// 工具闸挡的是"模型自己声明要改版本库"，Seatbelt 挡的是"任何子进程改了它"。
//
// 审的是 buildPolicy 的字符串（纯函数），不起子进程：策略写错位置的后果不是报错，
// 而是静默放行 —— 那才是这条用例真正要防的。
func TestSeatbeltPolicyMakesArtifactStoreReadOnly(t *testing.T) {
	ws := "/tmp/policy-ws"
	store := filepath.Join(ws, ".artifacts")
	s := &Seatbelt{
		Home:             "/tmp/policy-home",
		Workspace:        ws,
		Sensitive:        []string{"/tmp/policy-home/.go-code"},
		ReadOnlySubpaths: []string{store},
	}
	pol := s.buildPolicy()

	readAllow := `(allow file-read* (subpath "` + store + `"))`
	writeDeny := `(deny file-write* (subpath "` + store + `"))`
	wsWriteAllow := `(allow file-write* (subpath "` + ws + `"))`
	if !strings.Contains(pol, readAllow) {
		t.Fatalf("策略里没有版本库的读放行（管理页/预览宿主读不了）:\n%s", pol)
	}
	if !strings.Contains(pol, writeDeny) {
		t.Fatalf("策略里没有版本库的写拒绝（bash 可以篡改索引/清单）:\n%s", pol)
	}
	// 顺序即语义：workspace 的宽写放行在前，deny 在后才生效（SBPL 后规则胜）。
	wi := strings.Index(pol, wsWriteAllow)
	di := strings.Index(pol, writeDeny)
	if wi < 0 {
		t.Fatalf("策略里没有 workspace 的写放行：用例前提不成立")
	}
	if di < wi {
		t.Fatalf("版本库 deny 写在 workspace 写放行之前 —— 会被覆盖（后规则胜）")
	}
	if tail := pol[di:]; strings.Contains(tail, `(allow file-write* (subpath "`+store+`"))`) {
		t.Fatalf("版本库写拒绝之后又出现了它的写放行:\n%s", tail)
	}
}

// NewSeatbelt 必须**自动**把 <ws>/.artifacts 加进 ReadOnlySubpaths。
//
// 为什么钉在构造函数而不是装配方：装配点有好几个（桌面 bridge、Hub 智能体 home、
// 测试脚手架），漏一处就等于"那个入口的 bash 能改版本库"。放进构造函数 + 一条断言，
// 才能保证"只要有沙箱就有这条保护"。
func TestNewSeatbeltAddsArtifactStoreToReadOnlySubpaths(t *testing.T) {
	if !Available() {
		t.Skip("本机没有 sandbox-exec，跳过（Linux/CI 容器）")
	}
	ws := t.TempDir()
	sb, err := NewSeatbelt(ws, WithNoProbe())
	if err != nil {
		t.Fatalf("NewSeatbelt: %v", err)
	}
	want := filepath.Join(resolveRealPath(ws), ".artifacts")
	found := false
	for _, p := range sb.ReadOnlySubpaths {
		if p == want {
			found = true
			break
		}
	}
	if !found {
		t.Fatalf("ReadOnlySubpaths 里没有 %s：%v", want, sb.ReadOnlySubpaths)
	}
	if !strings.Contains(sb.Policy, `(deny file-write* (subpath "`+want+`"))`) {
		t.Fatalf("生成的策略里没有版本库写拒绝:\n%s", sb.Policy)
	}
}
