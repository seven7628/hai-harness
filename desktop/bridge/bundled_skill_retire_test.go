package main

// 退役技能清理（2026-11）：办公技能（docx/xlsx/pptx/pdf）与 screenshot-to-ui 不再随包分发，
// 但老用户的 `~/.agents/skills` 里还留着当年同步过去的副本 —— 不清掉，技能面板会继续列出
// 一堆没人维护的技能，模型也会继续走「生成 .pptx」的老路。
//
// 删的是用户主目录里的目录，所以这里的守卫和断言一样重要：
//   - 只有「真实目录 + SKILL.md 可解析 + frontmatter 有 version」才认为是**我们自己同步过**的副本；
//   - symlink / 无 version 的用户自建副本一律不动。

import (
	"os"
	"path/filepath"
	"testing"
)

func TestRetireBundledSkillsRemovesOnlyOurCopies(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	root := filepath.Join(home, ".agents", "skills")

	// 1) 我们自己同步过的（frontmatter 有 version）→ 删除。
	mkBundledSkillVer(t, root, "docx", "3")
	// 2) 同一位置但用户自建（没有 version）→ 保留。
	mkBundledSkillVer(t, root, "pptx", "")
	// 3) symlink（用户/外部来源的显式选择）→ 保留，且不跟随删除目标。
	target := t.TempDir()
	mkBundledSkillVer(t, target, "pdf", "1")
	if err := os.Symlink(filepath.Join(target, "pdf"), filepath.Join(root, "pdf")); err != nil {
		t.Fatal(err)
	}

	err := retireBundledSkills([]string{"docx", "pptx", "pdf", "screenshot-to-ui"})
	if err != nil {
		t.Fatalf("退役清理不应报错（不存在的名字要跳过）: %v", err)
	}

	if _, err := os.Lstat(filepath.Join(root, "docx")); err == nil {
		t.Error("带 version 的自有副本应被删除")
	}
	if _, err := os.Lstat(filepath.Join(root, "pptx")); err != nil {
		t.Error("没有 version 的用户副本不能被删")
	}
	if _, err := os.Lstat(filepath.Join(root, "pdf")); err != nil {
		t.Error("symlink 不能被删")
	}
	if _, err := os.Lstat(filepath.Join(target, "pdf", "SKILL.md")); err != nil {
		t.Error("symlink 的目标不能被删")
	}
}

func TestRetireBundledSkillsIdempotent(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	// 目标层都还不存在（全新安装）→ 不报错、不创建任何东西。
	if err := retireBundledSkills(retiredBundledSkills); err != nil {
		t.Fatalf("全新安装上清理退役技能不应报错: %v", err)
	}
	if _, err := os.Lstat(filepath.Join(home, ".agents", "skills")); err == nil {
		t.Error("没有退役技能时不应创建技能目录")
	}
}
