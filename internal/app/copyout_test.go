package app

import (
	"archive/tar"
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/RabbITCybErSeC/beetle-box/internal/domain"
	"github.com/RabbITCybErSeC/beetle-box/internal/runtime"
)

type testTarEntry = struct {
	name     string
	typeflag byte
	body     string
	linkname string
}

// newCopyOutBox creates an offline sandbox and an empty host root for CopyOut tests.
func newCopyOutBox(t *testing.T) (*testHarness, string, string) {
	t.Helper()
	h := newTestHarness(t)
	repo := filepath.Join(h.rootDir, "repo")
	initGitRepo(t, repo, map[string]string{"a.txt": "a\n"})
	created, err := h.svcs.Sandbox.Create(context.Background(), CreateSandboxRequest{Name: "cp", RepoPath: repo, Profile: "offline"})
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	hostRoot := filepath.Join(h.rootDir, "host")
	if err := os.MkdirAll(hostRoot, 0o755); err != nil {
		t.Fatal(err)
	}
	return h, created.Sandbox.ID, hostRoot
}

func serveGuestTar(h *testHarness, tarBytes []byte) *[]string {
	var command []string
	h.rt.SetExecHandler(func(_ context.Context, _ string, req runtime.ExecRequest) (int, error) {
		command = req.Command
		if req.Stdout != nil {
			_, _ = req.Stdout.Write(tarBytes)
		}
		return 0, nil
	})
	return &command
}

func TestCopyOutRejectsHostileGuestTar(t *testing.T) {
	cases := []struct {
		name    string
		guest   string
		entries []testTarEntry
		limits  copyLimits
	}{
		{
			name:    "entry outside requested guest path",
			guest:   "out/report.txt",
			entries: []testTarEntry{{name: "out/report.txt", body: "ok"}, {name: ".zshrc", body: "evil"}},
		},
		{
			name:    "sibling with shared prefix",
			guest:   "out",
			entries: []testTarEntry{{name: "out/a.txt", body: "ok"}, {name: "outside.txt", body: "evil"}},
		},
		{
			name:    "case-insensitive duplicate",
			guest:   "out",
			entries: []testTarEntry{{name: "out/a.txt", body: "1"}, {name: "out/A.txt", body: "2"}},
		},
		{
			name:    "too many files",
			guest:   "out",
			entries: []testTarEntry{{name: "out/a", body: "1"}, {name: "out/b", body: "2"}},
			limits:  copyLimits{maxFiles: 1, maxFileBytes: 1 << 20, maxTotalBytes: 1 << 20},
		},
		{
			name:    "file too large",
			guest:   "out",
			entries: []testTarEntry{{name: "out/a", body: strings.Repeat("x", 64)}},
			limits:  copyLimits{maxFiles: 10, maxFileBytes: 8, maxTotalBytes: 1 << 20},
		},
		{
			name:    "stream too large",
			guest:   "out",
			entries: []testTarEntry{{name: "out/a", body: strings.Repeat("x", 4096)}},
			limits:  copyLimits{maxFiles: 10, maxFileBytes: 1 << 20, maxTotalBytes: 1024},
		},
	}
	for _, testCase := range cases {
		t.Run(testCase.name, func(t *testing.T) {
			h, id, hostRoot := newCopyOutBox(t)
			if testCase.limits.maxFiles > 0 {
				h.svcs.Workspace.limits = testCase.limits
			}
			serveGuestTar(h, buildTestTar(t, testCase.entries))
			_, err := h.svcs.Workspace.CopyOut(context.Background(), CopyOutRequest{SandboxID: id, GuestPath: testCase.guest, HostRoot: hostRoot})
			if domain.ExitCodeOf(err) != domain.ExitPolicyDenied {
				t.Fatalf("exit = %d (%v), want ExitPolicyDenied", domain.ExitCodeOf(err), err)
			}
			if entries, _ := os.ReadDir(hostRoot); len(entries) != 0 {
				t.Fatalf("host root was modified: %v", entries)
			}
		})
	}
}

func TestCopyOutPassesGuestPathAsOperandNotFlag(t *testing.T) {
	h, id, hostRoot := newCopyOutBox(t)
	command := serveGuestTar(h, buildTestTar(t, []testTarEntry{{name: "./--add-file=x", body: "ok"}}))
	if _, err := h.svcs.Workspace.CopyOut(context.Background(), CopyOutRequest{SandboxID: id, GuestPath: "--add-file=x", HostRoot: hostRoot}); err != nil {
		t.Fatalf("CopyOut: %v", err)
	}
	for _, arg := range (*command)[3:] {
		if strings.HasPrefix(arg, "--add-file") {
			t.Fatalf("guest path reached tar as a flag: %v", *command)
		}
	}
}

func TestCopyOutRemapsToHostRelPath(t *testing.T) {
	h, id, hostRoot := newCopyOutBox(t)
	serveGuestTar(h, buildTestTar(t, []testTarEntry{
		{name: "./out/", typeflag: tar.TypeDir},
		{name: "./out/report.txt", body: "report"},
	}))
	res, err := h.svcs.Workspace.CopyOut(context.Background(), CopyOutRequest{SandboxID: id, GuestPath: "out", HostRoot: hostRoot, HostRelPath: "results"})
	if err != nil {
		t.Fatalf("CopyOut: %v", err)
	}
	data, err := os.ReadFile(filepath.Join(hostRoot, "results", "report.txt"))
	if err != nil || string(data) != "report" {
		t.Fatalf("remapped file = %q, %v (files %v)", data, err, res.Files)
	}
	if _, err := os.Stat(filepath.Join(hostRoot, "out")); !os.IsNotExist(err) {
		t.Fatalf("guest path name leaked onto host: %v", err)
	}
}

func TestCopyInRefusesOverLimitSourceBeforeTouchingGuest(t *testing.T) {
	for _, testCase := range []struct {
		name   string
		source string
		limits copyLimits
	}{
		{"too many entries", "tree", copyLimits{maxFiles: 2, maxFileBytes: 1 << 20, maxTotalBytes: 1 << 20}},
		{"file too large", "tree/a", copyLimits{maxFiles: 10, maxFileBytes: 8, maxTotalBytes: 1 << 20}},
		{"file in directory too large", "tree", copyLimits{maxFiles: 10, maxFileBytes: 8, maxTotalBytes: 1 << 20}},
		{"stream too large", "tree", copyLimits{maxFiles: 10, maxFileBytes: 1 << 20, maxTotalBytes: 1024}},
	} {
		t.Run(testCase.name, func(t *testing.T) {
			harness, id, hostRoot := newCopyOutBox(t)
			if err := os.Mkdir(filepath.Join(hostRoot, "tree"), 0o755); err != nil {
				t.Fatal(err)
			}
			for _, name := range []string{"a", "b"} {
				if err := os.WriteFile(filepath.Join(hostRoot, "tree", name), []byte(strings.Repeat("x", 64)), 0o644); err != nil {
					t.Fatal(err)
				}
			}
			harness.svcs.Workspace.limits = testCase.limits
			callsBefore := len(harness.rt.ExecCalls())
			_, err := harness.svcs.Workspace.CopyIn(t.Context(), CopyInRequest{SandboxID: id, HostRoot: hostRoot, HostRelPath: testCase.source})
			if !hasErrorCode(err, "CAP_EXCEEDED") || domain.ExitCodeOf(err) != domain.ExitPolicyDenied {
				t.Fatalf("CopyIn = %v, want CAP_EXCEEDED", err)
			}
			if len(harness.rt.ExecCalls()) != callsBefore {
				t.Fatal("an over-limit copy reached the guest")
			}
		})
	}
}
