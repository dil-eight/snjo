package server

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"testing"

	"github.com/creachadair/jrpc2"

	"github.com/dil-eight/snjo/runtime/ai"
	"github.com/dil-eight/snjo/runtime/device"
)

type fakeController struct {
	id        string
	connected bool
	actions   []device.Action
	execErr   error
}

func (f *fakeController) ID() string                       { return f.id }
func (f *fakeController) Connect(context.Context) error    { f.connected = true; return nil }
func (f *fakeController) Disconnect(context.Context) error { f.connected = false; return nil }
func (f *fakeController) Observe(context.Context) (device.Observation, error) {
	return device.Observation{AppID: "com.example", Elements: []device.Element{{Ref: "@e1", Kind: "button", Label: "Go", Enabled: true}}}, nil
}
func (f *fakeController) Execute(_ context.Context, a device.Action) (device.ActionResult, error) {
	f.actions = append(f.actions, a)
	if f.execErr != nil {
		return device.ActionResult{}, f.execErr
	}
	return device.ActionResult{OK: true, Summary: "done"}, nil
}

type fakeBackend struct {
	devices []device.Info
	ctrl    *fakeController
}

func (b *fakeBackend) ListDevices(context.Context) ([]device.Info, error) { return b.devices, nil }
func (b *fakeBackend) Controller(id string) device.Controller {
	b.ctrl.id = id
	return b.ctrl
}

// start wires a server and a client together over in-memory pipes.
func start(t *testing.T, b Backend) (*jrpc2.Client, func()) {
	t.Helper()
	sr, cw := io.Pipe() // client -> server
	cr, sw := io.Pipe() // server -> client
	srv := New(b, "test-runtime")
	done := make(chan error, 1)
	go func() { done <- srv.Serve(context.Background(), sr, sw) }()
	cli := jrpc2.NewClient(CappedLine(DefaultMaxLine)(cr, cw), nil)
	return cli, func() {
		cli.Close()
		if err := <-done; err != nil {
			t.Errorf("Serve returned %v", err)
		}
	}
}

func TestVersionAndDeviceList(t *testing.T) {
	b := &fakeBackend{ctrl: &fakeController{}, devices: []device.Info{{ID: "D1", Name: "iPhone 17", Platform: "ios", Booted: true}}}
	cli, stop := start(t, b)
	defer stop()
	ctx := context.Background()

	var v struct {
		Protocol int    `json:"protocol"`
		Runtime  string `json:"runtime"`
	}
	if err := cli.CallResult(ctx, "protocol.version", nil, &v); err != nil {
		t.Fatal(err)
	}
	if v.Protocol != ProtocolVersion || v.Runtime != "test-runtime" {
		t.Fatalf("version = %+v", v)
	}

	var l struct {
		Devices []device.Info `json:"devices"`
	}
	if err := cli.CallResult(ctx, "device.list", nil, &l); err != nil {
		t.Fatal(err)
	}
	if len(l.Devices) != 1 || l.Devices[0].ID != "D1" {
		t.Fatalf("devices = %+v", l.Devices)
	}
}

func TestObserveRequiresConnect(t *testing.T) {
	b := &fakeBackend{ctrl: &fakeController{}}
	cli, stop := start(t, b)
	defer stop()

	_, err := cli.Call(context.Background(), "device.observe", map[string]string{"deviceId": "D1"})
	var je *jrpc2.Error
	if !errors.As(err, &je) || je.Code != CodeNotConnected {
		t.Fatalf("err = %v, want code %d", err, CodeNotConnected)
	}
}

func TestConnectObserveExecuteDisconnect(t *testing.T) {
	ctrl := &fakeController{}
	cli, stop := start(t, &fakeBackend{ctrl: ctrl})
	defer stop()
	ctx := context.Background()

	if err := cli.CallResult(ctx, "device.connect", map[string]string{"deviceId": "D1"}, new(json.RawMessage)); err != nil {
		t.Fatal(err)
	}
	if !ctrl.connected {
		t.Fatal("controller was not connected")
	}

	var obs device.Observation
	if err := cli.CallResult(ctx, "device.observe", map[string]string{"deviceId": "D1"}, &obs); err != nil {
		t.Fatal(err)
	}
	if obs.AppID != "com.example" || len(obs.Elements) != 1 || obs.Elements[0].Ref != "@e1" {
		t.Fatalf("observation = %+v", obs)
	}

	var res device.ActionResult
	err := cli.CallResult(ctx, "device.execute", map[string]any{
		"deviceId": "D1", "action": map[string]any{"kind": "tap", "ref": "@e1"},
	}, &res)
	if err != nil || !res.OK {
		t.Fatalf("execute: %v %+v", err, res)
	}
	if len(ctrl.actions) != 1 || ctrl.actions[0].Kind != device.ActionTap || ctrl.actions[0].Ref != "@e1" {
		t.Fatalf("actions = %+v", ctrl.actions)
	}

	if err := cli.CallResult(ctx, "application.launch", map[string]any{
		"deviceId": "D1", "app": "com.example", "relaunch": true, "metroPort": 8081,
	}, &res); err != nil {
		t.Fatal(err)
	}
	last := ctrl.actions[len(ctrl.actions)-1]
	if last.Kind != device.ActionLaunch || last.App != "com.example" || !last.Relaunch || last.MetroPort != 8081 {
		t.Fatalf("launch action = %+v", last)
	}

	if err := cli.CallResult(ctx, "device.disconnect", map[string]string{"deviceId": "D1"}, new(json.RawMessage)); err != nil {
		t.Fatal(err)
	}
	if ctrl.connected {
		t.Fatal("controller was not disconnected")
	}
	if _, err := cli.Call(ctx, "device.observe", map[string]string{"deviceId": "D1"}); err == nil {
		t.Fatal("observe after disconnect must fail")
	}
}

func TestToolErrorsAreReportedWithTheirCode(t *testing.T) {
	ctrl := &fakeController{execErr: &device.ToolError{Code: "SESSION_NOT_FOUND", Message: "gone", Hint: "open first"}}
	cli, stop := start(t, &fakeBackend{ctrl: ctrl})
	defer stop()
	ctx := context.Background()
	_ = cli.CallResult(ctx, "device.connect", map[string]string{"deviceId": "D1"}, new(json.RawMessage))

	_, err := cli.Call(ctx, "device.execute", map[string]any{"deviceId": "D1", "action": map[string]any{"kind": "back"}})
	var je *jrpc2.Error
	if !errors.As(err, &je) || je.Code != CodeToolError {
		t.Fatalf("err = %v, want code %d", err, CodeToolError)
	}
	var data struct {
		ToolCode string `json:"toolCode"`
		Hint     string `json:"hint"`
	}
	if err := json.Unmarshal(je.Data, &data); err != nil || data.ToolCode != "SESSION_NOT_FOUND" || data.Hint != "open first" {
		t.Fatalf("data = %+v (%v)", data, err)
	}
}

func TestInvalidAndUnknown(t *testing.T) {
	cli, stop := start(t, &fakeBackend{ctrl: &fakeController{}})
	defer stop()
	ctx := context.Background()

	_, err := cli.Call(ctx, "device.connect", map[string]string{})
	var je *jrpc2.Error
	if !errors.As(err, &je) || je.Code != jrpc2.InvalidParams {
		t.Fatalf("missing deviceId: err = %v", err)
	}
	_, err = cli.Call(ctx, "nope.method", nil)
	if !errors.As(err, &je) || je.Code != jrpc2.MethodNotFound {
		t.Fatalf("unknown method: err = %v", err)
	}
	// The wire format must be plain JSON.
	var raw json.RawMessage
	if err := cli.CallResult(ctx, "protocol.version", nil, &raw); err != nil || !json.Valid(raw) {
		t.Fatalf("version raw = %s (%v)", raw, err)
	}
}

type fakeAI struct{ err error }

func (f fakeAI) ID() string { return "fake" }
func (f fakeAI) Health(context.Context) (ai.Health, error) {
	return ai.Health{Available: true, Variant: "Fake", ContextSize: 8192}, nil
}
func (f fakeAI) Generate(_ context.Context, r ai.Request) (ai.Response, error) {
	if f.err != nil {
		return ai.Response{}, f.err
	}
	return ai.Response{Content: json.RawMessage(`{"echo":"` + r.Prompt + `"}`), ElapsedMs: 3}, nil
}

func startAI(t *testing.T, p ai.Provider) (*jrpc2.Client, func()) {
	t.Helper()
	sr, cw := io.Pipe()
	cr, sw := io.Pipe()
	srv := New(&fakeBackend{ctrl: &fakeController{}}, "test-runtime").WithAI(p)
	done := make(chan error, 1)
	go func() { done <- srv.Serve(context.Background(), sr, sw) }()
	cli := jrpc2.NewClient(CappedLine(DefaultMaxLine)(cr, cw), nil)
	return cli, func() { cli.Close(); <-done }
}

func TestAIMethods(t *testing.T) {
	cli, stop := startAI(t, fakeAI{})
	defer stop()
	ctx := context.Background()

	var h ai.Health
	if err := cli.CallResult(ctx, "ai.provider.health", nil, &h); err != nil || !h.Available || h.ContextSize != 8192 {
		t.Fatalf("health = %+v, %v", h, err)
	}
	var res ai.Response
	err := cli.CallResult(ctx, "ai.generate", map[string]any{"prompt": "hi", "schema": map[string]any{"type": "object"}}, &res)
	if err != nil || string(res.Content) != `{"echo":"hi"}` || res.ElapsedMs != 3 {
		t.Fatalf("generate = %+v, %v", res, err)
	}
	_, err = cli.Call(ctx, "ai.generate", map[string]any{"prompt": "hi"})
	var je *jrpc2.Error
	if !errors.As(err, &je) || je.Code != jrpc2.InvalidParams {
		t.Fatalf("missing schema: %v", err)
	}
}

func TestAIProviderErrorsKeepDetail(t *testing.T) {
	cli, stop := startAI(t, fakeAI{err: &ai.Error{Code: -32010, Message: "model unavailable", Detail: "deviceNotEligible"}})
	defer stop()
	_, err := cli.Call(context.Background(), "ai.generate", map[string]any{"prompt": "x", "schema": map[string]any{"type": "object"}})
	var je *jrpc2.Error
	if !errors.As(err, &je) || je.Code != CodeProviderError {
		t.Fatalf("err = %v", err)
	}
	var d struct {
		ProviderCode int    `json:"providerCode"`
		Detail       string `json:"detail"`
	}
	if json.Unmarshal(je.Data, &d) != nil || d.ProviderCode != -32010 || d.Detail != "deviceNotEligible" {
		t.Fatalf("data = %s", je.Data)
	}
}

func TestAIMethodsAreAbsentWithoutProvider(t *testing.T) {
	cli, stop := start(t, &fakeBackend{ctrl: &fakeController{}})
	defer stop()
	_, err := cli.Call(context.Background(), "ai.provider.health", nil)
	var je *jrpc2.Error
	if !errors.As(err, &je) || je.Code != jrpc2.MethodNotFound {
		t.Fatalf("err = %v", err)
	}
}

// A client that writes its requests and closes the input must still get its replies.
func TestRepliesAreFlushedAfterInputCloses(t *testing.T) {
	sr, cw := io.Pipe()
	cr, sw := io.Pipe()
	srv := New(&fakeBackend{ctrl: &fakeController{}}, "test-runtime")
	done := make(chan error, 1)
	go func() { done <- srv.Serve(context.Background(), sr, sw) }()

	go func() {
		_, _ = cw.Write([]byte(`{"jsonrpc":"2.0","id":1,"method":"protocol.version"}` + "\n"))
		_, _ = cw.Write([]byte(`{"jsonrpc":"2.0","id":2,"method":"device.list"}` + "\n"))
		_ = cw.Close()
	}()
	got, err := io.ReadAll(cr)
	if err != nil {
		t.Fatal(err)
	}
	if n := bytes.Count(got, []byte("\n")); n != 2 {
		t.Fatalf("got %d replies, want 2:\n%s", n, got)
	}
	if err := <-done; err != nil {
		t.Fatalf("Serve: %v", err)
	}
}
