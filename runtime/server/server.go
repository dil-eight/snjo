// Package server exposes the runtime over the Snjo protocol: JSON-RPC 2.0,
// one JSON object per line, on a pair of byte streams (normally stdin and stdout).
package server

import (
	"context"
	"errors"
	"io"
	"sync"

	"github.com/creachadair/jrpc2"
	"github.com/creachadair/jrpc2/handler"

	"github.com/dil-eight/snjo/runtime/ai"
	"github.com/dil-eight/snjo/runtime/device"
)

// ProtocolVersion is the major version of the runtime protocol. A client must
// check it with protocol.version before making other calls.
const ProtocolVersion = 1

// Application-specific JSON-RPC error codes. They sit in the implementation-defined range.
const (
	// CodeToolError means the underlying automation tool reported a failure.
	// The error data carries {"toolCode", "hint"}.
	CodeToolError jrpc2.Code = -32000
	// CodeNotConnected means the device was not connected with device.connect.
	CodeNotConnected jrpc2.Code = -32001
	// CodeProviderError means the AI provider failed or is unavailable.
	CodeProviderError jrpc2.Code = -32002
)

// Backend provides devices to the server.
type Backend interface {
	ListDevices(ctx context.Context) ([]device.Info, error)
	Controller(deviceID string) device.Controller
}

// Server implements the protocol on top of a Backend.
type Server struct {
	backend Backend
	ai      ai.Provider
	version string
	maxLine int

	mu    sync.Mutex
	conns map[string]device.Controller
}

// New returns a server. runtimeVersion is reported by protocol.version.
func New(b Backend, runtimeVersion string) *Server {
	return &Server{backend: b, version: runtimeVersion, maxLine: DefaultMaxLine, conns: map[string]device.Controller{}}
}

// WithAI enables the ai.* methods using the given provider and returns the server.
func (s *Server) WithAI(p ai.Provider) *Server {
	s.ai = p
	return s
}

type deviceParams struct {
	DeviceID string `json:"deviceId"`
}

type executeParams struct {
	DeviceID string        `json:"deviceId"`
	Action   device.Action `json:"action"`
}

type launchParams struct {
	DeviceID  string `json:"deviceId"`
	App       string `json:"app"`
	Relaunch  bool   `json:"relaunch"`
	MetroHost string `json:"metroHost"`
	MetroPort int    `json:"metroPort"`
}

// Serve handles requests from r and writes responses to w until r reaches EOF
// or ctx is cancelled. All connected devices are disconnected on return.
// A clean EOF returns nil.
func (s *Server) Serve(ctx context.Context, r io.Reader, w io.WriteCloser) error {
	methods := handler.Map{
		"protocol.version":   handler.New(s.protocolVersion),
		"device.list":        handler.New(s.deviceList),
		"device.connect":     handler.New(s.deviceConnect),
		"device.disconnect":  handler.New(s.deviceDisconnect),
		"device.observe":     handler.New(s.deviceObserve),
		"device.execute":     handler.New(s.deviceExecute),
		"application.launch": handler.New(s.applicationLaunch),
	}
	if s.ai != nil {
		methods["ai.provider.health"] = handler.New(s.aiHealth)
		methods["ai.generate"] = handler.New(s.aiGenerate)
	}
	srv := jrpc2.NewServer(methods, nil).Start(drain(CappedLine(s.maxLine))(r, w))
	stopped := make(chan struct{})
	go func() {
		select {
		case <-ctx.Done():
			srv.Stop()
		case <-stopped:
		}
	}()
	err := srv.Wait()
	close(stopped)
	s.disconnectAll()
	if err == nil || errors.Is(err, io.EOF) || ctx.Err() != nil {
		return nil
	}
	return err
}

func (s *Server) protocolVersion(context.Context) (map[string]any, error) {
	return map[string]any{"protocol": ProtocolVersion, "runtime": s.version}, nil
}

func (s *Server) deviceList(ctx context.Context) (map[string]any, error) {
	devs, err := s.backend.ListDevices(ctx)
	if err != nil {
		return nil, toRPCError(err)
	}
	if devs == nil {
		devs = []device.Info{}
	}
	return map[string]any{"devices": devs}, nil
}

func (s *Server) deviceConnect(ctx context.Context, p deviceParams) (map[string]any, error) {
	if p.DeviceID == "" {
		return nil, jrpc2.Errorf(jrpc2.InvalidParams, "deviceId is required")
	}
	c := s.backend.Controller(p.DeviceID)
	if err := c.Connect(ctx); err != nil {
		return nil, toRPCError(err)
	}
	s.mu.Lock()
	s.conns[p.DeviceID] = c
	s.mu.Unlock()
	return map[string]any{"deviceId": p.DeviceID}, nil
}

func (s *Server) deviceDisconnect(ctx context.Context, p deviceParams) (map[string]any, error) {
	c, err := s.take(p.DeviceID)
	if err != nil {
		return nil, err
	}
	if err := c.Disconnect(ctx); err != nil {
		return nil, toRPCError(err)
	}
	return map[string]any{"deviceId": p.DeviceID}, nil
}

func (s *Server) deviceObserve(ctx context.Context, p deviceParams) (device.Observation, error) {
	c, err := s.get(p.DeviceID)
	if err != nil {
		return device.Observation{}, err
	}
	obs, err := c.Observe(ctx)
	if err != nil {
		return device.Observation{}, toRPCError(err)
	}
	return obs, nil
}

func (s *Server) deviceExecute(ctx context.Context, p executeParams) (device.ActionResult, error) {
	return s.execute(ctx, p.DeviceID, p.Action)
}

func (s *Server) applicationLaunch(ctx context.Context, p launchParams) (device.ActionResult, error) {
	return s.execute(ctx, p.DeviceID, device.Action{
		Kind: device.ActionLaunch, App: p.App, Relaunch: p.Relaunch,
		MetroHost: p.MetroHost, MetroPort: p.MetroPort,
	})
}

func (s *Server) execute(ctx context.Context, deviceID string, a device.Action) (device.ActionResult, error) {
	c, err := s.get(deviceID)
	if err != nil {
		return device.ActionResult{}, err
	}
	res, err := c.Execute(ctx, a)
	if err != nil {
		return device.ActionResult{}, toRPCError(err)
	}
	return res, nil
}

func (s *Server) get(id string) (device.Controller, error) {
	if id == "" {
		return nil, jrpc2.Errorf(jrpc2.InvalidParams, "deviceId is required")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	c, ok := s.conns[id]
	if !ok {
		return nil, jrpc2.Errorf(CodeNotConnected, "device %q is not connected; call device.connect first", id)
	}
	return c, nil
}

func (s *Server) take(id string) (device.Controller, error) {
	c, err := s.get(id)
	if err != nil {
		return nil, err
	}
	s.mu.Lock()
	delete(s.conns, id)
	s.mu.Unlock()
	return c, nil
}

func (s *Server) disconnectAll() {
	s.mu.Lock()
	conns := s.conns
	s.conns = map[string]device.Controller{}
	s.mu.Unlock()
	for _, c := range conns {
		_ = c.Disconnect(context.Background())
	}
}

// toRPCError turns a device error into a JSON-RPC error with a stable code.
func toRPCError(err error) error {
	var te *device.ToolError
	switch {
	case errors.As(err, &te):
		return jrpc2.Errorf(CodeToolError, "%s", te.Message).WithData(map[string]string{"toolCode": te.Code, "hint": te.Hint})
	case errors.Is(err, device.ErrUnsupportedAction):
		return jrpc2.Errorf(jrpc2.InvalidParams, "%s", err.Error())
	default:
		return err
	}
}

func (s *Server) aiHealth(ctx context.Context) (ai.Health, error) {
	h, err := s.ai.Health(ctx)
	if err != nil {
		return ai.Health{}, toAIError(err)
	}
	return h, nil
}

func (s *Server) aiGenerate(ctx context.Context, req ai.Request) (ai.Response, error) {
	if req.Prompt == "" || len(req.Schema) == 0 {
		return ai.Response{}, jrpc2.Errorf(jrpc2.InvalidParams, "prompt and schema are required")
	}
	res, err := s.ai.Generate(ctx, req)
	if err != nil {
		return ai.Response{}, toAIError(err)
	}
	return res, nil
}

// toAIError maps a provider failure to CodeProviderError, keeping the provider's code and detail.
func toAIError(err error) error {
	var ae *ai.Error
	if errors.As(err, &ae) {
		return jrpc2.Errorf(CodeProviderError, "%s", ae.Message).WithData(map[string]any{"providerCode": ae.Code, "detail": ae.Detail})
	}
	return jrpc2.Errorf(CodeProviderError, "%s", err.Error())
}
