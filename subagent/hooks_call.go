package subagent

import (
	"context"

	"github.com/seven7628/hai-harness/events"
)

// callTaskCreated panic 兜底：坏 hook 不得卡死任务派发（按放行处理）。
func callTaskCreated(h events.TaskCreatedHook, ctx context.Context, tc events.TaskCreatedContext) (res events.TaskCreatedResult, panicked bool) {
	defer func() {
		if r := recover(); r != nil {
			res = events.TaskCreatedResult{}
			panicked = true
		}
	}()
	return h(ctx, tc), false
}

// callTaskCompleted panic 兜底：坏 hook 不得让任务停在 running（按放行处理）。
func callTaskCompleted(h events.TaskCompletedHook, ctx context.Context, tc events.TaskCompletedContext) (res events.TaskCompletedResult, panicked bool) {
	defer func() {
		if r := recover(); r != nil {
			res = events.TaskCompletedResult{}
			panicked = true
		}
	}()
	return h(ctx, tc), false
}
