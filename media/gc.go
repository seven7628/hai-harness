package media

// 媒体库的回收（mark-and-sweep）。与 OCI registry / Git / IPFS 同一套规矩 ——
// 这是别人已经解过一遍的问题，照抄比自己发明安全。
//
// ## 四条硬规矩
//
//  1. **roots 明确**（mark）。挑不出根就删，等于删库。
//  2. **证明不了是死的就不删**：解析不出的记录、异常文件名、读不了的分片目录，
//     一律跳过并计数，不进删除集合。
//  3. **stop-the-world**：Docker 的警告是「GC 期间若有 push，可能误删刚上传的 layer」。
//     所以本函数**只应在启动时、接受命令之前**跑一次；运行中不跑。
//  4. **dry-run 永远可用**，先看要删什么。
//
// ## roots 从哪来
//
//   - 所有会话的 History / State 里的 Ref.sha（含已压缩的历史行）；
//   - 所有 events/*.jsonl 里的 Ref.sha（事件里只有 ref，没有字节）；
//   - 用户点过「保存/导出」的 sha（exported.jsonl）。
//
// 由调用方（bridge）拼好后传进来 —— media 包不认识 session，也不认识事件日志。

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// 回收的默认参数。
const (
	// DefaultRetention 未被引用资产的保留期。绑事件日志的归档期（30 天）：
	// 删掉会话不会立刻删媒体，而是一个免费的撤销窗口。
	DefaultRetention = 30 * 24 * time.Hour
	// TmpRetention tmp-* 残留的保留期（崩溃留下的半截写）。
	TmpRetention = 7 * 24 * time.Hour
)

// SweepOptions 一次回收的参数。
type SweepOptions struct {
	// Roots 被引用的 sha 集合（**必须**由调用方算好，见文件头）。
	Roots map[string]struct{}
	// Now 当前时刻（注入以便测试）。
	Now time.Time
	// Retention 未引用资产的保留期（<=0 = DefaultRetention）。
	Retention time.Duration
	// DryRun 只统计不删。
	DryRun bool
}

// SweepResult 一次回收的结果（日志与面板都读它）。
type SweepResult struct {
	Scanned      int // 扫到的资产文件数
	Kept         int // 被 roots 保住
	TooYoung     int // 未引用但还在保留期内
	Deleted      int // 实际删除（DryRun 时 = 将要删除）
	DeletedBytes int64
	TmpRemoved   int
	Skipped      int      // 证明不了是死的（文件名异常 / 读不了）
	DeletedSHAs  []string // 有界（前 50 条）供日志排查
}

// Sweep 扫一遍并回收。**调用方负责 stop-the-world**（只在启动时调用）。
func Sweep(store *Store, opts SweepOptions) (SweepResult, error) {
	var res SweepResult
	if store == nil {
		return res, errors.New("media: nil store")
	}
	if opts.Now.IsZero() {
		opts.Now = time.Now()
	}
	if opts.Retention <= 0 {
		opts.Retention = DefaultRetention
	}
	cutoff := opts.Now.Add(-opts.Retention)

	// 索引里的 sha（用于识别「文件在、索引丢」的孤儿；孤儿一律按未引用处理）。
	known := map[string]struct{}{}
	if recs, err := store.Records(); err == nil {
		for _, r := range recs {
			known[r.SHA] = struct{}{}
		}
	}

	entries, err := os.ReadDir(store.root)
	if err != nil {
		return res, fmt.Errorf("media: read root: %w", err)
	}
	for _, ent := range entries {
		if !ent.IsDir() {
			continue
		}
		name := ent.Name()
		if name == TmpDirName {
			res.TmpRemoved += sweepTmp(filepath.Join(store.root, TmpDirName), opts)
			continue
		}
		if len(name) != 2 || !isHex(name) {
			res.Skipped++ // 不是我们的分片目录：不碰
			continue
		}
		dir := filepath.Join(store.root, name)
		files, err := os.ReadDir(dir)
		if err != nil {
			res.Skipped++ // 读不了：证明不了是死的
			continue
		}
		for _, f := range files {
			if f.IsDir() {
				continue
			}
			sha, ok := shaOfAssetName(f.Name())
			if !ok {
				res.Skipped++
				continue
			}
			res.Scanned++
			if _, referenced := opts.Roots[sha]; referenced {
				res.Kept++
				continue
			}
			// 索引里也没有 = 孤儿（崩溃残留）：同样按「未引用」处理，但仍受保留期保护。
			info, err := f.Info()
			if err != nil {
				res.Skipped++
				continue
			}
			if info.ModTime().After(cutoff) {
				res.TooYoung++
				continue
			}
			if opts.DryRun {
				res.Deleted++
				res.DeletedBytes += info.Size()
				res.record(sha)
				continue
			}
			if err := os.Remove(filepath.Join(dir, f.Name())); err != nil {
				res.Skipped++
				continue
			}
			// 索引与磁盘对齐：写一条 tombstone（索引只追加，永不就地重写）。
			if _, ok := known[sha]; ok {
				_ = store.Tombstone(sha)
			}
			res.Deleted++
			res.DeletedBytes += info.Size()
			res.record(sha)
		}
		// 分片目录空了就顺手删掉（不做也行，只是目录数会长）。
		if rest, err := os.ReadDir(dir); err == nil && len(rest) == 0 && !opts.DryRun {
			_ = os.Remove(dir)
		}
	}
	return res, nil
}

func (r *SweepResult) record(sha string) {
	if len(r.DeletedSHAs) < 50 {
		r.DeletedSHAs = append(r.DeletedSHAs, sha)
	}
}

// sweepTmp 清 tmp/ 里的崩溃残留（rename 之前的半截写）。
func sweepTmp(dir string, opts SweepOptions) int {
	files, err := os.ReadDir(dir)
	if err != nil {
		return 0
	}
	cutoff := opts.Now.Add(-TmpRetention)
	n := 0
	for _, f := range files {
		if f.IsDir() || !strings.HasPrefix(f.Name(), "tmp-") {
			continue
		}
		info, err := f.Info()
		if err != nil || info.ModTime().After(cutoff) {
			continue
		}
		if opts.DryRun {
			n++
			continue
		}
		if os.Remove(filepath.Join(dir, f.Name())) == nil {
			n++
		}
	}
	return n
}

// shaOfAssetName 从 "<sha>.<ext>" 里取出 sha（64 位十六进制）。
func shaOfAssetName(name string) (string, bool) {
	i := strings.LastIndexByte(name, '.')
	if i != 64 {
		return "", false
	}
	sha := strings.ToLower(name[:i])
	if !isHex(sha) {
		return "", false
	}
	return sha, true
}

func isHex(s string) bool {
	if s == "" {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		if (c < '0' || c > '9') && (c < 'a' || c > 'f') {
			return false
		}
	}
	return true
}
