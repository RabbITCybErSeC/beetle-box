package policy

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/netip"
	"slices"
	"strings"
	"time"

	"github.com/RabbITCybErSeC/beetle-box/internal/domain"
)

type ruleScope struct {
	host string
	port int
}

// Engine implements the pure, side-effect-free policy Evaluator port.
type Engine struct{}

var _ Evaluator = (*Engine)(nil)

// NewEngine constructs a pure policy Engine.
func NewEngine() *Engine {
	return &Engine{}
}

// Validate collects all schema and semantic errors across a Profile.
func (engine *Engine) Validate(profile Profile) []ValidationError {
	var errs []ValidationError

	if !isValidIdentifier(profile.Name) {
		errs = append(errs, ValidationError{
			Field:   "name",
			Message: "profile name must match ^[A-Za-z0-9][A-Za-z0-9._-]{0,63}$",
		})
	}
	if profile.RateLimitPerMin < 0 {
		errs = append(errs, ValidationError{
			Field:   "rate_limit_per_min",
			Message: "rate limit per minute must be non-negative",
		})
	}

	seenIDs := make(map[string]struct{}, len(profile.Rules))
	seenScopes := make(map[ruleScope]int, len(profile.Rules))
	blockScopes := make(map[ruleScope]int)
	allowScopes := make(map[int]ruleScope)

	for index, rule := range profile.Rules {
		if !isValidIdentifier(rule.ID) {
			errs = append(errs, ValidationError{
				Field:   fmt.Sprintf("rules[%d].id", index),
				Message: "rule id must match ^[A-Za-z0-9][A-Za-z0-9._-]{0,63}$",
			})
		} else if _, exists := seenIDs[rule.ID]; exists {
			errs = append(errs, ValidationError{
				Field:   fmt.Sprintf("rules[%d].id", index),
				Message: fmt.Sprintf("duplicate rule id %q", rule.ID),
			})
		} else {
			seenIDs[rule.ID] = struct{}{}
		}

		actionValid := rule.Action == ActionAllow || rule.Action == ActionBlock
		if !actionValid {
			errs = append(errs, ValidationError{
				Field:   fmt.Sprintf("rules[%d].action", index),
				Message: fmt.Sprintf("unknown rule action %q", rule.Action),
			})
		}

		normHost, hostValid := normalizeAndValidatePattern(rule.Host)
		if !hostValid {
			errs = append(errs, ValidationError{
				Field:   fmt.Sprintf("rules[%d].host", index),
				Message: fmt.Sprintf("invalid host pattern %q", rule.Host),
			})
		}

		portValid := rule.Port >= 0 && rule.Port <= 65535
		if !portValid {
			errs = append(errs, ValidationError{
				Field:   fmt.Sprintf("rules[%d].port", index),
				Message: fmt.Sprintf("port %d out of range [0, 65535]", rule.Port),
			})
		} else if rule.Action == ActionAllow && rule.Port == 0 {
			portValid = false
			errs = append(errs, ValidationError{
				Field:   fmt.Sprintf("rules[%d].port", index),
				Message: "allow rules must specify an explicit port in [1, 65535]",
			})
		}

		if !actionValid || !hostValid || !portValid {
			continue
		}

		scope := ruleScope{host: normHost, port: rule.Port}
		if previous, exists := seenScopes[scope]; exists {
			if profile.Rules[previous].Action == rule.Action {
				errs = append(errs, ValidationError{
					Field:   fmt.Sprintf("rules[%d]", index),
					Message: fmt.Sprintf("duplicate rule for %s:%d", normHost, rule.Port),
				})
			} else {
				errs = append(errs, ValidationError{
					Field:   fmt.Sprintf("rules[%d]", index),
					Message: fmt.Sprintf("contradictory allow and block rules[%d] and rules[%d] for %s:%d", previous, index, normHost, rule.Port),
				})
			}
			continue
		}
		seenScopes[scope] = index
		if rule.Disabled {
			continue
		}
		if rule.Action == ActionBlock {
			blockScopes[scope] = index
		} else {
			allowScopes[index] = scope
		}
	}
	for index := range profile.Rules {
		if scope, ok := allowScopes[index]; ok {
			if block, found := coveringBlock(scope, blockScopes); found {
				errs = append(errs, ValidationError{
					Field:   fmt.Sprintf("rules[%d]", index),
					Message: fmt.Sprintf("rules[%d] never matches because rules[%d] blocks its entire scope", index, block),
				})
			}
		}
	}

	return errs
}

func coveringBlock(allow ruleScope, blocks map[ruleScope]int) (int, bool) {
	if index, exists := blocks[ruleScope{host: allow.host}]; exists {
		return index, true
	}
	// Each ancestor suffix covers every hostname matched by the narrower pattern.
	for suffix := strings.TrimPrefix(allow.host, "*."); ; {
		_, parent, found := strings.Cut(suffix, ".")
		if !found {
			return 0, false
		}
		for _, port := range []int{allow.port, 0} {
			if index, exists := blocks[ruleScope{host: "*." + parent, port: port}]; exists {
				return index, true
			}
		}
		suffix = parent
	}
}

// Evaluate enforces SSRF IP blocking, block-overrides-allow precedence, and default-deny.
// Callers (such as the host egress proxy) must populate req.ResolvedIP after DNS resolution
// before dialing so DNS rebinding and private IP resolution are caught by IsBlockedIP.
func (engine *Engine) Evaluate(rev PolicyRevision, req EgressRequest) Decision {
	source := formatRuleSource(rev, req)
	reqHost := normalizeHost(req.Host)

	if reqHost == "" || req.Port <= 0 || req.Port > 65535 {
		return Decision{
			Allowed:    false,
			Reason:     ReasonNoMatchingAllow,
			RuleSource: source,
		}
	}

	if req.ResolvedIP.IsValid() && IsBlockedIP(req.ResolvedIP) {
		return Decision{
			Allowed:    false,
			Reason:     ReasonSSRFBlocked,
			RuleSource: source,
		}
	}

	// Deny literal private/special IPs in Host even before DNS resolution occurs.
	strippedHost := strings.TrimPrefix(strings.TrimSuffix(reqHost, "]"), "[")
	if literalIP, err := netip.ParseAddr(strippedHost); err == nil {
		if IsBlockedIP(literalIP) {
			return Decision{
				Allowed:    false,
				Reason:     ReasonSSRFBlocked,
				RuleSource: source,
			}
		}
		// Valid public IP literals still cannot match hostname rules.
		return Decision{
			Allowed:    false,
			Reason:     ReasonNoMatchingAllow,
			RuleSource: source,
		}
	}

	if !isValidExactHost(reqHost) {
		return Decision{
			Allowed:    false,
			Reason:     ReasonNoMatchingAllow,
			RuleSource: source,
		}
	}

	for _, rule := range rev.Rules {
		if rule.Disabled || rule.Action != ActionBlock {
			continue
		}
		if (rule.Port == 0 || rule.Port == req.Port) && matchHostPattern(rule.Host, reqHost) {
			return Decision{
				Allowed:     false,
				Reason:      ReasonMatchedBlock,
				MatchedRule: rule.ID,
				RuleSource:  source,
			}
		}
	}

	for _, rule := range rev.Rules {
		if rule.Disabled || rule.Action != ActionAllow {
			continue
		}
		if rule.Port > 0 && rule.Port == req.Port && matchHostPattern(rule.Host, reqHost) {
			return Decision{
				Allowed:     true,
				Reason:      ReasonMatchedAllow,
				MatchedRule: rule.ID,
				RuleSource:  source,
			}
		}
	}

	return Decision{
		Allowed:    false,
		Reason:     ReasonNoMatchingAllow,
		RuleSource: source,
	}
}

// Diff summarizes rule additions, removals, and modifications between two Profiles.
func (engine *Engine) Diff(before, after Profile) PolicyDiff {
	beforeByID := make(map[string]Rule, len(before.Rules))
	for _, rule := range before.Rules {
		beforeByID[rule.ID] = rule
	}

	afterByID := make(map[string]Rule, len(after.Rules))
	for _, rule := range after.Rules {
		afterByID[rule.ID] = rule
	}

	var diff PolicyDiff
	for _, afterRule := range after.Rules {
		beforeRule, exists := beforeByID[afterRule.ID]
		if !exists {
			diff.Added = append(diff.Added, afterRule)
			continue
		}
		if beforeRule.Action != afterRule.Action ||
			normalizeHost(beforeRule.Host) != normalizeHost(afterRule.Host) ||
			beforeRule.Port != afterRule.Port ||
			beforeRule.Disabled != afterRule.Disabled {
			diff.Modified = append(diff.Modified, afterRule)
		}
	}

	for _, beforeRule := range before.Rules {
		if _, exists := afterByID[beforeRule.ID]; !exists {
			diff.Removed = append(diff.Removed, beforeRule)
		}
	}

	diff.Changed = len(diff.Added) > 0 ||
		len(diff.Removed) > 0 ||
		len(diff.Modified) > 0 ||
		before.RateLimitPerMin != after.RateLimitPerMin ||
		before.Name != after.Name

	return diff
}

// ProfileFingerprint preserves the JSON digest used by persisted sandbox records.
func ProfileFingerprint(profile Profile) domain.RevisionHash {
	raw, _ := json.Marshal(profile)
	return domain.RevisionHash(fmt.Sprintf("sha256:%x", sha256.Sum256(raw)))
}

// PinRevision validates profile and produces a deterministic, content-addressed PolicyRevision.
func PinRevision(profile Profile, version int, approvedAt time.Time) (PolicyRevision, error) {
	errs := NewEngine().Validate(profile)
	if len(errs) > 0 {
		return PolicyRevision{}, &domain.AppError{
			Code:     "INVALID_POLICY",
			Message:  fmt.Sprintf("profile %q is invalid (%s: %s)", profile.Name, errs[0].Field, errs[0].Message),
			ExitCode: domain.ExitPolicyDenied,
		}
	}

	cloned := make([]Rule, len(profile.Rules))
	for index, rule := range profile.Rules {
		rule.Host = normalizeHost(rule.Host)
		cloned[index] = rule
	}

	return PolicyRevision{
		Hash:            computeRevisionHash(profile.Name, profile.RateLimitPerMin, cloned),
		ProfileName:     profile.Name,
		Version:         version,
		Rules:           cloned,
		RateLimitPerMin: profile.RateLimitPerMin,
		ApprovedAt:      approvedAt,
	}, nil
}

// NarrowRevision appends one or more block rules to a pinned revision without mutating rev.
// Any attempt to add a non-block or invalid rule fails closed with domain.ExitPolicyDenied.
func NarrowRevision(rev PolicyRevision, extraRules ...Rule) (PolicyRevision, error) {
	seenIDs := make(map[string]struct{}, len(rev.Rules)+len(extraRules))
	combined := make([]Rule, 0, len(rev.Rules)+len(extraRules))
	for _, rule := range rev.Rules {
		seenIDs[rule.ID] = struct{}{}
		combined = append(combined, rule)
	}

	for _, rule := range extraRules {
		if rule.Action != ActionBlock {
			return PolicyRevision{}, &domain.AppError{
				Code:     "POLICY_WIDENING_DENIED",
				Message:  fmt.Sprintf("cannot narrow revision with %q rule %q; only block rules are permitted", rule.Action, rule.ID),
				ExitCode: domain.ExitPolicyDenied,
			}
		}

		if !isValidIdentifier(rule.ID) {
			return PolicyRevision{}, &domain.AppError{
				Code:     "INVALID_POLICY",
				Message:  fmt.Sprintf("invalid narrowing rule id %q", rule.ID),
				ExitCode: domain.ExitPolicyDenied,
			}
		}
		if _, exists := seenIDs[rule.ID]; exists {
			return PolicyRevision{}, &domain.AppError{
				Code:     "INVALID_POLICY",
				Message:  fmt.Sprintf("duplicate rule id %q", rule.ID),
				ExitCode: domain.ExitPolicyDenied,
			}
		}

		normHost, hostValid := normalizeAndValidatePattern(rule.Host)
		if !hostValid || rule.Port < 0 || rule.Port > 65535 {
			return PolicyRevision{}, &domain.AppError{
				Code:     "INVALID_POLICY",
				Message:  fmt.Sprintf("invalid narrowing rule %q (%s:%d)", rule.ID, rule.Host, rule.Port),
				ExitCode: domain.ExitPolicyDenied,
			}
		}

		seenIDs[rule.ID] = struct{}{}
		rule.Host = normHost
		combined = append(combined, rule)
	}

	return PolicyRevision{
		Hash:            computeRevisionHash(rev.ProfileName, rev.RateLimitPerMin, combined),
		ProfileName:     rev.ProfileName,
		Version:         rev.Version + 1,
		Rules:           combined,
		RateLimitPerMin: rev.RateLimitPerMin,
		ApprovedAt:      rev.ApprovedAt,
	}, nil
}

func computeRevisionHash(profileName string, rateLimitPerMin int, rules []Rule) domain.RevisionHash {
	sorted := slices.Clone(rules)
	slices.SortFunc(sorted, func(left, right Rule) int {
		if c := strings.Compare(string(left.Action), string(right.Action)); c != 0 {
			return c
		}
		if c := strings.Compare(normalizeHost(left.Host), normalizeHost(right.Host)); c != 0 {
			return c
		}
		if left.Port != right.Port {
			if left.Port < right.Port {
				return -1
			}
			return 1
		}
		return strings.Compare(left.ID, right.ID)
	})

	var builder strings.Builder
	writeFramed(&builder, "profile")
	writeFramed(&builder, profileName)
	writeFramed(&builder, fmt.Sprintf("%d", rateLimitPerMin))
	writeFramed(&builder, fmt.Sprintf("%d", len(sorted)))
	for _, rule := range sorted {
		// Length-prefix every field and exclude Comment so documentation edits
		// do not alter the hash while preventing delimiter-injection collisions.
		writeFramed(&builder, "rule")
		writeFramed(&builder, rule.ID)
		writeFramed(&builder, string(rule.Action))
		writeFramed(&builder, normalizeHost(rule.Host))
		writeFramed(&builder, fmt.Sprintf("%d", rule.Port))
		if rule.Disabled {
			writeFramed(&builder, "disabled")
		}
	}

	sum := sha256.Sum256([]byte(builder.String()))
	return domain.RevisionHash("sha256:" + hex.EncodeToString(sum[:]))
}

func writeFramed(builder *strings.Builder, value string) {
	fmt.Fprintf(builder, "%d:%s\n", len(value), value)
}

func isValidIdentifier(value string) bool {
	if len(value) == 0 || len(value) > 64 {
		return false
	}
	first := value[0]
	if !((first >= 'a' && first <= 'z') || (first >= 'A' && first <= 'Z') || (first >= '0' && first <= '9')) {
		return false
	}
	for i := 1; i < len(value); i++ {
		ch := value[i]
		if !((ch >= 'a' && ch <= 'z') || (ch >= 'A' && ch <= 'Z') || (ch >= '0' && ch <= '9') || ch == '.' || ch == '_' || ch == '-') {
			return false
		}
	}
	return true
}

func formatRuleSource(rev PolicyRevision, req EgressRequest) string {
	if rev.ProfileName != "" {
		if rev.Hash != "" {
			return fmt.Sprintf("profile:%s@%s", rev.ProfileName, rev.Hash)
		}
		return fmt.Sprintf("profile:%s", rev.ProfileName)
	}
	if req.SandboxID != "" {
		return fmt.Sprintf("sandbox:%s", req.SandboxID)
	}
	return ""
}

func normalizeHost(raw string) string {
	lower := strings.ToLower(raw)
	return strings.TrimSuffix(lower, ".")
}

func normalizeAndValidatePattern(raw string) (string, bool) {
	if raw == "" || strings.TrimSpace(raw) != raw {
		return "", false
	}

	host := normalizeHost(raw)
	if host == "" || len(host) > 253 {
		return "", false
	}
	if strings.ContainsAny(host, ":/?#@[\\] \t\r\n") {
		return "", false
	}

	if strings.HasPrefix(host, "*.") {
		suffix := strings.TrimPrefix(host, "*.")
		if !isValidExactHost(suffix) {
			return "", false
		}
		return host, true
	}

	if strings.Contains(host, "*") {
		return "", false
	}
	if !isValidExactHost(host) {
		return "", false
	}
	return host, true
}

func isValidExactHost(host string) bool {
	if host == "" || len(host) > 253 {
		return false
	}
	if _, err := netip.ParseAddr(host); err == nil {
		return false
	}

	labels := strings.Split(host, ".")
	if len(labels) < 2 {
		return false
	}

	for _, label := range labels {
		if len(label) == 0 || len(label) > 63 {
			return false
		}
		if label[0] == '-' || label[len(label)-1] == '-' {
			return false
		}
		for i := 0; i < len(label); i++ {
			ch := label[i]
			if !((ch >= 'a' && ch <= 'z') || (ch >= '0' && ch <= '9') || ch == '-') {
				return false
			}
		}
	}

	tld := labels[len(labels)-1]
	hasAlpha := false
	for i := 0; i < len(tld); i++ {
		if tld[i] >= 'a' && tld[i] <= 'z' {
			hasAlpha = true
			break
		}
	}
	return hasAlpha
}

func matchHostPattern(pattern, targetHost string) bool {
	normPattern := normalizeHost(pattern)
	if normPattern == "" || targetHost == "" {
		return false
	}

	if strings.HasPrefix(normPattern, "*.") {
		// Require a dot before the suffix so *.npmjs.org matches a.npmjs.org
		// and a.b.npmjs.org, but never npmjs.org or evilnpmjs.org.
		suffix := normPattern[1:] // ".npmjs.org"
		return len(targetHost) > len(suffix) && strings.HasSuffix(targetHost, suffix)
	}

	return normPattern == targetHost
}
