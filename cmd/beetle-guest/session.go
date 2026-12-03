package main

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
)

const (
	frameData   byte = 1
	frameResize byte = 2
	frameExit   byte = 3

	defaultDetachByte byte = 0x1d // Ctrl+]
	scrollbackLimit        = 64 * 1024
	maxFramePayload        = 1024 * 1024
)

type sessionIO struct {
	stdin  io.WriteCloser
	stdout io.ReadCloser
	resize func(rows, cols uint16) error
	close  func() error
}

type exitRecord struct {
	PID       int       `json:"pid"`
	Command   []string  `json:"command"`
	ExitCode  int       `json:"exit_code"`
	StartedAt time.Time `json:"started_at"`
	ExitedAt  time.Time `json:"exited_at"`
	Signal    string    `json:"signal,omitempty"`
}

type ringBuffer struct {
	mu  sync.Mutex
	max int
	buf []byte
}

func newRingBuffer(max int) *ringBuffer {
	return &ringBuffer{max: max}
}

func (r *ringBuffer) Write(p []byte) {
	if len(p) == 0 || r.max <= 0 {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if len(p) >= r.max {
		r.buf = append(r.buf[:0], p[len(p)-r.max:]...)
		return
	}
	r.buf = append(r.buf, p...)
	if len(r.buf) > r.max {
		excess := len(r.buf) - r.max
		copy(r.buf, r.buf[excess:])
		r.buf = r.buf[:r.max]
	}
}

func (r *ringBuffer) Bytes() []byte {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := make([]byte, len(r.buf))
	copy(out, r.buf)
	return out
}

func runSupervise(ctx context.Context, args []string, stderr io.Writer) int {
	return runSuperviseWithReady(ctx, args, stderr, nil)
}

func runSuperviseWithReady(ctx context.Context, args []string, stderr io.Writer, onReady func()) int {
	fs := flag.NewFlagSet("supervise", flag.ContinueOnError)
	fs.SetOutput(stderr)

	sessionSock := fs.String("session-sock", "", "Unix socket path for attach clients")
	exitFile := fs.String("exit-file", "", "path to write atomic exit.json on child exit")
	usePTY := fs.Bool("pty", false, "allocate a PTY for the supervised command (Linux)")

	if err := fs.Parse(args); err != nil {
		return 2
	}
	cmdArgs := fs.Args()
	if *sessionSock == "" || len(cmdArgs) == 0 {
		fmt.Fprintln(stderr, "supervise: --session-sock and a command (-- <cmd> [args...]) are required")
		return 2
	}

	if err := os.MkdirAll(filepath.Dir(*sessionSock), 0o700); err != nil {
		fmt.Fprintf(stderr, "supervise: mkdir %s: %v\n", filepath.Dir(*sessionSock), err)
		return 1
	}
	if info, lstatErr := os.Lstat(*sessionSock); lstatErr == nil {
		if info.Mode()&os.ModeSocket == 0 {
			fmt.Fprintf(stderr, "supervise: refusing to overwrite non-socket path %s\n", *sessionSock)
			return 1
		}
		if err := os.Remove(*sessionSock); err != nil {
			fmt.Fprintf(stderr, "supervise: remove stale socket %s: %v\n", *sessionSock, err)
			return 1
		}
	}
	listener, err := net.Listen("unix", *sessionSock)
	if err != nil {
		fmt.Fprintf(stderr, "supervise: listen %s: %v\n", *sessionSock, err)
		return 1
	}
	if err := os.Chmod(*sessionSock, 0o600); err != nil {
		_ = listener.Close()
		_ = os.Remove(*sessionSock)
		fmt.Fprintf(stderr, "supervise: chmod %s: %v\n", *sessionSock, err)
		return 1
	}
	defer func() {
		_ = listener.Close()
		if info, lstatErr := os.Lstat(*sessionSock); lstatErr == nil && info.Mode()&os.ModeSocket != 0 {
			_ = os.Remove(*sessionSock)
		}
	}()

	cmd := exec.Command(cmdArgs[0], cmdArgs[1:]...)
	var procIO sessionIO
	if *usePTY {
		procIO, err = startPTYProcess(cmd)
	} else {
		procIO, err = startPipeProcess(cmd)
	}
	if err != nil {
		fmt.Fprintf(stderr, "supervise: start %q: %v\n", cmdArgs[0], err)
		return 1
	}
	startedAt := time.Now().UTC()
	pid := cmd.Process.Pid

	if onReady != nil {
		onReady()
	}

	scrollback := newRingBuffer(scrollbackLimit)
	type attachClient struct {
		conn    net.Conn
		writeMu sync.Mutex
	}
	writeClientFrame := func(client *attachClient, kind byte, payload []byte) error {
		client.writeMu.Lock()
		defer client.writeMu.Unlock()
		_ = client.conn.SetWriteDeadline(time.Now().Add(2 * time.Second))
		err := writeFrame(client.conn, kind, payload)
		_ = client.conn.SetWriteDeadline(time.Time{})
		return err
	}

	var clientMu sync.Mutex
	var activeClient *attachClient
	var clientsWG sync.WaitGroup

	sendToClient := func(kind byte, payload []byte) {
		clientMu.Lock()
		client := activeClient
		clientMu.Unlock()
		if client == nil {
			return
		}
		if err := writeClientFrame(client, kind, payload); err != nil {
			clientMu.Lock()
			if activeClient == client {
				_ = client.conn.Close()
				activeClient = nil
			}
			clientMu.Unlock()
		}
	}

	acceptDone := make(chan struct{})
	go func() {
		defer close(acceptDone)
		for {
			conn, err := listener.Accept()
			if err != nil {
				return
			}
			client := &attachClient{conn: conn}
			snapshot := scrollback.Bytes()
			if len(snapshot) > 0 {
				if err := writeClientFrame(client, frameData, snapshot); err != nil {
					_ = conn.Close()
					continue
				}
			}

			clientMu.Lock()
			if activeClient != nil {
				_ = activeClient.conn.Close()
			}
			activeClient = client
			clientMu.Unlock()

			clientsWG.Add(1)
			go func(c *attachClient) {
				defer clientsWG.Done()
				handleAttachClient(c.conn, procIO, func() {
					clientMu.Lock()
					if activeClient == c {
						activeClient = nil
					}
					clientMu.Unlock()
				})
			}(client)
		}
	}()

	outputDone := make(chan struct{})
	go func() {
		defer close(outputDone)
		buf := make([]byte, 4096)
		for {
			n, readErr := procIO.stdout.Read(buf)
			if n > 0 {
				chunk := make([]byte, n)
				copy(chunk, buf[:n])
				scrollback.Write(chunk)
				sendToClient(frameData, chunk)
			}
			if readErr != nil {
				return
			}
		}
	}()

	waitDone := make(chan error, 1)
	go func() {
		waitDone <- cmd.Wait()
	}()

	var waitErr error
	select {
	case waitErr = <-waitDone:
	case <-ctx.Done():
		_ = cmd.Process.Signal(syscall.SIGTERM)
		select {
		case waitErr = <-waitDone:
		case <-time.After(2 * time.Second):
			_ = cmd.Process.Kill()
			waitErr = <-waitDone
		}
	}

	// Wait briefly for remaining output after process exit, then close master/pipe so outputDone unblocks.
	select {
	case <-outputDone:
	case <-time.After(250 * time.Millisecond):
		_ = procIO.stdout.Close()
		<-outputDone
	}
	exitedAt := time.Now().UTC()

	exitCode, sigName := extractExitStatus(waitErr)
	if *exitFile != "" {
		if err := writeExitJSONAtomic(*exitFile, exitRecord{
			PID:       pid,
			Command:   cmdArgs,
			ExitCode:  exitCode,
			StartedAt: startedAt,
			ExitedAt:  exitedAt,
			Signal:    sigName,
		}); err != nil {
			fmt.Fprintf(stderr, "supervise: write exit file: %v\n", err)
		}
	}

	var exitPayload [4]byte
	binary.BigEndian.PutUint32(exitPayload[:], uint32(int32(exitCode)))
	sendToClient(frameExit, exitPayload[:])

	_ = listener.Close()
	<-acceptDone

	clientMu.Lock()
	if activeClient != nil {
		_ = activeClient.conn.Close()
		activeClient = nil
	}
	clientMu.Unlock()

	clientsWG.Wait()
	_ = procIO.close()
	return exitCode
}

func startPipeProcess(cmd *exec.Cmd) (sessionIO, error) {
	stdinR, stdinW, err := os.Pipe()
	if err != nil {
		return sessionIO{}, err
	}
	stdoutR, stdoutW, err := os.Pipe()
	if err != nil {
		_ = stdinR.Close()
		_ = stdinW.Close()
		return sessionIO{}, err
	}
	cmd.Stdin = stdinR
	cmd.Stdout = stdoutW
	cmd.Stderr = stdoutW

	if err := cmd.Start(); err != nil {
		_ = stdinR.Close()
		_ = stdinW.Close()
		_ = stdoutR.Close()
		_ = stdoutW.Close()
		return sessionIO{}, err
	}
	// Close child ends in parent so EOF propagates cleanly on child exit without racing cmd.Wait().
	_ = stdinR.Close()
	_ = stdoutW.Close()

	return sessionIO{
		stdin:  stdinW,
		stdout: stdoutR,
		resize: func(uint16, uint16) error { return nil },
		close: func() error {
			_ = stdinW.Close()
			return stdoutR.Close()
		},
	}, nil
}

func handleAttachClient(conn net.Conn, procIO sessionIO, onDisconnect func()) {
	defer func() {
		if onDisconnect != nil {
			onDisconnect()
		}
		_ = conn.Close()
	}()

	for {
		kind, payload, err := readFrame(conn)
		if err != nil {
			return
		}
		switch kind {
		case frameData:
			if len(payload) > 0 {
				if _, err := procIO.stdin.Write(payload); err != nil {
					return
				}
			}
		case frameResize:
			if len(payload) == 4 && procIO.resize != nil {
				rows := binary.BigEndian.Uint16(payload[0:2])
				cols := binary.BigEndian.Uint16(payload[2:4])
				_ = procIO.resize(rows, cols)
			}
		}
	}
}

func runAttach(ctx context.Context, args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("attach", flag.ContinueOnError)
	fs.SetOutput(stderr)

	sessionSock := fs.String("session-sock", "", "Unix socket path of supervised session")
	detachKeyFlag := fs.String("detach-key", "0x1d", "detach byte (default 0x1d / Ctrl+])")

	if err := fs.Parse(args); err != nil {
		return 2
	}
	if *sessionSock == "" {
		fmt.Fprintln(stderr, "attach: --session-sock is required")
		return 2
	}
	detachByte, err := parseDetachByte(*detachKeyFlag)
	if err != nil {
		fmt.Fprintf(stderr, "attach: invalid --detach-key %q: %v\n", *detachKeyFlag, err)
		return 2
	}

	conn, err := (&net.Dialer{}).DialContext(ctx, "unix", *sessionSock)
	if err != nil {
		fmt.Fprintf(stderr, "attach: dial %s: %v\n", *sessionSock, err)
		return 1
	}
	defer conn.Close()

	done := make(chan struct{})
	defer close(done)
	go func() {
		select {
		case <-ctx.Done():
			_ = conn.Close()
		case <-done:
		}
	}()

	// Frames from the stdin and resize goroutines must not interleave on conn.
	var writeMu sync.Mutex
	sendFrame := func(kind byte, payload []byte) error {
		writeMu.Lock()
		defer writeMu.Unlock()
		return writeFrame(conn, kind, payload)
	}

	// In raw mode Ctrl+C and the detach key reach the session as bytes instead of
	// being buffered by the line discipline or raised as SIGINT against attach.
	if tty, ok := stdin.(*os.File); ok {
		if restore, rawErr := makeRawTTY(tty); rawErr == nil {
			defer restore()
			stopResize := watchTTYResize(tty, func(rows, cols uint16) {
				_ = sendFrame(frameResize, resizePayload(rows, cols))
			})
			defer stopResize()
		}
	}

	detachedCh := make(chan struct{}, 1)
	go func() {
		buf := make([]byte, 1024)
		for {
			n, readErr := stdin.Read(buf)
			if n > 0 {
				chunk := buf[:n]
				if idx := bytes.IndexByte(chunk, detachByte); idx >= 0 {
					if idx > 0 {
						_ = sendFrame(frameData, chunk[:idx])
					}
					select {
					case detachedCh <- struct{}{}:
					default:
					}
					_ = conn.Close()
					return
				}
				if err := sendFrame(frameData, chunk); err != nil {
					return
				}
			}
			if readErr != nil {
				return
			}
		}
	}()

	for {
		kind, payload, err := readFrame(conn)
		if err != nil {
			select {
			case <-detachedCh:
				return 0
			default:
			}
			if errors.Is(err, io.EOF) {
				return 0
			}
			return 1
		}
		switch kind {
		case frameData:
			if len(payload) > 0 {
				if _, err := stdout.Write(payload); err != nil {
					return 1
				}
			}
		case frameExit:
			if len(payload) == 4 {
				return int(int32(binary.BigEndian.Uint32(payload)))
			}
			return 0
		}
	}
}

func parseDetachByte(raw string) (byte, error) {
	trimmed := strings.TrimSpace(strings.ToLower(raw))
	switch trimmed {
	case "", "0x1d", "ctrl+]", "^]":
		return defaultDetachByte, nil
	}
	if strings.HasPrefix(trimmed, "0x") {
		v, err := strconv.ParseUint(trimmed[2:], 16, 8)
		if err != nil {
			return 0, err
		}
		return byte(v), nil
	}
	if len(raw) == 1 {
		return raw[0], nil
	}
	return 0, fmt.Errorf("unsupported detach key %q", raw)
}

func writeFrame(w io.Writer, kind byte, payload []byte) error {
	var header [5]byte
	header[0] = kind
	binary.BigEndian.PutUint32(header[1:5], uint32(len(payload)))
	if _, err := w.Write(header[:]); err != nil {
		return err
	}
	if len(payload) > 0 {
		if _, err := w.Write(payload); err != nil {
			return err
		}
	}
	return nil
}

func writeResizeFrame(w io.Writer, rows, cols uint16) error {
	return writeFrame(w, frameResize, resizePayload(rows, cols))
}

func resizePayload(rows, cols uint16) []byte {
	payload := make([]byte, 4)
	binary.BigEndian.PutUint16(payload[0:2], rows)
	binary.BigEndian.PutUint16(payload[2:4], cols)
	return payload
}

func readFrame(r io.Reader) (byte, []byte, error) {
	var header [5]byte
	if _, err := io.ReadFull(r, header[:]); err != nil {
		return 0, nil, err
	}
	length := binary.BigEndian.Uint32(header[1:5])
	if length > maxFramePayload {
		return 0, nil, fmt.Errorf("frame payload too large: %d", length)
	}
	if length == 0 {
		return header[0], nil, nil
	}
	payload := make([]byte, length)
	if _, err := io.ReadFull(r, payload); err != nil {
		return 0, nil, err
	}
	return header[0], payload, nil
}

func extractExitStatus(err error) (int, string) {
	if err == nil {
		return 0, ""
	}
	var exitErr *exec.ExitError
	if errors.As(err, &exitErr) {
		if ws, ok := exitErr.Sys().(syscall.WaitStatus); ok {
			if ws.Signaled() {
				return 128 + int(ws.Signal()), ws.Signal().String()
			}
			return ws.ExitStatus(), ""
		}
		return exitErr.ExitCode(), ""
	}
	return 1, ""
}

func writeExitJSONAtomic(path string, record exitRecord) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, ".exit-*.tmp")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	cleanup := true
	defer func() {
		if cleanup {
			_ = os.Remove(tmpName)
		}
	}()

	data, err := json.Marshal(record)
	if err != nil {
		_ = tmp.Close()
		return err
	}
	data = append(data, '\n')
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Chmod(0o600); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Rename(tmpName, path); err != nil {
		return err
	}
	cleanup = false
	return nil
}
