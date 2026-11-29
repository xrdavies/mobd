//go:build unix && !darwin

package usbhost

import (
	"errors"

	"github.com/xrdavies/mobd/internal/usbip"
)

// NewOSController is only implemented on macOS; Linux imports through vhci_hcd instead.
func NewOSController(usbip.Device, *usbip.Client, Events) (Controller, error) {
	return nil, errors.New("the user-space USB controller is only used on macOS")
}
