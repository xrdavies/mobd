//go:build !darwin && !linux && !windows

package service

import "errors"

// New: background service management is not available on this system.
func New() (Manager, error) {
	return nil, errors.New("background service management is not supported on this system yet; use mobd serve")
}
