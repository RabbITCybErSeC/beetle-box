package proxy

import (
	"bufio"
	"context"
	"crypto/tls"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/RabbITCybErSeC/beetle-box/internal/domain"
	"github.com/RabbITCybErSeC/beetle-box/internal/policy"
	"github.com/RabbITCybErSeC/beetle-box/internal/secrets"
	"github.com/RabbITCybErSeC/beetle-box/internal/secrets/secretstest"
	"github.com/RabbITCybErSeC/beetle-box/internal/state"
)

func tlsUpstreamHostPort(t *testing.T, server *httptest.Server) (string, int) {
	t.Helper()
	parsed, err := url.Parse(server.URL)
	if err != nil {
		t.Fatalf("parse server URL %q: %v", server.URL, err)
	}
	host := parsed.Hostname()
	port := 443
	if parsed.Port() != "" {
		var p int
		p, err = net.LookupPort("tcp", parsed.Port())
		if err != nil {
			t.Fatalf("parse port %q: %v", parsed.Port(), err)
		}
		port = p
	}
	return host, port
}

func newTestGatewayDialer(sandboxID string, rev policy.PolicyRevision, targetHost string, server *httptest.Server) *SafeDialer {
	_, portStr, _ := net.SplitHostPort(server.Listener.Addr().String())
	resolver := &spyResolver{
		fn: func(_ context.Context, _ string, _ string) ([]netip.Addr, error) {
			// Return a public IP literal so SafeDialer's post-DNS SSRF check passes,
			// while rawDial redirects the connection to the local httptest TLS server.
			return []netip.Addr{netip.MustParseAddr("93.184.216.34")}, nil
		},
	}
	rawDial := func(ctx context.Context, network, _ string) (net.Conn, error) {
		var d net.Dialer
		return d.DialContext(ctx, network, net.JoinHostPort("127.0.0.1", portStr))
	}
	_ = targetHost
	return NewSafeDialer(sandboxID, rev, WithResolver(resolver), WithRawDial(rawDial))
}

func testUpstreamTLSConfig(server *httptest.Server) *tls.Config {
	cfg := server.Client().Transport.(*http.Transport).TLSClientConfig.Clone()
	// httptest.NewTLSServer issues certs for 127.0.0.1/example.com, whereas tests
	// route to realistic hostnames like api.anthropic.com and mcp.github.com.
	cfg.ServerName = "example.com"
	return cfg
}

func assertNoSecretInEvents(t *testing.T, events []state.Event, forbidden ...string) {
	t.Helper()
	for _, ev := range events {
		for _, secret := range forbidden {
			if secret == "" {
				continue
			}
			if strings.Contains(ev.Message, secret) {
				t.Fatalf("event %q leaked secret %q in message", ev.Kind, secret)
			}
			for key, val := range ev.Fields {
				if s, ok := val.(string); ok && strings.Contains(s, secret) {
					t.Fatalf("event %q field %q leaked secret %q", ev.Kind, key, secret)
				}
			}
		}
	}
}

func TestNewGatewayValidation(t *testing.T) {
	rev := mustPinRevision(t, "default", 0)
	store := secretstest.NewFakeStore()
	validRoute := UpstreamRoute{
		Kind:       "llm",
		Name:       "anthropic",
		TargetURL:  "https://api.anthropic.com",
		SecretRef:  secrets.SecretRef{SandboxID: "sb-1", Name: "anthropic_key", Scope: "llm"},
		AuthHeader: "x-api-key",
	}

	cases := []struct {
		name string
		cfg  GatewayConfig
	}{
		{
			name: "empty session token",
			cfg: GatewayConfig{
				SandboxID: "sb-1",
				Revision:  rev,
				Routes:    []UpstreamRoute{validRoute},
				Secrets:   store,
			},
		},
		{
			name: "nil secrets store",
			cfg: GatewayConfig{
				SandboxID:    "sb-1",
				Revision:     rev,
				Routes:       []UpstreamRoute{validRoute},
				SessionToken: domain.NewSecret("tok-123"),
			},
		},
		{
			name: "invalid route kind",
			cfg: GatewayConfig{
				SandboxID:    "sb-1",
				Revision:     rev,
				SessionToken: domain.NewSecret("tok-123"),
				Secrets:      store,
				Routes: []UpstreamRoute{{
					Kind:       "ssh",
					Name:       "bad",
					TargetURL:  "https://example.com",
					SecretRef:  validRoute.SecretRef,
					AuthHeader: "Authorization",
				}},
			},
		},
		{
			name: "invalid route name",
			cfg: GatewayConfig{
				SandboxID:    "sb-1",
				Revision:     rev,
				SessionToken: domain.NewSecret("tok-123"),
				Secrets:      store,
				Routes: []UpstreamRoute{{
					Kind:       "llm",
					Name:       "../bad",
					TargetURL:  "https://example.com",
					SecretRef:  validRoute.SecretRef,
					AuthHeader: "Authorization",
				}},
			},
		},
		{
			name: "non-https target url",
			cfg: GatewayConfig{
				SandboxID:    "sb-1",
				Revision:     rev,
				SessionToken: domain.NewSecret("tok-123"),
				Secrets:      store,
				Routes: []UpstreamRoute{{
					Kind:       "llm",
					Name:       "anthropic",
					TargetURL:  "http://api.anthropic.com",
					SecretRef:  validRoute.SecretRef,
					AuthHeader: "x-api-key",
				}},
			},
		},
		{
			name: "missing target host",
			cfg: GatewayConfig{
				SandboxID:    "sb-1",
				Revision:     rev,
				SessionToken: domain.NewSecret("tok-123"),
				Secrets:      store,
				Routes: []UpstreamRoute{{
					Kind:       "llm",
					Name:       "anthropic",
					TargetURL:  "https:///v1",
					SecretRef:  validRoute.SecretRef,
					AuthHeader: "x-api-key",
				}},
			},
		},
		{
			name: "invalid auth header",
			cfg: GatewayConfig{
				SandboxID:    "sb-1",
				Revision:     rev,
				SessionToken: domain.NewSecret("tok-123"),
				Secrets:      store,
				Routes: []UpstreamRoute{{
					Kind:       "llm",
					Name:       "anthropic",
					TargetURL:  "https://api.anthropic.com",
					SecretRef:  validRoute.SecretRef,
					AuthHeader: "Bad Header\r\n",
				}},
			},
		},
		{
			name: "empty secret ref name",
			cfg: GatewayConfig{
				SandboxID:    "sb-1",
				Revision:     rev,
				SessionToken: domain.NewSecret("tok-123"),
				Secrets:      store,
				Routes: []UpstreamRoute{{
					Kind:       "llm",
					Name:       "anthropic",
					TargetURL:  "https://api.anthropic.com",
					SecretRef:  secrets.SecretRef{SandboxID: "sb-1"},
					AuthHeader: "x-api-key",
				}},
			},
		},
		{
			name: "empty secret ref sandbox id",
			cfg: GatewayConfig{
				SandboxID:    "sb-1",
				Revision:     rev,
				SessionToken: domain.NewSecret("tok-123"),
				Secrets:      store,
				Routes: []UpstreamRoute{{
					Kind:       "llm",
					Name:       "anthropic",
					TargetURL:  "https://api.anthropic.com",
					SecretRef:  secrets.SecretRef{Name: "anthropic_key"},
					AuthHeader: "x-api-key",
				}},
			},
		},
		{
			name: "cross-sandbox secret ref",
			cfg: GatewayConfig{
				SandboxID:    "sb-1",
				Revision:     rev,
				SessionToken: domain.NewSecret("tok-123"),
				Secrets:      store,
				Routes: []UpstreamRoute{{
					Kind:       "llm",
					Name:       "anthropic",
					TargetURL:  "https://api.anthropic.com",
					SecretRef:  secrets.SecretRef{SandboxID: "sb-other", Name: "anthropic_key"},
					AuthHeader: "x-api-key",
				}},
			},
		},
		{
			name: "invalid auth prefix with crlf",
			cfg: GatewayConfig{
				SandboxID:    "sb-1",
				Revision:     rev,
				SessionToken: domain.NewSecret("tok-123"),
				Secrets:      store,
				Routes: []UpstreamRoute{{
					Kind:       "llm",
					Name:       "anthropic",
					TargetURL:  "https://api.anthropic.com",
					SecretRef:  validRoute.SecretRef,
					AuthHeader: "Authorization",
					AuthPrefix: "Bearer\r\nX-Evil: 1",
				}},
			},
		},
		{
			name: "duplicate route",
			cfg: GatewayConfig{
				SandboxID:    "sb-1",
				Revision:     rev,
				SessionToken: domain.NewSecret("tok-123"),
				Secrets:      store,
				Routes:       []UpstreamRoute{validRoute, validRoute},
			},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := NewGateway(tc.cfg)
			if err == nil {
				t.Fatalf("expected error for %s, got nil", tc.name)
			}
			var appErr *domain.AppError
			if !errors.As(err, &appErr) {
				t.Fatalf("expected *domain.AppError, got %T (%v)", err, err)
			}
		})
	}
}

func TestGatewayAuthAndRedaction(t *testing.T) {
	var upstreamHits atomic.Int32
	upstream := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		upstreamHits.Add(1)
		w.WriteHeader(http.StatusOK)
	}))
	defer upstream.Close()

	_, port := tlsUpstreamHostPort(t, upstream)
	rev := mustPinRevision(t, "default", 0, policy.Rule{
		ID: "allow-anthropic", Action: policy.ActionAllow, Host: "api.anthropic.com", Port: port,
	})
	store := secretstest.NewFakeStore()
	sink := &spyEventSink{}
	sessionSecret := "sess-secret-token-xyz"

	gw, err := NewGateway(GatewayConfig{
		SandboxID:    "sb-1",
		Revision:     rev,
		SessionToken: domain.NewSecret(sessionSecret),
		Secrets:      store,
		Routes: []UpstreamRoute{{
			Kind:       "llm",
			Name:       "anthropic",
			TargetURL:  "https://api.anthropic.com:" + strings.Split(upstream.Listener.Addr().String(), ":")[1],
			SecretRef:  secrets.SecretRef{SandboxID: "sb-1", Name: "anthropic_key", Scope: "llm"},
			AuthHeader: "x-api-key",
		}},
	},
		WithGatewaySafeDialer(newTestGatewayDialer("sb-1", rev, "api.anthropic.com", upstream)),
		WithGatewayEventSink(sink),
		WithUpstreamTLSConfig(testUpstreamTLSConfig(upstream)),
	)
	if err != nil {
		t.Fatalf("NewGateway: %v", err)
	}

	cases := []struct {
		name   string
		header string
		token  string
	}{
		{name: "missing token", token: ""},
		{name: "wrong token", header: "X-Beetle-Gateway-Token", token: "wrong-token"},
		{name: "other sandbox token in provider header", header: "x-api-key", token: "other-sandbox-token"},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodPost, "/llm/anthropic/v1/messages", nil)
			if tc.token != "" {
				req.Header.Set(tc.header, tc.token)
			}
			rec := httptest.NewRecorder()
			gw.ServeHTTP(rec, req)

			if rec.Code != http.StatusUnauthorized {
				t.Fatalf("status = %d, want 401", rec.Code)
			}
			if upstreamHits.Load() != 0 {
				t.Fatalf("upstreamHits = %d, want 0", upstreamHits.Load())
			}
		})
	}

	events := sink.snapshot()
	if len(events) != len(cases) {
		t.Fatalf("events = %d, want %d", len(events), len(cases))
	}
	for _, ev := range events {
		if ev.Kind != "gateway_auth_failed" {
			t.Fatalf("event kind = %q, want gateway_auth_failed", ev.Kind)
		}
	}
	assertNoSecretInEvents(t, events, sessionSecret, "wrong-token", "other-sandbox-token")
}

func TestGatewayCredentialInjectionAndFailClosed(t *testing.T) {
	var upstreamHits atomic.Int32
	var gotLLMKey, gotGatewayHeader, gotMCPAuth string
	upstream := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		upstreamHits.Add(1)
		gotGatewayHeader = r.Header.Get("X-Beetle-Gateway-Token")
		if strings.HasPrefix(r.URL.Path, "/v1/") {
			gotLLMKey = r.Header.Get("x-api-key")
		}
		if strings.HasPrefix(r.URL.Path, "/mcp/") {
			gotMCPAuth = r.Header.Get("Authorization")
		}
		// Simulate an upstream that echoes auth headers; Gateway must never expose them back.
		w.Header().Set("x-api-key", "should-be-stripped")
		w.Header().Set("X-Upstream-Path", r.URL.Path)
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"ok":true}`))
	}))
	defer upstream.Close()

	_, port := tlsUpstreamHostPort(t, upstream)
	portStr := strings.Split(upstream.Listener.Addr().String(), ":")[1]
	rev := mustPinRevision(t, "default", 0,
		policy.Rule{ID: "allow-llm", Action: policy.ActionAllow, Host: "api.anthropic.com", Port: port},
		policy.Rule{ID: "allow-mcp", Action: policy.ActionAllow, Host: "mcp.github.com", Port: port},
	)

	store := secretstest.NewFakeStore()
	llmRef := secrets.SecretRef{SandboxID: "sb-1", Name: "anthropic_key", Scope: "llm"}
	mcpRef := secrets.SecretRef{SandboxID: "sb-1", Name: "github_mcp", Scope: "mcp"}
	llmSecret := "sk-ant-host-only-999"
	mcpSecret := "ghp_host_only_123"
	if err := store.Set(context.Background(), llmRef, domain.NewSecret(llmSecret)); err != nil {
		t.Fatalf("store.Set llm: %v", err)
	}
	if err := store.Set(context.Background(), mcpRef, domain.NewSecret(mcpSecret)); err != nil {
		t.Fatalf("store.Set mcp: %v", err)
	}

	sink := &spyEventSink{}
	sessionToken := "sess-tok-abc"
	gw, err := NewGateway(GatewayConfig{
		SandboxID:    "sb-1",
		Revision:     rev,
		SessionToken: domain.NewSecret(sessionToken),
		Secrets:      store,
		Routes: []UpstreamRoute{
			{
				Kind:       "llm",
				Name:       "anthropic",
				TargetURL:  "https://api.anthropic.com:" + portStr,
				SecretRef:  llmRef,
				AuthHeader: "x-api-key",
			},
			{
				Kind:       "mcp",
				Name:       "github",
				TargetURL:  "https://mcp.github.com:" + portStr + "/mcp",
				SecretRef:  mcpRef,
				AuthHeader: "Authorization",
				AuthPrefix: "Bearer ",
			},
		},
	},
		WithGatewaySafeDialer(newTestGatewayDialer("sb-1", rev, "api.anthropic.com", upstream)),
		WithGatewayEventSink(sink),
		WithUpstreamTLSConfig(testUpstreamTLSConfig(upstream)),
	)
	if err != nil {
		t.Fatalf("NewGateway: %v", err)
	}

	// 1. Authorized LLM request: strips forged x-api-key and gateway token, injects real secret.
	req := httptest.NewRequest(http.MethodPost, "/llm/anthropic/v1/messages", strings.NewReader(`{}`))
	req.Header.Set("X-Beetle-Gateway-Token", sessionToken)
	req.Header.Set("x-api-key", "guest-spoof")
	rec := httptest.NewRecorder()
	gw.ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("llm status = %d, want 200 (body=%s)", rec.Code, rec.Body.String())
	}
	if gotLLMKey != llmSecret {
		t.Fatalf("upstream x-api-key = %q, want %q", gotLLMKey, llmSecret)
	}
	if gotGatewayHeader != "" {
		t.Fatalf("upstream X-Beetle-Gateway-Token = %q, want empty", gotGatewayHeader)
	}
	if rec.Header().Get("x-api-key") != "" {
		t.Fatalf("response leaked x-api-key header: %q", rec.Header().Get("x-api-key"))
	}
	if strings.Contains(rec.Body.String(), llmSecret) {
		t.Fatalf("response body leaked secret")
	}

	// 2. Authorized MCP request: joins base path /mcp + /sse and injects Bearer token.
	mcpReq := httptest.NewRequest(http.MethodGet, "/mcp/github/sse", nil)
	mcpReq.Header.Set("X-Beetle-Gateway-Token", sessionToken)
	mcpReq.Header.Set("Authorization", "Bearer guest-spoof")
	mcpRec := httptest.NewRecorder()
	gw.ServeHTTP(mcpRec, mcpReq)

	if mcpRec.Code != http.StatusOK {
		t.Fatalf("mcp status = %d, want 200", mcpRec.Code)
	}
	if gotMCPAuth != "Bearer "+mcpSecret {
		t.Fatalf("upstream Authorization = %q, want %q", gotMCPAuth, "Bearer "+mcpSecret)
	}
	if mcpRec.Header().Get("X-Upstream-Path") != "/mcp/sse" {
		t.Fatalf("upstream path = %q, want /mcp/sse", mcpRec.Header().Get("X-Upstream-Path"))
	}

	// 3. Revoke LLM secret -> immediate 403 Forbidden, zero upstream hits.
	hitsBeforeRevoke := upstreamHits.Load()
	if err := store.Delete(context.Background(), llmRef); err != nil {
		t.Fatalf("store.Delete: %v", err)
	}
	revokedReq := httptest.NewRequest(http.MethodPost, "/llm/anthropic/v1/messages", nil)
	revokedReq.Header.Set("X-Beetle-Gateway-Token", sessionToken)
	revokedRec := httptest.NewRecorder()
	gw.ServeHTTP(revokedRec, revokedReq)

	if revokedRec.Code != http.StatusForbidden {
		t.Fatalf("revoked secret status = %d, want 403", revokedRec.Code)
	}
	if upstreamHits.Load() != hitsBeforeRevoke {
		t.Fatalf("upstream hit after secret revocation")
	}

	// 4. Lock Keychain -> immediate 503 Service Unavailable, zero upstream hits.
	store.SetLocked(true)
	lockedReq := httptest.NewRequest(http.MethodGet, "/mcp/github/sse", nil)
	lockedReq.Header.Set("X-Beetle-Gateway-Token", sessionToken)
	lockedRec := httptest.NewRecorder()
	gw.ServeHTTP(lockedRec, lockedReq)

	if lockedRec.Code != http.StatusServiceUnavailable {
		t.Fatalf("locked keychain status = %d, want 503", lockedRec.Code)
	}
	if upstreamHits.Load() != hitsBeforeRevoke {
		t.Fatalf("upstream hit while keychain locked")
	}

	assertNoSecretInEvents(t, sink.snapshot(), sessionToken, llmSecret, mcpSecret)
}

func TestGatewayRoutingTraversalRedirectSSRFAndRateLimit(t *testing.T) {
	var upstreamHits atomic.Int32
	upstream := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		upstreamHits.Add(1)
		w.Header().Set("Location", "https://169.254.169.254/steal")
		w.WriteHeader(http.StatusFound)
	}))
	defer upstream.Close()

	_, port := tlsUpstreamHostPort(t, upstream)
	portStr := strings.Split(upstream.Listener.Addr().String(), ":")[1]
	rev := mustPinRevision(t, "default", 1,
		policy.Rule{ID: "allow-llm", Action: policy.ActionAllow, Host: "api.anthropic.com", Port: port},
	)

	store := secretstest.NewFakeStore()
	llmRef := secrets.SecretRef{SandboxID: "sb-1", Name: "anthropic_key", Scope: "llm"}
	_ = store.Set(context.Background(), llmRef, domain.NewSecret("sk-test"))

	now := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	limiter := NewTokenBucket(1, WithClock(func() time.Time { return now }), WithBurst(8))

	var resolvePrivate atomic.Bool
	resolver := &spyResolver{
		fn: func(_ context.Context, _ string, _ string) ([]netip.Addr, error) {
			if resolvePrivate.Load() {
				return []netip.Addr{netip.MustParseAddr("169.254.169.254")}, nil
			}
			return []netip.Addr{netip.MustParseAddr("93.184.216.34")}, nil
		},
	}
	rawDial := func(ctx context.Context, network, _ string) (net.Conn, error) {
		var d net.Dialer
		return d.DialContext(ctx, network, net.JoinHostPort("127.0.0.1", portStr))
	}
	dialer := NewSafeDialer("sb-1", rev, WithResolver(resolver), WithRawDial(rawDial))

	sessionToken := "sess-tok-2"
	gw, err := NewGateway(GatewayConfig{
		SandboxID:    "sb-1",
		Revision:     rev,
		SessionToken: domain.NewSecret(sessionToken),
		Secrets:      store,
		Routes: []UpstreamRoute{{
			Kind:       "llm",
			Name:       "anthropic",
			TargetURL:  "https://api.anthropic.com:" + portStr,
			SecretRef:  llmRef,
			AuthHeader: "x-api-key",
		}},
	},
		WithGatewaySafeDialer(dialer),
		WithGatewayRateLimiter(limiter),
		WithUpstreamTLSConfig(testUpstreamTLSConfig(upstream)),
	)
	if err != nil {
		t.Fatalf("NewGateway: %v", err)
	}

	table := []struct {
		name       string
		rawTarget  string
		wantStatus int
	}{
		{name: "unknown llm route", rawTarget: "/llm/unknown/v1", wantStatus: http.StatusNotFound},
		{name: "unknown mcp route", rawTarget: "/mcp/other/sse", wantStatus: http.StatusNotFound},
		{name: "traversal dotdot", rawTarget: "/llm/anthropic/../../admin", wantStatus: http.StatusBadRequest},
		{name: "traversal percent encoded", rawTarget: "/llm/anthropic/%2e%2e/admin", wantStatus: http.StatusBadRequest},
		{name: "traversal mixed case encoded", rawTarget: "/llm/anthropic/%2E%2e/admin", wantStatus: http.StatusBadRequest},
		{name: "backslash path", rawTarget: "/llm/anthropic/foo%5Cbar", wantStatus: http.StatusBadRequest},
	}

	for _, tc := range table {
		t.Run(tc.name, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodGet, "http://gateway.local"+tc.rawTarget, nil)
			req.Header.Set("X-Beetle-Gateway-Token", sessionToken)
			rec := httptest.NewRecorder()
			gw.ServeHTTP(rec, req)
			if rec.Code != tc.wantStatus {
				t.Fatalf("%s: status = %d, want %d", tc.name, rec.Code, tc.wantStatus)
			}
		})
	}

	// Upstream 302 redirect to metadata IP must be returned as 302 and NOT followed.
	redirectReq := httptest.NewRequest(http.MethodPost, "/llm/anthropic/v1/messages", nil)
	redirectReq.Header.Set("X-Beetle-Gateway-Token", sessionToken)
	redirectRec := httptest.NewRecorder()
	gw.ServeHTTP(redirectRec, redirectReq)
	if redirectRec.Code != http.StatusFound {
		t.Fatalf("redirect status = %d, want 302", redirectRec.Code)
	}
	if upstreamHits.Load() != 1 {
		t.Fatalf("upstreamHits = %d, want 1", upstreamHits.Load())
	}

	// SSRF: DNS resolves to 169.254.169.254 -> 403 Forbidden (use fresh connection by narrowing or closing idle).
	resolvePrivate.Store(true)
	gw.transport.CloseIdleConnections()
	ssrfReq := httptest.NewRequest(http.MethodPost, "/llm/anthropic/v1/messages", nil)
	ssrfReq.Header.Set("X-Beetle-Gateway-Token", sessionToken)
	ssrfRec := httptest.NewRecorder()
	gw.ServeHTTP(ssrfRec, ssrfReq)
	if ssrfRec.Code != http.StatusForbidden {
		t.Fatalf("ssrf status = %d, want 403", ssrfRec.Code)
	}

	// Rate limit: burst was 2 (consumed by redirectReq + ssrfReq) -> next request gets 429 + Retry-After.
	limitedReq := httptest.NewRequest(http.MethodPost, "/llm/anthropic/v1/messages", nil)
	limitedReq.Header.Set("X-Beetle-Gateway-Token", sessionToken)
	limitedRec := httptest.NewRecorder()
	gw.ServeHTTP(limitedRec, limitedReq)
	if limitedRec.Code != http.StatusTooManyRequests {
		t.Fatalf("rate limit status = %d, want 429", limitedRec.Code)
	}
	if limitedRec.Header().Get("Retry-After") == "" {
		t.Fatalf("expected Retry-After header on 429")
	}
}

func TestGatewaySSEStreamingFlush(t *testing.T) {
	chunk2Gate := make(chan struct{})
	upstream := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		flusher, ok := w.(http.Flusher)
		if !ok {
			t.Fatal("upstream ResponseWriter does not implement Flusher")
		}
		_, _ = io.WriteString(w, "data: chunk-1\n\n")
		flusher.Flush()

		<-chunk2Gate
		_, _ = io.WriteString(w, "data: chunk-2\n\n")
		flusher.Flush()
	}))
	defer upstream.Close()

	_, port := tlsUpstreamHostPort(t, upstream)
	portStr := strings.Split(upstream.Listener.Addr().String(), ":")[1]
	rev := mustPinRevision(t, "default", 0, policy.Rule{
		ID: "allow-mcp", Action: policy.ActionAllow, Host: "mcp.github.com", Port: port,
	})
	store := secretstest.NewFakeStore()
	mcpRef := secrets.SecretRef{SandboxID: "sb-1", Name: "gh", Scope: "mcp"}
	_ = store.Set(context.Background(), mcpRef, domain.NewSecret("tok"))

	sessionToken := "sess-sse"
	gw, err := NewGateway(GatewayConfig{
		SandboxID:    "sb-1",
		Revision:     rev,
		SessionToken: domain.NewSecret(sessionToken),
		Secrets:      store,
		Routes: []UpstreamRoute{{
			Kind:       "mcp",
			Name:       "github",
			TargetURL:  "https://mcp.github.com:" + portStr,
			SecretRef:  mcpRef,
			AuthHeader: "Authorization",
			AuthPrefix: "Bearer ",
		}},
	},
		WithGatewaySafeDialer(newTestGatewayDialer("sb-1", rev, "mcp.github.com", upstream)),
		WithUpstreamTLSConfig(testUpstreamTLSConfig(upstream)),
	)
	if err != nil {
		t.Fatalf("NewGateway: %v", err)
	}

	gwServer := httptest.NewServer(gw)
	defer gwServer.Close()

	req, err := http.NewRequest(http.MethodGet, gwServer.URL+"/mcp/github/sse", nil)
	if err != nil {
		t.Fatalf("NewRequest: %v", err)
	}
	req.Header.Set("X-Beetle-Gateway-Token", sessionToken)

	resp, err := gwServer.Client().Do(req)
	if err != nil {
		t.Fatalf("Do SSE request: %v", err)
	}
	defer resp.Body.Close()

	reader := bufio.NewReader(resp.Body)
	line1, err := reader.ReadString('\n')
	if err != nil {
		t.Fatalf("read chunk 1 before closing gate: %v", err)
	}
	if strings.TrimSpace(line1) != "data: chunk-1" {
		t.Fatalf("chunk 1 = %q, want 'data: chunk-1'", line1)
	}

	// Only release chunk 2 after proving chunk 1 was flushed incrementally.
	close(chunk2Gate)
	rest, err := io.ReadAll(reader)
	if err != nil {
		t.Fatalf("read rest: %v", err)
	}
	if !strings.Contains(string(rest), "data: chunk-2") {
		t.Fatalf("expected chunk 2, got %q", string(rest))
	}
}

func TestSocketControllerUnixSocketsLifecycle(t *testing.T) {
	httpUpstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = io.WriteString(w, "forward-ok")
	}))
	defer httpUpstream.Close()

	tlsUpstream := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = io.WriteString(w, "gateway-ok")
	}))
	defer tlsUpstream.Close()

	_, httpPort := tlsUpstreamHostPort(t, httpUpstream)
	_, tlsPort := tlsUpstreamHostPort(t, tlsUpstream)
	httpPortStr := strings.Split(httpUpstream.Listener.Addr().String(), ":")[1]
	tlsPortStr := strings.Split(tlsUpstream.Listener.Addr().String(), ":")[1]

	rev := mustPinRevision(t, "default", 0,
		policy.Rule{ID: "allow-forward", Action: policy.ActionAllow, Host: "service.example", Port: httpPort},
		policy.Rule{ID: "allow-llm", Action: policy.ActionAllow, Host: "api.anthropic.com", Port: tlsPort},
	)

	store := secretstest.NewFakeStore()
	llmRef := secrets.SecretRef{SandboxID: "sb-sock", Name: "anthropic_key", Scope: "llm"}
	_ = store.Set(context.Background(), llmRef, domain.NewSecret("sk-sock"))

	resolver := &spyResolver{
		fn: func(_ context.Context, _ string, _ string) ([]netip.Addr, error) {
			return []netip.Addr{netip.MustParseAddr("93.184.216.34")}, nil
		},
	}
	rawDial := func(ctx context.Context, network, addr string) (net.Conn, error) {
		_, p, _ := net.SplitHostPort(addr)
		targetPort := httpPortStr
		if p == tlsPortStr {
			targetPort = tlsPortStr
		}
		var d net.Dialer
		return d.DialContext(ctx, network, net.JoinHostPort("127.0.0.1", targetPort))
	}

	ctrl := NewSocketController(
		WithControllerSecrets(store),
		WithControllerSafeDialerOptions(WithResolver(resolver), WithRawDial(rawDial)),
		WithControllerUpstreamTLSConfig(testUpstreamTLSConfig(tlsUpstream)),
	)

	// macOS Unix socket paths are limited to 104 bytes; t.TempDir() includes the
	// full test name and exceeds that limit.
	tmpDir, err := os.MkdirTemp("", "bb-sock-*")
	if err != nil {
		t.Fatalf("MkdirTemp: %v", err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(tmpDir) })
	proxySock := filepath.Join(tmpDir, "proxy.sock")
	gatewaySock := filepath.Join(tmpDir, "gateway.sock")
	nonSocketFile := filepath.Join(tmpDir, "regular.txt")
	if err := os.WriteFile(nonSocketFile, []byte("keep-me"), 0o600); err != nil {
		t.Fatalf("write regular file: %v", err)
	}

	sessionToken := "sess-unix-1"
	cfg := StartConfig{
		SandboxID:           "sb-sock",
		Revision:            rev,
		GatewaySessionToken: domain.NewSecret(sessionToken),
		ProxySocketPath:     proxySock,
		GatewaySocketPath:   gatewaySock,
		Routes: []UpstreamRoute{{
			Kind:       "llm",
			Name:       "anthropic",
			TargetURL:  "https://api.anthropic.com:" + tlsPortStr,
			SecretRef:  llmRef,
			AuthHeader: "x-api-key",
		}},
	}

	// Refuses non-socket regular file without deleting it.
	badCfg := cfg
	badCfg.ProxySocketPath = nonSocketFile
	if _, err := ctrl.Start(context.Background(), badCfg); err == nil {
		t.Fatal("expected Start to refuse overwriting non-socket file")
	}
	if _, err := os.Stat(nonSocketFile); err != nil {
		t.Fatalf("regular file should still exist: %v", err)
	}

	handle, err := ctrl.Start(context.Background(), cfg)
	if err != nil {
		t.Fatalf("Start: %v", err)
	}
	if handle.SandboxID != "sb-sock" || handle.ProxySocketPath != proxySock || handle.GatewaySocketPath != gatewaySock {
		t.Fatalf("unexpected handle: %+v", handle)
	}

	// Duplicate sandbox ID must be refused.
	if _, err := ctrl.Start(context.Background(), cfg); err == nil {
		t.Fatal("expected duplicate Start to fail")
	}

	// Both sockets must have 0600 permissions.
	for _, p := range []string{proxySock, gatewaySock} {
		info, statErr := os.Stat(p)
		if statErr != nil {
			t.Fatalf("stat %s: %v", p, statErr)
		}
		if info.Mode().Perm() != 0o600 {
			t.Fatalf("socket %s mode = %o, want 0600", p, info.Mode().Perm())
		}
	}

	unixClient := func(sockPath string, asProxy bool) *http.Client {
		transport := &http.Transport{
			DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
				var d net.Dialer
				return d.DialContext(ctx, "unix", sockPath)
			},
		}
		if asProxy {
			proxyURL, _ := url.Parse("http://proxy.unix")
			transport.Proxy = http.ProxyURL(proxyURL)
		}
		return &http.Client{Transport: transport}
	}

	// Forward proxy request over proxy.sock.
	fwdResp, err := unixClient(proxySock, true).Get("http://service.example:" + httpPortStr + "/ok")
	if err != nil {
		t.Fatalf("forward proxy over unix socket: %v", err)
	}
	_ = fwdResp.Body.Close()
	if fwdResp.StatusCode != http.StatusOK {
		t.Fatalf("forward status = %d, want 200", fwdResp.StatusCode)
	}

	// Gateway request over gateway.sock.
	gwReq, _ := http.NewRequest(http.MethodPost, "http://gateway.unix/llm/anthropic/v1/messages", nil)
	gwReq.Header.Set("X-Beetle-Gateway-Token", sessionToken)
	gwResp, err := unixClient(gatewaySock, false).Do(gwReq)
	if err != nil {
		t.Fatalf("gateway over unix socket: %v", err)
	}
	_ = gwResp.Body.Close()
	if gwResp.StatusCode != http.StatusOK {
		t.Fatalf("gateway status = %d, want 200", gwResp.StatusCode)
	}

	status, err := ctrl.Status(context.Background(), "sb-sock")
	if err != nil {
		t.Fatalf("Status: %v", err)
	}
	if !status.Running || status.AllowedCount != 2 || status.DeniedCount != 0 || status.Revision != rev.Hash {
		t.Fatalf("unexpected status before narrow: %+v", status)
	}

	// Invalid NarrowPolicy host must be rejected.
	if err := ctrl.NarrowPolicy(context.Background(), "sb-sock", []string{""}); err == nil {
		t.Fatal("expected NarrowPolicy with empty host to fail")
	}

	// NarrowPolicy blocking both hosts must immediately return 403 on both sockets.
	if err := ctrl.NarrowPolicy(context.Background(), "sb-sock", []string{"service.example", "api.anthropic.com"}); err != nil {
		t.Fatalf("NarrowPolicy: %v", err)
	}

	fwdDenied, err := unixClient(proxySock, true).Get("http://service.example:" + httpPortStr + "/ok")
	if err != nil {
		t.Fatalf("narrowed forward request: %v", err)
	}
	_ = fwdDenied.Body.Close()
	if fwdDenied.StatusCode != http.StatusForbidden {
		t.Fatalf("narrowed forward status = %d, want 403", fwdDenied.StatusCode)
	}

	gwDeniedReq, _ := http.NewRequest(http.MethodPost, "http://gateway.unix/llm/anthropic/v1/messages", nil)
	gwDeniedReq.Header.Set("X-Beetle-Gateway-Token", sessionToken)
	gwDenied, err := unixClient(gatewaySock, false).Do(gwDeniedReq)
	if err != nil {
		t.Fatalf("narrowed gateway request: %v", err)
	}
	_ = gwDenied.Body.Close()
	if gwDenied.StatusCode != http.StatusForbidden {
		t.Fatalf("narrowed gateway status = %d, want 403", gwDenied.StatusCode)
	}

	statusAfter, err := ctrl.Status(context.Background(), "sb-sock")
	if err != nil {
		t.Fatalf("Status after narrow: %v", err)
	}
	if statusAfter.DeniedCount != 2 || statusAfter.Revision == rev.Hash {
		t.Fatalf("unexpected status after narrow: %+v", statusAfter)
	}

	// Stop is idempotent and removes socket files.
	if err := ctrl.Stop(context.Background(), "sb-sock"); err != nil {
		t.Fatalf("Stop: %v", err)
	}
	if err := ctrl.Stop(context.Background(), "sb-sock"); err != nil {
		t.Fatalf("second Stop: %v", err)
	}
	for _, p := range []string{proxySock, gatewaySock} {
		if _, err := os.Stat(p); !os.IsNotExist(err) {
			t.Fatalf("expected socket %s to be removed, stat err=%v", p, err)
		}
	}
	stoppedStatus, err := ctrl.Status(context.Background(), "sb-sock")
	if err != nil {
		t.Fatalf("Status after stop: %v", err)
	}
	if stoppedStatus.Running {
		t.Fatalf("expected Running=false after Stop, got %+v", stoppedStatus)
	}
}

func TestSafeDialerZonedIPv6SSRFBlocked(t *testing.T) {
	rev := mustPinRevision(t, "default", 0, policy.Rule{
		ID:     "allow-all-host",
		Action: policy.ActionAllow,
		Host:   "zoned.example.com",
		Port:   443,
	})

	zonedAddrs := []string{
		"64:ff9b::169.254.169.254%en0",
		"2002:7f00:0001::1%en0",
		"fec0::1%en0",
	}

	for _, rawAddr := range zonedAddrs {
		t.Run("resolved_"+rawAddr, func(t *testing.T) {
			parsed := netip.MustParseAddr(rawAddr)
			resolver := &spyResolver{
				fn: func(_ context.Context, _, _ string) ([]netip.Addr, error) {
					return []netip.Addr{parsed}, nil
				},
			}
			dialer := NewSafeDialer("sb-1", rev, WithResolver(resolver), WithRawDial(func(context.Context, string, string) (net.Conn, error) {
				t.Fatal("rawDial must not be called for zoned IPv6")
				return nil, nil
			}))
			_, decision, err := dialer.DialPolicy(context.Background(), rev, "tcp", "zoned.example.com:443")
			if err == nil {
				t.Fatalf("expected SSRF error for %s", rawAddr)
			}
			if decision.Reason != policy.ReasonSSRFBlocked {
				t.Fatalf("reason = %q, want %q", decision.Reason, policy.ReasonSSRFBlocked)
			}
		})

		t.Run("literal_"+rawAddr, func(t *testing.T) {
			litRev := policy.PolicyRevision{
				Hash:        "rev-lit",
				ProfileName: "lit",
				Version:     1,
				Rules: []policy.Rule{{
					ID:     "allow-lit",
					Action: policy.ActionAllow,
					Host:   "*",
					Port:   443,
				}},
			}
			dialer := NewSafeDialer("sb-1", litRev, WithRawDial(func(context.Context, string, string) (net.Conn, error) {
				t.Fatal("rawDial must not be called for literal zoned IPv6")
				return nil, nil
			}))
			_, decision, err := dialer.DialPolicy(context.Background(), litRev, "tcp", net.JoinHostPort(rawAddr, "443"))
			if err == nil {
				t.Fatalf("expected SSRF error for literal %s", rawAddr)
			}
			if decision.Reason != policy.ReasonSSRFBlocked {
				t.Fatalf("reason = %q, want %q", decision.Reason, policy.ReasonSSRFBlocked)
			}
		})
	}
}

func TestGatewayResponseSecretScrubbingQueryAndRateLimitOrder(t *testing.T) {
	var gotPath, gotQuery string
	upstream := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath = r.URL.Path
		gotQuery = r.URL.RawQuery
		w.Header().Set("X-Unfiltered", "sk-reflect-999")
		w.WriteHeader(http.StatusEarlyHints)
		w.Header().Del("X-Unfiltered")
		w.Header().Set("WWW-Authenticate", `Bearer error="invalid", token="sk-reflect-999"`)
		w.Header().Set("X-Debug", "sk-reflect-999")
		w.Header().Set("X-Token-Echo", "sess-reflect-token")
		w.Header().Set("Authorization", "Bearer leaked")
		w.Header().Set("Proxy-Authorization", "Basic leaked")
		w.Header().Set("X-Safe", "keep-me")
		w.WriteHeader(http.StatusOK)
		_, _ = io.WriteString(w, "answer: sk-reflect-")
		w.(http.Flusher).Flush()
		_, _ = io.WriteString(w, "999 / sess-reflect-token")
	}))
	defer upstream.Close()

	_, port := tlsUpstreamHostPort(t, upstream)
	portStr := strings.Split(upstream.Listener.Addr().String(), ":")[1]
	rev := mustPinRevision(t, "default", 0, policy.Rule{
		ID: "allow-mcp", Action: policy.ActionAllow, Host: "mcp.github.com", Port: port,
	})

	store := secretstest.NewFakeStore()
	ref := secrets.SecretRef{SandboxID: "sb-1", Name: "gh", Scope: "mcp"}
	_ = store.Set(context.Background(), ref, domain.NewSecret("sk-reflect-999"))

	now := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	limiter := NewTokenBucket(1, WithClock(func() time.Time { return now }), WithBurst(1))
	sink := &spyEventSink{}

	gw, err := NewGateway(GatewayConfig{
		SandboxID:    "sb-1",
		Revision:     rev,
		SessionToken: domain.NewSecret("sess-reflect-token"),
		Secrets:      store,
		Routes: []UpstreamRoute{{
			Kind:       "mcp",
			Name:       "github",
			TargetURL:  "https://mcp.github.com:" + portStr + "/mcp?api=2",
			SecretRef:  ref,
			AuthHeader: "Authorization",
			AuthPrefix: "Bearer ",
		}},
	},
		WithGatewaySafeDialer(newTestGatewayDialer("sb-1", rev, "mcp.github.com", upstream)),
		WithGatewayRateLimiter(limiter),
		WithGatewayEventSink(sink),
		WithUpstreamTLSConfig(testUpstreamTLSConfig(upstream)),
	)
	if err != nil {
		t.Fatalf("NewGateway: %v", err)
	}

	req := httptest.NewRequest(http.MethodGet, "/mcp/github?foo=bar", nil)
	req.Header.Set("Authorization", "Bearer sess-reflect-token")
	rec := httptest.NewRecorder()
	gw.ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", rec.Code)
	}
	if gotPath != "/mcp" {
		t.Fatalf("upstream path = %q, want /mcp (no spurious trailing slash)", gotPath)
	}
	if gotQuery != "api=2&foo=bar" {
		t.Fatalf("upstream query = %q, want api=2&foo=bar", gotQuery)
	}
	for _, stripped := range []string{"X-Unfiltered", "WWW-Authenticate", "X-Debug", "X-Token-Echo", "Authorization", "Proxy-Authorization"} {
		if val := rec.Header().Get(stripped); val != "" {
			t.Fatalf("header %s was not stripped", stripped)
		}
	}
	if rec.Header().Get("X-Safe") != "keep-me" {
		t.Fatalf("X-Safe = %q, want keep-me", rec.Header().Get("X-Safe"))
	}
	if rec.Body.String() != "answer: [REDACTED] / [REDACTED]" {
		t.Fatal("gateway did not scrub credentials from the response body")
	}

	// Rate limit must trigger BEFORE auth/event emission on subsequent unauthenticated spam.
	eventsBefore := len(sink.snapshot())
	spamReq := httptest.NewRequest(http.MethodGet, "/mcp/github", nil)
	spamRec := httptest.NewRecorder()
	gw.ServeHTTP(spamRec, spamReq)
	if spamRec.Code != http.StatusTooManyRequests {
		t.Fatalf("spam status = %d, want 429", spamRec.Code)
	}
	eventsAfter := sink.snapshot()
	if len(eventsAfter) != eventsBefore+1 || eventsAfter[len(eventsAfter)-1].Kind != "egress_rate_limited" {
		t.Fatalf("expected single egress_rate_limited event, got %+v", eventsAfter[eventsBefore:])
	}
}

func TestForwardProxyConnectPipelinedHalfCloseAndStopClosesTunnel(t *testing.T) {
	echoLn, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen echo: %v", err)
	}
	defer echoLn.Close()

	_, echoPortStr, _ := net.SplitHostPort(echoLn.Addr().String())
	echoPort, _ := net.LookupPort("tcp", echoPortStr)

	go func() {
		for {
			conn, acceptErr := echoLn.Accept()
			if acceptErr != nil {
				return
			}
			go func(c net.Conn) {
				defer c.Close()
				data, _ := io.ReadAll(c) // waits for client CloseWrite EOF
				_, _ = c.Write(data)
			}(conn)
		}
	}()

	rev := mustPinRevision(t, "default", 0, policy.Rule{
		ID: "allow-echo", Action: policy.ActionAllow, Host: "echo.example", Port: echoPort,
	})
	resolver := &spyResolver{
		fn: func(_ context.Context, _, _ string) ([]netip.Addr, error) {
			return []netip.Addr{netip.MustParseAddr("93.184.216.34")}, nil
		},
	}
	rawDial := func(ctx context.Context, network, _ string) (net.Conn, error) {
		var d net.Dialer
		return d.DialContext(ctx, network, echoLn.Addr().String())
	}

	tmpDir, err := os.MkdirTemp("", "bb-tun-*")
	if err != nil {
		t.Fatalf("MkdirTemp: %v", err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(tmpDir) })

	proxySock := filepath.Join(tmpDir, "proxy.sock")
	ctrl := NewSocketController(WithControllerSafeDialerOptions(WithResolver(resolver), WithRawDial(rawDial)))
	if _, err := ctrl.Start(context.Background(), StartConfig{
		SandboxID:       "sb-tun",
		Revision:        rev,
		ProxySocketPath: proxySock,
	}); err != nil {
		t.Fatalf("Start: %v", err)
	}

	// 1. Pipelined CONNECT + payload, wait for 200, then CloseWrite must not deadlock.
	conn, err := net.Dial("unix", proxySock)
	if err != nil {
		t.Fatalf("dial unix: %v", err)
	}
	unixConn := conn.(*net.UnixConn)
	_, err = io.WriteString(unixConn, "CONNECT echo.example:"+echoPortStr+" HTTP/1.1\r\nHost: echo.example:"+echoPortStr+"\r\n\r\npipelined-payload")
	if err != nil {
		t.Fatalf("write pipelined connect: %v", err)
	}
	connReader := bufio.NewReader(unixConn)
	respLine, err := connReader.ReadString('\n')
	if err != nil || !strings.Contains(respLine, "200 Connection Established") {
		_ = unixConn.Close()
		t.Fatalf("connect status = %q, err = %v", respLine, err)
	}
	// Consume blank line ending HTTP response headers.
	if _, err := connReader.ReadString('\n'); err != nil {
		_ = unixConn.Close()
		t.Fatalf("read header terminator: %v", err)
	}
	if err := unixConn.CloseWrite(); err != nil {
		_ = unixConn.Close()
		t.Fatalf("CloseWrite: %v", err)
	}
	echoBytes, err := io.ReadAll(connReader)
	_ = unixConn.Close()
	if err != nil {
		t.Fatalf("ReadAll pipelined: %v", err)
	}
	if string(echoBytes) != "pipelined-payload" {
		t.Fatalf("pipelined echo = %q, want %q", string(echoBytes), "pipelined-payload")
	}

	// 2. Open an idle CONNECT tunnel and verify Stop terminates it promptly.
	idleConn, err := net.Dial("unix", proxySock)
	if err != nil {
		t.Fatalf("dial idle tunnel: %v", err)
	}
	defer idleConn.Close()
	_, _ = io.WriteString(idleConn, "CONNECT echo.example:"+echoPortStr+" HTTP/1.1\r\nHost: echo.example:"+echoPortStr+"\r\n\r\n")
	reader := bufio.NewReader(idleConn)
	statusLine, err := reader.ReadString('\n')
	if err != nil || !strings.Contains(statusLine, "200") {
		t.Fatalf("connect statusLine = %q, err = %v", statusLine, err)
	}

	stopDone := make(chan error, 1)
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		stopDone <- ctrl.Stop(ctx, "sb-tun")
	}()
	select {
	case stopErr := <-stopDone:
		if stopErr != nil {
			t.Fatalf("Stop with active tunnel: %v", stopErr)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("Stop hung on active CONNECT tunnel")
	}
}

func TestSocketControllerConcurrentStartDuplicatePathsAndNarrowCollision(t *testing.T) {
	rev := mustPinRevision(t, "default", 0,
		policy.Rule{ID: "narrow-2-0", Action: policy.ActionBlock, Host: "preexisting.example", Port: 0},
		policy.Rule{ID: "allow-llm", Action: policy.ActionAllow, Host: "api.anthropic.com", Port: 443},
	)
	store := secretstest.NewFakeStore()
	llmRef := secrets.SecretRef{SandboxID: "sb-conc", Name: "anthropic_key", Scope: "llm"}
	_ = store.Set(context.Background(), llmRef, domain.NewSecret("sk-conc"))

	ctrl := NewSocketController(WithControllerSecrets(store))

	tmpDir, err := os.MkdirTemp("", "bb-conc-*")
	if err != nil {
		t.Fatalf("MkdirTemp: %v", err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(tmpDir) })

	// Identical ProxySocketPath and GatewaySocketPath must be rejected.
	sameSock := filepath.Join(tmpDir, "same.sock")
	if _, err := ctrl.Start(context.Background(), StartConfig{
		SandboxID:           "sb-same",
		Revision:            rev,
		ProxySocketPath:     sameSock,
		GatewaySocketPath:   sameSock,
		GatewaySessionToken: domain.NewSecret("tok"),
		Routes: []UpstreamRoute{{
			Kind: "llm", Name: "anthropic", TargetURL: "https://api.anthropic.com",
			SecretRef: llmRef, AuthHeader: "x-api-key",
		}},
	}); err == nil {
		t.Fatal("expected identical proxy/gateway socket paths to be rejected")
	}

	// Concurrent Start calls for the same SandboxID: exactly one succeeds.
	proxySock := filepath.Join(tmpDir, "proxy.sock")
	gatewaySock := filepath.Join(tmpDir, "gateway.sock")
	cfg := StartConfig{
		SandboxID:           "sb-conc",
		Revision:            rev,
		ProxySocketPath:     proxySock,
		GatewaySocketPath:   gatewaySock,
		GatewaySessionToken: domain.NewSecret("tok"),
		Routes: []UpstreamRoute{{
			Kind: "llm", Name: "anthropic", TargetURL: "https://api.anthropic.com",
			SecretRef: llmRef, AuthHeader: "x-api-key",
		}},
	}

	var wg sync.WaitGroup
	var successes atomic.Int32
	for i := 0; i < 6; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if _, startErr := ctrl.Start(context.Background(), cfg); startErr == nil {
				successes.Add(1)
			}
		}()
	}
	wg.Wait()
	if successes.Load() != 1 {
		t.Fatalf("concurrent Start successes = %d, want 1", successes.Load())
	}
	defer func() { _ = ctrl.Stop(context.Background(), "sb-conc") }()

	// Concurrent NarrowPolicy calls (including pre-existing narrow-2-0 rule ID) must keep
	// ForwardProxy and Gateway revisions synchronized without rule-ID collisions.
	var narrowWg sync.WaitGroup
	hosts := []string{"a.example", "b.example", "c.example", "d.example"}
	for _, h := range hosts {
		narrowWg.Add(1)
		go func(host string) {
			defer narrowWg.Done()
			if narrowErr := ctrl.NarrowPolicy(context.Background(), "sb-conc", []string{host}); narrowErr != nil {
				t.Errorf("NarrowPolicy(%s): %v", host, narrowErr)
			}
		}(h)
	}
	narrowWg.Wait()

	ctrl.mu.RLock()
	entry := ctrl.sandboxes["sb-conc"]
	ctrl.mu.RUnlock()
	if entry.forwardProxy.Revision().Hash != entry.gateway.Revision().Hash {
		t.Fatalf("revision mismatch: forward=%s gateway=%s",
			entry.forwardProxy.Revision().Hash, entry.gateway.Revision().Hash)
	}
}

// newHeaderTestGateway proxies /mcp/github to upstream with a fixed credential and session token.
func newHeaderTestGateway(t *testing.T, upstream *httptest.Server, secret string) *Gateway {
	t.Helper()
	_, port := tlsUpstreamHostPort(t, upstream)
	_, portText, _ := net.SplitHostPort(upstream.Listener.Addr().String())
	rev := mustPinRevision(t, "default", 0, policy.Rule{
		ID: "allow-mcp", Action: policy.ActionAllow, Host: "mcp.github.com", Port: port,
	})
	store := secretstest.NewFakeStore()
	ref := secrets.SecretRef{SandboxID: "sb-1", Name: "gh", Scope: "mcp"}
	if err := store.Set(context.Background(), ref, domain.NewSecret(secret)); err != nil {
		t.Fatalf("Set: %v", err)
	}
	gateway, err := NewGateway(GatewayConfig{
		SandboxID: "sb-1", Revision: rev, SessionToken: domain.NewSecret("sess-header-token"), Secrets: store,
		Routes: []UpstreamRoute{{
			Kind: "mcp", Name: "github", TargetURL: "https://mcp.github.com:" + portText,
			SecretRef: ref, AuthHeader: "Authorization", AuthPrefix: "Bearer ",
		}},
	},
		WithGatewaySafeDialer(newTestGatewayDialer("sb-1", rev, "mcp.github.com", upstream)),
		WithUpstreamTLSConfig(testUpstreamTLSConfig(upstream)),
	)
	if err != nil {
		t.Fatalf("NewGateway: %v", err)
	}
	return gateway
}

func TestGatewayRejectsAnyNonIdentityContentEncoding(t *testing.T) {
	cases := []struct {
		name      string
		encodings []string
		want      int
	}{
		{name: "identity then gzip headers", encodings: []string{"identity", "gzip"}, want: http.StatusBadGateway},
		{name: "empty then gzip headers", encodings: []string{"", "gzip"}, want: http.StatusBadGateway},
		{name: "comma separated tokens", encodings: []string{"identity, gzip"}, want: http.StatusBadGateway},
		{name: "repeated identity in any case", encodings: []string{"Identity", " identity , IDENTITY"}, want: http.StatusOK},
	}
	for _, testCase := range cases {
		t.Run(testCase.name, func(t *testing.T) {
			upstream := httptest.NewTLSServer(http.HandlerFunc(func(writer http.ResponseWriter, _ *http.Request) {
				writer.Header()["Content-Encoding"] = testCase.encodings
				_, _ = io.WriteString(writer, "body")
			}))
			defer upstream.Close()
			request := httptest.NewRequest(http.MethodGet, "/mcp/github", nil)
			request.Header.Set("Authorization", "Bearer sess-header-token")
			recorder := httptest.NewRecorder()

			newHeaderTestGateway(t, upstream, "sk-encoding-999").ServeHTTP(recorder, request)

			if recorder.Code != testCase.want {
				t.Fatalf("status = %d, want %d", recorder.Code, testCase.want)
			}
		})
	}
}

func TestGatewayInjectsGeminiAndFactoryCredentialsAndRedactsResponses(t *testing.T) {
	const sessionToken = "sess-gemini-factory"
	const geminiSecret = "gemini-real-secret-001"
	const rotatedGeminiSecret = "gemini-rotated-secret-002"
	const factorySecret = "factory-real-secret-003"
	var mu sync.Mutex
	var geminiAuthHeaders, rotatedGeminiAuthHeaders, factoryAuthHeaders []string
	var geminiPath, factoryPath, factoryGatewayToken string
	upstream := httptest.NewTLSServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		mu.Lock()
		switch request.URL.Path {
		case "/v1beta/models":
			geminiPath = request.URL.Path
			geminiAuthHeaders = []string{
				request.Header.Get("x-goog-api-key"), request.Header.Get("Authorization"),
				request.Header.Get("X-Beetle-Gateway-Token"),
			}
			if request.Header.Get("x-goog-api-key") == rotatedGeminiSecret {
				rotatedGeminiAuthHeaders = slices.Clone(geminiAuthHeaders)
			}
			writer.Header().Set("X-Gemini-Auth", request.Header.Get("x-goog-api-key"))
		case "/v1/chat":
			factoryPath = request.URL.Path
			factoryAuthHeaders = []string{
				request.Header.Get("Authorization"), request.Header.Get("x-goog-api-key"),
				request.Header.Get("X-Beetle-Gateway-Token"),
			}
			factoryGatewayToken = request.Header.Get("X-Beetle-Gateway-Token")
			writer.Header().Set("X-Factory-Auth", request.Header.Get("Authorization"))
		default:
			mu.Unlock()
			http.NotFound(writer, request)
			return
		}
		mu.Unlock()
		writer.Header().Set("X-Echo-Token", sessionToken)
		writer.Header().Set("X-Safe", "keep-me")
		_, _ = io.WriteString(writer, "body:"+request.Header.Get("x-goog-api-key")+
			"|"+request.Header.Get("Authorization")+"|"+sessionToken)
	}))
	defer upstream.Close()

	_, portText, _ := net.SplitHostPort(upstream.Listener.Addr().String())
	rev := mustPinRevision(t, "default", 0)
	store := secretstest.NewFakeStore()
	geminiRef := secrets.SecretRef{Scope: secrets.CredentialScope, Name: "gemini-work", Provider: "gemini"}
	factoryRef := secrets.SecretRef{Scope: secrets.CredentialScope, Name: "factory-work", Provider: "factory"}
	if err := store.Set(context.Background(), geminiRef, domain.NewSecret(geminiSecret)); err != nil {
		t.Fatal(err)
	}
	if err := store.Set(context.Background(), factoryRef, domain.NewSecret(factorySecret)); err != nil {
		t.Fatal(err)
	}
	gateway, err := NewGateway(GatewayConfig{
		SandboxID: "sb-1", Revision: rev, SessionToken: domain.NewSecret(sessionToken), Secrets: store,
		Routes: []UpstreamRoute{
			{
				Kind: "llm", Name: "gemini", TargetURL: "https://generativelanguage.googleapis.com:" + portText,
				SecretRef: geminiRef, AuthHeader: "x-goog-api-key",
			},
			{
				Kind: "llm", Name: "factory", TargetURL: "https://api.factory.ai:" + portText,
				SecretRef: factoryRef, AuthHeader: "Authorization", AuthPrefix: "Bearer ",
			},
		},
	},
		WithGatewaySafeDialer(newTestGatewayDialer("sb-1", rev, "generativelanguage.googleapis.com", upstream)),
		WithUpstreamTLSConfig(testUpstreamTLSConfig(upstream)),
	)
	if err != nil {
		t.Fatalf("NewGateway: %v", err)
	}

	geminiRequest := httptest.NewRequest(http.MethodGet, "/llm/gemini/v1beta/models", nil)
	geminiRequest.Header.Set("x-goog-api-key", sessionToken)
	geminiRequest.Header.Set("Authorization", "Bearer guest-spoof")
	geminiResponse := httptest.NewRecorder()
	gateway.ServeHTTP(geminiResponse, geminiRequest)

	if geminiResponse.Code != http.StatusOK {
		t.Fatalf("gemini status = %d, want 200 (body=%s)", geminiResponse.Code, geminiResponse.Body.String())
	}
	mu.Lock()
	if geminiPath != "/v1beta/models" ||
		len(geminiAuthHeaders) != 3 ||
		geminiAuthHeaders[0] != geminiSecret ||
		geminiAuthHeaders[1] != "" ||
		geminiAuthHeaders[2] != "" {
		t.Fatalf("gemini upstream request: path=%q auth=%q", geminiPath, geminiAuthHeaders)
	}
	mu.Unlock()
	if geminiResponse.Body.String() != "body:[REDACTED]||[REDACTED]" {
		t.Fatalf("gemini response body = %q", geminiResponse.Body.String())
	}
	for headerName, values := range geminiResponse.Header() {
		joined := strings.Join(values, "\n")
		if strings.Contains(joined, geminiSecret) || strings.Contains(joined, sessionToken) {
			t.Fatalf("gemini response header %s leaked credentials", headerName)
		}
	}
	if geminiResponse.Header().Get("X-Gemini-Auth") != "" || geminiResponse.Header().Get("X-Echo-Token") != "" {
		t.Fatal("gemini echoed auth headers were not stripped")
	}
	if geminiResponse.Header().Get("X-Safe") != "keep-me" {
		t.Fatal("gemini unrelated response header was lost")
	}

	if err := store.Set(context.Background(), geminiRef, domain.NewSecret(rotatedGeminiSecret)); err != nil {
		t.Fatal(err)
	}
	rotatedRequest := httptest.NewRequest(http.MethodGet, "/llm/gemini/v1beta/models", nil)
	rotatedRequest.Header.Set("x-goog-api-key", sessionToken)
	rotatedResponse := httptest.NewRecorder()
	gateway.ServeHTTP(rotatedResponse, rotatedRequest)
	mu.Lock()
	if rotatedResponse.Code != http.StatusOK || len(rotatedGeminiAuthHeaders) != 3 || rotatedGeminiAuthHeaders[0] != rotatedGeminiSecret {
		t.Fatalf("rotated gemini request status=%d auth=%q", rotatedResponse.Code, rotatedGeminiAuthHeaders)
	}
	mu.Unlock()
	if strings.Contains(rotatedResponse.Body.String(), rotatedGeminiSecret) ||
		rotatedResponse.Body.String() != "body:[REDACTED]||[REDACTED]" {
		t.Fatalf("rotated gemini response body = %q", rotatedResponse.Body.String())
	}

	factoryRequest := httptest.NewRequest(http.MethodPost, "/llm/factory/v1/chat", nil)
	factoryRequest.Header.Set("Authorization", "Bearer "+sessionToken)
	factoryResponse := httptest.NewRecorder()
	gateway.ServeHTTP(factoryResponse, factoryRequest)

	if factoryResponse.Code != http.StatusOK {
		t.Fatalf("factory status = %d, want 200 (body=%s)", factoryResponse.Code, factoryResponse.Body.String())
	}
	mu.Lock()
	if factoryPath != "/v1/chat" || len(factoryAuthHeaders) != 3 ||
		factoryAuthHeaders[0] != "Bearer "+factorySecret ||
		factoryAuthHeaders[1] != "" || factoryGatewayToken != "" {
		t.Fatalf("factory upstream request: path=%q auth=%q gateway=%q", factoryPath, factoryAuthHeaders, factoryGatewayToken)
	}
	mu.Unlock()
	if factoryResponse.Body.String() != "body:|Bearer [REDACTED]|[REDACTED]" {
		t.Fatalf("factory response body = %q", factoryResponse.Body.String())
	}
	for headerName, values := range factoryResponse.Header() {
		joined := strings.Join(values, "\n")
		if strings.Contains(joined, factorySecret) || strings.Contains(joined, sessionToken) {
			t.Fatalf("factory response header %s leaked credentials", headerName)
		}
	}
	if factoryResponse.Header().Get("X-Factory-Auth") != "" || factoryResponse.Header().Get("X-Echo-Token") != "" {
		t.Fatal("factory echoed auth headers were not stripped")
	}
	if factoryResponse.Header().Get("X-Safe") != "keep-me" {
		t.Fatal("factory unrelated response header was lost")
	}

	wrongToken := httptest.NewRequest(http.MethodGet, "/llm/gemini/v1beta/models", nil)
	wrongToken.Header.Set("x-goog-api-key", "wrong-session-token")
	wrongResponse := httptest.NewRecorder()
	gateway.ServeHTTP(wrongResponse, wrongToken)
	if wrongResponse.Code != http.StatusUnauthorized {
		t.Fatalf("gemini wrong token status = %d, want 401", wrongResponse.Code)
	}
}

func TestGatewayStripsHeaderNamesEchoingCredentialsInAnyCase(t *testing.T) {
	upstream := httptest.NewTLSServer(http.HandlerFunc(func(writer http.ResponseWriter, _ *http.Request) {
		// net/http canonicalizes header names, so the echo arrives in another case.
		writer.Header().Set("X-sk-name-999", "reflected")
		writer.Header().Set("X-sess-header-token", "reflected")
		writer.Header().Set("X-Safe", "keep-me")
	}))
	defer upstream.Close()
	request := httptest.NewRequest(http.MethodGet, "/mcp/github", nil)
	request.Header.Set("Authorization", "Bearer sess-header-token")
	recorder := httptest.NewRecorder()

	newHeaderTestGateway(t, upstream, "sk-name-999").ServeHTTP(recorder, request)

	for name := range recorder.Header() {
		lower := strings.ToLower(name)
		if strings.Contains(lower, "sk-name-999") || strings.Contains(lower, "sess-header-token") {
			t.Fatal("a response header name still echoes a credential")
		}
	}
	if recorder.Header().Get("X-Safe") != "keep-me" {
		t.Fatalf("status = %d, unrelated header was lost", recorder.Code)
	}
}
