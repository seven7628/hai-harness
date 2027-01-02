package tools

import "testing"

// 常驻进程任务登记表：登记 → 按 taskId 命中 kill；未知 id 明确 found=false；
// 注销只删自己那一条（同 id 覆盖后旧注销函数不能误删新条目）。
func TestProcessTaskRegistry(t *testing.T) {
	killed := 0
	un := RegisterProcessTask("tooltask-a", func() { killed++ })
	if ProcessTaskCount() != 1 {
		t.Fatalf("登记后 count=%d, want 1", ProcessTaskCount())
	}
	found, err := InterruptProcessTask("tooltask-a")
	if !found || err != nil || killed != 1 {
		t.Fatalf("命中失败: found=%v err=%v killed=%d", found, err, killed)
	}
	if found, _ := InterruptProcessTask("tooltask-missing"); found {
		t.Fatal("未知 taskId 不应命中")
	}
	if found, _ := InterruptProcessTask(""); found {
		t.Fatal("空 taskId 不应命中")
	}
	un()
	if ProcessTaskCount() != 0 {
		t.Fatalf("注销后 count=%d, want 0", ProcessTaskCount())
	}
	if found, _ := InterruptProcessTask("tooltask-a"); found {
		t.Fatal("注销后不应命中")
	}

	// 同 id 覆盖后，旧注销函数不得删掉新条目。
	oldUn := RegisterProcessTask("tooltask-b", func() {})
	newKilled := false
	RegisterProcessTask("tooltask-b", func() { newKilled = true })
	oldUn()
	if found, _ := InterruptProcessTask("tooltask-b"); !found || !newKilled {
		t.Fatalf("旧注销误删了新登记: found=%v killed=%v", found, newKilled)
	}
	RegisterProcessTask("tooltask-b", func() {})() // 清掉，别污染其他用例
}
