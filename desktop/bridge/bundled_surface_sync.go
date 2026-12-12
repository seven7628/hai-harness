package main

// 随包插件分发同步（2026-12）：让「上下文洞察 / 排行榜」这类产品插件像内置技能一样
// 跟着应用一起到用户机器上，而不是等用户去 CreateMode 里 surface_install。
//
// 机制与 bundled_skill_sync.go 同一个心智：Electron main spawn bridge 时以 env 传
// 内置插件**集合目录**（dev = 仓库 desktop/vendor/builtin-surfaces；打包 = Resources/
// builtin-surfaces），bridge 启动把每个子目录安装到 `~/.go-code/surfaces/<id>`。
//
// 四条不能回退的纪律：
//
//  1. **安装器只有一份**：走 surfaceStore.install（校验 / 暂存目录 / 拷贝后复算 hash /
//     flock / .bak / 原子写全在那一处）。这里只负责任务编排，不自己动 index。
//  2. **内容修订决定是否覆盖**：同 hash = 什么都不做；hash 变了（随包升级）= 覆盖。
//     升级保留 index 里的 enabled —— 用户关掉的插件不该被一次升级偷偷打开。
//  3. **用户的选择优先于随包**：dev 安装（热加载软链）与用户自己的同 id 插件
//     （Builtin=false）一律不动。打包内容的 id 撞上用户的插件时，用户赢。
//  4. **卸载留墓碑**：内置记录被 surface_remove / 设置页卸载后写 `builtin-removed.json`，
//     否则下次启动原样装回来 = 「卸载不生效」。只有随包 version **变高**时才会重新装回
//     （新版本是新内容，不是复活旧版）。显式重装（surface_install）会清掉墓碑。
//
// 失败一律不阻断启动：内置插件是增值内容，同步失败只打日志；插件页仍能看到错误态。

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/seven7628/hai-harness/internal/atomicfile"
)

// builtinSurfacesDirEnv bridge 环境变量：随包插件的集合目录（Electron main 注入）。
// 为空 = 没有随包插件（dev 直接跑 bridge / 测试），静默跳过。
const builtinSurfacesDirEnv = "GO_CODE_BUILTIN_SURFACES_DIR"

const (
	// surfaceBuiltinRemovedName 卸载墓碑：紧挨 index.json，记录「哪些内置插件被用户卸载过」。
	// 它是 surfaces 目录里的第二份持久状态（第一份是 index.json），但**不参与安装事务**：
	// 最坏情况是墓碑丢失 → 卸载过的插件复活一次；绝不因为墓碑坏了让插件装不上。
	surfaceBuiltinRemovedName    = "builtin-removed.json"
	surfaceBuiltinRemovedVersion = 1
)

// surfaceRemovedEntry 一条卸载记录。Version 是**被卸载时安装的那一版**（不是随包当前版）：
// 随包升级后 version 变高，同步据此决定「这是新内容，可以装回去」。
type surfaceRemovedEntry struct {
	ID        string `json:"id"`
	Version   string `json:"version"`
	RemovedAt string `json:"removedAt"`
}

type surfaceRemovedIndex struct {
	Version int                   `json:"version"`
	Items   []surfaceRemovedEntry `json:"items"`
}

// ---- 墓碑读写 ----

func (s *surfaceStore) builtinRemovedPath() string {
	return filepath.Join(s.Dir(), surfaceBuiltinRemovedName)
}

// readBuiltinRemoved 读墓碑。文件不存在 / 损坏 / 版本不符一律按空列表：
// 墓碑是「让用户少被打扰一次」的便利，不是安装事务的一部分。
func (s *surfaceStore) readBuiltinRemoved() surfaceRemovedIndex {
	empty := surfaceRemovedIndex{Version: surfaceBuiltinRemovedVersion, Items: []surfaceRemovedEntry{}}
	raw, err := os.ReadFile(s.builtinRemovedPath())
	if err != nil {
		return empty
	}
	var idx surfaceRemovedIndex
	if json.Unmarshal(raw, &idx) != nil || idx.Version != surfaceBuiltinRemovedVersion {
		return empty
	}
	if idx.Items == nil {
		idx.Items = []surfaceRemovedEntry{}
	}
	return idx
}

// mutateBuiltinRemoved 读-改-写墓碑（flock 串行化 + 原子替换，与 index 同一套原语）。
// fn 返回 false = 没有变化，不写盘（避免每次启动都把 mtime 碰一遍）。
func (s *surfaceStore) mutateBuiltinRemoved(fn func(*surfaceRemovedIndex) bool) error {
	path := s.builtinRemovedPath()
	lock, err := atomicfile.LockPath(path)
	if err != nil {
		return err
	}
	if lock != nil {
		defer lock.Close()
	}
	idx := s.readBuiltinRemoved()
	if !fn(&idx) {
		return nil
	}
	idx.Version = surfaceBuiltinRemovedVersion
	if idx.Items == nil {
		idx.Items = []surfaceRemovedEntry{}
	}
	body, err := json.MarshalIndent(idx, "", "  ")
	if err != nil {
		return err
	}
	body = append(body, '\n')
	return atomicfile.ReplaceReaderLocked(lock, path, bytes.NewReader(body), surfaceFileMode)
}

// recordBuiltinRemoved 记下「用户卸载了这个内置插件的这一版」。
func (s *surfaceStore) recordBuiltinRemoved(it surfaceEntry) error {
	rec := surfaceRemovedEntry{ID: it.ID, Version: it.Version, RemovedAt: time.Now().UTC().Format(time.RFC3339)}
	return s.mutateBuiltinRemoved(func(idx *surfaceRemovedIndex) bool {
		items := idx.Items[:0]
		for _, old := range idx.Items {
			if old.ID != rec.ID {
				items = append(items, old)
			}
		}
		idx.Items = append(items, rec)
		return true
	})
}

// clearBuiltinRemoved 忘掉某个 id 的卸载记录（重装成功 / 已装且内置）。
func (s *surfaceStore) clearBuiltinRemoved(id string) error {
	return s.mutateBuiltinRemoved(func(idx *surfaceRemovedIndex) bool {
		items := idx.Items[:0]
		found := false
		for _, old := range idx.Items {
			if old.ID == id {
				found = true
				continue
			}
			items = append(items, old)
		}
		idx.Items = items
		return found
	})
}

// ---- 同步 ----

// bundledSurfaceBeats 随包版本是否「新于」墓碑记录的版本（= 该重新装回）。
//
// 版本可解析（点分数字）时按数值比；不可解析时退化成「字符串不同」—— 我们自己的
// manifest 永远是可解析的，退化的那一支只兜第三方/手改过的目录，宁可多装一次
// 也不要把一个真的升级吞掉（装回来最多让用户再卸一次，吞掉则是修不好的旧版）。
func bundledSurfaceBeats(removed, bundled string) bool {
	r := strings.TrimSpace(removed)
	b := strings.TrimSpace(bundled)
	if b == "" {
		return false
	}
	if r == "" {
		return true
	}
	if cmp, ok := compareSkillVersions(b, r); ok {
		return cmp > 0
	}
	return b != r
}

// builtinSurfaceOwnsSource 这条记录是不是「我们自己装的那份」，只是当时还没打 builtin 标记。
//
// 迁移场景（真实存在）：0.1.0 的文档入口是仓库 `templates/surface-insights`，用户照做
// 装过一份（Builtin=false）。现在同一插件搬进了随包集合，如果不认这份记录，他永远停在
// 旧版 —— 而这并不是「用户自己的同 id 插件」，是我们自己的历史安装路径。
//
// 认两种来源：① Source 就在随包集合目录里；② Source 是仓库旧模板路径
// `<collection>/../../../templates/<id>`（dev 的 collection = <repo>/desktop/vendor/builtin-surfaces，
// 于是旧模板 = <repo>/templates/<id>；打包态这一支自然落空，不会误伤用户目录）。
func builtinSurfaceOwnsSource(source, collection, id string) bool {
	src := filepath.Clean(strings.TrimSpace(source))
	if src == "" || src == "." {
		return false
	}
	col := filepath.Clean(collection)
	if rel, err := filepath.Rel(col, src); err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(os.PathSeparator)) {
		return true
	}
	legacy := filepath.Clean(filepath.Join(col, "..", "..", "..", "templates", id))
	return src == legacy
}

// surfaceSourceGone dev 安装的源目录是否已经不存在（插件被搬走/删除 → 软链悬空）。
//
// 刻意用 os.Stat（跟随软链）而不是 Lstat：dev 记录的 Source 是安装时 EvalSymlinks
// 后的真实目录，用户把整个仓库分支删了 / 目录改名了，这里必须报「没了」。
func surfaceSourceGone(p string) bool {
	p = strings.TrimSpace(p)
	if p == "" {
		return true
	}
	info, err := os.Stat(p)
	return err != nil || !info.IsDir()
}

// syncBuiltinSurfaces 把一个「随包插件集合目录」下的每个插件子目录同步进 store。
//
// 返回真正装/升级过的 id（调用方据此推 surfaces_changed）。单个插件失败不拖累其余：
// 失败进 errors.Join，启动只打日志。
func syncBuiltinSurfaces(store *surfaceStore, src string) ([]string, error) {
	src = strings.TrimSpace(src)
	if src == "" {
		return nil, nil
	}
	entries, err := os.ReadDir(src)
	if err != nil {
		return nil, fmt.Errorf("随包插件目录不可读（%s）：%w", src, err)
	}
	installed := map[string]surfaceEntry{}
	if list := store.List(false); list.Status == surfaceApplied {
		for _, it := range list.Items {
			installed[it.ID] = it
		}
	}
	removed := map[string]surfaceRemovedEntry{}
	for _, it := range store.readBuiltinRemoved().Items {
		removed[it.ID] = it
	}

	var changed []string
	var errs []error
	seen := map[string]string{}
	for _, e := range entries {
		// 只认真实子目录：符号链接（用户可能把别处的插件链进来）与普通文件一律跳过，
		// 不跟随 —— 这一层不是安装器的输入校验（那里会拒），这里只是「集合里有哪些」。
		if e.Type()&os.ModeSymlink != 0 || !e.IsDir() {
			continue
		}
		target := filepath.Join(src, e.Name())
		source, verr := validateSurfaceSource(target, false)
		if verr != nil {
			errs = append(errs, fmt.Errorf("%s: %w", e.Name(), verr))
			continue
		}
		mf := source.manifest
		id := strings.TrimSpace(mf.ID)
		version := strings.TrimSpace(mf.Version)
		if prev, dup := seen[id]; dup {
			errs = append(errs, fmt.Errorf("随包插件 id 重复：%s（%s 与 %s）", id, prev, e.Name()))
			continue
		}
		seen[id] = e.Name()

		if it, ok := installed[id]; ok {
			// 用户的 dev 热加载 / 用户自己的同 id 插件：一律不动（用户赢）。
			//
			// 两个例外，都是「我们自己的东西坏了，帮用户修好」：
			//  ① dev 的源目录是我们自己的历史路径（旧 templates/<id> / 随包集合）且已经不存在
			//    —— 典型是 2026-12 把插件从 templates 搬进 vendor 后留下的悬空软链；
			//  ② 记录带 builtin 但目录被删/悬空（hash 相同也不能跳过，见 surfaceManifestIntact）。
			if it.Dev {
				if !surfaceSourceGone(it.Source) {
					continue // 源还在 = 用户的热加载，不动
				}
				if !builtinSurfaceOwnsSource(it.Source, src, id) {
					errs = append(errs, fmt.Errorf("dev 插件 %s 的源目录不存在（%s），记录保留未覆盖", id, it.Source))
					continue
				}
				// 我们自己的历史路径（旧 templates/<id>）且源没了 → 认领成随包拷贝。
				// 悬空软链由安装器的 displaceOld 挪进 .trash（os.Rename 不跟随软链）。
			} else {
				adopt := !it.Builtin && builtinSurfaceOwnsSource(it.Source, src, id)
				if !it.Builtin && !adopt {
					continue
				}
				if !adopt && it.Hash == source.hash && surfaceManifestIntact(store.Dir(), id) {
					// 内容没变。清掉陈旧墓碑：上一次卸载写墓碑后目录挪失败、或者装完墓碑没删。
					if _, stale := removed[id]; stale {
						if err := store.clearBuiltinRemoved(id); err != nil {
							errs = append(errs, fmt.Errorf("清除 %s 的陈旧卸载记录失败：%w", id, err))
						}
					}
					continue
				}
			}
		} else if rec, ok := removed[id]; ok && !bundledSurfaceBeats(rec.Version, version) {
			// 用户卸载过这一版（或更新的一版）：不复活。随包 version 变高才重装。
			continue
		}

		rec := store.InstallBuiltin(target)
		switch rec.Status {
		case surfaceApplied:
			changed = append(changed, id)
		case surfaceAlreadyInstalled:
			// 内容一致且内置位已对齐：不是变更，不推 surfaces_changed。
		default:
			errs = append(errs, fmt.Errorf("安装内置插件 %s 失败（%s）：%s", id, rec.Status, rec.Reason))
		}
	}
	return changed, errors.Join(errs...)
}

// ensureBuiltinSurfaces 启动时调用（见 main.go 的 serve）。失败只打日志，绝不阻断启动。
func (m *manager) ensureBuiltinSurfaces() {
	src := strings.TrimSpace(os.Getenv(builtinSurfacesDirEnv))
	if src == "" {
		return
	}
	changed, err := syncBuiltinSurfaces(&m.surfaces, src)
	if err != nil {
		fmt.Fprintf(os.Stderr, "⚠ 随包插件同步：%v\n", err)
	}
	if len(changed) == 0 {
		return
	}
	fmt.Fprintf(os.Stderr, "· 随包插件已同步：%s\n", strings.Join(changed, ", "))
	log.Printf("surfaces: 随包插件已同步 %d 个（%s）", len(changed), strings.Join(changed, ", "))
	// 渲染层的 loader 收到就会重算 provider（新标签/菜单入口即时可见）。
	// 启动期这一步在 bridge_ready 之前，事件可能早于渲染层订阅 —— index.json 已经落盘，
	// 首次 surface:index 仍会读到；这条 push 主要服务「运行中的多余实例 / 热重启」。
	m.PushSurfacesChanged()
}
