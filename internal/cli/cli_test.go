package cli_test

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/RabbITCybErSeC/beetle-box/internal/app"
	"github.com/RabbITCybErSeC/beetle-box/internal/app/apptest"
	"github.com/RabbITCybErSeC/beetle-box/internal/cli"
	"github.com/RabbITCybErSeC/beetle-box/internal/domain"
)

func runCLI(t *testing.T, h *apptest.Harness, args ...string) (int, string, string) {
	t.Helper()
	var stdout, stderr bytes.Buffer
	code := cli.Execute(cli.Options{
		Services:  h.Services,
		Version:   "0.1.0-test",
		BuildTime: "2026-12-03T00:00:00Z",
		In:        strings.NewReader(""),
		Out:       &stdout,
		ErrOut:    &stderr,
	}, args)
	return code, stdout.String(), stderr.String()
}

func TestPolicyLogFiltersGroupedConnections(t *testing.T) {
	harness := apptest.NewHarness(t)
	repoDir, _ := apptest.InitGitRepo(t, map[string]string{"README.md": "policy log\n"})
	result, err := harness.Services.Sandbox.Create(t.Context(), app.CreateSandboxRequest{RepoPath: repoDir, Profile: "offline"})
	if err != nil {
		t.Fatal(err)
	}
	id := result.Sandbox.ID
	for _, event := range []struct{ host, kind string }{
		{"allowed.test", "egress_allowed"}, {"blocked.test", "egress_denied"}, {"blocked.test", "egress_denied"},
		{"limited.test", "egress_rate_limited"},
	} {
		if err := harness.Events.Append(t.Context(), app.ActivityEvent{
			SandboxID: id, Source: "proxy", Kind: event.kind,
			Fields: map[string]any{"host": event.host, "port": 443, "reason": "test_reason", "matched_rule": "test-rule"},
		}); err != nil {
			t.Fatal(err)
		}
	}
	code, out, errOut := runCLI(t, harness, "policy", "log", id, "--json", "--decision", "blocked")
	if code != domain.ExitOK {
		t.Fatalf("policy log exit=%d, stderr=%s", code, errOut)
	}
	var rows []struct {
		Host     string `json:"host"`
		Count    int    `json:"count"`
		Decision string `json:"decision"`
	}
	if err := json.Unmarshal([]byte(out), &rows); err != nil || len(rows) != 1 || rows[0].Host != "blocked.test" ||
		rows[0].Decision != "blocked" || rows[0].Count != 2 {
		t.Fatalf("unexpected policy log: %s (%v)", out, err)
	}
	if code, _, _ := runCLI(t, harness, "policy", "log", id, "--decision", "invalid"); code != domain.ExitUsage {
		t.Fatalf("invalid decision exited %d, want usage error", code)
	}
	code, out, _ = runCLI(t, harness, "policy", "log", id, "--json", "--decision", "rate-limited")
	if code != domain.ExitOK {
		t.Fatalf("rate-limited decision exit=%d", code)
	}
	var limited []struct {
		Host     string `json:"host"`
		Decision string `json:"decision"`
	}
	if err := json.Unmarshal([]byte(out), &limited); err != nil || len(limited) != 1 ||
		limited[0].Host != "limited.test" || limited[0].Decision != "rate-limited" {
		t.Fatalf("unexpected rate-limited policy log: %s (%v)", out, err)
	}
	if code, out, _ := runCLI(t, harness, "policy", "log", id); code != domain.ExitOK ||
		!strings.Contains(out, "limited.test") || !strings.Contains(out, "rate-limited") {
		t.Fatalf("table did not include rate-limited connections: %d, %s", code, out)
	}
}

func TestVersionAndHelp(t *testing.T) {
	h := apptest.NewHarness(t)

	code, out, errOut := runCLI(t, h, "version")
	if code != domain.ExitOK {
		t.Fatalf("version exit = %d, want 0 (stderr=%s)", code, errOut)
	}
	if !strings.Contains(out, "0.1.0-test") {
		t.Fatalf("version output = %q, want version", out)
	}

	code, out, _ = runCLI(t, h, "version", "--json")
	if code != domain.ExitOK {
		t.Fatalf("version --json exit = %d, want 0", code)
	}
	var payload map[string]string
	if err := json.Unmarshal([]byte(out), &payload); err != nil {
		t.Fatalf("invalid version json %q: %v", out, err)
	}
	if payload["version"] != "0.1.0-test" {
		t.Fatalf("version json = %#v, want 0.1.0-test", payload)
	}

	code, out, _ = runCLI(t, h, "--help")
	if code != domain.ExitOK || !strings.Contains(out, "beetle") {
		t.Fatalf("--help exit=%d out=%q", code, out)
	}
}

func TestDoctorAndDiskUsageFormats(t *testing.T) {
	h := apptest.NewHarness(t)

	// doctor --json
	code, out, errOut := runCLI(t, h, "doctor", "--json")
	if code != domain.ExitOK {
		t.Fatalf("doctor --json exit=%d stderr=%s", code, errOut)
	}
	var doc map[string]any
	if err := json.Unmarshal([]byte(out), &doc); err != nil {
		t.Fatalf("doctor invalid json: %v\n%s", err, out)
	}
	if doc["ok"] != true {
		t.Fatalf("doctor ok = %v, want true", doc["ok"])
	}

	// doctor --format yaml
	code, out, errOut = runCLI(t, h, "doctor", "--format", "yaml")
	if code != domain.ExitOK {
		t.Fatalf("doctor --format yaml exit=%d stderr=%s", code, errOut)
	}
	if !strings.Contains(out, "ok: true") || !strings.Contains(out, "checks:") {
		t.Fatalf("doctor yaml unexpected:\n%s", out)
	}

	// doctor --bundle-preview --bundle-out
	bundlePath := filepath.Join(t.TempDir(), "bundle.json")
	code, out, errOut = runCLI(t, h, "doctor", "--bundle-preview", "--bundle-out", bundlePath, "--json")
	if code != domain.ExitOK {
		t.Fatalf("doctor bundle exit=%d stderr=%s", code, errOut)
	}
	if _, err := os.Stat(bundlePath); err != nil {
		t.Fatalf("expected bundle file at %s: %v", bundlePath, err)
	}

	// doctor unhealthy runtime fails with ExitPrerequisiteError or ExitError
	h.SetDoctorError(&domain.AppError{
		Code:     "RUNTIME_MISSING",
		Message:  "container binary not found",
		ExitCode: domain.ExitPrerequisiteError,
	})
	code, out, _ = runCLI(t, h, "doctor", "--json")
	if code == domain.ExitOK {
		t.Fatalf("expected non-zero exit when doctor fails, got 0 (out=%s)", out)
	}
	h.SetDoctorError(nil)

	// df --json and --quiet
	code, out, errOut = runCLI(t, h, "df", "--json")
	if code != domain.ExitOK {
		t.Fatalf("df --json exit=%d stderr=%s", code, errOut)
	}
	if !strings.Contains(out, "total_bytes") {
		t.Fatalf("df json unexpected: %s", out)
	}

	code, out, _ = runCLI(t, h, "df", "--quiet")
	if code != domain.ExitOK || strings.TrimSpace(out) != "" {
		t.Fatalf("df --quiet exit=%d out=%q, want empty", code, out)
	}
}

func TestDoctorBundlePreviewJSONStaysValidWithQuotedSecrets(t *testing.T) {
	h := apptest.NewHarness(t)
	const secret = "hunter2"
	repoDir, _ := apptest.InitGitRepo(t, map[string]string{"README.md": "# preview\n"})
	created, err := h.Services.Sandbox.Create(t.Context(), app.CreateSandboxRequest{
		Name:     `password="` + secret + `"`,
		RepoPath: repoDir,
		Profile:  "offline",
	})
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	if err := h.Events.Append(t.Context(), app.ActivityEvent{
		ID:        "ev-preview",
		SandboxID: created.Sandbox.ID,
		Level:     "error",
		Source:    "proxy",
		Kind:      "proxy.denied",
		Message:   `credential: "sk-custom"`,
		Fields:    map[string]any{"detail": `password="` + secret + `"`},
	}); err != nil {
		t.Fatalf("append event: %v", err)
	}

	code, out, errOut := runCLI(t, h, "doctor", "--bundle-preview", "--json")
	if code != domain.ExitOK {
		t.Fatalf("bundle preview exit = %d (stderr=%s)", code, errOut)
	}
	if !json.Valid([]byte(out)) {
		t.Fatalf("bundle preview is not valid JSON:\n%s", out)
	}
	for _, leaked := range []string{secret, "sk-custom"} {
		if strings.Contains(out, leaked) {
			t.Fatalf("bundle preview leaked %q:\n%s", leaked, out)
		}
	}
}

func TestErrorEnvelopesAndExitCodes(t *testing.T) {
	h := apptest.NewHarness(t)

	// Invalid format flag -> ExitUsage (2)
	code, _, errOut := runCLI(t, h, "df", "--format", "xml", "--json")
	if code != domain.ExitUsage {
		t.Fatalf("invalid format exit = %d, want %d (stderr=%s)", code, domain.ExitUsage, errOut)
	}
	var errEnv map[string]any
	if err := json.Unmarshal([]byte(errOut), &errEnv); err != nil {
		t.Fatalf("expected JSON error envelope on stderr, got %q (%v)", errOut, err)
	}
	if errEnv["code"] == "" || errEnv["exit_code"] != float64(domain.ExitUsage) {
		t.Fatalf("unexpected error envelope: %#v", errEnv)
	}

	// Unknown command -> ExitUsage (2)
	code, _, _ = runCLI(t, h, "no-such-cmd")
	if code != domain.ExitUsage {
		t.Fatalf("unknown cmd exit = %d, want %d", code, domain.ExitUsage)
	}

	// Runtime error on df -> ExitPrerequisiteError (5)
	h.SetDiskUsageError(&domain.AppError{
		Code:     "RUNTIME_UNAVAILABLE",
		Message:  "runtime down",
		ExitCode: domain.ExitPrerequisiteError,
	})
	code, _, errOut = runCLI(t, h, "df")
	if code != domain.ExitPrerequisiteError {
		t.Fatalf("df runtime error exit = %d, want %d", code, domain.ExitPrerequisiteError)
	}
	if !strings.Contains(errOut, "[RUNTIME_UNAVAILABLE]") {
		t.Fatalf("expected [RUNTIME_UNAVAILABLE] in stderr, got %q", errOut)
	}
}

func TestDoctorBundleForceOverwritesRegularFile(t *testing.T) {
	h := apptest.NewHarness(t)
	bundlePath := filepath.Join(t.TempDir(), "bundle.json")
	if err := os.WriteFile(bundlePath, []byte("keep"), 0o600); err != nil {
		t.Fatal(err)
	}

	code, _, errOut := runCLI(t, h, "doctor", "--bundle-out", bundlePath)
	if code != domain.ExitApprovalRequired {
		t.Fatalf("doctor overwrite exit = %d, want %d (stderr=%s)", code, domain.ExitApprovalRequired, errOut)
	}
	if !strings.Contains(errOut, "--force") {
		t.Fatalf("overwrite error does not mention --force: %s", errOut)
	}
	if data, _ := os.ReadFile(bundlePath); string(data) != "keep" {
		t.Fatalf("existing bundle was replaced without --force: %q", data)
	}

	code, _, errOut = runCLI(t, h, "doctor", "--bundle-out", bundlePath, "--force")
	if code != domain.ExitOK {
		t.Fatalf("doctor --force exit = %d, want 0 (stderr=%s)", code, errOut)
	}
	data, err := os.ReadFile(bundlePath)
	if err != nil {
		t.Fatal(err)
	}
	var payload map[string]any
	if err := json.Unmarshal(data, &payload); err != nil {
		t.Fatalf("forced bundle is not valid JSON: %v\n%s", err, data)
	}
}

func TestShellAndExecTTYGuards(t *testing.T) {
	h := apptest.NewHarness(t)
	repoDir, _ := apptest.InitGitRepo(t, map[string]string{"README.md": "# guards\n"})
	created, err := h.Services.Sandbox.Create(t.Context(), app.CreateSandboxRequest{RepoPath: repoDir, Profile: "offline"})
	if err != nil {
		t.Fatal(err)
	}
	id := created.Sandbox.ID

	code, _, errOut := runCLI(t, h, "shell", id)
	if code != domain.ExitUsage || !strings.Contains(strings.ToLower(errOut), "terminal") {
		t.Fatalf("shell non-TTY exit = %d (%s), want usage error", code, errOut)
	}
	if code, _, _ = runCLI(t, h, "shell", id, "--no-input"); code != domain.ExitUsage {
		t.Fatalf("shell --no-input exit = %d, want %d", code, domain.ExitUsage)
	}
	code, _, errOut = runCLI(t, h, "exec", id, "--tty", "--", "true")
	if code != domain.ExitUsage || !strings.Contains(strings.ToLower(errOut), "terminal") {
		t.Fatalf("exec --tty non-TTY exit = %d (%s), want usage error", code, errOut)
	}
	if code, _, _ = runCLI(t, h, "exec", id, "--tty", "--no-input", "--", "true"); code != domain.ExitUsage {
		t.Fatalf("exec --tty --no-input exit = %d, want %d", code, domain.ExitUsage)
	}

	before := len(h.Runtime.ExecCalls())
	if code, _, errOut = runCLI(t, h, "exec", id, "--", "true"); code != domain.ExitOK {
		t.Fatalf("plain exec exit = %d (stderr=%s)", code, errOut)
	}
	calls := h.Runtime.ExecCalls()
	if len(calls) != before+1 {
		t.Fatalf("plain exec runtime calls = %d, want %d", len(calls), before+1)
	}
	if calls[len(calls)-1].Request.Stdin != nil {
		t.Fatal("plain non-interactive exec forced stdin")
	}
	if code, _, errOut = runCLI(t, h, "exec", id, "--no-input", "--", "true"); code != domain.ExitOK {
		t.Fatalf("exec --no-input exit = %d (stderr=%s)", code, errOut)
	}

	readPipe, writePipe, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = readPipe.Close(); _ = writePipe.Close() })
	if _, err := writePipe.WriteString("piped-data"); err != nil {
		t.Fatal(err)
	}
	_ = writePipe.Close()

	before = len(h.Runtime.ExecCalls())
	var stdout, stderr bytes.Buffer
	code = cli.Execute(cli.Options{
		Services: h.Services,
		Version:  "0.1.0-test",
		In:       readPipe,
		Out:      &stdout,
		ErrOut:   &stderr,
	}, []string{"exec", id, "--", "cat"})
	if code != domain.ExitOK {
		t.Fatalf("piped exec exit = %d (stderr=%s)", code, stderr.String())
	}
	calls = h.Runtime.ExecCalls()
	if len(calls) != before+1 || calls[len(calls)-1].Request.Stdin == nil {
		t.Fatalf("piped stdin was not forwarded: %+v", calls[len(calls)-1].Request)
	}

	devNull, err := os.Open(os.DevNull)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = devNull.Close() })
	before = len(h.Runtime.ExecCalls())
	code = cli.Execute(cli.Options{
		Services: h.Services,
		Version:  "0.1.0-test",
		In:       devNull,
		Out:      &stdout,
		ErrOut:   &stderr,
	}, []string{"exec", id, "--", "true"})
	if code != domain.ExitOK {
		t.Fatalf("dev-null exec exit = %d (stderr=%s)", code, stderr.String())
	}
	calls = h.Runtime.ExecCalls()
	if len(calls) != before+1 || calls[len(calls)-1].Request.Stdin != nil {
		t.Fatalf("/dev/null stdin was forwarded: %+v", calls[len(calls)-1].Request)
	}
}

func TestLogsTailZeroSkipsHistoryAndFollowKeepsIt(t *testing.T) {
	h := apptest.NewHarness(t)
	repoDir, _ := apptest.InitGitRepo(t, map[string]string{"README.md": "# logs\n"})
	created, err := h.Services.Sandbox.Create(t.Context(), app.CreateSandboxRequest{RepoPath: repoDir, Profile: "offline"})
	if err != nil {
		t.Fatal(err)
	}
	id := created.Sandbox.ID
	h.SetLogs(created.Sandbox.ContainerID, "old-1", "old-2")

	code, out, errOut := runCLI(t, h, "logs", id, "--tail", "0")
	if code != domain.ExitOK {
		t.Fatalf("logs --tail 0 exit = %d (stderr=%s)", code, errOut)
	}
	if strings.Contains(out, "old-1") {
		t.Fatalf("logs --tail 0 replayed history: %q", out)
	}

	code, out, errOut = runCLI(t, h, "logs", id, "--follow")
	if code != domain.ExitOK {
		t.Fatalf("logs --follow exit = %d (stderr=%s)", code, errOut)
	}
	if !strings.Contains(out, "old-1") || !strings.Contains(out, "old-2") {
		t.Fatalf("logs --follow dropped buffered history: %q", out)
	}
}

func TestSandboxLifecycleAndExec(t *testing.T) {
	h := apptest.NewHarness(t)
	repoDir, commit := apptest.InitGitRepo(t, map[string]string{
		"README.md": "# beetle\n",
	})
	otherRepo, _ := apptest.InitGitRepo(t, map[string]string{
		"main.go": "package main\n",
	})

	// create
	code, out, errOut := runCLI(t, h, "create", repoDir, "--name", "sb-one", "--commit", commit, "--json")
	if code != domain.ExitOK {
		t.Fatalf("create exit=%d stderr=%s", code, errOut)
	}
	var createRes struct {
		Sandbox struct {
			ID          string `json:"id"`
			ContainerID string `json:"container_id"`
			Name        string `json:"name"`
			Phase       string `json:"phase"`
		} `json:"sandbox"`
		Reused bool `json:"reused"`
	}
	if err := json.Unmarshal([]byte(out), &createRes); err != nil {
		t.Fatalf("create invalid json: %v\n%s", err, out)
	}
	if createRes.Reused || createRes.Sandbox.ID == "" || createRes.Sandbox.Phase != "running" {
		t.Fatalf("unexpected create result: %#v", createRes)
	}
	sbID := createRes.Sandbox.ID

	// idempotent reuse
	code, out, errOut = runCLI(t, h, "create", repoDir, "--name", "sb-one", "--commit", commit, "--json")
	if code != domain.ExitOK {
		t.Fatalf("create reuse exit=%d stderr=%s", code, errOut)
	}
	if err := json.Unmarshal([]byte(out), &createRes); err != nil || !createRes.Reused || createRes.Sandbox.ID != sbID {
		t.Fatalf("expected reused=true id=%s, got %#v (err=%v)", sbID, createRes, err)
	}

	// name collision with different repo
	code, _, _ = runCLI(t, h, "create", otherRepo, "--name", "sb-one", "--json")
	if code == domain.ExitOK {
		t.Fatalf("expected collision error, got 0")
	}

	// list & ls
	for _, cmdName := range []string{"list", "ls"} {
		code, out, errOut = runCLI(t, h, cmdName, "--json")
		if code != domain.ExitOK || !strings.Contains(out, sbID) {
			t.Fatalf("%s exit=%d out=%s stderr=%s", cmdName, code, out, errOut)
		}
	}

	// inspect --format yaml
	code, out, errOut = runCLI(t, h, "inspect", sbID, "--format", "yaml")
	if code != domain.ExitOK || !strings.Contains(out, "id: \""+sbID+"\"") {
		t.Fatalf("inspect yaml exit=%d out=%s stderr=%s", code, out, errOut)
	}

	// exec preserving exit codes 0, 42, 127
	h.SetExecExitCode("exit42", 42)
	h.SetExecExitCode("missing", domain.ExitCommandNotFound)
	if code, _, _ = runCLI(t, h, "exec", sbID, "--", "exit42"); code != 42 {
		t.Fatalf("exec exit42 = %d, want 42", code)
	}
	if code, _, _ = runCLI(t, h, "exec", sbID, "--", "missing"); code != domain.ExitCommandNotFound {
		t.Fatalf("exec missing = %d, want %d", code, domain.ExitCommandNotFound)
	}
	if code, _, _ = runCLI(t, h, "shell", sbID); code != domain.ExitUsage {
		t.Fatalf("shell without a terminal = %d, want %d", code, domain.ExitUsage)
	}
	h.SetExecExitCode("exit42", -1)
	h.SetExecExitCode("missing", -1)

	// logs
	h.SetLogs(createRes.Sandbox.ContainerID, "line-1", "line-2", "line-3")
	code, out, errOut = runCLI(t, h, "logs", sbID, "--tail", "2")
	if code != domain.ExitOK || strings.Contains(out, "line-1") || !strings.Contains(out, "line-3") {
		t.Fatalf("logs tail=2 exit=%d out=%q stderr=%s", code, out, errOut)
	}

	// reset requires --force under --no-input
	if code, _, _ = runCLI(t, h, "reset", sbID, "--no-input"); code != domain.ExitApprovalRequired {
		t.Fatalf("reset --no-input exit=%d, want %d", code, domain.ExitApprovalRequired)
	}
	if code, _, errOut = runCLI(t, h, "reset", sbID, "--no-input", "--force", "--json"); code != domain.ExitOK {
		t.Fatalf("reset --force exit=%d stderr=%s", code, errOut)
	}

	// stop -> exec returns 125 -> resume
	if code, _, errOut = runCLI(t, h, "stop", sbID, "--json"); code != domain.ExitOK {
		t.Fatalf("stop exit=%d stderr=%s", code, errOut)
	}
	if code, _, _ = runCLI(t, h, "exec", sbID, "--", "echo", "hi"); code != domain.ExitRuntimeExecError {
		t.Fatalf("exec on stopped sandbox = %d, want %d", code, domain.ExitRuntimeExecError)
	}

	// prune --dry-run, prune --no-input (3), remove --no-input (3)
	code, out, _ = runCLI(t, h, "prune", "--dry-run", "--json")
	if code != domain.ExitOK || !strings.Contains(out, sbID) {
		t.Fatalf("prune --dry-run exit=%d out=%s", code, out)
	}
	if code, _, _ = runCLI(t, h, "prune", "--no-input"); code != domain.ExitApprovalRequired {
		t.Fatalf("prune --no-input exit=%d, want %d", code, domain.ExitApprovalRequired)
	}
	if code, _, _ = runCLI(t, h, "remove", sbID, "--no-input"); code != domain.ExitApprovalRequired {
		t.Fatalf("remove --no-input exit=%d, want %d", code, domain.ExitApprovalRequired)
	}

	// resume then rm --force
	if code, _, errOut = runCLI(t, h, "resume", sbID, "--json"); code != domain.ExitOK {
		t.Fatalf("resume exit=%d stderr=%s", code, errOut)
	}
	if code, _, errOut = runCLI(t, h, "rm", sbID, "--no-input", "--force"); code != domain.ExitOK {
		t.Fatalf("rm --force exit=%d stderr=%s", code, errOut)
	}
}

func TestWorkspacePolicyAndScriptedRoundTrip(t *testing.T) {
	h := apptest.NewHarness(t)
	repoDir, commit := apptest.InitGitRepo(t, map[string]string{
		"README.md": "hello\n",
		"src/a.txt": "alpha\n",
	})

	// 1. create + idempotent reuse (--no-input --json)
	code, out, errOut := runCLI(t, h, "create", repoDir, "--name", "roundtrip", "--profile", "agent-only", "--commit", commit, "--no-input", "--json")
	if code != domain.ExitOK {
		t.Fatalf("create exit=%d stderr=%s", code, errOut)
	}
	var createRes struct {
		Sandbox struct {
			ID          string `json:"id"`
			ContainerID string `json:"container_id"`
		} `json:"sandbox"`
		Reused bool `json:"reused"`
	}
	if err := json.Unmarshal([]byte(out), &createRes); err != nil {
		t.Fatalf("create json: %v", err)
	}
	sbID := createRes.Sandbox.ID
	cID := createRes.Sandbox.ContainerID

	code, out, errOut = runCLI(t, h, "create", repoDir, "--name", "roundtrip", "--profile", "agent-only", "--commit", commit, "--no-input", "--json")
	if code != domain.ExitOK {
		t.Fatalf("create reuse exit=%d stderr=%s", code, errOut)
	}
	if err := json.Unmarshal([]byte(out), &createRes); err != nil || !createRes.Reused {
		t.Fatalf("expected reused=true, got %s", out)
	}

	// 2. policy inspect + policy narrow
	code, out, errOut = runCLI(t, h, "policy", "inspect", sbID, "--json")
	if code != domain.ExitOK || !strings.Contains(out, `"profile": "agent-only"`) {
		t.Fatalf("policy inspect exit=%d out=%s stderr=%s", code, out, errOut)
	}
	code, _, errOut = runCLI(t, h, "policy", "narrow", sbID, "--block", "evil.example.com")
	if code != domain.ExitOK {
		t.Fatalf("policy narrow exit=%d stderr=%s", code, errOut)
	}
	if len(h.Proxy.Narrowed[sbID]) != 1 || h.Proxy.Narrowed[sbID][0] != "evil.example.com" {
		t.Fatalf("expected narrowed host recorded, got %#v", h.Proxy.Narrowed[sbID])
	}

	// 3. cp copy-in, copy-out, invalid args, traversal rejection
	hostSrcDir := t.TempDir()
	hostFile := filepath.Join(hostSrcDir, "note.txt")
	if err := os.WriteFile(hostFile, []byte("from-host\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if code, _, errOut = runCLI(t, h, "cp", hostFile, sbID+":/workspace", "--json"); code != domain.ExitOK {
		t.Fatalf("cp in exit=%d stderr=%s", code, errOut)
	}
	outDir := t.TempDir()
	if code, _, errOut = runCLI(t, h, "cp", sbID+":note.txt", outDir, "--json"); code != domain.ExitOK {
		t.Fatalf("cp out exit=%d stderr=%s", code, errOut)
	}
	gotCopy, err := os.ReadFile(filepath.Join(outDir, "note.txt"))
	if err != nil || string(gotCopy) != "from-host\n" {
		t.Fatalf("copied-out content = %q (err=%v)", gotCopy, err)
	}
	// Invalid cp args -> ExitUsage (2)
	if code, _, _ = runCLI(t, h, "cp", hostFile, outDir); code != domain.ExitUsage {
		t.Fatalf("cp two host paths = %d, want %d", code, domain.ExitUsage)
	}
	if code, _, _ = runCLI(t, h, "cp", sbID+":a", sbID+":b"); code != domain.ExitUsage {
		t.Fatalf("cp two sandbox paths = %d, want %d", code, domain.ExitUsage)
	}
	// Traversal -> ExitPolicyDenied (4)
	if code, _, _ = runCLI(t, h, "cp", sbID+":../secret", outDir); code != domain.ExitPolicyDenied {
		t.Fatalf("cp traversal = %d, want %d", code, domain.ExitPolicyDenied)
	}

	// 4. simulate guest edit -> diff -> export (--no-input overwrite check -> --overwrite)
	h.GuestFile(t, cID, "README.md", "hello from sandbox\n")
	code, out, errOut = runCLI(t, h, "diff", sbID, "--json")
	if code != domain.ExitOK || !strings.Contains(out, "README.md") {
		t.Fatalf("diff exit=%d out=%s stderr=%s", code, out, errOut)
	}

	exportDest := t.TempDir()
	if err := os.WriteFile(filepath.Join(exportDest, "README.md"), []byte("existing\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if code, _, _ = runCLI(t, h, "export", sbID, "--dest", exportDest, "--path", "README.md", "--no-input"); code != domain.ExitApprovalRequired {
		t.Fatalf("export without --overwrite = %d, want %d", code, domain.ExitApprovalRequired)
	}
	if code, _, errOut = runCLI(t, h, "export", sbID, "--dest", exportDest, "--path", "README.md", "--overwrite", "--no-input", "--json"); code != domain.ExitOK {
		t.Fatalf("export --overwrite exit=%d stderr=%s", code, errOut)
	}
	exportedData, err := os.ReadFile(filepath.Join(exportDest, "README.md"))
	if err != nil || string(exportedData) != "hello from sandbox\n" {
		t.Fatalf("exported README.md = %q (err=%v)", exportedData, err)
	}

	// 5. inspect -> stop -> remove --force (host repo untouched)
	if code, _, errOut = runCLI(t, h, "inspect", sbID, "--no-input", "--json"); code != domain.ExitOK {
		t.Fatalf("inspect exit=%d stderr=%s", code, errOut)
	}
	if code, _, errOut = runCLI(t, h, "stop", sbID, "--no-input", "--json"); code != domain.ExitOK {
		t.Fatalf("stop exit=%d stderr=%s", code, errOut)
	}
	if code, _, errOut = runCLI(t, h, "remove", sbID, "--force", "--no-input", "--json"); code != domain.ExitOK {
		t.Fatalf("remove exit=%d stderr=%s", code, errOut)
	}
	origRepoData, err := os.ReadFile(filepath.Join(repoDir, "README.md"))
	if err != nil || string(origRepoData) != "hello\n" {
		t.Fatalf("host repo was modified: %q (err=%v)", origRepoData, err)
	}
}
