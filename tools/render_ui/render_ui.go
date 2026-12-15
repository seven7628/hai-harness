// Package render_ui 模型→读者的**展示**通道（通道 ② 的积木形态）：一块界面，
// 不阻塞、不推进回合、不出消息。
//
// 与 ask_user 的分工（docs/agentic-ui/40-blocks.md §9）：要答案用 ask_user（阻塞、答案进
// tool result），只让人看/试一下用 render_ui（不阻塞）。
//
// S3 的动作：树里的 `Button` 点了之后只进**待发送条**（读者自己按发送），出站形态是
// **一条普通用户消息** + §7 的 json 尾行（`kind:"block"`）—— 没有新事件，也不经过这里。
// 本包只在工具调用时校验 props（动作 id 形状、collect 的树级前提、Slider 区间）。
//
// 三条设计约束（改之前先读）：
//  1. **schema 里没有组件清单**（§5）。`blocks.items` 必须是空对象（any）：组件枚举写进
//     schema，每加一个组件就毁一次全量前缀缓存 —— 这是「永不失效前缀」的前提。
//     守护测试：`npm run test:render-ui-schema`（schema 的 sha256 快照 + items 必须为空）。
//  2. **校验口径与 TS 逐条一致**（`desktop/app/src/lib/blockSpec.ts`），共享 fixture
//     `testdata/blocks/*.json` 两端读同一批文件；谁放宽谁红（同 ask_user 的 §9 手段）。
//  3. **失败要可教**：拒绝文案写清「哪个类型、哪一项、该写什么」，未知类型只返那一个
//     类型的问题 + 签名 —— 模型当轮就能自纠，不用重读文档。
package render_ui

import (
	"context"
	"encoding/json"
	"fmt"
	"strconv"
	"strings"

	"github.com/seven7628/hai-harness/tools"
)

// 工具描述**逐字节静态**（AGENTS.md：tools 是第一个缓存段，任何按会话/请求变化的内容都会
// 让整段前缀失效）。体积预算 ≤220 字符：一句用法 + 8 个最常用类型名 + 一个迷你例子。
// 完整词表按需发现（S4 的 ui_catalog），常驻只留这一行。
//
// S3 的 8 名 = 3 个预设 + 3 个只读原语 + 2 个交互原语（KpiCard/LogTable/Compare/Card/
// Table/Text/Button/Input）。为什么把 Button/Input 挤进来、把 Row/Progress 让出去：
// S3 起积木**能点**了，而「能点」这件事只有在常驻里看得见才会被用 —— 模型不知道有 Button，
// 就永远画一张只能看的卡。Row/Progress 是布局与修饰（catalog 里查得到，且预设已经覆盖
// 常见形态），少一个名字不改变默认出口。
// 改名是**一次性**的前缀缓存失效（schema sha256 会变），值这个价：常驻里给出的是模型最常
// 需要的入口，而不是全部 24 个名字（那会让每轮多付钱，且 §5 的「加组件不改 schema」作废）。
const description = "用原生积木渲染一块界面（不阻塞）。blocks 是元组树 [type, props?, ...children]，字符串子节点即正文。" +
	"常用：KpiCard LogTable Compare Card Table Text Button Input。" +
	`例：[["KpiCard",{"title":"今日","stats":[["QPS","6.2k"]]}]]`

const name = "render_ui"

type renderTool struct {
	tools.BaseTool
}

// Exposure 声明给模型，**永不可被脚本编排**（与 codemode 自身同档：model-only）。
//
// 为什么必须是 model-only（2026-12 复核 B2）：块树的正常渲染路径是「模型直呼 render_ui
// → tool_use 事件 → 宿主画块树」。脚本里的 tools.render_ui(...) 走 tools.ExecuteOne，
// 那条路径**刻意不发射工具事件**（tools/nested.go、codemodeBatch.ts 都写明），于是校验
// 会成功、模型拿到 "rendered N blocks"、而读者屏幕上什么都没有 —— 假成功比报错更糟。
// 声明 model-only 后 codemode 侧把它当「外侧工具」：脚本里调它得到一条指路错误
// （"declared directly in this session … call it as a normal tool"），而不是静默空转。
func (t *renderTool) Exposure() tools.ToolExposure { return tools.ExposureModelOnly }

// NewTool 创建 render_ui 工具。无状态、无宿主注入：校验通过即成功，渲染完全在客户端
// （工具结果只是一行确认 —— **结果**不复述界面，这是 token 收益的来源；块树本身在
// tool_use 参数里会留在历史中，S2 起随压缩折叠）。
func NewTool() *renderTool {
	return &renderTool{BaseTool: tools.BaseTool{
		Name_:        name,
		Description_: description,
		Params_: tools.Obj(map[string]any{
			"version": tools.Map{
				"type":        "integer",
				"enum":        []any{1},
				"description": "固定 1",
			},
			// items 必须是空对象：这里**只能**是 any。写 type/enum 就是给缓存埋雷（§5）。
			"blocks": tools.Map{
				"type":        "array",
				"items":       map[string]any{},
				"description": "元组树 [type, props?, ...children]；字符串子节点 = 正文；深度 ≤4、节点 ≤40",
			},
		}, "version", "blocks"),
		// 只读（不写工作区、不改外部系统；动作只进客户端的待发送条，宿主无副作用）：
		// plan 模式可见、与只读桶同前缀排序；不实现 ApprovalRequired/MandatoryApproval
		// ⇒ 永不弹审批（AGENTS.md：只读工具不弹卡）。
		ReadOnly_:    true,
		CanParallel_: true, // 一次可以画多块界面（无副作用，无顺序依赖）
	}}
}

// 入参形状：只有两个字段（§5）。Blocks 保留原始 JSON —— 逐节点的形状由 Validate 判
// （元组的第 2 槽口既可能是 props 也可能是子节点，先解成结构体反而会丢信息）。
type renderArgs struct {
	Version json.RawMessage `json:"version"`
	Blocks  json.RawMessage `json:"blocks"`
}

func (t *renderTool) ValidParams(_ context.Context, _, arguments string) error {
	var a renderArgs
	if err := json.Unmarshal([]byte(arguments), &a); err != nil {
		// 结构漂移（把 blocks 写成了对象/字符串）：附形状模板，模型当轮能改对。
		return fail(CodeBadShape, "render_ui 入参必须是 {\"version\":1,\"blocks\":[...]}：%v", err)
	}
	if err := checkVersion(a.Version); err != nil {
		return err
	}
	_, err := Validate(a.Blocks)
	return err
}

func checkVersion(raw json.RawMessage) error {
	if len(strings.TrimSpace(string(raw))) == 0 {
		return fail(CodeBadShape, "version 必填，固定 1（只接受 {\"version\":1,\"blocks\":[…]})")
	}
	// 1 与 1.0 是同一个版本号（JSON 数字没有整数/浮点之分，TS 侧 `1.0 === 1`）：
	// 只按 Atoi 读会把 `{"version":1.0}` 判成 bad_shape，两端由此分叉（S3）。
	if n, err := strconv.Atoi(strings.TrimSpace(string(raw))); err == nil && n == 1 {
		return nil
	}
	if f, err := strconv.ParseFloat(strings.TrimSpace(string(raw)), 64); err == nil && f == 1 {
		return nil
	}
	return fail(CodeBadShape, "version 只能是 1（收到 %s）；协议没有其他版本", truncate(strings.TrimSpace(string(raw)), 24))
}

// Call 校验并回一行短确认（≤200 字符）。
//
// 为什么结果这么短：**结果**不复述界面（读者看到了什么，模型不需要再读一遍）。
// 块树本身是这次 tool_use 的参数，按协议它本来就会留在会话历史里；S2 起随上下文压缩
// 折叠成摘要 —— 这里只承诺「结果里不再抄一份」，不承诺「不占上下文」。
// 模型需要知道的只有「画成了没有、几个块、哪些类型」——这三样足够它继续往下说，
// 也足够在失败时自纠（失败走 ValidParams 的可教错误）。
func (t *renderTool) Call(ctx context.Context, callName, arguments string) (string, error) {
	if err := t.ValidParams(ctx, callName, arguments); err != nil {
		return "", err
	}
	var a renderArgs
	_ = json.Unmarshal([]byte(arguments), &a)
	stats, err := Validate(a.Blocks)
	if err != nil {
		return "", err // ValidParams 之后入参不可能变；防御性再报一次，绝不返回「成功」
	}
	shown := stats.Types
	if len(shown) > 6 {
		shown = append(append([]string{}, shown[:6]...), "…")
	}
	return fmt.Sprintf("rendered %d blocks [%s]", stats.Nodes, strings.Join(shown, ", ")), nil
}

// 编译期断言：只读声明必须一直在（plan 模式可见性 + 不弹审批都靠它）；
// 暴露档位必须是 model-only（脚本里调不到，见 Exposure 的注释）。
var _ tools.ReadOnlyTool = (*renderTool)(nil)
var _ tools.ExposureProvider = (*renderTool)(nil)
