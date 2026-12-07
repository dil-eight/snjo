package agentdevice

import (
	"context"
	"errors"
	"fmt"
	"os"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/dil-eight/snjo/runtime/device"
)

// fakeRunner records the arguments it was called with and replays a canned reply.
type fakeRunner struct {
	calls  [][]string
	stdout []byte
	err    error
}

func (f *fakeRunner) Run(_ context.Context, args []string, _ []byte) ([]byte, error) {
	f.calls = append(f.calls, args)
	return f.stdout, f.err
}

func fixture(t *testing.T, name string) []byte {
	t.Helper()
	b, err := os.ReadFile("testdata/" + name)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func TestListDevicesParsesRealOutput(t *testing.T) {
	r := &fakeRunner{stdout: fixture(t, "devices.json")}
	a := New(r)

	got, err := a.ListDevices(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{"devices", "--json"}; !reflect.DeepEqual(r.calls[0], want) {
		t.Fatalf("args = %v, want %v", r.calls[0], want)
	}
	if len(got) != 3 {
		t.Fatalf("got %d devices, want 3", len(got))
	}
	first := got[0]
	if first.Name != "iPhone 17" || first.Platform != "ios" || first.Kind != "simulator" ||
		first.OSVersion != "26.5" || !first.Booted {
		t.Fatalf("unexpected first device: %+v", first)
	}
	if got[2].Platform != "macos" || got[2].OSVersion != "" {
		t.Fatalf("unexpected macOS entry: %+v", got[2])
	}
}

func TestObserveParsesRealSnapshot(t *testing.T) {
	r := &fakeRunner{stdout: fixture(t, "snapshot-settings.json")}
	c := NewController(r, "UDID-1")

	obs, err := c.Observe(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"snapshot", "-i", "--json", "--session", "snjo-UDID-1"}
	if !reflect.DeepEqual(r.calls[0], want) {
		t.Fatalf("args = %v, want %v", r.calls[0], want)
	}
	if obs.AppID != "com.apple.Preferences" || obs.AppName != "Settings" {
		t.Fatalf("app = %q / %q", obs.AppID, obs.AppName)
	}
	if len(obs.Elements) != 18 {
		t.Fatalf("got %d elements, want 18", len(obs.Elements))
	}
	if obs.ViewportWidth != 402 || obs.ViewportHeight != 874 {
		t.Fatalf("viewport = %vx%v", obs.ViewportWidth, obs.ViewportHeight)
	}

	byRef := map[string]device.Element{}
	for _, e := range obs.Elements {
		byRef[e.Ref] = e
	}
	general := byRef["@e7"]
	if general.Kind != "cell" || general.Label != "General" ||
		general.Identifier != "com.apple.settings.general" || !general.Hittable || !general.Enabled {
		t.Fatalf("e7 = %+v", general)
	}
	if !byRef["@e3"].HiddenContentBelow {
		t.Fatalf("@e3 should report hidden content below: %+v", byRef["@e3"])
	}
	if general.Rect.Width != 370 || general.Rect.X != 16 {
		t.Fatalf("@e7 rect = %+v", general.Rect)
	}
	if len(obs.Notes) == 0 {
		t.Fatal("expected the clipping quality note to be carried over")
	}
}

func TestToolErrorsKeepCodeAndHint(t *testing.T) {
	r := &fakeRunner{stdout: fixture(t, "error-session-not-found.json"), err: errors.New("exit status 1")}
	c := NewController(r, "UDID-1")

	_, err := c.Observe(context.Background())
	var te *device.ToolError
	if !errors.As(err, &te) {
		t.Fatalf("err = %v, want *device.ToolError", err)
	}
	if te.Code != "SESSION_NOT_FOUND" || te.Hint == "" {
		t.Fatalf("tool error = %+v", te)
	}
}

func TestLaunchBuildsArguments(t *testing.T) {
	r := &fakeRunner{stdout: []byte(`{"success":true,"data":{"message":"Opened: app"}}`)}
	c := NewController(r, "UDID-1")

	_, err := c.Execute(context.Background(), device.Action{
		Kind: device.ActionLaunch, App: "com.example.app", Relaunch: true,
		MetroHost: "127.0.0.1", MetroPort: 8081,
	})
	if err != nil {
		t.Fatal(err)
	}
	want := []string{
		"open", "com.example.app", "--platform", "ios", "--udid", "UDID-1",
		"--foreground", "--relaunch", "--metro-host", "127.0.0.1", "--metro-port", "8081",
		"--session", "snjo-UDID-1", "--json",
	}
	if !reflect.DeepEqual(r.calls[0], want) {
		t.Fatalf("args = %v\nwant   %v", r.calls[0], want)
	}
}

func TestLaunchWithoutAppIsRejected(t *testing.T) {
	r := &fakeRunner{}
	c := NewController(r, "UDID-1")
	if _, err := c.Execute(context.Background(), device.Action{Kind: device.ActionLaunch}); err == nil {
		t.Fatal("expected an error for launch without an app")
	}
	if len(r.calls) != 0 {
		t.Fatal("the tool must not be invoked for an invalid action")
	}
}

func TestTapRequiresWellFormedRef(t *testing.T) {
	for _, ref := range []string{"", "e7", "@e7 ; rm -rf /", "@e7 --text-stdin", "-e7"} {
		r := &fakeRunner{}
		c := NewController(r, "UDID-1")
		_, err := c.Execute(context.Background(), device.Action{Kind: device.ActionTap, Ref: ref})
		if err == nil {
			t.Errorf("ref %q accepted", ref)
		}
		if len(r.calls) != 0 {
			t.Errorf("ref %q reached the tool", ref)
		}
	}
}

func TestTapAndBackBuildArguments(t *testing.T) {
	ok := []byte(`{"success":true,"data":{"message":"Tapped @e7"}}`)

	r := &fakeRunner{stdout: ok}
	c := NewController(r, "UDID-1")
	res, err := c.Execute(context.Background(), device.Action{Kind: device.ActionTap, Ref: "@e7"})
	if err != nil || !res.OK {
		t.Fatalf("tap: %v %+v", err, res)
	}
	want := []string{"press", "@e7", "--settle", "--session", "snjo-UDID-1", "--json"}
	if !reflect.DeepEqual(r.calls[0], want) {
		t.Fatalf("tap args = %v, want %v", r.calls[0], want)
	}

	r = &fakeRunner{stdout: ok}
	c = NewController(r, "UDID-1")
	if _, err := c.Execute(context.Background(), device.Action{Kind: device.ActionBack}); err != nil {
		t.Fatal(err)
	}
	want = []string{"back", "--settle", "--session", "snjo-UDID-1", "--json"}
	if !reflect.DeepEqual(r.calls[0], want) {
		t.Fatalf("back args = %v, want %v", r.calls[0], want)
	}
}

func TestSwipeBuildsArguments(t *testing.T) {
	r := &fakeRunner{stdout: []byte(`{"success":true,"data":{"message":"Swiped"}}`)}
	c := NewController(r, "UDID-1")
	_, err := c.Execute(context.Background(), device.Action{Kind: device.ActionSwipe, X1: 320, Y1: 350, X2: 80, Y2: 350})
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"swipe", "320", "350", "80", "350", "--settle", "--session", "snjo-UDID-1", "--json"}
	if !reflect.DeepEqual(r.calls[0], want) {
		t.Fatalf("swipe args = %v, want %v", r.calls[0], want)
	}
}

func TestTapPointBuildsArguments(t *testing.T) {
	r := &fakeRunner{stdout: []byte(`{"success":true,"data":{"message":"Tapped"}}`)}
	c := NewController(r, "UDID-1")
	if _, err := c.Execute(context.Background(), device.Action{Kind: device.ActionTapPoint, X1: 40, Y1: 62}); err != nil {
		t.Fatal(err)
	}
	want := []string{"press", "40", "62", "--settle", "--session", "snjo-UDID-1", "--json"}
	if !reflect.DeepEqual(r.calls[0], want) {
		t.Fatalf("tap-point args = %v, want %v", r.calls[0], want)
	}
	r = &fakeRunner{}
	if _, err := NewController(r, "U").Execute(context.Background(), device.Action{Kind: device.ActionTapPoint, X1: -3, Y1: 5}); err == nil || len(r.calls) != 0 {
		t.Fatalf("a negative point must be refused before the tool is called: %v %v", err, r.calls)
	}
}

func TestSwipeRejectsBadPoints(t *testing.T) {
	cases := map[string]device.Action{
		"negative":   {Kind: device.ActionSwipe, X1: -1, Y1: 10, X2: 50, Y2: 10},
		"too large":  {Kind: device.ActionSwipe, X1: 10, Y1: 10, X2: maxSwipeCoordinate + 1, Y2: 10},
		"same point": {Kind: device.ActionSwipe, X1: 10, Y1: 10, X2: 10, Y2: 10},
	}
	for name, a := range cases {
		r := &fakeRunner{}
		if _, err := NewController(r, "U").Execute(context.Background(), a); err == nil {
			t.Errorf("%s: want an error", name)
		}
		if len(r.calls) != 0 {
			t.Errorf("%s: the tool must not be called, got %v", name, r.calls)
		}
	}
}

func TestObserveCarriesTheSelectedState(t *testing.T) {
	r := &fakeRunner{stdout: []byte(`{"success":true,"data":{"nodes":[` +
		`{"ref":"e1","kind":"tab","label":"Balanced","selected":false,"enabled":true,"hittable":true},` +
		`{"ref":"e2","kind":"tab","label":"Aggressive","selected":true,"enabled":true,"hittable":true}]}}`)}
	obs, err := NewController(r, "U").Observe(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if obs.Elements[0].Selected || !obs.Elements[1].Selected {
		t.Fatalf("selected = %v, %v", obs.Elements[0].Selected, obs.Elements[1].Selected)
	}
}

func TestScreenshotAndStop(t *testing.T) {
	ok := []byte(`{"success":true,"data":{"path":"/tmp/x.png"}}`)

	r := &fakeRunner{stdout: ok}
	c := NewController(r, "UDID-1")
	res, err := c.Execute(context.Background(), device.Action{Kind: device.ActionScreenshot, Path: "/tmp/x.png"})
	if err != nil {
		t.Fatal(err)
	}
	if res.Path != "/tmp/x.png" {
		t.Fatalf("result path = %q", res.Path)
	}
	want := []string{"screenshot", "/tmp/x.png", "--session", "snjo-UDID-1", "--json"}
	if !reflect.DeepEqual(r.calls[0], want) {
		t.Fatalf("screenshot args = %v, want %v", r.calls[0], want)
	}

	r = &fakeRunner{stdout: ok}
	c = NewController(r, "UDID-1")
	if _, err := c.Execute(context.Background(), device.Action{Kind: device.ActionStop}); err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(r.calls[0], " "); got != "close --session snjo-UDID-1 --json" {
		t.Fatalf("stop args = %q", got)
	}
}

func TestUnsupportedActionKind(t *testing.T) {
	c := NewController(&fakeRunner{}, "UDID-1")
	_, err := c.Execute(context.Background(), device.Action{Kind: "teleport"})
	if !errors.Is(err, device.ErrUnsupportedAction) {
		t.Fatalf("err = %v", err)
	}
}

// sequenceRunner replays one canned reply per call (the last one repeats).
type sequenceRunner struct {
	replies [][]byte
	n       int
}

func (s *sequenceRunner) Run(context.Context, []string, []byte) ([]byte, error) {
	i := s.n
	if i >= len(s.replies) {
		i = len(s.replies) - 1
	}
	s.n++
	return s.replies[i], nil
}

func snapshotReply(labels ...string) []byte {
	var b strings.Builder
	b.WriteString(`{"success":true,"data":{"nodes":[`)
	for i, l := range labels {
		if i > 0 {
			b.WriteByte(',')
		}
		fmt.Fprintf(&b, `{"ref":"e%d","kind":"button","label":%q,"rect":{"x":0,"y":%d,"width":10,"height":10}}`, i+1, l, i*20)
	}
	b.WriteString(`]}}`)
	return []byte(b.String())
}

func TestObserveWaitsUntilTheTreeIsStable(t *testing.T) {
	r := &sequenceRunner{replies: [][]byte{
		snapshotReply("Home"),
		snapshotReply("Home", "Start"),
		snapshotReply("Home", "Start", "Login"),
		snapshotReply("Home", "Start", "Login"),
	}}
	c := NewController(r, "U")
	c.SettlePolls, c.SettleInterval = 6, time.Millisecond

	obs, err := c.Observe(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(obs.Elements) != 3 || r.n != 4 {
		t.Fatalf("elements=%d calls=%d, want 3 elements after 4 calls", len(obs.Elements), r.n)
	}
}

func TestObserveWithoutSettleReadsOnce(t *testing.T) {
	r := &sequenceRunner{replies: [][]byte{snapshotReply("A"), snapshotReply("A", "B")}}
	obs, err := NewController(r, "U").Observe(context.Background())
	if err != nil || len(obs.Elements) != 1 || r.n != 1 {
		t.Fatalf("elements=%d calls=%d err=%v", len(obs.Elements), r.n, err)
	}
}

func TestDismissOverlayBuildsArguments(t *testing.T) {
	r := &fakeRunner{stdout: []byte(`{"success":true,"data":{"message":"ok"}}`)}
	if _, err := NewController(r, "U").Execute(context.Background(), device.Action{Kind: device.ActionDismissOverlay}); err != nil {
		t.Fatal(err)
	}
	want := []string{"react-native", "dismiss-overlay", "--session", "snjo-U", "--json"}
	if !reflect.DeepEqual(r.calls[0], want) {
		t.Fatalf("args = %v, want %v", r.calls[0], want)
	}
}

func TestTypeBuildsArgumentsAndHidesTheText(t *testing.T) {
	// The tool echoes the text in its message; the result must not.
	r := &fakeRunner{stdout: []byte(`{"success":true,"data":{"message":"Filled @e5 with s3cret-pw"}}`)}
	c := NewController(r, "UDID-1")
	res, err := c.Execute(context.Background(), device.Action{Kind: device.ActionType, Ref: "@e5", Text: "s3cret-pw"})
	if err != nil || !res.OK {
		t.Fatalf("type: %v %+v", err, res)
	}
	want := []string{"fill", "@e5", "s3cret-pw", "--settle", "--session", "snjo-UDID-1", "--json"}
	if !reflect.DeepEqual(r.calls[0], want) {
		t.Fatalf("type args = %v, want %v", r.calls[0], want)
	}
	if strings.Contains(res.Summary, "s3cret-pw") || res.Summary != "typed 9 characters into @e5" {
		t.Fatalf("summary = %q", res.Summary)
	}
}

func TestTypeErrorsDoNotRepeatTheText(t *testing.T) {
	r := &fakeRunner{stdout: []byte(`{"success":false,"error":{"code":"COMMAND_FAILED","message":"cannot fill s3cret-pw here","hint":"retry s3cret-pw"}}`)}
	c := NewController(r, "UDID-1")
	_, err := c.Execute(context.Background(), device.Action{Kind: device.ActionType, Ref: "@e5", Text: "s3cret-pw"})
	var te *device.ToolError
	if !errors.As(err, &te) {
		t.Fatalf("want a ToolError, got %v", err)
	}
	if strings.Contains(te.Message+te.Hint, "s3cret-pw") || te.Code != "COMMAND_FAILED" {
		t.Fatalf("error leaks the text: %+v", te)
	}
}

func TestTypeRejectsBadInput(t *testing.T) {
	c := NewController(&fakeRunner{}, "UDID-1")
	for name, a := range map[string]device.Action{
		"bad ref":  {Kind: device.ActionType, Ref: "e5", Text: "x"},
		"empty":    {Kind: device.ActionType, Ref: "@e5"},
		"newline":  {Kind: device.ActionType, Ref: "@e5", Text: "a\nb"},
		"too long": {Kind: device.ActionType, Ref: "@e5", Text: strings.Repeat("a", maxTypedText+1)},
	} {
		if _, err := c.Execute(context.Background(), a); err == nil {
			t.Errorf("%s: want an error", name)
		}
	}
}
