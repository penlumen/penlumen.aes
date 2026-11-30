//go:build !windows

package main

import (
	"os"
	"syscall"
)

// relaunch replaces this process with the updated program (same process, so
// a service manager like systemd keeps tracking it).
func relaunch() error {
	exe, err := os.Executable()
	if err != nil {
		return err
	}
	return syscall.Exec(exe, os.Args, append(os.Environ(), "AMS_UPDATED=1"))
}
