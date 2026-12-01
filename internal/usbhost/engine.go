// Package usbhost presents an imported USB/IP device to macOS through a user-space USB host
// controller (IOUSBHostControllerInterface), in the receiver app (docs/macos-usb-importer.md).
//
// The controller code (controller_darwin.*) answers macOS's controller, port, device and endpoint
// commands. Engine, here, moves transfers: macOS describes them as messages on each endpoint's
// ring; Engine turns them into URBs on the USB/IP connection and completes the messages with the
// results. Engine is not safe for concurrent use: every method runs on the controller's serial
// queue, and results of URBs come back to that queue through post.
package usbhost

import (
	"context"
	"errors"

	"github.com/xrdavies/mobd/internal/usbip"
)

// Kind is a transfer message's type.
type Kind int

const (
	KindNone   Kind = iota // no valid message: the ring is empty
	KindSetup              // control setup stage: Setup holds the 8 bytes
	KindNormal             // data stage of a control transfer, or a bulk/interrupt transfer
	KindStatus             // control status stage
	KindLink               // link to the next message array
	KindIsochronous
	KindOther
)

// Message is the head message of an endpoint's ring.
type Message struct {
	Kind          Kind
	Setup         [8]byte
	Length        int
	NeedsResponse bool
}

// Status is a transfer completion status (IOUSBHostCIMessageStatus).
type Status int

const (
	StatusSuccess          Status = 1
	StatusOffline          Status = 2
	StatusEndpointStopped  Status = 7
	StatusProtocolError    Status = 8
	StatusTransactionError Status = 9
	StatusOverrunError     Status = 10
	StatusStallError       Status = 11
	StatusError            Status = 13
)

// Ring is one endpoint's transfer messages (an IOUSBHostCIEndpointStateMachine).
type Ring interface {
	// Active reports whether messages may be processed now.
	Active() bool
	// Current is the head message; Kind is KindNone when there is none.
	Current() Message
	// Read returns up to n bytes of the head message's buffer (OUT data).
	Read(n int) []byte
	// Complete writes in (IN data) to the head message's buffer, reports the completion and
	// advances to the next message. false: the ring refused it; stop processing.
	Complete(st Status, in []byte, actual int) bool
}

// Device sends URBs to the imported device (*usbip.Client).
type Device interface {
	Submit(ctx context.Context, t usbip.Transfer) (usbip.Result, error)
}

type stage int

const (
	stageNormal stage = iota
	stageControlData
	stageControlStatus
)

type endpoint struct {
	ring Ring
	// setup is the pending control request; dataDone once its data stage ran.
	setup    *[8]byte
	dataDone bool
	busy     bool // a URB is in flight
	gen      int  // bumped by pause and removal: results of older URBs are dropped
	cancel   context.CancelFunc
}

// Engine moves transfers between macOS's endpoint rings and the USB/IP device.
type Engine struct {
	dev  Device
	post func(func())
	eps  map[uint16]*endpoint
	ctx  context.Context
	stop context.CancelFunc
}

// NewEngine sends dev's URBs; post must run a function on the controller's serial queue.
func NewEngine(dev Device, post func(func())) *Engine {
	ctx, stop := context.WithCancel(context.Background())
	return &Engine{dev: dev, post: post, eps: map[uint16]*endpoint{}, ctx: ctx, stop: stop}
}

// Key identifies an endpoint: the device address and the endpoint address (number | 0x80 for IN).
func Key(device, endpoint uint8) uint16 { return uint16(device)<<8 | uint16(endpoint) }

// AddEndpoint starts tracking an endpoint created by macOS.
func (e *Engine) AddEndpoint(key uint16, r Ring) {
	if old := e.eps[key]; old != nil {
		e.quiesce(old)
	}
	e.eps[key] = &endpoint{ring: r}
}

// RemoveEndpoint stops an endpoint macOS destroyed; its URB in flight is unlinked.
func (e *Engine) RemoveEndpoint(key uint16) {
	if ep := e.eps[key]; ep != nil {
		e.quiesce(ep)
		delete(e.eps, key)
	}
}

// RemoveDevice removes every endpoint of a device address.
func (e *Engine) RemoveDevice(device uint8) {
	for key := range e.eps {
		if uint8(key>>8) == device {
			e.RemoveEndpoint(key)
		}
	}
}

// PauseEndpoint stops processing until the next doorbell; the URB in flight is unlinked and its
// message is sent again then.
func (e *Engine) PauseEndpoint(key uint16) {
	if ep := e.eps[key]; ep != nil {
		e.quiesce(ep)
	}
}

// PauseDevice pauses every endpoint of a device address.
func (e *Engine) PauseDevice(device uint8) {
	for key, ep := range e.eps {
		if uint8(key>>8) == device {
			e.quiesce(ep)
		}
	}
}

// ResetEndpoint clears a halted endpoint's state (its pending control request).
func (e *Engine) ResetEndpoint(key uint16) {
	if ep := e.eps[key]; ep != nil {
		e.quiesce(ep)
		ep.setup, ep.dataDone = nil, false
	}
}

// Doorbell processes new messages on an endpoint's ring.
func (e *Engine) Doorbell(key uint16) {
	if ep := e.eps[key]; ep != nil {
		e.drive(key, ep)
	}
}

// Close unlinks every URB in flight and drops later results.
func (e *Engine) Close() {
	e.stop()
	for _, ep := range e.eps {
		e.quiesce(ep)
	}
}

func (e *Engine) quiesce(ep *endpoint) {
	ep.gen++
	if ep.cancel != nil {
		ep.cancel()
		ep.cancel = nil
	}
	ep.busy = false
}

// drive processes the ring's head messages until one needs a URB, the ring is empty or inactive.
func (e *Engine) drive(key uint16, ep *endpoint) {
	control := key&0x7f == 0
	for !ep.busy && e.ctx.Err() == nil && ep.ring.Active() {
		m := ep.ring.Current()
		var t usbip.Transfer
		var st stage
		switch {
		case m.Kind == KindNone:
			return
		case m.Kind == KindLink:
			// Valid links are followed by the ring itself; one that asks for a response is answered.
			if !m.NeedsResponse || !ep.ring.Complete(StatusSuccess, nil, 0) {
				return
			}
			continue
		case control && m.Kind == KindSetup:
			setup := m.Setup
			ep.setup, ep.dataDone = &setup, false
			if !ep.ring.Complete(StatusSuccess, nil, 0) {
				return
			}
			continue
		case control && m.Kind == KindNormal:
			if ep.setup == nil || ep.dataDone {
				if !ep.ring.Complete(StatusError, nil, 0) {
					return
				}
				continue
			}
			wLength := int(ep.setup[6]) | int(ep.setup[7])<<8
			t, st = e.control(ep, min(m.Length, wLength)), stageControlData
		case control && m.Kind == KindStatus:
			if ep.setup == nil || ep.dataDone {
				// The request ran with its data stage; the status stage is only acknowledged.
				ep.setup, ep.dataDone = nil, false
				if !ep.ring.Complete(StatusSuccess, nil, 0) {
					return
				}
				continue
			}
			t, st = e.control(ep, 0), stageControlStatus
		case !control && m.Kind == KindNormal:
			t = usbip.Transfer{Endpoint: uint8(key & 0x0f), Direction: usbip.DirOut, Length: m.Length}
			if key&0x80 != 0 {
				t.Direction = usbip.DirIn
			} else {
				t.Out = ep.ring.Read(m.Length)
			}
			st = stageNormal
		default:
			// Isochronous transfers (audio, cameras) are not supported, as on Linux's first delivery.
			if !ep.ring.Complete(StatusError, nil, 0) {
				return
			}
			continue
		}
		e.submit(key, ep, t, st)
		return
	}
}

// control is the URB for the pending control request, with length bytes of data.
func (e *Engine) control(ep *endpoint, length int) usbip.Transfer {
	setup := *ep.setup
	t := usbip.Transfer{Endpoint: 0, Setup: &setup, Direction: usbip.DirOut, Length: length}
	if setup[0]&0x80 != 0 {
		t.Direction = usbip.DirIn
	} else if length > 0 {
		t.Out = ep.ring.Read(length)
	}
	return t
}

func (e *Engine) submit(key uint16, ep *endpoint, t usbip.Transfer, st stage) {
	ctx, cancel := context.WithCancel(e.ctx)
	ep.busy, ep.cancel = true, cancel
	gen := ep.gen
	go func() {
		r, err := e.dev.Submit(ctx, t)
		cancel()
		e.post(func() { e.finish(key, gen, st, r, err) })
	}()
}

// finish completes the head message with a URB's result, on the queue.
func (e *Engine) finish(key uint16, gen int, st stage, r usbip.Result, err error) {
	ep := e.eps[key]
	if ep == nil || ep.gen != gen || e.ctx.Err() != nil {
		return // paused, removed or closed meanwhile: the message is sent again or dropped
	}
	ep.busy, ep.cancel = false, nil
	status := statusOf(r, err)
	if status == 0 {
		return // unlinked by the exporter: leave the message for the next doorbell
	}
	switch st {
	case stageControlData:
		ep.dataDone = true
		if status != StatusSuccess {
			ep.setup = nil
		}
	case stageControlStatus:
		ep.setup, ep.dataDone = nil, false
	}
	if !ep.ring.Complete(status, r.Data, r.Actual) {
		return
	}
	e.drive(key, ep)
}

// statusOf maps a URB result to a completion status; 0 when the URB was unlinked.
func statusOf(r usbip.Result, err error) Status {
	if err != nil {
		if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
			return 0
		}
		return StatusOffline
	}
	switch r.Status {
	case usbip.StatusOK, -121: // -EREMOTEIO: a short packet, which is a success here
		return StatusSuccess
	case usbip.StatusUnlinked:
		return 0
	case usbip.StatusStall:
		return StatusStallError
	case -75: // -EOVERFLOW: babble
		return StatusOverrunError
	case -71, -84: // -EPROTO, -EILSEQ
		return StatusProtocolError
	case -19, -108: // -ENODEV, -ESHUTDOWN: the device is gone
		return StatusOffline
	}
	return StatusTransactionError
}
