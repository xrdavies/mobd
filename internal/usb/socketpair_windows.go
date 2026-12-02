//go:build windows

package usb

import (
	"errors"
	"net"
	"time"
)

// socketPair connects the importer's end to the tunnel's. Windows has no socket pair Go can use,
// so it is a loopback TCP connection; the listener takes one connection, which must be the one
// dialed here (its address is checked), and closes.
func socketPair() (kernel, bridge stream, err error) {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return nil, nil, err
	}
	defer l.Close()
	type accepted struct {
		c   net.Conn
		err error
	}
	got := make(chan accepted, 1)
	go func() {
		_ = l.(*net.TCPListener).SetDeadline(time.Now().Add(5 * time.Second))
		c, err := l.Accept()
		got <- accepted{c, err}
	}()
	dialed, err := net.DialTimeout("tcp", l.Addr().String(), 5*time.Second)
	if err != nil {
		return nil, nil, err
	}
	a := <-got
	if a.err != nil {
		dialed.Close()
		return nil, nil, a.err
	}
	if a.c.RemoteAddr().String() != dialed.LocalAddr().String() {
		a.c.Close()
		dialed.Close()
		return nil, nil, errors.New("another program connected to mobd's USB port first")
	}
	return dialed.(*net.TCPConn), a.c.(*net.TCPConn), nil
}
