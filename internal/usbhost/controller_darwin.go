//go:build darwin

package usbhost

/*
#cgo CFLAGS: -fobjc-arc
#cgo LDFLAGS: -framework Foundation -framework IOKit -framework IOUSBHost
#include <stdint.h>
#include <stdlib.h>
#include "controller_darwin.h"
*/
import "C"

import (
	"fmt"
	"runtime/cgo"
	"strings"
	"sync"
	"unsafe"

	"github.com/xrdavies/mobd/internal/usbip"
)

// macController presents one device through a user-space host controller (controller_darwin.m).
type macController struct {
	h      cgo.Handle
	engine *Engine
	ev     Events

	mu     sync.Mutex
	ci     unsafe.Pointer
	closed bool
	tasks  map[uintptr]func()
	next   uintptr

	enumerated sync.Once
}

// NewOSController creates the virtual controller for d (macOS 15 and later, with the
// host-controller entitlement).
func NewOSController(d usbip.Device, c *usbip.Client, ev Events) (Controller, error) {
	m := &macController{ev: ev, tasks: map[uintptr]func(){}}
	m.engine = NewEngine(c, m.post)
	m.h = cgo.NewHandle(m)
	errbuf := (*C.char)(C.calloc(512, 1))
	defer C.free(unsafe.Pointer(errbuf))
	m.mu.Lock()
	ci := C.mob_ci_new(C.uintptr_t(m.h), C.int(d.Speed), errbuf, 512)
	if ci == nil {
		m.mu.Unlock()
		m.h.Delete()
		return nil, fmt.Errorf("macOS refused the virtual USB controller: %s", C.GoString(errbuf))
	}
	m.ci = ci
	m.mu.Unlock()
	return m, nil
}

// post runs f on the controller's queue.
func (m *macController) post(f func()) {
	m.mu.Lock()
	if m.closed || m.ci == nil {
		m.mu.Unlock()
		return
	}
	m.next++
	token := m.next
	m.tasks[token] = f
	ci := m.ci
	m.mu.Unlock()
	C.mob_ci_post(ci, C.uintptr_t(token))
}

func (m *macController) Close() {
	m.mu.Lock()
	if m.closed {
		m.mu.Unlock()
		return
	}
	m.closed = true
	ci := m.ci
	m.tasks = map[uintptr]func(){}
	m.mu.Unlock()
	if ci != nil {
		C.mob_ci_destroy(ci) // calls mobCIClosing on the queue, then drains it
	}
	m.h.Delete()
}

func controllerOf(h C.uintptr_t) *macController {
	m, _ := cgo.Handle(h).Value().(*macController)
	return m
}

// The callbacks below run on the controller's queue.

//export mobCIRun
func mobCIRun(h C.uintptr_t, token C.uintptr_t) {
	m := controllerOf(h)
	m.mu.Lock()
	f := m.tasks[uintptr(token)]
	delete(m.tasks, uintptr(token))
	m.mu.Unlock()
	if f != nil {
		f()
	}
}

//export mobCIClosing
func mobCIClosing(h C.uintptr_t) { controllerOf(h).engine.Close() }

//export mobCIDeviceCreated
func mobCIDeviceCreated(h C.uintptr_t, addr C.uint8_t, uuid *C.char) {
	m := controllerOf(h)
	id := C.GoString(uuid)
	if i := strings.IndexByte(id, '-'); i > 0 {
		id = id[:i]
	}
	m.enumerated.Do(func() {
		if m.ev.Enumerated != nil {
			m.ev.Enumerated(fmt.Sprintf("usb-%s-%d", strings.ToLower(id), uint8(addr)))
		}
	})
}

//export mobCIDeviceDestroyed
func mobCIDeviceDestroyed(h C.uintptr_t, addr C.uint8_t) {
	controllerOf(h).engine.RemoveDevice(uint8(addr))
}

//export mobCIDevicePaused
func mobCIDevicePaused(h C.uintptr_t, addr C.uint8_t) {
	controllerOf(h).engine.PauseDevice(uint8(addr))
}

//export mobCIEndpointCreated
func mobCIEndpointCreated(h C.uintptr_t, key C.uint16_t, ep unsafe.Pointer) {
	controllerOf(h).engine.AddEndpoint(uint16(key), macRing{ep})
}

//export mobCIEndpointRemoved
func mobCIEndpointRemoved(h C.uintptr_t, key C.uint16_t) {
	controllerOf(h).engine.RemoveEndpoint(uint16(key))
}

//export mobCIEndpointPaused
func mobCIEndpointPaused(h C.uintptr_t, key C.uint16_t) {
	controllerOf(h).engine.PauseEndpoint(uint16(key))
}

//export mobCIEndpointReset
func mobCIEndpointReset(h C.uintptr_t, key C.uint16_t) {
	controllerOf(h).engine.ResetEndpoint(uint16(key))
}

//export mobCIDoorbell
func mobCIDoorbell(h C.uintptr_t, key C.uint16_t) { controllerOf(h).engine.Doorbell(uint16(key)) }

// macRing is an IOUSBHostCIEndpointStateMachine, kept alive by the controller until the endpoint
// is removed from the Engine.
type macRing struct{ ep unsafe.Pointer }

func (r macRing) Active() bool { return C.mob_ep_active(r.ep) != 0 }

func (r macRing) Current() Message {
	var control, data0 C.uint32_t
	var data1 C.uint64_t
	if C.mob_ep_current(r.ep, &control, &data0, &data1) == 0 {
		return Message{}
	}
	return decode(uint32(control), uint32(data0), uint64(data1))
}

func (r macRing) Read(n int) []byte {
	if n <= 0 {
		return nil
	}
	buf := make([]byte, n)
	got := C.mob_ep_read(r.ep, unsafe.Pointer(&buf[0]), C.int(n))
	return buf[:int(got)]
}

func (r macRing) Complete(st Status, in []byte, actual int) bool {
	var src unsafe.Pointer
	if len(in) > 0 {
		src = unsafe.Pointer(&in[0])
	}
	return C.mob_ep_complete(r.ep, C.int(st), src, C.int(len(in)), C.int(actual)) != 0
}
