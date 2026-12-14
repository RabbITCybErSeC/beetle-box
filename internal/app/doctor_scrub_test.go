package app

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/RabbITCybErSeC/beetle-box/internal/runtime"
	"github.com/RabbITCybErSeC/beetle-box/internal/state"
)

func TestSupportBundleRedactsQuotedSecretsWithoutCorruptingJSON(t *testing.T) {
	ctx := context.Background()
	h := newTestHarness(t)
	const (
		password   = "hunter2"
		credential = "sk-custom"
	)
	assignedPassword := `password="` + password + `"`
	assignedCredential := `credential: "` + credential + `"`

	if err := h.state.WithLock(ctx, "sb-quoted", func(record *state.SandboxRecord) error {
		record.Name = assignedPassword
		record.WorkspacePath = assignedCredential
		record.SourceRepo = assignedCredential
		record.NarrowedHosts = []string{assignedPassword}
		return nil
	}); err != nil {
		t.Fatalf("seed state: %v", err)
	}
	h.rt.SetDoctor(runtime.HealthReport{}, errors.New("runtime failed: "+assignedPassword))
	if err := h.events.Append(ctx, state.Event{
		ID:        "ev-quoted",
		SandboxID: "sb-quoted",
		Timestamp: time.Now().UTC(),
		Level:     "error",
		Source:    "proxy",
		Kind:      "proxy.denied",
		Message:   "proxy rejected " + assignedCredential,
		Fields: map[string]any{
			"detail":         assignedPassword,
			assignedPassword: "nested",
		},
	}); err != nil {
		t.Fatalf("append event: %v", err)
	}

	outPath := filepath.Join(h.rootDir, "quoted-bundle.json")
	bundle, err := h.svcs.Doctor.SupportBundle(ctx, BundleRequest{SandboxID: "sb-quoted", OutputPath: outPath})
	if err != nil {
		t.Fatalf("SupportBundle: %v", err)
	}

	var decoded SupportBundle
	if err := json.Unmarshal([]byte(bundle.PayloadJSON), &decoded); err != nil {
		t.Fatalf("PayloadJSON is not valid JSON: %v\n%s", err, bundle.PayloadJSON)
	}
	written, err := os.ReadFile(outPath)
	if err != nil {
		t.Fatalf("read bundle: %v", err)
	}
	var writtenBundle SupportBundle
	if err := json.Unmarshal(written, &writtenBundle); err != nil {
		t.Fatalf("written bundle is not valid JSON: %v\n%s", err, written)
	}

	dumped, err := json.Marshal(bundle)
	if err != nil {
		t.Fatalf("marshal bundle: %v", err)
	}
	for _, secret := range []string{password, credential} {
		if strings.Contains(string(dumped), secret) {
			t.Fatalf("support bundle leaked %q: %s", secret, dumped)
		}
		if strings.Contains(bundle.PayloadJSON, secret) || bytes.Contains(written, []byte(secret)) {
			t.Fatalf("support bundle JSON leaked %q", secret)
		}
	}
	if !strings.Contains(bundle.PayloadJSON, redactedDiagnosticValue) {
		t.Fatalf("support bundle does not mark redacted values: %s", bundle.PayloadJSON)
	}
}

func TestDiskUsageWarnsWhenRuntimeListFails(t *testing.T) {
	ctx := context.Background()
	h := newTestHarness(t)
	const secret = "list-secret-12345"
	h.rt.SetListError(errors.New("apiserver unavailable: token=" + secret))
	h.rt.SetDiskUsage(runtime.DiskUsageReport{TotalBytes: 10})

	summary, err := h.svcs.Doctor.DiskUsage(ctx)
	if err != nil {
		t.Fatalf("DiskUsage: %v", err)
	}
	joined := strings.Join(summary.Warnings, "\n")
	if !strings.Contains(joined, "live sandbox state unavailable") {
		t.Fatalf("warnings = %v, want runtime-unavailable warning", summary.Warnings)
	}
	if strings.Contains(joined, secret) || !strings.Contains(joined, redactedDiagnosticValue) {
		t.Fatalf("warning = %q, want redacted runtime error detail", joined)
	}
}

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
