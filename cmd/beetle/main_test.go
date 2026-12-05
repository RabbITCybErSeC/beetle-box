package main

import (
	"bytes"
	"strings"
	"testing"

	"github.com/RabbITCybErSeC/beetle-box/internal/domain"
)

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
