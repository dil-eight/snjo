package openai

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

const testKey = "sk-test-secret"

func newServer(t *testing.T, h func(w http.ResponseWriter, r *http.Request, body map[string]any)) *Provider {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		var body map[string]any
		_ = json.Unmarshal(b, &body)
		h(w, r, body)
	}))
	t.Cleanup(srv.Close)
	return &Provider{Key: testKey, BaseURL: srv.URL + "/v1", Model: "m-1"}
}

var schema = json.RawMessage(`{"type":"object","properties":{"action":{"type":"string","enum":["a","b"]}},"required":["action"]}`)

func TestStrictSchemaFormatAndBearerKey(t *testing.T) {
	p := newServer(t, func(w http.ResponseWriter, r *http.Request, body map[string]any) {
		if r.URL.Path != "/v1/chat/completions" || r.Header.Get("authorization") != "Bearer "+testKey {
			t.Errorf("bad request %s %v", r.URL.Path, r.Header)
		}
		rf := body["response_format"].(map[string]any)
		js := rf["json_schema"].(map[string]any)
		if rf["type"] != "json_schema" || js["strict"] != true {
			t.Errorf("response_format: %v", rf)
		}
		if js["schema"].(map[string]any)["additionalProperties"] != false {
			t.Errorf("strict mode needs a closed object: %v", js["schema"])
		}
		for _, banned := range []string{"temperature", "max_tokens", "max_completion_tokens"} {
			if _, ok := body[banned]; ok {
				t.Errorf("%s must not be sent", banned)
			}
		}
		msgs := body["messages"].([]any)
		if msgs[0].(map[string]any)["role"] != "system" {
			t.Errorf("system message first: %v", msgs)
		}
		_, _ = io.WriteString(w, `{"choices":[{"message":{"content":"{\"action\":\"a\"}"}}]}`)
	})
	res, err := p.Generate(context.Background(), ai.Request{Instructions: "be brief", Prompt: "p", Schema: schema})
	if err != nil || string(res.Content) != `{"action":"a"}` {
		t.Fatalf("%v %s", err, res.Content)
	}
}

func TestStrictFormatRefusalFallsBackToJSONObjectAndIsRemembered(t *testing.T) {
	var types []string
	p := newServer(t, func(w http.ResponseWriter, r *http.Request, body map[string]any) {
		typ := body["response_format"].(map[string]any)["type"].(string)
		types = append(types, typ)
		if typ == "json_schema" {
			w.WriteHeader(400)
			_, _ = io.WriteString(w, `{"error":{"type":"invalid_request_error","message":"response_format json_schema is not supported"}}`)
			return
		}
		if !strings.Contains(body["messages"].([]any)[0].(map[string]any)["content"].(string), "JSON Schema") {
			t.Errorf("loose mode must describe the shape in the prompt")
		}
		_, _ = io.WriteString(w, `{"choices":[{"message":{"content":"{\"action\":\"b\"}"}}]}`)
	})
	for i := 0; i < 2; i++ {
		if _, err := p.Generate(context.Background(), ai.Request{Prompt: "p", Schema: schema}); err != nil {
			t.Fatal(err)
		}
	}
	if strings.Join(types, ",") != "json_schema,json_object,json_object" {
		t.Fatalf("formats: %v", types)
	}
}

func TestErrorsNeverContainTheKeyAndMapContextOverflow(t *testing.T) {
	p := newServer(t, func(w http.ResponseWriter, r *http.Request, body map[string]any) {
		w.WriteHeader(400)
		_, _ = io.WriteString(w, `{"error":{"type":"invalid_request_error","code":"context_length_exceeded","message":"too many tokens for `+testKey+`"}}`)
	})
	_, err := p.Generate(context.Background(), ai.Request{Prompt: "p", Schema: schema})
	var ae *ai.Error
	if !errors.As(err, &ae) || !strings.Contains(ae.Detail, "exceededContextWindowSize") {
		t.Fatalf("overflow not mapped: %v", err)
	}
	if strings.Contains(ae.Error(), testKey) {
		t.Errorf("key leaked: %v", ae)
	}
}

func TestRefusalAndNonJSONAreErrors(t *testing.T) {
	for _, reply := range []string{
		`{"choices":[{"message":{"refusal":"no"}}]}`,
		`{"choices":[{"message":{"content":"hello"}}]}`,
		`{"choices":[]}`,
	} {
		p := newServer(t, func(w http.ResponseWriter, r *http.Request, body map[string]any) { _, _ = io.WriteString(w, reply) })
		if _, err := p.Generate(context.Background(), ai.Request{Prompt: "p", Schema: schema}); err == nil {
			t.Errorf("want an error for %s", reply)
		}
	}
}

func TestHealthAndKeyRules(t *testing.T) {
	t.Setenv("OPENAI_API_KEY", "")
	t.Setenv("SNJO_OPENAI_MODEL", "")
	t.Setenv("SNJO_OPENAI_BASE_URL", "")
	if h, _ := (&Provider{}).Health(context.Background()); h.Available {
		t.Error("no model: unavailable")
	}
	if h, _ := (&Provider{Model: "m"}).Health(context.Background()); h.Available {
		t.Error("hosted API without a key: unavailable")
	}
	if h, _ := (&Provider{Model: "m", BaseURL: "http://127.0.0.1:11434/v1"}).Health(context.Background()); !h.Available {
		t.Error("a local server needs no key")
	}
}

func TestOpenAIBaseURLFromTheEnvironmentIsIgnored(t *testing.T) {
	t.Setenv("OPENAI_BASE_URL", "https://elsewhere.example/v1")
	t.Setenv("SNJO_OPENAI_BASE_URL", "")
	if got := (&Provider{}).baseURL(); got != defaultBaseURL {
		t.Fatalf("base URL %q", got)
	}
}
