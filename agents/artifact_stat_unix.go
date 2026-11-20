//go:build unix

package agents

import (
	"io/fs"
	"syscall"
)

// statIdentity 取出 (dev, inode)，供改名判定（§8.3.2：`mv a b` 与「删 a 写 b」在
// mtime/size 层面完全一样，只有 inode 不变才能认定是同一次改名）。
// 拿不到（非常规文件、或 Sys() 类型不符）→ ok=false，调用方置 HasIno=false。
func statIdentity(fi fs.FileInfo) (dev, ino uint64, ok bool) {
	st, isStat := fi.Sys().(*syscall.Stat_t)
	if !isStat || st == nil {
		return 0, 0, false
	}
	// 各 unix 的 Dev 宽度不同（darwin int32 / linux uint64），统一 uint64：
	// inode 只在同一设备内可比较，宽度截断不影响「同一次改名」的判定。
	return uint64(st.Dev), uint64(st.Ino), true
}
