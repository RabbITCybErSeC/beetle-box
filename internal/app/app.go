// Package app coordinates Beetle Box use cases through interface boundaries.
package app

import (
	"fmt"
	"strings"
	"time"

	"github.com/RabbITCybErSeC/beetle-box/internal/config"
	"github.com/RabbITCybErSeC/beetle-box/internal/domain"
	"github.com/RabbITCybErSeC/beetle-box/internal/policy"
	"github.com/RabbITCybErSeC/beetle-box/internal/proxy"
	"github.com/RabbITCybErSeC/beetle-box/internal/runtime"
	"github.com/RabbITCybErSeC/beetle-box/internal/secrets"
	"github.com/RabbITCybErSeC/beetle-box/internal/state"
	"github.com/RabbITCybErSeC/beetle-box/internal/workspace"
)

// Dependencies groups all adapter interfaces required by application services.
type Dependencies struct {
	Runtime   runtime.Runtime
	Policy    policy.Evaluator
	Proxy     proxy.Controller
	Secrets   secrets.Store
	Workspace workspace.Manager
	Config    config.Store
	State     state.Store
	Events    state.EventSink

	DataPath   SettingPath
	ConfigPath SettingPath
	NoColor    bool

	// ProxySocketRoot is a private (0700) host directory for per-sandbox proxy sockets.
	// Networked profiles fail closed when neither it nor the request provides one.
	ProxySocketRoot string
	GuestBinaryPath string
}

// Services bundles the focused application service facades.
type Services struct {
	Doctor      *DoctorService
	Config      *ConfigService
	Sandbox     *SandboxService
	Policy      *PolicyService
	Workspace   *WorkspaceService
	Credentials *CredentialService
	Agents      *AgentService
}

// NewServices wires the application layer using only port interfaces.
// It fails closed if any required dependency is nil.
func NewServices(deps Dependencies) (*Services, error) {
	var missing []string
	if deps.Runtime == nil {
		missing = append(missing, "Runtime")
	}
	if deps.Policy == nil {
		missing = append(missing, "Policy")
	}
	if deps.Proxy == nil {
		missing = append(missing, "Proxy")
	}
	if deps.Secrets == nil {
		missing = append(missing, "Secrets")
	}
	if deps.Workspace == nil {
		missing = append(missing, "Workspace")
	}
	if deps.Config == nil {
		missing = append(missing, "Config")
	}
	if deps.State == nil {
		missing = append(missing, "State")
	}
	if deps.Events == nil {
		missing = append(missing, "Events")
	}
	if len(missing) > 0 {
		return nil, &domain.AppError{
			Code:     "APP_MISSING_DEPENDENCIES",
			Message:  fmt.Sprintf("cannot wire application services: missing %s", strings.Join(missing, ", ")),
			ExitCode: domain.ExitPrerequisiteError,
		}
	}

	services := &Services{
		Doctor: &DoctorService{
			runtime: deps.Runtime,
			secrets: deps.Secrets,
			state:   deps.State,
			events:  deps.Events,
		},
		Config: &ConfigService{
			config:     deps.Config,
			policy:     deps.Policy,
			state:      deps.State,
			dataPath:   deps.DataPath,
			configPath: deps.ConfigPath,
			noColor:    deps.NoColor,
		},
		Sandbox: &SandboxService{
			runtime:   deps.Runtime,
			policy:    deps.Policy,
			proxy:     deps.Proxy,
			secrets:   deps.Secrets,
			workspace: deps.Workspace,
			config:    deps.Config,
			state:     deps.State,
			events:    deps.Events,

			proxySocketRoot: deps.ProxySocketRoot,
			guestBinaryPath: deps.GuestBinaryPath,
		},
		Policy: &PolicyService{
			policy:  deps.Policy,
			proxy:   deps.Proxy,
			config:  deps.Config,
			state:   deps.State,
			events:  deps.Events,
			secrets: deps.Secrets,
		},
		Workspace: &WorkspaceService{
			workspace: deps.Workspace,
			runtime:   deps.Runtime,
			state:     deps.State,
			events:    deps.Events,
			limits:    defaultCopyLimits,
		},
	}
	services.Credentials = &CredentialService{secrets: deps.Secrets, state: deps.State, sandbox: services.Sandbox}
	services.Agents = &AgentService{
		runtime:     deps.Runtime,
		state:       deps.State,
		events:      deps.Events,
		credentials: services.Credentials,
	}
	return services, nil
}

// DoctorService coordinates host runtime and credential backend health checks.
type DoctorService struct {
	runtime runtime.Runtime
	secrets secrets.Store
	state   state.Store
	events  state.EventSink
}

// ConfigService coordinates profiles, project proposals, and approval plans.
type ConfigService struct {
	config     config.Store
	policy     policy.Evaluator
	state      state.Store
	dataPath   SettingPath
	configPath SettingPath
	noColor    bool
}

// SandboxService coordinates sandbox creation, lifecycle, exec, and teardown.
type SandboxService struct {
	runtime   runtime.Runtime
	policy    policy.Evaluator
	proxy     proxy.Controller
	secrets   secrets.Store
	workspace workspace.Manager
	config    config.Store
	state     state.Store
	events    state.EventSink

	proxySocketRoot string
	guestBinaryPath string
}

// PolicyService coordinates policy validation, diffing, and runtime narrowing.
type PolicyService struct {
	policy  policy.Evaluator
	proxy   proxy.Controller
	config  config.Store
	state   state.Store
	events  state.EventSink
	secrets secrets.Store
}

type CredentialService struct {
	secrets secrets.Store
	state   state.Store
	sandbox *SandboxService
}

// AgentService coordinates coding agent metadata and supervised sessions.
type AgentService struct {
	runtime     runtime.Runtime
	state       state.Store
	events      state.EventSink
	credentials *CredentialService

	// Zero values use the production 50ms/2s bounded readiness poll and tests
	// may override them for fast deterministic checks.
	sessionPollInterval time.Duration
	sessionPollTimeout  time.Duration
}

// WorkspaceService coordinates isolated workspace diffing and host export.
type WorkspaceService struct {
	workspace workspace.Manager
	runtime   runtime.Runtime
	state     state.Store
	events    state.EventSink
	limits    copyLimits
}
