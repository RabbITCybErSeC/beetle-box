package app

import (
	"archive/tar"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/RabbITCybErSeC/beetle-box/internal/config"
	"github.com/RabbITCybErSeC/beetle-box/internal/domain"
	"github.com/RabbITCybErSeC/beetle-box/internal/policy"
	"github.com/RabbITCybErSeC/beetle-box/internal/proxy"
	"github.com/RabbITCybErSeC/beetle-box/internal/runtime"
	"github.com/RabbITCybErSeC/beetle-box/internal/runtime/runtimetest"
	"github.com/RabbITCybErSeC/beetle-box/internal/secrets/secretstest"
	"github.com/RabbITCybErSeC/beetle-box/internal/state"
	"github.com/RabbITCybErSeC/beetle-box/internal/workspace"
)

type fakeProxyController struct {
	mu          sync.Mutex
	startCalls  []proxy.StartConfig
	stopCalls   []string
	narrowCalls []struct {
		sandboxID   string
		extraBlocks []string
	}
	startErr  error
	stopErr   error
	statusErr error
	narrowErr error
	statuses  map[string]proxy.ProxyStatus
}

func newFakeProxyController() *fakeProxyController {
	return &fakeProxyController{
		statuses: make(map[string]proxy.ProxyStatus),
	}
}

func (f *fakeProxyController) Start(ctx context.Context, cfg proxy.StartConfig) (proxy.Handle, error) {
	if err := ctx.Err(); err != nil {
		return proxy.Handle{}, err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.startCalls = append(f.startCalls, cfg)
	if f.startErr != nil {
		return proxy.Handle{}, f.startErr
	}
	f.statuses[cfg.SandboxID] = proxy.ProxyStatus{
		SandboxID:   cfg.SandboxID,
		Running:     true,
		PID:         4242,
		Revision:    cfg.Revision.Hash,
		LastUpdated: time.Now().UTC(),
	}
	return proxy.Handle{
		SandboxID:         cfg.SandboxID,
		PID:               4242,
		ProxySocketPath:   cfg.ProxySocketPath,
		GatewaySocketPath: cfg.GatewaySocketPath,
		StartedAt:         time.Now().UTC(),
	}, nil
}

func (f *fakeProxyController) Stop(ctx context.Context, sandboxID string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.stopCalls = append(f.stopCalls, sandboxID)
	if f.stopErr != nil {
		return f.stopErr
	}
	delete(f.statuses, sandboxID)
	return nil
}

func (f *fakeProxyController) Status(ctx context.Context, sandboxID string) (proxy.ProxyStatus, error) {
	if err := ctx.Err(); err != nil {
		return proxy.ProxyStatus{}, err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.statusErr != nil {
		return proxy.ProxyStatus{}, f.statusErr
	}
	st, ok := f.statuses[sandboxID]
	if !ok {
		return proxy.ProxyStatus{SandboxID: sandboxID, Running: false}, nil
	}
	return st, nil
}

func (f *fakeProxyController) NarrowPolicy(ctx context.Context, sandboxID string, extraBlocks []string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.narrowCalls = append(f.narrowCalls, struct {
		sandboxID   string
		extraBlocks []string
	}{
		sandboxID:   sandboxID,
		extraBlocks: slices.Clone(extraBlocks),
	})
	return f.narrowErr
}

type testHarness struct {
	rt      *runtimetest.FakeRuntime
	secrets *secretstest.FakeStore
	proxy   *fakeProxyController
	state   *state.FileStore
	events  *state.FileEventSink
	ws      *workspace.LocalManager
	cfg     *config.FileStore
	svcs    *Services
	rootDir string
}

func newTestHarness(t *testing.T) *testHarness {
	t.Helper()
	root := t.TempDir()
	guestBinary := filepath.Join(root, "guest")
	if err := os.WriteFile(guestBinary, nil, 0o700); err != nil {
		t.Fatal(err)
	}

	rt := runtimetest.NewFakeRuntime()
	sec := secretstest.NewFakeStore()
	px := newFakeProxyController()
	st, err := state.NewFileStore(filepath.Join(root, "state"))
	if err != nil {
		t.Fatalf("NewFileStore: %v", err)
	}
	ev, err := state.NewFileEventSink(filepath.Join(root, "state"))
	if err != nil {
		t.Fatalf("NewFileEventSink: %v", err)
	}
	ws := workspace.NewLocalManager(filepath.Join(root, "workspace"))
	cfg := config.NewFileStore(filepath.Join(root, "config"))

	svcs, err := NewServices(Dependencies{
		Runtime:         rt,
		Policy:          policy.NewEngine(),
		Proxy:           px,
		Secrets:         sec,
		Workspace:       ws,
		Config:          cfg,
		State:           st,
		Events:          ev,
		GuestBinaryPath: guestBinary,
	})
	if err != nil {
		t.Fatalf("NewServices: %v", err)
	}

	return &testHarness{
		rt:      rt,
		secrets: sec,
		proxy:   px,
		state:   st,
		events:  ev,
		ws:      ws,
		cfg:     cfg,
		svcs:    svcs,
		rootDir: root,
	}
}

func TestDoctorServiceCheckAggregatesRuntimeAndSecrets(t *testing.T) {
	ctx := context.Background()
	h := newTestHarness(t)

	rep, err := h.svcs.Doctor.Check(ctx, DoctorRequest{Interactive: false})
	if err != nil {
		t.Fatalf("Check(healthy): %v", err)
	}
	if !rep.OK {
		t.Fatalf("Check(healthy) OK = false, want true: %+v", rep)
	}
	if len(rep.Checks) < 2 {
		t.Fatalf("Check(healthy) len(Checks) = %d, want >= 2", len(rep.Checks))
	}

	// Simulate failing runtime and locked keychain.
	h.rt.SetDoctor(runtime.HealthReport{}, errors.New("container daemon unreachable"))
	h.secrets.SetLocked(true)

	rep, err = h.svcs.Doctor.Check(ctx, DoctorRequest{Interactive: false})
	if err != nil {
		t.Fatalf("Check(failing) returned err: %v", err)
	}
	if rep.OK {
		t.Fatalf("Check(failing) OK = true, want false")
	}

	var failedCount int
	for _, chk := range rep.Checks {
		if chk.Status == "FAIL" {
			failedCount++
			if strings.TrimSpace(chk.NextStep) == "" {
				t.Fatalf("failing check %q missing actionable NextStep", chk.Name)
			}
		}
	}
	if failedCount != 2 {
		t.Fatalf("failedCount = %d, want 2 (%+v)", failedCount, rep.Checks)
	}
}

func TestDoctorServiceDiskUsageReportsStoppedSandboxes(t *testing.T) {
	ctx := context.Background()
	h := newTestHarness(t)

	h.rt.SetDiskUsage(runtime.DiskUsageReport{
		ImagesBytes:     1000,
		ContainersBytes: 2000,
		VolumesBytes:    500,
		TotalBytes:      3500,
	})

	for _, rec := range []state.SandboxRecord{
		{ID: "sb-stop-1", Name: "stop1", Phase: domain.PhaseStopped},
		{ID: "sb-stop-2", Name: "stop2", Phase: domain.PhaseStopped},
		{ID: "sb-run-1", Name: "run1", Phase: domain.PhaseRunning},
	} {
		r := rec
		if err := h.state.WithLock(ctx, r.ID, func(dst *state.SandboxRecord) error {
			*dst = r
			return nil
		}); err != nil {
			t.Fatalf("seed state %s: %v", r.ID, err)
		}
	}

	summary, err := h.svcs.Doctor.DiskUsage(ctx)
	if err != nil {
		t.Fatalf("DiskUsage: %v", err)
	}
	if summary.TotalBytes != 3500 {
		t.Fatalf("TotalBytes = %d, want 3500", summary.TotalBytes)
	}
	if summary.StoppedCount != 2 {
		t.Fatalf("StoppedCount = %d, want 2", summary.StoppedCount)
	}
	joinedWarnings := strings.ToLower(strings.Join(summary.Warnings, "\n"))
	if !strings.Contains(joinedWarnings, "stopped") || !strings.Contains(joinedWarnings, "space") {
		t.Fatalf("expected stopped-sandbox storage warning, got %v", summary.Warnings)
	}
}

func TestDoctorServiceSupportBundleRedactsSecrets(t *testing.T) {
	ctx := context.Background()
	h := newTestHarness(t)

	rawSecret := "sk-live-super-secret-value-12345"
	if err := h.state.WithLock(ctx, "sb-sec", func(dst *state.SandboxRecord) error {
		dst.Name = "sec-box"
		dst.Phase = domain.PhaseRunning
		return nil
	}); err != nil {
		t.Fatalf("seed state: %v", err)
	}

	if err := h.events.Append(ctx, state.Event{
		ID:        "ev-1",
		SandboxID: "sb-sec",
		Timestamp: time.Now().UTC(),
		Level:     "info",
		Source:    "app",
		Kind:      "secret.injected",
		Message:   "injected credential",
		Fields: map[string]any{
			"token": domain.NewSecret(rawSecret),
		},
	}); err != nil {
		t.Fatalf("append event: %v", err)
	}

	outPath := filepath.Join(h.rootDir, "bundle.json")
	bundle, err := h.svcs.Doctor.SupportBundle(ctx, BundleRequest{
		SandboxID:  "sb-sec",
		OutputPath: outPath,
	})
	if err != nil {
		t.Fatalf("SupportBundle: %v", err)
	}

	if !strings.Contains(bundle.PayloadJSON, "[REDACTED]") {
		t.Fatalf("PayloadJSON missing [REDACTED]: %s", bundle.PayloadJSON)
	}
	if strings.Contains(bundle.PayloadJSON, rawSecret) {
		t.Fatalf("PayloadJSON leaked raw secret!")
	}

	exported, err := os.ReadFile(outPath)
	if err != nil {
		t.Fatalf("read exported bundle: %v", err)
	}
	if strings.Contains(string(exported), rawSecret) {
		t.Fatalf("exported bundle file leaked raw secret!")
	}

	var decoded SupportBundle
	if err := json.Unmarshal(exported, &decoded); err != nil {
		t.Fatalf("unmarshal exported bundle: %v", err)
	}
	if len(decoded.Sandboxes) != 1 || decoded.Sandboxes[0].ID != "sb-sec" {
		t.Fatalf("unexpected decoded sandboxes: %+v", decoded.Sandboxes)
	}
}

func initGitRepo(t *testing.T, dir string, files map[string]string) string {
	t.Helper()
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatalf("mkdir repo: %v", err)
	}
	runGit := func(args ...string) string {
		t.Helper()
		cmd := exec.Command("git", append([]string{"-C", dir}, args...)...)
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, string(out))
		}
		return strings.TrimSpace(string(out))
	}
	runGit("init")
	runGit("config", "user.name", "Test User")
	runGit("config", "user.email", "test@example.com")
	for rel, content := range files {
		full := filepath.Join(dir, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			t.Fatalf("mkdir file: %v", err)
		}
		if err := os.WriteFile(full, []byte(content), 0o644); err != nil {
			t.Fatalf("write file: %v", err)
		}
	}
	runGit("add", ".")
	runGit("commit", "-m", "initial commit")
	return runGit("rev-parse", "HEAD")
}

func TestSandboxServiceIdempotentCreateAndCollision(t *testing.T) {
	ctx := context.Background()
	h := newTestHarness(t)

	repoA := filepath.Join(h.rootDir, "repo-a")
	commitA := initGitRepo(t, repoA, map[string]string{"main.go": "package main\n"})

	repoB := filepath.Join(h.rootDir, "repo-b")
	initGitRepo(t, repoB, map[string]string{"main.go": "package main\n"})

	first, err := h.svcs.Sandbox.Create(ctx, CreateSandboxRequest{
		Name:     "api-work",
		RepoPath: repoA,
		Commit:   commitA,
		Profile:  "offline",
	})
	if err != nil {
		t.Fatalf("Create first: %v", err)
	}
	if first.Reused {
		t.Fatalf("first Create Reused = true, want false")
	}
	if first.Sandbox.Phase != domain.PhaseRunning {
		t.Fatalf("first Phase = %q, want running", first.Sandbox.Phase)
	}

	// Verify offline NetworkNone and empty proxy sockets, plus snapshot stream-in.
	spec, ok := h.rt.CreatedSpec(first.Sandbox.ContainerID)
	if !ok {
		t.Fatalf("CreatedSpec(%q) not found", first.Sandbox.ContainerID)
	}
	if spec.Network != runtime.NetworkNone {
		t.Fatalf("spec.Network = %q, want %q", spec.Network, runtime.NetworkNone)
	}
	if spec.ProxySocket != "" || spec.GatewaySocket != "" {
		t.Fatalf("offline sandbox should omit sockets, got proxy=%q gateway=%q", spec.ProxySocket, spec.GatewaySocket)
	}
	if len(h.proxy.startCalls) != 0 {
		t.Fatalf("offline create should not start proxy, got %d calls", len(h.proxy.startCalls))
	}
	if calls := h.rt.ExecCalls(); len(calls) == 0 || !slices.Equal(calls[0].Request.Command, []string{"tar", "-xf", "-", "-C", "/workspace"}) {
		t.Fatalf("expected snapshot tar stream-in Exec call, got %+v", calls)
	}

	// Idempotent reuse with same name, repo, commit, profile.
	second, err := h.svcs.Sandbox.Create(ctx, CreateSandboxRequest{
		Name:     "api-work",
		RepoPath: repoA,
		Commit:   commitA,
		Profile:  "offline",
	})
	if err != nil {
		t.Fatalf("Create second: %v", err)
	}
	if !second.Reused {
		t.Fatalf("second Create Reused = false, want true")
	}
	if second.Sandbox.ID != first.Sandbox.ID {
		t.Fatalf("reused ID = %q, want %q", second.Sandbox.ID, first.Sandbox.ID)
	}

	// Collision on same name with different repo.
	_, err = h.svcs.Sandbox.Create(ctx, CreateSandboxRequest{
		Name:     "api-work",
		RepoPath: repoB,
		Profile:  "offline",
	})
	if err == nil {
		t.Fatalf("expected SANDBOX_NAME_COLLISION, got nil")
	}
	var appErr *domain.AppError
	if !errors.As(err, &appErr) || appErr.Code != "SANDBOX_NAME_COLLISION" {
		t.Fatalf("expected SANDBOX_NAME_COLLISION, got %v", err)
	}
}

func TestSandboxServiceRollbackOnSnapshotStreamError(t *testing.T) {
	ctx := context.Background()
	h := newTestHarness(t)

	repo := filepath.Join(h.rootDir, "repo-rb")
	initGitRepo(t, repo, map[string]string{"README.md": "hi\n"})

	h.rt.SetExecResult(1, "", errors.New("tar failed"))

	_, err := h.svcs.Sandbox.Create(ctx, CreateSandboxRequest{
		Name:           "rb-box",
		RepoPath:       repo,
		Profile:        "agent-only",
		ProxySocketDir: filepath.Join(h.rootDir, "socks"),
	})
	if err == nil {
		t.Fatalf("expected Create error on Exec failure")
	}

	containers, _ := h.rt.List(ctx)
	if len(containers) != 0 {
		t.Fatalf("expected container rollback, found %d containers", len(containers))
	}
	records, _ := h.state.List(ctx)
	if len(records) != 0 {
		t.Fatalf("expected no persisted state on rollback, found %d", len(records))
	}
	if len(h.proxy.stopCalls) != 1 {
		t.Fatalf("expected proxy rollback Stop call, got %d", len(h.proxy.stopCalls))
	}
}

type unreachableRuntime struct {
	runtime.Runtime
}

func (u unreachableRuntime) List(context.Context) ([]runtime.ContainerInfo, error) {
	return nil, errors.New("daemon offline")
}

func (u unreachableRuntime) Inspect(context.Context, string) (runtime.ContainerInfo, error) {
	return runtime.ContainerInfo{}, errors.New("daemon offline")
}

func TestSandboxServiceReconcilesUnreachableRuntimeAsUnknown(t *testing.T) {
	ctx := context.Background()
	h := newTestHarness(t)

	if err := h.state.WithLock(ctx, "sb-unk", func(dst *state.SandboxRecord) error {
		dst.Name = "unk"
		dst.ContainerID = "sb-unk"
		dst.Phase = domain.PhaseRunning
		return nil
	}); err != nil {
		t.Fatalf("seed state: %v", err)
	}

	svcs, err := NewServices(Dependencies{
		Runtime:   unreachableRuntime{Runtime: h.rt},
		Policy:    policy.NewEngine(),
		Proxy:     h.proxy,
		Secrets:   h.secrets,
		Workspace: h.ws,
		Config:    h.cfg,
		State:     h.state,
		Events:    h.events,
	})
	if err != nil {
		t.Fatalf("NewServices: %v", err)
	}

	listed, err := svcs.Sandbox.List(ctx)
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	if len(listed) != 1 || listed[0].Phase != domain.PhaseUnknown || len(listed[0].Warnings) == 0 {
		t.Fatalf("List expected PhaseUnknown with warning, got %+v", listed)
	}

	inspected, err := svcs.Sandbox.Inspect(ctx, "sb-unk")
	if err != nil {
		t.Fatalf("Inspect: %v", err)
	}
	if inspected.Phase != domain.PhaseUnknown || len(inspected.Warnings) == 0 {
		t.Fatalf("Inspect expected PhaseUnknown with warning, got %+v", inspected)
	}
}

func TestSandboxServiceStopResumeConsentGatesAndExec(t *testing.T) {
	ctx := context.Background()
	h := newTestHarness(t)

	repo := filepath.Join(h.rootDir, "repo-life")
	initGitRepo(t, repo, map[string]string{"app.txt": "v1\n"})

	created, err := h.svcs.Sandbox.Create(ctx, CreateSandboxRequest{
		Name:     "life-1",
		RepoPath: repo,
		Profile:  "offline",
	})
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	id := created.Sandbox.ID

	// Exec preserves guest exit code verbatim (42 and 127).
	h.rt.SetExecResult(42, "", nil)
	code, err := h.svcs.Sandbox.Exec(ctx, ExecRequest{SandboxID: id, Command: []string{"false"}})
	if err != nil || code != 42 {
		t.Fatalf("Exec(42) = (%d, %v), want (42, nil)", code, err)
	}
	h.rt.SetExecResult(127, "", nil)
	code, err = h.svcs.Sandbox.Exec(ctx, ExecRequest{SandboxID: id, Command: []string{"missing"}})
	if err != nil || code != 127 {
		t.Fatalf("Exec(127) = (%d, %v), want (127, nil)", code, err)
	}

	// Logs & Stats work on running sandbox.
	h.rt.AppendLogs(created.Sandbox.ContainerID, []byte("boot ok\n"))
	var logBuf bytes.Buffer
	if err := h.svcs.Sandbox.Logs(ctx, LogsRequest{SandboxID: id, Out: &logBuf}); err != nil {
		t.Fatalf("Logs: %v", err)
	}
	if !strings.Contains(logBuf.String(), "boot ok") {
		t.Fatalf("Logs output = %q, want boot ok", logBuf.String())
	}
	if _, err := h.svcs.Sandbox.Stats(ctx, id); err != nil {
		t.Fatalf("Stats: %v", err)
	}

	// Stop sandbox.
	stopped, err := h.svcs.Sandbox.Stop(ctx, id)
	if err != nil {
		t.Fatalf("Stop: %v", err)
	}
	if stopped.Phase != domain.PhaseStopped {
		t.Fatalf("Stop Phase = %q, want stopped", stopped.Phase)
	}

	// Exec on stopped sandbox fails with ExitRuntimeExecError without calling runtime.Exec.
	beforeCalls := len(h.rt.ExecCalls())
	code, err = h.svcs.Sandbox.Exec(ctx, ExecRequest{SandboxID: id, Command: []string{"echo"}})
	if err == nil || code != domain.ExitRuntimeExecError {
		t.Fatalf("Exec(stopped) = (%d, %v), want (%d, err)", code, err, domain.ExitRuntimeExecError)
	}
	if len(h.rt.ExecCalls()) != beforeCalls {
		t.Fatalf("Exec(stopped) should not invoke runtime.Exec")
	}

	// Seed a second running sandbox so we can verify Prune targets stopped only.
	h.rt.SetExecResult(0, "", nil)
	run2, err := h.svcs.Sandbox.Create(ctx, CreateSandboxRequest{
		Name:     "life-run",
		RepoPath: repo,
		Profile:  "offline",
	})
	if err != nil {
		t.Fatalf("Create run2: %v", err)
	}

	// Prune DryRun lists only the stopped sandbox.
	dry, err := h.svcs.Sandbox.Prune(ctx, PruneRequest{DryRun: true})
	if err != nil {
		t.Fatalf("Prune(DryRun): %v", err)
	}
	if len(dry.Candidates) != 1 || dry.Candidates[0].ID != id {
		t.Fatalf("Prune(DryRun) candidates = %+v, want only %s", dry.Candidates, id)
	}

	// NoInput without Force fails closed with ExitApprovalRequired (3) on Remove, Prune, Reset.
	if err := h.svcs.Sandbox.Remove(ctx, RemoveSandboxRequest{ID: id, NoInput: true}); domain.ExitCodeOf(err) != domain.ExitApprovalRequired {
		t.Fatalf("Remove(NoInput) exit = %d, want %d", domain.ExitCodeOf(err), domain.ExitApprovalRequired)
	}
	if _, err := h.svcs.Sandbox.Prune(ctx, PruneRequest{NoInput: true}); domain.ExitCodeOf(err) != domain.ExitApprovalRequired {
		t.Fatalf("Prune(NoInput) exit = %d, want %d", domain.ExitCodeOf(err), domain.ExitApprovalRequired)
	}
	if _, err := h.svcs.Sandbox.Reset(ctx, ResetSandboxRequest{ID: id, NoInput: true}); domain.ExitCodeOf(err) != domain.ExitApprovalRequired {
		t.Fatalf("Reset(NoInput) exit = %d, want %d", domain.ExitCodeOf(err), domain.ExitApprovalRequired)
	}

	// Resume brings stopped sandbox back to running.
	resumed, err := h.svcs.Sandbox.Resume(ctx, id)
	if err != nil {
		t.Fatalf("Resume: %v", err)
	}
	if resumed.Phase != domain.PhaseRunning {
		t.Fatalf("Resume Phase = %q, want running", resumed.Phase)
	}

	// Force Reset streams baseline snapshot back.
	h.rt.SetExecResult(0, "", nil)
	if _, err := h.svcs.Sandbox.Reset(ctx, ResetSandboxRequest{ID: id, Force: true, NoInput: true}); err != nil {
		t.Fatalf("Reset(Force): %v", err)
	}

	// Stop id again, then Prune with Force removes only id and leaves run2.
	if _, err := h.svcs.Sandbox.Stop(ctx, id); err != nil {
		t.Fatalf("Stop 2: %v", err)
	}
	pruned, err := h.svcs.Sandbox.Prune(ctx, PruneRequest{Force: true, NoInput: true})
	if err != nil {
		t.Fatalf("Prune(Force): %v", err)
	}
	if !slices.Equal(pruned.Removed, []string{id}) {
		t.Fatalf("Prune(Force) removed = %v, want [%s]", pruned.Removed, id)
	}
	if _, err := h.state.Get(ctx, run2.Sandbox.ID); err != nil {
		t.Fatalf("running sandbox %s should remain after Prune: %v", run2.Sandbox.ID, err)
	}
}

func TestScopedPruneOnlyRemovesPreviewedSandboxesStillStopped(t *testing.T) {
	ctx := t.Context()
	harness := newTestHarness(t)
	repo := t.TempDir()
	initGitRepo(t, repo, map[string]string{"README.md": "prune test"})
	sandboxes := harness.svcs.Sandbox
	create := func(name string) SandboxView {
		t.Helper()
		result, err := sandboxes.Create(ctx, CreateSandboxRequest{Name: name, RepoPath: repo, Profile: "offline"})
		if err != nil {
			t.Fatal(err)
		}
		return result.Sandbox
	}
	stop := func(sandbox SandboxView) {
		t.Helper()
		if _, err := sandboxes.Stop(ctx, sandbox.ID); err != nil {
			t.Fatal(err)
		}
	}
	staysStopped := create("stays-stopped")
	restarted := create("restarted")
	stopsLater := create("stops-later")
	stop(staysStopped)
	stop(restarted)

	preview, err := sandboxes.Prune(ctx, PruneRequest{DryRun: true})
	if err != nil {
		t.Fatal(err)
	}
	var ids []string
	for _, sandbox := range preview.Candidates {
		ids = append(ids, sandbox.ID)
	}
	if len(ids) != 2 || !slices.Contains(ids, staysStopped.ID) || !slices.Contains(ids, restarted.ID) {
		t.Fatalf("preview = %v; want %s and %s", ids, staysStopped.ID, restarted.ID)
	}
	if err := harness.rt.Start(ctx, restarted.ContainerID); err != nil {
		t.Fatal(err)
	}
	stop(stopsLater)

	result, err := sandboxes.Prune(ctx, PruneRequest{IDs: ids, Force: true})
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(result.Removed, []string{staysStopped.ID}) || !slices.Equal(result.Skipped, []string{restarted.ID}) {
		t.Errorf("removed %v, skipped %v; want removed [%s], skipped [%s]", result.Removed, result.Skipped, staysStopped.ID, restarted.ID)
	}
	for _, sandbox := range []SandboxView{restarted, stopsLater} {
		if _, err := harness.rt.Inspect(ctx, sandbox.ContainerID); err != nil {
			t.Errorf("container %s should remain: %v", sandbox.ContainerID, err)
		}
		if _, err := harness.state.Get(ctx, sandbox.ID); err != nil {
			t.Errorf("state for %s should remain: %v", sandbox.ID, err)
		}
	}
}

func buildTestTar(t *testing.T, entries []struct {
	name     string
	typeflag byte
	body     string
	linkname string
}) []byte {
	t.Helper()
	var buf bytes.Buffer
	tw := tar.NewWriter(&buf)
	for _, e := range entries {
		tf := e.typeflag
		if tf == 0 {
			tf = tar.TypeReg
		}
		hdr := &tar.Header{
			Name:     e.name,
			Mode:     0o644,
			Size:     int64(len(e.body)),
			Typeflag: tf,
			Linkname: e.linkname,
		}
		if err := tw.WriteHeader(hdr); err != nil {
			t.Fatalf("WriteHeader(%s): %v", e.name, err)
		}
		if len(e.body) > 0 {
			if _, err := tw.Write([]byte(e.body)); err != nil {
				t.Fatalf("Write(%s): %v", e.name, err)
			}
		}
	}
	if err := tw.Close(); err != nil {
		t.Fatalf("Close tar: %v", err)
	}
	return buf.Bytes()
}

func TestWorkspaceServiceReviewChangesAndExport(t *testing.T) {
	ctx := context.Background()
	h := newTestHarness(t)

	repo := filepath.Join(h.rootDir, "repo-ws")
	initGitRepo(t, repo, map[string]string{"hello.txt": "hello\n"})

	created, err := h.svcs.Sandbox.Create(ctx, CreateSandboxRequest{
		Name:     "ws-box",
		RepoPath: repo,
		Profile:  "offline",
	})
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	id := created.Sandbox.ID

	// Guest tar contains modified hello.txt and added new.txt.
	guestTar := buildTestTar(t, []struct {
		name     string
		typeflag byte
		body     string
		linkname string
	}{
		{name: "hello.txt", body: "hello world\n"},
		{name: "new.txt", body: "brand new\n"},
	})
	h.rt.SetExecHandler(func(_ context.Context, _ string, req runtime.ExecRequest) (int, error) {
		if req.Stdout != nil {
			_, _ = req.Stdout.Write(guestTar)
		}
		return 0, nil
	})

	cs, err := h.svcs.Workspace.ReviewChanges(ctx, id)
	if err != nil {
		t.Fatalf("ReviewChanges: %v", err)
	}
	if len(cs.Changes) != 2 {
		t.Fatalf("len(Changes) = %d, want 2 (%+v)", len(cs.Changes), cs.Changes)
	}

	// Stopped sandboxes fail fast without trying to exec tar in the guest.
	if _, err := h.svcs.Sandbox.Stop(ctx, id); err != nil {
		t.Fatalf("Stop: %v", err)
	}
	execCalled := false
	h.rt.SetExecHandler(func(_ context.Context, _ string, _ runtime.ExecRequest) (int, error) {
		execCalled = true
		return 0, errors.New("unexpected exec")
	})
	_, err = h.svcs.Workspace.ReviewChanges(ctx, id)
	var notRunning *domain.AppError
	if !errors.As(err, &notRunning) || notRunning.Code != "SANDBOX_NOT_RUNNING" {
		t.Fatalf("stopped ReviewChanges err = %v, want SANDBOX_NOT_RUNNING", err)
	}
	if execCalled {
		t.Fatal("ReviewChanges invoked runtime.Exec on a stopped sandbox")
	}
	if _, err := h.svcs.Sandbox.Resume(ctx, id); err != nil {
		t.Fatalf("Resume: %v", err)
	}
	h.rt.SetExecHandler(func(_ context.Context, _ string, req runtime.ExecRequest) (int, error) {
		if req.Stdout != nil {
			_, _ = req.Stdout.Write(guestTar)
		}
		return 0, nil
	})

	// Export to destination with existing hello.txt under NoInput without Overwrite -> ExitApprovalRequired (3).
	destDir := filepath.Join(h.rootDir, "export-dest")
	if err := os.MkdirAll(destDir, 0o755); err != nil {
		t.Fatalf("mkdir dest: %v", err)
	}
	if err := os.WriteFile(filepath.Join(destDir, "hello.txt"), []byte("existing"), 0o644); err != nil {
		t.Fatalf("write existing: %v", err)
	}

	_, err = h.svcs.Workspace.Export(ctx, ExportChangesRequest{
		SandboxID: id,
		DestPath:  destDir,
		NoInput:   true,
		Overwrite: false,
	})
	if domain.ExitCodeOf(err) != domain.ExitApprovalRequired {
		t.Fatalf("Export(overwrite needed) exit = %d (%v), want %d", domain.ExitCodeOf(err), err, domain.ExitApprovalRequired)
	}
	gotExisting, _ := os.ReadFile(filepath.Join(destDir, "hello.txt"))
	if string(gotExisting) != "existing" {
		t.Fatalf("existing file was modified without consent: %q", string(gotExisting))
	}

	// Export with Overwrite: true succeeds.
	res, err := h.svcs.Workspace.Export(ctx, ExportChangesRequest{
		SandboxID: id,
		DestPath:  destDir,
		NoInput:   true,
		Overwrite: true,
	})
	if err != nil {
		t.Fatalf("Export(Overwrite): %v", err)
	}
	if len(res.Exported) != 2 {
		t.Fatalf("Exported = %v, want 2 files", res.Exported)
	}
}

func TestWorkspaceServiceReviewedExportIdentity(t *testing.T) {
	ctx := context.Background()
	h := newTestHarness(t)

	repo := filepath.Join(h.rootDir, "repo-reviewed")
	initGitRepo(t, repo, map[string]string{"hello.txt": "hello\n"})
	created, err := h.svcs.Sandbox.Create(ctx, CreateSandboxRequest{
		Name:     "reviewed-box",
		RepoPath: repo,
		Profile:  "offline",
	})
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	id := created.Sandbox.ID

	reviewedTar := buildTestTar(t, []struct {
		name     string
		typeflag byte
		body     string
		linkname string
	}{
		{name: "hello.txt", body: "hello reviewed\n"},
		{name: "new.txt", body: "new file\n"},
	})
	writeTar := func(body []byte) {
		h.rt.SetExecHandler(func(_ context.Context, _ string, req runtime.ExecRequest) (int, error) {
			if req.Stdout != nil {
				_, _ = req.Stdout.Write(body)
			}
			return 0, nil
		})
	}
	writeTar(reviewedTar)

	review, err := h.svcs.Workspace.ReviewChanges(ctx, id)
	if err != nil {
		t.Fatalf("ReviewChanges: %v", err)
	}
	if review.ReviewID == "" {
		t.Fatal("ReviewChanges returned an empty ReviewID")
	}

	dest := filepath.Join(h.rootDir, "reviewed-export")
	writeTar(reviewedTar)
	result, err := h.svcs.Workspace.Export(ctx, ExportChangesRequest{
		SandboxID:     id,
		DestPath:      dest,
		Paths:         []string{"new.txt"},
		ReviewID:      review.ReviewID,
		RequireReview: true,
	})
	if err != nil {
		t.Fatalf("matching reviewed Export: %v", err)
	}
	if !slices.Equal(result.Exported, []string{"new.txt"}) {
		t.Fatalf("Exported = %v, want [new.txt]", result.Exported)
	}

	changedTar := buildTestTar(t, []struct {
		name     string
		typeflag byte
		body     string
		linkname string
	}{
		{name: "hello.txt", body: "hello changed!\n"},
		{name: "new.txt", body: "new file\n"},
		{name: "late.txt", body: "late\n"},
	})
	staleDest := filepath.Join(h.rootDir, "stale-export")
	writeTar(changedTar)
	_, err = h.svcs.Workspace.Export(ctx, ExportChangesRequest{
		SandboxID:     id,
		DestPath:      staleDest,
		Paths:         []string{"new.txt"},
		ReviewID:      review.ReviewID,
		RequireReview: true,
	})
	if !hasErrorCode(err, "REVIEW_STALE") {
		t.Fatalf("stale Export error = %v, want REVIEW_STALE", err)
	}
	if entries, readErr := os.ReadDir(staleDest); readErr != nil && !os.IsNotExist(readErr) {
		t.Fatalf("read stale destination: %v", readErr)
	} else if len(entries) != 0 {
		t.Fatalf("stale export wrote %v", entries)
	}

	writeTar(reviewedTar)
	_, err = h.svcs.Workspace.Export(ctx, ExportChangesRequest{
		SandboxID:     id,
		DestPath:      filepath.Join(h.rootDir, "missing-identity"),
		RequireReview: true,
	})
	if !hasErrorCode(err, "REVIEW_STALE") {
		t.Fatalf("missing review identity error = %v, want REVIEW_STALE", err)
	}

	// Direct CLI export keeps its existing unchecked contract.
	writeTar(changedTar)
	direct, err := h.svcs.Workspace.Export(ctx, ExportChangesRequest{
		SandboxID: id,
		DestPath:  filepath.Join(h.rootDir, "direct-export"),
	})
	if err != nil {
		t.Fatalf("direct Export: %v", err)
	}
	if len(direct.Exported) == 0 {
		t.Fatalf("direct Export wrote nothing: %+v", direct)
	}
}

func TestWorkspaceServiceCopyInAndCopyOutSecurity(t *testing.T) {
	ctx := context.Background()
	h := newTestHarness(t)

	repo := filepath.Join(h.rootDir, "repo-copy")
	initGitRepo(t, repo, map[string]string{"a.txt": "a\n"})

	created, err := h.svcs.Sandbox.Create(ctx, CreateSandboxRequest{
		Name:     "copy-box",
		RepoPath: repo,
		Profile:  "offline",
	})
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	id := created.Sandbox.ID

	hostRoot := filepath.Join(h.rootDir, "host-copy")
	outsideDir := filepath.Join(h.rootDir, "outside")
	if err := os.MkdirAll(hostRoot, 0o755); err != nil {
		t.Fatalf("mkdir hostRoot: %v", err)
	}
	if err := os.MkdirAll(outsideDir, 0o755); err != nil {
		t.Fatalf("mkdir outsideDir: %v", err)
	}
	if err := os.WriteFile(filepath.Join(outsideDir, "secret.txt"), []byte("top-secret"), 0o600); err != nil {
		t.Fatalf("write outside: %v", err)
	}
	if err := os.Symlink(filepath.Join(outsideDir, "secret.txt"), filepath.Join(hostRoot, "escape-link")); err != nil {
		t.Fatalf("symlink: %v", err)
	}
	if err := os.WriteFile(filepath.Join(hostRoot, "good.txt"), []byte("good"), 0o644); err != nil {
		t.Fatalf("write good.txt: %v", err)
	}

	// CopyIn rejects traversal and symlink escape before calling runtime.Exec.
	callsBefore := len(h.rt.ExecCalls())
	if _, err := h.svcs.Workspace.CopyIn(ctx, CopyInRequest{
		SandboxID:   id,
		HostRoot:    hostRoot,
		HostRelPath: "../outside/secret.txt",
	}); domain.ExitCodeOf(err) != domain.ExitPolicyDenied {
		t.Fatalf("CopyIn(../) exit = %d (%v), want %d", domain.ExitCodeOf(err), err, domain.ExitPolicyDenied)
	}
	if _, err := h.svcs.Workspace.CopyIn(ctx, CopyInRequest{
		SandboxID:   id,
		HostRoot:    hostRoot,
		HostRelPath: "escape-link",
	}); domain.ExitCodeOf(err) != domain.ExitPolicyDenied {
		t.Fatalf("CopyIn(symlink) exit = %d (%v), want %d", domain.ExitCodeOf(err), err, domain.ExitPolicyDenied)
	}
	if len(h.rt.ExecCalls()) != callsBefore {
		t.Fatalf("rejected CopyIn should not invoke runtime.Exec")
	}

	// Valid CopyIn streams tar to guest.
	copyInRes, err := h.svcs.Workspace.CopyIn(ctx, CopyInRequest{
		SandboxID:   id,
		HostRoot:    hostRoot,
		HostRelPath: "good.txt",
	})
	if err != nil {
		t.Fatalf("CopyIn(good.txt): %v", err)
	}
	if !slices.Equal(copyInRes.Files, []string{"good.txt"}) {
		t.Fatalf("CopyIn files = %v, want [good.txt]", copyInRes.Files)
	}

	// CopyOut rejects traversal before calling runtime.Exec.
	callsBefore = len(h.rt.ExecCalls())
	if _, err := h.svcs.Workspace.CopyOut(ctx, CopyOutRequest{
		SandboxID: id,
		GuestPath: "../etc/passwd",
		HostRoot:  hostRoot,
	}); domain.ExitCodeOf(err) != domain.ExitPolicyDenied {
		t.Fatalf("CopyOut(../) exit = %d (%v), want %d", domain.ExitCodeOf(err), err, domain.ExitPolicyDenied)
	}
	if len(h.rt.ExecCalls()) != callsBefore {
		t.Fatalf("rejected CopyOut path should not invoke runtime.Exec")
	}

	// CopyOut rejects tar stream containing symlink, hardlink, or FIFO.
	for _, bad := range []struct {
		name     string
		typeflag byte
		linkname string
	}{
		{name: "bad-sym", typeflag: tar.TypeSymlink, linkname: "/etc/passwd"},
		{name: "bad-hard", typeflag: tar.TypeLink, linkname: "good.txt"},
		{name: "bad-fifo", typeflag: tar.TypeFifo},
	} {
		badTar := buildTestTar(t, []struct {
			name     string
			typeflag byte
			body     string
			linkname string
		}{{name: bad.name, typeflag: bad.typeflag, linkname: bad.linkname}})
		h.rt.SetExecHandler(func(_ context.Context, _ string, req runtime.ExecRequest) (int, error) {
			if req.Stdout != nil {
				_, _ = req.Stdout.Write(badTar)
			}
			return 0, nil
		})
		if _, err := h.svcs.Workspace.CopyOut(ctx, CopyOutRequest{
			SandboxID: id,
			GuestPath: bad.name,
			HostRoot:  hostRoot,
		}); domain.ExitCodeOf(err) != domain.ExitPolicyDenied {
			t.Fatalf("CopyOut(%s) exit = %d (%v), want %d", bad.name, domain.ExitCodeOf(err), err, domain.ExitPolicyDenied)
		}
	}

	// CopyOut refuses silent overwrite under NoInput.
	outTar := buildTestTar(t, []struct {
		name     string
		typeflag byte
		body     string
		linkname string
	}{{name: "good.txt", body: "updated"}})
	h.rt.SetExecHandler(func(_ context.Context, _ string, req runtime.ExecRequest) (int, error) {
		if req.Stdout != nil {
			_, _ = req.Stdout.Write(outTar)
		}
		return 0, nil
	})
	if _, err := h.svcs.Workspace.CopyOut(ctx, CopyOutRequest{
		SandboxID: id,
		GuestPath: "good.txt",
		HostRoot:  hostRoot,
		NoInput:   true,
		Overwrite: false,
	}); domain.ExitCodeOf(err) != domain.ExitApprovalRequired {
		t.Fatalf("CopyOut(overwrite) exit = %d (%v), want %d", domain.ExitCodeOf(err), err, domain.ExitApprovalRequired)
	}

	// CopyOut with Overwrite: true succeeds.
	outRes, err := h.svcs.Workspace.CopyOut(ctx, CopyOutRequest{
		SandboxID: id,
		GuestPath: "good.txt",
		HostRoot:  hostRoot,
		NoInput:   true,
		Overwrite: true,
	})
	if err != nil {
		t.Fatalf("CopyOut(Overwrite): %v", err)
	}
	if !slices.Equal(outRes.Files, []string{"good.txt"}) {
		t.Fatalf("CopyOut files = %v, want [good.txt]", outRes.Files)
	}
	gotGood, _ := os.ReadFile(filepath.Join(hostRoot, "good.txt"))
	if string(gotGood) != "updated" {
		t.Fatalf("good.txt = %q, want updated", string(gotGood))
	}
}

func TestPolicyServiceInspectEffectiveAndNarrow(t *testing.T) {
	ctx := context.Background()
	h := newTestHarness(t)

	repo := filepath.Join(h.rootDir, "repo-pol")
	initGitRepo(t, repo, map[string]string{"main.go": "package main\n"})

	created, err := h.svcs.Sandbox.Create(ctx, CreateSandboxRequest{
		Name:           "pol-box",
		RepoPath:       repo,
		Profile:        "agent-only",
		ProxySocketDir: filepath.Join(h.rootDir, "socks"),
	})
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	id := created.Sandbox.ID

	eff, err := h.svcs.Policy.InspectEffective(ctx, id)
	if err != nil {
		t.Fatalf("InspectEffective: %v", err)
	}
	if eff.Profile != "agent-only" || eff.Revision == "" {
		t.Fatalf("unexpected EffectivePolicy: %+v", eff)
	}
	if eff.ProxyStatus == nil || !eff.ProxyStatus.Running {
		t.Fatalf("expected running ProxyStatus, got %+v", eff.ProxyStatus)
	}

	if err := h.svcs.Policy.Narrow(ctx, id, []string{"evil.example"}); err != nil {
		t.Fatalf("Narrow: %v", err)
	}
	if len(h.proxy.narrowCalls) != 1 || !slices.Equal(h.proxy.narrowCalls[0].extraBlocks, []string{"evil.example"}) {
		t.Fatalf("unexpected narrowCalls: %+v", h.proxy.narrowCalls)
	}

	events, err := h.events.Tail(ctx, id, 20)
	if err != nil {
		t.Fatalf("Tail: %v", err)
	}
	found := false
	for _, ev := range events {
		if ev.Kind == "policy.narrowed" {
			found = true
			break
		}
	}
	if !found {
		t.Fatalf("expected policy.narrowed event in %+v", events)
	}
}
