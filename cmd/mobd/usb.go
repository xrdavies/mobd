package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"os"
	"runtime"
	"time"

	"github.com/xrdavies/mobd/internal/config"
	"github.com/xrdavies/mobd/internal/maintenance"
	"github.com/xrdavies/mobd/internal/usb"
)

// usbCommand is `mobd usb`: whether this computer can import shared USB devices, and setting up
// what attaches them: the root helper on Linux (docs/usb-redirection.md), the USB receiver app on
// macOS (docs/macos-usb-importer.md).
func usbCommand(args []string) error {
	sub := "status"
	if len(args) > 0 {
		sub, args = args[0], args[1:]
	}
	if len(args) != 0 {
		return errors.New("usage: mobd usb [status | setup | remove]")
	}
	switch sub {
	case "status":
		r := usb.New(usb.NewImporter(), nil).Readiness()
		if r.Ready {
			fmt.Printf("USB import: ready (%s)\n", r.Backend)
		} else {
			fmt.Printf("USB import: not ready: %s\n", r.Detail)
		}
		return nil
	case "setup", "remove":
		if runtime.GOOS == "darwin" {
			return macReceiver(sub == "setup")
		}
		uid, err := usb.SetupUser()
		if err != nil {
			return err
		}
		if sub == "setup" {
			return usb.Setup(uid, os.Stdout)
		}
		return usb.Remove(uid, os.Stdout)
	default:
		return errors.New("usage: mobd usb [status | setup | remove]")
	}
}

// usbHelper is the root helper itself, started by systemd (mobd-usb-helper@UID.service).
func usbHelper(args []string) error {
	fs := flag.NewFlagSet("usb-helper", flag.ContinueOnError)
	uid := fs.Int("uid", -1, "the user mobd runs as")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if *uid <= 0 {
		return errors.New("usage: mobd usb-helper --uid UID (run by `sudo mobd usb setup`)")
	}
	return usb.RunHelper(*uid, usb.HelperSocket(*uid))
}

// macReceiver installs this version's USB receiver from its release, as mobd upgrade does, or
// removes it. No sudo: it lives next to mobd.
func macReceiver(install bool) error {
	if !install {
		path := maintenance.ReceiverPath(executablePath())
		if err := os.RemoveAll(path); err != nil {
			return err
		}
		fmt.Fprintf(cliOut, "Removed the USB receiver (%s)\n", path)
		return nil
	}
	dir, err := config.Dir()
	if err != nil {
		return err
	}
	u := upgrader(dir)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Minute)
	defer cancel()
	path, err := u.InstallReceiver(ctx)
	if err != nil {
		return err
	}
	fmt.Fprintf(cliOut, "Installed the USB receiver to %s\n", path)
	return nil
}
