package domain

import (
	"bytes"
	"encoding/json"
	"fmt"
	"log/slog"
	"strings"
	"testing"
)

func TestSecretValueRedaction(t *testing.T) {
	const raw = "sk-ant-super-secret-token-12345"
	sec := NewSecret(raw)

	if got := sec.Expose(); got != raw {
		t.Fatalf("Expose() = %q, want %q", got, raw)
	}
	if sec.IsEmpty() {
		t.Fatalf("IsEmpty() = true, want false")
	}
	if !NewSecret("").IsEmpty() {
		t.Fatalf("NewSecret(\"\").IsEmpty() = false, want true")
	}
	var zero SecretValue
	if !zero.IsEmpty() || zero.Expose() != "" {
		t.Fatalf("zero SecretValue should be empty")
	}
	if !sec.Equal(NewSecret(raw)) {
		t.Fatalf("Equal(same) = false, want true")
	}
	if sec.Equal(NewSecret("other-token")) {
		t.Fatalf("Equal(different) = true, want false")
	}

	assertRedacted := func(name, output, wantSubstring string) {
		t.Helper()
		if strings.Contains(output, raw) {
			t.Fatalf("%s leaked raw secret: %q", name, output)
		}
		if wantSubstring != "" && !strings.Contains(output, wantSubstring) {
			t.Fatalf("%s = %q, want substring %q", name, output, wantSubstring)
		}
	}

	assertRedacted("fmt %s", fmt.Sprintf("%s", sec), "[REDACTED]")
	assertRedacted("fmt %v", fmt.Sprintf("%v", sec), "[REDACTED]")
	assertRedacted("fmt %+v", fmt.Sprintf("%+v", sec), "[REDACTED]")
	assertRedacted("fmt %q", fmt.Sprintf("%q", sec), "[REDACTED]")
	assertRedacted("fmt %#v", fmt.Sprintf("%#v", sec), "SecretValue([REDACTED])")
	assertRedacted("fmt %+v ptr", fmt.Sprintf("%+v", &sec), "[REDACTED]")

	jsonBytes, err := json.Marshal(sec)
	if err != nil {
		t.Fatalf("json.Marshal(sec) error = %v", err)
	}
	assertRedacted("json.Marshal(sec)", string(jsonBytes), `"[REDACTED]"`)

	type exportedPayload struct {
		Name  string      `json:"name"`
		Token SecretValue `json:"token"`
	}
	p := exportedPayload{Name: "anthropic", Token: sec}
	assertRedacted("fmt %+v exported struct", fmt.Sprintf("%+v", p), "[REDACTED]")

	structJSON, err := json.Marshal(p)
	if err != nil {
		t.Fatalf("json.Marshal(struct) error = %v", err)
	}
	assertRedacted("json.Marshal(struct)", string(structJSON), `"[REDACTED]"`)

	// Unexported struct fields cannot have methods invoked by fmt/slog reflection;
	// pointer-boxing guarantees the raw secret still never leaks.
	type unexportedHolder struct {
		name string
		tok  SecretValue
	}
	h := unexportedHolder{name: "gateway", tok: sec}
	assertRedacted("fmt %v unexported struct", fmt.Sprintf("%v", h), "")
	assertRedacted("fmt %+v unexported struct", fmt.Sprintf("%+v", h), "")
	assertRedacted("fmt %#v unexported struct", fmt.Sprintf("%#v", h), "")

	var textLog bytes.Buffer
	textLogger := slog.New(slog.NewTextHandler(&textLog, nil))
	textLogger.Info("holder debug", "h", h, "sec", sec)
	assertRedacted("slog TextHandler unexported struct", textLog.String(), "[REDACTED]")

	textBytes, err := sec.MarshalText()
	if err != nil {
		t.Fatalf("MarshalText() error = %v", err)
	}
	assertRedacted("MarshalText", string(textBytes), "[REDACTED]")

	var jsonLog bytes.Buffer
	jsonLogger := slog.New(slog.NewJSONHandler(&jsonLog, nil))
	jsonLogger.Info("injecting secret", "secret", sec, "secret_ptr", &sec, "holder", h)
	assertRedacted("slog JSONHandler", jsonLog.String(), "[REDACTED]")
}
