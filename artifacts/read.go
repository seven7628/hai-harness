package artifacts

// read.go 版本的**读路径**（不含导出逻辑，导出见 export.go）。
//
// 为什么把 ReadVersionFile 单独放一个文件而不是塞进 store.go：
// 它是 store 唯一一个"按快照里的名字取字节"的公开入口，导出、预览宿主、CLI 都
// 走它；而 store.go 的纪律是"写序与索引"。两者混在一起时，读路径很容易顺手
// 用上写路径的缓存/锁语义（例如忘记校验 blob 哈希），这正是 §6.7 VERSION_CORRUPT
// 想拦住的静默损坏。
//
// 只读：不动索引、不动 journal、不刷新 L1。预览是最高频的读方，它不该有写副作用。

import (
	"errors"
	"fmt"
	"os"
)

// ErrFileNotFound 版本里没有这个文件（manifest 的 Files 里查不到该键）。
//
// 与 ErrVersionNotFound/ErrVersionCorrupt 分开：这三个在 HTTP 侧的含义不同
// （文件没了 → 404 该资源；版本没了 → 410 该版本已回收；版本坏了 → 500 告警）。
var ErrFileNotFound = errors.New("file not found in version")

// ReadVersionFile 读某个版本快照里的单个文件（§5.6「取某版本文件」）。
//
// 三条与磁盘相关的判断都必须做，而且顺序不能换：
//  1. 先确认 `rel` 在该版本 manifest 的 Files 里 —— 否则调用方拿到的就是"工作区里
//     现在这个路径的内容"，而导出/预览的契约是**只读版本快照**（§16.2 约束 1）；
//  2. 再按内容哈希读 blob，并复核哈希 —— blob 是我们自己的内容寻址存储，
//     名字就是内容摘要；读出来的字节对不上就是 VERSION_CORRUPT（重新发布即可修复），
//     不能把坏字节当正常文件交给浏览器/导出；
//  3. 读的是 manifest 而不是 ReadManifest：后者会 stat 该版本的**全部** blob
//     （打开产物时值得，逐文件读时不值得）。单文件读自己校验自己那一个 blob 即可。
//
// rel 必须是 **manifest 里的原样键**（工作区相对 posix 路径，例如
// `artifacts/landing/app.js`）：本函数不做"入口目录相对 → manifest 键"的换算，
// 那是预览宿主的路由职责（同一份 manifest 在不同页面里可能被不同的 base 引用）。
//
// 错误口径（§6.7）：
//   - 路径非法（绝对路径 / `..` 逃逸）→ ErrInvalidPath；
//   - 版本不在 → ErrVersionNotFound（VERSION_GONE）；
//   - 文件不在该版本里 → ErrFileNotFound；
//   - manifest 在但 blob 缺失/哈希不符 → ErrVersionCorrupt（VERSION_CORRUPT）。
func (s *Store) ReadVersionFile(id ArtifactID, version int, rel string) ([]byte, error) {
	if s == nil {
		return nil, ErrStoreClosed
	}
	if s.isClosed() {
		return nil, ErrStoreClosed
	}
	clean, err := NormalizeRel(rel)
	if err != nil {
		return nil, err
	}
	if version < 1 {
		return nil, fmt.Errorf("%w: %s v%d", ErrVersionNotFound, id, version)
	}
	v, err := s.readManifest(id, version)
	if err != nil {
		return nil, err
	}
	h, ok := v.Files[clean]
	if !ok || h == "" {
		return nil, fmt.Errorf("%w: %s is not in %s v%d", ErrFileNotFound, clean, id, version)
	}
	b, err := os.ReadFile(s.blobPath(h))
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			s.markCorrupt(id, version)
			return nil, fmt.Errorf("%w: blob %s of %s v%d is missing", ErrVersionCorrupt, h, id, version)
		}
		return nil, err
	}
	if got := hashBytes(b); got != h {
		s.markCorrupt(id, version)
		return nil, fmt.Errorf("%w: blob %s of %s v%d hashes to %s", ErrVersionCorrupt, h, id, version, got)
	}
	return b, nil
}
