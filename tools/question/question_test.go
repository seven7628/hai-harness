package question

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/seven7628/hai-harness/events"
)

// item 构造一个用于校验的题项（spec 用 JSON 字面量，坏形状也写得出来）。
func item(kind, question, spec string) events.QuestionItem {
	it := events.QuestionItem{Id: "q-1", Kind: kind, Question: question}
	if spec != "" {
		it.Spec = json.RawMessage(spec)
	}
	return it
}

// TestKindNormalization 归一化顺序固定（docs/agentic-ui/10-protocol.md §3.1）：
// 有 spec → 用 spec；无 spec 有 options → 按 multi 构造 choice/multi；都没有 → text。
func TestKindNormalization(t *testing.T) {
	opts := []events.QuestionOption{{Label: "方案 A"}, {Label: "方案 B", Preview: "| a | b |"}}

	t.Run("有 spec 用 spec 并忽略 options", func(t *testing.T) {
		it, warn := normalizeItem("q-1", askItem{
			Question: "用哪个？",
			Kind:     events.QuestionKindChoice,
			Spec:     json.RawMessage(`{"options":[{"id":"a","label":"A"},{"id":"b","label":"B"}]}`),
			Options:  opts,
			Multi:    true,
		})
		if it.Kind != events.QuestionKindChoice {
			t.Fatalf("kind = %q", it.Kind)
		}
		if !strings.Contains(string(it.Spec), `"id":"a"`) {
			t.Fatalf("应保留 spec 原文: %s", it.Spec)
		}
		if warn == "" {
			t.Fatal("spec 与 options 同时给出必须留一条 warning（否则无法解释选项为什么没出现）")
		}
		// 旧读者只认 options/multi：spec 里的选项必须回填，否则旧客户端/IM 卡片「有题无选项」。
		if len(it.Options) != 2 || it.Options[0].Label != "A" {
			t.Fatalf("应从 spec 回填 v1 options: %+v", it.Options)
		}
		if it.Multi {
			t.Fatal("kind=choice 时 Multi 必须是 false（旧读者据此禁用预览/多选）")
		}
	})

	t.Run("无 spec 有 options 且 multi", func(t *testing.T) {
		it, warn := normalizeItem("q-1", askItem{Question: "收敛哪些？", Options: opts, Multi: true})
		if warn != "" {
			t.Fatalf("不应有 warning: %s", warn)
		}
		if it.Kind != events.QuestionKindMulti || !it.Multi {
			t.Fatalf("kind=%q multi=%v", it.Kind, it.Multi)
		}
		var sp struct {
			Options []struct {
				Label   string `json:"label"`
				Preview string `json:"preview"`
			} `json:"options"`
		}
		if err := json.Unmarshal(it.Spec, &sp); err != nil {
			t.Fatal(err)
		}
		if len(sp.Options) != 2 || sp.Options[0].Label != "方案 A" || sp.Options[1].Preview == "" {
			t.Fatalf("options 构造不完整: %+v", sp.Options)
		}
	})

	t.Run("无 spec 有 options 且非 multi", func(t *testing.T) {
		it, _ := normalizeItem("q-1", askItem{Question: "用哪个？", Options: opts})
		if it.Kind != events.QuestionKindChoice || it.Multi {
			t.Fatalf("kind=%q multi=%v", it.Kind, it.Multi)
		}
		// §2 补丁：校验器**不编 id**（不写 opt1，也不从 label 派生）。无 id 时由渲染层用
		// 下标字符串补 option —— 编 id 会让「模型以为回传的是 b、宿主回的是 0」错位。
		var raw struct {
			Options []map[string]json.RawMessage `json:"options"`
		}
		if err := json.Unmarshal(it.Spec, &raw); err != nil {
			t.Fatal(err)
		}
		for j, o := range raw.Options {
			if _, ok := o["id"]; ok {
				t.Fatalf("options[%d] 凭空长出了 id: %s", j, it.Spec)
			}
		}
	})

	t.Run("都没有 → text", func(t *testing.T) {
		it, _ := normalizeItem("q-1", askItem{Question: "还有别的吗？"})
		if it.Kind != events.QuestionKindText || len(it.Spec) != 0 {
			t.Fatalf("kind=%q spec=%s", it.Kind, it.Spec)
		}
	})

	t.Run("显式 kind 且无 options 保留声明", func(t *testing.T) {
		// confirm/form 的 spec 全是可选字段，"没有 options" 不等于 text。
		it, _ := normalizeItem("q-1", askItem{Question: "删吗？", Kind: events.QuestionKindConfirm})
		if it.Kind != events.QuestionKindConfirm {
			t.Fatalf("kind = %q", it.Kind)
		}
	})

	t.Run("kind 与 multi 冲突时 kind 胜出", func(t *testing.T) {
		it, warn := normalizeItem("q-1", askItem{Question: "用哪个？", Kind: events.QuestionKindChoice, Options: opts, Multi: true})
		if it.Kind != events.QuestionKindChoice || it.Multi {
			t.Fatalf("kind=%q multi=%v（同一题项不能在两代客户端上呈现两种选择语义）", it.Kind, it.Multi)
		}
		if warn == "" {
			t.Fatal("冲突必须留 warning")
		}
	})

	t.Run("spec 为 null 归一为空", func(t *testing.T) {
		it, _ := normalizeItem("q-1", askItem{Question: "用哪个？", Kind: events.QuestionKindChoice, Spec: json.RawMessage(`null`)})
		if it.Kind != events.QuestionKindChoice || len(it.Spec) != 0 {
			t.Fatalf("kind=%q spec=%q（null 等于没给，不能被当成一份声明）", it.Kind, it.Spec)
		}
	})
}

// TestKindValidationLimits 按 §2 的全部上限校验（kind 闭集 / question / detail /
// options / label / form 字段 / 声明体积 / submit），并把**错误码**钉死 ——
// 码与前端 widgetSpec.ts 逐字一致（同一份 fixture 两端必须报同一个码）。
func TestKindValidationLimits(t *testing.T) {
	long := strings.Repeat("问", events.MaxQuestionChars)              // 恰好 120 码点
	tooLong := long + "问"                                             // 121
	cjk81 := strings.Repeat("选", events.MaxQuestionOptionLabel) + "项" // 81
	bigPreview := strings.Repeat("x", events.MaxQuestionPreviewBytes+1)
	bigSpec := `{"options":[{"label":"A","preview":"` + strings.Repeat("y", events.MaxQuestionSpecBytes) + `"},{"label":"B"}]}`

	choiceOK := `{"options":[{"id":"a","label":"A"},{"id":"b","label":"B"}]}`
	nine := `{"options":[{"label":"1"},{"label":"2"},{"label":"3"},{"label":"4"},{"label":"5"},{"label":"6"},{"label":"7"},{"label":"8"},{"label":"9"}]}`
	sevenFields := `{"fields":[{"id":"1","label":"a","type":"text"},{"id":"2","label":"b","type":"text"},{"id":"3","label":"c","type":"text"},{"id":"4","label":"d","type":"text"},{"id":"5","label":"e","type":"text"},{"id":"6","label":"f","type":"text"},{"id":"7","label":"g","type":"text"}]}`

	cases := []struct {
		name string
		it   events.QuestionItem
		code string // 空 = 期望通过；否则期望的错误码
		want string // 可选的文案片段（说清怎么改）
	}{
		{"choice 标准形态", item("choice", "用哪个？", choiceOK), "", ""},
		{"kind 缺省按 choice", item("", "用哪个？", choiceOK), "", ""},
		{"text 空 spec", item("text", "补充点什么？", `{}`), "", ""},
		{"confirm", item("confirm", "删吗？", `{"okLabel":"删掉","cancelLabel":"留着","danger":true,"reason":true}`), "", ""},
		{"multi min/max", item("multi", "收敛哪些？", `{"options":[{"label":"A"},{"label":"B"}],"min":1,"max":2}`), "", ""},
		{"form 数字字段小数 max", item("form", "几个？", `{"fields":[{"id":"n","label":"数量","type":"number","max":2.5}]}`), "", ""},
		{"未知 kind", item("slider", "拖到哪档？", `{}`), CodeUnknownKind, "choice, multi, confirm, form, text"},
		{"question 空", item("text", "   ", `{}`), CodeQuestionMissing, ""},
		{"question 120 码点", item("text", long, `{}`), "", ""},
		{"question 121 码点", item("text", tooLong, `{}`), CodeQuestionTooLong, "max 120"},
		{"spec 非对象", item("choice", "用哪个？", `"options"`), CodeSpecInvalid, "must be a JSON object"},
		{"spec 超 8KB", item("choice", "看哪份？", bigSpec), CodeTooLarge, "max 8192"},
		{"detail 非字符串", item("text", "补充？", `{"detail":5}`), CodeDetailInvalid, "detail must be a string"},
		{"detail 超长", item("text", "补充？", `{"detail":"`+strings.Repeat("细", events.MaxQuestionDetailChars+1)+`"}`), CodeDetailTooLong, "max 600"},
		{"submit.mode=send", item("confirm", "提交？", `{"submit":{"label":"提交","mode":"send"}}`), CodeSubmitModeInvalid, "draft | host"},
		{"submit.label 超长", item("confirm", "提交？", `{"submit":{"label":"`+strings.Repeat("按", events.MaxQuestionSubmitLabel+1)+`"}}`), CodeSubmitLabelTooLong, "max 20"},
		{"choice 只有 1 项", item("choice", "用哪个？", `{"options":[{"label":"A"}]}`), CodeOptionsCount, "want 2-8"},
		{"choice 有 9 项", item("choice", "用哪个？", nine), CodeOptionsCount, "want 2-8"},
		{"choice 无 options", item("choice", "用哪个？", `{}`), CodeOptionsInvalid, "2-8 items"},
		{"options 不是数组", item("choice", "用哪个？", `{"options":"A,B"}`), CodeOptionsInvalid, "must be an array"},
		// §2 补丁：选项 id 可选、label 必填；不编 id；无 id 时禁止 default。
		{"选项都没有 id（label-only）", item("choice", "用哪个？", `{"options":[{"label":"A"},{"label":"B"}]}`), "", ""},
		{"label-only 带 preview", item("choice", "用哪个？", `{"options":[{"label":"A","preview":"| a |"},{"label":"B"}]}`), "", ""},
		{"id 非字符串", item("choice", "用哪个？", `{"options":[{"id":1,"label":"A"},{"label":"B"}]}`), CodeOptionInvalid, "id must be a string"},
		{"id 纯空白等同没给", item("choice", "用哪个？", `{"options":[{"id":"  ","label":"A"},{"id":"  ","label":"B"}]}`), "", ""},
		{"部分选项有 id、部分没有", item("choice", "用哪个？", `{"options":[{"id":"a","label":"A"},{"label":"B"}]}`), "", ""},
		{"default 命中已有 id", item("choice", "用哪个？", `{"options":[{"id":"a","label":"A"},{"id":"b","label":"B"}],"default":"b"}`), "", ""},
		{"无 id 却给 default", item("choice", "用哪个？", `{"options":[{"label":"A"},{"label":"B"}],"default":"a"}`), CodeDefaultInvalid, "no option has an id"},
		{"multi 无 id 却给 default", item("multi", "收敛哪些？", `{"options":[{"label":"A"},{"label":"B"}],"default":"a"}`), CodeDefaultInvalid, "no option has an id"},
		{"default 非字符串", item("choice", "用哪个？", `{"options":[{"id":"a","label":"A"},{"id":"b","label":"B"}],"default":1}`), CodeDefaultInvalid, "as a string"},
		{"选项不是对象", item("choice", "用哪个？", `{"options":["A","B"]}`), CodeOptionInvalid, "must be an object"},
		{"选项 label 空", item("choice", "用哪个？", `{"options":[{"label":" "},{"label":"B"}]}`), CodeOptionInvalid, "label is required"},
		{"选项 label 81 码点", item("choice", "用哪个？", `{"options":[{"label":"`+cjk81+`"},{"label":"B"}]}`), CodeOptionLabelTooLong, "max 80"},
		{"选项 id 重复", item("choice", "用哪个？", `{"options":[{"id":"a","label":"A"},{"id":"a","label":"B"}]}`), CodeOptionIDDuplicate, "duplicated"},
		{"default 指向不存在的 id", item("choice", "用哪个？", `{"options":[{"id":"a","label":"A"},{"id":"b","label":"B"}],"default":"c"}`), CodeDefaultInvalid, "not one of the option ids"},
		{"多选带 preview", item("multi", "收敛哪些？", `{"options":[{"label":"A","preview":"| x |"},{"label":"B"}]}`), CodePreviewNotAllowed, "single-select"},
		{"preview 超 2KB", item("choice", "用哪个？", `{"options":[{"label":"A","preview":"`+bigPreview+`"},{"label":"B"}]}`), CodePreviewTooLarge, "max 2048"},
		{"preview 空串不算预览", item("multi", "收敛哪些？", `{"options":[{"label":"A","preview":"   "},{"label":"B"}]}`), "", ""},
		{"multi min=0", item("multi", "收敛哪些？", `{"options":[{"label":"A"},{"label":"B"}],"min":0}`), CodeBoundsInvalid, "min = 0"},
		{"multi max 超选项数", item("multi", "收敛哪些？", `{"options":[{"label":"A"},{"label":"B"}],"max":3}`), CodeBoundsInvalid, "max = 3"},
		{"multi min>max", item("multi", "收敛哪些？", `{"options":[{"label":"A"},{"label":"B"}],"min":2,"max":1}`), CodeBoundsInvalid, "greater than max"},
		{"form 有 7 字段", item("form", "填一下", sevenFields), CodeFormFieldCount, "form needs 1-6 fields"},
		{"form 无字段", item("form", "填一下", `{"fields":[]}`), CodeFormFieldCount, "form needs 1-6 fields"},
		{"form 字段缺 id", item("form", "填一下", `{"fields":[{"label":"名字","type":"text"}]}`), CodeFormInvalid, "id is required"},
		{"form 字段 id 重复", item("form", "填一下", `{"fields":[{"id":"a","label":"A","type":"text"},{"id":"a","label":"B","type":"text"}]}`), CodeFormFieldDuplicate, "duplicated"},
		{"form 字段缺 label", item("form", "填一下", `{"fields":[{"id":"a","type":"text"}]}`), CodeFormInvalid, "label is required"},
		{"form 字段 type 非法", item("form", "填一下", `{"fields":[{"id":"a","label":"A","type":"date"}]}`), CodeFormInvalid, "want text | textarea | number | select"},
		{"form select 无选项", item("form", "填一下", `{"fields":[{"id":"tz","label":"时区","type":"select"}]}`), CodeFormInvalid, "no options"},
		{"form 文本字段 max>500", item("form", "填一下", `{"fields":[{"id":"a","label":"A","type":"text","max":501}]}`), CodeFormMaxInvalid, "exceeds the value limit"},
		{"form 非 select 多给 options 忽略", item("form", "填一下", `{"fields":[{"id":"a","label":"A","type":"text","options":["x"]}]}`), "", ""},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			err := ValidateComponent(c.it)
			if c.code == "" {
				if err != nil {
					t.Fatalf("应通过，却报错: %v", err)
				}
				return
			}
			if err == nil {
				t.Fatalf("应拒绝（码 %q），却通过", c.code)
			}
			if got := ComponentErrorCode(err); got != c.code {
				t.Fatalf("错误码 %q ≠ 期望 %q（两端必须逐字一致）: %v", got, c.code, err)
			}
			if c.want != "" && !strings.Contains(err.Error(), c.want) {
				t.Fatalf("错误文案应含 %q（模型要照着改）: %v", c.want, err)
			}
		})
	}
}

// TestValidParamsKind ValidParams 走真实入参 JSON（工具的门口）：kind/spec 与 v1 形状
// 都接受，且报错带 questions[i] 定位。
func TestValidParamsKind(t *testing.T) {
	tool := NewTool(nil)
	ctx := context.Background()

	ok := []string{
		`{"questions":[{"question":"用哪个？","options":["A","B"]}]}`,
		`{"questions":[{"question":"用哪个？","kind":"choice","spec":{"options":[{"id":"a","label":"A"},{"id":"b","label":"B"}]},"options":["A","B"]}]}`,
		`{"questions":[{"question":"删吗？","kind":"confirm"}]}`,
		`{"questions":[{"question":"补充？","kind":"text","spec":{}}]}`,
	}
	for _, args := range ok {
		if err := tool.ValidParams(ctx, "", args); err != nil {
			t.Fatalf("应接受 %s: %v", args, err)
		}
	}

	bad := []struct{ args, code, want string }{
		{`{"questions":[{"question":"打个分？","kind":"rating","spec":{}}]}`, CodeUnknownKind, `kind "rating"`},
		{`{"questions":[{"question":"用哪个？","kind":"choice","spec":"options"}]}`, CodeSpecInvalid, "questions[0]"},
		{`{"questions":[{"question":"用哪个？","kind":"choice"}]}`, CodeOptionsInvalid, "2-8 items"},
		{`{"questions":[{"question":"用哪个？","options":["A","B","C","D","E","F","G","H","I"]}]}`, CodeOptionsCount, "want 2-8"},
		{`{"questions":[{"question":"用哪个？","options":["A","B"]},{"question":"","options":["A","B"]}]}`, CodeQuestionMissing, "questions[1]"},
		{`{"questions":[]}`, "", "questions is required"},
	}
	for _, c := range bad {
		err := tool.ValidParams(ctx, "", c.args)
		if err == nil {
			t.Fatalf("应拒绝 %s", c.args)
		}
		// 批次级校验（questions 为空/超 8 条）没有组件码；组件级必须带码，
		// 且 ValidParams 的 `%w` 包装要能穿透（ComponentErrorCode 走 errors.As）。
		if got := ComponentErrorCode(err); got != c.code {
			t.Fatalf("错误码 %q ≠ 期望 %q: %v", got, c.code, err)
		}
		if !strings.Contains(err.Error(), c.want) {
			t.Fatalf("错误应含 %q（模型要照着改）: %v", c.want, err)
		}
	}
}

// TestAskUserRejectsBlockKind `{"kind":"block"}` 走**真实入参**那条路（不是常量层断言）：
// `block` 是 `render_ui` 动作消息的 kind（协议 §7），不是组件 kind —— `ask_user` 必须报
// unknown_kind，并把**可用的 5 个组件 kind** 原样回给模型（可教性：当轮就能自纠），且可用
// 清单里绝不能出现 block（否则模型会照着抄一个刚被拒的值）。
//
// 为什么这条非得端到端：`IsQuestionKind("block")==false` 只证明词表里没有它；真正会出事的
// 是「有人把 block 加进组件闭集」（`{kind:"block",question:…}` 于是通过组件校验、再在渲染层
// 变成一块空白 —— 静默失败）。走 ValidParams 才能钉住归一化 + 校验 + 文案这条完整链路。
func TestAskUserRejectsBlockKind(t *testing.T) {
	args := `{"questions":[{"question":"x","kind":"block"}]}`
	err := NewTool(nil).ValidParams(context.Background(), "", args)
	if err == nil {
		t.Fatalf("ask_user 接受了 kind=\"block\"（它是动作消息的 kind，不是组件 kind）：%s", args)
	}
	if got := ComponentErrorCode(err); got != CodeUnknownKind {
		t.Fatalf("错误码 = %q，want %q（{kind:\"block\"} 是未知组件 kind）: %v", got, CodeUnknownKind, err)
	}
	msg := err.Error()
	// ① 定位到那一题、并回显被拒的值（模型据此改这一题，而不是整批重来）。
	if !strings.Contains(msg, "questions[0]") || !strings.Contains(msg, `"block"`) {
		t.Errorf("文案应含 questions[0] 与 kind \"block\"（定位 + 回显）: %v", err)
	}
	// ② 可用的 kind 清单逐字出现（与 events.QuestionKindNames 同源，不另抄一份）。
	const marker = "allowed: "
	i := strings.Index(msg, marker)
	if i < 0 {
		t.Fatalf("文案缺可用 kind 清单（找不到 %q —— 模型只能猜该写什么）: %v", marker, err)
	}
	rest := msg[i+len(marker):]
	j := strings.Index(rest, ")")
	if j < 0 {
		t.Fatalf("可用 kind 清单没有闭合括号（截不出来）：%v", err)
	}
	if allowed := rest[:j]; allowed != events.QuestionKindNames {
		t.Errorf("可用 kind 清单 = %q，want %q（两处词表漂移了）: %v", allowed, events.QuestionKindNames, err)
	}
	if strings.Contains(rest[:j], events.BlockActionKind) {
		t.Errorf("可用 kind 清单里出现了 %q —— 模型会照着抄一个刚被拒的值: %s", events.BlockActionKind, rest[:j])
	}
}

// TestFormatAnswers 人类可读部分逐字节不变 + 其后一行机器可读 JSON（§3.2）。
func TestFormatAnswers(t *testing.T) {
	q1 := events.QuestionItem{Id: "q-1-1", Question: "用哪个方案？", Kind: events.QuestionKindChoice}

	t.Run("单问 answer（v1 文本不变）", func(t *testing.T) {
		got := formatAnswers([]events.QuestionItem{q1}, map[string]events.QuestionAnswer{
			"q-1-1": {QuestionId: "q-1-1", Answer: "方案 B"},
		})
		want := "User answer: 方案 B\n" +
			`{"answers":[{"question_id":"q-1-1","kind":"choice","value":{"text":"方案 B"}}]}`
		if got != want {
			t.Fatalf("got:\n%s\nwant:\n%s", got, want)
		}
	})

	t.Run("单问只有 value", func(t *testing.T) {
		got := formatAnswers([]events.QuestionItem{q1}, map[string]events.QuestionAnswer{
			"q-1-1": {QuestionId: "q-1-1", Value: json.RawMessage(`{"option":"b"}`)},
		})
		if !strings.HasPrefix(got, `User answer: {"option":"b"}`) {
			t.Fatalf("只有 value 也必须算「已作答」（不能写成用户未作答）: %s", got)
		}
		if !strings.HasSuffix(got, `{"answers":[{"question_id":"q-1-1","kind":"choice","value":{"option":"b"}}]}`) {
			t.Fatalf("机器行应用 Value: %s", got)
		}
	})

	t.Run("多问混合：未作答不带 value", func(t *testing.T) {
		q2 := events.QuestionItem{Id: "q-1-2", Question: "要保留日志吗？", Kind: events.QuestionKindConfirm}
		got := formatAnswers([]events.QuestionItem{q1, q2}, map[string]events.QuestionAnswer{
			"q-1-1": {QuestionId: "q-1-1", Answer: "方案 B", Value: json.RawMessage(`{"option":"b"}`)},
		})
		wantHuman := "User answers:\n- 用哪个方案？ → 方案 B\n- 要保留日志吗？ → (the user did not answer this question)"
		if !strings.HasPrefix(got, wantHuman+"\n") {
			t.Fatalf("人类可读部分变了:\n%s", got)
		}
		if !strings.Contains(got, `{"question_id":"q-1-1","kind":"choice","value":{"option":"b"}}`) {
			t.Fatalf("已答题应带 value: %s", got)
		}
		if !strings.Contains(got, `{"question_id":"q-1-2","kind":"confirm"}]`) {
			t.Fatalf("未答题不带 value，但仍出现在 answers 里: %s", got)
		}
	})

	t.Run("整批未作答不追加机器行", func(t *testing.T) {
		got := formatAnswers([]events.QuestionItem{q1}, map[string]events.QuestionAnswer{})
		want := "(no answer from the user — no option selected, no text typed; continue with your best judgment)"
		if got != want {
			t.Fatalf("got:\n%s\nwant:\n%s", got, want)
		}
	})

	t.Run("多行问句时多问格式不变", func(t *testing.T) {
		q2 := events.QuestionItem{Id: "q-1-2", Question: "第二个问题", Kind: events.QuestionKindText}
		got := formatAnswers([]events.QuestionItem{q1, q2}, map[string]events.QuestionAnswer{
			"q-1-1": {QuestionId: "q-1-1", Answer: "A"},
			"q-1-2": {QuestionId: "q-1-2", Answer: "随便写写"},
		})
		if !strings.HasPrefix(got, "User answers:\n- 用哪个方案？ → A\n- 第二个问题 → 随便写写\n{") {
			t.Fatalf("人类可读部分变了: %s", got)
		}
	})

	t.Run("机器行超 512B → omitted", func(t *testing.T) {
		big := strings.Repeat("大", events.MaxQuestionPayloadBytes) // 3 字节/字，必超
		got := formatAnswers([]events.QuestionItem{q1}, map[string]events.QuestionAnswer{
			"q-1-1": {QuestionId: "q-1-1", Answer: big},
		})
		if !strings.HasPrefix(got, "User answer: "+big) {
			t.Fatal("人类可读部分不能被省略影响")
		}
		if !strings.HasSuffix(got, "\n(structured payload omitted: too large)") {
			t.Fatalf("超限必须写明 omitted: %s", got[len(got)-120:])
		}
		if strings.Contains(got, `"answers"`) {
			t.Fatal("超限时不得给出被截断的 JSON")
		}
	})

	t.Run("Value 里的空白被压掉", func(t *testing.T) {
		got := formatAnswers([]events.QuestionItem{q1}, map[string]events.QuestionAnswer{
			"q-1-1": {QuestionId: "q-1-1", Value: json.RawMessage("{\n  \"option\": \"b\"\n}")},
		})
		if !strings.HasSuffix(got, `"value":{"option":"b"}}]}`) {
			t.Fatalf("机器行应是紧凑 JSON: %s", got)
		}
	})

	t.Run("旧事件无 kind 按 choice", func(t *testing.T) {
		legacy := events.QuestionItem{Id: "q-1-1", Question: "用哪个方案？"}
		got := formatAnswers([]events.QuestionItem{legacy}, map[string]events.QuestionAnswer{
			"q-1-1": {QuestionId: "q-1-1", Answer: "A"},
		})
		if !strings.Contains(got, `"kind":"choice"`) {
			t.Fatalf("缺省 kind 应写 choice（§9）: %s", got)
		}
	})
}

// TestKindEventRoundTrip 事件是**公开契约**（AGENTS.md）：kind/spec/value 必须能过
// JSON 往返（checkpoint 回放走的就是这条路），而旧日志（没有这三个字段）仍要能读。
func TestKindEventRoundTrip(t *testing.T) {
	ev := &events.AskUserQuestion{
		Id: "q-1", EventType: events.AskUserQuestionType,
		Questions: []events.QuestionItem{{
			Id: "q-1-1", Question: "用哪个？", Kind: events.QuestionKindChoice,
			Spec:    json.RawMessage(`{"options":[{"id":"a","label":"A"},{"id":"b","label":"B"}],"default":"a"}`),
			Options: []events.QuestionOption{{Label: "A"}, {Label: "B"}},
		}},
	}
	raw, err := json.Marshal(ev)
	if err != nil {
		t.Fatal(err)
	}
	var back events.AskUserQuestion
	if err := json.Unmarshal(raw, &back); err != nil {
		t.Fatalf("回放解析失败: %v\n%s", err, raw)
	}
	got := back.Questions[0]
	if got.Kind != events.QuestionKindChoice || len(got.Spec) == 0 {
		t.Fatalf("kind/spec 没过 JSON 往返: %+v", got)
	}
	if string(got.Spec) != string(ev.Questions[0].Spec) {
		t.Fatalf("spec 字节变了: %s", got.Spec)
	}

	// 旧事件（v1）：没有 kind/spec，也没有 value —— 解析后必须是零值，不得凭空补默认。
	var legacy events.AskUserQuestion
	if err := json.Unmarshal([]byte(`{"id":"q-0","questions":[{"id":"q-0-1","question":"用哪个？","options":["A","B"]}],"event_type":"ask_user_question"}`), &legacy); err != nil {
		t.Fatal(err)
	}
	if legacy.Questions[0].Kind != "" || len(legacy.Questions[0].Spec) != 0 {
		t.Fatalf("旧事件不该长出 kind/spec: %+v", legacy.Questions[0])
	}

	// 回答：Value 与 Answer 并存、旧形状只有 answer
	var ans events.QuestionAnswer
	if err := json.Unmarshal([]byte(`{"question_id":"q-1-1","answer":"方案 B","value":{"option":"b"}}`), &ans); err != nil {
		t.Fatal(err)
	}
	if ans.Answer != "方案 B" || string(ans.Value) != `{"option":"b"}` {
		t.Fatalf("answer/value 没有并存: %+v", ans)
	}
	var legacyAns events.QuestionAnswer
	if err := json.Unmarshal([]byte(`{"question_id":"q-1-1","answer":"方案 B"}`), &legacyAns); err != nil {
		t.Fatal(err)
	}
	if legacyAns.Value != nil {
		t.Fatalf("旧回答不该有 value: %+v", legacyAns)
	}
}

// TestAskUserSchemaQuestionMaxLength：JSON Schema 的 question 属性必须显式带
// maxLength = events.MaxQuestionChars。运行期校验会拒 121 字（CodeQuestionTooLong），
// 但模型在调用前只能从 schema 看见硬约束（tools/base.go 的 maxLength 约定）。
func TestAskUserSchemaQuestionMaxLength(t *testing.T) {
	tool := NewTool(nil)
	params, ok := tool.Parameters().(map[string]any)
	if !ok {
		t.Fatalf("Parameters() = %T，期望 map[string]any", tool.Parameters())
	}
	props, _ := params["properties"].(map[string]any)
	questions, _ := props["questions"].(map[string]any)
	items, _ := questions["items"].(map[string]any)
	itemProps, _ := items["properties"].(map[string]any)
	q, _ := itemProps["question"].(map[string]any)
	if q == nil {
		t.Fatal("schema 里找不到 questions.items.properties.question")
	}
	if got, _ := q["type"].(string); got != "string" {
		t.Fatalf("question.type = %v，期望 string", q["type"])
	}
	if got, ok := q["maxLength"].(int); !ok || got != events.MaxQuestionChars {
		t.Fatalf("question.maxLength = %v (%T)，期望 %d", q["maxLength"], q["maxLength"], events.MaxQuestionChars)
	}
	if desc, _ := q["description"].(string); desc == "" {
		t.Fatal("question.description 不能为空（schema 巡检要求每个属性都有说明）")
	}
	// questions 数组上限保持原样（顺手钉住不被误改）。
	if got, ok := questions["maxItems"].(int); !ok || got != events.MaxQuestionsPerBatch {
		t.Fatalf("questions.maxItems = %v (%T)，期望 %d", questions["maxItems"], questions["maxItems"], events.MaxQuestionsPerBatch)
	}
}
