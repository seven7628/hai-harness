package builtin

// platform.go：内置工具的**平台相关文案**（macOS BSD userland / Linux GNU userland）。
//
// 为什么单独收一处：工具的 schema 是模型每轮都看的「环境说明书」。在 Linux 上
// 说「外部 timeout 命令可能不存在」「用 sips 缩图」，模型会照做并拿到
// command not found —— 这不是无害的措辞问题，而是一条错误的行动建议。
// 同理，macOS 上不能建议 `magick`（默认没装）。

import "runtime"

// isDarwin 是否 macOS（桌面端另一条受支持的用户态）。
func isDarwin() bool { return runtime.GOOS == "darwin" }

// userlandNote bash 工具描述里的用户态工具链说明。
func userlandNote() string {
	if isDarwin() {
		return "The desktop host may use BSD/macOS userland: GNU-only commands/flags such as the external `timeout` command, `grep -P`, and `cat -A` may be unavailable; use the `timeout` parameter instead of the `timeout` command, and prefer the dedicated grep/read tools."
	}
	return "The desktop host runs GNU/Linux userland: `timeout`, `grep -P`, `sed -i` (no suffix) and coreutils are normally available; still prefer the `timeout` parameter for command deadlines and the dedicated grep/read tools for file search."
}

// timeoutParamNote bash 工具 timeout 参数说明的尾句。
func timeoutParamNote() string {
	if isDarwin() {
		return "Use this instead of the external `timeout` command, which may not exist on macOS."
	}
	return "Prefer this over the external `timeout` command so the harness also reports the timeout and kills the whole process group."
}

// shrinkImageExample 把「图太大，先缩」写成该平台真能跑的命令示例（path 为原文件）。
func shrinkImageExample(path string) string {
	if isDarwin() {
		return "sips -Z 4000 " + path
	}
	return "magick " + path + " -resize '4000x4000>' " + path + ".small"
}

// convertImageExample 「无法在此重新编码，先转格式」的命令示例。
func convertImageExample() string {
	if isDarwin() {
		return "`sips -s format png`, `ffmpeg`, `cwebp -d`"
	}
	return "`magick <in> <out>.png`, `ffmpeg`, `cwebp -d`"
}

// defaultBinaryHint 未注入钩子时的尾句：指向 bash 的现成工具链（库默认行为）。
func defaultBinaryHint() string {
	if isDarwin() {
		return "Use bash for other formats (e.g. `file`, `ffmpeg`, `sips`, `unzip -l`)"
	}
	return "Use bash for other formats (e.g. `file`, `ffmpeg`, `magick`, `unzip -l`)"
}
