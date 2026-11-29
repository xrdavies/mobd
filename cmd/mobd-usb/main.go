// Command mobd-usb is mobd's USB receiver on macOS: the program inside MobUSB.app, the bundle that
// carries Apple's host-controller entitlement (docs/macos-usb-importer.md). mobd starts it with
// one end of a socket pair as fd 3 and hands it each shared device's USB/IP socket; it presents
// the device to macOS through a user-space USB host controller.
//
//	mobd-usb serve      run for mobd (fd 3); exits when mobd closes it
//	mobd-usb selftest   present an emulated device for a while, to check the entitlement works
package main

import (
	"fmt"
	"os"
)

func main() {
	if len(os.Args) < 2 {
		fmt.Fprintln(os.Stderr, "usage: mobd-usb serve | selftest [seconds]")
		os.Exit(2)
	}
	var err error
	switch os.Args[1] {
	case "serve":
		err = serve()
	case "selftest":
		err = selftest(os.Args[2:])
	default:
		err = fmt.Errorf("unknown command %q", os.Args[1])
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "mobd-usb:", err)
		os.Exit(1)
	}
}
