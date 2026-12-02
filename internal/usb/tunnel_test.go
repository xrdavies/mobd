package usb

import (
	"context"
	"net"
	"sync"
	"testing"
	"time"

	"github.com/xrdavies/mobd/internal/usbip"
)

// pipeTunnel is the client's end of a tunnel, with the exporter (an emulated device) on the other
// side of an in-memory connection.
type pipeTunnel struct {
	c      net.Conn
	mu     sync.Mutex
	states []string
}

func newTunnel(t *testing.T, exporter usbip.EmulatedDevice) *pipeTunnel {
	a, b := net.Pipe()
	t.Cleanup(func() { a.Close(); b.Close() })
	go usbip.Serve(b, exporter)
	return &pipeTunnel{c: a}
}

func (p *pipeTunnel) Read(ctx context.Context) ([]byte, error) {
	buf := make([]byte, 32<<10)
	type res struct {
		n   int
		err error
	}
	got := make(chan res, 1)
	go func() { n, err := p.c.Read(buf); got <- res{n, err} }()
	select {
	case r := <-got:
		return buf[:r.n], r.err
	case <-ctx.Done():
		p.c.Close()
		return nil, ctx.Err()
	}
}

func (p *pipeTunnel) Write(ctx context.Context, b []byte) error { _, err := p.c.Write(b); return err }
func (p *pipeTunnel) Ping(context.Context) error                { return nil }

func (p *pipeTunnel) Status(_ context.Context, s Session) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.states = append(p.states, s.State)
	return nil
}

func (p *pipeTunnel) sawState(state string) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	for _, s := range p.states {
		if s == state {
			return true
		}
	}
	return false
}

func waitState(t *testing.T, m *Manager, client, id, state string) Session {
	t.Helper()
	for deadline := time.Now().Add(5 * time.Second); time.Now().Before(deadline); time.Sleep(10 * time.Millisecond) {
		if s, err := m.Get(client, id); err == nil && s.State == state {
			return s
		}
	}
	s, _ := m.Get(client, id)
	t.Fatalf("session %s: %s (%s), want %s", id, s.State, s.Reason, state)
	return s
}
