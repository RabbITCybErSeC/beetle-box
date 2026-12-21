package app

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"time"

	"github.com/RabbITCybErSeC/beetle-box/internal/domain"
	"github.com/RabbITCybErSeC/beetle-box/internal/state"
)

const defaultBundleEventLimit = 200

const redactedDiagnosticValue = "[REDACTED]"

var (
	secretTokenPattern        = regexp.MustCompile(`(?i)\b(?:sk|ghp|gho|ghu|ghs|github_pat|xox[abps])[-_][A-Za-z0-9_-]{8,}\b`)
	authorizationTokenPattern = regexp.MustCompile(`(?i)\b(?:bearer|basic)\s+[A-Za-z0-9._~+/=-]{8,}`)
	secretAssignmentPattern   = regexp.MustCompile(`(?i)\b(?:token|secret|password|passwd|api[_-]?key|authorization|credential|private[_-]?key|access[_-]?key)\s*[:=]\s*(?:"[^"\r\n]+"|'[^'\r\n]+'|[^\s"',;}]+)`)
)

// redactDiagnosticText scrubs secret-like tokens from free-form diagnostics before
// they are returned or written to a support bundle.
func redactDiagnosticText(text string) string {
	text = secretTokenPattern.ReplaceAllString(text, redactedDiagnosticValue)
	text = authorizationTokenPattern.ReplaceAllString(text, redactedDiagnosticValue)
	return secretAssignmentPattern.ReplaceAllString(text, redactedDiagnosticValue)
}

// redactDiagnosticValue walks decoded event fields so nested payloads and their
// map keys are scrubbed too.
func redactDiagnosticValue(value any) any {
	switch typed := value.(type) {
	case string:
		return redactDiagnosticText(typed)
	case map[string]any:
		for key, item := range typed {
			scrubbedKey := redactDiagnosticText(key)
			if scrubbedKey != key {
				delete(typed, key)
			}
			typed[scrubbedKey] = redactDiagnosticValue(item)
		}
		return typed
	case []any:
		for index := range typed {
			typed[index] = redactDiagnosticValue(typed[index])
		}
		return typed
	default:
		return value
	}
}

func redactSupportBundle(bundle *SupportBundle) {
	bundle.OutputPath = redactDiagnosticText(bundle.OutputPath)
	for index := range bundle.Doctor.Checks {
		bundle.Doctor.Checks[index].Name = redactDiagnosticText(bundle.Doctor.Checks[index].Name)
		bundle.Doctor.Checks[index].Detail = redactDiagnosticText(bundle.Doctor.Checks[index].Detail)
		bundle.Doctor.Checks[index].NextStep = redactDiagnosticText(bundle.Doctor.Checks[index].NextStep)
	}
	for index := range bundle.DiskUsage.Warnings {
		bundle.DiskUsage.Warnings[index] = redactDiagnosticText(bundle.DiskUsage.Warnings[index])
	}
	for index := range bundle.Sandboxes {
		sandbox := &bundle.Sandboxes[index]
		sandbox.ID = redactDiagnosticText(sandbox.ID)
		sandbox.ContainerID = redactDiagnosticText(sandbox.ContainerID)
		sandbox.Name = redactDiagnosticText(sandbox.Name)
		sandbox.Profile = redactDiagnosticText(sandbox.Profile)
		sandbox.Image = redactDiagnosticText(sandbox.Image)
		sandbox.SnapshotCommit = redactDiagnosticText(sandbox.SnapshotCommit)
		sandbox.SnapshotDir = redactDiagnosticText(sandbox.SnapshotDir)
		sandbox.WorkspacePath = redactDiagnosticText(sandbox.WorkspacePath)
		sandbox.SourceRepo = redactDiagnosticText(sandbox.SourceRepo)
		sandbox.ProxySocket = redactDiagnosticText(sandbox.ProxySocket)
		sandbox.GatewaySocket = redactDiagnosticText(sandbox.GatewaySocket)
		for hostIndex := range sandbox.NarrowedHosts {
			sandbox.NarrowedHosts[hostIndex] = redactDiagnosticText(sandbox.NarrowedHosts[hostIndex])
		}
		for credentialIndex := range sandbox.Credentials {
			sandbox.Credentials[credentialIndex] = redactDiagnosticText(sandbox.Credentials[credentialIndex])
		}
	}
	for index := range bundle.Events {
		bundle.Events[index].Message = redactDiagnosticText(bundle.Events[index].Message)
		if bundle.Events[index].Fields != nil {
			scrubbed, _ := redactDiagnosticValue(bundle.Events[index].Fields).(map[string]any)
			bundle.Events[index].Fields = scrubbed
		}
	}
}

// Check aggregates runtime and credential store health checks.
func (s *DoctorService) Check(ctx context.Context, req DoctorRequest) (DoctorReport, error) {
	if err := ctx.Err(); err != nil {
		return DoctorReport{}, err
	}

	report := DoctorReport{OK: true}

	rtHealth, rtErr := s.runtime.Doctor(ctx)
	if rtErr != nil {
		report.OK = false
		report.Checks = append(report.Checks, DoctorCheck{
			Name:     "runtime",
			Status:   "FAIL",
			Detail:   rtErr.Error(),
			NextStep: nextStepFor(rtErr, "verify Apple container runtime is installed and running"),
		})
	} else if !rtHealth.OK {
		report.OK = false
		detail := rtHealth.Detail
		if detail == "" {
			detail = "runtime reported unhealthy"
		}
		report.Checks = append(report.Checks, DoctorCheck{
			Name:     "runtime",
			Status:   "FAIL",
			Detail:   detail,
			NextStep: "inspect Apple container daemon status and retry",
		})
	} else {
		report.Checks = append(report.Checks, DoctorCheck{
			Name:   "runtime",
			Status: "OK",
			Detail: fmt.Sprintf("%s %s", rtHealth.RuntimeName, rtHealth.Version),
		})
	}

	secErr := s.secrets.Health(ctx, req.Interactive)
	if secErr != nil {
		report.OK = false
		report.Checks = append(report.Checks, DoctorCheck{
			Name:     "secrets",
			Status:   "FAIL",
			Detail:   secErr.Error(),
			NextStep: nextStepFor(secErr, "unlock the macOS Keychain or run interactively"),
		})
	} else {
		report.Checks = append(report.Checks, DoctorCheck{
			Name:   "secrets",
			Status: "OK",
			Detail: "keychain accessible",
		})
	}

	return report, nil
}

// DiskUsage returns runtime byte totals and warns if stopped sandboxes still occupy storage.
func (s *DoctorService) DiskUsage(ctx context.Context) (DiskUsageSummary, error) {
	if err := ctx.Err(); err != nil {
		return DiskUsageSummary{}, err
	}

	rtUsage, err := s.runtime.DiskUsage(ctx)
	if err != nil {
		return DiskUsageSummary{}, err
	}

	records, err := s.state.List(ctx)
	if err != nil {
		return DiskUsageSummary{}, err
	}

	// Reconcile with live runtime state so externally stopped containers are counted.
	containers, rtErr := s.runtime.List(ctx)
	livePhase := make(map[string]domain.SandboxPhase, len(containers))
	for _, c := range containers {
		livePhase[c.ID] = c.Phase
	}
	stoppedCount := 0
	for _, rec := range records {
		phase, known := livePhase[containerIDFor(rec)]
		if !known {
			phase = rec.Phase
		}
		if phase == domain.PhaseStopped {
			stoppedCount++
		}
	}

	summary := DiskUsageSummary{
		ImagesBytes:     rtUsage.ImagesBytes,
		ContainersBytes: rtUsage.ContainersBytes,
		VolumesBytes:    rtUsage.VolumesBytes,
		TotalBytes:      rtUsage.TotalBytes,
		StoppedCount:    stoppedCount,
	}
	if rtErr != nil {
		summary.Warnings = append(summary.Warnings,
			fmt.Sprintf("live sandbox state unavailable: %s", redactDiagnosticText(safeErrorDetail(rtErr))),
		)
	}
	if stoppedCount > 0 {
		summary.Warnings = append(summary.Warnings,
			fmt.Sprintf("%d sandbox(es) are stopped, consuming space; run `beetle prune` to remove stopped sandboxes", stoppedCount),
		)
	}
	return summary, nil
}

// SupportBundle builds a redacted diagnostic bundle and optionally writes it to OutputPath.
func (s *DoctorService) SupportBundle(ctx context.Context, req BundleRequest) (SupportBundle, error) {
	if err := ctx.Err(); err != nil {
		return SupportBundle{}, err
	}

	doctorReport, err := s.Check(ctx, DoctorRequest{Interactive: false})
	if err != nil {
		return SupportBundle{}, err
	}

	diskUsage, usageErr := s.DiskUsage(ctx)
	if usageErr != nil {
		diskUsage = DiskUsageSummary{
			Warnings: []string{fmt.Sprintf("disk usage unavailable: %v", usageErr)},
		}
	}

	records, err := s.state.List(ctx)
	if err != nil {
		return SupportBundle{}, err
	}

	limit := req.EventLimit
	if limit <= 0 {
		limit = defaultBundleEventLimit
	}

	var events []state.Event
	if req.SandboxID != "" {
		events, err = s.events.Tail(ctx, req.SandboxID, limit)
		if err != nil {
			return SupportBundle{}, err
		}
	} else {
		for _, rec := range records {
			tail, tailErr := s.events.Tail(ctx, rec.ID, limit)
			if tailErr != nil {
				return SupportBundle{}, tailErr
			}
			events = append(events, tail...)
		}
	}

	bundle := SupportBundle{
		GeneratedAt: time.Now().UTC(),
		Doctor:      doctorReport,
		DiskUsage:   diskUsage,
		Sandboxes:   records,
		Events:      events,
		OutputPath:  req.OutputPath,
	}
	redactSupportBundle(&bundle)

	payload, err := json.MarshalIndent(bundle, "", "  ")
	if err != nil {
		return SupportBundle{}, fmt.Errorf("marshal support bundle: %w", err)
	}
	payload = append(payload, '\n')
	bundle.PayloadJSON = string(payload)

	if req.OutputPath != "" {
		if err := os.MkdirAll(filepath.Dir(req.OutputPath), 0o700); err != nil {
			return SupportBundle{}, fmt.Errorf("create support bundle directory: %w", err)
		}
		if info, statErr := os.Lstat(req.OutputPath); statErr == nil {
			if !req.Overwrite || !info.Mode().IsRegular() {
				return SupportBundle{}, &domain.AppError{
					Code:     "OVERWRITE_REQUIRED",
					Message:  fmt.Sprintf("support bundle path %q already exists", req.OutputPath),
					NextStep: "choose a new path or pass --force to replace an existing regular file",
					ExitCode: domain.ExitApprovalRequired,
				}
			}
		}
		if err := writeFileAtomic(req.OutputPath, payload, 0o600); err != nil {
			return SupportBundle{}, fmt.Errorf("write support bundle: %w", err)
		}
	}

	return bundle, nil
}

func nextStepFor(err error, fallback string) string {
	var appErr *domain.AppError
	if errors.As(err, &appErr) && appErr != nil && appErr.NextStep != "" {
		return appErr.NextStep
	}
	return fallback
}
