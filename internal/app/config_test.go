package app

import (
	"context"
	"errors"
	"path/filepath"
	"strings"
	"testing"

	"github.com/RabbITCybErSeC/beetle-box/internal/config"
	"github.com/RabbITCybErSeC/beetle-box/internal/domain"
)

type storeWithProfileImage struct {
	config.Store
}

func (store storeWithProfileImage) LoadProfile(ctx context.Context, name string) (config.ProfileFile, error) {
	profile, err := store.Store.LoadProfile(ctx, name)
	profile.Image = "local/profile:1"
	return profile, err
}

func TestSettingsShowFileDefaultsAndEnvironment(t *testing.T) {
	harness := newTestHarness(t)
	service := harness.svcs.Config
	service.dataPath = SettingPath{Value: "/test/data", Default: "/default/data", FromEnv: true}
	service.configPath = SettingPath{Value: "/default/config", Default: "/default/config"}
	service.noColor = true
	if err := service.SetSetting(t.Context(), "tui.theme", "dark"); err == nil {
		t.Fatal("NO_COLOR should lock the theme")
	}
	if err := service.SetSetting(t.Context(), "defaults.image", "local/dev:1"); err != nil {
		t.Fatal(err)
	}
	rows, err := service.Settings(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]SettingEntry{
		"defaults.profile":     {Value: "offline", Default: "offline", Source: "default", Applies: "new sandboxes", Editable: true},
		"defaults.image":       {Value: "local/dev:1", Default: "beetle-box/base:latest", Source: "file", Applies: "new sandboxes", Editable: true},
		"tui.theme":            {Value: "none", Default: "auto", Source: "env", Applies: "now"},
		"tui.launchMode":       {Value: "here", Default: "here", Source: "default", Applies: "now", Editable: true},
		"tui.externalTerminal": {Value: "[]", Default: "[]", Source: "default", Applies: "now", Editable: true},
		"tui.refreshSeconds":   {Value: "2", Default: "2", Source: "default", Applies: "now", Editable: true},
		"paths.data":           {Value: "/test/data", Default: "/default/data", Source: "env", Applies: "restart"},
		"paths.config":         {Value: "/default/config", Default: "/default/config", Source: "default", Applies: "restart"},
		"NO_COLOR":             {Value: "true", Default: "false", Source: "env", Applies: "now"},
	}
	for _, row := range rows {
		expected, ok := want[row.Key]
		if !ok || row.Description == "" {
			t.Fatalf("unexpected or incomplete setting row %q", row.Key)
		}
		expected.Key, expected.Description = row.Key, row.Description
		if row != expected {
			t.Errorf("setting %q = %+v, want %+v", row.Key, row, expected)
		}
		delete(want, row.Key)
	}
	if len(want) != 0 {
		t.Fatalf("%d setting row(s) missing", len(want))
	}
}

func TestSetAndUnsetSettingValidateBeforeSaving(t *testing.T) {
	harness := newTestHarness(t)
	service := harness.svcs.Config
	ctx := t.Context()
	for _, testCase := range []struct {
		key, value, message string
	}{
		{"defaults.profile", "missing", "defaults.profile"},
		{"paths.data", "/other", "paths.data"},
		{"NO_COLOR", "true", "NO_COLOR"},
		{"tui.missing", "other", "tui.missing"},
		{"tui.refreshSeconds", "61", "1–60"},
		{"tui.launchMode", "external", "set tui.externalTerminal first"},
	} {
		requireConfigInvalid(t, service.SetSetting(ctx, testCase.key, testCase.value), testCase.message)
	}
	settings, err := harness.cfg.LoadSettings(ctx)
	if err != nil || settings.Mtime != 0 {
		t.Fatalf("invalid settings should not create a file: %v", err)
	}
	for _, edit := range [][2]string{
		{"tui.externalTerminal", `["ghostty","-e"]`},
		{"tui.launchMode", "external"},
		{"defaults.profile", "agent-only"},
	} {
		if err := service.SetSetting(ctx, edit[0], edit[1]); err != nil {
			t.Fatal(err)
		}
	}
	requireConfigInvalid(t, service.UnsetSetting(ctx, "tui.externalTerminal"), "set tui.externalTerminal first")
	requireConfigInvalid(t, service.UnsetSetting(ctx, "paths.config"), "paths.config")
	for _, key := range []string{"tui.launchMode", "tui.externalTerminal", "defaults.profile"} {
		if err := service.UnsetSetting(ctx, key); err != nil {
			t.Fatal(err)
		}
	}
	settings, err = harness.cfg.LoadSettings(ctx)
	if err != nil || settings.DefaultProfile != "offline" || settings.TUI.LaunchMode != "here" ||
		settings.IsSet("tui.externalTerminal") || settings.IsSet("tui.launchMode") || settings.IsSet("defaults.profile") {
		t.Fatalf("unset did not restore defaults and remove keys: %v", err)
	}
}

func TestCreateUsesExplicitImageThenSettingsDefault(t *testing.T) {
	harness := newTestHarness(t)
	ctx := t.Context()
	if err := harness.svcs.Config.SetSetting(ctx, "defaults.image", "local/dev:1"); err != nil {
		t.Fatal(err)
	}
	harness.svcs.Sandbox.config = storeWithProfileImage{harness.cfg}
	repo := filepath.Join(harness.rootDir, "repo")
	initGitRepo(t, repo, map[string]string{"README.md": "example"})
	for _, testCase := range []struct{ name, image, want string }{
		{"configured", "", "local/dev:1"},
		{"explicit", "local/explicit:1", "local/explicit:1"},
	} {
		t.Run(testCase.name, func(t *testing.T) {
			result, err := harness.svcs.Sandbox.Create(ctx, CreateSandboxRequest{Name: testCase.name, RepoPath: repo, Image: testCase.image})
			if err != nil {
				t.Fatal(err)
			}
			record, err := harness.state.Get(ctx, result.Sandbox.ID)
			if err != nil || record.Image != testCase.want {
				t.Fatalf("sandbox image = %q, want %q (error: %v)", record.Image, testCase.want, err)
			}
		})
	}
}

func requireConfigInvalid(t *testing.T, err error, text string) {
	t.Helper()
	var appError *domain.AppError
	if !errors.As(err, &appError) || appError.Code != "CONFIG_INVALID" || !strings.Contains(appError.Message, text) {
		t.Fatalf("expected CONFIG_INVALID mentioning %q, got %v", text, err)
	}
}
