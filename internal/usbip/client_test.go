package usbip

import (
	"context"
	"encoding/binary"
	"errors"
	"net"
	"testing"
	"time"
)

// newClient imports the emulated loopback device over an in-memory connection.
func newClient(t *testing.T) *Client {
	t.Helper()
	ours, theirs := net.Pipe()
	go Serve(theirs, &Loopback{BusID: "1-2"})
	d, err := Import(ours, "1-2")
	if err != nil {
		t.Fatal(err)
	}
	c := NewClient(ours, d.DevID())
	t.Cleanup(func() { c.Close() })
	return c
}

func TestClientEnumeratesAndEchoes(t *testing.T) {
	c := newClient(t)
	ctx := context.Background()
	setup := [8]byte{0x80, 6, 0, 1, 0, 0, 18, 0} // GET_DESCRIPTOR device
	r, err := c.Submit(ctx, Transfer{Endpoint: 0, Direction: DirIn, Setup: &setup, Length: 18})
	if err != nil || r.Status != StatusOK || r.Actual != 18 || binary.LittleEndian.Uint16(r.Data[8:]) != LoopbackVendor {
		t.Fatalf("device descriptor %+v %v", r, err)
	}
	vendor := [8]byte{0xc0, 1, 0, 0, 0, 0, 1, 0}
	if r, err := c.Submit(ctx, Transfer{Direction: DirIn, Setup: &vendor, Length: 1}); err != nil || r.Status != StatusStall {
		t.Fatalf("vendor request %+v %v", r, err)
	}
	if r, err := c.Submit(ctx, Transfer{Endpoint: 1, Direction: DirOut, Out: []byte("hello usb")}); err != nil || r.Status != StatusOK || r.Actual != 9 || r.Data != nil {
		t.Fatalf("bulk out %+v %v", r, err)
	}
	if r, err := c.Submit(ctx, Transfer{Endpoint: 1, Direction: DirIn, Length: 512}); err != nil || string(r.Data) != "hello usb" || r.Actual != 9 {
		t.Fatalf("bulk in %+v %v", r, err)
	}
}

// Transfers on different endpoints run at once; a pending IN does not hold up an OUT.
func TestClientRunsTransfersConcurrently(t *testing.T) {
	c := newClient(t)
	got := make(chan Result, 1)
	go func() {
		r, _ := c.Submit(context.Background(), Transfer{Endpoint: 1, Direction: DirIn, Length: 512})
		got <- r
	}()
	time.Sleep(50 * time.Millisecond)
	if _, err := c.Submit(context.Background(), Transfer{Endpoint: 1, Direction: DirOut, Out: []byte("late")}); err != nil {
		t.Fatal(err)
	}
	select {
	case r := <-got:
		if string(r.Data) != "late" {
			t.Fatalf("in %+v", r)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("pending IN never completed")
	}
}

// A cancelled transfer is unlinked, and the connection keeps working.
func TestClientUnlinksOnCancel(t *testing.T) {
	c := newClient(t)
	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()
	if _, err := c.Submit(ctx, Transfer{Endpoint: 1, Direction: DirIn, Length: 512}); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("cancel: %v", err)
	}
	if _, err := c.Submit(context.Background(), Transfer{Endpoint: 1, Direction: DirOut, Out: []byte("x")}); err != nil {
		t.Fatal(err)
	}
	// The unlinked IN must not swallow this data.
	if r, err := c.Submit(context.Background(), Transfer{Endpoint: 1, Direction: DirIn, Length: 512}); err != nil || string(r.Data) != "x" {
		t.Fatalf("after unlink %+v %v", r, err)
	}
}

func TestClientFailsPendingWhenClosed(t *testing.T) {
	c := newClient(t)
	errc := make(chan error, 1)
	go func() {
		_, err := c.Submit(context.Background(), Transfer{Endpoint: 1, Direction: DirIn, Length: 512})
		errc <- err
	}()
	time.Sleep(50 * time.Millisecond)
	c.Close()
	select {
	case err := <-errc:
		if !errors.Is(err, ErrClosed) {
			t.Fatalf("pending: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("pending transfer not failed")
	}
	if _, err := c.Submit(context.Background(), Transfer{Endpoint: 1, Direction: DirOut, Out: []byte("x")}); !errors.Is(err, ErrClosed) {
		t.Fatalf("after close: %v", err)
	}
	if !errors.Is(c.Err(), ErrClosed) {
		t.Fatalf("err %v", c.Err())
	}
}

func TestClientRefusesOversizedTransfers(t *testing.T) {
	c := newClient(t)
	if _, err := c.Submit(context.Background(), Transfer{Endpoint: 1, Direction: DirIn, Length: MaxTransfer + 1}); !errors.Is(err, ErrProtocol) {
		t.Fatalf("oversized: %v", err)
	}
	if _, err := c.Submit(context.Background(), Transfer{Endpoint: 16, Direction: DirIn}); !errors.Is(err, ErrProtocol) {
		t.Fatalf("endpoint 16: %v", err)
	}
}
