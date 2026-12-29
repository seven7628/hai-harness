package main

// external_agent_commands.go — external_agents_* / external_agent_task 命令分派，
// 以及 interrupt_task 对自有外部任务 id 的拦截。
//
// 设置类命令（list/refresh/set）不要求 workspace/session；任务命令按 session 寻址。

import (
	"fmt"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/seven7628/hai-harness/desktop/externalagent"
)

// dispatchExternalAgentCommands 处理外部智能体命令；不是这些命令时返回 false
// （调用方继续走既有 switch）。CmdInterruptTask 只有在命中自有外部任务时才拦截。
func (m *manager) dispatchExternalAgentCommands(c command) bool {
	switch c.Type {
	case CmdExternalAgentsList:
		m.externalAgentsListCmd(c, false)
	case CmdExternalAgentsRefresh:
		m.externalAgentsListCmd(c, true)
	case CmdExternalAgentsSet:
		m.externalAgentsSetCmd(c)
	case CmdExternalAgentTask:
		m.externalAgentTaskCmd(c)
	case CmdInterruptTask:
		return m.externalInterruptTaskCmd(c)
	default:
		return false
	}
	return true
}

func (m *manager) externalAgentsListCmd(c command, refresh bool) {
	if refresh {
		externalagent.ClearDetectCache()
	}
	m.resp(c, true, "", map[string]any{
		"agents": m.externalAgentsPayload(),
		"tasks":  externalTasksFor(m).list(),
	})
}

func (m *manager) externalAgentsPayload() []map[string]any {
	settings := loadExternalAgentSettings()
	builtinIDs := map[string]bool{}
	resolved := make([]resolvedExternalAgent, 0, len(settings)+len(externalagent.BuiltinCatalog()))
	for _, entry := range externalagent.BuiltinCatalog() {
		builtinIDs[entry.ID] = true
		if r, ok := resolveExternalAgentWith(entry.ID, settings); ok {
			resolved = append(resolved, r)
		}
	}
	customIDs := make([]string, 0, len(settings))
	for id := range settings {
		if !builtinIDs[id] {
			customIDs = append(customIDs, id)
		}
	}
	sort.Strings(customIDs)
	for _, id := range customIDs {
		if r, ok := resolveExternalAgentWith(id, settings); ok {
			resolved = append(resolved, r)
		}
	}
	// 探测并发跑：每个 `--version` 最多 2s，串行会让一次 refresh 阻塞命令循环十几秒
	//（m.dispatchMu 在 dispatch 全程持有 —— 期间审批/回答/中断命令全排队）。
	// 同一命令只探一次；结果仍走 Detect 的 30s 缓存。
	commands := make([]string, 0, len(resolved))
	for _, r := range resolved {
		commands = append(commands, r.Command)
	}
	detected := detectExternalCommands(commands)
	agents := make([]map[string]any, 0, len(resolved))
	for _, r := range resolved {
		agents = append(agents, externalAgentPayload(r, detected[strings.TrimSpace(r.Command)]))
	}
	return agents
}

type externalDetectResult struct {
	installed bool
	version   string
	errText   string
}

// detectExternalCommands probes every distinct non-empty command concurrently.
func detectExternalCommands(commands []string) map[string]externalDetectResult {
	uniq := map[string]bool{}
	for _, c := range commands {
		if c = strings.TrimSpace(c); c != "" {
			uniq[c] = true
		}
	}
	out := make(map[string]externalDetectResult, len(uniq))
	if len(uniq) == 0 {
		return out
	}
	var mu sync.Mutex
	var wg sync.WaitGroup
	for cmd := range uniq {
		wg.Add(1)
		go func(cmd string) {
			defer wg.Done()
			installed, version, err := externalagent.Detect(cmd)
			res := externalDetectResult{installed: installed, version: version}
			if err != nil {
				res.errText = err.Error()
			}
			mu.Lock()
			out[cmd] = res
			mu.Unlock()
		}(cmd)
	}
	wg.Wait()
	return out
}

func externalAgentPayload(r resolvedExternalAgent, det externalDetectResult) map[string]any {
	installed, version := det.installed, det.version
	status := "disabled"
	statusDetail := ""
	if r.Enabled {
		switch {
		case det.errText != "":
			status = "error"
			statusDetail = det.errText
		case strings.TrimSpace(r.Command) == "":
			status = "not_installed"
			statusDetail = "未配置启动命令"
		case !installed:
			status = "not_installed"
			statusDetail = "未找到可执行命令（已查 PATH 与 ~/.local/bin 等常见目录）"
		default:
			status = "ready"
		}
	}
	args := r.Args
	if args == nil {
		args = []string{}
	}
	env := r.Env
	if env == nil {
		env = map[string]string{}
	}
	return map[string]any{
		"id":            r.ID,
		"name":          r.Name,
		"description":   r.Description,
		"icon":          r.Icon,
		"source":        r.Source,
		"command":       r.Command,
		"args":          args,
		"env":           cloneExternalAgentStringMap(env),
		"enabled":       r.Enabled,
		"auto_approve":  r.AutoApprove,
		"installed":     installed,
		"version":       version,
		"status":        status,
		"status_detail": statusDetail,
	}
}

// externalReservedAgentID 是内置 HAI 在选择器/任务归属里的保留 id；自定义外部智能体
// 不得占用它（否则 isExternalAgentId('hai') = false 会把它当成内置 HAI 吞掉）。
const externalReservedAgentID = "hai"

func (m *manager) externalAgentsSetCmd(c command) {
	p := c.Payload
	id := strings.TrimSpace(str(p, "id"))
	remove, hasRemove, err := externalAgentPayloadBool(p, "remove")
	if err != nil {
		m.respCode(c, false, err.Error(), "invalid_argument", nil)
		return
	}
	if hasRemove && remove {
		// 删除语义：从 settings.externalAgents 摘掉该条目（自定义 = 删除；内置 = 清掉用户覆盖、
		// 回到目录默认且未启用）。未知 id 幂等返回当前清单（不报错、不动文件）。
		if id == "" {
			m.respCode(c, false, "删除外部智能体需要 id", "invalid_argument", nil)
			return
		}
		settings := loadExternalAgentSettings()
		if _, exists := settings[id]; exists {
			delete(settings, id)
			if err := saveExternalAgentSettings(settings); err != nil {
				m.respCode(c, false, "保存外部智能体配置失败: "+err.Error(), "save_failed", nil)
				return
			}
		}
		externalagent.ClearDetectCache()
		m.externalAgentsListCmd(c, false)
		return
	}
	if id == externalReservedAgentID {
		m.respCode(c, false, "hai 是内置 HAI 的保留标识，不能用作外部智能体 id", "invalid_argument", nil)
		return
	}
	name, hasName, err := externalAgentPayloadString(p, "name")
	if err != nil {
		m.respCode(c, false, err.Error(), "invalid_argument", nil)
		return
	}
	description, hasDescription, err := externalAgentPayloadString(p, "description")
	if err != nil {
		m.respCode(c, false, err.Error(), "invalid_argument", nil)
		return
	}
	command, hasCommand, err := externalAgentPayloadString(p, "command")
	if err != nil {
		m.respCode(c, false, err.Error(), "invalid_argument", nil)
		return
	}
	args, hasArgs, err := externalAgentPayloadArgs(p, "args")
	if err != nil {
		m.respCode(c, false, err.Error(), "invalid_argument", nil)
		return
	}
	env, hasEnv, err := externalAgentPayloadEnv(p, "env")
	if err != nil {
		m.respCode(c, false, err.Error(), "invalid_argument", nil)
		return
	}
	enabled, hasEnabled, err := externalAgentPayloadBool(p, "enabled")
	if err != nil {
		m.respCode(c, false, err.Error(), "invalid_argument", nil)
		return
	}
	autoApprove, hasAutoApprove, err := externalAgentPayloadBool(p, "auto_approve")
	if err != nil {
		m.respCode(c, false, err.Error(), "invalid_argument", nil)
		return
	}

	settings := loadExternalAgentSettings()
	_, isBuiltin := externalagent.LookupBuiltin(id)
	_, existsInSettings := settings[id]
	creating := id == "" || (!isBuiltin && !existsInSettings)
	if creating {
		if !hasName || strings.TrimSpace(name) == "" || !hasCommand || strings.TrimSpace(command) == "" {
			m.respCode(c, false, "新建自定义外部智能体需要非空的 name 和 command", "invalid_argument", nil)
			return
		}
		if id == "" {
			id = generateCustomExternalAgentID(name, settings)
		} else {
			if len(id) > 64 || strings.ContainsAny(id, " \t\r\n") {
				m.respCode(c, false, "外部智能体 id 非法（禁止空白、长度不超过 64）", "invalid_argument", nil)
				return
			}
		}
	}

	var resolved resolvedExternalAgent
	if creating {
		resolved = resolvedExternalAgent{
			ID: id, Source: "custom", Args: []string{}, Env: map[string]string{},
		}
	} else {
		var ok bool
		resolved, ok = resolveExternalAgentWith(id, settings)
		if !ok {
			m.respCode(c, false, fmt.Sprintf("未知的外部智能体 id: %s", id), "invalid_argument", nil)
			return
		}
	}
	if hasName {
		resolved.Name = strings.TrimSpace(name)
	}
	if hasDescription {
		resolved.Description = strings.TrimSpace(description)
	}
	if hasCommand {
		resolved.Command = strings.TrimSpace(command)
	}
	if hasArgs {
		resolved.Args = args
	}
	if hasEnv {
		resolved.Env = env
	}
	if hasEnabled {
		resolved.Enabled = enabled
	}
	if hasAutoApprove {
		resolved.AutoApprove = autoApprove
	}
	if resolved.Args == nil {
		resolved.Args = []string{}
	}
	if resolved.Env == nil {
		resolved.Env = map[string]string{}
	}
	if resolved.Source == "custom" && strings.TrimSpace(resolved.Name) == "" {
		m.respCode(c, false, "自定义外部智能体需要非空的 name", "invalid_argument", nil)
		return
	}
	if creating && strings.TrimSpace(resolved.Command) == "" {
		m.respCode(c, false, "新建自定义外部智能体需要非空的 command", "invalid_argument", nil)
		return
	}
	if resolved.Enabled && strings.TrimSpace(resolved.Command) == "" {
		m.respCode(c, false, "启用外部智能体需要非空的 command", "invalid_argument", nil)
		return
	}

	settings[id] = externalAgentSettings{
		Enabled:     resolved.Enabled,
		Name:        resolved.Name,
		Description: resolved.Description,
		Command:     resolved.Command,
		Args:        resolved.Args,
		Env:         resolved.Env,
		AutoApprove: resolved.AutoApprove,
	}
	if err := saveExternalAgentSettings(settings); err != nil {
		m.respCode(c, false, "保存外部智能体配置失败: "+err.Error(), "save_failed", nil)
		return
	}
	externalagent.ClearDetectCache()
	m.externalAgentsListCmd(c, false)
}

func (m *manager) externalAgentTaskCmd(c command) {
	p := c.Payload
	bs := m.get(str(p, "workspace"), str(p, "session_id"))
	if bs == nil {
		m.respCode(c, false, "session not found", "session_not_found", nil)
		return
	}
	agentID := strings.TrimSpace(str(p, "agent_id"))
	agent, ok := resolveExternalAgent(agentID)
	if !ok {
		m.respCode(c, false, fmt.Sprintf("未知的外部智能体: %s", agentID), "agent_not_found", nil)
		return
	}
	if !agent.Enabled {
		m.respCode(c, false, fmt.Sprintf("外部智能体未启用: %s", agentID), "agent_not_enabled", nil)
		return
	}
	if strings.TrimSpace(agent.Command) == "" {
		m.respCode(c, false, fmt.Sprintf("外部智能体缺少启动命令: %s", agentID), "agent_not_available", nil)
		return
	}
	installed, _, derr := externalagent.Detect(agent.Command)
	if derr != nil {
		m.respCode(c, false, fmt.Sprintf("检测外部智能体失败: %v", derr), "agent_not_available", nil)
		return
	}
	if !installed {
		m.respCode(c, false, fmt.Sprintf("外部智能体命令不可用: %s", agent.Command), "agent_not_available", nil)
		return
	}
	prompt := str(p, "prompt")
	if strings.TrimSpace(prompt) == "" {
		m.respCode(c, false, "prompt 不能为空", "bad_request", nil)
		return
	}
	task, err := startExternalTask(bs, agent, prompt, str(p, "title"))
	if err != nil {
		m.respCode(c, false, "启动外部智能体任务失败: "+err.Error(), "external_agent_start_failed", nil)
		return
	}
	m.resp(c, true, "", map[string]any{
		"task_id":  task.id,
		"agent_id": task.agentID,
		"name":     task.name,
	})
}

// externalInterruptTaskCmd 拦截自有的外部任务 id；非自有 id（或不属于该会话的 id）
// 返回 false 交给主 switch（由它给稳定错误码）。
func (m *manager) externalInterruptTaskCmd(c command) bool {
	taskID := strings.TrimSpace(str(c.Payload, "task_id"))
	if taskID == "" {
		return false
	}
	tm := externalTasksFor(m)
	t := tm.get(taskID)
	if t == nil {
		return false
	}
	// 归属校验：interrupt_task 按 (workspace, session_id) 寻址；拿别的会话 id 来停
	// 这个任务必须回落主 switch（否则跨会话可以取消不属于它的外部任务）。
	ws := strings.TrimSpace(str(c.Payload, "workspace"))
	sid := strings.TrimSpace(str(c.Payload, "session_id"))
	if ws != "" || sid != "" {
		if t.bs == nil {
			return false
		}
		if ws != "" && ws != t.bs.workspace {
			return false
		}
		if sid != "" && sid != t.bs.id {
			return false
		}
	}
	t.mu.Lock()
	st := t.status
	switch st {
	case "completed", "failed", "interrupted":
		t.mu.Unlock()
		m.respCode(c, false, "task already finished", "task_finished", nil)
		return true
	case "interrupting":
		// 幂等：已在中断中，重复命令仍回 ok（只回一次响应，不再重复 cancel）。
		t.mu.Unlock()
		m.resp(c, true, "", map[string]any{"task_id": taskID})
		return true
	}
	t.status = "interrupting"
	cancel := t.cancel
	t.mu.Unlock()
	if cancel != nil {
		cancel()
	}
	m.resp(c, true, "", map[string]any{"task_id": taskID})
	return true
}

func externalAgentPayloadString(p map[string]any, key string) (string, bool, error) {
	raw, ok := p[key]
	if !ok {
		return "", false, nil
	}
	s, ok := raw.(string)
	if !ok {
		return "", true, fmt.Errorf("%s 必须是字符串", key)
	}
	return s, true, nil
}

func externalAgentPayloadBool(p map[string]any, key string) (bool, bool, error) {
	raw, ok := p[key]
	if !ok {
		return false, false, nil
	}
	b, ok := raw.(bool)
	if !ok {
		return false, true, fmt.Errorf("%s 必须是布尔值", key)
	}
	return b, true, nil
}

func externalAgentPayloadArgs(p map[string]any, key string) ([]string, bool, error) {
	raw, ok := p[key]
	if !ok || raw == nil {
		return nil, ok, nil
	}
	switch v := raw.(type) {
	case []string:
		for i, s := range v {
			if strings.ContainsRune(s, 0) {
				return nil, true, fmt.Errorf("%s[%d] 不能包含 NUL", key, i)
			}
		}
		return cleanExternalAgentArgs(v), true, nil
	case []any:
		out := make([]string, 0, len(v))
		for i, item := range v {
			s, ok := item.(string)
			if !ok {
				return nil, true, fmt.Errorf("%s[%d] 必须是字符串", key, i)
			}
			if strings.ContainsRune(s, 0) {
				return nil, true, fmt.Errorf("%s[%d] 不能包含 NUL", key, i)
			}
			out = append(out, s)
		}
		return cleanExternalAgentArgs(out), true, nil
	default:
		return nil, true, fmt.Errorf("%s 必须是字符串数组", key)
	}
}

func externalAgentPayloadEnv(p map[string]any, key string) (map[string]string, bool, error) {
	raw, ok := p[key]
	if !ok || raw == nil {
		return nil, ok, nil
	}
	out := map[string]string{}
	add := func(k, val string) error {
		k = strings.TrimSpace(k)
		if k == "" {
			return nil
		}
		if strings.ContainsAny(k, "=\x00") {
			return fmt.Errorf("env.%s 不是合法的环境变量名（不能包含 = 或 NUL）", k)
		}
		if strings.ContainsRune(val, 0) {
			return fmt.Errorf("env.%s 的值不能包含 NUL", k)
		}
		out[k] = val
		return nil
	}
	switch v := raw.(type) {
	case map[string]string:
		for k, val := range v {
			if err := add(k, val); err != nil {
				return nil, true, err
			}
		}
		return out, true, nil
	case map[string]any:
		for k, item := range v {
			if strings.TrimSpace(k) == "" {
				continue
			}
			s, ok := item.(string)
			if !ok {
				return nil, true, fmt.Errorf("env.%s 必须是字符串", k)
			}
			if err := add(k, s); err != nil {
				return nil, true, err
			}
		}
		return out, true, nil
	default:
		return nil, true, fmt.Errorf("%s 必须是对象", key)
	}
}

func generateCustomExternalAgentID(name string, settings map[string]externalAgentSettings) string {
	base := "custom-" + externalAgentSlug(name)
	id := base
	for i := 2; ; i++ {
		if _, exists := settings[id]; !exists {
			if _, isBuiltin := externalagent.LookupBuiltin(id); !isBuiltin {
				return id
			}
		}
		id = fmt.Sprintf("%s-%d", base, i)
	}
}

func externalAgentSlug(name string) string {
	var b strings.Builder
	lastDash := true
	for _, r := range strings.ToLower(strings.TrimSpace(name)) {
		if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') {
			b.WriteRune(r)
			lastDash = false
			continue
		}
		if !lastDash {
			b.WriteByte('-')
			lastDash = true
		}
	}
	slug := strings.Trim(b.String(), "-")
	if len(slug) > 32 {
		slug = strings.Trim(slug[:32], "-")
	}
	if slug == "" {
		slug = fmt.Sprintf("agent-%04x", uint32(time.Now().UnixNano())&0xffff)
	}
	return slug
}
