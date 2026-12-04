// Command snjo-runtime serves the Snjo runtime protocol (JSON-RPC 2.0, one
// JSON object per line) on stdin and stdout. Logs go to stderr only.
package main

import (
	"context"
	"fmt"
	"os"
	"os/signal"
	"syscall"

	"github.com/dil-eight/snjo/adapters/ai/applebridge"
	"github.com/dil-eight/snjo/adapters/devices/agentdevice"
	"github.com/dil-eight/snjo/runtime/server"
)

// version is set at build time with -ldflags "-X main.version=...".
var version = "0.0.0-dev"

func main() {
	if len(os.Args) > 1 && os.Args[1] == "--version" {
		fmt.Println(version)
		return
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	backend := agentdevice.New(agentdevice.ExecRunner{})
	apple := &applebridge.Provider{}
	defer apple.Close()
	if err := server.New(backend, version).WithAI(apple).Serve(ctx, os.Stdin, os.Stdout); err != nil {
		fmt.Fprintln(os.Stderr, "snjo-runtime:", err)
		os.Exit(1)
	}
}
