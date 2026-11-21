package artifacts

// closure.go —— 发布闭包（§6.3 / §13.4 的 Phase 1 实现，D3-A Slice 1）。
//
// 闭包回答一个问题：**这次 publish 到底把哪些文件装进了版本**。
//
// 两种形状，由 type 决定（不是由调用方各写一遍）：
//
//	非 design：入口所在目录的**常规文件**（不递归）—— 产物区约定是
//	          `artifacts/<name>/`，共享资源另建目录；跨目录依赖由 W2-1 的
//	          resolve.go 补齐，Phase 1 不跟进。
//	design：  产物根（`boards/` 的父目录）下**递归**—— 画板、`boards/assets/`、
//	          `design.json` / `design-system.json` 必须在同一版里，否则画布打开
//	          第二块板时它的 CSS/字体全 404。
//
// 三条硬约束（改之前先读）：
//  1. **入口恒被收入**，即使它命中噪声规则：它是"这个产物是什么"的声明，跳过它
//     等于让 publish 必然 ENTRY_MISSING。
//  2. **不跟进软链接/设备文件**：跟进符号链接等于让闭包范围由磁盘上的链接决定
//     （§6.3 步骤 2 的 ENTRY_OUTSIDE 逃逸面）。
//  3. **键必须是"工作区根相对 + posix"**：VersionID 以它为输入，绝对路径会让同一个
//     文件在不同调用方下算出不同版本哈希（幂等短路立刻失效）。

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

// 闭包上限（§20.3 表）。写成常量而不是配置：这些是**产品决策**（单文件 50MB 以上
// 不是"导出的产物"、200 个文件以上说明有人把构建产物目录当成了产物）。
const (
	closureMaxFiles      = 200
	closureMaxFileBytes  = 50 << 20
	closureMaxTotalBytes = 200 << 20
)

// ErrClosureTooLarge 闭包超出上限（§6.7 TOO_LARGE）。调用方按 errors.Is 分流，
// 不要匹配错误串 —— 文案会变，码不能变。
var ErrClosureTooLarge = errors.New("artifact closure too large")

// ClosureOptions 收集参数（0 值 = 上面的默认上限）。
type ClosureOptions struct {
	// Recursive 递归收集产物根。零值 false = 入口目录（非 design 的 Phase 1 口径）。
	Recursive     bool
	MaxFiles      int
	MaxFileBytes  int64
	MaxTotalBytes int64
}

func (o ClosureOptions) withDefaults() ClosureOptions {
	if o.MaxFiles <= 0 {
		o.MaxFiles = closureMaxFiles
	}
	if o.MaxFileBytes <= 0 {
		o.MaxFileBytes = closureMaxFileBytes
	}
	if o.MaxTotalBytes <= 0 {
		o.MaxTotalBytes = closureMaxTotalBytes
	}
	return o
}

// ClosureInfo 一次收集的事实（回给调用方/模型：响应里的 closure 字段）。
type ClosureInfo struct {
	// Root 产物根（工作区相对 posix；非 design 时 = 入口所在目录）。
	Root string
	// Recursive 是否递归收集（design = true）。
	Recursive bool
	// Kind 闭包的形状标签（契约字符串：`phase1-dir` / `design-recursive`）。
	Kind string
	// Files 实际收入的文件数；TotalBytes 它们的字节总数。
	Files      int
	TotalBytes int64
}

// CollectClosure 收集一次发布的闭包：Design 递归产物根，其余只收入口所在目录。
//
// wsRoot 是工作区根的**绝对**路径；entryRel 是工作区相对 posix 路径（入口必须存在
// 且是常规文件）。返回的 map 的键同样是工作区相对 posix 路径。
func CollectClosure(wsRoot, entryRel, typ string) (map[string][]byte, ClosureInfo, error) {
	recursive := typ == TypeDesign
	return CollectClosureWith(wsRoot, entryRel, typ, ClosureOptions{Recursive: recursive})
}

// CollectClosureWith 同上，显式给上限（测试与宿主定制用）。
func CollectClosureWith(wsRoot, entryRel, typ string, opts ClosureOptions) (map[string][]byte, ClosureInfo, error) {
	opts = opts.withDefaults()
	rel, err := NormalizeRel(entryRel)
	if err != nil {
		return nil, ClosureInfo{}, err
	}
	root := ArtifactRootFor(rel, typ)
	info := ClosureInfo{Root: root, Recursive: opts.Recursive, Kind: "phase1-dir"}
	if opts.Recursive {
		info.Kind = "design-recursive"
	}

	entryAbs := filepath.Join(wsRoot, filepath.FromSlash(rel))
	if st, serr := os.Stat(entryAbs); serr != nil || !st.Mode().IsRegular() {
		return nil, info, fmt.Errorf("%w: %s", ErrEntryMissing, rel)
	}
	rootAbs := wsRoot
	if root != "" {
		rootAbs = filepath.Join(wsRoot, filepath.FromSlash(root))
	}

	files := map[string][]byte{}
	if !opts.Recursive {
		if err := collectFlat(wsRoot, rootAbs, entryAbs, files, &info, opts); err != nil {
			return nil, info, err
		}
	} else if err := collectRecursive(wsRoot, rootAbs, entryAbs, files, &info, opts); err != nil {
		return nil, info, err
	}
	info.Files = len(files)
	if len(files) == 0 {
		// 只有"入口目录是空的"才会走到这里（入口自己恒被收入）。
		return nil, info, fmt.Errorf("%w: %s", ErrEntryMissing, rel)
	}
	return files, info, nil
}

// collectFlat 入口所在目录的常规文件（非递归，Phase 1 口径）。
func collectFlat(wsRoot, dirAbs, entryAbs string, files map[string][]byte, info *ClosureInfo, opts ClosureOptions) error {
	ents, err := os.ReadDir(dirAbs)
	if err != nil {
		return fmt.Errorf("artifacts: read closure dir: %w", err)
	}
	for _, e := range ents {
		if e.IsDir() {
			continue
		}
		abs := filepath.Join(dirAbs, e.Name())
		isEntry := sameAbsPath(abs, entryAbs)
		if !isEntry && IsClosureNoiseFile(e.Name()) {
			continue
		}
		if err := addClosureFile(wsRoot, abs, isEntry, files, info, opts); err != nil {
			return err
		}
	}
	return nil
}

// collectRecursive 产物根下的递归收集（Design）。
//
// 跳过噪声目录（node_modules/.git/隐藏目录）但不跳过**普通**子目录：`boards/assets/`
// 正是要收的东西。超出 200 个文件就失败而不是"收前 200 个"—— 半份闭包会发布出一个
// 缺资源的版本，比明确失败难查得多。
func collectRecursive(wsRoot, rootAbs, entryAbs string, files map[string][]byte, info *ClosureInfo, opts ClosureOptions) error {
	// 先排序再读：map 的键顺序不定，但错误信息（"哪个文件超限"）必须可复现。
	var paths []string
	err := filepath.WalkDir(rootAbs, func(p string, d fs.DirEntry, werr error) error {
		if werr != nil {
			return werr
		}
		if d.IsDir() {
			if p != rootAbs && IsClosureNoiseDir(d.Name()) {
				return fs.SkipDir
			}
			return nil
		}
		paths = append(paths, p)
		return nil
	})
	if err != nil {
		return fmt.Errorf("artifacts: walk closure root: %w", err)
	}
	sort.Strings(paths)
	for _, abs := range paths {
		isEntry := sameAbsPath(abs, entryAbs)
		if !isEntry && IsClosureNoiseFile(filepath.Base(abs)) {
			continue
		}
		if err := addClosureFile(wsRoot, abs, isEntry, files, info, opts); err != nil {
			return err
		}
	}
	return nil
}

// addClosureFile 收一个文件：类型/体积/上限/路径归一化全部在这里，两条收集路径共用。
func addClosureFile(wsRoot, abs string, isEntry bool, files map[string][]byte, info *ClosureInfo, opts ClosureOptions) error {
	// Lstat 而不是 Stat：Stat 会**跟进**软链接，于是"闭包里有什么"由磁盘上的链接决定
	// —— 一个 `assets -> ../../..` 就能把工作区外的文件读进版本库（§6.3 的逃逸面）。
	st, err := os.Lstat(abs)
	if err != nil {
		if isEntry {
			return fmt.Errorf("artifacts: stat entry: %w", err)
		}
		return nil // 收集途中被删掉的文件：跳过（不是"这个产物坏了"）
	}
	if st.Mode()&os.ModeSymlink != 0 {
		// 入口自己是软链接时放行（它是"这个产物是什么"的声明，模型/用户都可能这么摆），
		// 但目标必须仍在工作区内且是常规文件；其余软链接一律不收。
		if !isEntry {
			return nil
		}
		real, rerr := filepath.EvalSymlinks(abs)
		if rerr != nil {
			return fmt.Errorf("artifacts: resolve entry link %s: %w", filepath.Base(abs), rerr)
		}
		if _, rerr := RelFromRoot(wsRoot, real); rerr != nil {
			return fmt.Errorf("artifacts: entry link %s escapes the workspace: %w", filepath.Base(abs), rerr)
		}
		if st, err = os.Stat(abs); err != nil {
			return fmt.Errorf("artifacts: stat entry: %w", err)
		}
	}
	if !st.Mode().IsRegular() {
		// 目录/设备/FIFO 都不收：Phase 1 闭包只认常规文件（见文件头第 2 条）。
		return nil
	}
	if len(files) >= opts.MaxFiles {
		return fmt.Errorf("%w: more than %d files", ErrClosureTooLarge, opts.MaxFiles)
	}
	if st.Size() > opts.MaxFileBytes {
		return fmt.Errorf("%w: %s is larger than the %d-byte limit", ErrClosureTooLarge, filepath.Base(abs), opts.MaxFileBytes)
	}
	if info.TotalBytes+st.Size() > opts.MaxTotalBytes {
		return fmt.Errorf("%w: total size exceeds the %d-byte limit", ErrClosureTooLarge, opts.MaxTotalBytes)
	}
	rel, err := RelFromRoot(wsRoot, abs)
	if err != nil {
		return err
	}
	data, err := os.ReadFile(abs)
	if err != nil {
		return fmt.Errorf("artifacts: read %s: %w", rel, err)
	}
	files[rel] = data
	info.TotalBytes += int64(len(data))
	return nil
}

// RelFromRoot 绝对路径 → 工作区根相对 posix 路径（越界 = 错误，§6.3 步骤 2）。
func RelFromRoot(wsRoot, abs string) (string, error) {
	r, err := filepath.Rel(wsRoot, abs)
	if err != nil {
		return "", err
	}
	return NormalizeRel(filepath.ToSlash(r))
}

// sameAbsPath 两条绝对路径是否指向同一个文件（"entry 不受噪声规则约束"的判定）。
func sameAbsPath(a, b string) bool {
	if a == b {
		return true
	}
	if b == "" {
		return false
	}
	return filepath.Clean(a) == filepath.Clean(b)
}

// IsClosureNoiseFile 隐藏/临时/噪声文件（编辑器备份、系统垃圾、字节码）。
//
// 导出成公开函数是因为"跳过哪些文件"必须**只有一份**定义：Agent 工具的 promote
// （复制草稿）与闭包收集用两套规则的话，会出现"复制进来一个 .bak、发布时又被跳过"
// 的怪异中间态。
func IsClosureNoiseFile(name string) bool {
	if strings.HasPrefix(name, ".") {
		return true
	}
	switch name {
	case "Thumbs.db", "desktop.ini":
		return true
	}
	if strings.HasSuffix(name, "~") {
		return true
	}
	for _, suffix := range []string{".swp", ".swo", ".tmp", ".bak", ".part", ".pyc", ".DS_Store"} {
		if strings.HasSuffix(name, suffix) {
			return true
		}
	}
	return false
}

// IsClosureNoiseDir 隐藏/临时/噪声目录（递归收集时整棵跳过）。
func IsClosureNoiseDir(name string) bool {
	if strings.HasPrefix(name, ".") {
		return true
	}
	switch name {
	case "node_modules", "__pycache__", "venv", "dist", "build", "target",
		"vendor", "coverage", ".cache", "tmp", "temp":
		return true
	}
	return false
}

// RelUnderRoot 判断 rel 是否在 root 之下（root 为空 = 工作区根）。
//
// 给调用方做"这个文件属于这个产物吗"的判定（design 改稿的范围闸门）：裸的字符串
// 前缀判定会放过 `artifacts/landing-x`（它以 `artifacts/landing` 开头，但不是它的
// 子目录），于是改稿会把另一个产物的文件写进这一版的闭包。
func RelUnderRoot(rel, root string) bool {
	if root == "" {
		return true
	}
	if rel == root {
		return false // 根自己不是产物里的文件
	}
	return strings.HasPrefix(rel, root+"/")
}
