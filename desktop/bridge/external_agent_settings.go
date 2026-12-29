package main

// external_agent_settings.go — 外部智能体配置（settings.json 顶层 externalAgents 段）。
//
// 形状：{"<agent-id>": {"enabled","name","description?","command","args","env","auto_approve"}}。
// 缺文件 / 坏 JSON / 单条无效都按默认（空表）处理，绝不报错；写盘走 patchJSONFile
// （原子替换 + 保留无关顶层键 + 未识别字段按名合并）。

import (
	"encoding/json"
	"os"
	"strings"

	"github.com/seven7628/hai-harness/desktop/externalagent"
)

const externalAgentsSettingsKey = "externalAgents"

var externalAgentKnownFields = map[string]bool{
	"enabled":      true,
	"name":         true,
	"description":  true,
	"command":      true,
	"args":         true,
	"env":          true,
	"auto_approve": true,
}

// externalAgentSettings 是磁盘上一条外部智能体配置。
type externalAgentSettings struct {
	Enabled     bool              `json:"enabled"`
	Name        string            `json:"name"`
	Description string            `json:"description,omitempty"`
	Command     string            `json:"command"`
	Args        []string          `json:"args"`
	Env         map[string]string `json:"env"`
	AutoApprove bool              `json:"auto_approve"`
}

// resolvedExternalAgent 是内置目录 + 用户配置合并后的运行期视图。
type resolvedExternalAgent struct {
	ID          string
	Name        string
	Description string
	Icon        string
	Source      string // builtin | custom
	Command     string
	Args        []string
	Env         map[string]string
	Enabled     bool
	AutoApprove bool
}

// loadExternalAgentSettings 读取配置；任何缺失/非法都返回空表（不报错）。
func loadExternalAgentSettings() map[string]externalAgentSettings {
	out := map[string]externalAgentSettings{}
	path := homeCfgPath("settings.json")
	raw, err := os.ReadFile(path)
	if err != nil {
		return out
	}
	var root struct {
		ExternalAgents json.RawMessage `json:"externalAgents"`
	}
	if json.Unmarshal(raw, &root) != nil || len(root.ExternalAgents) == 0 {
		return out
	}
	var entries map[string]json.RawMessage
	if json.Unmarshal(root.ExternalAgents, &entries) != nil {
		return out
	}
	for id, entry := range entries {
		id = strings.TrimSpace(id)
		if id == "" {
			continue
		}
		var s externalAgentSettings
		if json.Unmarshal(entry, &s) != nil {
			continue
		}
		s.Name = strings.TrimSpace(s.Name)
		s.Description = strings.TrimSpace(s.Description)
		s.Command = strings.TrimSpace(s.Command)
		if s.Args != nil {
			s.Args = cleanExternalAgentArgs(s.Args)
		}
		out[id] = s
	}
	return out
}

// saveExternalAgentSettings 原子写 externalAgents 段；其余顶层键与条目里的未识别字段保留。
func saveExternalAgentSettings(settings map[string]externalAgentSettings) error {
	path := homeCfgPath("settings.json")
	normalized := make(map[string]externalAgentSettings, len(settings))
	for id, s := range settings {
		id = strings.TrimSpace(id)
		if id == "" {
			continue
		}
		s.Name = strings.TrimSpace(s.Name)
		s.Description = strings.TrimSpace(s.Description)
		s.Command = strings.TrimSpace(s.Command)
		s.Args = cleanExternalAgentArgs(s.Args)
		if s.Env == nil {
			s.Env = map[string]string{}
		}
		normalized[id] = s
	}
	model := make(map[string]json.RawMessage, len(normalized))
	for id, s := range normalized {
		b, err := json.Marshal(s)
		if err != nil {
			return err
		}
		model[id] = b
	}
	prev := rawSection(path, externalAgentsSettingsKey)
	merged := mergeUnknownByName(model, prev, externalAgentKnownFields)
	return patchJSONFile(path, map[string]any{externalAgentsSettingsKey: merged})
}

func cleanExternalAgentArgs(args []string) []string {
	out := make([]string, 0, len(args))
	for _, a := range args {
		if strings.TrimSpace(a) == "" {
			continue
		}
		out = append(out, a)
	}
	return out
}

func cloneExternalAgentStringMap(in map[string]string) map[string]string {
	out := make(map[string]string, len(in))
	for k, v := range in {
		out[k] = v
	}
	return out
}

// resolveExternalAgent 合并内置目录与用户配置；未知 id 返回 false。
func resolveExternalAgent(id string) (resolvedExternalAgent, bool) {
	return resolveExternalAgentWith(id, loadExternalAgentSettings())
}

func resolveExternalAgentWith(id string, settings map[string]externalAgentSettings) (resolvedExternalAgent, bool) {
	id = strings.TrimSpace(id)
	if id == "" {
		return resolvedExternalAgent{}, false
	}
	st, hasSettings := settings[id]
	if entry, ok := externalagent.LookupBuiltin(id); ok {
		r := resolvedExternalAgent{
			ID:          entry.ID,
			Name:        entry.Name,
			Description: entry.Description,
			Icon:        entry.Icon,
			Source:      "builtin",
			Command:     entry.Command,
			Args:        cleanExternalAgentArgs(entry.Args),
			Env:         map[string]string{},
		}
		if hasSettings {
			applyExternalAgentSettings(&r, st, true)
		}
		if r.Args == nil {
			r.Args = []string{}
		}
		if r.Env == nil {
			r.Env = map[string]string{}
		}
		return r, true
	}
	if hasSettings {
		r := resolvedExternalAgent{ID: id, Source: "custom", Args: []string{}, Env: map[string]string{}}
		applyExternalAgentSettings(&r, st, false)
		if strings.TrimSpace(r.Name) == "" {
			r.Name = id
		}
		if r.Args == nil {
			r.Args = []string{}
		}
		if r.Env == nil {
			r.Env = map[string]string{}
		}
		return r, true
	}
	return resolvedExternalAgent{}, false
}

// applyExternalAgentSettings 用用户配置覆盖解析结果。内置条目允许局部覆盖（空字段保留目录默认）；
// 自定义条目完全以配置为准。
func applyExternalAgentSettings(r *resolvedExternalAgent, st externalAgentSettings, builtin bool) {
	r.Enabled = st.Enabled
	r.AutoApprove = st.AutoApprove
	if builtin {
		if st.Name != "" {
			r.Name = st.Name
		}
		if st.Description != "" {
			r.Description = st.Description
		}
		if st.Command != "" {
			r.Command = st.Command
		}
		if st.Args != nil {
			r.Args = cleanExternalAgentArgs(st.Args)
		}
		if st.Env != nil {
			r.Env = cloneExternalAgentStringMap(st.Env)
		}
		return
	}
	r.Name = st.Name
	r.Description = st.Description
	r.Command = st.Command
	r.Args = cleanExternalAgentArgs(st.Args)
	r.Env = cloneExternalAgentStringMap(st.Env)
}
