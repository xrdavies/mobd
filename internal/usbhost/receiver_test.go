//go:build unix

package usbhost

import (
	"net"
	"sync"
	"testing"
	"time"

	"github.com/xrdavies/mobd/internal/usbip"
)

type fakeController struct {
	mu     sync.Mutex
	closed bool
}

func (f *fakeController) Close() { f.mu.Lock(); f.closed = true; f.mu.Unlock() }

// receiver starts Serve with fake controllers that enumerate at once, and returns mobd's end.
func receiver(t *testing.T) (*Conn, chan *fakeController) {
	t.Helper()
	a, b, err := PairFiles()
	if err != nil {
		t.Fatal(err)
	}
	ours, err := NewConn(a)
	if err != nil {
		t.Fatal(err)
	}
	theirs, err := NewConn(b)
	if err != nil {
		t.Fatal(err)
	}
	made := make(chan *fakeController, 4)
	done := make(chan struct{})
	go func() {
		defer close(done)
		Serve(theirs, func(d usbip.Device, c *usbip.Client, ev Events) (Controller, error) {
			f := &fakeController{}
			made <- f
			ev.Enumerated("loc-" + d.BusID)
			return f, nil
		})
	}()
	t.Cleanup(func() { ours.Close(); <-done })
	return ours, made
}

// device imports the emulated loopback device and returns the socket's descriptor to hand over.
func device(t *testing.T) (usbip.Device, *net.UnixConn) {
	t.Helper()
	a, b, err := PairFiles()
	if err != nil {
		t.Fatal(err)
	}
	ca, _ := net.FileConn(a)
	cb, _ := net.FileConn(b)
	a.Close()
	b.Close()
	go usbip.Serve(cb, &usbip.Loopback{BusID: "1-2"})
	d, err := usbip.Import(ca, "1-2")
	if err != nil {
		t.Fatal(err)
	}
	return d, ca.(*net.UnixConn)
}

func recv(t *testing.T, c *Conn, op string) Msg {
	t.Helper()
	type res struct {
		m   Msg
		err error
	}
	got := make(chan res, 1)
	go func() { m, _, err := c.Recv(); got <- res{m, err} }()
	select {
	case r := <-got:
		if r.err != nil || r.m.Op != op {
			t.Fatalf("want %s, got %+v %v", op, r.m, r.err)
		}
		return r.m
	case <-time.After(5 * time.Second):
		t.Fatalf("no %s", op)
	}
	return Msg{}
}

func TestReceiverAttachesAndDetaches(t *testing.T) {
	c, made := receiver(t)
	d, sock := device(t)
	f, _ := sock.File()
	if err := c.Send(Msg{Op: "attach", Port: 1, Device: &d}, int(f.Fd())); err != nil {
		t.Fatal(err)
	}
	f.Close()
	sock.Close() // the receiver has its own copy now
	// The fake controller enumerates while it is created, so before the attach is answered.
	first := recv(t, c, "enumerated")
	if first.Location != "loc-1-2" {
		t.Fatalf("%+v", first)
	}
	recv(t, c, "attached")
	ctrl := <-made
	if err := c.Send(Msg{Op: "detach", Port: 1}, -1); err != nil {
		t.Fatal(err)
	}
	recv(t, c, "detached")
	ctrl.mu.Lock()
	defer ctrl.mu.Unlock()
	if !ctrl.closed {
		t.Fatal("controller not closed on detach")
	}
}

func TestReceiverRefusesAttachWithoutASocket(t *testing.T) {
	c, _ := receiver(t)
	d := usbip.Device{BusID: "1-2"}
	if err := c.Send(Msg{Op: "attach", Port: 1, Device: &d}, -1); err != nil {
		t.Fatal(err)
	}
	if m := recv(t, c, "error"); m.Port != 1 || m.Reason == "" {
		t.Fatalf("%+v", m)
	}
}

// When the exporter's side closes, the receiver removes the device and tells mobd.
func TestReceiverReportsALostDevice(t *testing.T) {
	c, made := receiver(t)
	a, b, _ := PairFiles()
	ca, _ := net.FileConn(a)
	cb, _ := net.FileConn(b)
	a.Close()
	b.Close()
	go usbip.Serve(cb, &usbip.Loopback{BusID: "1-2"})
	d, err := usbip.Import(ca, "1-2")
	if err != nil {
		t.Fatal(err)
	}
	f, _ := ca.(*net.UnixConn).File()
	c.Send(Msg{Op: "attach", Port: 7, Device: &d}, int(f.Fd()))
	f.Close()
	ca.Close()
	recv(t, c, "enumerated")
	recv(t, c, "attached")
	ctrl := <-made
	cb.Close() // the exporter goes away
	if m := recv(t, c, "gone"); m.Port != 7 {
		t.Fatalf("%+v", m)
	}
	ctrl.mu.Lock()
	defer ctrl.mu.Unlock()
	if !ctrl.closed {
		t.Fatal("controller not closed")
	}
}
