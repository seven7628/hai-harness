package main

import (
	"testing"

	"github.com/seven7628/hai-harness/core"
)

func TestTitleTextFromUserInput(t *testing.T) {
	cases := []struct {
		name string
		raw  string
		want string
	}{
		{name: "普通文本原样", raw: "  帮我看下日志  ", want: "帮我看下日志"},
		{
			name: "引用+评论+正文 → 取正文",
			raw:  "<quote source=\"对话选中\">\n原文段落\n</quote>\n<comment>\n改短一点\n</comment>\n\n帮我看下\n还有第二行",
			want: "帮我看下\n还有第二行",
		},
		{
			name: "只有引用+评论 → 取评论（用户意图）",
			raw:  "<quote source=\"终端\">\ngo-code|main ⇒\n</quote>\n<comment>\n把提示符改成彩色\n</comment>",
			want: "把提示符改成彩色",
		},
		{
			name: "只有引用 → 取引用正文",
			raw:  "<quote source=\"对话选中\">\n第一行引用\n第二行\n</quote>",
			want: "第一行引用\n第二行",
		},
		{
			name: "多引用：评论优先于引用内容",
			raw:  "<quote source=\"a\">\n甲\n</quote>\n<quote source=\"b\">\n乙\n</quote>\n<comment>\n只评了第一条？不，这条跟在乙后面\n</comment>",
			want: "只评了第一条？不，这条跟在乙后面",
		},
		{
			name: "转义的闭合标签还原",
			raw:  "<quote source=\"x\">\n第一行 \\</quote> 不是结尾\n</quote>\n\n正文",
			want: "正文",
		},
		{
			name: "不完整引用块当普通正文（不吞）",
			raw:  "<quote source=\"x\">\n没闭合",
			want: "<quote source=\"x\">\n没闭合",
		},
		{
			name: "引用不在开头不解析",
			raw:  "先说一句\n<quote source=\"x\">\n内容\n</quote>",
			want: "先说一句\n<quote source=\"x\">\n内容\n</quote>",
		},
		{name: "全空返回空", raw: "   ", want: ""},
	}
	for _, tc := range cases {
		if got := titleTextFromUserInput(tc.raw); got != tc.want {
			t.Errorf("%s: got %q, want %q", tc.name, got, tc.want)
		}
	}
}

func TestFirstUserTextStripsQuoteMarkup(t *testing.T) {
	raw := "<quote source=\"对话选中\">\n选中的一段\n</quote>\n<comment>\n改一下\n</comment>"
	if got := firstTextOf([]core.Content{{Type: core.ContentTypeText, Content: raw}}); got != "改一下" {
		t.Fatalf("firstTextOf = %q, want 改一下", got)
	}
}
