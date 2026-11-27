package domain

import (
	"errors"
	"fmt"
)

// AppError represents a structured application error with an associated CLI exit code
// and optional remediation guidance.
type AppError struct {
	Code     string
	Message  string
	NextStep string
	ExitCode int
	Err      error
}

// Error returns a human-readable error string.
func (e *AppError) Error() string {
	if e == nil {
		return ""
	}
	base := e.Message
	if e.Code != "" {
		if base != "" {
			base = fmt.Sprintf("[%s] %s", e.Code, base)
		} else {
			base = fmt.Sprintf("[%s]", e.Code)
		}
	}
	if e.Err != nil {
		if base != "" {
			return fmt.Sprintf("%s: %v", base, e.Err)
		}
		return e.Err.Error()
	}
	return base
}

// Unwrap returns the underlying wrapped error, if any.
func (e *AppError) Unwrap() error {
	if e == nil {
		return nil
	}
	return e.Err
}

// ExitCodeOf returns ExitOK for nil errors, the AppError's ExitCode when err
// unwraps to *AppError with a non-zero ExitCode, or ExitError otherwise.
func ExitCodeOf(err error) int {
	if err == nil {
		return ExitOK
	}
	var appErr *AppError
	if errors.As(err, &appErr) && appErr != nil {
		if appErr.ExitCode == ExitOK {
			return ExitError
		}
		return appErr.ExitCode
	}
	return ExitError
}
