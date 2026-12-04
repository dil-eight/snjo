// Package ai defines the provider interface through which the runtime asks a
// language model for schema-constrained output.
package ai

import (
	"context"
	"encoding/json"
	"fmt"
)

// Health describes whether a provider can serve requests right now.
type Health struct {
	Available   bool   `json:"available"`
	Reason      string `json:"reason,omitempty"`
	Variant     string `json:"variant,omitempty"`
	ContextSize int    `json:"contextSize,omitempty"`
}

// Request asks for one structured completion.
type Request struct {
	Instructions string `json:"instructions,omitempty"`
	Prompt       string `json:"prompt"`
	// Schema is a JSON Schema subset: object, string (with enum), integer,
	// number, boolean and array.
	Schema json.RawMessage `json:"schema"`
}

// Response carries the model output, already shaped like the requested schema.
type Response struct {
	Content   json.RawMessage `json:"content"`
	ElapsedMs int             `json:"elapsedMs"`
}

// Provider is a source of structured completions.
type Provider interface {
	ID() string
	Health(ctx context.Context) (Health, error)
	Generate(ctx context.Context, req Request) (Response, error)
}

// Error is a failure reported by a provider.
type Error struct {
	Code    int
	Message string
	Detail  string
}

func (e *Error) Error() string {
	if e.Detail != "" {
		return fmt.Sprintf("ai: %s (%s)", e.Message, e.Detail)
	}
	return "ai: " + e.Message
}
