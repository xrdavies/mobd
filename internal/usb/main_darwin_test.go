//go:build darwin

package usb

import (
	"os"
	"testing"
)

func TestMain(m *testing.M) {
	if os.Getenv("MOBD_FAKE_RECEIVER") == "1" && len(os.Args) > 1 && os.Args[1] == "serve" {
		fakeReceiver()
	}
	os.Exit(m.Run())
}
