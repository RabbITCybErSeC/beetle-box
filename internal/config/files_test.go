package config_test

import (
	"context"
	"path/filepath"
	"testing"

	"github.com/RabbITCybErSeC/beetle-box/internal/config"
	"github.com/RabbITCybErSeC/beetle-box/internal/domain"
)

func TestFileStoreSettingsAndProfiles(t *testing.T) {
	ctx := context.Background()
	configDir := filepath.Join(t.TempDir(), "config")
	store := config.NewFileStore(configDir)

	settings, err := store.LoadSettings(ctx)
	if err != nil {
		t.Fatalf("LoadSettings: %v", err)
	}
	if settings.ConfigDir != configDir {
		t.Fatalf("ConfigDir = %q, want %q", settings.ConfigDir, configDir)
	}
	if settings.DefaultProfile != "offline" {
		t.Fatalf("DefaultProfile = %q, want offline", settings.DefaultProfile)
	}
	if settings.DefaultImage == "" {
		t.Fatalf("DefaultImage should not be empty")
	}

	profiles, err := store.ListProfiles(ctx)
	if err != nil {
		t.Fatalf("ListProfiles: %v", err)
	}
	if len(profiles) != 3 {
		t.Fatalf("len(ListProfiles) = %d, want 3", len(profiles))
	}

	for _, name := range []string{"offline", "agent-only", "project-dev"} {
		pf, err := store.LoadProfile(ctx, name)
		if err != nil {
			t.Fatalf("LoadProfile(%q): %v", name, err)
		}
		if pf.Name != name || pf.Policy.Name != name {
			t.Fatalf("LoadProfile(%q) got Name=%q Policy.Name=%q", name, pf.Name, pf.Policy.Name)
		}
		if pf.Image != "" {
			t.Fatalf("LoadProfile(%q) should leave the image to settings", name)
		}
	}

	_, err = store.LoadProfile(ctx, "does-not-exist")
	if err == nil {
		t.Fatalf("LoadProfile(unknown) expected error, got nil")
	}
	if got := domain.ExitCodeOf(err); got != domain.ExitUsage {
		t.Fatalf("ExitCodeOf(unknown profile) = %d, want %d", got, domain.ExitUsage)
	}
}

func TestFileStoreWave6MethodsFailClosed(t *testing.T) {
	ctx := context.Background()
	store := config.NewFileStore(t.TempDir())

	if err := store.SaveProfile(ctx, config.ProfileFile{Name: "../custom"}, 0); err == nil {
		t.Fatalf("SaveProfile accepted an invalid name")
	}
	if _, err := store.LoadProjectProposal(ctx, "/tmp/snap"); err == nil {
		t.Fatalf("LoadProjectProposal expected error, got nil")
	}
	if _, err := store.BuildPlan(ctx, config.EffectiveConfig{}, nil, nil); err == nil {
		t.Fatalf("BuildPlan expected error, got nil")
	}
	if _, err := store.RecordApproval(ctx, config.Plan{}); err == nil {
		t.Fatalf("RecordApproval expected error, got nil")
	}
}
