//go:build integration

package gates

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

const (
	defaultGateImage = "alpine:3.24"
	gateCmdTimeout   = 60 * time.Second
)

type gateEnv struct {
	t         *testing.T
	binPath   string
	dataDir   string
	configDir string
	image     string
}

type cmdOutput struct {
	stdout   string
	stderr   string
	exitCode int
}

type doctorReport struct {
	OK     bool          `json:"ok"`
	Checks []doctorCheck `json:"checks"`
}

type doctorCheck struct {
	Name     string `json:"name"`
	Status   string `json:"status"`
	Detail   string `json:"detail"`
	NextStep string `json:"next_step"`
}

type sandboxView struct {
	ID    string `json:"id"`
	Name  string `json:"name"`
	Phase string `json:"phase"`
}

type createResult struct {
	Sandbox sandboxView `json:"sandbox"`
	Reused  bool        `json:"reused"`
}

type removeResult struct {
	ID      string `json:"id"`
	Removed bool   `json:"removed"`
}

type diffResult struct {
	Changes     []diffChange        `json:"Changes"`
	Unsupported []unsupportedChange `json:"Unsupported"`
}

type diffChange struct {
	Path string `json:"Path"`
	Kind string `json:"Kind"`
}

type unsupportedChange struct {
	Path   string `json:"Path"`
	Reason string `json:"Reason"`
}

type exportResult struct {
	Exported []string `json:"Exported"`
}

type copyResult struct {
	Files []string `json:"files"`
	Bytes int64    `json:"bytes"`
}

func TestGateG1Doctor(t *testing.T) {
	env := newGateEnv(t)

	out := env.runBeetle("doctor", "--json", "--no-input")
	if out.exitCode != 0 && out.exitCode != 5 {
		t.Fatalf("doctor exited %d (expected 0 or 5); stdout=%s stderr=%s", out.exitCode, out.stdout, out.stderr)
	}

	var report doctorReport
	if err := json.Unmarshal([]byte(out.stdout), &report); err != nil {
		t.Fatalf("parse doctor JSON: %v\nstdout=%s", err, out.stdout)
	}
	if len(report.Checks) == 0 {
		t.Fatalf("expected at least one doctor check, got 0")
	}

	var sawRuntime bool
	for _, check := range report.Checks {
		if check.Name == "runtime" {
			sawRuntime = true
			if check.Status != "OK" {
				t.Fatalf("expected runtime check OK, got %+v", check)
			}
		}
		if check.Status != "OK" && check.NextStep == "" {
			t.Fatalf("failing check %q missing actionable next_step: %+v", check.Name, check)
		}
	}
	if !sawRuntime {
		t.Fatalf("doctor report missing runtime check: %+v", report.Checks)
	}
}

func TestGateG2WorkspaceIsolationAndDiff(t *testing.T) {
	env := newGateEnv(t)
	repoDir := initFixtureRepo(t)
	sandboxName := uniqueName("g2")

	created := env.createSandbox(repoDir, sandboxName)

	// Untracked host secrets must not be imported; committed files must be present.
	if out := env.runBeetle("exec", created.Sandbox.ID, "--", "test", "-e", "/workspace/.env"); out.exitCode == 0 {
		t.Fatalf("expected /workspace/.env to be absent inside guest")
	}
	if out := env.runBeetle("exec", created.Sandbox.ID, "--", "test", "-f", "/workspace/README.md"); out.exitCode != 0 {
		t.Fatalf("expected /workspace/README.md inside guest; stderr=%s", out.stderr)
	}

	// Offline profile must expose only loopback networking and no external routes.
	netOut := env.runBeetle("exec", created.Sandbox.ID, "--", "sh", "-c", "ip -o link show && ip route")
	if netOut.exitCode != 0 {
		t.Fatalf("inspect guest network failed (%d): %s", netOut.exitCode, netOut.stderr)
	}
	if !strings.Contains(netOut.stdout, ": lo:") {
		t.Fatalf("expected loopback interface in guest ip output, got:\n%s", netOut.stdout)
	}
	if strings.Contains(netOut.stdout, "eth0") || strings.Contains(netOut.stdout, "default via") {
		t.Fatalf("unexpected external network interface or route in offline sandbox:\n%s", netOut.stdout)
	}

	// Edit a committed file and tamper with /workspace/.git inside the guest.
	editCmd := "printf 'guest edit\\n' >> /workspace/README.md && mkdir -p /workspace/.git && printf 'tampered\\n' > /workspace/.git/HEAD"
	if out := env.runBeetle("exec", created.Sandbox.ID, "--", "sh", "-c", editCmd); out.exitCode != 0 {
		t.Fatalf("guest edit failed (%d): %s", out.exitCode, out.stderr)
	}

	diffOut := env.runBeetle("diff", created.Sandbox.ID, "--json", "--no-input")
	if diffOut.exitCode != 0 {
		t.Fatalf("beetle diff failed (%d): %s", diffOut.exitCode, diffOut.stderr)
	}
	var diff diffResult
	if err := json.Unmarshal([]byte(diffOut.stdout), &diff); err != nil {
		t.Fatalf("parse diff JSON: %v\nstdout=%s", err, diffOut.stdout)
	}

	var sawReadme bool
	for _, ch := range diff.Changes {
		if strings.HasPrefix(ch.Path, ".git") {
			t.Fatalf("host-side diff must ignore tampered .git, saw %+v", ch)
		}
		if ch.Path == "README.md" && ch.Kind == "modified" {
			sawReadme = true
		}
	}
	for _, u := range diff.Unsupported {
		if strings.HasPrefix(u.Path, ".git") {
			t.Fatalf("host-side diff must ignore tampered .git in unsupported, saw %+v", u)
		}
	}
	if !sawReadme {
		t.Fatalf("expected README.md modified in diff, got %+v", diff.Changes)
	}

	exportDir := t.TempDir()
	expOut := env.runBeetle("export", created.Sandbox.ID, "--dest", exportDir, "--no-input", "--json")
	if expOut.exitCode != 0 {
		t.Fatalf("beetle export failed (%d): %s", expOut.exitCode, expOut.stderr)
	}
	var exp exportResult
	if err := json.Unmarshal([]byte(expOut.stdout), &exp); err != nil {
		t.Fatalf("parse export JSON: %v\nstdout=%s", err, expOut.stdout)
	}
	exportedBytes, err := os.ReadFile(filepath.Join(exportDir, "README.md"))
	if err != nil {
		t.Fatalf("read exported README.md: %v", err)
	}
	if !strings.Contains(string(exportedBytes), "guest edit") {
		t.Fatalf("expected exported README.md to contain guest edit, got %q", string(exportedBytes))
	}

	// Host checkout must remain completely untouched.
	hostReadme, err := os.ReadFile(filepath.Join(repoDir, "README.md"))
	if err != nil {
		t.Fatalf("read host README.md: %v", err)
	}
	if string(hostReadme) != "hello beetle\n" {
		t.Fatalf("host README.md was modified: %q", string(hostReadme))
	}
	hostEnv, err := os.ReadFile(filepath.Join(repoDir, ".env"))
	if err != nil || string(hostEnv) != "SECRET_TOKEN=do-not-import\n" {
		t.Fatalf("host .env was altered or removed: err=%v content=%q", err, string(hostEnv))
	}
}

func TestGateG5Lifecycle(t *testing.T) {
	env := newGateEnv(t)
	repoDir := initFixtureRepo(t)
	created := env.createSandbox(repoDir, uniqueName("g5"))
	id := created.Sandbox.ID

	if out := env.runBeetle("exec", id, "--", "sh", "-c", "printf 'persisted\\n' > /workspace/note.txt"); out.exitCode != 0 {
		t.Fatalf("write note.txt failed (%d): %s", out.exitCode, out.stderr)
	}

	if view := env.inspectSandbox(id); view.Phase != "running" {
		t.Fatalf("expected phase running after create, got %q", view.Phase)
	}

	stopOut := env.runBeetle("stop", id, "--json", "--no-input")
	if stopOut.exitCode != 0 {
		t.Fatalf("stop failed (%d): %s", stopOut.exitCode, stopOut.stderr)
	}
	if view := env.inspectSandbox(id); view.Phase != "stopped" {
		t.Fatalf("expected phase stopped after stop, got %q", view.Phase)
	}

	resumeOut := env.runBeetle("resume", id, "--json", "--no-input")
	if resumeOut.exitCode != 0 {
		t.Fatalf("resume failed (%d): %s", resumeOut.exitCode, resumeOut.stderr)
	}
	if view := env.inspectSandbox(id); view.Phase != "running" {
		t.Fatalf("expected phase running after resume, got %q", view.Phase)
	}

	catOut := env.runBeetle("exec", id, "--", "cat", "/workspace/note.txt")
	if catOut.exitCode != 0 || catOut.stdout != "persisted\n" {
		t.Fatalf("expected persisted note after resume; code=%d stdout=%q stderr=%s", catOut.exitCode, catOut.stdout, catOut.stderr)
	}

	rmOut := env.runBeetle("remove", id, "--force", "--no-input", "--json")
	if rmOut.exitCode != 0 {
		t.Fatalf("remove --force failed (%d): %s", rmOut.exitCode, rmOut.stderr)
	}
	var rm removeResult
	if err := json.Unmarshal([]byte(rmOut.stdout), &rm); err != nil {
		t.Fatalf("parse remove JSON: %v\nstdout=%s", err, rmOut.stdout)
	}
	if !rm.Removed || rm.ID != id {
		t.Fatalf("unexpected remove result: %+v", rm)
	}

	if out := env.runBeetle("inspect", id, "--no-input"); out.exitCode == 0 {
		t.Fatalf("expected inspect of removed sandbox to fail, got stdout=%s", out.stdout)
	}
}

func TestGateG6AutomationExitCodesAndCopy(t *testing.T) {
	env := newGateEnv(t)
	repoDir := initFixtureRepo(t)
	name := uniqueName("g6")
	created := env.createSandbox(repoDir, name)
	id := created.Sandbox.ID

	// Idempotent create rerun must reuse the existing sandbox without creating a duplicate.
	rerunOut := env.runBeetle("create", repoDir, "--name", name, "--profile", "offline", "--image", env.image, "--no-input", "--json")
	if rerunOut.exitCode != 0 {
		t.Fatalf("idempotent create failed (%d): %s", rerunOut.exitCode, rerunOut.stderr)
	}
	var rerun createResult
	if err := json.Unmarshal([]byte(rerunOut.stdout), &rerun); err != nil {
		t.Fatalf("parse rerun JSON: %v\nstdout=%s", err, rerunOut.stdout)
	}
	if !rerun.Reused || rerun.Sandbox.ID != id {
		t.Fatalf("expected reused=true and id=%s, got %+v", id, rerun)
	}

	listOut := env.runBeetle("list", "--json", "--no-input")
	if listOut.exitCode != 0 {
		t.Fatalf("list failed (%d): %s", listOut.exitCode, listOut.stderr)
	}
	var listed []sandboxView
	if err := json.Unmarshal([]byte(listOut.stdout), &listed); err != nil {
		t.Fatalf("parse list JSON: %v\nstdout=%s", err, listOut.stdout)
	}
	if len(listed) != 1 {
		t.Fatalf("expected exactly 1 sandbox after idempotent create, got %d", len(listed))
	}

	// Remove without --force under --no-input must fail closed with ExitApprovalRequired (3).
	noForceOut := env.runBeetle("remove", id, "--no-input")
	if noForceOut.exitCode != 3 {
		t.Fatalf("expected exit code 3 for remove without --force, got %d; stderr=%s", noForceOut.exitCode, noForceOut.stderr)
	}

	// Command exit codes must survive beetle exec.
	exitOut := env.runBeetle("exec", id, "--", "sh", "-c", "exit 42")
	if exitOut.exitCode != 42 {
		t.Fatalf("expected exit code 42 from exec, got %d; stderr=%s", exitOut.exitCode, exitOut.stderr)
	}

	// Safe copy-in and copy-out for normal files.
	hostInDir := t.TempDir()
	hostInFile := filepath.Join(hostInDir, "hello.txt")
	if err := os.WriteFile(hostInFile, []byte("copy-payload\n"), 0o644); err != nil {
		t.Fatalf("write hostInFile: %v", err)
	}
	cpInOut := env.runBeetle("cp", hostInFile, id+":/workspace", "--no-input", "--json")
	if cpInOut.exitCode != 0 {
		t.Fatalf("cp-in failed (%d): %s", cpInOut.exitCode, cpInOut.stderr)
	}
	var cpIn copyResult
	if err := json.Unmarshal([]byte(cpInOut.stdout), &cpIn); err != nil {
		t.Fatalf("parse cp-in JSON: %v\nstdout=%s", err, cpInOut.stdout)
	}
	if len(cpIn.Files) != 1 {
		t.Fatalf("expected 1 copied-in file, got %+v", cpIn)
	}

	hostOutDir := t.TempDir()
	cpOutOut := env.runBeetle("cp", id+":/workspace/hello.txt", hostOutDir, "--no-input", "--json")
	if cpOutOut.exitCode != 0 {
		t.Fatalf("cp-out failed (%d): %s", cpOutOut.exitCode, cpOutOut.stderr)
	}
	copiedBytes, err := os.ReadFile(filepath.Join(hostOutDir, "hello.txt"))
	if err != nil {
		t.Fatalf("read copied-out file: %v", err)
	}
	if string(copiedBytes) != "copy-payload\n" {
		t.Fatalf("unexpected copied-out content: %q", string(copiedBytes))
	}

	// Reject .. traversal and symlink escapes on both copy-in and copy-out.
	if out := env.runBeetle("cp", "../escape.txt", id+":/workspace", "--no-input"); out.exitCode == 0 {
		t.Fatalf("expected copy-in .. traversal to be rejected")
	}
	if out := env.runBeetle("cp", id+":/workspace/../etc/passwd", hostOutDir, "--no-input"); out.exitCode == 0 {
		t.Fatalf("expected copy-out .. traversal to be rejected")
	}

	outsideFile := filepath.Join(t.TempDir(), "secret.txt")
	if err := os.WriteFile(outsideFile, []byte("outside\n"), 0o644); err != nil {
		t.Fatalf("write outsideFile: %v", err)
	}
	symlinkIn := filepath.Join(hostInDir, "escape-link.txt")
	if err := os.Symlink(outsideFile, symlinkIn); err != nil {
		t.Fatalf("create host symlink: %v", err)
	}
	if out := env.runBeetle("cp", symlinkIn, id+":/workspace", "--no-input"); out.exitCode == 0 {
		t.Fatalf("expected copy-in symlink escape to be rejected")
	}

	if out := env.runBeetle("exec", id, "--", "ln", "-s", "/etc/passwd", "/workspace/guest-escape"); out.exitCode != 0 {
		t.Fatalf("create guest symlink failed (%d): %s", out.exitCode, out.stderr)
	}
	if out := env.runBeetle("cp", id+":/workspace/guest-escape", hostOutDir, "--no-input"); out.exitCode == 0 {
		t.Fatalf("expected copy-out symlink escape to be rejected")
	}
	if _, err := os.Lstat(filepath.Join(hostOutDir, "guest-escape")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("expected symlink escape target not to exist in hostOutDir, got err=%v", err)
	}
}

func newGateEnv(t *testing.T) *gateEnv {
	t.Helper()

	if _, err := exec.LookPath("container"); err != nil {
		t.Skipf("Apple container CLI unavailable: %v", err)
	}
	statusCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	statusCmd := exec.CommandContext(statusCtx, "container", "system", "status", "--format", "json")
	statusOut, err := statusCmd.CombinedOutput()
	if err != nil {
		t.Skipf("Apple container daemon unavailable: %v (%s)", err, strings.TrimSpace(string(statusOut)))
	}
	var statusPayload struct {
		Status string `json:"status"`
	}
	if err := json.Unmarshal(statusOut, &statusPayload); err != nil || statusPayload.Status != "running" {
		t.Skipf("Apple container daemon not running: %s", strings.TrimSpace(string(statusOut)))
	}

	image := os.Getenv("BEETLE_GATE_IMAGE")
	if image == "" {
		image = defaultGateImage
	}

	rootTemp := t.TempDir()
	dataDir := filepath.Join(rootTemp, "data")
	configDir := filepath.Join(rootTemp, "config")
	if err := os.MkdirAll(dataDir, 0o700); err != nil {
		t.Fatalf("mkdir dataDir: %v", err)
	}
	if err := os.MkdirAll(configDir, 0o700); err != nil {
		t.Fatalf("mkdir configDir: %v", err)
	}

	repoRoot, err := filepath.Abs(filepath.Join("..", ".."))
	if err != nil {
		t.Fatalf("resolve repo root: %v", err)
	}
	binPath := filepath.Join(rootTemp, "beetle")
	buildCtx, buildCancel := context.WithTimeout(context.Background(), gateCmdTimeout)
	defer buildCancel()
	buildCmd := exec.CommandContext(buildCtx, "go", "build", "-o", binPath, "./cmd/beetle")
	buildCmd.Dir = repoRoot
	if out, err := buildCmd.CombinedOutput(); err != nil {
		t.Fatalf("build beetle binary: %v\n%s", err, string(out))
	}

	return &gateEnv{
		t:         t,
		binPath:   binPath,
		dataDir:   dataDir,
		configDir: configDir,
		image:     image,
	}
}

func (e *gateEnv) runBeetle(args ...string) cmdOutput {
	e.t.Helper()

	ctx, cancel := context.WithTimeout(context.Background(), gateCmdTimeout)
	defer cancel()

	cmd := exec.CommandContext(ctx, e.binPath, args...)
	cmd.Env = append(os.Environ(),
		"BEETLE_DATA_DIR="+e.dataDir,
		"BEETLE_CONFIG_DIR="+e.configDir,
	)

	var stdoutBuf, stderrBuf bytes.Buffer
	cmd.Stdout = &stdoutBuf
	cmd.Stderr = &stderrBuf

	err := cmd.Run()
	exitCode := 0
	if err != nil {
		var exitErr *exec.ExitError
		if errors.As(err, &exitErr) {
			exitCode = exitErr.ExitCode()
		} else {
			e.t.Fatalf("run beetle %v: %v", args, err)
		}
	}

	return cmdOutput{
		stdout:   stdoutBuf.String(),
		stderr:   stderrBuf.String(),
		exitCode: exitCode,
	}
}

func (e *gateEnv) createSandbox(repoDir, name string) createResult {
	e.t.Helper()

	out := e.runBeetle("create", repoDir, "--name", name, "--profile", "offline", "--image", e.image, "--no-input", "--json")
	if out.exitCode != 0 {
		e.t.Fatalf("beetle create failed (%d): stdout=%s stderr=%s", out.exitCode, out.stdout, out.stderr)
	}

	var res createResult
	if err := json.Unmarshal([]byte(out.stdout), &res); err != nil {
		e.t.Fatalf("parse create JSON: %v\nstdout=%s", err, out.stdout)
	}
	if res.Sandbox.ID == "" {
		e.t.Fatalf("create returned empty sandbox ID: %+v", res)
	}

	e.t.Cleanup(func() {
		_ = e.runBeetle("remove", res.Sandbox.ID, "--force", "--no-input")
		ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()
		_ = exec.CommandContext(ctx, "container", "delete", "-f", res.Sandbox.ID).Run()
	})

	return res
}

func (e *gateEnv) inspectSandbox(id string) sandboxView {
	e.t.Helper()

	out := e.runBeetle("inspect", id, "--json", "--no-input")
	if out.exitCode != 0 {
		e.t.Fatalf("inspect %s failed (%d): %s", id, out.exitCode, out.stderr)
	}
	var view sandboxView
	if err := json.Unmarshal([]byte(out.stdout), &view); err != nil {
		e.t.Fatalf("parse inspect JSON: %v\nstdout=%s", err, out.stdout)
	}
	return view
}

func initFixtureRepo(t *testing.T) string {
	t.Helper()

	repoDir := t.TempDir()
	runGit := func(args ...string) {
		t.Helper()
		cmd := exec.Command("git", args...)
		cmd.Dir = repoDir
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, string(out))
		}
	}

	runGit("init")
	runGit("config", "user.email", "gates@beetle.local")
	runGit("config", "user.name", "Beetle Gates")

	if err := os.WriteFile(filepath.Join(repoDir, "README.md"), []byte("hello beetle\n"), 0o644); err != nil {
		t.Fatalf("write README.md: %v", err)
	}
	runGit("add", "README.md")
	runGit("commit", "-m", "initial fixture")

	if err := os.WriteFile(filepath.Join(repoDir, ".env"), []byte("SECRET_TOKEN=do-not-import\n"), 0o600); err != nil {
		t.Fatalf("write .env: %v", err)
	}
	return repoDir
}

func uniqueName(prefix string) string {
	return fmt.Sprintf("gate-%s-%d", prefix, time.Now().UnixNano())
}
