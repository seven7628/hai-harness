// Package conversion 收口「预览产物 → 内容寻址缓存」：缓存键、限额、回收。
//
// 历史：2026-09 这里曾是一个 HTML 转换服务（受管 Python + openpyxl/mammoth/
// python-pptx），给右栏的 iframe 预览供产物。2026-11 办公预览改为渲染进程内解析
// （docx-preview / pptxviewjs / SheetJS），那三条转换命令与转换器全部删除；
// 现在只剩 office kit（LibreOffice → PDF/PNG）与 PDF 抽取共用这套缓存。
//
// 与 tools/builtin 的分工：
//   - builtin：给定一份文件怎么产出 PDF/PNG（LibreOffice、PDFium）；
//   - conversion：产物放哪、缓存键怎么算、512 MiB / 24h 的回收。
//
// 输出位置（硬约束）：缓存目录在 appdata（~/.go-code/previews），**绝不在工作区**。
// 预览产物不是用户资产，不该出现在 git status / 文件树 / 产出卡片里。
package conversion

import (
	"path/filepath"
	"time"
)

const (
	// DefaultMaxCacheBytes 缓存总量上限（超出按 LRU 回收）。
	DefaultMaxCacheBytes = 512 << 20
	// DefaultMaxCacheAge 缓存条目过期时间（启动时清扫）。
	DefaultMaxCacheAge = 24 * time.Hour
)

// DefaultCacheDir 缓存的默认位置：appdata 下的 previews（不在工作区）。
func DefaultCacheDir(appData string) string { return filepath.Join(appData, "previews") }

// Store 预览产物的内容寻址缓存（一个进程一个）。
//
// 为什么必须是进程级单例：Cache.mu 是实例级锁，启动清扫与写入必须用**同一个**
// Cache 实例，否则「Sweep 与 Put 互斥」在生产里是空操作。见 Cache.mu 的注释。
type Store struct {
	cache *Cache
	memo  *keyMemo
}

// NewStore 构造缓存句柄（不建目录：首次写入时才建）。
func NewStore(cacheDir string) *Store {
	return &Store{
		cache: NewCache(cacheDir, DefaultMaxCacheBytes, DefaultMaxCacheAge),
		memo:  newKeyMemo(0),
	}
}

// Cache 缓存实例。
//
// 为什么把它暴露出来：PDF/PNG 产物也要落在同一套内容寻址目录里，共享 512 MiB
// 预算与 LRU。**必须用这一个实例**（不是 NewCache 照路径再建一份）。
func (s *Store) Cache() *Cache { return s.cache }

// ContentKey 返回源文件的内容键（命中进程内备忘时不读文件）。
func (s *Store) ContentKey(kind, name string, params map[string]string, src string) (string, error) {
	return s.memo.ContentKey(kind, name, params, src)
}

// Sweep 启动/周期清扫（过期 + LRU）。不存在缓存目录不算错误。
func (s *Store) Sweep() (Stats, error) {
	return s.cache.Sweep()
}
