// Package device defines the platform-independent contract between the Snjo
// runtime and the tools that drive a device or simulator.
package device

import (
	"context"
	"errors"
	"fmt"
)

// Info describes a device or simulator the host can see.
type Info struct {
	ID        string `json:"id"`
	Name      string `json:"name"`
	Platform  string `json:"platform"` // "ios", "android", "macos", "web"
	Kind      string `json:"kind"`     // "simulator", "emulator", "device"
	OSVersion string `json:"osVersion,omitempty"`
	Booted    bool   `json:"booted"`
}

// Rect is a frame in screen points.
type Rect struct {
	X      float64 `json:"x"`
	Y      float64 `json:"y"`
	Width  float64 `json:"width"`
	Height float64 `json:"height"`
}

// Element is one node of the accessibility tree.
//
// Ref is only valid for the observation that produced it; the next
// observation may reuse or change refs.
type Element struct {
	Ref                string `json:"ref"`
	Kind               string `json:"kind"` // normalized role, e.g. "button", "cell", "text-field"
	Label              string `json:"label,omitempty"`
	Value              string `json:"value,omitempty"`
	Identifier         string `json:"identifier,omitempty"`
	Enabled            bool   `json:"enabled"`
	Hittable           bool   `json:"hittable"`
	HiddenContentBelow bool   `json:"hiddenContentBelow,omitempty"`
	// Selected is true for the current choice of its group: a tab, a segment, a card.
	Selected bool `json:"selected,omitempty"`
	Rect     Rect `json:"rect"`
	Depth    int  `json:"depth"`
}

// Observation is a snapshot of what the app currently shows.
type Observation struct {
	AppID          string    `json:"appId"`
	AppName        string    `json:"appName,omitempty"`
	Elements       []Element `json:"elements"`
	ViewportWidth  float64   `json:"viewportWidth,omitempty"`
	ViewportHeight float64   `json:"viewportHeight,omitempty"`
	Truncated      bool      `json:"truncated,omitempty"`
	// Notes carries quality hints from the underlying tool, for example that
	// elements were clipped to the visible area.
	Notes []string `json:"notes,omitempty"`
}

// ActionKind enumerates the actions a controller can execute.
type ActionKind string

const (
	ActionLaunch ActionKind = "launch"
	ActionStop   ActionKind = "stop"
	ActionTap    ActionKind = "tap"
	ActionBack   ActionKind = "back"
	// ActionTapPoint taps the screen at (X1, Y1), in screen points: for an element
	// whose centre another element covers while a part of it is free.
	ActionTapPoint ActionKind = "tap-point"
	// ActionSwipe drags a finger from (X1, Y1) to (X2, Y2), in screen points.
	ActionSwipe ActionKind = "swipe"
	// ActionType replaces the text of an input field.
	ActionType       ActionKind = "type"
	ActionScreenshot ActionKind = "screenshot"
	// ActionDismissOverlay closes a development overlay (for example the React Native warning banner).
	ActionDismissOverlay ActionKind = "dismiss-overlay"
)

// Action is a single request to a device. Which fields are used depends on Kind.
type Action struct {
	Kind ActionKind `json:"kind"`

	// App is the application identifier for launch.
	App string `json:"app,omitempty"`
	// Relaunch terminates the app first when launching.
	Relaunch bool `json:"relaunch,omitempty"`
	// MetroHost and MetroPort point a React Native / Expo development build at
	// its bundler.
	MetroHost string `json:"metroHost,omitempty"`
	MetroPort int    `json:"metroPort,omitempty"`

	// Ref is the element reference from the latest observation, for tap and type.
	Ref string `json:"ref,omitempty"`

	// Text is what type writes into the field. It may be a secret (a test
	// password): it is never echoed in results or errors.
	Text string `json:"text,omitempty"`

	// Path is where a screenshot is written.
	Path string `json:"path,omitempty"`

	// X1, Y1, X2, Y2 are the start and end points of a swipe, in screen points;
	// X1, Y1 alone are the point of a tap-point.
	// An absent coordinate is zero, which is a valid one.
	X1 int `json:"x1,omitempty"`
	Y1 int `json:"y1,omitempty"`
	X2 int `json:"x2,omitempty"`
	Y2 int `json:"y2,omitempty"`
}

// ActionResult reports what an executed action did.
type ActionResult struct {
	OK bool `json:"ok"`
	// Summary is a short human-readable description from the underlying tool,
	// for example the diff after a tap.
	Summary string `json:"summary,omitempty"`
	// Path is the artifact written by the action, if any.
	Path string `json:"path,omitempty"`
}

// Controller drives one device. It mirrors DeviceController in the
// specification (section 8.1).
type Controller interface {
	ID() string
	Connect(ctx context.Context) error
	Observe(ctx context.Context) (Observation, error)
	Execute(ctx context.Context, action Action) (ActionResult, error)
	Disconnect(ctx context.Context) error
}

// ErrUnsupportedAction is returned for an action kind the controller does not implement.
var ErrUnsupportedAction = errors.New("unsupported action")

// ToolError is a failure reported by the underlying automation tool.
type ToolError struct {
	Code    string
	Message string
	Hint    string
}

func (e *ToolError) Error() string {
	if e.Hint != "" {
		return fmt.Sprintf("%s: %s (hint: %s)", e.Code, e.Message, e.Hint)
	}
	return fmt.Sprintf("%s: %s", e.Code, e.Message)
}
