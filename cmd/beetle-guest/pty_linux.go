//go:build linux

package main

import (
	"fmt"
	"os"
	"os/exec"
	"os/signal"
	"syscall"
	"unsafe"
)

const (
	ioctlTIOCGPTN   uintptr = 0x80045430
	ioctlTIOCSPTLCK uintptr = 0x40045431
	ioctlTIOCSWINSZ uintptr = 0x5414
)

type ptyWinsize struct {
	Row    uint16
	Col    uint16
	Xpixel uint16
	Ypixel uint16
}

func startPTYProcess(cmd *exec.Cmd) (sessionIO, error) {
	master, err := os.OpenFile("/dev/ptmx", os.O_RDWR|syscall.O_CLOEXEC, 0)
	if err != nil {
		return sessionIO{}, fmt.Errorf("open /dev/ptmx: %w", err)
	}

	var unlock int32
	if err := ioctlFile(master, ioctlTIOCSPTLCK, uintptr(unsafe.Pointer(&unlock))); err != nil {
		_ = master.Close()
		return sessionIO{}, fmt.Errorf("unlock ptmx: %w", err)
	}

	var ptyNum uint32
	if err := ioctlFile(master, ioctlTIOCGPTN, uintptr(unsafe.Pointer(&ptyNum))); err != nil {
		_ = master.Close()
		return sessionIO{}, fmt.Errorf("get pty number: %w", err)
	}

	slavePath := fmt.Sprintf("/dev/pts/%d", ptyNum)
	slave, err := os.OpenFile(slavePath, os.O_RDWR|syscall.O_NOCTTY|syscall.O_CLOEXEC, 0)
	if err != nil {
		_ = master.Close()
		return sessionIO{}, fmt.Errorf("open %s: %w", slavePath, err)
	}

	cmd.Stdin = slave
	cmd.Stdout = slave
	cmd.Stderr = slave
	cmd.SysProcAttr = &syscall.SysProcAttr{
		Setsid:  true,
		Setctty: true,
		Ctty:    0,
	}

	if err := cmd.Start(); err != nil {
		_ = slave.Close()
		_ = master.Close()
		return sessionIO{}, err
	}
	_ = slave.Close()

	return sessionIO{
		stdin:  master,
		stdout: master,
		resize: func(rows, cols uint16) error {
			ws := ptyWinsize{Row: rows, Col: cols}
			return ioctlFile(master, ioctlTIOCSWINSZ, uintptr(unsafe.Pointer(&ws)))
		},
		close: master.Close,
	}, nil
}

func ioctlFile(f *os.File, req, arg uintptr) error {
	rawConn, err := f.SyscallConn()
	if err != nil {
		return err
	}
	var ioctlErr error
	if ctrlErr := rawConn.Control(func(fd uintptr) {
		if _, _, errno := syscall.Syscall(syscall.SYS_IOCTL, fd, req, arg); errno != 0 {
			ioctlErr = errno
		}
	}); ctrlErr != nil {
		return ctrlErr
	}
	return ioctlErr
}

// makeRawTTY switches a terminal to raw mode (cfmakeraw) and returns a restore func.
func makeRawTTY(tty *os.File) (func(), error) {
	var original syscall.Termios
	if err := ioctlFile(tty, syscall.TCGETS, uintptr(unsafe.Pointer(&original))); err != nil {
		return nil, err
	}
	raw := original
	raw.Iflag &^= syscall.IGNBRK | syscall.BRKINT | syscall.PARMRK | syscall.ISTRIP | syscall.INLCR | syscall.IGNCR | syscall.ICRNL | syscall.IXON
	raw.Oflag &^= syscall.OPOST
	raw.Lflag &^= syscall.ECHO | syscall.ECHONL | syscall.ICANON | syscall.ISIG | syscall.IEXTEN
	raw.Cflag &^= syscall.CSIZE | syscall.PARENB
	raw.Cflag |= syscall.CS8
	raw.Cc[syscall.VMIN] = 1
	raw.Cc[syscall.VTIME] = 0
	if err := ioctlFile(tty, syscall.TCSETS, uintptr(unsafe.Pointer(&raw))); err != nil {
		return nil, err
	}
	return func() {
		_ = ioctlFile(tty, syscall.TCSETS, uintptr(unsafe.Pointer(&original)))
	}, nil
}

// watchTTYResize sends the current size immediately and again on every SIGWINCH.
func watchTTYResize(tty *os.File, onResize func(rows, cols uint16)) (stop func()) {
	sendSize := func() {
		var ws ptyWinsize
		if err := ioctlFile(tty, syscall.TIOCGWINSZ, uintptr(unsafe.Pointer(&ws))); err == nil && ws.Row > 0 && ws.Col > 0 {
			onResize(ws.Row, ws.Col)
		}
	}
	sendSize()

	signals := make(chan os.Signal, 1)
	signal.Notify(signals, syscall.SIGWINCH)
	done := make(chan struct{})
	go func() {
		for {
			select {
			case <-signals:
				sendSize()
			case <-done:
				return
			}
		}
	}()
	return func() {
		signal.Stop(signals)
		close(done)
	}
}
