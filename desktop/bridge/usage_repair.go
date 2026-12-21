package main

// 历史 usage 坏行迁移（2026-12）：
//
// 背景：Provider 面板的 usage 口径曾把 minimax-token-plan（Anthropic 端点）标成
// 「已含缓存」，provider 于是把上游的未命中段 input_tokens 原样写进 core.Usage.Input，
// 而 CacheRead 是几十万 → 出现 CacheRead+CacheWrite > Input 的不可能行。状态栏按
// 会话累计 cacheRead/input 算命中率：136% 被夹成 100.00%，改回「自动」只影响新调用，
// 旧会话的 checkpoint 累计不会自己恢复。
//
// 修法（与上下文洞察插件的 effectiveInput 同口径）：单轮行满足
// CacheRead+CacheWrite > Input 时把缓存量补回 Input；旧 record 的累计用 <record>.turns
// 日志里的完整轮次重算一次（只在 record 缺 usage_input_normalized 标记时发生），
// 之后快照始终写 true，不再重复扫描。

import (
	"encoding/json"
	"fmt"
	"os"

	"github.com/seven7628/hai-harness/session"
)

// usageOverInput 累计值是否已出现「缓存比总输入还大」的不可能比例。
func usageOverInput(u Usage) bool {
	return u.CacheRead+u.CacheWrite > u.Input
}

// normalizeTurnInput 修正单轮历史坏行：返回需要补进累计 Input 的增量（正常行 0）。
// 幂等：修过的行 CacheRead+CacheWrite <= Input，再调不会重复加。
func normalizeTurnInput(t *Turn) int64 {
	cache := t.CacheRead + t.CacheWrite
	if cache > t.Input {
		t.Input += cache
		return cache
	}
	return 0
}

// loadTurnLogTurns 读出 <record>.turns 里的全部轮次（文件不存在 → nil, nil）。
// 只在旧 record 一次性迁移时调用。
func loadTurnLogTurns(recordPath string) ([]Turn, error) {
	chunks, err := session.ReadTurnChunks(recordPath)
	if err != nil {
		return nil, err
	}
	var out []Turn
	for _, ch := range chunks {
		var batch []Turn
		if err := json.Unmarshal(ch, &batch); err != nil {
			return nil, err
		}
		out = append(out, batch...)
	}
	return out, nil
}

// sameUsageTokens 比较两份累计的 token 字段（忽略卡片级 CostUSD；lifetime 与 usage
// 未 clear 时同值，clear 代际不同则不能跟着一起改）。
func sameUsageTokens(a, b Usage) bool {
	return a.Input == b.Input && a.Output == b.Output &&
		a.CacheRead == b.CacheRead && a.CacheWrite == b.CacheWrite &&
		a.CacheWrite1h == b.CacheWrite1h && a.Reasoning == b.Reasoning
}

// currentGenerationTurns 取「当前 clear 代际」的完整轮次（长度 = TurnsTotal）。
//
// body 窗口（<=512）已覆盖全部时直接返回它；超过窗口时从 <record>.turns 日志里
// 按 body 尾部对齐切片（日志可能领先于 record 提交，含未落 record 的尾巴；也可能
// 跨 clear 代际保留旧代际轮次，所以不能直接取头部/尾部 TurnsTotal 条）。
// 返回的切片是拷贝，调用方可安全改写 Input。
func currentGenerationTurns(cp *Checkpoint, recordPath string) ([]Turn, bool) {
	total := cp.TurnsTotal
	if total <= 0 {
		total = len(cp.Turns)
	}
	if total <= 0 {
		return nil, true
	}
	if len(cp.Turns) >= total {
		return cloneTurns(cp.Turns[len(cp.Turns)-total:]), true
	}
	if recordPath == "" {
		return cloneTurns(cp.Turns), false
	}
	logTurns, err := loadTurnLogTurns(recordPath)
	if err != nil || len(logTurns) < total {
		return cloneTurns(cp.Turns), false
	}
	if len(cp.Turns) > 0 {
		last := cp.Turns[len(cp.Turns)-1]
		for end := len(logTurns) - 1; end >= len(cp.Turns)-1; end-- {
			if logTurns[end] != last {
				continue
			}
			startBody := end - len(cp.Turns) + 1
			match := true
			for j := range cp.Turns {
				if logTurns[startBody+j] != cp.Turns[j] {
					match = false
					break
				}
			}
			if !match {
				continue
			}
			start := end - total + 1
			if start >= 0 {
				return append([]Turn(nil), logTurns[start:end+1]...), true
			}
		}
		return cloneTurns(cp.Turns), false
	}
	// body 没有 turns（异常/已被清空）→ 只能信日志尾部 total 条。
	return append([]Turn(nil), logTurns[len(logTurns)-total:]...), true
}

// repairLegacyCheckpointUsage 修正旧 record 的展示累计与 body 窗口里的坏轮次。
// 由冷恢复路径在 RestoreOwned 之前调用（cp.UsageInputNormalized 为 false 时）。
// 无论是否找到坏行都会置位标记：下次快照提交即持久化，避免每次打开重复扫描；
// 也保证部分回退（日志缺失）不会在多次打开时重复加同一个增量。
func repairLegacyCheckpointUsage(cp *Checkpoint, recordPath string) {
	if cp == nil || cp.UsageInputNormalized {
		return
	}
	rawUsage, rawLifetime := cp.Usage, cp.LifetimeUsage
	turns, ok := currentGenerationTurns(cp, recordPath)
	if !ok {
		fmt.Fprintf(os.Stderr, "[usage-migration] turns 日志不完整或无法对齐，仅按 body 窗口修正 path=%s\n", recordPath)
	}
	var delta int64
	for i := range turns {
		delta += normalizeTurnInput(&turns[i])
	}
	// 同时修正 body 窗口里的历史轮次（turns 可能是日志里的拷贝）。
	for i := range cp.Turns {
		normalizeTurnInput(&cp.Turns[i])
	}
	if delta > 0 {
		cp.Usage.Input += delta
		if sameUsageTokens(rawUsage, rawLifetime) {
			cp.LifetimeUsage.Input += delta
		}
	}
	cp.UsageInputNormalized = true
}
