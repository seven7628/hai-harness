package main

// surface_web_server.go —— scope=global 的插件工具：宿主直连插件服务的通道。
//
// 为什么需要这条通道（2026-12 报障：Lens 的 17 个工具「注册进全局了但一调就报
// no active plugin run」）：
//
//	老通道 = plugin__<id>__<tool> → tool.call 事件 → 插件页面 → tool.result
//	         ↑ 要求「插件自己发起的 run」+ 面板在场。项目会话里两者都没有。
//
// 声明了 `web.tool_api` 的插件改走 HTTP：宿主 POST `{tool,args}` 到
// `<web.url><tool_api>`，拿回 `{ok,result|error}`。与面板开没开、有没有 run 都无关 ——
// 插件服务本身（web.start 拉起的那个进程）就是执行者。
//
// 三条纪律：
//  1. **服务由宿主拉起，也由宿主收尾**（stopSurfaceWebServers 在 shutdownAll 里）。
//     Electron 的 ensurePluginServer 探活优先，看到已起的服务会复用而不是再 spawn 一个；
//  2. **只连 web.url 的 origin**：tool_api 安装期已判成相对路径（validateSurfaceToolAPI），
//     这里不再接受任何绝对 URL，避免 manifest 把宿主变成任意地址的代理；
//  3. **失败要能指向原因**：连不上 / 非 200 / 插件回 ok:false，三种文案各不相同，
//     且带上服务日志尾部 —— 否则模型只会反复重试同一条工具。

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

const (
	// surfaceWebProbeTimeout 单次探活的超时（与 Electron 的 700ms 同一口径：
	// 探活是「现在就起没起」，不是「等它起」）。
	surfaceWebProbeTimeout = 700 * time.Millisecond
	// surfaceWebPollInterval 等服务就绪的轮询间隔。
	surfaceWebPollInterval = 120 * time.Millisecond
	// surfaceWebLogLines 诊断保留的日志行数（只用来解释失败，不落盘）。
	surfaceWebLogLines = 40
	// surfaceWebMaxResponse 一次工具结果的上限（§8.3：工具结果 ≤64 KiB）。
	surfaceWebMaxResponse = 64 << 10
	// surfaceWebStopGrace 收尾时 SIGTERM → SIGKILL 的宽限。
	surfaceWebStopGrace = 2 * time.Second
)

// surfaceWebServers 进程级的插件服务表（懒开）。
type surfaceWebServers struct {
	mu      sync.Mutex
	procs   map[string]*surfaceWebProc
	started map[string]chan struct{} // 单飞：同一插件的并发调用只 spawn 一次
}

type surfaceWebProc struct {
	cmd     *exec.Cmd
	baseURL string
	logs    *surfaceWebLogs
	// done 在进程退出（Wait 返回）后关闭：收尾时据此判断「要不要补一刀 SIGKILL」，
	// 而不是去读 ProcessState（那是在 Wait 之外读它的数据竞争）。
	done chan struct{}
}

// surfaceWebLogs 子进程输出的环形缓冲（只留最后 N 行）。
type surfaceWebLogs struct {
	mu    sync.Mutex
	lines []string
}

func (l *surfaceWebLogs) add(s string) {
	s = strings.TrimRight(s, "\r\n")
	if s == "" {
		return
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	l.lines = append(l.lines, s)
	if len(l.lines) > surfaceWebLogLines {
		l.lines = l.lines[len(l.lines)-surfaceWebLogLines:]
	}
}

func (l *surfaceWebLogs) tail() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	if len(l.lines) == 0 {
		return ""
	}
	return strings.Join(l.lines, "\n")
}

// ensureSurfaceWebServer 确保插件的服务就绪，返回 base URL（不带尾斜杠）。
//
// 三条路径：已在表里且进程活着 → 直接用；探活成功（用户/其它宿主起的）→ 记账复用；
// 都不行 → spawn 并轮询 health（上限 manifest.start.timeout_ms，缺省 20s）。
func (m *manager) ensureSurfaceWebServer(id string, mf surfaceManifest) (string, error) {
	if mf.Web == nil {
		return "", fmt.Errorf("插件 %s 没有 web 声明", id)
	}
	base := strings.TrimRight(strings.TrimSpace(mf.Web.URL), "/")
	if base == "" {
		return "", fmt.Errorf("插件 %s 的 web.url 为空", id)
	}
	if mf.Web.Start == nil {
		// 没有 start = 服务由用户自己跑：探活一次，活着就用，不活着如实报错。
		if surfaceWebHealthy(base, "") {
			return base, nil
		}
		return "", fmt.Errorf("插件 %s 的服务 %s 未就绪（manifest 没有 web.start，宿主无法代起）", id, base)
	}

	// 单飞：同一插件的并发工具调用只 spawn 一次，其余等同一把闸。
	m.surfaceWeb.mu.Lock()
	if m.surfaceWeb.procs == nil {
		m.surfaceWeb.procs = map[string]*surfaceWebProc{}
		m.surfaceWeb.started = map[string]chan struct{}{}
	}
	if p := m.surfaceWeb.procs[id]; p != nil {
		alive := true
		if p.done != nil {
			select {
			case <-p.done:
				alive = false
			default:
			}
		}
		if alive && surfaceWebHealthy(base, mf.Web.Start.Health) {
			m.surfaceWeb.mu.Unlock()
			return base, nil
		}
		delete(m.surfaceWeb.procs, id)
	}
	if ch := m.surfaceWeb.started[id]; ch != nil {
		m.surfaceWeb.mu.Unlock()
		<-ch
		m.surfaceWeb.mu.Lock()
		p := m.surfaceWeb.procs[id]
		m.surfaceWeb.mu.Unlock()
		if p == nil {
			return "", fmt.Errorf("插件 %s 的服务启动失败", id)
		}
		return p.baseURL, nil
	}
	ch := make(chan struct{})
	m.surfaceWeb.started[id] = ch
	m.surfaceWeb.mu.Unlock()

	proc, err := m.spawnSurfaceWebServer(id, mf, base)

	m.surfaceWeb.mu.Lock()
	delete(m.surfaceWeb.started, id)
	if err == nil {
		m.surfaceWeb.procs[id] = proc
	}
	m.surfaceWeb.mu.Unlock()
	close(ch)
	if err != nil {
		return "", err
	}
	return base, nil
}

// spawnSurfaceWebServer 起一个服务并等到 health 通过。
func (m *manager) spawnSurfaceWebServer(id string, mf surfaceManifest, base string) (*surfaceWebProc, error) {
	start := *mf.Web.Start
	dir, err := m.surfacePluginDir(id)
	if err != nil {
		return nil, err
	}
	cwd, err := surfaceWebCwd(dir, start.Cwd)
	if err != nil {
		return nil, fmt.Errorf("插件 %s 的 web.start.cwd 非法：%w", id, err)
	}
	cmd := exec.Command(start.Command, start.Args...)
	cmd.Dir = cwd
	cmd.Env = surfaceWebEnv(start.Env)
	logs := &surfaceWebLogs{}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return nil, fmt.Errorf("插件 %s 的服务 stdout 管道：%w", id, err)
	}
	stderr, err := cmd.StderrPipe()
	if err != nil {
		return nil, fmt.Errorf("插件 %s 的服务 stderr 管道：%w", id, err)
	}
	surfaceWebSetProcGroup(cmd)
	if err := cmd.Start(); err != nil {
		return nil, fmt.Errorf("插件 %s 的服务启动失败（%s）：%w", id, start.Command, err)
	}
	go surfaceWebDrain(stdout, logs)
	go surfaceWebDrain(stderr, logs)
	proc := &surfaceWebProc{cmd: cmd, baseURL: base, logs: logs, done: make(chan struct{})}
	// 进程退出 = 服务没了：从表里摘掉（下一次调用重新 spawn），但**不**在这里杀。
	go func() {
		_ = cmd.Wait()
		close(proc.done)
		m.surfaceWeb.mu.Lock()
		if cur := m.surfaceWeb.procs[id]; cur == proc {
			delete(m.surfaceWeb.procs, id)
		}
		m.surfaceWeb.mu.Unlock()
	}()

	timeout := time.Duration(start.TimeoutMS) * time.Millisecond
	if timeout <= 0 {
		timeout = surfaceWebStartDefaultTimeout()
	}
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if surfaceWebHealthy(base, start.Health) {
			return proc, nil
		}
		select {
		case <-proc.done: // 已经退出，再等没有意义
			deadline = time.Now()
		default:
			time.Sleep(surfaceWebPollInterval)
		}
	}
	surfaceWebKill(proc)
	tail := logs.tail()
	if tail == "" {
		tail = "（服务没有任何输出）"
	}
	return nil, fmt.Errorf("插件 %s 的服务在 %s 内未就绪（health=%s）\n%s", id, timeout, surfaceWebHealthURL(base, start.Health), tail)
}

// stopSurfaceWebServers 宿主退出前收尾：杀掉**由我们拉起**的服务（外部服务不动）。
func (m *manager) stopSurfaceWebServers() {
	m.surfaceWeb.mu.Lock()
	procs := m.surfaceWeb.procs
	m.surfaceWeb.procs = map[string]*surfaceWebProc{}
	m.surfaceWeb.mu.Unlock()
	for _, p := range procs {
		surfaceWebKill(p)
	}
}

// callSurfaceToolHTTP 通过插件服务执行一次工具调用。
//
// 契约（与 templates/surface-web-server 的示例服务一致）：
//
//	POST <web.url><tool_api>  {"tool":"<name>","args":{...}}
//	200                       {"ok":true,"result":"..."} | {"ok":false,"error":"..."}
func (m *manager) callSurfaceToolHTTP(ctx context.Context, id, tool string, args json.RawMessage, timeout time.Duration) (string, error) {
	mf, err := m.surfaces.Manifest(id)
	if err != nil {
		return "", fmt.Errorf("读不到插件 %s 的 manifest：%w", id, err)
	}
	if mf.Web == nil || strings.TrimSpace(mf.Web.ToolAPI) == "" {
		return "", fmt.Errorf("插件 %s 未声明 web.tool_api，无法由宿主直连执行", id)
	}
	base, err := m.ensureSurfaceWebServer(id, mf)
	if err != nil {
		return "", err
	}
	body, err := json.Marshal(map[string]any{"tool": tool, "args": args})
	if err != nil {
		return "", fmt.Errorf("工具参数序列化失败：%w", err)
	}
	url := base + strings.TrimSpace(mf.Web.ToolAPI)
	if ctx == nil {
		ctx = context.Background()
	}
	if timeout > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, timeout)
		defer cancel()
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewReader(body))
	if err != nil {
		return "", fmt.Errorf("构造插件请求失败：%w", err)
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := surfaceWebHTTPClient().Do(req)
	if err != nil {
		return "", fmt.Errorf("插件 %s 的服务不可达（%s）：%v", id, url, err)
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, surfaceWebMaxResponse+1))
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("插件 %s 返回 HTTP %d：%s", id, resp.StatusCode, clipSurfaceWebText(string(raw), 400))
	}
	var out struct {
		OK     bool   `json:"ok"`
		Result string `json:"result"`
		Error  string `json:"error"`
	}
	if err := json.Unmarshal(raw, &out); err != nil {
		return "", fmt.Errorf("插件 %s 的结果不是合法 JSON：%s", id, clipSurfaceWebText(string(raw), 400))
	}
	if !out.OK {
		msg := strings.TrimSpace(out.Error)
		if msg == "" {
			msg = "插件没有给出 error 文本"
		}
		return "", fmt.Errorf("%s", msg)
	}
	text := out.Result
	if len(text) > surfaceWebMaxResponse {
		text = clipSurfaceWebText(text, surfaceWebMaxResponse) + "\n…[truncated: 插件工具结果超过 64 KiB 上限，已截断]"
	}
	return text, nil
}

// surfacePluginDir 插件在磁盘上的目录（dev 安装是软链，realpath 后使用）。
func (m *manager) surfacePluginDir(id string) (string, error) {
	dir := filepath.Join(m.surfaces.Dir(), id)
	real, err := filepath.EvalSymlinks(dir)
	if err != nil {
		return "", fmt.Errorf("插件 %s 的目录不可用（%s）：%w", id, dir, err)
	}
	info, err := os.Stat(real)
	if err != nil || !info.IsDir() {
		return "", fmt.Errorf("插件 %s 的目录不是目录：%s", id, real)
	}
	return real, nil
}

// surfaceWebCwd 解析 start.cwd：相对路径必须在插件目录内（realpath 后比一次），
// 绝对路径是 manifest 里显式写死的逃生门（React 源码常在另一个仓库）。
func surfaceWebCwd(pluginDir, cwd string) (string, error) {
	// 先 realpath 基准目录：macOS 的 /var → /private/var 让「未解析的插件目录」与
	// 「解析后的子目录」天然不同前缀，不归一的话每个相对 cwd 都会被误判成逃逸。
	base, err := filepath.EvalSymlinks(pluginDir)
	if err != nil {
		return "", fmt.Errorf("插件目录不可用：%s", pluginDir)
	}
	pluginDir = base
	raw := strings.TrimSpace(cwd)
	if raw == "" {
		return pluginDir, nil
	}
	if !filepath.IsAbs(raw) {
		for _, seg := range strings.FieldsFunc(raw, func(r rune) bool { return r == '/' || r == '\\' }) {
			if seg == ".." {
				return "", fmt.Errorf("cwd 不许上跳（..）：%s", raw)
			}
		}
	}
	dir := raw
	if !filepath.IsAbs(dir) {
		dir = filepath.Join(pluginDir, dir)
	}
	real, err := filepath.EvalSymlinks(dir)
	if err != nil {
		return "", fmt.Errorf("cwd 不存在：%s", dir)
	}
	info, err := os.Stat(real)
	if err != nil || !info.IsDir() {
		return "", fmt.Errorf("cwd 不是目录：%s", dir)
	}
	if !filepath.IsAbs(raw) {
		rel, err := filepath.Rel(pluginDir, real)
		if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
			return "", fmt.Errorf("cwd 经软链逃出了插件目录：%s", raw)
		}
	}
	return real, nil
}

// surfaceWebEnv 插件服务的最小环境：启动必需项 + manifest.start.env 显式覆盖。
//
// 为什么不透传全部环境：宿主进程里有 provider key、bridge token、调试开关 —— 一份
// manifest 就能把它们读走。与 Electron 的 baseServerEnv 同一口径。
func surfaceWebEnv(extra map[string]string) []string {
	keys := []string{"PATH", "HOME", "USER", "LOGNAME", "TMPDIR", "TMP", "TEMP", "LANG", "LC_ALL", "LC_CTYPE", "SHELL"}
	env := make([]string, 0, len(keys)+len(extra))
	for _, k := range keys {
		if v := os.Getenv(k); v != "" {
			env = append(env, k+"="+v)
		}
	}
	for k, v := range extra {
		env = append(env, k+"="+v)
	}
	return env
}

// surfaceWebHealthURL 拼探活地址：health 是相对 web.url 的路径（缺省 `/`）。
func surfaceWebHealthURL(base, health string) string {
	h := strings.TrimSpace(health)
	if h == "" {
		h = "/"
	}
	if !strings.HasPrefix(h, "/") {
		h = "/" + h
	}
	return base + h
}

// surfaceWebHealthy 探活：<500 视为起来了（与 Electron 的 probe 同一判据）。
func surfaceWebHealthy(base, health string) bool {
	ctx, cancel := context.WithTimeout(context.Background(), surfaceWebProbeTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, surfaceWebHealthURL(base, health), nil)
	if err != nil {
		return false
	}
	resp, err := surfaceWebHTTPClient().Do(req)
	if err != nil {
		return false
	}
	defer resp.Body.Close()
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
	return resp.StatusCode < 500
}

// surfaceWebHTTPClient 探活/工具调用共用的客户端：**不走**环境代理。
//
// 为什么要禁代理：企业网常见 HTTP_PROXY，而 127.0.0.1 被代理转发时会变成「服务不可达」
// —— 那是最难查的一类（curl 直连好着，宿主就是连不上）。
func surfaceWebHTTPClient() *http.Client {
	return &http.Client{
		Timeout: 0, // 由 ctx 控制
		Transport: &http.Transport{
			Proxy:             nil,
			DisableKeepAlives: true,
		},
	}
}

// surfaceWebDrain 把子进程输出逐行塞进环形缓冲（不阻塞子进程写）。
func surfaceWebDrain(r io.Reader, logs *surfaceWebLogs) {
	sc := bufio.NewScanner(r)
	sc.Buffer(make([]byte, 0, 64*1024), 256*1024)
	for sc.Scan() {
		logs.add(sc.Text())
	}
}

// clipSurfaceWebText 截断人读文本（失败原因/半份响应），保留头尾。
//
// 按 **rune** 截：插件的中文错误信息按字节切会切出半个汉字（非法 UTF-8），
// 而这段文本会原样进模型的工具错误里。
func clipSurfaceWebText(s string, limit int) string {
	if limit <= 0 {
		return s
	}
	r := []rune(s)
	if len(r) <= limit {
		return s
	}
	head := limit * 3 / 4
	tail := limit - head
	return string(r[:head]) + "…" + string(r[len(r)-tail:])
}

// surfaceWebStartDefaultTimeout manifest.start.timeout_ms 缺省值（与安装期同一常量）。
func surfaceWebStartDefaultTimeout() time.Duration {
	return time.Duration(surfaceWebStartDefaultTimeoutMS) * time.Millisecond
}
