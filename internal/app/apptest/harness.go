// Package apptest provides an in-memory test harness for *app.Services
// reusable across internal/cli and internal/tui tests.
package apptest

import (
	"archive/tar"
	"bytes"
	"context"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/RabbITCybErSeC/beetle-box/internal/app"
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

// Harness wires *app.Services with the shared in-memory runtime and secrets fakes and a
// fake proxy, alongside real policy, workspace, config, and file-backed state adapters.
type Harness struct {
	Services  *app.Services
	Runtime   *runtimetest.FakeRuntime
	Secrets   *secretstest.FakeStore
	Proxy     *FakeProxy
	Workspace *workspace.LocalManager
	State     *state.FileStore
	Events    *state.FileEventSink
	BaseDir   string
	guest     *guestExec
}

// NewHarness constructs an isolated test harness rooted at t.TempDir().
func NewHarness(t *testing.T) *Harness {
	t.Helper()
	baseDir := t.TempDir()
	guestBinary := filepath.Join(baseDir, "guest")
	if err := os.WriteFile(guestBinary, nil, 0o700); err != nil {
		t.Fatal(err)
	}

	guest := &guestExec{root: filepath.Join(baseDir, "guest-fs"), exitCodes: map[string]int{}}
	rt := runtimetest.NewFakeRuntime()
	rt.SetExecHandler(guest.handle)
	rt.SetDiskUsage(runtime.DiskUsageReport{
		ImagesBytes:     1024 * 1024,
		ContainersBytes: 2048,
		VolumesBytes:    512,
		TotalBytes:      1024*1024 + 2048 + 512,
	})
	sec := secretstest.NewFakeStore()
	px := NewFakeProxy()
	ws := workspace.NewLocalManager(filepath.Join(baseDir, "workspaces"))
	cfg := config.NewFileStore(filepath.Join(baseDir, "config"))
	st, err := state.NewFileStore(baseDir)
	if err != nil {
		t.Fatalf("NewFileStore: %v", err)
	}
	ev, err := state.NewFileEventSink(baseDir)
	if err != nil {
		t.Fatalf("NewFileEventSink: %v", err)
	}

	services, err := app.NewServices(app.Dependencies{
		Runtime:         rt,
		Policy:          policy.NewEngine(),
		Proxy:           px,
		Secrets:         sec,
		Workspace:       ws,
		Config:          cfg,
		State:           st,
		Events:          ev,
		DataPath:        app.SettingPath{Value: baseDir, Default: baseDir},
		ProxySocketRoot: filepath.Join(baseDir, "run"),
		GuestBinaryPath: guestBinary,
	})
	if err != nil {
		t.Fatalf("NewServices: %v", err)
	}

	return &Harness{
		Services:  services,
		Runtime:   rt,
		Secrets:   sec,
		Proxy:     px,
		Workspace: ws,
		State:     st,
		Events:    ev,
		BaseDir:   baseDir,
		guest:     guest,
	}
}

// GuestFile writes a file directly into a fake container's /workspace directory
// to simulate guest-side edits for diff/export/cp tests.
func (h *Harness) GuestFile(t *testing.T, containerID, relPath, content string) {
	t.Helper()
	full := filepath.Join(h.WorkspaceDir(containerID), filepath.FromSlash(relPath))
	if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
		t.Fatalf("mkdir guest file %s: %v", relPath, err)
	}
	if err := os.WriteFile(full, []byte(content), 0o644); err != nil {
		t.Fatalf("write guest file %s: %v", relPath, err)
	}
}

// InitGitRepo creates a temporary git repository with the given files committed.
func InitGitRepo(t *testing.T, files map[string]string) (string, string) {
	t.Helper()
	repoDir := t.TempDir()
	runGit := func(args ...string) string {
		t.Helper()
		cmd := exec.Command("git", args...)
		cmd.Dir = repoDir
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("git %v failed: %v\n%s", args, err, out)
		}
		return strings.TrimSpace(string(out))
	}

	runGit("init")
	runGit("config", "user.email", "test@beetle-box.local")
	runGit("config", "user.name", "Beetle Test")

	for rel, content := range files {
		full := filepath.Join(repoDir, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			t.Fatalf("mkdir repo file %s: %v", rel, err)
		}
		if err := os.WriteFile(full, []byte(content), 0o644); err != nil {
			t.Fatalf("write repo file %s: %v", rel, err)
		}
	}

	runGit("add", ".")
	runGit("commit", "-m", "initial commit")
	commit := runGit("rev-parse", "HEAD")
	return repoDir, commit
}

// guestExec simulates a guest /workspace on the host filesystem for the shared
// runtimetest.FakeRuntime: tar import/export, workspace clearing, and canned exit codes.
type guestExec struct {
	mu        sync.Mutex
	root      string
	exitCodes map[string]int
}

func (g *guestExec) workspaceDir(containerID string) string {
	return filepath.Join(g.root, containerID, "workspace")
}

func (g *guestExec) handle(_ context.Context, id string, req runtime.ExecRequest) (int, error) {
	if len(req.Command) == 0 {
		return 0, nil
	}
	g.mu.Lock()
	code, canned := g.exitCodes[req.Command[0]]
	g.mu.Unlock()
	if canned {
		return code, nil
	}

	wsDir := g.workspaceDir(id)
	if err := os.MkdirAll(wsDir, 0o755); err != nil {
		return 1, err
	}
	switch {
	case len(req.Command) >= 5 && req.Command[0] == "tar" && req.Command[1] == "-xf":
		if err := extractTarToDir(req.Stdin, wsDir); err != nil {
			return 1, err
		}
	case len(req.Command) >= 6 && req.Command[0] == "tar" && req.Command[1] == "-cf":
		if err := packDirToTar(wsDir, req.Command[5], req.Stdout); err != nil {
			return 1, err
		}
	case req.Command[0] == "find" && slices.Contains(req.Command, "rm"):
		entries, err := os.ReadDir(wsDir)
		if err != nil {
			return 1, err
		}
		for _, entry := range entries {
			if err := os.RemoveAll(filepath.Join(wsDir, entry.Name())); err != nil {
				return 1, err
			}
		}
	}
	return 0, nil
}

// WorkspaceDir returns the simulated /workspace host directory for containerID.
func (h *Harness) WorkspaceDir(containerID string) string {
	return h.guest.workspaceDir(containerID)
}

// SetExecExitCode makes guest commands named command exit with code; a negative code clears it.
func (h *Harness) SetExecExitCode(command string, code int) {
	h.guest.mu.Lock()
	defer h.guest.mu.Unlock()
	if code < 0 {
		delete(h.guest.exitCodes, command)
		return
	}
	h.guest.exitCodes[command] = code
}

// SetDoctorError makes runtime Doctor fail with err (nil restores a healthy runtime).
func (h *Harness) SetDoctorError(err error) {
	report := runtime.HealthReport{OK: true, RuntimeName: "fake-runtime", Version: "0.0.0-test"}
	if err != nil {
		report = runtime.HealthReport{}
	}
	h.Runtime.SetDoctor(report, err)
}

// SetDiskUsageError makes runtime DiskUsage fail with err.
func (h *Harness) SetDiskUsageError(err error) {
	h.Runtime.SetDiskUsageError(err)
}

// SetLogs sets the log lines returned by StreamLogs for containerID.
func (h *Harness) SetLogs(containerID string, lines ...string) {
	h.Runtime.AppendLogs(containerID, []byte(strings.Join(lines, "\n")+"\n"))
}

// FakeProxy is a thread-safe in-memory proxy.Controller for tests.
type FakeProxy struct {
	mu       sync.Mutex
	statuses map[string]proxy.ProxyStatus
	Narrowed map[string][]string
}

var _ proxy.Controller = (*FakeProxy)(nil)

// NewFakeProxy constructs a FakeProxy controller.
func NewFakeProxy() *FakeProxy {
	return &FakeProxy{
		statuses: make(map[string]proxy.ProxyStatus),
		Narrowed: make(map[string][]string),
	}
}

func (f *FakeProxy) Start(ctx context.Context, cfg proxy.StartConfig) (proxy.Handle, error) {
	if err := ctx.Err(); err != nil {
		return proxy.Handle{}, err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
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

func (f *FakeProxy) Stop(ctx context.Context, sandboxID string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	delete(f.statuses, sandboxID)
	return nil
}

func (f *FakeProxy) Status(ctx context.Context, sandboxID string) (proxy.ProxyStatus, error) {
	if err := ctx.Err(); err != nil {
		return proxy.ProxyStatus{}, err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	st, ok := f.statuses[sandboxID]
	if !ok {
		return proxy.ProxyStatus{}, &domain.AppError{Code: "PROXY_NOT_RUNNING", Message: "proxy not running", ExitCode: domain.ExitError}
	}
	return st, nil
}

func (f *FakeProxy) NarrowPolicy(ctx context.Context, sandboxID string, extraBlocks []string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.Narrowed[sandboxID] = append(f.Narrowed[sandboxID], extraBlocks...)
	return nil
}

func extractTarToDir(r io.Reader, destDir string) error {
	if r == nil {
		return nil
	}
	tr := tar.NewReader(r)
	for {
		hdr, err := tr.Next()
		if err == io.EOF {
			return nil
		}
		if err != nil {
			return err
		}
		clean := path.Clean(strings.TrimPrefix(hdr.Name, "./"))
		if clean == "." || strings.HasPrefix(clean, "..") {
			continue
		}
		target := filepath.Join(destDir, filepath.FromSlash(clean))
		switch hdr.Typeflag {
		case tar.TypeDir:
			if err := os.MkdirAll(target, 0o755); err != nil {
				return err
			}
		case tar.TypeReg:
			if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
				return err
			}
			data, err := io.ReadAll(tr)
			if err != nil {
				return err
			}
			if err := os.WriteFile(target, data, fs.FileMode(hdr.Mode)&fs.ModePerm|0o600); err != nil {
				return err
			}
		}
	}
}

func packDirToTar(baseDir, relTarget string, w io.Writer) error {
	if w == nil {
		return nil
	}
	cleanTarget := path.Clean(relTarget)
	startPath := baseDir
	if cleanTarget != "." {
		startPath = filepath.Join(baseDir, filepath.FromSlash(cleanTarget))
	}
	var buf bytes.Buffer
	tw := tar.NewWriter(&buf)
	err := filepath.WalkDir(startPath, func(p string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		rel, err := filepath.Rel(baseDir, p)
		if err != nil {
			return err
		}
		tarName := filepath.ToSlash(rel)
		if tarName == "." {
			return nil
		}
		if d.IsDir() {
			return tw.WriteHeader(&tar.Header{
				Name:     tarName + "/",
				Mode:     0o755,
				Typeflag: tar.TypeDir,
			})
		}
		data, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		fi, err := d.Info()
		if err != nil {
			return err
		}
		if err := tw.WriteHeader(&tar.Header{
			Name:     tarName,
			Mode:     int64(fi.Mode() & fs.ModePerm),
			Size:     int64(len(data)),
			Typeflag: tar.TypeReg,
		}); err != nil {
			return err
		}
		_, err = tw.Write(data)
		return err
	})
	if err != nil {
		return err
	}
	if err := tw.Close(); err != nil {
		return err
	}
	_, err = io.Copy(w, &buf)
	return err
}
