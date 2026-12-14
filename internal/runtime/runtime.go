package runtime

import (
	"context"
	"io"
	"time"

	"github.com/RabbITCybErSeC/beetle-box/internal/domain"
)

const CodeContainerRunning = "CONTAINER_RUNNING"

const (
	GuestHelperPath    = "/run/beetle/beetle-guest"
	GuestProxySocket   = "/run/beetle/proxy.sock"
	GuestGatewaySocket = "/run/beetle/gateway.sock"
)

// Runtime abstracts Apple's `container` CLI (Option A) and an optional Swift
// `Containerization` helper (Option B) behind one identical contract.
//
// Deliberately omits a raw Copy method: file transfer runs via Exec + host-validated tar.
type Runtime interface {
	Doctor(ctx context.Context) (HealthReport, error)
	Create(ctx context.Context, spec ContainerSpec) (ContainerInfo, error)
	Start(ctx context.Context, id string) error
	Stop(ctx context.Context, id string, timeout time.Duration) error
	// Remove without force must refuse to delete a running container with CodeContainerRunning.
	Remove(ctx context.Context, id string, force bool) error
	// Exec runs req inside the container. A non-nil error indicates a runtime
	// failure (mapped to ExitRuntimeExecError / 125). When err is nil, the
	// returned int is the guest command's exit status passed through verbatim
	// (including 127 for command-not-found).
	Exec(ctx context.Context, id string, req ExecRequest) (int, error)
	Inspect(ctx context.Context, id string) (ContainerInfo, error)
	List(ctx context.Context) ([]ContainerInfo, error)
	Stats(ctx context.Context, id string) (ResourceStats, error)
	DiskUsage(ctx context.Context) (DiskUsageReport, error)
	Build(ctx context.Context, spec BuildSpec) (ImageDigest, error)
	StreamLogs(ctx context.Context, id string, opts LogOptions, out io.Writer) error
}

// HealthReport summarizes runtime availability and prerequisite checks.
type HealthReport struct {
	OK          bool
	RuntimeName string
	Version     string
	Detail      string
	Checks      []string
}

// NetworkMode selects container networking. The zero value (NetworkNone) fails
// closed with `--network none` so a zero-value ContainerSpec never gains network access.
type NetworkMode string

const (
	// NetworkNone disables container networking (--network none); required in v1.
	NetworkNone NetworkMode = ""
	// NetworkEnabled is reserved for explicitly approved non-v1 / spike tests only.
	NetworkEnabled NetworkMode = "enabled"
)

// ContainerSpec defines parameters for creating a sandbox container.
//
// Security invariants:
//   - Network defaults to NetworkNone (fail-closed).
//   - Only typed runtime infrastructure attachments (ProxySocket, GatewaySocket,
//     GuestBinaryDir mounted read-only) are accepted; no arbitrary host workspace
//     bind mounts are expressible in v1 (BB-02).
//   - Env must NEVER carry credentials or secret values; secrets stay on the host
//     and are injected via the K1/MCP reverse gateway (BB-04).
type ContainerSpec struct {
	ID              string
	Name            string
	Image           string
	Command         []string
	Env             map[string]string
	ProxySocket     string // host Unix socket relayed to /run/beetle/proxy.sock
	GatewaySocket   string // host Unix socket relayed to /run/beetle/gateway.sock
	GuestBinaryDir  string // host dir of static beetle-guest binary, always mounted :ro
	GuestBinaryPath string // host executable, mounted on its own at GuestHelperPath
	WorkDir         string
	CPUs            int
	MemoryMB        int
	Labels          map[string]string
	Network         NetworkMode
}

// ExecRequest configures a command execution inside a running container.
// Env must NEVER carry credentials or secret values (BB-04).
type ExecRequest struct {
	Command []string
	Env     map[string]string
	WorkDir string
	Stdin   io.Reader
	Stdout  io.Writer
	Stderr  io.Writer
	TTY     bool
	Detach  bool
}

// ContainerInfo describes the observed state of a container.
type ContainerInfo struct {
	ID        string
	Name      string
	Image     string
	Phase     domain.SandboxPhase
	CreatedAt time.Time
	StartedAt time.Time
	ExitCode  int
	Labels    map[string]string
}

// ResourceStats captures CPU, memory, and disk usage for a container.
type ResourceStats struct {
	ContainerID      string
	CPUPercent       float64
	MemoryBytes      uint64
	MemoryLimitBytes uint64
	DiskBytes        uint64
	Timestamp        time.Time
}

// DiskUsageReport summarizes runtime storage consumption.
type DiskUsageReport struct {
	ImagesBytes     uint64
	ContainersBytes uint64
	VolumesBytes    uint64
	TotalBytes      uint64
}

// BuildSpec defines parameters for building an image from an approved snapshot Dockerfile.
type BuildSpec struct {
	ContextDir string
	Dockerfile string
	Tag        string
	Platform   string
	BuildArgs  map[string]string
}

// ImageDigest identifies a built or resolved container image by digest.
type ImageDigest struct {
	Ref    string
	Digest string
}

// LogOptions configures container log streaming.
type LogOptions struct {
	Follow      bool
	Tail        int
	SkipHistory bool
	Since       time.Time
	Timestamps  bool
}
