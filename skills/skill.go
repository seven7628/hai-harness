package skills

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"gopkg.in/yaml.v3"
)

// Skill 一个技能（Agent Skills 开放标准：目录 + SKILL.md）。
//
//	my-skill/
//	├── SKILL.md          # 必选：frontmatter（name/description）+ 指令正文
//	├── scripts/          # 可选：可执行代码
//	├── references/       # 可选：资料
//	└── assets/           # 可选：模板/资源
//
// 渐进披露（progressive disclosure）：
//   - 发现（Discovery）：Registry.List 只暴露元数据，注入系统提示词；
//   - 激活（Activation）：模型调用 load_skill 工具，完整指令进入上下文。
type Skill struct {
	Name        string
	Description string

	License      string         // 可选：许可证（frontmatter license）
	Version      string         // 可选：内容版本（frontmatter version，如 "1.0.0"）——随包分发的技能靠它决定是否覆盖用户机上的旧副本（见 desktop/bridge/office_skill_sync.go）
	Metadata     map[string]any // 可选：任意键值元数据（frontmatter metadata 子映射）
	AllowedTools []string       // 可选：预批准工具白名单（allowed-tools 空格分隔；远端技能安全提示用）
	Requires     Requires       // 可选：运行期能力需求（frontmatter requires）——按会话模型/工具集过滤技能

	Instructions string   // 完整指令（SKILL.md 正文）
	Resources    []string // 技能资源（scripts/references/assets 下的文件，相对路径）
	Dir          string   // 技能目录
}

// Descriptor 技能的轻量元数据（发现阶段）：物理上不含指令正文。
// Enabled 标志宿主 UI 展示用（All）；List 只返回启用项。
type Descriptor struct {
	Name        string
	Description string
	Enabled     bool
	// Requires 技能声明的运行期能力需求（frontmatter requires，见 Skill.Requires）。
	// 让宿主在没有能力过滤上下文时也能如实显示"这个技能需要什么"。
	Requires Requires
}

// Requires 技能声明的**运行期能力需求**（frontmatter 顶层 requires），
// 用于「按会话选中模型过滤技能」（见 Registry.ListFor / LoadFor）。
//
// 为什么在技能侧声明而不是在宿主侧写死名单：同一个技能在不同 provider/model 下
// 可用性完全不同（GLM 系模型能用 glm-* 技能，纯文本模型连图片都读不了），
// 把映射写在宿主里等于让技能与产品耦合；声明式则新增技能无需改 Go 代码。
//
// 语义（对齐 Agent Skills 生态的 metadata.openclaw.requires.env 习惯，但**只**取
// 本 Harness 真能判定的两类）：
//
//	requires:
//	  input: [image]        # 需要模型支持图片输入（provider.ModelInfo.SupportsImage）
//	  tools: [run_python]   # 需要工具集里存在这些工具（本会话 profile 决定）
//
// 两类都是**合取**（全部满足才可用）；空 = 无需求，任何模型都能用。
//
// 刻意**不**支持 env / 二进制 / OS 之类：那些在技能正文里自述即可（模型读了正文
// 会自己检查并告知用户），前置 gate 只做「模型/工具根本做不到」这一层的硬过滤 ——
// 把无法判定的东西塞进 gate 只会让技能静默消失且无从排查。
type Requires struct {
	Input []string // 需要的模型输入模态（目前只判定 "image"）
	Tools []string // 需要的工具名（如 run_python / bash）
}

// Empty 无任何能力需求（任何模型/工具集都可用）。
func (r Requires) Empty() bool { return len(r.Input) == 0 && len(r.Tools) == 0 }

// InstructionsBlock 渲染技能的完整指令块（激活阶段的上下文产物）：
// 标题 + SKILL.md 正文 + 资源清单（可按需读取）。
//
// 两个激活入口共用同一渲染 —— 模型 load_skill 的工具结果，与用户命令
// （/技能名、技能面板「加载」，见 agents/commands.go）追加进对话历史的注入消息，
// 必须逐字节同构：模型面对的是同一段指令，只有决策来源不同（模型 vs 用户）。
func InstructionsBlock(s *Skill) string {
	var b strings.Builder
	// `<skill>` 是 SKILL.md 里的约定占位符（"这个技能自己的目录"）：随包技能用它拼
	// `node <skill>/scripts/…` 这类兜底命令。模型看不到技能目录，不替换就等于给它一条
	// 跑不通的命令；资源清单里的绝对路径是另一处线索，但不能指望模型自己拼。
	instr := s.Instructions
	if s.Dir != "" {
		instr = strings.ReplaceAll(instr, "<skill>", s.Dir)
	}
	fmt.Fprintf(&b, "# Skill: %s\n\n%s\n", s.Name, instr)
	if len(s.Resources) > 0 {
		b.WriteString("\nSkill resources (read as needed):\n")
		for _, r := range s.Resources {
			fmt.Fprintf(&b, "- %s\n", r)
		}
	}
	return b.String()
}

// parseSkill 解析一个技能目录：SKILL.md 必须以 frontmatter 开头，
// 且必须含 name 与 description，否则视为损坏技能。
func parseSkill(skillDir string) (*Skill, error) {
	path := filepath.Join(skillDir, "SKILL.md")
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	meta, body, err := parseFrontmatter(raw)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	s := &Skill{
		Name:         strOf(meta["name"]),
		Description:  strOf(meta["description"]),
		License:      strOf(meta["license"]),
		Version:      strOf(meta["version"]),
		Metadata:     mapOf(meta["metadata"]),
		AllowedTools: parseAllowedTools(meta["allowed-tools"]),
		Requires:     parseRequires(meta["requires"]),
		Instructions: strings.TrimSpace(body),
		Dir:          skillDir,
	}
	if err := s.Validate(); err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	return s, nil
}

// ParseSkill 解析单个技能目录（skills/remote 远端安装校验用；同 parseSkill）。
func ParseSkill(skillDir string) (*Skill, error) {
	return parseSkill(skillDir)
}

// strOf 前端字段转 string（yaml 可能给非字符串，如带引号/数字）。
func strOf(v any) string {
	if v == nil {
		return ""
	}
	if s, ok := v.(string); ok {
		return strings.TrimSpace(s)
	}
	// yaml 数字/布尔等：序列化兜底
	if b, err := yaml.Marshal(v); err == nil {
		return strings.TrimSpace(string(b))
	}
	return ""
}

// mapOf metadata 字段转 map（yaml 解析后为 map[string]any 或 map[any]any）。
func mapOf(v any) map[string]any {
	switch m := v.(type) {
	case map[string]any:
		return m
	case map[any]any:
		out := make(map[string]any, len(m))
		for k, val := range m {
			out[fmt.Sprint(k)] = val
		}
		return out
	}
	return nil
}

// parseAllowedTools 解析 allowed-tools 空格分隔字符串 → 切片。
func parseAllowedTools(v any) []string {
	s := strOf(v)
	if s == "" {
		return nil
	}
	return strings.Fields(s)
}

// parseRequires 解析 frontmatter requires（嵌套映射或 "input: image" 单值都接受）。
//
// 宽容策略与 frontmatter 整体一致：**读不出来就当没有需求**（不报错、不拒载技能）——
// 一个写错 requires 的技能应该是"任何模型都能用、用起来才发现不行"，
// 而不是整条技能从清单里静默消失（那是最难排查的失败形态）。
func parseRequires(v any) Requires {
	m := mapOf(v)
	if len(m) == 0 {
		return Requires{}
	}
	return Requires{
		Input: parseStringList(m["input"]),
		Tools: parseStringList(m["tools"]),
	}
}

// parseStringList 把 yaml 值转成字符串切片：接受列表、空格分隔字符串、单个字符串。
// 空项与重复项剔除（frontmatter 里 `input: [image, image]` 是常见笔误）。
func parseStringList(v any) []string {
	var raw []string
	switch x := v.(type) {
	case nil:
		return nil
	case []any:
		for _, it := range x {
			raw = append(raw, strings.Fields(strOf(it))...)
		}
	case []string:
		for _, it := range x {
			raw = append(raw, strings.Fields(it)...)
		}
	default:
		raw = strings.Fields(strOf(v))
	}
	if len(raw) == 0 {
		return nil
	}
	out := make([]string, 0, len(raw))
	seen := make(map[string]bool, len(raw))
	for _, s := range raw {
		s = strings.ToLower(strings.TrimSpace(s))
		if s == "" || seen[s] {
			continue
		}
		seen[s] = true
		out = append(out, s)
	}
	return out
}

// Validate 校验技能完整性：元数据必填、指令正文非空。
func (s *Skill) Validate() error {
	switch {
	case s.Name == "":
		return errors.New("name is required in frontmatter")
	case s.Description == "":
		return errors.New("description is required in frontmatter")
	case s.Instructions == "":
		return errors.New("instructions (SKILL.md body) are required")
	}
	return nil
}

// parseFrontmatter 解析 SKILL.md 的 frontmatter（YAML）。
// 返回元数据 map 与正文（closing --- 之后）。
//
// 宽容策略（对齐 Agent Skills 客户端实现指南）：
//   - 真 YAML 优先：支持 metadata 嵌套映射、多行/含冒号描述（引号或块标量）；
//   - YAML 解析失败回退单行 key: value 逐行解析（部分工具生成的 frontmatter
//     `description: Use this when: ...` 在严格 YAML 下非法，宽松兜底）；
//   - 无 frontmatter（首行非 ---）报错 —— SKILL.md 必须声明元数据；
//   - 未闭合 frontmatter 报错。
func parseFrontmatter(raw []byte) (map[string]any, string, error) {
	lines := splitLines(raw)
	if len(lines) == 0 {
		// 空 SKILL.md：splitLines 返回 nil，直接取 lines[0] 会 panic —— 扫描的是用户
		// 技能目录（外部导入/手写都可能有空文件），必须按「损坏技能」跳过而不是崩进程。
		return nil, "", errors.New("empty SKILL.md (no frontmatter)")
	}
	first := strings.TrimSpace(strings.TrimPrefix(lines[0], "\xef\xbb\xbf")) // 容忍 BOM
	if first != "---" {
		return nil, "", errors.New("missing frontmatter (must start with ---)")
	}
	// 找 closing ---（frontmatter 内不处理嵌套 ---：YAML 块标量用缩进，--- 只作分隔）
	end := -1
	for i := 1; i < len(lines); i++ {
		if strings.TrimSpace(lines[i]) == "---" {
			end = i
			break
		}
	}
	if end == -1 {
		return nil, "", errors.New("unterminated frontmatter")
	}
	block := strings.Join(lines[1:end], "\n")
	body := strings.Join(lines[end+1:], "\n")

	if meta, err := parseYAMLFrontmatter(block); err == nil {
		return meta, body, nil
	}
	return parseLenientFrontmatter(block), body, nil
}

// parseYAMLFrontmatter 严格 YAML 解析（能处理 metadata 嵌套/多行值/含冒号引号值）。
func parseYAMLFrontmatter(block string) (map[string]any, error) {
	var meta map[string]any
	if err := yaml.Unmarshal([]byte(block), &meta); err != nil {
		return nil, err
	}
	if meta == nil {
		meta = map[string]any{}
	}
	// yaml.v3 顶层键统一 string（map[string]any）；若为 map[any]any 也收敛
	return mapOf(meta), nil
}

// parseLenientFrontmatter 宽松逐行解析（严格 YAML 失败时的兜底）：
// 每行 key: value（取第一个冒号），忽略空行/注释；只覆盖顶层标量字段。
func parseLenientFrontmatter(block string) map[string]any {
	meta := make(map[string]any)
	for _, line := range splitLines([]byte(block)) {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		key, val, ok := strings.Cut(line, ":")
		if !ok {
			continue
		}
		meta[strings.TrimSpace(key)] = strings.TrimSpace(val)
	}
	return meta
}

// splitLines 按行切分（保留空行语义用于正文分隔）。
func splitLines(raw []byte) []string {
	text := string(raw)
	if len(text) == 0 {
		return nil
	}
	return strings.Split(text, "\n")
}
