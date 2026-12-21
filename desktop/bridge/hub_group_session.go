package main

// hub_group_session.go：群内智能体会话与轮次收尾（P3b-01a，方案 §6.5.6）。
//
// 每 (group, agent) 一个确定性会话 hub.<agent>.g.<group>；群 @ 唤醒时构建
// agent_context_seq → trigger_seq 的增量快照，作为 hidden hub_group_wake 块交给
// 该会话。AgentEnd 由 finishHubRound 统一提交 final hub_message（与 P3a-09 的
// 流式 message_id 对齐），并把游标推进到 trigger_seq —— 只推进「已看过」的部分，
// 运行期间到达的他人消息留到下一次唤醒。

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/seven7628/hai-harness/agenthub"
	"github.com/seven7628/hai-harness/core"
	"github.com/seven7628/hai-harness/events"
	"github.com/seven7628/hai-harness/provider"
)

// hubGroupAssembleHook 仅测试用：群会话装配在**持有 agent 锁**、createIn 之前的确定性
// 屏障（生产恒为 nil）。用来复现「名册重建与装配并发」的 TOCTOU（P3b-01b N1）。
var hubGroupAssembleHook func(agentID string)

// hubWakeAskHook 仅测试用：投递前注入 Ask 错误（生产恒 nil）。用来复现
// 「provider 429 落在投递窗口」——那一条必须退回队列退避，不能标 failed。
var hubWakeAskHook func(agentID string) error

// hubGroupAssembleBarrier 在读钩子时取一次快照：调用方可能并发清空钩子。
func hubGroupAssembleBarrier(agentID string) {
	if hook := hubGroupAssembleHook; hook != nil {
		hook(agentID)
	}
}

// hubGroupSession 取或首次装配某智能体在群里的会话。
// 与 hubDMSession 同一条懒创建路径，只是 sid/spec 带群作用域。
func (m *manager) hubGroupSession(agentID, groupID string) (*bridgeSession, error) {
	agentID = strings.TrimSpace(agentID)
	groupID = strings.TrimSpace(groupID)
	if agentID == "" || groupID == "" {
		return nil, fmt.Errorf("%w: 群会话需要 agent_id/group_id", agenthub.ErrInvalid)
	}
	st, err := m.hubStore()
	if err != nil {
		return nil, err
	}
	ctx := context.Background()
	g, err := st.LoadGroup(ctx, agenthub.GroupID(groupID))
	if err != nil {
		return nil, err
	}
	if g == nil || g.Deleted {
		return nil, fmt.Errorf("%w: 群组 %s 不存在", agenthub.ErrNotFound, groupID)
	}
	p, _, err := m.hubLoadAgent(agentID)
	if err != nil {
		return nil, err
	}
	if p == nil || p.Deleted {
		return nil, fmt.Errorf("%w: 智能体 %s 不存在", agenthub.ErrNotFound, agentID)
	}
	if !groupHasMember(g, p.ID) {
		return nil, fmt.Errorf("%w: %s 不是群 %s 的成员", agenthub.ErrInvalid, agentID, groupID)
	}
	ws := m.hubRuntime(agentID)
	if ws == nil {
		return nil, fmt.Errorf("%w: hub runtime 不可用（正在关停）", agenthub.ErrInvalid)
	}
	sid := hubSessionID(agentID, agenthub.Scope{Kind: agenthub.ScopeGroup, GroupID: g.ID})
	unlock := m.lockHubAgent(agentID)
	defer unlock()
	ws.mu.Lock()
	existing := ws.sessions[sid]
	ws.mu.Unlock()
	if existing != nil {
		if existing.ctx.Err() != nil {
			// 已关闭的会话不能再接新一轮：顺手清闩，避免它把智能体永久标忙。
			// hubDispatchPending 同口径：Ask 成功后会话关掉（AgentStart 不会再来）
			// 会让忙判据永久为真（P3b-03 N6）。
			existing.hubGroupBusy.Store(false)
			existing.hubGroupOwner.Store(0)
			existing.hubDispatchPending.Store(false)
			return nil, fmt.Errorf("%w: 群会话 %s 已关闭", agenthub.ErrInvalid, sid)
		}
		// 每次取会话都对齐一次群模式：策略可能在别处改过（多端/命令），
		// SetMode 是快照赋值，重复设置零成本，但漏了就是「UI 显示 readonly、实际照跑」。
		applyHubGroupMode(existing, g)
		return existing, nil
	}

	spec := m.hubSpecFor(p, agenthub.Scope{Kind: agenthub.ScopeGroup, GroupID: g.ID}, ws.path)
	if err := m.enrichHubGroupSpec(ctx, st, spec, g.ID); err != nil {
		return nil, err
	}
	// 名册快照已取、会话尚未发布：这里是「装配在飞」的窗口（测试屏障，生产空操作）。
	hubGroupAssembleBarrier(agentID)
	bs, err := m.createIn(ws, sid, p.Effort, sessionOpts{hub: spec})
	if err != nil {
		return nil, err
	}
	// createIn 给所有会话的默认模式是项目口径的 auto（全自动放行）；群会话必须用
	// 群策略的 Mode 覆盖，否则「群模式」就是个假开关（P6-06）。
	applyHubGroupMode(bs, g)
	return bs, nil
}

func groupHasMember(g *agenthub.Group, agentID agenthub.AgentID) bool {
	if g == nil {
		return false
	}
	for _, m := range g.Members {
		if m.AgentID == agentID {
			return true
		}
	}
	return false
}

// hubGroupMemberProfiles 群成员档案（快照名册/提示词用）；已软删的成员跳过。
func (m *manager) hubGroupMemberProfiles(ctx context.Context, st agenthub.Store, g *agenthub.Group) ([]*agenthub.AgentProfile, error) {
	if g == nil {
		return nil, nil
	}
	agents, err := st.ListAgents(ctx)
	if err != nil {
		return nil, err
	}
	byID := make(map[agenthub.AgentID]*agenthub.AgentProfile, len(agents))
	for _, a := range agents {
		if a != nil {
			byID[a.ID] = a
		}
	}
	out := make([]*agenthub.AgentProfile, 0, len(g.Members))
	for _, mem := range g.Members {
		if p := byID[mem.AgentID]; p != nil && !p.Deleted {
			out = append(out, p)
		}
	}
	return out, nil
}

// enrichHubGroupSpec 给群作用域补上 Group/Members。重建 loop 的路径也必须走这里，
// 否则 refreshHubLoops 会把群会话的 L2 名册/群工具上下文悄悄换回 DM 版本。
func (m *manager) enrichHubGroupSpec(ctx context.Context, st agenthub.Store, spec *hubSessionSpec, groupID agenthub.GroupID) error {
	if spec == nil || groupID == "" {
		return fmt.Errorf("%w: 群作用域缺 group_id", agenthub.ErrInvalid)
	}
	g, err := st.LoadGroup(ctx, groupID)
	if err != nil {
		return err
	}
	if g == nil || g.Deleted {
		return fmt.Errorf("%w: 群组 %s 不存在", agenthub.ErrNotFound, groupID)
	}
	members, err := m.hubGroupMemberProfiles(ctx, st, g)
	if err != nil {
		return err
	}
	spec.Group = g
	spec.Members = members
	return nil
}

// hubRosterRefreshHook 仅测试用：名册重建入口被调用一次记一次（生产恒 nil）。
// 用来证明 hub_group_edit 是「一次重建」，不是逐成员循环。
var hubRosterRefreshHook func(gid agenthub.GroupID)

// hubRosterRefreshBarrier 读钩子时取一次快照（同其它 barrier 惯例）。
func hubRosterRefreshBarrier(gid agenthub.GroupID) {
	if hook := hubRosterRefreshHook; hook != nil {
		hook(gid)
	}
}

// refreshHubGroupRoster 名册变化（加入/移除成员、角色/owner 转让、群改名）后，重建该群
// 每个**已装配**群会话的 loop —— 名册在 system prompt L2 里，不换 loop 的话下一次唤醒
// 看到的还是旧名册。
//
// 只换 loop（SetLoop 的快照语义：正在跑的 Run 继续用旧 loop 收尾，下一次 Run 用新的），
// 不重建引擎、不打断在飞的回合，也不动没装配过的成员（首次 wake 时按当前群渲染）。
func (m *manager) refreshHubGroupRoster(groupID agenthub.GroupID) error {
	if m == nil || groupID == "" {
		return nil
	}
	hubRosterRefreshBarrier(groupID)
	ctx := context.Background()
	st, err := m.hubStore()
	if err != nil {
		return err
	}
	g, err := st.LoadGroup(ctx, groupID)
	if err != nil {
		return err
	}
	if g == nil || g.Deleted {
		return nil // 已删除的群不会再被唤醒，没有可重建的名册
	}
	members, err := m.hubGroupMemberProfiles(ctx, st, g)
	if err != nil {
		return err
	}
	byID := make(map[agenthub.AgentID]*agenthub.AgentProfile, len(members))
	for _, p := range members {
		if p != nil {
			byID[p.ID] = p
		}
	}
	var firstErr error
	for _, member := range g.Members {
		p := byID[member.AgentID]
		if p == nil {
			continue // 档案缺失/软删：名册里是显式 fallback，没有 loop 可重建
		}
		if err := m.refreshHubGroupMemberLoop(g, p); err != nil && firstErr == nil {
			firstErr = err
		}
	}
	return firstErr
}

// refreshHubGroupMemberLoop 重建单个成员的群会话 loop（名册变化路径）。
//
// 锁序与 hubGroupSession 完全一致：先取 runtime（m.mu），再拿 agent 装配锁，最后 ws.mu。
// 「查表 → 重建」必须在 agent 锁内：装配在 lockHubAgent 里完成「取名册快照 → createIn
// 发布」，不持锁的话名册重建会在会话还没发布时读到空表而跳过，随后装配用**变化前**的
// 快照发布，旧名册静默胜出（P3b-01b N1 TOCTOU）。锁内必须二次查表。
//
// 不能持 agent 锁再调 hubRuntimeIfExists：那会变成 agent 锁 → m.mu，与 lockHubAgent 的
// m.mu → agent 锁反向。所以先取 ws，再上锁。
func (m *manager) refreshHubGroupMemberLoop(g *agenthub.Group, p *agenthub.AgentProfile) error {
	if g == nil || p == nil || p.ID == "" {
		return nil
	}
	agentID := string(p.ID)
	ws := m.hubRuntimeIfExists(agentID)
	if ws == nil {
		return nil // 没装配过：零副作用（下一次 wake 按当前群渲染）
	}
	sid := hubSessionID(agentID, agenthub.Scope{Kind: agenthub.ScopeGroup, GroupID: g.ID})
	unlock := m.lockHubAgent(agentID)
	defer unlock()
	ws.mu.Lock()
	bs := ws.sessions[sid]
	ws.mu.Unlock()
	if bs == nil || bs.ctx.Err() != nil || bs.hubEngine == nil {
		return nil
	}
	if err := m.applyHubSessionLoop(bs, p, ws); err != nil {
		return fmt.Errorf("会话 %s: %w", sid, err)
	}
	return nil
}

// refreshHubAgentRosters 智能体资料变化（改名/职责/能力/软删/恢复）后，重建它所在
// **每个群**的所有成员会话 loop：名册行是给别人看的，改名影响的是别人的 system prompt。
func (m *manager) refreshHubAgentRosters(agentID string) error {
	if m == nil || strings.TrimSpace(agentID) == "" {
		return nil
	}
	st, err := m.hubStore()
	if err != nil {
		return err
	}
	groups, err := st.ListGroups(context.Background())
	if err != nil {
		return err
	}
	var firstErr error
	for _, g := range groups {
		if g == nil || g.Deleted || !groupHasMember(g, agenthub.AgentID(agentID)) {
			continue
		}
		if err := m.refreshHubGroupRoster(g.ID); err != nil && firstErr == nil {
			firstErr = err
		}
	}
	return firstErr
}

// wakeGroupRound 把**人类** @ 消息并行投递给每个 target 的群会话（首轮）。
// 返回每个 target 的错误（不阻断其他 target；调用方决定告警/回执文案）。
//
// 智能体之间的 @ 不在这里：那条路径要串行 + 冷却 + 护栏（hub_conversation.go）。
// 人类消息是「首轮」，可以并行 —— 人发一句话就应当同时叫醒被点名的几个人。
//
// 忙目标**不排队**：群会话一次只处理一轮，硬塞第二个快照会让两个 round 共用一次
// AgentEnd（final 归属错轮）。目标仍在群里，下一次被 @ 时游标未推进会重新看到这条
// 消息；智能体之间的排队由对话控制器负责（P3b-04）。
// offerHumanRound 把人类首轮唤醒**入队**（分配幂等 wake id + queued 账本记录），
// 返回本批 wake。真正投递由调用方交给统一调度器（pumpHubConversation）—— 人类与
// agent 的 wake 走同一条路径（P6-02），并发 = 本轮目标数。
//
// 必须持有 hubConvDispatch 闸门调用：入队要与「人类开新对话」在同一个临界区，
// 否则停止/插话会插在两者之间。
func (m *manager) offerHumanRound(g *agenthub.Group, round agenthub.Round, trigger *agenthub.Message, depth int) ([]agenthub.Wake, error) {
	if m == nil || g == nil || trigger == nil {
		return nil, nil
	}
	targets := make([]agenthub.AgentID, 0, len(round.Targets))
	for _, target := range round.Targets {
		if target == "" || target == trigger.Sender.AgentID {
			continue
		}
		targets = append(targets, target)
	}
	if len(targets) == 0 {
		return nil, nil
	}
	return m.hubConversation().Offer(agenthub.ConversationOffer{
		GroupID: g.ID, Human: true, Targets: targets,
		Text: trigger.Text, Attachments: trigger.Attachments,
		Depth: depth, TriggerSeq: trigger.Seq, RoundID: round.ID,
	})
}

// wakeGroupRound 投递一批已经入队的人类唤醒（P6-01/P6-02 的收尾步骤）：
// 走**统一调度器**（与 agent 的 @ 完全同一条路径），返回本批每个 target 的投递记录。
//
// 目标忙的那条留队（queued），由群 run 收尾时的泵重试 —— 人叫醒 12 个人而 3 个
// 正忙，3 条排队、9 条立刻跑，而不是 3 条被扔掉。
func (m *manager) wakeGroupRound(g *agenthub.Group, wakes []agenthub.Wake) []agenthub.Delivery {
	if m == nil || g == nil || len(wakes) == 0 {
		return nil
	}
	ids := make(map[string]struct{}, len(wakes))
	for _, w := range wakes {
		ids[w.ID] = struct{}{}
	}
	m.pumpHubConversation(g.ID)
	out := make([]agenthub.Delivery, 0, len(wakes))
	for _, d := range m.hubConversation().Deliveries(g.ID) {
		if _, ok := ids[d.WakeID]; ok {
			out = append(out, d)
		}
	}
	return out
}

// wakeGroupAgent 把一条唤醒投给 target 的群会话（hidden 快照 + 触发消息正文），
// 返回**账本记录**（status/reason 是权威口径，P6-01）。
//
// 幂等：同一 wake id 只会从这里进一次 running。重复投递（断线重试/重复泵/并行调度
// 抢同一目标）返回已有记录且 err=nil，调用方当 no-op —— 目标会话绝不会收到第二份快照。
//
// 目标忙 → 记录退回 queued（reason=target_busy）并返回 errHubGroupTargetBusy：
// 调用方留队重试，**不标 failed**。
func (m *manager) wakeGroupAgent(ctx context.Context, st agenthub.Store, g *agenthub.Group, w agenthub.Wake) (agenthub.Delivery, error) {
	target := w.Target
	if target == "" {
		return agenthub.Delivery{GroupID: g.ID, Status: agenthub.DeliveryFailed, Reason: agenthub.DeliveryReasonInvalid},
			fmt.Errorf("%w: 群唤醒缺 target", agenthub.ErrInvalid)
	}
	ctrl := m.hubConversation()
	// 出队 + 记账一次完成：从这里开始这条 wake 归本次投递所有。
	begun, fresh := ctrl.BeginDelivery(w, time.Time{})
	if !fresh {
		if d, ok := ctrl.Delivery(g.ID, w.ID); ok {
			return d, nil // 已投/已终结/换代：幂等 no-op
		}
		return agenthub.Delivery{GroupID: g.ID, Target: target, WakeID: w.ID, Status: agenthub.DeliverySkipped}, nil
	}
	w = begun
	// 投递失败的统一出口：记账 + 返回带状态的记录。
	// 可重试的错误（429 限流 / 上游瞬时不可用）退回队列 + 退避，**不标 failed**：
	// 目标不是坏掉，只是暂时被限流（§1.3）。
	fail := func(err error) (agenthub.Delivery, error) {
		if reason, retryable := hubRetryableWakeError(err); retryable {
			ctrl.RequeueDelivery(w, reason, time.Now().Add(hubWakeRetryDelay(ctrl, g.ID, w)), time.Time{})
			d, _ := ctrl.Delivery(g.ID, w.ID)
			return d, err
		}
		ctrl.FinishDelivery(g.ID, w.ID, agenthub.DeliveryFailed, err.Error(), time.Time{})
		d, _ := ctrl.Delivery(g.ID, w.ID)
		return d, err
	}
	bs, err := m.hubGroupSession(string(target), string(g.ID))
	if err != nil {
		return fail(err)
	}
	// 忙：不投递第二快照。CAS 防止两个发送路径同时看到空闲。
	if !bs.hubGroupBusy.CompareAndSwap(false, true) {
		// 退回队列（不是 failed）：目标这一轮结束后泵会重试同一条 wake id。
		ctrl.RequeueDelivery(w, agenthub.DeliveryReasonBusy, time.Time{}, time.Time{})
		d, _ := ctrl.Delivery(g.ID, w.ID)
		return d, fmt.Errorf("%w: %w: 该智能体上一轮群回复尚未结束", agenthub.ErrInvalid, errHubGroupTargetBusy)
	}
	seq := bs.hubGroupSeq.Add(1)
	bs.hubGroupOwner.Store(seq)
	ok := false
	defer func() {
		if !ok {
			bs.clearHubGroupBusy(seq)
		}
	}()

	cursor, err := st.LoadCursor(ctx, g.ID, target)
	if err != nil {
		return fail(err)
	}
	msgs, err := st.ReadMessages(ctx, g.ID, 0, 500)
	if err != nil {
		return fail(err)
	}
	// 快照只用到 round 的 id/trigger_seq：从 wake 复原一个最小 round，
	// 这样对话队列只需保存协议字段，不必把 Round/Message 指针一直攥着。
	// 来源（P6-11）：角色从群成员表解析，调用方不能自报 —— 人类 = human，
	// 智能体 = owner/member。快照与 header 共用同一份来源，审计/提示词都对得上。
	origin := agenthub.WakeOrigin(g, w.Sender, w.Human)
	round := agenthub.Round{
		GroupID: g.ID, ID: w.RoundID, TriggerSeq: w.TriggerSeq, Targets: []agenthub.AgentID{target},
		Sender: w.Sender, SenderHuman: w.Human,
	}
	snap := agenthub.BuildGroupSnapshot(g, target, msgs, cursor.AgentContextSeq, round, agenthub.SnapshotOptions{})
	header := &agenthub.GroupWakeHeader{
		GroupID: g.ID, AgentID: target, RoundID: w.RoundID, TriggerSeq: w.TriggerSeq,
		Depth: w.Depth, Turn: w.Turn, ConversationID: w.ConversationID, WakeID: w.ID,
		SenderAgentID: w.Sender, Origin: origin,
	}
	hidden, err := agenthub.EncodeGroupWake(header, snap.Text)
	if err != nil {
		return fail(err)
	}
	text := strings.TrimSpace(w.Text)
	if text == "" {
		text = "（群消息）"
	}
	// 隐藏快照块 → 补发此前未送达的图片 → 触发消息正文 → 触发消息图片。
	//
	// 补发是必须的：目标忙时 wake 直接返回 busy（不排队），无 @ 的纯图消息也
	// 不唤醒任何人；这两种情况下图片从未进过该智能体的模型上下文。快照只有
	// 文本，模型只会看到 `[图片]` 占位 —— 必须在下一次 wake 把积压的 image
	// 块一起带上，而不是假装它已经看过。
	//
	// 补发窗口是**游标之后的全部消息**（分页从新往旧翻），不是快照那一页：
	// 快照只渲染最近 40 条正文，但图片漏一张就永远补不回来，所以这里单独翻页
	// 找图；msgs 作为最近一页直接复用，省掉一次重复读。快照自身的 500 条窗口
	// 语义不变（BuildGroupSnapshot 只取最近 40 条正文，窗口大小与正文无关）。
	pending, err := hubPendingImagesFromStore(ctx, st, g.ID, msgs, cursor.AgentContextSeq, w.TriggerSeq)
	if err != nil {
		return fail(err)
	}
	blocks := []core.Content{
		{Type: core.ContentTypeHubGroupWake, Content: hidden},
	}
	blocks = append(blocks, hubPendingImageBlocks(pending)...)
	blocks = append(blocks, core.Content{Type: core.ContentTypeText, Content: text})
	// 文件附件不进上下文：前端已把 `@路径` 拼进正文，模型按正文自行读取
	// （与主会话 @ 文件同语义）。
	blocks = append(blocks, hubAttachmentImageBlocks(w.Attachments)...)
	msg := core.NewUserMessage(blocks...)
	// hubWakeAskHook 仅测试用：在真正 Ask 之前注入一个错误（生产恒 nil）。
	// 用来复现「provider 429 落在投递窗口」的路径 —— 那一条必须退回队列退避，
	// 不能把目标标 failed（P6-02/P6-03）。
	if hook := hubWakeAskHook; hook != nil {
		if herr := hook(string(target)); herr != nil {
			return fail(herr)
		}
	}
	if err := bs.s.Ask(ctx, msg); err != nil {
		return fail(err)
	}
	// Ask 成功才算「投递成功」：记账（轮次/深度/冷却起点）在这一刻发生。
	// 忙/429 退回队列的尝试不会走到这里，所以不会白吃轮次预算。
	w = ctrl.CommitDelivery(w, time.Time{})
	ok = true
	bs.lastActive.Store(time.Now().UnixMilli())
	// P6-08：挂 run 超时。定时器按 wake id 复核，收尾/停止后自然 no-op。
	m.armHubRunTimeout(g.ID, target, w.ID)
	bs.wakeRun()
	// 投递成功：记录停在 running，run 收尾时由 finishHubGroupDelivery 推进到 done。
	d, _ := ctrl.Delivery(g.ID, w.ID)
	return d, nil
}

// requeueHubWakeOnRateLimit run 因 429 结束时把这条投递退回队列（P6-03）。
//
// 为什么要重建 Wake：账本只存协议字段，重投时群会话要拿正文当触发消息。正文从群
// 日志按 TriggerSeq 取回（一条消息，成本可忽略）；取不到就退回占位文案，快照本身
// 仍然完整 —— 宁可用占位重试，也不要丢掉这一轮。
func (m *manager) requeueHubWakeOnRateLimit(spec *hubSessionSpec, wake *agenthub.GroupWakeHeader) {
	if m == nil || spec == nil || wake == nil || wake.WakeID == "" {
		return
	}
	gid, aid := spec.Scope.GroupID, spec.Agent.ID
	ctrl := m.hubConversation()
	d, ok := ctrl.Delivery(gid, wake.WakeID)
	if !ok || d.Status.Terminal() {
		return
	}
	w := agenthub.Wake{
		ID: d.WakeID, GroupID: gid, ConversationID: d.ConversationID,
		Sender: d.Sender, Human: d.Human, Target: aid,
		Text:  m.hubTriggerText(gid, d.TriggerSeq),
		Depth: d.Depth, Turn: d.Turn, TriggerSeq: d.TriggerSeq, RoundID: d.RoundID,
	}
	delay := hubWakeRetryDelay(ctrl, gid, w)
	if !ctrl.RequeueDelivery(w, agenthub.DeliveryReasonRateLimit, time.Now().Add(delay), time.Time{}) {
		return
	}
	m.emitHubConversation(gid, ctrl.View(gid))
	m.scheduleHubConversationTimer(gid, delay)
}

// hubTriggerText 取群日志里某条消息的正文（重投 429 唤醒时重建触发文本用）。
func (m *manager) hubTriggerText(gid agenthub.GroupID, seq int64) string {
	if m == nil || gid == "" || seq <= 0 {
		return ""
	}
	st, err := m.hubStore()
	if err != nil {
		return ""
	}
	msgs, err := st.ReadMessages(context.Background(), gid, 0, 500)
	if err != nil {
		return ""
	}
	for _, msg := range msgs {
		if msg.Seq == seq {
			return msg.Text
		}
	}
	return ""
}

// finishHubReply 根 AgentEnd 的统一收尾：DM 写 DM 索引，群写 final group message。
//
// segs 是按 LLM 轮次（RequestId）分段的正文（已由 hubDeltaSink.finish 收口并
// flush 完 delta）；空段在落账前过滤，全空时回退 AgentEnd.Content 的单条行为。
// final 必须先于对应 delta 是不可能的（finish 已经 flush），但 delta 必须先于
// 本条 final：前端按 message_id 用 final 替换草稿，先 final 后 delta 会被当迟到丢弃。
//
// 群会话还有第三种 run（Review 场景 3 N1）：**任务结果回推**唤起的 run 没有
// hub_group_wake（AgentStart 用 task_result 正文认领，见 claimHubTaskResultPush）。
// 它的正文照样要落成发起者的一条气泡 —— 否则「收到项目结果，我来总结」只留在
// 会话历史里，群里只剩一张结果卡。
func (m *manager) finishHubReply(bs *bridgeSession, spec *hubSessionSpec, ae *events.AgentEnd, segs []hubSegment) {
	if spec == nil || ae == nil {
		return
	}
	// 本轮根 run 产出的媒体（Hub 时间线卡片，P3）：从会话收集槽一次取走，挂到回复消息。
	var media []core.MediaRef
	if bs != nil {
		media = bs.takeHubRunMedia()
	}
	if spec.Scope.Kind != agenthub.ScopeGroup {
		m.appendHubReply(spec, ae.Content, segs, media...)
		return
	}
	wake := bs.hubGroupWake
	bs.setHubGroupWake(nil)
	// P6-09：记下这一轮的 wake id，hubOnRunEnd 按它收口账本（忙闩已经放开，
	// 泵可能已经投了下一轮 —— 按目标收口会误标下一条）。
	bs.hubGroupRunWakeID = ""
	bs.hubGroupRunNoFinish = false
	if wake != nil {
		bs.hubGroupRunWakeID = wake.WakeID
	}
	// 一次性标记：无论这一轮怎么收尾都要取走，不能留给下一个 run。
	taskResult := bs.takeHubTaskResultTask()
	runSeq := bs.hubGroupRunSeq.Load()
	if runSeq == 0 {
		runSeq = bs.hubGroupOwner.Load()
	}
	// 先完成 final 落账/路由，再放下一轮进来；无论是否有 AgentEnd 绑定都要清闩。
	// 注意：这里只清闩。自动对话的下一条 / 忙目标任务泵挂在 emit 的 hubOnRunEnd
	// （running 也放开之后）—— 这个时点 running 还是 true，泵会被判成「目标忙」。
	defer func() {
		bs.hubGroupRunSeq.Store(0)
		bs.clearHubGroupBusy(runSeq)
	}()
	if wake == nil {
		// 回推触发的 run：落一条不路由的群气泡（Sender = 发起者，round = nil）。
		// 其余无 wake 的 run（普通 API 调用、群任务批次）保持静默：不往群里写空气泡。
		if taskResult != "" {
			m.finishHubTaskResultReply(spec, ae, segs, media...)
		}
		return
	}
	if wake.GroupID != spec.Scope.GroupID || wake.AgentID != spec.Agent.ID {
		m.hubAlertf("group_round_mismatch",
			"群回复 round 归属不匹配：wake=%s/%s spec=%s/%s",
			wake.GroupID, wake.AgentID, spec.Scope.GroupID, spec.Agent.ID)
		return
	}
	// P6-03：这一轮因**限流**（provider 429，重试耗尽）结束 —— 不写 final、不标
	// failed：把这条投递退回队列 + 退避，退避到期后重投同一条 wake id。目标不是
	// 坏掉，只是暂时被上游按住；把 11 并发里的 3 条标 failed 才是真丢消息。
	if ae.FinishReason == core.FinishReasonError && ae.ErrorKind == provider.ErrorKindRateLimit {
		// B2：这一轮已经退回队列（queued + 退避），**不再由 AgentEnd 收口账本**。
		// 清掉 wake id（否则 hubOnRunEnd 会按它去 FinishDelivery(done)，把 queued
		// 覆写成终态），并置 no-finish 标记（避免退化成「按目标收口」把泵刚投出去
		// 的下一轮误标 done）。
		bs.hubGroupRunWakeID = ""
		bs.hubGroupRunNoFinish = true
		// P7-04（review nit #6）：这一轮已经因 429 结束，退避窗口里这个 agent 没有
		// 在跑的 run —— 投递成功时挂上的 run 超时定时器必须在这里显式撤掉，否则它
		// 会带着「上一轮」的 wake id 在窗口内到点白跑一次复核（上限比退避短时尤其
		// 容易看到）。必须在 requeue **之前**清：requeue 之后账本已是 queued。
		m.clearHubRunTimeout(spec.Scope.GroupID, spec.Agent.ID)
		m.requeueHubWakeOnRateLimit(spec, wake)
		return
	}
	// 智能体任务批次（hub_task 绑定）：结果由群内 task_result 卡承载（§6.7.1/§6.7.9），
	// 最终正文不再写第二条普通气泡，否则「结果卡 + AgentEnd 正文」＝同一条回复出现两次。
	// 运行中显式 group_say 已单独落账，不受影响。游标仍要推进，避免这条触发消息
	// 下次被重复快照（任务批次正常不带 group_wake，这里只是防御混合批）。
	if bs.currentHubTaskID() != "" {
		m.advanceHubGroupCursor(wake.GroupID, spec.Agent.ID, wake.TriggerSeq)
		return
	}
	m.finishHubRound(spec, wake, ae.Content, segs, media...)
}

// finishHubTaskResultReply 把「Hub 任务结果回推唤起」的群 run 正文落成发起者的
// 一条群气泡（Review 场景 3 N1：总结正文曾经被直接丢弃，群里只剩结果卡）。
//
// 与 finishHubRound 的差别全是**去掉**：没有 wake 就没有 round、没有触发消息的
// seq、没有可推进的游标。所以这里 SkipRoute（不解析 @、不填 mentions）、RoundID
// 空、Context 空、不 offer wakes（不唤醒群里任何人、不启动/续跑自动对话），也不写
// 结果卡（回推那一步已经写过，这里再写就是第二张）。
//
// 落账口径与群 final 一致：非空段各一条，全空回退 AgentEnd.Content。
// 空正文 = 模型选择不输出 → 一条都不写（只留结果卡，不造空气泡）；
// 被中断/失败/护栏截断的 run → 不写半截总结（FinishReason != stop）。
func (m *manager) finishHubTaskResultReply(spec *hubSessionSpec, ae *events.AgentEnd, segs []hubSegment, media ...core.MediaRef) {
	if m == nil || spec == nil || ae == nil {
		return
	}
	if ae.FinishReason != core.FinishReasonStop {
		return
	}
	texts := hubNonEmptySegments(segs)
	if len(texts) == 0 {
		if text := strings.TrimSpace(ae.Content); text != "" {
			texts = []hubSegment{{text: text}}
		}
	}
	if len(texts) == 0 && len(media) == 0 {
		return
	}
	if len(texts) == 0 {
		texts = []hubSegment{{text: ""}}
	}
	st, err := m.hubStore()
	if err != nil {
		m.hubAlertf("group_reply_failed", "群回复落账失败：%v", err)
		return
	}
	ctx := context.Background()
	// 与 group_say / 人类发送 / 群 final 共用同一临界区：查重与落盘不能被插队。
	m.hubGroupSendMu.Lock()
	g, err := st.LoadGroup(ctx, spec.Scope.GroupID)
	if err != nil || g == nil || g.Deleted {
		m.hubGroupSendMu.Unlock()
		m.hubAlertf("group_reply_failed", "群回复落账失败：群 %s 不存在", spec.Scope.GroupID)
		return
	}
	msgs, err := st.ReadMessages(ctx, g.ID, 0, 500)
	if err != nil {
		m.hubGroupSendMu.Unlock()
		m.hubAlertf("group_reply_failed", "读取群日志失败：%v", err)
		return
	}
	// 去重与群 final 同口径：模型可能在本轮先用 group_say 汇报过（那条已经落账），
	// AgentEnd 的最后一段是同一段收尾时不再写第二条。没有触发 seq，只看该智能体
	// 最近一条发言。
	lastText := ""
	if last := lastAgentMessageInGroup(msgs, spec.Agent.ID); last != nil {
		lastText = last.Text
	}
	for i, seg := range texts {
		last := i == len(texts)-1
		if last && sameGroupReply(lastText, seg.text) {
			// 与 group_say 重复：正文不重复写；但产出的媒体不能丢（单独一张卡）。
			if len(media) > 0 {
				w := agentGroupWrite{Text: "", MessageID: seg.messageID, SkipRoute: true, Media: media}
				if _, _, _, err := m.appendAgentGroupMessageLocked(ctx, st, g, spec.Agent.ID, w); err != nil {
					m.hubGroupSendMu.Unlock()
					m.hubAlertf("group_reply_failed", "群回复落账失败：%v", err)
					return
				}
			}
			break
		}
		w := agentGroupWrite{
			Text: seg.text, MessageID: seg.messageID,
			// 不路由：这条气泡不对应任何 round，@ 不应唤醒任何人。
			SkipRoute: true,
		}
		if last && len(media) > 0 {
			w.Media = media
		}
		if _, _, _, err := m.appendAgentGroupMessageLocked(ctx, st, g, spec.Agent.ID, w); err != nil {
			m.hubGroupSendMu.Unlock()
			m.hubAlertf("group_reply_failed", "群回复落账失败：%v", err)
			return
		}
	}
	m.hubGroupSendMu.Unlock()
}

// lastAgentMessageInGroup 取该智能体在群日志里最近一条非空发言（不按 seq 过滤：
// 结果回推触发的 run 没有触发消息，去重只能对着「上一条我说的话」）。
func lastAgentMessageInGroup(msgs []agenthub.Message, agentID agenthub.AgentID) *agenthub.Message {
	for i := len(msgs) - 1; i >= 0; i-- {
		m := msgs[i]
		if m.Sender.Kind == agenthub.SenderAgent && m.Sender.AgentID == agentID && strings.TrimSpace(m.Text) != "" {
			return &msgs[i]
		}
	}
	return nil
}

// finishHubRound 把群会话最终正文写入群日志，并推进 agent_context_seq。
// 每一段非空正文（一次 LLM 调用）各写一条 final 消息；空回复/最后一段与
// group_say 重复：不写那一条（全部为空时只推进游标，方案 §6.5.7）。
//
// 为什么只有最后一段参与路由：同一轮里模型可能先铺垫正文、再调工具、再说结论。
// 中间段的 @ 不是最终意图（且常是复述），让它们各自 @ 会把同一批目标唤醒多次。
// hubFinishRoundHook 仅测试用：final 落账入口的确定性停点（生产恒 nil）。
// 用来证明「停止标记已落地时，正在收尾的 fast run 一定在闸门前被拦下」。
var hubFinishRoundHook func(gid agenthub.GroupID)

// hubFinishRoundBarrier 读钩子时取一次快照（同其它 barrier 惯例）。
func hubFinishRoundBarrier(gid agenthub.GroupID) {
	if hook := hubFinishRoundHook; hook != nil {
		hook(gid)
	}
}

func (m *manager) finishHubRound(spec *hubSessionSpec, wake *agenthub.GroupWakeHeader, content string, segs []hubSegment, media ...core.MediaRef) {
	if spec == nil || wake == nil {
		return
	}
	hubFinishRoundBarrier(wake.GroupID)
	// Stop P1：人类已停止自动对话时，停止窗口里跑完的 fast run 不能再把 final
	// 写进群（先是「停止」系统消息、后面又冒出一条智能体发言）。
	//
	// 状态检查 + 落账都持群 dispatch 闸门，而 hubConversationStop 是**先标记
	// stopped、再抢闸门**：所以这里读到的 stopped 一定是权威顺序 —— 要么 final
	// 在停止之前已经写完（闸门先到），要么被这里抑制（标记先到）。人类插话开的
	// 新对话是 running（不是 stopped），旧 run 允许正常收尾。
	unlock := m.hubConvDispatch.lock(wake.GroupID)
	defer unlock()
	// P6-08：这一轮的投递记录已经不是 running（按 agent 停止/run 超时/关停把它收口成
	// failed）→ 不写半截正文，只推进游标。判据比「群级 stopped」更细：只影响被打断的
	// 那一个成员，其他成员照常落账。
	if wake.WakeID != "" {
		if d, ok := m.hubConversation().Delivery(wake.GroupID, wake.WakeID); ok && d.Status != agenthub.DeliveryRunning {
			st, serr := m.hubStore()
			if serr != nil {
				m.hubAlertf("group_cursor_failed", "群游标推进失败：%v", serr)
				return
			}
			if err := m.advanceGroupAgentCursor(context.Background(), st, wake.GroupID, spec.Agent.ID, wake.TriggerSeq); err != nil {
				m.hubAlertf("group_cursor_failed", "群游标推进失败：%v", err)
			}
			return
		}
	}
	if m.hubConversationView(wake.GroupID).Status == agenthub.ConversationStopped {
		st, serr := m.hubStore()
		if serr != nil {
			m.hubAlertf("group_cursor_failed", "群游标推进失败：%v", serr)
			return
		}
		if err := m.advanceGroupAgentCursor(context.Background(), st, wake.GroupID, spec.Agent.ID, wake.TriggerSeq); err != nil {
			m.hubAlertf("group_cursor_failed", "群游标推进失败：%v", err)
		}
		return
	}
	st, err := m.hubStore()
	if err != nil {
		m.hubAlertf("group_reply_failed", "群回复落账失败：%v", err)
		return
	}
	ctx := context.Background()
	// 本轮要落账的正文：按 LLM 轮次分段的非空段各一条气泡（顺序 = seq 顺序）。
	// 一段都没有（老链路没有 LLM 事件 / 段全空）才回退 AgentEnd.Content 的单条行为。
	texts := hubNonEmptySegments(segs)
	if len(texts) == 0 {
		if text := strings.TrimSpace(content); text != "" {
			texts = []hubSegment{{messageID: wake.MessageID, text: text}}
		}
	}
	// 纯媒体回复（只生成了图、没有正文）：仍落一条带 Media 的气泡（Hub 时间线
	// 只渲染消息，不渲染会话事件 —— 不写就是图沉默消失）。
	if len(texts) == 0 && len(media) > 0 {
		texts = []hubSegment{{messageID: wake.MessageID, text: ""}}
	}
	if len(texts) == 0 {
		// 纯工具轮/空回复：不写气泡，但这一轮已经处理过，推进游标。
		if err := m.advanceGroupAgentCursor(ctx, st, wake.GroupID, spec.Agent.ID, wake.TriggerSeq); err != nil {
			m.hubAlertf("group_cursor_failed", "群游标推进失败：%v", err)
		}
		return
	}

	// 与 group_say / 人类发送共用同一临界区：查重、路由、落盘不能被插队。
	m.hubGroupSendMu.Lock()
	g, err := st.LoadGroup(ctx, wake.GroupID)
	if err != nil || g == nil || g.Deleted {
		m.hubGroupSendMu.Unlock()
		m.hubAlertf("group_reply_failed", "群回复落账失败：群 %s 不存在", wake.GroupID)
		return
	}
	msgs, err := st.ReadMessages(ctx, g.ID, 0, 500)
	if err != nil {
		m.hubGroupSendMu.Unlock()
		m.hubAlertf("group_reply_failed", "读取群日志失败：%v", err)
		return
	}
	// 本轮回复的触发上下文（P3b-07 B6）：只算「该智能体上次读到 → 本次唤醒触发消息」
	// 之间的群消息，senders 只收智能体（人类没有 AgentRef）。没有多智能体来源 = nil，
	// 前端不会画 TurnContextLine。
	var turnCtx *agenthub.TurnContext
	if cur, cerr := st.LoadCursor(ctx, g.ID, spec.Agent.ID); cerr == nil {
		turnCtx = agenthub.BuildTurnContext(spec.Agent.ID, msgs, cur.AgentContextSeq, wake.TriggerSeq)
	}
	// 去重只看最后一段：中间段是铺垫，重复与否不影响「本轮回复是否已由 group_say 说过」。
	//
	// dedupBase 是**只读**基线：本轮 group_say 已经落账的正文。绝不能拿循环里刚写完的
	// 段落去更新它 —— 那样 2 段以上时最后一段永远在和「上一段」比，group_say 同文失明，
	// final 又写一条（Review 探针：铺垫段 + group_say(report) → report 出现两次）。
	dedupBase := ""
	if lastAgent := lastAgentReplyInRound(msgs, spec.Agent.ID, wake.TriggerSeq); lastAgent != nil {
		dedupBase = lastAgent.Text
	}
	var lastMsg *agenthub.Message
	var lastRouted *agenthub.Round
	var lastRouteErr error
	for i, seg := range texts {
		last := i == len(texts)-1
		if last && sameGroupReply(dedupBase, seg.text) {
			// 模型先 group_say 做了完整汇报，AgentEnd 的最后一段是同一段收尾，
			// 不能再写一条重复气泡；本轮已处理，推进游标。
			// 但本轮产出的媒体不能丢：落一条只有媒体卡的短气泡（不路由）。
			if len(media) > 0 {
				w := agentGroupWrite{
					Text: "", RoundID: wake.RoundID, MessageID: seg.messageID,
					SkipRoute: true, Context: turnCtx, Media: media,
				}
				if _, _, _, err := m.appendAgentGroupMessageLocked(ctx, st, g, spec.Agent.ID, w); err != nil {
					m.hubGroupSendMu.Unlock()
					m.hubAlertf("group_reply_failed", "群回复落账失败：%v", err)
					return
				}
			}
			break
		}
		w := agentGroupWrite{
			Text: seg.text, RoundID: wake.RoundID, MessageID: seg.messageID,
			SkipRoute: !last,
		}
		if last {
			w.Context = turnCtx
			if len(media) > 0 {
				w.Media = media
			}
		}
		msg, routed, routeErr, err := m.appendAgentGroupMessageLocked(ctx, st, g, spec.Agent.ID, w)
		if err != nil {
			m.hubGroupSendMu.Unlock()
			m.hubAlertf("group_reply_failed", "群回复落账失败：%v", err)
			return
		}
		if last {
			lastMsg, lastRouted, lastRouteErr = msg, routed, routeErr
		}
	}
	m.hubGroupSendMu.Unlock()
	if lastRouteErr != nil {
		// @ 解析失败（越权 @all/保留名等）不能吞掉正文：正文已照发，只是不唤醒。
		m.hubAlertf("group_route_failed", "群回复 @ 路由失败：%v", lastRouteErr)
	}
	if err := m.advanceGroupAgentCursor(ctx, st, g.ID, spec.Agent.ID, wake.TriggerSeq); err != nil {
		m.hubAlertf("group_cursor_failed", "群游标推进失败：%v", err)
	}
	if lastRouted != nil && lastMsg != nil {
		// 智能体之间的 @ 走对话控制器：入队（串行 + 冷却 + 护栏）。投递由本轮 run
		// 真正收尾后的 hubOnRunEnd（running 与群轮闩都已放开）触发。
		depth := wake.Depth + 1
		if _, oerr := m.offerGroupWakes(g, *lastRouted, lastMsg, spec.Agent.ID, depth, wake.ConversationID); oerr != nil &&
			!errors.Is(oerr, agenthub.ErrConversationExhausted) {
			m.hubAlertf("group_conversation_offer_failed", "群 %s 对话入队失败：%v", g.ID, oerr)
		}
	}
}

// agentGroupWrite 是一次「智能体群消息」的落账请求。group_say 可以带结构化
// mentions/mention_all（P3b-02）；final 回复只用正文，正文里的 @Name 仍由 Router 解析。
type agentGroupWrite struct {
	Text       string
	RoundID    string
	MessageID  string
	Mentions   []agenthub.AgentID
	MentionAll bool
	RouteFatal bool
	// SkipRoute 跳过 @ 路由：同一次 AgentEnd 里的**中间段**只落正文，不唤醒任何人
	// （路由只由最后一段决定；消息的 effective mentions 也不会被填）。
	SkipRoute bool
	// Context 是本轮回复的触发上下文（final 由 finishHubRound 从游标窗口算；
	// group_say 暂不填）。只进 UI，不参与路由/唤醒。
	Context *agenthub.TurnContext
	// Media 这条落账消息附带的媒体引用（Hub 时间线卡片，P3：本轮产出的图挂在
	// 最后一段 final 上；group_say 暂无媒体）。
	Media []core.MediaRef
}

// appendAgentGroupMessageLocked 是 group_say / final 共用的「路由 + 落账」路径。
// 调用方必须持有 hubGroupSendMu；wake 由调用方在解锁后做（会话装配可能很慢）。
// routeFatal=true：@ 解析失败就不落消息（group_say 的工具语义）；false：正文照发、
// 只把 routeErr 交回调用方告警（final 的语义）。
//
// 不再有「人类发言后最多 N 条」的闸门（用户口径：群策略限制取消）：
// 那个旋钮（max_turns_per_human）已从 GroupPolicy 整个删掉（P6-13）—— 留着一个
// 谁都不读的字段等于给 UI 一个假开关；旧 JSON 里的这个键由 encoding/json 忽略。
func (m *manager) appendAgentGroupMessageLocked(ctx context.Context, st agenthub.Store, g *agenthub.Group, sender agenthub.AgentID, w agentGroupWrite) (msg *agenthub.Message, routed *agenthub.Round, routeErr error, err error) {
	var r *agenthub.Round
	if !w.SkipRoute {
		r, routeErr = m.routeGroupMentions(ctx, st, g, sender, false, agenthub.MentionRequest{
			Text: w.Text, Mentions: w.Mentions, MentionAll: w.MentionAll,
		})
		if routeErr != nil {
			if w.RouteFatal {
				return nil, nil, routeErr, nil
			}
			r = nil
		}
	}
	msg = &agenthub.Message{
		GroupID: g.ID, Kind: agenthub.KindText, ID: w.MessageID,
		Sender: agenthub.Sender{Kind: agenthub.SenderAgent, AgentID: sender},
		Text:   w.Text, RoundID: w.RoundID, Context: w.Context,
		Media: w.Media,
	}
	if r != nil {
		routed = r
		// 持久化生效的 mentions（正文 @ 与结构化 id 的并集，已截断/去重）；
		// @all 时 Targets 是全体，不能拿它当 Mentions（P3b-02）。
		msg.Mentions = append([]agenthub.AgentID(nil), r.Mentions...)
		msg.MentionAll = r.MentionAll
	}
	seq, _, err := agenthub.AppendGroupMessageRouted(ctx, st, msg, routed)
	if err != nil {
		return nil, nil, routeErr, err
	}
	m.emitHubGroupMessage(g.ID, seq, msg)
	if routed != nil {
		routed.TriggerSeq = seq
		m.emitHubGroupRound(g.ID, *routed)
	}
	return msg, routed, routeErr, nil
}

// routeGroupMentions 只对完整正文做 @ 路由（streaming partial 绝不路由），并把结构化
// mentions 一起交给 Router（@all 鉴权、成员校验、上限都在 agenthub 里）。
// 智能体正文/群内指派传 isHuman=false，人派任务的指派消息传 true（P3b-07a）。
// 失败（越权 @all/保留名/成员已删/非成员 id）返回错误，调用方决定是否仍落正文。
func (m *manager) routeGroupMentions(ctx context.Context, st agenthub.Store, g *agenthub.Group, sender agenthub.AgentID, isHuman bool, in agenthub.MentionRequest) (*agenthub.Round, error) {
	if g == nil || (strings.TrimSpace(in.Text) == "" && len(in.Mentions) == 0 && !in.MentionAll) {
		return nil, nil
	}
	agents, err := st.ListAgents(ctx)
	if err != nil {
		return nil, err
	}
	byID := make(map[agenthub.AgentID]*agenthub.AgentProfile, len(agents))
	for _, a := range agents {
		if a != nil {
			byID[a.ID] = a
		}
	}
	profiles := make([]*agenthub.AgentProfile, 0, len(g.Members))
	for _, mem := range g.Members {
		if p := byID[mem.AgentID]; p != nil && !p.Deleted {
			profiles = append(profiles, p)
		}
	}
	router, err := agenthub.NewGroupRouter(g, profiles)
	if err != nil {
		return nil, err
	}
	round, err := router.RouteMentions(in, sender, isHuman, 0, time.Now())
	if err != nil {
		return nil, err
	}
	if !round.MentionAll && len(round.Targets) == 0 {
		return nil, nil
	}
	return &round, nil
}

func (m *manager) emitHubGroupRound(gid agenthub.GroupID, round agenthub.Round) {
	if m == nil || m.out == nil {
		return
	}
	m.out.writeLine(map[string]any{"event_type": "hub_round", "group_id": string(gid), "round": round})
}

func lastAgentReplyInRound(msgs []agenthub.Message, agentID agenthub.AgentID, triggerSeq int64) *agenthub.Message {
	for i := len(msgs) - 1; i >= 0; i-- {
		m := msgs[i]
		if m.Seq <= triggerSeq {
			continue
		}
		if m.Sender.Kind == agenthub.SenderAgent && m.Sender.AgentID == agentID && strings.TrimSpace(m.Text) != "" {
			return &msgs[i]
		}
	}
	return nil
}

// sameGroupReply 只在「完全一致 / 一方是另一方的前缀且长度接近」时判重：
// 模型常把 group_say 的正文原样又说一遍，但「收到」这种短收尾不能吃掉正文。
func sameGroupReply(a, b string) bool {
	a = strings.TrimSpace(a)
	b = strings.TrimSpace(b)
	if a == "" || b == "" {
		return false
	}
	if a == b {
		return true
	}
	short, long := a, b
	if len([]rune(short)) > len([]rune(long)) {
		short, long = long, short
	}
	rs, rl := []rune(short), []rune(long)
	if len(rs) < 12 || float64(len(rs))/float64(len(rl)) < 0.9 {
		return false
	}
	return strings.HasPrefix(string(rl), string(rs))
}

func (m *manager) advanceGroupAgentCursor(ctx context.Context, st agenthub.Store, gid agenthub.GroupID, agentID agenthub.AgentID, seq int64) error {
	// 必须走字段级原子推进：整行 SaveCursor 会覆盖人类已读游标（两个独立写者）。
	return st.AdvanceAgentContextSeq(ctx, gid, agentID, seq)
}

// advanceHubGroupCursor 只推进「已看过」的游标（没有会话侧 store 句柄时用）。
func (m *manager) advanceHubGroupCursor(gid agenthub.GroupID, agentID agenthub.AgentID, seq int64) {
	if m == nil || gid == "" || agentID == "" {
		return
	}
	st, err := m.hubStore()
	if err != nil {
		m.hubAlertf("group_cursor_failed", "群游标推进失败：%v", err)
		return
	}
	if err := m.advanceGroupAgentCursor(context.Background(), st, gid, agentID, seq); err != nil {
		m.hubAlertf("group_cursor_failed", "群游标推进失败：%v", err)
	}
}

// hubAlertf 是 bridge 内需要格式化时的薄封装；保持 hub_alert 单一出口不变。
func (m *manager) hubAlertf(code, format string, args ...any) {
	if m == nil || m.out == nil {
		return
	}
	m.emitHubAlert(hubAlertEvent{Code: code, Message: fmt.Sprintf(format, args...)})
}
