package domain

import (
	"crypto/subtle"
	"encoding/json"
	"fmt"
	"log/slog"
)

const redactedPlaceholder = "[REDACTED]"

type secretBox struct {
	raw string
}

// SecretValue wraps a sensitive string behind an unexported pointer so that
// formatting (including reflection into unexported struct fields via fmt %+v
// or slog), JSON/text serialization, and logging never disclose the raw value.
//
// Always compare secrets via Equal rather than == (which compares pointers).
type SecretValue struct {
	box *secretBox
}

// NewSecret wraps a raw secret string in a SecretValue.
func NewSecret(raw string) SecretValue {
	if raw == "" {
		return SecretValue{}
	}
	return SecretValue{box: &secretBox{raw: raw}}
}

// Expose returns the underlying raw secret value.
// Callers must restrict use to credential injection and proxy boundaries.
func (s SecretValue) Expose() string {
	if s.box == nil {
		return ""
	}
	return s.box.raw
}

// IsEmpty reports whether the wrapped secret is empty.
func (s SecretValue) IsEmpty() bool {
	return s.box == nil || s.box.raw == ""
}

// Equal performs a constant-time comparison of the underlying secret bytes.
func (s SecretValue) Equal(other SecretValue) bool {
	a, b := s.Expose(), other.Expose()
	return subtle.ConstantTimeCompare([]byte(a), []byte(b)) == 1
}

// String implements fmt.Stringer without revealing the raw secret.
func (s SecretValue) String() string {
	return redactedPlaceholder
}

// GoString implements fmt.GoStringer without revealing the raw secret.
func (s SecretValue) GoString() string {
	return "SecretValue(" + redactedPlaceholder + ")"
}

// Format implements fmt.Formatter so verbs like %s, %v, %+v, and %q always redact.
func (s SecretValue) Format(st fmt.State, verb rune) {
	if verb == 'v' && st.Flag('#') {
		_, _ = st.Write([]byte(s.GoString()))
		return
	}
	_, _ = st.Write([]byte(redactedPlaceholder))
}

// MarshalJSON implements json.Marshaler without revealing the raw secret.
func (s SecretValue) MarshalJSON() ([]byte, error) {
	return json.Marshal(redactedPlaceholder)
}

// MarshalText implements encoding.TextMarshaler without revealing the raw secret.
// YAML encoders (including yaml.v3) honor encoding.TextMarshaler.
func (s SecretValue) MarshalText() ([]byte, error) {
	return []byte(redactedPlaceholder), nil
}

// LogValue implements slog.LogValuer without revealing the raw secret.
func (s SecretValue) LogValue() slog.Value {
	return slog.StringValue(redactedPlaceholder)
}
