package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"testing"
	"time"

	"github.com/RabbITCybErSeC/beetle-box/internal/domain"
	"github.com/RabbITCybErSeC/beetle-box/internal/policy"
	"github.com/RabbITCybErSeC/beetle-box/internal/proxy"
	"github.com/RabbITCybErSeC/beetle-box/internal/state"
)

func TestProxyWorkerReadsPrivateConfigAndRequiresPinnedRevision(t *testing.T) {
	dir, err := os.MkdirTemp("", "bbw-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	const id = "bbtest-worker"
	runDir := filepath.Join(dir, "run", id)
	store, err := state.NewFileStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	events, err := state.NewFileEventSink(dir)
	if err != nil {
		t.Fatal(err)
	}
	cfg := workerConfig{
		StartConfig: proxy.StartConfig{
			SandboxID: id, Revision: testWorkerRevision(),
			ProxySocketPath:   filepath.Join(runDir, "proxy.sock"),
			GatewaySocketPath: filepath.Join(runDir, "gateway.sock"),
		},
		SessionToken: "test-only-gateway-token",
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := store.WithLock(ctx, id, func(record *state.SandboxRecord) error {
		record.Profile = cfg.Revision.ProfileName
		record.Revision = cfg.Revision.Hash
		record.ProxySocket = cfg.ProxySocketPath
		record.GatewaySocket = cfg.GatewaySocketPath
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	bad := cfg
	bad.Revision.Hash = "different"
	wire, _ := json.Marshal(bad)
	if err := runProxyWorker(ctx, []string{"--sandbox", id}, bytes.NewReader(wire), store, events); err == nil {
		t.Fatal("worker accepted a revision mismatch")
	}
	bad = cfg
	bad.Revision.Rules = []policy.Rule{{ID: "different", Action: policy.ActionAllow, Host: "other.test", Port: 443}}
	wire, _ = json.Marshal(bad)
	badCtx, cancelBad := context.WithTimeout(ctx, 200*time.Millisecond)
	defer cancelBad()
	if err := runProxyWorker(badCtx, []string{"--sandbox", id}, bytes.NewReader(wire), store, events); err == nil {
		t.Fatal("worker accepted different rules claiming the pinned revision")
	}
	bad = cfg
	bad.Routes = []proxy.UpstreamRoute{{Kind: "llm", Name: "anthropic", TargetURL: "https://api.anthropic.com"}}
	wire, _ = json.Marshal(bad)
	if err := runProxyWorker(ctx, []string{"--sandbox", id}, bytes.NewReader(wire), store, events); !hasProxyError(err, "INVALID_PROXY_CONFIG") {
		t.Fatal("worker accepted a route not backed by a recorded grant")
	}
	controlPath := filepath.Join(runDir, "control.sock")
	if _, err := os.Stat(controlPath); !os.IsNotExist(err) {
		t.Fatalf("mismatched worker exposed control socket: %v", err)
	}

	wire, _ = json.Marshal(cfg)
	done := make(chan error, 1)
	go func() {
		done <- runProxyWorker(ctx, []string{"--sandbox", id}, bytes.NewReader(wire), store, events)
	}()
	conn := dialWorker(t, ctx, controlPath, done)
	info, err := os.Stat(controlPath)
	if err != nil || info.Mode().Perm() != 0o600 {
		t.Fatalf("control socket must be private: %v, %v", info, err)
	}
	pid, err := os.ReadFile(filepath.Join(runDir, "proxy.pid"))
	if err != nil || string(bytes.TrimSpace(pid)) != strconv.Itoa(os.Getpid()) {
		t.Fatal("worker did not write its PID")
	}
	if err := json.NewEncoder(conn).Encode(proxy.ControlRequest{Op: "status"}); err != nil {
		t.Fatal(err)
	}
	var response proxy.ControlResponse
	if err := json.NewDecoder(conn).Decode(&response); err != nil || response.SandboxID != id || !response.Status.Running {
		t.Fatalf("worker status unavailable: %v", err)
	}
	_ = conn.Close()
	if err := store.Delete(ctx, id); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-ctx.Done():
		t.Fatal("worker did not exit after sandbox record removal")
	}
}

func testWorkerRevision() policy.PolicyRevision {
	profile := policy.AgentOnlyProfile()
	raw, _ := json.Marshal(profile)
	return policy.PolicyRevision{
		Hash: domain.RevisionHash(fmt.Sprintf("sha256:%x", sha256.Sum256(raw))), ProfileName: profile.Name,
		Version: 1, Rules: profile.Rules, RateLimitPerMin: profile.RateLimitPerMin,
	}
}

func dialWorker(t *testing.T, ctx context.Context, path string, done <-chan error) net.Conn {
	t.Helper()
	for {
		conn, err := (&net.Dialer{}).DialContext(ctx, "unix", path)
		if err == nil {
			if deadline, ok := ctx.Deadline(); ok {
				_ = conn.SetDeadline(deadline)
			}
			t.Cleanup(func() { _ = conn.Close() })
			return conn
		}
		select {
		case err := <-done:
			t.Fatalf("worker exited before opening control socket: %v", err)
		case <-ctx.Done():
			t.Fatalf("worker socket unavailable: %v", err)
		case <-time.After(20 * time.Millisecond):
		}
	}
}
