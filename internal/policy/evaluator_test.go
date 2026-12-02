package policy

import (
	"errors"
	"net/netip"
	"strings"
	"testing"
	"time"

	"github.com/RabbITCybErSeC/beetle-box/internal/domain"
)

func TestIsBlockedIP(t *testing.T) {
	tests := []struct {
		name    string
		addr    netip.Addr
		blocked bool
	}{
		{name: "invalid addr", addr: netip.Addr{}, blocked: true},
		{name: "ipv4 loopback", addr: netip.MustParseAddr("127.0.0.1"), blocked: true},
		{name: "ipv4 loopback high", addr: netip.MustParseAddr("127.255.255.254"), blocked: true},
		{name: "ipv6 loopback", addr: netip.MustParseAddr("::1"), blocked: true},
		{name: "rfc1918 10/8", addr: netip.MustParseAddr("10.0.0.1"), blocked: true},
		{name: "rfc1918 172.16/12", addr: netip.MustParseAddr("172.16.0.1"), blocked: true},
		{name: "rfc1918 172.31/12", addr: netip.MustParseAddr("172.31.255.254"), blocked: true},
		{name: "rfc1918 192.168/16", addr: netip.MustParseAddr("192.168.1.1"), blocked: true},
		{name: "cgnat start", addr: netip.MustParseAddr("100.64.0.1"), blocked: true},
		{name: "cgnat end", addr: netip.MustParseAddr("100.127.255.254"), blocked: true},
		{name: "aws metadata link-local", addr: netip.MustParseAddr("169.254.169.254"), blocked: true},
		{name: "ipv6 link-local", addr: netip.MustParseAddr("fe80::1"), blocked: true},
		{name: "ipv6 ula fc00", addr: netip.MustParseAddr("fc00::1"), blocked: true},
		{name: "ipv6 ula fd12", addr: netip.MustParseAddr("fd12:3456::1"), blocked: true},
		{name: "ipv4-mapped loopback", addr: netip.MustParseAddr("::ffff:127.0.0.1"), blocked: true},
		{name: "ipv4-mapped metadata", addr: netip.MustParseAddr("::ffff:169.254.169.254"), blocked: true},
		{name: "ipv4-mapped rfc1918", addr: netip.MustParseAddr("::ffff:10.1.2.3"), blocked: true},
		{name: "ipv4 unspecified", addr: netip.MustParseAddr("0.0.0.0"), blocked: true},
		{name: "ipv4 this-network", addr: netip.MustParseAddr("0.1.2.3"), blocked: true},
		{name: "ipv6 unspecified", addr: netip.MustParseAddr("::"), blocked: true},
		{name: "ipv4 multicast", addr: netip.MustParseAddr("224.0.0.1"), blocked: true},
		{name: "ipv6 multicast", addr: netip.MustParseAddr("ff02::1"), blocked: true},
		{name: "ipv4 broadcast", addr: netip.MustParseAddr("255.255.255.255"), blocked: true},
		{name: "oracle cloud metadata 192.0.0.192", addr: netip.MustParseAddr("192.0.0.192"), blocked: true},
		{name: "test-net-1 192.0.2.1", addr: netip.MustParseAddr("192.0.2.1"), blocked: true},
		{name: "benchmarking 198.18.0.1", addr: netip.MustParseAddr("198.18.0.1"), blocked: true},
		{name: "test-net-2 198.51.100.1", addr: netip.MustParseAddr("198.51.100.1"), blocked: true},
		{name: "test-net-3 203.0.113.1", addr: netip.MustParseAddr("203.0.113.1"), blocked: true},
		{name: "reserved 240.0.0.1", addr: netip.MustParseAddr("240.0.0.1"), blocked: true},
		{name: "ipv4-compatible loopback", addr: netip.MustParseAddr("::7f00:1"), blocked: true},
		{name: "ipv4-compatible metadata", addr: netip.MustParseAddr("::a9fe:a9fe"), blocked: true},
		{name: "nat64 metadata", addr: netip.MustParseAddr("64:ff9b::a9fe:a9fe"), blocked: true},
		{name: "nat64 loopback", addr: netip.MustParseAddr("64:ff9b::7f00:1"), blocked: true},
		{name: "nat64 local-use rfc1918", addr: netip.MustParseAddr("64:ff9b:1::10.0.0.1"), blocked: true},
		{name: "6to4 loopback", addr: netip.MustParseAddr("2002:7f00:1::1"), blocked: true},
		{name: "teredo", addr: netip.MustParseAddr("2001::1"), blocked: true},
		{name: "ipv6 discard-only", addr: netip.MustParseAddr("100::1"), blocked: true},
		{name: "ipv6 documentation", addr: netip.MustParseAddr("2001:db8::1"), blocked: true},
		{name: "ipv6 site-local", addr: netip.MustParseAddr("fec0::1"), blocked: true},
		{name: "ipv4-translated loopback", addr: netip.MustParseAddr("::ffff:0:7f00:1"), blocked: true},
		{name: "ipv6 zoned nat64 metadata", addr: netip.MustParseAddr("64:ff9b::169.254.169.254%en0"), blocked: true},
		{name: "ipv6 zoned 6to4 loopback", addr: netip.MustParseAddr("2002:7f00:0001::1%en0"), blocked: true},
		{name: "ipv6 zoned site-local", addr: netip.MustParseAddr("fec0::1%en0"), blocked: true},
		{name: "public ipv4 cloudflare", addr: netip.MustParseAddr("1.1.1.1"), blocked: false},
		{name: "public ipv4 example", addr: netip.MustParseAddr("93.184.216.34"), blocked: false},
		{name: "public ipv4 near cgnat", addr: netip.MustParseAddr("100.63.255.254"), blocked: false},
		{name: "public ipv6", addr: netip.MustParseAddr("2606:4700:4700::1111"), blocked: false},
		{name: "ipv4-mapped public", addr: netip.MustParseAddr("::ffff:93.184.216.34"), blocked: false},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if got := IsBlockedIP(tc.addr); got != tc.blocked {
				t.Fatalf("IsBlockedIP(%v) = %v, want %v", tc.addr, got, tc.blocked)
			}
		})
	}
}

func TestEngineValidate(t *testing.T) {
	engine := NewEngine()

	t.Run("valid profile passes with no errors", func(t *testing.T) {
		profile := Profile{
			Name:            "custom-dev",
			RateLimitPerMin: 60,
			Rules: []Rule{
				{ID: "allow-api", Action: ActionAllow, Host: "api.anthropic.com", Port: 443},
				{ID: "allow-npm", Action: ActionAllow, Host: "*.npmjs.org", Port: 443},
				{ID: "block-evil", Action: ActionBlock, Host: "evil.npmjs.org", Port: 0},
			},
		}
		if errs := engine.Validate(profile); len(errs) != 0 {
			t.Fatalf("expected 0 errors, got %+v", errs)
		}
	})

	t.Run("multi-error profile reports per-entry fields", func(t *testing.T) {
		profile := Profile{
			Name:            "",
			RateLimitPerMin: -5,
			Rules: []Rule{
				{ID: "r0", Action: ActionAllow, Host: "https://example.com/path", Port: 443},
				{ID: "r1", Action: ActionAllow, Host: "api.example.com", Port: 0},
				{ID: "r2", Action: ActionAllow, Host: "*", Port: 443},
			},
		}
		errs := engine.Validate(profile)
		wantFields := []string{"name", "rate_limit_per_min", "rules[0].host", "rules[1].port", "rules[2].host"}
		for _, want := range wantFields {
			if !hasValidationField(errs, want) {
				t.Fatalf("expected validation error for field %q, got %+v", want, errs)
			}
		}
	})

	invalidCases := []struct {
		name      string
		profile   Profile
		wantField string
	}{
		{
			name: "unknown action",
			profile: Profile{
				Name:  "p",
				Rules: []Rule{{ID: "r0", Action: "permit", Host: "api.example.com", Port: 443}},
			},
			wantField: "rules[0].action",
		},
		{
			name: "missing rule id",
			profile: Profile{
				Name:  "p",
				Rules: []Rule{{ID: "", Action: ActionAllow, Host: "api.example.com", Port: 443}},
			},
			wantField: "rules[0].id",
		},
		{
			name: "invalid profile name characters",
			profile: Profile{
				Name:  "bad:name\n",
				Rules: []Rule{{ID: "r0", Action: ActionAllow, Host: "api.example.com", Port: 443}},
			},
			wantField: "name",
		},
		{
			name: "untrimmed rule id rejected",
			profile: Profile{
				Name:  "p",
				Rules: []Rule{{ID: " r0", Action: ActionAllow, Host: "api.example.com", Port: 443}},
			},
			wantField: "rules[0].id",
		},
		{
			name: "rule id with colon and newline rejected",
			profile: Profile{
				Name:  "p",
				Rules: []Rule{{ID: "r2:block:evil.a.com:0\nrule:r3", Action: ActionBlock, Host: "zzz.com", Port: 0}},
			},
			wantField: "rules[0].id",
		},
		{
			name: "duplicate rule id",
			profile: Profile{
				Name: "p",
				Rules: []Rule{
					{ID: "dup", Action: ActionAllow, Host: "a.example.com", Port: 443},
					{ID: "dup", Action: ActionAllow, Host: "b.example.com", Port: 443},
				},
			},
			wantField: "rules[1].id",
		},
		{
			name: "single label host localhost rejected",
			profile: Profile{
				Name:  "p",
				Rules: []Rule{{ID: "r0", Action: ActionAllow, Host: "localhost", Port: 443}},
			},
			wantField: "rules[0].host",
		},
		{
			name: "single label wildcard rejected",
			profile: Profile{
				Name:  "p",
				Rules: []Rule{{ID: "r0", Action: ActionAllow, Host: "*.com", Port: 443}},
			},
			wantField: "rules[0].host",
		},
		{
			name: "mid-label wildcard rejected",
			profile: Profile{
				Name:  "p",
				Rules: []Rule{{ID: "r0", Action: ActionAllow, Host: "foo.*.com", Port: 443}},
			},
			wantField: "rules[0].host",
		},
		{
			name: "host with port rejected",
			profile: Profile{
				Name:  "p",
				Rules: []Rule{{ID: "r0", Action: ActionAllow, Host: "api.example.com:443", Port: 443}},
			},
			wantField: "rules[0].host",
		},
		{
			name: "host with path rejected",
			profile: Profile{
				Name:  "p",
				Rules: []Rule{{ID: "r0", Action: ActionAllow, Host: "api.example.com/v1", Port: 443}},
			},
			wantField: "rules[0].host",
		},
		{
			name: "ip literal host rejected",
			profile: Profile{
				Name:  "p",
				Rules: []Rule{{ID: "r0", Action: ActionAllow, Host: "127.0.0.1", Port: 443}},
			},
			wantField: "rules[0].host",
		},
		{
			name: "port out of range",
			profile: Profile{
				Name:  "p",
				Rules: []Rule{{ID: "r0", Action: ActionBlock, Host: "api.example.com", Port: 70000}},
			},
			wantField: "rules[0].port",
		},
		{
			name: "negative port",
			profile: Profile{
				Name:  "p",
				Rules: []Rule{{ID: "r0", Action: ActionBlock, Host: "api.example.com", Port: -1}},
			},
			wantField: "rules[0].port",
		},
		{
			name: "duplicate identical rule",
			profile: Profile{
				Name: "p",
				Rules: []Rule{
					{ID: "r0", Action: ActionAllow, Host: "api.example.com", Port: 443},
					{ID: "r1", Action: ActionAllow, Host: "API.EXAMPLE.COM.", Port: 443},
				},
			},
			wantField: "rules[1]",
		},
		{
			name: "contradictory same-scope allow and block",
			profile: Profile{
				Name: "p",
				Rules: []Rule{
					{ID: "r0", Action: ActionAllow, Host: "api.example.com", Port: 443},
					{ID: "r1", Action: ActionBlock, Host: "API.EXAMPLE.COM.", Port: 443},
				},
			},
			wantField: "rules[1]",
		},
	}

	for _, tc := range invalidCases {
		t.Run(tc.name, func(t *testing.T) {
			errs := engine.Validate(tc.profile)
			if !hasValidationField(errs, tc.wantField) {
				t.Fatalf("expected error on field %q, got %+v", tc.wantField, errs)
			}
		})
	}
}

func TestEngineEvaluate(t *testing.T) {
	engine := NewEngine()
	publicIP := netip.MustParseAddr("93.184.216.34")

	baseProfile := Profile{
		Name:            "agent-only",
		RateLimitPerMin: 60,
		Rules: []Rule{
			{ID: "allow-anthropic", Action: ActionAllow, Host: "api.anthropic.com", Port: 443},
			{ID: "allow-npm-wildcard", Action: ActionAllow, Host: "*.npmjs.org", Port: 443},
			{ID: "block-evil-npm", Action: ActionBlock, Host: "evil.npmjs.org", Port: 443},
			{ID: "block-all-ports", Action: ActionBlock, Host: "blocked.npmjs.org", Port: 0},
		},
	}
	rev, err := PinRevision(baseProfile, 1, time.Unix(1700000000, 0).UTC())
	if err != nil {
		t.Fatalf("PinRevision failed: %v", err)
	}
	wantSource := "profile:agent-only@" + string(rev.Hash)

	tests := []struct {
		name        string
		req         EgressRequest
		wantAllowed bool
		wantReason  DecisionReason
		wantRule    string
	}{
		{
			name:        "exact allow",
			req:         EgressRequest{Host: "api.anthropic.com", Port: 443, ResolvedIP: publicIP},
			wantAllowed: true,
			wantReason:  ReasonMatchedAllow,
			wantRule:    "allow-anthropic",
		},
		{
			name:        "wildcard allow single subdomain",
			req:         EgressRequest{Host: "registry.npmjs.org", Port: 443, ResolvedIP: publicIP},
			wantAllowed: true,
			wantReason:  ReasonMatchedAllow,
			wantRule:    "allow-npm-wildcard",
		},
		{
			name:        "wildcard allow multi-level subdomain",
			req:         EgressRequest{Host: "a.b.npmjs.org", Port: 443, ResolvedIP: publicIP},
			wantAllowed: true,
			wantReason:  ReasonMatchedAllow,
			wantRule:    "allow-npm-wildcard",
		},
		{
			name:        "wildcard allow case and trailing dot normalized",
			req:         EgressRequest{Host: "REGISTRY.NPMJS.ORG.", Port: 443, ResolvedIP: publicIP},
			wantAllowed: true,
			wantReason:  ReasonMatchedAllow,
			wantRule:    "allow-npm-wildcard",
		},
		{
			name:        "wildcard does not match apex",
			req:         EgressRequest{Host: "npmjs.org", Port: 443, ResolvedIP: publicIP},
			wantAllowed: false,
			wantReason:  ReasonNoMatchingAllow,
		},
		{
			name:        "wildcard does not match suffix spoof",
			req:         EgressRequest{Host: "evilnpmjs.org", Port: 443, ResolvedIP: publicIP},
			wantAllowed: false,
			wantReason:  ReasonNoMatchingAllow,
		},
		{
			name:        "unmatched destination default deny",
			req:         EgressRequest{Host: "example.com", Port: 443, ResolvedIP: publicIP},
			wantAllowed: false,
			wantReason:  ReasonNoMatchingAllow,
		},
		{
			name:        "explicit block overrides wildcard allow",
			req:         EgressRequest{Host: "evil.npmjs.org", Port: 443, ResolvedIP: publicIP},
			wantAllowed: false,
			wantReason:  ReasonMatchedBlock,
			wantRule:    "block-evil-npm",
		},
		{
			name:        "port 0 block rule blocks any port",
			req:         EgressRequest{Host: "blocked.npmjs.org", Port: 443, ResolvedIP: publicIP},
			wantAllowed: false,
			wantReason:  ReasonMatchedBlock,
			wantRule:    "block-all-ports",
		},
		{
			name:        "ssrf resolved metadata ip overrides allow",
			req:         EgressRequest{Host: "api.anthropic.com", Port: 443, ResolvedIP: netip.MustParseAddr("169.254.169.254")},
			wantAllowed: false,
			wantReason:  ReasonSSRFBlocked,
		},
		{
			name:        "ssrf resolved ipv4-mapped loopback overrides allow",
			req:         EgressRequest{Host: "api.anthropic.com", Port: 443, ResolvedIP: netip.MustParseAddr("::ffff:127.0.0.1")},
			wantAllowed: false,
			wantReason:  ReasonSSRFBlocked,
		},
		{
			name:        "literal private ip in host without resolved ip",
			req:         EgressRequest{Host: "127.0.0.1", Port: 443},
			wantAllowed: false,
			wantReason:  ReasonSSRFBlocked,
		},
		{
			name:        "literal metadata ip in host without resolved ip",
			req:         EgressRequest{Host: "169.254.169.254", Port: 80},
			wantAllowed: false,
			wantReason:  ReasonSSRFBlocked,
		},
		{
			name:        "empty host fails closed",
			req:         EgressRequest{Host: "", Port: 443, ResolvedIP: publicIP},
			wantAllowed: false,
			wantReason:  ReasonNoMatchingAllow,
		},
		{
			name:        "empty label in host fails closed",
			req:         EgressRequest{Host: "a..npmjs.org", Port: 443, ResolvedIP: publicIP},
			wantAllowed: false,
			wantReason:  ReasonNoMatchingAllow,
		},
		{
			name:        "zero port fails closed",
			req:         EgressRequest{Host: "api.anthropic.com", Port: 0, ResolvedIP: publicIP},
			wantAllowed: false,
			wantReason:  ReasonNoMatchingAllow,
		},
		{
			name:        "over-range port fails closed",
			req:         EgressRequest{Host: "api.anthropic.com", Port: 65536, ResolvedIP: publicIP},
			wantAllowed: false,
			wantReason:  ReasonNoMatchingAllow,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			decision := engine.Evaluate(rev, tc.req)
			if decision.Allowed != tc.wantAllowed {
				t.Fatalf("Allowed = %v, want %v (decision: %+v)", decision.Allowed, tc.wantAllowed, decision)
			}
			if decision.Reason != tc.wantReason {
				t.Fatalf("Reason = %q, want %q", decision.Reason, tc.wantReason)
			}
			if decision.MatchedRule != tc.wantRule {
				t.Fatalf("MatchedRule = %q, want %q", decision.MatchedRule, tc.wantRule)
			}
			if decision.RuleSource != wantSource {
				t.Fatalf("RuleSource = %q, want %q", decision.RuleSource, wantSource)
			}
		})
	}
}

func TestPinRevisionDeterminismAndValidation(t *testing.T) {
	p1 := Profile{
		Name:            "dev",
		RateLimitPerMin: 60,
		Rules: []Rule{
			{ID: "r1", Action: ActionAllow, Host: "api.anthropic.com", Port: 443, Comment: "first"},
			{ID: "r2", Action: ActionBlock, Host: "evil.npmjs.org", Port: 0, Comment: "second"},
		},
	}
	p2 := Profile{
		Name:            "dev",
		RateLimitPerMin: 60,
		Rules: []Rule{
			{ID: "r2", Action: ActionBlock, Host: "EVIL.NPMJS.ORG.", Port: 0, Comment: "changed comment"},
			{ID: "r1", Action: ActionAllow, Host: "API.ANTHROPIC.COM", Port: 443, Comment: "another comment"},
		},
	}

	rev1, err := PinRevision(p1, 1, time.Unix(100, 0))
	if err != nil {
		t.Fatalf("PinRevision(p1) error: %v", err)
	}
	rev2, err := PinRevision(p2, 2, time.Unix(200, 0))
	if err != nil {
		t.Fatalf("PinRevision(p2) error: %v", err)
	}
	if !strings.HasPrefix(string(rev1.Hash), "sha256:") || len(rev1.Hash) != len("sha256:")+64 {
		t.Fatalf("unexpected hash format: %q", rev1.Hash)
	}
	if rev1.Hash != rev2.Hash {
		t.Fatalf("expected identical hashes across rule order and comments, got %q vs %q", rev1.Hash, rev2.Hash)
	}

	_, err = PinRevision(Profile{Name: ""}, 1, time.Now())
	var appErr *domain.AppError
	if !errors.As(err, &appErr) || appErr.ExitCode != domain.ExitPolicyDenied {
		t.Fatalf("expected *domain.AppError with ExitPolicyDenied, got %v", err)
	}

	// H1 regression: length-framed canonical hash cannot collide even if unvalidated rules are hashed directly.
	h1 := computeRevisionHash("dev", 60, []Rule{
		{ID: "r1", Action: ActionAllow, Host: "*.a.com", Port: 443},
		{ID: "r2", Action: ActionBlock, Host: "evil.a.com", Port: 0},
		{ID: "r3", Action: ActionBlock, Host: "zzz.com", Port: 0},
	})
	h2 := computeRevisionHash("dev", 60, []Rule{
		{ID: "r1", Action: ActionAllow, Host: "*.a.com", Port: 443},
		{ID: "r2:block:evil.a.com:0\nrule:r3", Action: ActionBlock, Host: "zzz.com", Port: 0},
	})
	if h1 == h2 {
		t.Fatalf("expected distinct hashes for distinct rule sets, both produced %q", h1)
	}
}

func TestNarrowRevision(t *testing.T) {
	rev, err := PinRevision(AgentOnlyProfile(), 1, time.Unix(100, 0))
	if err != nil {
		t.Fatalf("PinRevision failed: %v", err)
	}
	origLen := len(rev.Rules)
	origHash := rev.Hash

	narrowed, err := NarrowRevision(rev, Rule{
		ID:     "block-anthropic",
		Action: ActionBlock,
		Host:   "api.anthropic.com",
		Port:   443,
	})
	if err != nil {
		t.Fatalf("NarrowRevision(block) failed: %v", err)
	}
	if len(rev.Rules) != origLen || rev.Hash != origHash {
		t.Fatalf("original revision mutated: len=%d hash=%q", len(rev.Rules), rev.Hash)
	}
	if len(narrowed.Rules) != origLen+1 || narrowed.Hash == origHash {
		t.Fatalf("expected narrowed revision to add block rule and update hash")
	}

	_, err = NarrowRevision(rev, Rule{
		ID:     "widen-example",
		Action: ActionAllow,
		Host:   "example.com",
		Port:   443,
	})
	var appErr *domain.AppError
	if !errors.As(err, &appErr) || appErr.ExitCode != domain.ExitPolicyDenied {
		t.Fatalf("expected *domain.AppError with ExitPolicyDenied on allow rule, got %v", err)
	}

	_, err = NarrowRevision(rev, Rule{
		ID:     " block-untrimmed",
		Action: ActionBlock,
		Host:   "example.com",
		Port:   443,
	})
	if !errors.As(err, &appErr) || appErr.ExitCode != domain.ExitPolicyDenied {
		t.Fatalf("expected *domain.AppError with ExitPolicyDenied on untrimmed rule id, got %v", err)
	}
}

func TestEngineDiff(t *testing.T) {
	engine := NewEngine()
	before := Profile{
		Name:            "dev",
		RateLimitPerMin: 60,
		Rules: []Rule{
			{ID: "keep", Action: ActionAllow, Host: "api.anthropic.com", Port: 443},
			{ID: "remove-me", Action: ActionAllow, Host: "old.example.com", Port: 443},
			{ID: "modify-me", Action: ActionAllow, Host: "api.openai.com", Port: 443},
		},
	}
	after := Profile{
		Name:            "dev",
		RateLimitPerMin: 90,
		Rules: []Rule{
			{ID: "keep", Action: ActionAllow, Host: "API.ANTHROPIC.COM.", Port: 443},
			{ID: "modify-me", Action: ActionBlock, Host: "api.openai.com", Port: 443},
			{ID: "add-me", Action: ActionAllow, Host: "registry.npmjs.org", Port: 443},
		},
	}

	diff := engine.Diff(before, after)
	if !diff.Changed {
		t.Fatalf("expected Changed=true")
	}
	if len(diff.Added) != 1 || diff.Added[0].ID != "add-me" {
		t.Fatalf("unexpected Added: %+v", diff.Added)
	}
	if len(diff.Removed) != 1 || diff.Removed[0].ID != "remove-me" {
		t.Fatalf("unexpected Removed: %+v", diff.Removed)
	}
	if len(diff.Modified) != 1 || diff.Modified[0].ID != "modify-me" {
		t.Fatalf("unexpected Modified: %+v", diff.Modified)
	}

	unchanged := engine.Diff(before, before)
	if unchanged.Changed || len(unchanged.Added) != 0 || len(unchanged.Removed) != 0 || len(unchanged.Modified) != 0 {
		t.Fatalf("expected unchanged diff, got %+v", unchanged)
	}
}

func TestBuiltinTemplates(t *testing.T) {
	engine := NewEngine()
	publicIP := netip.MustParseAddr("93.184.216.34")
	templates := BuiltinTemplates()
	if len(templates) != 3 {
		t.Fatalf("expected 3 builtin templates, got %d", len(templates))
	}

	byName := make(map[string]PolicyRevision, len(templates))
	for _, tmpl := range templates {
		if errs := engine.Validate(tmpl); len(errs) != 0 {
			t.Fatalf("template %q failed validation: %+v", tmpl.Name, errs)
		}
		rev, err := PinRevision(tmpl, 1, time.Unix(100, 0))
		if err != nil {
			t.Fatalf("PinRevision(%q) failed: %v", tmpl.Name, err)
		}
		byName[tmpl.Name] = rev
	}

	if d := engine.Evaluate(byName["offline"], EgressRequest{Host: "api.anthropic.com", Port: 443, ResolvedIP: publicIP}); d.Allowed {
		t.Fatalf("offline should deny all destinations, got %+v", d)
	}
	if d := engine.Evaluate(byName["agent-only"], EgressRequest{Host: "registry.npmjs.org", Port: 443, ResolvedIP: publicIP}); d.Allowed {
		t.Fatalf("agent-only should deny registry.npmjs.org, got %+v", d)
	}
	if d := engine.Evaluate(byName["agent-only"], EgressRequest{Host: "example.com", Port: 443, ResolvedIP: publicIP}); d.Allowed {
		t.Fatalf("agent-only should deny example.com, got %+v", d)
	}
	if d := engine.Evaluate(byName["project-dev"], EgressRequest{Host: "registry.npmjs.org", Port: 443, ResolvedIP: publicIP}); !d.Allowed {
		t.Fatalf("project-dev should allow registry.npmjs.org, got %+v", d)
	}
	if d := engine.Evaluate(byName["project-dev"], EgressRequest{Host: "example.com", Port: 443, ResolvedIP: publicIP}); d.Allowed {
		t.Fatalf("project-dev should deny example.com, got %+v", d)
	}
}

func hasValidationField(errs []ValidationError, field string) bool {
	for _, err := range errs {
		if err.Field == field {
			return true
		}
	}
	return false
}
