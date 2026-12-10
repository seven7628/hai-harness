package main

import (
	"context"
	"fmt"
	"os"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/seven7628/hai-harness/agenthub"
	"github.com/seven7628/hai-harness/core"
	"github.com/seven7628/hai-harness/events"
	"github.com/seven7628/hai-harness/im"
	"github.com/seven7628/hai-harness/owner"
	implugin "github.com/seven7628/hai-harness/plugin/im"
)

// imBridge IM 事件桥：把会话事件流翻译成 IM 消息（镜像推送），
// 并把 IM 收到的消息路由到会话（Ask）。
//
// 架构（docs/IM_INTEGRATION.md §2/§4）：
//   - 事件侧：会话 handler 里调用 OnSessionEvent → Renderer 产出 OutMessage → 发到镜像 Chat
//   - 消息侧：Gateway.OnMessage → 查路由 → 绑定/创建会话 → Session.Ask
//   - 审批侧：Gateway.OnAction → ApprovalManager → Session.Approve
//   - 提问侧：Gateway.OnAction → pendingQuestions → Session.AnswerQuestions（ask_user 卡片按钮）
//
// 线程安全：内部互斥；事件与消息处理并发安全。
type imBridge struct {
	mu sync.Mutex

	rt *implugin.Runtime // IM 运行时（Router/Security/Gateways/Approval）

	// 按 Chat 的审批管理器（chat_id → manager）
	approvals map[string]*im.ApprovalManager

	// pendingQuestions 待答的 ask_user 提问（chat.String() + "\x00" + batchID → 状态）。
	// 卡片按钮只带 Value 里的批次锚；没有这张表就无法把一次点击变成
	// Session.AnswerQuestions(batchID, …)（与 approvals 同构，见 docs/agentic-ui/05-audit.md §5 O1）。
	pendingQuestions map[string]*imQuestion

	// renderers per-chat 渲染器（流式累积跨事件保持）
	renderers map[string]*im.Renderer

	// activeAlias 每个 Chat 当前会话别名（/switch 切换；空 = 默认会话）。
	// key = chat.String()；OnInMessage 派生会话 id 时使用。
	activeAlias map[string]string

	// streams 每个 Chat 的活跃流式会话（ContentChunk 实时 Append；LLMEnd Close）。
	// key = chat.String()。
	streams map[string]*activeStream

	// toolStart 工具开始时间（ToolStart 记录，ToolResponse 算耗时；流式路径用）。
	// key = tool id。
	toolStart map[string]time.Time

	// 回调注入（由 bridge 装配）
	// askFn 驱动投递目标（项目会话 / 智能体 DM / 群会话）：t 已按路由解析好归属与目标，
	// 实现方按 t 决定怎么取会话（见 attachManager）。签名带 imTarget 而不是裸 wsPath，
	// 是因为 owner 隔离后「投递给谁」有三种形态，用 workspace 表达不下。
	askFn     func(t imTarget, text string, images []core.Content, senderName string)
	approveFn func(wsPath, sessionID, approvalID string, approve bool) error
	// answerFn 注入提问回答（与 approveFn 对称）：IM 卡片点选 → Session.AnswerQuestions。
	answerFn    func(wsPath, sessionID, batchID string, answers []events.QuestionAnswer) error
	interruptFn func(wsPath, sessionID string)
	// bindConfirmFn 陌生 Chat 首次消息 → 桌面端弹窗（返回确认的 workspace；空=拒绝）
	bindConfirmFn func(chat im.Chat, userID, text string) (workspace string, approved bool)
	// saveCfg 持久化配置（镜像表热更新落盘；注入 = im.SaveConfig(m.imConfigPath())）
	saveCfg func(cfg im.Config) error
}

// imTarget 一条 IM 路由解析后的投递目标（owner 隔离后「投给谁」有三种形态）。
type imTarget struct {
	Owner string         // 归属（workspace:/agent:/group:）
	Route im.RouteConfig // 原始路由（含投递目标字段）
	// WsPath 会话所属运行时路径：项目路由 = 工作区；agent/group 路由 = 智能体 home。
	WsPath string
	// SessionID 目标会话 id：项目路由 = im-<gw>-<chat>[-alias]；hub 路由 = hub.<agent>.dm / hub.<agent>.g.<group>。
	SessionID string
	// Kind workspace | agent | group（与 Route.TargetKind() 一致，便于日志/审计）
	Kind string
}

// imQuestion 一条 ask_user 提问在 IM 侧的状态（卡片按钮的锚 + 幂等表）。
type imQuestion struct {
	BatchID   string              // 批次 id（Session.AnswerQuestions 的锚）
	SessionID string              // 归属会话
	Workspace string              // 归属 workspace
	Chat      im.Chat             // 发起 Chat
	MessageID string              // 卡片消息 id（答题/「先不答」原地改写用；平台无 id 时为空）
	Question  events.QuestionItem // 卡片对应的单题（回调下标必须落在这份选项表内）
	// Answers 幂等账本：questionID → 已提交的 label。答题回执与「已经回答过：<label>」
	// 都从这一份读，保证「卡片上写的」=「真正被接受的那次作答」。
	Answers *im.QuestionLedger
	// Notified 已给谁发过「已答过」回执（questionID + NUL + userID）：连点不刷屏，
	// 但每个点击者都会被告知一次（群聊里第二个人不该被静默吞掉）。
	Notified  map[string]bool
	CreatedAt time.Time
}

// activeStream 活跃流式会话。
type activeStream struct {
	ctrl im.StreamController
	// 累计内容（Close 时若 Renderer 也会发最终消息，可避免重复；这里 Close 即终）
	requestID string
}

// newIMBridge 创建 IM 事件桥。
func newIMBridge(rt *implugin.Runtime) *imBridge {
	return &imBridge{
		rt:               rt,
		approvals:        make(map[string]*im.ApprovalManager),
		pendingQuestions: make(map[string]*imQuestion),
		renderers:        make(map[string]*im.Renderer),
		activeAlias:      make(map[string]string),
		streams:          make(map[string]*activeStream),
		toolStart:        make(map[string]time.Time),
	}
}

// --- 事件侧（镜像推送） ---

// OnSessionEvent 会话事件 → IM 消息（bridgeSession.handler 调用）。
// sessionID 为事件归属会话；wsPath 为会话 workspace。
func (b *imBridge) OnSessionEvent(wsPath, sessionID string, e events.Event) {
	// 以镜像表为权威（支持桌面端手动"分享到 IM"的会话：镜像表有、sessionChat 无）
	mirrors := b.rt.Router.MirrorsForSession(sessionID)
	if len(mirrors) == 0 {
		// 诊断：事件到达但无镜像（新会话镜像写入失败 / sessionID 不匹配）
		if _, ok := e.(*events.AgentStart); ok {
			b.rt.Security.Audit(im.AuditEntry{Gateway: "", Chat: "", UserID: "", Action: "event_no_mirror", Detail: fmt.Sprintf("session=%s event=%T", sessionID, e), Allowed: true, SessionID: sessionID})
		}
		return
	}
	// 只推送到与该会话关联的 Chat
	for _, mc := range mirrors {
		if !im.ShouldMirror(mc.Mode) {
			continue
		}
		b.renderAndSend(wsPath, sessionID, mc.Chat, e)
	}
}

// renderAndSend 渲染事件 → 发送到 Chat。
func (b *imBridge) renderAndSend(wsPath, sessionID string, chat im.Chat, e events.Event) {
	// 找到该 Chat 对应的 Gateway 实例
	gw := b.gatewayFor(chat)
	if gw == nil {
		// 诊断：gateway 实例缺失（rt.Gateways 空 / 类型不匹配）
		b.rt.Security.Audit(im.AuditEntry{Gateway: chat.Gateway, Chat: chat.String(), UserID: "", Action: "send_skip", Detail: "gateway 实例缺失（gatewayFor=nil）", Allowed: false, SessionID: sessionID})
		return
	}
	// 审批事件：先注册到 ApprovalManager（否则飞书卡片按钮回调查不到审批 → 静默失败）
	if ap, ok := e.(*events.ToolApprovalRequested); ok {
		b.RegisterApproval(wsPath, sessionID, chat, "", ap.Id, ap.Name, false)
	}
	// 提问事件：同一处登记（按钮回调只带批次锚，不登记 → 点了没反应）。
	// 只在**确实会发出带按钮的卡片**时登记：用渲染器的同一个判定（im.QuestionCard），
	// 保证「登记 ⟺ 卡片已发」，降级为文本的批次不进表（否则会留下点不到的孤儿条目）。
	askQ, _ := e.(*events.AskUserQuestion)
	if askQ != nil {
		if card := im.QuestionCard(askQ); card.Kind == im.KindCard {
			b.RegisterQuestion(wsPath, sessionID, chat, askQ)
		}
	}
	// 会话关闭：它的提问等待器已经没了，摘掉待答表（防陈旧点击落到已关会话上）
	if _, ok := e.(*events.SessionClosed); ok {
		b.dropQuestionsForSession(sessionID)
	}
	// 流式分支：gateway 支持流式时，ContentChunk 实时 Append，LLMEnd Close。
	// （非流式平台走 Renderer 攒批路径，行为不变。）
	if st := gw.Streamer(); st != nil {
		switch ev := e.(type) {
		case *events.ContentChunk:
			if strings.TrimSpace(ev.Content) == "" {
				return
			}
			b.mu.Lock()
			as := b.streams[chat.String()]
			if as == nil {
				ctrl, err := st.Start(context.Background(), chat, "go-code")
				if err != nil {
					b.mu.Unlock()
					fmt.Fprintf(os.Stderr, "✗ im stream start %s: %v\n", chat.String(), err)
					b.rt.Security.Audit(im.AuditEntry{Gateway: chat.Gateway, Chat: chat.String(), UserID: "", Action: "stream_failed", Detail: fmt.Sprintf("start err=%v", err), Allowed: false, SessionID: sessionID})
					return
				}
				as = &activeStream{ctrl: ctrl, requestID: ev.RequestId}
				b.streams[chat.String()] = as
			}
			ctrl := as.ctrl
			b.mu.Unlock()
			_ = ctrl.Append(context.Background(), ev.Content)
			return
		case *events.LLMEnd:
			b.mu.Lock()
			as := b.streams[chat.String()]
			delete(b.streams, chat.String())
			b.mu.Unlock()
			if as != nil {
				if err := as.ctrl.Close(context.Background()); err != nil {
					fmt.Fprintf(os.Stderr, "✗ im stream close %s: %v\n", chat.String(), err)
					b.rt.Security.Audit(im.AuditEntry{Gateway: chat.Gateway, Chat: chat.String(), UserID: "", Action: "stream_failed", Detail: fmt.Sprintf("close err=%v", err), Allowed: false, SessionID: sessionID})
				} else {
					b.rt.Security.Audit(im.AuditEntry{Gateway: chat.Gateway, Chat: chat.String(), UserID: "", Action: "message_sent", Detail: "stream closed", Allowed: true, SessionID: sessionID})
				}
			}
			return
		case *events.ToolStart:
			// 记录工具开始时间（耗时计算；Renderer 不感知流式，这里记录）
			b.rt.Security.Audit(im.AuditEntry{Gateway: chat.Gateway, Chat: chat.String(), UserID: "", Action: "tool_start", Detail: ev.Name, Allowed: true, SessionID: sessionID})
			b.mu.Lock()
			if b.toolStart == nil {
				b.toolStart = make(map[string]time.Time)
			}
			b.toolStart[ev.Id] = ev.Timestamp
			b.mu.Unlock()
			return
		case *events.ToolResponse:
			// 工具结果：追加到活跃流卡片（与正文同卡片，桌面端样式）
			b.mu.Lock()
			var dur time.Duration
			if st, ok := b.toolStart[ev.Id]; ok {
				dur = ev.Timestamp.Sub(st)
				delete(b.toolStart, ev.Id)
			}
			as := b.streams[chat.String()]
			ctrl := im.StreamController(nil)
			if as != nil {
				ctrl = as.ctrl
			}
			b.mu.Unlock()
			line := im.ToolLine(ev, dur)
			if ctrl != nil {
				_ = ctrl.Append(context.Background(), "\n"+line)
			} else {
				// 无活跃流：单独发富卡片（有结构化信息时）
				_, err := gw.Send(context.Background(), chat, im.OutMessage{Kind: im.KindToolCard, Text: line, Tool: im.ToolInfoFromResponse(ev, dur)})
				if err != nil {
					b.rt.Security.Audit(im.AuditEntry{Gateway: chat.Gateway, Chat: chat.String(), UserID: "", Action: "send_failed", Detail: fmt.Sprintf("tool line err=%v", err), Allowed: false, SessionID: sessionID})
				}
			}
			return
		}
	}
	renderer := b.rendererFor(chat)
	msgs := renderer.Handle(e, chat)
	for _, msg := range msgs {
		mid, err := gw.Send(context.Background(), chat, msg)
		if err != nil {
			fmt.Fprintf(os.Stderr, "✗ im send %s: %v\n", chat.String(), err)
			b.rt.Security.Audit(im.AuditEntry{Gateway: chat.Gateway, Chat: chat.String(), UserID: "", Action: "send_failed", Detail: fmt.Sprintf("event=%T err=%v", e, err), Allowed: false, SessionID: sessionID})
		} else {
			b.rt.Security.Audit(im.AuditEntry{Gateway: chat.Gateway, Chat: chat.String(), UserID: "", Action: "message_sent", Detail: fmt.Sprintf("event=%T kind=%s mid=%s", e, msg.Kind, mid), Allowed: true, SessionID: sessionID})
			// 提问卡：记住消息 id（点「先不答」时原地改写这张卡，不留一张还能点却不再处理的卡片）
			if askQ != nil && msg.Kind == im.KindCard {
				b.setQuestionMessageID(chat, askQ.Id, mid)
			}
		}
	}
}

// gatewayFor 按 Chat 查 Gateway 实例。
func (b *imBridge) gatewayFor(chat im.Chat) im.Gateway {
	for _, g := range b.rt.GatewaySnapshot() {
		if g.Type() == chat.Gateway {
			return g
		}
	}
	return nil
}

// rendererFor 取 Chat 的 Renderer（per-chat 单例，流式累积跨事件保持）。
func (b *imBridge) rendererFor(chat im.Chat) *im.Renderer {
	b.mu.Lock()
	defer b.mu.Unlock()
	r, ok := b.renderers[chat.String()]
	if !ok {
		r = im.NewRenderer()
		b.renderers[chat.String()] = r
	}
	return r
}

// --- 消息侧（接收 → 路由） ---

// OnInMessage IM 收到消息 → 安全校验 → 路由 → 驱动会话。
func (b *imBridge) OnInMessage(msg im.InMessage) {
	rt := b.rt
	// 纯图片消息（无文本）也是有效输入：只要带图片附件就继续处理（视觉模型可看图；
	// 无图且无文本才是空消息）。IM 侧图片在 Gateway 解析时就已下载为 data URL。
	if msg.Chat.IsZero() || (strings.TrimSpace(msg.Text) == "" && len(imImageBlocks(msg.Attachments)) == 0) {
		return
	}
	// ① 授权名单
	if !rt.Security.UserAllowed(msg.Chat.Gateway, msg.UserID) {
		rt.Security.Audit(im.AuditEntry{Gateway: msg.Chat.Gateway, Chat: msg.Chat.String(), UserID: msg.UserID, Action: "message_rejected", Detail: "用户不在授权名单", Allowed: false})
		return
	}
	// ② 路由（完整路由：投递目标 + 归属）
	route, ok := rt.Router.RouteForChat(msg.Chat)
	if !ok {
		// ③ 绑定确认（陌生 Chat）
		if rt.Security.ShouldRequireConfirm(msg.Chat) && b.bindConfirmFn != nil {
			wsPath2, approved := b.bindConfirmFn(msg.Chat, msg.UserID, msg.Text)
			if !approved || wsPath2 == "" {
				rt.Security.Audit(im.AuditEntry{Gateway: msg.Chat.Gateway, Chat: msg.Chat.String(), UserID: msg.UserID, Action: "bind_pending", Detail: "等待桌面端确认绑定", Allowed: true})
				return
			}
			// 确认绑定产出的是一条**项目路由**（绑定时选的是工作区）
			route = im.RouteConfig{Chat: msg.Chat, Workspace: wsPath2}
			rt.Security.ConfirmChat(msg.Chat)
		} else {
			rt.Security.Audit(im.AuditEntry{Gateway: msg.Chat.Gateway, Chat: msg.Chat.String(), UserID: msg.UserID, Action: "route_miss", Detail: "无路由且无绑定确认", Allowed: true})
			return
		}
	}
	// ③.5 归属闸门（owner 隔离）：该归属没启用 → 不投递，并留下可解释的审计。
	// 这是「A 群关了不影响 B 智能体」的落点：连接是共享的，投递按 owner 放行。
	ownerID := route.EffectiveOwner()
	if !rt.ConfigSnapshot().OwnerEnabled(ownerID) {
		rt.Security.Audit(im.AuditEntry{
			Gateway: msg.Chat.Gateway, Chat: msg.Chat.String(), UserID: msg.UserID,
			Action: "owner_disabled",
			Detail: "归属未启用: " + ownerLabelOf(ownerID),
		})
		return
	}
	auditDetail := truncate(msg.Text, 120)
	if strings.TrimSpace(auditDetail) == "" {
		auditDetail = fmt.Sprintf("[%d image(s)]", len(imImageBlocks(msg.Attachments)))
	}
	rt.Security.Audit(im.AuditEntry{Gateway: msg.Chat.Gateway, Chat: msg.Chat.String(), UserID: msg.UserID, Action: "message_received", Detail: auditDetail, Allowed: true})

	// ④ 文本指令（/new /list /help /switch）：不驱动会话，直接处理并回复。
	// 只对项目路由有意义（它们操作的是工作区会话集合）；agent/group 路由的会话是枢纽
	// 会话，没有「同工作区的其它会话」可切，故不拦文本。
	if route.TargetKind() == "workspace" {
		if handled := b.handleCommand(route.Workspace, msg); handled {
			return
		}
	}

	// ⑤ 驱动会话：按路由目标解析（项目会话 / 智能体 DM / 群会话）
	b.mu.Lock()
	alias := b.activeAlias[msg.Chat.String()]
	b.mu.Unlock()
	sessionID := b.targetSessionID(route, msg.Chat, alias)
	if sessionID == "" {
		rt.Security.Audit(im.AuditEntry{Gateway: msg.Chat.Gateway, Chat: msg.Chat.String(), UserID: msg.UserID, Action: "route_invalid", Detail: "路由目标不完整"})
		return
	}
	// 项目路由的运行时路径 = 工作区；hub 路由（agent/group）由 askFn 按智能体 home 解析，
	// 这里的 WsPath 只对项目路由有意义（保留在 imTarget 里供日志/审计）。
	wsPath := route.Workspace
	// 写镜像表（bidirectional）：IM 发起的会话自动双向——事件侧 MirrorsForSession 能查到
	// 并推送回复回该 Chat。这是 IM 对话主链路的另一半（收→执行→推回）。
	// 幂等：同一 session+chat 已存在则跳过（避免重复行）。
	cfg := rt.ConfigSnapshot()
	hasMirror := false
	for _, mc := range cfg.Mirrors {
		if mc.SessionID == sessionID && mc.Chat.Gateway == msg.Chat.Gateway && mc.Chat.ChatID == msg.Chat.ChatID {
			hasMirror = true
			break
		}
	}
	if !hasMirror {
		cfg.Mirrors = append(cfg.Mirrors, im.MirrorConfig{
			SessionID: sessionID,
			Chat:      msg.Chat,
			Mode:      im.MirrorBidirectional,
		})
		rt.SetConfig(cfg)
		rt.Router.Update(cfg)
		// 持久化镜像表（IM 发起的会话跨重启保留）
		if b.saveCfg != nil {
			if err := b.saveCfg(cfg); err != nil {
				fmt.Fprintf(os.Stderr, "✗ im 持久化镜像表: %v\n", err)
			}
		}
	}
	if b.askFn != nil {
		b.askFn(imTarget{
			Owner:     ownerID,
			Route:     route,
			WsPath:    wsPath,
			SessionID: sessionID,
			Kind:      route.TargetKind(),
		}, msg.Text, imImageBlocks(msg.Attachments), msg.UserName)
	}
}

// imImageBlocks IM 附件 → core.Content 图片块（data URL）。非图片附件（未来扩展的
// 文件类型）不进上下文——由各 Gateway 自行降级为文本说明。
// 纯图片消息（text 为空）也产出内容块：调用方据此投递「只有图」的用户消息
// （Session/AgentLoop 侧 image-only 消息已支持，见 core.NewUserMessage 语义）。
func imImageBlocks(atts []im.Attachment) []core.Content {
	var out []core.Content
	for _, a := range atts {
		if a.Type != "image" || a.URL == "" {
			continue
		}
		mime := a.MimeType
		if mime == "" {
			mime = "image/png"
		}
		out = append(out, core.Content{Type: core.ContentTypeImage, Content: a.URL, MimeType: mime})
	}
	return out
}

// OnGatewayAction IM 按钮回调 → 审批决策（approve/reject/later）或提问回答（answer）。
func (b *imBridge) OnGatewayAction(a im.GatewayAction) {
	rt := b.rt
	// 授权校验（防止群里他人代批/代答）
	if !rt.Security.UserAllowed(a.Chat.Gateway, a.UserID) {
		rt.Security.Audit(im.AuditEntry{Gateway: a.Chat.Gateway, Chat: a.Chat.String(), UserID: a.UserID, Action: "action_rejected", Detail: "用户不在授权名单", Allowed: false})
		return
	}
	// 提问卡按钮：锚在 pendingQuestions，不在 ApprovalManager —— 必须在下面「无审批管理器
	// 就直接 return」之前分派，否则一次提问发生时（通常没有待批审批）会被静默吞掉。
	if a.ButtonID == "answer" {
		b.handleQuestionAnswer(a)
		return
	}
	b.mu.Lock()
	am := b.approvals[a.Chat.String()]
	b.mu.Unlock()
	if am == nil {
		return
	}
	// value = approval_id（Renderer.approvalMessage 里 value=Id）
	approvalID := a.Value
	if approvalID == "" {
		return
	}
	ap, ok := am.Get(approvalID)
	if !ok {
		return
	}
	switch a.ButtonID {
	case "approve":
		if ok, _ := am.Decide(approvalID, true, a.UserID); ok && b.approveFn != nil {
			_ = b.approveFn(ap.Workspace, ap.SessionID, approvalID, true)
		}
	case "reject":
		if ok, _ := am.Decide(approvalID, false, a.UserID); ok && b.approveFn != nil {
			_ = b.approveFn(ap.Workspace, ap.SessionID, approvalID, false)
		}
	case "later":
		// 稍后：保留待批，不决策
	}
	rt.Security.Audit(im.AuditEntry{Gateway: a.Chat.Gateway, Chat: a.Chat.String(), UserID: a.UserID, Action: "approval_" + a.ButtonID, Detail: approvalID, Allowed: true})
}

// handleQuestionAnswer 处理提问卡按钮（ButtonID = "answer"，载荷见 im.QuestionValue）。
//
// 四条纪律：
//  1. **幂等**：同一 (batchID, questionID) 第二次点击不再调 AnswerQuestions
//     （卡片不会被"消耗"，用户会连点；重复注入会把一批回答塞两次给等待器）。
//     闸门是 im.QuestionLedger —— 并发双击只有一个能认领成功。
//  2. **有回执**（S-11）：答成功要**看见**（平台能改写就原地把卡片改成「已选：…」并收起按钮，
//     否则补发一行回执）；重复点击也要**看见**（「这一题已经回答过：<label>」）；
//     陈旧/失效的卡片同样要说一句。静默 no-op 正是本仓反复报障的形态。
//  3. **不假装成功**：answerFn 失败要回滚幂等标记并回一句「请在桌面端作答」——
//     吞掉错误会让这张卡永久失效（重试被当成重复点击）。
//  4. **只走审计 + 日志**：IM 网关在别的 goroutine 上，任何 panic 都会带走整条连接。
func (b *imBridge) handleQuestionAnswer(a im.GatewayAction) {
	rt := b.rt
	chatKey := a.Chat.String()
	ch, ok := im.ParseQuestionValue(a.Value)
	if !ok {
		rt.Security.Audit(im.AuditEntry{Gateway: a.Chat.Gateway, Chat: chatKey, UserID: a.UserID, Action: "question_answer_invalid", Detail: truncate(a.Value, 120), Allowed: false})
		return
	}
	b.mu.Lock()
	q := b.pendingQuestions[questionKey(a.Chat, ch.BatchID)]
	if q == nil {
		b.mu.Unlock()
		// 批次已收尾（超时/会话关闭/已被桌面端答过）：不猜、不答、留痕 —— 并且告诉手里
		// 还捏着那张卡的人「这张卡不会再处理了」（否则点了没反应，还以为是网络问题）。
		rt.Security.Audit(im.AuditEntry{Gateway: a.Chat.Gateway, Chat: chatKey, UserID: a.UserID, Action: "question_answer_stale", Detail: ch.BatchID, Allowed: false})
		b.replyQuestion(a.Chat, a.MessageID, "closed", nil, im.QuestionClosedReply(ch.BatchID))
		return
	}
	if prev, answered := q.Answers.Answer(ch.QuestionID); answered {
		sessionID := q.SessionID
		// 同一个人连点同一题：只说一次（回执不刷屏），但每次点击都留审计
		notified := q.Notified[dupNoticeKey(ch.QuestionID, a.UserID)]
		b.mu.Unlock()
		rt.Security.Audit(im.AuditEntry{Gateway: a.Chat.Gateway, Chat: chatKey, UserID: a.UserID, Action: "question_answer_dup", Detail: ch.BatchID + " prev=" + prev, Allowed: true, SessionID: sessionID})
		if notified {
			return
		}
		// **绝不静默丢弃**：告诉他这题已经答过、当时选的是哪个（label 来自账本，不是这次点击）。
		// messageID 传空 = 强制补一条**新**消息：同一张卡改写两次，读者眼里什么都没发生。
		if b.replyQuestion(a.Chat, "", "dup", nil, im.QuestionDuplicateReply(ch.BatchID, prev)) {
			b.markQuestionNotified(a.Chat, ch.BatchID, dupNoticeKey(ch.QuestionID, a.UserID))
		}
		return
	}
	// 单题锚与批次里的那一题必须一致：批次 id 一样但题号对不上 = 陈旧/伪造载荷，
	// 拿它去答会「答到别的题上」。
	if ch.QuestionID != q.Question.Id {
		b.mu.Unlock()
		rt.Security.Audit(im.AuditEntry{Gateway: a.Chat.Gateway, Chat: chatKey, UserID: a.UserID, Action: "question_answer_invalid", Detail: ch.BatchID + " q=" + ch.QuestionID, Allowed: false})
		return
	}
	// 下标必须落在「卡片发出去时」的选项表内（陈旧卡片/伪造载荷都不能把一次点击
	// 变成别的回答；越界一律拒，不夹取）。
	if !ch.Skip && (ch.OptionIndex < 0 || ch.OptionIndex >= len(q.Question.Options)) {
		b.mu.Unlock()
		rt.Security.Audit(im.AuditEntry{Gateway: a.Chat.Gateway, Chat: chatKey, UserID: a.UserID, Action: "question_answer_invalid", Detail: ch.BatchID + " index=" + fmt.Sprint(ch.OptionIndex), Allowed: false})
		return
	}
	label := ""
	if !ch.Skip {
		label = q.Question.Options[ch.OptionIndex].Label
	}
	if ch.Skip {
		// 「先不答」= 这张卡交给桌面端：摘掉条目（后续点击按 stale 处理，不会再答）
		delete(b.pendingQuestions, questionKey(a.Chat, ch.BatchID))
	}
	sessionID, wsPath, messageID := q.SessionID, q.Workspace, q.MessageID
	if messageID == "" {
		messageID = a.MessageID // 平台回调里带消息 id 时也能改写
	}
	question := q.Question
	if !ch.Skip {
		if q.Answers == nil {
			q.Answers = im.NewQuestionLedger()
		}
		// 先占位：并发双击只能有一次落到 Session（第二个在 Claim 上被拒 → 走上面的重复回执）
		_, _ = q.Answers.Claim(ch.QuestionID, label)
	}
	b.mu.Unlock()

	if ch.Skip {
		b.replyQuestion(a.Chat, messageID, "skip", nil, im.QuestionSkipReply(ch.BatchID))
		rt.Security.Audit(im.AuditEntry{Gateway: a.Chat.Gateway, Chat: chatKey, UserID: a.UserID, Action: "question_skipped", Detail: ch.BatchID, Allowed: true, SessionID: sessionID})
		return
	}
	if b.answerFn == nil {
		b.unmarkQuestion(a.Chat, ch.BatchID, ch.QuestionID)
		fmt.Fprintf(os.Stderr, "✗ im answer_question %s: answerFn 未装配\n", ch.BatchID)
		rt.Security.Audit(im.AuditEntry{Gateway: a.Chat.Gateway, Chat: chatKey, UserID: a.UserID, Action: "question_answer_failed", Detail: ch.BatchID + " answerFn=nil", Allowed: false, SessionID: sessionID})
		return
	}
	answers := []events.QuestionAnswer{im.AnswerForOption(ch.QuestionID, ch.OptionIndex, label)}
	if err := b.answerFn(wsPath, sessionID, ch.BatchID, answers); err != nil {
		// 回滚幂等标记：否则用户再点一次会被当成重复点击，这题就永远答不上了
		b.unmarkQuestion(a.Chat, ch.BatchID, ch.QuestionID)
		fmt.Fprintf(os.Stderr, "✗ im answer_question %s: %v\n", ch.BatchID, err)
		rt.Security.Audit(im.AuditEntry{Gateway: a.Chat.Gateway, Chat: chatKey, UserID: a.UserID, Action: "question_answer_failed", Detail: ch.BatchID + " " + err.Error(), Allowed: false, SessionID: sessionID})
		b.replyQuestion(a.Chat, messageID, "failed", nil, im.QuestionFailReply(ch.BatchID, err.Error()))
		return
	}
	rt.Security.Audit(im.AuditEntry{Gateway: a.Chat.Gateway, Chat: chatKey, UserID: a.UserID, Action: "question_answer", Detail: ch.BatchID + " label=" + label, Allowed: true, SessionID: sessionID})
	// **答了就要看得见**：能改写卡片就把这张卡变成「已选：<label>」+ 零按钮（读者一眼知道发生了、
	// 也再点不动）；不能改写就补一行回执（≤1 行）。回执本身也走 message_sent 审计。
	card := im.QuestionAnsweredCard(ch.BatchID, question, ch.OptionIndex, label)
	b.replyQuestion(a.Chat, messageID, "answered", card.Card, im.QuestionAnsweredReply(ch.BatchID, label))
}

// replyQuestion 给提问卡回一句收尾：平台能原地改写卡片就改写（card 非空时用它，否则用
// 「同标题 + 无按钮 + text 正文」的收尾卡），不能改写就补发一条 text 回执。
// 两种情况都不留「还能点、却不会再被处理」的卡片。
//
// messageID 空 = 强制补发（重复点击的回执必须是一条**新**消息：同一张卡改写两次，
// 读者眼里什么都没发生）。detail 只用于审计（answered / dup / skip / failed / closed），
// 不参与文案。返回是否真的送出了回执：调用方据此决定「已提示过」的标记
// （发失败就不标，下次点击还能补上）。
func (b *imBridge) replyQuestion(chat im.Chat, messageID, detail string, card *im.Card, text string) bool {
	gw := b.gatewayFor(chat)
	if gw == nil {
		b.rt.Security.Audit(im.AuditEntry{Gateway: chat.Gateway, Chat: chat.String(), Action: "send_skip", Detail: "gateway 实例缺失（提问回执 " + detail + "）", Allowed: false})
		return false
	}
	ctx := context.Background()
	// 原地改写：同标题、无按钮的卡片（旧卡片留着按钮 = 还能点却不再处理）
	if messageID != "" && gw.Capabilities().UpdateMessage {
		msg := im.QuestionResolvedCard(text)
		if card != nil {
			msg = im.OutMessage{Kind: im.KindCard, Card: card}
		}
		if err := gw.Update(ctx, messageID, msg); err == nil {
			b.rt.Security.Audit(im.AuditEntry{Gateway: chat.Gateway, Chat: chat.String(), Action: "message_sent", Detail: "question card updated (" + detail + ")", Allowed: true})
			return true
		}
	}
	if _, err := gw.Send(ctx, chat, im.OutMessage{Kind: im.KindMarkdown, Text: text}); err != nil {
		fmt.Fprintf(os.Stderr, "✗ im question reply %s: %v\n", chat.String(), err)
		b.rt.Security.Audit(im.AuditEntry{Gateway: chat.Gateway, Chat: chat.String(), Action: "send_failed", Detail: fmt.Sprintf("question reply (%s) err=%v", detail, err), Allowed: false})
		return false
	}
	b.rt.Security.Audit(im.AuditEntry{Gateway: chat.Gateway, Chat: chat.String(), Action: "message_sent", Detail: "question card reply (" + detail + ")", Allowed: true})
	return true
}

// dupNoticeKey 「已答过」回执的去重键（题 + 人）：一个人连点只说一次，
// 群聊里第二个人点同一题仍会被单独告知（不能因为别人点过就把他静默吞掉）。
func dupNoticeKey(questionID, userID string) string {
	return questionID + "\x00" + userID
}

// markQuestionNotified 记下「已给这个人发过这一题的已答回执」（发成功后才记）。
func (b *imBridge) markQuestionNotified(chat im.Chat, batchID, key string) {
	b.mu.Lock()
	if q := b.pendingQuestions[questionKey(chat, batchID)]; q != nil {
		if q.Notified == nil {
			q.Notified = make(map[string]bool)
		}
		q.Notified[key] = true
	}
	b.mu.Unlock()
}

// --- 装配辅助 ---

// Attach 把 Gateway 的消息/动作回调接到桥。
func (b *imBridge) Attach() {
	for _, g := range b.rt.GatewaySnapshot() {
		g.OnMessage(b.OnInMessage)
		g.OnAction(b.OnGatewayAction)
	}
}

// imExternalAttachments 把 IM 图片块转成 Hub 附件（只保留图片；文件引用由渠道侧降级为文本）。
func imExternalAttachments(images []core.Content) []agenthub.Attachment {
	out := make([]agenthub.Attachment, 0, len(images))
	for _, c := range images {
		if c.Type != core.ContentTypeImage || strings.TrimSpace(c.Content) == "" {
			continue
		}
		out = append(out, agenthub.Attachment{Kind: agenthub.AttachmentKindImage, DataURL: c.Content, MIME: c.MimeType})
	}
	return out
}

// hubSendExternal 把渠道消息交给 hub_send 的同一条处理路径（落 DM 账本 → Ask → 事件）。
// internal=true 抑制 command_response：这条路径没有前端在等响应。
func (m *manager) hubSendExternal(agentID, text string, images []core.Content, senderName, ws string) {
	if m == nil || strings.TrimSpace(agentID) == "" {
		return
	}
	if _, _, err := m.hubLoadAgent(agentID); err != nil {
		fmt.Fprintf(os.Stderr, "✗ im hub dm target %s: %v\n", agentID, err)
		return
	}
	m.hubSend(command{
		Type: CmdHubSend,
		Payload: map[string]any{
			"workspace":   ws,
			"agent_id":    agentID,
			"text":        text,
			"attachments": imExternalAttachments(images),
			"sender_kind": string(agenthub.SenderExternal),
			"sender_name": senderName,
		},
		internal: true,
	})
}

// hubGroupSendExternal 把渠道消息交给 hub_group_send 的同一条处理路径
// （落群日志 → @ 路由 → 回执/接龙 → hub_message/hub_round）。
func (m *manager) hubGroupSendExternal(groupID, executorID, text string, images []core.Content, senderName, ws string) {
	if m == nil || strings.TrimSpace(groupID) == "" {
		return
	}
	st, err := m.hubStore()
	if err != nil {
		fmt.Fprintf(os.Stderr, "✗ im hub group store %s: %v\n", groupID, err)
		return
	}
	if g, err := st.LoadGroup(context.Background(), agenthub.GroupID(groupID)); err != nil || g == nil || g.Deleted {
		fmt.Fprintf(os.Stderr, "✗ im hub group target %s: %v\n", groupID, err)
		return
	}
	payload := map[string]any{
		"workspace":   ws,
		"group_id":    groupID,
		"text":        text,
		"attachments": imExternalAttachments(images),
		"sender_kind": string(agenthub.SenderExternal),
		"sender_name": senderName,
	}
	if strings.TrimSpace(executorID) != "" {
		// 显式把渠道接待者作为本轮目标：无 @ 的外部消息也要有人接。
		payload["mentions"] = []string{executorID}
	}
	m.hubGroupSend(command{Type: CmdHubGroupSend, Payload: payload, internal: true})
}

// preferredModel 新会话默认模型：最近一次 switch_model 的选择优先，
// 否则回退 provider 默认模型（与前端 globalPrefs 语义对齐：IM 会话复用桌面端当前选择）。
func (m *manager) preferredModel() string {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.lastModel != "" {
		return m.lastModel
	}
	return m.provCfg.defaultModel()
}

// attachManager 装配 bridge 回调（askFn/approveFn/bindConfirmFn）。
// m 为 manager；wsPath 用于会话路由。
func (b *imBridge) attachManager(m *manager, wsPath string) {
	ctx := context.Background()
	b.askFn = func(t imTarget, text string, images []core.Content, senderName string) {
		// Hub 路由必须走 hub_send / hub_group_send 的同一条业务路径：只 Ask 模型会让
		// 飞书消息进不了 Hub 账本/时间线，也没有 @ 路由/接龙。项目路由保持原样。
		switch t.Kind {
		case "agent":
			m.hubSendExternal(t.Route.Agent, text, images, senderName, t.WsPath)
			return
		case "group":
			// 群路由的 agent 是这条渠道的「接待者」：外部消息没有 @ 也要唤醒它，
			// 否则绑定后飞书群里说话会只落日志、没人回应（与桌面群「无 @ 只记录」不同）。
			m.hubGroupSendExternal(t.Route.Group, t.Route.Agent, text, images, senderName, t.WsPath)
			return
		}
		// 项目路由：保持既有会话装配入口（不另造会话）。
		bs := m.get(t.WsPath, t.SessionID)
		if bs == nil {
			// 会话不存在 → 创建（IM 发起）
			var err error
			bs, err = m.create(t.WsPath, t.SessionID, "")
			if err != nil {
				fmt.Fprintf(os.Stderr, "✗ im create session %s: %v\n", t.SessionID, err)
				return
			}
		}
		// 内容块：文本块（有文本时）+ 图片块（IM 图片附件）。纯图片消息（无文本）
		// 只发图片块 —— 与桌面端「空文本 + 附件」语义一致（isEmptyContent 认非文本块）。
		blocks := make([]core.Content, 0, len(images)+1)
		if strings.TrimSpace(text) != "" {
			blocks = append(blocks, core.Content{Type: core.ContentTypeText, Content: text})
		}
		blocks = append(blocks, images...)
		if len(blocks) == 0 {
			return // 空消息（无文本无图）：不投递
		}
		if err := bs.s.Ask(ctx, core.NewUserMessage(blocks...)); err != nil {
			fmt.Fprintf(os.Stderr, "✗ im ask %s: %v\n", t.SessionID, err)
			return
		}
		bs.lastActive.Store(time.Now().UnixMilli())
		bs.wakeRun()
	}
	b.saveCfg = func(cfg im.Config) error {
		return im.SaveConfig(m.imConfigPath(), cfg)
	}
	b.approveFn = func(ws, sessionID, approvalID string, approve bool) error {
		bs := m.get(ws, sessionID)
		if bs == nil {
			return fmt.Errorf("session %s not found", sessionID)
		}
		return bs.s.Approve(approvalID, approve)
	}
	// 提问回答：与 approveFn 对称（同样的会话定位口径；找不到会话就报错，
	// 由 handleQuestionAnswer 回滚幂等标记并回执，绝不假装已答）。
	b.answerFn = func(ws, sessionID, batchID string, answers []events.QuestionAnswer) error {
		bs := m.get(ws, sessionID)
		if bs == nil {
			return fmt.Errorf("session %s not found", sessionID)
		}
		return bs.s.AnswerQuestions(batchID, answers)
	}
	// 绑定确认：发桌面端弹窗事件（bridge_im_bind_confirm）；UI 确认后经 im_bind_confirm 命令回填
	b.bindConfirmFn = func(chat im.Chat, userID, text string) (string, bool) {
		m.out.writeLine(map[string]any{
			"event_type": "im_bind_confirm_requested",
			"workspace":  wsPath,
			"data": map[string]any{
				"chat":    chat,
				"user_id": userID,
				"text":    truncate(text, 80),
			},
		})
		// 返回空 = 未确认（等待桌面端 im_bind_confirm 命令回填路由后重试）
		return "", false
	}
}

// RegisterApproval 注册审批（事件侧 ToolApprovalRequested 到达时调用）。
func (b *imBridge) RegisterApproval(wsPath, sessionID string, chat im.Chat, messageID, approvalID, toolName string, textMode bool) {
	b.mu.Lock()
	am, ok := b.approvals[chat.String()]
	if !ok {
		am = im.NewApprovalManager(0, func(a *im.Approval) {
			// 决策后更新卡片（可选）
		})
		b.approvals[chat.String()] = am
	}
	b.mu.Unlock()
	am.Register(approvalID, sessionID, wsPath, chat, messageID, toolName, textMode)
}

// RegisterQuestion 登记一条待答提问（事件侧 AskUserQuestion 到达、且卡片确实带按钮时调用）。
// 与 RegisterApproval 同构：事件先行、回调后到；重复事件同键覆盖（幂等）。
func (b *imBridge) RegisterQuestion(wsPath, sessionID string, chat im.Chat, ev *events.AskUserQuestion) {
	if ev == nil || ev.Id == "" || len(ev.Questions) != 1 {
		return
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.pendingQuestions == nil {
		b.pendingQuestions = make(map[string]*imQuestion)
	}
	b.sweepQuestionsLocked(time.Now())
	b.pendingQuestions[questionKey(chat, ev.Id)] = &imQuestion{
		BatchID:   ev.Id,
		SessionID: sessionID,
		Workspace: wsPath,
		Chat:      chat,
		Question:  ev.Questions[0],
		Answers:   im.NewQuestionLedger(),
		Notified:  make(map[string]bool),
		CreatedAt: time.Now(),
	}
}

// setQuestionMessageID 回填卡片消息 id（发送成功后调用；点「先不答」时原地改写那张卡）。
func (b *imBridge) setQuestionMessageID(chat im.Chat, batchID, messageID string) {
	if messageID == "" {
		return
	}
	b.mu.Lock()
	if q := b.pendingQuestions[questionKey(chat, batchID)]; q != nil {
		q.MessageID = messageID
	}
	b.mu.Unlock()
}

// unmarkQuestion 撤销幂等标记（回答没生效时用：让用户可以再点一次）。
func (b *imBridge) unmarkQuestion(chat im.Chat, batchID, questionID string) {
	b.mu.Lock()
	if q := b.pendingQuestions[questionKey(chat, batchID)]; q != nil {
		q.Answers.Rollback(questionID)
	}
	b.mu.Unlock()
}

// dropQuestionsForSession 摘掉某会话的全部待答提问（会话关闭时调用）。
func (b *imBridge) dropQuestionsForSession(sessionID string) {
	if sessionID == "" {
		return
	}
	b.mu.Lock()
	for k, q := range b.pendingQuestions {
		if q.SessionID == sessionID {
			delete(b.pendingQuestions, k)
		}
	}
	b.mu.Unlock()
}

// sweepQuestionsLocked 清理过期提问（调用方持锁）。
// 提问的等待窗口是 events.MaxQuestionTimeout（30 分钟），超时后等待器就没了，
// 条目再留着只会变成「点了 stale」；留 5 分钟余量给慢网络上的最后一次点击。
func (b *imBridge) sweepQuestionsLocked(now time.Time) {
	cut := now.Add(-(events.MaxQuestionTimeout + 5*time.Minute))
	for k, q := range b.pendingQuestions {
		if q.CreatedAt.Before(cut) {
			delete(b.pendingQuestions, k)
		}
	}
}

// questionKey pendingQuestions 的键（chat + 批次）。用 NUL 分隔：chat id / 批次 id 里
// 可能出现的任何可见字符都不会把两条记录并成一条。
func questionKey(chat im.Chat, batchID string) string {
	return chat.String() + "\x00" + batchID
}

// chatSessionID 由 Chat 派生会话 id（稳定：同一 Chat 同一会话）。
// alias 非空 → 命名会话（/new <alias> 派生；同 chat 可多会话）。
func chatSessionID(chat im.Chat) string {
	return chatSessionIDAlias(chat, "")
}

// chatSessionIDAlias 带会话别名的派生：im-{gateway}-{chat_id} 或 im-{gateway}-{chat_id}-{alias}。
// targetSessionID 按路由目标算会话 id（owner 隔离后的三种投递形态）。
//
//	group(+agent) → hub.<agent>.g.<group>（群会话；agent 是该群执行者）
//	agent         → hub.<agent>.dm（智能体 DM）
//	workspace     → im-<gateway>-<chatid>[-alias]（项目会话，保持原有语义）
//
// 空串 = 路由目标不完整（调用方拒绝投递，不猜一个默认目标）。
func (b *imBridge) targetSessionID(route im.RouteConfig, chat im.Chat, alias string) string {
	switch route.TargetKind() {
	case "group":
		if route.Agent == "" || route.Group == "" {
			return ""
		}
		return hubSessionID(route.Agent, agenthub.Scope{Kind: agenthub.ScopeGroup, GroupID: agenthub.GroupID(route.Group)})
	case "agent":
		if route.Agent == "" {
			return ""
		}
		return hubSessionID(route.Agent, agenthub.Scope{Kind: agenthub.ScopeDM})
	case "workspace":
		if route.Workspace == "" {
			return ""
		}
		return chatSessionIDAlias(chat, alias)
	}
	return ""
}

// ownerLabelOf 归属的短标签（审计 detail 用；空归属标 unbound）。
func ownerLabelOf(ownerID string) string {
	if ownerID == "" {
		return "unbound"
	}
	return owner.Label(ownerID)
}

func chatSessionIDAlias(chat im.Chat, alias string) string {
	base := "im-" + chat.Gateway + "-" + chat.ChatID
	if alias == "" {
		return base
	}
	return base + "-" + alias
}

// imCommand IM 文本指令（@机器人 /xxx；单聊直接 /xxx）。
type imCommand struct {
	name  string // new | list | help | switch
	alias string // 指令参数（/new mytask → alias="mytask"）
}

// parseIMCommand 解析文本指令。非指令返回 ok=false。
// 指令：以 "/" 开头（群聊时 @ 前缀已剥）；空指令忽略。
func parseIMCommand(text string) (imCommand, bool) {
	t := strings.TrimSpace(text)
	if t == "" || t[0] != '/' {
		return imCommand{}, false
	}
	// 支持 "@br-claw /new xxx"：剥掉开头的 @ 提及（stripMentionKeys 已处理，但双保险）
	t = stripMentionKeysLocal(t)
	t = strings.TrimSpace(t)
	if t == "" || t[0] != '/' {
		return imCommand{}, false
	}
	fields := strings.Fields(t)
	name := strings.TrimPrefix(fields[0], "/")
	alias := ""
	if len(fields) > 1 {
		alias = strings.TrimSpace(strings.Join(fields[1:], " "))
	}
	switch name {
	case "new", "list", "help", "switch":
		return imCommand{name: name, alias: alias}, true
	default:
		return imCommand{}, false
	}
}

// handleCommand 处理 IM 文本指令。返回 true = 已处理（不再驱动会话）。
// 指令结果直接发回当前 Chat（经 Gateway.Send；不写会话历史）。
func (b *imBridge) handleCommand(wsPath string, msg im.InMessage) bool {
	cmd, ok := parseIMCommand(msg.Text)
	if !ok {
		return false
	}
	gw := b.gatewayFor(msg.Chat)
	if gw == nil {
		return true // 网关缺失：指令无法回复，但不再当普通消息
	}
	ctx := context.Background()
	send := func(text string) {
		_, err := gw.Send(ctx, msg.Chat, im.OutMessage{Kind: im.KindText, Text: text})
		if err != nil {
			b.rt.Security.Audit(im.AuditEntry{Gateway: msg.Chat.Gateway, Chat: msg.Chat.String(), UserID: msg.UserID, Action: "command_reply_failed", Detail: err.Error(), Allowed: true})
		}
	}

	switch cmd.name {
	case "help":
		send("📋 **go-code IM 指令**\n" +
			"`/new [名字]` — 新建会话（同群可开多个，名字可选）\n" +
			"`/list` — 列出本会话关联的会话\n" +
			"`/switch <名字>` — 切换到此会话\n" +
			"`/help` — 本帮助\n" +
			"\n直接发消息 = 在当前会话继续对话")
		return true

	case "new":
		// 新建会话：派生新 id（默认或别名），挂镜像，后续消息进新会话
		sessionID := chatSessionIDAlias(msg.Chat, cmd.alias)
		if sessionID == chatSessionID(msg.Chat) {
			// 无别名：默认会话已存在 → 清空上下文需换 id；用时间戳后缀区分
			cmd.alias = fmt.Sprintf("s%d", time.Now().Unix())
			sessionID = chatSessionIDAlias(msg.Chat, cmd.alias)
		}
		// 幂等挂镜像（新会话 → 该 chat 双向推送）
		cfg := b.rt.ConfigSnapshot()
		hasMirror := false
		for _, mc := range cfg.Mirrors {
			if mc.SessionID == sessionID && mc.Chat.Gateway == msg.Chat.Gateway && mc.Chat.ChatID == msg.Chat.ChatID {
				hasMirror = true
				break
			}
		}
		if !hasMirror {
			cfg.Mirrors = append(cfg.Mirrors, im.MirrorConfig{
				SessionID: sessionID,
				Chat:      msg.Chat,
				Mode:      im.MirrorBidirectional,
			})
			b.rt.SetConfig(cfg)
			b.rt.Router.Update(cfg)
			if b.saveCfg != nil {
				if err := b.saveCfg(cfg); err != nil {
					fmt.Fprintf(os.Stderr, "✗ im 持久化镜像表: %v\n", err)
				}
			}
		}
		// 记录当前别名：后续消息进新会话
		b.mu.Lock()
		b.activeAlias[msg.Chat.String()] = cmd.alias
		b.mu.Unlock()
		send(fmt.Sprintf("✅ 已新建会话 **%s**（id: %s）\n直接发消息即可开始", cmd.alias, sessionID))
		return true

	case "list":
		// 列出本 chat 关联的会话（镜像表里同 chat 的 session）
		mirrors := b.rt.Router.MirrorsForChat(msg.Chat)
		if len(mirrors) == 0 {
			send("📭 当前没有关联会话，发消息会自动创建")
			return true
		}
		lines := []string{"📚 **本群关联会话**"}
		for _, mc := range mirrors {
			lines = append(lines, "- `"+mc.SessionID+"`")
		}
		send(strings.Join(lines, "\n"))
		return true

	case "switch":
		// 切换到命名会话（id = im-{gateway}-{chat}-{alias}）；不存在则提示用 /new
		if cmd.alias == "" {
			send("⚠️ 用法：`/switch <名字>`（名字来自 /new 时指定的别名）")
			return true
		}
		target := chatSessionIDAlias(msg.Chat, cmd.alias)
		// 检查镜像表是否有该会话
		mirrors := b.rt.Router.MirrorsForChat(msg.Chat)
		found := false
		for _, mc := range mirrors {
			if mc.SessionID == target {
				found = true
				break
			}
		}
		if !found {
			send(fmt.Sprintf("⚠️ 会话 **%s** 不存在，先 `/new %s` 创建", cmd.alias, cmd.alias))
			return true
		}
		// 记录当前别名：后续消息进目标会话
		b.mu.Lock()
		b.activeAlias[msg.Chat.String()] = cmd.alias
		b.mu.Unlock()
		send(fmt.Sprintf("🔄 已切换到会话 **%s**（id: %s）\n直接发消息进入该会话", cmd.alias, target))
		return true
	}
	return true
}

func truncate(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n] + "…"
}

// stripMentionKeysLocal 去掉文本里的 @ 占位符（@_user_N），保留用户实际输入。
// （与 im/feishu 内部实现一致；指令解析需要——群聊 @ 后带指令文本）
func stripMentionKeysLocal(s string) string {
	re := regexp.MustCompile(`@_user_\d+`)
	return strings.TrimSpace(re.ReplaceAllString(s, ""))
}
