package main

// artifact_selection_pin.go —— 选区引用的版本 pin（§5.6 保留策略：被引用版本不回收）。
//
// 为什么需要这一层：`pruneVersions` 只保留"最近 10 版"，而用户选中的那一版可能在第 11 次
// publish 之后被回收 —— 详情抽屉、预览、导出全部变成 VERSION_GONE，且**不可恢复**（版本号
// 不回收，重新发布也不是同一版）。`Store.SetVersionReferenced` 早就存在，但全仓没有调用点；
// 本次把它接在唯一该接的地方：选区提交（pin）与 run 收尾（unpin）。
//
// 为什么用 wsKey 反查 store 而不是直接把 store 塞进 ref：ref 会进 JSON、进事件、进日志，
// 塞指针进去等于让"引用"这个纯数据带上生命周期；而 wsKey 本来就是 ref 的字段（R1 隔离键）。
// 打开过的工作区数量是个位数，线性找一次可接受。

import "github.com/seven7628/hai-harness/artifacts"

// artifactStoreByWSKey 按版本库键（= 工作区真实路径）找到已打开的 store；没开过返回 nil。
func (m *manager) artifactStoreByWSKey(wsKey string) *artifacts.Store {
	if wsKey == "" {
		return nil
	}
	m.artifactMu.Lock()
	defer m.artifactMu.Unlock()
	for path, st := range m.artifactStores {
		if workspaceKey(path) == wsKey {
			return st
		}
	}
	return nil
}

// pinSelectionRefs 把这一批引用指向的 (artifact, version) 标成"被引用"。
//
// 幂等：SetVersionReferenced 只是落/删一个标记文件；重复 pin 无副作用。
// 失败静默：pin 是**保护性**动作，失败只会退化成旧行为（版本可能被回收），
// 不该让"选区已经提交成功"这件事变成错误。
func (m *manager) pinSelectionRefs(refs []artifacts.SelectionRef) {
	for _, ref := range refs {
		st := m.artifactStoreByWSKey(ref.WSKey)
		if st == nil {
			continue
		}
		version := ref.Version
		if version <= 0 {
			if a, err := st.Get(ref.Artifact); err == nil {
				version = a.Latest
			}
		}
		if version > 0 {
			st.SetVersionReferenced(ref.Artifact, version, true)
		}
	}
}

// unpinSelectionRefs 释放这一批引用的 pin（run 收尾：引用已注入并完成，不再需要保护）。
//
// 为什么在 AgentEnd 释放而不是"永久 pin"：永久 pin 会让保留策略失效（版本只增不减）。
// 释放之后该版本重新参与"最近 10 版"的常规回收 —— 那正是期望的语义：用户引用过的版本
// 只需要在**这次任务期间**活着。
func (m *manager) unpinSelectionRefs(refs []artifacts.SelectionRef) {
	for _, ref := range refs {
		st := m.artifactStoreByWSKey(ref.WSKey)
		if st == nil || ref.Version <= 0 {
			continue
		}
		st.SetVersionReferenced(ref.Artifact, ref.Version, false)
	}
}
