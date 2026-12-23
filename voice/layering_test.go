package voice

import (
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// TestLayeringImportGraph pins 04 §1's compile-time direction rules:
// core is dependency-free; events/integration depends only on core+stdlib;
// speech/voice depend only on core + events/integration + stdlib.
func TestLayeringImportGraph(t *testing.T) {
	root, err := filepath.Abs("..")
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command("go", "list", "-f", `{{.ImportPath}}|{{join .Imports ","}}`,
		"./voice", "./speech", "./events/integration", "./events/integration/mapping", "./core")
	cmd.Dir = root
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("go list failed: %v", err)
	}
	forbidden := map[string][]string{
		"github.com/seven7628/hai-harness/voice": {
			"/speech", "/agents", "/session", "/desktop", "/tools", "/provider", "/platform", "/mcp",
		},
		"github.com/seven7628/hai-harness/speech": {
			"/voice", "/agents", "/session", "/desktop", "/tools", "/provider", "/platform", "/mcp",
		},
		"github.com/seven7628/hai-harness/events/integration": {
			"/voice", "/speech", "/agents", "/session", "/desktop", "/tools", "/provider", "/platform", "/mcp",
		},
		"github.com/seven7628/hai-harness/events/integration/mapping": {
			"/voice", "/speech", "/agents", "/session", "/desktop", "/tools", "/provider", "/platform", "/mcp",
		},
		"github.com/seven7628/hai-harness/core": {
			"github.com/seven7628/hai-harness",
		},
	}
	for _, line := range strings.Split(strings.TrimSpace(string(out)), "\n") {
		parts := strings.SplitN(line, "|", 2)
		if len(parts) != 2 {
			continue
		}
		pkg, imports := parts[0], strings.Split(parts[1], ",")
		for _, imp := range imports {
			if imp == "" {
				continue
			}
			for _, bad := range forbidden[pkg] {
				if strings.Contains(imp, bad) {
					t.Errorf("%s must not import %s (forbidden %q)", pkg, imp, bad)
				}
			}
		}
	}
}
