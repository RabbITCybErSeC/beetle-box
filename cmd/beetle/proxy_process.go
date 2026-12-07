package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/RabbITCybErSeC/beetle-box/internal/proxy"
)

var proxySandboxID = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_-]{0,63}$`)

type processProxy struct {
	root string
}

var _ proxy.Controller = processProxy{}

func (process processProxy) Start(ctx context.Context, config proxy.StartConfig) (proxy.Handle, error) {
	runDir, err := process.runDir(config.SandboxID)
	if err != nil {
		return proxy.Handle{}, err
	}
	if config.ProxySocketPath != filepath.Join(runDir, "proxy.sock") ||
		config.GatewaySocketPath != filepath.Join(runDir, "gateway.sock") {
		return proxy.Handle{}, proxyFailure("INVALID_PROXY_CONFIG", "proxy sockets must be in the private sandbox run directory")
	}
	if len(filepath.Join(runDir, "gateway.sock")) >= len(syscall.RawSockaddrUnix{}.Path) {
		err := proxyFailure("PROXY_SOCKET_PATH_TOO_LONG", "sandbox run directory is too long for Unix sockets")
		err.NextStep = "set BEETLE_DATA_DIR to a shorter private path"
		return proxy.Handle{}, err
	}
	if err := os.MkdirAll(runDir, 0o700); err != nil {
		return proxy.Handle{}, err
	}
	lock, err := lockProxyFile(runDir, "controller.lock")
	if err != nil {
		return proxy.Handle{}, err
	}
	defer lock.Close()
	if _, err := proxyWorkerStatus(ctx, runDir, config.SandboxID); err == nil {
		return proxy.Handle{}, proxyFailure("PROXY_ALREADY_RUNNING", "the sandbox proxy is already running")
	}
	if err := cleanStaleWorker(runDir); err != nil {
		return proxy.Handle{}, err
	}
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	if err := ctx.Err(); err != nil {
		return proxy.Handle{}, err
	}
	executable, err := os.Executable()
	if err != nil {
		return proxy.Handle{}, err
	}
	wire, err := json.Marshal(workerConfig{StartConfig: config, SessionToken: config.GatewaySessionToken.Expose()})
	if err != nil {
		return proxy.Handle{}, proxyFailure("INVALID_PROXY_CONFIG", "could not encode private worker configuration")
	}
	cmd := exec.Command(executable, "__proxy", "--sandbox", config.SandboxID)
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	cmd.Stdin = bytes.NewReader(wire)
	if err := cmd.Start(); err != nil {
		return proxy.Handle{}, err
	}
	exited := make(chan struct{})
	go func() {
		_ = cmd.Wait()
		close(exited)
	}()
	ticker := time.NewTicker(25 * time.Millisecond)
	defer ticker.Stop()
	for {
		status, err := proxyWorkerStatus(ctx, runDir, config.SandboxID)
		if err == nil && status.PID == cmd.Process.Pid && status.PinnedRevision == config.Revision.Hash {
			return proxy.Handle{
				SandboxID: config.SandboxID, PID: status.PID, StartedAt: status.LastUpdated,
				ProxySocketPath: config.ProxySocketPath, GatewaySocketPath: config.GatewaySocketPath,
			}, nil
		}
		select {
		case <-ctx.Done():
			// The worker runs in its own session, so nothing else would end it.
			_ = cmd.Process.Signal(syscall.SIGTERM)
			select {
			case <-exited:
			case <-time.After(time.Second):
				_ = cmd.Process.Kill()
				<-exited
			}
			return proxy.Handle{}, proxyFailure("PROXY_START_FAILED", "the proxy worker did not report readiness")
		case <-exited:
			return proxy.Handle{}, proxyFailure("PROXY_START_FAILED", "the proxy worker exited before reporting readiness")
		case <-ticker.C:
		}
	}
}

func (process processProxy) Status(ctx context.Context, id string) (proxy.ProxyStatus, error) {
	runDir, err := process.runDir(id)
	if err != nil {
		return proxy.ProxyStatus{}, err
	}
	status, err := proxyWorkerStatus(ctx, runDir, id)
	if err == nil {
		return status, nil
	}
	if ctx.Err() != nil {
		return proxy.ProxyStatus{}, ctx.Err()
	}
	if lock, err := lockProxyFile(runDir, "controller.lock"); err == nil {
		defer lock.Close()
		_ = cleanStaleWorker(runDir)
	}
	return proxy.ProxyStatus{SandboxID: id}, nil
}

func (process processProxy) Stop(ctx context.Context, id string) error {
	runDir, err := process.runDir(id)
	if err != nil {
		return err
	}
	lock, err := lockProxyFile(runDir, "controller.lock")
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		return err
	}
	defer lock.Close()
	if _, err := proxyWorkerStatus(ctx, runDir, id); err != nil {
		return cleanStaleWorker(runDir)
	}
	if _, err := sendProxyControl(ctx, runDir, id, proxy.ControlRequest{Op: "shutdown"}); err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	ticker := time.NewTicker(25 * time.Millisecond)
	defer ticker.Stop()
	for {
		workerLock, err := lockProxyFile(runDir, "worker.lock")
		if err == nil {
			return workerLock.Close()
		}
		if !errors.Is(err, syscall.EWOULDBLOCK) {
			return err
		}
		// There is no stable process handle on macOS; never signal a numeric PID.
		select {
		case <-ctx.Done():
			return proxyFailure("PROXY_UNRESPONSIVE", "the verified worker did not shut down")
		case <-ticker.C:
		}
	}
}

func (process processProxy) NarrowPolicy(ctx context.Context, id string, hosts []string) error {
	runDir, err := process.runDir(id)
	if err != nil {
		return err
	}
	if _, err := proxyWorkerStatus(ctx, runDir, id); err != nil {
		return proxyDown()
	}
	_, err = sendProxyControl(ctx, runDir, id, proxy.ControlRequest{Op: "narrow", Hosts: hosts})
	return err
}

func (process processProxy) runDir(id string) (string, error) {
	if !proxySandboxID.MatchString(id) {
		return "", proxyFailure("INVALID_SANDBOX_ID", "invalid proxy sandbox ID")
	}
	runDir := filepath.Join(process.root, id)
	if info, err := os.Lstat(runDir); err == nil {
		if !info.IsDir() || info.Mode().Perm() != 0o700 {
			return "", proxyFailure("INVALID_PROXY_CONFIG", "proxy run directory must be private")
		}
	} else if !os.IsNotExist(err) {
		return "", err
	}
	return runDir, nil
}

func proxyWorkerStatus(ctx context.Context, runDir, id string) (proxy.ProxyStatus, error) {
	response, err := sendProxyControl(ctx, runDir, id, proxy.ControlRequest{Op: "status"})
	if err != nil {
		return proxy.ProxyStatus{}, err
	}
	status := response.Status
	if !status.Running || status.SandboxID != id || status.PID < 2 || status.PID != readProxyPID(runDir) {
		return proxy.ProxyStatus{}, proxyDown()
	}
	return status, nil
}

func sendProxyControl(ctx context.Context, runDir, id string, request proxy.ControlRequest) (proxy.ControlResponse, error) {
	ctx, cancel := context.WithTimeout(ctx, time.Second)
	defer cancel()
	conn, err := (&net.Dialer{}).DialContext(ctx, "unix", filepath.Join(runDir, "control.sock"))
	if err != nil {
		return proxy.ControlResponse{}, proxyDown()
	}
	defer conn.Close()
	deadline, _ := ctx.Deadline()
	_ = conn.SetDeadline(deadline)
	if err := json.NewEncoder(conn).Encode(request); err != nil {
		return proxy.ControlResponse{}, proxyDown()
	}
	var response proxy.ControlResponse
	if err := json.NewDecoder(io.LimitReader(conn, 64<<10)).Decode(&response); err != nil || response.SandboxID != id {
		return proxy.ControlResponse{}, proxyDown()
	}
	if response.Error != "" {
		return proxy.ControlResponse{}, proxyFailure("PROXY_CONTROL_FAILED", "the worker refused the control request")
	}
	return response, nil
}

func readProxyPID(runDir string) int {
	file, err := os.OpenFile(filepath.Join(runDir, "proxy.pid"), os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return 0
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil || !info.Mode().IsRegular() {
		return 0
	}
	raw, _ := io.ReadAll(io.LimitReader(file, 32))
	pid, _ := strconv.Atoi(strings.TrimSpace(string(raw)))
	return pid
}

func cleanStaleWorker(runDir string) error {
	lock, err := lockProxyFile(runDir, "worker.lock")
	if errors.Is(err, syscall.EWOULDBLOCK) {
		return proxyFailure("PROXY_UNRESPONSIVE", "the worker did not verify its identity")
	}
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		return err
	}
	defer lock.Close()
	// No worker holds the lifetime lock, so a recorded PID is stale even if another process now has it.
	if readProxyPID(runDir) > 0 {
		if err := os.Remove(filepath.Join(runDir, "proxy.pid")); err != nil && !os.IsNotExist(err) {
			return err
		}
	}
	if conn, err := net.DialTimeout("unix", filepath.Join(runDir, "control.sock"), 100*time.Millisecond); err == nil {
		_ = conn.Close()
		return proxyFailure("PROXY_UNRESPONSIVE", "an unverified control endpoint is still listening")
	}
	for _, name := range []string{"proxy.pid", "control.sock", "proxy.sock", "gateway.sock"} {
		path := filepath.Join(runDir, name)
		info, err := os.Lstat(path)
		if os.IsNotExist(err) {
			continue
		}
		if err != nil {
			return err
		}
		if (name == "proxy.pid" && !info.Mode().IsRegular()) || (name != "proxy.pid" && info.Mode()&os.ModeSocket == 0) {
			return proxyFailure("INVALID_PROXY_CONFIG", "refusing to remove an unexpected proxy run artifact")
		}
		if err := os.Remove(path); err != nil && !os.IsNotExist(err) {
			return err
		}
	}
	return nil
}

func proxyDown() error {
	err := proxyFailure("PROXY_DOWN", "the sandbox proxy is not running")
	err.NextStep = "resume to restart the proxy"
	return err
}
