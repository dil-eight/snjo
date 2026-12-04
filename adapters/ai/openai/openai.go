// Package openai is an ai.Provider for OpenAI-compatible chat completion
// endpoints: the OpenAI API with the user's own key, and local servers that
// speak the same protocol (Ollama, llama.cpp, mlx-lm, LM Studio).
//
// Structured output uses a strict JSON schema response format. The key is read
// from the environment and is never logged or put into errors.
package openai

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/dil-eight/snjo/runtime/ai"
)

const (
	defaultBaseURL = "https://api.openai.com/v1"
	maxResponse    = 1 << 20
)

// Provider implements ai.Provider.
type Provider struct {
	// Key is the API key. Empty means $OPENAI_API_KEY. Local servers may need none.
	Key string
	// Model is the model ID. Empty means $SNJO_OPENAI_MODEL; there is no default,
	// because the right model depends on the account and the server.
	Model string
	// BaseURL ends with the API version, for example https://api.openai.com/v1.
	// Empty means $SNJO_OPENAI_BASE_URL, then the public API. OPENAI_BASE_URL is
	// deliberately not honoured, so that the key cannot be redirected to another
	// host by an unrelated environment setting.
	BaseURL string
	// HTTP is the client to use; nil means one with a 90 s timeout.
	HTTP *http.Client

	mu sync.Mutex
	// looseJSON is set once the server has refused the strict schema format; later
	// requests then ask for a JSON object and describe the shape in the prompt.
	looseJSON bool
}

var _ ai.Provider = (*Provider)(nil)

// ID implements ai.Provider.
func (p *Provider) ID() string { return "openai" }

func (p *Provider) key() string {
	if p.Key != "" {
		return p.Key
	}
	return strings.TrimSpace(os.Getenv("OPENAI_API_KEY"))
}

func (p *Provider) model() string {
	if p.Model != "" {
		return p.Model
	}
	return os.Getenv("SNJO_OPENAI_MODEL")
}

func (p *Provider) baseURL() string {
	switch {
	case p.BaseURL != "":
		return strings.TrimRight(p.BaseURL, "/")
	case os.Getenv("SNJO_OPENAI_BASE_URL") != "":
		return strings.TrimRight(os.Getenv("SNJO_OPENAI_BASE_URL"), "/")
	default:
		return defaultBaseURL
	}
}

func (p *Provider) isHosted() bool { return p.baseURL() == defaultBaseURL }

func (p *Provider) client() *http.Client {
	if p.HTTP != nil {
		return p.HTTP
	}
	return &http.Client{Timeout: 90 * time.Second}
}

// Health reports whether the provider is configured. It makes no network call.
func (p *Provider) Health(context.Context) (ai.Health, error) {
	switch {
	case p.model() == "":
		return ai.Health{Available: false, Reason: "SNJO_OPENAI_MODEL is not set"}, nil
	case p.isHosted() && p.key() == "":
		return ai.Health{Available: false, Reason: "OPENAI_API_KEY is not set", Variant: p.model()}, nil
	}
	return ai.Health{Available: true, Variant: p.model()}, nil
}

type message struct {
	Role    string `json:"role"`
	Content string `json:"content"`
}

type request struct {
	Model          string         `json:"model"`
	Messages       []message      `json:"messages"`
	ResponseFormat map[string]any `json:"response_format"`
}

type response struct {
	Choices []struct {
		Message struct {
			Content string `json:"content"`
			Refusal string `json:"refusal"`
		} `json:"message"`
	} `json:"choices"`
	Error *struct {
		Type    string `json:"type"`
		Code    string `json:"code"`
		Message string `json:"message"`
	} `json:"error"`
}

// strictSchema returns a copy of the schema in the form the strict mode requires:
// every object closes its property list.
func strictSchema(raw json.RawMessage) (any, error) {
	var v any
	if err := json.Unmarshal(raw, &v); err != nil {
		return nil, err
	}
	var walk func(any)
	walk = func(n any) {
		switch t := n.(type) {
		case map[string]any:
			if t["type"] == "object" {
				if _, ok := t["additionalProperties"]; !ok {
					t["additionalProperties"] = false
				}
			}
			for _, c := range t {
				walk(c)
			}
		case []any:
			for _, c := range t {
				walk(c)
			}
		}
	}
	walk(v)
	return v, nil
}

// formatRefused reports a refusal of the strict schema response format.
func formatRefused(err error) bool {
	var ae *ai.Error
	return errors.As(err, &ae) && ae.Code == http.StatusBadRequest &&
		(strings.Contains(ae.Detail, "response_format") || strings.Contains(ae.Detail, "json_schema"))
}

// Generate implements ai.Provider.
func (p *Provider) Generate(ctx context.Context, req ai.Request) (ai.Response, error) {
	p.mu.Lock()
	loose := p.looseJSON
	p.mu.Unlock()
	res, err := p.generate(ctx, req, loose)
	if err != nil && !loose && formatRefused(err) {
		p.mu.Lock()
		p.looseJSON = true
		p.mu.Unlock()
		return p.generate(ctx, req, true)
	}
	return res, err
}

func (p *Provider) generate(ctx context.Context, req ai.Request, loose bool) (ai.Response, error) {
	key := p.key()
	if p.model() == "" {
		return ai.Response{}, &ai.Error{Code: 400, Message: "no model", Detail: "SNJO_OPENAI_MODEL is not set"}
	}
	if key == "" && p.isHosted() {
		return ai.Response{}, &ai.Error{Code: 401, Message: "no API key", Detail: "OPENAI_API_KEY is not set"}
	}
	schema, err := strictSchema(req.Schema)
	if err != nil {
		return ai.Response{}, &ai.Error{Code: 400, Message: "bad schema", Detail: err.Error()}
	}
	system := req.Instructions
	format := map[string]any{
		"type": "json_schema",
		"json_schema": map[string]any{
			"name": "answer", "strict": true, "schema": schema,
		},
	}
	if loose {
		shape, _ := json.Marshal(schema)
		system = strings.TrimSpace(system + "\n\nReply with one JSON object that matches this JSON Schema, and nothing else:\n" + string(shape))
		format = map[string]any{"type": "json_object"}
	}
	msgs := []message{{Role: "user", Content: req.Prompt}}
	if system != "" {
		msgs = append([]message{{Role: "system", Content: system}}, msgs...)
	}
	body, err := json.Marshal(request{Model: p.model(), Messages: msgs, ResponseFormat: format})
	if err != nil {
		return ai.Response{}, &ai.Error{Code: 400, Message: "bad request", Detail: err.Error()}
	}
	httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, p.baseURL()+"/chat/completions", bytes.NewReader(body))
	if err != nil {
		return ai.Response{}, &ai.Error{Message: "bad request", Detail: err.Error()}
	}
	httpReq.Header.Set("content-type", "application/json")
	if key != "" {
		httpReq.Header.Set("authorization", "Bearer "+key)
	}

	started := time.Now()
	res, err := p.client().Do(httpReq)
	if err != nil {
		return ai.Response{}, &ai.Error{Message: "request failed", Detail: scrub(err.Error(), key)}
	}
	defer res.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(res.Body, maxResponse))
	if err != nil {
		return ai.Response{}, &ai.Error{Code: res.StatusCode, Message: "reading the reply failed", Detail: err.Error()}
	}
	var out response
	_ = json.Unmarshal(raw, &out)
	if res.StatusCode != http.StatusOK {
		msg, detail := "http "+fmt.Sprint(res.StatusCode), ""
		if out.Error != nil {
			msg = out.Error.Type
			detail = scrub(out.Error.Message, key)
			if out.Error.Code == "context_length_exceeded" || strings.Contains(strings.ToLower(detail), "context length") {
				detail = "exceededContextWindowSize: " + detail
			}
		}
		return ai.Response{}, &ai.Error{Code: res.StatusCode, Message: msg, Detail: detail}
	}
	if len(out.Choices) == 0 {
		return ai.Response{}, &ai.Error{Code: res.StatusCode, Message: "no answer in the reply"}
	}
	m := out.Choices[0].Message
	if m.Refusal != "" {
		return ai.Response{}, &ai.Error{Code: res.StatusCode, Message: "the model refused", Detail: scrub(m.Refusal, key)}
	}
	content := strings.TrimSpace(m.Content)
	if !json.Valid([]byte(content)) {
		return ai.Response{}, &ai.Error{Code: res.StatusCode, Message: "the answer is not JSON"}
	}
	return ai.Response{Content: json.RawMessage(content), ElapsedMs: int(time.Since(started) / time.Millisecond)}, nil
}

// scrub removes the key from text that may be shown to a user or written to a report.
func scrub(s, key string) string {
	if key == "" {
		return s
	}
	return strings.ReplaceAll(s, key, "[key]")
}
