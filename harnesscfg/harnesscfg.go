// Package harnesscfg 是「harness 自身配置目录（~/.go-code）里哪些东西仍然受保护」的
// **唯一实现**。
//
// # 为什么单独成一个包
//
// 这条策略原本有 5 份拷贝（sandbox 的 SBPL/bwrap 策略、tools/builtin 的路径守卫、
// codemode 的宿主读盘守卫、agents 的 @引用过滤、bridge 的预览通路），代码注释里
// 一直写着"两处必须同步，否则沙箱能跑而文件工具读写不了"。2026-12 用户决策把
// 判据从「整棵目录 deny + 放行几个子树」改成「整棵目录开放，只 deny 两个文件」，
// 拷贝法在这种改动上必然漂移 —— 所以判据只写这一份，各后端只负责翻译。
//
// # 用户决策（2026-12）
//
// ~/.go-code **整体开放**：会话历史（sessions/events）、指标（metrics.jsonl）、
// 记忆（memory）、插件与运行时（plugins/runtime）、预览缓存（previews）…… 模型和
// shell 都能读能写 —— 这些是调试与自查真正需要的东西，之前把整棵目录挡在沙箱外，
// 直接后果是"一条 ls 撞上拦截，然后卡在放行审批上"。
//
// 只有两个文件仍然 deny，理由都是密钥：
//
//	settings.json  provider 配置，含明文 api_key
//	keys.json      provider 密钥（Electron 侧保管）
//
// 备份（settings.json.bak*）是密钥副本，按**前缀**一并 deny —— 只列文件名会漏掉
// "用户改过一次设置"这种最常见的情形。
package harnesscfg

import (
	"path/filepath"
	"regexp"
	"strings"
)

// DirName 配置目录名（home 下）。
const DirName = ".go-code"

// SecretFiles 仍然 deny 读写的文件名（相对配置目录）。备份按 "<name>." 前缀覆盖。
var SecretFiles = []string{"settings.json", "keys.json"}

// Dir 返回 home 下的配置目录绝对路径（未做软链接解析：调用方按自己的基准处理）。
func Dir(home string) string {
	if home == "" {
		return ""
	}
	return filepath.Clean(filepath.Join(home, DirName))
}

// IsSecretPath 判定 cfgDir **直属**的某个绝对路径是否为受保护的密钥文件。
//
// "直属"是判据的一部分：`~/.go-code/sessions/<sid>/settings.json` 是用户数据（比如某次
// 会话里存的配置快照），不是密钥 —— 按文件名判会把整棵开放目录里的同名文件一起误杀。
//
// 调用方必须传**真实目标路径**（解析软链接之后）：词法判定会让 `ln -s settings.json
// sessions/x.md` 一类的桥穿过守卫 —— 这条教训在 tools/builtin 的注释里有完整记录。
func IsSecretPath(cfgDir, abs string) bool {
	if cfgDir == "" || abs == "" {
		return false
	}
	clean := filepath.Clean(abs)
	dir := filepath.Clean(cfgDir)
	if filepath.Dir(clean) != dir {
		return false
	}
	return IsSecretName(filepath.Base(clean))
}

// IsSecretName 判定文件**名**是否是密钥载体（含备份：按 "<name>." 前缀）。
//
// 只按名字判时不要用它做最终裁决（见 IsSecretPath 的"直属"约束）；它存在是为了
// 给"已经确认过所在目录"的调用方（以及按名字扫描目录的场景）一个不重复实现的入口。
func IsSecretName(name string) bool {
	for _, secret := range SecretFiles {
		if name == secret || strings.HasPrefix(name, secret+".") {
			return true
		}
	}
	return false
}

// SecretPathRegex 返回匹配受保护密钥文件的 POSIX 正则（供 SBPL / 其它按正则判定的
// 后端使用）。整串锚定：只匹配配置目录**直属**的密钥文件与其备份，命中子目录里的
// 同名文件不算（那些是用户数据，比如某个会话里的 settings.json 快照）。
func SecretPathRegex(home string) string {
	dir := regexp.QuoteMeta(Dir(home))
	names := make([]string, 0, len(SecretFiles))
	for _, n := range SecretFiles {
		names = append(names, regexp.QuoteMeta(n))
	}
	return "^" + dir + "/(" + strings.Join(names, "|") + ")(\\..*)?$"
}

// SecretPaths 返回当前**存在**的密钥文件绝对路径（含备份），供按挂载掩蔽的后端
// （bubblewrap 的 `/dev/null` 绑定）使用。不存在的路径直接略过 —— 掩蔽点必须存在，
// 否则 bwrap 会报错。
func SecretPaths(home string, exists func(string) bool) []string {
	dir := Dir(home)
	if dir == "" {
		return nil
	}
	var out []string
	for _, name := range SecretFiles {
		for _, p := range []string{filepath.Join(dir, name), filepath.Join(dir, name+".bak")} {
			if exists == nil || exists(p) {
				out = append(out, p)
			}
		}
	}
	// 备份可能不止一个（.bak / .bak-pre-xxx）：扫描配置目录一次，按 IsSecretPath 收。
	matches, _ := filepath.Glob(filepath.Join(dir, "*.json*"))
	for _, m := range matches {
		if !IsSecretPath(dir, m) {
			continue
		}
		dup := false
		for _, p := range out {
			if p == m {
				dup = true
				break
			}
		}
		if !dup && (exists == nil || exists(m)) {
			out = append(out, m)
		}
	}
	return out
}
