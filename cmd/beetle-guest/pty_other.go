//go:build !linux

package main

import (
	"errors"
	"os"
	"os/exec"
)

func startPTYProcess(cmd *exec.Cmd) (sessionIO, error) {
	// Non-Linux hosts (e.g., macOS unit tests) fall back cleanly to pipe-backed I/O.
	return startPipeProcess(cmd)
}

func makeRawTTY(*os.File) (func(), error) {
	return nil, errors.New("raw tty mode is only supported on linux")
}

func watchTTYResize(*os.File, func(rows, cols uint16)) func() {
	return func() {}
}
