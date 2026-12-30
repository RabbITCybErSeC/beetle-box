package state

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/RabbITCybErSeC/beetle-box/internal/domain"
)

func TestFileStoreInvalidSandboxIDRejected(t *testing.T) {
	store, err := NewFileStore(t.TempDir())
	if err != nil {
		t.Fatalf("NewFileStore() error = %v", err)
	}

	invalidIDs := []struct {
		name string
		id   string
	}{
		{name: "empty", id: ""},
		{name: "dot", id: "."},
		{name: "dotdot", id: ".."},
		{name: "traversal", id: "../escape"},
		{name: "nested slash", id: "foo/bar"},
		{name: "backslash", id: `foo\bar`},
		{name: "leading hyphen", id: "-bad"},
		{name: "whitespace", id: "bad id"},
		{name: "too long", id: "a" + string(make([]byte, 64))},
	}

	ctx := context.Background()
	for _, tc := range invalidIDs {
		t.Run(tc.name, func(t *testing.T) {
			if err := store.WithLock(ctx, tc.id, func(r *SandboxRecord) error { return nil }); !isAppError(err) {
				t.Fatalf("WithLock(%q) error = %v, want *domain.AppError", tc.id, err)
			}
			if _, err := store.Get(ctx, tc.id); !isAppError(err) {
				t.Fatalf("Get(%q) error = %v, want *domain.AppError", tc.id, err)
			}
			if err := store.Delete(ctx, tc.id); !isAppError(err) {
				t.Fatalf("Delete(%q) error = %v, want *domain.AppError", tc.id, err)
			}
		})
	}
}

func TestFileStoreWithLockCreateUpdateAndPermissions(t *testing.T) {
	baseDir := t.TempDir()
	store, err := NewFileStore(baseDir)
	if err != nil {
		t.Fatalf("NewFileStore() error = %v", err)
	}

	ctx := context.Background()
	now := time.Now().UTC().Truncate(time.Second)

	err = store.WithLock(ctx, "sb-alpha", func(rec *SandboxRecord) error {
		rec.Name = "alpha"
		rec.Profile = "strict"
		rec.Phase = domain.PhaseRunning
		rec.CreatedAt = now
		rec.UpdatedAt = now
		return nil
	})
	if err != nil {
		t.Fatalf("WithLock create error = %v", err)
	}

	statePath := filepath.Join(baseDir, "sandboxes", "sb-alpha", "state.json")
	info, err := os.Stat(statePath)
	if err != nil {
		t.Fatalf("Stat(%s) error = %v", statePath, err)
	}
	if perm := info.Mode().Perm(); perm != 0o600 {
		t.Fatalf("state.json perm = %o, want 0600", perm)
	}

	got, err := store.Get(ctx, "sb-alpha")
	if err != nil {
		t.Fatalf("Get() error = %v", err)
	}
	if got.SchemaVersion != SandboxRecordSchemaVersion || got.ID != "sb-alpha" || got.Phase != domain.PhaseRunning {
		t.Fatalf("Get() = %+v, unexpected fields", got)
	}
}

func TestFileStoreWithLockConcurrent16Goroutines(t *testing.T) {
	baseDir := t.TempDir()
	store, err := NewFileStore(baseDir)
	if err != nil {
		t.Fatalf("NewFileStore() error = %v", err)
	}

	ctx := context.Background()
	const workers = 16
	const increments = 10

	var wg sync.WaitGroup
	for w := range workers {
		wg.Add(1)
		go func(workerID int) {
			defer wg.Done()
			for i := range increments {
				err := store.WithLock(ctx, "sb-race", func(rec *SandboxRecord) error {
					rec.ProxyPID++
					rec.Name = fmt.Sprintf("worker-%d-%d", workerID, i)
					return nil
				})
				if err != nil {
					t.Errorf("worker %d iter %d WithLock error = %v", workerID, i, err)
				}
			}
		}(w)
	}
	wg.Wait()

	got, err := store.Get(ctx, "sb-race")
	if err != nil {
		t.Fatalf("Get() error = %v", err)
	}
	if got.ProxyPID != workers*increments {
		t.Fatalf("ProxyPID = %d, want %d (lost writes)", got.ProxyPID, workers*increments)
	}
	if got.SchemaVersion != SandboxRecordSchemaVersion {
		t.Fatalf("SchemaVersion = %d, want %d", got.SchemaVersion, SandboxRecordSchemaVersion)
	}

	// Ensure no leftover temp files remain in sandbox dir.
	entries, err := os.ReadDir(filepath.Join(baseDir, "sandboxes", "sb-race"))
	if err != nil {
		t.Fatalf("ReadDir() error = %v", err)
	}
	for _, entry := range entries {
		if entry.Name() != "state.json" && entry.Name() != "state.lock" {
			t.Fatalf("unexpected leftover file %q", entry.Name())
		}
	}
}

func TestFileStoreWithLockRollbackOnError(t *testing.T) {
	store, err := NewFileStore(t.TempDir())
	if err != nil {
		t.Fatalf("NewFileStore() error = %v", err)
	}

	ctx := context.Background()
	if err := store.WithLock(ctx, "sb-rollback", func(rec *SandboxRecord) error {
		rec.Phase = domain.PhaseRunning
		return nil
	}); err != nil {
		t.Fatalf("initial WithLock error = %v", err)
	}

	boom := errors.New("boom")
	err = store.WithLock(ctx, "sb-rollback", func(rec *SandboxRecord) error {
		rec.Phase = domain.PhaseStopped
		return boom
	})
	if !errors.Is(err, boom) {
		t.Fatalf("WithLock error = %v, want %v", err, boom)
	}

	got, err := store.Get(ctx, "sb-rollback")
	if err != nil {
		t.Fatalf("Get() error = %v", err)
	}
	if got.Phase != domain.PhaseRunning {
		t.Fatalf("Phase after rollback = %q, want %q", got.Phase, domain.PhaseRunning)
	}
}

func TestFileStoreWithLockContextCancellation(t *testing.T) {
	store, err := NewFileStore(t.TempDir())
	if err != nil {
		t.Fatalf("NewFileStore() error = %v", err)
	}

	locked := make(chan struct{})
	release := make(chan struct{})
	done := make(chan error, 1)

	go func() {
		done <- store.WithLock(context.Background(), "sb-lock", func(rec *SandboxRecord) error {
			close(locked)
			<-release
			return nil
		})
	}()

	<-locked
	ctx, cancel := context.WithTimeout(context.Background(), 40*time.Millisecond)
	defer cancel()

	waitErr := store.WithLock(ctx, "sb-lock", func(rec *SandboxRecord) error {
		return nil
	})
	close(release)

	if !errors.Is(waitErr, context.DeadlineExceeded) {
		t.Fatalf("waiting WithLock error = %v, want context.DeadlineExceeded", waitErr)
	}
	if holderErr := <-done; holderErr != nil {
		t.Fatalf("holder WithLock error = %v", holderErr)
	}
}

func TestFileStoreGetErrorsListAndIdempotentDelete(t *testing.T) {
	baseDir := t.TempDir()
	store, err := NewFileStore(baseDir)
	if err != nil {
		t.Fatalf("NewFileStore() error = %v", err)
	}
	ctx := context.Background()

	// Empty list before any sandbox exists.
	empty, err := store.List(ctx)
	if err != nil || len(empty) != 0 {
		t.Fatalf("initial List() = (%v, %v), want empty", empty, err)
	}

	// Not found returns structured AppError.
	if _, err := store.Get(ctx, "sb-missing"); !isAppError(err) {
		t.Fatalf("Get(missing) error = %v, want *domain.AppError", err)
	}

	// Create out of order and verify deterministic sorted List.
	for _, id := range []string{"sb-c", "sb-a", "sb-b"} {
		if err := store.WithLock(ctx, id, func(rec *SandboxRecord) error {
			rec.Phase = domain.PhaseRunning
			return nil
		}); err != nil {
			t.Fatalf("WithLock(%s) error = %v", id, err)
		}
	}

	listed, err := store.List(ctx)
	if err != nil {
		t.Fatalf("List() error = %v", err)
	}
	var gotIDs []string
	for _, r := range listed {
		gotIDs = append(gotIDs, r.ID)
	}
	wantIDs := []string{"sb-a", "sb-b", "sb-c"}
	if !slices.Equal(gotIDs, wantIDs) {
		t.Fatalf("List IDs = %v, want %v", gotIDs, wantIDs)
	}

	// Idempotent Delete.
	if err := store.Delete(ctx, "sb-b"); err != nil {
		t.Fatalf("first Delete(sb-b) error = %v", err)
	}
	if err := store.Delete(ctx, "sb-b"); err != nil {
		t.Fatalf("second Delete(sb-b) error = %v", err)
	}
	if _, err := store.Get(ctx, "sb-b"); !isAppError(err) {
		t.Fatalf("Get(sb-b) after Delete error = %v, want *domain.AppError", err)
	}

	// Unsupported future SchemaVersion fails closed.
	futurePath := filepath.Join(baseDir, "sandboxes", "sb-future", "state.json")
	if err := os.MkdirAll(filepath.Dir(futurePath), 0o700); err != nil {
		t.Fatalf("MkdirAll() error = %v", err)
	}
	if err := os.WriteFile(futurePath, []byte(`{"SchemaVersion":999,"ID":"sb-future"}`), 0o600); err != nil {
		t.Fatalf("WriteFile() error = %v", err)
	}
	if _, err := store.Get(ctx, "sb-future"); !isAppError(err) {
		t.Fatalf("Get(sb-future) error = %v, want *domain.AppError", err)
	}
	if err := store.WithLock(ctx, "sb-future", func(r *SandboxRecord) error { return nil }); !isAppError(err) {
		t.Fatalf("WithLock(sb-future) error = %v, want *domain.AppError", err)
	}

	// Corrupt JSON fails closed.
	corruptPath := filepath.Join(baseDir, "sandboxes", "sb-corrupt", "state.json")
	if err := os.MkdirAll(filepath.Dir(corruptPath), 0o700); err != nil {
		t.Fatalf("MkdirAll() error = %v", err)
	}
	if err := os.WriteFile(corruptPath, []byte(`{not-json`), 0o600); err != nil {
		t.Fatalf("WriteFile() error = %v", err)
	}
	if _, err := store.Get(ctx, "sb-corrupt"); !isAppError(err) {
		t.Fatalf("Get(sb-corrupt) error = %v, want *domain.AppError", err)
	}
}

func isAppError(err error) bool {
	var appErr *domain.AppError
	return errors.As(err, &appErr) && appErr != nil
}

func TestFileStoreEdgeCasesAndCancelledContext(t *testing.T) {
	if _, err := NewFileStore("   "); !isAppError(err) {
		t.Fatalf("NewFileStore(empty) error = %v, want *domain.AppError", err)
	}

	baseDir := t.TempDir()
	store, err := NewFileStore(baseDir)
	if err != nil {
		t.Fatalf("NewFileStore() error = %v", err)
	}

	if err := store.WithLock(context.Background(), "sb-nilfn", nil); !isAppError(err) {
		t.Fatalf("WithLock(nil) error = %v, want *domain.AppError", err)
	}

	// Non-directory or invalid-named entries under sandboxes/ should be skipped by List.
	sandboxesDir := filepath.Join(baseDir, "sandboxes")
	if err := os.MkdirAll(filepath.Join(sandboxesDir, ".hidden"), 0o700); err != nil {
		t.Fatalf("MkdirAll() error = %v", err)
	}
	if err := os.WriteFile(filepath.Join(sandboxesDir, "stray.txt"), []byte("x"), 0o600); err != nil {
		t.Fatalf("WriteFile() error = %v", err)
	}
	listed, err := store.List(context.Background())
	if err != nil || len(listed) != 0 {
		t.Fatalf("List() = (%v, %v), want empty", listed, err)
	}

	canceled, cancel := context.WithCancel(context.Background())
	cancel()
	if err := store.WithLock(canceled, "sb-x", func(*SandboxRecord) error { return nil }); !errors.Is(err, context.Canceled) {
		t.Fatalf("WithLock(canceled) = %v, want context.Canceled", err)
	}
	if _, err := store.Get(canceled, "sb-x"); !errors.Is(err, context.Canceled) {
		t.Fatalf("Get(canceled) = %v, want context.Canceled", err)
	}
	if _, err := store.List(canceled); !errors.Is(err, context.Canceled) {
		t.Fatalf("List(canceled) = %v, want context.Canceled", err)
	}
	if err := store.Delete(canceled, "sb-x"); !errors.Is(err, context.Canceled) {
		t.Fatalf("Delete(canceled) = %v, want context.Canceled", err)
	}
}

func TestFileStoreSessionFieldsRoundTrip(t *testing.T) {
	baseDir := t.TempDir()
	store, err := NewFileStore(baseDir)
	if err != nil {
		t.Fatalf("NewFileStore() error = %v", err)
	}
	ctx := context.Background()
	exitCode := 42

	if err := store.WithLock(ctx, "sb-session", func(rec *SandboxRecord) error {
		rec.Agent = "claude"
		rec.SessionAgent = "custom"
		rec.SessionID = "ag-0123456789ab"
		rec.SessionSock = "/run/beetle/sessions/ag-0123456789ab.sock"
		rec.SessionExitFile = "/run/beetle/sessions/ag-0123456789ab.exit"
		rec.SessionPhase = AgentSessionExited
		rec.SessionExitCode = &exitCode
		rec.Phase = domain.PhaseRunning
		return nil
	}); err != nil {
		t.Fatalf("WithLock() error = %v", err)
	}

	got, err := store.Get(ctx, "sb-session")
	if err != nil {
		t.Fatalf("Get() error = %v", err)
	}
	if got.SchemaVersion != SandboxRecordSchemaVersion {
		t.Fatalf("SchemaVersion = %d, want %d", got.SchemaVersion, SandboxRecordSchemaVersion)
	}
	if got.Agent != "claude" || got.SessionAgent != "custom" || got.SessionID != "ag-0123456789ab" ||
		got.SessionSock != "/run/beetle/sessions/ag-0123456789ab.sock" ||
		got.SessionExitFile != "/run/beetle/sessions/ag-0123456789ab.exit" ||
		got.SessionPhase != "exited" || got.SessionExitCode == nil || *got.SessionExitCode != 42 {
		t.Fatalf("Get() did not round-trip session fields: %+v", got)
	}

	raw, err := os.ReadFile(filepath.Join(baseDir, "sandboxes", "sb-session", "state.json"))
	if err != nil {
		t.Fatalf("ReadFile() error = %v", err)
	}
	for _, field := range []string{"session_agent", "session_id", "session_sock", "session_exit_file", "session_phase", "session_exit_code"} {
		if !strings.Contains(string(raw), `"`+field+`"`) {
			t.Fatalf("state.json missing %q: %s", field, raw)
		}
	}
}

func TestFileStoreLegacyRecordWithoutSessionFieldsIsCompatible(t *testing.T) {
	baseDir := t.TempDir()
	store, err := NewFileStore(baseDir)
	if err != nil {
		t.Fatalf("NewFileStore() error = %v", err)
	}

	// A pre-session record written by an older beetle version has schema_version 1
	// and no session fields.
	legacy := map[string]any{
		"schema_version": SandboxRecordSchemaVersion,
		"id":             "sb-legacy",
		"name":           "legacy",
		"profile":        "offline",
		"phase":          string(domain.PhaseRunning),
	}
	data, err := json.Marshal(legacy)
	if err != nil {
		t.Fatal(err)
	}
	legacyPath := filepath.Join(baseDir, "sandboxes", "sb-legacy", "state.json")
	if err := os.MkdirAll(filepath.Dir(legacyPath), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(legacyPath, data, 0o600); err != nil {
		t.Fatal(err)
	}

	got, err := store.Get(context.Background(), "sb-legacy")
	if err != nil {
		t.Fatalf("Get(legacy) error = %v", err)
	}
	if got.SchemaVersion != SandboxRecordSchemaVersion || got.ID != "sb-legacy" || got.Phase != domain.PhaseRunning {
		t.Fatalf("legacy record did not unmarshal cleanly: %+v", got)
	}
	if got.Agent != "" || got.SessionAgent != "" || got.SessionID != "" || got.SessionSock != "" || got.SessionExitFile != "" ||
		got.SessionPhase != "" || got.SessionExitCode != nil {
		t.Fatalf("legacy record invented session metadata: %+v", got)
	}

	// Empty session fields must stay omitted for backward-compatible writes.
	encoded, err := json.Marshal(SandboxRecord{SchemaVersion: SandboxRecordSchemaVersion, ID: "sb-legacy"})
	if err != nil {
		t.Fatal(err)
	}
	for _, field := range []string{"session_agent", "session_id", "session_sock", "session_exit_file", "session_phase", "session_exit_code"} {
		if strings.Contains(string(encoded), `"`+field+`"`) {
			t.Fatalf("zero-value record serialized %q: %s", field, encoded)
		}
	}
}

func TestFileStoreDeleteVsWithLockRaceAndMetadataInvariant(t *testing.T) {
	store, err := NewFileStore(t.TempDir())
	if err != nil {
		t.Fatalf("NewFileStore() error = %v", err)
	}
	ctx := context.Background()

	// Callback mutating ID/SchemaVersion must not corrupt persisted metadata.
	if err := store.WithLock(ctx, "sb-meta", func(rec *SandboxRecord) error {
		rec.ID = "hijacked"
		rec.SchemaVersion = 999
		rec.Phase = domain.PhaseRunning
		return nil
	}); err != nil {
		t.Fatalf("WithLock(meta) error = %v", err)
	}
	got, err := store.Get(ctx, "sb-meta")
	if err != nil {
		t.Fatalf("Get(meta) error = %v", err)
	}
	if got.ID != "sb-meta" || got.SchemaVersion != SandboxRecordSchemaVersion {
		t.Fatalf("metadata invariant violated: %+v", got)
	}

	// Race Delete and WithLock concurrently under -race.
	var wg sync.WaitGroup
	for range 8 {
		wg.Add(2)
		go func() {
			defer wg.Done()
			for range 15 {
				_ = store.WithLock(ctx, "sb-delrace", func(rec *SandboxRecord) error {
					rec.ProxyPID++
					return nil
				})
			}
		}()
		go func() {
			defer wg.Done()
			for range 15 {
				if err := store.Delete(ctx, "sb-delrace"); err != nil {
					t.Errorf("Delete() error = %v", err)
				}
			}
		}()
	}
	wg.Wait()
}
