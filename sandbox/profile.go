package sandbox

// profile.go：本地沙箱（macOS Seatbelt / Linux bubblewrap）**共用的路径归一化**。
//
// 为什么单独一层：两个后端面对的是同一组用户决策 —— workspace 可写、home 可读
// （可选可写）、敏感路径 deny、受管子树重开、只读根。归一化（~ 展开、真实路径、
// 显式 deny 剔除默认 carve-out）必须只写一份：两边各写一份，迟早出现「macOS 放行
// 了、Linux 没放行」这种只在某个平台复现的 bug。
//
// 后端只负责把这份 profile **翻译**成自己的策略语言（SBPL / bwrap argv）。

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/seven7628/hai-harness/harnesscfg"
)

// Option 本地沙箱后端的构造选项（macOS Seatbelt / Linux bubblewrap 共用）。
type Option func(*Seatbelt)

// SeatbeltOption 历史名字，保留为别名（既有调用方/测试不需要改）。
type SeatbeltOption = Option

// newProfile 归一化一份执行边界配置（不生成策略、不探测）。
//
// 返回的 *Seatbelt 只是「配置载体」（字段在两个平台都编译），不代表后端是
// Seatbelt —— Linux 后端同样消费它，再翻译成 bwrap argv。
func newProfile(workspace string, opts []Option) (*Seatbelt, error) {
	abs, err := filepath.Abs(workspace)
	if err != nil {
		return nil, fmt.Errorf("workspace %q: %w", workspace, err)
	}
	home, err := os.UserHomeDir()
	if err != nil || home == "" {
		return nil, fmt.Errorf("home 解析失败: %v", err)
	}
	home = resolveRealPath(home)
	s := &Seatbelt{Home: filepath.Clean(home), Workspace: resolveRealPath(filepath.Clean(abs))}
	for _, p := range defaultSensitivePaths {
		s.Sensitive = append(s.Sensitive, filepath.Join(home, p))
	}
	for _, o := range opts {
		o(s)
	}
	// 用户显式敏感路径（WithSensitivePaths）并入统一清单，与默认路径一起归一化。
	var explicitSensitive []string // 仅用户显式（剔除放行子树只用显式，默认 deny 不覆盖默认 carve-out）
	for _, p := range s.userSensitive {
		resolved := resolveRealPath(resolveHome(s.Home, p))
		s.Sensitive = append(s.Sensitive, resolved)
		explicitSensitive = append(explicitSensitive, resolved)
	}
	// 敏感 deny 路径统一归一化为真实路径（seatbelt 按 VFS 解析后的真实 vnode 路径
	// 检查，/var → /private/var 的字面符号链接路径匹配不上——实测）。
	for i := range s.Sensitive {
		s.Sensitive[i] = resolveRealPath(s.Sensitive[i])
	}
	// 受管放行子树（默认 ~/.go-code/plugins）：真实路径归一化（同 deny 的 VFS 语义）；
	// 用户显式 deny 命中放行子树（相等或其父目录）→ 剔除该放行（显式 deny 意图优先）。
	// 注意：默认敏感路径（.go-code）是 plugins 的父目录，但它是「默认 deny 的 carve-out」
	// 而非「用户显式拒绝」——不参与剔除（否则默认放行恒被删，Browser Use 不可用）。
	for _, p := range defaultOpenSubpaths {
		s.OpenSubpaths = append(s.OpenSubpaths, resolveRealPath(resolveHome(s.Home, p)))
	}
	// 调用方额外重开的子树（如 Agent Hub 的智能体 home）：同样排在敏感 deny 之后。
	for _, p := range s.openExtra {
		s.OpenSubpaths = append(s.OpenSubpaths, resolveRealPath(resolveHome(s.Home, p)))
	}
	s.OpenSubpaths = filterExplicitDenied(s.OpenSubpaths, explicitSensitive)
	s.explicitSensitive = explicitSensitive
	// 只读放行子树（默认 ~/.go-code/previews）：同样归一化；与 OpenSubpaths 不相交，
	// 但用户显式 deny 命中它时同样剔除（显式 deny 意图优先于默认 carve-out）。
	for _, p := range defaultReadOnlyOpenSubpaths {
		s.ReadOnlySubpaths = append(s.ReadOnlySubpaths, resolveRealPath(resolveHome(s.Home, p)))
	}
	s.ReadOnlySubpaths = filterExplicitDenied(s.ReadOnlySubpaths, explicitSensitive)
	// 调用方注入的只读根同样归一化（buildPolicy 历史上在这里逐条 resolve；bwrap 后端
	// 也要用同一份绝对真实路径 ⇒ 统一在归一化阶段落定，两个后端读到的完全一致）。
	for i, p := range s.readOnlyExtra {
		s.readOnlyExtra[i] = resolveRealPath(resolveHome(s.Home, p))
	}
	// 仍然受保护的**密钥文件**（2026-12 用户决策：~/.go-code 整体开放，只 deny
	// settings.json* / keys.json）。判据与名单只在 harnesscfg 一处 —— 这里的正则
	// 与文件工具 / codemode / @引用用的是同一份规则。
	s.SecretRegex = harnesscfg.SecretPathRegex(s.Home)
	s.SecretFiles = harnesscfg.SecretPaths(s.Home, func(p string) bool {
		_, err := os.Stat(p)
		return err == nil
	})
	return s, nil
}

// filterExplicitDenied 放行子树被显式敏感路径命中（相等或为其父目录）时剔除 ——
// 用户显式 deny 意图优先于默认 carve-out（如 settings sensitive_paths 配了
// ~/.go-code/plugins 整体拒绝）。
func filterExplicitDenied(open, sensitive []string) []string {
	out := make([]string, 0, len(open))
	for _, o := range open {
		denied := false
		for _, sp := range sensitive {
			if sp == o || strings.HasPrefix(o, sp+string(filepath.Separator)) {
				denied = true
				break
			}
		}
		if !denied {
			out = append(out, o)
		}
	}
	return out
}
