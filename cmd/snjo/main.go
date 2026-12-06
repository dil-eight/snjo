// Command snjo is the public command-line interface of the Snjo runtime.
//
//	snjo devices list [--json]
//	snjo observe [--app ID] [--device ID] [--relaunch] [--metro-host H --metro-port P] [--dismiss-overlay]
//	             [--screenshot PATH] [--json] [--keep-session]
//	snjo ai health
//	snjo ai suggest --goal TEXT [--observation FILE]
//	snjo version
package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"text/tabwriter"
	"time"

	"github.com/dil-eight/snjo/adapters/devices/agentdevice"
	"github.com/dil-eight/snjo/runtime/device"
)

// version is set at build time with -ldflags "-X main.version=...".
var version = "0.0.0-dev"

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if err := run(ctx, os.Args[1:], os.Stdout, os.Stderr); err != nil {
		fmt.Fprintln(os.Stderr, "snjo:", err)
		os.Exit(1)
	}
}

func run(ctx context.Context, args []string, stdout, stderr io.Writer) error {
	if len(args) == 0 {
		return errors.New("usage: snjo <devices list|observe|ai|version> [flags]")
	}
	adapter := agentdevice.New(agentdevice.ExecRunner{})
	switch args[0] {
	case "version":
		fmt.Fprintln(stdout, version)
		return nil
	case "devices":
		if len(args) < 2 || args[1] != "list" {
			return errors.New("usage: snjo devices list [--json]")
		}
		return devicesList(ctx, adapter, args[2:], stdout)
	case "ai":
		return aiCommand(ctx, args[1:], stdout)
	case "observe":
		return observe(ctx, adapter, args[1:], stdout, stderr)
	default:
		return fmt.Errorf("unknown command %q", args[0])
	}
}

func devicesList(ctx context.Context, a *agentdevice.Adapter, args []string, out io.Writer) error {
	fs := flag.NewFlagSet("devices list", flag.ContinueOnError)
	asJSON := fs.Bool("json", false, "print JSON")
	if err := fs.Parse(args); err != nil {
		return err
	}
	devs, err := a.ListDevices(ctx)
	if err != nil {
		return err
	}
	if *asJSON {
		return json.NewEncoder(out).Encode(map[string]any{"devices": devs})
	}
	tw := tabwriter.NewWriter(out, 0, 4, 2, ' ', 0)
	fmt.Fprintln(tw, "ID\tNAME\tPLATFORM\tKIND\tOS\tBOOTED")
	for _, d := range devs {
		fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\t%v\n", d.ID, d.Name, d.Platform, d.Kind, d.OSVersion, d.Booted)
	}
	return tw.Flush()
}

func observe(ctx context.Context, a *agentdevice.Adapter, args []string, out, errOut io.Writer) error {
	fs := flag.NewFlagSet("observe", flag.ContinueOnError)
	platform := fs.String("platform", "ios", "platform (only ios is supported)")
	deviceID := fs.String("device", "", "device ID (default: the only booted iOS simulator)")
	app := fs.String("app", "", "application ID to launch before observing")
	relaunch := fs.Bool("relaunch", false, "terminate the app first when launching")
	metroHost := fs.String("metro-host", "", "Metro bundler host for React Native development builds")
	metroPort := fs.Int("metro-port", 0, "Metro bundler port for React Native development builds")
	dismiss := fs.Bool("dismiss-overlay", false, "close a React Native warning overlay before observing")
	shot := fs.String("screenshot", "", "also write a screenshot to this path")
	asJSON := fs.Bool("json", false, "print the observation as JSON")
	keep := fs.Bool("keep-session", false, "leave the session open after observing")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if *platform != "ios" {
		return fmt.Errorf("platform %q is not supported yet", *platform)
	}

	devs, err := a.ListDevices(ctx)
	if err != nil {
		return err
	}
	id, err := pickDevice(devs, *deviceID)
	if err != nil {
		return err
	}
	c := agentdevice.NewController(a.Runner(), id)
	c.SettlePolls, c.SettleInterval = 8, 700*time.Millisecond
	if err := c.Connect(ctx); err != nil {
		return err
	}
	if *app != "" && !*keep {
		defer func() {
			cctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
			defer cancel()
			if err := c.Disconnect(cctx); err != nil {
				fmt.Fprintln(errOut, "snjo: closing the session failed:", err)
			}
		}()
	}
	if *app != "" {
		if _, err := c.Execute(ctx, device.Action{
			Kind: device.ActionLaunch, App: *app, Relaunch: *relaunch,
			MetroHost: *metroHost, MetroPort: *metroPort,
		}); err != nil {
			return fmt.Errorf("launch %s: %w", *app, err)
		}
	}
	if *dismiss {
		if _, err := c.Execute(ctx, device.Action{Kind: device.ActionDismissOverlay}); err != nil {
			fmt.Fprintln(errOut, "snjo: dismissing the overlay failed:", err)
		}
	}
	obs, err := c.Observe(ctx)
	if err != nil {
		return err
	}
	if *shot != "" {
		if _, err := c.Execute(ctx, device.Action{Kind: device.ActionScreenshot, Path: *shot}); err != nil {
			return fmt.Errorf("screenshot: %w", err)
		}
	}
	if *asJSON {
		return json.NewEncoder(out).Encode(obs)
	}
	_, err = io.WriteString(out, renderText(obs))
	return err
}

// pickDevice resolves the device to use: the explicit ID, or the only booted iOS simulator.
func pickDevice(devs []device.Info, want string) (string, error) {
	if want != "" {
		for _, d := range devs {
			if d.ID == want {
				return d.ID, nil
			}
		}
		return "", fmt.Errorf("device %q not found", want)
	}
	var booted []string
	for _, d := range devs {
		if d.Platform == "ios" && d.Kind == "simulator" && d.Booted {
			booted = append(booted, d.ID)
		}
	}
	switch len(booted) {
	case 0:
		return "", errors.New("no booted iOS simulator; boot one or pass --device")
	case 1:
		return booted[0], nil
	default:
		return "", fmt.Errorf("%d booted iOS simulators (%s); choose one with --device", len(booted), strings.Join(booted, ", "))
	}
}

// renderText prints an observation in a compact, line-per-element form.
func renderText(o device.Observation) string {
	var b strings.Builder
	if o.AppName != "" {
		fmt.Fprintf(&b, "App: %s (%s)\n", o.AppID, o.AppName)
	} else {
		fmt.Fprintf(&b, "App: %s\n", o.AppID)
	}
	fmt.Fprintf(&b, "Elements: %d\n", len(o.Elements))
	for _, e := range o.Elements {
		fmt.Fprintf(&b, "%s [%s]", e.Ref, e.Kind)
		if e.Label != "" {
			fmt.Fprintf(&b, " %q", e.Label)
		}
		if e.Value != "" {
			fmt.Fprintf(&b, " value=%q", e.Value)
		}
		if !e.Enabled {
			b.WriteString(" [disabled]")
		}
		if e.Selected {
			b.WriteString(" [selected]")
		}
		if e.HiddenContentBelow {
			b.WriteString(" [content below hidden]")
		}
		b.WriteByte('\n')
	}
	if len(o.Notes) > 0 {
		fmt.Fprintf(&b, "Notes: %s\n", strings.Join(o.Notes, ", "))
	}
	return b.String()
}
