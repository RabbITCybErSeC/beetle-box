package proxy

import (
	"context"
	"fmt"
	"net"
	"net/netip"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/RabbITCybErSeC/beetle-box/internal/policy"
)

// Resolver resolves a host into IP addresses. *net.Resolver satisfies this interface.
type Resolver interface {
	LookupNetIP(ctx context.Context, network, host string) ([]netip.Addr, error)
}

// DialDeniedError reports that egress was blocked by policy or SSRF checks.
type DialDeniedError struct {
	Host     string
	Port     int
	Decision policy.Decision
}

func (denied *DialDeniedError) Error() string {
	return fmt.Sprintf("egress denied for %s:%d (%s)", denied.Host, denied.Port, denied.Decision.Reason)
}

// SafeDialerOption configures optional dependencies on SafeDialer.
type SafeDialerOption func(*SafeDialer)

// SafeDialer enforces pre-DNS policy evaluation, post-DNS SSRF IP validation,
// and direct validated-IP dialing to defeat DNS rebinding.
type SafeDialer struct {
	sandboxID string
	resolver  Resolver
	evaluator policy.Evaluator
	rawDial   func(ctx context.Context, network, address string) (net.Conn, error)

	mu       sync.RWMutex
	revision policy.PolicyRevision
}

// WithResolver overrides the DNS resolver used by SafeDialer.
func WithResolver(resolver Resolver) SafeDialerOption {
	return func(dialer *SafeDialer) {
		if resolver != nil {
			dialer.resolver = resolver
		}
	}
}

// WithEvaluator overrides the policy evaluator used by SafeDialer.
func WithEvaluator(evaluator policy.Evaluator) SafeDialerOption {
	return func(dialer *SafeDialer) {
		if evaluator != nil {
			dialer.evaluator = evaluator
		}
	}
}

// WithRawDial overrides the underlying TCP dialer used after IP validation.
func WithRawDial(rawDial func(ctx context.Context, network, address string) (net.Conn, error)) SafeDialerOption {
	return func(dialer *SafeDialer) {
		if rawDial != nil {
			dialer.rawDial = rawDial
		}
	}
}

// NewSafeDialer constructs a SafeDialer pinned to an initial policy revision.
func NewSafeDialer(sandboxID string, revision policy.PolicyRevision, options ...SafeDialerOption) *SafeDialer {
	baseDialer := &net.Dialer{
		Timeout:   15 * time.Second,
		KeepAlive: 30 * time.Second,
	}
	dialer := &SafeDialer{
		sandboxID: sandboxID,
		resolver:  net.DefaultResolver,
		evaluator: policy.NewEngine(),
		rawDial:   baseDialer.DialContext,
		revision:  revision,
	}
	for _, opt := range options {
		if opt != nil {
			opt(dialer)
		}
	}
	return dialer
}

// SetRevision updates the pinned policy revision used by DialContext.
func (dialer *SafeDialer) SetRevision(revision policy.PolicyRevision) {
	dialer.mu.Lock()
	defer dialer.mu.Unlock()
	dialer.revision = revision
}

// DialContext satisfies http.Transport.DialContext using the dialer's current revision.
func (dialer *SafeDialer) DialContext(ctx context.Context, network, address string) (net.Conn, error) {
	dialer.mu.RLock()
	revision := dialer.revision
	dialer.mu.RUnlock()

	conn, _, err := dialer.DialPolicy(ctx, revision, network, address)
	return conn, err
}

// DialPolicy evaluates policy pre-DNS, validates all resolved IPs post-DNS, and
// dials a validated IP literal directly so DNS rebinding cannot bypass SSRF checks.
func (dialer *SafeDialer) DialPolicy(ctx context.Context, revision policy.PolicyRevision, network, address string) (net.Conn, policy.Decision, error) {
	if network != "tcp" && network != "tcp4" && network != "tcp6" {
		return nil, policy.Decision{}, fmt.Errorf("unsupported network %q", network)
	}

	host, portStr, err := net.SplitHostPort(address)
	if err != nil {
		return nil, policy.Decision{}, fmt.Errorf("invalid target address %q: %w", address, err)
	}
	port, err := strconv.Atoi(portStr)
	if err != nil || port < 1 || port > 65535 {
		return nil, policy.Decision{}, fmt.Errorf("invalid target port %q", portStr)
	}

	strippedHost := strings.TrimPrefix(strings.TrimSuffix(host, "]"), "[")
	portText := strconv.Itoa(port)
	if literalIP, parseErr := netip.ParseAddr(strippedHost); parseErr == nil {
		decision := dialer.evaluator.Evaluate(revision, policy.EgressRequest{
			SandboxID:  dialer.sandboxID,
			Host:       host,
			Port:       port,
			ResolvedIP: literalIP,
			Timestamp:  time.Now().UTC(),
		})
		if isBlockedDialIP(literalIP) {
			decision.Allowed = false
			decision.Reason = policy.ReasonSSRFBlocked
		}
		if !decision.Allowed {
			return nil, decision, &DialDeniedError{Host: host, Port: port, Decision: decision}
		}
		conn, dialErr := dialer.rawDial(ctx, network, net.JoinHostPort(literalIP.Unmap().String(), portText))
		return conn, decision, dialErr
	}

	// Pre-DNS check prevents unauthorized hostnames from triggering DNS lookups.
	preDecision := dialer.evaluator.Evaluate(revision, policy.EgressRequest{
		SandboxID: dialer.sandboxID,
		Host:      host,
		Port:      port,
		Timestamp: time.Now().UTC(),
	})
	if !preDecision.Allowed {
		return nil, preDecision, &DialDeniedError{Host: host, Port: port, Decision: preDecision}
	}

	addrs, err := dialer.resolver.LookupNetIP(ctx, "ip", host)
	if err != nil {
		return nil, preDecision, fmt.Errorf("resolve %s: %w", host, err)
	}
	if len(addrs) == 0 {
		return nil, preDecision, fmt.Errorf("resolve %s: no addresses returned", host)
	}

	// Verify every resolved IP before dialing any of them so mixed public/private
	// DNS responses fail closed instead of falling back to a private IP.
	for _, addr := range addrs {
		if isBlockedDialIP(addr) {
			ssrfDecision := policy.Decision{
				Allowed:     false,
				Reason:      policy.ReasonSSRFBlocked,
				MatchedRule: preDecision.MatchedRule,
				RuleSource:  preDecision.RuleSource,
			}
			return nil, ssrfDecision, &DialDeniedError{Host: host, Port: port, Decision: ssrfDecision}
		}
		ipDecision := dialer.evaluator.Evaluate(revision, policy.EgressRequest{
			SandboxID:  dialer.sandboxID,
			Host:       host,
			Port:       port,
			ResolvedIP: addr,
			Timestamp:  time.Now().UTC(),
		})
		if !ipDecision.Allowed {
			return nil, ipDecision, &DialDeniedError{Host: host, Port: port, Decision: ipDecision}
		}
	}

	var lastErr error
	for _, addr := range addrs {
		target := net.JoinHostPort(addr.Unmap().String(), portText)
		conn, dialErr := dialer.rawDial(ctx, network, target)
		if dialErr == nil {
			return conn, preDecision, nil
		}
		lastErr = dialErr
	}
	return nil, preDecision, lastErr
}

// isBlockedDialIP rejects any IPv6 zoned address (zone IDs can target local
// interfaces) and checks the unzoned address against SSRF blocklists.
func isBlockedDialIP(addr netip.Addr) bool {
	return addr.Zone() != "" || policy.IsBlockedIP(addr.WithZone(""))
}
