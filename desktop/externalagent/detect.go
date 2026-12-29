package externalagent

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

const (
	detectCacheTTL       = 30 * time.Second
	detectVersionTimeout = 2 * time.Second
	detectVersionMaxLen  = 120
)

type detectCacheEntry struct {
	installed bool
	version   string
	errText   string
	at        time.Time
}

var (
	detectMu    sync.Mutex
	detectCache = map[string]detectCacheEntry{}
)

// Detect probes command: exec.LookPath handles both bare names (PATH lookup)
// and absolute/relative paths. For direct binaries it also asks --version
// (2s timeout) for a short display string; npx is skipped because invoking it
// could download packages. Results are cached in memory for detectCacheTTL.
//
// "Not installed" is reported as installed=false with a nil error. Non-nil
// errors mean the probe itself failed (e.g. permission denied).
func Detect(command string) (installed bool, version string, err error) {
	cmdName := strings.TrimSpace(command)
	if cmdName == "" {
		return false, "", nil
	}
	now := time.Now()
	detectMu.Lock()
	if e, ok := detectCache[cmdName]; ok && now.Sub(e.at) < detectCacheTTL {
		detectMu.Unlock()
		if e.errText != "" {
			return e.installed, e.version, errors.New(e.errText)
		}
		return e.installed, e.version, nil
	}
	detectMu.Unlock()

	installed, version, err = detectUncached(cmdName)

	detectMu.Lock()
	entry := detectCacheEntry{installed: installed, version: version, at: time.Now()}
	if err != nil {
		entry.errText = err.Error()
	}
	detectCache[cmdName] = entry
	detectMu.Unlock()
	return installed, version, err
}

// ClearDetectCache drops all cached probe results (external_agents_refresh).
func ClearDetectCache() {
	detectMu.Lock()
	detectCache = map[string]detectCacheEntry{}
	detectMu.Unlock()
}

func detectUncached(command string) (bool, string, error) {
	path, err := exec.LookPath(command)
	if err != nil {
		if errors.Is(err, exec.ErrNotFound) || errors.Is(err, os.ErrNotExist) {
			return false, "", nil
		}
		return false, "", err
	}
	if skipVersionProbe(command) {
		return true, "", nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), detectVersionTimeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, path, "--version")
	cmd.WaitDelay = 500 * time.Millisecond
	out, _ := cmd.CombinedOutput()
	version := firstNonEmptyLine(string(out))
	if len(version) > detectVersionMaxLen {
		version = version[:detectVersionMaxLen]
	}
	return true, version, nil
}

func skipVersionProbe(command string) bool {
	base := strings.ToLower(filepath.Base(strings.TrimSpace(command)))
	switch base {
	case "npx", "npx.cmd", "npx.ps1", "pnpx":
		return true
	}
	return false
}

func firstNonEmptyLine(s string) string {
	for _, line := range strings.Split(s, "\n") {
		line = strings.TrimSpace(line)
		if line != "" {
			return line
		}
	}
	return ""
}
