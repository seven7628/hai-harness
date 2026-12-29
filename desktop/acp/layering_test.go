package acp

import (
	"go/parser"
	"go/token"
	"io/fs"
	"path/filepath"
	"strings"
	"testing"
)

const modulePrefix = "github.com/seven7628/hai-harness"

// TestLayeringImports 强制单向依赖：
//   - desktop/acp 只能 import Go 标准库 + events + core（以及自身子包）；
//   - 核心/宿主包不得反向 import desktop/acp。
func TestLayeringImports(t *testing.T) {
	allowed := map[string]bool{
		modulePrefix + "/events":      true,
		modulePrefix + "/core":        true,
		modulePrefix + "/desktop/acp": true,
	}
	err := filepath.WalkDir(".", func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			return nil
		}
		if !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
			return nil
		}
		f, perr := parser.ParseFile(token.NewFileSet(), path, nil, parser.ImportsOnly)
		if perr != nil {
			t.Fatalf("parse %s: %v", path, perr)
		}
		for _, imp := range f.Imports {
			p := strings.Trim(imp.Path.Value, `"`)
			if p == modulePrefix || strings.HasPrefix(p, modulePrefix+"/") {
				if allowed[p] || strings.HasPrefix(p, modulePrefix+"/desktop/acp/") {
					continue
				}
				t.Errorf("%s imports forbidden harness package %q (desktop/acp may import only events + core)", path, p)
				continue
			}
			first := p
			if i := strings.IndexByte(p, '/'); i >= 0 {
				first = p[:i]
			}
			if strings.Contains(first, ".") {
				t.Errorf("%s imports third-party package %q (stdlib + events + core only)", path, p)
			}
		}
		return nil
	})
	if err != nil {
		t.Fatalf("walk desktop/acp: %v", err)
	}

	// 反向检查：核心/宿主包不得 import desktop/acp。
	reverseDirs := []string{
		"../../core", "../../events", "../../agents", "../../session",
		"../../subagent", "../../tools", "../../provider", "../bridge",
	}
	for _, dir := range reverseDirs {
		err := filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if d.IsDir() || !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
				return nil
			}
			f, perr := parser.ParseFile(token.NewFileSet(), path, nil, parser.ImportsOnly)
			if perr != nil {
				t.Fatalf("parse %s: %v", path, perr)
			}
			for _, imp := range f.Imports {
				p := strings.Trim(imp.Path.Value, `"`)
				if p == modulePrefix+"/desktop/acp" || strings.HasPrefix(p, modulePrefix+"/desktop/acp/") {
					t.Errorf("%s imports %q — dependency direction must be one-way (acp → core/events only)", path, p)
				}
			}
			return nil
		})
		if err != nil {
			t.Fatalf("walk %s: %v", dir, err)
		}
	}
}
