package main

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestForwardValidationFailClosed(t *testing.T) {
	tests := []struct {
		name string
		args []string
	}{
		{
			name: "missing both socket flags",
			args: []string{"--proxy-listen", "127.0.0.1:0"},
		},
		{
			name: "non-loopback wildcard ipv4",
			args: []string{"--proxy-listen", "0.0.0.0:3128", "--proxy-sock", "/tmp/p.sock"},
		},
		{
			name: "non-loopback wildcard ipv6",
			args: []string{"--proxy-listen", "[::]:3128", "--proxy-sock", "/tmp/p.sock"},
		},
		{
			name: "non-loopback lan ipv4",
			args: []string{"--gateway-listen", "192.168.1.10:3129", "--gateway-sock", "/tmp/g.sock"},
		},
		{
			name: "empty host in listen address",
			args: []string{"--proxy-listen", ":3128", "--proxy-sock", "/tmp/p.sock"},
		},
		{
			name: "invalid listen address",
			args: []string{"--proxy-listen", "not-an-addr", "--proxy-sock", "/tmp/p.sock"},
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			var stderr bytes.Buffer
			code := runForward(context.Background(), tc.args, &stderr)
			if code != 2 {
				t.Fatalf("expected exit code 2, got %d (stderr=%q)", code, stderr.String())
			}
			if stderr.Len() == 0 {
				t.Fatalf("expected diagnostic on stderr")
			}
		})
	}
}

func TestForwardBidirectionalAndHalfClose(t *testing.T) {
	dir, err := os.MkdirTemp("", "bb-g-*")
	if err != nil {
		t.Fatalf("mkdir temp: %v", err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })

	proxySock := filepath.Join(dir, "p.sock")
	gatewaySock := filepath.Join(dir, "g.sock")

	startUnixEcho := func(sockPath string, prefix string) {
		ln, err := net.Listen("unix", sockPath)
		if err != nil {
			t.Fatalf("listen unix %s: %v", sockPath, err)
		}
		t.Cleanup(func() { _ = ln.Close() })

		go func() {
			for {
				conn, err := ln.Accept()
				if err != nil {
					return
				}
				go func(c net.Conn) {
					defer c.Close()
					data, err := io.ReadAll(c)
					if err != nil {
						return
					}
					_, _ = c.Write([]byte(prefix + string(data)))
				}(conn)
			}
		}()
	}

	startUnixEcho(proxySock, "proxy:")
	startUnixEcho(gatewaySock, "gateway:")

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	proxyAddrCh := make(chan string, 1)
	gatewayAddrCh := make(chan string, 1)
	var wg sync.WaitGroup
	wg.Add(1)
	var exitCode int
	var stderr bytes.Buffer

	go func() {
		defer wg.Done()
		exitCode = runForwardWithReady(ctx, []string{
			"--proxy-listen", "127.0.0.1:0",
			"--proxy-sock", proxySock,
			"--gateway-listen", "localhost:0",
			"--gateway-sock", gatewaySock,
		}, &stderr, func(name, addr string) {
			switch name {
			case "proxy":
				proxyAddrCh <- addr
			case "gateway":
				gatewayAddrCh <- addr
			}
		})
	}()

	var proxyAddr, gatewayAddr string
	select {
	case proxyAddr = <-proxyAddrCh:
	case <-time.After(3 * time.Second):
		t.Fatalf("timeout waiting for proxy listener; stderr=%q", stderr.String())
	}
	select {
	case gatewayAddr = <-gatewayAddrCh:
	case <-time.After(3 * time.Second):
		t.Fatalf("timeout waiting for gateway listener; stderr=%q", stderr.String())
	}

	verifyRelay := func(addr, payload, want string) {
		conn, err := net.DialTimeout("tcp", addr, 2*time.Second)
		if err != nil {
			t.Fatalf("dial %s: %v", addr, err)
		}
		defer conn.Close()

		if _, err := io.WriteString(conn, payload); err != nil {
			t.Fatalf("write: %v", err)
		}
		tcpConn, ok := conn.(*net.TCPConn)
		if !ok {
			t.Fatalf("expected *net.TCPConn")
		}
		if err := tcpConn.CloseWrite(); err != nil {
			t.Fatalf("close write: %v", err)
		}

		got, err := io.ReadAll(conn)
		if err != nil {
			t.Fatalf("read all: %v", err)
		}
		if string(got) != want {
			t.Fatalf("got %q, want %q", string(got), want)
		}
	}

	verifyRelay(proxyAddr, "hello-proxy", "proxy:hello-proxy")
	verifyRelay(gatewayAddr, "hello-gateway", "gateway:hello-gateway")

	cancel()
	wg.Wait()
	if exitCode != 0 {
		t.Fatalf("expected exit code 0 on clean cancel, got %d (stderr=%q)", exitCode, strings.TrimSpace(stderr.String()))
	}
}

func TestSuperviseAndAttachValidationFailClosed(t *testing.T) {
	var stderr bytes.Buffer
	if code := runSupervise(context.Background(), []string{"--", "/bin/true"}, &stderr); code != 2 {
		t.Fatalf("supervise missing --session-sock: got %d, want 2", code)
	}

	stderr.Reset()
	if code := runSupervise(context.Background(), []string{"--session-sock", "/tmp/s.sock"}, &stderr); code != 2 {
		t.Fatalf("supervise missing command: got %d, want 2", code)
	}

	stderr.Reset()
	if code := runAttach(context.Background(), nil, strings.NewReader(""), io.Discard, &stderr); code != 2 {
		t.Fatalf("attach missing --session-sock: got %d, want 2", code)
	}
}

func TestSuperviseAttachDetachReattachAndExitJSON(t *testing.T) {
	dir, err := os.MkdirTemp("", "bb-g-*")
	if err != nil {
		t.Fatalf("mkdir temp: %v", err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })

	sockPath := filepath.Join(dir, "s.sock")
	exitPath := filepath.Join(dir, "exit.json")

	readyCh := make(chan struct{}, 1)
	var supWG sync.WaitGroup
	supWG.Add(1)
	var supCode int
	var supStderr bytes.Buffer

	script := `while IFS= read -r line; do if [ "$line" = "quit" ]; then exit 7; fi; printf "echo:%s\n" "$line"; done`
	go func() {
		defer supWG.Done()
		supCode = runSuperviseWithReady(context.Background(), []string{
			"--session-sock", sockPath,
			"--exit-file", exitPath,
			"--", "/bin/sh", "-c", script,
		}, &supStderr, func() {
			readyCh <- struct{}{}
		})
	}()

	select {
	case <-readyCh:
	case <-time.After(3 * time.Second):
		t.Fatalf("timeout waiting for supervise ready; stderr=%q", supStderr.String())
	}

	info, err := os.Stat(sockPath)
	if err != nil {
		t.Fatalf("stat session sock: %v", err)
	}
	if perm := info.Mode().Perm(); perm != 0o600 {
		t.Fatalf("session sock perm = %o, want 0600", perm)
	}

	// Client 1 attaches, exchanges I/O, then detaches with Ctrl+] (0x1d).
	// A host pipe is buffered, so test writes cannot deadlock if attach exits early.
	inR1, inW1, err := os.Pipe()
	if err != nil {
		t.Fatalf("create attach pipe: %v", err)
	}
	t.Cleanup(func() { _ = inR1.Close(); _ = inW1.Close() })
	var out1 safeBuffer
	var err1 bytes.Buffer
	attachDone1 := make(chan int, 1)
	go func() {
		attachDone1 <- runAttach(context.Background(), []string{"--session-sock", sockPath}, inR1, &out1, &err1)
	}()

	if _, err := io.WriteString(inW1, "hello\n"); err != nil {
		t.Fatalf("write hello: %v", err)
	}

	deadline := time.Now().Add(3 * time.Second)
	for !strings.Contains(out1.String(), "echo:hello") {
		if time.Now().After(deadline) {
			t.Fatalf("timeout waiting for echo:hello, got %q (err=%q)", out1.String(), err1.String())
		}
		time.Sleep(10 * time.Millisecond)
	}

	if _, err := inW1.Write([]byte{0x1d}); err != nil {
		t.Fatalf("write detach byte: %v", err)
	}
	_ = inW1.Close()

	select {
	case code := <-attachDone1:
		if code != 0 {
			t.Fatalf("attach1 exit code = %d, want 0 (stderr=%q)", code, err1.String())
		}
	case <-time.After(3 * time.Second):
		t.Fatalf("timeout waiting for attach1 detach")
	}

	// Client 2 reattaches, sees scrollback, sends quit, and observes exit code 7.
	inR2, inW2, err := os.Pipe()
	if err != nil {
		t.Fatalf("create reattach pipe: %v", err)
	}
	t.Cleanup(func() { _ = inR2.Close(); _ = inW2.Close() })
	var out2 safeBuffer
	var err2 bytes.Buffer
	attachDone2 := make(chan int, 1)
	go func() {
		attachDone2 <- runAttach(context.Background(), []string{"--session-sock", sockPath}, inR2, &out2, &err2)
	}()

	deadline = time.Now().Add(3 * time.Second)
	for !strings.Contains(out2.String(), "echo:hello") {
		if time.Now().After(deadline) {
			t.Fatalf("reattach missing scrollback, got %q (err=%q)", out2.String(), err2.String())
		}
		time.Sleep(10 * time.Millisecond)
	}

	if _, err := io.WriteString(inW2, "quit\n"); err != nil {
		t.Fatalf("write quit: %v", err)
	}
	_ = inW2.Close()

	select {
	case code := <-attachDone2:
		if code != 7 {
			t.Fatalf("attach2 exit code = %d, want 7 (stderr=%q)", code, err2.String())
		}
	case <-time.After(3 * time.Second):
		t.Fatalf("timeout waiting for attach2 exit")
	}

	supWG.Wait()
	if supCode != 7 {
		t.Fatalf("supervise exit code = %d, want 7 (stderr=%q)", supCode, supStderr.String())
	}

	rawExit, err := os.ReadFile(exitPath)
	if err != nil {
		t.Fatalf("read exit.json: %v", err)
	}
	var record exitRecord
	if err := json.Unmarshal(rawExit, &record); err != nil {
		t.Fatalf("unmarshal exit.json: %v", err)
	}
	if record.PID <= 0 || record.ExitCode != 7 || len(record.Command) == 0 || record.StartedAt.IsZero() || record.ExitedAt.IsZero() {
		t.Fatalf("unexpected exit.json record: %+v", record)
	}
}

func TestSuperviseResizeFrameDoesNotCorruptStream(t *testing.T) {
	dir, err := os.MkdirTemp("", "bb-g-*")
	if err != nil {
		t.Fatalf("mkdir temp: %v", err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })

	sockPath := filepath.Join(dir, "r.sock")
	readyCh := make(chan struct{}, 1)
	var supWG sync.WaitGroup
	supWG.Add(1)
	var supStderr bytes.Buffer
	var supCode int

	go func() {
		defer supWG.Done()
		supCode = runSuperviseWithReady(context.Background(), []string{
			"--session-sock", sockPath,
			"--", "/bin/sh", "-c", "IFS= read -r line; printf 'got:%s\\n' \"$line\"",
		}, &supStderr, func() {
			readyCh <- struct{}{}
		})
	}()

	select {
	case <-readyCh:
	case <-time.After(3 * time.Second):
		t.Fatalf("timeout waiting for supervise ready")
	}

	conn, err := net.DialTimeout("unix", sockPath, 2*time.Second)
	if err != nil {
		t.Fatalf("dial unix: %v", err)
	}
	defer conn.Close()

	if err := writeResizeFrame(conn, 42, 120); err != nil {
		t.Fatalf("write resize frame: %v", err)
	}
	if err := writeFrame(conn, frameData, []byte("clean\n")); err != nil {
		t.Fatalf("write data frame: %v", err)
	}

	var output bytes.Buffer
	for {
		kind, payload, err := readFrame(conn)
		if err != nil {
			t.Fatalf("read frame: %v", err)
		}
		if kind == frameData {
			output.Write(payload)
		}
		if kind == frameExit {
			break
		}
	}

	if got := output.String(); !strings.Contains(got, "got:clean") {
		t.Fatalf("output = %q, want got:clean without resize corruption", got)
	}
	supWG.Wait()
	if supCode != 0 {
		t.Fatalf("supervise exit code = %d, want 0", supCode)
	}
}

type safeBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *safeBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *safeBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

func TestPreflight(t *testing.T) {
	dir := t.TempDir()
	binDir := filepath.Join(dir, "bin")
	if err := os.MkdirAll(binDir, 0o755); err != nil {
		t.Fatalf("mkdir bin: %v", err)
	}

	execAgent := filepath.Join(binDir, "claude")
	if err := os.WriteFile(execAgent, []byte("#!/bin/sh\nexit 0\n"), 0o755); err != nil {
		t.Fatalf("write exec agent: %v", err)
	}
	nonExecAgent := filepath.Join(binDir, "not-exec")
	if err := os.WriteFile(nonExecAgent, []byte("nope"), 0o644); err != nil {
		t.Fatalf("write non-exec agent: %v", err)
	}

	validCA := filepath.Join(dir, "ca.crt")
	if err := os.WriteFile(validCA, []byte("-----BEGIN CERTIFICATE-----\nMIIB\n-----END CERTIFICATE-----\n"), 0o644); err != nil {
		t.Fatalf("write valid ca: %v", err)
	}
	emptyCA := filepath.Join(dir, "empty.crt")
	if err := os.WriteFile(emptyCA, nil, 0o644); err != nil {
		t.Fatalf("write empty ca: %v", err)
	}

	t.Setenv("PATH", binDir)

	tests := []struct {
		name       string
		args       []string
		wantCode   int
		wantStdout string
		wantStderr string
	}{
		{
			name:       "pass with executable agent and non-empty ca bundle",
			args:       []string{"--agent", "claude", "--ca-bundle", validCA},
			wantCode:   0,
			wantStdout: "preflight: ok",
		},
		{
			name:       "fail closed when agent flag missing",
			args:       []string{"--ca-bundle", validCA},
			wantCode:   2,
			wantStderr: "--agent",
		},
		{
			name:       "fail when agent binary missing",
			args:       []string{"--agent", "missing-agent", "--ca-bundle", validCA},
			wantCode:   1,
			wantStderr: "agent",
		},
		{
			name:       "fail when agent binary not executable",
			args:       []string{"--agent", "not-exec", "--ca-bundle", validCA},
			wantCode:   1,
			wantStderr: "agent",
		},
		{
			name:       "fail when ca bundle missing",
			args:       []string{"--agent", "claude", "--ca-bundle", filepath.Join(dir, "nope.crt")},
			wantCode:   1,
			wantStderr: "ca",
		},
		{
			name:       "fail when ca bundle empty",
			args:       []string{"--agent", "claude", "--ca-bundle", emptyCA},
			wantCode:   1,
			wantStderr: "ca",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			var stdout, stderr bytes.Buffer
			code := runPreflight(tc.args, &stdout, &stderr)
			if code != tc.wantCode {
				t.Fatalf("code = %d, want %d (stdout=%q stderr=%q)", code, tc.wantCode, stdout.String(), stderr.String())
			}
			if tc.wantStdout != "" && !strings.Contains(strings.ToLower(stdout.String()), tc.wantStdout) {
				t.Fatalf("stdout = %q, want substring %q", stdout.String(), tc.wantStdout)
			}
			if tc.wantStderr != "" && !strings.Contains(strings.ToLower(stderr.String()), tc.wantStderr) {
				t.Fatalf("stderr = %q, want substring %q", stderr.String(), tc.wantStderr)
			}
		})
	}
}

func TestCLIDispatch(t *testing.T) {
	tests := []struct {
		name       string
		args       []string
		wantCode   int
		wantStdout string
		wantStderr string
	}{
		{
			name:       "no args prints usage",
			args:       nil,
			wantCode:   0,
			wantStdout: "usage: beetle-guest",
		},
		{
			name:       "version flag",
			args:       []string{"--version"},
			wantCode:   0,
			wantStdout: "beetle-guest",
		},
		{
			name:       "help lists subcommands",
			args:       []string{"--help"},
			wantCode:   0,
			wantStdout: "forward",
		},
		{
			name:       "unknown command returns 2",
			args:       []string{"bogus"},
			wantCode:   2,
			wantStderr: "unknown",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			var stdout, stderr bytes.Buffer
			code := run(context.Background(), tc.args, strings.NewReader(""), &stdout, &stderr)
			if code != tc.wantCode {
				t.Fatalf("code = %d, want %d (stdout=%q stderr=%q)", code, tc.wantCode, stdout.String(), stderr.String())
			}
			if tc.wantStdout != "" && !strings.Contains(stdout.String(), tc.wantStdout) {
				t.Fatalf("stdout = %q, want %q", stdout.String(), tc.wantStdout)
			}
			if tc.wantStderr != "" && !strings.Contains(stderr.String(), tc.wantStderr) {
				t.Fatalf("stderr = %q, want %q", stderr.String(), tc.wantStderr)
			}
		})
	}
}

type failingListener struct{ net.Listener }

func (failingListener) Accept() (net.Conn, error) { return nil, io.ErrUnexpectedEOF }
func (failingListener) Close() error              { return nil }
func (failingListener) Addr() net.Addr            { return &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1)} }

func TestAcceptForwardLoopReportsUnexpectedAcceptErrors(t *testing.T) {
	var stderr bytes.Buffer
	err := acceptForwardLoop(context.Background(), forwardTarget{name: "proxy", listener: failingListener{}}, &stderr)
	if err == nil {
		t.Fatal("acceptForwardLoop returned nil for unexpected Accept error")
	}
	if !strings.Contains(stderr.String(), "accept on proxy failed") {
		t.Fatalf("stderr = %q, want accept failure message", stderr.String())
	}
}
