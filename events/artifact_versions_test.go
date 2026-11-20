package events

// AgentEnd.ArtifactVersions 的线上形态（Artifacts V2 §12.2 M7）。
//
// 三条断言都是「旧日志必须照常活着」这个约束的一部分：字段可空、omitempty、
// 反序列化未知字段/缺失字段都不报错。事件是 wire 格式，坏了就是整份 checkpoint 读不回来。

import (
	"encoding/json"
	"testing"
	"time"
)

// TestArtifactVersionsJSONShape 非空时按 snake_case 落盘，四个字段一个不少。
func TestArtifactVersionsJSONShape(t *testing.T) {
	e := &AgentEnd{
		RunId: "run-1",
		ArtifactVersions: []ArtifactVersionRef{
			{Path: "artifacts/report/index.html", ArtifactID: "art_1a2b3c4d", Version: 3, VersionID: "deadbeef"},
		},
		Timestamp: time.Now(),
		EventType: AgentEndType,
	}
	raw, err := json.Marshal(e)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	var got map[string]any
	if err := json.Unmarshal(raw, &got); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	list, okTyped := got["artifact_versions"].([]any)
	if !okTyped || len(list) != 1 {
		t.Fatalf("artifact_versions = %v", got["artifact_versions"])
	}
	ref := list[0].(map[string]any)
	for _, k := range []string{"path", "artifact_id", "version", "version_id"} {
		if _, ok := ref[k]; !ok {
			t.Fatalf("artifact_versions[0] missing field %q: %v", k, ref)
		}
	}
	if ref["path"] != "artifacts/report/index.html" || ref["artifact_id"] != "art_1a2b3c4d" ||
		ref["version"] != float64(3) || ref["version_id"] != "deadbeef" {
		t.Fatalf("artifact_versions[0] = %v", ref)
	}
}

// TestArtifactVersionsOmittedWhenEmpty 空值不写键（旧事件的体积逐字节不变）。
func TestArtifactVersionsOmittedWhenEmpty(t *testing.T) {
	e := &AgentEnd{RunId: "run-2", Timestamp: time.Now(), EventType: AgentEndType}
	raw, err := json.Marshal(e)
	if err != nil {
		t.Fatal(err)
	}
	var got map[string]any
	if err := json.Unmarshal(raw, &got); err != nil {
		t.Fatal(err)
	}
	if _, present := got["artifact_versions"]; present {
		t.Fatalf("empty artifact_versions must be omitted, got %s", raw)
	}
}

// TestArtifactVersionsLegacyLogLoads 旧日志（无该字段 / 含未知字段）都能反序列化。
func TestArtifactVersionsLegacyLogLoads(t *testing.T) {
	legacy := `{"index":3,"content":"done","run_id":"r-old","finish_reason":"stop","event_type":"agent_end"}`
	var e AgentEnd
	if err := json.Unmarshal([]byte(legacy), &e); err != nil {
		t.Fatalf("legacy log must still unmarshal: %v", err)
	}
	if e.ArtifactVersions != nil {
		t.Fatalf("legacy log must yield nil versions, got %v", e.ArtifactVersions)
	}
	if e.Content != "done" || e.RunId != "r-old" {
		t.Fatalf("legacy fields lost: %+v", e)
	}

	forward := `{"run_id":"r-new","artifact_versions":[{"path":"artifacts/a/index.html","artifact_id":"art_x","version":1,"version_id":"h"}],"event_type":"agent_end","some_future_field":true}`
	var e2 AgentEnd
	if err := json.Unmarshal([]byte(forward), &e2); err != nil {
		t.Fatalf("unknown fields must be ignored: %v", err)
	}
	if len(e2.ArtifactVersions) != 1 || e2.ArtifactVersions[0].ArtifactID != "art_x" {
		t.Fatalf("versions not decoded: %+v", e2.ArtifactVersions)
	}
}
