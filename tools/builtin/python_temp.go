package builtin

// 固定脚本执行（宿主侧 PDF 抽取/渲染）与 bash 共用同一套临时文件选址与 shell 转义。
// 这些 helper 原先服务于已退役的脚本执行工具，现保留给
// builtin.WriteTempFile / builtin.ShQuote 的真实消费者（desktop/bridge/refextract.go）。

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/seven7628/hai-harness/runtime"
)

// tempDirBases 临时目录基址清单（按沙箱可读性排序）：
//  1. <运行时根>/tmp —— 运行时目录是沙箱 defaultOpenSubpaths 的 carve-out（读写两开），
//     只要 venv python 能跑，这个目录就一定可读；不污染用户工作区（git status / 文件监视器）。
//  2. 系统 tmp —— 兜底（运行时目录不可写时）。macOS 实测 /tmp、/private/tmp、/private/var
//     均在沙箱读放行内（systemReadPaths），故 TMPDIR 指向这两处都能被沙箱内解释器读到。
func tempDirBases(py runtime.Python) []string {
	var bases []string
	if py.Root != "" {
		bases = append(bases, filepath.Join(py.Root, "tmp"))
	}
	return append(bases, os.TempDir())
}

// writeTempFile 在临时目录里落一个文件，返回（文件路径, 清理函数, error）。
// 目录 0700 + 文件 0600：内容可能含用户数据，不与同机其他用户共享。
//
// 导出为 WriteTempFile：宿主层的同类固定脚本执行（bridge 的 PDF 抽取器）复用同一份
// 选址与权限策略 —— 临时目录选择理由见 tempDirBases，重写一份必然漂移。
func WriteTempFile(py runtime.Python, prefix, name string, data []byte) (string, func(), error) {
	return writeTempFile(py, prefix, name, data)
}

func writeTempFile(py runtime.Python, prefix, name string, data []byte) (string, func(), error) {
	dir, cleanup, err := makeTempDir(py, prefix)
	if err != nil {
		return "", nil, err
	}
	p := filepath.Join(dir, name)
	if err := os.WriteFile(p, data, 0o600); err != nil {
		cleanup()
		return "", nil, fmt.Errorf("创建临时文件失败: %w", err)
	}
	return p, cleanup, nil
}

// makeTempDir 在受管临时目录下建一个目录（产物放里面；脚本另写）。
func makeTempDir(py runtime.Python, prefix string) (string, func(), error) {
	var lastErr error
	for _, base := range tempDirBases(py) {
		if base == "" {
			continue
		}
		// 基目录必须存在（MkdirTemp 不建父目录）：<运行时根>/tmp 首次调用时通常还没有。
		if err := os.MkdirAll(base, 0o700); err != nil {
			lastErr = err
			continue
		}
		dir, err := os.MkdirTemp(base, prefix)
		if err != nil {
			lastErr = err
			continue
		}
		return dir, func() { _ = os.RemoveAll(dir) }, nil
	}
	return "", nil, fmt.Errorf("创建临时目录失败: %w", lastErr)
}

// ShQuote 单引号 shell 转义（命令经 sh -c 执行；引号内除单引号外无特殊字符）。
// 这层语义必须只有一份实现：宿主层固定脚本执行拼命令行时复用它。
func ShQuote(s string) string { return shQuote(s) }

func shQuote(s string) string { return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'" }
