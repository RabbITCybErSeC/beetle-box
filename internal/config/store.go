package config

import (
	"context"
	"time"

	"github.com/RabbITCybErSeC/beetle-box/internal/domain"
	"github.com/RabbITCybErSeC/beetle-box/internal/policy"
	"gopkg.in/yaml.v3"
)

// Store loads user YAML configuration (~/.config/beetle-box/), parses untrusted
// project proposals (.beetlebox.yaml), builds diff plans, and pins approvals (BB-11).
//
// Security invariants:
//   - SaveProfile preserves YAML comments/key order and rejects stale expectedMtime
//     to avoid silently overwriting external edits.
//   - LoadProjectProposal hard-rejects host commands and literal secret values.
//   - RecordApproval binds approval strictly to the reviewed Plan's TargetRevision hash.
type Store interface {
	LoadSettings(ctx context.Context) (Settings, error)
	SaveSettings(ctx context.Context, settings Settings, expectedMtime int64) error
	ListProfiles(ctx context.Context) ([]ProfileFile, error)
	LoadProfile(ctx context.Context, name string) (ProfileFile, error)
	SaveProfile(ctx context.Context, pf ProfileFile, expectedMtime int64) error
	RemoveProfile(ctx context.Context, name string, expectedMtime int64) error
	LoadProjectProposal(ctx context.Context, snapDir string) (*ProjectFile, error)
	BuildPlan(ctx context.Context, base EffectiveConfig, proposal *ProjectFile, last *ApprovedRevision) (Plan, error)
	RecordApproval(ctx context.Context, plan Plan) (ApprovedRevision, error)
}

// Settings holds global user-level Beetle Box settings.
type Settings struct {
	ConfigDir        string
	DefaultProfile   string
	DefaultImage     string
	TelemetryEnabled bool
	TUI              TUISettings
	Mtime            int64

	document      *yaml.Node
	presenceEdits map[string]bool
}

type TUISettings struct {
	Theme            string
	LaunchMode       string
	ExternalTerminal []string
	RefreshSeconds   int
}

type SettingDefinition struct {
	Key         string
	Applies     string
	Description string
}

// EnvVar represents an explicit non-secret environment variable (never a credential).
type EnvVar struct {
	Name  string
	Value string
}

// CredentialNeed declares a required host Keychain credential by name and scope,
// never by literal value (BB-04, BB-11).
type CredentialNeed struct {
	Name    string
	Purpose string
	Scope   string
}

// RemoteMCPServer declares a statically approved remote HTTPS MCP endpoint.
// Local host stdio MCP servers are forbidden by schema in v1 (BB-11).
type RemoteMCPServer struct {
	Name           string
	URL            string
	CredentialName string
}

// GuestHooks declares guest-only lifecycle commands executed inside the sandbox
// under its active policy. Host commands are rejected by schema (ADR 0001).
type GuestHooks struct {
	PostCreate []string
	OnStart    []string
}

// ProfileFile represents a named user YAML configuration profile on disk.
type ProfileFile struct {
	Name            string
	Source          string
	Problem         string
	Path            string
	MtimeUnixNano   int64
	Image           string
	Policy          policy.Profile
	Env             []EnvVar
	CredentialNeeds []CredentialNeed
	RemoteMCP       []RemoteMCPServer
}

// EffectiveConfig represents the merged user configuration prior to applying a project proposal.
type EffectiveConfig struct {
	Settings Settings
	Profile  ProfileFile
}

// ProjectFile represents an untrusted repository proposal (.beetlebox.yaml).
type ProjectFile struct {
	Path            string
	Image           string
	Dockerfile      string
	GuestHooks      GuestHooks
	Policy          policy.Profile
	Env             []EnvVar
	CredentialNeeds []CredentialNeed
	RemoteMCP       []RemoteMCPServer
	RawHash         domain.RevisionHash
}

// PlanEntry describes a single proposed change requiring user review.
type PlanEntry struct {
	Resource      string
	Action        string
	Before        string
	After         string
	RequiresBuild bool
}

// Plan summarizes the diff between the last approved revision and proposed config.
type Plan struct {
	ProjectDir       string
	Entries          []PlanEntry
	TargetRevision   domain.RevisionHash
	ImageDigest      string
	RequiresApproval bool
	RequiresBuild    bool
}

// ApprovedRevision records an immutable, content-addressed user approval.
type ApprovedRevision struct {
	ProjectDir  string
	Revision    domain.RevisionHash
	ImageDigest string
	ApprovedAt  time.Time
}
