//go:build !unix

package agents

import "io/fs"

// statIdentity 非 unix 平台（Windows 等）没有可移植的 (dev, inode)：
// 返回 ok=false ⇒ SnapEntry.HasIno=false ⇒ 不改名折叠，改名为「删一条 + 增一条」。
// 这是**有意的降级**：用文件 ID（FILE_ID_INFO）要额外的 syscall 与 Windows 版本门槛，
// 而清单里多出一条远比让检测在某个平台上整体报错便宜。
func statIdentity(fi fs.FileInfo) (dev, ino uint64, ok bool) {
	return 0, 0, false
}
