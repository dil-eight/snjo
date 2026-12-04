package main

import (
	"strings"
	"testing"

	"github.com/dil-eight/snjo/runtime/device"
)

func TestRenderText(t *testing.T) {
	obs := device.Observation{
		AppID: "com.example", AppName: "Example",
		Elements: []device.Element{
			{Ref: "@e1", Kind: "application", Label: "Example", Enabled: true},
			{Ref: "@e2", Kind: "scroll-area", Enabled: true, HiddenContentBelow: true},
			{Ref: "@e3", Kind: "button", Label: "Continue", Enabled: false},
			{Ref: "@e4", Kind: "text-field", Label: "Amount", Value: "1200", Enabled: true},
			{Ref: "@e5", Kind: "other", Label: "Less than $5,000", Enabled: true, Hittable: true},
		},
		Notes: []string{"regular-geometry-clipped"},
	}
	got := renderText(obs)
	for _, want := range []string{
		"App: com.example (Example)",
		`@e1 [application] "Example"`,
		"@e2 [scroll-area] [content below hidden]",
		`@e3 [button] "Continue" [disabled]`,
		`@e4 [text-field] "Amount" value="1200"`,
		`@e5 [other] "Less than $5,000"`,
		"Notes: regular-geometry-clipped",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("missing %q in:\n%s", want, got)
		}
	}
}

func TestPickDevice(t *testing.T) {
	devs := []device.Info{
		{ID: "A", Platform: "ios", Kind: "simulator", Booted: true},
		{ID: "B", Platform: "ios", Kind: "simulator"},
		{ID: "C", Platform: "macos", Kind: "device", Booted: true},
	}
	if id, err := pickDevice(devs, ""); err != nil || id != "A" {
		t.Fatalf("sole booted iOS simulator: %q, %v", id, err)
	}
	if id, err := pickDevice(devs, "B"); err != nil || id != "B" {
		t.Fatalf("explicit device: %q, %v", id, err)
	}
	if _, err := pickDevice(devs, "nope"); err == nil {
		t.Fatal("unknown device must fail")
	}
	two := append(devs, device.Info{ID: "D", Platform: "ios", Kind: "simulator", Booted: true})
	if _, err := pickDevice(two, ""); err == nil || !strings.Contains(err.Error(), "--device") {
		t.Fatalf("ambiguous selection must ask for --device, got %v", err)
	}
	if _, err := pickDevice(devs[1:2], ""); err == nil {
		t.Fatal("no booted device must fail")
	}
}
