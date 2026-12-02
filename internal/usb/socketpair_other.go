//go:build !unix && !windows

package usb

import "errors"

func socketPair() (kernel, bridge stream, err error) {
	return nil, nil, errors.New("USB import is not supported on this system")
}
