package proxy

import (
	"context"
	"time"

	"github.com/RabbITCybErSeC/beetle-box/internal/domain"
	"github.com/RabbITCybErSeC/beetle-box/internal/policy"
	"github.com/RabbITCybErSeC/beetle-box/internal/secrets"
)

// Controller manages the per-sandbox host-side egress policy proxy (`proxy.sock`)
// and K1/MCP reverse gateway (`gateway.sock`).
//
// NarrowPolicy accepts only additional block hosts so a live session can narrow
// its policy without ever widening it (BB-03).
type Controller interface {
	Start(ctx context.Context, cfg StartConfig) (Handle, error)
	Stop(ctx context.Context, sandboxID string) error
	Status(ctx context.Context, sandboxID string) (ProxyStatus, error)
	NarrowPolicy(ctx context.Context, sandboxID string, extraBlocks []string) error
}

// UpstreamRoute configures a statically approved K1 LLM or remote MCP reverse-proxy route.
type UpstreamRoute struct {
	Kind       string            // "llm" or "mcp"
	Name       string            // route segment: /llm/<name>/* or /mcp/<name>/*
	TargetURL  string            // pinned HTTPS upstream URL
	SecretRef  secrets.SecretRef // host Keychain credential injected by gateway
	AuthHeader string            // e.g. "Authorization" or "x-api-key"
	AuthPrefix string            // e.g. "Bearer "
}

// StartConfig specifies parameters for starting a sandbox's host proxy process.
// Rate limiting comes solely from Revision.RateLimitPerMin.
type StartConfig struct {
	SandboxID           string
	Revision            policy.PolicyRevision
	Routes              []UpstreamRoute
	NarrowedHosts       []string
	GatewaySessionToken domain.SecretValue `json:"-"`
	ProxySocketPath     string
	GatewaySocketPath   string
	EventLogPath        string
}

// Handle identifies a running per-sandbox proxy/gateway process.
type Handle struct {
	SandboxID         string
	PID               int
	ProxySocketPath   string
	GatewaySocketPath string
	StartedAt         time.Time
}

// ProxyStatus reports runtime status and counters for a sandbox proxy.
type ProxyStatus struct {
	SandboxID        string
	Running          bool
	PID              int
	Revision         domain.RevisionHash
	PinnedRevision   domain.RevisionHash
	AllowedCount     uint64
	DeniedCount      uint64
	RateLimitedCount uint64
	LastUpdated      time.Time
}
