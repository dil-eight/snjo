package applebridge

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/dil-eight/snjo/runtime/ai"
)

// fakeHelper writes a shell script that answers the helper protocol with canned replies.
func fakeHelper(t *testing.T) string {
	t.Helper()
	script := `#!/bin/sh
while IFS= read -r line; do
  id=$(printf '%s' "$line" | sed 's/.*"id":\([0-9]*\).*/\1/')
  case "$line" in
    *protocol.version*) echo '{"jsonrpc":"2.0","id":'$id',"result":{"protocol":1,"helper":"fake"}}' ;;
    *ai.provider.health*) echo '{"jsonrpc":"2.0","id":'$id',"result":{"available":true,"variant":"Fake","contextSize":8192}}' ;;
    *FAIL*) echo '{"jsonrpc":"2.0","id":'$id',"error":{"code":-32012,"message":"generation failed","data":{"detail":"boom"}}}' ;;
    *ai.generate*) echo '{"jsonrpc":"2.0","id":'$id',"result":{"content":{"action":"tap"},"elapsedMs":7}}' ;;
  esac
done
`
	path := filepath.Join(t.TempDir(), "helper.sh")
	if err := os.WriteFile(path, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestHelperLifecycle(t *testing.T) {
	p := &Provider{Bin: fakeHelper(t)}
	defer p.Close()
	ctx := context.Background()

	h, err := p.Health(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if !h.Available || h.Variant != "Fake" || h.ContextSize != 8192 {
		t.Fatalf("health = %+v", h)
	}
	res, err := p.Generate(ctx, ai.Request{Prompt: "go", Schema: []byte(`{"type":"object"}`)})
	if err != nil || string(res.Content) != `{"action":"tap"}` || res.ElapsedMs != 7 {
		t.Fatalf("generate = %+v, %v", res, err)
	}
	_, err = p.Generate(ctx, ai.Request{Prompt: "FAIL", Schema: []byte(`{"type":"object"}`)})
	var ae *ai.Error
	if !errors.As(err, &ae) || ae.Code != -32012 || ae.Detail != "boom" {
		t.Fatalf("failure = %v", err)
	}
	if err := p.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	if err := p.Close(); err != nil {
		t.Fatalf("second Close: %v", err)
	}
}

func TestHandshakeFailureIsReported(t *testing.T) {
	path := filepath.Join(t.TempDir(), "bad.sh")
	script := "#!/bin/sh\nread line\necho '{\"jsonrpc\":\"2.0\",\"id\":1,\"result\":{\"protocol\":99,\"helper\":\"x\"}}'\ncat >/dev/null\n"
	if err := os.WriteFile(path, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	p := &Provider{Bin: path}
	if _, err := p.Health(context.Background()); err == nil {
		t.Fatal("protocol mismatch must fail")
	}
}

func TestMissingHelper(t *testing.T) {
	p := &Provider{Bin: filepath.Join(t.TempDir(), "nope")}
	if _, err := p.Health(context.Background()); err == nil {
		t.Fatal("missing helper must fail")
	}
}

var _ ai.Provider = (*Provider)(nil)
