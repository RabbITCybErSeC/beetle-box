package main

import (
	"bytes"
	"strings"
	"testing"

	"github.com/RabbITCybErSeC/beetle-box/internal/domain"
)

func TestRunExitCodes(t *testing.T) {
	tests := []struct {
		name     string
		args     []string
		wantCode int
		wantOut  string
		wantErr  string
	}{
		{name: "no args", args: nil, wantCode: domain.ExitOK, wantOut: "status: ready"},
		{name: "version", args: []string{"--version"}, wantCode: domain.ExitOK, wantOut: "beetle "},
		{name: "help", args: []string{"--help"}, wantCode: domain.ExitOK, wantOut: "Usage:"},
		{name: "unknown command returns ExitUsage", args: []string{"rm", "foo"}, wantCode: domain.ExitUsage, wantErr: "unknown command"},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			var stdout, stderr bytes.Buffer
			got := run(tc.args, &stdout, &stderr)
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
