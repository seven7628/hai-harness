package media

// 内容寻址的媒体库（2026-12-10）。本阶段只有图像。
//
// ## 为什么是「按 sha 寻址」而不是「按会话目录」
//
// 同一个字节可能被三处引用：模型生成的图、用户拿它继续改（图生图）、导出。
// 按会话分目录会出现同一张图存 N 份、以及「会话删了图也没了」。
// 按内容寻址后：去重天然成立、GC 只需一个 mark 集合、跨会话共享不用拷贝。
//
// ## 目录
//
//	<root>/index.jsonl          追加式账本，一行一个记录（last-wins）
//	<root>/index.lock           跨进程 flock（与 session/store_file.go 同款纪律）
//	<root>/tmp/                 原子写的临时区（7 天后由 GC 清）
//	<root>/ab/abcdef…png        两级分片（sha 前 2 位），避免单目录十万文件
//
// ## 三条硬规矩
//
//  1. **原子写**：tmp → fsync → rename。半截文件永远是 tmp-*，永远不会被当成资产。
//  2. **索引即真相**：磁盘上有、索引里没有 = 崩溃残留（GC 会清，fsck 会报）。
//  3. **索引只追加**：删除写一条 tombstone，永不就地重写（与 session/history_log 同源）。
//     就地重写会在崩溃时留下半截 JSON，而这是「用户以为图在」的唯一凭据。

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"image"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/seven7628/hai-harness/core"

	// 图片头解码（DecodeConfig 只读头部）：尺寸在 PNG 的 IHDR / JPEG 的 SOF 里，
	// 不需要把整张图读进内存。
	_ "image/gif"
	_ "image/jpeg"
	_ "image/png"
)

// MaxAssetBytes 单个资产的落盘上限。4K PNG 约 10-20MB，32MB 留足余量；
// 超限**不落盘**（不留半截），由调用方报 media_too_large。
const MaxAssetBytes = 32 << 20

// IndexFile / IndexLockFile / TmpDirName 都是相对 root 的固定名字。
const (
	IndexFile     = "index.jsonl"
	IndexLockFile = "index.lock"
	TmpDirName    = "tmp"
)

// Record 索引里的一行。append-only + last-wins：同 sha 的后一行覆盖前一行。
type Record struct {
	SHA    string `json:"sha"`
	Mime   string `json:"mime"`
	Bytes  int64  `json:"bytes"`
	Width  int    `json:"w,omitempty"`
	Height int    `json:"h,omitempty"`
	Alt    string `json:"alt,omitempty"`
	// Origin 产出溯源（重新生成要用它）。可能为 nil（用户上传）。
	Origin *core.MediaOrigin `json:"origin,omitempty"`
	At     int64             `json:"at"` // unix ms
	// Del tombstone：逻辑删除。GC 据此认为「这条不再被引用」。
	Del bool `json:"del,omitempty"`
}

// Store 媒体库句柄。零值不可用；用 Open。
type Store struct {
	root string
	mu   sync.Mutex // 进程内串行化索引写（跨进程另由 index.lock 保证）
}

// Open 打开（必要时创建）媒体库。
func Open(root string) (*Store, error) {
	if strings.TrimSpace(root) == "" {
		return nil, errors.New("media: empty root")
	}
	for _, dir := range []string{root, filepath.Join(root, TmpDirName)} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			return nil, fmt.Errorf("media: mkdir %s: %w", dir, err)
		}
	}
	return &Store{root: root}, nil
}

// Root 库根目录。
func (s *Store) Root() string { return s.root }

// Put 把一段字节落库并返回引用。
//
// 幂等：同内容重复 Put 不会重复写文件（sha 命中即复用），但会补一条索引记录
// （用于「文件在、索引丢」的自愈）。
func (s *Store) Put(ctx context.Context, data []byte, mime, alt string, origin *core.MediaOrigin) (core.MediaRef, error) {
	if err := ctx.Err(); err != nil {
		return core.MediaRef{}, err
	}
	if int64(len(data)) > MaxAssetBytes {
		return core.MediaRef{}, fmt.Errorf("%w: %d > %d bytes", core.ErrMediaTooLarge, len(data), MaxAssetBytes)
	}
	ext := core.MediaExt(mime)
	if ext == "" {
		return core.MediaRef{}, fmt.Errorf("%w: %q", core.ErrUnsupportedMime, mime)
	}
	sum := sha256.Sum256(data)
	sha := hex.EncodeToString(sum[:])

	// 先构造引用：Alt 缺失/摘要非法在**写盘之前**就失败，不留孤儿文件。
	ref, err := core.NewMediaRef(sha, mime, int64(len(data)), alt)
	if err != nil {
		return core.MediaRef{}, err
	}
	// Origin 随引用一起回传：调用方拿它做占位符（prompt/来源标签）与 UI 卡片元信息
	// （模型/尺寸/prompt）。只写进索引不写进 ref 会让事件里的 MediaRef 丢来源。
	ref.Origin = origin

	dst := s.shardPath(sha, ext)
	if st, statErr := os.Stat(dst); statErr == nil && st.Size() == int64(len(data)) {
		// 已存在且大小一致：跳过写盘（内容寻址，同 sha 即同内容），只补索引。
		ref.Width, ref.Height = decodeSize(data)
		if err := s.appendRecord(Record{
			SHA: sha, Mime: mime, Bytes: int64(len(data)),
			Width: ref.Width, Height: ref.Height, Alt: ref.Alt,
			Origin: origin, At: time.Now().UnixMilli(),
		}); err != nil {
			return core.MediaRef{}, err
		}
		return ref, nil
	}

	if err := s.writeAtomic(dst, data); err != nil {
		return core.MediaRef{}, err
	}
	ref.Width, ref.Height = decodeSize(data)
	if err := s.appendRecord(Record{
		SHA: sha, Mime: mime, Bytes: int64(len(data)),
		Width: ref.Width, Height: ref.Height, Alt: ref.Alt,
		Origin: origin, At: time.Now().UnixMilli(),
	}); err != nil {
		return core.MediaRef{}, err
	}
	return ref, nil
}

// writeAtomic tmp → fsync → rename。中途失败只会留下 tmp-*，不会被当成资产。
func (s *Store) writeAtomic(dst string, data []byte) error {
	if err := os.MkdirAll(filepath.Dir(dst), 0o700); err != nil {
		return fmt.Errorf("media: mkdir shard: %w", err)
	}
	f, err := os.CreateTemp(filepath.Join(s.root, TmpDirName), "tmp-*")
	if err != nil {
		return fmt.Errorf("media: create temp: %w", err)
	}
	tmp := f.Name()
	defer func() { _ = os.Remove(tmp) }() // rename 成功后 Remove 是 no-op
	if _, err := f.Write(data); err != nil {
		_ = f.Close()
		return fmt.Errorf("media: write temp: %w", err)
	}
	if err := f.Sync(); err != nil {
		_ = f.Close()
		return fmt.Errorf("media: fsync temp: %w", err)
	}
	if err := f.Close(); err != nil {
		return fmt.Errorf("media: close temp: %w", err)
	}
	if err := os.Rename(tmp, dst); err != nil {
		return fmt.Errorf("media: rename: %w", err)
	}
	return nil
}

// shardPath <root>/ab/<sha>.<ext>。
func (s *Store) shardPath(sha, ext string) string {
	return filepath.Join(s.root, sha[:2], sha+"."+ext)
}

// decodeSize 只读头部拿尺寸；读不出来（损坏/不支持）就返回 0,0 —— 不阻止落盘。
func decodeSize(data []byte) (int, int) {
	cfg, _, err := image.DecodeConfig(bytes.NewReader(data))
	if err != nil {
		return 0, 0
	}
	return cfg.Width, cfg.Height
}

// Path 按 sha 找磁盘路径（索引优先，索引缺失时退化为目录扫描）。
func (s *Store) Path(sha string) (string, error) {
	sha = strings.ToLower(strings.TrimSpace(sha))
	if rec, ok := s.lookup(sha); ok && !rec.Del {
		if ext := core.MediaExt(rec.Mime); ext != "" {
			p := s.shardPath(sha, ext)
			if st, err := os.Stat(p); err == nil && !st.IsDir() {
				return p, nil
			}
		}
	}
	// 索引缺失/不一致：扫分片目录找 <sha>.*（fsck 会报这条不一致）。
	if len(sha) >= 2 {
		matches, _ := filepath.Glob(filepath.Join(s.root, sha[:2], sha+".*"))
		for _, m := range matches {
			if st, err := os.Stat(m); err == nil && !st.IsDir() {
				return m, nil
			}
		}
	}
	return "", fmt.Errorf("%w: %s", core.ErrMediaMissing, sha)
}

// Read 读回字节（请求组装时用：Wire=inline 的块要把字节发出去）。
func (s *Store) Read(sha string) ([]byte, error) {
	p, err := s.Path(sha)
	if err != nil {
		return nil, err
	}
	return os.ReadFile(p)
}

// Exists 资产是否在磁盘上。
func (s *Store) Exists(sha string) bool {
	_, err := s.Path(sha)
	return err == nil
}

// LookupID 按对外 id（`med_<sha16>`）找记录（图生图/编辑的 reference 解析入口）。
//
// 为什么不用映射表：id 就是摘要前缀（core.MediaIDOf），离线可校验，不需要额外状态。
// 索引优先；索引缺失（崩溃后自愈前）按分片目录前缀兜底 —— 与 Path 同一条纪律。
// id 形态不合法 / 找不到 → false（调用方报 invalid_arguments，不猜）。
func (s *Store) LookupID(id string) (Record, bool) {
	id = strings.ToLower(strings.TrimSpace(id))
	if !strings.HasPrefix(id, "med_") {
		return Record{}, false
	}
	prefix := strings.TrimPrefix(id, "med_")
	if len(prefix) != 16 || !isLowerHex(prefix) {
		return Record{}, false
	}
	if recs, err := s.loadIndex(); err == nil {
		for _, r := range recs {
			if strings.HasPrefix(r.SHA, prefix) {
				return r, true
			}
		}
	}
	// 索引没有（或坏了）：分片目录按前缀扫。
	matches, _ := filepath.Glob(filepath.Join(s.root, prefix[:2], prefix+"*"))
	for _, m := range matches {
		base := filepath.Base(m)
		ext := filepath.Ext(base)
		sha := strings.TrimSuffix(base, ext)
		if len(sha) != 64 || !strings.HasPrefix(sha, prefix) || !isLowerHex(sha) {
			continue
		}
		st, err := os.Stat(m)
		if err != nil || st.IsDir() {
			continue
		}
		return Record{SHA: sha, Mime: MimeOfExt(ext), Bytes: st.Size()}, true
	}
	return Record{}, false
}

func isLowerHex(s string) bool {
	for i := 0; i < len(s); i++ {
		c := s[i]
		if (c < '0' || c > '9') && (c < 'a' || c > 'f') {
			return false
		}
	}
	return len(s) > 0
}

// MimeOfExt 扩展名 → mime（与 core.MediaExt 同源白名单）。不认识返回 ""。
func MimeOfExt(ext string) string {
	switch strings.ToLower(strings.TrimPrefix(strings.TrimSpace(ext), ".")) {
	case "png":
		return "image/png"
	case "jpg", "jpeg":
		return "image/jpeg"
	case "webp":
		return "image/webp"
	case "gif":
		return "image/gif"
	}
	return ""
}

// Records 读全量索引（last-wins，tombstone 过滤掉）。
func (s *Store) Records() ([]Record, error) { return s.loadIndex() }

// lookup 单条（内部用）。
func (s *Store) lookup(sha string) (Record, bool) {
	recs, err := s.loadIndex()
	if err != nil {
		return Record{}, false
	}
	for _, r := range recs {
		if r.SHA == sha {
			return r, true
		}
	}
	return Record{}, false
}

// appendRecord 追加一行（进程内 mutex + 跨进程 flock）。
func (s *Store) appendRecord(rec Record) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	unlock, err := lockFile(filepath.Join(s.root, IndexLockFile))
	if err != nil {
		return err
	}
	defer unlock()

	line, err := json.Marshal(rec)
	if err != nil {
		return fmt.Errorf("media: marshal index record: %w", err)
	}
	f, err := os.OpenFile(filepath.Join(s.root, IndexFile), os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		return fmt.Errorf("media: open index: %w", err)
	}
	defer func() { _ = f.Close() }()
	if _, err := f.Write(append(line, '\n')); err != nil {
		return fmt.Errorf("media: append index: %w", err)
	}
	// 索引是「图在不在」的唯一凭据：宁可慢，也要 fsync。
	return f.Sync()
}

// Tombstone 逻辑删除（GC 据此认为不再被引用）。索引仍然只追加。
func (s *Store) Tombstone(sha string) error {
	return s.appendRecord(Record{SHA: sha, Del: true, At: time.Now().UnixMilli()})
}

// loadIndex 读全量索引。坏行**跳过并计数**（由 fsck 报），不阻断整体加载。
func (s *Store) loadIndex() ([]Record, error) {
	f, err := os.Open(filepath.Join(s.root, IndexFile))
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("media: open index: %w", err)
	}
	defer func() { _ = f.Close() }()

	bySHA := map[string]Record{}
	order := make([]string, 0, 64)
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 0, 64<<10), 4<<20) // 单行可能带 origin/params
	for sc.Scan() {
		line := bytes.TrimSpace(sc.Bytes())
		if len(line) == 0 {
			continue
		}
		var rec Record
		if err := json.Unmarshal(line, &rec); err != nil || rec.SHA == "" {
			continue // 坏行：跳过（fsck 会数出来）
		}
		if _, seen := bySHA[rec.SHA]; !seen {
			order = append(order, rec.SHA)
		}
		bySHA[rec.SHA] = rec
	}
	if err := sc.Err(); err != nil {
		return nil, fmt.Errorf("media: scan index: %w", err)
	}
	out := make([]Record, 0, len(order))
	for _, sha := range order {
		rec := bySHA[sha]
		if rec.Del {
			continue
		}
		out = append(out, rec)
	}
	return out, nil
}

// lockFile 非阻塞排他 flock。失败 = 另一进程持有（重试由调用方决定）。
func lockFile(path string) (func(), error) {
	f, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, fmt.Errorf("media: open lock: %w", err)
	}
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX); err != nil {
		_ = f.Close()
		return nil, fmt.Errorf("media: flock %s: %w", path, err)
	}
	return func() {
		_ = syscall.Flock(int(f.Fd()), syscall.LOCK_UN)
		_ = f.Close()
	}, nil
}

// CopyTo 把资产复制到目标路径（「保存到工作区」用）。目标已存在则加 -1/-2 后缀。
// 返回实际写入的路径。
func (s *Store) CopyTo(sha, dstDir, baseName string) (string, error) {
	p, err := s.Path(sha)
	if err != nil {
		return "", err
	}
	if err := os.MkdirAll(dstDir, 0o755); err != nil {
		return "", err
	}
	ext := filepath.Ext(p)
	name := strings.TrimSpace(baseName)
	if name == "" {
		name = strings.TrimSuffix(filepath.Base(p), ext)
	}
	for i := 0; i < 1000; i++ {
		candidate := filepath.Join(dstDir, name+ext)
		if i > 0 {
			candidate = filepath.Join(dstDir, fmt.Sprintf("%s-%d%s", name, i, ext))
		}
		if _, err := os.Stat(candidate); errors.Is(err, os.ErrNotExist) {
			if err := copyFile(p, candidate); err != nil {
				return "", err
			}
			return candidate, nil
		}
	}
	return "", fmt.Errorf("media: too many name collisions under %s", dstDir)
}

func copyFile(src, dst string) error {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer func() { _ = in.Close() }()
	out, err := os.OpenFile(dst, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o644)
	if err != nil {
		return err
	}
	if _, err := io.Copy(out, in); err != nil {
		_ = out.Close()
		_ = os.Remove(dst) // 半截副本不能留在用户工作区（看起来像成功保存的文件）
		return err
	}
	if err := out.Close(); err != nil {
		_ = os.Remove(dst)
		return err
	}
	return nil
}
