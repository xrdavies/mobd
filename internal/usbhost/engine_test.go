package usbhost

import (
	"net"
	"sync"
	"testing"
	"time"

	"github.com/xrdavies/mobd/internal/usbip"
)

// queue runs functions one at a time, like the controller's dispatch queue.
type queue struct{ c chan func() }

func newQueue(t *testing.T) *queue {
	q := &queue{c: make(chan func(), 64)}
	done := make(chan struct{})
	go func() {
		defer close(done)
		for f := range q.c {
			f()
		}
	}()
	t.Cleanup(func() { close(q.c); <-done })
	return q
}

func (q *queue) post(f func()) { q.c <- f }

// sync runs f on the queue and waits for it.
func (q *queue) sync(f func()) {
	done := make(chan struct{})
	q.c <- func() { f(); close(done) }
	<-done
}

type message struct {
	Message
	buf []byte // the message's data buffer (OUT data, or room for IN data)
}

type completion struct {
	kind   Kind
	status Status
	actual int
	data   []byte
}

// ring is a fake endpoint ring: messages are appended by the test, and like Apple's state
// machine it halts after an unsuccessful completion.
type ring struct {
	mu     sync.Mutex
	msgs   []message
	halted bool
	done   []completion
	notify chan struct{}
}

func newRing() *ring { return &ring{notify: make(chan struct{}, 64)} }

func (r *ring) add(m ...message) {
	r.mu.Lock()
	r.msgs = append(r.msgs, m...)
	r.mu.Unlock()
}

func (r *ring) Active() bool { r.mu.Lock(); defer r.mu.Unlock(); return !r.halted }

func (r *ring) Current() Message {
	r.mu.Lock()
	defer r.mu.Unlock()
	if len(r.msgs) == 0 {
		return Message{}
	}
	return r.msgs[0].Message
}

func (r *ring) Read(n int) []byte {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]byte(nil), r.msgs[0].buf[:min(n, len(r.msgs[0].buf))]...)
}

func (r *ring) Complete(st Status, in []byte, actual int) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	if len(r.msgs) == 0 || r.halted {
		return false
	}
	m := r.msgs[0]
	r.msgs = r.msgs[1:]
	r.done = append(r.done, completion{m.Kind, st, actual, append([]byte(nil), in...)})
	if st != StatusSuccess {
		r.halted = true
	}
	r.notify <- struct{}{}
	return true
}

// wait returns once n messages are completed.
func (r *ring) wait(t *testing.T, n int) []completion {
	t.Helper()
	deadline := time.After(5 * time.Second)
	for {
		r.mu.Lock()
		if len(r.done) >= n {
			out := append([]completion(nil), r.done...)
			r.mu.Unlock()
			return out
		}
		r.mu.Unlock()
		select {
		case <-r.notify:
		case <-deadline:
			r.mu.Lock()
			defer r.mu.Unlock()
			t.Fatalf("waited for %d completions, have %+v", n, r.done)
		}
	}
}

func setup(b ...byte) message {
	var s [8]byte
	copy(s[:], b)
	return message{Message: Message{Kind: KindSetup, Setup: s}}
}

func normal(n int, data ...byte) message {
	buf := make([]byte, n)
	copy(buf, data)
	return message{Message: Message{Kind: KindNormal, Length: n}, buf: buf}
}

var status = message{Message: Message{Kind: KindStatus}}

func newEngine(t *testing.T) (*Engine, *queue) {
	t.Helper()
	ours, theirs := net.Pipe()
	go usbip.Serve(theirs, &usbip.Loopback{BusID: "1-2"})
	d, err := usbip.Import(ours, "1-2")
	if err != nil {
		t.Fatal(err)
	}
	c := usbip.NewClient(ours, d.DevID())
	q := newQueue(t)
	e := NewEngine(c, q.post)
	t.Cleanup(func() { q.sync(e.Close); c.Close() })
	return e, q
}

func TestControlTransfersRunTheirStages(t *testing.T) {
	e, q := newEngine(t)
	r := newRing()
	q.sync(func() { e.AddEndpoint(Key(1, 0), r) })

	// GET_DESCRIPTOR(device): setup, an 18-byte IN data stage, status.
	r.add(setup(0x80, 6, 0, 1, 0, 0, 18, 0), normal(18), status)
	q.sync(func() { e.Doorbell(Key(1, 0)) })
	got := r.wait(t, 3)
	if got[0].kind != KindSetup || got[1].status != StatusSuccess || got[1].actual != 18 || got[1].data[8] != 0x09 || got[2].kind != KindStatus || got[2].status != StatusSuccess {
		t.Fatalf("get descriptor %+v", got)
	}

	// SET_CONFIGURATION: no data stage, so the status stage carries the request.
	r.add(setup(0x00, 9, 1, 0, 0, 0, 0, 0), status)
	q.sync(func() { e.Doorbell(Key(1, 0)) })
	if got := r.wait(t, 5); got[4].kind != KindStatus || got[4].status != StatusSuccess {
		t.Fatalf("set configuration %+v", got[3:])
	}

	// A request the device stalls halts the endpoint; its status stage waits for a reset.
	r.add(setup(0xc0, 1, 0, 0, 0, 0, 1, 0), normal(1), status)
	q.sync(func() { e.Doorbell(Key(1, 0)) })
	got = r.wait(t, 7)
	if got[6].kind != KindNormal || got[6].status != StatusStallError || r.Active() {
		t.Fatalf("stall %+v", got[5:])
	}
	if r.Current().Kind != KindStatus {
		t.Fatal("the status stage of a stalled request was consumed")
	}
}

func TestBulkTransfersEcho(t *testing.T) {
	e, q := newEngine(t)
	out, in := newRing(), newRing()
	q.sync(func() { e.AddEndpoint(Key(1, 0x01), out); e.AddEndpoint(Key(1, 0x81), in) })

	in.add(normal(512))
	q.sync(func() { e.Doorbell(Key(1, 0x81)) }) // pending until data arrives
	out.add(normal(9, []byte("hello usb")...))
	q.sync(func() { e.Doorbell(Key(1, 0x01)) })
	if got := out.wait(t, 1); got[0].status != StatusSuccess || got[0].actual != 9 {
		t.Fatalf("out %+v", got)
	}
	if got := in.wait(t, 1); got[0].status != StatusSuccess || string(got[0].data) != "hello usb" || got[0].actual != 9 {
		t.Fatalf("in %+v", got)
	}
}

// A paused endpoint's URB is unlinked; the next doorbell sends its message again, once.
func TestPauseUnlinksAndTheMessageIsSentAgain(t *testing.T) {
	e, q := newEngine(t)
	out, in := newRing(), newRing()
	q.sync(func() { e.AddEndpoint(Key(1, 0x01), out); e.AddEndpoint(Key(1, 0x81), in) })
	in.add(normal(512))
	q.sync(func() { e.Doorbell(Key(1, 0x81)) })
	time.Sleep(50 * time.Millisecond)
	q.sync(func() { e.PauseEndpoint(Key(1, 0x81)) })
	time.Sleep(100 * time.Millisecond)
	in.mu.Lock()
	if len(in.done) != 0 {
		t.Fatalf("paused transfer completed %+v", in.done)
	}
	in.mu.Unlock()

	q.sync(func() { e.Doorbell(Key(1, 0x81)) })
	out.add(normal(2, 'h', 'i'))
	q.sync(func() { e.Doorbell(Key(1, 0x01)) })
	if got := in.wait(t, 1); string(got[0].data) != "hi" || len(got) != 1 {
		t.Fatalf("after pause %+v", got)
	}
}

func TestLinksAndUnsupportedMessages(t *testing.T) {
	e, q := newEngine(t)
	r := newRing()
	q.sync(func() { e.AddEndpoint(Key(1, 0x81), r) })
	r.add(message{Message: Message{Kind: KindLink, NeedsResponse: true}}, message{Message: Message{Kind: KindIsochronous, Length: 8}})
	q.sync(func() { e.Doorbell(Key(1, 0x81)) })
	got := r.wait(t, 2)
	if got[0].kind != KindLink || got[0].status != StatusSuccess || got[1].kind != KindIsochronous || got[1].status != StatusError {
		t.Fatalf("%+v", got)
	}
}

// When the connection to the exporter is gone, transfers complete as offline.
func TestLostConnectionCompletesOffline(t *testing.T) {
	ours, theirs := net.Pipe()
	go usbip.Serve(theirs, &usbip.Loopback{BusID: "1-2"})
	d, _ := usbip.Import(ours, "1-2")
	c := usbip.NewClient(ours, d.DevID())
	q := newQueue(t)
	e := NewEngine(c, q.post)
	r := newRing()
	q.sync(func() { e.AddEndpoint(Key(1, 0x81), r) })
	r.add(normal(512))
	q.sync(func() { e.Doorbell(Key(1, 0x81)) })
	time.Sleep(50 * time.Millisecond)
	c.Close()
	if got := r.wait(t, 1); got[0].status != StatusOffline {
		t.Fatalf("%+v", got)
	}
}

func TestDecodeTransferMessages(t *testing.T) {
	const valid = 1 << 15
	m := decode(0x38|valid|1<<14, 0, 0x0012_0000_0100_0680) // GET_DESCRIPTOR(device), 18 bytes, no response
	if m.Kind != KindSetup || m.NeedsResponse || m.Setup != [8]byte{0x80, 6, 0, 1, 0, 0, 0x12, 0} {
		t.Fatalf("setup %+v", m)
	}
	if m := decode(0x39|valid, 512, 0xdead); m.Kind != KindNormal || m.Length != 512 || !m.NeedsResponse {
		t.Fatalf("normal %+v", m)
	}
	if m := decode(0x3c|valid, 0, 0); m.Kind != KindLink {
		t.Fatalf("link %+v", m)
	}
	if m := decode(0x39, 512, 0); m.Kind != KindNone {
		t.Fatalf("not valid %+v", m)
	}
}
