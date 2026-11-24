// 右栏终端「切走再切回就回不来」的回归用例（2026-11-23）。
//
// 现场症状：用户切换工作区会话（或切到别的标签再切回）后，终端面板永久停在
// 「恢复中…」。三条原因都在桥这一侧，本文件把它们逐条钉住：
//
//	① WS 断开（= 前端卸载面板）被当成「会话结束」，handlePty 收尾时 Close 了 master
//	   → shell 收到 SIGHUP 死掉，切回来自然接不上；
//	② 没有任何回放缓冲：重新接入只发 hello/reset，一个字节历史都没有。前端
//	   `connecting --reset--> replaying --output--> live` 的**唯一**出口是「收到一条数据帧」，
//	   空闲 shell 不会自己吐字节 ⇒ replaying 成为终态（就是那块「恢复中…」遮罩）；
//	③ 每个连接各自起一个 master 读取协程：两个客户端同时接入时输出被**随机分走**，
//	   谁都看不全。
//
// 所以下面的断言不是「实现细节」，而是用户可观察的行为：切回来 = 同一个 shell + 屏幕上
// 原有内容还在 + 键盘继续能用。
package main

import (
	"context"
	"regexp"
	"strconv"
	"testing"
	"time"

	"nhooyr.io/websocket"
)

// ptyClient 是对一条 WS 连接的薄封装：把控制帧与数据帧分开，数据累积起来供断言。
type ptyClient struct {
	t   *testing.T
	ctx context.Context
	c   *websocket.Conn
	buf []byte
}

func dialPty(t *testing.T, ctx context.Context, pm *ptyManager, srv *ptyServer, ptyID string) *ptyClient {
	t.Helper()
	tk, err := pm.issueTicket(ptyID)
	if err != nil {
		t.Fatalf("取票失败（PTY 是否已被回收？）: %v", err)
	}
	c, _, err := websocket.Dial(ctx, "ws://"+srv.addr+"/pty?ticket="+tk, nil)
	if err != nil {
		t.Fatalf("拨号失败: %v", err)
	}
	t.Cleanup(func() { _ = c.Close(websocket.StatusNormalClosure, "") })
	return &ptyClient{t: t, ctx: ctx, c: c}
}

// readFrame 读一帧，超时即失败。非二进制帧（不该出现）直接忽略。
func (p *ptyClient) readFrame(timeout time.Duration) (map[string]any, []byte) {
	p.t.Helper()
	ctx, cancel := context.WithTimeout(p.ctx, timeout)
	defer cancel()
	for {
		typ, b, err := p.c.Read(ctx)
		if err != nil {
			p.t.Fatalf("读帧失败: %v", err)
		}
		if typ != websocket.MessageBinary {
			continue
		}
		return decodeFrame(b)
	}
}

// expectCtrl 读控制帧；契约里数据帧只在 reset 之后出现，所以这里遇到数据帧算违约。
func (p *ptyClient) expectCtrl(want string) map[string]any {
	p.t.Helper()
	ctrl, data := p.readFrame(5 * time.Second)
	if ctrl == nil {
		p.t.Fatalf("期望控制帧 %q，实得数据帧 %q", want, string(data))
	}
	if got := asString(ctrl["t"]); got != want {
		p.t.Fatalf("期望控制帧 %q，实得 %q", want, got)
	}
	return ctrl
}

// waitFirstData 至少读一帧输出（拿它当「链路已通」的握手）。
func (p *ptyClient) waitFirstData(timeout time.Duration) []byte {
	p.t.Helper()
	deadline := time.Now().Add(timeout)
	for len(p.buf) == 0 {
		if time.Now().After(deadline) {
			p.t.Fatalf("%v 内没有收到任何 PTY 输出", timeout)
		}
		if ctrl, data := p.readFrame(time.Until(deadline)); ctrl == nil {
			p.buf = append(p.buf, data...)
		}
	}
	return p.buf
}

// waitRe 累积数据帧直到 re 命中，返回**最后一个**子匹配（m[1]）与累计数据。
//
// 为什么不用字面量等「PIDTAG」：终端会把用户敲的命令原样回显，字面量在回显里就已经命中，
// 断言会提前通过（等于没断言）。用「只可能出现在输出里的数字形态」才真的在等输出。
func (p *ptyClient) waitRe(re *regexp.Regexp, timeout time.Duration) (string, []byte) {
	p.t.Helper()
	deadline := time.Now().Add(timeout)
	for {
		if m := re.FindAllSubmatch(p.buf, -1); len(m) > 0 {
			last := m[len(m)-1]
			if len(last) > 1 {
				return string(last[1]), p.buf
			}
			return "", p.buf
		}
		if time.Now().After(deadline) {
			p.t.Fatalf("%v 内未匹配 %v，已收 %d 字节: %q", timeout, re, len(p.buf), string(p.buf))
		}
		if ctrl, data := p.readFrame(time.Until(deadline)); ctrl == nil {
			p.buf = append(p.buf, data...)
		}
		// 控制帧（如 exit）不参与匹配，继续等：deadline 兜底。
	}
}

// waitData 累积数据帧直到出现字面量 needle（或超时）。返回累计到的全部数据。
func (p *ptyClient) waitData(needle string, timeout time.Duration) []byte {
	p.t.Helper()
	_, buf := p.waitRe(regexp.MustCompile(regexp.QuoteMeta(needle)), timeout)
	return buf
}

func (p *ptyClient) send(s string) {
	p.t.Helper()
	ctx, cancel := context.WithTimeout(p.ctx, 5*time.Second)
	defer cancel()
	if err := p.c.Write(ctx, websocket.MessageBinary, []byte(s)); err != nil {
		p.t.Fatalf("写 WS: %v", err)
	}
}

// newPtyForTest 起一个真实 PTY + WS 服务器；分配不到 PTY 的机器上跳过。
func newPtyForTest(t *testing.T) (*ptyManager, *ptyServer, *ptySession) {
	t.Helper()
	if testing.Short() {
		t.Skip("跳过真实 PTY 用例（-short）")
	}
	pm := &ptyManager{sessions: map[string]*ptySession{}, tickets: map[string]ptyTicket{}}
	t.Cleanup(pm.shutdown)
	sess, err := pm.create(t.TempDir(), "", 80, 24)
	if err != nil {
		t.Skipf("本机无法分配 PTY，跳过: %v", err)
	}
	srv, err := pm.ensureServer()
	if err != nil {
		t.Fatalf("起 WS 服务器: %v", err)
	}
	return pm, srv, sess
}

// TestPtyReattachAfterClientDisconnect 是本次 bug 的主用例：
//
//	接入 → 断开（前端卸载面板 = 切走会话）→ 重新接入
//
// 期望：PTY 没被杀、切回来能拿到历史输出（前端据此离开 replaying）、还是同一个 shell。
func TestPtyReattachAfterClientDisconnect(t *testing.T) {
	pm, srv, sess := newPtyForTest(t)
	ctx, cancel := context.WithTimeout(context.Background(), 40*time.Second)
	defer cancel()

	// ① 第一次接入（用户第一次打开终端标签）：hello → reset → 提示符。
	c1 := dialPty(t, ctx, pm, srv, sess.id)
	c1.expectCtrl("hello")
	c1.expectCtrl("reset")
	c1.waitFirstData(10 * time.Second) // 等到任意一帧输出：证明链路已通
	// 命令行回显里是 `PIDTAG=%d`，只有**输出**才长成 PIDTAG=12345。
	pidRe := regexp.MustCompile(`PIDTAG=(\d+)`)
	c1.send("printf 'PIDTAG=%d\\n' $$\n")
	shellPID, first := c1.waitRe(pidRe, 10*time.Second)
	if shellPID == "" {
		t.Fatalf("没解析到 shell PID: %q", string(first))
	}

	// ② 切走：前端卸载面板 → socket 关闭。
	if err := c1.c.Close(websocket.StatusNormalClosure, ""); err != nil {
		t.Fatalf("关闭第一条连接: %v", err)
	}
	// 给桥留出处理断开的时间：旧实现在这一步把 master 关掉，会话随之消失。
	time.Sleep(500 * time.Millisecond)
	if pm.get(sess.id) == nil {
		t.Fatalf("切走会话后 PTY 被回收了：断连不得结束会话（否则切回来必然接不上）")
	}
	if _, err := pm.issueTicket(sess.id); err != nil {
		t.Fatalf("切走后应仍能取票（会话还活着）: %v", err)
	}

	// ③ 切回来：hello → reset → **历史回放**。没有这条数据帧，前端会永远停在「恢复中…」。
	c2 := dialPty(t, ctx, pm, srv, sess.id)
	c2.expectCtrl("hello")
	c2.expectCtrl("reset")
	replayPID, hist := c2.waitRe(pidRe, 10*time.Second)
	if replayPID != shellPID {
		t.Fatalf("回放里应是原 shell（PID %s），实得 %q（已收 %q）", shellPID, replayPID, string(hist))
	}

	// ④ 键盘继续可用，且落在**同一个** shell 上（PID 相同）。
	c2.send("printf 'PIDTAG=%d\\n' $$\n")
	againPID, again := c2.waitRe(pidRe, 10*time.Second)
	if againPID != shellPID {
		t.Fatalf("重新接入后应是同一个 shell（PID %s），实得 %q（已收 %q）", shellPID, againPID, string(again))
	}
}

// TestPtyLongCommandSurvivesDetach 钉住「切会话不能打断正在跑的命令」。
//
// 现场症状：终端里跑着一个长耗时命令，切到别的 Session 回来，命令已经没了。
// 原因是断开时桥关掉了 master → 前台进程组收到 SIGHUP。会话的生死只该由
// pty_close / 进程退出决定，与「有没有人在看」无关。
func TestPtyLongCommandSurvivesDetach(t *testing.T) {
	pm, srv, sess := newPtyForTest(t)
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()

	c1 := dialPty(t, ctx, pm, srv, sess.id)
	c1.expectCtrl("hello")
	c1.expectCtrl("reset")
	c1.waitFirstData(10 * time.Second)
	// 约 3 秒的循环，每 0.3s 打印一个 TICK：切走 1.2s 后回来应该已经跑到 4 以上。
	c1.send("for i in 1 2 3 4 5 6 7 8 9 10; do echo TICK=$i; sleep 0.3; done\n")
	tickRe := regexp.MustCompile(`TICK=(\d+)`)
	c1.waitRe(tickRe, 10*time.Second)

	// 切走：前端卸载面板 → socket 关闭。命令必须继续跑。
	_ = c1.c.Close(websocket.StatusNormalClosure, "")
	time.Sleep(1200 * time.Millisecond)
	if pm.get(sess.id) == nil {
		t.Fatalf("切走会话后 PTY 被回收：长耗时命令会被 SIGHUP 打断")
	}

	c2 := dialPty(t, ctx, pm, srv, sess.id)
	c2.expectCtrl("hello")
	c2.expectCtrl("reset")
	_, hist := c2.waitRe(tickRe, 10*time.Second)
	// 断连期间至少又跑了 3 个 tick（0.3s × 4）：只有会话活着才可能。
	m := regexp.MustCompile(`TICK=(\d+)`).FindAllSubmatch(hist, -1)
	if len(m) == 0 {
		t.Fatalf("回放里没有任何 TICK: %q", string(hist))
	}
	last := string(m[len(m)-1][1])
	lastN, convErr := strconv.Atoi(last)
	if convErr != nil {
		t.Fatalf("TICK 不是数字: %q", last)
	}
	// 必须按数值比：字符串比较里 "10" < "3"。
	if lastN < 3 {
		t.Fatalf("断连 1.2s 后命令应仍在推进（TICK≥3），回放里最后一个是 TICK=%d: %q", lastN, string(hist))
	}

	// 命令还要能跑完（没被杀），且会话没收到 exit。
	c2.waitData("TICK=10", 20*time.Second)
	if pm.get(sess.id) == nil {
		t.Fatalf("命令跑完后会话不该被回收（pty_close 才回收）")
	}
}

// TestPtyCloseBySession 钉住「删会话要连终端进程一起收」。
//
// 既然断连不再结束会话，桥侧就必须有一条按会话回收的路径，否则删掉的会话会留下
// 一直活着的 shell（前端 termClose 之外的第二道兜底）。
func TestPtyCloseBySession(t *testing.T) {
	if testing.Short() {
		t.Skip("跳过真实 PTY 用例（-short）")
	}
	pm := &ptyManager{sessions: map[string]*ptySession{}, tickets: map[string]ptyTicket{}}
	defer pm.shutdown()
	keep, err := pm.create(t.TempDir(), "s-keep", 80, 24)
	if err != nil {
		t.Skipf("本机无法分配 PTY，跳过: %v", err)
	}
	gone, err := pm.create(t.TempDir(), "s-gone", 80, 24)
	if err != nil {
		t.Skipf("本机无法分配 PTY，跳过: %v", err)
	}
	pm.closeBySession("s-gone")
	if pm.get(gone.id) != nil {
		t.Fatalf("被删会话的 PTY 应被回收")
	}
	if pm.get(keep.id) == nil {
		t.Fatalf("别的会话的 PTY 不能被误杀")
	}
}

// TestPtyTwoSubscribersBothSeeOutput 钉住「输出是广播，不是被某个连接抢走」。
//
// 旧实现一个连接一个 master 读取协程：同一会话连两个客户端时，字节被两者随机瓜分
// （典型触发：切会话时旧面板的 socket 还没关干净，新面板已经连上）。
func TestPtyTwoSubscribersBothSeeOutput(t *testing.T) {
	pm, srv, sess := newPtyForTest(t)
	ctx, cancel := context.WithTimeout(context.Background(), 40*time.Second)
	defer cancel()

	c1 := dialPty(t, ctx, pm, srv, sess.id)
	c2 := dialPty(t, ctx, pm, srv, sess.id)
	for _, c := range []*ptyClient{c1, c2} {
		c.expectCtrl("hello")
		c.expectCtrl("reset")
	}

	c1.send("echo FANOUT_MARK\n")
	c1.waitData("FANOUT_MARK", 10*time.Second)
	c2.waitData("FANOUT_MARK", 10*time.Second)
}

// TestPtyHistoryTrimSendsGap 钉住回放缓冲的**有界**与 gap 语义：更早的输出被裁掉时，
// 接入方先收到一条 gap（前端显示 term.truncated），再收尾部窗口里的历史。
func TestPtyHistoryTrimSendsGap(t *testing.T) {
	pm, srv, sess := newPtyForTest(t)
	ctx, cancel := context.WithTimeout(context.Background(), 40*time.Second)
	defer cancel()
	sess.setHistoryLimit(512)

	c1 := dialPty(t, ctx, pm, srv, sess.id)
	c1.expectCtrl("hello")
	c1.expectCtrl("reset")
	c1.waitFirstData(10 * time.Second)
	// 远大于缓冲上限的输出（约 1.5KB）。回显是 `seq 1 $((399+1))`：不含 "400"，
	// 所以看到 400 只可能来自**输出**。
	c1.send("seq 1 $((399+1))\n")
	c1.waitData("400", 10*time.Second)
	_ = c1.c.Close(websocket.StatusNormalClosure, "")

	c2 := dialPty(t, ctx, pm, srv, sess.id)
	c2.expectCtrl("hello")
	c2.expectCtrl("reset")
	c2.expectCtrl("gap") // 被裁过 ⇒ 必须有这条提示
	head := c2.waitFirstData(10 * time.Second)
	if len(head) > 512 {
		t.Fatalf("回放缓冲必须有界（≤512），实得 %d 字节: %q", len(head), string(head))
	}
}
