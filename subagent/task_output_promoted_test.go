package subagent

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
)

// TestTaskOutputPromotedFinishedResult promoted 工具任务完成后从持久化结果恢复，
// 不再返回「id 已过期」的 not found。
func TestTaskOutputPromotedFinishedResult(t *testing.T) {
	reg := NewRegistry()
	reg.SetToolTaskResultProvider(func(id string) (ToolTaskResult, bool) {
		if id != "tooltask-finished" {
			return ToolTaskResult{}, false
		}
		return ToolTaskResult{TaskID: id, Name: "bash", Status: "completed", Result: "full output"}, true
	})
	tool := &taskOutputTool{reg: reg}
	out, err := tool.Call(context.Background(), "", `{"task_id":"tooltask-finished"}`)
	if err != nil {
		t.Fatalf("Call: %v", err)
	}
	var got map[string]any
	if err := json.Unmarshal([]byte(out), &got); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if got["status"] != "completed" || got["result"] != "full output" {
		t.Fatalf("unexpected result: %s", out)
	}
	if !strings.Contains(got["note"].(string), "持久化") {
		t.Fatalf("note 应说明结果来自持久化历史: %s", out)
	}
}

// TestTaskOutputPromotedUnknownMentionsPersistence 查不到时给出可核对的下一步，
// 不再声称 id 天生是临时的。
func TestTaskOutputPromotedUnknownMentionsPersistence(t *testing.T) {
	tool := &taskOutputTool{reg: NewRegistry()}
	_, err := tool.Call(context.Background(), "", `{"task_id":"tooltask-missing"}`)
	if err == nil {
		t.Fatal("未知 id 应报错")
	}
	if !strings.Contains(err.Error(), "persisted task_result history") {
		t.Fatalf("错误应指向持久化历史: %v", err)
	}
}
