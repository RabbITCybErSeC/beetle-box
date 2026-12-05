package app

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/RabbITCybErSeC/beetle-box/internal/domain"
	"github.com/RabbITCybErSeC/beetle-box/internal/runtime"
)

type runtimeWithoutCreate struct {
	runtime.Runtime
}

func (runtimeWithoutCreate) Create(context.Context, runtime.ContainerSpec) (runtime.ContainerInfo, error) {
	panic("validation must not call runtime.Create")
}

func TestValidateCreateReportsEachFieldAndCreateRejectsTheSameInput(t *testing.T) {
	harness := newTestHarness(t)
	service := harness.svcs.Sandbox
	service.runtime = runtimeWithoutCreate{harness.rt}
	repo := filepath.Join(harness.rootDir, "repo")
	initGitRepo(t, repo, map[string]string{"README.md": "example"})
	notRepo := t.TempDir()
	noCommits := t.TempDir()
	if err := exec.CommandContext(t.Context(), "git", "-C", noCommits, "init", "-q").Run(); err != nil {
		t.Fatal(err)
	}
	for _, testCase := range []struct {
		name       string
		field      string
		change     func(*CreateSandboxRequest)
		inlineCode string
		createCode string
		exitCode   int
	}{
		{"option-like image", "image", func(req *CreateSandboxRequest) { req.Image = "-invalid" }, "INVALID_SPEC", "INVALID_SPEC", domain.ExitUsage},
		{"negative CPUs", "cpus", func(req *CreateSandboxRequest) { req.CPUs = -1 }, "INVALID_SPEC", "INVALID_SPEC", domain.ExitUsage},
		{"negative memory", "memory", func(req *CreateSandboxRequest) { req.MemoryMB = -1 }, "INVALID_SPEC", "INVALID_SPEC", domain.ExitUsage},
		{"unsafe exclude", "exclude", func(req *CreateSandboxRequest) { req.ExcludePatterns = []string{"../outside"} }, "PATH_TRAVERSAL", "PATH_TRAVERSAL", domain.ExitPolicyDenied},
		{"non-git folder", "repo", func(req *CreateSandboxRequest) { req.RepoPath = notRepo }, "WORKSPACE_NOT_GIT", "INVALID_REPOSITORY", domain.ExitPrerequisiteError},
		{"no commits", "repo", func(req *CreateSandboxRequest) { req.RepoPath = noCommits }, "WORKSPACE_NOT_GIT", "INVALID_REPOSITORY", domain.ExitPrerequisiteError},
		{"empty path", "repo", func(req *CreateSandboxRequest) { req.RepoPath = "" }, "INVALID_REPO_PATH", "INVALID_REPO_PATH", domain.ExitUsage},
		{"unknown ref", "commit", func(req *CreateSandboxRequest) { req.Commit = "no-such-ref" }, "INVALID_COMMIT", "INVALID_REPOSITORY", domain.ExitPrerequisiteError},
		{"option-like ref", "commit", func(req *CreateSandboxRequest) { req.Commit = "-invalid" }, "INVALID_COMMIT", "INVALID_COMMIT", domain.ExitPolicyDenied},
	} {
		t.Run(testCase.name, func(t *testing.T) {
			request := CreateSandboxRequest{RepoPath: repo}
			testCase.change(&request)
			problems, err := service.ValidateCreate(t.Context(), request)
			if err != nil || len(problems) != 1 || !strings.Contains(problems[testCase.field], testCase.inlineCode) {
				t.Fatalf("ValidateCreate = %v, %v; want %s on %s", problems, err, testCase.inlineCode, testCase.field)
			}
			if testCase.inlineCode == "WORKSPACE_NOT_GIT" && !strings.Contains(problems["repo"], "commit") {
				t.Fatal("repo problem should explain that a commit is required")
			}
			_, err = service.Create(t.Context(), request)
			var appError *domain.AppError
			if !errors.As(err, &appError) || appError.Code != testCase.createCode || appError.ExitCode != testCase.exitCode {
				t.Fatalf("Create = %v; want %s (exit %d)", err, testCase.createCode, testCase.exitCode)
			}
		})
	}
	problems, err := service.ValidateCreate(t.Context(), CreateSandboxRequest{
		RepoPath: repo, Image: "not an image", CPUs: -1, MemoryMB: -1, ExcludePatterns: []string{""},
	})
	if err != nil || len(problems) != 4 {
		t.Fatalf("ValidateCreate simultaneous problems = %v, %v; want four field problems", problems, err)
	}
}

func TestValidateCreateOnlyReads(t *testing.T) {
	harness := newTestHarness(t)
	service := harness.svcs.Sandbox
	service.runtime = runtimeWithoutCreate{harness.rt}
	repo := filepath.Join(harness.rootDir, "repo")
	initGitRepo(t, repo, map[string]string{"README.md": "example"})

	problems, err := service.ValidateCreate(t.Context(), CreateSandboxRequest{
		RepoPath: repo, Name: "api", Image: "local/dev:1", Profile: "agent-only",
		CPUs: 1, MemoryMB: 1024, ExcludePatterns: []string{"node_modules"},
	})
	if err != nil || len(problems) != 0 {
		t.Fatalf("ValidateCreate valid request = %v, %v", problems, err)
	}
	records, err := harness.state.List(t.Context())
	if err != nil || len(records) != 0 {
		t.Fatalf("validation wrote sandbox state: %d records, %v", len(records), err)
	}
	containers, err := harness.rt.List(t.Context())
	if err != nil || len(containers) != 0 || len(harness.rt.ExecCalls()) != 0 || len(harness.proxy.startCalls) != 0 {
		t.Fatal("validation called container or proxy operations")
	}
	if _, err := os.Stat(filepath.Join(harness.rootDir, "workspace")); !os.IsNotExist(err) {
		t.Fatalf("validation should not create workspace or snapshot directories: %v", err)
	}
}

func TestValidateCreateAllowsIdenticalNamedReuseButReportsCollision(t *testing.T) {
	harness := newTestHarness(t)
	service := harness.svcs.Sandbox
	repo := filepath.Join(harness.rootDir, "repo")
	initGitRepo(t, repo, map[string]string{"README.md": "example"})
	request := CreateSandboxRequest{RepoPath: repo, Name: "api"}
	first, err := service.Create(t.Context(), request)
	if err != nil {
		t.Fatal(err)
	}
	problems, err := service.ValidateCreate(t.Context(), request)
	if err != nil || len(problems) != 0 {
		t.Fatalf("identical named request = %v, %v; want reusable", problems, err)
	}
	reused, err := service.Create(t.Context(), request)
	if err != nil || !reused.Reused || reused.Sandbox.ID != first.Sandbox.ID {
		t.Fatalf("identical create did not reuse the original sandbox: %v", err)
	}

	otherRepo := filepath.Join(harness.rootDir, "other")
	initGitRepo(t, otherRepo, map[string]string{"README.md": "another project"})
	request.RepoPath = otherRepo
	problems, err = service.ValidateCreate(t.Context(), request)
	if err != nil || len(problems) != 1 || !strings.Contains(problems["name"], "SANDBOX_NAME_COLLISION") {
		t.Fatalf("changed repo = %v, %v; want collision on name", problems, err)
	}
	_, err = service.Create(t.Context(), request)
	var appError *domain.AppError
	if !errors.As(err, &appError) || appError.Code != "SANDBOX_NAME_COLLISION" || appError.ExitCode != domain.ExitError {
		t.Fatalf("Create = %v; want the same collision on name", err)
	}
}

func TestValidateCreateRespectsCancellation(t *testing.T) {
	service := newTestHarness(t).svcs.Sandbox
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if problems, err := service.ValidateCreate(ctx, CreateSandboxRequest{}); problems != nil || !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled validation = %v, %v", problems, err)
	}
}
