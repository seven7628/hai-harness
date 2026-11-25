package artifacts

// paths.go 全局产物库的位置与坐标（docs/GLOBAL_ARTIFACTS_MIGRATION_2026-11-24.md §1/§8）。
//
// 两件事必须分开看，混起来就会写错：
//   - 版本库的**根**由调用方给（Store.Open(root)）。Phase 1 里 bridge 仍传
//     `<ws>/.artifacts`；迁移完成后统一传 DefaultGlobalRoot() 的返回值。
//   - 产物**坐标**从「工作区相对」变成「全局根相对」：entry 是 `<slug>/...` 的 posix
//     路径，不再带 `artifacts/` 前缀（旧数据不读、不迁移）。
//
// 本文件只有纯函数与常量：建目录（0700）是宿主/Store.Open 的责任 —— E2E 用临时 HOME
// 跑，库不该在"只是问一下路径"的时候就在用户家里留下一个目录。

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

const (
	// EnvArtifactsDir 覆盖全局根的环境变量（§1：测试/便携模式用，生产默认不设）。
	EnvArtifactsDir = "HAI_ARTIFACTS_DIR"
	// globalAppDir 应用配置目录名（与 memory/plugin 等模块同一个约定）。
	globalAppDir = ".go-code"
	// globalDirName 全局产物库在应用目录下的名字。
	globalDirName = "artifacts"
)

// ErrNoHome 取不到用户主目录（HOME 未设，os.UserHomeDir 也答不上来）。
//
// 单独一个哨兵而不是"返回相对路径"：`<cwd>/.go-code/artifacts` 看着合法，实际跟着
// cwd 漂移 —— 同一个进程里换了目录就是另一个库，用户会看到"产物全没了"。
var ErrNoHome = errors.New("artifacts: user home directory is unknown")

// DefaultGlobalRoot 全局产物库根：`$HAI_ARTIFACTS_DIR` 优先，否则 `$HOME/.go-code/artifacts`。
//
// 环境变量会被 TrimSpace 并转成绝对路径：相对路径随 cwd 漂移，而库根只要变一次就是
// 「另一个库」（索引、blob、锁全都在根下）。
//
// 不建目录：调用方拿到路径后自己 MkdirAll(0700)。这样"解析失败"与"没权限建"是两个
// 可分辨的错误，E2E 也不会因为一次探测就往临时 HOME 里写东西。
func DefaultGlobalRoot() (string, error) {
	if v := strings.TrimSpace(os.Getenv(EnvArtifactsDir)); v != "" {
		abs, err := filepath.Abs(v)
		if err != nil {
			return "", fmt.Errorf("artifacts: resolve %s=%q: %w", EnvArtifactsDir, v, err)
		}
		return abs, nil
	}
	home, err := os.UserHomeDir()
	if err != nil || strings.TrimSpace(home) == "" {
		return "", ErrNoHome
	}
	return GlobalRootForHome(home), nil
}

// GlobalRootForHome 主目录 → 全局库根（纯函数，给测试与 E2E 拼临时 HOME 用）。
//
// home 为空返回 "": 空 HOME 拼出来的相对路径是一个看似合法、实则跟着 cwd 漂移的库根，
// 由调用方（DefaultGlobalRoot）把它变成一个明确的错误。
func GlobalRootForHome(home string) string {
	home = strings.TrimSpace(home)
	if home == "" {
		return ""
	}
	return filepath.Join(home, globalAppDir, globalDirName)
}

// ErrInvalidEntry 产物 entry 不合法（坐标越界、slug 不合规、占用库内部名字）。
//
// 与 ErrInvalidPath 分开：后者是版本库自己的哈希输入归一化失败（`..`/绝对路径/空），
// 前者是「这条路径能不能当一个全局产物的坐标」这条产品规则，调用方要回的错误码也不同
// （Phase 2 的 publish 是 INVALID_ARG，读路径只当"没这个产物"）。
var ErrInvalidEntry = errors.New("invalid artifact entry")

// entrySlugMax slug 的长度上界（含）：`[a-z0-9][a-z0-9-]{0,63}`。
const entrySlugMax = 64

// reservedSlugs 全局根下**已经被版本库占用**的名字（§1）。
//
// 它们要么是索引/锁文件（index.json / index.journal / LOCK），要么是 store 自己管的
// 目录（idx / blobs / scratch / exports）。拿它们当 slug 会让产物源码与库内部状态同名，
// 而"产物根"与"库目录"共用一层时，唯一的区分手段就是这个保留名表。
var reservedSlugs = map[string]struct{}{
	indexFile:   {},
	journalFile: {},
	"idx":       {},
	blobsDir:    {},
	scratchDir:  {},
	exportsDir:  {},
	"LOCK":      {},
}

// ValidateArtifactEntry 校验一个**全局根相对**的产物 entry（新写入口的唯一闸门）。
//
// 规则（§1/§8，每条都挡一种真实的越界），全部通过才返回 nil，error 同时包住
// ErrInvalidEntry（以及可能的 ErrInvalidPath，便于调用方区分"越界"与"不合规"）：
//   - 非空、posix：反斜杠直接拒，不做平台归一化 —— entry 是跨窗口/跨机器的坐标，
//     Windows 风格的分隔符混进来，在别的机器上就成了文件名的一部分；
//   - 不是绝对路径、不含 `..`：复用 NormalizeRel，而不是再写一份逃逸判定；
//   - 至少 `<slug>/<file>` 两层：单层 entry 落在全局根正下方，与 index.json / LOCK /
//     blobs 同级，那是库的内部命名空间；
//   - 首段 slug 满足 `[a-z0-9][a-z0-9-]{0,63}`：它是目录名、URL 段与 picker 的 key，
//     大小写/下划线/空格都会在某一环被归一成另一个名字；
//   - 首段不是保留名、不以 `art_` 开头、不以 `.` 开头：库内部名字与隐藏目录都不能被
//     产物占用。
//
// 它**不**改 NormalizeRel 的行为（§5）：后者是版本库的哈希输入归一化，旧产物
// （`index.html` 这种单层 entry）仍必须能读能写；本函数只给 Phase 2 的新写入口用。
func ValidateArtifactEntry(entry string) error {
	if strings.Contains(entry, `\`) {
		return fmt.Errorf("%w: %q is not a posix path", ErrInvalidEntry, entry)
	}
	rel, err := NormalizeRel(entry)
	if err != nil {
		return fmt.Errorf("%w: %w", ErrInvalidEntry, err)
	}
	segs := strings.Split(rel, "/")
	if len(segs) < 2 {
		return fmt.Errorf("%w: %q must be <slug>/<file> (at least two segments)", ErrInvalidEntry, entry)
	}
	if err := validateArtifactSlug(segs[0]); err != nil {
		return fmt.Errorf("%w: %q: %w", ErrInvalidEntry, entry, err)
	}
	return nil
}

// ArtifactSlug 取 entry 的首段 slug（`landing/index.html` → `landing`）。
//
// 先校验整条 entry 再取首段：slug 单独合规不代表 entry 合规（`landing/../x/y` 的首段
// 看着没问题，归一化后却是另一个目录），而 Phase 2 的 board picker / 目录分配只需要
// "这条 entry 的产物根叫什么"，不该顺手接受一条非法坐标。
func ArtifactSlug(entry string) (string, error) {
	if err := ValidateArtifactEntry(entry); err != nil {
		return "", err
	}
	rel, err := NormalizeRel(entry)
	if err != nil {
		// 不可达：ValidateArtifactEntry 已经归一化成功过。留一条明确的错误而不是
		// 返回空 slug，否则调用方会拿 "" 去拼路径。
		return "", fmt.Errorf("%w: %w", ErrInvalidEntry, err)
	}
	slug, _, _ := strings.Cut(rel, "/")
	return slug, nil
}

// validateArtifactSlug 首段 slug 的格式与保留名检查（`[a-z0-9][a-z0-9-]{0,63}`）。
//
// 保留名/`art_` 前缀在正则下其实也过不了（它们带 `.` `_` 或大写），这里仍然显式判：
// 前者是**磁盘契约**（库自己的文件名），后者是**身份契约**（id 的命名空间），
// 两者都不该依赖"slug 字符集刚好不允许"。顺序也是刻意的 —— 先给最有解释力的错误。
func validateArtifactSlug(slug string) error {
	switch {
	case slug == "":
		return errors.New("slug is empty")
	case len(slug) > entrySlugMax:
		return fmt.Errorf("slug %q is longer than %d characters", slug, entrySlugMax)
	case strings.HasPrefix(slug, "."):
		return fmt.Errorf("slug %q must not start with '.'", slug)
	}
	if _, ok := reservedSlugs[slug]; ok {
		return fmt.Errorf("slug %q is reserved by the artifact store", slug)
	}
	if strings.HasPrefix(slug, artifactIDPrefix) {
		return fmt.Errorf("slug %q must not use the %s prefix", slug, artifactIDPrefix)
	}
	for i := 0; i < len(slug); i++ {
		c := slug[i]
		switch {
		case c >= 'a' && c <= 'z', c >= '0' && c <= '9':
		case c == '-' && i > 0: // '-' 不能打头：目录名不该长得像命令行选项
		default:
			return fmt.Errorf("slug %q must match [a-z0-9][a-z0-9-]{0,63}", slug)
		}
	}
	return nil
}
