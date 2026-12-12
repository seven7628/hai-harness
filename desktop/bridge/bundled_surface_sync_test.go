// bundled_surface_sync_test.go —— 随包插件分发（2026-12）。
//
// 五条行为各有一组钉子（都是用户能撞到的形态）：
//  1. 没装过 → 装上，index 标记 builtin；重复启动幂等（不重写、不重复）。
//  2. 随包内容变了 → 升级，但**保留用户关掉的 enabled**（升级不能偷偷打开）。
//  3. 用户自己的同 id 插件 / dev 热加载 → 一律不动（用户赢）。
//  4. 卸载内置插件 → 墓碑生效：同版本不复活；随包 version 变高才装回来。
//  5. 装上了但墓碑还在（上次卸载失败/写墓碑没删）→ 同步顺手清掉陈旧墓碑。
//
// 全部从生产入口进：testSurfaceStore（临时 HOME → appDataDir → newSurfaceStore("")）
// + syncBuiltinSurfaces（main.go 启动调用的同一个函数）。
package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// writeBuiltinPlugin 在集合目录里造一个最小合法面板插件（子目录名不必等于 id，
// 与真实布局一致：Resources/builtin-surfaces/context-insights/）。
func writeBuiltinPlugin(t *testing.T, collection, name, id, version, panel string) string {
	t.Helper()
	dir := filepath.Join(collection, name)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatalf("建插件目录: %v", err)
	}
	m := map[string]any{
		"id":      id,
		"name":    map[string]any{"zh": "内置看板", "en": "Builtin board"},
		"version": version,
		"api":     1,
		"kind":    "plugin:" + id,
		"entry":   "panel.js",
	}
	raw, err := json.MarshalIndent(m, "", "  ")
	if err != nil {
		t.Fatalf("manifest: %v", err)
	}
	if err := os.WriteFile(filepath.Join(dir, "surface.json"), raw, 0o600); err != nil {
		t.Fatalf("写 surface.json: %v", err)
	}
	if err := os.WriteFile(filepath.Join(dir, "panel.js"), []byte(panel), 0o600); err != nil {
		t.Fatalf("写 panel.js: %v", err)
	}
	return dir
}

func findSurfaceEntry(t *testing.T, st *surfaceStore, id string) (surfaceEntry, bool) {
	t.Helper()
	list := st.List(false)
	if list.Status != surfaceApplied {
		t.Fatalf("List 状态 = %q（%s）", list.Status, list.Reason)
	}
	for _, it := range list.Items {
		if it.ID == id {
			return it, true
		}
	}
	return surfaceEntry{}, false
}

func TestBuiltinSurfaceSyncInstallsAndIsIdempotent(t *testing.T) {
	st, _ := testSurfaceStore(t)
	collection := t.TempDir()
	writeBuiltinPlugin(t, collection, "context-insights", "context-insights", "0.2.0", "console.log('v1')")

	changed, err := syncBuiltinSurfaces(st, collection)
	if err != nil {
		t.Fatalf("首次同步: %v", err)
	}
	if len(changed) != 1 || changed[0] != "context-insights" {
		t.Fatalf("changed = %v，want [context-insights]", changed)
	}
	it, ok := findSurfaceEntry(t, st, "context-insights")
	if !ok {
		t.Fatal("插件没有装进 index")
	}
	if !it.Builtin {
		// 「是不是内置」是卸载墓碑与「用户自己的同 id 插件」两条判据的前提。
		t.Fatal("内置插件的 index 记录必须带 builtin=true")
	}
	if !it.Enabled {
		t.Fatal("首次随包安装应当启用")
	}
	if it.Version != "0.2.0" {
		t.Fatalf("version = %q，want 0.2.0", it.Version)
	}

	// 第二次启动：同内容 → 什么都不做（不重写 index，也不重复 install）。
	before := it.InstalledAt
	changed, err = syncBuiltinSurfaces(st, collection)
	if err != nil {
		t.Fatalf("第二次同步: %v", err)
	}
	if len(changed) != 0 {
		t.Fatalf("内容没变却报告了变更：%v", changed)
	}
	after, _ := findSurfaceEntry(t, st, "context-insights")
	if after.InstalledAt != before || after.Hash != it.Hash {
		t.Fatalf("幂等同步改动了记录：before=%+v after=%+v", it, after)
	}
	if n := len(st.List(false).Items); n != 1 {
		t.Fatalf("index 条数 = %d，want 1", n)
	}
}

func TestBuiltinSurfaceSyncUpgradesKeepingDisabled(t *testing.T) {
	st, _ := testSurfaceStore(t)
	collection := t.TempDir()
	dir := writeBuiltinPlugin(t, collection, "insights", "insights", "0.2.0", "console.log('v1')")
	if changed, err := syncBuiltinSurfaces(st, collection); err != nil || len(changed) != 1 {
		t.Fatalf("首次同步 changed=%v err=%v", changed, err)
	}
	if rec := st.SetEnabled("insights", false); rec.Status != surfaceApplied {
		t.Fatalf("停用失败：%+v", rec)
	}

	// 随包升级：同目录、新内容 + 新 version。
	writeBuiltinPlugin(t, collection, "insights", "insights", "0.3.0", "console.log('v2')")
	changed, err := syncBuiltinSurfaces(st, collection)
	if err != nil {
		t.Fatalf("升级同步: %v", err)
	}
	if len(changed) != 1 {
		t.Fatalf("升级没有报告变更：%v", changed)
	}
	it, _ := findSurfaceEntry(t, st, "insights")
	if it.Version != "0.3.0" {
		t.Fatalf("version 没升级：%q", it.Version)
	}
	if it.Enabled {
		t.Fatal("随包升级把用户关掉的插件又打开了（enabled 必须保留）")
	}
	if !it.Builtin {
		t.Fatal("升级后丢了 builtin 标记")
	}
	body, err := os.ReadFile(filepath.Join(dir, "panel.js"))
	if err != nil || !strings.Contains(string(body), "v2") {
		t.Fatalf("源目录内容不对：%q err=%v", body, err)
	}
}

func TestBuiltinSurfaceSyncNeverOverwritesUserCopyOrDev(t *testing.T) {
	st, _ := testSurfaceStore(t)

	// 用户从自己的目录装了同 id 的插件（不同内容、Builtin=false）。
	userDir := surfaceFixture(t, "mine", "9.9.9", "console.log('user copy')")
	if rec := st.Install(userDir, true); rec.Status != surfaceApplied {
		t.Fatalf("用户安装失败：%+v", rec)
	}
	userEntry, _ := findSurfaceEntry(t, st, "mine")

	collection := t.TempDir()
	writeBuiltinPlugin(t, collection, "mine", "mine", "0.1.0", "console.log('bundled copy')")
	changed, err := syncBuiltinSurfaces(st, collection)
	if err != nil {
		t.Fatalf("同步: %v", err)
	}
	if len(changed) != 0 {
		t.Fatalf("随包同步动了用户自己的插件：%v", changed)
	}
	after, _ := findSurfaceEntry(t, st, "mine")
	if after.Hash != userEntry.Hash || after.Builtin {
		t.Fatalf("用户副本被覆盖：before=%+v after=%+v", userEntry, after)
	}

	// dev 热加载安装：同样不动（软链是用户的显式选择）。
	devDir := surfaceFixture(t, "hot", "0.1.0", "console.log('dev')")
	if rec := st.InstallDev(devDir, true, true); rec.Status != surfaceApplied {
		t.Fatalf("dev 安装失败：%+v", rec)
	}
	writeBuiltinPlugin(t, collection, "hot", "hot", "0.2.0", "console.log('bundled hot')")
	changed, err = syncBuiltinSurfaces(st, collection)
	if err != nil {
		t.Fatalf("同步: %v", err)
	}
	if len(changed) != 0 {
		t.Fatalf("随包同步动了 dev 安装：%v", changed)
	}
	hot, _ := findSurfaceEntry(t, st, "hot")
	if !hot.Dev {
		t.Fatal("dev 安装被改成了拷贝安装")
	}
}

func TestBuiltinSurfaceSyncTombstoneRespectsUninstall(t *testing.T) {
	st, root := testSurfaceStore(t)
	collection := t.TempDir()
	writeBuiltinPlugin(t, collection, "insights", "insights", "0.2.0", "console.log('v1')")
	if changed, err := syncBuiltinSurfaces(st, collection); err != nil || len(changed) != 1 {
		t.Fatalf("首次同步 changed=%v err=%v", changed, err)
	}

	// 用户卸载：index 去条目 + 墓碑落盘（目录进 .trash，不删）。
	if rec := st.Remove("insights"); rec.Status != surfaceApplied {
		t.Fatalf("卸载失败：%+v", rec)
	}
	if _, ok := findSurfaceEntry(t, st, "insights"); ok {
		t.Fatal("卸载后 index 里还有记录")
	}
	tomb, err := os.ReadFile(filepath.Join(root, surfaceBuiltinRemovedName))
	if err != nil {
		t.Fatalf("内置插件卸载必须写墓碑：%v", err)
	}
	if !strings.Contains(string(tomb), `"insights"`) || !strings.Contains(string(tomb), `"0.2.0"`) {
		t.Fatalf("墓碑内容不对：%s", tomb)
	}

	// 同版本再启动：不复活。
	changed, err := syncBuiltinSurfaces(st, collection)
	if err != nil {
		t.Fatalf("卸载后同步: %v", err)
	}
	if len(changed) != 0 {
		t.Fatalf("卸载过的内置插件被复活了：%v", changed)
	}
	if _, ok := findSurfaceEntry(t, st, "insights"); ok {
		t.Fatal("同版本同步不应装回卸载过的插件")
	}

	// 随包 version 变高（新内容）→ 装回来，墓碑作废。
	writeBuiltinPlugin(t, collection, "insights", "insights", "0.3.0", "console.log('v2')")
	changed, err = syncBuiltinSurfaces(st, collection)
	if err != nil {
		t.Fatalf("升级同步: %v", err)
	}
	if len(changed) != 1 {
		t.Fatalf("随包新版本应装回：%v", changed)
	}
	it, ok := findSurfaceEntry(t, st, "insights")
	if !ok || !it.Builtin || it.Version != "0.3.0" {
		t.Fatalf("装回后的记录不对：%+v ok=%v", it, ok)
	}
	if _, err := os.Stat(filepath.Join(root, surfaceBuiltinRemovedName)); err == nil {
		body, _ := os.ReadFile(filepath.Join(root, surfaceBuiltinRemovedName))
		if strings.Contains(string(body), `"insights"`) {
			t.Fatalf("重装成功后墓碑应清掉：%s", body)
		}
	}
}

func TestBuiltinSurfaceSyncClearsStaleTombstoneWhenInstalled(t *testing.T) {
	st, root := testSurfaceStore(t)
	collection := t.TempDir()
	writeBuiltinPlugin(t, collection, "insights", "insights", "0.2.0", "console.log('v1')")
	if changed, err := syncBuiltinSurfaces(st, collection); err != nil || len(changed) != 1 {
		t.Fatalf("首次同步 changed=%v err=%v", changed, err)
	}
	// 模拟「卸载写到墓碑、但目录/记录还在」（上一次 remove 中途失败）：
	it, _ := findSurfaceEntry(t, st, "insights")
	if err := st.recordBuiltinRemoved(it); err != nil {
		t.Fatalf("写墓碑: %v", err)
	}

	if changed, err := syncBuiltinSurfaces(st, collection); err != nil {
		t.Fatalf("同步: %v", err)
	} else if len(changed) != 0 {
		t.Fatalf("内容没变不该报变更：%v", changed)
	}
	if _, ok := findSurfaceEntry(t, st, "insights"); !ok {
		t.Fatal("插件不该因为陈旧墓碑被卸载")
	}
	body, err := os.ReadFile(filepath.Join(root, surfaceBuiltinRemovedName))
	if err != nil {
		t.Fatalf("读墓碑: %v", err)
	}
	if strings.Contains(string(body), `"insights"`) {
		t.Fatalf("已安装的内置插件不该留着墓碑：%s", body)
	}
}

func TestBuiltinSurfaceSyncAdoptsLegacyTemplateInstall(t *testing.T) {
	st, _ := testSurfaceStore(t)
	// 假仓库布局：<root>/desktop/vendor/builtin-surfaces（随包集合）+ <root>/templates（旧模板路径）。
	repo := t.TempDir()
	collection := filepath.Join(repo, "desktop", "vendor", "builtin-surfaces")
	legacy := filepath.Join(repo, "templates", "insights")
	if err := os.MkdirAll(legacy, 0o700); err != nil {
		t.Fatalf("建旧模板目录: %v", err)
	}
	// 旧模板 = 0.1.0 的内容（用户 2026-11 照文档装的那一份）。
	if err := os.WriteFile(filepath.Join(legacy, "surface.json"), []byte(`{"id":"insights","name":{"zh":"看板"},"version":"0.1.0","api":1,"kind":"plugin:insights","entry":"panel.js"}`), 0o600); err != nil {
		t.Fatalf("写旧 manifest: %v", err)
	}
	if err := os.WriteFile(filepath.Join(legacy, "panel.js"), []byte("console.log('old')"), 0o600); err != nil {
		t.Fatalf("写旧 panel: %v", err)
	}
	if rec := st.Install(legacy, true); rec.Status != surfaceApplied {
		t.Fatalf("历史安装失败：%+v", rec)
	}
	old, _ := findSurfaceEntry(t, st, "insights")
	if old.Builtin {
		t.Fatal("历史手动安装不该带 builtin 标记")
	}

	// 随包集合里的新版：同步要把这条记录认领成内置并升级。
	writeBuiltinPlugin(t, collection, "insights", "insights", "0.2.0", "console.log('new')")
	changed, err := syncBuiltinSurfaces(st, collection)
	if err != nil {
		t.Fatalf("同步: %v", err)
	}
	if len(changed) != 1 || changed[0] != "insights" {
		t.Fatalf("旧模板安装没有被认领升级：%v", changed)
	}
	it, _ := findSurfaceEntry(t, st, "insights")
	if !it.Builtin || it.Version != "0.2.0" {
		t.Fatalf("认领后的记录不对：%+v", it)
	}
	if it.Source == legacy {
		t.Fatalf("升级后 Source 仍指向旧模板：%q", it.Source)
	}
}

// 2026-12 的真实事故：插件从 templates/ 搬进 vendor/builtin-surfaces 后，老的 dev 软链
// 悬空（右栏显示「插件缺失或没有加载」的墓碑标签），而「dev 安装一律不动」的同步不会修它。
func TestBuiltinSurfaceSyncRepairsBrokenLegacyDev(t *testing.T) {
	st, root := testSurfaceStore(t)
	repo := t.TempDir()
	collection := filepath.Join(repo, "desktop", "vendor", "builtin-surfaces")
	legacy := filepath.Join(repo, "templates", "insights")
	if err := os.MkdirAll(legacy, 0o700); err != nil {
		t.Fatalf("建旧模板目录: %v", err)
	}
	if err := os.WriteFile(filepath.Join(legacy, "surface.json"), []byte(`{"id":"insights","name":{"zh":"看板"},"version":"0.1.0","api":1,"kind":"plugin:insights","entry":"panel.js"}`), 0o600); err != nil {
		t.Fatalf("写旧 manifest: %v", err)
	}
	if err := os.WriteFile(filepath.Join(legacy, "panel.js"), []byte("console.log('old')"), 0o600); err != nil {
		t.Fatalf("写旧 panel: %v", err)
	}
	if rec := st.InstallDev(legacy, true, true); rec.Status != surfaceApplied {
		t.Fatalf("dev 安装失败：%+v", rec)
	}
	if fi, err := os.Lstat(filepath.Join(root, "insights")); err != nil || fi.Mode()&os.ModeSymlink == 0 {
		t.Fatalf("dev 安装应当是软链：%v %v", fi, err)
	}

	// 源目录被搬走 → 软链悬空（哈希会变成空内容的哈希，这正是事故现场）。
	if err := os.RemoveAll(legacy); err != nil {
		t.Fatalf("删旧模板: %v", err)
	}
	before, _ := findSurfaceEntry(t, st, "insights")
	if !before.Dev {
		t.Fatal("前提不成立：记录应当是 dev")
	}

	// 随包集合里是同 id 的新版：同步要认领成随包拷贝，而不是继续跳过 dev。
	writeBuiltinPlugin(t, collection, "insights", "insights", "0.2.0", "console.log('new')")
	changed, err := syncBuiltinSurfaces(st, collection)
	if err != nil {
		t.Fatalf("同步: %v", err)
	}
	if len(changed) != 1 || changed[0] != "insights" {
		t.Fatalf("悬空 dev 软链没有被修好：%v", changed)
	}
	it, _ := findSurfaceEntry(t, st, "insights")
	if it.Dev {
		t.Fatal("修好之后不应再是 dev 软链")
	}
	if !it.Builtin || it.Version != "0.2.0" {
		t.Fatalf("认领后的记录不对：%+v", it)
	}
	if !surfaceManifestIntact(root, "insights") {
		t.Fatal("安装目录仍然不可读（墓碑不会被修好）")
	}
	if fi, err := os.Lstat(filepath.Join(root, "insights")); err != nil || fi.Mode()&os.ModeSymlink != 0 {
		t.Fatalf("悬空软链应当被替换成真实目录：%v %v", fi, err)
	}
}

// 记录在、目录被删：hash 相同也不能短路成 already_installed，否则右栏的墓碑永远修不好。
func TestBuiltinSurfaceSyncRepairsMissingInstallDir(t *testing.T) {
	st, root := testSurfaceStore(t)
	collection := t.TempDir()
	writeBuiltinPlugin(t, collection, "insights", "insights", "0.2.0", "console.log('v1')")
	if changed, err := syncBuiltinSurfaces(st, collection); err != nil || len(changed) != 1 {
		t.Fatalf("首次同步 changed=%v err=%v", changed, err)
	}
	if err := os.RemoveAll(filepath.Join(root, "insights")); err != nil {
		t.Fatalf("删安装目录: %v", err)
	}

	changed, err := syncBuiltinSurfaces(st, collection)
	if err != nil {
		t.Fatalf("修复同步: %v", err)
	}
	if len(changed) != 1 || changed[0] != "insights" {
		t.Fatalf("目录被删的内置插件没有被重装：%v", changed)
	}
	if !surfaceManifestIntact(root, "insights") {
		t.Fatal("重装后 manifest 仍不可读")
	}
	if it, _ := findSurfaceEntry(t, st, "insights"); !it.Builtin || !it.Enabled {
		t.Fatalf("重装后的记录不对：%+v", it)
	}
}

// 不是我们的 dev 安装、源又没了：保留记录（用户的选择），只报一条可见原因，不覆盖。
func TestBuiltinSurfaceSyncKeepsBrokenForeignDev(t *testing.T) {
	st, _ := testSurfaceStore(t)
	foreign := surfaceFixture(t, "mine", "0.1.0", "console.log('dev')")
	if rec := st.InstallDev(foreign, true, true); rec.Status != surfaceApplied {
		t.Fatalf("dev 安装失败：%+v", rec)
	}
	if err := os.RemoveAll(foreign); err != nil {
		t.Fatalf("删源目录: %v", err)
	}
	collection := t.TempDir()
	writeBuiltinPlugin(t, collection, "mine", "mine", "0.2.0", "console.log('bundled')")

	changed, err := syncBuiltinSurfaces(st, collection)
	if err == nil || !strings.Contains(err.Error(), "源目录不存在") {
		t.Fatalf("应当报一条可读原因（并有记录未覆盖），got err=%v", err)
	}
	if len(changed) != 0 {
		t.Fatalf("不该覆盖用户自己的 dev 记录：%v", changed)
	}
	it, ok := findSurfaceEntry(t, st, "mine")
	if !ok || !it.Dev || it.Builtin {
		t.Fatalf("记录被改动了：%+v ok=%v", it, ok)
	}
}

func TestBuiltinSurfaceSyncNoSourceIsNoop(t *testing.T) {
	st, _ := testSurfaceStore(t)
	if changed, err := syncBuiltinSurfaces(st, ""); err != nil || len(changed) != 0 {
		t.Fatalf("空源目录应静默跳过：changed=%v err=%v", changed, err)
	}
	if _, err := syncBuiltinSurfaces(st, filepath.Join(t.TempDir(), "missing")); err == nil {
		t.Fatal("源目录不存在应当报错（调用方只打日志，不阻断启动）")
	}
}

func TestBundledSurfaceBeats(t *testing.T) {
	cases := []struct {
		removed, bundled string
		want             bool
	}{
		{"", "0.1.0", true},
		{"0.1.0", "0.1.0", false},
		{"0.1.0", "0.2.0", true},
		{"0.10.0", "0.9.0", false},
		{"1.2", "1.2.0", false},
		{"weird", "weird", false},
		{"weird", "other", true},
		{"0.1.0", "", false},
	}
	for _, c := range cases {
		if got := bundledSurfaceBeats(c.removed, c.bundled); got != c.want {
			t.Fatalf("bundledSurfaceBeats(%q, %q) = %v，want %v", c.removed, c.bundled, got, c.want)
		}
	}
}
