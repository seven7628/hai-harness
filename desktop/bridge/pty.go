// [implemented] 依据 docs/TERMINAL_BRIDGE_SPEC.md §1.3/§1.4/§1.5 与
// 已还原的 components/terminal/{frame,paneMachine}-test.ts 契约实现。
//
// 右栏终端（PTY）——桌面桥控制面 + 数据面。
//
// 控制面（NDJSON，与本进程既有命令同通道）：
//
//	pty_create {workspace, session_id?, cols, rows} → {pty_id, cwd, shell, pid, cols, rows}
//	pty_ticket {pty_id}                             → {url, ticket, expires_in}
//	pty_close  {pty_id}                             → {}
//
// 数据面（WebSocket，path=/pty，一次性 ticket 鉴权）：
//
//	帧格式见 docs/TERMINAL_BRIDGE_SPEC.md §1.2：首字节 0x00 = 控制帧（UTF-8 JSON），
//	否则整帧原样当 PTY 输出/输入。畸形控制帧**回落成数据**，绝不因此断连。
//
// 事件（走既有 event 通道，不是 WS）：pty_changed {pty_id, status, exit_code?, error?}。
package main

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"os"
	"os/exec"
	goruntime "runtime"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/creack/pty"
	"nhooyr.io/websocket"
)

const (
	// ptyCtrlByte 控制帧首字节。与前端 frame.ts 的 CTRL_BYTE 必须一致。
	ptyCtrlByte byte = 0x00
	// ptyTicketTTL 一次性 ticket 有效期：前端拿到即连，30s 足够覆盖建连+重试。
	ptyTicketTTL = 30 * time.Second
	// ptyMaxWriteChunk 单次从 master 读到内存的上限（避免超大帧一次性占满内存）。
	ptyMaxWriteChunk = 32 * 1024
	// ptyHistoryMaxBytes 每个会话保留的回放缓冲上限（滚动窗口的尾部）。
	//
	// 为什么必须有回放：重新接入（切会话 / 切标签再切回）时，前端离开 replaying 的
	// **唯一**路径是收到一条数据帧。空闲 shell 不会再吐字节，所以桥必须把历史重放一遍，
	// 否则面板永久停在「恢复中…」（2026-11-23 现场）。上限保证长会话不会吃满内存。
	ptyHistoryMaxBytes = 256 * 1024
	// ptySubQueue 每个订阅者的待发帧上限（帧 ≤ 32KB，够吸收渲染进程的抖动）。
	ptySubQueue = 256
)

// ptySession 一个存活/已退出的 PTY 会话。master 关闭即视为会话结束。
type ptySession struct {
	id        string
	workspace string
	sessionID string
	shell     string
	cols      uint16
	rows      uint16

	cmd *exec.Cmd
	mf  *os.File // master

	// done 在子进程退出时关闭；exitCode 在关闭前写入（配合同一把 mu 读）。
	done     chan struct{}
	mu       sync.Mutex
	exitCode int
	exited   bool
	closed   bool

	// wmu 串行化对 master 的写入（多个接入方 / 多帧输入）。
	wmu sync.Mutex

	// —— 回放与订阅 ——
	// master 只允许**一个**读者：多个连接各自 Read 会把输出随机瓜分（谁都看不全）。
	// 因此由会话自己的 pump 协程独占读取，写入 hist 供后接入者回放，并广播给所有订阅者。
	hist      []byte
	histLost  bool // 更早的输出已被裁掉 ⇒ 接入时先发 gap
	histLimit int  // 0 = ptyHistoryMaxBytes
	subs      map[*ptySub]struct{}
	ended     bool // 会话已结束：不再接受订阅，已有订阅者的通道被关闭
}

// ptySub 一个接入方（一条 WS 连接）的待发队列。
type ptySub struct {
	ch       chan []byte // 关闭 = 会话结束 / 已摘除
	overflow bool        // 队列满丢过帧：下次写 WS 前补一条 gap（guarded by ptySession.mu）
	closed   bool        // guarded by ptySession.mu
}

// setHistoryLimit 调整回放缓冲上限（仅测试用：把窗口调小以覆盖 gap 分支）。
func (s *ptySession) setHistoryLimit(n int) {
	s.mu.Lock()
	s.histLimit = n
	s.mu.Unlock()
}

// attach 订阅会话：同一把锁里「登记订阅者 + 拷贝历史快照」，
// 于是历史与实时之间**不漏帧、不重复**（登记之前产出的都在 hist 里）。
// ended=true 表示会话已结束：sub 为 nil，调用方回放完补一条 exit 即可。
func (s *ptySession) attach() (sub *ptySub, hist []byte, lost, ended bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	hist = append([]byte(nil), s.hist...)
	lost = s.histLost
	if s.ended {
		return nil, hist, lost, true
	}
	sub = &ptySub{ch: make(chan []byte, ptySubQueue)}
	if s.subs == nil {
		s.subs = map[*ptySub]struct{}{}
	}
	s.subs[sub] = struct{}{}
	return sub, hist, lost, false
}

// detach 摘除订阅者并关闭它的队列（写协程据此收尾，不会泄漏）。
// 会话已经结束时 subs 已被清空，delete/close 都是安全的重复操作。
func (s *ptySession) detach(sub *ptySub) {
	if sub == nil {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if sub.closed {
		return
	}
	sub.closed = true
	delete(s.subs, sub)
	close(sub.ch)
}

// broadcast 把 master 读到的一段输出写进回放缓冲并广播给所有订阅者。
//
// 队列满 = 这个接入方已经跟不上（渲染进程卡死/后台冻结）：丢掉这一帧并记 overflow，
// 写协程下次能写时补一条 gap（前端显示 term.truncated）。宁可丢提示，也不能阻塞
// 其他接入方或 PTY 的读取。
func (s *ptySession) broadcast(b []byte) {
	s.mu.Lock()
	defer s.mu.Unlock()
	limit := s.histLimit
	if limit <= 0 {
		limit = ptyHistoryMaxBytes
	}
	s.hist = append(s.hist, b...)
	if len(s.hist) > limit {
		drop := len(s.hist) - limit
		// 复制一份再切：否则底层数组一直留着被裁掉的那段（长会话泄漏）。
		s.hist = append([]byte(nil), s.hist[drop:]...)
		s.histLost = true
	}
	for sub := range s.subs {
		select {
		case sub.ch <- b:
		default:
			sub.overflow = true
		}
	}
}

// finish 标记会话结束并唤醒所有订阅者。幂等。
func (s *ptySession) finish() {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.ended {
		return
	}
	s.ended = true
	for sub := range s.subs {
		sub.closed = true
		close(sub.ch)
	}
	s.subs = nil
}

// takeOverflow 取走并清除「丢过帧」标记。
func (s *ptySession) takeOverflow(sub *ptySub) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	v := sub.overflow
	sub.overflow = false
	return v
}

// endState 会话结束后给出退出码；结束与 Wait 返回之间有窗口，最多等 2s。
func (s *ptySession) endState(ctx context.Context) (code int, ended bool) {
	s.mu.Lock()
	ended, code = s.ended, s.exitCode
	s.mu.Unlock()
	if !ended {
		return 0, false
	}
	select {
	case <-s.done:
		s.mu.Lock()
		code = s.exitCode
		s.mu.Unlock()
	case <-time.After(2 * time.Second):
	case <-ctx.Done():
	}
	return code, true
}

// writeInput 客户端输入 → master（多接入方共用一把写锁）。
func (s *ptySession) writeInput(b []byte) error {
	if len(b) == 0 {
		return nil
	}
	s.wmu.Lock()
	defer s.wmu.Unlock()
	_, err := s.mf.Write(b)
	return err
}

// resize 记录新尺寸并下发 TIOCSWINSZ。
func (s *ptySession) resize(cols, rows uint16) {
	if cols == 0 || rows == 0 {
		return
	}
	s.mu.Lock()
	s.cols, s.rows = cols, rows
	s.mu.Unlock()
	s.wmu.Lock()
	_ = pty.Setsize(s.mf, &pty.Winsize{Cols: cols, Rows: rows})
	s.wmu.Unlock()
}

// pump 是会话生命周期内**唯一**的 master 读者：写回放缓冲、广播给订阅者，EOF 即收尾。
func (s *ptySession) pump() {
	buf := make([]byte, ptyMaxWriteChunk)
	for {
		n, err := s.mf.Read(buf)
		if n > 0 {
			chunk := make([]byte, n)
			copy(chunk, buf[:n])
			s.broadcast(chunk)
		}
		if err != nil {
			break
		}
	}
	s.finish()
}

// ptyTicket 一次性连接票据（短 TTL，用完即删）。
type ptyTicket struct {
	ptyID   string
	expires time.Time
}

// ptyManager 终端会话与 ticket 表。懒初始化（首个 pty_create 时建服务器）。
type ptyManager struct {
	mu       sync.Mutex
	sessions map[string]*ptySession
	tickets  map[string]ptyTicket
	srv      *ptyServer
	out      *out
}

type ptyServer struct {
	pm   *ptyManager
	ln   net.Listener
	http *http.Server
	addr string
}

// ptyManagerFor 懒建 manager 级单例。
func (m *manager) ptyManagerFor() *ptyManager {
	m.ptyMu.Lock()
	defer m.ptyMu.Unlock()
	if m.pty == nil {
		m.pty = &ptyManager{
			sessions: map[string]*ptySession{},
			tickets:  map[string]ptyTicket{},
			out:      m.out,
		}
	}
	return m.pty
}

// handlePtyCommand 由 dispatch 前置调用；返回 true 表示该命令已被本文件消费。
func (m *manager) handlePtyCommand(c command) bool {
	switch c.Type {
	case CmdPtyCreate:
		m.ptyCreateCmd(c)
	case CmdPtyTicket:
		m.ptyTicketCmd(c)
	case CmdPtyClose:
		m.ptyCloseCmd(c)
	default:
		return false
	}
	return true
}

func (m *manager) ptyCreateCmd(c command) {
	pm := m.ptyManagerFor()
	workspace := str(c.Payload, "workspace")
	if workspace == "" {
		m.resp(c, false, "pty_create: 缺少 workspace", nil)
		return
	}
	if st, err := os.Stat(workspace); err != nil || !st.IsDir() {
		m.resp(c, false, "pty_create: workspace 不是目录: "+workspace, nil)
		return
	}
	cols := uint16(intVal(c.Payload, "cols", 80))
	rows := uint16(intVal(c.Payload, "rows", 24))
	if cols == 0 {
		cols = 80
	}
	if rows == 0 {
		rows = 24
	}
	sess, err := pm.create(workspace, str(c.Payload, "session_id"), cols, rows)
	if err != nil {
		m.resp(c, false, "pty_create: "+err.Error(), nil)
		return
	}
	m.resp(c, true, "", map[string]any{
		"pty_id": sess.id,
		"cwd":    workspace,
		"shell":  sess.shell,
		"pid":    sess.cmd.Process.Pid,
		"cols":   int(cols),
		"rows":   int(rows),
	})
}

func (m *manager) ptyTicketCmd(c command) {
	pm := m.ptyManagerFor()
	id := str(c.Payload, "pty_id")
	if id == "" {
		m.resp(c, false, "pty_ticket: 缺少 pty_id", nil)
		return
	}
	srv, err := pm.ensureServer()
	if err != nil {
		m.resp(c, false, "pty_ticket: "+err.Error(), nil)
		return
	}
	ticket, err := pm.issueTicket(id)
	if err != nil {
		m.resp(c, false, "pty_ticket: "+err.Error(), nil)
		return
	}
	m.resp(c, true, "", map[string]any{
		"url":        "ws://" + srv.addr + "/pty",
		"ticket":     ticket,
		"expires_in": int(ptyTicketTTL / time.Second),
	})
}

func (m *manager) ptyCloseCmd(c command) {
	pm := m.ptyManagerFor()
	id := str(c.Payload, "pty_id")
	if id == "" {
		m.resp(c, false, "pty_close: 缺少 pty_id", nil)
		return
	}
	pm.closeSession(id, "close")
	m.resp(c, true, "", nil)
}

// —— ptyManager ——

// resolveLoginShell 选「用户系统上的那个 shell」，而不是写死 /bin/zsh。
//
// 三级取值，与真终端一致：
//  1. `$SHELL` —— 登录会话导出的用户 shell（最快，也最贴近 iTerm2 的行为）；
//  2. `dscl . -read /Users/<user> UserShell` —— GUI 启动的应用常常**没有** SHELL
//     （launchd 的默认环境很干净），而用户实际登录 shell 仍记录在目录服务里；
//  3. 依次探测 /bin/zsh → /bin/bash → /bin/sh（都存在才用，最后才退到 sh）。
//
// 只有前三步都拿不到可用路径时才报错 —— 也就是「用户系统上没有 shell」这种极端情况。
func resolveLoginShell() (string, error) {
	candidates := make([]string, 0, 4)
	if sh := strings.TrimSpace(os.Getenv("SHELL")); sh != "" {
		candidates = append(candidates, sh)
	}
	if user := os.Getenv("USER"); user != "" {
		// dscl 输出形如 `UserShell: /bin/zsh`；失败就跳过（不是每台机器都有 dscl）。
		if goruntime.GOOS == "darwin" {
			if out, err := exec.Command("dscl", ".", "-read", "/Users/"+user, "UserShell").Output(); err == nil {
				for _, line := range strings.Split(string(out), "\n") {
					if i := strings.Index(line, "UserShell:"); i >= 0 {
						candidates = append(candidates, strings.TrimSpace(line[i+len("UserShell:"):]))
					}
				}
			}
		}
		// Linux：登录 shell 记在 /etc/passwd（也兼容 getent，能处理 LDAP/SSSD 用户）。
		if sh := linuxUserShell(user); sh != "" {
			candidates = append(candidates, sh)
		}
	}
	candidates = append(candidates, "/bin/zsh", "/bin/bash", "/bin/sh")
	for _, cand := range candidates {
		if cand == "" {
			continue
		}
		st, err := os.Stat(cand)
		if err == nil && !st.IsDir() && st.Mode()&0o111 != 0 {
			return cand, nil
		}
	}
	return "", errors.New("找不到可用 shell（$SHELL / 用户数据库 UserShell / /bin/{zsh,bash,sh} 均不可用）")
}

// termEnv 组出「像真终端那样」的环境变量。
//
// 为什么不能只 `append(os.Environ(), ...)`：Electron 是 GUI 进程，环境比终端里干净得多。
// 实测缺三样东西，恰好都是 shell 配置最依赖的：
//
//	· PATH 没有 Homebrew（/opt/homebrew/bin）⇒ `brew`、`starship`、`zoxide` 全部 command not found，
//	  .zshrc 里的 `eval "$(starship init zsh)"` 静默失败 ⇒ 看起来就是「没加载用户配置」；
//	· LANG/LC_CTYPE 可能为空 ⇒ zsh 进非 UTF-8 模式，中文与 Nerd 图标变问号；
//	· SHELL 缺失 ⇒ 某些 rc 脚本里 `exec $SHELL`、`$SHELL -l` 这类写法直接崩。
//
// 只**补缺**，不覆盖用户已有的值（用户显式设了 LANG=zh_CN.UTF-8 就尊重他）。
func termEnv(shell string) []string {
	env := os.Environ()
	has := func(k string) (string, bool) {
		prefix := k + "="
		for _, kv := range env {
			if strings.HasPrefix(kv, prefix) {
				return strings.TrimPrefix(kv, prefix), true
			}
		}
		return "", false
	}
	set := func(k, v string) {
		prefix := k + "="
		for i, kv := range env {
			if strings.HasPrefix(kv, prefix) {
				env[i] = prefix + v
				return
			}
		}
		env = append(env, prefix+v)
	}

	// 空串等同缺失：`SHELL=` 这种形态在 GUI 进程里很常见（launchd 默认环境）。
	if v, ok := has("SHELL"); !ok || v == "" {
		set("SHELL", shell)
	}
	set("TERM", "xterm-256color")
	set("COLORTERM", "truecolor")
	// 终端身份：让 rc 里 `[[ $TERM_PROGRAM == iTerm.app ]]` 这类判断走 else 分支，
	// 而不是被误判成 iTerm2（我们不是 iTerm2，冒充会引出它家的 shell integration）。
	if v, ok := has("TERM_PROGRAM"); !ok || v == "" {
		set("TERM_PROGRAM", "hai-desktop")
	}
	lcDefault := "en_US.UTF-8"
	if goruntime.GOOS != "darwin" {
		// Linux 上 en_US.UTF-8 未必生成；C.UTF-8 是 glibc 内置、几乎恒可用。
		lcDefault = "C.UTF-8"
	}
	for _, k := range []string{"LANG", "LC_CTYPE"} {
		if v, ok := has(k); !ok || v == "" {
			set(k, lcDefault)
		}
	}
	// PATH 补仓：只在缺失时前置，保持用户原有顺序与优先级。
	if p, ok := has("PATH"); !ok || p == "" {
		if goruntime.GOOS == "darwin" {
			set("PATH", "/opt/homebrew/bin:/opt/homebrew/sbin:/usr/local/bin:/usr/bin:/bin:/usr/sbin:/sbin")
		} else {
			// Linux：/snap/bin 与 ~/.local/bin 是 GUI 启动最常缺的两个用户级位置。
			home, _ := os.UserHomeDir()
			set("PATH", strings.Join([]string{"/usr/local/bin", "/usr/bin", "/bin", "/usr/sbin", "/sbin", "/snap/bin", home + "/.local/bin"}, ":"))
		}
	} else {
		extra := []string{"/opt/homebrew/bin", "/opt/homebrew/sbin", "/usr/local/bin"}
		if goruntime.GOOS != "darwin" {
			extra = []string{"/usr/local/bin", "/snap/bin"}
		}
		add := make([]string, 0, len(extra))
		for _, dir := range extra {
			if !strings.Contains(":"+p+":", ":"+dir+":") {
				add = append(add, dir)
			}
		}
		if len(add) > 0 {
			set("PATH", strings.Join(add, ":")+":"+p)
		}
	}
	return env
}

func (pm *ptyManager) create(workspace, sessionID string, cols, rows uint16) (*ptySession, error) {
	shell, err := resolveLoginShell()
	if err != nil {
		return nil, err
	}
	// `-l -i`：**登录 + 交互**，与 iTerm2 的默认「Login shell」一致。
	// 只 `-i` 会跳过 /etc/zprofile 与 ~/.zprofile（Homebrew shellenv 常写在那里），
	// 于是 PATH 少了 /opt/homebrew/bin —— 用户看到的就是「配置没加载」。
	cmd := exec.Command(shell, "-l", "-i")
	cmd.Dir = workspace
	cmd.Env = termEnv(shell)

	mf, err := pty.StartWithSize(cmd, &pty.Winsize{Cols: cols, Rows: rows})
	if err != nil {
		return nil, err
	}
	id, err := randomToken()
	if err != nil {
		_ = mf.Close()
		_ = cmd.Process.Kill()
		return nil, err
	}
	s := &ptySession{
		id: id, workspace: workspace, sessionID: sessionID,
		shell: shell, cols: cols, rows: rows, cmd: cmd, mf: mf,
		done:      make(chan struct{}),
		histLimit: ptyHistoryMaxBytes,
		subs:      map[*ptySub]struct{}{},
	}
	pm.mu.Lock()
	pm.sessions[id] = s
	pm.mu.Unlock()

	// 会话自己的读者：master 只允许一个读协程（见 ptySession.hist 注释）。
	go s.pump()

	go func() {
		err := cmd.Wait()
		code := 0
		if cmd.ProcessState != nil {
			code = cmd.ProcessState.ExitCode()
		} else if err != nil {
			code = -1
		}
		s.mu.Lock()
		s.exitCode = code
		s.exited = true
		s.mu.Unlock()
		close(s.done)
		// 唤醒所有接入方（pump 的 EOF 分支通常已经做过一次，finish 幂等）；
		// 这里保证「进程没了但 master 还没读到 EOF」时也不会有人干等。
		s.finish()
		// 这里只保证 master 最终关闭 —— 会话已结束，不再有订阅者。
		_ = mf.Close()
		pm.remove(s.id)
		pm.emitChanged(s.id, "exited", code, "")
	}()
	return s, nil
}

func (pm *ptyManager) get(id string) *ptySession {
	pm.mu.Lock()
	defer pm.mu.Unlock()
	return pm.sessions[id]
}

func (pm *ptyManager) remove(id string) {
	pm.mu.Lock()
	delete(pm.sessions, id)
	pm.mu.Unlock()
}

func (pm *ptyManager) closeSession(id, reason string) {
	s := pm.get(id)
	if s == nil {
		return
	}
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return
	}
	s.closed = true
	s.mu.Unlock()
	if s.cmd.Process != nil {
		_ = s.cmd.Process.Kill()
	}
	_ = s.mf.Close()
	pm.remove(id)
	if reason == "close" {
		pm.emitChanged(id, "exited", -1, "")
	}
}

func (pm *ptyManager) emitChanged(ptyID, status string, exitCode int, errMsg string) {
	if pm.out == nil {
		return
	}
	line := map[string]any{"event_type": "pty_changed", "pty_id": ptyID, "status": status}
	if status == "exited" {
		line["exit_code"] = exitCode
	}
	if errMsg != "" {
		line["error"] = errMsg
	}
	pm.out.writeLine(line)
}

// closeBySession 回收某个会话名下的全部 PTY（delete_session 的兜底）。
//
// 为什么不依赖前端逐标签 pty_close：PTY 的生命周期**不跟面板卸载**（切会话只断 WS，
// 见 handlePty 尾部的注释），所以「会话被删」必须由桥自己把进程收干净，
// 否则异常路径（别的端删、渲染进程崩）会留下孤儿 shell。
func (pm *ptyManager) closeBySession(sessionID string) {
	if sessionID == "" {
		return
	}
	pm.closeWhere(func(s *ptySession) bool { return s.sessionID == sessionID })
}

// closeByWorkspace 回收某个工作区名下的全部 PTY（delete_workspace 的兜底）。
func (pm *ptyManager) closeByWorkspace(wsPath string) {
	if wsPath == "" {
		return
	}
	key := workspaceKey(wsPath)
	pm.closeWhere(func(s *ptySession) bool { return workspaceKey(s.workspace) == key })
}

func (pm *ptyManager) closeWhere(pred func(*ptySession) bool) {
	pm.mu.Lock()
	ids := make([]string, 0, 4)
	for id, s := range pm.sessions {
		if pred(s) {
			ids = append(ids, id)
		}
	}
	pm.mu.Unlock()
	for _, id := range ids {
		pm.closeSession(id, "close")
	}
}

// ptyManagerIfAny 取已存在的 manager（不 lazy 建：删除路径不该顺手起一个 WS 服务器）。
func (m *manager) ptyManagerIfAny() *ptyManager {
	m.ptyMu.Lock()
	defer m.ptyMu.Unlock()
	return m.pty
}

func (pm *ptyManager) issueTicket(ptyID string) (string, error) {
	s := pm.get(ptyID)
	if s == nil {
		return "", errors.New("pty 不存在或已结束")
	}
	s.mu.Lock()
	exited := s.exited
	s.mu.Unlock()
	if exited {
		return "", errors.New("pty 已退出")
	}
	tk, err := randomToken()
	if err != nil {
		return "", err
	}
	pm.mu.Lock()
	pm.tickets[tk] = ptyTicket{ptyID: ptyID, expires: time.Now().Add(ptyTicketTTL)}
	// 顺带清掉过期票据，避免长会话里无限增长。
	now := time.Now()
	for k, v := range pm.tickets {
		if now.After(v.expires) {
			delete(pm.tickets, k)
		}
	}
	pm.mu.Unlock()
	return tk, nil
}

// consumeTicket 一次性消费：无论是否有效都从表中删除（防重放）。
func (pm *ptyManager) consumeTicket(tk string) (string, bool) {
	pm.mu.Lock()
	t, ok := pm.tickets[tk]
	if ok {
		delete(pm.tickets, tk)
	}
	pm.mu.Unlock()
	if !ok || time.Now().After(t.expires) {
		return "", false
	}
	return t.ptyID, true
}

func (pm *ptyManager) ensureServer() (*ptyServer, error) {
	pm.mu.Lock()
	defer pm.mu.Unlock()
	if pm.srv != nil {
		return pm.srv, nil
	}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return nil, err
	}
	srv := &ptyServer{pm: pm, ln: ln, addr: ln.Addr().String()}
	srv.http = &http.Server{Handler: srv.routes(), ReadHeaderTimeout: 10 * time.Second}
	pm.srv = srv
	go func() {
		if err := srv.http.Serve(ln); err != nil && !errors.Is(err, http.ErrServerClosed) {
			fmt.Fprintln(os.Stderr, "pty server:", err)
		}
	}()
	return srv, nil
}

func (pm *ptyManager) shutdown() {
	pm.mu.Lock()
	sessions := make([]*ptySession, 0, len(pm.sessions))
	for _, s := range pm.sessions {
		sessions = append(sessions, s)
	}
	srv := pm.srv
	pm.srv = nil
	pm.tickets = map[string]ptyTicket{}
	pm.mu.Unlock()
	for _, s := range sessions {
		if s.cmd.Process != nil {
			_ = s.cmd.Process.Kill()
		}
		_ = s.mf.Close()
	}
	if srv != nil {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		_ = srv.http.Shutdown(ctx)
	}
}

func (s *ptyServer) routes() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("/pty", s.handlePty)
	return mux
}

func (s *ptyServer) handlePty(w http.ResponseWriter, r *http.Request) {
	tk := r.URL.Query().Get("ticket")
	ptyID, ok := s.pm.consumeTicket(tk)
	if !ok {
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return
	}
	sess := s.pm.get(ptyID)
	if sess == nil {
		http.Error(w, "gone", http.StatusGone)
		return
	}
	// ticket 已是硬门槛（一次性 + 短 TTL），本机回环连接；不额外校验 Origin，
	// 否则 file:// / vite dev 端口都会与 127.0.0.1:随机端口不同源而被拒。
	c, err := websocket.Accept(w, r, &websocket.AcceptOptions{InsecureSkipVerify: true})
	if err != nil {
		return
	}
	defer c.Close(websocket.StatusNormalClosure, "")
	ctx := r.Context()

	// 先订阅、再拿历史快照（同一把锁内完成）：
	// 这样「快照里的字节」与「队列里的字节」既不会漏也不会重复。
	sub, hist, lost, ended := sess.attach()
	defer sess.detach(sub)

	// 单写者：慢速客户端不该拖住其他订阅者，帧序也必须稳定。
	var writeMu sync.Mutex
	writeWS := func(b []byte) error {
		writeMu.Lock()
		defer writeMu.Unlock()
		wctx, cancel := context.WithTimeout(ctx, 10*time.Second)
		defer cancel()
		return c.Write(wctx, websocket.MessageBinary, b)
	}

	// 握手（契约顺序：hello → reset → (gap)? → 历史输出 → 实时输出）：
	//
	//   · hello 不改变前端状态、无副作用（paneMachine.ts case "hello"）；
	//   · reset 必须在第一个数据帧之前 —— 前端 `connecting --reset--> replaying
	//     --output--> live` 是通往 live 的唯一路径（2026-11-20 漏发 reset，面板卡在
	//     「正在启动 shell…」）；
	//   · gap 放在 reset **之后**：前端收到 reset 会 term.reset() 清屏，提示行若先写
	//     就会被这次清屏抹掉，用户永远看不到「更早的输出丢了」（TERMINAL_BRIDGE_SPEC
	//     §2.1 的 hello → gap → reset 顺序把提示写成了不可见，本文档同步订正）。
	_ = writeWS(encodeCtrl(map[string]any{"t": "hello"}))
	_ = writeWS(encodeCtrl(map[string]any{"t": "reset"}))
	if lost {
		_ = writeWS(encodeCtrl(map[string]any{"t": "gap"}))
	}
	// 历史按 32KB 切片下发：单帧不超 ptyMaxWriteChunk（浏览器 WS 无限制，但 Go/nhooyr
	// 客户端默认读上限 32KB，超了会被判成消息过大）。
	for off := 0; off < len(hist); off += ptyMaxWriteChunk {
		end := off + ptyMaxWriteChunk
		if end > len(hist) {
			end = len(hist)
		}
		if werr := writeWS(hist[off:end]); werr != nil {
			return
		}
	}

	// 已结束的会话：回放完补一条 exit 再关（前端只在 replaying/live 认 exit，
	// 所以它必须排在 reset 之后）。
	if ended {
		if code, yes := sess.endState(ctx); yes {
			_ = writeWS(encodeCtrl(map[string]any{"t": "exit", "code": code}))
		}
		return
	}

	// 会话 → WS：从订阅队列取帧写出去；队列关闭 = 会话结束（补 exit）或本端被摘除。
	writerDone := make(chan struct{})
	go func() {
		defer close(writerDone)
		for {
			chunk, ok := <-sub.ch
			if !ok {
				if code, yes := sess.endState(ctx); yes {
					_ = writeWS(encodeCtrl(map[string]any{"t": "exit", "code": code}))
				}
				// 会话结束：主动关掉本端，读循环随之退出。
				_ = c.Close(websocket.StatusNormalClosure, "")
				return
			}
			if sess.takeOverflow(sub) {
				_ = writeWS(encodeCtrl(map[string]any{"t": "gap"}))
			}
			if werr := writeWS(chunk); werr != nil {
				return
			}
		}
	}()

	// 客户端 → master：数据帧原样写入；控制帧处理 resize。
	for {
		typ, data, rerr := c.Read(ctx)
		if rerr != nil {
			break
		}
		if typ != websocket.MessageBinary {
			continue
		}
		ctrl, payload := decodeFrame(data)
		if ctrl != nil {
			switch asString(ctrl["t"]) {
			case "resize":
				sess.resize(uint16(asInt(ctrl["cols"])), uint16(asInt(ctrl["rows"])))
			}
			continue
		}
		if werr := sess.writeInput(payload); werr != nil {
			break
		}
	}

	// 客户端断开（= 前端卸载面板 / 切换会话）：**只摘订阅，绝不动会话**。
	//
	// 旧实现在这里 `sess.mf.Close()`：master 一关，shell 就收到 SIGHUP 死掉，
	// 用户切回会话时 PTY 早就没了 —— 这就是 2026-11-23「切走再切回终端回不来」的根因。
	// 会话的生命周期只归 pty_close 与进程退出管。
	sess.detach(sub)
	select {
	case <-writerDone:
	case <-time.After(2 * time.Second):
	}
}

// encodeCtrl 控制帧 = 0x00 + UTF-8 JSON（frame.ts encodeCtrl 同构）。
func encodeCtrl(v any) []byte {
	body, err := json.Marshal(v)
	if err != nil {
		return []byte{ptyCtrlByte}
	}
	out := make([]byte, len(body)+1)
	out[0] = ptyCtrlByte
	copy(out[1:], body)
	return out
}

// decodeFrame 与前端 decodeFrame 同构：首字节非 0x00 / 长度不足 / 畸形 JSON /
// t 为空 → 一律回落成数据帧，绝不判定连接死亡。
func decodeFrame(buf []byte) (ctrl map[string]any, data []byte) {
	if len(buf) < 2 || buf[0] != ptyCtrlByte {
		return nil, buf
	}
	var c map[string]any
	if err := json.Unmarshal(buf[1:], &c); err != nil {
		return nil, buf
	}
	if asString(c["t"]) == "" {
		return nil, buf
	}
	return c, nil
}

// —— 小工具 ——

func randomToken() (string, error) {
	b := make([]byte, 16)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return hex.EncodeToString(b), nil
}

func intVal(payload map[string]any, key string, def int) int {
	if payload == nil {
		return def
	}
	switch v := payload[key].(type) {
	case float64:
		return int(v)
	case int:
		return v
	case int64:
		return int(v)
	case json.Number:
		if n, err := v.Int64(); err == nil {
			return int(n)
		}
	case string:
		if n, err := strconv.Atoi(v); err == nil {
			return n
		}
	}
	return def
}

func asString(v any) string {
	s, _ := v.(string)
	return s
}

func asInt(v any) int {
	switch n := v.(type) {
	case float64:
		return int(n)
	case int:
		return n
	case int64:
		return int(n)
	}
	return 0
}

// linuxUserShell 从用户数据库取登录 shell（Linux）：先 getent（LDAP/SSSD 也认），
// 再退回直接读 /etc/passwd。取不到/不合法 → ""。
func linuxUserShell(user string) string {
	if goruntime.GOOS == "darwin" || user == "" {
		return ""
	}
	if out, err := exec.Command("getent", "passwd", user).Output(); err == nil {
		if sh := passwdShell(string(out)); sh != "" {
			return sh
		}
	}
	if b, err := os.ReadFile("/etc/passwd"); err == nil {
		for _, line := range strings.Split(string(b), "\n") {
			if strings.HasPrefix(line, user+":") {
				return passwdShell(line)
			}
		}
	}
	return ""
}

// passwdShell 从 `name:x:uid:gid:gecos:home:shell` 取最后一个字段。
func passwdShell(line string) string {
	parts := strings.Split(strings.TrimSpace(line), ":")
	if len(parts) < 7 {
		return ""
	}
	return strings.TrimSpace(parts[len(parts)-1])
}
