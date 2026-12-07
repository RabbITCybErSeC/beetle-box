package proxy

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"sync"
	"time"

	"github.com/RabbITCybErSeC/beetle-box/internal/domain"
	"github.com/RabbITCybErSeC/beetle-box/internal/secrets"
	"github.com/RabbITCybErSeC/beetle-box/internal/state"
)

var sandboxIDPattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_-]{0,63}$`)

var _ Controller = (*SocketController)(nil)

// SocketControllerOption configures optional dependencies on SocketController.
type SocketControllerOption func(*SocketController)

type runningSandbox struct {
	handle         Handle
	pinnedRevision domain.RevisionHash
	forwardProxy   *ForwardProxy
	gateway        *Gateway
	proxyServer    *http.Server
	gatewayServer  *http.Server
	narrowMu       sync.Mutex
	wg             sync.WaitGroup
}

// SocketController manages per-sandbox Unix domain socket listeners for ForwardProxy
// and Gateway, satisfying proxy.Controller.
type SocketController struct {
	secrets           secrets.Store
	eventSink         state.EventSink
	dialerOptions     []SafeDialerOption
	upstreamTLSConfig *tls.Config

	mu        sync.RWMutex
	sandboxes map[string]*runningSandbox
	// lifecycleLocks holds one *sync.Mutex per sandbox ID; it outlives the entry so a
	// new Start cannot bind sockets that an unfinished Stop is about to remove.
	lifecycleLocks sync.Map
}

// WithControllerSecrets configures the host secrets store used by Gateway routes.
func WithControllerSecrets(store secrets.Store) SocketControllerOption {
	return func(controller *SocketController) {
		controller.secrets = store
	}
}

// WithControllerEventSink attaches a state.EventSink for proxy and gateway events.
func WithControllerEventSink(sink state.EventSink) SocketControllerOption {
	return func(controller *SocketController) {
		controller.eventSink = sink
	}
}

// WithControllerSafeDialerOptions appends SafeDialer options used for sandbox dialers.
func WithControllerSafeDialerOptions(options ...SafeDialerOption) SocketControllerOption {
	return func(controller *SocketController) {
		controller.dialerOptions = append(controller.dialerOptions, options...)
	}
}

// WithControllerUpstreamTLSConfig overrides the upstream TLS config used by Gateway.
func WithControllerUpstreamTLSConfig(tlsConfig *tls.Config) SocketControllerOption {
	return func(controller *SocketController) {
		controller.upstreamTLSConfig = tlsConfig
	}
}

// NewSocketController constructs a SocketController for per-sandbox Unix sockets.
func NewSocketController(options ...SocketControllerOption) *SocketController {
	controller := &SocketController{
		sandboxes: make(map[string]*runningSandbox),
	}
	for _, opt := range options {
		if opt != nil {
			opt(controller)
		}
	}
	return controller
}

// Start binds 0600 Unix domain sockets for ForwardProxy (and Gateway when configured)
// and begins serving requests for cfg.SandboxID.
func (controller *SocketController) Start(ctx context.Context, cfg StartConfig) (Handle, error) {
	if err := ctx.Err(); err != nil {
		return Handle{}, err
	}
	if !sandboxIDPattern.MatchString(cfg.SandboxID) {
		return Handle{}, &domain.AppError{
			Code:     "INVALID_SANDBOX_ID",
			Message:  fmt.Sprintf("invalid sandbox ID %q", cfg.SandboxID),
			ExitCode: domain.ExitUsage,
		}
	}
	if cfg.ProxySocketPath == "" {
		return Handle{}, &domain.AppError{
			Code:     "INVALID_SOCKET_PATH",
			Message:  "proxy socket path must not be empty",
			ExitCode: domain.ExitUsage,
		}
	}
	proxySockPath := filepath.Clean(cfg.ProxySocketPath)
	enableGateway := len(cfg.Routes) > 0 || cfg.GatewaySocketPath != ""
	gatewaySockPath := ""
	if enableGateway {
		if cfg.GatewaySocketPath == "" {
			return Handle{}, &domain.AppError{
				Code:     "INVALID_SOCKET_PATH",
				Message:  "gateway socket path must not be empty when routes are configured",
				ExitCode: domain.ExitUsage,
			}
		}
		gatewaySockPath = filepath.Clean(cfg.GatewaySocketPath)
		if proxySockPath == gatewaySockPath {
			return Handle{}, &domain.AppError{
				Code:     "INVALID_SOCKET_PATH",
				Message:  "proxy and gateway socket paths must be distinct",
				ExitCode: domain.ExitUsage,
			}
		}
	}

	revision := cfg.Revision
	if len(cfg.NarrowedHosts) != 0 {
		var err error
		revision, err = buildNarrowRevision(revision, cfg.NarrowedHosts)
		if err != nil {
			return Handle{}, err
		}
	}
	sharedLimiter := NewTokenBucket(revision.RateLimitPerMin)
	forwardDialer := NewSafeDialer(cfg.SandboxID, revision, controller.dialerOptions...)
	forwardProxy := NewForwardProxy(
		cfg.SandboxID,
		revision,
		WithSafeDialer(forwardDialer),
		WithRateLimiter(sharedLimiter),
		WithEventSink(controller.eventSink),
	)

	var gateway *Gateway
	if enableGateway {
		gatewayDialer := NewSafeDialer(cfg.SandboxID, revision, controller.dialerOptions...)
		var err error
		gateway, err = NewGateway(
			GatewayConfig{
				SandboxID:    cfg.SandboxID,
				Revision:     revision,
				Routes:       cfg.Routes,
				SessionToken: cfg.GatewaySessionToken,
				Secrets:      controller.secrets,
			},
			WithGatewaySafeDialer(gatewayDialer),
			WithGatewayRateLimiter(sharedLimiter),
			WithGatewayEventSink(controller.eventSink),
			WithUpstreamTLSConfig(controller.upstreamTLSConfig),
		)
		if err != nil {
			return Handle{}, err
		}
	}

	handle := Handle{
		SandboxID:         cfg.SandboxID,
		PID:               os.Getpid(),
		ProxySocketPath:   proxySockPath,
		GatewaySocketPath: gatewaySockPath,
		StartedAt:         time.Now().UTC(),
	}
	entry := &runningSandbox{
		handle:         handle,
		pinnedRevision: cfg.Revision.Hash,
		forwardProxy:   forwardProxy,
		gateway:        gateway,
		proxyServer: &http.Server{
			Handler:           forwardProxy,
			ReadHeaderTimeout: 10 * time.Second,
		},
	}
	if gateway != nil {
		entry.gatewayServer = &http.Server{
			Handler:           gateway,
			ReadHeaderTimeout: 10 * time.Second,
		}
	}

	defer controller.lockLifecycle(cfg.SandboxID)()
	if _, exists := controller.runningEntry(cfg.SandboxID); exists {
		return Handle{}, &domain.AppError{
			Code:     "PROXY_ALREADY_RUNNING",
			Message:  fmt.Sprintf("proxy already running for sandbox %q", cfg.SandboxID),
			ExitCode: domain.ExitError,
		}
	}

	proxyListener, err := bindUnixSocket(proxySockPath)
	if err != nil {
		return Handle{}, err
	}

	var gatewayListener net.Listener
	if gateway != nil {
		gatewayListener, err = bindUnixSocket(gatewaySockPath)
		if err != nil {
			_ = proxyListener.Close()
			_ = removeSocketFile(proxySockPath)
			return Handle{}, err
		}
	}

	entry.wg.Add(1)
	go serveUnixHTTP(&entry.wg, entry.proxyServer, proxyListener)

	if entry.gatewayServer != nil {
		entry.wg.Add(1)
		go serveUnixHTTP(&entry.wg, entry.gatewayServer, gatewayListener)
	}

	controller.mu.Lock()
	controller.sandboxes[cfg.SandboxID] = entry
	controller.mu.Unlock()

	return handle, nil
}

// Stop gracefully shuts down the sandbox's proxy and gateway servers and removes socket files.
// Calling Stop for a sandbox that is not running is a no-op.
func (controller *SocketController) Stop(ctx context.Context, sandboxID string) error {
	defer controller.lockLifecycle(sandboxID)()
	controller.mu.Lock()
	entry, ok := controller.sandboxes[sandboxID]
	if ok {
		delete(controller.sandboxes, sandboxID)
	}
	controller.mu.Unlock()
	if !ok {
		return nil
	}

	shutdownCtx := ctx
	var cancel context.CancelFunc
	if _, hasDeadline := ctx.Deadline(); !hasDeadline {
		shutdownCtx, cancel = context.WithTimeout(ctx, 5*time.Second)
		defer cancel()
	}

	var errs []error
	if err := shutdownHTTPServer(shutdownCtx, entry.proxyServer); err != nil {
		errs = append(errs, err)
	}
	if entry.gatewayServer != nil {
		if err := shutdownHTTPServer(shutdownCtx, entry.gatewayServer); err != nil {
			errs = append(errs, err)
		}
		entry.gateway.Close()
	}
	if err := entry.forwardProxy.Close(); err != nil {
		errs = append(errs, err)
	}

	entry.wg.Wait()

	if err := removeSocketFile(entry.handle.ProxySocketPath); err != nil {
		errs = append(errs, err)
	}
	if entry.handle.GatewaySocketPath != "" {
		if err := removeSocketFile(entry.handle.GatewaySocketPath); err != nil {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}

// Status returns aggregated runtime status and counters across ForwardProxy and Gateway.
func (controller *SocketController) Status(_ context.Context, sandboxID string) (ProxyStatus, error) {
	defer controller.lockLifecycle(sandboxID)()
	entry, ok := controller.runningEntry(sandboxID)
	if !ok {
		return ProxyStatus{
			SandboxID: sandboxID,
			Running:   false,
		}, nil
	}

	allowed, denied, rateLimited := entry.forwardProxy.Stats()
	if entry.gateway != nil {
		gwAllowed, gwDenied, gwRateLimited := entry.gateway.Stats()
		allowed += gwAllowed
		denied += gwDenied
		rateLimited += gwRateLimited
	}

	return ProxyStatus{
		SandboxID:        sandboxID,
		Running:          true,
		PID:              entry.handle.PID,
		Revision:         entry.forwardProxy.Revision().Hash,
		PinnedRevision:   entry.pinnedRevision,
		AllowedCount:     allowed,
		DeniedCount:      denied,
		RateLimitedCount: rateLimited,
		LastUpdated:      time.Now().UTC(),
	}, nil
}

// NarrowPolicy appends additional block hosts to both ForwardProxy and Gateway live.
func (controller *SocketController) NarrowPolicy(_ context.Context, sandboxID string, extraBlocks []string) error {
	entry, ok := controller.runningEntry(sandboxID)
	if !ok {
		return &domain.AppError{
			Code:     "PROXY_NOT_RUNNING",
			Message:  fmt.Sprintf("proxy is not running for sandbox %q", sandboxID),
			ExitCode: domain.ExitError,
		}
	}

	entry.narrowMu.Lock()
	defer entry.narrowMu.Unlock()

	nextRevision, err := buildNarrowRevision(entry.forwardProxy.Revision(), extraBlocks)
	if err != nil {
		return err
	}
	entry.forwardProxy.ApplyRevision(nextRevision)
	if entry.gateway != nil {
		entry.gateway.ApplyRevision(nextRevision)
	}
	return nil
}

// lockLifecycle serializes Start, Stop and Status for one sandbox and returns the unlock.
func (controller *SocketController) lockLifecycle(sandboxID string) func() {
	value, _ := controller.lifecycleLocks.LoadOrStore(sandboxID, new(sync.Mutex))
	lock := value.(*sync.Mutex)
	lock.Lock()
	return lock.Unlock
}

func (controller *SocketController) runningEntry(sandboxID string) (*runningSandbox, bool) {
	controller.mu.RLock()
	defer controller.mu.RUnlock()
	entry, ok := controller.sandboxes[sandboxID]
	return entry, ok
}

func bindUnixSocket(sockPath string) (net.Listener, error) {
	info, err := os.Lstat(sockPath)
	if err == nil {
		if info.Mode()&os.ModeSocket == 0 {
			return nil, &domain.AppError{
				Code:     "INVALID_SOCKET_PATH",
				Message:  fmt.Sprintf("refusing to overwrite non-socket file %q", sockPath),
				ExitCode: domain.ExitError,
			}
		}
		if removeErr := os.Remove(sockPath); removeErr != nil {
			return nil, fmt.Errorf("remove stale socket %q: %w", sockPath, removeErr)
		}
	} else if !os.IsNotExist(err) {
		return nil, fmt.Errorf("stat socket %q: %w", sockPath, err)
	}

	if err := os.MkdirAll(filepath.Dir(sockPath), 0o700); err != nil {
		return nil, fmt.Errorf("create socket directory for %q: %w", sockPath, err)
	}
	listener, err := net.Listen("unix", sockPath)
	if err != nil {
		return nil, fmt.Errorf("listen unix %q: %w", sockPath, err)
	}
	boundInfo, statErr := os.Lstat(sockPath)
	if statErr != nil || boundInfo.Mode()&os.ModeSocket == 0 {
		_ = listener.Close()
		return nil, &domain.AppError{
			Code:     "INVALID_SOCKET_PATH",
			Message:  fmt.Sprintf("bound path %q is not a unix socket", sockPath),
			ExitCode: domain.ExitError,
		}
	}
	if err := os.Chmod(sockPath, 0o600); err != nil {
		_ = listener.Close()
		_ = removeSocketFile(sockPath)
		return nil, fmt.Errorf("chmod socket %q: %w", sockPath, err)
	}
	return listener, nil
}

func serveUnixHTTP(wg *sync.WaitGroup, server *http.Server, listener net.Listener) {
	defer wg.Done()
	err := server.Serve(listener)
	if err != nil && !errors.Is(err, http.ErrServerClosed) {
		_ = listener.Close()
	}
}

func shutdownHTTPServer(ctx context.Context, server *http.Server) error {
	if err := server.Shutdown(ctx); err != nil {
		_ = server.Close()
		return err
	}
	return nil
}

func removeSocketFile(sockPath string) error {
	info, err := os.Lstat(sockPath)
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		return err
	}
	if info.Mode()&os.ModeSocket == 0 {
		return nil // something else replaced the socket; it is not ours to delete
	}
	if err := os.Remove(sockPath); err != nil && !os.IsNotExist(err) {
		return err
	}
	return nil
}
