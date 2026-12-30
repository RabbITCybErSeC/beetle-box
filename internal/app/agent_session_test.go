package app

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/RabbITCybErSeC/beetle-box/internal/domain"
	"github.com/RabbITCybErSeC/beetle-box/internal/runtime"
	"github.com/RabbITCybErSeC/beetle-box/internal/state"
)

type fakeGuestSession struct {
	sock             string
	exitFile         string
	phase            string
	exitCode         *int
	readyAfterProbes int
}

type fakeAttachAction struct {
	kind     string // "" or "detach", "exit", "fail"
	exitCode int
	output   string
}

type fakeSessionGuest struct {
	mu                sync.Mutex
	sessions          map[string]*fakeGuestSession
	execCalls         []runtime.ExecRequest
	attachActions     []fakeAttachAction
	preflightCode     int
	preflightStderr   string
	missingHelper     bool
	readyAfterProbes  int
	superviseExitCode *int
	preflightAgents   []string
	superviseCalls    int
	attachCalls       int
	probeCalls        int
}

func newSessionGuest(t *testing.T, h *testHarness) *fakeSessionGuest {
	t.Helper()
	guest := &fakeSessionGuest{sessions: make(map[string]*fakeGuestSession)}
	h.rt.SetExecHandler(guest.handle)
	h.svcs.Agents.sessionPollInterval = time.Millisecond
	h.svcs.Agents.sessionPollTimeout = 100 * time.Millisecond
	return guest
}

func (g *fakeSessionGuest) handle(_ context.Context, containerID string, req runtime.ExecRequest) (int, error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	recorded := req
	recorded.Command = slices.Clone(req.Command)
	g.execCalls = append(g.execCalls, recorded)
	if len(req.Command) == 0 {
		return 0, nil
	}
	if req.Command[0] == "test" && len(req.Command) >= 3 && req.Command[1] == "-x" && req.Command[2] == runtime.GuestHelperPath {
		if g.missingHelper {
			return 1, nil
		}
		return 0, nil
	}
	if req.Command[0] == runtime.GuestHelperPath && len(req.Command) >= 2 {
		return g.handleGuestCommand(containerID, req)
	}
	if req.Command[0] == "/bin/sh" && len(req.Command) == 3 && strings.Contains(req.Command[2], "echo RUNNING") {
		return g.handleProbe(containerID, req)
	}
	return 0, nil
}

func (g *fakeSessionGuest) handleGuestCommand(containerID string, req runtime.ExecRequest) (int, error) {
	switch req.Command[1] {
	case "forward":
		return 0, nil
	case "preflight":
		agent := flagValue(req.Command[2:], "--agent")
		g.preflightAgents = append(g.preflightAgents, agent)
		if g.preflightCode != 0 {
			writeGuestOutput(req.Stderr, g.preflightStderr)
			return g.preflightCode, nil
		}
		writeGuestOutput(req.Stdout, "preflight: ok\n")
		return 0, nil
	case "supervise":
		g.superviseCalls++
		sock := flagValue(req.Command[2:], "--session-sock")
		exitFile := flagValue(req.Command[2:], "--exit-file")
		session := &fakeGuestSession{
			sock:             sock,
			exitFile:         exitFile,
			phase:            "running",
			readyAfterProbes: g.readyAfterProbes,
		}
		if g.superviseExitCode != nil {
			code := *g.superviseExitCode
			session.phase = "exited"
			session.exitCode = &code
			session.readyAfterProbes = 0
		}
		g.sessions[containerID] = session
		return 0, nil
	case "attach":
		g.attachCalls++
		sock := flagValue(req.Command[2:], "--session-sock")
		session := g.sessions[containerID]
		if session == nil || session.sock != sock {
			return 1, nil
		}
		action := fakeAttachAction{}
		if len(g.attachActions) > 0 {
			action = g.attachActions[0]
			g.attachActions = g.attachActions[1:]
		}
		writeGuestOutput(req.Stdout, action.output)
		switch action.kind {
		case "fail":
			return 1, nil
		case "exit":
			code := action.exitCode
			session.phase = "exited"
			session.exitCode = &code
			session.readyAfterProbes = 0
			return code, nil
		default:
			return 0, nil
		}
	default:
		return 2, nil
	}
}

func (g *fakeSessionGuest) handleProbe(containerID string, req runtime.ExecRequest) (int, error) {
	g.probeCalls++
	session := g.sessions[containerID]
	if session == nil || session.phase == "gone" {
		writeGuestOutput(req.Stdout, "GONE\n")
		return 0, nil
	}
	if session.readyAfterProbes > 0 {
		session.readyAfterProbes--
		writeGuestOutput(req.Stdout, "GONE\n")
		return 0, nil
	}
	switch session.phase {
	case "running":
		writeGuestOutput(req.Stdout, "RUNNING\n")
	case "exited":
		code := 0
		if session.exitCode != nil {
			code = *session.exitCode
		}
		writeGuestOutput(req.Stdout, fmt.Sprintf(`{"pid":123,"command":["agent"],"exit_code":%d}`+"\n", code))
	default:
		writeGuestOutput(req.Stdout, "GONE\n")
	}
	return 0, nil
}

func writeGuestOutput(writer io.Writer, text string) {
	if writer != nil && text != "" {
		_, _ = io.WriteString(writer, text)
	}
}

func flagValue(args []string, name string) string {
	for i := 0; i+1 < len(args); i++ {
		if args[i] == name {
			return args[i+1]
		}
	}
	return ""
}

func (g *fakeSessionGuest) counts() (preflight, supervise, attach, probe int) {
	g.mu.Lock()
	defer g.mu.Unlock()
	return len(g.preflightAgents), g.superviseCalls, g.attachCalls, g.probeCalls
}

func (g *fakeSessionGuest) calls() []runtime.ExecRequest {
	g.mu.Lock()
	defer g.mu.Unlock()
	return slices.Clone(g.execCalls)
}

func (g *fakeSessionGuest) markExited(containerID string, code int) {
	g.mu.Lock()
	defer g.mu.Unlock()
	session := g.sessions[containerID]
	if session == nil {
		panic("fake guest session not found")
	}
	session.phase = "exited"
	session.exitCode = &code
	session.readyAfterProbes = 0
}

func createAgentSessionBox(t *testing.T, h *testHarness, name, profile, agent string, credentials ...string) SandboxView {
	t.Helper()
	repo := filepath.Join(h.rootDir, "repo-"+name)
	initGitRepo(t, repo, map[string]string{"README.md": "session test\n"})
	result, err := h.svcs.Sandbox.Create(t.Context(), CreateSandboxRequest{
		Name: name, RepoPath: repo, Profile: profile, Agent: agent,
		ProxySocketDir: filepath.Join(h.rootDir, "socks-"+name),
		Credentials:    credentials,
	})
	if err != nil {
		t.Fatalf("Create(%s): %v", name, err)
	}
	return result.Sandbox
}

func nextStepOf(err error) string {
	var appErr *domain.AppError
	if errors.As(err, &appErr) {
		return appErr.NextStep
	}
	return ""
}

func TestStartSessionRejectsStoppedSandbox(t *testing.T) {
	ctx := t.Context()
	h := newTestHarness(t)
	guest := newSessionGuest(t, h)
	box := createAgentSessionBox(t, h, "stopped-session", "offline", "claude")
	if _, err := h.svcs.Sandbox.Stop(ctx, box.ID); err != nil {
		t.Fatal(err)
	}
	execBefore := len(h.rt.ExecCalls())
	_, err := h.svcs.Agents.StartSession(ctx, StartAgentRequest{SandboxID: box.ID, Agent: "claude"})
	if !hasErrorCode(err, "SANDBOX_NOT_RUNNING") || domain.ExitCodeOf(err) != domain.ExitError {
		t.Fatalf("StartSession(stopped) = %v, want SANDBOX_NOT_RUNNING exit 1", err)
	}
	if !strings.Contains(strings.ToLower(nextStepOf(err)), "resume") {
		t.Fatalf("SANDBOX_NOT_RUNNING NextStep = %q, want resume guidance", nextStepOf(err))
	}
	if len(h.rt.ExecCalls()) != execBefore {
		t.Fatal("StartSession on stopped sandbox executed guest commands")
	}
	if preflight, supervise, attach, _ := guest.counts(); preflight != 0 || supervise != 0 || attach != 0 {
		t.Fatalf("guest calls = preflight %d supervise %d attach %d, want 0", preflight, supervise, attach)
	}
	record, err := h.state.Get(ctx, box.ID)
	if err != nil || record.SessionID != "" {
		t.Fatalf("stopped sandbox recorded session metadata: %+v, %v", record, err)
	}
}

func TestStartSessionRequiresGuestHelper(t *testing.T) {
	t.Run("host binary unset still succeeds when mounted in guest", func(t *testing.T) {
		h := newTestHarness(t)
		newSessionGuest(t, h)
		box := createAgentSessionBox(t, h, "no-helper-host", "offline", "claude")
		h.svcs.Sandbox.guestBinaryPath = ""
		view, err := h.svcs.Agents.StartSession(t.Context(), StartAgentRequest{SandboxID: box.ID, Agent: "claude"})
		if err != nil || view.SessionPhase != "running" {
			t.Fatalf("StartSession(no host helper, mounted guest helper) = %+v, %v; want running", view, err)
		}
	})

	t.Run("guest helper absent", func(t *testing.T) {
		h := newTestHarness(t)
		guest := newSessionGuest(t, h)
		guest.missingHelper = true
		box := createAgentSessionBox(t, h, "no-helper-guest", "offline", "claude")
		_, err := h.svcs.Agents.StartSession(t.Context(), StartAgentRequest{SandboxID: box.ID, Agent: "claude"})
		if !hasErrorCode(err, "GUEST_BINARY_REQUIRED") || !strings.Contains(nextStepOf(err), "beetle-guest") {
			t.Fatalf("StartSession(guest helper missing) = %v, want GUEST_BINARY_REQUIRED", err)
		}
		if preflight, supervise, _, _ := guest.counts(); preflight != 0 || supervise != 0 {
			t.Fatalf("guest calls = preflight %d supervise %d, want 0", preflight, supervise)
		}
	})
}

func TestStartSessionMapsPreflightFailures(t *testing.T) {
	for _, tc := range []struct {
		name     string
		stderr   string
		wantCode string
	}{
		{
			name:     "agent missing",
			stderr:   "preflight: agent check failed: \"claude\" not found on PATH: exec: \"claude\": executable file not found in $PATH\n",
			wantCode: "AGENT_NOT_FOUND",
		},
		{
			name:     "ca bundle missing",
			stderr:   "preflight: ca-bundle check failed: no non-empty CA bundle found in [/etc/ssl/certs/ca-certificates.crt]\n",
			wantCode: "CA_BUNDLE_MISSING",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := t.Context()
			h := newTestHarness(t)
			guest := newSessionGuest(t, h)
			guest.preflightCode = 1
			guest.preflightStderr = tc.stderr
			box := createAgentSessionBox(t, h, "preflight-"+strings.ReplaceAll(tc.name, " ", "-"), "offline", "claude")

			_, err := h.svcs.Agents.StartSession(ctx, StartAgentRequest{SandboxID: box.ID, Agent: "claude"})
			if !hasErrorCode(err, tc.wantCode) || domain.ExitCodeOf(err) != domain.ExitPrerequisiteError {
				t.Fatalf("StartSession() = %v, want %s", err, tc.wantCode)
			}
			if !strings.Contains(err.Error(), "claude") && !strings.Contains(err.Error(), "CA") {
				t.Fatalf("error lacks useful operand detail: %v", err)
			}
			preflight, supervise, attach, _ := guest.counts()
			if preflight != 1 || supervise != 0 || attach != 0 {
				t.Fatalf("guest calls = preflight %d supervise %d attach %d, want 1/0/0", preflight, supervise, attach)
			}
			if !slices.Equal(guest.preflightAgents, []string{"claude"}) {
				t.Fatalf("preflight agents = %v, want [claude]", guest.preflightAgents)
			}
			record, getErr := h.state.Get(ctx, box.ID)
			if getErr != nil || record.SessionID != "" || record.SessionPhase != "" {
				t.Fatalf("failed preflight persisted session metadata: %+v, %v", record, getErr)
			}
		})
	}
}

func TestStartSessionRejectsActiveDuplicateSession(t *testing.T) {
	ctx := t.Context()
	h := newTestHarness(t)
	guest := newSessionGuest(t, h)
	box := createAgentSessionBox(t, h, "duplicate-session", "offline", "claude")
	first, err := h.svcs.Agents.StartSession(ctx, StartAgentRequest{SandboxID: box.ID, Agent: "claude"})
	if err != nil {
		t.Fatalf("first StartSession: %v", err)
	}
	_, err = h.svcs.Agents.StartSession(ctx, StartAgentRequest{SandboxID: box.ID, Agent: "codex"})
	if !hasErrorCode(err, "AGENT_SESSION_ACTIVE") || domain.ExitCodeOf(err) != domain.ExitError {
		t.Fatalf("second StartSession = %v, want AGENT_SESSION_ACTIVE", err)
	}
	if got, want := nextStepOf(err), "run beetle attach "+box.ID; got != want {
		t.Fatalf("AGENT_SESSION_ACTIVE NextStep = %q, want %q", got, want)
	}
	preflight, supervise, attach, probe := guest.counts()
	if preflight != 1 || supervise != 1 || attach != 0 || probe < 2 {
		t.Fatalf("guest counts = preflight %d supervise %d attach %d probe %d, want one session", preflight, supervise, attach, probe)
	}
	record, err := h.state.Get(ctx, box.ID)
	if err != nil || record.SessionID != first.SessionID || record.Agent != "claude" || record.SessionAgent != "claude" {
		t.Fatalf("duplicate start mutated record: %+v, %v", record, err)
	}
}

func TestStartSessionPreservesPreferredAgentAndSerializesConcurrentStarts(t *testing.T) {
	ctx := t.Context()
	h := newTestHarness(t)
	guest := newSessionGuest(t, h)
	box := createAgentSessionBox(t, h, "preserve-preset", "offline", "claude")

	started, err := h.svcs.Agents.StartSession(ctx, StartAgentRequest{
		SandboxID: box.ID, Agent: CustomAgentID, Command: []string{"/bin/sh", "-c", "true"},
	})
	if err != nil {
		t.Fatalf("custom StartSession: %v", err)
	}
	if started.Agent != CustomAgentID {
		t.Fatalf("AgentSessionView.Agent = %q, want %q", started.Agent, CustomAgentID)
	}
	record, err := h.state.Get(ctx, box.ID)
	if err != nil || record.Agent != "claude" || record.SessionAgent != CustomAgentID {
		t.Fatalf("record = %+v (%v); want preferred Agent=claude and SessionAgent=custom", record, err)
	}
	reused, err := h.svcs.Sandbox.Create(ctx, CreateSandboxRequest{
		Name: "preserve-preset", RepoPath: box.SourceRepo, Profile: "offline", Agent: "claude",
	})
	if err != nil || !reused.Reused || reused.Sandbox.ID != box.ID {
		t.Fatalf("named reuse after custom session = %+v, %v", reused, err)
	}

	guest.markExited(box.ContainerID, 0)
	h2 := newTestHarness(t)
	guest2 := newSessionGuest(t, h2)
	box2 := createAgentSessionBox(t, h2, "concurrent-start", "offline", "claude")
	results := make(chan error, 2)
	var wg sync.WaitGroup
	for range 2 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, startErr := h2.svcs.Agents.StartSession(ctx, StartAgentRequest{SandboxID: box2.ID, Agent: "claude"})
			results <- startErr
		}()
	}
	wg.Wait()
	close(results)
	successes, activeErrors := 0, 0
	for startErr := range results {
		switch {
		case startErr == nil:
			successes++
		case hasErrorCode(startErr, "AGENT_SESSION_ACTIVE"):
			activeErrors++
		default:
			t.Fatalf("unexpected concurrent StartSession error: %v", startErr)
		}
	}
	if successes != 1 || activeErrors != 1 {
		t.Fatalf("concurrent StartSession = %d ok, %d AGENT_SESSION_ACTIVE; want 1 and 1", successes, activeErrors)
	}
	if _, supervise, _, _ := guest2.counts(); supervise != 1 {
		t.Fatalf("concurrent StartSession invoked supervise %d times, want 1", supervise)
	}
}

func TestStartSessionAllowsReplacementAfterRecordedExit(t *testing.T) {
	ctx := t.Context()
	h := newTestHarness(t)
	guest := newSessionGuest(t, h)
	box := createAgentSessionBox(t, h, "replacement-session", "offline", "claude")
	first, err := h.svcs.Agents.StartSession(ctx, StartAgentRequest{SandboxID: box.ID, Agent: "claude"})
	if err != nil {
		t.Fatal(err)
	}
	guest.markExited(box.ContainerID, 0)
	second, err := h.svcs.Agents.StartSession(ctx, StartAgentRequest{SandboxID: box.ID, Agent: "claude"})
	if err != nil {
		t.Fatalf("StartSession after exit: %v", err)
	}
	if second.SessionID == first.SessionID || second.SessionPhase != "running" {
		t.Fatalf("replacement session = %+v, want a new running session", second)
	}
	if _, supervise, _, _ := guest.counts(); supervise != 2 {
		t.Fatalf("supervise calls = %d, want 2", supervise)
	}
}

func TestStartSessionPersistsSessionAndEmitsRedactedStartedEvent(t *testing.T) {
	ctx := t.Context()
	h := newTestHarness(t)
	const rawSecret = "sk-ant-raw-secret-value-never-log"
	if err := h.svcs.Credentials.Set(ctx, "work-api", "anthropic", domain.NewSecret(rawSecret)); err != nil {
		t.Fatal(err)
	}
	box := createAgentSessionBox(t, h, "start-event", "agent-only", "claude", "work-api")
	guest := newSessionGuest(t, h)
	const prompt = "user prompt with sensitive planning text"
	view, err := h.svcs.Agents.StartSession(ctx, StartAgentRequest{
		SandboxID: box.ID, Agent: "claude", Args: []string{"--prompt", prompt},
	})
	if err != nil {
		t.Fatalf("StartSession: %v", err)
	}
	if view.Agent != "claude" || !strings.HasPrefix(view.SessionID, "ag-") || view.SessionPhase != "running" || view.SessionExitCode != nil {
		t.Fatalf("StartSession view = %+v", view)
	}
	if want := "/run/beetle/sessions/" + view.SessionID + ".sock"; view.SessionSock != want {
		t.Fatalf("SessionSock = %q, want %q", view.SessionSock, want)
	}
	if want := "/run/beetle/sessions/" + view.SessionID + ".exit"; view.SessionExitFile != want {
		t.Fatalf("SessionExitFile = %q, want %q", view.SessionExitFile, want)
	}
	record, err := h.state.Get(ctx, box.ID)
	if err != nil {
		t.Fatal(err)
	}
	if record.Agent != "claude" || record.SessionID != view.SessionID || record.SessionSock != view.SessionSock ||
		record.SessionExitFile != view.SessionExitFile || record.SessionPhase != "running" || record.SessionExitCode != nil {
		t.Fatalf("persisted record = %+v, want session metadata", record)
	}

	launch, err := resolveAgentLaunch("claude", nil, []string{"--prompt", prompt}, []string{"anthropic"})
	if err != nil {
		t.Fatal(err)
	}
	var preflightCall, superviseCall *runtime.ExecRequest
	calls := guest.calls()
	for i := range calls {
		command := calls[i].Command
		if command[0] == runtime.GuestHelperPath && len(command) > 1 && command[1] == "preflight" {
			preflightCall = &calls[i]
		}
		if command[0] == runtime.GuestHelperPath && len(command) > 1 && command[1] == "supervise" {
			superviseCall = &calls[i]
		}
	}
	if preflightCall == nil || !slices.Equal(preflightCall.Command, []string{runtime.GuestHelperPath, "preflight", "--agent", "claude"}) {
		t.Fatalf("preflight command = %+v, want --agent claude", preflightCall)
	}
	if superviseCall == nil || !superviseCall.Detach {
		t.Fatalf("supervise call = %+v, want detached", superviseCall)
	}
	prefix := []string{runtime.GuestHelperPath, "supervise", "--session-sock", view.SessionSock, "--exit-file", view.SessionExitFile, "--pty", "--"}
	if len(superviseCall.Command) != len(prefix)+len(launch.Command) ||
		!slices.Equal(superviseCall.Command[:len(prefix)], prefix) ||
		!slices.Equal(superviseCall.Command[len(prefix):], launch.Command) {
		t.Fatalf("supervise command = %v, want prefix %v followed by launch command %v", superviseCall.Command, prefix, launch.Command)
	}

	events, err := h.events.Tail(ctx, box.ID, 0)
	if err != nil {
		t.Fatal(err)
	}
	var startedEvents []state.Event
	for _, ev := range events {
		if ev.Kind == "agent.started" {
			startedEvents = append(startedEvents, ev)
		}
	}
	if len(startedEvents) != 1 {
		t.Fatalf("agent.started events = %d, want 1: %+v", len(startedEvents), events)
	}
	started := startedEvents[0]
	if len(started.Fields) != 3 {
		t.Fatalf("agent.started fields = %v, want only agent, session_id, providers", started.Fields)
	}
	if started.Fields["agent"] != "claude" || started.Fields["session_id"] != view.SessionID {
		t.Fatalf("agent.started fields = %v, want agent=claude session_id=%s", started.Fields, view.SessionID)
	}
	providers, ok := started.Fields["providers"].([]any)
	if !ok || len(providers) != 1 || providers[0] != "anthropic" {
		t.Fatalf("agent.started providers = %#v, want [anthropic]", started.Fields["providers"])
	}
	eventJSON, err := json.Marshal(events)
	if err != nil {
		t.Fatal(err)
	}
	for _, forbidden := range []string{rawSecret, prompt, "--prompt"} {
		if strings.Contains(string(eventJSON), forbidden) {
			t.Fatalf("event log leaked %q: %s", forbidden, eventJSON)
		}
	}
}

func TestStartSessionPollsUntilSocketOrExitAppears(t *testing.T) {
	t.Run("delayed socket", func(t *testing.T) {
		h := newTestHarness(t)
		guest := newSessionGuest(t, h)
		guest.readyAfterProbes = 3
		box := createAgentSessionBox(t, h, "poll-delayed", "offline", "claude")
		view, err := h.svcs.Agents.StartSession(t.Context(), StartAgentRequest{SandboxID: box.ID, Agent: "claude"})
		if err != nil {
			t.Fatalf("StartSession(delayed): %v", err)
		}
		if view.SessionPhase != "running" {
			t.Fatalf("SessionPhase = %q, want running", view.SessionPhase)
		}
		if _, _, _, probe := guest.counts(); probe != 4 {
			t.Fatalf("probe calls = %d, want 3 GONE + 1 RUNNING", probe)
		}
	})

	t.Run("immediate exit", func(t *testing.T) {
		h := newTestHarness(t)
		guest := newSessionGuest(t, h)
		exitCode := 9
		guest.superviseExitCode = &exitCode
		box := createAgentSessionBox(t, h, "poll-immediate-exit", "offline", "claude")
		view, err := h.svcs.Agents.StartSession(t.Context(), StartAgentRequest{SandboxID: box.ID, Agent: "claude"})
		if err != nil {
			t.Fatalf("StartSession(immediate exit): %v", err)
		}
		if view.SessionPhase != "exited" || view.SessionExitCode == nil || *view.SessionExitCode != 9 {
			t.Fatalf("immediate-exit view = %+v, want exited code 9", view)
		}
		record, err := h.state.Get(t.Context(), box.ID)
		if err != nil || record.SessionPhase != "exited" || record.SessionExitCode == nil || *record.SessionExitCode != 9 {
			t.Fatalf("immediate-exit record = %+v, %v", record, err)
		}
	})

	t.Run("bounded timeout", func(t *testing.T) {
		h := newTestHarness(t)
		guest := newSessionGuest(t, h)
		h.svcs.Agents.sessionPollTimeout = 5 * time.Millisecond
		guest.readyAfterProbes = 1000
		box := createAgentSessionBox(t, h, "poll-timeout", "offline", "claude")
		_, err := h.svcs.Agents.StartSession(t.Context(), StartAgentRequest{SandboxID: box.ID, Agent: "claude"})
		if !hasErrorCode(err, "AGENT_SESSION_START_FAILED") {
			t.Fatalf("StartSession(timeout) = %v, want AGENT_SESSION_START_FAILED", err)
		}
		record, getErr := h.state.Get(t.Context(), box.ID)
		if getErr != nil || record.SessionID != "" {
			t.Fatalf("timed-out start persisted session: %+v, %v", record, getErr)
		}
	})
}

func TestAttachSessionDetachesReattachesAndReconcilesExitCode(t *testing.T) {
	ctx := t.Context()
	h := newTestHarness(t)
	guest := newSessionGuest(t, h)
	box := createAgentSessionBox(t, h, "attach-session", "offline", "claude")
	started, err := h.svcs.Agents.StartSession(ctx, StartAgentRequest{SandboxID: box.ID, Agent: "claude"})
	if err != nil {
		t.Fatal(err)
	}
	guest.attachActions = []fakeAttachAction{
		{kind: "detach", output: "first scrollback\n"},
		{kind: "exit", exitCode: 7, output: "final output\n"},
	}

	var stdout, stderr bytes.Buffer
	view, err := h.svcs.Agents.AttachSession(ctx, AttachAgentRequest{
		SandboxID: box.ID, Stdin: strings.NewReader("input"), Stdout: &stdout, Stderr: &stderr,
	})
	if err != nil {
		t.Fatalf("first AttachSession(detach): %v", err)
	}
	if view.SessionPhase != "running" || stdout.String() != "first scrollback\n" {
		t.Fatalf("detach view = %+v, stdout %q", view, stdout.String())
	}
	record, err := h.state.Get(ctx, box.ID)
	if err != nil || record.SessionPhase != "running" || record.SessionID != started.SessionID {
		t.Fatalf("record after detach = %+v, %v", record, err)
	}

	var stdout2 bytes.Buffer
	view, err = h.svcs.Agents.AttachSession(ctx, AttachAgentRequest{
		SandboxID: box.ID, Stdout: &stdout2, Stderr: io.Discard,
	})
	if err != nil {
		t.Fatalf("reattach until exit: %v", err)
	}
	if view.SessionPhase != "exited" || view.SessionExitCode == nil || *view.SessionExitCode != 7 {
		t.Fatalf("exit view = %+v, want exited code 7", view)
	}
	if stdout2.String() != "final output\n" {
		t.Fatalf("reattach output = %q, want final output", stdout2.String())
	}
	record, err = h.state.Get(ctx, box.ID)
	if err != nil || record.SessionPhase != "exited" || record.SessionExitCode == nil || *record.SessionExitCode != 7 {
		t.Fatalf("record after exit = %+v, %v", record, err)
	}
	if _, _, attachCount, _ := guest.counts(); attachCount != 2 {
		t.Fatalf("attach calls = %d, want 2", attachCount)
	}
	var attachCall *runtime.ExecRequest
	allCalls := guest.calls()
	for i := range allCalls {
		if len(allCalls[i].Command) > 1 && allCalls[i].Command[1] == "attach" {
			attachCall = &allCalls[i]
			break
		}
	}
	if attachCall == nil || !attachCall.TTY || attachCall.Stdin == nil || attachCall.Stdout == nil || attachCall.Stderr == nil {
		t.Fatalf("attach Exec request missing TTY/stdio: %+v", attachCall)
	}
	if want := []string{runtime.GuestHelperPath, "attach", "--session-sock", started.SessionSock}; !slices.Equal(attachCall.Command, want) {
		t.Fatalf("attach command = %v, want %v", attachCall.Command, want)
	}

	_, err = h.svcs.Agents.AttachSession(ctx, AttachAgentRequest{SandboxID: box.ID})
	if !hasErrorCode(err, "AGENT_SESSION_EXITED") || !strings.Contains(err.Error(), "7") || domain.ExitCodeOf(err) != domain.ExitError {
		t.Fatalf("AttachSession(exited) = %v, want AGENT_SESSION_EXITED with code 7", err)
	}
	if _, _, attachCount, _ := guest.counts(); attachCount != 2 {
		t.Fatalf("attach to exited session invoked attach: %d calls", attachCount)
	}
}

func TestAttachSessionProbesExitedSessionBeforeAttach(t *testing.T) {
	ctx := t.Context()
	h := newTestHarness(t)
	guest := newSessionGuest(t, h)
	box := createAgentSessionBox(t, h, "attach-exited", "offline", "claude")
	started, err := h.svcs.Agents.StartSession(ctx, StartAgentRequest{SandboxID: box.ID, Agent: "claude"})
	if err != nil {
		t.Fatal(err)
	}
	guest.markExited(box.ContainerID, 12)

	view, err := h.svcs.Agents.AttachSession(ctx, AttachAgentRequest{SandboxID: box.ID})
	if !hasErrorCode(err, "AGENT_SESSION_EXITED") || !strings.Contains(err.Error(), "12") {
		t.Fatalf("AttachSession(already exited) = %v, want AGENT_SESSION_EXITED 12", err)
	}
	if view.SessionPhase != "exited" || view.SessionExitCode == nil || *view.SessionExitCode != 12 {
		t.Fatalf("AttachSession exited view = %+v, want exited code 12", view)
	}
	if _, _, attachCount, _ := guest.counts(); attachCount != 0 {
		t.Fatalf("attach called for exited session: %d", attachCount)
	}
	record, err := h.state.Get(ctx, box.ID)
	if err != nil || record.SessionPhase != "exited" || record.SessionExitCode == nil || *record.SessionExitCode != 12 || record.SessionID != started.SessionID {
		t.Fatalf("persisted exited record = %+v, %v", record, err)
	}
}

func TestListAndInspectReconcileActiveSessionsWithoutIdleProbes(t *testing.T) {
	ctx := t.Context()
	h := newTestHarness(t)
	guest := newSessionGuest(t, h)
	box := createAgentSessionBox(t, h, "reconcile-list", "offline", "claude")

	before := len(h.rt.ExecCalls())
	if _, err := h.svcs.Sandbox.List(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := h.svcs.Sandbox.Inspect(ctx, box.ID); err != nil {
		t.Fatal(err)
	}
	if got := len(h.rt.ExecCalls()) - before; got != 0 {
		t.Fatalf("idle List/Inspect executed %d guest commands, want 0", got)
	}

	if _, err := h.svcs.Agents.StartSession(ctx, StartAgentRequest{SandboxID: box.ID, Agent: "claude"}); err != nil {
		t.Fatal(err)
	}
	before = len(h.rt.ExecCalls())
	inspected, err := h.svcs.Sandbox.Inspect(ctx, box.ID)
	if err != nil || inspected.SessionPhase != "running" {
		t.Fatalf("Inspect(active) = %+v, %v; want running", inspected, err)
	}
	if got := len(h.rt.ExecCalls()) - before; got != 1 {
		t.Fatalf("Inspect(active) executed %d guest commands, want 1 probe", got)
	}

	guest.markExited(box.ContainerID, 5)
	before = len(h.rt.ExecCalls())
	inspected, err = h.svcs.Sandbox.Inspect(ctx, box.ID)
	if err != nil || inspected.SessionPhase != "exited" || inspected.SessionExitCode == nil || *inspected.SessionExitCode != 5 {
		t.Fatalf("Inspect(exited) = %+v, %v; want exited code 5", inspected, err)
	}
	if got := len(h.rt.ExecCalls()) - before; got != 1 {
		t.Fatalf("Inspect reconciling exit executed %d guest commands, want 1 probe", got)
	}
	record, err := h.state.Get(ctx, box.ID)
	if err != nil || record.SessionPhase != "exited" || record.SessionExitCode == nil || *record.SessionExitCode != 5 {
		t.Fatalf("reconciled record = %+v, %v", record, err)
	}

	before = len(h.rt.ExecCalls())
	listed, err := h.svcs.Sandbox.List(ctx)
	if err != nil || len(listed) != 1 || listed[0].SessionPhase != "exited" || listed[0].SessionExitCode == nil || *listed[0].SessionExitCode != 5 {
		t.Fatalf("List(exited) = %+v, %v", listed, err)
	}
	inspected, err = h.svcs.Sandbox.Inspect(ctx, box.ID)
	if err != nil || inspected.SessionPhase != "exited" {
		t.Fatalf("Inspect(exited again) = %+v, %v", inspected, err)
	}
	if got := len(h.rt.ExecCalls()) - before; got != 0 {
		t.Fatalf("exited session List/Inspect executed %d guest commands, want 0", got)
	}
}

func TestSessionStatusUsesSingleProbeAndReconciles(t *testing.T) {
	ctx := t.Context()
	h := newTestHarness(t)
	guest := newSessionGuest(t, h)
	box := createAgentSessionBox(t, h, "session-status", "offline", "claude")

	before := len(h.rt.ExecCalls())
	view, err := h.svcs.Agents.SessionStatus(ctx, box.ID)
	if err != nil || view.SessionID != "" || view.SessionPhase != "" {
		t.Fatalf("SessionStatus(no session) = %+v, %v", view, err)
	}
	if len(h.rt.ExecCalls()) != before {
		t.Fatal("SessionStatus without a session executed guest commands")
	}

	started, err := h.svcs.Agents.StartSession(ctx, StartAgentRequest{SandboxID: box.ID, Agent: "claude"})
	if err != nil {
		t.Fatal(err)
	}
	before = len(h.rt.ExecCalls())
	view, err = h.svcs.Agents.SessionStatus(ctx, box.ID)
	if err != nil || view.SessionPhase != "running" || view.SessionID != started.SessionID {
		t.Fatalf("SessionStatus(running) = %+v, %v", view, err)
	}
	if got := len(h.rt.ExecCalls()) - before; got != 1 {
		t.Fatalf("SessionStatus executed %d guest commands, want 1", got)
	}
	last := h.rt.ExecCalls()[len(h.rt.ExecCalls())-1].Request
	if last.Command[0] != "/bin/sh" || len(last.Command) != 3 ||
		!strings.Contains(last.Command[2], started.SessionSock) || !strings.Contains(last.Command[2], started.SessionExitFile) {
		t.Fatalf("SessionStatus probe command = %v, want single shell probe of exit file/socket", last.Command)
	}

	guest.markExited(box.ContainerID, 3)
	before = len(h.rt.ExecCalls())
	view, err = h.svcs.Agents.SessionStatus(ctx, box.ID)
	if err != nil || view.SessionPhase != "exited" || view.SessionExitCode == nil || *view.SessionExitCode != 3 {
		t.Fatalf("SessionStatus(exited) = %+v, %v", view, err)
	}
	if got := len(h.rt.ExecCalls()) - before; got != 1 {
		t.Fatalf("SessionStatus(exited) executed %d guest commands, want 1", got)
	}
	record, err := h.state.Get(ctx, box.ID)
	if err != nil || record.SessionPhase != "exited" || record.SessionExitCode == nil || *record.SessionExitCode != 3 {
		t.Fatalf("SessionStatus did not persist exit code: %+v, %v", record, err)
	}
}

func TestSandboxLifecycleClearsSessionMetadata(t *testing.T) {
	for _, action := range []string{"stop", "reset", "remove"} {
		t.Run(action, func(t *testing.T) {
			ctx := t.Context()
			h := newTestHarness(t)
			newSessionGuest(t, h)
			box := createAgentSessionBox(t, h, "cleanup-"+action, "offline", "claude")
			started, err := h.svcs.Agents.StartSession(ctx, StartAgentRequest{SandboxID: box.ID, Agent: "claude"})
			if err != nil {
				t.Fatal(err)
			}
			if started.SessionID == "" {
				t.Fatal("session did not start")
			}

			switch action {
			case "stop":
				view, err := h.svcs.Sandbox.Stop(ctx, box.ID)
				if err != nil {
					t.Fatalf("Stop: %v", err)
				}
				assertSessionCleared(t, view)
				if view.Agent != "claude" {
					t.Fatalf("Stop lost preferred Agent: %+v", view)
				}
				record, getErr := h.state.Get(ctx, box.ID)
				if getErr != nil {
					t.Fatal(getErr)
				}
				assertSessionCleared(t, SandboxView{
					Agent: record.Agent, SessionID: record.SessionID, SessionSock: record.SessionSock,
					SessionExitFile: record.SessionExitFile, SessionPhase: record.SessionPhase, SessionExitCode: record.SessionExitCode,
				})
				if record.Agent != "claude" {
					t.Fatalf("Stop lost persisted Agent: %+v", record)
				}
				listed, err := h.svcs.Sandbox.List(ctx)
				if err != nil || len(listed) != 1 {
					t.Fatalf("List after Stop = %+v, %v", listed, err)
				}
				assertSessionCleared(t, listed[0])
				inspected, err := h.svcs.Sandbox.Inspect(ctx, box.ID)
				if err != nil {
					t.Fatal(err)
				}
				assertSessionCleared(t, inspected)
			case "reset":
				_, err := h.svcs.Sandbox.Reset(ctx, ResetSandboxRequest{ID: box.ID, Force: true, NoInput: true})
				if !hasErrorCode(err, "AGENT_SESSION_ACTIVE") {
					t.Fatalf("Reset with active session = %v, want AGENT_SESSION_ACTIVE", err)
				}
				// Reconcile after agent exit: Reset succeeds and clears exited session metadata.
				if err := h.state.WithLock(ctx, box.ID, func(current *state.SandboxRecord) error {
					code := 0
					current.SessionPhase = state.AgentSessionExited
					current.SessionExitCode = &code
					return nil
				}); err != nil {
					t.Fatal(err)
				}
				view, err := h.svcs.Sandbox.Reset(ctx, ResetSandboxRequest{ID: box.ID, Force: true, NoInput: true})
				if err != nil {
					t.Fatalf("Reset after session exit: %v", err)
				}
				assertSessionCleared(t, view)
				if view.Agent != "claude" {
					t.Fatalf("Reset lost preferred Agent: %+v", view)
				}
				record, getErr := h.state.Get(ctx, box.ID)
				if getErr != nil {
					t.Fatal(getErr)
				}
				if record.Agent != "claude" || record.SessionAgent != "" || record.SessionID != "" || record.SessionSock != "" ||
					record.SessionExitFile != "" || record.SessionPhase != "" || record.SessionExitCode != nil {
					t.Fatalf("Reset did not clear persisted session metadata: %+v", record)
				}
			case "remove":
				if err := h.svcs.Sandbox.Remove(ctx, RemoveSandboxRequest{ID: box.ID, Force: true, NoInput: true}); err != nil {
					t.Fatalf("Remove: %v", err)
				}
				if _, err := h.state.Get(ctx, box.ID); !hasErrorCode(err, "SANDBOX_NOT_FOUND") {
					t.Fatalf("Remove left state behind: %v", err)
				}
				listed, err := h.svcs.Sandbox.List(ctx)
				if err != nil || len(listed) != 0 {
					t.Fatalf("List after Remove = %+v, %v", listed, err)
				}
			}
		})
	}
}

func TestInspectClearsActiveSessionOnExternallyStoppedSandbox(t *testing.T) {
	ctx := t.Context()
	h := newTestHarness(t)
	newSessionGuest(t, h)
	box := createAgentSessionBox(t, h, "external-stop", "offline", "claude")
	if _, err := h.svcs.Agents.StartSession(ctx, StartAgentRequest{SandboxID: box.ID, Agent: "claude"}); err != nil {
		t.Fatal(err)
	}
	if err := h.rt.Stop(ctx, box.ContainerID, 0); err != nil {
		t.Fatal(err)
	}
	before := len(h.rt.ExecCalls())
	view, err := h.svcs.Sandbox.Inspect(ctx, box.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got := len(h.rt.ExecCalls()) - before; got != 0 {
		t.Fatalf("Inspect(stopped) executed %d guest commands, want 0", got)
	}
	if view.Phase != domain.PhaseStopped {
		t.Fatalf("Inspect(stopped) phase = %q, want stopped", view.Phase)
	}
	assertSessionCleared(t, view)
	if view.Agent != "claude" {
		t.Fatalf("external stop lost Agent: %+v", view)
	}
	record, err := h.state.Get(ctx, box.ID)
	if err != nil || record.Agent != "claude" || record.SessionID != "" || record.SessionPhase != "" || record.SessionExitCode != nil {
		t.Fatalf("external stop did not clear persisted session: %+v, %v", record, err)
	}
}

func assertSessionCleared(t *testing.T, view SandboxView) {
	t.Helper()
	if view.SessionAgent != "" || view.SessionID != "" || view.SessionSock != "" || view.SessionExitFile != "" ||
		view.SessionPhase != "" || view.SessionExitCode != nil {
		t.Fatalf("session metadata was not cleared: %+v", view)
	}
}

func TestReconcileRecordPreservesDriftAndProfileWarningsWithAgentSession(t *testing.T) {
	ctx := t.Context()
	h := newTestHarness(t)
	newSessionGuest(t, h)
	if err := h.svcs.Config.CopyProfile(ctx, "offline", "custom-drift"); err != nil {
		t.Fatal(err)
	}
	box := createAgentSessionBox(t, h, "drift-session", "custom-drift", "claude")
	if _, err := h.svcs.Agents.StartSession(ctx, StartAgentRequest{SandboxID: box.ID, Agent: "claude"}); err != nil {
		t.Fatal(err)
	}
	// Mutate the profile so the running sandbox has drift.
	profile, err := h.svcs.Config.Profile(ctx, "custom-drift")
	if err != nil {
		t.Fatal(err)
	}
	if err := h.svcs.Config.AddRule(ctx, "custom-drift", PolicyRule{Action: "allow", Host: "api.anthropic.com", Port: 443}, profile.MtimeUnixNano); err != nil {
		t.Fatal(err)
	}

	view, err := h.svcs.Sandbox.Inspect(ctx, box.ID)
	if err != nil {
		t.Fatal(err)
	}
	if !view.Drift || view.SessionPhase != state.AgentSessionRunning {
		t.Fatalf("Inspect(drifted + running session) = drift:%v session:%q, want drift:true session:running", view.Drift, view.SessionPhase)
	}

	// Stop externally and make the profile unreadable: clearing session must keep warnings.
	if err := h.rt.Stop(ctx, box.ContainerID, 0); err != nil {
		t.Fatal(err)
	}
	view, err = h.svcs.Sandbox.Inspect(ctx, box.ID)
	if err != nil {
		t.Fatal(err)
	}
	if !view.Drift || view.SessionPhase != "" {
		t.Fatalf("Inspect(drifted + externally stopped) = drift:%v session:%q, want drift:true session:\"\"", view.Drift, view.SessionPhase)
	}
}

func TestSessionStatusSkipsStartingAndStoppedSandboxes(t *testing.T) {
	ctx := t.Context()
	h := newTestHarness(t)
	newSessionGuest(t, h)
	box := createAgentSessionBox(t, h, "status-guards", "offline", "claude")

	// Simulate an in-flight StartSession reservation.
	if err := h.state.WithLock(ctx, box.ID, func(record *state.SandboxRecord) error {
		record.SessionAgent = "claude"
		record.SessionID = "ag-inflight"
		record.SessionPhase = state.AgentSessionStarting
		record.UpdatedAt = time.Now().UTC()
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	before := len(h.rt.ExecCalls())
	view, err := h.svcs.Agents.SessionStatus(ctx, box.ID)
	if err != nil || view.SessionPhase != state.AgentSessionStarting || len(h.rt.ExecCalls()) != before {
		t.Fatalf("SessionStatus(starting) = %+v, %v (execs=%d)", view, err, len(h.rt.ExecCalls())-before)
	}
	record, err := h.state.Get(ctx, box.ID)
	if err != nil || record.SessionPhase != state.AgentSessionStarting {
		t.Fatalf("SessionStatus overwrote starting phase: %+v, %v", record, err)
	}

	// Stopped sandbox with recorded session must not exec into the stopped container.
	if err := h.state.WithLock(ctx, box.ID, func(record *state.SandboxRecord) error {
		record.Phase = domain.PhaseStopped
		record.SessionPhase = state.AgentSessionRunning
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	before = len(h.rt.ExecCalls())
	view, err = h.svcs.Agents.SessionStatus(ctx, box.ID)
	if err != nil || len(h.rt.ExecCalls()) != before {
		t.Fatalf("SessionStatus(stopped) = %+v, %v (execs=%d)", view, err, len(h.rt.ExecCalls())-before)
	}
}

func TestStaleStartingSessionRecoversAndResumeClearsDeadSession(t *testing.T) {
	ctx := t.Context()
	h := newTestHarness(t)
	newSessionGuest(t, h)
	box := createAgentSessionBox(t, h, "stale-starting", "offline", "claude")

	// Simulate a crashed StartSession whose reservation is past the grace window.
	if err := h.state.WithLock(ctx, box.ID, func(record *state.SandboxRecord) error {
		record.SessionAgent = "claude"
		record.SessionID = "ag-crashed"
		record.SessionPhase = state.AgentSessionStarting
		record.UpdatedAt = time.Now().UTC().Add(-time.Minute)
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	started, err := h.svcs.Agents.StartSession(ctx, StartAgentRequest{SandboxID: box.ID, Agent: "claude"})
	if err != nil || started.SessionPhase != state.AgentSessionRunning || started.SessionID == "ag-crashed" {
		t.Fatalf("StartSession(stale starting) = %+v, %v", started, err)
	}

	// Externally stopped container resumed via Resume must clear the dead session.
	if err := h.rt.Stop(ctx, box.ContainerID, 0); err != nil {
		t.Fatal(err)
	}
	resumed, err := h.svcs.Sandbox.Resume(ctx, box.ID)
	if err != nil {
		t.Fatalf("Resume: %v", err)
	}
	assertSessionCleared(t, resumed)
}

func TestOfflineCreateWithGuestBinaryDirAvoidsMutuallyExclusiveGuestBinaryPath(t *testing.T) {
	ctx := t.Context()
	h := newTestHarness(t)
	repo := filepath.Join(h.rootDir, "repo-dir")
	initGitRepo(t, repo, map[string]string{"README.md": "offline\n"})
	guestDir := t.TempDir()

	created, err := h.svcs.Sandbox.Create(ctx, CreateSandboxRequest{
		Name: "offline-dir", RepoPath: repo, Profile: "offline", GuestBinaryDir: guestDir,
	})
	if err != nil {
		t.Fatalf("Create(offline + GuestBinaryDir): %v", err)
	}
	spec, ok := h.rt.CreatedSpec(created.Sandbox.ContainerID)
	if !ok || spec.GuestBinaryDir != guestDir || spec.GuestBinaryPath != "" {
		t.Fatalf("ContainerSpec guest binary = ok:%v dir:%q path:%q, want dir:%q path:\"\"",
			ok, spec.GuestBinaryDir, spec.GuestBinaryPath, guestDir)
	}
}
