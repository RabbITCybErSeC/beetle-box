package state

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/RabbITCybErSeC/beetle-box/internal/domain"
)

func TestFileEventSinkInvalidSandboxID(t *testing.T) {
	sink, err := NewFileEventSink(t.TempDir())
	if err != nil {
		t.Fatalf("NewFileEventSink() error = %v", err)
	}

	ctx := context.Background()
	for _, badID := range []string{"", ".", "..", "../escape", "a/b"} {
		if err := sink.Append(ctx, Event{SandboxID: badID, Message: "hi"}); err == nil {
			t.Fatalf("Append(%q) expected error, got nil", badID)
		}
		if _, err := sink.Tail(ctx, badID, 10); err == nil {
			t.Fatalf("Tail(%q) expected error, got nil", badID)
		}
		if _, err := sink.Subscribe(ctx, badID); err == nil {
			t.Fatalf("Subscribe(%q) expected error, got nil", badID)
		}
	}
}

func TestFileEventSinkSecretRedactionAcrossDiskTailAndSubscribe(t *testing.T) {
	baseDir := t.TempDir()
	sink, err := NewFileEventSink(baseDir)
	if err != nil {
		t.Fatalf("NewFileEventSink() error = %v", err)
	}

	const registeredSecret = "sk-live-supersecret-123"
	const secretValueRaw = "sk-ant-999"
	const authRaw = "Bearer raw-auth-token-xyz"
	const nestedPass = "hunter2-secret"

	sink.RegisterSecret(domain.NewSecret(registeredSecret))

	subCtx, cancelSub := context.WithCancel(context.Background())
	defer cancelSub()

	ch, err := sink.Subscribe(subCtx, "sb-sec")
	if err != nil {
		t.Fatalf("Subscribe() error = %v", err)
	}

	ev := Event{
		ID:        "ev-1",
		SandboxID: "sb-sec",
		Level:     "info",
		Source:    "proxy",
		Kind:      "credential_check",
		Message:   "used token " + registeredSecret + " for upstream",
		Fields: map[string]any{
			"grant":         domain.NewSecret(secretValueRaw),
			"authorization": authRaw,
			"api_key":       "key-abc",
			"token":         "tok-def",
			"secret":        "sec-ghi",
			"nested": map[string]any{
				"password": nestedPass,
				"safe":     "ok",
			},
		},
	}

	if err := sink.Append(context.Background(), ev); err != nil {
		t.Fatalf("Append() error = %v", err)
	}

	// 1. Check disk file directly.
	rawDisk, err := os.ReadFile(filepath.Join(baseDir, "sandboxes", "sb-sec", "events.jsonl"))
	if err != nil {
		t.Fatalf("ReadFile(events.jsonl) error = %v", err)
	}
	diskStr := string(rawDisk)
	for _, forbidden := range []string{registeredSecret, secretValueRaw, authRaw, "key-abc", "tok-def", "sec-ghi", nestedPass} {
		if strings.Contains(diskStr, forbidden) {
			t.Fatalf("events.jsonl leaked secret %q: %s", forbidden, diskStr)
		}
	}
	if !strings.Contains(diskStr, "[REDACTED]") {
		t.Fatalf("events.jsonl missing [REDACTED]: %s", diskStr)
	}

	// 2. Check Tail output.
	tailed, err := sink.Tail(context.Background(), "sb-sec", 0)
	if err != nil || len(tailed) != 1 {
		t.Fatalf("Tail() = (%v, %v), want 1 event", tailed, err)
	}
	if strings.Contains(tailed[0].Message, registeredSecret) {
		t.Fatalf("Tail message leaked secret: %q", tailed[0].Message)
	}
	if tailed[0].Fields["authorization"] != "[REDACTED]" {
		t.Fatalf("Tail authorization = %v, want [REDACTED]", tailed[0].Fields["authorization"])
	}

	// 3. Check live subscriber event.
	select {
	case subEv := <-ch:
		if strings.Contains(subEv.Message, registeredSecret) {
			t.Fatalf("Subscribe message leaked secret: %q", subEv.Message)
		}
		if subEv.Fields["grant"] != "[REDACTED]" {
			t.Fatalf("Subscribe grant = %v, want [REDACTED]", subEv.Fields["grant"])
		}
		nested, _ := subEv.Fields["nested"].(map[string]any)
		if nested["password"] != "[REDACTED]" || nested["safe"] != "ok" {
			t.Fatalf("Subscribe nested = %#v, want password redacted and safe=ok", nested)
		}
	case <-time.After(time.Second):
		t.Fatal("timed out waiting for subscriber event")
	}
}

func TestFileEventSinkRetentionBoundsAndTruncation(t *testing.T) {
	baseDir := t.TempDir()
	const maxEvents = 50
	const maxBytes = 16384

	sink, err := NewFileEventSink(
		baseDir,
		WithMaxEvents(maxEvents),
		WithMaxBytes(maxBytes),
	)
	if err != nil {
		t.Fatalf("NewFileEventSink() error = %v", err)
	}

	ctx := context.Background()
	bigMsg := strings.Repeat("x", 32*1024)

	for i := range 200 {
		msg := fmt.Sprintf("event-%03d", i)
		if i == 150 {
			msg = bigMsg
		}
		if err := sink.Append(ctx, Event{
			ID:        fmt.Sprintf("id-%03d", i),
			SandboxID: "sb-bound",
			Level:     "info",
			Source:    "app",
			Kind:      "tick",
			Message:   msg,
		}); err != nil {
			t.Fatalf("Append(%d) error = %v", i, err)
		}
	}

	tailed, err := sink.Tail(ctx, "sb-bound", 0)
	if err != nil {
		t.Fatalf("Tail(0) error = %v", err)
	}
	if len(tailed) > maxEvents || len(tailed) == 0 {
		t.Fatalf("Tail(0) len = %d, want 1..%d", len(tailed), maxEvents)
	}
	// Verify chronological order and that the final event is present.
	if tailed[len(tailed)-1].ID != "id-199" {
		t.Fatalf("last tailed ID = %q, want id-199", tailed[len(tailed)-1].ID)
	}

	// Verify Tail(limit) returns the most recent N events.
	last5, err := sink.Tail(ctx, "sb-bound", 5)
	if err != nil {
		t.Fatalf("Tail(5) error = %v", err)
	}
	if len(last5) != 5 || last5[0].ID != "id-195" || last5[4].ID != "id-199" {
		t.Fatalf("Tail(5) = %v, want id-195..id-199", last5)
	}

	info, err := os.Stat(filepath.Join(baseDir, "sandboxes", "sb-bound", "events.jsonl"))
	if err != nil {
		t.Fatalf("Stat(events.jsonl) error = %v", err)
	}
	if info.Size() > maxBytes {
		t.Fatalf("events.jsonl size = %d, want <= %d", info.Size(), maxBytes)
	}
}

func TestFileEventSinkSubscribeNonBlockingAndCancelCleanup(t *testing.T) {
	sink, err := NewFileEventSink(t.TempDir())
	if err != nil {
		t.Fatalf("NewFileEventSink() error = %v", err)
	}

	activeCtx, cancelActive := context.WithCancel(context.Background())
	slowCtx, cancelSlow := context.WithCancel(context.Background())

	activeCh, err := sink.Subscribe(activeCtx, "sb-sub")
	if err != nil {
		t.Fatalf("Subscribe(active) error = %v", err)
	}
	slowCh, err := sink.Subscribe(slowCtx, "sb-sub")
	if err != nil {
		t.Fatalf("Subscribe(slow) error = %v", err)
	}

	const total = 100
	var received []string
	var recvWG sync.WaitGroup
	recvWG.Add(1)
	go func() {
		defer recvWG.Done()
		for ev := range activeCh {
			received = append(received, ev.ID)
		}
	}()

	var appendWG sync.WaitGroup
	for i := range total {
		appendWG.Add(1)
		go func(idx int) {
			defer appendWG.Done()
			if err := sink.Append(context.Background(), Event{
				ID:        fmt.Sprintf("ev-%d", idx),
				SandboxID: "sb-sub",
				Message:   "live",
			}); err != nil {
				t.Errorf("Append(%d) error = %v", idx, err)
			}
		}(i)
	}
	appendWG.Wait()

	// Cancel both subscribers and verify both channels close cleanly.
	cancelActive()
	cancelSlow()

	recvWG.Wait()
	if len(received) == 0 {
		t.Fatal("active subscriber received 0 events")
	}

	// Drain slowCh until closed.
	deadline := time.After(time.Second)
	for {
		select {
		case _, ok := <-slowCh:
			if !ok {
				return
			}
		case <-deadline:
			t.Fatal("slowCh did not close after context cancellation")
		}
	}
}

func TestFileEventSinkAppErrorOnEmptyBaseDir(t *testing.T) {
	if _, err := NewFileEventSink(""); err == nil {
		t.Fatal("expected error for empty baseDir")
	} else {
		var appErr *domain.AppError
		if !errors.As(err, &appErr) {
			t.Fatalf("error = %T, want *domain.AppError", err)
		}
	}
}

func TestFileEventSinkOptionsComplexRedactionAndErrors(t *testing.T) {
	baseDir := t.TempDir()
	sink, err := NewFileEventSink(
		baseDir,
		WithMaxLineBytes(256),
		WithRedactedValues("lit-secret-1", ""),
	)
	if err != nil {
		t.Fatalf("NewFileEventSink() error = %v", err)
	}

	// Empty and duplicate RegisterSecret calls should be safe.
	sink.RegisterSecret(domain.SecretValue{})
	sink.RegisterSecret(domain.NewSecret("lit-secret-1"))

	// Tail on missing sandbox returns empty slice.
	empty, err := sink.Tail(context.Background(), "sb-empty", 10)
	if err != nil || len(empty) != 0 {
		t.Fatalf("Tail(empty) = (%v, %v), want empty", empty, err)
	}

	// Complex nested types + oversized Fields should be redacted and capped under 256 bytes.
	secPtr := domain.NewSecret("ptr-secret-val")
	ev := Event{
		ID:        "ev-complex",
		SandboxID: "sb-complex",
		Message:   strings.Repeat("m", 300),
		Fields: map[string]any{
			"ptr":   &secPtr,
			"count": 42,
			"smap": map[string]string{
				"token": "raw-tok",
				"note":  "contains lit-secret-1",
			},
			"alist": []any{"ok", "has lit-secret-1", domain.NewSecret("slice-sec")},
			"slist": []string{"lit-secret-1", "clean"},
		},
	}
	if err := sink.Append(context.Background(), ev); err != nil {
		t.Fatalf("Append(complex) error = %v", err)
	}

	raw, err := os.ReadFile(filepath.Join(baseDir, "sandboxes", "sb-complex", "events.jsonl"))
	if err != nil {
		t.Fatalf("ReadFile() error = %v", err)
	}
	if len(raw) > 256 {
		t.Fatalf("line len = %d, want <= 256", len(raw))
	}
	for _, leaked := range []string{"ptr-secret-val", "raw-tok", "lit-secret-1", "slice-sec"} {
		if strings.Contains(string(raw), leaked) {
			t.Fatalf("leaked %q in %s", leaked, string(raw))
		}
	}

	// Append a complex event with a larger line cap to verify nested map/slice redaction in Tail.
	sink2, err := NewFileEventSink(baseDir, WithRedactedValues("lit-secret-1"))
	if err != nil {
		t.Fatalf("NewFileEventSink(2) error = %v", err)
	}
	smallEv := Event{
		ID:        "ev-small",
		SandboxID: "sb-small",
		Message:   "ok",
		Fields: map[string]any{
			"ptr":   &secPtr,
			"count": 7,
			"smap":  map[string]string{"token": "raw-tok", "note": "lit-secret-1"},
			"alist": []any{"lit-secret-1"},
			"slist": []string{"lit-secret-1"},
		},
	}
	if err := sink2.Append(context.Background(), smallEv); err != nil {
		t.Fatalf("Append(small) error = %v", err)
	}
	tailed, err := sink2.Tail(context.Background(), "sb-small", 0)
	if err != nil || len(tailed) != 1 {
		t.Fatalf("Tail(small) = (%v, %v)", tailed, err)
	}
	if tailed[0].Fields["ptr"] != "[REDACTED]" {
		t.Fatalf("ptr = %v, want [REDACTED]", tailed[0].Fields["ptr"])
	}

	// Corrupt JSONL line fails closed on Tail.
	corruptPath := filepath.Join(baseDir, "sandboxes", "sb-corrupt-ev", "events.jsonl")
	if err := os.MkdirAll(filepath.Dir(corruptPath), 0o700); err != nil {
		t.Fatalf("MkdirAll() error = %v", err)
	}
	if err := os.WriteFile(corruptPath, []byte("{bad-json\n"), 0o600); err != nil {
		t.Fatalf("WriteFile() error = %v", err)
	}
	if _, err := sink.Tail(context.Background(), "sb-corrupt-ev", 0); err == nil {
		t.Fatal("expected error for corrupt events.jsonl")
	}

	// Cancelled context fails promptly.
	canceled, cancel := context.WithCancel(context.Background())
	cancel()
	if err := sink.Append(canceled, Event{SandboxID: "sb-small"}); !errors.Is(err, context.Canceled) {
		t.Fatalf("Append(canceled) = %v, want context.Canceled", err)
	}
	if _, err := sink.Tail(canceled, "sb-small", 1); !errors.Is(err, context.Canceled) {
		t.Fatalf("Tail(canceled) = %v, want context.Canceled", err)
	}
	if _, err := sink.Subscribe(canceled, "sb-small"); !errors.Is(err, context.Canceled) {
		t.Fatalf("Subscribe(canceled) = %v, want context.Canceled", err)
	}
}

func TestFileEventSinkH5ArbitraryTypesAndM7LargeMetadata(t *testing.T) {
	baseDir := t.TempDir()
	const lit = "super-secret-literal-987"
	sink, err := NewFileEventSink(baseDir, WithRedactedValues(lit), WithMaxLineBytes(2048))
	if err != nil {
		t.Fatalf("NewFileEventSink() error = %v", err)
	}

	type customPayload struct {
		Token string
		Safe  string
	}

	ev := Event{
		ID:        "ev-h5",
		SandboxID: "sb-h5",
		Kind:      strings.Repeat("k", 200*1024),
		Message:   "headers and structs",
		Fields: map[string]any{
			"headers": http.Header{
				"Authorization": {"Bearer hdr-secret"},
				"X-Api-Key":     {"hdr-apikey"},
				"Accept":        {"application/json"},
			},
			"cookie":    "session=cookie-secret",
			"raw_bytes": []byte("prefix-" + lit + "-suffix"),
			"struct":    customPayload{Token: "struct-tok", Safe: "ok"},
			"slices":    []map[string]any{{"token": "slice-tok", "ok": "yes"}},
			"key-" + lit: "val",
		},
	}
	if err := sink.Append(context.Background(), ev); err != nil {
		t.Fatalf("Append(h5) error = %v", err)
	}

	raw, err := os.ReadFile(filepath.Join(baseDir, "sandboxes", "sb-h5", "events.jsonl"))
	if err != nil {
		t.Fatalf("ReadFile() error = %v", err)
	}
	if len(raw) > 2048 {
		t.Fatalf("line len = %d, want <= 2048", len(raw))
	}
	for _, leaked := range []string{lit, "hdr-secret", "hdr-apikey", "cookie-secret", "struct-tok", "slice-tok"} {
		if strings.Contains(string(raw), leaked) {
			t.Fatalf("events.jsonl leaked %q: %s", leaked, string(raw))
		}
	}

	tailed, err := sink.Tail(context.Background(), "sb-h5", 0)
	if err != nil || len(tailed) != 1 {
		t.Fatalf("Tail(h5) = (%v, %v), want 1 event", tailed, err)
	}
	if len(tailed[0].Kind) > maxMetaFieldBytes {
		t.Fatalf("Kind len = %d, want <= %d", len(tailed[0].Kind), maxMetaFieldBytes)
	}

	// Impossibly small line cap fails closed with *domain.AppError.
	tinySink, err := NewFileEventSink(baseDir, WithMaxLineBytes(10))
	if err != nil {
		t.Fatalf("NewFileEventSink(tiny) error = %v", err)
	}
	if err := tinySink.Append(context.Background(), Event{SandboxID: "sb-tiny", Message: "hi"}); err == nil {
		t.Fatal("expected EVENT_TOO_LARGE error, got nil")
	}
}
