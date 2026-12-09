package app

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/RabbITCybErSeC/beetle-box/internal/runtime"
	"github.com/RabbITCybErSeC/beetle-box/internal/state"
)

func TestSupportBundleScrubsDiagnosticSecrets(t *testing.T) {
	ctx := context.Background()
	h := newTestHarness(t)
	const (
		doctorSecret = "sk-live-doctor-secret-98765"
		diskSecret   = "abcd1234-disk-secret"
		eventSecret  = "abcdef1234567890"
	)
	h.rt.SetDoctor(runtime.HealthReport{}, errors.New("runtime failed with token="+doctorSecret))
	h.rt.SetDiskUsageError(errors.New("df unavailable: api_key=" + diskSecret))
	if err := h.events.Append(ctx, state.Event{
		ID:        "ev-scrub",
		SandboxID: "sb-scrub",
		Timestamp: time.Now().UTC(),
		Level:     "error",
		Source:    "proxy",
		Kind:      "proxy.denied",
		Message:   "proxy rejected Authorization: Bearer " + eventSecret,
		Fields:    map[string]any{"detail": "upstream said token=" + doctorSecret},
	}); err != nil {
		t.Fatalf("append event: %v", err)
	}

	outPath := filepath.Join(h.rootDir, "scrub-bundle.json")
	bundle, err := h.svcs.Doctor.SupportBundle(ctx, BundleRequest{SandboxID: "sb-scrub", OutputPath: outPath})
	if err != nil {
		t.Fatalf("SupportBundle: %v", err)
	}

	diagnostics := bundle.PayloadJSON
	for _, check := range bundle.Doctor.Checks {
		diagnostics += check.Detail + "\n" + check.NextStep + "\n"
	}
	diagnostics += strings.Join(bundle.DiskUsage.Warnings, "\n")
	for _, event := range bundle.Events {
		diagnostics += event.Message + "\n"
	}
	for _, secret := range []string{doctorSecret, diskSecret, eventSecret} {
		if strings.Contains(diagnostics, secret) {
			t.Fatalf("support bundle leaked %q: %s", secret, diagnostics)
		}
	}
	if !strings.Contains(diagnostics, "[REDACTED]") {
		t.Fatalf("support bundle does not mark redacted values: %s", diagnostics)
	}
	written, err := os.ReadFile(outPath)
	if err != nil {
		t.Fatalf("read bundle: %v", err)
	}
	for _, secret := range []string{doctorSecret, diskSecret, eventSecret} {
		if bytes.Contains(written, []byte(secret)) {
			t.Fatalf("written support bundle leaked %q", secret)
		}
	}
}
