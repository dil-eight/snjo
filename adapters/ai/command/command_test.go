package command

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/dil-eight/snjo/runtime/ai"
)

func script(t *testing.T, body string) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "provider.sh")
	if err := os.WriteFile(p, []byte("#!/bin/sh\n"+body+"\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	return p
}

var req = ai.Request{Instructions: "i", Prompt: "p", Schema: json.RawMessage(`{"type":"object"}`)}

func TestRequestGoesInOnStdinAndTheAnswerComesBack(t *testing.T) {
	p := &Provider{Path: script(t, `cat > "$0.in"; echo '{"action":"back"}'`)}
	res, err := p.Generate(context.Background(), req)
	if err != nil || string(res.Content) != `{"action":"back"}` {
		t.Fatalf("%v %s", err, res.Content)
	}
	b, _ := os.ReadFile(p.Path + ".in")
	var got ai.Request
	if err := json.Unmarshal(b, &got); err != nil || got.Prompt != "p" || got.Instructions != "i" {
		t.Fatalf("stdin was %s (%v)", b, err)
	}
}

func TestFailuresKeepTheProgramsMessage(t *testing.T) {
	p := &Provider{Path: script(t, `echo "boom" >&2; exit 3`)}
	_, err := p.Generate(context.Background(), req)
	ae, ok := err.(*ai.Error)
	if !ok || !strings.Contains(ae.Detail, "boom") {
		t.Fatalf("%v", err)
	}
}

func TestNonJSONAndTimeoutAreErrors(t *testing.T) {
	if _, err := (&Provider{Path: script(t, `echo hello`)}).Generate(context.Background(), req); err == nil {
		t.Error("non-JSON output must fail")
	}
	slow := &Provider{Path: script(t, `sleep 5`), Timeout: 200 * time.Millisecond}
	if _, err := slow.Generate(context.Background(), req); err == nil {
		t.Error("timeout must fail")
	}
}

func TestHealth(t *testing.T) {
	t.Setenv("SNJO_AI_COMMAND", "")
	if h, _ := (&Provider{}).Health(context.Background()); h.Available {
		t.Error("unset: unavailable")
	}
	if h, _ := (&Provider{Path: "/nonexistent/x"}).Health(context.Background()); h.Available {
		t.Error("missing program: unavailable")
	}
	if h, _ := (&Provider{Path: script(t, `true`)}).Health(context.Background()); !h.Available {
		t.Error("runnable program: available")
	}
}
