//go:build !unix

package main

import "errors"

var errUnsupported = errors.New("the USB receiver runs on macOS only")

func serve() error { return errUnsupported }

func selftest([]string) error { return errUnsupported }
