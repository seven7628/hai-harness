// ui_catalog.go 模型**按需发现**块类型的工具（§6 的中间层）。
//
// 为什么需要它（而不是把 28 个类型写进 render_ui 的 description）：tools 是缓存前缀的
// 第一段，**每轮**都要发送。28 条「签名 + when/whenNot + 例子」按单类型详情实测
// （40–110 token/条）≈ 1500 token；按需查一次全表是 **573 token**，而且只在真要用的时候付。
// 所以常驻只留 8 个名字（见 render_ui.go 的 description），其余靠这个工具现查。
//
// 它**是**外侧工具（defaultCodemodeOuterTools）：与 render_ui 同一类 —— 模型直接调，
// 不进脚本目录。理由不是「嵌套调用不发事件」（它不渲染，所以没有假成功问题），而是
// **一致性与可发现性**：一个只在脚本里能调到的目录工具，模型不会在「我该写什么类型」
// 的那一刻想起它；而且 only 模式下外侧工具的**描述**是模型唯一看得见的一行。
//
// 只读、无副作用、无宿主注入：给定参数就返回一段文本（不弹审批）。
package render_ui

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/seven7628/hai-harness/tools"
)

const catalogToolName = "ui_catalog"

// 工具描述**逐字节静态**（tools 是缓存前缀第一段：任何按会话/请求变化的内容都会让
// 整段前缀失效）。体积预算见 `desktop/app/scripts/test-render-ui-budget.mjs` ④：
// 两个 description + 产品提示词的路由行，三项合计 ≤420 字符 / ≤150 token。
// 完整词表在 catalog.json，**不在这里**。
//
// 为什么 description 与参数说明都用英文：它们是**常驻**成本（每轮都发），同一条信息
// 英文的 token 是中文的 1/2–1/3（`est = ASCII/4 + CJK×1`）；与 ask_user / bash 同一种语言。
// 中文解释留给代码注释（读者是人，模型看不到这一层）。
const catalogDescription = "render_ui block types: no args = full table; type=<Name> = signature + when/whenNot + example."

type catalogTool struct {
	tools.BaseTool
}

// NewCatalogTool 创建 ui_catalog。无状态：目录是编译期快照（go:embed），调用不改任何东西。
func NewCatalogTool() *catalogTool {
	return &catalogTool{BaseTool: tools.BaseTool{
		Name_:        catalogToolName,
		Description_: catalogDescription,
		Params_: tools.Obj(map[string]any{
			"type": tools.Map{
				"type":        "string",
				"description": "Type or preset name (e.g. KpiCard); returns signature + when/whenNot + example",
			},
			"group": tools.Map{
				"type":        "string",
				"enum":        CatalogGroups(),
				"description": "One group only: layout | content | input | status | preset",
			},
		}),
		// 只读：不写工作区、不改外部系统、不产生事件 —— plan 模式可见，永不弹审批。
		ReadOnly_:    true,
		CanParallel_: true, // 纯读、幂等，可以并行（同一轮里查两个类型不用排队）
	}}
}

// catalogArgs 两个可选参数（两个都不给 = 全表）。
type catalogArgs struct {
	Type  string `json:"type"`
	Group string `json:"group"`
}

// ValidParams 只做「确实是对象」这层；取值合法性在 Call 里判（未知 type/group 要给出
// **可用清单**，那不是参数格式错误，而是查询内容不存在 —— 两句话模型要能做不同的事）。
func (t *catalogTool) ValidParams(_ context.Context, _ string, arguments string) error {
	var a catalogArgs
	if strings.TrimSpace(arguments) == "" {
		return nil
	}
	if err := json.Unmarshal([]byte(arguments), &a); err != nil {
		return fail(CodeBadShape, `ui_catalog 入参必须是 {"type":"…"} 或 {"group":"…"}（两个都可以不给）：%v`, err)
	}
	return nil
}

// Call 返回纯文本目录（不返回 JSON：模型是**读**它来选类型，不是解析它）。
//
// 三种输出：
//   - 不给参数 → 紧凑全表（28 行，带组头；≤600 token，`TestCatalogTokenBudget` 钉住）；
//   - type=X   → 该类型的签名 + 子节点策略 + when/whenNot + 最小例子（预设再给展开深度）；
//   - group=G  → 只看一组（同样是全表那几行，省掉不相关的 22 行）。
func (t *catalogTool) Call(ctx context.Context, callName, arguments string) (string, error) {
	if err := t.ValidParams(ctx, callName, arguments); err != nil {
		return "", err
	}
	var a catalogArgs
	if strings.TrimSpace(arguments) != "" {
		_ = json.Unmarshal([]byte(arguments), &a)
	}
	typ := strings.TrimSpace(a.Type)
	grp := strings.TrimSpace(a.Group)
	if typ != "" && grp != "" {
		// 两个都给是歧义：静默取其一 = 模型以为拿到了「layout 里的 Card」，实际拿到整个 Card。
		return "", fail(CodeBadShape, "ui_catalog 只接受 type 或 group 之一（两个都给会分不清你要哪个）；先用 type=%s 看签名，或去掉 group", typ)
	}
	if typ != "" {
		return CatalogDetail(typ)
	}
	entries, err := Catalog()
	if err != nil {
		return "", err
	}
	if grp != "" {
		if !isCatalogGroup(grp) {
			return "", fail(CodeBadShape, "未知分组 %s；可用：%s", grp, strings.Join(catalogGroups, " "))
		}
		entries = entriesInGroup(entries, grp)
	}
	head := fmt.Sprintf("%d 个块类型 · type=<Name> 看签名+例子", len(entries))
	return head + "\n" + CatalogTable(entries), nil
}

func isCatalogGroup(g string) bool {
	for _, name := range catalogGroups {
		if name == g {
			return true
		}
	}
	return false
}

// 编译期断言：只读声明必须一直在（plan 模式可见性 + 不弹审批都靠它）。
var _ tools.ReadOnlyTool = (*catalogTool)(nil)
var _ tools.Tool = (*catalogTool)(nil)
