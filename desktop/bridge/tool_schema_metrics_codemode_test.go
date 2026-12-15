package main

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"sort"
	"testing"
)

// TestToolSchemaMetricsCodemode codemode 开启时多一份工具目录（功能性描述，不截断），
// 单独钉预算，防止目录/外层工具描述反弹。
func TestToolSchemaMetricsCodemode(t *testing.T) {
	m, _ := testManager(t)
	home, _ := os.UserHomeDir()
	dir := filepath.Join(home, ".go-code")
	_ = os.MkdirAll(dir, 0o700)
	if err := os.WriteFile(filepath.Join(dir, "settings.json"),
		[]byte(`{"codemode":{"enabled":true,"mode":"only"}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	ws := t.TempDir()
	bs, err := m.create(ws, "codemode-audit", "")
	if err != nil {
		t.Fatal(err)
	}
	schemas, err := bs.eng.ToolParams(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	sort.Slice(schemas, func(i, j int) bool { return len(schemas[i].Description) > len(schemas[j].Description) })
	total, pt := 0, 0
	for _, s := range schemas {
		b, _ := json.Marshal(s.Parameters)
		total += len(s.Description)
		pt += len(b)
		t.Logf("%-24s desc=%5d param=%5d", s.Name, len(s.Description), len(b))
	}
	t.Logf("TOTAL tools=%d desc=%d param=%d", len(schemas), total, pt)
	const (
		maxDesc  = 13000 // 当前 12175（其中 codemode 目录 ~3.5k）
		maxParam = 9750  // 当前 9601（S4：+336 B = ui_catalog 的 schema，与 TestToolSchemaMetrics 同一条增量）
	)
	if total > maxDesc {
		t.Errorf("desc = %d > %d", total, maxDesc)
	}
	if pt > maxParam {
		t.Errorf("param = %d > %d", pt, maxParam)
	}
}
