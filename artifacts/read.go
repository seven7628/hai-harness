package artifacts

// read.go —— 版本库的**导出读路径**：按 (id, version, rel) 读文件字节。
//
// 为什么需要这个入口（而不是让宿主自己拼 manifest + blob 路径）：
//   - 版本库的磁盘布局（`<id>/v<N>/manifest.json`、`blobs/<hh>/<hash>`）是库的私事，
//     预览宿主照着拼一遍就等于把布局变成第二份契约，改布局会静默 404；
//   - "blob 缺失 = VERSION_CORRUPT 而不是 404" 的判定在 ReadManifest 里，宿主重复
//     实现一遍必然走样。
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
// （文件没了 → 404 该资源；版本没了 → 410 该版本已回收；版本坏了 → 500/409 告警）。
var ErrFileNotFound = errors.New("file not found in version")

// ReadVersionFile 读出版本内 `rel` 指向的文件字节。
//
// rel 必须是 **manifest 里的原样键**（工作区相对 posix 路径，例如
// `artifacts/landing/app.js`）：本函数不做"入口目录相对 → manifest 键"的换算，
// 那是预览宿主的路由职责（同一份 manifest 在不同页面里可能被不同的 base 引用）。
//
// 读之前会经 ReadManifest 校验一遍 blob 存在性 —— 与"打开产物"同一个入口，
// 于是损坏的版本在这里就变成 ErrVersionCorrupt，而不是把空字节发给浏览器。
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
	v, err := s.ReadManifest(id, version)
	if err != nil {
		return nil, err
	}
	hash, ok := v.Files[clean]
	if !ok || hash == "" {
		return nil, fmt.Errorf("%w: %s v%d has no %q", ErrFileNotFound, id, version, clean)
	}
	p := s.blobPath(hash)
	st, err := os.Stat(p)
	if err != nil || !st.Mode().IsRegular() {
		// ReadManifest 刚校验过存在性；能走到这里说明校验之后被删了（GC 竞态），
		// 同样按损坏处理，绝不返回半份数据。
		s.markCorrupt(id, version)
		return nil, fmt.Errorf("%w: blob %s of %s v%d vanished", ErrVersionCorrupt, hash, id, version)
	}
	return os.ReadFile(p)
}
