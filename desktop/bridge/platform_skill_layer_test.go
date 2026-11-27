package main

// platform_skill_layer_test.go —— 随包 Open Artifact 技能层（P0 收尾）。
//
// 用户报的原问题：打包版**根本没有 open-artifact 技能** —— runtime 自带的 SKILL.md
// 跟着 runtime 进了 Resources，但技能注册表只扫 ~/.agents/skills 与工作区两层，
// 于是模型不知道 Artifact / ArtifactData / ArtifactComments 三个工具的存在（flag 打开也一样）。
//
// 这里的契约：
//   ① flag=1 且 runtime 里真有 SKILL.md → open-artifact 出现在注册表里，Dir 指向 runtime
//      （技能里的 `node <skill>/scripts/open-artifact.mjs` 兜底因此是真实可用的）；
//   ② flag=0 → 不挂这一层（没有工具还讲工具，只会误导）；
//   ③ 用户/工作区同名技能优先级更高（层序里 platform 层最低）；
//   ④ 打包路径探测：bridge 在 <Resources>/hai-bridge 时 runtime = <Resources>/open-artifact
//      （旧候选表漏了这一条，打包版 hello.runtime.dir 一直为空）。

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func writePlatformSkill(t *testing.T, dir, name, description, body string) {
	t.Helper()
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatalf("mkdir %s: %v", dir, err)
	}
	content := "---\nname: " + name + "\ndescription: " + description + "\n---\n\n" + body + "\n"
	if err := os.WriteFile(filepath.Join(dir, "SKILL.md"), []byte(content), 0o644); err != nil {
		t.Fatalf("write SKILL.md: %v", err)
	}
}

func TestRuntimeDirCandidatesPackagedAndDev(t *testing.T) {
	packaged := runtimeDirCandidates("/App/HAI.app/Contents/Resources")
	if got, want := packaged[0], "/App/HAI.app/Contents/Resources/open-artifact"; got != want {
		t.Fatalf("打包态首选 = %q，want %q", got, want)
	}
	dev := runtimeDirCandidates("/repo/desktop/app/dist")
	if got, want := dev[1], "/repo/desktop/app/resources/open-artifact"; got != want {
		t.Fatalf("dev 候选 = %q，want %q", got, want)
	}
}

func TestPlatformSkillLayerDiscovered(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("HAI_PLATFORM_V3", "1")

	runtime := filepath.Join(t.TempDir(), "open-artifact")
	writePlatformSkill(t, runtime, "open-artifact", "Open Artifact skill", "use the Artifact tool")
	t.Setenv("OPEN_ARTIFACT_RUNTIME_DIR", runtime)

	reg := buildSkillsRegistry(t.TempDir())
	sk, err := reg.Skill("open-artifact")
	if err != nil {
		t.Fatalf("打包 runtime 的技能没进注册表: %v", err)
	}
	if sk.Dir != runtime {
		t.Fatalf("skill.Dir = %q，want %q（CLI 兜底要靠这个目录）", sk.Dir, runtime)
	}
	if !strings.Contains(sk.Instructions, "Artifact tool") {
		t.Fatalf("技能正文没读到: %q", sk.Instructions)
	}
}

func TestPlatformSkillLayerOffWhenFlagOff(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("HAI_PLATFORM_V3", "0")

	runtime := filepath.Join(t.TempDir(), "open-artifact")
	writePlatformSkill(t, runtime, "open-artifact", "Open Artifact skill", "use the Artifact tool")
	t.Setenv("OPEN_ARTIFACT_RUNTIME_DIR", runtime)

	reg := buildSkillsRegistry(t.TempDir())
	if _, err := reg.Skill("open-artifact"); err == nil {
		t.Fatal("flag=0 时不应挂 open-artifact 技能层")
	}
}

func TestPlatformSkillLayerYieldsToUserCopy(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("HAI_PLATFORM_V3", "1")

	runtime := filepath.Join(t.TempDir(), "open-artifact")
	writePlatformSkill(t, runtime, "open-artifact", "bundled copy", "bundled body")
	t.Setenv("OPEN_ARTIFACT_RUNTIME_DIR", runtime)

	writePlatformSkill(t, filepath.Join(home, ".agents", "skills", "open-artifact"), "open-artifact", "user copy", "user body")

	reg := buildSkillsRegistry(t.TempDir())
	sk, err := reg.Skill("open-artifact")
	if err != nil {
		t.Fatalf("Skill: %v", err)
	}
	if sk.Description != "user copy" {
		t.Fatalf("同名技能应以用户副本为准，拿到 %q", sk.Description)
	}
}

func TestPlatformSkillLayerNeedsSkillFile(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("HAI_PLATFORM_V3", "1")

	runtime := filepath.Join(t.TempDir(), "open-artifact")
	if err := os.MkdirAll(runtime, 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("OPEN_ARTIFACT_RUNTIME_DIR", runtime)

	reg := buildSkillsRegistry(t.TempDir())
	if _, err := reg.Skill("open-artifact"); err == nil {
		t.Fatal("runtime 目录没有 SKILL.md 时不应挂层")
	}
}

// 真实随包 runtime（gitignored，CI 可能没有）里的 SKILL.md 必须能被注册表解析。
func TestBundledOpenArtifactSkillParses(t *testing.T) {
	runtime := filepath.Join("..", "..", "desktop", "app", "resources", "open-artifact")
	if _, err := os.Stat(filepath.Join(runtime, "SKILL.md")); err != nil {
		t.Skip("runtime 未获取（npm run fetch:open-artifact），跳过内容校验")
	}
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("HAI_PLATFORM_V3", "1")
	t.Setenv("OPEN_ARTIFACT_RUNTIME_DIR", runtime)

	reg := buildSkillsRegistry(t.TempDir())
	sk, err := reg.Skill("open-artifact")
	if err != nil {
		t.Fatalf("随包 SKILL.md 解析失败: %v", err)
	}
	if !strings.Contains(sk.Instructions, "ArtifactComments") {
		t.Fatalf("技能正文没提 ArtifactComments，可能是别的文件: %q", sk.Description)
	}
}
