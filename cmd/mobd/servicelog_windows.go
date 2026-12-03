//go:build windows

package main

import (
	"log"
	"os"
	"path/filepath"

	"golang.org/x/sys/windows"

	"github.com/xrdavies/mobd/internal/config"
)

// serviceLog sends the log, and stdout and stderr, to mobd.log when this mobd is the logon task
// (it runs with service.json and a headless console, so its output would be lost).
func serviceLog(path string) {
	dir, err := config.Dir()
	if err != nil || filepath.Clean(path) != filepath.Join(dir, "service.json") {
		return
	}
	f, err := os.OpenFile(filepath.Join(dir, "mobd.log"), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		return
	}
	log.SetOutput(f)
	os.Stdout, os.Stderr = f, f
	// Child processes and a panic's trace write to the process's standard handles.
	h := windows.Handle(f.Fd())
	_ = windows.SetStdHandle(windows.STD_OUTPUT_HANDLE, h)
	_ = windows.SetStdHandle(windows.STD_ERROR_HANDLE, h)
}
