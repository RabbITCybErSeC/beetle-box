package config_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/RabbITCybErSeC/beetle-box/internal/config"
	"github.com/RabbITCybErSeC/beetle-box/internal/policy"
)

func TestUserProfilesRoundTripAndShareSettingsValidation(t *testing.T) {
	dir := t.TempDir()
	path := writeUserProfile(t, dir, "local", `# user profile
name: local
rules:
  # keep this rule
  - host: example.org
    action: allow
    port: 443
rateLimitPerMin: 20 # user limit
`)
	store := config.NewFileStore(dir)
	profiles, err := store.ListProfiles(t.Context())
	if err != nil || len(profiles) != 4 || profiles[0].Source != "builtin" || profiles[3].Name != "local" || profiles[3].Source != "user" {
		t.Fatalf("ListProfiles returned unexpected entries: %v, %v", profiles, err)
	}
	profile, err := store.LoadProfile(t.Context(), "local")
	if err != nil || profile.Path != path || profile.MtimeUnixNano == 0 || len(profile.Policy.Rules) != 1 {
		t.Fatalf("LoadProfile returned unexpected result: %v", err)
	}
	profile.Policy.Rules = append(profile.Policy.Rules, policy.Rule{Action: policy.ActionBlock, Host: "deny.example.org", Port: 0})
	if err := store.SaveProfile(t.Context(), profile, profile.MtimeUnixNano); err != nil {
		t.Fatal(err)
	}
	content, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	offset := -1
	for _, part := range []string{"# user profile", "name: local", "rules:", "# keep this rule", "host: example.org", "action: allow", "deny.example.org", "rateLimitPerMin: 20 # user limit"} {
		index := strings.Index(string(content), part)
		if index <= offset {
			t.Fatalf("lost or reordered %q:\n%s", part, content)
		}
		offset = index
	}
	requireSettingsError(t, store.SaveProfile(t.Context(), profile, profile.MtimeUnixNano), "CONFIG_CONFLICT", "local.yaml")
	writeSettings(t, dir, "defaults: {profile: local}")
	settings, err := store.LoadSettings(t.Context())
	if err != nil || settings.DefaultProfile != "local" {
		t.Fatalf("settings should accept a user profile: %v", err)
	}
}

func TestProfileStoreFailsClosed(t *testing.T) {
	dir := t.TempDir()
	store := config.NewFileStore(dir)
	requireSettingsError(t, store.SaveProfile(t.Context(), config.ProfileFile{Name: "offline"}, 0), "PROFILE_READ_ONLY", "offline")
	_, err := store.LoadProfile(t.Context(), "../outside")
	requireSettingsError(t, err, "PROFILE_INVALID", "../outside")
	path := writeUserProfile(t, dir, "mine", "name: mine\nrules: []\n")
	if err := os.Chmod(path, 0o662); err != nil {
		t.Fatal(err)
	}
	_, err = store.LoadProfile(t.Context(), "mine")
	requireSettingsError(t, err, "CONFIG_INSECURE", "mine.yaml")
	writeUserProfile(t, dir, "offline", "name: offline\nrules: []\n")
	_, err = store.LoadProfile(t.Context(), "offline")
	requireSettingsError(t, err, "PROFILE_READ_ONLY", "offline")
	invalid := config.ProfileFile{Name: "new", Policy: policy.Profile{Name: "new", Rules: []policy.Rule{
		{Action: policy.ActionAllow, Host: "exa mple.org", Port: 70000},
	}}}
	err = store.SaveProfile(t.Context(), invalid, 0)
	requireSettingsError(t, err, "PROFILE_INVALID", "rules[0].host")
	requireSettingsError(t, err, "PROFILE_INVALID", "rules[0].port")
	if _, err := os.Stat(filepath.Join(dir, "profiles", "new.yaml")); !os.IsNotExist(err) {
		t.Fatalf("invalid profile was written: %v", err)
	}
}

func writeUserProfile(t *testing.T, dir, name, content string) string {
	t.Helper()
	path := filepath.Join(dir, "profiles", name+".yaml")
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestListProfilesIgnoresDotfiles(t *testing.T) {
	dir := t.TempDir()
	// A save in progress, or one interrupted by a crash, leaves a hidden file behind.
	writeUserProfile(t, dir, ".config-123", "")
	writeUserProfile(t, dir, "mine", "name: mine\nrules: []\n")
	profiles, err := config.NewFileStore(dir).ListProfiles(t.Context())
	if err != nil || len(profiles) != 4 || profiles[3].Name != "mine" {
		t.Fatalf("ListProfiles must skip hidden files: %v, %v", profiles, err)
	}
}
