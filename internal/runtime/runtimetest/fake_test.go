package runtimetest

import (
	"bytes"
	"context"
	"errors"
	"testing"

	"github.com/RabbITCybErSeC/beetle-box/internal/domain"
	"github.com/RabbITCybErSeC/beetle-box/internal/runtime"
)

func TestFakeRuntimeRemoveRunningContainerRequiresForce(t *testing.T) {
	ctx := context.Background()
	fake := NewFakeRuntime()
	container, err := fake.Create(ctx, runtime.ContainerSpec{Name: "running"})
	if err != nil {
		t.Fatal(err)
	}
	if err := fake.Start(ctx, container.ID); err != nil {
		t.Fatal(err)
	}

	err = fake.Remove(ctx, container.ID, false)
	var appError *domain.AppError
	if !errors.As(err, &appError) || appError.Code != "CONTAINER_RUNNING" {
		t.Fatalf("Remove without force = %v, want CONTAINER_RUNNING", err)
	}
	info, err := fake.Inspect(ctx, container.ID)
	if err != nil || info.Phase != domain.PhaseRunning {
		t.Fatalf("Inspect after refused removal = %+v, %v; want running", info, err)
	}
	if err := fake.Remove(ctx, container.ID, true); err != nil {
		t.Fatalf("Remove with force: %v", err)
	}
}

func TestFakeRuntimeStreamLogsSkipsHistoryAndAppliesTail(t *testing.T) {
	ctx := context.Background()
	rt := NewFakeRuntime()
	container, err := rt.Create(ctx, runtime.ContainerSpec{Name: "logs"})
	if err != nil {
		t.Fatal(err)
	}
	rt.AppendLogs(container.ID, []byte("one\ntwo\nthree\n"))

	tests := []struct {
		name string
		opts runtime.LogOptions
		want string
	}{
		{name: "all history", opts: runtime.LogOptions{}, want: "one\ntwo\nthree\n"},
		{name: "tail two", opts: runtime.LogOptions{Tail: 2}, want: "two\nthree\n"},
		{name: "skip history", opts: runtime.LogOptions{Follow: true, SkipHistory: true}, want: ""},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			var out bytes.Buffer
			if err := rt.StreamLogs(ctx, container.ID, test.opts, &out); err != nil {
				t.Fatalf("StreamLogs: %v", err)
			}
			if out.String() != test.want {
				t.Fatalf("StreamLogs = %q, want %q", out.String(), test.want)
			}
		})
	}
}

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
