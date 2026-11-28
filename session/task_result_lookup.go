package session

import (
	"strings"

	"github.com/seven7628/hai-harness/core"
	"github.com/seven7628/hai-harness/subagent"
)

// taskResultByID 从会话的持久化 task_result 消息里恢复后台任务终态。
//
// promoted 工具任务（tooltask-*）完成后会经 PushTaskResult 变成一条 user 角色的
// task_result 消息，随 history 落盘；任务本身随即从 BatchController 的在途集合移除。
// 因此「按 id 查结果」不能只看内存闭包：这里按 history → messages → runningSnapshot →
// pending inbox 的顺序找，进程重启后只要历史还在就能命中。
//
// 消息正文是 core.NewTaskResultMessageWithStatus 的稳定格式，解析集中在本文件：
//
//	〔后台任务 <id> <status-label>〕（<name>）\n\n<result>\n\n—— <footer>
//
// footer 是给模型的行为提示，不属于任务产出，不返回给 TaskOutput。
func (s *Session) taskResultByID(taskID string) (subagent.ToolTaskResult, bool) {
	if s == nil || taskID == "" {
		return subagent.ToolTaskResult{}, false
	}
	s.mu.Lock()
	// 锁内浅拷贝切片头：解锁后其它 goroutine 可能 append/压缩替换这些切片，直接遍历
	// 旧头会与写入共享 backing array（race detector 也会报）。消息内容本身不可变。
	lists := [][]core.Message{
		append([]core.Message(nil), s.history...),
		append([]core.Message(nil), s.messages...),
		append([]core.Message(nil), s.runningSnapshot...),
	}
	// inbox 不能直接遍历：与 HasTaskResult 同口径，drain→refill（Ask 入队同持 s.mu，
	// 期间不会有新生产者）。
	var pending []core.Message
	for {
		select {
		case m := <-s.inbox:
			pending = append(pending, m)
		default:
			goto refill
		}
	}
refill:
	for _, m := range pending {
		s.inbox <- m
	}
	s.mu.Unlock()

	for _, list := range lists {
		for _, m := range list {
			if r, ok := parseTaskResultMessage(taskID, m); ok {
				return r, true
			}
		}
	}
	for _, m := range pending {
		if r, ok := parseTaskResultMessage(taskID, m); ok {
			return r, true
		}
	}
	return subagent.ToolTaskResult{}, false
}

// parseTaskResultMessage 解析一条 task_result 消息。只认 task_result 类型 + 目标 id 的
// 固定前缀；格式不认识时返回 false（宁可报「查不到」，也不返回半截结果）。
func parseTaskResultMessage(taskID string, m core.Message) (subagent.ToolTaskResult, bool) {
	prefix := core.TaskResultMessagePrefix(taskID)
	for _, c := range m.Content {
		if c.Type != core.ContentTypeTaskResult || !strings.HasPrefix(c.Content, prefix) {
			continue
		}
		rest := strings.TrimPrefix(c.Content, prefix)
		end := strings.Index(rest, "〕")
		if end < 0 {
			continue
		}
		status, ok := taskStatusFromLabel(rest[:end])
		if !ok {
			continue
		}
		body := rest[end+len("〕"):]
		name := ""
		if strings.HasPrefix(body, "（") {
			if n := strings.Index(body, "）"); n > 0 {
				name = body[len("（"):n]
				body = body[n+len("）"):]
			}
		}
		body = strings.TrimPrefix(body, "\n\n")
		// 去掉构造器追加的「—— …」尾注：它不是任务产出，也不该占 TaskOutput 的正文。
		if i := strings.LastIndex(body, "\n\n—— "); i >= 0 {
			body = body[:i]
		}
		out := subagent.ToolTaskResult{TaskID: taskID, Name: name, Status: status, Result: body}
		if status == string(subagent.TaskFailed) {
			out.Error = body
		}
		return out, true
	}
	return subagent.ToolTaskResult{}, false
}

func taskStatusFromLabel(label string) (string, bool) {
	switch label {
	case "完成":
		return string(subagent.TaskCompleted), true
	case "已中断":
		return string(subagent.TaskInterrupted), true
	case "失败":
		return string(subagent.TaskFailed), true
	case "已弃置":
		return string(subagent.TaskAbandoned), true
	case "预算阻断":
		return "blocked_budget", true
	case "已取消":
		return "canceled", true
	case "已被拒绝":
		return "declined", true
	default:
		return "", false
	}
}
