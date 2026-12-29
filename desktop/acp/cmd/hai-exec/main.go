// Command hai-exec is the headless (non-interactive) HAI Harness CLI: it runs
// one prompt against hai-bridge and emits text / json / stream-json (schema v1)
// on stdout.
//
// Exit codes: 0 success, 1 run/bridge error, 2 usage/param/config error,
// 130 interrupted (SIGINT/SIGTERM).
package main

import (
	"context"
	"os"
	"os/signal"
	"syscall"

	haiexec "github.com/seven7628/hai-harness/desktop/acp/exec"
)

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	code := haiexec.Main(ctx, os.Args[1:], os.Stdout, os.Stderr)
	stop()
	os.Exit(code)
}
