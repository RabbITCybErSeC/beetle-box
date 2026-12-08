package app

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/RabbITCybErSeC/beetle-box/internal/domain"
	"github.com/RabbITCybErSeC/beetle-box/internal/policy"
)

func TestProfileMethodsCountUseAndPersistRules(t *testing.T) {
	harness := newTestHarness(t)
	service := harness.svcs.Config
	ctx := t.Context()
	if err := service.CopyProfile(ctx, "agent-only", "my-agent"); err != nil {
		t.Fatal(err)
	}
	profile, err := service.Profile(ctx, "my-agent")
	if err != nil || profile.Source != "user" || profile.Revision == "" || profile.MtimeUnixNano == 0 || len(profile.Rules) == 0 {
		t.Fatalf("copied profile is not editable: %+v, %v", profile, err)
	}
	box := createBox(t, harness, "using-custom", "my-agent")
	rows, err := service.Profiles(ctx)
	if err != nil {
		t.Fatal(err)
	}
	var found bool
	for _, row := range rows {
		if row.Name == "my-agent" {
			found = row.InUse == 1 && row.Revision == box.Sandbox.Revision
		}
	}
	if !found {
		t.Fatal("profile listing is missing its in-use sandbox or pinned revision")
	}
	requireProfileCode(t, service.RemoveProfile(ctx, "my-agent", profile.MtimeUnixNano), "PROFILE_IN_USE")
	rule := PolicyRule{Action: policy.ActionAllow, Host: "extra.example.org", Port: 443}
	if err := service.AddRule(ctx, "my-agent", rule, profile.MtimeUnixNano); err != nil {
		t.Fatal(err)
	}
	requireProfileCode(t, service.RemoveRule(ctx, "my-agent", 0, profile.MtimeUnixNano), "CONFIG_CONFLICT")
	edited, err := service.Profile(ctx, "my-agent")
	if err != nil || edited.Revision == profile.Revision || len(edited.Rules) != len(profile.Rules)+1 {
		t.Fatalf("edit did not update only the profile: %+v, %v", edited, err)
	}
	if err := service.RemoveRule(ctx, "my-agent", len(edited.Rules)-1, edited.MtimeUnixNano); err != nil {
		t.Fatal(err)
	}
	if err := service.ValidateProfile(ctx, "my-agent"); err != nil {
		t.Fatal(err)
	}
	requireProfileCode(t, service.AddRule(ctx, "offline", rule, 0), "PROFILE_READ_ONLY")
}

func requireProfileCode(t *testing.T, err error, code string) {
	t.Helper()
	var appError *domain.AppError
	if !errors.As(err, &appError) || appError.Code != code {
		t.Fatalf("expected %s, got %v", code, err)
	}
}

func TestRemoveUnusedProfileKeepsConfiguredDefault(t *testing.T) {
	service := newTestHarness(t).svcs.Config
	ctx := context.Background()
	if err := service.CopyProfile(ctx, "offline", "custom"); err != nil {
		t.Fatal(err)
	}
	profile, err := service.Profile(ctx, "custom")
	if err != nil {
		t.Fatal(err)
	}
	if err := service.SetSetting(ctx, "defaults.profile", "custom"); err != nil {
		t.Fatal(err)
	}
	requireProfileCode(t, service.RemoveProfile(ctx, "custom", profile.MtimeUnixNano), "PROFILE_IN_USE")
	if err := service.UnsetSetting(ctx, "defaults.profile"); err != nil {
		t.Fatal(err)
	}
	if err := service.RemoveProfile(ctx, "custom", profile.MtimeUnixNano); err != nil {
		t.Fatal(err)
	}
	_, err = service.Profile(ctx, "custom")
	requireProfileCode(t, err, "PROFILE_NOT_FOUND")
}

func TestProfilesListsWhenDefaultProfileIsMissing(t *testing.T) {
	harness := newTestHarness(t)
	configDir := filepath.Join(harness.rootDir, "config")
	if err := os.MkdirAll(configDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(configDir, "settings.yaml"), []byte("defaults: {profile: gone}"), 0o600); err != nil {
		t.Fatal(err)
	}
	profiles, err := harness.svcs.Config.Profiles(t.Context())
	if err != nil || len(profiles) != 3 {
		t.Fatalf("a missing default profile must not hide the profile list: %v", err)
	}
	if err := harness.svcs.Config.UnsetSetting(t.Context(), "defaults.profile"); err != nil {
		t.Fatalf("resetting the default profile: %v", err)
	}
}
