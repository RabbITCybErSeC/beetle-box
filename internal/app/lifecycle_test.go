package app

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/RabbITCybErSeC/beetle-box/internal/domain"
	"github.com/RabbITCybErSeC/beetle-box/internal/policy"
	"github.com/RabbITCybErSeC/beetle-box/internal/runtime"
	"github.com/RabbITCybErSeC/beetle-box/internal/secrets"
	"github.com/RabbITCybErSeC/beetle-box/internal/state"
)

type runtimeBeforeRemove struct {
	runtime.Runtime
	beforeRemove func(context.Context, string) error
}

func (wrapper *runtimeBeforeRemove) Remove(ctx context.Context, id string, force bool) error {
	if err := wrapper.beforeRemove(ctx, id); err != nil {
		return err
	}
	return wrapper.Runtime.Remove(ctx, id, force)
}

func createBox(t *testing.T, h *testHarness, name, profile string) CreateSandboxResult {
	t.Helper()
	repo := filepath.Join(h.rootDir, "repo-"+name)
	if _, err := os.Stat(repo); os.IsNotExist(err) {
		initGitRepo(t, repo, map[string]string{"a.txt": "a\n"})
	}
	res, err := h.svcs.Sandbox.Create(context.Background(), CreateSandboxRequest{
		Name: name, RepoPath: repo, Profile: profile, ProxySocketDir: filepath.Join(h.rootDir, "socks-"+name),
	})
	if err != nil {
		t.Fatalf("Create(%s): %v", name, err)
	}
	return res
}

func TestCreateDefaultsToKeepAliveCommand(t *testing.T) {
	h := newTestHarness(t)
	res := createBox(t, h, "keep", "offline")
	spec, ok := h.rt.CreatedSpec(containerIDFor(state.SandboxRecord{ID: res.Sandbox.ID, ContainerID: res.Sandbox.ContainerID}))
	if !ok || len(spec.Command) == 0 {
		t.Fatalf("Create sent empty Command; image default shell would exit before snapshot import")
	}
}

func TestCreateReuseResolvesHeadAndComparesImage(t *testing.T) {
	ctx := context.Background()
	h := newTestHarness(t)
	first := createBox(t, h, "reuse", "offline")
	repo := filepath.Join(h.rootDir, "repo-reuse")

	again, err := h.svcs.Sandbox.Create(ctx, CreateSandboxRequest{Name: "reuse", RepoPath: repo, Profile: "offline", Commit: "HEAD"})
	if err != nil || !again.Reused || again.Sandbox.ID != first.Sandbox.ID {
		t.Fatalf("Commit=HEAD should reuse %s: got %+v, %v", first.Sandbox.ID, again, err)
	}

	if _, err := h.svcs.Sandbox.Create(ctx, CreateSandboxRequest{Name: "reuse", RepoPath: repo, Profile: "offline", Image: "other:1"}); err == nil {
		t.Fatal("different image must not silently reuse the existing sandbox")
	}

	initGitRepo(t, repo, map[string]string{"b.txt": "b\n"}) // advances HEAD
	if _, err := h.svcs.Sandbox.Create(ctx, CreateSandboxRequest{Name: "reuse", RepoPath: repo, Profile: "offline"}); err == nil {
		t.Fatal("advanced HEAD must not silently reuse a stale snapshot")
	}
}

func TestCreateFailsClosedWithoutProxySocketDir(t *testing.T) {
	h := newTestHarness(t)
	repo := filepath.Join(h.rootDir, "repo-nosock")
	initGitRepo(t, repo, map[string]string{"a.txt": "a\n"})
	_, err := h.svcs.Sandbox.Create(context.Background(), CreateSandboxRequest{Name: "nosock", RepoPath: repo, Profile: "agent-only"})
	if err == nil || len(h.proxy.startCalls) != 0 {
		t.Fatalf("networked Create without socket dir: err=%v starts=%d, want fail-closed", err, len(h.proxy.startCalls))
	}
}

func TestNetworkSandboxMountsForwarderAndWarnsWhenWorkerDies(t *testing.T) {
	ctx := t.Context()
	harness := newTestHarness(t)
	view := createBox(t, harness, "forward", "agent-only").Sandbox
	spec, ok := harness.rt.CreatedSpec(view.ContainerID)
	if !ok || spec.Network != runtime.NetworkNone || spec.GuestBinaryPath != filepath.Join(harness.rootDir, "guest") ||
		spec.Env["HTTP_PROXY"] != "http://127.0.0.1:3128" || spec.Env["HTTPS_PROXY"] != "http://127.0.0.1:3128" ||
		spec.Env["NO_PROXY"] != "localhost,127.0.0.1" {
		t.Fatalf("wrong networked spec: %+v", spec)
	}
	assertForward := func(wantCount int) {
		t.Helper()
		count := 0
		for _, call := range harness.rt.ExecCalls() {
			if call.Request.Detach && slices.Equal(call.Request.Command, []string{
				"/run/beetle/beetle-guest", "forward", "--proxy-sock", "/run/beetle/proxy.sock", "--gateway-sock", "/run/beetle/gateway.sock",
			}) {
				count++
			}
		}
		if count != wantCount {
			t.Fatalf("got %d detached forwarders, want %d", count, wantCount)
		}
	}
	assertForward(1)
	delete(harness.proxy.statuses, view.ID)
	inspected, err := harness.svcs.Sandbox.Inspect(ctx, view.ID)
	if err != nil || inspected.ProxyPID != 0 || !strings.Contains(strings.Join(inspected.Warnings, ""), "PROXY_DOWN: resume to restart the proxy") {
		t.Fatalf("Inspect did not report worker loss: %+v, %v", inspected, err)
	}
	listed, err := harness.svcs.Sandbox.List(ctx)
	if err != nil || len(listed) != 1 || !slices.Equal(listed[0].Warnings, inspected.Warnings) {
		t.Fatalf("List did not report worker loss: %+v, %v", listed, err)
	}
	if _, err := harness.svcs.Sandbox.Resume(ctx, view.ID); err != nil {
		t.Fatal(err)
	}
	assertForward(2)
	if _, err := harness.svcs.Sandbox.Stop(ctx, view.ID); err != nil || len(harness.proxy.stopCalls) != 1 {
		t.Fatalf("Stop did not stop worker: %v", err)
	}
	if _, err := harness.svcs.Sandbox.Resume(ctx, view.ID); err != nil {
		t.Fatal(err)
	}
	assertForward(3)
}

func TestRemovingOrPruningNetworkSandboxCleansRunDirectory(t *testing.T) {
	for _, action := range []string{"remove", "prune"} {
		t.Run(action, func(t *testing.T) {
			harness := newTestHarness(t)
			ctx := t.Context()
			view := createBox(t, harness, action, "agent-only").Sandbox
			runDir := filepath.Dir(view.ProxySocket)
			if err := os.MkdirAll(runDir, 0o700); err != nil {
				t.Fatal(err)
			}
			if action == "prune" {
				if _, err := harness.svcs.Sandbox.Stop(ctx, view.ID); err != nil {
					t.Fatal(err)
				}
			}
			stops := len(harness.proxy.stopCalls)
			if action == "remove" {
				if err := harness.svcs.Sandbox.Remove(ctx, RemoveSandboxRequest{ID: view.ID, Force: true}); err != nil {
					t.Fatal(err)
				}
			} else if _, err := harness.svcs.Sandbox.Prune(ctx, PruneRequest{IDs: []string{view.ID}, Force: true}); err != nil {
				t.Fatal(err)
			}
			if len(harness.proxy.stopCalls) != stops+1 {
				t.Fatal("worker was not stopped")
			}
			if _, err := os.Stat(runDir); !os.IsNotExist(err) {
				t.Fatalf("run directory not removed: %v", err)
			}
		})
	}
}

func TestIsOfflinePolicyUsesRulesNotName(t *testing.T) {
	cases := []struct {
		profile policy.Profile
		want    bool
	}{
		{policy.Profile{Name: "airgapped"}, true},
		{policy.Profile{Name: "x", Rules: []policy.Rule{{Action: policy.ActionBlock, Host: "a.example"}}}, true},
		{policy.Profile{Name: "offline", Rules: []policy.Rule{{Action: policy.ActionAllow, Host: "a.example"}}}, false},
	}
	for _, testCase := range cases {
		if got := isOfflinePolicy(testCase.profile); got != testCase.want {
			t.Fatalf("isOfflinePolicy(%+v) = %v, want %v", testCase.profile, got, testCase.want)
		}
	}
}

func TestResumeFailsClosedOnPolicyDrift(t *testing.T) {
	ctx := context.Background()
	h := newTestHarness(t)
	id := createBox(t, h, "drift", "agent-only").Sandbox.ID
	if _, err := h.svcs.Sandbox.Stop(ctx, id); err != nil {
		t.Fatalf("Stop: %v", err)
	}
	if err := h.state.WithLock(ctx, id, func(rec *state.SandboxRecord) error {
		rec.Revision = "sha256:pinned-older-revision"
		rec.PinnedProfile = nil
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	startsBefore := len(h.proxy.startCalls)
	if _, err := h.svcs.Sandbox.Resume(ctx, id); domain.ExitCodeOf(err) != domain.ExitApprovalRequired || !hasErrorCode(err, "APPROVAL_REQUIRED") {
		t.Fatalf("Resume after drift = %v, want APPROVAL_REQUIRED with exit 3", err)
	}
	if len(h.proxy.startCalls) != startsBefore {
		t.Fatal("Resume started a proxy under a drifted policy")
	}
}

func TestResumeReappliesNarrowingAndRollsBackProxy(t *testing.T) {
	ctx := context.Background()
	h := newTestHarness(t)
	id := createBox(t, h, "narrow", "agent-only").Sandbox.ID
	if err := h.svcs.Policy.Narrow(ctx, id, []string{"evil.example"}); err != nil {
		t.Fatalf("Narrow: %v", err)
	}
	eff, err := h.svcs.Policy.InspectEffective(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.ContainsFunc(eff.Rules, func(r policy.Rule) bool { return r.Action == policy.ActionBlock && r.Host == "evil.example" }) {
		t.Fatalf("InspectEffective omits narrowed block: %+v", eff.Rules)
	}

	if _, err := h.svcs.Sandbox.Stop(ctx, id); err != nil {
		t.Fatal(err)
	}
	if _, err := h.svcs.Sandbox.Resume(ctx, id); err != nil {
		t.Fatalf("Resume: %v", err)
	}
	lastStart := h.proxy.startCalls[len(h.proxy.startCalls)-1]
	if !slices.Equal(lastStart.NarrowedHosts, []string{"evil.example"}) {
		t.Fatal("Resume did not include stored blocks before opening proxy listeners")
	}

	// Runtime Start failure must stop the freshly started proxy.
	if _, err := h.svcs.Sandbox.Stop(ctx, id); err != nil {
		t.Fatal(err)
	}
	rec, _ := h.state.Get(ctx, id)
	if err := h.rt.Remove(ctx, containerIDFor(rec), true); err != nil {
		t.Fatal(err)
	}
	stopsBefore := len(h.proxy.stopCalls)
	if _, err := h.svcs.Sandbox.Resume(ctx, id); err == nil {
		t.Fatal("Resume should fail when the container is gone")
	}
	if len(h.proxy.stopCalls) != stopsBefore+1 {
		t.Fatalf("proxy not rolled back after Start failure: stops %d -> %d", stopsBefore, len(h.proxy.stopCalls))
	}
}

func TestRemoveToleratesMissingContainerAndCleansUp(t *testing.T) {
	ctx := context.Background()
	h := newTestHarness(t)
	res := createBox(t, h, "gone", "offline")
	id := res.Sandbox.ID
	if err := h.rt.Remove(ctx, containerIDFor(state.SandboxRecord{ID: id, ContainerID: res.Sandbox.ContainerID}), true); err != nil {
		t.Fatal(err)
	}
	if err := h.svcs.Sandbox.Remove(ctx, RemoveSandboxRequest{ID: id, Force: true, NoInput: true}); err != nil {
		t.Fatalf("Remove of externally deleted container: %v", err)
	}
	if _, err := os.Stat(res.Sandbox.SnapshotDir); !os.IsNotExist(err) {
		t.Fatalf("SnapshotDir %s leaked: %v", res.Sandbox.SnapshotDir, err)
	}
	if _, err := os.Stat(filepath.Join(h.rootDir, "state", "sandboxes", id)); !os.IsNotExist(err) {
		t.Fatalf("sandbox state dir recreated after delete: %v", err)
	}
}

func TestPruneSkipsSandboxStartedAfterScan(t *testing.T) {
	ctx := t.Context()
	harness := newTestHarness(t)
	sandboxes := harness.svcs.Sandbox
	restarted := createBox(t, harness, "restarted", "agent-only").Sandbox
	staysStopped := createBox(t, harness, "stays-stopped", "offline").Sandbox
	for _, sandbox := range []SandboxView{restarted, staysStopped} {
		if _, err := sandboxes.Stop(ctx, sandbox.ID); err != nil {
			t.Fatal(err)
		}
	}
	secretRef := secrets.SecretRef{SandboxID: restarted.ID, Name: "test"}
	secret := domain.NewSecret("test value")
	if err := harness.secrets.Set(ctx, secretRef, secret); err != nil {
		t.Fatal(err)
	}
	proxyStops := len(harness.proxy.stopCalls)
	sandboxes.runtime = &runtimeBeforeRemove{
		Runtime: harness.rt,
		beforeRemove: func(ctx context.Context, id string) error {
			if id == restarted.ContainerID {
				return harness.rt.Start(ctx, id)
			}
			return nil
		},
	}

	result, err := sandboxes.Prune(ctx, PruneRequest{IDs: []string{restarted.ID, staysStopped.ID}, Force: true})
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(result.Skipped, []string{restarted.ID}) || !slices.Equal(result.Removed, []string{staysStopped.ID}) {
		t.Errorf("Prune skipped %v, removed %v; want skipped [%s], removed [%s]", result.Skipped, result.Removed, restarted.ID, staysStopped.ID)
	}
	if info, err := harness.rt.Inspect(ctx, restarted.ContainerID); err != nil || info.Phase != domain.PhaseRunning {
		t.Errorf("restarted container should still be running: %+v, %v", info, err)
	}
	if _, err := harness.state.Get(ctx, restarted.ID); err != nil {
		t.Errorf("restarted sandbox state should remain: %v", err)
	}
	if _, err := os.Stat(restarted.SnapshotDir); err != nil {
		t.Errorf("restarted sandbox snapshot should remain: %v", err)
	}
	if value, err := harness.secrets.Get(ctx, secretRef); err != nil || !value.Equal(secret) {
		t.Errorf("restarted sandbox secret should remain unchanged: %v", err)
	}
	if len(harness.proxy.stopCalls) != proxyStops {
		t.Error("prune should not stop the restarted sandbox's proxy")
	}
}

func TestPruneContinuesAfterRuntimeDeleteRefusal(t *testing.T) {
	ctx := t.Context()
	harness := newTestHarness(t)
	sandboxes := harness.svcs.Sandbox
	refused := createBox(t, harness, "refused", "offline").Sandbox
	removable := createBox(t, harness, "removable", "offline").Sandbox
	for _, sandbox := range []SandboxView{refused, removable} {
		if _, err := sandboxes.Stop(ctx, sandbox.ID); err != nil {
			t.Fatal(err)
		}
	}
	sandboxes.runtime = &runtimeBeforeRemove{
		Runtime: harness.rt,
		beforeRemove: func(_ context.Context, id string) error {
			if id == refused.ContainerID {
				return &domain.AppError{Code: "RUNTIME_COMMAND_FAILED", Message: "container is stopping; deletion refused"}
			}
			return nil
		},
	}

	result, err := sandboxes.Prune(ctx, PruneRequest{IDs: []string{refused.ID, removable.ID}, Force: true})
	if err != nil || !slices.Equal(result.Skipped, []string{refused.ID}) || !slices.Equal(result.Removed, []string{removable.ID}) {
		t.Fatalf("Prune = %+v, %v; want skipped [%s], removed [%s]", result, err, refused.ID, removable.ID)
	}
	if _, err := harness.state.Get(ctx, refused.ID); err != nil {
		t.Fatalf("refused sandbox state should remain: %v", err)
	}
}

func TestPruneReturnsUnexpectedDeleteError(t *testing.T) {
	ctx := t.Context()
	harness := newTestHarness(t)
	sandboxes := harness.svcs.Sandbox
	sandbox := createBox(t, harness, "delete-error", "offline").Sandbox
	if _, err := sandboxes.Stop(ctx, sandbox.ID); err != nil {
		t.Fatal(err)
	}
	deleteError := errors.New("delete failed")
	sandboxes.runtime = &runtimeBeforeRemove{
		Runtime: harness.rt,
		beforeRemove: func(context.Context, string) error {
			return deleteError
		},
	}

	result, err := sandboxes.Prune(ctx, PruneRequest{Force: true})
	if !errors.Is(err, deleteError) || len(result.Skipped) != 0 || len(result.Removed) != 0 {
		t.Fatalf("Prune = %+v, %v; want delete error without skipping or removing", result, err)
	}
}

func TestDestructiveOpsRequireForce(t *testing.T) {
	ctx := context.Background()
	h := newTestHarness(t)
	id := createBox(t, h, "consent", "offline").Sandbox.ID
	if err := h.svcs.Sandbox.Remove(ctx, RemoveSandboxRequest{ID: id}); domain.ExitCodeOf(err) != domain.ExitApprovalRequired {
		t.Fatalf("Remove without force exit = %d, want ExitApprovalRequired", domain.ExitCodeOf(err))
	}
	if _, err := h.svcs.Sandbox.Reset(ctx, ResetSandboxRequest{ID: id}); domain.ExitCodeOf(err) != domain.ExitApprovalRequired {
		t.Fatalf("Reset without force exit = %d, want ExitApprovalRequired", domain.ExitCodeOf(err))
	}
	if _, err := h.svcs.Sandbox.Prune(ctx, PruneRequest{}); domain.ExitCodeOf(err) != domain.ExitApprovalRequired {
		t.Fatalf("Prune without force exit = %d, want ExitApprovalRequired", domain.ExitCodeOf(err))
	}
}

func TestResetClearsWorkspaceBeforeExtracting(t *testing.T) {
	ctx := context.Background()
	h := newTestHarness(t)
	id := createBox(t, h, "reset", "offline").Sandbox.ID
	var commands []string
	h.rt.SetExecHandler(func(_ context.Context, _ string, req runtime.ExecRequest) (int, error) {
		commands = append(commands, strings.Join(req.Command, " "))
		return 0, nil
	})
	if _, err := h.svcs.Sandbox.Reset(ctx, ResetSandboxRequest{ID: id, Force: true, NoInput: true}); err != nil {
		t.Fatalf("Reset: %v", err)
	}
	if len(commands) != 2 || !strings.Contains(commands[0], "rm -rf") || !strings.HasPrefix(commands[1], "tar -xf") {
		t.Fatalf("Reset commands = %q, want clear then extract", commands)
	}
}

func TestDoctorReconcilesStoppedAndRefusesBundleOverwrite(t *testing.T) {
	ctx := context.Background()
	h := newTestHarness(t)
	res := createBox(t, h, "doc", "offline")
	// Stopped outside Beetle Box: state still says running.
	if err := h.rt.Stop(ctx, containerIDFor(state.SandboxRecord{ID: res.Sandbox.ID, ContainerID: res.Sandbox.ContainerID}), 0); err != nil {
		t.Fatal(err)
	}
	usage, err := h.svcs.Doctor.DiskUsage(ctx)
	if err != nil || usage.StoppedCount != 1 {
		t.Fatalf("DiskUsage StoppedCount = %d (%v), want 1", usage.StoppedCount, err)
	}

	out := filepath.Join(h.rootDir, "bundle.json")
	if err := os.WriteFile(out, []byte("keep"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := h.svcs.Doctor.SupportBundle(ctx, BundleRequest{OutputPath: out}); domain.ExitCodeOf(err) != domain.ExitApprovalRequired {
		t.Fatalf("SupportBundle overwrite exit = %d (%v), want ExitApprovalRequired", domain.ExitCodeOf(err), err)
	}
	if data, _ := os.ReadFile(out); string(data) != "keep" {
		t.Fatalf("existing file clobbered: %q", data)
	}
}

func TestResumeLeavesNarrowedRunningSandboxAlone(t *testing.T) {
	ctx := t.Context()
	harness := newTestHarness(t)
	box := createBox(t, harness, "narrowed", "agent-only").Sandbox
	if err := harness.svcs.Policy.Narrow(ctx, box.ID, []string{"evil.example"}); err != nil {
		t.Fatal(err)
	}
	// The real worker reports the effective rule hash after a narrow and keeps the pin separately.
	status := harness.proxy.statuses[box.ID]
	status.Revision, status.PinnedRevision = "sha256:narrowed", box.Revision
	harness.proxy.statuses[box.ID] = status

	view, err := harness.svcs.Sandbox.Resume(ctx, box.ID)
	if err != nil || view.Phase != domain.PhaseRunning || len(harness.proxy.startCalls) != 1 {
		t.Fatalf("resume restarted a healthy narrowed sandbox: %v, %d worker starts", err, len(harness.proxy.startCalls))
	}

	status.Revision, status.PinnedRevision = box.Revision, "sha256:another-pin"
	harness.proxy.statuses[box.ID] = status
	if _, err := harness.svcs.Sandbox.Resume(ctx, box.ID); err != nil || len(harness.proxy.startCalls) != 2 {
		t.Fatalf("a worker with the wrong pin must be replaced: %v", err)
	}
}

func TestStopToleratesProxyThatIsNotRunning(t *testing.T) {
	harness := newTestHarness(t)
	box := createBox(t, harness, "dead-proxy", "agent-only").Sandbox
	harness.proxy.stopErr = &domain.AppError{Code: "PROXY_NOT_RUNNING", ExitCode: domain.ExitError}
	view, err := harness.svcs.Sandbox.Stop(t.Context(), box.ID)
	if err != nil || view.Phase != domain.PhaseStopped {
		t.Fatalf("Stop with a missing worker = %+v, %v", view, err)
	}
}

func TestCreatePersistsResourceLimitsAndSourceRepository(t *testing.T) {
	ctx := t.Context()
	harness := newTestHarness(t)
	repo := filepath.Join(harness.rootDir, "limits-repo")
	initGitRepo(t, repo, map[string]string{"a.txt": "a\n"})
	created, err := harness.svcs.Sandbox.Create(ctx, CreateSandboxRequest{RepoPath: repo, CPUs: 2, MemoryMB: 1024})
	if err != nil {
		t.Fatal(err)
	}
	inspected, err := harness.svcs.Sandbox.Inspect(ctx, created.Sandbox.ID)
	if err != nil {
		t.Fatal(err)
	}
	for _, view := range []SandboxView{created.Sandbox, inspected} {
		if view.CPUs != 2 || view.MemoryMB != 1024 || view.SourceRepo != repo {
			t.Fatalf("view lost the configured limits or source: %+v", view)
		}
	}
}
