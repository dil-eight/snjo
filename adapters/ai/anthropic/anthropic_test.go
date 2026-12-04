package anthropic

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/dil-eight/snjo/runtime/ai"
)

const testKey = "sk-ant-test-secret"

func serve(t *testing.T, status int, reply string, check func(r *http.Request, body map[string]any)) *Provider {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		var body map[string]any
		_ = json.Unmarshal(b, &body)
		if check != nil {
			check(r, body)
		}
		w.WriteHeader(status)
		_, _ = io.WriteString(w, reply)
	}))
	t.Cleanup(srv.Close)
	return &Provider{Key: testKey, BaseURL: srv.URL, Model: "m-1"}
}

func TestGenerateForcesTheToolAndReturnsItsInput(t *testing.T) {
	p := serve(t, 200, `{"content":[{"type":"text","text":"x"},{"type":"tool_use","input":{"action":"back","reason":"r"}}]}`,
		func(r *http.Request, body map[string]any) {
			if r.URL.Path != "/v1/messages" || r.Header.Get("x-api-key") != testKey || r.Header.Get("anthropic-version") == "" {
				t.Errorf("bad request: %s %v", r.URL.Path, r.Header)
			}
			// Newer models reject sampling parameters; the request must not set any.
			if _, ok := body["temperature"]; ok {
				t.Errorf("temperature must not be sent")
			}
			tc := body["tool_choice"].(map[string]any)
			if tc["type"] != "tool" || tc["name"] != "answer" || body["model"] != "m-1" || body["system"] != "be brief" {
				t.Errorf("unexpected body: %v", body)
			}
			tools := body["tools"].([]any)
			if _, ok := tools[0].(map[string]any)["input_schema"].(map[string]any)["properties"]; !ok {
				t.Errorf("schema not passed through: %v", tools)
			}
		})
	res, err := p.Generate(context.Background(), ai.Request{
		Instructions: "be brief", Prompt: "p", Schema: json.RawMessage(`{"type":"object","properties":{"action":{"type":"string"}}}`),
	})
	if err != nil {
		t.Fatal(err)
	}
	if string(res.Content) != `{"action":"back","reason":"r"}` {
		t.Fatalf("content: %s", res.Content)
	}
}

func TestErrorsNeverContainTheKeyAndMapContextOverflow(t *testing.T) {
	p := serve(t, 400, `{"error":{"type":"invalid_request_error","message":"prompt is too long: 9999 tokens; key `+testKey+`"}}`, nil)
	_, err := p.Generate(context.Background(), ai.Request{Prompt: "p", Schema: json.RawMessage(`{}`)})
	var ae *ai.Error
	if !errors.As(err, &ae) {
		t.Fatalf("want ai.Error, got %v", err)
	}
	if ae.Code != 400 || !strings.Contains(ae.Detail, "exceededContextWindowSize") {
		t.Errorf("overflow not mapped: %+v", ae)
	}
	if strings.Contains(ae.Error(), testKey) || strings.Contains(ae.Detail, testKey) {
		t.Errorf("key leaked: %+v", ae)
	}
}

func TestMissingKeyIsReportedWithoutANetworkCall(t *testing.T) {
	t.Setenv("ANTHROPIC_API_KEY", "")
	p := &Provider{BaseURL: "http://127.0.0.1:1"}
	h, _ := p.Health(context.Background())
	if h.Available {
		t.Fatal("must be unavailable without a key")
	}
	if _, err := p.Generate(context.Background(), ai.Request{Prompt: "p", Schema: json.RawMessage(`{}`)}); err == nil {
		t.Fatal("must fail without a key")
	}
}

func TestAnthropicBaseURLFromTheEnvironmentIsIgnored(t *testing.T) {
	t.Setenv("ANTHROPIC_BASE_URL", "https://elsewhere.example")
	t.Setenv("SNJO_ANTHROPIC_BASE_URL", "")
	if got := (&Provider{}).baseURL(); got != defaultBaseURL {
		t.Fatalf("base URL %q", got)
	}
}

func TestReplyWithoutToolUseIsAnError(t *testing.T) {
	p := serve(t, 200, `{"content":[{"type":"text","text":"hi"}]}`, nil)
	if _, err := p.Generate(context.Background(), ai.Request{Prompt: "p", Schema: json.RawMessage(`{}`)}); err == nil {
		t.Fatal("want an error")
	}
}

func TestForcedToolRefusalFallsBackToAutoAndRemembersIt(t *testing.T) {
	var choices []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		var body map[string]any
		_ = json.Unmarshal(b, &body)
		choice := body["tool_choice"].(map[string]any)["type"].(string)
		choices = append(choices, choice)
		if choice == "tool" {
			w.WriteHeader(400)
			_, _ = io.WriteString(w, `{"error":{"type":"invalid_request_error","message":"tool_choice: type \"tool\" and \"any\" are not supported for this model."}}`)
			return
		}
		if !strings.Contains(body["system"].(string), "calling the") {
			t.Errorf("auto mode must ask for the tool in the system prompt: %v", body["system"])
		}
		_, _ = io.WriteString(w, `{"content":[{"type":"tool_use","input":{"ok":true}}]}`)
	}))
	defer srv.Close()
	p := &Provider{Key: testKey, BaseURL: srv.URL, Model: "m"}
	for i := 0; i < 2; i++ {
		res, err := p.Generate(context.Background(), ai.Request{Instructions: "x", Prompt: "p", Schema: json.RawMessage(`{}`)})
		if err != nil || string(res.Content) != `{"ok":true}` {
			t.Fatalf("call %d: %v %s", i, err, res.Content)
		}
	}
	if strings.Join(choices, ",") != "tool,auto,auto" {
		t.Fatalf("choices: %v (the refusal must be remembered)", choices)
	}
}
