package tools

import "sync"

// 常驻进程任务（bash run_in_background）的停止入口登记表。
//
// 为什么需要它：进程任务起完进程就返回（工具调用立即结束、不进 BatchController 的
// 待摘离集合），所以 interrupt_task 的 tooltask-* 路由在批控制器里查不到它。
// 只有工具层拿得到进程句柄（sandbox.BackgroundProc）—— bash 起进程成功后在
// publishBackgroundProcess 里按 taskId 登记一个 kill 回调，进程退出时注销；
// Session.InterruptTask 在批控制器未命中时兜底走这里 → kill 进程组 → 进程退出后
// 由 BackgroundWaiter 发 TaskEnd{status:"interrupted"}，任务卡/任务树收敛。
//
// 放在 tools（而不是 session 或 sandbox）：登记方 tools/builtin 与路由方 session
// 都已经依赖 tools；sandbox 不认识 taskId（也不该认识——它只管进程）。
var procTasks = struct {
	mu sync.Mutex
	m  map[string]*procTaskEntry
}{m: map[string]*procTaskEntry{}}

type procTaskEntry struct {
	kill func()
}

// RegisterProcessTask 登记一个常驻进程任务的停止函数，返回注销函数（进程退出时调用）。
// taskID 为空或 kill 为 nil 时返回空操作（调用方不必判空）；重复登记覆盖旧条目。
func RegisterProcessTask(taskID string, kill func()) (unregister func()) {
	if taskID == "" || kill == nil {
		return func() {}
	}
	entry := &procTaskEntry{kill: kill}
	procTasks.mu.Lock()
	procTasks.m[taskID] = entry
	procTasks.mu.Unlock()
	return func() {
		procTasks.mu.Lock()
		if procTasks.m[taskID] == entry { // 只注销自己登记的那一条（防同 id 覆盖后误删新条目）
			delete(procTasks.m, taskID)
		}
		procTasks.mu.Unlock()
	}
}

// InterruptProcessTask 停掉一个常驻进程任务（kill 它自己的进程组）。
// 返回 found=false 表示这不是（或不归本宿主进程管的）进程任务 —— 调用方继续按
// 「未知任务」处理，不静默成功。
func InterruptProcessTask(taskID string) (found bool, err error) {
	if taskID == "" {
		return false, nil
	}
	procTasks.mu.Lock()
	entry := procTasks.m[taskID]
	procTasks.mu.Unlock()
	if entry == nil {
		return false, nil
	}
	entry.kill()
	return true, nil
}

// ProcessTaskCount 当前登记的常驻进程任务数（诊断/回归网用）。
func ProcessTaskCount() int {
	procTasks.mu.Lock()
	defer procTasks.mu.Unlock()
	return len(procTasks.m)
}
