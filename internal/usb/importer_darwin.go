//go:build darwin

package usb

import (
	"errors"
	"fmt"
	"io"
	"log"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/xrdavies/mobd/internal/usbhost"
	"github.com/xrdavies/mobd/internal/usbip"
)

// NewImporter returns macOS's importer: the USB receiver app (MobUSB.app), which carries Apple's
// host-controller entitlement and presents each device through a user-space USB host controller
// (docs/macos-usb-importer.md). mobd starts it on the first attach and stops it a minute after
// the last detach.
func NewImporter() Importer {
	return &macImporter{replies: map[int]chan usbhost.Msg{}, locations: map[int]string{}, attached: map[int]bool{}}
}

const (
	hostControllerEntitlement = "com.apple.developer.usb.host-controller-interface"
	receiverEnv               = "MOBD_USB_RECEIVER"
	receiverIdle              = time.Minute
)

var (
	attachWait = 20 * time.Second
	detachWait = 10 * time.Second
)

type macImporter struct {
	mu        sync.Mutex
	conn      *usbhost.Conn
	replies   map[int]chan usbhost.Msg
	locations map[int]string
	attached  map[int]bool
	next      int
	idle      *time.Timer
}

// receiverPath is MobUSB.app: $MOBD_USB_RECEIVER, else installed next to mobd
// (<install-dir>/../lib/mobd/MobUSB.app), else beside it (a development build: bin/MobUSB.app).
func receiverPath() string {
	var candidates []string
	if p := os.Getenv(receiverEnv); p != "" {
		candidates = append(candidates, p)
	}
	if exe, err := os.Executable(); err == nil {
		if real, err := filepath.EvalSymlinks(exe); err == nil {
			exe = real
		}
		dir := filepath.Dir(exe)
		candidates = append(candidates, filepath.Join(dir, "..", "lib", "mobd", "MobUSB.app"), filepath.Join(dir, "MobUSB.app"))
	}
	for _, c := range candidates {
		if info, err := os.Stat(receiverBinary(c)); err == nil && info.Mode().IsRegular() {
			return filepath.Clean(c)
		}
	}
	return ""
}

func receiverBinary(app string) string { return filepath.Join(app, "Contents", "MacOS", "mobd-usb") }

func (i *macImporter) Backend() string { return "iousbhost" }

func (i *macImporter) Ready() (bool, string) {
	app := receiverPath()
	if app == "" {
		return false, "the USB receiver (MobUSB.app) is not installed: run `mobd usb setup` on this computer"
	}
	if out, err := exec.Command("/usr/bin/codesign", "--verify", "--strict", app).CombinedOutput(); err != nil {
		return false, fmt.Sprintf("the USB receiver's signature is not valid (%s): run `mobd usb setup` on this computer", firstLine(string(out)))
	}
	out, _ := exec.Command("/usr/bin/codesign", "-d", "--entitlements", "-", "--xml", app).Output()
	if !strings.Contains(string(out), hostControllerEntitlement) {
		return false, "the USB receiver at " + app + " is built without Apple's USB host-controller entitlement (a development build: make usb-receiver with USB_SIGN_IDENTITY and USB_PROFILE)"
	}
	return true, ""
}

func firstLine(s string) string {
	for i, c := range s {
		if c == '\n' {
			return s[:i]
		}
	}
	return s
}

// start runs the receiver if it is not running (i.mu held).
func (i *macImporter) start() error {
	if i.conn != nil {
		return nil
	}
	app := receiverPath()
	if app == "" {
		return errors.New("the USB receiver (MobUSB.app) is not installed")
	}
	ours, theirs, err := usbhost.PairFiles()
	if err != nil {
		return err
	}
	cmd := exec.Command(receiverBinary(app), "serve")
	cmd.ExtraFiles = []*os.File{theirs} // fd 3
	cmd.Stdout, cmd.Stderr = logWriter{}, logWriter{}
	if err := cmd.Start(); err != nil {
		ours.Close()
		theirs.Close()
		return fmt.Errorf("start the USB receiver: %w", err)
	}
	theirs.Close()
	conn, err := usbhost.NewConn(ours)
	if err != nil {
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
		return err
	}
	i.conn = conn
	go i.read(conn, cmd)
	log.Printf("usb: started the USB receiver %s (pid %d)", app, cmd.Process.Pid)
	return nil
}

type logWriter struct{}

func (logWriter) Write(p []byte) (int, error) {
	log.Printf("usb receiver: %s", firstLine(string(p)))
	return len(p), nil
}

// read handles the receiver's messages until it exits.
func (i *macImporter) read(conn *usbhost.Conn, cmd *exec.Cmd) {
	for {
		m, fd, err := conn.Recv()
		if fd >= 0 {
			os.NewFile(uintptr(fd), "").Close()
		}
		if err != nil {
			i.mu.Lock()
			if i.conn == conn {
				i.conn = nil
			}
			for port, ch := range i.replies {
				ch <- usbhost.Msg{Op: "error", Port: port, Reason: "the USB receiver stopped"}
				delete(i.replies, port)
			}
			i.attached, i.locations = map[int]bool{}, map[int]string{}
			i.mu.Unlock()
			conn.Close()
			if werr := cmd.Wait(); werr != nil && !errors.Is(err, io.EOF) {
				log.Printf("usb: the USB receiver exited: %v", werr)
			}
			return
		}
		i.mu.Lock()
		switch m.Op {
		case "enumerated":
			i.locations[m.Port] = m.Location
		case "gone":
			delete(i.attached, m.Port)
			delete(i.locations, m.Port)
			log.Printf("usb: the receiver removed port %d: %s", m.Port, m.Reason)
		default:
			if ch := i.replies[m.Port]; ch != nil {
				delete(i.replies, m.Port)
				ch <- m
			}
		}
		i.mu.Unlock()
	}
}

// request sends m (with fd) and waits for the receiver's answer for its port.
func (i *macImporter) request(m usbhost.Msg, fd int, wait time.Duration) (usbhost.Msg, error) {
	i.mu.Lock()
	if err := i.start(); err != nil {
		i.mu.Unlock()
		return usbhost.Msg{}, err
	}
	if i.idle != nil {
		i.idle.Stop()
		i.idle = nil
	}
	ch := make(chan usbhost.Msg, 1)
	i.replies[m.Port] = ch
	conn := i.conn
	i.mu.Unlock()
	if err := conn.Send(m, fd); err != nil {
		i.mu.Lock()
		delete(i.replies, m.Port)
		i.mu.Unlock()
		return usbhost.Msg{}, fmt.Errorf("USB receiver: %w", err)
	}
	select {
	case r := <-ch:
		if r.Op == "error" {
			return r, errors.New(r.Reason)
		}
		return r, nil
	case <-time.After(wait):
		i.mu.Lock()
		delete(i.replies, m.Port)
		i.mu.Unlock()
		return usbhost.Msg{}, fmt.Errorf("the USB receiver did not answer %s within %s", m.Op, wait)
	}
}

func (i *macImporter) Attach(fd int, d usbip.Device) (int, error) {
	i.mu.Lock()
	i.next++
	port := i.next
	i.mu.Unlock()
	if _, err := i.request(usbhost.Msg{Op: "attach", Port: port, Device: &d}, fd, attachWait); err != nil {
		i.stopWhenIdle()
		return 0, err
	}
	i.mu.Lock()
	i.attached[port] = true
	i.mu.Unlock()
	return port, nil
}

func (i *macImporter) LocalBusID(port int) (string, error) {
	i.mu.Lock()
	defer i.mu.Unlock()
	return i.locations[port], nil
}

func (i *macImporter) Detach(port int) error {
	i.mu.Lock()
	on := i.attached[port]
	i.mu.Unlock()
	if !on {
		return nil // already removed (the connection closed or the receiver stopped)
	}
	_, err := i.request(usbhost.Msg{Op: "detach", Port: port}, -1, detachWait)
	i.mu.Lock()
	delete(i.attached, port)
	delete(i.locations, port)
	i.mu.Unlock()
	i.stopWhenIdle()
	return err
}

// Busy: mounted volumes are not checked on macOS yet (docs/macos-usb-importer.md, phase 3).
func (i *macImporter) Busy(int) string { return "" }

// stopWhenIdle stops the receiver a while after its last device.
func (i *macImporter) stopWhenIdle() {
	i.mu.Lock()
	defer i.mu.Unlock()
	if len(i.attached) > 0 || i.conn == nil || i.idle != nil {
		return
	}
	conn := i.conn
	i.idle = time.AfterFunc(receiverIdle, func() {
		i.mu.Lock()
		defer i.mu.Unlock()
		if len(i.attached) == 0 && i.conn == conn {
			i.conn = nil
			i.idle = nil
			conn.Close() // the receiver exits when its connection closes
		}
	})
}

// On macOS, mobd usb setup and remove install and remove the receiver (cmd/mobd/usb.go); there is
// no root helper.
var errNoSetup = errors.New("macOS has no USB helper: mobd usb setup installs the USB receiver")

func SetupUser() (int, error)     { return 0, errNoSetup }
func Setup(int, io.Writer) error  { return errNoSetup }
func Remove(int, io.Writer) error { return errNoSetup }
func RunHelper(int, string) error { return errNoSetup }
func HelperSocket(int) string     { return "" }
