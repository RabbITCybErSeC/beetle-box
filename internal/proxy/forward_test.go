package proxy

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/RabbITCybErSeC/beetle-box/internal/domain"
	"github.com/RabbITCybErSeC/beetle-box/internal/policy"
	"github.com/RabbITCybErSeC/beetle-box/internal/state"
)

type spyResolver struct {
	mu      sync.Mutex
	lookups []string
	fn      func(ctx context.Context, network, host string) ([]netip.Addr, error)
}

func (resolver *spyResolver) LookupNetIP(ctx context.Context, network, host string) ([]netip.Addr, error) {
	resolver.mu.Lock()
	resolver.lookups = append(resolver.lookups, host)
	resolver.mu.Unlock()
	return resolver.fn(ctx, network, host)
}

func (resolver *spyResolver) count() int {
	resolver.mu.Lock()
	defer resolver.mu.Unlock()
	return len(resolver.lookups)
}

type spyEventSink struct {
	mu     sync.Mutex
	events []state.Event
}

func (sink *spyEventSink) Append(_ context.Context, ev state.Event) error {
	sink.mu.Lock()
	defer sink.mu.Unlock()
	sink.events = append(sink.events, ev)
	return nil
}

func (sink *spyEventSink) Tail(_ context.Context, _ string, _ int) ([]state.Event, error) {
	sink.mu.Lock()
	defer sink.mu.Unlock()
	out := make([]state.Event, len(sink.events))
	copy(out, sink.events)
	return out, nil
}

func (sink *spyEventSink) Subscribe(_ context.Context, _ string) (<-chan state.Event, error) {
	ch := make(chan state.Event)
	close(ch)
	return ch, nil
}

func (sink *spyEventSink) snapshot() []state.Event {
	sink.mu.Lock()
	defer sink.mu.Unlock()
	out := make([]state.Event, len(sink.events))
	copy(out, sink.events)
	return out
}

func mustPinRevision(t *testing.T, name string, ratePerMin int, rules ...policy.Rule) policy.PolicyRevision {
	t.Helper()
	rev, err := policy.PinRevision(policy.Profile{
		Name:            name,
		RateLimitPerMin: ratePerMin,
		Rules:           rules,
	}, 1, time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC))
	if err != nil {
		t.Fatalf("PinRevision(%q): %v", name, err)
	}
	return rev
}

func TestSafeDialerDNSRebindingAndDirectIPDialing(t *testing.T) {
	rev := mustPinRevision(t, "default", 0, policy.Rule{
		ID:     "allow-api",
		Action: policy.ActionAllow,
		Host:   "api.example.com",
		Port:   443,
	})

	var lookupSeq atomic.Int32
	resolver := &spyResolver{
		fn: func(_ context.Context, _ string, _ string) ([]netip.Addr, error) {
			if lookupSeq.Add(1) == 1 {
				return []netip.Addr{netip.MustParseAddr("93.184.216.34")}, nil
			}
			return []netip.Addr{netip.MustParseAddr("127.0.0.1")}, nil
		},
	}

	var dialedAddrs []string
	rawDial := func(_ context.Context, _ string, address string) (net.Conn, error) {
		dialedAddrs = append(dialedAddrs, address)
		serverConn, clientConn := net.Pipe()
		_ = serverConn.Close()
		return clientConn, nil
	}

	dialer := NewSafeDialer("sb-1", rev, WithResolver(resolver), WithRawDial(rawDial))

	// Lookup 1: public IP succeeds and dials IP literal directly, never hostname.
	conn, decision, err := dialer.DialPolicy(context.Background(), rev, "tcp", "api.example.com:443")
	if err != nil {
		t.Fatalf("lookup 1 DialPolicy unexpected error: %v", err)
	}
	_ = conn.Close()
	if !decision.Allowed || decision.Reason != policy.ReasonMatchedAllow {
		t.Fatalf("lookup 1 decision = %+v, want allowed/matched_allow", decision)
	}
	if len(dialedAddrs) != 1 || dialedAddrs[0] != "93.184.216.34:443" {
		t.Fatalf("dialed addresses = %v, want [93.184.216.34:443]", dialedAddrs)
	}

	// Lookup 2: DNS rebinds to loopback -> fails closed with ReasonSSRFBlocked without dialing.
	_, rebindDecision, err := dialer.DialPolicy(context.Background(), rev, "tcp", "api.example.com:443")
	if err == nil {
		t.Fatal("lookup 2 expected SSRF error, got nil")
	}
	var deniedErr *DialDeniedError
	if !errors.As(err, &deniedErr) {
		t.Fatalf("lookup 2 expected *DialDeniedError, got %T (%v)", err, err)
	}
	if rebindDecision.Reason != policy.ReasonSSRFBlocked || deniedErr.Decision.Reason != policy.ReasonSSRFBlocked {
		t.Fatalf("lookup 2 reason = %q, want %q", rebindDecision.Reason, policy.ReasonSSRFBlocked)
	}
	if len(dialedAddrs) != 1 {
		t.Fatalf("expected no dial on rebind, got dialedAddrs=%v", dialedAddrs)
	}
}

func TestSafeDialerSSRFAndPreDNSRejection(t *testing.T) {
	rev := mustPinRevision(t, "strict", 0, policy.Rule{
		ID:     "allow-dual",
		Action: policy.ActionAllow,
		Host:   "dual.example.com",
		Port:   443,
	}, policy.Rule{
		ID:     "allow-anthropic",
		Action: policy.ActionAllow,
		Host:   "api.anthropic.com",
		Port:   443,
	})

	cases := []struct {
		name           string
		target         string
		resolved       []netip.Addr
		wantReason     policy.DecisionReason
		wantDNSLookups int
	}{
		{
			name:   "mixed public and RFC1918 fails closed",
			target: "dual.example.com:443",
			resolved: []netip.Addr{
				netip.MustParseAddr("93.184.216.34"),
				netip.MustParseAddr("10.0.0.5"),
			},
			wantReason:     policy.ReasonSSRFBlocked,
			wantDNSLookups: 1,
		},
		{
			name:   "mixed public and IPv6 loopback fails closed",
			target: "dual.example.com:443",
			resolved: []netip.Addr{
				netip.MustParseAddr("93.184.216.34"),
				netip.MustParseAddr("::1"),
			},
			wantReason:     policy.ReasonSSRFBlocked,
			wantDNSLookups: 1,
		},
		{
			name:   "mixed public and IPv6 ULA fails closed",
			target: "dual.example.com:443",
			resolved: []netip.Addr{
				netip.MustParseAddr("93.184.216.34"),
				netip.MustParseAddr("fc00::1"),
			},
			wantReason:     policy.ReasonSSRFBlocked,
			wantDNSLookups: 1,
		},
		{
			name:   "mixed public and IPv6 link-local fails closed",
			target: "dual.example.com:443",
			resolved: []netip.Addr{
				netip.MustParseAddr("93.184.216.34"),
				netip.MustParseAddr("fe80::1"),
			},
			wantReason:     policy.ReasonSSRFBlocked,
			wantDNSLookups: 1,
		},
		{
			name:   "mixed public and CGNAT fails closed",
			target: "dual.example.com:443",
			resolved: []netip.Addr{
				netip.MustParseAddr("93.184.216.34"),
				netip.MustParseAddr("100.64.0.1"),
			},
			wantReason:     policy.ReasonSSRFBlocked,
			wantDNSLookups: 1,
		},
		{
			name:   "mixed public and 192.168 private fails closed",
			target: "dual.example.com:443",
			resolved: []netip.Addr{
				netip.MustParseAddr("93.184.216.34"),
				netip.MustParseAddr("192.168.1.1"),
			},
			wantReason:     policy.ReasonSSRFBlocked,
			wantDNSLookups: 1,
		},
		{
			name:   "IPv4-mapped IPv6 loopback fails closed",
			target: "dual.example.com:443",
			resolved: []netip.Addr{
				netip.MustParseAddr("::ffff:127.0.0.1"),
			},
			wantReason:     policy.ReasonSSRFBlocked,
			wantDNSLookups: 1,
		},
		{
			name:           "literal metadata IP fails without DNS",
			target:         "169.254.169.254:80",
			wantReason:     policy.ReasonSSRFBlocked,
			wantDNSLookups: 0,
		},
		{
			name:           "literal IPv6 loopback fails without DNS",
			target:         "[::1]:443",
			wantReason:     policy.ReasonSSRFBlocked,
			wantDNSLookups: 0,
		},
		{
			name:           "literal public IP fails without DNS",
			target:         "93.184.216.34:443",
			wantReason:     policy.ReasonNoMatchingAllow,
			wantDNSLookups: 0,
		},
		{
			name:           "denied host triggers zero DNS lookups",
			target:         "exfil.evil.example:443",
			wantReason:     policy.ReasonNoMatchingAllow,
			wantDNSLookups: 0,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			resolver := &spyResolver{
				fn: func(_ context.Context, _ string, _ string) ([]netip.Addr, error) {
					return tc.resolved, nil
				},
			}
			dialCalled := false
			rawDial := func(_ context.Context, _ string, _ string) (net.Conn, error) {
				dialCalled = true
				return nil, errors.New("should not dial")
			}

			dialer := NewSafeDialer("sb-1", rev, WithResolver(resolver), WithRawDial(rawDial))
			_, decision, err := dialer.DialPolicy(context.Background(), rev, "tcp", tc.target)
			if err == nil {
				t.Fatalf("expected denial error, got nil")
			}
			var deniedErr *DialDeniedError
			if !errors.As(err, &deniedErr) {
				t.Fatalf("expected *DialDeniedError, got %T (%v)", err, err)
			}
			if decision.Reason != tc.wantReason {
				t.Fatalf("decision reason = %q, want %q", decision.Reason, tc.wantReason)
			}
			if resolver.count() != tc.wantDNSLookups {
				t.Fatalf("DNS lookups = %d, want %d", resolver.count(), tc.wantDNSLookups)
			}
			if dialCalled {
				t.Fatal("rawDial was called on denied target")
			}
		})
	}
}

func TestSafeDialerFallbackAcrossPublicIPs(t *testing.T) {
	rev := mustPinRevision(t, "multi", 0, policy.Rule{
		ID:     "allow-multi",
		Action: policy.ActionAllow,
		Host:   "multi.example.com",
		Port:   443,
	})
	resolver := &spyResolver{
		fn: func(_ context.Context, _ string, _ string) ([]netip.Addr, error) {
			return []netip.Addr{
				netip.MustParseAddr("93.184.216.34"),
				netip.MustParseAddr("93.184.216.35"),
			}, nil
		},
	}
	var attempts []string
	rawDial := func(_ context.Context, _ string, address string) (net.Conn, error) {
		attempts = append(attempts, address)
		if len(attempts) == 1 {
			return nil, errors.New("connection refused")
		}
		serverConn, clientConn := net.Pipe()
		_ = serverConn.Close()
		return clientConn, nil
	}

	dialer := NewSafeDialer("sb-1", rev, WithResolver(resolver), WithRawDial(rawDial))
	conn, err := dialer.DialContext(context.Background(), "tcp", "multi.example.com:443")
	if err != nil {
		t.Fatalf("DialContext failed: %v", err)
	}
	_ = conn.Close()
	if len(attempts) != 2 || attempts[0] != "93.184.216.34:443" || attempts[1] != "93.184.216.35:443" {
		t.Fatalf("dial attempts = %v, want both public IPs", attempts)
	}
}

func TestTokenBucketDeterministicAndConcurrent(t *testing.T) {
	t.Run("unlimited when ratePerMin <= 0", func(t *testing.T) {
		for _, rate := range []int{0, -10} {
			bucket := NewTokenBucket(rate)
			for i := 0; i < 100; i++ {
				if !bucket.Allow() {
					t.Fatalf("rate=%d rejected request %d", rate, i)
				}
			}
		}
	})

	t.Run("burst exhaustion, refill, cap, and clock skew", func(t *testing.T) {
		now := time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)
		bucket := NewTokenBucket(60, WithBurst(3), WithClock(func() time.Time { return now }))

		// Consume initial burst of 3 at t=0.
		for i := 0; i < 3; i++ {
			if !bucket.Allow() {
				t.Fatalf("burst request %d at t=0 rejected", i)
			}
		}
		if bucket.Allow() {
			t.Fatal("excess request at t=0 should be rejected")
		}

		// Advance clock by 1 second (60/min = 1/sec) -> 1 token refilled.
		now = now.Add(time.Second)
		if !bucket.Allow() {
			t.Fatal("request at t+1s should be allowed")
		}
		if bucket.Allow() {
			t.Fatal("second request at t+1s should be rejected")
		}

		// Clock going backwards must not grant tokens.
		now = now.Add(-5 * time.Second)
		if bucket.Allow() {
			t.Fatal("request after backwards clock step should be rejected")
		}

		// Advance clock by 10 hours -> tokens must be capped at burst (3).
		now = now.Add(10 * time.Hour)
		for i := 0; i < 3; i++ {
			if !bucket.Allow() {
				t.Fatalf("capped burst request %d rejected", i)
			}
		}
		if bucket.Allow() {
			t.Fatal("4th request should be rejected due to burst cap of 3")
		}
	})

	t.Run("concurrent callers under race detector", func(t *testing.T) {
		bucket := NewTokenBucket(6000, WithBurst(50))
		var wg sync.WaitGroup
		var allowed atomic.Int32
		for g := 0; g < 16; g++ {
			wg.Add(1)
			go func() {
				defer wg.Done()
				for i := 0; i < 20; i++ {
					if bucket.Allow() {
						allowed.Add(1)
					}
				}
			}()
		}
		wg.Wait()
		if allowed.Load() == 0 {
			t.Fatal("expected at least some concurrent requests to be allowed")
		}
	})
}

func TestForwardProxyConnectTunnelAndEvents(t *testing.T) {
	// Start a real local TCP echo server; rawDial redirects public IP 93.184.216.34:443 to it.
	echoListener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen echo: %v", err)
	}
	defer echoListener.Close()

	go func() {
		for {
			conn, acceptErr := echoListener.Accept()
			if acceptErr != nil {
				return
			}
			go func(c net.Conn) {
				defer c.Close()
				_, _ = io.Copy(c, c)
			}(conn)
		}
	}()

	rev := mustPinRevision(t, "connect-prof", 120, policy.Rule{
		ID:     "allow-echo",
		Action: policy.ActionAllow,
		Host:   "allowed.example",
		Port:   443,
	})

	resolver := &spyResolver{
		fn: func(_ context.Context, _ string, _ string) ([]netip.Addr, error) {
			return []netip.Addr{netip.MustParseAddr("93.184.216.34")}, nil
		},
	}
	rawDial := func(ctx context.Context, network, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, network, echoListener.Addr().String())
	}

	sink := &spyEventSink{}
	dialer := NewSafeDialer("sb-connect", rev, WithResolver(resolver), WithRawDial(rawDial))
	proxy := NewForwardProxy("sb-connect", rev, WithSafeDialer(dialer), WithEventSink(sink))

	proxyServer := httptest.NewServer(proxy)
	defer proxyServer.Close()

	conn, err := net.Dial("tcp", strings.TrimPrefix(proxyServer.URL, "http://"))
	if err != nil {
		t.Fatalf("dial proxy: %v", err)
	}
	defer conn.Close()

	_, err = fmt.Fprintf(conn, "CONNECT allowed.example:443 HTTP/1.1\r\nHost: allowed.example:443\r\n\r\n")
	if err != nil {
		t.Fatalf("write CONNECT: %v", err)
	}

	reader := bufio.NewReader(conn)
	resp, err := http.ReadResponse(reader, &http.Request{Method: http.MethodConnect})
	if err != nil {
		t.Fatalf("read CONNECT response: %v", err)
	}
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("CONNECT status = %d, want 200", resp.StatusCode)
	}

	payload := "hello-beetle-tunnel\n"
	if _, err := io.WriteString(conn, payload); err != nil {
		t.Fatalf("write tunnel payload: %v", err)
	}
	line, err := reader.ReadString('\n')
	if err != nil {
		t.Fatalf("read tunnel echo: %v", err)
	}
	if line != payload {
		t.Fatalf("tunnel echoed %q, want %q", line, payload)
	}
	_ = conn.Close()

	allowed, denied, rateLimited := proxy.Stats()
	if allowed != 1 || denied != 0 || rateLimited != 0 {
		t.Fatalf("stats = (%d, %d, %d), want (1, 0, 0)", allowed, denied, rateLimited)
	}

	events := sink.snapshot()
	if len(events) != 1 {
		t.Fatalf("events len = %d, want 1", len(events))
	}
	if events[0].Kind != "egress_allowed" || events[0].Fields["revision"] != string(rev.Hash) {
		t.Fatalf("unexpected event: %+v", events[0])
	}
}

func TestForwardProxyPlainHTTPNoRedirectAndHeaderStripping(t *testing.T) {
	var seenHeaders http.Header
	upstream := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, req *http.Request) {
		seenHeaders = req.Header.Clone()
		if req.URL.Path == "/redirect" {
			writer.Header().Set("Location", "http://169.254.169.254/latest/meta-data/")
			writer.WriteHeader(http.StatusFound)
			return
		}
		writer.Header().Set("Connection", "X-Upstream-Hop")
		writer.Header().Set("X-Upstream-Hop", "drop-me")
		writer.WriteHeader(http.StatusOK)
		_, _ = writer.Write([]byte("plain-ok"))
	}))
	defer upstream.Close()

	upstreamAddr := strings.TrimPrefix(upstream.URL, "http://")
	_, upstreamPortStr, _ := net.SplitHostPort(upstreamAddr)
	upstreamPort, _ := strconv.Atoi(upstreamPortStr)

	rev := mustPinRevision(t, "http-prof", 120, policy.Rule{
		ID:     "allow-http",
		Action: policy.ActionAllow,
		Host:   "service.example",
		Port:   upstreamPort,
	})

	resolver := &spyResolver{
		fn: func(_ context.Context, _ string, _ string) ([]netip.Addr, error) {
			return []netip.Addr{netip.MustParseAddr("93.184.216.34")}, nil
		},
	}
	rawDial := func(ctx context.Context, network, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, network, upstreamAddr)
	}

	dialer := NewSafeDialer("sb-http", rev, WithResolver(resolver), WithRawDial(rawDial))
	proxy := NewForwardProxy("sb-http", rev, WithSafeDialer(dialer))
	proxyServer := httptest.NewServer(proxy)
	defer proxyServer.Close()

	proxyURL, _ := url.Parse(proxyServer.URL)
	client := &http.Client{
		Transport: &http.Transport{Proxy: http.ProxyURL(proxyURL)},
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}

	// 1. Plain HTTP request strips hop-by-hop headers.
	req, _ := http.NewRequest(http.MethodGet, fmt.Sprintf("http://service.example:%d/ok", upstreamPort), nil)
	req.Header.Set("Proxy-Authorization", "Basic secret")
	req.Header.Set("Proxy-Connection", "keep-alive")
	req.Header.Set("Connection", "X-Custom-Hop")
	req.Header.Set("X-Custom-Hop", "should-be-stripped")
	req.Header.Set("X-Safe-Header", "keep-me")

	resp, err := client.Do(req)
	if err != nil {
		t.Fatalf("plain HTTP request failed: %v", err)
	}
	body, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()

	if resp.StatusCode != http.StatusOK || string(body) != "plain-ok" {
		t.Fatalf("got status=%d body=%q, want 200/plain-ok", resp.StatusCode, string(body))
	}
	if seenHeaders.Get("Proxy-Authorization") != "" || seenHeaders.Get("X-Custom-Hop") != "" || seenHeaders.Get("Proxy-Connection") != "" {
		t.Fatalf("hop-by-hop headers leaked to upstream: %+v", seenHeaders)
	}
	if seenHeaders.Get("X-Safe-Header") != "keep-me" {
		t.Fatalf("end-to-end header lost: %+v", seenHeaders)
	}
	if resp.Header.Get("X-Upstream-Hop") != "" {
		t.Fatalf("upstream hop-by-hop header leaked to client: %+v", resp.Header)
	}

	// 2. Upstream 302 redirect to metadata IP is returned directly without following.
	redirectResp, err := client.Get(fmt.Sprintf("http://service.example:%d/redirect", upstreamPort))
	if err != nil {
		t.Fatalf("redirect probe failed: %v", err)
	}
	_ = redirectResp.Body.Close()
	if redirectResp.StatusCode != http.StatusFound {
		t.Fatalf("redirect status = %d, want 302", redirectResp.StatusCode)
	}
	if redirectResp.Header.Get("Location") != "http://169.254.169.254/latest/meta-data/" {
		t.Fatalf("redirect Location = %q", redirectResp.Header.Get("Location"))
	}
}

func TestForwardProxyDenialsRateLimitAndNarrow(t *testing.T) {
	rev := mustPinRevision(t, "npm-prof", 60,
		policy.Rule{ID: "allow-npm", Action: policy.ActionAllow, Host: "*.npmjs.org", Port: 443},
		policy.Rule{ID: "block-bad-npm", Action: policy.ActionBlock, Host: "bad.npmjs.org", Port: 443},
	)

	resolver := &spyResolver{
		fn: func(_ context.Context, _ string, host string) ([]netip.Addr, error) {
			if host == "ssrf.npmjs.org" {
				return []netip.Addr{netip.MustParseAddr("169.254.169.254")}, nil
			}
			return []netip.Addr{netip.MustParseAddr("93.184.216.34")}, nil
		},
	}

	echoListener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	defer echoListener.Close()
	go func() {
		for {
			c, acceptErr := echoListener.Accept()
			if acceptErr != nil {
				return
			}
			_ = c.Close()
		}
	}()

	rawDial := func(ctx context.Context, network, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, network, echoListener.Addr().String())
	}

	now := time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)
	limiter := NewTokenBucket(60, WithBurst(10), WithClock(func() time.Time { return now }))
	sink := &spyEventSink{}
	dialer := NewSafeDialer("sb-policy", rev, WithResolver(resolver), WithRawDial(rawDial))
	proxy := NewForwardProxy("sb-policy", rev, WithSafeDialer(dialer), WithRateLimiter(limiter), WithEventSink(sink))

	sendConnect := func(target string) *http.Response {
		req := httptest.NewRequest(http.MethodConnect, "http://"+target, nil)
		req.Host = target
		rec := httptest.NewRecorder()
		proxy.ServeHTTP(rec, req)
		return rec.Result()
	}

	// 1. Explicit block vs unmatched allow vs SSRF -> 403 with distinct reasons.
	if resp := sendConnect("bad.npmjs.org:443"); resp.StatusCode != http.StatusForbidden {
		t.Fatalf("bad.npmjs.org status = %d, want 403", resp.StatusCode)
	}
	if resp := sendConnect("unlisted.example:443"); resp.StatusCode != http.StatusForbidden {
		t.Fatalf("unlisted.example status = %d, want 403", resp.StatusCode)
	}
	if resp := sendConnect("ssrf.npmjs.org:443"); resp.StatusCode != http.StatusForbidden {
		t.Fatalf("ssrf.npmjs.org status = %d, want 403", resp.StatusCode)
	}

	// 2. Invalid scheme & malformed target -> 400.
	badSchemeReq := httptest.NewRequest(http.MethodGet, "ftp://registry.npmjs.org/pkg", nil)
	badSchemeRec := httptest.NewRecorder()
	proxy.ServeHTTP(badSchemeRec, badSchemeReq)
	if badSchemeRec.Code != http.StatusBadRequest {
		t.Fatalf("ftp scheme status = %d, want 400", badSchemeRec.Code)
	}

	if resp := sendConnect("no-port.npmjs.org"); resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("malformed CONNECT status = %d, want 400", resp.StatusCode)
	}

	// 3. Live Narrow rejects invalid pattern without mutating revision.
	beforeHash := proxy.Revision().Hash
	if err := proxy.Narrow([]string{"not valid host!"}); err == nil {
		t.Fatal("expected Narrow to reject invalid host pattern")
	}
	if proxy.Revision().Hash != beforeHash {
		t.Fatal("invalid Narrow mutated revision hash")
	}

	// Valid Narrow blocks evil.npmjs.org while keeping registry.npmjs.org allowed.
	if err := proxy.Narrow([]string{"evil.npmjs.org"}); err != nil {
		t.Fatalf("Narrow valid host failed: %v", err)
	}
	if resp := sendConnect("evil.npmjs.org:443"); resp.StatusCode != http.StatusForbidden {
		t.Fatalf("narrowed evil.npmjs.org status = %d, want 403", resp.StatusCode)
	}

	// 4. Exhaust rate limiter -> 429 Too Many Requests with Retry-After.
	for i := 0; i < 10; i++ {
		_ = limiter.Allow()
	}
	rateResp := sendConnect("registry.npmjs.org:443")
	if rateResp.StatusCode != http.StatusTooManyRequests {
		t.Fatalf("rate-limited status = %d, want 429", rateResp.StatusCode)
	}
	if rateResp.Header.Get("Retry-After") == "" {
		t.Fatal("expected Retry-After header on 429 response")
	}

	_, denied, rateLimited := proxy.Stats()
	if denied != 4 || rateLimited != 1 {
		t.Fatalf("stats denied=%d rateLimited=%d, want 4 and 1", denied, rateLimited)
	}

	events := sink.snapshot()
	wantReasons := []string{
		string(policy.ReasonMatchedBlock),
		string(policy.ReasonNoMatchingAllow),
		string(policy.ReasonSSRFBlocked),
		string(policy.ReasonMatchedBlock),
		string(policy.ReasonRateLimited),
	}
	if len(events) != len(wantReasons) {
		t.Fatalf("events len = %d, want %d (%+v)", len(events), len(wantReasons), events)
	}
	for i, want := range wantReasons {
		if got := events[i].Fields["reason"]; got != want {
			t.Fatalf("event[%d] reason = %v, want %q", i, got, want)
		}
	}
	if events[4].Kind != "egress_rate_limited" {
		t.Fatalf("event[4] kind = %q, want egress_rate_limited", events[4].Kind)
	}

	// Verify registry.npmjs.org is still allowed once time advances.
	now = now.Add(time.Second)
	proxyServer := httptest.NewServer(proxy)
	defer proxyServer.Close()
	c, err := net.Dial("tcp", strings.TrimPrefix(proxyServer.URL, "http://"))
	if err != nil {
		t.Fatalf("dial proxy: %v", err)
	}
	defer c.Close()
	_, _ = fmt.Fprintf(c, "CONNECT registry.npmjs.org:443 HTTP/1.1\r\nHost: registry.npmjs.org:443\r\n\r\n")
	resp, err := http.ReadResponse(bufio.NewReader(c), &http.Request{Method: http.MethodConnect})
	if err != nil {
		t.Fatalf("read CONNECT response: %v", err)
	}
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("registry.npmjs.org after Narrow status = %d, want 200", resp.StatusCode)
	}
	var _ domain.RevisionHash = proxy.Revision().Hash
}

func TestProxyEdgeCasesAndDefaults(t *testing.T) {
	rev := mustPinRevision(t, "edge", 60,
		policy.Rule{ID: "allow-ok", Action: policy.ActionAllow, Host: "ok.example", Port: 80},
		policy.Rule{ID: "allow-ssrf", Action: policy.ActionAllow, Host: "ssrf.example", Port: 80},
		policy.Rule{ID: "allow-down", Action: policy.ActionAllow, Host: "down.example", Port: 443},
	)

	// SafeDialer error branches.
	resolver := &spyResolver{
		fn: func(_ context.Context, _ string, host string) ([]netip.Addr, error) {
			switch host {
			case "dnserr.example":
				return nil, errors.New("dns timeout")
			case "empty.example":
				return nil, nil
			case "ssrf.example":
				return []netip.Addr{netip.MustParseAddr("127.0.0.1")}, nil
			default:
				return []netip.Addr{netip.MustParseAddr("93.184.216.34")}, nil
			}
		},
	}
	rawDial := func(_ context.Context, _ string, _ string) (net.Conn, error) {
		return nil, errors.New("dial refused")
	}
	revWithAll := mustPinRevision(t, "edge-all", 60,
		policy.Rule{ID: "allow-dnserr", Action: policy.ActionAllow, Host: "dnserr.example", Port: 443},
		policy.Rule{ID: "allow-empty", Action: policy.ActionAllow, Host: "empty.example", Port: 443},
		policy.Rule{ID: "allow-down", Action: policy.ActionAllow, Host: "down.example", Port: 443},
		policy.Rule{ID: "allow-ok", Action: policy.ActionAllow, Host: "ok.example", Port: 80},
		policy.Rule{ID: "allow-ssrf", Action: policy.ActionAllow, Host: "ssrf.example", Port: 80},
	)
	dialer := NewSafeDialer("sb-edge", revWithAll, WithResolver(resolver), WithEvaluator(policy.NewEngine()), WithRawDial(rawDial))

	for _, bad := range []struct {
		network string
		addr    string
	}{
		{"udp", "ok.example:80"},
		{"tcp", "missing-port"},
		{"tcp", "ok.example:99999"},
		{"tcp", "dnserr.example:443"},
		{"tcp", "empty.example:443"},
		{"tcp", "down.example:443"},
	} {
		if _, _, err := dialer.DialPolicy(context.Background(), revWithAll, bad.network, bad.addr); err == nil {
			t.Fatalf("expected error for (%s, %s)", bad.network, bad.addr)
		}
	}

	deniedErr := &DialDeniedError{Host: "x.example", Port: 443, Decision: policy.Decision{Reason: policy.ReasonMatchedBlock}}
	if !strings.Contains(deniedErr.Error(), "x.example:443") {
		t.Fatalf("unexpected DialDeniedError.Error(): %q", deniedErr.Error())
	}

	// Default ForwardProxy construction and plain-HTTP / CONNECT error branches.
	defaultProxy := NewForwardProxy("sb-default", rev)
	if defaultProxy.Revision().Hash != rev.Hash {
		t.Fatal("defaultProxy revision mismatch")
	}

	now := time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)
	limiter := NewTokenBucket(60, WithBurst(10), WithClock(func() time.Time { return now }))
	proxy := NewForwardProxy("sb-edge", revWithAll, WithSafeDialer(dialer), WithRateLimiter(limiter))

	cases := []struct {
		method string
		target string
		want   int
	}{
		{http.MethodConnect, "down.example:99999", http.StatusBadRequest},
		{http.MethodConnect, "down.example:443", http.StatusBadGateway},
		{http.MethodGet, "http:///no-host", http.StatusBadRequest},
		{http.MethodGet, "http://ok.example:99999/badport", http.StatusBadRequest},
		{http.MethodGet, "http://denied.example/path", http.StatusForbidden},
		{http.MethodGet, "http://ssrf.example/meta", http.StatusForbidden},
		{http.MethodGet, "http://ok.example/unreachable", http.StatusBadGateway},
	}
	for _, tc := range cases {
		req := httptest.NewRequest(tc.method, tc.target, nil)
		if tc.method == http.MethodConnect {
			req.Host = tc.target
		}
		rec := httptest.NewRecorder()
		proxy.ServeHTTP(rec, req)
		if rec.Code != tc.want {
			t.Fatalf("%s %s status = %d, want %d", tc.method, tc.target, rec.Code, tc.want)
		}
	}

	// Exhaust limiter and verify plain HTTP 429.
	for i := 0; i < 10; i++ {
		_ = limiter.Allow()
	}
	rec := httptest.NewRecorder()
	proxy.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "http://ok.example/limited", nil))
	if rec.Code != http.StatusTooManyRequests {
		t.Fatalf("plain HTTP rate limit status = %d, want 429", rec.Code)
	}
}

