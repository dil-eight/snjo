// Command snjo-runtime serves the Snjo runtime protocol (JSON-RPC 2.0, one
// JSON object per line) on stdin and stdout. Logs go to stderr only.
package main

import (
	"context"
	"fmt"
	"os"
	"os/signal"
	"syscall"

	"github.com/dil-eight/snjo/adapters/ai/anthropic"
	"github.com/dil-eight/snjo/adapters/ai/applebridge"
	"github.com/dil-eight/snjo/adapters/ai/openai"
	"github.com/dil-eight/snjo/adapters/devices/agentdevice"
	"github.com/dil-eight/snjo/runtime/ai"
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
	provider, closeProvider, err := newProvider(os.Getenv("SNJO_AI_PROVIDER"))
	if err != nil {
		fmt.Fprintln(os.Stderr, "snjo-runtime:", err)
		os.Exit(2)
	}
	defer closeProvider()
	if err := server.New(backend, version).WithAI(provider).Serve(ctx, os.Stdin, os.Stdout); err != nil {
		fmt.Fprintln(os.Stderr, "snjo-runtime:", err)
		os.Exit(1)
	}
}

// newProvider picks the model provider: "apple" (default, on-device), "anthropic"
// (bring your own key, ANTHROPIC_API_KEY) or "openai" (OPENAI_API_KEY, or a local
// OpenAI-compatible server through SNJO_OPENAI_BASE_URL).
func newProvider(name string) (ai.Provider, func(), error) {
	switch name {
	case "", "apple":
		apple := &applebridge.Provider{}
		return apple, func() { apple.Close() }, nil
	case "anthropic":
		return &anthropic.Provider{}, func() {}, nil
	case "openai":
		return &openai.Provider{}, func() {}, nil
	default:
		return nil, nil, fmt.Errorf("unknown SNJO_AI_PROVIDER %q (want apple, anthropic or openai)", name)
	}
}
