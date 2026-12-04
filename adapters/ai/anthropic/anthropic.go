// Package anthropic is an ai.Provider for the Anthropic Messages API (bring your
// own key). Structured output is obtained by forcing a single tool call whose
// input schema is the requested schema.
//
// The key is read from the environment and is never logged or put into errors.
package anthropic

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
	// DefaultModel is used when neither Model nor $SNJO_ANTHROPIC_MODEL is set.
	DefaultModel   = "claude-haiku-5-5"
	defaultBaseURL = "https://api.anthropic.com"
	apiVersion     = "2023-06-01"
	toolName       = "answer"
	maxResponse    = 1 << 20
)

// Provider implements ai.Provider.
type Provider struct {
	// Key is the API key. Empty means $ANTHROPIC_API_KEY.
	Key string
	// Model is the model ID. Empty means $SNJO_ANTHROPIC_MODEL, then DefaultModel.
	Model string
	// BaseURL overrides the API host. Empty means $SNJO_ANTHROPIC_BASE_URL, then the
	// public API. ANTHROPIC_BASE_URL is deliberately not honoured, so that the key
	// cannot be redirected to another host by an unrelated environment setting.
	BaseURL string
	// HTTP is the client to use; nil means one with a 60 s timeout.
	HTTP *http.Client
	// MaxTokens bounds the answer; zero means 1024.
	MaxTokens int

	mu sync.Mutex
	// autoChoice is set once a model has refused a forced tool call; later requests
	// then ask for the tool in the instructions instead.
	autoChoice bool
}

var _ ai.Provider = (*Provider)(nil)

// ID implements ai.Provider.
func (p *Provider) ID() string { return "anthropic" }

func (p *Provider) key() string {
	if p.Key != "" {
		return p.Key
	}
	return strings.TrimSpace(os.Getenv("ANTHROPIC_API_KEY"))
}

func (p *Provider) model() string {
	switch {
	case p.Model != "":
		return p.Model
	case os.Getenv("SNJO_ANTHROPIC_MODEL") != "":
		return os.Getenv("SNJO_ANTHROPIC_MODEL")
	default:
		return DefaultModel
	}
}

func (p *Provider) baseURL() string {
	switch {
	case p.BaseURL != "":
		return strings.TrimRight(p.BaseURL, "/")
	case os.Getenv("SNJO_ANTHROPIC_BASE_URL") != "":
		return strings.TrimRight(os.Getenv("SNJO_ANTHROPIC_BASE_URL"), "/")
	default:
		return defaultBaseURL
	}
}

func (p *Provider) client() *http.Client {
	if p.HTTP != nil {
		return p.HTTP
	}
	return &http.Client{Timeout: 60 * time.Second}
}

// Health reports whether a key is configured. It makes no network call.
func (p *Provider) Health(context.Context) (ai.Health, error) {
	if p.key() == "" {
		return ai.Health{Available: false, Reason: "ANTHROPIC_API_KEY is not set", Variant: p.model()}, nil
	}
	return ai.Health{Available: true, Variant: p.model()}, nil
}

type request struct {
	Model      string         `json:"model"`
	MaxTokens  int            `json:"max_tokens"`
	System     string         `json:"system,omitempty"`
	Messages   []message      `json:"messages"`
	Tools      []tool         `json:"tools"`
	ToolChoice map[string]any `json:"tool_choice"`
}

type message struct {
	Role    string `json:"role"`
	Content string `json:"content"`
}

type tool struct {
	Name        string          `json:"name"`
	Description string          `json:"description"`
	InputSchema json.RawMessage `json:"input_schema"`
}

type response struct {
	Content []struct {
		Type  string          `json:"type"`
		Input json.RawMessage `json:"input"`
	} `json:"content"`
	Error *struct {
		Type    string `json:"type"`
		Message string `json:"message"`
	} `json:"error"`
}

// forcedToolRefused reports an API refusal of tool_choice "tool" for this model.
func forcedToolRefused(err error) bool {
	var ae *ai.Error
	return errors.As(err, &ae) && ae.Code == http.StatusBadRequest && strings.Contains(ae.Detail, "tool_choice")
}

// Generate implements ai.Provider.
func (p *Provider) Generate(ctx context.Context, req ai.Request) (ai.Response, error) {
	p.mu.Lock()
	auto := p.autoChoice
	p.mu.Unlock()
	res, err := p.generate(ctx, req, auto)
	if err != nil && !auto && forcedToolRefused(err) {
		p.mu.Lock()
		p.autoChoice = true
		p.mu.Unlock()
		return p.generate(ctx, req, true)
	}
	return res, err
}

func (p *Provider) generate(ctx context.Context, req ai.Request, auto bool) (ai.Response, error) {
	key := p.key()
	if key == "" {
		return ai.Response{}, &ai.Error{Code: 401, Message: "no API key", Detail: "ANTHROPIC_API_KEY is not set"}
	}
	max := p.MaxTokens
	if max == 0 {
		max = 1024
	}
	body, err := json.Marshal(request{
		Model:     p.model(),
		MaxTokens: max,
		System:    system(req.Instructions, auto),
		Messages:  []message{{Role: "user", Content: req.Prompt}},
		Tools: []tool{{
			Name:        toolName,
			Description: "Give the answer in the required shape.",
			InputSchema: req.Schema,
		}},
		ToolChoice: toolChoice(auto),
	})
	if err != nil {
		return ai.Response{}, &ai.Error{Code: 400, Message: "bad request", Detail: err.Error()}
	}
	httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, p.baseURL()+"/v1/messages", bytes.NewReader(body))
	if err != nil {
		return ai.Response{}, &ai.Error{Code: 0, Message: "bad request", Detail: err.Error()}
	}
	httpReq.Header.Set("content-type", "application/json")
	httpReq.Header.Set("anthropic-version", apiVersion)
	httpReq.Header.Set("x-api-key", key)

	started := time.Now()
	res, err := p.client().Do(httpReq)
	if err != nil {
		// The transport error text can carry the URL but never headers; the key is not in it.
		return ai.Response{}, &ai.Error{Code: 0, Message: "request failed", Detail: scrub(err.Error(), key)}
	}
	defer res.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(res.Body, maxResponse))
	if err != nil {
		return ai.Response{}, &ai.Error{Code: res.StatusCode, Message: "reading the reply failed", Detail: err.Error()}
	}
	var out response
	_ = json.Unmarshal(raw, &out)
	if res.StatusCode != http.StatusOK {
		msg := "http " + fmt.Sprint(res.StatusCode)
		detail := ""
		if out.Error != nil {
			msg = out.Error.Type
			detail = scrub(out.Error.Message, key)
		}
		if res.StatusCode == http.StatusBadRequest && strings.Contains(strings.ToLower(detail), "too long") {
			// The engine reacts to this by pruning harder.
			detail = "exceededContextWindowSize: " + detail
		}
		return ai.Response{}, &ai.Error{Code: res.StatusCode, Message: msg, Detail: detail}
	}
	for _, c := range out.Content {
		if c.Type == "tool_use" && len(c.Input) > 0 {
			return ai.Response{Content: c.Input, ElapsedMs: int(time.Since(started) / time.Millisecond)}, nil
		}
	}
	return ai.Response{}, &ai.Error{Code: res.StatusCode, Message: "no structured answer in the reply"}
}

// toolChoice forces the answer tool, or leaves the choice to the model for models that
// do not accept a forced tool call.
func toolChoice(auto bool) map[string]any {
	if auto {
		return map[string]any{"type": "auto"}
	}
	return map[string]any{"type": "tool", "name": toolName}
}

func system(instructions string, auto bool) string {
	if !auto {
		return instructions
	}
	return strings.TrimSpace(instructions + "\n\nAnswer only by calling the \"" + toolName + "\" tool, once.")
}

// scrub removes the key from text that may be shown to a user or written to a report.
func scrub(s, key string) string {
	if key == "" {
		return s
	}
	return strings.ReplaceAll(s, key, "[key]")
}
