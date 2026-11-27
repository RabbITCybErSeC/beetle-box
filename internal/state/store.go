package state

import (
	"context"
	"io"
	"time"

	"github.com/RabbITCybErSeC/beetle-box/internal/domain"
)

// SandboxRecordSchemaVersion tracks the on-disk JSON schema version for migrations.
const SandboxRecordSchemaVersion = 1

// SandboxRecord stores persistent metadata required for reconciliation,
// detach/resume, export, and safe removal (BB-05).
type SandboxRecord struct {
	SchemaVersion  int
	ID             string
	ContainerID    string
	Name           string
	Profile        string
	Phase          domain.SandboxPhase
	Revision       domain.RevisionHash
	ImageDigest    string
	SnapshotCommit string
	WorkspacePath  string
	ProxyPID       int
	ProxySocket    string
	GatewaySocket  string
	CreatedAt      time.Time
	UpdatedAt      time.Time
}

// Event represents an observable, redacted lifecycle or policy event.
// Fields uses map[string]any so domain.SecretValue preserves MarshalJSON redaction.
type Event struct {
	ID        string
	SandboxID string
	Timestamp time.Time
	Level     string // "info", "warn", "error"
	Source    string // "app", "proxy", "guest"
	Kind      string
	Message   string
	Fields    map[string]any
}

// Store persists sandbox state with file-locked read-modify-write semantics
// across concurrent CLI, TUI, and per-sandbox proxy processes.
type Store interface {
	WithLock(ctx context.Context, sandboxID string, fn func(*SandboxRecord) error) error
	Get(ctx context.Context, sandboxID string) (SandboxRecord, error)
	List(ctx context.Context) ([]SandboxRecord, error)
	Delete(ctx context.Context, sandboxID string) error
}

// EventSink appends redacted events, tails bounded history, and streams live updates to the TUI.
type EventSink interface {
	Append(ctx context.Context, ev Event) error
	Tail(ctx context.Context, sandboxID string, limit int) ([]Event, error)
	Subscribe(ctx context.Context, sandboxID string) (<-chan Event, error)
}

// LogRingBuffer captures streaming log bytes into a bounded line-and-byte buffer.
type LogRingBuffer interface {
	io.Writer
	Snapshot(maxLines int) []string
}
