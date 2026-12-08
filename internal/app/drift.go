package app

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/RabbITCybErSeC/beetle-box/internal/config"
	"github.com/RabbITCybErSeC/beetle-box/internal/domain"
	"github.com/RabbITCybErSeC/beetle-box/internal/policy"
	"github.com/RabbITCybErSeC/beetle-box/internal/state"
)

func (failure *DriftApprovalError) Error() string { return failure.cause.Error() }
func (failure *DriftApprovalError) Unwrap() error { return failure.cause }

func (service *ConfigService) DriftFor(ctx context.Context, sandboxID string) (*Drift, error) {
	record, err := service.state.Get(ctx, sandboxID)
	if err != nil {
		return nil, err
	}
	_, drift, err := currentProfile(ctx, service.config, service.policy, record)
	return drift, err
}

func (service *SandboxService) Resume(ctx context.Context, id string) (SandboxView, error) {
	return service.ResumeWithRequest(ctx, ResumeRequest{ID: id})
}

func (service *SandboxService) ResumeWithRequest(ctx context.Context, request ResumeRequest) (SandboxView, error) {
	var view SandboxView
	err := service.state.WithCredentialLock(ctx, func() error {
		var err error
		view, err = service.resumeWithRequest(ctx, request)
		return err
	})
	return view, err
}

func (service *SandboxService) resumeWithRequest(ctx context.Context, request ResumeRequest) (SandboxView, error) {
	record, err := service.state.Get(ctx, request.ID)
	if err != nil {
		return SandboxView{}, err
	}
	profile, drift, err := currentProfile(ctx, service.config, service.policy, record)
	if err != nil {
		return SandboxView{}, err
	}
	if drift == nil {
		return service.resumePinned(ctx, record, profile)
	}

	info, err := service.runtime.Inspect(ctx, containerIDFor(record))
	if err != nil {
		return SandboxView{}, err
	}
	if info.Phase == domain.PhaseRunning {
		// Approval never changes a live session, even when passed explicitly.
		// A dead proxy is still recovered, strictly at the pinned revision.
		if record.ProxySocket != "" {
			pinned, err := pinnedProfileFor(ctx, service.config, record)
			if err != nil {
				return SandboxView{}, err
			}
			return service.resumePinned(ctx, record, pinned)
		}
		view := viewFromRecord(record)
		view.Phase = domain.PhaseRunning
		return view, nil
	}
	if request.ApproveRevision != string(drift.ToHash) {
		return SandboxView{}, &DriftApprovalError{Drift: *drift, cause: &domain.AppError{
			Code: "APPROVAL_REQUIRED", Message: fmt.Sprintf("profile %q changed since it was pinned", record.Profile),
			NextStep: fmt.Sprintf("review the diff and run beetle resume %s --approve-revision %s", record.ID, drift.ToHash),
			ExitCode: domain.ExitApprovalRequired,
		}}
	}
	if info.Phase != domain.PhaseStopped {
		return SandboxView{}, &domain.AppError{Code: "SANDBOX_NOT_STOPPED", Message: "stop the sandbox before changing its pinned policy", ExitCode: domain.ExitError}
	}
	if record.ProxySocket == "" && !isOfflinePolicy(profile) {
		return SandboxView{}, &domain.AppError{
			Code: "PROXY_ATTACHMENT_REQUIRED", Message: "the sandbox was created without proxy socket attachments",
			NextStep: "create a new sandbox with the updated profile", ExitCode: domain.ExitPrerequisiteError,
		}
	}
	return service.resumeAtRevision(ctx, record, profile, drift.ToHash)
}

func (service *SandboxService) resumeAtRevision(ctx context.Context, previous state.SandboxRecord, profile policy.Profile, revision domain.RevisionHash) (SandboxView, error) {
	if previous.ProxySocket != "" {
		if err := service.proxy.Stop(ctx, previous.ID); err != nil && !hasErrorCode(err, "PROXY_NOT_RUNNING") {
			return SandboxView{}, err
		}
	}
	// A replacement worker authenticates its revision against state at startup.
	var staged state.SandboxRecord
	err := service.state.WithLock(ctx, previous.ID, func(record *state.SandboxRecord) error {
		if record.Revision != previous.Revision || !record.UpdatedAt.Equal(previous.UpdatedAt) {
			return changedResumeState()
		}
		record.Revision, record.PinnedProfile = revision, &profile
		record.Phase, record.ProxyPID = domain.PhaseStopped, 0
		record.UpdatedAt = time.Now().UTC()
		staged = *record
		return nil
	})
	if err != nil {
		return SandboxView{}, err
	}
	view, err := service.resumePinned(ctx, staged, profile)
	if err == nil {
		return view, nil
	}
	restoreError := service.state.WithLock(context.WithoutCancel(ctx), previous.ID, func(record *state.SandboxRecord) error {
		if record.Revision != staged.Revision || !record.UpdatedAt.Equal(staged.UpdatedAt) {
			return changedResumeState()
		}
		record.Revision, record.PinnedProfile = previous.Revision, previous.PinnedProfile
		record.UpdatedAt = time.Now().UTC()
		return nil
	})
	return SandboxView{}, errors.Join(err, restoreError)
}

func pinnedProfileFor(ctx context.Context, store config.Store, record state.SandboxRecord) (policy.Profile, error) {
	if record.PinnedProfile != nil {
		if err := verifyPinnedProfile(record, *record.PinnedProfile); err != nil {
			return policy.Profile{}, err
		}
		return *record.PinnedProfile, nil
	}
	file, err := store.LoadProfile(ctx, record.Profile)
	if err != nil {
		return policy.Profile{}, err
	}
	if err := verifyPinnedProfile(record, file.Policy); err != nil {
		return policy.Profile{}, err
	}
	return file.Policy, nil
}

func currentProfile(ctx context.Context, store config.Store, evaluator policy.Evaluator, record state.SandboxRecord) (policy.Profile, *Drift, error) {
	if record.PinnedProfile != nil {
		if err := verifyPinnedProfile(record, *record.PinnedProfile); err != nil {
			return policy.Profile{}, nil, err
		}
	}
	file, err := store.LoadProfile(ctx, record.Profile)
	if err != nil {
		return policy.Profile{}, nil, err
	}
	profile := file.Policy
	hash := policy.ProfileFingerprint(profile)
	if hash == record.Revision {
		return profile, nil, nil
	}
	if problems := evaluator.Validate(profile); len(problems) != 0 {
		return policy.Profile{}, nil, &domain.AppError{
			Code: "PROFILE_INVALID", Message: problems[0].Field + ": " + problems[0].Message, ExitCode: domain.ExitPolicyDenied,
		}
	}

	drift := &Drift{SandboxID: record.ID, FromHash: record.Revision, ToHash: hash, ToRate: profile.RateLimitPerMin}
	if record.PinnedProfile == nil {
		drift.PreviousUnknown, drift.Widens = true, true
		return profile, drift, nil
	}
	before := *record.PinnedProfile
	drift.FromRate = before.RateLimitPerMin
	drift.Diff = evaluator.Diff(before, profile)
	drift.Widens = drift.FromRate > 0 && (drift.ToRate == 0 || drift.ToRate > drift.FromRate)
	for _, rule := range drift.Diff.Added {
		drift.Widens = drift.Widens || (!rule.Disabled && rule.Action == policy.ActionAllow)
	}
	for _, rule := range drift.Diff.Removed {
		drift.Widens = drift.Widens || (!rule.Disabled && rule.Action == policy.ActionBlock)
	}
	for _, rule := range drift.Diff.Modified {
		for _, previous := range before.Rules {
			if previous.ID == rule.ID {
				switch {
				case previous.Disabled && rule.Disabled:
				case !previous.Disabled && rule.Disabled:
					drift.Widens = drift.Widens || previous.Action == policy.ActionBlock
				case previous.Disabled && !rule.Disabled:
					drift.Widens = drift.Widens || rule.Action == policy.ActionAllow
				default:
					drift.Widens = drift.Widens || previous.Action == policy.ActionBlock || rule.Action == policy.ActionAllow
				}
				break
			}
		}
	}
	return profile, drift, nil
}

func verifyPinnedProfile(record state.SandboxRecord, profile policy.Profile) error {
	if profile.Name != record.Profile || policy.ProfileFingerprint(profile) != record.Revision {
		return &domain.AppError{Code: "PINNED_PROFILE_INVALID", Message: "stored profile rules do not match the pinned revision", ExitCode: domain.ExitPolicyDenied}
	}
	return nil
}

func changedResumeState() error {
	return &domain.AppError{Code: "SANDBOX_STATE_CHANGED", Message: "sandbox state changed during resume", NextStep: "inspect the sandbox and retry", ExitCode: domain.ExitError}
}
