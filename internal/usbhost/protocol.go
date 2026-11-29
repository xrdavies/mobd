//go:build unix

package usbhost

import (
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"sync"

	"golang.org/x/sys/unix"

	"github.com/xrdavies/mobd/internal/usbip"
)

// Msg is one message between mobd and the receiver, over a Unix socket pair mobd creates when it
// starts the receiver (docs/macos-usb-importer.md, "mobd ⇄ receiver protocol"). An attach carries
// the device's connected USB/IP socket, after mobd's import handshake.
type Msg struct {
	// Op: mobd sends attach and detach; the receiver answers attached, detached or error, and
	// sends enumerated and gone on its own.
	Op     string        `json:"op"`
	Port   int           `json:"port,omitempty"`
	Device *usbip.Device `json:"device,omitempty"`
	// Location is where macOS shows the device, once it enumerated it (enumerated).
	Location string `json:"location,omitempty"`
	Reason   string `json:"reason,omitempty"`
}

const maxMsg = 64 << 10

// Conn sends and receives Msgs, each with at most one file descriptor. Messages are a 4-byte
// length and JSON; a descriptor travels with the length.
type Conn struct {
	c   *net.UnixConn
	wmu sync.Mutex
}

// NewConn uses f, one end of a SOCK_STREAM Unix socket pair; f is closed with the Conn.
func NewConn(f *os.File) (*Conn, error) {
	defer f.Close()
	c, err := net.FileConn(f)
	if err != nil {
		return nil, err
	}
	uc, ok := c.(*net.UnixConn)
	if !ok {
		c.Close()
		return nil, errors.New("usbhost: not a Unix socket")
	}
	return &Conn{c: uc}, nil
}

// PairFiles returns a connected socket pair: mobd keeps one end (NewConn) and the receiver
// inherits the other.
func PairFiles() (a, b *os.File, err error) {
	fds, err := unix.Socketpair(unix.AF_UNIX, unix.SOCK_STREAM, 0)
	if err != nil {
		return nil, nil, err
	}
	unix.CloseOnExec(fds[0])
	unix.CloseOnExec(fds[1])
	return os.NewFile(uintptr(fds[0]), "usb-receiver-a"), os.NewFile(uintptr(fds[1]), "usb-receiver-b"), nil
}

func (c *Conn) Close() error { return c.c.Close() }

// Send writes m; fd ≥ 0 is passed along (the receiver gets its own copy).
func (c *Conn) Send(m Msg, fd int) error {
	body, err := json.Marshal(m)
	if err != nil {
		return err
	}
	if len(body) > maxMsg {
		return fmt.Errorf("usbhost: message of %d bytes", len(body))
	}
	head := make([]byte, 4)
	binary.BigEndian.PutUint32(head, uint32(len(body)))
	var oob []byte
	if fd >= 0 {
		oob = unix.UnixRights(fd)
	}
	c.wmu.Lock()
	defer c.wmu.Unlock()
	if _, _, err := c.c.WriteMsgUnix(head, oob, nil); err != nil {
		return err
	}
	_, err = c.c.Write(body)
	return err
}

// Recv reads one message and the descriptor that came with it (-1 when none). The caller owns
// the descriptor. Not safe for concurrent use.
func (c *Conn) Recv() (Msg, int, error) {
	head := make([]byte, 4)
	oob := make([]byte, unix.CmsgSpace(4*4))
	fd := -1
	for got := 0; got < len(head); {
		n, oobn, _, _, err := c.c.ReadMsgUnix(head[got:], oob)
		if n == 0 && err == nil {
			err = io.EOF
		}
		if err != nil {
			closeFD(fd)
			return Msg{}, -1, err
		}
		got += n
		if oobn > 0 {
			fds, err := rights(oob[:oobn])
			for i, f := range fds {
				if i == 0 && fd < 0 {
					fd = f
				} else {
					unix.Close(f) // only one descriptor per message
				}
			}
			if err != nil {
				closeFD(fd)
				return Msg{}, -1, err
			}
		}
	}
	size := binary.BigEndian.Uint32(head)
	if size > maxMsg {
		closeFD(fd)
		return Msg{}, -1, fmt.Errorf("usbhost: message of %d bytes", size)
	}
	body := make([]byte, size)
	if _, err := io.ReadFull(c.c, body); err != nil {
		closeFD(fd)
		return Msg{}, -1, err
	}
	var m Msg
	if err := json.Unmarshal(body, &m); err != nil {
		closeFD(fd)
		return Msg{}, -1, err
	}
	return m, fd, nil
}

func rights(oob []byte) ([]int, error) {
	msgs, err := unix.ParseSocketControlMessage(oob)
	if err != nil {
		return nil, err
	}
	var fds []int
	for _, m := range msgs {
		f, err := unix.ParseUnixRights(&m)
		if err != nil {
			continue
		}
		fds = append(fds, f...)
	}
	return fds, nil
}

func closeFD(fd int) {
	if fd >= 0 {
		unix.Close(fd)
	}
}
