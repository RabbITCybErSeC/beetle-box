package runtimetest

import (
	"bytes"
	"context"
	"testing"

	"github.com/RabbITCybErSeC/beetle-box/internal/domain"
	"github.com/RabbITCybErSeC/beetle-box/internal/runtime"
)

func TestFakeRuntimeEnforcesFailClosedAndLogs(t *testing.T) {
	ctx := context.Background()
	rt := NewFakeRuntime()

	// Enabled networking must be rejected in v1.
	if _, err := rt.Create(ctx, runtime.ContainerSpec{
		Name:    "bad",
		Network: runtime.NetworkEnabled,
	}); domain.ExitCodeOf(err) != domain.ExitPolicyDenied {
		t.Fatalf("Create(NetworkEnabled) exit = %d, want %d", domain.ExitCodeOf(err), domain.ExitPolicyDenied)
	}

	// Zero-value Network defaults to NetworkNone and succeeds.
	info, err := rt.Create(ctx, runtime.ContainerSpec{
		Name:   "good",
		Image:  "beetle-base:dev",
		Labels: map[string]string{"k": "v"},
	})
	if err != nil {
		t.Fatalf("Create(NetworkNone) error = %v", err)
	}

	// Existing container with no logs must succeed with empty output.
	var buf bytes.Buffer
	if err := rt.StreamLogs(ctx, info.ID, runtime.LogOptions{}, &buf); err != nil {
		t.Fatalf("StreamLogs(existing empty) error = %v", err)
	}
	if buf.Len() != 0 {
		t.Fatalf("expected empty logs, got %q", buf.String())
	}

	// Nonexistent container must fail even if synthetic logs were pre-populated.
	rt.AppendLogs("ghost", []byte("hi\n"))
	if err := rt.StreamLogs(ctx, "ghost", runtime.LogOptions{}, &buf); err == nil {
		t.Fatalf("StreamLogs(nonexistent) error = nil, want error")
	}

	// Context cancellation is honored.
	cancelCtx, cancel := context.WithCancel(ctx)
	cancel()
	if _, err := rt.Exec(cancelCtx, info.ID, runtime.ExecRequest{Command: []string{"true"}}); err == nil {
		t.Fatalf("Exec(canceled) error = nil, want context.Canceled")
	}
}
