package proxy

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/RabbITCybErSeC/beetle-box/internal/domain"
	"github.com/RabbITCybErSeC/beetle-box/internal/policy"
	"github.com/RabbITCybErSeC/beetle-box/internal/state"
)

var hopByHopHeaders = map[string]struct{}{
	"Connection":          {},
	"Proxy-Connection":    {},
	"Keep-Alive":          {},
	"Proxy-Authenticate":  {},
	"Proxy-Authorization": {},
	"Te":                  {},
	"Trailer":             {},
	"Transfer-Encoding":   {},
	"Upgrade":             {},
}

// ForwardProxyOption configures optional dependencies on ForwardProxy.
type ForwardProxyOption func(*ForwardProxy)

// ForwardProxy implements the per-sandbox E1 HTTP(S) forward proxy.
type ForwardProxy struct {
	sandboxID string
	dialer    *SafeDialer
	limiter   *TokenBucket
	evaluator policy.Evaluator
	eventSink state.EventSink
	transport *http.Transport

	mu       sync.RWMutex
	revision policy.PolicyRevision

	tunnelsMu     sync.Mutex
	activeTunnels map[io.Closer]struct{}

	allowedCount     atomic.Uint64
	deniedCount      atomic.Uint64
	rateLimitedCount atomic.Uint64
	eventSeq         atomic.Uint64
}

type bufferedConn struct {
	net.Conn
	reader *bufio.Reader
}

func (conn *bufferedConn) Read(buf []byte) (int, error) {
	return conn.reader.Read(buf)
}

func (conn *bufferedConn) CloseWrite() error {
	if cw, ok := conn.Conn.(closeWriter); ok {
		return cw.CloseWrite()
	}
	return nil
}

type closeWriter interface {
	CloseWrite() error
}

// WithSafeDialer injects a custom SafeDialer into ForwardProxy.
func WithSafeDialer(dialer *SafeDialer) ForwardProxyOption {
	return func(proxy *ForwardProxy) {
		if dialer != nil {
			proxy.dialer = dialer
		}
	}
}

// WithRateLimiter injects a shared TokenBucket into ForwardProxy.
func WithRateLimiter(limiter *TokenBucket) ForwardProxyOption {
	return func(proxy *ForwardProxy) {
		if limiter != nil {
			proxy.limiter = limiter
		}
	}
}

// WithEventSink attaches a state.EventSink for redacted egress event emission.
func WithEventSink(sink state.EventSink) ForwardProxyOption {
	return func(proxy *ForwardProxy) {
		proxy.eventSink = sink
	}
}

// NewForwardProxy constructs a ForwardProxy pinned to revision.
func NewForwardProxy(sandboxID string, revision policy.PolicyRevision, options ...ForwardProxyOption) *ForwardProxy {
	proxy := &ForwardProxy{
		sandboxID:     sandboxID,
		evaluator:     policy.NewEngine(),
		revision:      revision,
		activeTunnels: make(map[io.Closer]struct{}),
	}
	for _, opt := range options {
		if opt != nil {
			opt(proxy)
		}
	}
	if proxy.dialer == nil {
		proxy.dialer = NewSafeDialer(sandboxID, revision)
	} else {
		proxy.dialer.SetRevision(revision)
	}
	if proxy.limiter == nil {
		proxy.limiter = NewTokenBucket(revision.RateLimitPerMin)
	}
	proxy.transport = &http.Transport{
		DialContext:           proxy.dialer.DialContext,
		Proxy:                 nil,
		ForceAttemptHTTP2:     false,
		IdleConnTimeout:       30 * time.Second,
		TLSHandshakeTimeout:   10 * time.Second,
		ResponseHeaderTimeout: 30 * time.Second,
	}
	return proxy
}

// Revision returns the currently active PolicyRevision.
func (proxy *ForwardProxy) Revision() policy.PolicyRevision {
	proxy.mu.RLock()
	defer proxy.mu.RUnlock()
	return proxy.revision
}

// Stats returns the atomic allowed, denied, and rate-limited request counts.
func (proxy *ForwardProxy) Stats() (allowed, denied, rateLimited uint64) {
	return proxy.allowedCount.Load(), proxy.deniedCount.Load(), proxy.rateLimitedCount.Load()
}

// Narrow appends additional block rules to the active policy revision without
// ever widening it, and closes idle pooled connections so blocks take effect immediately.
func (proxy *ForwardProxy) Narrow(extraBlocks []string) error {
	proxy.mu.Lock()
	defer proxy.mu.Unlock()

	nextRevision, err := buildNarrowRevision(proxy.revision, extraBlocks)
	if err != nil {
		return err
	}
	proxy.revision = nextRevision
	proxy.dialer.SetRevision(nextRevision)
	proxy.transport.CloseIdleConnections()
	return nil
}

// ApplyRevision atomically updates the active policy revision and closes idle connections.
func (proxy *ForwardProxy) ApplyRevision(rev policy.PolicyRevision) {
	proxy.mu.Lock()
	defer proxy.mu.Unlock()

	proxy.revision = rev
	proxy.dialer.SetRevision(rev)
	proxy.transport.CloseIdleConnections()
}

// Close closes all active hijacked CONNECT tunnels and idle pooled connections.
func (proxy *ForwardProxy) Close() error {
	proxy.tunnelsMu.Lock()
	conns := make([]io.Closer, 0, len(proxy.activeTunnels))
	for conn := range proxy.activeTunnels {
		conns = append(conns, conn)
	}
	proxy.activeTunnels = make(map[io.Closer]struct{})
	proxy.tunnelsMu.Unlock()

	var errs []error
	for _, conn := range conns {
		if err := conn.Close(); err != nil && !errors.Is(err, net.ErrClosed) {
			errs = append(errs, err)
		}
	}
	proxy.transport.CloseIdleConnections()
	return errors.Join(errs...)
}

// ServeHTTP dispatches CONNECT tunnels and plain HTTP proxy requests.
func (proxy *ForwardProxy) ServeHTTP(writer http.ResponseWriter, request *http.Request) {
	if request.Method == http.MethodConnect {
		proxy.handleConnect(writer, request)
		return
	}
	proxy.handleHTTP(writer, request)
}

func (proxy *ForwardProxy) handleConnect(writer http.ResponseWriter, request *http.Request) {
	target := request.Host
	if target == "" {
		target = request.RequestURI
	}
	host, portStr, err := net.SplitHostPort(target)
	if err != nil || host == "" {
		http.Error(writer, "malformed CONNECT target", http.StatusBadRequest)
		return
	}
	port, err := strconv.Atoi(portStr)
	if err != nil || port < 1 || port > 65535 {
		http.Error(writer, "invalid CONNECT port", http.StatusBadRequest)
		return
	}

	if !proxy.limiter.Allow() {
		proxy.denyRateLimit(writer, request.Context(), host, port)
		return
	}

	revision := proxy.Revision()
	upstreamConn, decision, err := proxy.dialer.DialPolicy(request.Context(), revision, "tcp", net.JoinHostPort(host, portStr))
	if err != nil {
		var deniedErr *DialDeniedError
		if errors.As(err, &deniedErr) {
			proxy.deniedCount.Add(1)
			proxy.emitEvent(request.Context(), "egress_denied", host, port, deniedErr.Decision)
			http.Error(writer, "egress denied", http.StatusForbidden)
			return
		}
		http.Error(writer, "upstream dial failed", http.StatusBadGateway)
		return
	}

	hijacker, ok := writer.(http.Hijacker)
	if !ok {
		_ = upstreamConn.Close()
		http.Error(writer, "hijacking not supported", http.StatusInternalServerError)
		return
	}
	clientConn, clientBuf, err := hijacker.Hijack()
	if err != nil {
		_ = upstreamConn.Close()
		http.Error(writer, "hijack failed", http.StatusInternalServerError)
		return
	}

	proxy.allowedCount.Add(1)
	proxy.emitEvent(request.Context(), "egress_allowed", host, port, decision)

	if _, err := io.WriteString(clientConn, "HTTP/1.1 200 Connection Established\r\n\r\n"); err != nil {
		_ = clientConn.Close()
		_ = upstreamConn.Close()
		return
	}

	var clientReader io.ReadWriteCloser = clientConn
	if clientBuf != nil && clientBuf.Reader.Buffered() > 0 {
		clientReader = &bufferedConn{Conn: clientConn, reader: clientBuf.Reader}
	}

	proxy.trackTunnel(clientConn, upstreamConn)
	defer proxy.untrackTunnel(clientConn, upstreamConn)
	relayBidirectional(clientReader, upstreamConn)
}

func (proxy *ForwardProxy) trackTunnel(conns ...io.Closer) {
	proxy.tunnelsMu.Lock()
	defer proxy.tunnelsMu.Unlock()
	if proxy.activeTunnels == nil {
		proxy.activeTunnels = make(map[io.Closer]struct{})
	}
	for _, conn := range conns {
		if conn != nil {
			proxy.activeTunnels[conn] = struct{}{}
		}
	}
}

func (proxy *ForwardProxy) untrackTunnel(conns ...io.Closer) {
	proxy.tunnelsMu.Lock()
	defer proxy.tunnelsMu.Unlock()
	for _, conn := range conns {
		delete(proxy.activeTunnels, conn)
	}
}

func (proxy *ForwardProxy) handleHTTP(writer http.ResponseWriter, request *http.Request) {
	if request.URL == nil || !strings.EqualFold(request.URL.Scheme, "http") {
		http.Error(writer, "unsupported proxy scheme", http.StatusBadRequest)
		return
	}
	host := request.URL.Hostname()
	if host == "" {
		http.Error(writer, "missing target host", http.StatusBadRequest)
		return
	}
	portStr := request.URL.Port()
	if portStr == "" {
		portStr = "80"
	}
	port, err := strconv.Atoi(portStr)
	if err != nil || port < 1 || port > 65535 {
		http.Error(writer, "invalid target port", http.StatusBadRequest)
		return
	}

	if !proxy.limiter.Allow() {
		proxy.denyRateLimit(writer, request.Context(), host, port)
		return
	}

	// Evaluate policy before transport.RoundTrip so pooled keep-alive connections
	// cannot bypass newly narrowed block rules.
	revision := proxy.Revision()
	preDecision := proxy.evaluator.Evaluate(revision, policy.EgressRequest{
		SandboxID: proxy.sandboxID,
		Host:      host,
		Port:      port,
		Timestamp: time.Now().UTC(),
	})
	if !preDecision.Allowed {
		proxy.deniedCount.Add(1)
		proxy.emitEvent(request.Context(), "egress_denied", host, port, preDecision)
		http.Error(writer, "egress denied", http.StatusForbidden)
		return
	}

	outReq := request.Clone(request.Context())
	outReq.RequestURI = ""
	outReq.Host = outReq.URL.Host
	stripHopByHopHeaders(outReq.Header)

	client := &http.Client{
		Transport: proxy.transport,
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
	resp, err := client.Do(outReq)
	if err != nil {
		var deniedErr *DialDeniedError
		if errors.As(err, &deniedErr) {
			proxy.deniedCount.Add(1)
			proxy.emitEvent(request.Context(), "egress_denied", host, port, deniedErr.Decision)
			http.Error(writer, "egress denied", http.StatusForbidden)
			return
		}
		http.Error(writer, "upstream request failed", http.StatusBadGateway)
		return
	}
	defer resp.Body.Close()

	proxy.allowedCount.Add(1)
	proxy.emitEvent(request.Context(), "egress_allowed", host, port, preDecision)

	stripHopByHopHeaders(resp.Header)
	for key, values := range resp.Header {
		for _, value := range values {
			writer.Header().Add(key, value)
		}
	}
	writer.WriteHeader(resp.StatusCode)
	_, _ = io.Copy(writer, resp.Body)
}

func (proxy *ForwardProxy) denyRateLimit(writer http.ResponseWriter, ctx context.Context, host string, port int) {
	proxy.rateLimitedCount.Add(1)
	revision := proxy.Revision()
	decision := policy.Decision{
		Allowed:    false,
		Reason:     policy.ReasonRateLimited,
		RuleSource: fmt.Sprintf("profile:%s@%s", revision.ProfileName, revision.Hash),
	}
	proxy.emitEvent(ctx, "egress_rate_limited", host, port, decision)
	writer.Header().Set("Retry-After", strconv.Itoa(proxy.limiter.RetryAfterSeconds()))
	http.Error(writer, "rate limit exceeded", http.StatusTooManyRequests)
}

func (proxy *ForwardProxy) emitEvent(ctx context.Context, kind, host string, port int, decision policy.Decision) {
	emitProxyEvent(ctx, proxy.eventSink, &proxy.eventSeq, proxy.sandboxID, proxy.sandboxID, kind, host, port, decision, proxy.Revision().Hash)
}

func buildNarrowRevision(rev policy.PolicyRevision, extraBlocks []string) (policy.PolicyRevision, error) {
	usedIDs := make(map[string]struct{}, len(rev.Rules))
	for _, existing := range rev.Rules {
		usedIDs[existing.ID] = struct{}{}
	}

	rules := make([]policy.Rule, 0, len(extraBlocks))
	nextVersion := rev.Version + 1
	suffix := 0
	for _, hostPattern := range extraBlocks {
		ruleID := fmt.Sprintf("narrow-%d-%d", nextVersion, suffix)
		for {
			if _, exists := usedIDs[ruleID]; !exists {
				break
			}
			suffix++
			ruleID = fmt.Sprintf("narrow-%d-%d", nextVersion, suffix)
		}
		usedIDs[ruleID] = struct{}{}
		suffix++
		rules = append(rules, policy.Rule{
			ID:     ruleID,
			Action: policy.ActionBlock,
			Host:   hostPattern,
			Port:   0,
		})
	}
	return policy.NarrowRevision(rev, rules...)
}

func emitProxyEvent(
	ctx context.Context,
	sink state.EventSink,
	seqCounter *atomic.Uint64,
	idPrefix string,
	sandboxID string,
	kind string,
	host string,
	port int,
	decision policy.Decision,
	revisionHash domain.RevisionHash,
) {
	if sink == nil {
		return
	}
	level := "info"
	if kind != "egress_allowed" {
		level = "warn"
	}
	seq := seqCounter.Add(1)
	_ = sink.Append(ctx, state.Event{
		ID:        fmt.Sprintf("%s-%d", idPrefix, seq),
		SandboxID: sandboxID,
		Timestamp: time.Now().UTC(),
		Level:     level,
		Source:    "proxy",
		Kind:      kind,
		Message:   fmt.Sprintf("%s %s:%d (%s)", kind, host, port, decision.Reason),
		Fields: map[string]any{
			"host":         host,
			"port":         port,
			"reason":       string(decision.Reason),
			"matched_rule": decision.MatchedRule,
			"rule_source":  decision.RuleSource,
			"revision":     string(revisionHash),
		},
	})
}

func stripHopByHopHeaders(header http.Header) {
	for _, connValue := range header.Values("Connection") {
		for _, token := range strings.Split(connValue, ",") {
			if name := strings.TrimSpace(token); name != "" {
				header.Del(name)
			}
		}
	}
	for name := range hopByHopHeaders {
		header.Del(name)
	}
}

func relayBidirectional(client, upstream io.ReadWriteCloser) {
	var wg sync.WaitGroup
	wg.Add(2)

	copyHalf := func(dst io.WriteCloser, src io.ReadCloser) {
		defer wg.Done()
		_, _ = io.Copy(dst, src)
		if cw, ok := dst.(closeWriter); ok {
			_ = cw.CloseWrite()
		}
	}

	go copyHalf(upstream, client)
	go copyHalf(client, upstream)
	wg.Wait()

	_ = client.Close()
	_ = upstream.Close()
}
