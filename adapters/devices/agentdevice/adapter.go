// Package agentdevice drives iOS simulators through the agent-device CLI
// (https://github.com/callstack/agent-device, MIT).
//
// The adapter spawns the tool with --json and never builds shell strings:
// every argument is passed as a separate argv element.
package agentdevice

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/dil-eight/snjo/runtime/device"
)

// Runner executes the agent-device binary. It exists so tests can replace the process.
type Runner interface {
	// Run executes the tool with the given arguments and returns its stdout.
	// On a non-zero exit it still returns whatever stdout was produced, together
	// with the error, because agent-device reports failures as JSON on stdout.
	Run(ctx context.Context, args []string, stdin []byte) ([]byte, error)
}

// ExecRunner runs the real binary.
type ExecRunner struct {
	// Bin is the path to agent-device. Empty means $SNJO_AGENT_DEVICE, then "agent-device" on PATH.
	Bin string
}

func (r ExecRunner) bin() string {
	if r.Bin != "" {
		return r.Bin
	}
	if v := os.Getenv("SNJO_AGENT_DEVICE"); v != "" {
		return v
	}
	return "agent-device"
}

// Run implements Runner. Telemetry-like behaviour of the tool is switched off
// (the update check and the generic DO_NOT_TRACK convention).
func (r ExecRunner) Run(ctx context.Context, args []string, stdin []byte) ([]byte, error) {
	cmd := exec.CommandContext(ctx, r.bin(), args...)
	cmd.Env = append(os.Environ(),
		"AGENT_DEVICE_NO_UPDATE_NOTIFIER=1",
		"DO_NOT_TRACK=1",
	)
	if stdin != nil {
		cmd.Stdin = bytes.NewReader(stdin)
	}
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	err := cmd.Run()
	if err != nil && stdout.Len() == 0 && stderr.Len() > 0 {
		err = fmt.Errorf("%w: %s", err, bytes.TrimSpace(stderr.Bytes()))
	}
	return stdout.Bytes(), err
}

// Adapter lists devices and creates controllers.
type Adapter struct {
	runner Runner
}

// New returns an adapter that uses the given runner.
func New(r Runner) *Adapter { return &Adapter{runner: r} }

// ListDevices returns every device agent-device can see.
func (a *Adapter) ListDevices(ctx context.Context) ([]device.Info, error) {
	return listDevices(ctx, a.runner)
}

// Runner returns the process runner the adapter uses.
func (a *Adapter) Runner() Runner { return a.runner }

// Controller returns a controller bound to one device.
func (a *Adapter) Controller(deviceID string) device.Controller {
	return NewController(a.runner, deviceID)
}

type envelope struct {
	Success bool            `json:"success"`
	Data    json.RawMessage `json:"data"`
	Error   *struct {
		Code    string `json:"code"`
		Message string `json:"message"`
		Hint    string `json:"hint"`
	} `json:"error"`
}

// call runs the tool and decodes the {success, data, error} envelope.
func call(ctx context.Context, r Runner, args []string, stdin []byte) (json.RawMessage, error) {
	out, runErr := r.Run(ctx, args, stdin)
	var env envelope
	if jsonErr := json.Unmarshal(out, &env); jsonErr != nil {
		if runErr != nil {
			return nil, fmt.Errorf("agent-device %s: %w", args[0], runErr)
		}
		return nil, fmt.Errorf("agent-device %s: unreadable output: %w", args[0], jsonErr)
	}
	if !env.Success {
		if env.Error != nil {
			return nil, &device.ToolError{Code: env.Error.Code, Message: env.Error.Message, Hint: env.Error.Hint}
		}
		if runErr != nil {
			return nil, fmt.Errorf("agent-device %s: %w", args[0], runErr)
		}
		return nil, fmt.Errorf("agent-device %s: failed without an error object", args[0])
	}
	return env.Data, nil
}

func listDevices(ctx context.Context, r Runner) ([]device.Info, error) {
	data, err := call(ctx, r, []string{"devices", "--json"}, nil)
	if err != nil {
		return nil, err
	}
	var payload struct {
		Devices []struct {
			ID        string `json:"id"`
			Name      string `json:"name"`
			Platform  string `json:"platform"`
			Kind      string `json:"kind"`
			OSVersion string `json:"osVersion"`
			Booted    bool   `json:"booted"`
		} `json:"devices"`
	}
	if err := json.Unmarshal(data, &payload); err != nil {
		return nil, fmt.Errorf("agent-device devices: %w", err)
	}
	out := make([]device.Info, 0, len(payload.Devices))
	for _, d := range payload.Devices {
		out = append(out, device.Info{
			ID: d.ID, Name: d.Name, Platform: d.Platform, Kind: d.Kind,
			OSVersion: d.OSVersion, Booted: d.Booted,
		})
	}
	return out, nil
}

// Controller drives one iOS simulator. It implements device.Controller.
type Controller struct {
	runner   Runner
	deviceID string

	// SettlePolls is how many extra snapshots Observe may take while the tree is
	// still changing (a freshly launched app keeps rendering for a moment).
	// Zero disables waiting.
	SettlePolls int
	// SettleInterval is the pause between those snapshots.
	SettleInterval time.Duration
}

// NewController returns a controller for the given simulator UDID.
func NewController(r Runner, deviceID string) *Controller {
	return &Controller{runner: r, deviceID: deviceID}
}

var _ device.Controller = (*Controller)(nil)

// ID returns the simulator UDID.
func (c *Controller) ID() string { return c.deviceID }

func (c *Controller) session() string { return "snjo-" + c.deviceID }

// Connect checks that the device is visible to the tool.
func (c *Controller) Connect(ctx context.Context) error {
	devs, err := listDevices(ctx, c.runner)
	if err != nil {
		return err
	}
	for _, d := range devs {
		if d.ID == c.deviceID {
			return nil
		}
	}
	return fmt.Errorf("device %q not found", c.deviceID)
}

// Disconnect ends the tool session. A session that is already gone is not an error.
func (c *Controller) Disconnect(ctx context.Context) error {
	_, err := call(ctx, c.runner, []string{"close", "--session", c.session(), "--json"}, nil)
	var te *device.ToolError
	if errors.As(err, &te) && te.Code == "SESSION_NOT_FOUND" {
		return nil
	}
	return err
}

type snapshotPayload struct {
	Nodes []struct {
		Ref                string `json:"ref"`
		Kind               string `json:"kind"`
		Label              string `json:"label"`
		Value              any    `json:"value"`
		Identifier         string `json:"identifier"`
		Enabled            *bool  `json:"enabled"`
		Hittable           bool   `json:"hittable"`
		HiddenContentBelow bool   `json:"hiddenContentBelow"`
		Selected           bool   `json:"selected"`
		Depth              int    `json:"depth"`
		Rect               struct {
			X      float64 `json:"x"`
			Y      float64 `json:"y"`
			Width  float64 `json:"width"`
			Height float64 `json:"height"`
		} `json:"rect"`
	} `json:"nodes"`
	Truncated   bool   `json:"truncated"`
	AppName     string `json:"appName"`
	AppBundleID string `json:"appBundleId"`
	Viewport    struct {
		Width  float64 `json:"width"`
		Height float64 `json:"height"`
	} `json:"viewport"`
	QualityNotes []struct {
		Code string `json:"code"`
	} `json:"snapshotQualityNotes"`
}

// Observe returns the interactive accessibility tree of the session's app.
// With SettlePolls > 0 it re-reads the tree until two consecutive reads agree.
func (c *Controller) Observe(ctx context.Context) (device.Observation, error) {
	obs, err := c.observeOnce(ctx)
	for i := 0; err == nil && i < c.SettlePolls; i++ {
		select {
		case <-ctx.Done():
			return device.Observation{}, ctx.Err()
		case <-time.After(c.SettleInterval):
		}
		next, nerr := c.observeOnce(ctx)
		if nerr != nil {
			return device.Observation{}, nerr
		}
		stable := signature(next) == signature(obs)
		obs = next
		if stable {
			break
		}
	}
	return obs, err
}

// signature identifies a tree by what is on screen, ignoring refs' generation.
func signature(o device.Observation) string {
	var b strings.Builder
	for _, e := range o.Elements {
		fmt.Fprintf(&b, "%s|%s|%s|%.0f,%.0f;", e.Kind, e.Label, e.Value, e.Rect.X, e.Rect.Y)
	}
	return b.String()
}

func (c *Controller) observeOnce(ctx context.Context) (device.Observation, error) {
	data, err := call(ctx, c.runner, []string{"snapshot", "-i", "--json", "--session", c.session()}, nil)
	if err != nil {
		return device.Observation{}, err
	}
	var p snapshotPayload
	if err := json.Unmarshal(data, &p); err != nil {
		return device.Observation{}, fmt.Errorf("agent-device snapshot: %w", err)
	}
	obs := device.Observation{
		AppID: p.AppBundleID, AppName: p.AppName, Truncated: p.Truncated,
		ViewportWidth: p.Viewport.Width, ViewportHeight: p.Viewport.Height,
		Elements: make([]device.Element, 0, len(p.Nodes)),
	}
	for _, n := range p.Nodes {
		el := device.Element{
			Ref: "@" + n.Ref, Kind: n.Kind, Label: n.Label, Identifier: n.Identifier,
			Enabled: n.Enabled == nil || *n.Enabled, Hittable: n.Hittable,
			HiddenContentBelow: n.HiddenContentBelow, Selected: n.Selected, Depth: n.Depth,
			Rect: device.Rect{X: n.Rect.X, Y: n.Rect.Y, Width: n.Rect.Width, Height: n.Rect.Height},
		}
		switch v := n.Value.(type) {
		case nil:
		case string:
			el.Value = v
		default:
			el.Value = fmt.Sprint(v)
		}
		obs.Elements = append(obs.Elements, el)
	}
	for _, q := range p.QualityNotes {
		obs.Notes = append(obs.Notes, q.Code)
	}
	return obs, nil
}

// refPattern accepts what agent-device prints: @e12 or a generation-pinned @e12-s4.
var refPattern = regexp.MustCompile(`^@e[0-9]+(-s[0-9]+)?$`)

// Execute runs one action. Arguments are validated before the tool is invoked.
func (c *Controller) Execute(ctx context.Context, a device.Action) (device.ActionResult, error) {
	var args []string
	switch a.Kind {
	case device.ActionLaunch:
		if a.App == "" {
			return device.ActionResult{}, errors.New("launch requires an app")
		}
		args = []string{"open", a.App, "--platform", "ios", "--udid", c.deviceID, "--foreground"}
		if a.Relaunch {
			args = append(args, "--relaunch")
		}
		if a.MetroHost != "" {
			args = append(args, "--metro-host", a.MetroHost)
		}
		if a.MetroPort != 0 {
			args = append(args, "--metro-port", strconv.Itoa(a.MetroPort))
		}
	case device.ActionStop:
		args = []string{"close"}
	case device.ActionTap:
		if !refPattern.MatchString(a.Ref) {
			return device.ActionResult{}, fmt.Errorf("tap: invalid element ref %q", a.Ref)
		}
		args = []string{"press", a.Ref, "--settle"}
	case device.ActionType:
		if !refPattern.MatchString(a.Ref) {
			return device.ActionResult{}, fmt.Errorf("type: invalid element ref %q", a.Ref)
		}
		if err := checkTypedText(a.Text); err != nil {
			return device.ActionResult{}, err
		}
		args = []string{"fill", a.Ref, a.Text, "--settle"}
	case device.ActionBack:
		args = []string{"back", "--settle"}
	case device.ActionTapPoint:
		for _, v := range []int{a.X1, a.Y1} {
			if v < 0 || v > maxSwipeCoordinate {
				return device.ActionResult{}, fmt.Errorf("tap-point: coordinate %d is outside 0..%d", v, maxSwipeCoordinate)
			}
		}
		args = []string{"press", strconv.Itoa(a.X1), strconv.Itoa(a.Y1), "--settle"}
	case device.ActionSwipe:
		for _, v := range []int{a.X1, a.Y1, a.X2, a.Y2} {
			if v < 0 || v > maxSwipeCoordinate {
				return device.ActionResult{}, fmt.Errorf("swipe: coordinate %d is outside 0..%d", v, maxSwipeCoordinate)
			}
		}
		if a.X1 == a.X2 && a.Y1 == a.Y2 {
			return device.ActionResult{}, errors.New("swipe: the start and the end are the same point")
		}
		args = []string{"swipe", strconv.Itoa(a.X1), strconv.Itoa(a.Y1), strconv.Itoa(a.X2), strconv.Itoa(a.Y2), "--settle"}
	case device.ActionDismissOverlay:
		args = []string{"react-native", "dismiss-overlay"}
	case device.ActionScreenshot:
		if a.Path == "" {
			return device.ActionResult{}, errors.New("screenshot requires a path")
		}
		args = []string{"screenshot", a.Path}
	default:
		return device.ActionResult{}, fmt.Errorf("%w: %q", device.ErrUnsupportedAction, a.Kind)
	}
	args = append(args, "--session", c.session(), "--json")

	data, err := call(ctx, c.runner, args, nil)
	if err != nil {
		if a.Kind == device.ActionType {
			err = scrubToolError(err, a.Text)
		}
		return device.ActionResult{}, err
	}
	if a.Kind == device.ActionType {
		// The tool's own message may repeat the text; say only how much was typed.
		return device.ActionResult{OK: true, Summary: fmt.Sprintf("typed %d characters into %s", utf8.RuneCountInString(a.Text), a.Ref)}, nil
	}
	var payload struct {
		Message string `json:"message"`
		Path    string `json:"path"`
	}
	_ = json.Unmarshal(data, &payload) // the payload is informational; a different shape is not an error
	res := device.ActionResult{OK: true, Summary: payload.Message, Path: payload.Path}
	if a.Kind == device.ActionScreenshot && res.Path == "" {
		res.Path = a.Path
	}
	return res, nil
}

// maxSwipeCoordinate bounds a swipe point; no screen is larger.
const maxSwipeCoordinate = 10000

// maxTypedText bounds what one type action may write.
const maxTypedText = 256

// checkTypedText rejects text that cannot be passed safely as one argument.
// The message never contains the text itself: it can be a password.
func checkTypedText(s string) error {
	if s == "" {
		return errors.New("type: text is empty")
	}
	if len(s) > maxTypedText {
		return fmt.Errorf("type: text is longer than %d bytes", maxTypedText)
	}
	for _, r := range s {
		if r < 0x20 || r == 0x7f {
			return errors.New("type: text contains a control character")
		}
	}
	return nil
}

// scrubToolError removes the typed text from a tool error before it travels on.
func scrubToolError(err error, text string) error {
	var te *device.ToolError
	if errors.As(err, &te) {
		return &device.ToolError{
			Code:    te.Code,
			Message: strings.ReplaceAll(te.Message, text, "***"),
			Hint:    strings.ReplaceAll(te.Hint, text, "***"),
		}
	}
	return errors.New(strings.ReplaceAll(err.Error(), text, "***"))
}
