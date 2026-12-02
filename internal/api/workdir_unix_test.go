//go:build !windows

package api

import (
	"os"
	"testing"
)

func TestWorkdirRejectsOtherOwner(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root owns the root directory")
	}
	if _, err := validateWorkdir("/"); err == nil {
		t.Fatal("another user's folder accepted")
	}
}
