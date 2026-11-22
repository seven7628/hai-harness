package artifacts

// whiteboard.go —— whiteboard 类型（结构化白板，Whiteboard Slice 2 的桥接层）。
//
// 磁盘布局（产物根 = **入口所在目录**，与 design 的「boards/ 的父目录」不同）：
//
//	artifacts/<name>/
//	  whiteboard.json   场景（唯一入口，schema 1）
//	  其它同目录文件     随闭包一起进版本（Phase 1 的 phase1-dir 口径）
//
// 为什么入口是固定文件名而不是 index.html：白板由前端按场景 JSON 画，没有可预览的
// DOM。用 `whiteboard.json` 当入口有两个好处：
//  1. 类型可以从**文件名**推断（InferType）—— Agent 用 write_file + artifact_publish
//     就能落一个白板，不必额外传 type；
//  2. 预览宿主不会误把它当页面打开（它不是 HTML），HTML 预览链路对它没有意义。
//
// 三条纪律（改这个文件前先读）：
//  1. **场景合法性只有一个判据**：ValidateWhiteboardScene。bridge 的 save、测试都调它
//     —— 各写一遍必然出现「命令放行、别处拒绝」的分叉。
//  2. **根目录由入口推导，不查配置**：WhiteboardRootFor 是唯一实现（写盘位置、闭包根、
//     读版本文件时的 manifest 键三处共用）。刻意不复用 ArtifactRootFor：那个函数对
//     design 会向上找 boards/，白板的根就是入口的父目录，混用会把别的产物目录圈进来。
//  3. **这里不碰磁盘、不碰版本库**：纯函数才好测；写序在 bridge（先写源码 → 发布 →
//     失败回滚旧字节），与 artifact_cmd_publish 是同一条。

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"path"
	"strings"
)

const (
	// WhiteboardFile 白板入口的文件名（产物根下）。
	WhiteboardFile = "whiteboard.json"
	// whiteboardSceneSchema 本进程读得懂的场景版本。升级字段必须升它：静默接受
	// 未知形状会让前端画出半块白板，而错误发生在用户点了保存之后。
	whiteboardSceneSchema = 1
	// whiteboardSceneMaxBytes 场景字节上限（2 MiB）。
	//
	// 为什么卡在库这一层：场景是**整份重写**的（save 一次 = 一次发布），几十 MB 的
	// JSON 会让每次拖动后的保存都变成一次全量落盘 + 哈希 + 快照。2 MiB 足够放下
	// 上千张卡片（§2 的元素模型每个几百字节），超了说明有人把二进制塞进了场景。
	whiteboardSceneMaxBytes = 2 << 20
)

// ErrWhiteboardInvalid 白板场景不合法（形状 / schema / id / 引用 / 体积）。
//
// 单独一个哨兵而不是复用 ErrInvalidPath：调用方要能把它翻成 BAD_REQUEST 而不是
// ENTRY_OUTSIDE，错误串也要能带上是**哪一条**不合法（模型据此改 JSON）。
var ErrWhiteboardInvalid = errors.New("whiteboard scene invalid")

// IsWhiteboardEntry 入口是不是白板场景文件（只看 basename，大小写不敏感）。
//
// 大小写不敏感的理由与 InferType 一致：`Whiteboard.JSON` 与 `whiteboard.json` 是
// 同一个文件，不该因为 Shift 键多按一次就变成一份 html 产物。
func IsWhiteboardEntry(entry string) bool {
	base := path.Base(strings.TrimSpace(strings.ReplaceAll(entry, "\\", "/")))
	return strings.EqualFold(base, WhiteboardFile)
}

// WhiteboardRootFor 白板产物根（工作区相对 posix；"" = 工作区根）。
//
// 就是入口的父目录：白板的闭包是「同目录」（CollectClosure 的非 design 口径），
// 写盘位置与读版本文件时的 manifest 键都必须由它推导，否则「写到哪」和「读哪一份」
// 会各自漂移。
func WhiteboardRootFor(entry string) string {
	rel := path.Clean(strings.TrimSpace(strings.ReplaceAll(entry, "\\", "/")))
	if rel == "." || rel == "/" {
		return ""
	}
	dir := path.Dir(rel)
	if dir == "." || dir == "/" {
		return ""
	}
	return dir
}

// ValidateWhiteboardScene 校验一份场景 JSON（§2 的数据模型）。
//
// 入参是**磁盘上/即将写盘的原始字节**（不是解析后的结构）：这样「校验的字节」与
// 「发布的字节」是同一份，中间没有一次序列化往返可以悄悄改掉用户的数字字面量。
//
// 规则（每条都有测试）：
//   - 顶层必须是 JSON 对象；
//   - `schema` 必须存在且为 1（缺省不认：没有 schema 的 JSON 不是这个格式，
//     猜一个版本等于把前端将来加的字段当成脏数据）；
//   - `elements` 必须是数组，每个元素是对象、`id` 非空且全表唯一、
//     `type` ∈ card/text/note/shape；
//   - `arrows` 可选，给了就必须是数组，`from`/`to` 必须引用**已存在的元素 id**
//     （悬空箭头 = 拖动时找不到端点，前端只能画一条指向 (0,0) 的线）；
//   - 总字节 ≤ 2 MiB。
//
// 刻意**不**校验坐标/尺寸/色调枚举：它们只是渲染参数，前端有缺省值，库这一层拒绝
// 它们只会让「先加元素、后调位置」这种正常编辑序列在保存时失败。也不拒绝未知顶层
// 字段（`viewport`、将来的 `meta`）：场景是前端的文档格式，加字段不该升后端。
func ValidateWhiteboardScene(raw []byte) error {
	if len(raw) == 0 {
		return fmt.Errorf("%w: scene 为空", ErrWhiteboardInvalid)
	}
	if len(raw) > whiteboardSceneMaxBytes {
		return fmt.Errorf("%w: 场景 %d 字节，超过上限 %d", ErrWhiteboardInvalid, len(raw), whiteboardSceneMaxBytes)
	}
	// 先按 any 解一次：只有这样才能把「不是对象」与「不是 JSON」分成两句人话，
	// 而不是把 encoding/json 的类型错误原样抛给用户。
	var probe any
	if err := json.Unmarshal(raw, &probe); err != nil {
		return fmt.Errorf("%w: scene 不是合法 JSON: %v", ErrWhiteboardInvalid, err)
	}
	if _, isObj := probe.(map[string]any); !isObj {
		return fmt.Errorf("%w: scene 必须是 JSON 对象（收到 %s）", ErrWhiteboardInvalid, jsonKindName(probe))
	}
	var doc map[string]json.RawMessage
	if err := json.Unmarshal(raw, &doc); err != nil {
		// 上面已经确认是对象，走到这里只可能是重复键/超深嵌套之类的极端输入。
		return fmt.Errorf("%w: scene 解析失败: %v", ErrWhiteboardInvalid, err)
	}

	if err := validateWhiteboardSchema(doc["schema"]); err != nil {
		return err
	}
	// title / subtitle 可缺省（前端补 ""），但给了必须是字符串。前端 isWhiteboardScene
	// 只接受 string：这里放过数字/null 就又变成"Go 放行、前端打不开"（P1-3）。
	for _, field := range []string{"title", "subtitle"} {
		if raw, ok := doc[field]; ok {
			if err := validateWhiteboardString(field, raw); err != nil {
				return err
			}
		}
	}

	rawEls, ok := doc["elements"]
	if !ok {
		return fmt.Errorf("%w: scene.elements 缺失（必须是数组，可以为空数组）", ErrWhiteboardInvalid)
	}
	els, err := decodeWhiteboardArray("elements", rawEls)
	if err != nil {
		return err
	}
	ids := make(map[string]int, len(els))
	for i, rawEl := range els {
		id, err := validateWhiteboardElement(i, rawEl)
		if err != nil {
			return err
		}
		if prev, dup := ids[id]; dup {
			return fmt.Errorf("%w: scene.elements[%d].id %q 与 elements[%d] 重复（id 是箭头引用的唯一键）",
				ErrWhiteboardInvalid, i, id, prev)
		}
		ids[id] = i
	}

	// arrows 可缺省（空白板只有元素），但给了就必须自洽。
	if rawArrows, ok := doc["arrows"]; ok {
		arrows, err := decodeWhiteboardArray("arrows", rawArrows)
		if err != nil {
			return err
		}
		for i, rawArrow := range arrows {
			if err := validateWhiteboardArrow(i, rawArrow, ids); err != nil {
				return err
			}
		}
	}
	return nil
}

// validateWhiteboardString 校验一个可省略的字符串字段（null 也不算字符串）。
func validateWhiteboardString(field string, raw json.RawMessage) error {
	var v any
	if err := json.Unmarshal(raw, &v); err != nil {
		return fmt.Errorf("%w: scene.%s 解析失败: %v", ErrWhiteboardInvalid, field, err)
	}
	if _, ok := v.(string); !ok {
		return fmt.Errorf("%w: scene.%s 必须是字符串（可省略，但不能是 %s）",
			ErrWhiteboardInvalid, field, jsonKindName(v))
	}
	return nil
}

// decodeWhiteboardArray 解一个**必须是 JSON 数组**的字段。
//
// 为什么要先看首字节：`null` 能被 json.Unmarshal 当成 nil slice 收下，于是
// `"elements": null` 会变成一块"空白板"并成功发布 —— 而前端拿到 null 会崩在
// `elements.map`。缺字段与 null 必须分开说，两者都不是数组。
func decodeWhiteboardArray(field string, raw json.RawMessage) ([]json.RawMessage, error) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || trimmed[0] != '[' {
		return nil, fmt.Errorf("%w: scene.%s 必须是数组", ErrWhiteboardInvalid, field)
	}
	var out []json.RawMessage
	if err := json.Unmarshal(trimmed, &out); err != nil {
		return nil, fmt.Errorf("%w: scene.%s 必须是数组: %v", ErrWhiteboardInvalid, field, err)
	}
	return out, nil
}

// validateWhiteboardSchema 校验 schema 字段（缺省/非 1 一律拒绝）。
func validateWhiteboardSchema(raw json.RawMessage) error {
	if len(raw) == 0 {
		return fmt.Errorf("%w: scene.schema 缺失（本进程只认 %d）", ErrWhiteboardInvalid, whiteboardSceneSchema)
	}
	var n int
	if err := json.Unmarshal(raw, &n); err != nil {
		return fmt.Errorf("%w: scene.schema 必须是整数 %d: %v", ErrWhiteboardInvalid, whiteboardSceneSchema, err)
	}
	if n != whiteboardSceneSchema {
		// 比自己新的 schema 说明文件来自更新的版本：猜着读会把不认识的字段当脏数据
		// 丢掉，用户看到的是「保存后少了半块白板」。
		return fmt.Errorf("%w: scene.schema = %d，本进程只认 %d", ErrWhiteboardInvalid, n, whiteboardSceneSchema)
	}
	return nil
}

// validateWhiteboardElement 校验单个元素，返回它的 id（重复判定由调用方做）。
func validateWhiteboardElement(idx int, raw json.RawMessage) (string, error) {
	var el map[string]json.RawMessage
	if err := json.Unmarshal(raw, &el); err != nil {
		return "", fmt.Errorf("%w: scene.elements[%d] 必须是对象: %v", ErrWhiteboardInvalid, idx, err)
	}
	if el == nil {
		return "", fmt.Errorf("%w: scene.elements[%d] 是 null（必须是对象）", ErrWhiteboardInvalid, idx)
	}
	var id string
	rawID, ok := el["id"]
	if !ok {
		return "", fmt.Errorf("%w: scene.elements[%d].id 缺失", ErrWhiteboardInvalid, idx)
	}
	if err := json.Unmarshal(rawID, &id); err != nil {
		return "", fmt.Errorf("%w: scene.elements[%d].id 必须是字符串: %v", ErrWhiteboardInvalid, idx, err)
	}
	if strings.TrimSpace(id) == "" {
		return "", fmt.Errorf("%w: scene.elements[%d].id 为空", ErrWhiteboardInvalid, idx)
	}
	var typ string
	rawType, ok := el["type"]
	if !ok {
		return "", fmt.Errorf("%w: scene.elements[%d].type 缺失", ErrWhiteboardInvalid, idx)
	}
	if err := json.Unmarshal(rawType, &typ); err != nil {
		return "", fmt.Errorf("%w: scene.elements[%d].type 必须是字符串: %v", ErrWhiteboardInvalid, idx, err)
	}
	if !validWhiteboardElementType(typ) {
		return "", fmt.Errorf("%w: scene.elements[%d].type = %q 不认识（只支持 card/text/note/shape）",
			ErrWhiteboardInvalid, idx, typ)
	}
	// id 原样返回：箭头引用按**逐字节**相等匹配（前端也是这么比的）。这里修剪空白
	// 会让 "a " 这个 id 与箭头里的 "a " 对不上，报一条谁都看不懂的悬空箭头。
	return id, nil
}

// validateWhiteboardArrow 校验一条箭头：from/to 必须落在已有元素上。
func validateWhiteboardArrow(idx int, raw json.RawMessage, ids map[string]int) error {
	var ar map[string]json.RawMessage
	if err := json.Unmarshal(raw, &ar); err != nil {
		return fmt.Errorf("%w: scene.arrows[%d] 必须是对象: %v", ErrWhiteboardInvalid, idx, err)
	}
	if ar == nil {
		return fmt.Errorf("%w: scene.arrows[%d] 是 null（必须是对象）", ErrWhiteboardInvalid, idx)
	}
	for _, end := range [...]string{"from", "to"} {
		rawEnd, ok := ar[end]
		if !ok {
			return fmt.Errorf("%w: scene.arrows[%d].%s 缺失", ErrWhiteboardInvalid, idx, end)
		}
		var ref string
		if err := json.Unmarshal(rawEnd, &ref); err != nil {
			return fmt.Errorf("%w: scene.arrows[%d].%s 必须是字符串: %v", ErrWhiteboardInvalid, idx, end, err)
		}
		if strings.TrimSpace(ref) == "" {
			return fmt.Errorf("%w: scene.arrows[%d].%s 为空", ErrWhiteboardInvalid, idx, end)
		}
		if _, ok := ids[ref]; !ok {
			return fmt.Errorf("%w: scene.arrows[%d].%s 引用了不存在的元素 id %q", ErrWhiteboardInvalid, idx, end, ref)
		}
	}
	return nil
}

// validWhiteboardElementType §2 的四种元素（arrow 不在 elements 里，它只连元素）。
func validWhiteboardElementType(t string) bool {
	switch t {
	case "card", "text", "note", "shape":
		return true
	}
	return false
}

// jsonKindName 给「不是对象」一句能看懂的话（JSON 只有这六种值）。
func jsonKindName(v any) string {
	switch v.(type) {
	case nil:
		return "null"
	case bool:
		return "布尔值"
	case float64:
		return "数字"
	case string:
		return "字符串"
	case []any:
		return "数组"
	case map[string]any:
		return "对象"
	}
	return "未知值"
}
