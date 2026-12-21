package app

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"testing"

	"github.com/RabbITCybErSeC/beetle-box/internal/config"
	"github.com/RabbITCybErSeC/beetle-box/internal/domain"
	"github.com/RabbITCybErSeC/beetle-box/internal/policy"
	"github.com/RabbITCybErSeC/beetle-box/internal/proxy"
	"github.com/RabbITCybErSeC/beetle-box/internal/state"
)

type revisionCheckingProxy struct {
	proxy.Controller
	store state.Store
	stops []domain.RevisionHash
}

func (controller *revisionCheckingProxy) Stop(ctx context.Context, id string) error {
	record, err := controller.store.Get(ctx, id)
	if err != nil {
		return err
	}
	controller.stops = append(controller.stops, record.Revision)
	return controller.Controller.Stop(ctx, id)
}

func (controller *revisionCheckingProxy) Start(ctx context.Context, settings proxy.StartConfig) (proxy.Handle, error) {
	record, err := controller.store.Get(ctx, settings.SandboxID)
	if err != nil {
		return proxy.Handle{}, err
	}
	status, err := controller.Controller.Status(ctx, settings.SandboxID)
	if err != nil {
		return proxy.Handle{}, err
	}
	if status.Running || record.Revision != settings.Revision.Hash || record.PinnedProfile == nil {
		return proxy.Handle{}, fmt.Errorf("old worker still active or new pin not committed")
	}
	return controller.Controller.Start(ctx, settings)
}

func TestApprovedResumeReplacesProxyAtTheExactPinnedRevision(t *testing.T) {
	harness := newTestHarness(t)
	ctx := t.Context()
	profile := config.ProfileFile{Name: "custom", Policy: policy.Profile{Name: "custom", Rules: []policy.Rule{
		{Action: policy.ActionAllow, Host: "registry.example.org", Port: 443},
	}}}
	if err := harness.cfg.SaveProfile(ctx, profile, 0); err != nil {
		t.Fatal(err)
	}
	box := createBox(t, harness, "custom-box", "custom").Sandbox
	before, err := harness.state.Get(ctx, box.ID)
	if err != nil || before.PinnedProfile == nil || policy.ProfileFingerprint(*before.PinnedProfile) != box.Revision {
		t.Fatalf("create did not persist the original policy: %v", err)
	}
	profile, err = harness.cfg.LoadProfile(ctx, "custom")
	if err != nil {
		t.Fatal(err)
	}
	profile.Policy.Rules = append(profile.Policy.Rules, policy.Rule{Action: policy.ActionAllow, Host: "pypi.org", Port: 443})
	if err := harness.cfg.SaveProfile(ctx, profile, profile.MtimeUnixNano); err != nil {
		t.Fatal(err)
	}

	request := policy.EgressRequest{Host: "pypi.org", Port: 443}
	worker := harness.proxy.startCalls[len(harness.proxy.startCalls)-1]
	if policy.NewEngine().Evaluate(worker.Revision, request).Allowed {
		t.Fatal("editing the file widened the running worker")
	}
	drift, err := harness.svcs.Config.DriftFor(ctx, box.ID)
	if err != nil || drift == nil || !drift.Widens || len(drift.Diff.Added) != 1 || drift.FromHash != box.Revision {
		t.Fatalf("unexpected drift: %+v, %v", drift, err)
	}
	if _, err := harness.svcs.Sandbox.ResumeWithRequest(ctx, ResumeRequest{ID: box.ID, ApproveRevision: string(drift.ToHash)}); err != nil ||
		len(harness.proxy.startCalls) != 1 {
		t.Fatalf("approved resume must leave a running sandbox alone: %v", err)
	}
	if _, err := harness.svcs.Sandbox.Stop(ctx, box.ID); err != nil {
		t.Fatal(err)
	}
	for _, hash := range []string{"", string(drift.FromHash)} {
		_, err := harness.svcs.Sandbox.ResumeWithRequest(ctx, ResumeRequest{ID: box.ID, ApproveRevision: hash})
		var approval *DriftApprovalError
		if !errors.As(err, &approval) || domain.ExitCodeOf(err) != domain.ExitApprovalRequired || approval.Drift.ToHash != drift.ToHash {
			t.Fatalf("resume must require approval for the exact revision: %v", err)
		}
	}
	stopped, err := harness.state.Get(ctx, box.ID)
	if err != nil || stopped.Phase != domain.PhaseStopped || stopped.Revision != box.Revision || len(harness.proxy.startCalls) != 1 {
		t.Fatalf("unapproved resume changed state or restarted proxy: %v", err)
	}

	// Simulate a worker left alive after an external stop, with the old hash still pinned.
	if _, err := harness.proxy.Start(ctx, worker); err != nil {
		t.Fatal(err)
	}
	controller := &revisionCheckingProxy{Controller: harness.proxy, store: harness.state}
	harness.svcs.Sandbox.proxy = controller
	harness.proxy.startErr = errors.New("simulated worker start failure")
	if _, err := harness.svcs.Sandbox.ResumeWithRequest(ctx, ResumeRequest{ID: box.ID, ApproveRevision: string(drift.ToHash)}); err == nil {
		t.Fatal("resume should fail when the replacement worker fails")
	}
	rolledBack, err := harness.state.Get(ctx, box.ID)
	if err != nil || rolledBack.Revision != box.Revision || rolledBack.Phase != domain.PhaseStopped {
		t.Fatalf("failed resume did not restore stopped pin: %v", err)
	}
	harness.proxy.startErr = nil
	if _, err := harness.svcs.Sandbox.ResumeWithRequest(ctx, ResumeRequest{ID: box.ID, ApproveRevision: string(drift.ToHash)}); err != nil {
		t.Fatal(err)
	}
	after, err := harness.state.Get(ctx, box.ID)
	if err != nil || after.Revision != drift.ToHash || after.PinnedProfile == nil || after.Phase != domain.PhaseRunning {
		t.Fatalf("approved resume did not pin the new revision: %v", err)
	}
	worker = harness.proxy.startCalls[len(harness.proxy.startCalls)-1]
	if len(controller.stops) == 0 || controller.stops[0] != box.Revision ||
		worker.Revision.Hash != after.Revision || !policy.NewEngine().Evaluate(worker.Revision, request).Allowed {
		t.Fatal("resume did not replace the old worker with the approved policy")
	}
}

func TestResumeBackfillsLegacyPinOnlyAfterMatchingOrApproving(t *testing.T) {
	harness := newTestHarness(t)
	ctx := t.Context()
	repo := filepath.Join(harness.rootDir, "legacy-repo")
	initGitRepo(t, repo, map[string]string{"README.md": "example"})
	box, err := harness.svcs.Sandbox.Create(ctx, CreateSandboxRequest{RepoPath: repo})
	if err != nil {
		t.Fatal(err)
	}
	for _, changed := range []bool{false, true} {
		if _, err := harness.svcs.Sandbox.Stop(ctx, box.Sandbox.ID); err != nil {
			t.Fatal(err)
		}
		if err := harness.state.WithLock(ctx, box.Sandbox.ID, func(record *state.SandboxRecord) error {
			record.PinnedProfile = nil
			if changed {
				record.Revision = "sha256:legacy"
			}
			return nil
		}); err != nil {
			t.Fatal(err)
		}
		request := ResumeRequest{ID: box.Sandbox.ID}
		if changed {
			drift, err := harness.svcs.Config.DriftFor(ctx, request.ID)
			if err != nil || drift == nil || !drift.PreviousUnknown || !drift.Widens {
				t.Fatalf("legacy drift should report unknown previous rules: %+v, %v", drift, err)
			}
			if _, err := harness.svcs.Sandbox.ResumeWithRequest(ctx, request); domain.ExitCodeOf(err) != domain.ExitApprovalRequired {
				t.Fatalf("legacy drift without consent: %v", err)
			}
			request.ApproveRevision = string(drift.ToHash)
		}
		if _, err := harness.svcs.Sandbox.ResumeWithRequest(ctx, request); err != nil {
			t.Fatal(err)
		}
		record, err := harness.state.Get(ctx, request.ID)
		if err != nil || record.PinnedProfile == nil || record.Revision != box.Sandbox.Revision {
			t.Fatalf("resume did not backfill the original snapshot: %v", err)
		}
	}
}

func TestNarrowingStillNeedsConsentAndOfflineSandboxCannotGainProxy(t *testing.T) {
	harness := newTestHarness(t)
	ctx := t.Context()
	for _, testCase := range []struct {
		name       string
		before     []policy.Rule
		after      []policy.Rule
		widens     bool
		approvalOK bool
	}{
		{"narrows", []policy.Rule{{Action: policy.ActionAllow, Host: "extra.example.org", Port: 443}},
			nil, false, true},
		{"no-proxy", nil, []policy.Rule{{Action: policy.ActionAllow, Host: "extra.example.org", Port: 443}},
			true, false},
	} {
		t.Run(testCase.name, func(t *testing.T) {
			profile := config.ProfileFile{Name: testCase.name, Policy: policy.Profile{Name: testCase.name, Rules: testCase.before}}
			if err := harness.cfg.SaveProfile(ctx, profile, 0); err != nil {
				t.Fatal(err)
			}
			box := createBox(t, harness, testCase.name, testCase.name).Sandbox
			if _, err := harness.svcs.Sandbox.Stop(ctx, box.ID); err != nil {
				t.Fatal(err)
			}
			profile, err := harness.cfg.LoadProfile(ctx, testCase.name)
			if err != nil {
				t.Fatal(err)
			}
			profile.Policy.Rules = testCase.after
			if err := harness.cfg.SaveProfile(ctx, profile, profile.MtimeUnixNano); err != nil {
				t.Fatal(err)
			}
			_, err = harness.svcs.Sandbox.Resume(ctx, box.ID)
			var approval *DriftApprovalError
			if !errors.As(err, &approval) || approval.Drift.Widens != testCase.widens {
				t.Fatalf("resume did not require correctly classified approval: %v", err)
			}
			_, err = harness.svcs.Sandbox.ResumeWithRequest(ctx, ResumeRequest{ID: box.ID, ApproveRevision: string(approval.Drift.ToHash)})
			if testCase.approvalOK {
				if err != nil {
					t.Fatal(err)
				}
			} else {
				requireProfileCode(t, err, "PROXY_ATTACHMENT_REQUIRED")
				record, err := harness.state.Get(ctx, box.ID)
				if err != nil || record.Phase != domain.PhaseStopped || record.Revision != box.Revision {
					t.Fatalf("missing proxy attachment must not change the pin or start the VM: %v", err)
				}
			}
		})
	}
}

func TestResumeRecoversDeadProxyAtThePinnedRevisionDespiteDrift(t *testing.T) {
	harness := newTestHarness(t)
	ctx := t.Context()
	profile := config.ProfileFile{Name: "custom", Policy: policy.Profile{Name: "custom", Rules: []policy.Rule{
		{Action: policy.ActionAllow, Host: "registry.example.org", Port: 443},
	}}}
	if err := harness.cfg.SaveProfile(ctx, profile, 0); err != nil {
		t.Fatal(err)
	}
	box := createBox(t, harness, "drifted", "custom").Sandbox
	profile, err := harness.cfg.LoadProfile(ctx, "custom")
	if err != nil {
		t.Fatal(err)
	}
	profile.Policy.Rules = append(profile.Policy.Rules, policy.Rule{Action: policy.ActionAllow, Host: "pypi.org", Port: 443})
	if err := harness.cfg.SaveProfile(ctx, profile, profile.MtimeUnixNano); err != nil {
		t.Fatal(err)
	}
	delete(harness.proxy.statuses, box.ID)

	approved := ResumeRequest{ID: box.ID, ApproveRevision: string(policy.ProfileFingerprint(profile.Policy))}
	view, err := harness.svcs.Sandbox.ResumeWithRequest(ctx, approved)
	if err != nil || view.Phase != domain.PhaseRunning || len(harness.proxy.startCalls) != 2 {
		t.Fatalf("resume did not restart the dead worker: %v, %d worker starts", err, len(harness.proxy.startCalls))
	}
	worker := harness.proxy.startCalls[1]
	if worker.Revision.Hash != box.Revision ||
		policy.NewEngine().Evaluate(worker.Revision, policy.EgressRequest{Host: "pypi.org", Port: 443}).Allowed {
		t.Fatal("recovery widened a running sandbox")
	}
	record, err := harness.state.Get(ctx, box.ID)
	if err != nil || record.Revision != box.Revision || record.PinnedProfile == nil ||
		policy.ProfileFingerprint(*record.PinnedProfile) != box.Revision {
		t.Fatalf("recovery changed the pin: %v", err)
	}
	if _, err := harness.svcs.Sandbox.Resume(ctx, box.ID); err != nil || len(harness.proxy.startCalls) != 2 {
		t.Fatalf("resume restarted a healthy drifted sandbox: %v", err)
	}
}
