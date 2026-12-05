package main

import (
	"context"
	"errors"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/RabbITCybErSeC/beetle-box/internal/domain"
	"github.com/RabbITCybErSeC/beetle-box/internal/proxy"
	"github.com/RabbITCybErSeC/beetle-box/internal/state"
)

func TestMain(tests *testing.M) {
	if len(os.Args) > 1 && os.Args[1] == "__proxy" {
		main()
		return
	}
	os.Exit(tests.Run())
}

func TestProcessProxyStartsAndStopsMatchingWorker(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
	defer cancel()
	process, id, runDir := processFixture(t)
	store, err := state.NewFileStore(os.Getenv("BEETLE_DATA_DIR"))
	if err != nil {
		t.Fatal(err)
	}
	cfg := proxy.StartConfig{
		SandboxID: id, Revision: testWorkerRevision(),
		ProxySocketPath:     filepath.Join(runDir, "proxy.sock"),
		GatewaySocketPath:   filepath.Join(runDir, "gateway.sock"),
		GatewaySessionToken: domain.NewSecret("dummy-private-worker-token"),
	}
	if err := store.WithLock(ctx, id, func(record *state.SandboxRecord) error {
		record.Profile = cfg.Revision.ProfileName
		record.Revision = cfg.Revision.Hash
		record.ProxySocket = cfg.ProxySocketPath
		record.GatewaySocket = cfg.GatewaySocketPath
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	handle, err := process.Start(ctx, cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = process.Stop(context.Background(), id) })
	status, err := process.Status(ctx, id)
	if err != nil || !status.Running || status.SandboxID != id || status.PID != handle.PID || handle.PID == os.Getpid() {
		t.Fatalf("unexpected worker status: %+v, %v", status, err)
	}
	if err := process.Stop(ctx, id); err != nil {
		t.Fatal(err)
	}
	if status, err := process.Status(ctx, id); err != nil || status.Running {
		t.Fatalf("worker is not stopped: %+v, %v", status, err)
	}
}

func TestProcessProxyRejectsDeadAndUnidentifiedWorkers(t *testing.T) {
	ctx := context.Background()
	process, id, runDir := processFixture(t)
	pidPath := filepath.Join(runDir, "proxy.pid")
	controlPath := filepath.Join(runDir, "control.sock")
	writePID := func(pid int) {
		t.Helper()
		if err := os.WriteFile(pidPath, []byte(strconv.Itoa(pid)), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	writePID(1 << 30)
	stale, err := net.ListenUnix("unix", &net.UnixAddr{Name: controlPath, Net: "unix"})
	if err != nil {
		t.Fatal(err)
	}
	stale.SetUnlinkOnClose(false)
	_ = stale.Close()
	if status, err := process.Status(ctx, id); err != nil || status.Running {
		t.Fatalf("stale worker reported running: %+v, %v", status, err)
	}
	for _, path := range []string{pidPath, controlPath} {
		if _, err := os.Stat(path); !os.IsNotExist(err) {
			t.Fatalf("stale worker artifact not cleaned: %v", err)
		}
	}
	if err := process.NarrowPolicy(ctx, id, []string{"deny.test"}); !hasProxyError(err, "PROXY_DOWN") {
		t.Fatalf("narrow did not fail closed: %v", err)
	}
	// A mismatched live control socket must not receive shutdown or authorize signalling.
	writePID(os.Getpid())
	listener, err := net.Listen("unix", controlPath)
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	go proxy.ServeControl(listener, wrongWorker{}, "bbtest-other")
	if err := process.Stop(ctx, id); !hasProxyError(err, "PROXY_UNRESPONSIVE") {
		t.Fatalf("stop did not reject unrelated PID/control endpoint: %v", err)
	}
	if _, err := os.Stat(pidPath); !os.IsNotExist(err) {
		t.Fatalf("reused pidfile was not removed: %v", err)
	}
	if status, err := process.Status(ctx, id); err != nil || status.Running {
		t.Fatalf("mismatched worker reported running: %+v, %v", status, err)
	}
	if _, err := process.Start(ctx, proxy.StartConfig{
		SandboxID: id, ProxySocketPath: filepath.Join(runDir, "proxy.sock"), GatewaySocketPath: filepath.Join(runDir, "gateway.sock"),
	}); !hasProxyError(err, "PROXY_UNRESPONSIVE") {
		t.Fatalf("start accepted a mismatched control endpoint: %v", err)
	}
}

type wrongWorker struct{ proxy.Controller }

func (wrongWorker) Status(_ context.Context, id string) (proxy.ProxyStatus, error) {
	return proxy.ProxyStatus{SandboxID: id, PID: os.Getpid(), Running: true}, nil
}

func processFixture(t *testing.T) (processProxy, string, string) {
	t.Helper()
	dir, err := os.MkdirTemp("", "bbp-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	t.Setenv("BEETLE_DATA_DIR", dir)
	t.Setenv("BEETLE_CONFIG_DIR", filepath.Join(dir, "cfg"))
	id := "bbtest-process"
	root := filepath.Join(dir, "run")
	runDir := filepath.Join(root, id)
	if err := os.MkdirAll(runDir, 0o700); err != nil {
		t.Fatal(err)
	}
	return processProxy{root: root}, id, runDir
}

func hasProxyError(err error, code string) bool {
	var appErr *domain.AppError
	return errors.As(err, &appErr) && strings.EqualFold(appErr.Code, code)
}
