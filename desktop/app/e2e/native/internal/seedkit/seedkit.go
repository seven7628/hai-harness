// Package seedkit 是 e2e seed 工具的公共零件：全局库根/来源工作区解析 + 源码落盘。
//
// 迁移到全局产物库之后，seed 写的不再是「工作区里的 .artifacts」，而是
// `$HOME/.go-code/artifacts`（或 `HAI_ARTIFACTS_DIR` 覆盖）。工作区退化成**来源元数据**
// （Artifact.WSKey 只做 provenance/审计，不进 id），但它仍是必填的位置参数：
// PublishRequest 要求它，e2e 断言的来源 badge 也是它。
//
// 口径与 bridge 一致：根走 artifacts.DefaultGlobalRoot()，工作区做 Abs + EvalSymlinks
// （同一个目录的符号链接写法不该被记成两个来源）。
//
// 为什么单独一个包而不是每个 seed 抄一遍：8 个 seed 各解析一次 `--root`，只要有一处
// 顺序不同（env 与 flag 谁优先）就会写出"两个库"，而症状是列表里少一张卡 —— 最难查的
// 那种失败。
package seedkit

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/seven7628/hai-harness/artifacts"
)

// Args 一次解析的结果。
type Args struct {
	// Root 全局库根（绝对路径）。--root > $HAI_ARTIFACTS_DIR > $HOME/.go-code/artifacts。
	Root string
	// Positional 去掉选项之后的位置参数（各 seed 自己解释：workspace / 子命令 / boardId）。
	Positional []string
	// Local 本工具私有的选项（Parse 的 local 参数），如 --slug / --title / --body。
	Local map[string]string
}

// Parse 解析 `[--root DIR] [<local> V]... <positional...>`。
//
// local 是本工具私有的选项名（`--slug` 等）；给了名字才会被消费，否则一律按未知选项报错。
// 未知的 `-x` 直接报错：拼错一个选项就静默 fallback 到默认库根，会让 seed 把数据写进
// 真实 HOME，而 e2e 只看到"列表里没有这张卡"。
func Parse(argv []string, local ...string) (Args, error) {
	a := Args{Local: map[string]string{}}
	owns := func(name string) bool {
		for _, l := range local {
			if l == name {
				return true
			}
		}
		return false
	}
	for i := 0; i < len(argv); i++ {
		arg := argv[i]
		switch {
		case arg == "--root":
			if i+1 >= len(argv) {
				return Args{}, fmt.Errorf("--root needs a directory")
			}
			i++
			a.Root = argv[i]
		case strings.HasPrefix(arg, "--root="):
			a.Root = strings.TrimPrefix(arg, "--root=")
		case strings.HasPrefix(arg, "--") && strings.Contains(arg, "="):
			name, value, _ := strings.Cut(arg, "=")
			if !owns(name) {
				return Args{}, fmt.Errorf("unknown flag %q (accepted: %s)", name, strings.Join(local, ", "))
			}
			a.Local[name] = value
		case strings.HasPrefix(arg, "--"):
			if !owns(arg) {
				return Args{}, fmt.Errorf("unknown flag %q (accepted: %s)", arg, strings.Join(local, ", "))
			}
			if i+1 >= len(argv) {
				return Args{}, fmt.Errorf("%s needs a value", arg)
			}
			i++
			a.Local[arg] = argv[i]
		case strings.HasPrefix(arg, "-") && arg != "-":
			return Args{}, fmt.Errorf("unknown flag %q (only --root is supported)", arg)
		default:
			a.Positional = append(a.Positional, arg)
		}
	}
	root := strings.TrimSpace(a.Root)
	if root == "" {
		// 与 bridge 完全同一条：EnvArtifactsDir → $HOME/.go-code/artifacts。
		var err error
		if root, err = artifacts.DefaultGlobalRoot(); err != nil {
			return Args{}, fmt.Errorf("%w (pass --root or set HOME/%s)", err, artifacts.EnvArtifactsDir)
		}
	}
	abs, err := filepath.Abs(root)
	if err != nil {
		return Args{}, fmt.Errorf("resolve root %q: %w", root, err)
	}
	a.Root = abs
	return a, nil
}

// Need 校验至少有 n 个位置参数（不够就把 usage 打到 stderr 的同一句话回出去）。
func (a Args) Need(n int, usage string) error {
	if len(a.Positional) < n {
		return fmt.Errorf("usage: %s", usage)
	}
	return nil
}

// Workspace 位置参数 → 来源工作区绝对路径（符号链接解析后）。
//
// 不要求目录已经存在：seed 常常先建库再让 UI 去建工作区；EvalSymlinks 失败就保留 Abs
// 的结果（与旧 seed 的 `if real, err := ...; err == nil` 同一行为）。
func Workspace(arg string) (string, error) {
	if strings.TrimSpace(arg) == "" {
		return "", fmt.Errorf("workspace is empty")
	}
	ws, err := filepath.Abs(arg)
	if err != nil {
		return "", err
	}
	if real, err := filepath.EvalSymlinks(ws); err == nil {
		ws = real
	}
	return ws, nil
}

// WriteSource 把产物源码写到全局根下（`<root>/<globalRel>`）。
//
// 目录 0700 / 文件 0600：库根是用户私有数据，源码与版本库同级，权限口径必须一致 ——
// 一个 0644 的产物文件在共享机器上就等于把用户内容公开了。
func WriteSource(root, globalRel string, body []byte) error {
	abs := filepath.Join(root, filepath.FromSlash(globalRel))
	if err := os.MkdirAll(filepath.Dir(abs), 0o700); err != nil {
		return fmt.Errorf("write source %s: %w", globalRel, err)
	}
	if err := os.WriteFile(abs, body, 0o600); err != nil {
		return fmt.Errorf("write source %s: %w", globalRel, err)
	}
	return nil
}

// WriteSourceTree 按 map（全局相对 posix → 内容）落盘整棵源码树。
//
// seed 的 fixture 是"一整棵目录"，一次写完再收集闭包：先写一半就 CollectClosure 会得到
// 少文件的版本，表现为"打开画板后 CSS 404"。
func WriteSourceTree(root string, files map[string]string) error {
	for rel, body := range files {
		if err := WriteSource(root, rel, []byte(body)); err != nil {
			return err
		}
	}
	return nil
}

// Fail 打一行前缀化的错误到 stderr 并 exit(1)（各 seed 的 main 共用）。
func Fail(err error) {
	fmt.Fprintln(os.Stderr, err)
	os.Exit(1)
}

// LocalOr 取本工具私有选项的值（缺省返回 def）。
func (a Args) LocalOr(name, def string) string {
	if v, ok := a.Local[name]; ok && strings.TrimSpace(v) != "" {
		return v
	}
	return def
}
