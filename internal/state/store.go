package state

import (
	"context"
	"io"
	"time"

	"github.com/RabbITCybErSeC/beetle-box/internal/domain"
	"github.com/RabbITCybErSeC/beetle-box/internal/policy"
)

// SandboxRecordSchemaVersion tracks the on-disk JSON schema version for migrations.
const SandboxRecordSchemaVersion = 1

const (
	AgentSessionNone     = ""
	AgentSessionStarting = "starting"
	AgentSessionRunning  = "running"
	AgentSessionExited   = "exited"
)

// SandboxRecord stores persistent metadata required for reconciliation,
// detach/resume, export, and safe removal (BB-05).
// Zero CPUs, MemoryMB or SourceRepo mean not recorded: an older record, or a runtime default.
type SandboxRecord struct {
	SchemaVersion   int                 `json:"schema_version"`
	ID              string              `json:"id"`
	ContainerID     string              `json:"container_id,omitempty"`
	Name            string              `json:"name,omitempty"`
	Profile         string              `json:"profile"`
	Image           string              `json:"image,omitempty"`
	Agent           string              `json:"agent,omitempty"`
	SessionAgent    string              `json:"session_agent,omitempty"`
	SessionID       string              `json:"session_id,omitempty"`
	SessionSock     string              `json:"session_sock,omitempty"`
	SessionExitFile string              `json:"session_exit_file,omitempty"`
	SessionPhase    string              `json:"session_phase,omitempty"`
	SessionExitCode *int                `json:"session_exit_code,omitempty"`
	Phase           domain.SandboxPhase `json:"phase"`
	Revision        domain.RevisionHash `json:"revision,omitempty"`
	PinnedProfile   *policy.Profile     `json:"pinned_profile,omitempty"`
	NarrowedHosts   []string            `json:"narrowed_hosts,omitempty"`
	Credentials     []string            `json:"credentials,omitempty"`
	ImageDigest     string              `json:"image_digest,omitempty"`
	SnapshotCommit  string              `json:"snapshot_commit,omitempty"`
	SnapshotDir     string              `json:"snapshot_dir,omitempty"`
	WorkspacePath   string              `json:"workspace_path,omitempty"`
	CPUs            int                 `json:"cpus,omitempty"`
	MemoryMB        int                 `json:"memory_mb,omitempty"`
	SourceRepo      string              `json:"source_repo,omitempty"`
	ProxyPID        int                 `json:"proxy_pid,omitempty"`
	ProxySocket     string              `json:"proxy_socket,omitempty"`
	GatewaySocket   string              `json:"gateway_socket,omitempty"`
	CreatedAt       time.Time           `json:"created_at"`
	UpdatedAt       time.Time           `json:"updated_at"`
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
	WithCredentialLock(ctx context.Context, fn func() error) error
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
