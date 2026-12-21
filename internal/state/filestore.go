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
	"syscall"
	"time"

	"github.com/RabbITCybErSeC/beetle-box/internal/domain"
)

var _ Store = (*FileStore)(nil)

// FileStore persists SandboxRecord values as file-locked JSON files under
// <baseDir>/sandboxes/<sandboxID>/state.json (BB-05, G5).
type FileStore struct {
	baseDir string
	locks   *lockRegistry
}

// NewFileStore constructs a FileStore rooted at baseDir.
func NewFileStore(baseDir string) (*FileStore, error) {
	if strings.TrimSpace(baseDir) == "" {
		return nil, &domain.AppError{
			Code:     "INVALID_BASE_DIR",
			Message:  "state store base directory must not be empty",
			ExitCode: domain.ExitUsage,
		}
	}
	return &FileStore{
		baseDir: filepath.Clean(baseDir),
		locks:   newLockRegistry(),
	}, nil
}

func (fileStore *FileStore) WithCredentialLock(ctx context.Context, run func() error) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := os.MkdirAll(fileStore.baseDir, 0o700); err != nil {
		return err
	}
	lock, err := acquireFlock(ctx, filepath.Join(fileStore.baseDir, "credentials.lock"), true)
	if err != nil {
		return err
	}
	defer releaseFlock(lock)
	return run()
}

// WithLock acquires an exclusive in-process and advisory flock lock for sandboxID,
// loads the current SandboxRecord (or initializes a new one), invokes fn, and
// atomically persists the updated record if fn returns nil.
func (s *FileStore) WithLock(ctx context.Context, sandboxID string, fn func(*SandboxRecord) error) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := validateSandboxID(sandboxID); err != nil {
		return err
	}
	if fn == nil {
		return &domain.AppError{
			Code:     "INVALID_CALLBACK",
			Message:  "WithLock callback must not be nil",
			ExitCode: domain.ExitUsage,
		}
	}

	mu := s.locks.get(sandboxID)
	if err := acquireInProcessLock(ctx, mu, true); err != nil {
		return err
	}
	defer mu.Unlock()

	dir := s.sandboxDir(sandboxID)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return fmt.Errorf("create sandbox state directory: %w", err)
	}

	flockFile, err := acquireFlock(ctx, filepath.Join(dir, "state.lock"), true)
	if err != nil {
		return err
	}
	defer releaseFlock(flockFile)

	statePath := filepath.Join(dir, "state.json")
	rec, err := readSandboxRecord(statePath, sandboxID, true)
	if err != nil {
		return err
	}

	if err := fn(&rec); err != nil {
		return err
	}

	rec.SchemaVersion = SandboxRecordSchemaVersion
	rec.ID = sandboxID

	data, err := json.MarshalIndent(rec, "", "  ")
	if err != nil {
		return fmt.Errorf("marshal sandbox state: %w", err)
	}
	data = append(data, '\n')

	return writeFileAtomic(statePath, data, 0o600)
}

// Get reads the persisted SandboxRecord for sandboxID under a shared lock.
func (s *FileStore) Get(ctx context.Context, sandboxID string) (SandboxRecord, error) {
	if err := ctx.Err(); err != nil {
		return SandboxRecord{}, err
	}
	if err := validateSandboxID(sandboxID); err != nil {
		return SandboxRecord{}, err
	}

	mu := s.locks.get(sandboxID)
	if err := acquireInProcessLock(ctx, mu, false); err != nil {
		return SandboxRecord{}, err
	}
	defer mu.RUnlock()

	dir := s.sandboxDir(sandboxID)
	statePath := filepath.Join(dir, "state.json")
	if _, err := os.Stat(statePath); os.IsNotExist(err) {
		return SandboxRecord{}, notFoundError(sandboxID)
	}

	flockFile, err := acquireFlock(ctx, filepath.Join(dir, "state.lock"), false)
	if err != nil {
		if os.IsNotExist(err) {
			return SandboxRecord{}, notFoundError(sandboxID)
		}
		return SandboxRecord{}, err
	}
	defer releaseFlock(flockFile)

	return readSandboxRecord(statePath, sandboxID, false)
}

// List returns all persisted SandboxRecords sorted deterministically by ID.
func (s *FileStore) List(ctx context.Context) ([]SandboxRecord, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}

	sandboxesDir := filepath.Join(s.baseDir, "sandboxes")
	entries, err := os.ReadDir(sandboxesDir)
	if os.IsNotExist(err) {
		return []SandboxRecord{}, nil
	}
	if err != nil {
		return nil, fmt.Errorf("read sandboxes directory: %w", err)
	}

	records := make([]SandboxRecord, 0, len(entries))
	for _, entry := range entries {
		if !entry.IsDir() {
			continue
		}
		id := entry.Name()
		if validateSandboxID(id) != nil {
			continue
		}
		rec, err := s.Get(ctx, id)
		if err != nil {
			var appErr *domain.AppError
			if errors.As(err, &appErr) && appErr.Code == "SANDBOX_NOT_FOUND" {
				continue
			}
			return nil, err
		}
		records = append(records, rec)
	}

	slices.SortFunc(records, func(a, b SandboxRecord) int {
		return strings.Compare(a.ID, b.ID)
	})
	return records, nil
}

// Delete removes the persisted state directory for sandboxID idempotently.
func (s *FileStore) Delete(ctx context.Context, sandboxID string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := validateSandboxID(sandboxID); err != nil {
		return err
	}

	mu := s.locks.get(sandboxID)
	if err := acquireInProcessLock(ctx, mu, true); err != nil {
		return err
	}
	defer mu.Unlock()

	dir := s.sandboxDir(sandboxID)
	if _, err := os.Stat(dir); os.IsNotExist(err) {
		return nil
	}

	lockPath := filepath.Join(dir, "state.lock")
	if _, err := os.Stat(lockPath); err == nil {
		flockFile, err := acquireFlock(ctx, lockPath, true)
		if err != nil && !os.IsNotExist(err) {
			return err
		}
		defer releaseFlock(flockFile)
	}

	if err := os.RemoveAll(dir); err != nil {
		return fmt.Errorf("remove sandbox state directory: %w", err)
	}
	return nil
}

func (s *FileStore) sandboxDir(sandboxID string) string {
	return filepath.Join(s.baseDir, "sandboxes", sandboxID)
}

func readSandboxRecord(statePath, sandboxID string, allowMissing bool) (SandboxRecord, error) {
	raw, err := os.ReadFile(statePath)
	if os.IsNotExist(err) {
		if allowMissing {
			return SandboxRecord{
				SchemaVersion: SandboxRecordSchemaVersion,
				ID:            sandboxID,
			}, nil
		}
		return SandboxRecord{}, notFoundError(sandboxID)
	}
	if err != nil {
		return SandboxRecord{}, fmt.Errorf("read sandbox state: %w", err)
	}

	var rec SandboxRecord
	if err := json.Unmarshal(raw, &rec); err != nil {
		return SandboxRecord{}, &domain.AppError{
			Code:     "STATE_CORRUPT",
			Message:  fmt.Sprintf("corrupt state file for sandbox %q", sandboxID),
			ExitCode: domain.ExitError,
			Err:      err,
		}
	}
	if rec.SchemaVersion != SandboxRecordSchemaVersion {
		return SandboxRecord{}, &domain.AppError{
			Code:     "UNSUPPORTED_SCHEMA_VERSION",
			Message:  fmt.Sprintf("unsupported state schema version %d for sandbox %q", rec.SchemaVersion, sandboxID),
			ExitCode: domain.ExitError,
		}
	}
	return rec, nil
}

func notFoundError(sandboxID string) error {
	return &domain.AppError{
		Code:     "SANDBOX_NOT_FOUND",
		Message:  fmt.Sprintf("sandbox %q not found", sandboxID),
		ExitCode: domain.ExitError,
	}
}

// validateSandboxID enforces safe path-segment characters: ^[a-zA-Z0-9][a-zA-Z0-9_-]{0,63}$.
func validateSandboxID(sandboxID string) error {
	if len(sandboxID) < 1 || len(sandboxID) > 64 {
		return invalidSandboxIDError(sandboxID)
	}
	for i := range len(sandboxID) {
		c := sandboxID[i]
		isAlphaNum := (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9')
		if i == 0 {
			if !isAlphaNum {
				return invalidSandboxIDError(sandboxID)
			}
			continue
		}
		if !isAlphaNum && c != '-' && c != '_' {
			return invalidSandboxIDError(sandboxID)
		}
	}
	return nil
}

func invalidSandboxIDError(sandboxID string) error {
	return &domain.AppError{
		Code:     "INVALID_SANDBOX_ID",
		Message:  fmt.Sprintf("invalid sandbox ID %q", sandboxID),
		ExitCode: domain.ExitUsage,
	}
}

type lockRegistry struct {
	mu    sync.Mutex
	locks map[string]*sync.RWMutex
}

func newLockRegistry() *lockRegistry {
	return &lockRegistry{locks: make(map[string]*sync.RWMutex)}
}

func (r *lockRegistry) get(id string) *sync.RWMutex {
	r.mu.Lock()
	defer r.mu.Unlock()
	m, ok := r.locks[id]
	if !ok {
		m = &sync.RWMutex{}
		r.locks[id] = m
	}
	return m
}

func acquireInProcessLock(ctx context.Context, mu *sync.RWMutex, exclusive bool) error {
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		if exclusive {
			if mu.TryLock() {
				return nil
			}
		} else {
			if mu.TryRLock() {
				return nil
			}
		}
		timer := time.NewTimer(2 * time.Millisecond)
		select {
		case <-ctx.Done():
			timer.Stop()
			return ctx.Err()
		case <-timer.C:
		}
	}
}

func acquireFlock(ctx context.Context, lockPath string, exclusive bool) (*os.File, error) {
	how := syscall.LOCK_SH
	if exclusive {
		how = syscall.LOCK_EX
	}

	for {
		if err := ctx.Err(); err != nil {
			return nil, err
		}

		f, err := os.OpenFile(lockPath, os.O_CREATE|os.O_RDWR, 0o600)
		if err != nil {
			return nil, err
		}

		err = syscall.Flock(int(f.Fd()), how|syscall.LOCK_NB)
		if err == nil {
			fi, fstatErr := f.Stat()
			pi, statErr := os.Stat(lockPath)
			if fstatErr == nil && statErr == nil && os.SameFile(fi, pi) {
				return f, nil
			}
			// Lock file was unlinked or replaced while acquiring; release and retry.
			releaseFlock(f)
			continue
		}

		_ = f.Close()
		if !errors.Is(err, syscall.EWOULDBLOCK) && !errors.Is(err, syscall.EAGAIN) {
			return nil, fmt.Errorf("flock %s: %w", lockPath, err)
		}

		timer := time.NewTimer(5 * time.Millisecond)
		select {
		case <-ctx.Done():
			timer.Stop()
			return nil, ctx.Err()
		case <-timer.C:
		}
	}
}

func releaseFlock(f *os.File) {
	if f == nil {
		return
	}
	_ = syscall.Flock(int(f.Fd()), syscall.LOCK_UN)
	_ = f.Close()
}

func writeFileAtomic(targetPath string, data []byte, perm os.FileMode) error {
	dir := filepath.Dir(targetPath)
	tmp, err := os.CreateTemp(dir, ".tmp-*")
	if err != nil {
		return fmt.Errorf("create temp file: %w", err)
	}
	tmpPath := tmp.Name()
	cleanup := true
	defer func() {
		if cleanup {
			_ = os.Remove(tmpPath)
		}
	}()

	if err := tmp.Chmod(perm); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("chmod temp file: %w", err)
	}
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("write temp file: %w", err)
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("sync temp file: %w", err)
	}
	if err := tmp.Close(); err != nil {
		return fmt.Errorf("close temp file: %w", err)
	}
	if err := os.Rename(tmpPath, targetPath); err != nil {
		return fmt.Errorf("rename temp file: %w", err)
	}
	cleanup = false
	return nil
}
