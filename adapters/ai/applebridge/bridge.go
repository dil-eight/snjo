// Package applebridge talks to the snjo-apple-ai helper, a small Swift program
// that exposes Apple's on-device Foundation Models over JSON-RPC on stdio.
//
// The helper is started on first use and stopped by Close (its stdin is closed
// and it exits on EOF).
package applebridge

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"sync"

	"github.com/creachadair/jrpc2"

	"github.com/dil-eight/snjo/runtime/ai"
	"github.com/dil-eight/snjo/runtime/server"
)

// Provider implements ai.Provider on top of the helper process.
type Provider struct {
	// Bin is the helper path. Empty means $SNJO_APPLE_AI, then "snjo-apple-ai" on PATH.
	Bin string

	mu  sync.Mutex
	cmd *exec.Cmd
	cli *jrpc2.Client
}

var _ ai.Provider = (*Provider)(nil)

// ID implements ai.Provider.
func (p *Provider) ID() string { return "apple-foundation-models" }

func (p *Provider) bin() string {
	switch {
	case p.Bin != "":
		return p.Bin
	case os.Getenv("SNJO_APPLE_AI") != "":
		return os.Getenv("SNJO_APPLE_AI")
	default:
		return "snjo-apple-ai"
	}
}

// start launches the helper if needed and checks its protocol version.
func (p *Provider) start(ctx context.Context) (*jrpc2.Client, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.cli != nil {
		return p.cli, nil
	}
	cmd := exec.Command(p.bin())
	cmd.Stderr = os.Stderr
	in, err := cmd.StdinPipe()
	if err != nil {
		return nil, err
	}
	out, err := cmd.StdoutPipe()
	if err != nil {
		return nil, err
	}
	if err := cmd.Start(); err != nil {
		return nil, fmt.Errorf("start %s: %w", p.bin(), err)
	}
	cli := jrpc2.NewClient(server.CappedLine(server.DefaultMaxLine)(out, in), nil)
	var v struct {
		Protocol int    `json:"protocol"`
		Helper   string `json:"helper"`
	}
	if err := cli.CallResult(ctx, "protocol.version", nil, &v); err != nil {
		_ = cli.Close()
		_ = cmd.Wait()
		return nil, fmt.Errorf("apple helper handshake: %w", err)
	}
	if v.Protocol != server.ProtocolVersion {
		_ = cli.Close()
		_ = cmd.Wait()
		return nil, fmt.Errorf("apple helper speaks protocol %d, want %d", v.Protocol, server.ProtocolVersion)
	}
	p.cmd, p.cli = cmd, cli
	return cli, nil
}

// Close stops the helper. It is safe to call when the helper never started.
func (p *Provider) Close() error {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.cli == nil {
		return nil
	}
	_ = p.cli.Close() // closes the helper's stdin; it exits on EOF
	err := p.cmd.Wait()
	p.cli, p.cmd = nil, nil
	return err
}

// Health implements ai.Provider.
func (p *Provider) Health(ctx context.Context) (ai.Health, error) {
	cli, err := p.start(ctx)
	if err != nil {
		return ai.Health{}, err
	}
	var h ai.Health
	if err := cli.CallResult(ctx, "ai.provider.health", nil, &h); err != nil {
		return ai.Health{}, convert(err)
	}
	return h, nil
}

// Generate implements ai.Provider.
func (p *Provider) Generate(ctx context.Context, req ai.Request) (ai.Response, error) {
	cli, err := p.start(ctx)
	if err != nil {
		return ai.Response{}, err
	}
	var res ai.Response
	if err := cli.CallResult(ctx, "ai.generate", req, &res); err != nil {
		return ai.Response{}, convert(err)
	}
	return res, nil
}

func convert(err error) error {
	var je *jrpc2.Error
	if !errors.As(err, &je) {
		return err
	}
	e := &ai.Error{Code: int(je.Code), Message: je.Message}
	if len(je.Data) > 0 {
		var d struct {
			Detail string `json:"detail"`
			Reason string `json:"reason"`
		}
		if json.Unmarshal(je.Data, &d) == nil {
			e.Detail = d.Detail
			if e.Detail == "" {
				e.Detail = d.Reason
			}
		}
	}
	return e
}
