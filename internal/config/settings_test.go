package config_test

import (
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/RabbITCybErSeC/beetle-box/internal/config"
	"github.com/RabbITCybErSeC/beetle-box/internal/domain"
)

func TestLoadSettingsDefaultsAndEveryKey(t *testing.T) {
	dir := t.TempDir()
	store := config.NewFileStore(dir)
	defaults, err := store.LoadSettings(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if defaults.DefaultProfile != "offline" || defaults.DefaultImage != "beetle-box/base:latest" ||
		defaults.TUI.Theme != "auto" || defaults.TUI.LaunchMode != "here" ||
		len(defaults.TUI.ExternalTerminal) != 0 || defaults.TUI.RefreshSeconds != 2 || defaults.Mtime != 0 {
		t.Fatal("missing file did not return the built-in settings")
	}
	writeSettings(t, dir, `defaults:
  profile: agent-only
  image: registry.example:5000/local/dev:1
tui:
  theme: dark
  launchMode: external
  externalTerminal: ["ghostty", "-e", ""]
  refreshSeconds: 60
`)
	settings, err := store.LoadSettings(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if settings.DefaultProfile != "agent-only" || settings.DefaultImage != "registry.example:5000/local/dev:1" ||
		settings.TUI.Theme != "dark" || settings.TUI.LaunchMode != "external" ||
		!slices.Equal(settings.TUI.ExternalTerminal, []string{"ghostty", "-e", ""}) ||
		settings.TUI.RefreshSeconds != 60 || settings.Mtime == 0 {
		t.Fatal("settings file did not populate all typed values")
	}
}

func TestLoadSettingsRejectsInvalidConfiguration(t *testing.T) {
	for _, testCase := range []struct {
		name, content, key string
	}{
		{"unknown section", "extra: true", "extra"},
		{"unknown key", "tui: {bogus: true}", "tui.bogus"},
		{"duplicate key", "tui: {theme: auto, theme: dark}", "tui.theme"},
		{"flat key", "tui.theme: dark", "tui.theme"},
		{"non-map section", "tui: []", "tui"},
		{"null setting", "tui: {theme: null}", "tui.theme"},
		{"theme", "tui: {theme: pink}", "tui.theme"},
		{"launch mode", "tui: {launchMode: host}", "tui.launchMode"},
		{"no external terminal", "tui: {launchMode: external}", "tui.launchMode"},
		{"wrong argv type", "tui: {externalTerminal: ghostty}", "tui.externalTerminal"},
		{"wrong argv element", "tui: {externalTerminal: [true]}", "tui.externalTerminal"},
		{"empty command", "tui: {externalTerminal: ['', '-e']}", "tui.externalTerminal"},
		{"refresh bounds", "tui: {refreshSeconds: 0}", "tui.refreshSeconds"},
		{"refresh type", "tui: {refreshSeconds: '3'}", "tui.refreshSeconds"},
		{"invalid image", "defaults: {image: '--flag'}", "defaults.image"},
		{"multiple documents", "tui: {}\n---\ntui: {}", "settings.yaml"},
	} {
		t.Run(testCase.name, func(t *testing.T) {
			dir := t.TempDir()
			writeSettings(t, dir, testCase.content)
			_, err := config.NewFileStore(dir).LoadSettings(t.Context())
			requireSettingsError(t, err, "CONFIG_INVALID", testCase.key)
		})
	}
}

func TestSettingsRefuseInsecureFile(t *testing.T) {
	for _, kind := range []string{"symlink", "group-writable", "world-writable", "directory"} {
		t.Run(kind, func(t *testing.T) {
			dir := t.TempDir()
			store := config.NewFileStore(dir)
			settings, err := store.LoadSettings(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			path := filepath.Join(dir, "settings.yaml")
			switch kind {
			case "symlink":
				target := writeSettings(t, t.TempDir(), "tui: {}")
				err = os.Symlink(target, path)
			case "directory":
				err = os.Mkdir(path, 0o700)
			case "group-writable":
				writeSettings(t, dir, "tui: {}")
				err = os.Chmod(path, 0o660)
			case "world-writable":
				writeSettings(t, dir, "tui: {}")
				err = os.Chmod(path, 0o606)
			}
			if err != nil {
				t.Fatal(err)
			}
			_, err = store.LoadSettings(t.Context())
			requireSettingsError(t, err, "CONFIG_INSECURE", "settings.yaml")
			settings.TUI.Theme = "light"
			requireSettingsError(t, store.SaveSettings(t.Context(), settings, settings.Mtime), "CONFIG_INSECURE", "settings.yaml")
		})
	}
}

func TestSaveSettingsPreservesCommentsOrderAndReplacesFileAtomically(t *testing.T) {
	dir := t.TempDir()
	path := writeSettings(t, dir, "# settings\n"+
		"defaults:\n  # local image\n  image: local/dev:1\n  profile: offline\n"+
		"tui:\n  refreshSeconds: 5\n  theme: dark # palette\n")
	store := config.NewFileStore(dir)
	settings, err := store.LoadSettings(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	before, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	settings.TUI.Theme = "light"
	if err := settings.Unset("defaults.profile"); err != nil {
		t.Fatal(err)
	}
	if err := store.SaveSettings(t.Context(), settings, settings.Mtime); err != nil {
		t.Fatal(err)
	}
	after, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if os.SameFile(before, after) || after.Mode().Perm() != 0o600 {
		t.Fatal("save should replace the original inode with a private file")
	}
	content, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	previous := -1
	for _, part := range []string{"# settings", "defaults:", "# local image", "image: local/dev:1", "tui:", "refreshSeconds: 5", "theme: light # palette"} {
		if index := strings.Index(string(content), part); index <= previous {
			t.Fatalf("missing or reordered %q", part)
		} else {
			previous = index
		}
	}
	if strings.Contains(string(content), "profile:") {
		t.Error("unset key remains in settings.yaml")
	}
}

func TestSaveSettingsRefusesExternalChanges(t *testing.T) {
	dir := t.TempDir()
	store := config.NewFileStore(dir)
	missing, err := store.LoadSettings(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	path := writeSettings(t, dir, "tui: {theme: dark}")
	missing.TUI.Theme = "light"
	requireSettingsError(t, store.SaveSettings(t.Context(), missing, missing.Mtime), "CONFIG_CONFLICT", "settings.yaml")
	loaded, err := store.LoadSettings(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	const editorContent = "tui: {theme: auto}"
	writeSettings(t, dir, editorContent)
	later := time.Unix(0, loaded.Mtime).Add(time.Second)
	if err := os.Chtimes(path, later, later); err != nil {
		t.Fatal(err)
	}
	loaded.TUI.Theme = "light"
	requireSettingsError(t, store.SaveSettings(t.Context(), loaded, loaded.Mtime), "CONFIG_CONFLICT", "settings.yaml")
	content, err := os.ReadFile(path)
	if err != nil || string(content) != editorContent {
		t.Fatal("conflicting save changed editor content")
	}
	entries, err := os.ReadDir(dir)
	if err != nil || len(entries) != 1 {
		t.Fatal("conflicting save left a temporary file")
	}
}

func TestFirstSettingPreservesCommentOnlyFile(t *testing.T) {
	dir := t.TempDir()
	path := writeSettings(t, dir, "# This file is managed by hand.\n")
	if err := os.Chmod(path, 0o644); err != nil {
		t.Fatal(err)
	}
	store := config.NewFileStore(dir)
	settings, err := store.LoadSettings(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if err := settings.Set("tui.theme", "auto"); err != nil {
		t.Fatal(err)
	}
	if err := store.SaveSettings(t.Context(), settings, settings.Mtime); err != nil {
		t.Fatal(err)
	}
	content, err := os.ReadFile(path)
	if err != nil || !strings.HasPrefix(string(content), "# This file is managed by hand.\n") {
		t.Fatalf("the original file comment was not preserved: %v", err)
	}
	reloaded, err := store.LoadSettings(t.Context())
	if err != nil || !reloaded.IsSet("tui.theme") {
		t.Fatalf("a setting explicitly set to its default must be present in the file: %v", err)
	}
}

func TestUnsetMissingSettingDoesNotCreateFileButDirectReplacementDoes(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "settings.yaml")
	store := config.NewFileStore(dir)
	settings, err := store.LoadSettings(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if err := settings.Unset("tui.theme"); err != nil {
		t.Fatal(err)
	}
	if err := store.SaveSettings(t.Context(), settings, settings.Mtime); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatalf("unsetting a missing key should not create a file: %v", err)
	}

	settings.TUI.Theme = "light"
	if err := store.SaveSettings(t.Context(), settings, settings.Mtime); err != nil {
		t.Fatal(err)
	}
	reloaded, err := store.LoadSettings(t.Context())
	if err != nil || reloaded.TUI.Theme != "light" || !reloaded.IsSet("tui.theme") {
		t.Fatalf("direct field replacement should be saved after unset: %v", err)
	}
}

func writeSettings(t *testing.T, dir, content string) string {
	t.Helper()
	path := filepath.Join(dir, "settings.yaml")
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func requireSettingsError(t *testing.T, err error, code, key string) {
	t.Helper()
	var appError *domain.AppError
	if !errors.As(err, &appError) || appError.Code != code || !strings.Contains(appError.Message, key) {
		t.Fatalf("expected %s naming %s, got %v", code, key, err)
	}
}

func TestConfigRefusesInsecureConfigDirectory(t *testing.T) {
	for _, kind := range []string{"symlink", "symlink with slash", "group-writable", "world-writable"} {
		t.Run(kind, func(t *testing.T) {
			dir := t.TempDir()
			writeSettings(t, dir, "tui: {}")
			writeUserProfile(t, dir, "mine", "name: mine\nrules: []\n")
			settings, err := config.NewFileStore(dir).LoadSettings(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			configDir := dir
			switch kind {
			case "symlink", "symlink with slash":
				configDir = filepath.Join(t.TempDir(), "link")
				err = os.Symlink(dir, configDir)
				if kind == "symlink with slash" {
					configDir += "/"
				}
			case "group-writable":
				err = os.Chmod(dir, 0o770)
			case "world-writable":
				err = os.Chmod(dir, 0o707)
			}
			if err != nil {
				t.Fatal(err)
			}
			store := config.NewFileStore(configDir)
			_, err = store.LoadSettings(t.Context())
			requireSettingsError(t, err, "CONFIG_INSECURE", "directory")
			settings.TUI.Theme = "light"
			requireSettingsError(t, store.SaveSettings(t.Context(), settings, settings.Mtime), "CONFIG_INSECURE", "directory")
			_, err = store.LoadProfile(t.Context(), "mine")
			requireSettingsError(t, err, "CONFIG_INSECURE", "directory")
			_, err = store.ListProfiles(t.Context())
			requireSettingsError(t, err, "CONFIG_INSECURE", "directory")
		})
	}
}

func TestInvalidDefaultProfileCanBeInspectedAndReset(t *testing.T) {
	for _, testCase := range []struct {
		name, profile, content string
	}{
		{"missing", "missing", ""},
		{"broken", "broken", "name: [\n"},
	} {
		t.Run(testCase.name, func(t *testing.T) {
			dir := t.TempDir()
			if testCase.content != "" {
				writeUserProfile(t, dir, testCase.profile, testCase.content)
			}
			writeSettings(t, dir, "defaults: {profile: "+testCase.profile+"}")
			store := config.NewFileStore(dir)
			settings, err := store.LoadSettings(t.Context())
			if err != nil || settings.DefaultProfile != testCase.profile {
				t.Fatalf("a bad default profile must not block loading: %v", err)
			}
			settings.TUI.Theme = "light"
			requireSettingsError(t, store.SaveSettings(t.Context(), settings, settings.Mtime), "CONFIG_INVALID", "defaults.profile")
			if err := settings.Set("defaults.profile", "offline"); err != nil {
				t.Fatal(err)
			}
			if err := store.SaveSettings(t.Context(), settings, settings.Mtime); err != nil {
				t.Fatalf("resetting the default profile must succeed: %v", err)
			}
		})
	}
}

func TestSaveSettingsRejectsUnknownDefaultProfile(t *testing.T) {
	store := config.NewFileStore(t.TempDir())
	settings, err := store.LoadSettings(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if err := settings.Set("defaults.profile", "missing"); err != nil {
		t.Fatal(err)
	}
	requireSettingsError(t, store.SaveSettings(t.Context(), settings, settings.Mtime), "CONFIG_INVALID", "defaults.profile")
}

func TestOversizedYAMLIsRefused(t *testing.T) {
	dir := t.TempDir()
	padding := "# " + strings.Repeat("x", 1<<20) + "\n"
	writeSettings(t, dir, padding)
	writeUserProfile(t, dir, "huge", padding+"name: huge\nrules: []\n")
	store := config.NewFileStore(dir)
	_, err := store.LoadSettings(t.Context())
	requireSettingsError(t, err, "CONFIG_INVALID", "settings.yaml")
	_, err = store.LoadProfile(t.Context(), "huge")
	requireSettingsError(t, err, "PROFILE_INVALID", "huge.yaml")
}
