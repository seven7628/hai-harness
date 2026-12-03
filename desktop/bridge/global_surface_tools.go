package main

import (
	"context"
	"strings"

	"github.com/seven7628/hai-harness/tools"
)

// registerGlobalSurfaceTools 把 scope=global 的插件工具注册到当前会话引擎。
//
// 发现阶段不启动 runtime：只读 surface index + manifest。
func (m *manager) registerGlobalSurfaceTools(eng *tools.Engine, sid string) {
	if m == nil || eng == nil {
		return
	}
	if !m.surfaceToolsEnabled() {
		return
	}
	// codemode 开关决定 deferred/codemode 档能不能生效（关了就退回 direct，见
	// surfaceToolExposure）；读一次，整个注册循环共用。
	codemodeEnabled := loadCodemodeSettingsQuiet().Enabled
	for _, surf := range m.surfaces.List(true).Items {
		mf, err := m.surfaces.Manifest(surf.ID)
		if err != nil || len(mf.Tools) == 0 {
			continue
		}
		set := surfaceToolSetOf(mf, codemodeEnabled)
		for _, decl := range mf.Tools {
			if strings.TrimSpace(decl.Name) == "" {
				continue
			}
			if !decl.IsGlobal() {
				continue
			}
			t := newGlobalSurfaceTool(m, surf.ID, sid, decl, set.optsFor(decl))
			eng.RegisterTool(context.Background(), t)
		}
	}
}
