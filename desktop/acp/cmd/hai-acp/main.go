// Command hai-acp 是 HAI Harness 的独立 ACP（Agent Client Protocol）v1 适配器。
//
// 它只做协议翻译：从 stdin 读 ACP JSON-RPC，spawn 现有 hai-bridge 二进制并走
// 其 stdio NDJSON 协议（零核心改动，删掉本包产品功能零损失）。
package main

import (
	"context"
	"flag"
	"fmt"
	"os"
	"os/signal"
	"syscall"

	"github.com/seven7628/hai-harness/desktop/acp"
)

func main() {
	bridgePath := flag.String("bridge", "", "path to hai-bridge (default: $HAI_BRIDGE_BIN, next to hai-acp, or PATH)")
	showVersion := flag.Bool("version", false, "print version and exit")
	debug := flag.Bool("debug", false, "enable debug logging on stderr")
	flag.Parse()

	if *showVersion {
		fmt.Printf("hai-acp %s\n", acp.Version)
		return
	}

	logf := func(format string, args ...any) {
		fmt.Fprintf(os.Stderr, "[hai-acp] "+format+"\n", args...)
	}
	bridge, err := acp.StartBridge(*bridgePath)
	if err != nil {
		fmt.Fprintf(os.Stderr, "hai-acp: %v\n", err)
		os.Exit(1)
	}
	if *debug {
		logf("hai-acp %s starting (protocol v%d)", acp.Version, acp.ProtocolVersion)
	}

	srv := acp.NewServer(os.Stdin, os.Stdout, bridge, acp.WithLogger(logf))

	// 正常结束 = stdin EOF（客户端断开）；SIGINT/SIGTERM 触发同样的收尾
	// （中断会话、拒绝挂起审批、关闭 bridge），然后干净退出。
	sigCh := make(chan os.Signal, 1)
	signal.Notify(sigCh, syscall.SIGINT, syscall.SIGTERM)
	serveDone := make(chan error, 1)
	go func() { serveDone <- srv.Serve(context.Background()) }()
	select {
	case err := <-serveDone:
		if err != nil {
			fmt.Fprintf(os.Stderr, "hai-acp: %v\n", err)
			os.Exit(1)
		}
	case <-sigCh:
		srv.Shutdown()
	}
}
