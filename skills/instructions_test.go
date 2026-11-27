package skills

// instructions_test.go —— `<skill>` 占位符替换（2026-11-27）。
//
// 随包 open-artifact 技能的兜底写法是 `node <skill>/scripts/open-artifact.mjs …`；
// 模型看不到技能目录，占位符不替换就等于给它一条跑不通的命令。

import (
	"strings"
	"testing"
)

func TestInstructionsBlockSubstitutesSkillDir(t *testing.T) {
	s := &Skill{
		Name:         "open-artifact",
		Dir:          "/res/open-artifact",
		Instructions: "run `node <skill>/scripts/open-artifact.mjs artifact ...`",
		Resources:    []string{"/res/open-artifact/scripts/open-artifact.mjs"},
	}
	out := InstructionsBlock(s)
	if strings.Contains(out, "<skill>") {
		t.Fatalf("占位符没替换: %q", out)
	}
	if !strings.Contains(out, "node /res/open-artifact/scripts/open-artifact.mjs") {
		t.Fatalf("目录没拼进去: %q", out)
	}
}

func TestInstructionsBlockWithoutDirKeepsText(t *testing.T) {
	s := &Skill{Name: "x", Instructions: "keep <skill> as is"}
	out := InstructionsBlock(s)
	if !strings.Contains(out, "keep <skill> as is") {
		t.Fatalf("Dir 为空时不该动正文: %q", out)
	}
}
