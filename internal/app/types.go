package app

import (
	"io"
	"time"

	"github.com/RabbITCybErSeC/beetle-box/internal/config"
	"github.com/RabbITCybErSeC/beetle-box/internal/domain"
	"github.com/RabbITCybErSeC/beetle-box/internal/policy"
	"github.com/RabbITCybErSeC/beetle-box/internal/proxy"
	"github.com/RabbITCybErSeC/beetle-box/internal/runtime"
	"github.com/RabbITCybErSeC/beetle-box/internal/state"
	"github.com/RabbITCybErSeC/beetle-box/internal/workspace"
)

type (
	ChangeSet     = workspace.ChangeSet
	FileChange    = workspace.FileChange
	ExportResult  = workspace.ExportResult
	PolicyRule    = policy.Rule
	PolicyAction  = policy.RuleAction
	ActivityEvent = state.Event
	ResourceStats = runtime.ResourceStats
	ProxyStatus   = proxy.ProxyStatus
)

type ProfileSummary struct {
	Name      string              `json:"name"`
	RuleCount int                 `json:"rule_count"`
	Offline   bool                `json:"offline"`
	Source    string              `json:"source"`
	Revision  domain.RevisionHash `json:"revision"`
	InUse     int                 `json:"in_use"`
	Problem   string              `json:"problem,omitempty"`
}

type ProfileDetails struct {
	ProfileSummary
	Path            string       `json:"path,omitempty"`
	MtimeUnixNano   int64        `json:"mtime_unix_nano,omitempty"`
	RateLimitPerMin int          `json:"rate_limit_per_min"`
	Rules           []PolicyRule `json:"rules"`
}

type ResumeRequest struct {
	ID              string
	ApproveRevision string
}

type Drift struct {
	SandboxID       string              `json:"sandbox_id"`
	FromHash        domain.RevisionHash `json:"from_hash"`
	ToHash          domain.RevisionHash `json:"to_hash"`
	Diff            policy.PolicyDiff   `json:"diff"`
	Widens          bool                `json:"widens"`
	PreviousUnknown bool                `json:"previous_unknown"`
	FromRate        int                 `json:"from_rate_limit_per_min"`
	ToRate          int                 `json:"to_rate_limit_per_min"`
}

type DriftApprovalError struct {
	Drift Drift
	cause *domain.AppError
}

type Credential struct {
	Name      string    `json:"name" yaml:"name"`
	Provider  string    `json:"provider" yaml:"provider"`
	CreatedAt time.Time `json:"created_at" yaml:"created_at"`
	GrantedTo []string  `json:"granted_to" yaml:"granted_to"`
}

// ProviderSpec defines one named credential provider's gateway route and guest env mappings.
type ProviderSpec struct {
	ID                string              `json:"id" yaml:"id"`
	Label             string              `json:"label" yaml:"label"`
	Route             proxy.UpstreamRoute `json:"-" yaml:"-"`
	BaseURLEnv        string              `json:"base_url_env,omitempty" yaml:"base_url_env,omitempty"`
	BaseURLPathSuffix string              `json:"base_url_path_suffix,omitempty" yaml:"base_url_path_suffix,omitempty"`
	APIKeyEnv         string              `json:"api_key_env" yaml:"api_key_env"`
}

type AgentConfigKind string

// AgentSpec defines one coding agent preset's executable, supported providers,
// and non-secret gateway config mode.
type AgentSpec struct {
	ID          string          `json:"id" yaml:"id"`
	Name        string          `json:"name" yaml:"name"`
	Binary      string          `json:"binary" yaml:"binary"`
	DefaultArgs []string        `json:"default_args,omitempty" yaml:"default_args,omitempty"`
	Providers   []string        `json:"providers,omitempty" yaml:"providers,omitempty"`
	ConfigKind  AgentConfigKind `json:"-" yaml:"-"`
	Description string          `json:"description,omitempty" yaml:"description,omitempty"`
}

type SettingEntry struct {
	Key         string `json:"key"`
	Value       string `json:"value"`
	Default     string `json:"default"`
	Source      string `json:"source"`
	Applies     string `json:"applies"`
	Editable    bool   `json:"editable"`
	Description string `json:"description"`
}

type SettingsSnapshot struct {
	Rows     []SettingEntry
	settings config.Settings
}

type SettingPath struct {
	Value   string
	Default string
	FromEnv bool
}

type Connection struct {
	Host        string    `json:"host" yaml:"host"`
	Port        int       `json:"port" yaml:"port"`
	Decision    string    `json:"decision" yaml:"decision"`
	Count       int       `json:"count" yaml:"count"`
	LastSeen    time.Time `json:"last_seen" yaml:"last_seen"`
	Reason      string    `json:"reason" yaml:"reason"`
	MatchedRule string    `json:"matched_rule" yaml:"matched_rule"`
}

// DoctorRequest configures host readiness checks.
type DoctorRequest struct {
	Interactive bool `json:"interactive"`
}

// DoctorCheck summarizes a single host or backend health check.
type DoctorCheck struct {
	Name     string `json:"name"`
	Status   string `json:"status"`
	Detail   string `json:"detail,omitempty"`
	NextStep string `json:"next_step,omitempty"`
}

// DoctorReport aggregates host runtime and credential store checks.
type DoctorReport struct {
	OK     bool          `json:"ok"`
	Checks []DoctorCheck `json:"checks"`
}

// DiskUsageSummary combines runtime storage usage with stopped-sandbox visibility.
type DiskUsageSummary struct {
	ImagesBytes     uint64   `json:"images_bytes"`
	ContainersBytes uint64   `json:"containers_bytes"`
	VolumesBytes    uint64   `json:"volumes_bytes"`
	TotalBytes      uint64   `json:"total_bytes"`
	StoppedCount    int      `json:"stopped_count"`
	Warnings        []string `json:"warnings,omitempty"`
}

// BundleRequest configures redacted diagnostic support bundle generation.
type BundleRequest struct {
	SandboxID  string `json:"sandbox_id,omitempty"`
	OutputPath string `json:"output_path,omitempty"`
	Overwrite  bool   `json:"overwrite,omitempty"`
	EventLimit int    `json:"event_limit,omitempty"`
}

// SupportBundle contains redacted host, sandbox, and event diagnostics.
type SupportBundle struct {
	GeneratedAt time.Time             `json:"generated_at"`
	Doctor      DoctorReport          `json:"doctor"`
	DiskUsage   DiskUsageSummary      `json:"disk_usage"`
	Sandboxes   []state.SandboxRecord `json:"sandboxes"`
	Events      []state.Event         `json:"events"`
	OutputPath  string                `json:"output_path,omitempty"`
	PayloadJSON string                `json:"-"`
}

// CreateSandboxRequest configures creation (or idempotent reuse) of a sandbox.
type CreateSandboxRequest struct {
	Name            string   `json:"name,omitempty"`
	RepoPath        string   `json:"repo_path"`
	Commit          string   `json:"commit,omitempty"`
	Profile         string   `json:"profile,omitempty"`
	Image           string   `json:"image,omitempty"`
	Agent           string   `json:"agent,omitempty"`
	Command         []string `json:"command,omitempty"`
	GuestBinaryDir  string   `json:"guest_binary_dir,omitempty"`
	CPUs            int      `json:"cpus,omitempty"`
	MemoryMB        int      `json:"memory_mb,omitempty"`
	ExcludePatterns []string `json:"exclude_patterns,omitempty"`
	ProxySocketDir  string   `json:"proxy_socket_dir,omitempty"`
	NoInput         bool     `json:"no_input,omitempty"`
	Credentials     []string `json:"credentials,omitempty"`
}

// SandboxView presents persisted sandbox metadata reconciled with runtime state.
type SandboxView struct {
	Drift           bool                `json:"drift,omitempty"`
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
	SnapshotCommit  string              `json:"snapshot_commit,omitempty"`
	SnapshotDir     string              `json:"snapshot_dir,omitempty"`
	WorkspacePath   string              `json:"workspace_path,omitempty"`
	CPUs            int                 `json:"cpus,omitempty"`
	MemoryMB        int                 `json:"memory_mb,omitempty"`
	SourceRepo      string              `json:"source_repo,omitempty"`
	ProxyPID        int                 `json:"proxy_pid,omitempty"`
	ProxySocket     string              `json:"proxy_socket,omitempty"`
	GatewaySocket   string              `json:"gateway_socket,omitempty"`
	Warnings        []string            `json:"warnings,omitempty"`
	Credentials     []string            `json:"credentials,omitempty"`
	CreatedAt       time.Time           `json:"created_at"`
	UpdatedAt       time.Time           `json:"updated_at"`
}

// CreateSandboxResult reports the created or reused sandbox.
type CreateSandboxResult struct {
	Sandbox SandboxView `json:"sandbox"`
	Reused  bool        `json:"reused"`
}

// RemoveSandboxRequest configures removing a sandbox.
type RemoveSandboxRequest struct {
	ID      string `json:"id"`
	Force   bool   `json:"force,omitempty"`
	NoInput bool   `json:"no_input,omitempty"`
}

// PruneRequest configures pruning stopped sandboxes.
type PruneRequest struct {
	// IDs limits pruning to these sandboxes when non-empty.
	IDs     []string `json:"ids,omitempty"`
	DryRun  bool     `json:"dry_run,omitempty"`
	Force   bool     `json:"force,omitempty"`
	NoInput bool     `json:"no_input,omitempty"`
}

// PruneResult reports prune candidates and removed sandbox IDs.
type PruneResult struct {
	Candidates []SandboxView `json:"candidates"`
	Removed    []string      `json:"removed,omitempty"`
	// Skipped lists requested IDs that were not stopped in the live list.
	Skipped []string `json:"skipped,omitempty"`
}

// ResetSandboxRequest configures resetting a sandbox workspace to its baseline snapshot.
type ResetSandboxRequest struct {
	ID      string `json:"id"`
	Force   bool   `json:"force,omitempty"`
	NoInput bool   `json:"no_input,omitempty"`
}

// StartAgentRequest configures launching a supervised coding agent session.
type StartAgentRequest struct {
	SandboxID string   `json:"sandbox_id"`
	Agent     string   `json:"agent"`
	Command   []string `json:"command,omitempty"`
	Args      []string `json:"args,omitempty"`
}

// AttachAgentRequest configures attaching host stdio to a supervised session.
type AttachAgentRequest struct {
	SandboxID string    `json:"sandbox_id"`
	Stdin     io.Reader `json:"-"`
	Stdout    io.Writer `json:"-"`
	Stderr    io.Writer `json:"-"`
}

// AgentSessionView reports the persisted and reconciled state of a supervised agent session.
type AgentSessionView struct {
	SandboxID       string `json:"sandbox_id"`
	Agent           string `json:"agent,omitempty"`
	SessionID       string `json:"session_id,omitempty"`
	SessionSock     string `json:"session_sock,omitempty"`
	SessionExitFile string `json:"session_exit_file,omitempty"`
	SessionPhase    string `json:"session_phase,omitempty"`
	SessionExitCode *int   `json:"session_exit_code,omitempty"`
}

// ExecRequest configures command execution inside a running sandbox.
type ExecRequest struct {
	SandboxID string            `json:"sandbox_id"`
	Command   []string          `json:"command"`
	Env       map[string]string `json:"env,omitempty"`
	WorkDir   string            `json:"work_dir,omitempty"`
	Stdin     io.Reader         `json:"-"`
	Stdout    io.Writer         `json:"-"`
	Stderr    io.Writer         `json:"-"`
	TTY       bool              `json:"tty,omitempty"`
}

// LogsRequest configures streaming container logs for a sandbox.
type LogsRequest struct {
	SandboxID   string    `json:"sandbox_id"`
	Follow      bool      `json:"follow,omitempty"`
	Tail        int       `json:"tail,omitempty"`
	SkipHistory bool      `json:"skip_history,omitempty"`
	Since       time.Time `json:"since,omitempty"`
	Timestamps  bool      `json:"timestamps,omitempty"`
	Out         io.Writer `json:"-"`
}

// ExportChangesRequest configures host-side export of reviewed workspace changes.
type ExportChangesRequest struct {
	SandboxID string   `json:"sandbox_id"`
	DestPath  string   `json:"dest_path"`
	Paths     []string `json:"paths,omitempty"`
	Overwrite bool     `json:"overwrite,omitempty"`
	NoInput   bool     `json:"no_input,omitempty"`
	// ReviewID binds a reviewed export to the ChangeSet it was shown for.
	ReviewID string `json:"-"`
	// RequireReview makes ReviewID mandatory; direct CLI exports leave it false.
	RequireReview bool `json:"-"`
}

// CopyInRequest configures validated host-to-guest file copy via tar stream.
type CopyInRequest struct {
	SandboxID    string `json:"sandbox_id"`
	HostRoot     string `json:"host_root"`
	HostRelPath  string `json:"host_rel_path"`
	GuestDestDir string `json:"guest_dest_dir,omitempty"`
}

// CopyOutRequest configures validated guest-to-host file copy via tar stream.
type CopyOutRequest struct {
	SandboxID   string `json:"sandbox_id"`
	GuestPath   string `json:"guest_path"`
	HostRoot    string `json:"host_root"`
	HostRelPath string `json:"host_rel_path,omitempty"`
	Overwrite   bool   `json:"overwrite,omitempty"`
	NoInput     bool   `json:"no_input,omitempty"`
}

// CopyResult reports transferred relative paths and byte count.
type CopyResult struct {
	Files []string `json:"files"`
	Bytes int64    `json:"bytes"`
}

// EffectivePolicy summarizes the pinned egress policy and live proxy status for a sandbox.
type EffectivePolicy struct {
	SandboxID       string              `json:"sandbox_id"`
	Profile         string              `json:"profile"`
	Revision        domain.RevisionHash `json:"revision"`
	Rules           []policy.Rule       `json:"rules"`
	RateLimitPerMin int                 `json:"rate_limit_per_min"`
	ProxyStatus     *proxy.ProxyStatus  `json:"proxy_status,omitempty"`
	Credentials     []string            `json:"credentials,omitempty"`
	GatewayRoutes   []GatewayRoute      `json:"gateway_routes,omitempty"`
}

type GatewayRoute struct {
	Path       string `json:"path"`
	Credential string `json:"credential"`
}
