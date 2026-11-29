//go:build unix

package main

import (
	"fmt"
	"log"
	"net"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"time"

	"github.com/xrdavies/mobd/internal/usbhost"
	"github.com/xrdavies/mobd/internal/usbip"
)

func serve() error {
	conn, err := usbhost.NewConn(os.NewFile(3, "mobd"))
	if err != nil {
		return fmt.Errorf("no connection from mobd on fd 3 (mobd starts this program): %w", err)
	}
	defer conn.Close()
	return usbhost.Serve(conn, usbhost.NewOSController)
}

// selftest presents mobd's emulated loopback device (pid.codes 1209:0001) and checks that macOS
// enumerates it: the check for the entitlement and profile, with no other computer involved.
func selftest(args []string) error {
	seconds := 20
	if len(args) > 0 {
		n, err := strconv.Atoi(args[0])
		if err != nil || n < 1 {
			return fmt.Errorf("seconds: %q", args[0])
		}
		seconds = n
	}
	a, b, err := usbhost.PairFiles()
	if err != nil {
		return err
	}
	ours, _ := net.FileConn(a)
	theirs, _ := net.FileConn(b)
	a.Close()
	b.Close()
	go usbip.Serve(theirs, &usbip.Loopback{BusID: "1-1"})
	d, err := usbip.Import(ours, "1-1")
	if err != nil {
		return err
	}
	client := usbip.NewClient(ours, d.DevID())
	defer client.Close()
	located := make(chan string, 1)
	log.Printf("creating a virtual USB controller for the emulated device %04x:%04x", d.VendorID, d.ProductID)
	ctrl, err := usbhost.NewOSController(d, client, usbhost.Events{Enumerated: func(l string) { located <- l }})
	if err != nil {
		return fmt.Errorf("%w\nCheck: codesign -d --entitlements - on MobUSB.app shows com.apple.developer.usb.host-controller-interface, and the bundle has its embedded.provisionprofile listing this Mac", err)
	}
	defer ctrl.Close()
	select {
	case l := <-located:
		log.Printf("macOS created the device (%s)", l)
	case <-time.After(15 * time.Second):
		return fmt.Errorf("the controller was created, but macOS did not enumerate the device within 15 s")
	}
	time.Sleep(2 * time.Second) // let macOS read the descriptors and match a driver
	out, _ := exec.Command("/usr/sbin/ioreg", "-p", "IOUSB", "-l", "-w0").Output()
	if strings.Contains(string(out), "Mob USB/IP loopback") {
		log.Printf("ok: macOS lists \"Mob USB/IP loopback\" in its USB devices (ioreg -p IOUSB)")
	} else {
		log.Printf("warning: the device is not in ioreg -p IOUSB yet; check System Information → USB while this runs")
	}
	log.Printf("keeping the device plugged in for %d s (System Information → USB shows it), then removing it", seconds)
	time.Sleep(time.Duration(seconds) * time.Second)
	return nil
}
