package usbip

import (
	"context"
	"errors"
	"fmt"
	"io"
	"sync"
	"time"
)

// Client sends URBs for one imported device and matches the replies: the importer's side of
// USB/IP in user space, for systems whose kernel has no USB/IP importer (macOS). The import
// handshake happened before (Import); rw then carries only URB messages.
type Client struct {
	rw    io.ReadWriteCloser
	devID uint32

	wmu sync.Mutex // one message at a time on rw

	mu      sync.Mutex
	seq     uint32
	pending map[uint32]*call // by the submit's sequence number
	unlinks map[uint32]*call // by the unlink's sequence number
	err     error            // set once the connection is gone
	done    chan struct{}
}

type call struct {
	in       bool
	reply    chan Result
	unlinked bool
}

// Result is one finished transfer.
type Result struct {
	// Status is 0 or a negative errno (StatusStall, StatusUnlinked …), as USB/IP reports it.
	Status int32
	// Actual is the number of bytes transferred; Data holds them for IN transfers.
	Actual int
	Data   []byte
}

// ErrClosed means the device's connection is gone: every pending and later transfer fails.
var ErrClosed = errors.New("usbip: connection closed")

// unlinkWait bounds how long a cancelled transfer waits for the exporter's answer to CMD_UNLINK.
var unlinkWait = 5 * time.Second

// NewClient reads replies on rw until it is closed. devID is the imported device's (Device.DevID).
func NewClient(rw io.ReadWriteCloser, devID uint32) *Client {
	c := &Client{rw: rw, devID: devID, pending: map[uint32]*call{}, unlinks: map[uint32]*call{}, done: make(chan struct{})}
	go c.read()
	return c
}

// Done is closed when the connection is gone.
func (c *Client) Done() <-chan struct{} { return c.done }

// Err is why the connection ended (nil while it is open).
func (c *Client) Err() error {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.err
}

// Close ends the connection; pending transfers fail with ErrClosed.
func (c *Client) Close() error {
	err := c.rw.Close()
	<-c.done
	return err
}

// Transfer is one URB to submit.
type Transfer struct {
	Endpoint  uint8 // number, 0-15
	Direction uint32
	// Setup is set for control transfers (Endpoint 0).
	Setup *[8]byte
	// Out is the data of an OUT transfer; Length the buffer size of an IN one.
	Out      []byte
	Length   int
	Interval int32
}

// Submit sends t and waits for its result. When ctx ends first, it unlinks the URB and returns
// ctx's error, unless the transfer completed meanwhile.
func (c *Client) Submit(ctx context.Context, t Transfer) (Result, error) {
	length := t.Length
	if t.Direction == DirOut {
		length = len(t.Out)
	}
	if t.Endpoint > 15 || length < 0 || length > MaxTransfer {
		return Result{}, fmt.Errorf("%w: endpoint %d, %d bytes", ErrProtocol, t.Endpoint, length)
	}
	u := &URB{Command: CmdSubmit, DevID: c.devID, Direction: t.Direction, Endpoint: uint32(t.Endpoint),
		BufferLength: int32(length), NumPackets: -1, Interval: t.Interval}
	if t.Setup != nil {
		u.Setup = *t.Setup
	}
	if t.Direction == DirOut {
		u.Data = t.Out
	}
	cl := &call{in: t.Direction == DirIn, reply: make(chan Result, 1)}
	c.mu.Lock()
	if c.err != nil {
		c.mu.Unlock()
		return Result{}, c.err
	}
	u.SeqNum = c.next()
	c.pending[u.SeqNum] = cl
	c.mu.Unlock()
	if err := c.write(u); err != nil {
		c.fail(err)
		return Result{}, ErrClosed
	}
	select {
	case r, ok := <-cl.reply:
		if !ok {
			return Result{}, ErrClosed
		}
		return r, nil
	case <-ctx.Done():
	}
	// Unlink it; the answer is either its RET_SUBMIT (it finished first) or our RET_UNLINK.
	c.mu.Lock()
	if c.err != nil {
		c.mu.Unlock()
		return Result{}, ctx.Err()
	}
	if _, still := c.pending[u.SeqNum]; still {
		cl.unlinked = true
		un := &URB{Command: CmdUnlink, DevID: c.devID, Direction: t.Direction, Endpoint: uint32(t.Endpoint), UnlinkSeqNum: u.SeqNum}
		un.SeqNum = c.next()
		c.unlinks[un.SeqNum] = cl
		c.mu.Unlock()
		if err := c.write(un); err != nil {
			c.fail(err)
			return Result{}, ctx.Err()
		}
	} else {
		c.mu.Unlock()
	}
	select {
	case r, ok := <-cl.reply:
		if ok && r.Status != StatusUnlinked {
			return r, nil // completed before the unlink
		}
	case <-time.After(unlinkWait):
	}
	return Result{}, ctx.Err()
}

// next is the next sequence number; 0 is never used (c.mu held).
func (c *Client) next() uint32 {
	c.seq++
	if c.seq == 0 {
		c.seq = 1
	}
	return c.seq
}

func (c *Client) write(u *URB) error {
	c.wmu.Lock()
	defer c.wmu.Unlock()
	return WriteURB(c.rw, u)
}

func (c *Client) read() {
	defer close(c.done)
	in := func(seq uint32) bool {
		c.mu.Lock()
		defer c.mu.Unlock()
		cl := c.pending[seq]
		return cl != nil && cl.in
	}
	for {
		u, err := ReadURB(c.rw, in)
		if err != nil {
			if errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) {
				err = ErrClosed
			}
			c.fail(err)
			return
		}
		switch u.Command {
		case RetSubmit:
			c.mu.Lock()
			cl := c.pending[u.SeqNum]
			delete(c.pending, u.SeqNum)
			c.mu.Unlock()
			if cl == nil {
				continue // an answer to nothing pending: ignore it
			}
			r := Result{Status: u.Status, Actual: int(u.BufferLength), Data: u.Data}
			if !cl.in {
				r.Data = nil
			} else if len(r.Data) < r.Actual {
				r.Actual = len(r.Data)
			}
			cl.reply <- r
		case RetUnlink:
			c.mu.Lock()
			cl := c.unlinks[u.SeqNum]
			delete(c.unlinks, u.SeqNum)
			var gone bool
			if cl != nil {
				for seq, p := range c.pending {
					if p == cl {
						delete(c.pending, seq)
						gone = true
					}
				}
			}
			c.mu.Unlock()
			if gone {
				cl.reply <- Result{Status: StatusUnlinked}
			}
		default:
			c.fail(fmt.Errorf("%w: unexpected command %d", ErrProtocol, u.Command))
			return
		}
	}
}

// fail ends the connection: every pending transfer fails.
func (c *Client) fail(err error) {
	c.mu.Lock()
	if c.err != nil {
		c.mu.Unlock()
		return
	}
	c.err = ErrClosed
	if !errors.Is(err, ErrClosed) {
		c.err = fmt.Errorf("%w: %v", ErrClosed, err)
	}
	pending := c.pending
	c.pending, c.unlinks = map[uint32]*call{}, map[uint32]*call{}
	c.mu.Unlock()
	for _, cl := range pending {
		close(cl.reply)
	}
	_ = c.rw.Close()
}
