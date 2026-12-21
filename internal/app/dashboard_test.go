package app

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/RabbITCybErSeC/beetle-box/internal/config"
	"github.com/RabbITCybErSeC/beetle-box/internal/domain"
	"github.com/RabbITCybErSeC/beetle-box/internal/policy"
	"github.com/RabbITCybErSeC/beetle-box/internal/state"
)

type dashboardProfileStore struct {
	config.Store
}

func (dashboardProfileStore) LoadSettings(_ context.Context) (config.Settings, error) {
	return config.Settings{DefaultProfile: "networked"}, nil
}

func (dashboardProfileStore) ListProfiles(_ context.Context) ([]config.ProfileFile, error) {
	return []config.ProfileFile{
		{Name: "empty"},
		{Name: "block-only", Policy: policy.Profile{Rules: []policy.Rule{{Action: policy.ActionBlock}}}},
		{Name: "networked", Policy: policy.Profile{Rules: []policy.Rule{{Action: policy.ActionAllow}}}},
	}, nil
}

func TestProfilesDefaultFirstAndOfflineFromRules(t *testing.T) {
	service := ConfigService{config: dashboardProfileStore{}, state: newTestHarness(t).state}
	got, err := service.Profiles(t.Context())
	want := []ProfileSummary{
		{Name: "networked", RuleCount: 1, Revision: policy.ProfileFingerprint(policy.Profile{Rules: []policy.Rule{{Action: policy.ActionAllow}}})},
		{Name: "empty", Offline: true, Revision: policy.ProfileFingerprint(policy.Profile{})},
		{Name: "block-only", RuleCount: 1, Offline: true, Revision: policy.ProfileFingerprint(policy.Profile{Rules: []policy.Rule{{Action: policy.ActionBlock}}})},
	}
	if err != nil || !slices.Equal(got, want) {
		t.Fatalf("Profiles = %+v, %v; want %+v", got, err, want)
	}
}

func TestActivityReturnsRecentRedactedEventsOldestFirst(t *testing.T) {
	ctx := t.Context()
	directory := t.TempDir()
	store, err := state.NewFileStore(directory)
	if err != nil {
		t.Fatal(err)
	}
	events, err := state.NewFileEventSink(directory)
	if err != nil {
		t.Fatal(err)
	}
	service := SandboxService{state: store, events: events}
	const sandboxID = "known-sandbox"
	const secret = "test-credential-never-show"
	if err := store.WithLock(ctx, sandboxID, func(record *state.SandboxRecord) error {
		record.ID = sandboxID
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"first", "second", "third"} {
		err := events.Append(ctx, state.Event{
			ID: id, SandboxID: sandboxID,
			Fields: map[string]any{"credential": domain.NewSecret(secret)},
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	got, err := service.Activity(ctx, sandboxID, 2)
	if err != nil || len(got) != 2 || got[0].ID != "second" || got[1].ID != "third" {
		t.Fatalf("Activity = %+v, %v; want second, third", got, err)
	}
	payload, err := json.Marshal(got)
	if err != nil || strings.Contains(string(payload), secret) || !strings.Contains(string(payload), "[REDACTED]") {
		t.Fatalf("activity was not redacted (marshal error: %v)", err)
	}

	_, err = service.Activity(ctx, "unknown-sandbox", 2)
	var appError *domain.AppError
	if !errors.As(err, &appError) || appError.Code != "SANDBOX_NOT_FOUND" {
		t.Fatalf("Activity for unknown sandbox = %v; want SANDBOX_NOT_FOUND", err)
	}
}
