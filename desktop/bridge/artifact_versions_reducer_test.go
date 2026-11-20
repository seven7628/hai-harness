package main

// AgentEnd.ArtifactVersions 的 reducer 投影（Artifacts V2 §12.2 M7 / T2）。
//
// 三件事必须同时成立：透传到产出块、进入 Snapshot 后仍是独立副本（深拷贝）、
// 旧 checkpoint（没有这个键）读回来不报错且渲染层看到 nil。

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/seven7628/hai-harness/core"
	"github.com/seven7628/hai-harness/events"
)

func artifactVersionsEvent(runID string, refs ...events.ArtifactVersionRef) *events.AgentEnd {
	return &events.AgentEnd{
		RunId: runID, Content: "done", FinishReason: core.FinishReasonStop,
		Artifacts: []core.Artifact{{
			Name: "index.html", Path: "artifacts/report/index.html", Kind: core.ArtifactKindModified, Size: 10, Lines: 3, SHA256: "h",
		}},
		ArtifactVersions: refs,
		Timestamp:        time.Now(), EventType: events.AgentEndType,
	}
}

// TestReducerPassesArtifactVersions 版本投影必须落到本轮产出块上（前端据此显示「v3」）。
func TestReducerPassesArtifactVersions(t *testing.T) {
	r := NewViewReducer()
	r.Apply(artifactVersionsEvent("run-v1",
		events.ArtifactVersionRef{Path: "artifacts/report/index.html", ArtifactID: "art_1", Version: 3, VersionID: "vid-3"},
	), EventMeta{})

	blk := artifactsOf(t, r)
	if blk == nil {
		t.Fatal("artifacts block must be projected")
	}
	if len(blk.ArtifactVersions) != 1 {
		t.Fatalf("ArtifactVersions = %v", blk.ArtifactVersions)
	}
	got := blk.ArtifactVersions[0]
	if got.Path != "artifacts/report/index.html" || got.ArtifactID != "art_1" || got.Version != 3 || got.VersionID != "vid-3" {
		t.Fatalf("version projection mismatch: %+v", got)
	}
	// Artifacts（文件级）与 ArtifactVersions（产物级）必须并存，互不覆盖。
	if len(blk.Artifacts) != 1 {
		t.Fatalf("Artifacts must survive alongside versions: %v", blk.Artifacts)
	}
}

// TestSnapshotDeepCopiesArtifactVersions Snapshot 必须显式复制切片（调用方 append 不能
// 写回 reducer 内部状态）。
func TestSnapshotDeepCopiesArtifactVersions(t *testing.T) {
	r := NewViewReducer()
	r.Apply(artifactVersionsEvent("run-v2",
		events.ArtifactVersionRef{Path: "artifacts/a/index.html", ArtifactID: "art_a", Version: 1, VersionID: "h1"},
	), EventMeta{})

	cp := r.Snapshot()
	var blk *Block
	for i := range cp.Blocks {
		if cp.Blocks[i].Kind == blockKindArtifacts {
			blk = &cp.Blocks[i]
		}
	}
	if blk == nil || len(blk.ArtifactVersions) != 1 {
		t.Fatalf("snapshot missing versions: %+v", blk)
	}
	blk.ArtifactVersions[0].Version = 99
	blk.ArtifactVersions = append(blk.ArtifactVersions, ArtifactVersionRef{Path: "x"})

	fresh := r.Snapshot()
	for i := range fresh.Blocks {
		if fresh.Blocks[i].Kind != blockKindArtifacts {
			continue
		}
		if len(fresh.Blocks[i].ArtifactVersions) != 1 {
			t.Fatalf("reducer state mutated through snapshot: %v", fresh.Blocks[i].ArtifactVersions)
		}
		if fresh.Blocks[i].ArtifactVersions[0].Version != 1 {
			t.Fatalf("reducer state mutated through snapshot: %+v", fresh.Blocks[i].ArtifactVersions[0])
		}
	}
}

// TestOldCheckpointWithoutArtifactVersionsLoads 旧 checkpoint（无 artifact_versions 键）
// 必须照常解码，且块里的字段是 nil（渲染层按「无版本」处理）。
func TestOldCheckpointWithoutArtifactVersionsLoads(t *testing.T) {
	legacy := `{
		"schema": 1, "seq": 7,
		"blocks": [{
			"kind": "artifacts", "id": 1, "run_id": "run-old", "ts": 1700000000000,
			"artifacts": [{"name": "index.html", "path": "artifacts/x/index.html", "kind": "created"}]
		}]
	}`
	var snap Checkpoint
	if err := json.Unmarshal([]byte(legacy), &snap); err != nil {
		t.Fatalf("legacy checkpoint must decode: %v", err)
	}
	if len(snap.Blocks) != 1 {
		t.Fatalf("blocks = %d", len(snap.Blocks))
	}
	if snap.Blocks[0].ArtifactVersions != nil {
		t.Fatalf("legacy block must have nil versions, got %v", snap.Blocks[0].ArtifactVersions)
	}
	if len(snap.Blocks[0].Artifacts) != 1 {
		t.Fatalf("legacy artifacts lost: %v", snap.Blocks[0].Artifacts)
	}

	// 反向：新快照里的空版本字段不写进 JSON（旧读端也不会看到未知键）。
	raw, merr := json.Marshal(Block{Kind: blockKindArtifacts, ID: 2})
	if merr != nil {
		t.Fatal(merr)
	}
	if want := `"artifact_versions"`; containsSub(string(raw), want) {
		t.Fatalf("empty versions must be omitted: %s", raw)
	}
}

func containsSub(s, sub string) bool {
	for i := 0; i+len(sub) <= len(s); i++ {
		if s[i:i+len(sub)] == sub {
			return true
		}
	}
	return false
}
