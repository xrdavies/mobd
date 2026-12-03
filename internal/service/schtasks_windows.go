//go:build windows

package service

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"strings"
	"syscall"
	"time"
	"unicode/utf16"

	"github.com/xrdavies/mobd/internal/config"
	"github.com/xrdavies/mobd/internal/control"
)

// New returns the Scheduled Task manager.
func New() (Manager, error) { return newSchtasks() }

// stopWait bounds how long `mobd stop` lets mobd finish after POST /shutdown.
var stopWait = 30 * time.Second

// schtasks manages mobd as the current user's logon task \mobd\mobd-<user> (task.go). Whether mobd
// runs is read from its control socket, not from schtasks, whose output is translated.
type schtasks struct {
	dir, name, user string
	run             func(args ...string) ([]byte, error)
}

func newSchtasks() (*schtasks, error) {
	dir, err := config.Dir()
	if err != nil {
		return nil, err
	}
	u, err := user.Current()
	if err != nil {
		return nil, err
	}
	short := u.Username[strings.LastIndex(u.Username, `\`)+1:]
	return &schtasks{dir: dir, name: `\mobd\mobd-` + short, user: u.Username,
		run: func(args ...string) ([]byte, error) {
			cmd := exec.Command(filepath.Join(os.Getenv("SystemRoot"), "System32", "schtasks.exe"), args...)
			cmd.SysProcAttr = &syscall.SysProcAttr{HideWindow: true, CreationFlags: 0x08000000} // CREATE_NO_WINDOW
			return cmd.CombinedOutput()
		}}, nil
}

func (m *schtasks) Dir() string     { return m.dir }
func (m *schtasks) LogPath() string { return filepath.Join(m.dir, "mobd.log") }
func (m *schtasks) xmlPath() string { return filepath.Join(m.dir, "mobd-task.xml") }

func (m *schtasks) exists() bool { _, err := m.run("/Query", "/TN", m.name); return err == nil }

// socket is the running service's control socket, from its snapshot.
func (m *schtasks) socket() string {
	if data, err := os.ReadFile(filepath.Join(m.dir, "service.json")); err == nil {
		var cfg config.Config
		if json.Unmarshal(data, &cfg) == nil && cfg.ControlSocket != "" {
			return cfg.ControlSocket
		}
	}
	s, _ := config.ControlSocketDefault()
	return s
}

func (m *schtasks) Start(cfg config.Config, args []string, login bool) error {
	if Health(cfg.ControlSocket) == nil {
		return errors.New("mobd is already running; use mobd status or mobd restart")
	}
	p, err := prepare(m.dir, cfg, args)
	if err != nil {
		return err
	}
	workdir := cfg.CodexWorkDir
	if workdir == "" {
		workdir = m.dir
	}
	conhost := filepath.Join(os.Getenv("SystemRoot"), "System32", "conhost.exe")
	if err := writePrivate(m.xmlPath(), utf16File(renderTask(conhost, p.exe, p.snapshot, workdir, m.user, login))); err != nil {
		return err
	}
	if out, err := m.run("/Create", "/TN", m.name, "/XML", m.xmlPath(), "/F"); err != nil {
		return fmt.Errorf("schtasks /Create: %w: %s", err, strings.TrimSpace(string(out)))
	}
	if out, err := m.run("/Run", "/TN", m.name); err != nil {
		return fmt.Errorf("schtasks /Run: %w: %s", err, strings.TrimSpace(string(out)))
	}
	return waitHealthy(cfg.ControlSocket, p.logPath)
}

// utf16File is s as UTF-16LE with a BOM, the encoding schtasks /XML reads.
func utf16File(s string) []byte {
	u := utf16.Encode([]rune(strings.ReplaceAll(s, "\n", "\r\n")))
	b := []byte{0xff, 0xfe}
	for _, c := range u {
		b = append(b, byte(c), byte(c>>8))
	}
	return b
}

func (m *schtasks) SavedArgs() ([]string, error) { return savedArgs(m.dir) }

// LoginEnabled: the task is registered with a logon trigger (as written in mobd-task.xml).
func (m *schtasks) LoginEnabled() bool {
	data, err := os.ReadFile(m.xmlPath())
	if err != nil || len(data) < 2 {
		return false
	}
	u := make([]uint16, (len(data)-2)/2)
	for i := range u {
		u[i] = uint16(data[2+2*i]) | uint16(data[3+2*i])<<8
	}
	return strings.Contains(string(utf16.Decode(u)), "<LogonTrigger>") && m.exists()
}

// Stop asks mobd to finish (POST /shutdown), then ends and deletes the task: login startup stops too.
func (m *schtasks) Stop() error {
	socket := m.socket()
	if Health(socket) == nil {
		if err := control.Call(socket, "POST", "/shutdown", nil, nil); err == nil {
			for deadline := time.Now().Add(stopWait); Health(socket) == nil && time.Now().Before(deadline); {
				time.Sleep(200 * time.Millisecond)
			}
		}
	}
	if m.exists() {
		_, _ = m.run("/End", "/TN", m.name)
		if out, err := m.run("/Delete", "/TN", m.name, "/F"); err != nil {
			return fmt.Errorf("schtasks /Delete: %w: %s", err, strings.TrimSpace(string(out)))
		}
	}
	if err := os.Remove(m.xmlPath()); err != nil && !os.IsNotExist(err) {
		return err
	}
	return nil
}

// Uninstall: Stop already removes the task.
func (m *schtasks) Uninstall() error { return m.Stop() }

func (m *schtasks) Status() error {
	if Health(m.socket()) != nil {
		return errors.New("mobd: stopped")
	}
	return printStatus(m.dir, m.LoginEnabled())
}

func (m *schtasks) Logs() error { return Follow(m.LogPath(), 100, os.Stdout) }
