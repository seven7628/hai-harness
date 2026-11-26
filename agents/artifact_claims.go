package agents

// 产出归属表（2026-11，跨 Session / 跨 AgentRun 串台的收口点）。
//
// 为什么需要一张进程级表：快照 diff 是**工作区级**的 —— 它只知道「这个文件在
// run 期间变了」，不知道「是谁改的」。而所有会话 / 子 run 都在同一个进程里，
// 工具回执（ToolResponse.Diff）是唯一带写入者身份的信号。把「哪个 run 写过哪个
// 文件」记下来，收尾时就能把别的 run 的落盘从本 run 的清单里剔掉：
//
//	A 会话 write_file(x)  ──登记──►  x → (sess-A, run-A, t)
//	B 会话 bash 窗口内收尾  ──查询──►  x 已被别的 run 认领 → 不计入 B
//
// 表是**进程级**而不是 per-run：跨会话的写入者只在这张表里可见（B 的 handler
// 收不到 A 的事件）。条目带 TTL，正常写入路径顺手清理，不需要后台 goroutine。
//
// 边界（明确不承诺的）：
//   - 不走工具回执的写入（用户自己 git checkout、外部进程、bash 里的写）没有登记，
//     只能靠 mtime 落在本 run 的写工具窗口内来归因（见 artifacts.go 的窗口判据）；
//   - 同一进程内两个 run 同时写同一路径时，后登记者覆盖先登记者 —— 这是可接受的
//     （同一路径本来就会被 mergeArtifactDeltas 合并成一条）。

import (
	"sync"
	"time"
)

// artifactClaimTTL 归属条目的存活时间。只要覆盖「并发 run 的重叠窗口」即可；
// 太长会让旧 run 的登记误伤新 run 的同路径写入，太短则挡不住慢 run 的收尾。
const artifactClaimTTL = 10 * time.Minute

// artifactClaim 一次工具回执登记：谁（session/run）在什么时候写了哪个绝对路径。
type artifactClaim struct {
	sessionID string
	runID     string
	at        time.Time
}

var artifactClaims = struct {
	sync.Mutex
	m         map[string]artifactClaim
	lastPrune time.Time
}{m: make(map[string]artifactClaim, 64)}

// artifactClaimPruneEvery 清理节流：写入是高频路径（每次工具回执一次），
// 不能每次都遍历整张表（大 run 几千次写入 → O(n²)）。每 30s 清一次足够。
const artifactClaimPruneEvery = 30 * time.Second

// claimArtifactPath 登记「这个绝对路径刚被 sessionID/runID 写过」。
// 空路径 / 空 runID 不登记（没有归属信息，登记了只会误伤）。
func claimArtifactPath(abs, sessionID, runID string, at time.Time) {
	if abs == "" || runID == "" {
		return
	}
	if at.IsZero() {
		at = time.Now()
	}
	artifactClaims.Lock()
	defer artifactClaims.Unlock()
	// 顺手清理过期条目（节流，见 artifactClaimPruneEvery）：不需要独立 GC goroutine。
	if at.Sub(artifactClaims.lastPrune) > artifactClaimPruneEvery {
		for p, c := range artifactClaims.m {
			if at.Sub(c.at) > artifactClaimTTL {
				delete(artifactClaims.m, p)
			}
		}
		artifactClaims.lastPrune = at
	}
	artifactClaims.m[abs] = artifactClaim{sessionID: sessionID, runID: runID, at: at}
}

// artifactClaimedByOther 判定 abs 是否已被**别的** run 在 since 之后认领。
// since = 本 run 的开始时刻：更早的认领属于上一轮，不该影响本轮（同一文件
// 上一轮写过、本轮又用 bash 改，仍然是本轮的产出）。
func artifactClaimedByOther(abs, sessionID, runID string, since time.Time) bool {
	if abs == "" {
		return false
	}
	artifactClaims.Lock()
	defer artifactClaims.Unlock()
	c, ok := artifactClaims.m[abs]
	if !ok || c.at.Before(since) {
		return false
	}
	if c.runID == runID && c.sessionID == sessionID {
		return false
	}
	return true
}

// resetArtifactClaims 清空归属表（仅测试用：避免用例之间互相污染）。
func resetArtifactClaims() {
	artifactClaims.Lock()
	artifactClaims.m = make(map[string]artifactClaim, 64)
	artifactClaims.lastPrune = time.Time{}
	artifactClaims.Unlock()
}
