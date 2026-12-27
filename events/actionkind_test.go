package events

// 动作消息的 kind 闭集（S3 新增 `block`）—— 与 TS `widgetSpec.ts` 的 `ACTION_KINDS` 同源。
//
// 为什么这条要有测试：`kind` 是动作消息里**决定 data 该怎么读**的那一半。词表一旦两端
// 分叉，症状不是报错而是「消息发出去了，消费方按错的语义解释它」—— 例如把块树的
// `{"level":3}` 当成 `text` 的 `{text:…}`，或者在块树动作上套用 choice 的「已选择」文案。
// 协议 §7 是公开契约，所以这里钉三件事：闭集内容、闭集是**加法**（既有 5 个组件 kind 不变）、
// 以及 `block` **不是**组件 kind（`{kind:"block"}` 作为组件声明必须继续被拒）。

import (
	"strings"
	"testing"
)

func TestActionKinds(t *testing.T) {
	// ① 闭集内容与顺序（文档 §7 的写法；两端同值）。
	want := "choice, multi, confirm, form, text, block, widget"
	if ActionKindNames != want {
		t.Fatalf("ActionKindNames = %q，want %q（协议 §7 的闭集，改动是公开契约变更）", ActionKindNames, want)
	}

	// ② 闭集的**加法**性质：既有的 5 个组件 kind 一个不少，block / widget 在里面。
	for _, k := range []string{
		QuestionKindChoice, QuestionKindMulti, QuestionKindConfirm, QuestionKindForm, QuestionKindText, BlockActionKind, LiveWidgetActionKind,
	} {
		if !IsActionKind(k) {
			t.Errorf("IsActionKind(%q) = false，want true", k)
		}
	}

	// ③ 未知名一律拒（形状以外的字符串不是「以后可能用」——是打错字）。
	for _, k := range []string{"", "submit", "Block", "slide", "block ", " choice"} {
		if IsActionKind(k) {
			t.Errorf("IsActionKind(%q) = true，want false（未知名会让消费方按错的语义读 data）", k)
		}
	}

	// ④ `block` 不是组件 kind：两条词表**故意**分开（`block` 没有 question/spec，混进
	// QuestionKindNames 会让 `{"kind":"block","question":…}` 通过组件校验然后画成空白）。
	if IsQuestionKind(BlockActionKind) {
		t.Fatalf("block 不能进组件 kind 闭集（IsQuestionKind(block) = true）")
	}
	if strings.Contains(QuestionKindNames, BlockActionKind) {
		t.Fatalf("QuestionKindNames 里出现了 block：%q", QuestionKindNames)
	}
}
