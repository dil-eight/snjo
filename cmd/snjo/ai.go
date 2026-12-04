package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"strings"

	"github.com/dil-eight/snjo/adapters/ai/applebridge"
	"github.com/dil-eight/snjo/runtime/ai"
	"github.com/dil-eight/snjo/runtime/device"
)

// aiCommand implements `snjo ai health` and `snjo ai suggest`.
func aiCommand(ctx context.Context, args []string, out io.Writer) error {
	if len(args) == 0 {
		return errors.New("usage: snjo ai <health|suggest> [flags]")
	}
	p := &applebridge.Provider{}
	defer p.Close()
	switch args[0] {
	case "health":
		h, err := p.Health(ctx)
		if err != nil {
			return err
		}
		return json.NewEncoder(out).Encode(h)
	case "suggest":
		return aiSuggest(ctx, p, args[1:], out)
	default:
		return fmt.Errorf("unknown ai command %q", args[0])
	}
}

// suggestSchema is the shape of the model's answer for `snjo ai suggest`.
const suggestSchema = `{"type":"object","properties":{
 "action":{"type":"string","enum":["tap","back","done"]},
 "ref":{"type":"string","description":"element ref such as @e5; empty for back or done"},
 "reason":{"type":"string","description":"one short sentence"}},
 "required":["action","ref","reason"]}`

// aiSuggest asks the model for one next step towards a goal. It is a single-shot
// smoke test of the model path, not an agent loop.
func aiSuggest(ctx context.Context, p ai.Provider, args []string, out io.Writer) error {
	fs := flag.NewFlagSet("ai suggest", flag.ContinueOnError)
	goal := fs.String("goal", "", "what the tester wants to achieve")
	file := fs.String("observation", "", "observation JSON from `snjo observe --json` (default: stdin)")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if *goal == "" {
		return errors.New("--goal is required")
	}
	var r io.Reader = os.Stdin
	if *file != "" {
		f, err := os.Open(*file)
		if err != nil {
			return err
		}
		defer f.Close()
		r = f
	}
	var obs device.Observation
	if err := json.NewDecoder(r).Decode(&obs); err != nil {
		return fmt.Errorf("read observation: %w", err)
	}
	res, err := p.Generate(ctx, ai.Request{
		Instructions: "You operate a mobile app on behalf of a tester. Choose exactly one next step. Use only refs that appear in the element list.",
		Prompt:       "Goal: " + *goal + "\n\nScreen elements:\n" + renderText(obs),
		Schema:       json.RawMessage(suggestSchema),
	})
	if err != nil {
		return err
	}
	var s struct {
		Action string `json:"action"`
		Ref    string `json:"ref"`
		Reason string `json:"reason"`
	}
	if err := json.Unmarshal(res.Content, &s); err != nil {
		return err
	}
	known := s.Ref == ""
	for _, e := range obs.Elements {
		if e.Ref == s.Ref {
			known = true
		}
	}
	fmt.Fprintf(out, "%s %s — %s (%d ms)\n", s.Action, s.Ref, strings.TrimSpace(s.Reason), res.ElapsedMs)
	if !known {
		return fmt.Errorf("the model chose %q, which is not on the screen", s.Ref)
	}
	return nil
}
