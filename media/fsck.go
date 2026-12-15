package media

// 媒体库的完整性体检（`fsck`）。
//
// 媒体是**唯一一种「用户以为在、其实可能不在」的数据**：消息里只有 sha，
// 文件在磁盘上。换机器、部分备份、手滑 rm、索引写坏，都会让「引用还在、字节没了」。
// 所以要有一次显式体检，把五种不一致都**报出来**（不静默、不自动修）。
//
// 与 GC 的分工：GC 删「证明是死的」；fsck 只读、只报，删不删由人决定。
// 与 §5.9 的关系：体检发现「引用还在、文件没了」→ 那个块进入可修复失败态，
// 请求侧硬失败（media_missing），绝不自动降级成占位符。

import (
	"bufio"
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"github.com/seven7628/hai-harness/core"
)

// fsckReportCap 单类问题最多列多少条（防止一个坏盘刷出十万行日志）。
const fsckReportCap = 200

// FsckOptions 体检参数。
type FsckOptions struct {
	// Referenced 会话 / 事件日志里引用的 sha 集合（调用方拼好）。
	Referenced map[string]struct{}
	// Deep 逐文件重算 sha256（慢：一个 32MB 的库要读满盘）。默认 false = 只查存在性与大小。
	Deep bool
	// Now 注入时钟（测试用）。
	Now time.Time
}

// FsckReport 体检结果。任何一类非空都意味着「需要人看一眼」。
type FsckReport struct {
	// IndexWithoutFile 索引说有、磁盘上没有 —— 用户会看到「图没了」的那种。
	IndexWithoutFile []string
	// FileWithoutIndex 磁盘上有、索引没有 —— 崩溃残留（GC 会清，但先报数）。
	FileWithoutIndex []string
	// SHAMismatch 文件内容与文件名不符（Deep 模式才查）。
	SHAMismatch []string
	// ReferencedMissing 会话引用了、但索引里根本没有（索引丢过 / 从别的机器同步过来）。
	ReferencedMissing []string
	// BadIndexLines 索引里的坏行数（半截 JSON / 缺 sha）。
	BadIndexLines int
	// TmpLeftovers tmp/ 下超过 7 天的残留数。
	TmpLeftovers int
	// Truncated 某一类超过 fsckReportCap，只列了前 N 条。
	Truncated bool
}

// OK 全部干净。
func (r FsckReport) OK() bool {
	return len(r.IndexWithoutFile) == 0 && len(r.FileWithoutIndex) == 0 &&
		len(r.SHAMismatch) == 0 && len(r.ReferencedMissing) == 0 &&
		r.BadIndexLines == 0 && r.TmpLeftovers == 0
}

// Fsck 只读体检。**不修改任何文件。**
func Fsck(store *Store, opts FsckOptions) (FsckReport, error) {
	var rep FsckReport
	if store == nil {
		return rep, fmt.Errorf("media: nil store")
	}
	if opts.Now.IsZero() {
		opts.Now = time.Now()
	}
	recs, err := store.Records()
	if err != nil {
		return rep, err
	}
	inIndex := make(map[string]struct{}, len(recs))
	for _, rec := range recs {
		inIndex[rec.SHA] = struct{}{}
		ext := core.MediaExt(rec.Mime)
		if ext == "" {
			rep.IndexWithoutFile = appendCapped(rep.IndexWithoutFile, rec.SHA, &rep)
			continue
		}
		p := store.shardPath(rec.SHA, ext)
		st, err := os.Stat(p)
		if err != nil || st.IsDir() {
			rep.IndexWithoutFile = appendCapped(rep.IndexWithoutFile, rec.SHA, &rep)
			continue
		}
		if opts.Deep {
			if sum, err := hashFile(p); err == nil && sum != rec.SHA {
				rep.SHAMismatch = appendCapped(rep.SHAMismatch, rec.SHA, &rep)
			}
		}
	}

	entries, err := os.ReadDir(store.root)
	if err != nil {
		return rep, fmt.Errorf("media: read root: %w", err)
	}
	for _, ent := range entries {
		if !ent.IsDir() {
			continue
		}
		name := ent.Name()
		dir := filepath.Join(store.root, name)
		if name == TmpDirName {
			rep.TmpLeftovers = countTmpLeftovers(dir, opts.Now)
			continue
		}
		if len(name) != 2 || !isHex(name) {
			continue
		}
		files, err := os.ReadDir(dir)
		if err != nil {
			continue
		}
		for _, f := range files {
			if f.IsDir() {
				continue
			}
			sha, ok := shaOfAssetName(f.Name())
			if !ok {
				continue
			}
			if _, known := inIndex[sha]; !known {
				rep.FileWithoutIndex = appendCapped(rep.FileWithoutIndex, sha, &rep)
			}
		}
	}

	for sha := range opts.Referenced {
		if _, ok := inIndex[sha]; !ok {
			rep.ReferencedMissing = appendCapped(rep.ReferencedMissing, sha, &rep)
		}
	}
	rep.BadIndexLines = countBadIndexLines(store.root)
	return rep, nil
}

func appendCapped(dst []string, sha string, rep *FsckReport) []string {
	if len(dst) >= fsckReportCap {
		rep.Truncated = true
		return dst
	}
	return append(dst, sha)
}

func hashFile(p string) (string, error) {
	data, err := os.ReadFile(p)
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:]), nil
}

// countBadIndexLines 数索引里的坏行（loadIndex 会跳过它们，这里只报数）。
// 口径与 loadIndex 一致：能解析且 sha 非空才算好行。
func countBadIndexLines(root string) int {
	f, err := os.Open(filepath.Join(root, IndexFile))
	if err != nil {
		return 0
	}
	defer func() { _ = f.Close() }()
	bad := 0
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 0, 64<<10), 4<<20)
	for sc.Scan() {
		line := bytes.TrimSpace(sc.Bytes())
		if len(line) == 0 {
			continue
		}
		var rec Record
		if err := json.Unmarshal(line, &rec); err != nil || rec.SHA == "" {
			bad++
		}
	}
	return bad
}

func countTmpLeftovers(dir string, now time.Time) int {
	files, err := os.ReadDir(dir)
	if err != nil {
		return 0
	}
	cutoff := now.Add(-TmpRetention)
	n := 0
	for _, f := range files {
		if f.IsDir() {
			continue
		}
		if info, err := f.Info(); err == nil && info.ModTime().Before(cutoff) {
			n++
		}
	}
	return n
}
