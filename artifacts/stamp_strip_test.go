package artifacts

// stamp_strip_test.go —— 去 stamp 的两种形态（D3-A Slice 1，实施计划 §3）。
//
// 为什么需要**两种**：
//   - StripStampedAttrs 走 tokenizer、会规范化属性（引号统一、属性名小写）。它只用于
//     `<dom>` 展示 —— 模型读到的是"源码形态"，不是"发往浏览器的副本"；
//   - StripStampedBytes 字节保真（只删属性那一段）。design-apply 的纪律 2 要求
//     "磁盘 == 基线"，用规范化版本做基线的话 `class=hero` 会变成 `class="hero"`，
//     每一块画板都会 VERSION_CONFLICT。
//
// 两种形态的共同契约：**只删 data-nid**，其它属性/文本/注释一个字节都不动。

import (
	"strings"
	"testing"
)

func TestStripStampedAttrs(t *testing.T) {
	src := `<div class="hero" data-nid="n_abc123" id="top"><span data-src="x:1:2">a &amp; b</span><!-- data-nid="n_x" --></div>`
	got := StripStampedAttrs(src)
	want := `<div class="hero" id="top"><span data-src="x:1:2">a &amp; b</span><!-- data-nid="n_x" --></div>`
	if got != want {
		t.Fatalf("只该去掉 data-nid，其余一字不动:\n got=%s\nwant=%s", got, want)
	}
	// script 正文里的同名字符串不能被当成属性删掉。
	js := `<script>var s = '<div data-nid="n_abc123">';</script>`
	if StripStampedAttrs(js) != js {
		t.Fatalf("script 正文被改动了: %s", StripStampedAttrs(js))
	}
	// 自闭合标签去掉属性后仍是合法自闭合。
	if got := StripStampedAttrs(`<img src="a.png" data-nid="n_abc123" />`); got != `<img src="a.png" />` {
		t.Fatalf("自闭合标签处理错了: %s", got)
	}
	// 合起来的版本一次剥两个（stamp 版本的 <dom> 用）。
	both := StripInjectedAndStampedAttrs(`<h1 data-src="a:1:1" data-nid="n_abc123">hi</h1>`)
	if both != `<h1>hi</h1>` {
		t.Fatalf("data-src 与 data-nid 必须一次剥掉: %s", both)
	}
	// StripInjectedAttrs 的语义没变（只去 data-src，data-nid 原样）。
	if got := StripInjectedAttrs(`<h1 data-src="a:1:1" data-nid="n_abc123">hi</h1>`); got != `<h1 data-nid="n_abc123">hi</h1>` {
		t.Fatalf("StripInjectedAttrs 的语义被改了: %s", got)
	}
}

func TestStripStampedBytes(t *testing.T) {
	cases := []struct{ name, in, want string }{
		{
			name: "双引号（stamping 写的那种）",
			in:   `<div class="hero" data-nid="n_abc123" id=top>hi</div>`,
			want: `<div class="hero" id=top>hi</div>`,
		},
		{
			name: "无引号属性值",
			in:   `<div data-nid=n_abc123 class=hero>hi</div>`,
			want: `<div class=hero>hi</div>`,
		},
		{
			name: "单引号 + 属性在中间",
			in:   `<div class=hero data-nid='n_abc123' id="x">hi</div>`,
			want: `<div class=hero id="x">hi</div>`,
		},
		{
			name: "自闭合标签（斜杠与末尾空白保留）",
			in:   `<img src="a.png" data-nid="n_abc123" />`,
			want: `<img src="a.png" />`,
		},
		{
			name: "没有该属性 → 逐字节不变（含不规范引号）",
			in:   `<div CLASS=Hero  data-x='1'>a &amp; b</div>`,
			want: `<div CLASS=Hero  data-x='1'>a &amp; b</div>`,
		},
		{
			name: "注释/脚本里的字符串不动",
			in:   `<script>var s='<p data-nid="n_abc123">';</script><!-- data-nid="n_q" -->`,
			want: `<script>var s='<p data-nid="n_abc123">';</script><!-- data-nid="n_q" -->`,
		},
		{
			name: "多行标签只删属性、不合并空白",
			in:   "<div\n  class=\"hero\"\n  data-nid=\"n_abc123\"\n>hi</div>",
			want: "<div\n  class=\"hero\"\n>hi</div>",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := string(StripStampedBytes([]byte(tc.in))); got != tc.want {
				t.Fatalf("StripStampedBytes:\n got=%q\nwant=%q", got, tc.want)
			}
		})
	}
}

// TestStripStampedBytesRoundTripsStamp 去 stamp 必须能把 stamped 字节**逐字节**还原成
// 源码 —— 这是 design-apply 的基线判据（磁盘 == StripStampedBytes(blob)）。
func TestStripStampedBytesRoundTripsStamp(t *testing.T) {
	src := `<!DOCTYPE html>
<html>
<head><meta charset=utf-8><title>x</title></head>
<body>
  <div class=hero>
    <h1 title="a>b">Hello &amp; co</h1>
    <p>world</p>
  </div>
  <br/>
  <img src=x />
</body>
</html>
`
	reg := NewNIDRegistry()
	stamped, info, err := StampFiles(map[string][]byte{"boards/home.html": []byte(src)}, stampRoot, reg, 1, StampOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if info.Allocated == 0 {
		t.Fatal("夹具没有触发 stamping")
	}
	got := string(StripStampedBytes(stamped["boards/home.html"]))
	if got != src {
		t.Fatalf("去 stamp 没能逐字节还原源码:\n got=%q\nwant=%q", got, src)
	}
	// 行数也不能变（窗口行号直接依赖它）。
	if strings.Count(got, "\n") != strings.Count(src, "\n") {
		t.Fatal("去 stamp 改变了行数")
	}
}
