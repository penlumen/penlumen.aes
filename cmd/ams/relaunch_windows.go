//go:build windows

package main

import (
	"os"
	"os/exec"
)

// relaunch starts the updated program in this window (it shares the
// console), then this one exits.
func relaunch() error {
	exe, err := os.Executable()
	if err != nil {
		return err
	}
	cmd := exec.Command(exe, os.Args[1:]...)
	cmd.Env = append(os.Environ(), "AMS_UPDATED=1")
	cmd.Stdin, cmd.Stdout, cmd.Stderr = os.Stdin, os.Stdout, os.Stderr
	return cmd.Start()
}
