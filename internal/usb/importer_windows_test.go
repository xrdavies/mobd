//go:build windows

package usb

import (
	"context"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"

	"github.com/xrdavies/mobd/internal/usbip"
)

func TestUsbipOutputs(t *testing.T) {
	if p, err := parseTersePort("1\r\n"); err != nil || p != 1 {
		t.Fatalf("%d %v", p, err)
	}
	if _, err := parseTersePort("usbip: error: cannot connect"); err == nil {
		t.Fatal("parsed a port from an error")
	}
	out := "Imported USB devices\r\n====================\r\nPort 01: device in use at High Speed(480Mbps)\r\n         Generic : pid.codes Test PID (1209:0001)\r\nPort 12: device in use at Full Speed(12Mbps)\r\n"
	got := listedPorts(out)
	if !got[1] || !got[12] || got[2] {
		t.Fatalf("%v", got)
	}
}

func TestSocketPairConnects(t *testing.T) {
	a, b, err := socketPair()
	if err != nil {
		t.Fatal(err)
	}
	defer a.Close()
	defer b.Close()
	go a.Write([]byte("ping"))
	buf := make([]byte, 4)
	_ = b.SetDeadline(time.Now().Add(2 * time.Second))
	if _, err := b.Read(buf); err != nil || string(buf) != "ping" {
		t.Fatalf("%q %v", buf, err)
	}
}

// The production path on Windows: the manager imports an emulated device over a tunnel, usbip-win2
// attaches it from a one-time loopback port, Windows enumerates it; release detaches it.
// Opt in with usbip-win2 installed: MOBD_USB_E2E=1 (as a standard user too).
func TestEndToEndThroughUsbipWin2(t *testing.T) {
	if os.Getenv("MOBD_USB_E2E") != "1" {
		t.Skip("set MOBD_USB_E2E=1 with usbip-win2 installed")
	}
	imp := NewImporter()
	if ok, why := imp.Ready(); !ok {
		t.Fatal(why)
	}
	m := New(imp, nil)
	defer m.Close()
	s, err := m.Create("e2e", Device{BusID: "1-1", Name: "loopback"})
	if err != nil {
		t.Fatal(err)
	}
	go m.Serve(context.Background(), "e2e", s.ID, newTunnel(t, &usbip.Loopback{BusID: "1-1"}))
	got := waitStateFor(t, m, "e2e", s.ID, StateConnected, 40*time.Second)
	t.Logf("attached as %s", got.LocalBusID)
	if out, err := exec.Command("pnputil", "/enum-devices", "/connected").CombinedOutput(); err == nil {
		if !strings.Contains(strings.ToUpper(string(out)), `USB\VID_1209&PID_0001`) {
			t.Fatalf("Windows does not list the device:\n%s", out)
		}
	} else {
		t.Logf("pnputil: %v (device list not checked)", err)
	}
	if _, err := m.Release("e2e", s.ID, false); err != nil {
		t.Fatal(err)
	}
	waitStateFor(t, m, "e2e", s.ID, StateDisconnected, 20*time.Second)
	out, _ := runUsbip(context.Background(), "port")
	if strings.Contains(out, "1209:0001") {
		t.Fatalf("still attached after release:\n%s", out)
	}
}

func waitStateFor(t *testing.T, m *Manager, client, id, state string, limit time.Duration) Session {
	t.Helper()
	for deadline := time.Now().Add(limit); time.Now().Before(deadline); time.Sleep(50 * time.Millisecond) {
		if s, err := m.Get(client, id); err == nil && s.State == state {
			return s
		}
	}
	s, _ := m.Get(client, id)
	t.Fatalf("session %s: %s (%s), want %s", id, s.State, s.Reason, state)
	return s
}
