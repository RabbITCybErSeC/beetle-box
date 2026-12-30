package app

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"time"

	"github.com/RabbITCybErSeC/beetle-box/internal/domain"
	"github.com/RabbITCybErSeC/beetle-box/internal/policy"
	"github.com/RabbITCybErSeC/beetle-box/internal/proxy"
	"github.com/RabbITCybErSeC/beetle-box/internal/runtime"
	"github.com/RabbITCybErSeC/beetle-box/internal/state"
	"github.com/RabbITCybErSeC/beetle-box/internal/workspace"
)

const (
	offlineProfileName = "offline"
	defaultStopTimeout = 10 * time.Second
)

// defaultKeepAliveCommand keeps the microVM running so snapshot import and exec work
// even when the image's default command (e.g. alpine's /bin/sh) would exit on EOF.
var defaultKeepAliveCommand = []string{"/bin/sh", "-c", "mkdir -p /workspace && exec tail -f /dev/null"}

// Create provisions a new isolated sandbox or reuses an identical named sandbox.
func (sandboxService *SandboxService) Create(ctx context.Context, req CreateSandboxRequest) (CreateSandboxResult, error) {
	if len(req.Credentials) == 0 {
		return sandboxService.create(ctx, req)
	}
	var result CreateSandboxResult
	err := sandboxService.state.WithCredentialLock(ctx, func() error {
		var err error
		result, err = sandboxService.create(ctx, req)
		return err
	})
	return result, err
}

func (s *SandboxService) create(ctx context.Context, req CreateSandboxRequest) (CreateSandboxResult, error) {
	validation, err := s.validateCreate(ctx, req)
	if err != nil {
		return CreateSandboxResult{}, err
	}
	if len(validation.problems) > 0 {
		return CreateSandboxResult{}, validation.problems[0].err
	}
	names := canonicalCredentialNames(req.Credentials)
	routes, err := BuildCredentialRoutes(ctx, s.secrets, names)
	if err != nil {
		return CreateSandboxResult{}, err
	}
	if record := validation.reusable; record != nil {
		if !slices.Equal(names, canonicalCredentialNames(record.Credentials)) {
			return CreateSandboxResult{}, credentialError("SANDBOX_NAME_COLLISION",
				"the named sandbox has different credential grants; update them explicitly", domain.ExitUsage)
		}
		view, _ := s.Inspect(ctx, record.ID)
		if view.ID == "" {
			view = viewFromRecord(*record)
		}
		return CreateSandboxResult{Sandbox: view, Reused: true}, nil
	}
	profileName, image, repoAbs := validation.profileName, validation.image, validation.repoPath

	sandboxID := newID("sb")
	snap, err := s.workspace.PrepareSnapshot(ctx, workspace.SnapshotRequest{
		SandboxID:       sandboxID,
		RepoPath:        repoAbs,
		Commit:          validation.commit,
		ExcludePatterns: req.ExcludePatterns,
	})
	if err != nil {
		return CreateSandboxResult{}, err
	}

	revision := policyRevisionFor(validation.profile)
	removeSnapshot := func() { _ = os.RemoveAll(snap.SnapshotDir) }

	var proxyPID int
	var proxySock, gatewaySock, guestBinaryPath string
	var token domain.SecretValue
	proxyStarted := false
	if !isOfflinePolicy(validation.profile) || len(routes) != 0 {
		socketRoot := req.ProxySocketDir
		if socketRoot == "" {
			socketRoot = s.proxySocketRoot
		}
		if socketRoot == "" {
			removeSnapshot()
			return CreateSandboxResult{}, &domain.AppError{
				Code:     "PROXY_SOCKET_DIR_REQUIRED",
				Message:  fmt.Sprintf("profile %q allows egress but no private proxy socket directory was provided", profileName),
				ExitCode: domain.ExitPrerequisiteError,
			}
		}
		if !executableGuestBinary(s.guestBinaryPath) {
			removeSnapshot()
			return CreateSandboxResult{}, &domain.AppError{
				Code: "GUEST_BINARY_REQUIRED", Message: "networked profiles need the executable Linux ARM64 guest helper",
				NextStep: "place beetle-guest-linux-arm64 next to beetle or set BEETLE_GUEST_BIN", ExitCode: domain.ExitPrerequisiteError,
			}
		}
		socketRoot, err = filepath.Abs(socketRoot)
		if err != nil {
			removeSnapshot()
			return CreateSandboxResult{}, err
		}
		guestBinaryPath = s.guestBinaryPath
		sockDir := filepath.Join(socketRoot, sandboxID)
		proxySock = filepath.Join(sockDir, "proxy.sock")
		gatewaySock = filepath.Join(sockDir, "gateway.sock")
		// The worker will not bind egress until it can verify the pinned record.
		var record state.SandboxRecord
		err = s.state.WithLock(ctx, sandboxID, func(rec *state.SandboxRecord) error {
			rec.Name = req.Name
			rec.Profile = profileName
			rec.Image = image
			rec.Agent = req.Agent
			rec.Phase = domain.PhasePreparing
			rec.Revision = revision.Hash
			rec.PinnedProfile = &validation.profile
			rec.ProxySocket = proxySock
			rec.GatewaySocket = gatewaySock
			rec.Credentials = names
			record = *rec
			return nil
		})
		if err != nil {
			removeSnapshot()
			return CreateSandboxResult{}, err
		}
		var handle proxy.Handle
		handle, token, err = s.startPinnedProxy(ctx, record, revision, routes)
		if err != nil {
			removeSnapshot()
			if s.proxy.Stop(context.Background(), sandboxID) == nil {
				_ = removeProxyRunDir(sandboxID, proxySock)
			}
			_ = s.state.Delete(context.Background(), sandboxID)
			return CreateSandboxResult{}, err
		}
		proxyPID = handle.PID
		proxyStarted = true
	} else if req.GuestBinaryDir == "" && executableGuestBinary(s.guestBinaryPath) {
		// Offline sandboxes keep NetworkNone and no sockets, but still attach the
		// read-only guest helper so preflight, supervise, and attach can work.
		guestBinaryPath = s.guestBinaryPath
	}

	var containerID string
	rollback := func() {
		if containerID != "" {
			_ = s.runtime.Remove(context.Background(), containerID, true)
		}
		if proxyStarted && s.proxy.Stop(context.Background(), sandboxID) == nil {
			_ = removeProxyRunDir(sandboxID, proxySock)
		}
		removeSnapshot()
		_ = s.state.Delete(context.Background(), sandboxID)
	}

	command := req.Command
	if len(command) == 0 {
		command = defaultKeepAliveCommand
	}

	var guestEnv map[string]string
	guestBinaryDir := req.GuestBinaryDir
	if proxyStarted {
		guestEnv = proxyGuestEnv()
		guestBinaryDir = ""
	}
	info, err := s.runtime.Create(ctx, runtime.ContainerSpec{
		ID:              sandboxID,
		Name:            req.Name,
		Image:           image,
		Command:         command,
		Env:             guestEnv,
		ProxySocket:     proxySock,
		GatewaySocket:   gatewaySock,
		GuestBinaryDir:  guestBinaryDir,
		GuestBinaryPath: guestBinaryPath,
		WorkDir:         "/workspace",
		CPUs:            req.CPUs,
		MemoryMB:        req.MemoryMB,
		Network:         runtime.NetworkNone,
		Labels: map[string]string{
			"beetle.sandbox_id": sandboxID,
			"beetle.profile":    profileName,
		},
	})
	if err != nil {
		rollback()
		return CreateSandboxResult{}, err
	}
	containerID = info.ID

	if err := s.runtime.Start(ctx, containerID); err != nil {
		rollback()
		return CreateSandboxResult{}, err
	}
	if proxyStarted {
		if err := s.startForwarder(ctx, containerID); err != nil {
			rollback()
			return CreateSandboxResult{}, err
		}
	}
	if len(routes) > 0 {
		if err := s.writeGuestCredentialToken(ctx, containerID, token); err != nil {
			rollback()
			return CreateSandboxResult{}, err
		}
	}

	if err := s.streamSnapshotToGuest(ctx, containerID, snap); err != nil {
		rollback()
		return CreateSandboxResult{}, err
	}

	now := time.Now().UTC()
	var saved state.SandboxRecord
	err = s.state.WithLock(ctx, sandboxID, func(rec *state.SandboxRecord) error {
		rec.ContainerID = containerID
		rec.Name = req.Name
		rec.Profile = profileName
		rec.Image = image
		rec.Agent = req.Agent
		rec.Phase = domain.PhaseRunning
		rec.Revision = revision.Hash
		rec.PinnedProfile = &validation.profile
		rec.SnapshotCommit = snap.Commit
		rec.SnapshotDir = snap.SnapshotDir
		rec.WorkspacePath = repoAbs
		rec.SourceRepo = repoAbs
		rec.CPUs = req.CPUs
		rec.MemoryMB = req.MemoryMB
		rec.ProxyPID = proxyPID
		rec.ProxySocket = proxySock
		rec.GatewaySocket = gatewaySock
		rec.Credentials = names
		rec.CreatedAt = now
		rec.UpdatedAt = now
		saved = *rec
		return nil
	})
	if err != nil {
		rollback()
		return CreateSandboxResult{}, err
	}

	s.appendEvent(ctx, sandboxID, "info", "sandbox.created", "sandbox created", map[string]any{
		"profile": profileName,
		"commit":  snap.Commit,
	})

	return CreateSandboxResult{
		Sandbox: viewFromRecord(saved),
		Reused:  false,
	}, nil
}

// List returns all persisted sandboxes reconciled with live runtime state.
func (s *SandboxService) List(ctx context.Context) ([]SandboxView, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	records, err := s.state.List(ctx)
	if err != nil {
		return nil, err
	}

	containers, rtErr := s.runtime.List(ctx)
	byID := make(map[string]runtime.ContainerInfo, len(containers))
	if rtErr == nil {
		for _, c := range containers {
			byID[c.ID] = c
		}
	}

	views := make([]SandboxView, 0, len(records))
	for _, rec := range records {
		views = append(views, s.reconcileRecord(ctx, rec, byID, rtErr))
	}
	return views, nil
}

// Inspect returns a single sandbox reconciled with live runtime state.
func (s *SandboxService) Inspect(ctx context.Context, id string) (SandboxView, error) {
	if err := ctx.Err(); err != nil {
		return SandboxView{}, err
	}
	rec, err := s.state.Get(ctx, id)
	if err != nil {
		return SandboxView{}, err
	}

	cid := containerIDFor(rec)
	info, rtErr := s.runtime.Inspect(ctx, cid)
	byID := make(map[string]runtime.ContainerInfo, 1)
	if rtErr == nil {
		byID[cid] = info
	}
	return s.reconcileRecord(ctx, rec, byID, rtErr), nil
}

// Stop halts a running sandbox and its host proxy.
func (sandboxService *SandboxService) Stop(ctx context.Context, id string) (SandboxView, error) {
	var view SandboxView
	err := sandboxService.state.WithCredentialLock(ctx, func() error {
		var err error
		view, err = sandboxService.stop(ctx, id)
		return err
	})
	return view, err
}

func (s *SandboxService) stop(ctx context.Context, id string) (SandboxView, error) {
	if err := ctx.Err(); err != nil {
		return SandboxView{}, err
	}
	rec, err := s.state.Get(ctx, id)
	if err != nil {
		return SandboxView{}, err
	}

	if err := s.runtime.Stop(ctx, containerIDFor(rec), defaultStopTimeout); err != nil {
		return SandboxView{}, err
	}
	if rec.ProxySocket != "" {
		if err := s.proxy.Stop(ctx, rec.ID); err != nil && !hasErrorCode(err, "PROXY_NOT_RUNNING") {
			return SandboxView{}, err
		}
	}

	var updated state.SandboxRecord
	err = s.state.WithLock(ctx, rec.ID, func(dst *state.SandboxRecord) error {
		dst.Phase = domain.PhaseStopped
		dst.ProxyPID = 0
		clearActiveSessionFields(dst)
		dst.UpdatedAt = time.Now().UTC()
		updated = *dst
		return nil
	})
	if err != nil {
		return SandboxView{}, err
	}

	s.appendEvent(ctx, rec.ID, "info", "sandbox.stopped", "sandbox stopped", nil)
	return viewFromRecord(updated), nil
}

func (service *SandboxService) resumePinned(ctx context.Context, record state.SandboxRecord, profile policy.Profile) (SandboxView, error) {
	if err := ctx.Err(); err != nil {
		return SandboxView{}, err
	}
	if err := verifyPinnedProfile(record, profile); err != nil {
		return SandboxView{}, err
	}

	var proxyPID int
	var token domain.SecretValue
	routes, err := BuildCredentialRoutes(ctx, service.secrets, record.Credentials)
	if err != nil {
		return SandboxView{}, err
	}
	if len(routes) > 0 && (record.ProxySocket == "" || record.GatewaySocket == "") {
		return SandboxView{}, credentialError("CREDENTIAL_GATEWAY_UNAVAILABLE", "sandbox has incomplete gateway mounts", domain.ExitPrerequisiteError)
	}
	proxyStarted := false
	containerID := containerIDFor(record)
	if record.ProxySocket != "" {
		revision := policyRevisionFor(profile)
		info, inspectErr := service.runtime.Inspect(ctx, containerID)
		if inspectErr == nil && info.Phase == domain.PhaseRunning {
			status, statusErr := service.proxy.Status(ctx, record.ID)
			// A live narrow changes the effective Revision; PinnedRevision stays at the approved profile.
			isPinned := status.PinnedRevision == record.Revision || (status.PinnedRevision == "" && status.Revision == record.Revision)
			if statusErr == nil && status.Running && status.SandboxID == record.ID && isPinned {
				if record.PinnedProfile == nil {
					if err := service.state.WithLock(ctx, record.ID, func(latest *state.SandboxRecord) error {
						if latest.Revision != record.Revision || !latest.UpdatedAt.Equal(record.UpdatedAt) {
							return changedResumeState()
						}
						latest.PinnedProfile = &profile
						return nil
					}); err != nil {
						return SandboxView{}, err
					}
				}
				view := viewFromRecord(record)
				view.Phase = info.Phase
				view.ProxyPID = status.PID
				return view, nil
			}
			// Restart the VM so no guest can connect before persisted blocks are reapplied.
			if err := service.runtime.Stop(ctx, containerID, defaultStopTimeout); err != nil {
				return SandboxView{}, err
			}
		}
		var handle proxy.Handle
		handle, token, err = service.startPinnedProxy(ctx, record, revision, routes)
		if err != nil {
			return SandboxView{}, err
		}
		proxyPID = handle.PID
		proxyStarted = true
	}
	rollback := func() {
		if proxyStarted {
			_ = service.proxy.Stop(context.Background(), record.ID)
		}
	}

	if err := service.runtime.Start(ctx, containerID); err != nil {
		rollback()
		return SandboxView{}, err
	}
	if proxyStarted {
		if err := service.startForwarder(ctx, containerID); err != nil {
			_ = service.runtime.Stop(context.Background(), containerID, defaultStopTimeout)
			rollback()
			return SandboxView{}, err
		}
	}
	if len(routes) > 0 {
		if err := service.writeGuestCredentialToken(ctx, containerID, token); err != nil {
			_ = service.runtime.Stop(context.Background(), containerID, defaultStopTimeout)
			rollback()
			return SandboxView{}, err
		}
	}

	var updated state.SandboxRecord
	err = service.state.WithLock(ctx, record.ID, func(latest *state.SandboxRecord) error {
		if latest.Revision != record.Revision || !latest.UpdatedAt.Equal(record.UpdatedAt) {
			return changedResumeState()
		}
		latest.Phase = domain.PhaseRunning
		latest.ProxyPID = proxyPID
		latest.PinnedProfile = &profile
		clearActiveSessionFields(latest)
		latest.UpdatedAt = time.Now().UTC()
		updated = *latest
		return nil
	})
	if err != nil {
		_ = service.runtime.Stop(context.WithoutCancel(ctx), containerID, defaultStopTimeout)
		rollback()
		return SandboxView{}, err
	}

	service.appendEvent(ctx, record.ID, "info", "sandbox.resumed", "sandbox resumed", nil)
	return viewFromRecord(updated), nil
}

// Remove deletes a sandbox after enforcing consent. A container already deleted
// outside Beetle Box does not block cleanup of proxy, secrets, snapshot, and state.
func (s *SandboxService) Remove(ctx context.Context, req RemoveSandboxRequest) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := requireConsent(req.Force, "remove sandbox"); err != nil {
		return err
	}
	return s.removeSandbox(ctx, req.ID, req.Force)
}

func (sandboxService *SandboxService) removeSandbox(ctx context.Context, id string, forceRuntime bool) error {
	return sandboxService.state.WithCredentialLock(ctx, func() error { return sandboxService.removeSandboxLocked(ctx, id, forceRuntime) })
}

func (s *SandboxService) removeSandboxLocked(ctx context.Context, id string, forceRuntime bool) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	rec, err := s.state.Get(ctx, id)
	if err != nil {
		return err
	}

	// Prune must not touch the proxy or other resources if the runtime refuses deletion.
	if !forceRuntime {
		if err := s.removeContainer(ctx, rec, false); err != nil {
			return err
		}
	}
	if rec.ProxySocket != "" {
		if err := s.proxy.Stop(ctx, rec.ID); err != nil && !hasErrorCode(err, "PROXY_NOT_RUNNING") {
			return err
		}
	}
	if forceRuntime {
		if err := s.removeContainer(ctx, rec, forceRuntime); err != nil {
			return err
		}
	}
	if err := s.secrets.DeleteBySandbox(ctx, rec.ID); err != nil {
		return err
	}
	if rec.SnapshotDir != "" {
		if err := os.RemoveAll(rec.SnapshotDir); err != nil {
			return fmt.Errorf("remove snapshot directory: %w", err)
		}
	}
	if rec.ProxySocket != "" {
		if err := removeProxyRunDir(rec.ID, rec.ProxySocket); err != nil {
			return err
		}
	}
	// No per-sandbox event after this point: the event log lives in the deleted state directory.
	return s.state.Delete(ctx, rec.ID)
}

func (s *SandboxService) removeContainer(ctx context.Context, rec state.SandboxRecord, force bool) error {
	err := s.runtime.Remove(ctx, containerIDFor(rec), force)
	if hasErrorCode(err, "CONTAINER_NOT_FOUND") {
		return nil
	}
	return err
}

// Prune lists or removes stopped sandboxes only, failing closed under --no-input without --force.
func (s *SandboxService) Prune(ctx context.Context, req PruneRequest) (PruneResult, error) {
	if err := ctx.Err(); err != nil {
		return PruneResult{}, err
	}

	views, err := s.List(ctx)
	if err != nil {
		return PruneResult{}, err
	}

	var result PruneResult
	if len(req.IDs) == 0 {
		for _, sandbox := range views {
			if sandbox.Phase == domain.PhaseStopped {
				result.Candidates = append(result.Candidates, sandbox)
			}
		}
	} else {
		stopped := make(map[string]SandboxView)
		for _, sandbox := range views {
			if sandbox.Phase == domain.PhaseStopped {
				stopped[sandbox.ID] = sandbox
			}
		}
		seen := make(map[string]bool)
		for _, id := range req.IDs {
			if seen[id] {
				continue
			}
			seen[id] = true
			if sandbox, ok := stopped[id]; ok {
				result.Candidates = append(result.Candidates, sandbox)
			} else {
				result.Skipped = append(result.Skipped, id)
			}
		}
	}

	if req.DryRun {
		return result, nil
	}
	if err := requireConsent(req.Force, "prune stopped sandboxes"); err != nil {
		return PruneResult{}, err
	}

	result.Removed = make([]string, 0, len(result.Candidates))
	for _, sandbox := range result.Candidates {
		if err := s.removeSandbox(ctx, sandbox.ID, false); err != nil {
			var runtimeError *domain.AppError
			// A nonzero delete exit is sandbox-specific. A failure to run the CLI
			// carries a cause and still aborts the batch.
			if errors.As(err, &runtimeError) && (runtimeError.Code == runtime.CodeContainerRunning ||
				(runtimeError.Code == "RUNTIME_COMMAND_FAILED" && runtimeError.Err == nil)) {
				result.Skipped = append(result.Skipped, sandbox.ID)
				continue
			}
			return result, err
		}
		result.Removed = append(result.Removed, sandbox.ID)
	}

	return result, nil
}

// Reset restores a sandbox's /workspace from its trusted baseline snapshot.
func (s *SandboxService) Reset(ctx context.Context, req ResetSandboxRequest) (SandboxView, error) {
	if err := ctx.Err(); err != nil {
		return SandboxView{}, err
	}
	if err := requireConsent(req.Force, "reset sandbox workspace"); err != nil {
		return SandboxView{}, err
	}

	rec, err := s.state.Get(ctx, req.ID)
	if err != nil {
		return SandboxView{}, err
	}
	if rec.SnapshotDir == "" {
		return SandboxView{}, &domain.AppError{
			Code:     "MISSING_SNAPSHOT",
			Message:  fmt.Sprintf("sandbox %q has no recorded baseline snapshot", rec.ID),
			ExitCode: domain.ExitError,
		}
	}
	if err := requireRunningContainer(ctx, s.runtime, rec, "resume the sandbox, then retry the reset"); err != nil {
		return SandboxView{}, err
	}
	if rec.SessionID != "" && rec.SessionPhase == state.AgentSessionStarting {
		return SandboxView{}, agentSessionActiveError(rec.ID, rec.SessionID, "wait for the starting session or stop the sandbox before resetting")
	}
	if rec.SessionID != "" && rec.SessionPhase == state.AgentSessionRunning {
		reconciled, err := reconcileSessionRecord(ctx, s.runtime, s.state, rec)
		if err != nil {
			return SandboxView{}, err
		}
		rec = reconciled
		if rec.SessionPhase == state.AgentSessionRunning {
			return SandboxView{}, agentSessionActiveError(rec.ID, rec.SessionID, "exit the running agent session or stop the sandbox before resetting")
		}
	}

	snap := workspace.Snapshot{
		SandboxID:   rec.ID,
		RepoPath:    rec.WorkspacePath,
		Commit:      rec.SnapshotCommit,
		SnapshotDir: rec.SnapshotDir,
	}
	// Open the snapshot before clearing so an unreadable baseline never destroys /workspace.
	archive, err := s.workspace.ArchiveStream(ctx, snap)
	if err != nil {
		return SandboxView{}, err
	}
	// Clear agent-created files and symlinks so the baseline is restored exactly.
	if err := s.clearGuestWorkspace(ctx, containerIDFor(rec)); err != nil {
		_ = archive.Close()
		return SandboxView{}, err
	}
	if err := s.streamArchiveToGuest(ctx, containerIDFor(rec), archive); err != nil {
		return SandboxView{}, err
	}
	if rec.SessionID != "" || rec.SessionAgent != "" || rec.SessionSock != "" || rec.SessionExitFile != "" ||
		rec.SessionPhase != "" || rec.SessionExitCode != nil {
		if err := s.state.WithLock(ctx, rec.ID, func(current *state.SandboxRecord) error {
			if current.SessionPhase == state.AgentSessionRunning || current.SessionPhase == state.AgentSessionStarting {
				return agentSessionActiveError(current.ID, current.SessionID, "exit the running agent session or stop the sandbox before resetting")
			}
			clearActiveSessionFields(current)
			current.UpdatedAt = time.Now().UTC()
			return nil
		}); err != nil {
			return SandboxView{}, err
		}
	}

	s.appendEvent(ctx, rec.ID, "info", "sandbox.reset", "sandbox workspace reset to baseline snapshot", nil)
	return s.Inspect(ctx, rec.ID)
}

// Exec runs a command inside a running sandbox and preserves the guest exit code verbatim.
func (s *SandboxService) Exec(ctx context.Context, req ExecRequest) (int, error) {
	if err := ctx.Err(); err != nil {
		return domain.ExitRuntimeExecError, err
	}
	rec, err := s.state.Get(ctx, req.SandboxID)
	if err != nil {
		return domain.ExitRuntimeExecError, execInspectFailedError(req.SandboxID, err)
	}
	if err := requireRunningContainer(ctx, s.runtime, rec, "resume or start the sandbox before executing commands"); err != nil {
		return domain.ExitRuntimeExecError, execInspectFailedError(req.SandboxID, err)
	}

	code, err := s.runtime.Exec(ctx, containerIDFor(rec), runtime.ExecRequest{
		Command: req.Command,
		Env:     req.Env,
		WorkDir: req.WorkDir,
		Stdin:   req.Stdin,
		Stdout:  req.Stdout,
		Stderr:  req.Stderr,
		TTY:     req.TTY,
	})
	if err != nil {
		return domain.ExitRuntimeExecError, err
	}
	return code, nil
}

// Logs streams container logs for the sandbox.
func (s *SandboxService) Logs(ctx context.Context, req LogsRequest) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if req.Out == nil {
		return &domain.AppError{
			Code:     "INVALID_ARGUMENT",
			Message:  "log output writer must not be nil",
			ExitCode: domain.ExitUsage,
		}
	}
	rec, err := s.state.Get(ctx, req.SandboxID)
	if err != nil {
		return err
	}
	return s.runtime.StreamLogs(ctx, containerIDFor(rec), runtime.LogOptions{
		Follow:      req.Follow,
		Tail:        req.Tail,
		SkipHistory: req.SkipHistory,
		Since:       req.Since,
		Timestamps:  req.Timestamps,
	}, req.Out)
}

// Stats returns live resource statistics for the sandbox container.
func (s *SandboxService) Stats(ctx context.Context, id string) (runtime.ResourceStats, error) {
	if err := ctx.Err(); err != nil {
		return runtime.ResourceStats{}, err
	}
	rec, err := s.state.Get(ctx, id)
	if err != nil {
		return runtime.ResourceStats{}, err
	}
	return s.runtime.Stats(ctx, containerIDFor(rec))
}

// Activity returns the most recent redacted events for a known sandbox, oldest first.
func (s *SandboxService) Activity(ctx context.Context, sandboxID string, limit int) ([]ActivityEvent, error) {
	if _, err := s.state.Get(ctx, sandboxID); err != nil {
		return nil, err
	}
	return s.events.Tail(ctx, sandboxID, limit)
}

func (s *SandboxService) clearGuestWorkspace(ctx context.Context, containerID string) error {
	code, err := s.runtime.Exec(ctx, containerID, runtime.ExecRequest{
		Command: []string{"find", defaultGuestWorkspace, "-mindepth", "1", "-maxdepth", "1", "-exec", "rm", "-rf", "--", "{}", "+"},
	})
	if err != nil || code != 0 {
		return &domain.AppError{
			Code:     "WORKSPACE_CLEAR_FAILED",
			Message:  fmt.Sprintf("failed to clear %s before reset (status %d)", defaultGuestWorkspace, code),
			NextStep: "ensure the sandbox is running, then retry the reset",
			ExitCode: domain.ExitRuntimeExecError,
			Err:      err,
		}
	}
	return nil
}

func (s *SandboxService) streamSnapshotToGuest(ctx context.Context, containerID string, snap workspace.Snapshot) error {
	archive, err := s.workspace.ArchiveStream(ctx, snap)
	if err != nil {
		return err
	}
	return s.streamArchiveToGuest(ctx, containerID, archive)
}

func (s *SandboxService) streamArchiveToGuest(ctx context.Context, containerID string, archive io.ReadCloser) error {
	defer archive.Close()

	code, err := s.runtime.Exec(ctx, containerID, runtime.ExecRequest{
		Command: []string{"tar", "-xf", "-", "-C", "/workspace"},
		Stdin:   archive,
	})
	if err != nil {
		return &domain.AppError{
			Code:     "SNAPSHOT_STREAM_FAILED",
			Message:  "failed to stream snapshot into /workspace",
			ExitCode: domain.ExitRuntimeExecError,
			Err:      err,
		}
	}
	if code != 0 {
		return &domain.AppError{
			Code:     "SNAPSHOT_EXTRACT_FAILED",
			Message:  fmt.Sprintf("guest tar extraction exited with status %d", code),
			ExitCode: domain.ExitRuntimeExecError,
		}
	}
	return nil
}

func (s *SandboxService) appendEvent(ctx context.Context, sandboxID, level, kind, msg string, fields map[string]any) {
	appendAppEvent(ctx, s.events, sandboxID, level, kind, msg, fields)
}

func appendAppEvent(ctx context.Context, events state.EventSink, sandboxID, level, kind, message string, fields map[string]any) {
	_ = events.Append(ctx, state.Event{
		ID:        newID("ev"),
		SandboxID: sandboxID,
		Timestamp: time.Now().UTC(),
		Level:     level,
		Source:    "app",
		Kind:      kind,
		Message:   message,
		Fields:    fields,
	})
}

func (s *SandboxService) reconcileRecord(ctx context.Context, rec state.SandboxRecord, byID map[string]runtime.ContainerInfo, rtErr error) SandboxView {
	view := viewFromRecord(rec)
	profile, profileErr := s.config.LoadProfile(ctx, rec.Profile)
	if profileErr != nil {
		view.Warnings = append(view.Warnings, fmt.Sprintf("profile %q unavailable: %s", rec.Profile, safeErrorDetail(profileErr)))
	} else {
		view.Drift = policy.ProfileFingerprint(profile.Policy) != rec.Revision
	}
	if rtErr != nil {
		view.Phase = domain.PhaseUnknown
		view.Warnings = append(view.Warnings, fmt.Sprintf("runtime unreachable: %v", rtErr))
		return view
	}
	info, ok := byID[containerIDFor(rec)]
	if !ok {
		view.Phase = domain.PhaseUnknown
		view.Warnings = append(view.Warnings, "container not found in runtime")
		if rec.SessionID != "" && (rec.SessionPhase == state.AgentSessionRunning || rec.SessionPhase == state.AgentSessionStarting) {
			applySessionFields(&view, clearPersistedSession(ctx, s.state, rec))
		}
		return view
	}
	view.Phase = info.Phase
	if info.Phase == domain.PhaseRunning {
		if rec.SessionID != "" && rec.SessionPhase == state.AgentSessionRunning {
			if updated, err := reconcileSessionRecord(ctx, s.runtime, s.state, rec); err == nil {
				applySessionFields(&view, updated)
			}
		}
	} else if rec.SessionID != "" && (rec.SessionPhase == state.AgentSessionRunning || rec.SessionPhase == state.AgentSessionStarting) {
		applySessionFields(&view, clearPersistedSession(ctx, s.state, rec))
	}
	if info.Phase == domain.PhaseRunning && rec.ProxySocket != "" {
		status, err := s.proxy.Status(ctx, rec.ID)
		view.ProxyPID = 0
		if err != nil || !status.Running || status.SandboxID != rec.ID {
			view.Warnings = append(view.Warnings, "PROXY_DOWN: resume to restart the proxy")
		} else {
			view.ProxyPID = status.PID
		}
	}
	return view
}

func applySessionFields(view *SandboxView, record state.SandboxRecord) {
	view.SessionAgent = record.SessionAgent
	view.SessionID = record.SessionID
	view.SessionSock = record.SessionSock
	view.SessionExitFile = record.SessionExitFile
	view.SessionPhase = record.SessionPhase
	view.SessionExitCode = cloneIntPtr(record.SessionExitCode)
	view.UpdatedAt = record.UpdatedAt
}

func proxyGuestEnv() map[string]string {
	const proxyURL = "http://127.0.0.1:3128"
	// curl intentionally ignores uppercase HTTP_PROXY.
	return map[string]string{"HTTP_PROXY": proxyURL, "HTTPS_PROXY": proxyURL, "NO_PROXY": "localhost,127.0.0.1", "http_proxy": proxyURL}
}

func (s *SandboxService) startForwarder(ctx context.Context, id string) error {
	code, err := s.runtime.Exec(ctx, id, runtime.ExecRequest{
		Command: []string{runtime.GuestHelperPath, "forward", "--proxy-sock", runtime.GuestProxySocket, "--gateway-sock", runtime.GuestGatewaySocket},
		Detach:  true,
	})
	if err != nil || code != 0 {
		return &domain.AppError{
			Code: "GUEST_FORWARD_FAILED", Message: fmt.Sprintf("guest proxy forwarder failed to start (status %d)", code),
			ExitCode: domain.ExitRuntimeExecError, Err: err,
		}
	}
	return nil
}

func removeProxyRunDir(id, socket string) error {
	runDir := filepath.Dir(socket)
	if !filepath.IsAbs(runDir) || filepath.Base(runDir) != id || filepath.Base(socket) != "proxy.sock" {
		return fmt.Errorf("refusing to remove unexpected proxy run directory")
	}
	return os.RemoveAll(runDir)
}

func viewFromRecord(rec state.SandboxRecord) SandboxView {
	return SandboxView{
		ID:              rec.ID,
		ContainerID:     rec.ContainerID,
		Name:            rec.Name,
		Profile:         rec.Profile,
		Image:           rec.Image,
		Agent:           rec.Agent,
		SessionAgent:    rec.SessionAgent,
		SessionID:       rec.SessionID,
		SessionSock:     rec.SessionSock,
		SessionExitFile: rec.SessionExitFile,
		SessionPhase:    rec.SessionPhase,
		SessionExitCode: cloneIntPtr(rec.SessionExitCode),
		Phase:           rec.Phase,
		Revision:        rec.Revision,
		SnapshotCommit:  rec.SnapshotCommit,
		SnapshotDir:     rec.SnapshotDir,
		WorkspacePath:   rec.WorkspacePath,
		CPUs:            rec.CPUs,
		MemoryMB:        rec.MemoryMB,
		SourceRepo:      rec.SourceRepo,
		ProxyPID:        rec.ProxyPID,
		ProxySocket:     rec.ProxySocket,
		GatewaySocket:   rec.GatewaySocket,
		Credentials:     slices.Clone(rec.Credentials),
		CreatedAt:       rec.CreatedAt,
		UpdatedAt:       rec.UpdatedAt,
	}
}

func containerIDFor(rec state.SandboxRecord) string {
	if rec.ContainerID != "" {
		return rec.ContainerID
	}
	return rec.ID
}

// requireRunningContainer reconciles persisted metadata with the live runtime so an
// out-of-band VM stop fails fast instead of running guest commands against a dead container.
func requireRunningContainer(ctx context.Context, rt runtime.Runtime, rec state.SandboxRecord, nextStep string) error {
	info, err := rt.Inspect(ctx, containerIDFor(rec))
	if err != nil {
		if hasErrorCode(err, "CONTAINER_NOT_FOUND") {
			return &domain.AppError{
				Code:     "CONTAINER_NOT_FOUND",
				Message:  fmt.Sprintf("sandbox %q container no longer exists", rec.ID),
				NextStep: "remove or recreate the sandbox",
				ExitCode: domain.ExitError,
				Err:      err,
			}
		}
		return &domain.AppError{
			Code:     "SANDBOX_INSPECT_FAILED",
			Message:  fmt.Sprintf("cannot inspect sandbox %q: %s", rec.ID, safeErrorDetail(err)),
			NextStep: "verify the Apple container runtime is running, then retry",
			ExitCode: domain.ExitError,
			Err:      err,
		}
	}
	if info.Phase != domain.PhaseRunning {
		return sandboxNotRunningError(rec.ID, info.Phase, nextStep)
	}
	return nil
}

func sandboxNotRunningError(id string, phase domain.SandboxPhase, nextStep string) *domain.AppError {
	return &domain.AppError{
		Code:     "SANDBOX_NOT_RUNNING",
		Message:  fmt.Sprintf("sandbox %q is %s", id, phase),
		NextStep: nextStep,
		ExitCode: domain.ExitError,
	}
}

// requireConsent fails closed unless the caller confirmed the destructive action
// (via --force or an interactive prompt that sets Force).
func requireConsent(force bool, action string) error {
	if !force {
		return &domain.AppError{
			Code:     "APPROVAL_REQUIRED",
			Message:  fmt.Sprintf("cannot %s without confirmation", action),
			NextStep: "re-run with --force or confirm interactively",
			ExitCode: domain.ExitApprovalRequired,
		}
	}
	return nil
}

// isOfflinePolicy reports whether a profile permits no egress, so no host proxy or
// sockets may be attached to the microVM regardless of the profile's name.
func isOfflinePolicy(p policy.Profile) bool {
	for _, rule := range p.Rules {
		if rule.Action == policy.ActionAllow && !rule.Disabled {
			return false
		}
	}
	return true
}

func executableGuestBinary(path string) bool {
	if path == "" {
		return false
	}
	info, err := os.Stat(path)
	return err == nil && info.Mode().IsRegular() && info.Mode().Perm()&0o111 != 0
}

func hasErrorCode(err error, code string) bool {
	var appErr *domain.AppError
	return errors.As(err, &appErr) && appErr.Code == code
}

// execInspectFailedError keeps the diagnostic code but reports the runtime-exec exit
// code so callers see one consistent failure category for Exec.
func execInspectFailedError(sandboxID string, err error) *domain.AppError {
	var appErr *domain.AppError
	if errors.As(err, &appErr) && appErr.Code != "" {
		aligned := *appErr
		aligned.ExitCode = domain.ExitRuntimeExecError
		return &aligned
	}
	return &domain.AppError{
		Code:     "RUNTIME_EXEC_FAILED",
		Message:  fmt.Sprintf("inspect sandbox %q before exec: %s", sandboxID, safeErrorDetail(err)),
		ExitCode: domain.ExitRuntimeExecError,
		Err:      err,
	}
}

func policyRevisionFor(p policy.Profile) policy.PolicyRevision {
	return policy.PolicyRevision{
		Hash:            policy.ProfileFingerprint(p),
		ProfileName:     p.Name,
		Version:         1,
		Rules:           append([]policy.Rule(nil), p.Rules...),
		RateLimitPerMin: p.RateLimitPerMin,
		ApprovedAt:      time.Now().UTC(),
	}
}

func randomSecretToken() (domain.SecretValue, error) {
	buf := make([]byte, 32)
	if _, err := rand.Read(buf); err != nil {
		return domain.SecretValue{}, fmt.Errorf("generate gateway token: %w", err)
	}
	return domain.NewSecret(hex.EncodeToString(buf)), nil
}

func newID(prefix string) string {
	buf := make([]byte, 6)
	_, _ = rand.Read(buf)
	return fmt.Sprintf("%s-%s", prefix, hex.EncodeToString(buf))
}
