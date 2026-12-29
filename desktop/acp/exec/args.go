// Package haiexec implements the headless `hai exec` CLI (P1): a thin,
// non-interactive driver on top of the existing hai-bridge stdio NDJSON
// protocol. It reuses the same bridge commands as hai-acp (new_session /
// switch_mode / ask_batch / approve / answer_question / interrupt) but emits
// stream-json (schema v1) instead of ACP JSON-RPC.
package haiexec

import (
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/seven7628/hai-harness/desktop/acp"
)

// Version mirrors the ACP adapter version so the extension binaries ship as
// one unit.
const Version = acp.Version

// Output formats accepted by --output-format.
const (
	OutputText       = "text"
	OutputJSON       = "json"
	OutputStreamJSON = "stream-json"
)

// Process exit codes (docs §5.3).
const (
	ExitOK          = 0
	ExitError       = 1
	ExitUsage       = 2
	ExitInterrupted = 130
)

// Modes accepted by --mode (must match the bridge's three product modes).
const (
	ModeHITL       = "hitl"
	ModeAuto       = "auto"
	ModeFullAccess = "full-access"
)

// HeadlessQuestionFallback is the fixed answer sent for ask_user_question in
// headless mode (there is no interactive form). Same idea as the ACP adapter's
// elicit.go fallback: never leave the model waiting on a form nobody can fill.
const HeadlessQuestionFallback = "(headless: no interactive form) No interactive UI is available; please continue in plain text without relying on a form."

// Config holds the parsed CLI arguments.
type Config struct {
	BridgePath   string
	Prompt       string
	OutputFormat string
	Cwd          string
	Mode         string
	Model        string
	Effort       string
	Resume       string
	Debug        bool
	Version      bool
	Help         bool
}

// usageText is printed for -h/--help (stderr; stdout stays protocol-only).
const usageText = `Usage: hai-exec -p <prompt> [flags]

Runs one prompt headlessly against hai-bridge and prints text, a final JSON
result, or an NDJSON event stream (schema v1).

Flags:
  -p, --print <prompt>         Prompt to run (required; trailing positional prompt also accepted)
  --output-format <fmt>        text | json | stream-json (default text)
  --cwd <dir>                  Workspace directory (default: current directory)
  --mode <mode>                hitl | auto | full-access (default auto)
  --model <name>               Apply switch_model after session creation
  --effort <level>             Apply switch_effort after session creation
  --resume <session-id>        Continue an existing session in the workspace
  --bridge <path>              hai-bridge binary (default $HAI_BRIDGE_BIN / sibling / PATH)
  --debug                      Verbose diagnostics on stderr
  --version                    Print version and exit
  -h, --help                   Print this usage on stderr and exit

Exit codes: 0 success, 1 run/bridge error, 2 usage/parameter/config error, 130 interrupted.
`

// UsageError marks argument/configuration problems (exit code 2).
type UsageError struct {
	Msg string
}

func (e *UsageError) Error() string { return e.Msg }

func usageErrorf(format string, args ...any) error {
	return &UsageError{Msg: fmt.Sprintf(format, args...)}
}

// ParseArgs parses and validates hai-exec command-line arguments.
// It performs all checks that must fail with exit code 2 before touching the
// bridge: prompt presence, output format, mode, resume id safety, cwd.
func ParseArgs(args []string) (Config, error) {
	cfg := Config{
		OutputFormat: OutputText,
		Mode:         ModeAuto,
	}

	fs := flag.NewFlagSet("hai-exec", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	fs.StringVar(&cfg.BridgePath, "bridge", "", "path to hai-bridge (default: $HAI_BRIDGE_BIN, next to hai-exec, or PATH)")
	fs.BoolVar(&cfg.Version, "version", false, "print version and exit")
	fs.BoolVar(&cfg.Debug, "debug", false, "enable debug logging on stderr")
	fs.StringVar(&cfg.Prompt, "p", "", "prompt to run (required; also --print or trailing positional)")
	fs.StringVar(&cfg.Prompt, "print", "", "prompt to run (alias of -p)")
	fs.StringVar(&cfg.OutputFormat, "output-format", OutputText, "output format: stream-json | json | text")
	fs.StringVar(&cfg.Cwd, "cwd", "", "working directory (default: current directory)")
	fs.StringVar(&cfg.Mode, "mode", ModeAuto, "permission mode: hitl | auto | full-access")
	fs.StringVar(&cfg.Model, "model", "", "model name (applied via switch_model after session creation)")
	fs.StringVar(&cfg.Effort, "effort", "", "reasoning effort (applied via switch_effort after session creation)")
	fs.StringVar(&cfg.Resume, "resume", "", "resume an existing session id")
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return Config{Help: true}, nil
		}
		return Config{}, usageErrorf("%v", err)
	}

	if cfg.Version {
		return cfg, nil
	}

	// Track which flags were explicitly provided so `--resume ""` / `--model ""`
	// are rejected instead of silently treated as "unset".
	setFlags := map[string]bool{}
	fs.Visit(func(f *flag.Flag) { setFlags[f.Name] = true })

	// Positional trailing prompt is allowed when -p/--print is not given.
	if rest := fs.Args(); len(rest) > 0 {
		if strings.TrimSpace(cfg.Prompt) != "" {
			return Config{}, usageErrorf("unexpected positional arguments %q (prompt already given with -p/--print)", strings.Join(rest, " "))
		}
		cfg.Prompt = strings.Join(rest, " ")
	}
	if strings.TrimSpace(cfg.Prompt) == "" {
		return Config{}, usageErrorf("prompt is required (use -p <prompt>, --print <prompt>, or a trailing positional prompt)")
	}

	switch cfg.OutputFormat {
	case OutputText, OutputJSON, OutputStreamJSON:
	default:
		return Config{}, usageErrorf("invalid --output-format %q (want stream-json|json|text)", cfg.OutputFormat)
	}

	// Validate --mode locally before touching the bridge: sending new_session
	// first would otherwise create a stray session before switch_mode rejects
	// the mode. Run() still checks the bridge response (defense in depth).
	switch cfg.Mode {
	case ModeHITL, ModeAuto, ModeFullAccess:
	default:
		return Config{}, usageErrorf("invalid --mode %q (want hitl|auto|full-access)", cfg.Mode)
	}

	if setFlags["resume"] {
		if !ValidSessionID(cfg.Resume) {
			return Config{}, usageErrorf("invalid --resume session id %q (must be a non-empty path-safe id)", cfg.Resume)
		}
	}
	if setFlags["model"] && strings.TrimSpace(cfg.Model) == "" {
		return Config{}, usageErrorf("--model requires a non-empty value")
	}
	if setFlags["effort"] && strings.TrimSpace(cfg.Effort) == "" {
		return Config{}, usageErrorf("--effort requires a non-empty value")
	}

	cwd := cfg.Cwd
	if strings.TrimSpace(cwd) == "" {
		wd, err := os.Getwd()
		if err != nil {
			return Config{}, usageErrorf("cannot determine current directory: %v", err)
		}
		cwd = wd
	}
	abs, err := filepath.Abs(cwd)
	if err != nil {
		return Config{}, usageErrorf("cannot resolve --cwd %q: %v", cwd, err)
	}
	abs = filepath.Clean(abs)
	fi, err := os.Stat(abs)
	if err != nil {
		return Config{}, usageErrorf("--cwd %q is not accessible: %v", abs, err)
	}
	if !fi.IsDir() {
		return Config{}, usageErrorf("--cwd %q is not a directory", abs)
	}
	cfg.Cwd = abs
	return cfg, nil
}

// ValidSessionID mirrors the bridge's path-safe session id rule (session.ValidateSessionID).
func ValidSessionID(id string) bool {
	if strings.TrimSpace(id) == "" || id == "." || id == ".." || strings.Contains(id, "..") {
		return false
	}
	if strings.ContainsAny(id, "/\\") || strings.ContainsRune(id, 0) {
		return false
	}
	return true
}
