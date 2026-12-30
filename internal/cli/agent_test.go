package cli

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/RabbITCybErSeC/beetle-box/internal/app"
	"github.com/RabbITCybErSeC/beetle-box/internal/app/apptest"
	"github.com/RabbITCybErSeC/beetle-box/internal/domain"
)

const guestHelperPath = "/run/beetle/beetle-guest"

type fakeAgentCall struct {
	command []string
	tty     bool
}

type fakeAgentGuest struct {
	mu              sync.Mutex
	sessions        map[string]string
	calls           []fakeAgentCall
	preflightAgents []string
	superviseCalls  int
	attachCalls     int
	attachOutput    string
	immediateExit   *int
}

// newFakeAgentGuest installs a guest exec handler without importing
// internal/runtime, which internal/cli tests are not allowed to depend on.
func newFakeAgentGuest(t *testing.T, h *apptest.Harness) *fakeAgentGuest {
	t.Helper()
	guest := &fakeAgentGuest{sessions: make(map[string]string)}
	setHandler := reflect.ValueOf(h.Runtime).MethodByName("SetExecHandler")
	handlerType := setHandler.Type().In(0)
	handler := reflect.MakeFunc(handlerType, func(args []reflect.Value) []reflect.Value {
		request := args[2]
		command := reflectedCommand(request)
		stdout := reflectedWriter(request, "Stdout")
		stderr := reflectedWriter(request, "Stderr")
		code := guest.handle(args[1].String(), command, request.FieldByName("TTY").Bool(), stdout, stderr)
		return []reflect.Value{reflect.ValueOf(code), reflect.Zero(handlerType.Out(1))}
	})
	setHandler.Call([]reflect.Value{handler})
	return guest
}

func reflectedCommand(request reflect.Value) []string {
	field := request.FieldByName("Command")
	command := make([]string, field.Len())
	for i := range command {
		command[i] = field.Index(i).String()
	}
	return command
}

func reflectedWriter(request reflect.Value, fieldName string) io.Writer {
	field := request.FieldByName(fieldName)
	if !field.IsValid() || field.IsNil() {
		return nil
	}
	writer, _ := field.Interface().(io.Writer)
	return writer
}

func (guest *fakeAgentGuest) handle(containerID string, command []string, tty bool, stdout, stderr io.Writer) int {
	guest.mu.Lock()
	defer guest.mu.Unlock()
	guest.calls = append(guest.calls, fakeAgentCall{command: slices.Clone(command), tty: tty})
	if len(command) == 0 {
		return 0
	}
	if command[0] == "test" && len(command) >= 3 && command[1] == "-x" && command[2] == guestHelperPath {
		return 0
	}
	if command[0] == guestHelperPath && len(command) >= 2 {
		switch command[1] {
		case "preflight":
			guest.preflightAgents = append(guest.preflightAgents, guestFlagValue(command[2:], "--agent"))
			writeAgentOutput(stdout, "preflight: ok\n")
			return 0
		case "supervise":
			guest.superviseCalls++
			guest.sessions[containerID] = guestFlagValue(command[2:], "--session-sock")
			return 0
		case "attach":
			guest.attachCalls++
			sock := guestFlagValue(command[2:], "--session-sock")
			if guest.sessions[containerID] == "" || guest.sessions[containerID] != sock {
				return 1
			}
			writeAgentOutput(stdout, guest.attachOutput)
			return 0
		default:
			return 0
		}
	}
	if command[0] == "/bin/sh" && len(command) >= 3 && strings.Contains(command[2], "echo RUNNING") {
		if guest.sessions[containerID] != "" {
			if guest.immediateExit != nil {
				writeAgentOutput(stdout, fmt.Sprintf(`{"pid":1,"exit_code":%d}`+"\n", *guest.immediateExit))
			} else {
				writeAgentOutput(stdout, "RUNNING\n")
			}
		} else {
			writeAgentOutput(stdout, "GONE\n")
		}
		return 0
	}
	return 0
}

func (guest *fakeAgentGuest) counts() (supervise, attach int) {
	guest.mu.Lock()
	defer guest.mu.Unlock()
	return guest.superviseCalls, guest.attachCalls
}

func (guest *fakeAgentGuest) preflights() []string {
	guest.mu.Lock()
	defer guest.mu.Unlock()
	return slices.Clone(guest.preflightAgents)
}

func (guest *fakeAgentGuest) lastCallMatching(subcommand string) []string {
	guest.mu.Lock()
	defer guest.mu.Unlock()
	for i := len(guest.calls) - 1; i >= 0; i-- {
		command := guest.calls[i].command
		if len(command) > 1 && command[1] == subcommand {
			return slices.Clone(command)
		}
	}
	return nil
}

func (guest *fakeAgentGuest) lastTTYCallMatching(subcommand string) bool {
	guest.mu.Lock()
	defer guest.mu.Unlock()
	for i := len(guest.calls) - 1; i >= 0; i-- {
		command := guest.calls[i].command
		if len(command) > 1 && command[1] == subcommand {
			return guest.calls[i].tty
		}
	}
	return false
}

func guestFlagValue(args []string, name string) string {
	for i := 0; i+1 < len(args); i++ {
		if args[i] == name {
			return args[i+1]
		}
	}
	return ""
}

func writeAgentOutput(writer io.Writer, text string) {
	if writer == nil || text == "" {
		return
	}
	_, _ = io.WriteString(writer, text)
}

func runAgentCLI(t *testing.T, h *apptest.Harness, args ...string) (int, string, string) {
	t.Helper()
	var stdout, stderr bytes.Buffer
	code := Execute(Options{Services: h.Services, In: strings.NewReader(""), Out: &stdout, ErrOut: &stderr}, args)
	return code, stdout.String(), stderr.String()
}

func runAgentCLIOnTerminal(t *testing.T, h *apptest.Harness, args ...string) (int, string, string) {
	t.Helper()
	previous := isTerminal
	isTerminal = func(uintptr) bool { return true }
	defer func() { isTerminal = previous }()

	input, err := os.Open(os.DevNull)
	if err != nil {
		t.Fatal(err)
	}
	defer input.Close()
	output, err := os.CreateTemp(t.TempDir(), "stdout")
	if err != nil {
		t.Fatal(err)
	}
	defer output.Close()

	var stderr bytes.Buffer
	code := Execute(Options{Services: h.Services, In: input, Out: output, ErrOut: &stderr}, args)
	data, err := os.ReadFile(output.Name())
	if err != nil {
		t.Fatal(err)
	}
	return code, string(data), stderr.String()
}

func createAgentTestSandbox(t *testing.T, h *apptest.Harness, extraArgs ...string) (app.CreateSandboxResult, string, string) {
	t.Helper()
	repo, _ := apptest.InitGitRepo(t, map[string]string{"README.md": "agent fixture\n"})
	args := append([]string{"create", repo, "--json"}, extraArgs...)
	code, output, stderr := runAgentCLI(t, h, args...)
	if code != domain.ExitOK {
		t.Fatalf("create %v exit=%d stderr=%s", extraArgs, code, stderr)
	}
	var result app.CreateSandboxResult
	if err := json.Unmarshal([]byte(output), &result); err != nil {
		t.Fatalf("create json: %v\n%s", err, output)
	}
	return result, output, stderr
}

func containsCollapsedLine(output, want string) bool {
	for _, line := range strings.Split(output, "\n") {
		if strings.Join(strings.Fields(line), " ") == want {
			return true
		}
	}
	return false
}

func TestAgentListFormats(t *testing.T) {
	h := apptest.NewHarness(t)

	code, output, stderr := runAgentCLI(t, h, "agent", "ls")
	if code != domain.ExitOK {
		t.Fatalf("agent ls exit=%d stderr=%s", code, stderr)
	}
	if !containsCollapsedLine(output, "ID NAME BINARY PROVIDERS") {
		t.Fatalf("agent ls table header missing:\n%s", output)
	}
	for _, want := range []string{
		"claude Claude Code claude anthropic",
		"codex OpenAI Codex codex openai",
		"gemini Gemini CLI gemini gemini",
		"droid Factory Droid droid factory, anthropic, openai",
		"opencode OpenCode opencode anthropic, openai, gemini",
	} {
		if !containsCollapsedLine(output, want) {
			t.Fatalf("agent ls table missing %q:\n%s", want, output)
		}
	}

	code, output, stderr = runAgentCLI(t, h, "agent", "ls", "--json")
	if code != domain.ExitOK {
		t.Fatalf("agent ls --json exit=%d stderr=%s", code, stderr)
	}
	var agents []app.AgentSpec
	if err := json.Unmarshal([]byte(output), &agents); err != nil {
		t.Fatalf("agent ls json: %v\n%s", err, output)
	}
	if len(agents) != 5 || agents[0].ID != "claude" || agents[0].Name != "Claude Code" ||
		agents[0].Binary != "claude" || !slices.Equal(agents[0].Providers, []string{"anthropic"}) {
		t.Fatalf("unexpected agent json: %+v", agents)
	}

	code, output, stderr = runAgentCLI(t, h, "agent", "ls", "--format", "yaml")
	if code != domain.ExitOK {
		t.Fatalf("agent ls --format yaml exit=%d stderr=%s", code, stderr)
	}
	for _, want := range []string{`id: "claude"`, `name: "Claude Code"`, `binary: "claude"`, `- "anthropic"`} {
		if !strings.Contains(output, want) {
			t.Fatalf("agent ls yaml missing %q:\n%s", want, output)
		}
	}
}

func TestRunDetachedOutputFormatsAndNoTTY(t *testing.T) {
	t.Run("table", func(t *testing.T) {
		h := apptest.NewHarness(t)
		created, _, _ := createAgentTestSandbox(t, h, "--agent", "claude")
		guest := newFakeAgentGuest(t, h)

		code, output, stderr := runAgentCLI(t, h, "run", created.Sandbox.ID, "--detach")
		if code != domain.ExitOK {
			t.Fatalf("run --detach exit=%d stderr=%s", code, stderr)
		}
		for _, want := range []string{"SANDBOX:", "AGENT:", "claude", "SESSION:", "PHASE:", "running"} {
			if !strings.Contains(output, want) {
				t.Fatalf("run --detach table missing %q:\n%s", want, output)
			}
		}
		if supervise, attach := guest.counts(); supervise != 1 || attach != 0 {
			t.Fatalf("guest calls supervise=%d attach=%d, want 1/0", supervise, attach)
		}
	})

	t.Run("json", func(t *testing.T) {
		h := apptest.NewHarness(t)
		created, _, _ := createAgentTestSandbox(t, h, "--agent", "claude")
		newFakeAgentGuest(t, h)

		code, output, stderr := runAgentCLI(t, h, "run", created.Sandbox.ID, "--detach", "--json")
		if code != domain.ExitOK {
			t.Fatalf("run --detach --json exit=%d stderr=%s", code, stderr)
		}
		var view app.AgentSessionView
		if err := json.Unmarshal([]byte(output), &view); err != nil {
			t.Fatalf("run json: %v\n%s", err, output)
		}
		if view.SandboxID != created.Sandbox.ID || view.Agent != "claude" ||
			!strings.HasPrefix(view.SessionID, "ag-") || view.SessionPhase != "running" {
			t.Fatalf("unexpected session view: %+v", view)
		}
	})

	t.Run("yaml", func(t *testing.T) {
		h := apptest.NewHarness(t)
		created, _, _ := createAgentTestSandbox(t, h, "--agent", "claude")
		newFakeAgentGuest(t, h)

		code, output, stderr := runAgentCLI(t, h, "run", created.Sandbox.ID, "--detach", "--format", "yaml")
		if code != domain.ExitOK {
			t.Fatalf("run --detach yaml exit=%d stderr=%s", code, stderr)
		}
		if !strings.Contains(output, "sandbox_id:") || !strings.Contains(output, `agent: "claude"`) ||
			!strings.Contains(output, `session_phase: "running"`) {
			t.Fatalf("unexpected run yaml:\n%s", output)
		}
	})

	t.Run("no-input starts detached", func(t *testing.T) {
		h := apptest.NewHarness(t)
		created, _, _ := createAgentTestSandbox(t, h, "--agent", "claude")
		guest := newFakeAgentGuest(t, h)

		code, output, stderr := runAgentCLI(t, h, "run", created.Sandbox.ID, "--no-input")
		if code != domain.ExitOK {
			t.Fatalf("run --no-input exit=%d stderr=%s", code, stderr)
		}
		if !strings.Contains(output, "SESSION:") || !strings.Contains(output, "running") {
			t.Fatalf("run --no-input did not print session metadata:\n%s", output)
		}
		if supervise, attach := guest.counts(); supervise != 1 || attach != 0 {
			t.Fatalf("guest calls supervise=%d attach=%d, want 1/0", supervise, attach)
		}
	})

	t.Run("non-tty attached run fails closed", func(t *testing.T) {
		h := apptest.NewHarness(t)
		created, _, _ := createAgentTestSandbox(t, h, "--agent", "claude")
		guest := newFakeAgentGuest(t, h)

		code, _, stderr := runAgentCLI(t, h, "run", created.Sandbox.ID)
		if code != domain.ExitUsage || !strings.Contains(strings.ToLower(stderr), "terminal") {
			t.Fatalf("run non-tty exit=%d stderr=%s, want usage terminal error", code, stderr)
		}
		if supervise, attach := guest.counts(); supervise != 0 || attach != 0 {
			t.Fatalf("non-tty run started session: supervise=%d attach=%d", supervise, attach)
		}
	})
}

func TestRunInteractiveStartsAndAttaches(t *testing.T) {
	h := apptest.NewHarness(t)
	created, _, _ := createAgentTestSandbox(t, h, "--agent", "claude")
	guest := newFakeAgentGuest(t, h)
	guest.attachOutput = "attached session output\n"

	code, output, stderr := runAgentCLIOnTerminal(t, h, "run", created.Sandbox.ID)
	if code != domain.ExitOK {
		t.Fatalf("interactive run exit=%d stderr=%s", code, stderr)
	}
	if output != "attached session output\n" {
		t.Fatalf("interactive run output = %q", output)
	}
	if supervise, attach := guest.counts(); supervise != 1 || attach != 1 {
		t.Fatalf("guest calls supervise=%d attach=%d, want 1/1", supervise, attach)
	}
	attachCommand := guest.lastCallMatching("attach")
	if len(attachCommand) < 4 || attachCommand[0] != guestHelperPath || attachCommand[1] != "attach" {
		t.Fatalf("attach command = %v", attachCommand)
	}
	if !guest.lastTTYCallMatching("attach") {
		t.Fatal("attach Exec request did not request a TTY")
	}

	// Fast-exiting sessions must report exit status instead of failing with AGENT_SESSION_EXITED.
	for _, wantExit := range []int{0, 7} {
		h := apptest.NewHarness(t)
		created, _, _ := createAgentTestSandbox(t, h, "--agent", "claude")
		guest := newFakeAgentGuest(t, h)
		exitCode := wantExit
		guest.immediateExit = &exitCode

		code, output, stderr := runAgentCLIOnTerminal(t, h, "run", created.Sandbox.ID)
		if code != wantExit {
			t.Fatalf("fast-exit interactive run exit=%d, want %d (stderr=%s)", code, wantExit, stderr)
		}
		if strings.Contains(stderr, "AGENT_SESSION_EXITED") {
			t.Fatalf("fast-exit interactive run failed with AGENT_SESSION_EXITED: %s", stderr)
		}
		if !strings.Contains(output, "exited") {
			t.Fatalf("fast-exit interactive run output = %q, want session summary", output)
		}
		if _, attach := guest.counts(); attach != 0 {
			t.Fatalf("fast-exit interactive run still called attach %d times", attach)
		}
	}
}

func TestRunAgentFallbackCustomCommandAndArgs(t *testing.T) {
	t.Run("saved agent fallback", func(t *testing.T) {
		h := apptest.NewHarness(t)
		created, _, _ := createAgentTestSandbox(t, h, "--agent", "codex")
		guest := newFakeAgentGuest(t, h)

		code, output, stderr := runAgentCLI(t, h, "run", created.Sandbox.ID, "--detach", "--json")
		if code != domain.ExitOK {
			t.Fatalf("fallback run exit=%d stderr=%s", code, stderr)
		}
		var view app.AgentSessionView
		if err := json.Unmarshal([]byte(output), &view); err != nil || view.Agent != "codex" {
			t.Fatalf("fallback run json = %s (%v)", output, err)
		}
		if got := guest.preflights(); !slices.Equal(got, []string{"codex"}) {
			t.Fatalf("fallback preflight agents = %v, want [codex]", got)
		}
		superviseCommand := guest.lastCallMatching("supervise")
		if superviseCommand == nil || !slices.Equal(superviseCommand[len(superviseCommand)-1:], []string{"codex"}) {
			t.Fatalf("fallback supervise command = %v, want trailing codex", superviseCommand)
		}
	})

	t.Run("no saved agent fails usage listing agents", func(t *testing.T) {
		h := apptest.NewHarness(t)
		created, _, _ := createAgentTestSandbox(t, h)
		guest := newFakeAgentGuest(t, h)

		code, _, stderr := runAgentCLI(t, h, "run", created.Sandbox.ID, "--detach")
		if code != domain.ExitUsage || !strings.Contains(stderr, "INVALID_USAGE") {
			t.Fatalf("run without agent exit=%d stderr=%s, want INVALID_USAGE", code, stderr)
		}
		for _, agentID := range []string{"claude", "codex", "gemini", "droid", "opencode"} {
			if !strings.Contains(stderr, agentID) {
				t.Fatalf("run without agent error did not list %q: %s", agentID, stderr)
			}
		}
		if supervise, _ := guest.counts(); supervise != 0 {
			t.Fatalf("run without agent started %d sessions", supervise)
		}
	})

	t.Run("preset extra args", func(t *testing.T) {
		h := apptest.NewHarness(t)
		created, _, _ := createAgentTestSandbox(t, h, "--agent", "claude")
		guest := newFakeAgentGuest(t, h)

		code, _, stderr := runAgentCLI(t, h, "run", created.Sandbox.ID, "--agent", "claude", "--detach", "--", "--model", "opus")
		if code != domain.ExitOK {
			t.Fatalf("preset args run exit=%d stderr=%s", code, stderr)
		}
		superviseCommand := guest.lastCallMatching("supervise")
		wantTail := []string{"claude", "--model", "opus"}
		if len(superviseCommand) < len(wantTail) || !slices.Equal(superviseCommand[len(superviseCommand)-len(wantTail):], wantTail) {
			t.Fatalf("preset supervise command = %v, want trailing %v", superviseCommand, wantTail)
		}
	})

	t.Run("custom command", func(t *testing.T) {
		h := apptest.NewHarness(t)
		created, _, _ := createAgentTestSandbox(t, h, "--agent", "claude")
		guest := newFakeAgentGuest(t, h)

		code, output, stderr := runAgentCLI(t, h, "run", created.Sandbox.ID, "--agent", "custom", "--detach", "--json", "--", "/usr/bin/my-agent", "--flag", "value")
		if code != domain.ExitOK {
			t.Fatalf("custom run exit=%d stderr=%s", code, stderr)
		}
		var view app.AgentSessionView
		if err := json.Unmarshal([]byte(output), &view); err != nil || view.Agent != "custom" {
			t.Fatalf("custom run json = %s (%v)", output, err)
		}
		if got := guest.preflights(); !slices.Equal(got, []string{"/usr/bin/my-agent"}) {
			t.Fatalf("custom preflight agents = %v", got)
		}
		superviseCommand := guest.lastCallMatching("supervise")
		wantTail := []string{"/usr/bin/my-agent", "--flag", "value"}
		if len(superviseCommand) < len(wantTail) || !slices.Equal(superviseCommand[len(superviseCommand)-len(wantTail):], wantTail) {
			t.Fatalf("custom supervise command = %v, want trailing %v", superviseCommand, wantTail)
		}
	})
}

func TestRunErrorRendering(t *testing.T) {
	h := apptest.NewHarness(t)
	created, _, _ := createAgentTestSandbox(t, h, "--agent", "claude")
	newFakeAgentGuest(t, h)

	code, output, stderr := runAgentCLI(t, h, "run", created.Sandbox.ID, "--agent", "bogus", "--detach", "--json")
	if code != domain.ExitUsage || strings.TrimSpace(output) != "" {
		t.Fatalf("run bogus agent exit=%d output=%q stderr=%s", code, output, stderr)
	}
	var envelope struct {
		Code     string `json:"code"`
		Message  string `json:"message"`
		ExitCode int    `json:"exit_code"`
	}
	if err := json.Unmarshal([]byte(stderr), &envelope); err != nil {
		t.Fatalf("run bogus agent error is not JSON: %v\n%s", err, stderr)
	}
	if envelope.Code != "INVALID_AGENT" || envelope.ExitCode != domain.ExitUsage ||
		!strings.Contains(envelope.Message, "available agents") {
		t.Fatalf("unexpected error envelope: %+v", envelope)
	}
}

func TestAttachRequiresTTYAndRendersErrors(t *testing.T) {
	h := apptest.NewHarness(t)
	created, _, _ := createAgentTestSandbox(t, h, "--agent", "claude")
	guest := newFakeAgentGuest(t, h)

	code, _, stderr := runAgentCLI(t, h, "attach", created.Sandbox.ID)
	if code != domain.ExitUsage || !strings.Contains(stderr, "beetle attach requires an interactive terminal") {
		t.Fatalf("attach non-tty exit=%d stderr=%s", code, stderr)
	}
	code, _, stderr = runAgentCLIOnTerminal(t, h, "attach", created.Sandbox.ID, "--no-input")
	if code != domain.ExitUsage || !strings.Contains(stderr, "beetle attach requires an interactive terminal") {
		t.Fatalf("attach --no-input exit=%d stderr=%s", code, stderr)
	}
	code, _, stderr = runAgentCLI(t, h, "attach", created.Sandbox.ID, "--json")
	if code != domain.ExitUsage {
		t.Fatalf("attach non-tty --json exit=%d stderr=%s", code, stderr)
	}
	var envelope struct {
		Code     string `json:"code"`
		ExitCode int    `json:"exit_code"`
	}
	if err := json.Unmarshal([]byte(stderr), &envelope); err != nil ||
		envelope.Code != "INVALID_USAGE" || envelope.ExitCode != domain.ExitUsage {
		t.Fatalf("attach error envelope = %s (%v)", stderr, err)
	}

	code, _, stderr = runAgentCLIOnTerminal(t, h, "attach", created.Sandbox.ID)
	if code != domain.ExitError || !strings.Contains(stderr, "AGENT_SESSION_NOT_FOUND") ||
		!strings.Contains(stderr, "Next step:") {
		t.Fatalf("attach without session exit=%d stderr=%s", code, stderr)
	}
	if _, attach := guest.counts(); attach != 0 {
		t.Fatalf("attach without session invoked guest attach %d times", attach)
	}
}

func TestAttachOnTTYReattachesToSession(t *testing.T) {
	h := apptest.NewHarness(t)
	created, _, _ := createAgentTestSandbox(t, h, "--agent", "claude")
	guest := newFakeAgentGuest(t, h)
	guest.attachOutput = "reattached scrollback\n"

	code, _, stderr := runAgentCLI(t, h, "run", created.Sandbox.ID, "--detach", "--json")
	if code != domain.ExitOK {
		t.Fatalf("start session exit=%d stderr=%s", code, stderr)
	}
	code, output, stderr := runAgentCLIOnTerminal(t, h, "attach", created.Sandbox.ID)
	if code != domain.ExitOK {
		t.Fatalf("attach exit=%d stderr=%s", code, stderr)
	}
	if output != "reattached scrollback\n" {
		t.Fatalf("attach output = %q", output)
	}
	if _, attach := guest.counts(); attach != 1 {
		t.Fatalf("attach calls = %d, want 1", attach)
	}
	if !guest.lastTTYCallMatching("attach") {
		t.Fatal("reattach Exec request did not request a TTY")
	}
}

func TestCreateAgentStoresPresetAndWarnsOnCredentialMismatch(t *testing.T) {
	t.Run("matching credential", func(t *testing.T) {
		h := apptest.NewHarness(t)
		if err := h.Services.Credentials.Set(t.Context(), "work-claude", "anthropic", domain.NewSecret("dummy-anthropic")); err != nil {
			t.Fatal(err)
		}
		result, _, stderr := createAgentTestSandbox(t, h, "--agent", "claude", "--profile", "agent-only", "--credential", "work-claude")
		if result.Sandbox.Agent != "claude" || len(result.Sandbox.Credentials) != 1 || result.Sandbox.Credentials[0] != "work-claude" {
			t.Fatalf("created sandbox = %+v", result.Sandbox)
		}
		if strings.Contains(stderr, "Warning") {
			t.Fatalf("matching credential emitted warning: %s", stderr)
		}
	})

	t.Run("mismatched credential keeps JSON clean and warns", func(t *testing.T) {
		h := apptest.NewHarness(t)
		if err := h.Services.Credentials.Set(t.Context(), "work-openai", "openai", domain.NewSecret("dummy-openai")); err != nil {
			t.Fatal(err)
		}
		result, output, stderr := createAgentTestSandbox(t, h, "--agent", "claude", "--profile", "agent-only", "--credential", "work-openai")
		if result.Sandbox.Agent != "claude" {
			t.Fatalf("created sandbox agent = %q, want claude", result.Sandbox.Agent)
		}
		if !json.Valid([]byte(output)) {
			t.Fatalf("create --json output became invalid with warning: %s", output)
		}
		for _, want := range []string{"Warning", "claude", "anthropic", "openai"} {
			if !strings.Contains(stderr, want) {
				t.Fatalf("mismatch warning missing %q: %s", want, stderr)
			}
		}
	})

	t.Run("no credentials warns", func(t *testing.T) {
		h := apptest.NewHarness(t)
		_, _, stderr := createAgentTestSandbox(t, h, "--agent", "droid")
		if !strings.Contains(stderr, "Warning") || !strings.Contains(stderr, "droid") {
			t.Fatalf("expected no-credential warning, got %q", stderr)
		}
	})

	t.Run("quiet suppresses warning and output", func(t *testing.T) {
		h := apptest.NewHarness(t)
		repo, _ := apptest.InitGitRepo(t, map[string]string{"README.md": "quiet\n"})
		code, output, stderr := runAgentCLI(t, h, "create", repo, "--agent", "claude", "--quiet")
		if code != domain.ExitOK {
			t.Fatalf("create --quiet exit=%d stderr=%s", code, stderr)
		}
		if output != "" || stderr != "" {
			t.Fatalf("create --quiet wrote output=%q stderr=%q", output, stderr)
		}
	})

	t.Run("invalid agent fails usage", func(t *testing.T) {
		h := apptest.NewHarness(t)
		repo, _ := apptest.InitGitRepo(t, map[string]string{"README.md": "invalid\n"})
		code, _, stderr := runAgentCLI(t, h, "create", repo, "--agent", "bogus", "--json")
		if code != domain.ExitUsage || !strings.Contains(stderr, "INVALID_AGENT") {
			t.Fatalf("create invalid agent exit=%d stderr=%s", code, stderr)
		}
	})
}

func TestListAndInspectShowAgentAndSession(t *testing.T) {
	h := apptest.NewHarness(t)
	created, _, _ := createAgentTestSandbox(t, h, "--agent", "claude")
	newFakeAgentGuest(t, h)
	code, runOutput, stderr := runAgentCLI(t, h, "run", created.Sandbox.ID, "--detach", "--json")
	if code != domain.ExitOK {
		t.Fatalf("run --detach exit=%d stderr=%s", code, stderr)
	}
	var session app.AgentSessionView
	if err := json.Unmarshal([]byte(runOutput), &session); err != nil {
		t.Fatal(err)
	}

	code, listOutput, stderr := runAgentCLI(t, h, "list")
	if code != domain.ExitOK {
		t.Fatalf("list exit=%d stderr=%s", code, stderr)
	}
	if !containsCollapsedLine(listOutput, "ID NAME PROFILE PHASE IMAGE AGENT SESSION WARNINGS") {
		t.Fatalf("list header missing agent/session columns:\n%s", listOutput)
	}
	foundRow := false
	for _, line := range strings.Split(listOutput, "\n") {
		if strings.Contains(line, created.Sandbox.ID) {
			foundRow = true
			fields := strings.Fields(line)
			if !slices.Contains(fields, "claude") || !slices.Contains(fields, "running") ||
				!slices.Contains(fields, session.SessionID) {
				t.Fatalf("list row missing agent/session details: %q", line)
			}
		}
	}
	if !foundRow {
		t.Fatalf("list did not include sandbox %s:\n%s", created.Sandbox.ID, listOutput)
	}

	code, listJSON, stderr := runAgentCLI(t, h, "list", "--json")
	if code != domain.ExitOK {
		t.Fatalf("list --json exit=%d stderr=%s", code, stderr)
	}
	var views []app.SandboxView
	if err := json.Unmarshal([]byte(listJSON), &views); err != nil || len(views) != 1 {
		t.Fatalf("list json = %s (%v)", listJSON, err)
	}
	if views[0].Agent != "claude" || views[0].SessionPhase != "running" || views[0].SessionID != session.SessionID {
		t.Fatalf("list json fields = %+v", views[0])
	}

	code, inspectOutput, stderr := runAgentCLI(t, h, "inspect", created.Sandbox.ID)
	if code != domain.ExitOK {
		t.Fatalf("inspect exit=%d stderr=%s", code, stderr)
	}
	for _, want := range []string{"AGENT:", "claude", "SESSION:", "running", session.SessionID} {
		if !strings.Contains(inspectOutput, want) {
			t.Fatalf("inspect table missing %q:\n%s", want, inspectOutput)
		}
	}

	code, inspectJSON, stderr := runAgentCLI(t, h, "inspect", created.Sandbox.ID, "--json")
	if code != domain.ExitOK {
		t.Fatalf("inspect --json exit=%d stderr=%s", code, stderr)
	}
	var inspected app.SandboxView
	if err := json.Unmarshal([]byte(inspectJSON), &inspected); err != nil ||
		inspected.Agent != "claude" || inspected.SessionPhase != "running" || inspected.SessionID != session.SessionID {
		t.Fatalf("inspect json = %s (%v)", inspectJSON, err)
	}
}
