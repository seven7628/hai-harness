package artifacts

// nid_test.go —— 注册表与 nid 生成的契约测试（D3-A Slice 0）。
//
// 断言的是**产品性质**，不是实现细节：
//   - 注册表写盘后能原样读回，文件 0600 / 目录 0700，目录里不留临时文件；
//   - 缺失的注册表是"空"而不是错误（首次发布 + 从 blob 重建都是正常路径），
//     损坏的注册表是错误（静默当空 = 墓碑全丢 = 旧引用可能复活）；
//   - nid 格式 `n_` + 6 位 base36，一万次分配无重复；
//   - 墓碑只加不减：被删的 id 既不会被 lookup 找回，也不会被 allocate 重新分配。

import (
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"strconv"
	"testing"
)

func TestNIDRegistryRoundTripAtomic(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "art_demo")
	p := filepath.Join(dir, "nid.json")

	reg := NewNIDRegistry()
	home := reg.allocate("fp-home", "boards/home.html", 1)
	pricing := reg.allocate("fp-pricing", "boards/pricing.html", 2)
	if _, ok := reg.adopt(pricing, "fp-pricing-2", "boards/pricing.html", 3); !ok {
		t.Fatalf("adopt(%s) 应成功", pricing)
	}

	if err := WriteNIDRegistry(p, reg); err != nil {
		t.Fatalf("WriteNIDRegistry: %v", err)
	}

	// 权限：注册表是宿主内部状态，不是公开文件；目录 0700 让同机其他用户连文件名都看不到。
	if st, err := os.Stat(dir); err != nil {
		t.Fatalf("stat 目录: %v", err)
	} else if perm := st.Mode().Perm(); perm != 0o700 {
		t.Fatalf("目录权限 %o，want 0700", perm)
	}
	if st, err := os.Stat(p); err != nil {
		t.Fatalf("stat 注册表: %v", err)
	} else if perm := st.Mode().Perm(); perm != 0o600 {
		t.Fatalf("文件权限 %o，want 0600", perm)
	}

	// 原子写的临时文件不许留在目录里（"读者永远看到完整文件"的代价是必须清理干净）。
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatalf("readdir: %v", err)
	}
	if len(entries) != 1 || entries[0].Name() != "nid.json" {
		names := make([]string, 0, len(entries))
		for _, e := range entries {
			names = append(names, e.Name())
		}
		t.Fatalf("目录里应只有 nid.json，实得 %v", names)
	}

	got, err := ReadNIDRegistry(p)
	if err != nil {
		t.Fatalf("ReadNIDRegistry: %v", err)
	}
	if !reflect.DeepEqual(got, reg) {
		t.Fatalf("往返不一致:\n got %+v\nwant %+v", got, reg)
	}
	if rec := got.NIDs[home]; rec.First != 1 || rec.Last != 1 || rec.File != "boards/home.html" || rec.Deleted {
		t.Fatalf("%s 的记录不对: %+v", home, rec)
	}
	// adopt 刷新 Last（这个 id 在第 3 版又出现了），First 保持首次出现的版本。
	if rec := got.NIDs[pricing]; rec.First != 2 || rec.Last != 3 || rec.FP != "fp-pricing-2" {
		t.Fatalf("%s 的记录不对: %+v", pricing, rec)
	}

	// 写盘不该改调用方的注册表：Schema/NIDs 的补齐只在副本上做。
	zero := &NIDRegistry{}
	if err := WriteNIDRegistry(filepath.Join(dir, "zero.json"), zero); err != nil {
		t.Fatalf("WriteNIDRegistry(zero): %v", err)
	}
	if zero.Schema != 0 || zero.NIDs != nil {
		t.Fatalf("写盘改了调用方的注册表: %+v", zero)
	}

	// 缺失 ≠ 错误（首次发布）；损坏 = 错误（有人写过坏数据，必须让人看见）。
	empty, err := ReadNIDRegistry(filepath.Join(dir, "missing.json"))
	if err != nil {
		t.Fatalf("缺失的注册表不该是错误: %v", err)
	}
	if empty.Schema != nidSchema || len(empty.NIDs) != 0 {
		t.Fatalf("缺失的注册表应为空且 Schema=%d，实得 %+v", nidSchema, empty)
	}
	bad := filepath.Join(dir, "bad.json")
	if err := os.WriteFile(bad, []byte(`{"schema":1,"nids":{`), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := ReadNIDRegistry(bad); err == nil {
		t.Fatal("损坏的注册表必须报错")
	}
	// 未来版本的格式：拒绝，而不是按 v1 读（读会丢字段，下一次写就把它们抹了）。
	future := filepath.Join(dir, "future.json")
	if err := os.WriteFile(future, []byte(`{"schema":99,"nids":{}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := ReadNIDRegistry(future); err == nil {
		t.Fatal("更高 schema 必须拒绝")
	}

	// 写 nil 注册表是调用方 bug，必须报错而不是写出 `null`。
	if err := WriteNIDRegistry(filepath.Join(dir, "nil.json"), nil); err == nil {
		t.Fatal("nil 注册表必须报错")
	}
	if _, err := os.Stat(filepath.Join(dir, "nil.json")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("nil 注册表不该留下文件: %v", err)
	}
}

func TestNIDFormatAndUniqueness(t *testing.T) {
	pattern := regexp.MustCompile(`^n_[0-9a-z]{6}$`)
	reg := NewNIDRegistry()
	seen := make(map[string]bool, 10000)
	for i := 0; i < 10000; i++ {
		nid := reg.allocate("fp-"+strconv.Itoa(i), "boards/home.html", 1)
		if !pattern.MatchString(nid) {
			t.Fatalf("第 %d 个 nid %q 不符合 ^n_[0-9a-z]{6}$", i, nid)
		}
		// validNID 与生成规则必须同源：不一致时 stamping 会把自己刚写的 id 当成非法值。
		if !validNID(nid) {
			t.Fatalf("validNID(%q) = false，与生成规则不一致", nid)
		}
		if seen[nid] {
			t.Fatalf("第 %d 次分配撞上已存在的 %q", i, nid)
		}
		seen[nid] = true
	}
	if len(reg.NIDs) != 10000 {
		t.Fatalf("注册表 %d 条，want 10000", len(reg.NIDs))
	}

	// 负例同样是契约：前端、导出剥离、选择器都按这个格式认。
	for _, bad := range []string{
		"", "n_", "n_abcde", "n_abcdefg", "n_ABCDEF", "N_abcdef", "n_abcde-", "n_abcdef ", "n_abcdeé",
	} {
		if validNID(bad) {
			t.Fatalf("validNID(%q) 应为 false", bad)
		}
	}
}

func TestNIDTombstoneNeverReallocated(t *testing.T) {
	reg := NewNIDRegistry()
	const file = "boards/home.html"

	old := reg.allocate("fp-old", file, 1)
	keep := reg.allocate("fp-keep", file, 1)

	// 第 2 版：old 被删了（本次只看见 keep）。
	if n := reg.tombstoneFile(file, map[string]bool{keep: true}, 2); n != 1 {
		t.Fatalf("墓碑数 %d，want 1", n)
	}
	if !reg.NIDs[old].Deleted {
		t.Fatalf("%s 应被墓碑化", old)
	}
	if reg.NIDs[keep].Deleted {
		t.Fatalf("%s 还在，不该被墓碑化", keep)
	}

	// 永不复活：认领与按指纹找回都必须拒绝。
	if _, ok := reg.adopt(old, "fp-old", file, 3); ok {
		t.Fatalf("墓碑化的 %s 不能被 adopt 复活", old)
	}
	if nid, ok := reg.lookup("fp-old", file); ok {
		t.Fatalf("墓碑化的 id 被 lookup 找回: %s", nid)
	}
	// 同一个指纹再出现（"删了又新建同路径"）→ 必须是新 id：旧引用如实变成 NID_NOT_FOUND，
	// 而不是悄悄指向新元素。
	fresh := reg.allocate("fp-old", file, 3)
	if fresh == old {
		t.Fatalf("墓碑化的 %s 被重新分配", old)
	}
	if reg.NIDs[fresh].Deleted {
		t.Fatalf("新分配的 %s 不该是墓碑", fresh)
	}

	// 别的文件的墓碑化不碰本文件。
	other := reg.allocate("fp-other", "boards/pricing.html", 1)
	if n := reg.tombstoneFile(file, map[string]bool{keep: true}, 4); n != 1 {
		t.Fatalf("第二次墓碑数 %d，want 1（只有 %s）", n, fresh)
	}
	if reg.NIDs[other].Deleted {
		t.Fatalf("别的文件的 %s 被误墓碑化", other)
	}

	// 用旧版本重放不做墓碑：Last 更新的记录说明它在更新的版本里还活着。
	newer := reg.allocate("fp-newer", file, 5)
	if n := reg.tombstoneFile(file, map[string]bool{keep: true, fresh: true}, 4); n != 0 {
		t.Fatalf("旧版本重放墓碑了 %d 条，want 0", n)
	}
	if reg.NIDs[newer].Deleted {
		t.Fatalf("Last=5 的 %s 被 v4 重放墓碑化", newer)
	}

	// 跨文件重号不偷：同一 id 出现在另一块画板上时 adopt 必须拒绝（否则 nidmap 里
	// 一个 nid 会指向两个位置）。
	if _, ok := reg.adopt(keep, "fp-keep", "boards/pricing.html", 6); ok {
		t.Fatalf("%s 被另一个文件抢走了", keep)
	}
	if rec := reg.NIDs[keep]; rec.File != file {
		t.Fatalf("%s 的归属被改成了 %q", keep, rec.File)
	}
}
