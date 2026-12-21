package main

import (
	"bytes"
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"

	"github.com/RabbITCybErSeC/beetle-box/internal/app"
	"github.com/RabbITCybErSeC/beetle-box/internal/domain"
)

func TestRunSettingsPassesResolvedPathsAndNoColor(t *testing.T) {
	dataOverride, configOverride, xdgData, xdgConfig := t.TempDir(), t.TempDir(), t.TempDir(), t.TempDir()
	t.Setenv("BEETLE_DATA_DIR", dataOverride)
	t.Setenv("BEETLE_CONFIG_DIR", configOverride)
	t.Setenv("XDG_DATA_HOME", xdgData)
	t.Setenv("XDG_CONFIG_HOME", xdgConfig)
	t.Setenv("NO_COLOR", "1")

	var stdout, stderr bytes.Buffer
	code := run([]string{"settings", "ls", "--json"}, strings.NewReader(""), &stdout, &stderr)
	var rows []app.SettingEntry
	if code != domain.ExitOK || json.Unmarshal(stdout.Bytes(), &rows) != nil {
		t.Fatalf("settings ls --json: exit %d, stderr %s", code, &stderr)
	}
	want := map[string][2]string{
		"paths.data":   {dataOverride, filepath.Join(xdgData, "beetle-box")},
		"paths.config": {configOverride, filepath.Join(xdgConfig, "beetle-box")},
		"tui.theme":    {"none", "auto"},
	}
	for _, row := range rows {
		if values, ok := want[row.Key]; ok {
			if row.Value != values[0] || row.Default != values[1] || row.Source != "env" || row.Editable {
				t.Errorf("unexpected environment setting %q: %+v", row.Key, row)
			}
			delete(want, row.Key)
		}
	}
	if len(want) != 0 {
		t.Fatalf("missing %d environment settings", len(want))
	}
}

func TestRunExitCodes(t *testing.T) {
	t.Setenv("BEETLE_DATA_DIR", t.TempDir())
	t.Setenv("BEETLE_CONFIG_DIR", t.TempDir())
	t.Setenv("BEETLE_GUEST_BIN", t.TempDir()+"/missing")

	tests := []struct {
		name     string
		args     []string
		wantCode int
		wantOut  string
		wantErr  string
	}{
		{name: "no args", args: nil, wantCode: domain.ExitOK, wantOut: "Usage:"},
		{name: "version flag", args: []string{"--version"}, wantCode: domain.ExitOK, wantOut: "beetle version"},
		{name: "version subcommand", args: []string{"version"}, wantCode: domain.ExitOK, wantOut: "beetle "},
		{name: "help", args: []string{"--help"}, wantCode: domain.ExitOK, wantOut: "Usage:"},
		{name: "unknown command returns ExitUsage", args: []string{"no-such-command"}, wantCode: domain.ExitUsage, wantErr: "unknown command"},
		{name: "networked profile fails closed without guest helper", args: []string{"create", ".", "--profile", "agent-only", "--no-input"}, wantCode: domain.ExitPrerequisiteError, wantErr: "GUEST_BINARY_REQUIRED"},
		{name: "hidden proxy worker rejects empty stdin", args: []string{"__proxy", "--sandbox", "x"}, wantCode: domain.ExitError, wantErr: "INVALID_PROXY_CONFIG"},
		{name: "rm without force in no-input returns ExitUsage without id", args: []string{"rm"}, wantCode: domain.ExitUsage, wantErr: "accepts 1 arg"},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			var stdout, stderr bytes.Buffer
			got := run(tc.args, strings.NewReader(""), &stdout, &stderr)
			if got != tc.wantCode {
				t.Fatalf("run(%v) = %d, want %d (stdout=%q stderr=%q)", tc.args, got, tc.wantCode, stdout.String(), stderr.String())
			}
			if tc.wantOut != "" && !strings.Contains(stdout.String(), tc.wantOut) {
				t.Fatalf("stdout = %q, want %q", stdout.String(), tc.wantOut)
			}
			if tc.wantErr != "" && !strings.Contains(stderr.String(), tc.wantErr) {
				t.Fatalf("stderr = %q, want %q", stderr.String(), tc.wantErr)
			}
		})
	}
}
