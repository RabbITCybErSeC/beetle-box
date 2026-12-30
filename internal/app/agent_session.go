package app

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/RabbITCybErSeC/beetle-box/internal/domain"
	"github.com/RabbITCybErSeC/beetle-box/internal/runtime"
	"github.com/RabbITCybErSeC/beetle-box/internal/state"
)

const (
	guestSessionDir            = "/run/beetle/sessions"
	defaultSessionPollInterval = 50 * time.Millisecond
	defaultSessionPollTimeout  = 2 * time.Second
	startingSessionGrace       = 5 * time.Second
)

type sessionProbePhase string

const (
	sessionProbeRunning sessionProbePhase = "running"
	sessionProbeExited  sessionProbePhase = "exited"
	sessionProbeGone    sessionProbePhase = "gone"
)

type sessionStatus struct {
	phase    sessionProbePhase
	exitCode *int
}

// StartSession launches a detached supervised coding agent session inside a
// running sandbox and persists its session metadata.
func (agentService *AgentService) StartSession(ctx context.Context, request StartAgentRequest) (AgentSessionView, error) {
	if err := ctx.Err(); err != nil {
		return AgentSessionView{}, err
	}
	record, err := agentService.state.Get(ctx, request.SandboxID)
	if err != nil {
		return AgentSessionView{}, err
	}
	if err := ensureSandboxRunning(ctx, agentService.runtime, record, "resume the sandbox before starting an agent session"); err != nil {
		return AgentSessionView{}, err
	}
	containerID := containerIDFor(record)
	if err := agentService.checkGuestHelper(ctx, containerID); err != nil {
		return AgentSessionView{}, err
	}

	if record.SessionID != "" && record.SessionPhase == state.AgentSessionRunning {
		reconciled, err := reconcileSessionRecord(ctx, agentService.runtime, agentService.state, record)
		if err != nil {
			return AgentSessionView{}, err
		}
		record = reconciled
		if record.SessionPhase == state.AgentSessionRunning {
			return AgentSessionView{}, agentSessionActiveError(record.ID, record.SessionID, fmt.Sprintf("run beetle attach %s", record.ID))
		}
	} else if record.SessionID != "" && agentService.isStaleStartingSession(record) {
		sock, exitFile := sessionPathsForRecord(record)
		probe, err := probeSession(ctx, agentService.runtime, containerID, sock, exitFile)
		if err != nil {
			return AgentSessionView{}, err
		}
		if probe.phase == sessionProbeRunning {
			return AgentSessionView{}, agentSessionActiveError(record.ID, record.SessionID, fmt.Sprintf("run beetle attach %s", record.ID))
		}
	}

	sessionID := newID("ag")
	sock := guestSessionDir + "/" + sessionID + ".sock"
	exitFile := guestSessionDir + "/" + sessionID + ".exit"
	var previous state.SandboxRecord
	// Reserve the session before preflight and supervise so concurrent starts
	// cannot launch two agents in the same sandbox.
	if err := agentService.state.WithLock(ctx, record.ID, func(current *state.SandboxRecord) error {
		if current.SessionPhase == state.AgentSessionRunning ||
			(current.SessionPhase == state.AgentSessionStarting && !agentService.isStaleStartingSession(*current)) {
			return agentSessionActiveError(current.ID, current.SessionID, fmt.Sprintf("run beetle attach %s", current.ID))
		}
		previous = *current
		current.SessionAgent = request.Agent
		current.SessionID = sessionID
		current.SessionSock = sock
		current.SessionExitFile = exitFile
		current.SessionPhase = state.AgentSessionStarting
		current.SessionExitCode = nil
		current.UpdatedAt = time.Now().UTC()
		return nil
	}); err != nil {
		return AgentSessionView{}, err
	}
	rollback := func() {
		_ = agentService.state.WithLock(context.WithoutCancel(ctx), record.ID, func(current *state.SandboxRecord) error {
			if current.SessionID != sessionID {
				return nil
			}
			current.SessionAgent = previous.SessionAgent
			current.SessionID = previous.SessionID
			current.SessionSock = previous.SessionSock
			current.SessionExitFile = previous.SessionExitFile
			current.SessionPhase = previous.SessionPhase
			current.SessionExitCode = cloneIntPtr(previous.SessionExitCode)
			current.UpdatedAt = time.Now().UTC()
			return nil
		})
	}

	providers, err := agentService.credentials.providerIDsForCredentials(ctx, record.Credentials)
	if err != nil {
		rollback()
		return AgentSessionView{}, err
	}
	launch, err := resolveAgentLaunch(request.Agent, request.Command, request.Args, providers)
	if err != nil {
		rollback()
		return AgentSessionView{}, err
	}
	if err := agentService.runPreflight(ctx, containerID, launch.Binary); err != nil {
		rollback()
		return AgentSessionView{}, err
	}

	command := make([]string, 0, 10+len(launch.Command))
	command = append(command, runtime.GuestHelperPath, "supervise",
		"--session-sock", sock,
		"--exit-file", exitFile,
		"--pty", "--")
	command = append(command, launch.Command...)
	var superviseStderr bytes.Buffer
	code, err := agentService.runtime.Exec(ctx, containerID, runtime.ExecRequest{
		Command: command,
		Stderr:  &superviseStderr,
		Detach:  true,
	})
	if err != nil {
		rollback()
		if ctx.Err() != nil {
			return AgentSessionView{}, ctx.Err()
		}
		return AgentSessionView{}, &domain.AppError{
			Code:     "AGENT_SESSION_START_FAILED",
			Message:  fmt.Sprintf("failed to start agent session: could not launch beetle-guest supervise: %s", safeErrorDetail(err)),
			NextStep: "verify the agent binary and guest helper are available in the sandbox, then retry",
			ExitCode: domain.ExitRuntimeExecError,
			Err:      err,
		}
	}
	if code != 0 {
		rollback()
		detail := strings.TrimSpace(superviseStderr.String())
		if detail == "" {
			detail = fmt.Sprintf("beetle-guest supervise exited with status %d", code)
		}
		return AgentSessionView{}, &domain.AppError{
			Code:     "AGENT_SESSION_START_FAILED",
			Message:  fmt.Sprintf("failed to start agent session: %s", detail),
			NextStep: "verify the agent binary and guest helper are available in the sandbox, then retry",
			ExitCode: domain.ExitRuntimeExecError,
		}
	}

	probe, err := agentService.waitForSessionReady(ctx, containerID, sock, exitFile)
	if err != nil {
		rollback()
		return AgentSessionView{}, err
	}

	phase := state.AgentSessionRunning
	if probe.phase == sessionProbeExited {
		phase = state.AgentSessionExited
	}
	var updated state.SandboxRecord
	err = agentService.state.WithLock(ctx, record.ID, func(current *state.SandboxRecord) error {
		if current.SessionID != sessionID {
			updated = *current
			return nil
		}
		current.SessionPhase = phase
		current.SessionExitCode = cloneIntPtr(probe.exitCode)
		current.UpdatedAt = time.Now().UTC()
		updated = *current
		return nil
	})
	if err != nil {
		rollback()
		return AgentSessionView{}, err
	}

	// Only non-sensitive identifiers are emitted; agent args and credentials
	// must never enter the event stream.
	appendAppEvent(ctx, agentService.events, record.ID, "info", "agent.started", "agent session started", map[string]any{
		"agent":      request.Agent,
		"session_id": sessionID,
		"providers":  providers,
	})
	return agentSessionViewFromRecord(updated), nil
}

// AttachSession attaches host stdio to an existing supervised agent session.
func (agentService *AgentService) AttachSession(ctx context.Context, request AttachAgentRequest) (AgentSessionView, error) {
	if err := ctx.Err(); err != nil {
		return AgentSessionView{}, err
	}
	record, err := agentService.state.Get(ctx, request.SandboxID)
	if err != nil {
		return AgentSessionView{}, err
	}
	if err := ensureSandboxRunning(ctx, agentService.runtime, record, "resume the sandbox before attaching to its agent session"); err != nil {
		return AgentSessionView{}, err
	}
	if record.SessionID == "" {
		return agentSessionViewFromRecord(record), &domain.AppError{
			Code:     "AGENT_SESSION_NOT_FOUND",
			Message:  fmt.Sprintf("sandbox %q has no supervised agent session", record.ID),
			NextStep: fmt.Sprintf("start one with beetle run %s", record.ID),
			ExitCode: domain.ExitError,
		}
	}
	if record.SessionPhase == state.AgentSessionStarting {
		return agentSessionViewFromRecord(record), &domain.AppError{
			Code:     "AGENT_SESSION_STARTING",
			Message:  fmt.Sprintf("agent session %q is still starting", record.SessionID),
			NextStep: "retry attach shortly",
			ExitCode: domain.ExitError,
		}
	}

	reconciled, err := reconcileSessionRecord(ctx, agentService.runtime, agentService.state, record)
	if err != nil {
		return AgentSessionView{}, err
	}
	record = reconciled
	view := agentSessionViewFromRecord(record)
	if record.SessionPhase == state.AgentSessionExited {
		message := fmt.Sprintf("agent session %q has already exited", record.SessionID)
		if record.SessionExitCode != nil {
			message = fmt.Sprintf("agent session %q exited with status %d", record.SessionID, *record.SessionExitCode)
		}
		return view, &domain.AppError{
			Code:     "AGENT_SESSION_EXITED",
			Message:  message,
			NextStep: "start a new agent session with beetle run",
			ExitCode: domain.ExitError,
		}
	}
	if record.SessionPhase != state.AgentSessionRunning {
		return view, &domain.AppError{
			Code:     "AGENT_SESSION_NOT_FOUND",
			Message:  fmt.Sprintf("sandbox %q has no supervised agent session", record.ID),
			NextStep: fmt.Sprintf("start one with beetle run %s", record.ID),
			ExitCode: domain.ExitError,
		}
	}
	sock, _ := sessionPathsForRecord(record)
	code, err := agentService.runtime.Exec(ctx, containerIDFor(record), runtime.ExecRequest{
		Command: []string{runtime.GuestHelperPath, "attach", "--session-sock", sock},
		TTY:     true,
		Stdin:   request.Stdin,
		Stdout:  request.Stdout,
		Stderr:  request.Stderr,
	})
	if err != nil {
		if ctx.Err() != nil {
			return AgentSessionView{}, ctx.Err()
		}
		return AgentSessionView{}, &domain.AppError{
			Code:     "AGENT_ATTACH_FAILED",
			Message:  fmt.Sprintf("failed to attach to agent session %q: %s", record.SessionID, safeErrorDetail(err)),
			NextStep: "verify the sandbox is still running, then retry",
			ExitCode: domain.ExitRuntimeExecError,
			Err:      err,
		}
	}

	post, err := reconcileSessionRecord(ctx, agentService.runtime, agentService.state, record)
	if err != nil {
		return AgentSessionView{}, err
	}
	postView := agentSessionViewFromRecord(post)
	if post.SessionPhase == state.AgentSessionRunning && code != 0 {
		return postView, &domain.AppError{
			Code:     "AGENT_ATTACH_FAILED",
			Message:  fmt.Sprintf("beetle-guest attach exited with status %d while session %q is still running", code, record.SessionID),
			NextStep: "retry the attach or inspect the sandbox logs",
			ExitCode: domain.ExitRuntimeExecError,
		}
	}
	return postView, nil
}

// SessionStatus probes and reconciles the persisted session status with the guest.
func (agentService *AgentService) SessionStatus(ctx context.Context, sandboxID string) (AgentSessionView, error) {
	if err := ctx.Err(); err != nil {
		return AgentSessionView{}, err
	}
	record, err := agentService.state.Get(ctx, sandboxID)
	if err != nil {
		return AgentSessionView{}, err
	}
	if record.SessionID == "" || record.Phase != domain.PhaseRunning || record.SessionPhase != state.AgentSessionRunning {
		return agentSessionViewFromRecord(record), nil
	}
	updated, err := reconcileSessionRecord(ctx, agentService.runtime, agentService.state, record)
	if err != nil {
		return agentSessionViewFromRecord(record), err
	}
	return agentSessionViewFromRecord(updated), nil
}

func (agentService *AgentService) isStaleStartingSession(record state.SandboxRecord) bool {
	if record.SessionPhase != state.AgentSessionStarting || record.UpdatedAt.IsZero() {
		return false
	}
	timeout := agentService.sessionPollTimeout
	if timeout <= 0 {
		timeout = defaultSessionPollTimeout
	}
	return time.Since(record.UpdatedAt) > timeout+startingSessionGrace
}

func (agentService *AgentService) checkGuestHelper(ctx context.Context, containerID string) error {
	code, err := agentService.runtime.Exec(ctx, containerID, runtime.ExecRequest{
		Command: []string{"test", "-x", runtime.GuestHelperPath},
	})
	if err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if code == 127 {
			return guestBinaryRequiredError()
		}
		return &domain.AppError{
			Code:     "AGENT_SESSION_PROBE_FAILED",
			Message:  fmt.Sprintf("failed to verify the guest helper at %s: %s", runtime.GuestHelperPath, safeErrorDetail(err)),
			NextStep: "verify the sandbox is running, then retry",
			ExitCode: domain.ExitRuntimeExecError,
			Err:      err,
		}
	}
	if code != 0 {
		return guestBinaryRequiredError()
	}
	return nil
}

func (agentService *AgentService) runPreflight(ctx context.Context, containerID, binary string) error {
	var stdout, stderr bytes.Buffer
	code, err := agentService.runtime.Exec(ctx, containerID, runtime.ExecRequest{
		Command: []string{runtime.GuestHelperPath, "preflight", "--agent", binary},
		Stdout:  &stdout,
		Stderr:  &stderr,
	})
	if err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return &domain.AppError{
			Code:     "AGENT_PREFLIGHT_FAILED",
			Message:  fmt.Sprintf("could not run agent preflight inside the sandbox: %s", safeErrorDetail(err)),
			NextStep: "verify the sandbox is running, then retry",
			ExitCode: domain.ExitRuntimeExecError,
			Err:      err,
		}
	}
	if code == 0 {
		return nil
	}
	stderrText := strings.TrimSpace(stderr.String())
	lower := strings.ToLower(stderrText)
	switch {
	case strings.Contains(lower, "ca-bundle"), strings.Contains(lower, "ca bundle"),
		strings.Contains(lower, "ca-certificates"), strings.Contains(lower, "ca certificate"):
		message := "the sandbox is missing a CA certificate bundle"
		if stderrText != "" {
			message += ": " + stderrText
		}
		return &domain.AppError{
			Code:     "CA_BUNDLE_MISSING",
			Message:  message,
			NextStep: "install ca-certificates in the sandbox image or provide a CA bundle in the guest",
			ExitCode: domain.ExitPrerequisiteError,
		}
	case strings.Contains(lower, "agent check failed"), strings.Contains(lower, "not found on path"),
		strings.Contains(lower, "not executable"), strings.Contains(lower, "not a regular file"):
		message := fmt.Sprintf("agent binary %q is not available in the sandbox", binary)
		if stderrText != "" {
			message += ": " + stderrText
		}
		return &domain.AppError{
			Code:     "AGENT_NOT_FOUND",
			Message:  message,
			NextStep: fmt.Sprintf("install %q in the sandbox image or use --agent custom -- <command>", binary),
			ExitCode: domain.ExitPrerequisiteError,
		}
	case code == 127:
		return guestBinaryRequiredError()
	default:
		if stderrText == "" {
			stderrText = fmt.Sprintf("preflight exited with status %d", code)
		}
		return &domain.AppError{
			Code:     "AGENT_PREFLIGHT_FAILED",
			Message:  fmt.Sprintf("agent preflight failed for %q: %s", binary, stderrText),
			NextStep: "verify the agent installation and CA certificates in the sandbox, then retry",
			ExitCode: domain.ExitPrerequisiteError,
		}
	}
}

func (agentService *AgentService) waitForSessionReady(ctx context.Context, containerID, sock, exitFile string) (sessionStatus, error) {
	timeout := agentService.sessionPollTimeout
	if timeout <= 0 {
		timeout = defaultSessionPollTimeout
	}
	interval := agentService.sessionPollInterval
	if interval <= 0 {
		interval = defaultSessionPollInterval
	}
	deadline := time.Now().Add(timeout)
	for {
		probe, err := probeSession(ctx, agentService.runtime, containerID, sock, exitFile)
		if err != nil {
			return sessionStatus{}, err
		}
		if probe.phase != sessionProbeGone {
			return probe, nil
		}
		if !time.Now().Before(deadline) {
			return sessionStatus{}, &domain.AppError{
				Code:     "AGENT_SESSION_START_FAILED",
				Message:  "agent session did not create its socket or exit record in time",
				NextStep: "inspect the sandbox logs with beetle logs, then retry",
				ExitCode: domain.ExitRuntimeExecError,
			}
		}
		timer := time.NewTimer(interval)
		select {
		case <-ctx.Done():
			timer.Stop()
			return sessionStatus{}, ctx.Err()
		case <-timer.C:
		}
	}
}

func reconcileSessionRecord(ctx context.Context, sandboxRuntime runtime.Runtime, store state.Store, record state.SandboxRecord) (state.SandboxRecord, error) {
	sock, exitFile := sessionPathsForRecord(record)
	probe, err := probeSession(ctx, sandboxRuntime, containerIDFor(record), sock, exitFile)
	if err != nil {
		return record, err
	}
	phase := state.AgentSessionRunning
	if probe.phase != sessionProbeRunning {
		phase = state.AgentSessionExited
	}
	exitCode := cloneIntPtr(probe.exitCode)
	if phase == state.AgentSessionExited && exitCode == nil && record.SessionExitCode != nil {
		exitCode = cloneIntPtr(record.SessionExitCode)
	}
	if record.SessionPhase == phase && intPtrEqual(record.SessionExitCode, exitCode) {
		return record, nil
	}

	updated := record
	err = store.WithLock(ctx, record.ID, func(current *state.SandboxRecord) error {
		if current.SessionPhase == state.AgentSessionStarting ||
			current.SessionID != record.SessionID || current.SessionSock != record.SessionSock || current.SessionExitFile != record.SessionExitFile {
			updated = *current
			return nil
		}
		current.SessionPhase = phase
		current.SessionExitCode = cloneIntPtr(exitCode)
		current.UpdatedAt = time.Now().UTC()
		updated = *current
		return nil
	})
	if err != nil {
		return record, err
	}
	return updated, nil
}

func probeSession(ctx context.Context, sandboxRuntime runtime.Runtime, containerID, sock, exitFile string) (sessionStatus, error) {
	script := fmt.Sprintf("if [ -f %s ]; then cat %s; elif [ -S %s ]; then echo RUNNING; else echo GONE; fi",
		shellQuote(exitFile), shellQuote(exitFile), shellQuote(sock))
	var stdout bytes.Buffer
	code, err := sandboxRuntime.Exec(ctx, containerID, runtime.ExecRequest{
		Command: []string{"/bin/sh", "-c", script},
		Stdout:  &stdout,
	})
	if err != nil {
		if ctx.Err() != nil {
			return sessionStatus{}, ctx.Err()
		}
		return sessionStatus{}, &domain.AppError{
			Code:     "AGENT_SESSION_PROBE_FAILED",
			Message:  fmt.Sprintf("failed to probe agent session status: %s", safeErrorDetail(err)),
			NextStep: "verify the sandbox is running, then retry",
			ExitCode: domain.ExitRuntimeExecError,
			Err:      err,
		}
	}
	if code != 0 {
		return sessionStatus{}, &domain.AppError{
			Code:     "AGENT_SESSION_PROBE_FAILED",
			Message:  fmt.Sprintf("agent session status probe exited with status %d", code),
			NextStep: "verify the sandbox is running, then retry",
			ExitCode: domain.ExitRuntimeExecError,
		}
	}
	output := strings.TrimSpace(stdout.String())
	switch output {
	case "", "GONE":
		return sessionStatus{phase: sessionProbeGone}, nil
	case "RUNNING":
		return sessionStatus{phase: sessionProbeRunning}, nil
	}
	var exitRecord struct {
		ExitCode int `json:"exit_code"`
	}
	if err := json.Unmarshal([]byte(output), &exitRecord); err != nil {
		return sessionStatus{phase: sessionProbeExited}, nil
	}
	exitCode := exitRecord.ExitCode
	return sessionStatus{phase: sessionProbeExited, exitCode: &exitCode}, nil
}

func clearPersistedSession(ctx context.Context, store state.Store, record state.SandboxRecord) state.SandboxRecord {
	var updated state.SandboxRecord
	err := store.WithLock(ctx, record.ID, func(current *state.SandboxRecord) error {
		clearActiveSessionFields(current)
		current.UpdatedAt = time.Now().UTC()
		updated = *current
		return nil
	})
	if err != nil {
		updated = record
		clearActiveSessionFields(&updated)
	}
	return updated
}

func clearActiveSessionFields(record *state.SandboxRecord) {
	record.SessionAgent = ""
	record.SessionID = ""
	record.SessionSock = ""
	record.SessionExitFile = ""
	record.SessionPhase = ""
	record.SessionExitCode = nil
}

func sessionPathsForRecord(record state.SandboxRecord) (sock, exitFile string) {
	sock, exitFile = record.SessionSock, record.SessionExitFile
	if sock == "" && record.SessionID != "" {
		sock = guestSessionDir + "/" + record.SessionID + ".sock"
	}
	if exitFile == "" && record.SessionID != "" {
		exitFile = guestSessionDir + "/" + record.SessionID + ".exit"
	}
	return sock, exitFile
}

func agentSessionViewFromRecord(record state.SandboxRecord) AgentSessionView {
	agent := record.SessionAgent
	if agent == "" {
		agent = record.Agent
	}
	return AgentSessionView{
		SandboxID:       record.ID,
		Agent:           agent,
		SessionID:       record.SessionID,
		SessionSock:     record.SessionSock,
		SessionExitFile: record.SessionExitFile,
		SessionPhase:    record.SessionPhase,
		SessionExitCode: cloneIntPtr(record.SessionExitCode),
	}
}

func ensureSandboxRunning(ctx context.Context, sandboxRuntime runtime.Runtime, record state.SandboxRecord, nextStep string) error {
	if record.Phase != domain.PhaseRunning {
		return sandboxNotRunningError(record.ID, record.Phase, nextStep)
	}
	return requireRunningContainer(ctx, sandboxRuntime, record, nextStep)
}

func guestBinaryRequiredError() *domain.AppError {
	return &domain.AppError{
		Code:     "GUEST_BINARY_REQUIRED",
		Message:  fmt.Sprintf("the sandbox does not have the executable guest helper at %s", runtime.GuestHelperPath),
		NextStep: "recreate the sandbox after building beetle-guest-linux-arm64 (make build-guest) or set BEETLE_GUEST_BIN",
		ExitCode: domain.ExitPrerequisiteError,
	}
}

func agentSessionActiveError(sandboxID, sessionID, nextStep string) *domain.AppError {
	return &domain.AppError{
		Code:     "AGENT_SESSION_ACTIVE",
		Message:  fmt.Sprintf("sandbox %q already has active agent session %q", sandboxID, sessionID),
		NextStep: nextStep,
		ExitCode: domain.ExitError,
	}
}

func cloneIntPtr(value *int) *int {
	if value == nil {
		return nil
	}
	copied := *value
	return &copied
}

func intPtrEqual(left, right *int) bool {
	if left == nil || right == nil {
		return left == nil && right == nil
	}
	return *left == *right
}
