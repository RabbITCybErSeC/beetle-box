package cli_test

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/RabbITCybErSeC/beetle-box/internal/app"
	"github.com/RabbITCybErSeC/beetle-box/internal/app/apptest"
	"github.com/RabbITCybErSeC/beetle-box/internal/domain"
)

func TestSettingsListFormats(t *testing.T) {
	harness := apptest.NewHarness(t)
	code, stdout, stderr := runCLI(t, harness, "settings", "ls", "--format", "table")
	if code != domain.ExitOK {
		t.Fatalf("settings ls exited %d: %s", code, stderr)
	}
	for _, column := range []string{"KEY", "VALUE", "DEFAULT", "SOURCE", "APPLIES", "defaults.image", "beetle-box/base:latest", "new sandboxes"} {
		if !strings.Contains(stdout, column) {
			t.Errorf("settings table missing %q", column)
		}
	}

	for _, flag := range []string{"--json", "--format=json"} {
		code, stdout, stderr := runCLI(t, harness, "settings", "ls", flag)
		var rows []app.SettingEntry
		if code != domain.ExitOK || json.Unmarshal([]byte(stdout), &rows) != nil || len(rows) != 9 {
			t.Fatalf("settings ls %s: exit %d, output %q, stderr %q", flag, code, stdout, stderr)
		}
		for _, row := range rows {
			if row.Value != row.Default || row.Source != "default" || row.Applies == "" {
				t.Errorf("unexpected missing-file row: %+v", row)
			}
		}
	}
	code, stdout, stderr = runCLI(t, harness, "settings", "ls", "--format", "yaml")
	if code != domain.ExitOK || !strings.Contains(stdout, "defaults.image") || !strings.Contains(stdout, "applies:") {
		t.Fatalf("settings ls --format yaml: exit %d, output %q, stderr %q", code, stdout, stderr)
	}
}

func TestSettingsGetSetAndUnset(t *testing.T) {
	harness := apptest.NewHarness(t)
	code, _, stderr := runCLI(t, harness, "--no-input", "settings", "set", "defaults.image", "local/dev:1")
	if code != domain.ExitOK {
		t.Fatalf("settings set exited %d: %s", code, stderr)
	}
	code, stdout, stderr := runCLI(t, harness, "settings", "get", "defaults.image")
	if code != domain.ExitOK || stdout != "local/dev:1\n" {
		t.Fatalf("settings get: exit %d, output %q, stderr %q", code, stdout, stderr)
	}
	code, stdout, stderr = runCLI(t, harness, "settings", "get", "defaults.image", "--json")
	var row app.SettingEntry
	if code != domain.ExitOK || json.Unmarshal([]byte(stdout), &row) != nil ||
		row.Key != "defaults.image" || row.Value != "local/dev:1" || row.Source != "file" {
		t.Fatalf("settings get --json: exit %d, output %q, stderr %q", code, stdout, stderr)
	}

	code, _, stderr = runCLI(t, harness, "settings", "unset", "defaults.image")
	if code != domain.ExitOK {
		t.Fatalf("settings unset exited %d: %s", code, stderr)
	}
	code, stdout, stderr = runCLI(t, harness, "settings", "get", "defaults.image")
	if code != domain.ExitOK || stdout != "beetle-box/base:latest\n" {
		t.Fatalf("settings get after unset: exit %d, output %q, stderr %q", code, stdout, stderr)
	}
}

func TestSettingsInvalidKeyOrValueUsesExitUsage(t *testing.T) {
	harness := apptest.NewHarness(t)
	for _, args := range [][]string{
		{"get", "unknown.key"},
		{"set", "unknown.key", "value"},
		{"set", "tui.refreshSeconds", "0"},
		{"set", "tui.launchMode", "external"},
		{"unset", "paths.config"},
	} {
		command := append([]string{"settings", "--json"}, args...)
		code, stdout, stderr := runCLI(t, harness, command...)
		if code != domain.ExitUsage || stdout != "" || !strings.Contains(stderr, `"CONFIG_INVALID"`) {
			t.Errorf("settings %v: exit %d, output %q, stderr %q", args, code, stdout, stderr)
		}
	}
}
