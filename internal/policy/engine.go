package policy

import (
	"net/netip"
	"time"

	"github.com/RabbITCybErSeC/beetle-box/internal/domain"
)

// Evaluator validates, evaluates, and diffs pure egress policy rules.
// Implementations must remain pure domain logic without network dialing or process I/O.
type Evaluator interface {
	Validate(profile Profile) []ValidationError
	Evaluate(rev PolicyRevision, req EgressRequest) Decision
	Diff(before, after Profile) PolicyDiff
}

// RuleAction defines whether a rule permits or blocks matching traffic.
type RuleAction string

const (
	ActionAllow RuleAction = "allow"
	ActionBlock RuleAction = "block"
)

// Rule describes a single v1 HTTP(S) host/port egress policy rule.
// L7 method/path rules are intentionally excluded in v1 because CONNECT tunnels
// without TLS-MITM cannot inspect HTTP methods or paths.
type Rule struct {
	ID       string
	Action   RuleAction
	Host     string
	Port     int
	Comment  string
	Disabled bool `json:"Disabled,omitempty"`
}

// Profile defines a named, editable set of egress rules and rate limits.
type Profile struct {
	Name            string
	Rules           []Rule
	RateLimitPerMin int
}

// PolicyRevision is an immutable, content-addressed policy snapshot pinned by a session (BB-03).
type PolicyRevision struct {
	Hash            domain.RevisionHash
	ProfileName     string
	Version         int
	Rules           []Rule
	RateLimitPerMin int
	ApprovedAt      time.Time
}

// EgressRequest describes an outbound request evaluated against a PolicyRevision.
type EgressRequest struct {
	SandboxID  string
	Host       string
	Port       int
	ResolvedIP netip.Addr
	Timestamp  time.Time
}

// DecisionReason explains why an egress request was allowed or denied.
type DecisionReason string

const (
	ReasonMatchedAllow    DecisionReason = "matched_allow"
	ReasonMatchedBlock    DecisionReason = "matched_block"
	ReasonNoMatchingAllow DecisionReason = "no_matching_allow"
	ReasonSSRFBlocked     DecisionReason = "ssrf_blocked"
	ReasonRateLimited     DecisionReason = "rate_limited"
)

// Decision is the explainable outcome of evaluating an EgressRequest (BB-03, BB-07).
type Decision struct {
	Allowed     bool
	Reason      DecisionReason
	MatchedRule string // empty for no_matching_allow
	RuleSource  string // e.g. "profile:<name>@<rev>" or "sandbox:<id>"
}

// ValidationError reports a schema or semantic issue in a Profile.
type ValidationError struct {
	Field   string
	Message string
}

// PolicyDiff summarizes rule changes between two Profiles.
type PolicyDiff struct {
	Added    []Rule
	Removed  []Rule
	Modified []Rule
	Changed  bool
}
