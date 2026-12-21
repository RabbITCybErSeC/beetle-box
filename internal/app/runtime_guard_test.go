package app

import (
	"archive/tar"
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/RabbITCybErSeC/beetle-box/internal/domain"
	"github.com/RabbITCybErSeC/beetle-box/internal/runtime"
	"github.com/RabbITCybErSeC/beetle-box/internal/state"
)

// stopBehindApp marks the live container stopped while state.json still says running.
func stopBehindApp(t *testing.T, h *testHarness, containerID string) {
	t.Helper()
	if err := h.rt.Stop(context.Background(), containerID, 0); err != nil {
		t.Fatalf("stop live container: %v", err)
	}
	rec, err := h.state.Get(context.Background(), containerID)
	if err != nil {
		t.Fatalf("read record: %v", err)
	}
	if rec.Phase != domain.PhaseRunning {
		t.Fatalf("persisted phase = %q, want stale running", rec.Phase)
	}
}

func TestWorkspaceOperationsFailFastOnOutOfBandStoppedContainer(t *testing.T) {
	ctx := context.Background()
	h := newTestHarness(t)
	repo := filepath.Join(h.rootDir, "repo-guard")
	initGitRepo(t, repo, map[string]string{"a.txt": "a\n"})
	created, err := h.svcs.Sandbox.Create(ctx, CreateSandboxRequest{Name: "guard", RepoPath: repo, Profile: "offline"})
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	id := created.Sandbox.ID
	hostRoot := filepath.Join(h.rootDir, "host-guard")
	if err := os.MkdirAll(hostRoot, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(hostRoot, "src.txt"), []byte("src\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	stopBehindApp(t, h, created.Sandbox.ContainerID)

	operations := []struct {
		name string
		run  func() error
	}{
		{
			name: "ReviewChanges",
			run: func() error {
				_, err := h.svcs.Workspace.ReviewChanges(ctx, id)
				return err
			},
		},
		{
			name: "CopyIn",
			run: func() error {
				_, err := h.svcs.Workspace.CopyIn(ctx, CopyInRequest{SandboxID: id, HostRoot: hostRoot, HostRelPath: "src.txt"})
				return err
			},
		},
		{
			name: "CopyOut",
			run: func() error {
				_, err := h.svcs.Workspace.CopyOut(ctx, CopyOutRequest{SandboxID: id, GuestPath: "out", HostRoot: hostRoot})
				return err
			},
		},
		{
			name: "Reset",
			run: func() error {
				_, err := h.svcs.Sandbox.Reset(ctx, ResetSandboxRequest{ID: id, Force: true})
				return err
			},
		},
	}

	execCallsBefore := len(h.rt.ExecCalls())
	for _, operation := range operations {
		t.Run(operation.name, func(t *testing.T) {
			err := operation.run()
			var appErr *domain.AppError
			if !errors.As(err, &appErr) || appErr.Code != "SANDBOX_NOT_RUNNING" {
				t.Fatalf("%s error = %v, want SANDBOX_NOT_RUNNING", operation.name, err)
			}
			if !strings.Contains(strings.ToLower(appErr.NextStep), "resume") {
				t.Fatalf("%s NextStep = %q, want resume guidance", operation.name, appErr.NextStep)
			}
			if got := len(h.rt.ExecCalls()); got != execCallsBefore {
				t.Fatalf("%s invoked runtime.Exec %d times, want none", operation.name, got-execCallsBefore)
			}
		})
	}
}

func TestReviewChangesIncludesSafeRuntimeErrorDetail(t *testing.T) {
	ctx := context.Background()
	h := newTestHarness(t)
	repo := filepath.Join(h.rootDir, "repo-tar")
	initGitRepo(t, repo, map[string]string{"a.txt": "a\n"})
	created, err := h.svcs.Sandbox.Create(ctx, CreateSandboxRequest{Name: "tar", RepoPath: repo, Profile: "offline"})
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	h.rt.SetExecHandler(func(context.Context, string, runtime.ExecRequest) (int, error) {
		return 0, &domain.AppError{
			Code:     "RUNTIME_EXEC_FAILED",
			Message:  "exec transport exploded",
			ExitCode: domain.ExitRuntimeExecError,
		}
	})

	_, err = h.svcs.Workspace.ReviewChanges(ctx, created.Sandbox.ID)
	var appErr *domain.AppError
	if !errors.As(err, &appErr) || appErr.Code != "GUEST_TAR_FAILED" {
		t.Fatalf("ReviewChanges error = %v, want GUEST_TAR_FAILED", err)
	}
	if !strings.Contains(appErr.Message, "exec transport exploded") {
		t.Fatalf("GUEST_TAR_FAILED message = %q, want underlying runtime detail", appErr.Message)
	}
}

func TestCopyInCreatesGuestDestinationDirectory(t *testing.T) {
	ctx := context.Background()
	h := newTestHarness(t)
	repo := filepath.Join(h.rootDir, "repo-mkdir")
	initGitRepo(t, repo, map[string]string{"a.txt": "a\n"})
	created, err := h.svcs.Sandbox.Create(ctx, CreateSandboxRequest{Name: "mkdir", RepoPath: repo, Profile: "offline"})
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	hostRoot := filepath.Join(h.rootDir, "host-mkdir")
	if err := os.MkdirAll(hostRoot, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(hostRoot, "src.txt"), []byte("src\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	var commands [][]string
	h.rt.SetExecHandler(func(_ context.Context, _ string, req runtime.ExecRequest) (int, error) {
		commands = append(commands, req.Command)
		return 0, nil
	})
	if _, err := h.svcs.Workspace.CopyIn(ctx, CopyInRequest{
		SandboxID:    created.Sandbox.ID,
		HostRoot:     hostRoot,
		HostRelPath:  "src.txt",
		GuestDestDir: "/workspace/nested/dir",
	}); err != nil {
		t.Fatalf("CopyIn: %v", err)
	}
	if len(commands) != 3 {
		t.Fatalf("commands = %v, want preflight, mkdir, then tar", commands)
	}
	if commands[0][0] != "/bin/sh" || commands[0][3] != "--" || commands[0][4] != "/workspace/nested/dir" {
		t.Fatalf("preflight command = %v, want /bin/sh -c script -- guestDest", commands[0])
	}
	if strings.Contains(commands[0][2], "/workspace/nested/dir") {
		t.Fatalf("preflight script interpolated guestDest: %q", commands[0][2])
	}
	wantMkdir := []string{"mkdir", "-p", "--", "/workspace/nested/dir"}
	if len(commands[1]) != len(wantMkdir) {
		t.Fatalf("mkdir command = %v, want %v", commands[1], wantMkdir)
	}
	for index := range wantMkdir {
		if commands[1][index] != wantMkdir[index] {
			t.Fatalf("mkdir command = %v, want %v", commands[1], wantMkdir)
		}
	}
	if commands[2][0] != "tar" || commands[2][4] != "/workspace/nested/dir" {
		t.Fatalf("extract command = %v, want tar -xf - -C /workspace/nested/dir", commands[2])
	}
}

func TestCopyInRejectsUnsafeGuestDestinations(t *testing.T) {
	ctx := context.Background()
	h, id, hostRoot := newCopyOutBox(t)
	if err := os.WriteFile(filepath.Join(hostRoot, "src.txt"), []byte("src\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	callsBefore := len(h.rt.ExecCalls())
	_, err := h.svcs.Workspace.CopyIn(ctx, CopyInRequest{
		SandboxID:    id,
		HostRoot:     hostRoot,
		HostRelPath:  "src.txt",
		GuestDestDir: `/workspace/nested\dir`,
	})
	if domain.ExitCodeOf(err) != domain.ExitPolicyDenied {
		t.Fatalf("backslash destination error = %v, want policy denial", err)
	}
	if got := len(h.rt.ExecCalls()); got != callsBefore {
		t.Fatalf("rejected backslash destination invoked runtime.Exec %d times", got-callsBefore)
	}

	var commands [][]string
	h.rt.SetExecHandler(func(_ context.Context, _ string, req runtime.ExecRequest) (int, error) {
		commands = append(commands, req.Command)
		if req.Command[0] == "/bin/sh" {
			return 1, nil
		}
		return 0, nil
	})
	_, err = h.svcs.Workspace.CopyIn(ctx, CopyInRequest{
		SandboxID:    id,
		HostRoot:     hostRoot,
		HostRelPath:  "src.txt",
		GuestDestDir: "/workspace/link/nested",
	})
	var appErr *domain.AppError
	if !errors.As(err, &appErr) || appErr.Code != "SYMLINK_FORBIDDEN" {
		t.Fatalf("symlink preflight error = %v, want SYMLINK_FORBIDDEN", err)
	}
	if len(commands) != 1 {
		t.Fatalf("commands after symlink preflight = %v, want only the preflight", commands)
	}
}

func TestCopyOutRejectsTypeConflicts(t *testing.T) {
	ctx := context.Background()

	t.Run("directory over an existing file", func(t *testing.T) {
		h, id, hostRoot := newCopyOutBox(t)
		existing := filepath.Join(hostRoot, "out")
		if err := os.WriteFile(existing, []byte("keep"), 0o644); err != nil {
			t.Fatal(err)
		}
		serveGuestTar(h, buildTestTar(t, []testTarEntry{{name: "out/", typeflag: tar.TypeDir}}))

		_, err := h.svcs.Workspace.CopyOut(ctx, CopyOutRequest{SandboxID: id, GuestPath: "out", HostRoot: hostRoot})
		if domain.ExitCodeOf(err) != domain.ExitApprovalRequired {
			t.Fatalf("CopyOut error = %v, want OVERWRITE_REQUIRED", err)
		}
		if data, readErr := os.ReadFile(existing); readErr != nil || string(data) != "keep" {
			t.Fatalf("existing file changed: %q (%v)", data, readErr)
		}
	})

	t.Run("file over an existing directory with overwrite consent", func(t *testing.T) {
		h, id, hostRoot := newCopyOutBox(t)
		existing := filepath.Join(hostRoot, "out")
		if err := os.MkdirAll(existing, 0o755); err != nil {
			t.Fatal(err)
		}
		serveGuestTar(h, buildTestTar(t, []testTarEntry{{name: "out", body: "file"}}))

		_, err := h.svcs.Workspace.CopyOut(ctx, CopyOutRequest{
			SandboxID: id,
			GuestPath: "out",
			HostRoot:  hostRoot,
			Overwrite: true,
		})
		if domain.ExitCodeOf(err) != domain.ExitApprovalRequired {
			t.Fatalf("CopyOut error = %v, want OVERWRITE_REQUIRED", err)
		}
		if info, statErr := os.Stat(existing); statErr != nil || !info.IsDir() {
			t.Fatalf("existing directory changed: %v", statErr)
		}
	})
}

func TestCopyOutCreatesEmptyDirectories(t *testing.T) {
	ctx := context.Background()
	h, id, hostRoot := newCopyOutBox(t)
	var dirTar bytes.Buffer
	writer := tar.NewWriter(&dirTar)
	if err := writer.WriteHeader(&tar.Header{Name: "empty/", Typeflag: tar.TypeDir, Mode: 0o755}); err != nil {
		t.Fatal(err)
	}
	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}
	serveGuestTar(h, dirTar.Bytes())

	if _, err := h.svcs.Workspace.CopyOut(ctx, CopyOutRequest{SandboxID: id, GuestPath: "empty", HostRoot: hostRoot}); err != nil {
		t.Fatalf("CopyOut: %v", err)
	}
	info, err := os.Stat(filepath.Join(hostRoot, "empty"))
	if err != nil || !info.IsDir() {
		t.Fatalf("empty guest directory not created on host: %v", err)
	}
}

func TestLogsRejectsNilOutputWriter(t *testing.T) {
	ctx := context.Background()
	h := newTestHarness(t)
	repo := filepath.Join(h.rootDir, "repo-logs")
	initGitRepo(t, repo, map[string]string{"a.txt": "a\n"})
	created, err := h.svcs.Sandbox.Create(ctx, CreateSandboxRequest{Name: "logs", RepoPath: repo, Profile: "offline"})
	if err != nil {
		t.Fatalf("Create: %v", err)
	}

	err = h.svcs.Sandbox.Logs(ctx, LogsRequest{SandboxID: created.Sandbox.ID})
	var appErr *domain.AppError
	if !errors.As(err, &appErr) || appErr.Code != "INVALID_ARGUMENT" {
		t.Fatalf("Logs error = %v, want INVALID_ARGUMENT", err)
	}
	if domain.ExitCodeOf(err) != domain.ExitUsage {
		t.Fatalf("Logs exit = %d, want %d", domain.ExitCodeOf(err), domain.ExitUsage)
	}
}

func TestExecInspectFailureAlignsExitCode(t *testing.T) {
	ctx := context.Background()
	h := newTestHarness(t)

	code, err := h.svcs.Sandbox.Exec(ctx, ExecRequest{SandboxID: "does-not-exist", Command: []string{"true"}})
	if code != domain.ExitRuntimeExecError {
		t.Fatalf("Exec code = %d, want %d", code, domain.ExitRuntimeExecError)
	}
	if domain.ExitCodeOf(err) != domain.ExitRuntimeExecError {
		t.Fatalf("Exec error exit = %d, want %d (err=%v)", domain.ExitCodeOf(err), domain.ExitRuntimeExecError, err)
	}
}

func TestExecReportsRemovedContainerInsteadOfStoppedSandbox(t *testing.T) {
	ctx := context.Background()
	h := newTestHarness(t)
	if err := h.state.WithLock(ctx, "sb-missing", func(record *state.SandboxRecord) error {
		record.ID = "sb-missing"
		record.Phase = domain.PhaseRunning
		record.Profile = "offline"
		return nil
	}); err != nil {
		t.Fatalf("seed state: %v", err)
	}

	code, err := h.svcs.Sandbox.Exec(ctx, ExecRequest{SandboxID: "sb-missing", Command: []string{"true"}})
	if code != domain.ExitRuntimeExecError {
		t.Fatalf("Exec code = %d, want %d", code, domain.ExitRuntimeExecError)
	}
	var appErr *domain.AppError
	if !errors.As(err, &appErr) || appErr.Code != "CONTAINER_NOT_FOUND" {
		t.Fatalf("Exec error = %v, want CONTAINER_NOT_FOUND", err)
	}
	if !strings.Contains(strings.ToLower(appErr.NextStep), "recreate") {
		t.Fatalf("NextStep = %q, want remove or recreate guidance", appErr.NextStep)
	}
	if calls := h.rt.ExecCalls(); len(calls) != 0 {
		t.Fatalf("Exec on a missing container invoked runtime.Exec %d times, want none", len(calls))
	}
}

func TestExecReportsInspectFailureAsRuntimeExecError(t *testing.T) {
	ctx := context.Background()
	h := newTestHarness(t)
	repo := filepath.Join(h.rootDir, "repo-inspect")
	initGitRepo(t, repo, map[string]string{"a.txt": "a\n"})
	created, err := h.svcs.Sandbox.Create(ctx, CreateSandboxRequest{Name: "inspect", RepoPath: repo, Profile: "offline"})
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	h.rt.SetInspectError(errors.New("apiserver unavailable"))

	code, err := h.svcs.Sandbox.Exec(ctx, ExecRequest{SandboxID: created.Sandbox.ID, Command: []string{"true"}})
	if code != domain.ExitRuntimeExecError || domain.ExitCodeOf(err) != domain.ExitRuntimeExecError {
		t.Fatalf("Exec = (%d, %v), want ExitRuntimeExecError", code, err)
	}
	var appErr *domain.AppError
	if !errors.As(err, &appErr) || appErr.Code != "SANDBOX_INSPECT_FAILED" {
		t.Fatalf("Exec error = %v, want SANDBOX_INSPECT_FAILED", err)
	}
}

func TestResetChecksSnapshotBeforeClearingGuestWorkspace(t *testing.T) {
	ctx := context.Background()
	h := newTestHarness(t)
	repo := filepath.Join(h.rootDir, "repo-reset-order")
	initGitRepo(t, repo, map[string]string{"a.txt": "a\n"})
	created, err := h.svcs.Sandbox.Create(ctx, CreateSandboxRequest{Name: "reset-order", RepoPath: repo, Profile: "offline"})
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	if err := os.RemoveAll(created.Sandbox.SnapshotDir); err != nil {
		t.Fatalf("remove snapshot: %v", err)
	}

	callsBefore := len(h.rt.ExecCalls())
	_, err = h.svcs.Sandbox.Reset(ctx, ResetSandboxRequest{ID: created.Sandbox.ID, Force: true})
	var appErr *domain.AppError
	if !errors.As(err, &appErr) || appErr.Code != "INVALID_SNAPSHOT" {
		t.Fatalf("Reset error = %v, want INVALID_SNAPSHOT", err)
	}
	if got := len(h.rt.ExecCalls()); got != callsBefore {
		t.Fatalf("Reset cleared the guest workspace before checking the snapshot (%d extra exec calls)", got-callsBefore)
	}
}

func TestReconcileRecordWarnsWhenProfileLoadFails(t *testing.T) {
	ctx := context.Background()
	h := newTestHarness(t)
	repo := filepath.Join(h.rootDir, "repo-profile")
	initGitRepo(t, repo, map[string]string{"a.txt": "a\n"})
	created, err := h.svcs.Sandbox.Create(ctx, CreateSandboxRequest{Name: "profile", RepoPath: repo, Profile: "offline"})
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	if err := h.state.WithLock(ctx, created.Sandbox.ID, func(rec *state.SandboxRecord) error {
		rec.Profile = "missing-profile"
		return nil
	}); err != nil {
		t.Fatal(err)
	}

	view, err := h.svcs.Sandbox.Inspect(ctx, created.Sandbox.ID)
	if err != nil {
		t.Fatalf("Inspect: %v", err)
	}
	joined := strings.Join(view.Warnings, "\n")
	if !strings.Contains(joined, "missing-profile") {
		t.Fatalf("warnings = %v, want missing-profile diagnostic", view.Warnings)
	}
}
