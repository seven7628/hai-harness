package externalagent

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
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

// fallbackSearchDirs are checked for bare command names that PATH lookup did
// not find. The bridge inherits launchd's minimal PATH when the desktop app is
// started from Finder/Dock, so a user-level CLI that IS installed (the DSH
// desktop app's "管理 dsh 命令…" puts a `dsh` launcher in ~/.local/bin) looked
// "not installed" to exec.LookPath. A var so tests can point it at a temp dir.
var fallbackSearchDirs = func() []string {
	var dirs []string
	if home, err := os.UserHomeDir(); err == nil && home != "" {
		dirs = append(dirs, filepath.Join(home, ".local", "bin"))
	}
	if runtime.GOOS != "windows" {
		dirs = append(dirs, "/usr/local/bin", "/opt/homebrew/bin")
	}
	return dirs
}

// Detect probes command: exec.LookPath handles both bare names (PATH lookup)
// and absolute/relative paths; bare names also fall back to fallbackSearchDirs.
// For direct binaries it also asks --version (2s timeout) for a short display
// string; npx is skipped because invoking it could download packages. Results
// are cached in memory for detectCacheTTL.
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

// ResolveCommand returns the executable path Detect would probe for command:
// PATH first (the user's PATH wins), then fallbackSearchDirs for bare names.
// Hosts must spawn through this instead of exec.Command(command): the PATH the
// probe fell back from is the same PATH the child would inherit.
// Returns command unchanged when nothing resolves (let the caller surface its
// own spawn error).
func ResolveCommand(command string) string {
	cmd := strings.TrimSpace(command)
	if cmd == "" {
		return cmd
	}
	path, err := resolveCommand(cmd)
	if err != nil {
		return cmd
	}
	return path
}

func resolveCommand(command string) (string, error) {
	path, err := exec.LookPath(command)
	if err == nil {
		return path, nil
	}
	// Commands carrying a path separator are explicit: no directory guessing.
	if strings.ContainsRune(command, os.PathSeparator) || strings.ContainsRune(command, '/') {
		return "", err
	}
	for _, dir := range fallbackSearchDirs() {
		if found := lookInDir(dir, command); found != "" {
			return found, nil
		}
	}
	return "", err
}

// lookInDir returns dir/command when it is an executable file (Windows also
// tries .exe, the one suffix PATHEXT always has).
func lookInDir(dir, command string) string {
	names := []string{command}
	if runtime.GOOS == "windows" {
		names = append(names, command+".exe")
	}
	for _, name := range names {
		candidate := filepath.Join(dir, name)
		info, err := os.Stat(candidate)
		if err != nil || info.IsDir() {
			continue
		}
		if info.Mode()&0o111 != 0 {
			return candidate
		}
	}
	return ""
}

func detectUncached(command string) (bool, string, error) {
	path, err := resolveCommand(command)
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
