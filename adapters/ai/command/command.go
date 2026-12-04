// Package command is an ai.Provider that runs a program the user configures.
//
// For every request the program receives {"instructions","prompt","schema"} as one
// JSON object on stdin and must print the answer, a JSON value shaped like the
// schema, on stdout. It lets a user connect any model or tool without a change to
// the runtime. The program is named in $SNJO_AI_COMMAND and is run directly, never
// through a shell.
package command

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"strings"
	"time"

	"github.com/dil-eight/snjo/runtime/ai"
)

const maxOutput = 1 << 20

// Provider implements ai.Provider.
type Provider struct {
	// Path is the program to run. Empty means $SNJO_AI_COMMAND.
	Path string
	// Timeout bounds one request; zero means 180 s.
	Timeout time.Duration
}

var _ ai.Provider = (*Provider)(nil)

// ID implements ai.Provider.
func (p *Provider) ID() string { return "command" }

func (p *Provider) path() string {
	if p.Path != "" {
		return p.Path
	}
	return os.Getenv("SNJO_AI_COMMAND")
}

// Health reports whether the configured program exists and can be run.
func (p *Provider) Health(context.Context) (ai.Health, error) {
	path := p.path()
	if path == "" {
		return ai.Health{Available: false, Reason: "SNJO_AI_COMMAND is not set"}, nil
	}
	if _, err := exec.LookPath(path); err != nil {
		return ai.Health{Available: false, Reason: "cannot run the configured program: " + err.Error()}, nil
	}
	return ai.Health{Available: true, Variant: "external program"}, nil
}

type limitedBuffer struct {
	buf bytes.Buffer
	max int
}

func (l *limitedBuffer) Write(b []byte) (int, error) {
	if l.buf.Len()+len(b) > l.max {
		return 0, fmt.Errorf("program output is longer than %d bytes", l.max)
	}
	return l.buf.Write(b)
}

// Generate implements ai.Provider.
func (p *Provider) Generate(ctx context.Context, req ai.Request) (ai.Response, error) {
	path := p.path()
	if path == "" {
		return ai.Response{}, &ai.Error{Code: 400, Message: "no program", Detail: "SNJO_AI_COMMAND is not set"}
	}
	timeout := p.Timeout
	if timeout == 0 {
		timeout = 180 * time.Second
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	in, err := json.Marshal(req)
	if err != nil {
		return ai.Response{}, &ai.Error{Code: 400, Message: "bad request", Detail: err.Error()}
	}
	cmd := exec.CommandContext(ctx, path)
	cmd.Stdin = bytes.NewReader(in)
	out := &limitedBuffer{max: maxOutput}
	errOut := &limitedBuffer{max: 1 << 16}
	cmd.Stdout, cmd.Stderr = out, errOut
	// A child that keeps the pipes open after the program is killed must not hold us up.
	cmd.WaitDelay = time.Second

	started := time.Now()
	if err := cmd.Run(); err != nil {
		detail := strings.TrimSpace(errOut.buf.String())
		if ctx.Err() != nil {
			return ai.Response{}, &ai.Error{Code: 504, Message: "the program timed out", Detail: detail}
		}
		return ai.Response{}, &ai.Error{Code: 502, Message: "the program failed", Detail: firstNonEmpty(detail, err.Error())}
	}
	content := bytes.TrimSpace(out.buf.Bytes())
	if !json.Valid(content) {
		return ai.Response{}, &ai.Error{Code: 502, Message: "the program did not print JSON"}
	}
	return ai.Response{Content: json.RawMessage(content), ElapsedMs: int(time.Since(started) / time.Millisecond)}, nil
}

func firstNonEmpty(a, b string) string {
	if a != "" {
		return a
	}
	return b
}
