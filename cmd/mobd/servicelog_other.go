//go:build !windows

package main

// serviceLog: launchd and systemd send the service's output to mobd.log.
func serviceLog(string) {}
