//go:build windows

package usb

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/xrdavies/mobd/internal/usbip"
)

// NewImporter returns Windows's importer: usbip-win2's driver, installed by the user
// (docs/windows-usb-importer.md). For each device mobd opens a one-time port on 127.0.0.1, runs
// `usbip attach` against it, answers the driver's import itself and relays the driver's connection
// to the tunnel.
func NewImporter() Importer { return &winImporter{relays: map[int]*relay{}} }

const (
	usbipEnv = "MOBD_USBIP"
	// usbipInstall is where users get the driver.
	usbipInstall = "https://github.com/vadimgrn/usbip-win2/releases"
	readyCache   = 30 * time.Second
)

var (
	attachWait = 30 * time.Second
	// The driver's import arrives on the one-time port while `usbip attach` waits for it.
	importWait = 10 * time.Second
)

type winImporter struct {
	mu     sync.Mutex
	relays map[int]*relay

	readyAt  time.Time
	ready    bool
	readyWhy string
}

// relay carries one device between the driver's connection and the tunnel's end.
type relay struct {
	driver, tunnel io.Closer
	once           sync.Once
}

func (r *relay) close() {
	r.once.Do(func() {
		r.driver.Close()
		r.tunnel.Close()
	})
}

// usbipPath is usbip-win2's usbip.exe: $MOBD_USBIP, else its install folder, else PATH; "" if none.
func usbipPath() string {
	if p := os.Getenv(usbipEnv); p != "" {
		if _, err := os.Stat(p); err != nil {
			return ""
		}
		return p
	}
	for _, dir := range []string{os.Getenv("ProgramFiles"), os.Getenv("ProgramW6432")} {
		if dir == "" {
			continue
		}
		p := filepath.Join(dir, "USBip", "usbip.exe")
		if _, err := os.Stat(p); err == nil {
			return p
		}
	}
	if p, err := exec.LookPath("usbip.exe"); err == nil {
		return p
	}
	return ""
}

// run runs usbip.exe with args, without a console window, and returns its output.
func runUsbip(ctx context.Context, args ...string) (string, error) {
	exe := usbipPath()
	if exe == "" {
		return "", errors.New("usbip-win2 is not installed")
	}
	cmd := exec.CommandContext(ctx, exe, args...)
	cmd.SysProcAttr = &syscall.SysProcAttr{HideWindow: true, CreationFlags: 0x08000000} // CREATE_NO_WINDOW
	var out bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &out
	err := cmd.Run()
	text := strings.TrimSpace(out.String())
	if err != nil {
		if text != "" {
			return text, fmt.Errorf("usbip %s: %s", args[len(args)-1], firstLine(text))
		}
		return text, fmt.Errorf("usbip: %w", err)
	}
	return text, nil
}

func firstLine(s string) string {
	s, _, _ = strings.Cut(s, "\n")
	return strings.TrimSpace(s)
}

func (i *winImporter) Backend() string { return "usbip-win2" }

// Ready: usbip.exe is there and its driver answers (`usbip port`). Checked at most every 30 s.
func (i *winImporter) Ready() (bool, string) {
	i.mu.Lock()
	defer i.mu.Unlock()
	if time.Since(i.readyAt) < readyCache {
		return i.ready, i.readyWhy
	}
	i.ready, i.readyWhy = checkReady()
	i.readyAt = time.Now()
	return i.ready, i.readyWhy
}

func checkReady() (bool, string) {
	if usbipPath() == "" {
		return false, "usbip-win2 is not installed: install it as administrator from " + usbipInstall + ", then restart Windows"
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if _, err := runUsbip(ctx, "port"); err != nil {
		return false, "usbip-win2's driver does not answer (" + err.Error() + "): restart Windows, or reinstall usbip-win2 from " + usbipInstall
	}
	return true, ""
}

// Attach is not used: the manager calls AttachConn.
func (i *winImporter) Attach(int, usbip.Device) (int, error) {
	return 0, errors.New("usbip-win2 attaches a connection, not a file descriptor")
}

// AttachConn attaches d through usbip-win2 and relays its connection to c, the tunnel's end.
func (i *winImporter) AttachConn(c io.ReadWriteCloser, d usbip.Device) (int, error) {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		c.Close()
		return 0, err
	}
	defer l.Close()
	driver := make(chan net.Conn, 1)
	go acceptImport(l.(*net.TCPListener), d, driver)

	ctx, cancel := context.WithTimeout(context.Background(), attachWait)
	defer cancel()
	_, portText, _ := net.SplitHostPort(l.Addr().String())
	out, err := runUsbip(ctx, "--tcp-port", portText, "attach", "--remote", "127.0.0.1", "--bus-id", d.BusID, "--once", "--terse")
	if err != nil {
		c.Close()
		return 0, err
	}
	port, err := parseTersePort(out)
	if err != nil {
		c.Close()
		return 0, err
	}
	var dc net.Conn
	select {
	case dc = <-driver:
	case <-time.After(importWait):
	}
	if dc == nil {
		// usbip says attached, but its driver's import never came here.
		_, _ = runUsbip(context.Background(), "detach", "--port", strconv.Itoa(port))
		c.Close()
		return 0, errors.New("usbip-win2's driver did not connect")
	}
	r := &relay{driver: dc, tunnel: c}
	i.mu.Lock()
	i.relays[port] = r
	i.mu.Unlock()
	go func() { _, _ = io.Copy(dc, c); r.close() }()
	go func() { _, _ = io.Copy(c, dc); r.close() }()
	return port, nil
}

// acceptImport answers connections on l until one is the driver's import of d, which it sends on
// driver; anything else is answered and closed (the listener closes when the attach ends).
func acceptImport(l *net.TCPListener, d usbip.Device, driver chan<- net.Conn) {
	_ = l.SetDeadline(time.Now().Add(attachWait))
	for {
		c, err := l.Accept()
		if err != nil {
			return
		}
		_ = c.SetDeadline(time.Now().Add(importWait))
		_, ok, err := usbip.ServeOp(c, []usbip.Device{d})
		if err != nil || !ok {
			c.Close()
			continue
		}
		_ = c.SetDeadline(time.Time{})
		driver <- c
		return
	}
}

// parseTersePort reads the hub port `usbip attach --terse` prints.
func parseTersePort(out string) (int, error) {
	lines := strings.Fields(out)
	if len(lines) > 0 {
		if p, err := strconv.Atoi(lines[len(lines)-1]); err == nil && p > 0 {
			return p, nil
		}
	}
	return 0, fmt.Errorf("usbip attach printed no port: %q", firstLine(out))
}

var portLine = regexp.MustCompile(`(?m)^Port (\d+):`)

// listedPorts are the hub ports `usbip port` lists.
func listedPorts(out string) map[int]bool {
	ports := map[int]bool{}
	for _, m := range portLine.FindAllStringSubmatch(out, -1) {
		if p, err := strconv.Atoi(m[1]); err == nil {
			ports[p] = true
		}
	}
	return ports
}

// LocalBusID is "usbip-N" once usbip-win2 lists the device on hub port N.
func (i *winImporter) LocalBusID(port int) (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	out, err := runUsbip(ctx, "port")
	if err != nil {
		return "", err
	}
	if listedPorts(out)[port] {
		return "usbip-" + strconv.Itoa(port), nil
	}
	return "", nil
}

// Detach removes the device from the driver, then ends its relay.
func (i *winImporter) Detach(port int) error {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	_, err := runUsbip(ctx, "detach", "--port", strconv.Itoa(port))
	i.mu.Lock()
	r := i.relays[port]
	delete(i.relays, port)
	i.mu.Unlock()
	if r != nil {
		r.close()
	}
	if err != nil {
		log.Printf("usb: detach port %d: %v", port, err)
	}
	return err
}

func (i *winImporter) Busy(int) string { return "" }

// Windows has no helper to set up: the user installs usbip-win2 (docs/windows-usb-importer.md).
var errNoSetup = errors.New("on Windows, install usbip-win2 as administrator from " + usbipInstall + " and restart Windows; mobd needs nothing else")

func SetupUser() (int, error)     { return 0, errNoSetup }
func Setup(int, io.Writer) error  { return errNoSetup }
func Remove(int, io.Writer) error { return errNoSetup }
func RunHelper(int, string) error { return errNoSetup }
func HelperSocket(int) string     { return "" }
