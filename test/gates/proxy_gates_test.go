//go:build integration

package gates

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/RabbITCybErSeC/beetle-box/internal/app"
	"github.com/RabbITCybErSeC/beetle-box/internal/config"
	"github.com/RabbITCybErSeC/beetle-box/internal/domain"
	"github.com/RabbITCybErSeC/beetle-box/internal/policy"
	"github.com/RabbITCybErSeC/beetle-box/internal/proxy"
	"github.com/RabbITCybErSeC/beetle-box/internal/runtime"
	"github.com/RabbITCybErSeC/beetle-box/internal/runtime/applecli"
	"github.com/RabbITCybErSeC/beetle-box/internal/state"
)

func TestGateG3G4DetachedProxy(t *testing.T) {
	env := newGateEnv(t)
	ctx, cancel := context.WithTimeout(t.Context(), 90*time.Second)
	defer cancel()
	// Darwin's Unix socket paths are too short for the testing package's named temp dirs.
	dataDir, err := os.MkdirTemp("", "bpg")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dataDir) })
	env.dataDir = dataDir
	id := "bbtest-" + strings.TrimPrefix(filepath.Base(dataDir), "bpg")
	runDir := filepath.Join(dataDir, "run", id)
	guestBinary := filepath.Join(filepath.Dir(env.binPath), "beetle-guest-linux-arm64")
	build := exec.CommandContext(ctx, "go", "build", "-o", guestBinary, "./cmd/beetle-guest")
	build.Dir = filepath.Join("..", "..")
	build.Env = append(os.Environ(), "GOOS=linux", "GOARCH=arm64", "CGO_ENABLED=0")
	if out, err := build.CombinedOutput(); err != nil {
		t.Fatalf("build guest helper: %v, %s", err, out)
	}
	t.Setenv("BEETLE_GUEST_BIN", guestBinary)
	const profileName = "bbtest-g3-profile"
	if output := env.runBeetle("profile", "copy", "project-dev", profileName); output.exitCode != 0 {
		t.Fatal("could not copy the proxy gate profile")
	}
	profiles := config.NewFileStore(env.configDir)
	profileFile, err := profiles.LoadProfile(ctx, profileName)
	if err != nil {
		t.Fatal(err)
	}
	profile := profileFile.Policy
	revision := policy.PolicyRevision{
		Hash: policy.ProfileFingerprint(profile), ProfileName: profile.Name,
		Version: 1, Rules: profile.Rules, RateLimitPerMin: profile.RateLimitPerMin,
	}
	startConfig := proxy.StartConfig{
		SandboxID: id, Revision: revision, ProxySocketPath: filepath.Join(runDir, "proxy.sock"),
		GatewaySocketPath: filepath.Join(runDir, "gateway.sock"),
	}
	store, err := state.NewFileStore(dataDir)
	if err != nil {
		t.Fatal(err)
	}
	if err := store.WithLock(ctx, id, func(record *state.SandboxRecord) error {
		record.ContainerID = id
		record.Profile = profile.Name
		record.Revision = revision.Hash
		record.PinnedProfile = &profile
		record.ProxySocket = startConfig.ProxySocketPath
		record.GatewaySocket = startConfig.GatewaySocketPath
		record.Phase = domain.PhaseRunning
		return nil
	}); err != nil {
		t.Fatal(err)
	}

	tokenBytes := make([]byte, 32)
	if _, err := rand.Read(tokenBytes); err != nil {
		t.Fatal(err)
	}
	token := hex.EncodeToString(tokenBytes)
	wire, err := json.Marshal(struct {
		proxy.StartConfig
		SessionToken string `json:"session_token"`
	}{startConfig, token})
	if err != nil {
		t.Fatal("marshal worker fixture")
	}
	worker := exec.Command(env.binPath, "__proxy", "--sandbox", id)
	worker.Env = append(os.Environ(), "BEETLE_DATA_DIR="+dataDir, "BEETLE_CONFIG_DIR="+env.configDir)
	worker.Stdin = bytes.NewReader(wire)
	if err := worker.Start(); err != nil {
		t.Fatal(err)
	}
	workerExited := make(chan error, 1)
	go func() { workerExited <- worker.Wait(); close(workerExited) }()
	t.Cleanup(func() {
		_ = worker.Process.Kill()
		<-workerExited
	})
	controlPath := filepath.Join(runDir, "control.sock")
	status := waitForGateProxy(t, ctx, controlPath, id)
	if status.PID != worker.Process.Pid {
		t.Fatal("control endpoint did not identify the worker started by this test")
	}

	client := applecli.NewClient(applecli.Options{})
	image := os.Getenv("BEETLE_PROXY_GATE_IMAGE")
	if image == "" {
		image = "golang:1.27.4-bookworm"
	}
	const proxyURL = "http://127.0.0.1:3128"
	_, err = client.Create(ctx, runtime.ContainerSpec{
		ID: id, Command: []string{"sleep", "180"}, Image: image,
		ProxySocket: startConfig.ProxySocketPath, GatewaySocket: startConfig.GatewaySocketPath, GuestBinaryPath: guestBinary,
		Env: map[string]string{"HTTP_PROXY": proxyURL, "HTTPS_PROXY": proxyURL, "NO_PROXY": "localhost,127.0.0.1"},
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		cleanup, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		defer cancel()
		if err := client.Remove(cleanup, id, true); err != nil {
			// A successful public remove at the end already removed the VM.
			if _, inspectErr := client.Inspect(cleanup, id); inspectErr == nil {
				t.Errorf("cleanup owned proxy test VM: %v", err)
			}
		}
		_ = env.runBeetle("rm", id, "--force", "--no-input")
	})
	if err := client.Start(ctx, id); err != nil {
		t.Fatal(err)
	}
	code, err := client.Exec(ctx, id, runtime.ExecRequest{Detach: true, Command: []string{
		runtime.GuestHelperPath, "forward", "--proxy-sock", runtime.GuestProxySocket, "--gateway-sock", runtime.GuestGatewaySocket,
	}})
	if err != nil || code != 0 {
		t.Fatalf("applecli detached forwarder: %v (exit %d)", err, code)
	}

	const allowedURL = "https://proxy.golang.org/github.com/google/uuid/@v/list"
	assertAllowed := func() {
		t.Helper()
		out := env.runBeetle("exec", id, "--", "curl", "--max-time", "10", "--retry", "2", "--retry-connrefused", "-fsS", allowedURL)
		if out.exitCode != 0 || !strings.Contains(out.stdout, "v1.") {
			t.Fatalf("allowed guest request failed: exit %d: %s", out.exitCode, out.stderr)
		}
	}
	assertAllowed()
	if out := env.runBeetle("exec", id, "--", "curl", "--max-time", "3", "--noproxy", "*", "-fsS", allowedURL); out.exitCode == 0 {
		t.Fatal("guest reached the public registry without the proxy")
	}
	for _, url := range []string{"https://example.com/", "https://127.0.0.1/"} {
		out := env.runBeetle("exec", id, "--", "curl", "--max-time", "8", "--noproxy", "", "-sS", "-w", "%{http_connect}", url)
		if out.exitCode == 0 || strings.TrimSpace(out.stdout) != "403" {
			t.Fatalf("expected proxy rejection for %s: exit %d, status %q", url, out.exitCode, out.stdout)
		}
	}
	logResult := env.runBeetle("policy", "log", id, "--json")
	var rows []app.Connection
	if err := json.Unmarshal([]byte(logResult.stdout), &rows); logResult.exitCode != 0 || err != nil {
		t.Fatal("could not read proxy policy log")
	}
	for host, reason := range map[string]string{"proxy.golang.org": "matched_allow", "example.com": "no_matching_allow", "127.0.0.1": "ssrf_blocked"} {
		found := false
		for _, row := range rows {
			if row.Host == host && row.Reason == reason {
				found = true
			}
		}
		if !found {
			t.Errorf("no expected proxy event for %s (%s)", host, reason)
		}
	}
	processListing, err := exec.CommandContext(ctx, "ps", "eww", "-p", fmt.Sprint(status.PID), "-o", "command=").Output()
	if err != nil {
		t.Fatal("cannot read worker argv and environment")
	}
	assertAbsent := func(label string, data []byte) {
		t.Helper()
		if bytes.Contains(data, []byte(token)) {
			t.Errorf("gateway token was disclosed in %s", label)
		}
	}
	assertAbsent("argv or environment", processListing)
	for _, path := range []string{
		filepath.Join(runDir, "proxy.pid"), filepath.Join(runDir, "proxy.log"),
		filepath.Join(dataDir, "sandboxes", id, "events.jsonl"),
	} {
		raw, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		assertAbsent(filepath.Base(path), raw)
	}
	controlResponse, err := gateProxyStatus(ctx, controlPath)
	if err != nil {
		t.Fatal(err)
	}
	assertAbsent("control response", controlResponse)
	t.Log("G3: allowed, default deny and loopback SSRF rejection; G4: session token absent from worker diagnostics")

	t.Run("edit does not widen a running sandbox", func(t *testing.T) {
		before := waitForGateProxy(t, ctx, controlPath, id)
		if output := env.runBeetle("profile", "rule", "add", profileName, "allow", "example.com", "--port", "443"); output.exitCode != 0 {
			t.Fatal("could not save the widened profile")
		}
		edited, err := profiles.LoadProfile(ctx, profileName)
		if err != nil || policy.ProfileFingerprint(edited.Policy) == revision.Hash {
			t.Fatalf("profile edit did not create a new revision: %v", err)
		}
		output := env.runBeetle("exec", id, "--", "curl", "--max-time", "8", "--retry", "2", "--retry-connrefused",
			"--noproxy", "", "-sS", "-w", "%{http_connect}", "https://example.com/")
		if output.exitCode == 0 || strings.TrimSpace(output.stdout) != "403" {
			t.Fatalf("edited destination was not denied by the running proxy: exit %d, status %q", output.exitCode, output.stdout)
		}
		record, err := store.Get(ctx, id)
		worker := waitForGateProxy(t, ctx, controlPath, id)
		if err != nil || record.Revision != revision.Hash || worker.PinnedRevision != revision.Hash ||
			worker.Revision != before.Revision || worker.PID != before.PID {
			t.Fatalf("profile edit changed the stored or live revision: %v", err)
		}
	})
	// Restore the fixture so the recovery checks below resume without profile drift.
	current, err := profiles.LoadProfile(ctx, profileName)
	if err != nil {
		t.Fatal(err)
	}
	if policy.ProfileFingerprint(current.Policy) != revision.Hash {
		if err := profiles.SaveProfile(ctx, profileFile, current.MtimeUnixNano); err != nil {
			t.Fatalf("restore the original profile: %v", err)
		}
	}

	if err := worker.Process.Kill(); err != nil {
		t.Fatal(err)
	}
	<-workerExited
	out := env.runBeetle("exec", id, "--", "curl", "--max-time", "5", "-fsS", allowedURL)
	if out.exitCode == 0 {
		t.Fatal("worker death did not cut off guest egress")
	}
	for _, args := range [][]string{{"list"}, {"inspect", id}} {
		out := env.runBeetle(args...)
		if out.exitCode != 0 || !strings.Contains(out.stdout, "PROXY_DOWN: resume to restart the proxy") {
			t.Fatalf("%s did not reveal worker loss: %s %s", args[0], out.stdout, out.stderr)
		}
	}
	narrow := env.runBeetle("policy", "narrow", id, "--block", "proxy.golang.org", "--json")
	record, err := store.Get(ctx, id)
	if narrow.exitCode == 0 || !strings.Contains(narrow.stderr, "PROXY_DOWN") || err != nil || len(record.NarrowedHosts) != 0 {
		t.Fatal("narrow did not fail closed without modifying stored rules")
	}
	if out := env.runBeetle("resume", id, "--no-input"); out.exitCode != 0 {
		t.Fatalf("resume did not restore worker: %s %s", out.stdout, out.stderr)
	}
	assertAllowed()
	t.Log("G3/G4: worker death closed egress, narrow failed closed, and egress survived exit of the CLI that restarted the worker")
	if out := env.runBeetle("policy", "narrow", id, "--block", "proxy.golang.org"); out.exitCode != 0 {
		t.Fatalf("live narrow failed: %s", out.stderr)
	}
	for _, action := range []string{"stop", "resume"} {
		if out := env.runBeetle(action, id, "--no-input"); out.exitCode != 0 {
			t.Fatalf("%s after narrowing failed: %s %s", action, out.stdout, out.stderr)
		}
	}
	out = env.runBeetle("exec", id, "--", "curl", "--max-time", "8", "--retry", "2", "--retry-connrefused", "-sS", "-w", "%{http_connect}", allowedURL)
	if out.exitCode == 0 || strings.TrimSpace(out.stdout) != "403" {
		t.Fatalf("the persisted block was not enforced after resume: exit %d, status %q", out.exitCode, out.stdout)
	}
	if out := env.runBeetle("rm", id, "--force", "--no-input"); out.exitCode != 0 {
		t.Fatalf("remove detached worker and VM: %s %s", out.stdout, out.stderr)
	}
	if _, err := os.Stat(runDir); !os.IsNotExist(err) {
		t.Fatalf("run directory not removed: %v", err)
	}
}

func waitForGateProxy(t *testing.T, ctx context.Context, path, id string) proxy.ProxyStatus {
	t.Helper()
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	for {
		raw, err := gateProxyStatus(ctx, path)
		var response proxy.ControlResponse
		if err == nil && json.Unmarshal(raw, &response) == nil && response.SandboxID == id &&
			response.Status.SandboxID == id && response.Status.Running {
			return response.Status
		}
		select {
		case <-ctx.Done():
			t.Fatal("test proxy did not report readiness")
		case <-time.After(25 * time.Millisecond):
		}
	}
}

func gateProxyStatus(ctx context.Context, path string) ([]byte, error) {
	conn, err := (&net.Dialer{}).DialContext(ctx, "unix", path)
	if err != nil {
		return nil, err
	}
	defer conn.Close()
	_ = conn.SetDeadline(time.Now().Add(time.Second))
	if err := json.NewEncoder(conn).Encode(proxy.ControlRequest{Op: "status"}); err != nil {
		return nil, err
	}
	var response json.RawMessage
	err = json.NewDecoder(conn).Decode(&response)
	return response, err
}
