//go:build unix

package usbhost

import (
	"errors"
	"fmt"
	"log"
	"net"
	"os"
	"sync"

	"github.com/xrdavies/mobd/internal/usbip"
)

// Controller is one virtual host controller presenting one imported device to the OS.
type Controller interface {
	// Close disconnects the device and removes the controller.
	Close()
}

// Events are what a controller reports on its own.
type Events struct {
	// Enumerated: the OS created the device; location names it (shown as the session's local bus ID).
	Enumerated func(location string)
	// Gone: the controller stopped by itself (the OS removed it).
	Gone func(reason string)
}

// NewController presents d, whose URBs go over c (docs/macos-usb-importer.md).
type NewController func(d usbip.Device, c *usbip.Client, ev Events) (Controller, error)

type attachment struct {
	ctrl   Controller
	client *usbip.Client
}

// Serve is the receiver: it attaches and detaches devices as mobd asks on conn, until conn
// closes, then removes them all. Only mobd's sockets are used; the receiver opens no connection.
func Serve(conn *Conn, newController NewController) error {
	var mu sync.Mutex
	ports := map[int]*attachment{}
	send := func(m Msg) {
		if err := conn.Send(m, -1); err != nil {
			log.Printf("usb receiver: send %s: %v", m.Op, err)
		}
	}
	// remove detaches port if it is still attached; false when it was not.
	remove := func(port int) bool {
		mu.Lock()
		a := ports[port]
		delete(ports, port)
		mu.Unlock()
		if a == nil {
			return false
		}
		a.ctrl.Close()
		a.client.Close()
		return true
	}
	defer func() {
		mu.Lock()
		all := make([]int, 0, len(ports))
		for p := range ports {
			all = append(all, p)
		}
		mu.Unlock()
		for _, p := range all {
			remove(p)
		}
	}()
	for {
		m, fd, err := conn.Recv()
		if err != nil {
			return nil // mobd closed the connection (or exited): everything is removed
		}
		switch m.Op {
		case "attach":
			if err := attach(m, fd, &mu, ports, send, remove, newController); err != nil {
				send(Msg{Op: "error", Port: m.Port, Reason: err.Error()})
				continue
			}
			send(Msg{Op: "attached", Port: m.Port})
		case "detach":
			closeFD(fd)
			remove(m.Port)
			send(Msg{Op: "detached", Port: m.Port})
		default:
			closeFD(fd)
			send(Msg{Op: "error", Port: m.Port, Reason: "unknown operation " + m.Op})
		}
	}
}

func attach(m Msg, fd int, mu *sync.Mutex, ports map[int]*attachment, send func(Msg), remove func(int) bool, newController NewController) error {
	if fd < 0 || m.Device == nil {
		closeFD(fd)
		return errors.New("attach needs the device and its socket")
	}
	f := os.NewFile(uintptr(fd), "usbip")
	nc, err := net.FileConn(f)
	f.Close()
	if err != nil {
		return fmt.Errorf("device socket: %w", err)
	}
	mu.Lock()
	_, taken := ports[m.Port]
	mu.Unlock()
	if taken {
		nc.Close()
		return fmt.Errorf("port %d is in use", m.Port)
	}
	client := usbip.NewClient(nc, m.Device.DevID())
	port := m.Port
	var once sync.Once
	gone := func(reason string) {
		once.Do(func() {
			if remove(port) {
				send(Msg{Op: "gone", Port: port, Reason: reason})
			}
		})
	}
	ctrl, err := newController(*m.Device, client, Events{
		Enumerated: func(location string) { send(Msg{Op: "enumerated", Port: port, Location: location}) },
		Gone:       func(reason string) { go gone(reason) },
	})
	if err != nil {
		client.Close()
		return err
	}
	mu.Lock()
	ports[port] = &attachment{ctrl: ctrl, client: client}
	mu.Unlock()
	go func() {
		<-client.Done()
		gone("the device's connection closed")
	}()
	return nil
}
