package proxy

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httputil"
	"net/url"
	"path"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/RabbITCybErSeC/beetle-box/internal/domain"
	"github.com/RabbITCybErSeC/beetle-box/internal/policy"
	"github.com/RabbITCybErSeC/beetle-box/internal/secrets"
	"github.com/RabbITCybErSeC/beetle-box/internal/state"
)

const gatewayTokenHeader = "X-Beetle-Gateway-Token"

var routeNamePattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,63}$`)

// GatewayOption configures optional dependencies on Gateway.
type GatewayOption func(*Gateway)

// GatewayConfig defines the required inputs to construct a K1/MCP reverse gateway.
type GatewayConfig struct {
	SandboxID    string
	Revision     policy.PolicyRevision
	Routes       []UpstreamRoute
	SessionToken domain.SecretValue
	Secrets      secrets.Store
}

type routeKey struct {
	kind string
	name string
}

type parsedRoute struct {
	route  UpstreamRoute
	target *url.URL
	host   string
	port   int
}

type gatewayContextKey struct{}

type gatewayRequestState struct {
	route    parsedRoute
	secret   domain.SecretValue
	decision policy.Decision
	revision policy.PolicyRevision
}

type redactedResponseBody struct {
	io.ReadCloser
	secrets  [2]string
	pending  string
	ready    string
	readErr  error
	response *http.Response
}

type gatewayResponseWriter struct {
	http.ResponseWriter
}

// Gateway implements the per-sandbox K1 LLM and static remote MCP reverse proxy.
type Gateway struct {
	sandboxID         string
	sessionToken      domain.SecretValue
	secretStore       secrets.Store
	routes            map[routeKey]parsedRoute
	dialer            *SafeDialer
	limiter           *TokenBucket
	evaluator         policy.Evaluator
	eventSink         state.EventSink
	upstreamTLSConfig *tls.Config
	transport         *http.Transport
	reverseProxy      *httputil.ReverseProxy

	mu       sync.RWMutex
	revision policy.PolicyRevision

	allowedCount     atomic.Uint64
	deniedCount      atomic.Uint64
	rateLimitedCount atomic.Uint64
	eventSeq         atomic.Uint64
}

// WithGatewaySafeDialer injects a custom SafeDialer into Gateway.
func WithGatewaySafeDialer(dialer *SafeDialer) GatewayOption {
	return func(gateway *Gateway) {
		if dialer != nil {
			gateway.dialer = dialer
		}
	}
}

// WithGatewayRateLimiter injects a shared TokenBucket into Gateway.
func WithGatewayRateLimiter(limiter *TokenBucket) GatewayOption {
	return func(gateway *Gateway) {
		if limiter != nil {
			gateway.limiter = limiter
		}
	}
}

// WithGatewayEventSink attaches a state.EventSink for redacted gateway event emission.
func WithGatewayEventSink(sink state.EventSink) GatewayOption {
	return func(gateway *Gateway) {
		gateway.eventSink = sink
	}
}

// WithUpstreamTLSConfig overrides the TLS configuration used when dialing HTTPS upstreams.
func WithUpstreamTLSConfig(tlsConfig *tls.Config) GatewayOption {
	return func(gateway *Gateway) {
		gateway.upstreamTLSConfig = tlsConfig
	}
}

// NewGateway constructs a fail-closed K1/MCP reverse gateway from cfg.
func NewGateway(cfg GatewayConfig, options ...GatewayOption) (*Gateway, error) {
	if cfg.SessionToken.IsEmpty() {
		return nil, &domain.AppError{
			Code:     "INVALID_GATEWAY_CONFIG",
			Message:  "gateway session token must not be empty",
			ExitCode: domain.ExitUsage,
		}
	}
	if cfg.Secrets == nil {
		return nil, &domain.AppError{
			Code:     "INVALID_GATEWAY_CONFIG",
			Message:  "gateway secret store must not be nil",
			ExitCode: domain.ExitUsage,
		}
	}

	routes, err := parseRoutes(cfg.SandboxID, cfg.Routes)
	if err != nil {
		return nil, err
	}

	gateway := &Gateway{
		sandboxID:    cfg.SandboxID,
		sessionToken: cfg.SessionToken,
		secretStore:  cfg.Secrets,
		routes:       routes,
		evaluator:    policy.NewEngine(),
		revision:     cfg.Revision,
	}
	for _, opt := range options {
		if opt != nil {
			opt(gateway)
		}
	}
	if gateway.dialer == nil {
		gateway.dialer = NewSafeDialer(cfg.SandboxID, gateway.revisionWithGrants(cfg.Revision))
	} else {
		gateway.dialer.SetRevision(gateway.revisionWithGrants(cfg.Revision))
	}
	if gateway.limiter == nil {
		gateway.limiter = NewTokenBucket(cfg.Revision.RateLimitPerMin)
	}

	tlsCfg := &tls.Config{MinVersion: tls.VersionTLS12}
	if gateway.upstreamTLSConfig != nil {
		tlsCfg = gateway.upstreamTLSConfig.Clone()
		if tlsCfg.MinVersion < tls.VersionTLS12 {
			tlsCfg.MinVersion = tls.VersionTLS12
		}
	}

	gateway.transport = &http.Transport{
		DialContext:           gateway.dialer.DialContext,
		Proxy:                 nil,
		TLSClientConfig:       tlsCfg,
		ForceAttemptHTTP2:     false,
		IdleConnTimeout:       30 * time.Second,
		TLSHandshakeTimeout:   10 * time.Second,
		ResponseHeaderTimeout: 30 * time.Second,
	}
	gateway.reverseProxy = &httputil.ReverseProxy{
		Transport:     gateway.transport,
		FlushInterval: -1, // flush SSE / Streamable HTTP chunks immediately
		Rewrite: func(proxyReq *httputil.ProxyRequest) {
			reqState := proxyReq.In.Context().Value(gatewayContextKey{}).(gatewayRequestState)
			rewriteGatewayRequest(proxyReq, reqState.route, reqState.secret)
		},
		ModifyResponse: gateway.modifyUpstreamResponse,
		ErrorHandler:   gateway.handleUpstreamError,
	}
	return gateway, nil
}

// Close drops pooled upstream connections once the gateway stops serving.
func (gateway *Gateway) Close() {
	gateway.transport.CloseIdleConnections()
}

// Revision returns the currently active PolicyRevision.
func (gateway *Gateway) Revision() policy.PolicyRevision {
	gateway.mu.RLock()
	defer gateway.mu.RUnlock()
	return gateway.revision
}

// Stats returns the atomic allowed, denied, and rate-limited request counts.
func (gateway *Gateway) Stats() (allowed, denied, rateLimited uint64) {
	return gateway.allowedCount.Load(), gateway.deniedCount.Load(), gateway.rateLimitedCount.Load()
}

// Narrow appends additional block rules to the active policy revision without
// ever widening it, and closes idle pooled connections so blocks take effect immediately.
func (gateway *Gateway) Narrow(extraBlocks []string) error {
	gateway.mu.Lock()
	defer gateway.mu.Unlock()

	nextRevision, err := buildNarrowRevision(gateway.revision, extraBlocks)
	if err != nil {
		return err
	}
	gateway.revision = nextRevision
	gateway.dialer.SetRevision(gateway.revisionWithGrants(nextRevision))
	gateway.transport.CloseIdleConnections()
	return nil
}

// ApplyRevision atomically updates the active policy revision and closes idle connections.
func (gateway *Gateway) ApplyRevision(rev policy.PolicyRevision) {
	gateway.mu.Lock()
	defer gateway.mu.Unlock()

	gateway.revision = rev
	gateway.dialer.SetRevision(gateway.revisionWithGrants(rev))
	gateway.transport.CloseIdleConnections()
}

// ServeHTTP enforces rate limits, authenticates the session token, validates path
// and route, evaluates policy, fetches the route credential on demand, and proxies upstream.
func (gateway *Gateway) ServeHTTP(writer http.ResponseWriter, request *http.Request) {
	if !gateway.limiter.Allow() {
		gateway.rateLimitedCount.Add(1)
		revision := gateway.Revision()
		gateway.emitEvent(request.Context(), "egress_rate_limited", "", 0, policy.Decision{
			Allowed:    false,
			Reason:     policy.ReasonRateLimited,
			RuleSource: fmt.Sprintf("profile:%s@%s", revision.ProfileName, revision.Hash),
		}, revision.Hash)
		writer.Header().Set("Retry-After", strconv.Itoa(gateway.limiter.RetryAfterSeconds()))
		http.Error(writer, "rate limit exceeded", http.StatusTooManyRequests)
		return
	}

	route, restPath, matched := gateway.matchRoute(request.URL.Path)
	rawToken := request.Header.Get(gatewayTokenHeader)
	if _, hasTokenHeader := request.Header[http.CanonicalHeaderKey(gatewayTokenHeader)]; !hasTokenHeader && matched {
		if token, hasPrefix := strings.CutPrefix(request.Header.Get(route.route.AuthHeader), route.route.AuthPrefix); hasPrefix {
			rawToken = token
		}
	}
	presentedToken := domain.NewSecret(rawToken)
	if !gateway.sessionToken.Equal(presentedToken) {
		gateway.deniedCount.Add(1)
		gateway.emitEvent(request.Context(), "gateway_auth_failed", "", 0, policy.Decision{
			Reason: policy.DecisionReason("invalid_session_token"),
		}, gateway.Revision().Hash)
		http.Error(writer, "unauthorized", http.StatusUnauthorized)
		return
	}

	if hasUnsafePath(request.URL) {
		gateway.deniedCount.Add(1)
		gateway.emitEvent(request.Context(), "gateway_invalid_path", "", 0, policy.Decision{
			Reason: policy.DecisionReason("invalid_path"),
		}, gateway.Revision().Hash)
		http.Error(writer, "invalid path", http.StatusBadRequest)
		return
	}

	if !matched {
		gateway.deniedCount.Add(1)
		gateway.emitEvent(request.Context(), "gateway_route_not_found", "", 0, policy.Decision{
			Reason: policy.DecisionReason("unknown_route"),
		}, gateway.Revision().Hash)
		http.Error(writer, "unknown route", http.StatusNotFound)
		return
	}

	revision := gateway.Revision()
	preDecision := gateway.evaluator.Evaluate(gateway.revisionWithGrants(revision), policy.EgressRequest{
		SandboxID: gateway.sandboxID,
		Host:      route.host,
		Port:      route.port,
		Timestamp: time.Now().UTC(),
	})
	if !preDecision.Allowed {
		gateway.deniedCount.Add(1)
		gateway.emitEvent(request.Context(), "egress_denied", route.host, route.port, preDecision, revision.Hash)
		http.Error(writer, "egress denied", http.StatusForbidden)
		return
	}

	secret, err := gateway.secretStore.Get(request.Context(), route.route.SecretRef)
	if err != nil || secret.IsEmpty() {
		gateway.deniedCount.Add(1)
		status, reason, message := classifySecretError(err)
		gateway.emitEvent(request.Context(), "gateway_secret_denied", route.host, route.port, policy.Decision{
			Reason: policy.DecisionReason(reason),
		}, revision.Hash)
		http.Error(writer, message, status)
		return
	}

	cloned := request.Clone(context.WithValue(request.Context(), gatewayContextKey{}, gatewayRequestState{
		route:    route,
		secret:   secret,
		decision: preDecision,
		revision: revision,
	}))
	cloned.URL.Path = restPath
	cloned.URL.RawPath = ""

	gateway.reverseProxy.ServeHTTP(gatewayResponseWriter{writer}, cloned)
}

func (gateway *Gateway) matchRoute(urlPath string) (parsedRoute, string, bool) {
	trimmed := strings.TrimPrefix(urlPath, "/")
	parts := strings.SplitN(trimmed, "/", 3)
	if len(parts) < 2 {
		return parsedRoute{}, "", false
	}
	route, ok := gateway.routes[routeKey{kind: parts[0], name: parts[1]}]
	if !ok {
		return parsedRoute{}, "", false
	}
	if len(parts) == 2 {
		return route, "", true
	}
	return route, "/" + parts[2], true
}

func (gateway *Gateway) modifyUpstreamResponse(resp *http.Response) error {
	reqState := resp.Request.Context().Value(gatewayContextKey{}).(gatewayRequestState)
	unfilterable := errors.New("gateway cannot safely filter this upstream response")
	if resp.StatusCode == http.StatusSwitchingProtocols {
		return unfilterable
	}
	// Every header line and list token counts: any one encoding hides secrets from the body filter.
	for _, value := range resp.Header.Values("Content-Encoding") {
		for token := range strings.SplitSeq(value, ",") {
			if token = strings.TrimSpace(token); token != "" && !strings.EqualFold(token, "identity") {
				return unfilterable
			}
		}
	}
	gateway.allowedCount.Add(1)
	gateway.emitEvent(resp.Request.Context(), "egress_allowed", reqState.route.host, reqState.route.port, reqState.decision, reqState.revision.Hash)

	stripHopByHopHeaders(resp.Header)
	resp.Header.Del(gatewayTokenHeader)
	resp.Header.Del("Authorization")
	resp.Header.Del("Proxy-Authorization")
	resp.Header.Del(reqState.route.route.AuthHeader)
	resp.Header.Del("Trailer")
	resp.Trailer = nil
	rawSecret := reqState.secret.Expose()
	rawSession := gateway.sessionToken.Expose()
	if resp.Body != nil && resp.Body != http.NoBody {
		resp.Header.Del("Content-Length")
		resp.ContentLength = -1
		resp.Body = &redactedResponseBody{
			ReadCloser: resp.Body, response: resp,
			secrets: [2]string{rawSecret, rawSession},
		}
	}

	for headerName, values := range resp.Header {
		lowerName := strings.ToLower(headerName)
		if strings.Contains(lowerName, strings.ToLower(rawSecret)) || strings.Contains(lowerName, strings.ToLower(rawSession)) {
			resp.Header.Del(headerName)
			continue
		}
		for _, value := range values {
			if (rawSecret != "" && strings.Contains(value, rawSecret)) ||
				(rawSession != "" && strings.Contains(value, rawSession)) {
				resp.Header.Del(headerName)
				break
			}
		}
	}
	return nil
}

func (gatewayResponseWriter gatewayResponseWriter) WriteHeader(statusCode int) {
	// ReverseProxy relays 1xx headers before ModifyResponse can inspect them.
	if statusCode >= 200 {
		gatewayResponseWriter.ResponseWriter.WriteHeader(statusCode)
	}
}

func (gatewayResponseWriter gatewayResponseWriter) Unwrap() http.ResponseWriter {
	return gatewayResponseWriter.ResponseWriter
}

func (redactedResponseBody *redactedResponseBody) Read(target []byte) (int, error) {
	if len(target) == 0 {
		return 0, nil
	}
	for redactedResponseBody.ready == "" && redactedResponseBody.readErr == nil {
		var buffer [8192]byte
		count, err := redactedResponseBody.ReadCloser.Read(buffer[:])
		redactedResponseBody.readErr = err
		if err != nil {
			// net/http populates trailers after reading the last upstream bytes.
			redactedResponseBody.response.Trailer = nil
		}
		raw := redactedResponseBody.pending + string(buffer[:count])
		redactedResponseBody.pending = ""
		var ready strings.Builder
		for raw != "" {
			index, matchLength, partial := len(raw), 0, len(raw)
			for _, secret := range redactedResponseBody.secrets {
				if secret == "" {
					continue
				}
				if match := strings.Index(raw, secret); match >= 0 && (match < index || (match == index && len(secret) > matchLength)) {
					index, matchLength = match, len(secret)
				}
				if err == nil {
					for length := min(len(raw), len(secret)-1); length > len(raw)-partial; length-- {
						if strings.HasSuffix(raw, secret[:length]) {
							partial = len(raw) - length
							break
						}
					}
				}
			}
			// A partial match may complete in the next upstream chunk.
			if partial < index {
				ready.WriteString(raw[:partial])
				redactedResponseBody.pending = raw[partial:]
				break
			}
			ready.WriteString(raw[:index])
			if matchLength == 0 {
				break
			}
			ready.WriteString("[REDACTED]")
			raw = raw[index+matchLength:]
		}
		redactedResponseBody.ready = ready.String()
	}
	if redactedResponseBody.ready == "" {
		return 0, redactedResponseBody.readErr
	}
	count := copy(target, redactedResponseBody.ready)
	redactedResponseBody.ready = redactedResponseBody.ready[count:]
	return count, nil
}

func (gateway *Gateway) handleUpstreamError(writer http.ResponseWriter, request *http.Request, err error) {
	reqState := request.Context().Value(gatewayContextKey{}).(gatewayRequestState)
	var deniedErr *DialDeniedError
	if errors.As(err, &deniedErr) {
		gateway.deniedCount.Add(1)
		gateway.emitEvent(request.Context(), "egress_denied", reqState.route.host, reqState.route.port, deniedErr.Decision, reqState.revision.Hash)
		http.Error(writer, "egress denied", http.StatusForbidden)
		return
	}
	http.Error(writer, "upstream request failed", http.StatusBadGateway)
}

func (gateway *Gateway) emitEvent(ctx context.Context, kind, host string, port int, decision policy.Decision, revisionHash domain.RevisionHash) {
	emitProxyEvent(ctx, gateway.eventSink, &gateway.eventSeq, gateway.sandboxID+"-gw", gateway.sandboxID, kind, host, port, decision, revisionHash)
}

func parseRoutes(sandboxID string, routes []UpstreamRoute) (map[routeKey]parsedRoute, error) {
	parsed := make(map[routeKey]parsedRoute, len(routes))
	for _, route := range routes {
		if route.Kind != "llm" && route.Kind != "mcp" {
			return nil, &domain.AppError{
				Code:     "INVALID_GATEWAY_ROUTE",
				Message:  fmt.Sprintf("unsupported route kind %q", route.Kind),
				ExitCode: domain.ExitUsage,
			}
		}
		if !routeNamePattern.MatchString(route.Name) {
			return nil, &domain.AppError{
				Code:     "INVALID_GATEWAY_ROUTE",
				Message:  fmt.Sprintf("invalid route name %q", route.Name),
				ExitCode: domain.ExitUsage,
			}
		}
		key := routeKey{kind: route.Kind, name: route.Name}
		if _, exists := parsed[key]; exists {
			return nil, &domain.AppError{
				Code:     "INVALID_GATEWAY_ROUTE",
				Message:  fmt.Sprintf("duplicate route %s/%s", route.Kind, route.Name),
				ExitCode: domain.ExitUsage,
			}
		}

		target, err := url.Parse(route.TargetURL)
		if err != nil || !strings.EqualFold(target.Scheme, "https") || target.Hostname() == "" || target.User != nil {
			return nil, &domain.AppError{
				Code:     "INVALID_GATEWAY_ROUTE",
				Message:  fmt.Sprintf("route %s/%s must use a valid https target URL", route.Kind, route.Name),
				ExitCode: domain.ExitUsage,
			}
		}
		port := 443
		if target.Port() != "" {
			port, err = strconv.Atoi(target.Port())
			if err != nil || port < 1 || port > 65535 {
				return nil, &domain.AppError{
					Code:     "INVALID_GATEWAY_ROUTE",
					Message:  fmt.Sprintf("route %s/%s has invalid port", route.Kind, route.Name),
					ExitCode: domain.ExitUsage,
				}
			}
		}
		if !isValidHeaderName(route.AuthHeader) {
			return nil, &domain.AppError{
				Code:     "INVALID_GATEWAY_ROUTE",
				Message:  fmt.Sprintf("route %s/%s has invalid auth header", route.Kind, route.Name),
				ExitCode: domain.ExitUsage,
			}
		}
		if strings.ContainsAny(route.AuthPrefix, "\r\n\x00") {
			return nil, &domain.AppError{
				Code:     "INVALID_GATEWAY_ROUTE",
				Message:  fmt.Sprintf("route %s/%s has invalid auth prefix", route.Kind, route.Name),
				ExitCode: domain.ExitUsage,
			}
		}
		isNamedGrant := route.Kind == "llm" && route.SecretRef.Scope == secrets.CredentialScope &&
			route.SecretRef.SandboxID == "" && route.SecretRef.Provider == route.Name
		if route.SecretRef.Name == "" || (!isNamedGrant &&
			(route.SecretRef.SandboxID == "" || (sandboxID != "" && route.SecretRef.SandboxID != sandboxID))) {
			return nil, &domain.AppError{
				Code:     "INVALID_GATEWAY_ROUTE",
				Message:  fmt.Sprintf("route %s/%s must reference a secret for sandbox %q", route.Kind, route.Name, sandboxID),
				ExitCode: domain.ExitUsage,
			}
		}

		parsed[key] = parsedRoute{
			route:  route,
			target: target,
			host:   target.Hostname(),
			port:   port,
		}
	}
	return parsed, nil
}

func (gateway *Gateway) revisionWithGrants(revision policy.PolicyRevision) policy.PolicyRevision {
	var granted []policy.Rule
	for _, route := range gateway.routes {
		if route.route.SecretRef.Scope == secrets.CredentialScope && route.route.SecretRef.SandboxID == "" {
			// Named grants open only the private gateway route, never the forward proxy.
			granted = append(granted, policy.Rule{ID: "credential-grant-" + route.route.Name,
				Action: policy.ActionAllow, Host: route.host, Port: route.port})
		}
	}
	if len(granted) != 0 {
		revision.Rules = append(slices.Clone(revision.Rules), granted...)
	}
	return revision
}

func isValidHeaderName(name string) bool {
	if name == "" {
		return false
	}
	for i := 0; i < len(name); i++ {
		ch := name[i]
		if ch <= 0x20 || ch >= 0x7f || ch == ':' {
			return false
		}
	}
	return true
}

func hasUnsafePath(parsed *url.URL) bool {
	if parsed == nil {
		return true
	}
	candidates := []string{parsed.Path, parsed.EscapedPath()}
	for _, candidate := range candidates {
		lower := strings.ToLower(candidate)
		if strings.Contains(lower, "%2e") || strings.Contains(lower, "%5c") || strings.Contains(lower, "%00") {
			return true
		}
		if strings.ContainsRune(candidate, '\\') {
			return true
		}
		for i := 0; i < len(candidate); i++ {
			if candidate[i] < 0x20 || candidate[i] == 0x7f {
				return true
			}
		}
		for _, seg := range strings.Split(candidate, "/") {
			if seg == ".." {
				return true
			}
		}
	}
	return false
}

func rewriteGatewayRequest(proxyReq *httputil.ProxyRequest, route parsedRoute, secret domain.SecretValue) {
	joinedPath := path.Join("/", route.target.Path, proxyReq.In.URL.Path)
	if strings.HasSuffix(proxyReq.In.URL.Path, "/") && !strings.HasSuffix(joinedPath, "/") {
		joinedPath += "/"
	}
	rawQuery := proxyReq.In.URL.RawQuery
	if route.target.RawQuery != "" {
		if rawQuery != "" {
			rawQuery = route.target.RawQuery + "&" + rawQuery
		} else {
			rawQuery = route.target.RawQuery
		}
	}

	proxyReq.Out.URL.Scheme = route.target.Scheme
	proxyReq.Out.URL.Host = route.target.Host
	proxyReq.Out.URL.Path = joinedPath
	proxyReq.Out.URL.RawPath = ""
	proxyReq.Out.URL.RawQuery = rawQuery
	proxyReq.Out.Host = route.target.Host

	stripHopByHopHeaders(proxyReq.Out.Header)
	proxyReq.Out.Header.Del(gatewayTokenHeader)
	proxyReq.Out.Header.Del("Authorization")
	proxyReq.Out.Header.Del(route.route.AuthHeader)
	proxyReq.Out.Header.Set("Accept-Encoding", "identity")
	proxyReq.Out.Header.Set(route.route.AuthHeader, route.route.AuthPrefix+secret.Expose())
}

func classifySecretError(err error) (int, string, string) {
	if err == nil {
		return http.StatusForbidden, "secret_empty", "credential unavailable"
	}
	var appErr *domain.AppError
	if errors.As(err, &appErr) {
		switch appErr.Code {
		case "KEYCHAIN_LOCKED":
			return http.StatusServiceUnavailable, "keychain_locked", "secret store locked"
		case "SECRET_NOT_FOUND":
			return http.StatusForbidden, "secret_not_found", "credential unavailable"
		}
	}
	return http.StatusServiceUnavailable, "secret_store_error", "secret store unavailable"
}
