package codemode

// sensitive.go：宿主侧读盘的路径策略 —— image() 是全仓唯一「由宿主进程读脚本指定路径」
// 的地方（对抗复核 F1/R2）。
//
// 为什么必须有：image() 走的是**宿主**的 os.ReadFile —— 不在这里判，脚本就能让宿主把
// 受保护文件里的图片直接送进模型上下文（实测可读，且错误文案还泄漏文件是否存在与多大）。
//
// 判据已经收敛到 `harnesscfg` 一处（2026-12 用户决策：~/.go-code 整体开放，只 deny
// settings.json* / keys.json*）。此前策略在 5 个地方各写一份（tools/builtin、
// desktop/bridge、runtime、agents、sandbox），改一次要同步五次、而且已经漂移过一次。

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/seven7628/hai-harness/harnesscfg"
)

// denyHostRead 判断宿主侧读该路径是否被策略拒绝；"" = 放行，否则返回可直接给模型看的
// 拒绝原因（调用方补 "codemode image: " 前缀）。
//
// 判据只在 harnesscfg 一处（与沙箱、文件工具、@引用同源）：2026-12 用户决策 ——
// ~/.go-code 整体开放，只 deny 密钥文件（settings.json* / keys.json*）。image() 走的是
// **宿主**的 os.ReadFile，must 单独判一次：脚本能读到的路径本来就受沙箱限制，这里防的是
// 「宿主替脚本读」。
//
// 只做**字符串层面**的判断（Clean + Base），不碰文件系统：符号链接在这里看不出来 ——
// 攻击面不在脚本侧，故不做 EvalSymlinks（会引入 TOCTOU 与不存在路径的额外分支）；
// 反过来，读到的图片内容也不会回到"可以再读一次"的路径上。
func denyHostRead(abs string) string {
	if abs == "" {
		return ""
	}
	home, err := os.UserHomeDir()
	if err != nil || home == "" {
		return ""
	}
	cfgDir := harnesscfg.Dir(home)
	rel, err := filepath.Rel(cfgDir, filepath.Clean(abs))
	if err != nil {
		return ""
	}
	// Rel 避免前缀陷阱：~/.go-codeevil/x 的 rel 是 ../.go-codeevil/x ⇒ 不在保护范围内。
	if rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return ""
	}
	if harnesscfg.IsSecretPath(cfgDir, abs) {
		return fmt.Sprintf("%q is one of the harness's secret files (%s), which tools never read "+
			"(it holds API keys) - copy the image somewhere else first", filepath.Clean(abs), cfgDir)
	}
	return ""
}
