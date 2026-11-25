package artifacts

// stamp_publish.go —— Design 的发布路径（D3-A Slice 1，实施计划 §3）。
//
// 一个产物只有**一条**写序（store.go 的 publishWith）。本文件不另写一条，只给那条
// 写序挂三个钩子，顺序就是 §3 定死的顺序：
//
//	内存 stamp → 写注册表 → blob → manifest → nidmap → meta → journal/L1 → 墓碑
//
// 四条容易写错的地方（改之前先读）：
//  1. **注册表在 blob 之前**。反过来的话，"blob 已写、注册表还没记"的中间态里下一次
//     publish 会给同一批元素发第二组 id —— 用户手里的引用全部指向旧 id，而旧 id 再也
//     没有元素对应（NID_NOT_FOUND 只能靠重新发布修，且修不回来）。
//  2. **墓碑最后写**。发布在写 blob/manifest 途中失败时版本根本不存在，此时把 id 判死
//     是凭空销毁身份（见 publishPre.Commit 的注释）。所以预留态写的是"有分配、无墓碑"。
//  3. **幂等比的是 SourceVersionID**（store.go publishWith）。stamp 会改字节，拿
//     VersionID 比"磁盘源码"永远不相等 —— 每存一次盘就多一个版本。
//  4. **注册表可以重建**。它丢了（用户手删、换机器）时从 Latest 的画板 blob 反推：
//     能证明的 First 就是 Latest（更早的版本号已经无从得知，别猜）。

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

// nidMapFile 版本内的 nid 投影文件名（`v<N>/nidmap.json`，§2）。写死是磁盘契约。
const nidMapFile = "nidmap.json"

// nidRegistryFile 版本无关注册表（`<id>/nid.json`，§17.5）。与 meta.json 同级：
// 它描述的是"这个产物有哪些 id 活着"，不随版本变化。
const nidRegistryFile = "nid.json"

// StampPublishOptions PublishStamped 的参数。
type StampPublishOptions struct {
	// Root 产物根（工作区相对 posix，如 `artifacts/landing`）：`boards/` 在它下面。
	// 空串表示"入口所在目录就是产物根"（产物只有一个目录的布局）。
	Root string
	// Stamp stamping 的上限（0 值取默认：单文件 2MB / 2000 元素 / 200 文件）。
	Stamp StampOptions
}

// PublishStamped 发布一次 Design 产物：先 stamping（补 data-nid），再走唯一写序。
//
// 返回值语义与 Publish 完全一致（Artifact/ArtifactVersion/error），调用方不需要知道
// 这一次是不是走了 stamping —— 版本记录里的 Kind/Stamp 会说明。
func (s *Store) PublishStamped(req PublishRequest, opts StampPublishOptions) (Artifact, ArtifactVersion, error) {
	root := strings.TrimSpace(opts.Root)
	if root == "" {
		// 没给根时按入口推：design 的根是 boards/ 的父目录。空根会让 isBoardFile
		// 认不出任何文件（它要求键相对产物根），stamp 静默变成空操作。
		root = ArtifactRootFor(req.Entry, TypeDesign)
	}
	var (
		reg     *NIDRegistry
		regPath string
	)
	pre := &publishPre{
		Transform: func(pc publishCtx, files map[string][]byte) (map[string][]byte, *StampInfo, error) {
			regPath = s.nidRegistryPath(pc.ID)
			r, err := ReadNIDRegistry(regPath)
			if err != nil {
				// 损坏的注册表必须让发布失败：静默当成空表会把墓碑全丢掉（旧 id 复活）。
				return nil, nil, err
			}
			if _, statErr := os.Stat(regPath); errors.Is(statErr, fs.ErrNotExist) && pc.Latest > 0 {
				if serr := s.seedNIDRegistry(r, pc.ID, pc.Latest, root); serr != nil {
					return nil, nil, serr
				}
			}
			before := cloneRegistry(r)
			stamped, info, serr := StampFiles(files, root, r, pc.Version, opts.Stamp)
			if serr != nil {
				return nil, nil, serr
			}
			// 预留态 = 本次分配/收编的结果 + **本次不落墓碑**（理由见文件头第 2 条）。
			reserved := cloneRegistry(r)
			for nid, rec := range reserved.NIDs {
				if rec.Deleted && !before.NIDs[nid].Deleted {
					rec.Deleted = false
					reserved.NIDs[nid] = rec
				}
			}
			if werr := WriteNIDRegistry(regPath, reserved); werr != nil {
				return nil, nil, werr
			}
			reg = r
			return stamped, &info, nil
		},
		Sidecar: func(pc publishCtx, _ ArtifactVersion, files map[string][]byte) error {
			return s.writeNIDMap(pc.ID, pc.Version, buildNIDMap(files, root))
		},
		Commit: func(pc publishCtx, _ ArtifactVersion) error {
			if reg == nil || regPath == "" {
				return nil
			}
			return WriteNIDRegistry(regPath, reg)
		},
	}
	return s.publishWith(req, pre)
}

// PublishCollected 发布一次已收集好的闭包：Design 类型走 stamping，其余类型走快照。
//
// 为什么由版本库来分这一支：两个调用点（Agent 工具、bridge 命令）已经各自要收集闭包，
// 再各自写一遍 `if type == design { PublishStamped }` 就是两份"哪种类型要 stamp"的
// 判定 —— 迟早有一处漏改，表现为"工具发布的产物能选中、用户点发布的不能"。
//
// closureRoot 来自 CollectClosure 的 ClosureInfo.Root（Design 的产物根）。
func (s *Store) PublishCollected(req PublishRequest, closureRoot string) (Artifact, ArtifactVersion, error) {
	typ := strings.TrimSpace(req.Type)
	// 与 publishWith 同一条兜底：调用方没带 type 时先认**已有产物**，最后才按入口
	// 扩展名推断。否则重发布一个 design 产物会在这里走 Publish（非 stamp）分支，
	// 闭包虽已递归，但新版本没有 data-nid，画板身份直接断掉。
	if typ == "" && req.WSKey != "" && req.Entry != "" {
		if cur, err := s.Get(artifactIDFor(req.Scope, req.WSKey, req.Entry)); err == nil {
			typ = cur.Type
		}
	}
	if typ == "" {
		typ = InferType(req.Entry)
	}
	if typ == TypeDesign {
		return s.PublishStamped(req, StampPublishOptions{Root: closureRoot})
	}
	return s.Publish(req)
}

// nidRegistryPath 注册表的绝对路径（`<root>/<id>/nid.json`）。
func (s *Store) nidRegistryPath(id ArtifactID) string {
	return filepath.Join(s.root, string(id), nidRegistryFile)
}

// NIDRegistryPath 注册表路径（宿主/测试要读它时不必自己拼目录结构）。
func (s *Store) NIDRegistryPath(id ArtifactID) string { return s.nidRegistryPath(id) }

// nidMapPath 某版本的 nid 投影路径（`<id>/v<N>/nidmap.json`）。
func (s *Store) nidMapPath(id ArtifactID, version int) string {
	return filepath.Join(s.versionDir(id, version), nidMapFile)
}

// NIDMapPath 某版本 nidmap 的绝对路径。
func (s *Store) NIDMapPath(id ArtifactID, version int) string { return s.nidMapPath(id, version) }

// writeNIDMap 原子写 `v<N>/nidmap.json`（排序 + 缩进：它进 diff 时要可读）。
func (s *Store) writeNIDMap(id ArtifactID, version int, m NIDMap) error {
	if m == nil {
		m = NIDMap{}
	}
	b, err := json.MarshalIndent(m, "", "  ")
	if err != nil {
		return fmt.Errorf("artifacts: encode nidmap: %w", err)
	}
	b = append(b, '\n')
	return s.writeAtomic(s.nidMapPath(id, version), b)
}

// ReadNIDMap 读某版本的 nid 投影（不存在返回 ErrVersionNotFound 的同类语义：空表）。
//
// 空表不是错误：老版本（Slice 0 之前）根本没有 nidmap，把它报成错误会让"回看第 3 版
// 的选区"在 UI 上变成一条红字。
func (s *Store) ReadNIDMap(id ArtifactID, version int) (NIDMap, error) {
	b, err := os.ReadFile(s.nidMapPath(id, version))
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return NIDMap{}, nil
		}
		return nil, err
	}
	var m NIDMap
	if err := json.Unmarshal(b, &m); err != nil {
		return nil, fmt.Errorf("artifacts: parse nidmap %s: %w", s.nidMapPath(id, version), err)
	}
	if m == nil {
		m = NIDMap{}
	}
	return m, nil
}

// buildNIDMap 扫一遍**已 stamp 的**文件，产出 nid → file:line:col（§2 的版本投影）。
//
// 行列口径与 data-src 完全一致（token 起始字节 → 1 基行列）：画布按 nid 跳源码时，
// 两个坐标系必须能互换。
func buildNIDMap(files map[string][]byte, root string) NIDMap {
	out := NIDMap{}
	boards := make([]string, 0, len(files))
	for p := range files {
		if isBoardFile(p, root) {
			boards = append(boards, p)
		}
	}
	sort.Strings(boards) // 跨文件重号时"保留哪一个"必须确定（字典序第一个）
	for _, p := range boards {
		src := files[p]
		ix := newLineIndex(src)
		w := newHTMLWalker(src)
		for {
			tok, ok := w.next()
			if !ok {
				break
			}
			if !tok.isElement || !validNID(tok.nid) {
				continue
			}
			if _, dup := out[tok.nid]; dup {
				continue
			}
			line, col := ix.lineCol(tok.start)
			out[tok.nid] = NIDRef{File: p, Line: line, Col: col, Tag: tok.tag}
		}
	}
	return out
}

// seedNIDRegistry 从 Latest 版本的画板 blob 重建注册表（§3「注册表可重建」）。
//
// 为什么 First 记 Latest：重建时**没有证据**说明这个 id 最早出现在哪一版（注册表
// 正是唯一记这件事的地方，它丢了）。写一个更小的数字等于编造历史，而 First 的用途
// 恰恰是"这个 id 是不是上一版才有的"。Last 同理只能保守地记 Latest。
//
// 读不出来的版本/文件**跳过而不是报错**：重建的目标是"尽量保住活着的 id"，
// 一份坏 blob 不该让整个产物从此发布不了。
func (s *Store) seedNIDRegistry(reg *NIDRegistry, id ArtifactID, latest int, root string) error {
	mv, err := s.readManifest(id, latest)
	if err != nil {
		return nil // 没有可读的上一版：空注册表就是事实（首次发布）
	}
	reg.ensure()
	for _, rel := range mv.FilePaths() {
		if !isBoardFile(rel, root) {
			continue
		}
		data, rerr := s.ReadVersionFile(id, latest, rel)
		if rerr != nil {
			continue
		}
		w := newHTMLWalker(data)
		for {
			tok, ok := w.next()
			if !ok {
				break
			}
			if !tok.isElement || !validNID(tok.nid) {
				continue
			}
			if _, seen := reg.NIDs[tok.nid]; seen {
				continue // 跨画板重号：先到先得，与 buildNIDMap 同一条规则
			}
			reg.NIDs[tok.nid] = NIDRecord{
				FP:    fingerprint(tok.tag, tok.attrs, tok.path),
				File:  rel,
				First: latest,
				Last:  latest,
			}
		}
	}
	return nil
}

// cloneRegistry 深拷贝（只拷 map；记录是值类型，天然独立）。
//
// 为什么需要它：stamping 会**就地**改注册表（分配/收编/墓碑），而"预留态"与"提交态"
// 是两次写盘。没有副本的话，第二次写盘之前内存里只剩一个状态，两种写序就退化成一种。
func cloneRegistry(r *NIDRegistry) *NIDRegistry {
	out := NewNIDRegistry()
	if r == nil {
		return out
	}
	out.Schema = r.Schema
	if out.Schema == 0 {
		out.Schema = nidSchema
	}
	for k, v := range r.NIDs {
		out.NIDs[k] = v
	}
	return out
}
