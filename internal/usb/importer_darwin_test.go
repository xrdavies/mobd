//go:build darwin

package usb

import (
	"net"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/xrdavies/mobd/internal/usbhost"
	"github.com/xrdavies/mobd/internal/usbip"
)

type nopController struct{}

func (nopController) Close() {}

// fakeReceiver is the receiver with controllers that enumerate at once; the test binary runs it
// when started as MobUSB.app's program (see TestMain).
func fakeReceiver() {
	conn, err := usbhost.NewConn(os.NewFile(3, "mobd"))
	if err != nil {
		os.Exit(1)
	}
	usbhost.Serve(conn, func(d usbip.Device, c *usbip.Client, ev usbhost.Events) (usbhost.Controller, error) {
		ev.Enumerated("usb-test-" + d.BusID)
		return nopController{}, nil
	})
	os.Exit(0)
}

func TestMacImporterUsesTheReceiver(t *testing.T) {
	exe, _ := os.Executable()
	app := filepath.Join(t.TempDir(), "MobUSB.app")
	os.MkdirAll(filepath.Join(app, "Contents", "MacOS"), 0o755)
	if err := os.Symlink(exe, receiverBinary(app)); err != nil {
		t.Fatal(err)
	}
	t.Setenv(receiverEnv, app)
	t.Setenv("MOBD_FAKE_RECEIVER", "1")
	imp := NewImporter().(*macImporter)

	a, b, _ := usbhost.PairFiles()
	ca, _ := net.FileConn(a)
	cb, _ := net.FileConn(b)
	a.Close()
	b.Close()
	go usbip.Serve(cb, &usbip.Loopback{BusID: "3-1"})
	d, err := usbip.Import(ca, "3-1")
	if err != nil {
		t.Fatal(err)
	}
	f, _ := ca.(*net.UnixConn).File()
	port, err := imp.Attach(int(f.Fd()), d)
	f.Close()
	ca.Close()
	if err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(5 * time.Second)
	for {
		if id, _ := imp.LocalBusID(port); id == "usb-test-3-1" {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("no location")
		}
		time.Sleep(20 * time.Millisecond)
	}
	if err := imp.Detach(port); err != nil {
		t.Fatal(err)
	}
	if id, _ := imp.LocalBusID(port); id != "" {
		t.Fatalf("location kept after detach: %q", id)
	}
	if err := imp.Detach(port); err != nil {
		t.Fatalf("second detach: %v", err)
	}
	imp.mu.Lock()
	conn := imp.conn
	imp.conn = nil
	imp.mu.Unlock()
	conn.Close() // stops the fake receiver
}
