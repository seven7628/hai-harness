// Package mcp 实现 MCP（Model Context Protocol）客户端集成：
// 配置解析（mcpServers 段，Claude Code 兼容格式；**分层加载**：用户级 + 项目级，
// 见 Layer/LoadLayers/Merge）、单服务器生命周期（惰性连接/Ping/关闭，mcp-go 客户端，
// stdio/http/sse 传输）、工具适配器（MCP 工具 → 引擎 tools.Tool，
// mcp__<server>__<tool> 命名）、每工作区一个 Manager（跨会话共享连接，配置变更热重载）。
//
// 分层语义：低优先级层在前传入，同名服务器后层覆盖前层（含 enabled:false 显式关闭）。
// 本包只做「路径 → 合并配置」，层从哪来（用户 settings.json / 项目 .mcp.json）由调用方决定。
//
// 两套入口，按是否需要「损坏恢复」选：
//   - LoadLayers / Merge：无状态纯函数。坏文件 = 该层贡献空（适合一次性解析/测试）。
//   - Loader（loader.go）：有状态，逐层保留上次有效快照——坏 JSON/半写/读失败沿用上次
//     有效内容并报 stale，恢复后自动切回。**产品路径（文件监听热重载）用这个。**
//
// 库选择：mark3labs/mcp-go（社区最成熟，传输全含 in-process 测试传输）。
// 适配层隔离库选择——换库只动本包。
package mcp

import (
	"encoding/json"
	"fmt"
	"os"
	"strings"
)

// ServerConfig 单个 MCP 服务器配置（与 Claude Code ~/.claude.json 的 mcpServers 同构，
// 用户可跨工具拷贝配置）。Type 取值 "stdio" | "http" | "streamable_http" | "sse"
// （"streamable-http" 为别名，见 Transport* 常量）。
//
//	{
//	  "name": { "type": "stdio", "command": "npx", "args": ["-y", "@x/y"],
//	            "env": {"TOKEN": "..."} },
//	  "remote": { "type": "http", "url": "http://localhost:8080/mcp",
//	              "headers": {"Authorization": "Bearer ..."} }
//	}
type ServerConfig struct {
	Type    string            `json:"type"`              // stdio（默认）| http | streamable_http | sse
	Command string            `json:"command,omitempty"` // stdio 子进程命令
	Args    []string          `json:"args,omitempty"`
	Env     map[string]string `json:"env,omitempty"` // stdio 子进程附加环境（继承父进程环境）
	URL     string            `json:"url,omitempty"` // http/sse 端点
	// Headers 远端传输（http/streamable_http/sse）每次请求附带的 HTTP 头。
	//
	// 为什么必须有它：绝大多数托管 MCP 端点（自建网关 / SaaS）用 Authorization
	// 把关，没有自定义头就只能连「无鉴权」的本地服务器——「http 模式不支持 Header
	// 设置，导致链接无法成功」正是这个缺口。值与 env 同一决策：**明文存
	// settings.json**（用户自己填的凭证，桌面端有设置面板；不引入 ${VAR} 展开）。
	//
	// 仅远端传输使用：stdio 是子进程，没有 HTTP 头这一层（写了不报错，但无效果——
	// 与 Claude Code 的字段语义一致：该字段只在 http/sse 条目上有意义）。
	Headers map[string]string `json:"headers,omitempty"`
	// Enabled 显式关闭（false）：工具不注册、不连接。nil = 默认启用。
	Enabled *bool `json:"enabled,omitempty"`
	// Exposure 该 server 全部工具的暴露档位（config 层词汇，与引擎档 tools.ToolExposure
	// 是两套，折法见 mcp/tool.go 的 toToolExposure）：
	//
	//	direct   直接声明给模型（= Claude Code 的默认行为；工具多时会撑爆工具表）
	//	codemode 可被 codemode 脚本调用，不写进 codemode 描述（由哪个工具负责激活）
	//	deferred 同上（两者在引擎侧**同一档**）；由 tool_search 现查
	//	hidden   撤下（不声明、不进描述、脚本内也不可达）
	//
	// 空 = **未声明**（不 materialize 成具体档位）：有效档位由适配器侧解析 ——
	// Manager.DefaultExposure（宿主的装配决策）优先，未设则落到包级出厂默认 deferred
	// （既不进模型工具表、也不进 codemode 描述 —— 否则几十个 server 的工具描述会灌进
	// codemode 描述并随连接/断线抖动，provider 前缀缓存当场失效 = pi #10212；设计文档 §18）。
	//
	// 为什么不在这里就把空写成 "deferred"：那会把「用户说了 deferred」与「用户什么都没说」
	// 混成一件事，宿主的装配决策（激活通道未上线时该用 direct，见 Manager.DefaultExposure）
	// 就永远轮不到 —— 而 deferred 在通道上线前等价于 MCP 对模型整体不可达。
	//
	// browser_* 例外、行为不变：plugin/browser 的 wrappedTool 不转发 Exposure（见其 wrapper.go）。
	//
	// 现状（2026-10，Wave 3 装配）：desktop/bridge 按 codemode 开关**条件化**设置它 ——
	// codemode 激活（searchTools 可用）时 = tools.ExposureDeferred，未激活时 = tools.ExposureDirect
	//（通道不在时落 deferred 等于把 MCP 对模型整体不可达）。见 desktop/bridge/codemode.go 的
	// mcpDefaultExposure / applyMCPDefaultExposure 与实施规范 §7.11/§7.17。
	Exposure string `json:"exposure,omitempty"`
}

// 传输类型常量（归一化后的权威取值）。
//
// streamable-http（连字符）是 Claude Code / 部分文档里 `http` 的**别名**，仓库里也
// 存在 `streamable_http` 的写法，三者语义完全相同 = 同一个 mcp-go StreamableHTTP
// 传输。归一化放在 Validate 一处（唯一权威，V2 P1-PROTOCOL-06）：写任一种都能连上，
// 归一后 Type 只剩一种取值 —— 下游（buildTransport / Status / 面板）不必各自再兜。
const (
	TransportStdio          = "stdio"
	TransportHTTP           = "http" // 也接受 streamable_http / streamable-http（同一传输的两个别名）
	TransportSSE            = "sse"
	transportStreamableHTTP = "streamable_http"
	transportStreamableDash = "streamable-http"
)

// mcpTransportAliases 别名 → 权威取值（键为小写去空白后的 type）。
var mcpTransportAliases = map[string]string{
	TransportStdio:          TransportStdio,
	TransportHTTP:           TransportHTTP,
	transportStreamableHTTP: TransportHTTP, // streamable_http = http（同一传输）
	transportStreamableDash: TransportHTTP, // streamable-http（Claude Code 别名）
	TransportSSE:            TransportSSE,
}

// transportTypesHint 错误提示里的类型列举（面板与文档共用同一句话的口径）。
const transportTypesHint = "stdio/http/streamable_http/sse"

// normalizeTransport 归一化传输类型：空 = stdio（Claude Code 同约定），
// 别名折叠（streamable_http / streamable-http → http），未知类型报错。
func normalizeTransport(raw string) (string, error) {
	v := strings.ToLower(strings.TrimSpace(raw))
	if v == "" {
		return TransportStdio, nil
	}
	if t, ok := mcpTransportAliases[v]; ok {
		return t, nil
	}
	// 容错：分隔符写法混用（streamable HTTP / streamablehttp）不作静默兜底 ——
	// 与 exposure 的口径一致：写错的配置要么生效要么报错，不猜（V2 P1-PROTOCOL-06）。
	return "", fmt.Errorf("mcp 未知 type %q（支持 %s）", raw, transportTypesHint)
}

// mcpExposureValues 配置档合法值（顺序 = 错误提示里的列举顺序）。
var mcpExposureValues = []string{"direct", "codemode", "deferred", "hidden"}

// defaultMCPExposure 出厂默认档位（见 ServerConfig.Exposure 注释）。
const defaultMCPExposure = "deferred"

// normalizeExposure 归一 + 校验 exposure 字段：空 = 保持空（未声明，有效档由适配器解析），
// 非法值**明确报错**。
//
// 为什么不静默降级到 deferred：档位直接决定暴露面，一个拼写错误（"defrred"）静默按
// deferred 处理时，用户以为自己写了 hidden（撤下）却仍可被脚本调用 —— 与 Validate 对
// type 的口径一致（V2 P1-PROTOCOL-06）：写错的配置要么生效要么报错，不猜。
// 代价：坏配置的 server 整条被跳过（Merge/loadFile 的既有语义），这正是「明确」的信号。
func normalizeExposure(raw string) (string, error) {
	v := strings.ToLower(strings.TrimSpace(raw))
	if v == "" {
		return "", nil // 未声明：留给适配器解析（Manager.DefaultExposure → 包级默认）
	}
	for _, ok := range mcpExposureValues {
		if v == ok {
			return v, nil
		}
	}
	return "", fmt.Errorf("mcp 未知 exposure %q（支持 %s；缺省 = %s）",
		raw, strings.Join(mcpExposureValues, "/"), defaultMCPExposure)
}

// IsEnabled 解析启用状态（缺省 true）。
func (c ServerConfig) IsEnabled() bool {
	return c.Enabled == nil || *c.Enabled
}

// Validate 配置校验：类型合法 + 按类型补全必填字段。返回可直接使用的归一化配置。
func (c ServerConfig) Validate() (ServerConfig, error) {
	typ, err := normalizeTransport(c.Type)
	if err != nil {
		return c, err
	}
	switch typ {
	case TransportStdio:
		// 有 url 却没有 type：几乎总是「远端服务器漏写 type」（Claude Code 同款错误，
		// 它的原文是 `has a "url" but no "type"`）。不特别指出的话，下面的
		// 「缺少 command」会把用户引向完全错误的方向（去填命令）。
		if strings.TrimSpace(c.Type) == "" && strings.TrimSpace(c.URL) != "" {
			return c, fmt.Errorf("mcp 服务器有 url 但没写 type：远端服务器请写 \"type\": \"http\"（或 sse）")
		}
		if strings.TrimSpace(c.Command) == "" {
			return c, fmt.Errorf("mcp stdio 服务器缺少 command")
		}
	case TransportHTTP, TransportSSE:
		if strings.TrimSpace(c.URL) == "" {
			return c, fmt.Errorf("mcp %s 服务器缺少 url", typ)
		}
	}
	exp, err := normalizeExposure(c.Exposure)
	if err != nil {
		return c, err
	}
	c.Type = typ
	c.Exposure = exp
	return c, nil
}

// ValidateServerName 校验 MCP 服务器名（引擎工具名前缀的一部分）。
//
// 规则：1-64 字符；首字符字母/数字；其余只允许 [A-Za-z0-9._-]；**不得包含 "__"**。
//
// 为什么禁 "__"：引擎名是 "mcp__<server>__<tool>" 的**裸拼接**，分隔符就是 "__"。
// server 名含 "__" 时，(server="a__b", tool="c") 与 (server="a", tool="b__c") 会拼出
// 同一个引擎名，后者注册时静默覆盖前者（Engine.RegisterTool 后写覆盖先写），表现是
// 「某个工具突然不见了/不是我要的那个」。禁掉之后，解析 "mcp__" 之后第一个 "__" 就是
// server 名的结束，映射是单射的，工具名天然可区分。
//
// 存量配置（文件里已有 "__"）**不在这里硬拒**：Merge/SetConfig 仍按原名加载（避免升级
// 即断），由 ServerStatus.NameWarning 在 mcp_list / 日志里提示改名；UI 保存（mcp_set）
// 走 parseMCPConfig 的强校验，不允许再新增这种名字。
func ValidateServerName(name string) error {
	if name == "" {
		return fmt.Errorf("mcp: 服务器名不能为空")
	}
	if len(name) > 64 {
		return fmt.Errorf("mcp: 服务器名 %q 过长（>64 字符）", name)
	}
	if strings.Contains(name, "__") {
		return fmt.Errorf("mcp: 服务器名 %q 不能包含 \"__\"（工具名分隔符；会与其它服务器的工具撞名）", name)
	}
	for i, r := range name {
		ok := r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == '.' || r == '_' || r == '-'
		if !ok {
			return fmt.Errorf("mcp: 服务器名 %q 含非法字符 %q（只允许字母/数字/._-）", name, r)
		}
		if i == 0 && !(r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9') {
			return fmt.Errorf("mcp: 服务器名 %q 必须以字母或数字开头", name)
		}
	}
	return nil
}

// NameWarning 存量配置的服务器名告警（空 = 合规）。不阻断加载，只让 mcp_list / 日志 /
// 项目视图可见（bridge 的 mcp_project_set 视图也要用，故导出）。
func NameWarning(name string) string {
	if err := ValidateServerName(name); err != nil {
		return err.Error()
	}
	return ""
}

// Layer 一个配置层：文件路径 + 来源标签。低优先级层在前传给 LoadLayers/Merge。
// Source 只用于展示与诊断（ServerStatus.Source → mcp_list 的 source 字段），
// 不参与连接与差分语义——同名服务器来自哪一层对连接行为无影响。
type Layer struct {
	Path   string // settings.json / .mcp.json 路径；缺文件 = 该层贡献空
	Source string // 来源标签，如 "user"（用户级）| "project"（项目级）；可空
}

// LoadLayers 分层加载 mcpServers 段并合并（低 → 高优先级，同名后层覆盖前层）。
// 返回合并配置与每个服务器名的胜出来源标签（来自哪一层）。
// 全部层贡献空 → (nil, nil)（与单层 LoadConfig 同语义：SetConfig(nil) 即空配置）。
//
// 无状态：坏文件 → 该层贡献空（不保留上次有效）。需要损坏恢复语义用 Loader。
//
// 典型调用（bridge）：用户级 ~/.go-code/settings.json < 项目级 {ws}/.mcp.json
// < 项目级 {ws}/.go-code/settings.json —— 项目层可整体覆盖或经 enabled:false 关闭
// 用户层同名服务器。
func LoadLayers(layers ...Layer) (map[string]ServerConfig, map[string]string) {
	return Merge(nil, "", layers...)
}

// Merge 把分层叠加到 base（最低优先级，如 UI 刚保存、尚未落盘的用户层配置）之上：
// 逐层解析 + 校验，同名后层覆盖前层。返回合并配置与每个服务器名的胜出来源标签。
//
// 无状态：坏文件 → 该层贡献空（需要损坏恢复语义用 Loader.LoadWithBase）。
//
// 校验统一（V2 P1-PROTOCOL-06）：非法项跳过（不静默按 stdio 处理），其余正常。
// 因此「项目层写坏的覆盖项」不生效——用户层同名服务器保持原样（坏配置不改变行为）。
func Merge(base map[string]ServerConfig, baseSource string, layers ...Layer) (map[string]ServerConfig, map[string]string) {
	out := make(map[string]ServerConfig, len(base))
	src := make(map[string]string, len(base))
	for name, c := range base {
		if strings.TrimSpace(name) == "" {
			continue
		}
		norm, err := c.Validate()
		if err != nil {
			continue
		}
		out[name] = norm
		src[name] = baseSource
	}
	for _, l := range layers {
		for name, c := range loadFile(l.Path) {
			out[name] = c
			src[name] = l.Source
		}
	}
	if len(out) == 0 {
		return nil, nil
	}
	return out, src
}

// LoadConfig 单文件加载（兼容旧调用）= LoadLayers 单层。
func LoadConfig(settingsPath string) map[string]ServerConfig {
	cfg, _ := LoadLayers(Layer{Path: settingsPath})
	return cfg
}

// loadFile 解析单个配置文件（Electron main 写盘、bridge 读盘同源）。
// 缺文件 / 无该段 / 解析失败 → nil（不报错，MCP 功能降级）。
func loadFile(path string) map[string]ServerConfig {
	if strings.TrimSpace(path) == "" {
		return nil
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil
	}
	var v struct {
		MCPServers map[string]ServerConfig `json:"mcpServers"`
	}
	if err := json.Unmarshal(raw, &v); err != nil {
		return nil
	}
	out := make(map[string]ServerConfig, len(v.MCPServers))
	for name, cfg := range v.MCPServers {
		if strings.TrimSpace(name) == "" {
			continue
		}
		norm, err := cfg.Validate()
		if err != nil {
			continue // 坏配置跳过（其余正常）
		}
		out[name] = norm
	}
	return out
}
