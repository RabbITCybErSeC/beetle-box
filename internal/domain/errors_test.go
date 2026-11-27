package domain

import (
	"errors"
	"fmt"
	"strings"
	"testing"
)

func TestExitCodeOf(t *testing.T) {
	baseErr := errors.New("underlying io failure")

	tests := []struct {
		name string
		err  error
		want int
	}{
		{
			name: "nil error",
			err:  nil,
			want: ExitOK,
		},
		{
			name: "standard error",
			err:  errors.New("boom"),
			want: ExitError,
		},
		{
			name: "AppError with unset ExitCode fails closed to ExitError",
			err: &AppError{
				Code:    "UNSPECIFIED",
				Message: "missing exit code",
			},
			want: ExitError,
		},
		{
			name: "direct AppError policy denied",
			err: &AppError{
				Code:     "POLICY_DENIED",
				Message:  "egress blocked",
				ExitCode: ExitPolicyDenied,
			},
			want: ExitPolicyDenied,
		},
		{
			name: "wrapped AppError via fmt.Errorf",
			err: fmt.Errorf("starting sandbox: %w", &AppError{
				Code:     "APPROVAL_REQUIRED",
				Message:  "revision not approved",
				NextStep: "run beetle plan --approve",
				ExitCode: ExitApprovalRequired,
				Err:      baseErr,
			}),
			want: ExitApprovalRequired,
		},
		{
			name: "wrapped AppError prerequisite",
			err: fmt.Errorf("outer: %w", &AppError{
				Code:     "PREREQ_MISSING",
				Message:  "apple container runtime unavailable",
				ExitCode: ExitPrerequisiteError,
			}),
			want: ExitPrerequisiteError,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if got := ExitCodeOf(tc.err); got != tc.want {
				t.Fatalf("ExitCodeOf(%v) = %d, want %d", tc.err, got, tc.want)
			}
		})
	}
}

func TestAppErrorFormattingAndUnwrap(t *testing.T) {
	inner := errors.New("socket closed")
	appErr := &AppError{
		Code:     "PROXY_FAIL",
		Message:  "proxy failed to start",
		NextStep: "check logs",
		ExitCode: ExitRuntimeExecError,
		Err:      inner,
	}

	if !errors.Is(appErr, inner) {
		t.Fatalf("errors.Is(appErr, inner) = false, want true")
	}
	msg := appErr.Error()
	for _, substr := range []string{"PROXY_FAIL", "proxy failed to start", "socket closed"} {
		if !strings.Contains(msg, substr) {
			t.Fatalf("Error() = %q, expected substring %q", msg, substr)
		}
	}

	var nilErr *AppError
	if nilErr.Error() != "" {
		t.Fatalf("nil AppError.Error() = %q, want empty", nilErr.Error())
	}
	if nilErr.Unwrap() != nil {
		t.Fatalf("nil AppError.Unwrap() = %v, want nil", nilErr.Unwrap())
	}
}
