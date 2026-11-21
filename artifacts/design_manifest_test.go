package artifacts

// design_manifest_test.go —— Design 结构约定（D3-A Slice 1，实施计划 §4）。
//
// 三处必须共用一个根（ArtifactRootFor）：闭包从哪递归、改稿能写哪些文件、哪些文件
// 该 stamp。各写一遍的后果不是编译错误，而是"能改但发布时被丢掉"这种半截语义。

import (
	"strings"
	"testing"
)

func TestArtifactRootFor(t *testing.T) {
	cases := []struct {
		name  string
		entry string
		typ   string
		want  string
	}{
		{"html 入口目录", "artifacts/report/index.html", TypeHTML, "artifacts/report"},
		{"html 子目录入口", "artifacts/report/pages/a.html", TypeHTML, "artifacts/report/pages"},
		{"工作区根入口", "index.html", TypeHTML, ""},
		{"design 画板", "artifacts/landing/boards/home.html", TypeDesign, "artifacts/landing"},
		{"design 嵌套画板", "artifacts/landing/boards/sub/x.html", TypeDesign, "artifacts/landing"},
		{"design 产物根入口", "artifacts/landing/index.html", TypeDesign, "artifacts/landing"},
		{"design 名字里带 boards 的目录", "artifacts/myboards/x.html", TypeDesign, "artifacts/myboards"},
		{"反斜杠归一化", `artifacts\landing\boards\home.html`, TypeDesign, "artifacts/landing"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := ArtifactRootFor(tc.entry, tc.typ); got != tc.want {
				t.Fatalf("ArtifactRootFor(%q, %q) = %q，want %q", tc.entry, tc.typ, got, tc.want)
			}
		})
	}
}

func TestBoardIDFor(t *testing.T) {
	cases := []struct {
		rel  string
		want string
		ok   bool
	}{
		{"artifacts/landing/boards/home.html", "home", true},
		{"boards/pricing-2.htm", "pricing-2", true},
		{"artifacts/landing/boards/Home.html", "", false},                            // 大写不合法（URL 会归一化成另一个名字）
		{"artifacts/landing/boards/sub/x.html", "", false},                           // 嵌套画板没有合法 id
		{"artifacts/landing/boards/app.css", "", false},                              // 不是文档
		{"artifacts/landing/index.html", "", false},                                  // 产物根入口不是画板
		{"artifacts/landing/boards/" + strings.Repeat("a", 40) + ".html", "", false}, // 超长
	}
	for _, tc := range cases {
		got, ok := BoardIDFor(tc.rel)
		if got != tc.want || ok != tc.ok {
			t.Fatalf("BoardIDFor(%q) = %q,%v，want %q,%v", tc.rel, got, ok, tc.want, tc.ok)
		}
	}
}

func TestBoardsFromFilesSortsAndSkipsNonBoards(t *testing.T) {
	files := map[string]string{
		"artifacts/landing/index.html":            "h1",
		"artifacts/landing/design.json":           "h2",
		"artifacts/landing/boards/pricing.html":   "h3",
		"artifacts/landing/boards/home.html":      "h4",
		"artifacts/landing/boards/assets/app.css": "h5",
		"artifacts/landing/boards/nested/x.html":  "h6",
	}
	boards := BoardsFromFiles(files)
	if len(boards) != 2 {
		t.Fatalf("画板列表 = %+v，want home+pricing", boards)
	}
	if boards[0].ID != "home" || boards[1].ID != "pricing" {
		t.Fatalf("顺序必须是 (Order, ID) 稳定序: %+v", boards)
	}
	if boards[0].Entry != "artifacts/landing/boards/home.html" {
		t.Fatalf("Entry 必须是工作区相对路径: %+v", boards[0])
	}
}

// TestMergeDesignManifest 文件是事实、design.json 只是标注。
func TestMergeDesignManifest(t *testing.T) {
	derived := BoardsFromFiles(map[string]string{
		"artifacts/landing/boards/home.html":    "h1",
		"artifacts/landing/boards/pricing.html": "h2",
		"artifacts/landing/boards/extra.html":   "h3",
	})
	m := DesignManifest{
		Schema:       1,
		DefaultBoard: "pricing",
		Boards: []Board{
			{ID: "pricing", Title: "Pricing", Order: 1, Size: &BoardSize{W: 1440, H: 900}},
			{ID: "home", Title: "Home", Order: 2},
			{ID: "ghost", Title: "Gone", Order: 0}, // 清单里有、文件里没有 → 丢掉
			{ID: "home", Title: "Dup", Order: 3},   // 重复 id → 先到先得
		},
	}
	got := MergeDesignManifest(derived, m)
	if len(got) != 3 {
		t.Fatalf("合并结果 = %+v，want 3 块（ghost 丢掉、extra 保留）", got)
	}
	byID := map[string]Board{}
	for _, b := range got {
		byID[b.ID] = b
	}
	if byID["pricing"].Title != "Pricing" || byID["pricing"].Order != 1 || byID["pricing"].Size == nil {
		t.Fatalf("标注没有合并进去: %+v", byID["pricing"])
	}
	if byID["home"].Title != "Home" || byID["home"].Order != 2 {
		t.Fatalf("重复 id 应取第一条: %+v", byID["home"])
	}
	if byID["extra"].Title != "" {
		t.Fatalf("清单里没有的画板要保留（标题留空）: %+v", byID["extra"])
	}
	// 排序按 Order：pricing(1) → home(2) → extra(0)？Order=0 排最前。
	if got[0].ID != "extra" {
		t.Fatalf("Order=0 应排最前: %+v", got)
	}
}

func TestParseDesignManifest(t *testing.T) {
	m, err := ParseDesignManifest([]byte(`{"schema":1,"default_board":"home","boards":[{"id":"home","title":"Home"}]}`))
	if err != nil {
		t.Fatal(err)
	}
	if m.DefaultBoard != "home" || len(m.Boards) != 1 || m.Boards[0].Title != "Home" {
		t.Fatalf("解析结果不对: %+v", m)
	}
	if _, err := ParseDesignManifest([]byte(`{"schema":99}`)); err == nil {
		t.Fatal("更新 schema 的 design.json 必须拒绝（按 v1 读会丢字段）")
	}
	if _, err := ParseDesignManifest([]byte(`{`)); err == nil {
		t.Fatal("坏 JSON 必须报错")
	}
}

// TestValidBoardID 格式是 URL 段契约，不是审美。
func TestValidBoardID(t *testing.T) {
	for _, id := range []string{"home", "pricing-2", "a", strings.Repeat("a", 32)} {
		if !ValidBoardID(id) {
			t.Fatalf("%q 应是合法 boardId", id)
		}
	}
	for _, id := range []string{"", "Home", "a b", "a_b", "../x", strings.Repeat("a", 33), "中文"} {
		if ValidBoardID(id) {
			t.Fatalf("%q 不该是合法 boardId", id)
		}
	}
}

func TestRelUnderRoot(t *testing.T) {
	if !RelUnderRoot("artifacts/landing/boards/home.html", "artifacts/landing") {
		t.Fatal("子路径必须在根之下")
	}
	if RelUnderRoot("artifacts/landing-x/index.html", "artifacts/landing") {
		t.Fatal("前缀相同但不是子目录（landing-x）必须被拒")
	}
	if RelUnderRoot("artifacts/landing", "artifacts/landing") {
		t.Fatal("根自己不是产物里的文件")
	}
	if !RelUnderRoot("anything", "") {
		t.Fatal("空根 = 工作区根，一切都算在下面")
	}
}
