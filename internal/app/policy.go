package app

import (
	"context"
	"fmt"
	"slices"
	"time"

	"github.com/RabbITCybErSeC/beetle-box/internal/domain"
	"github.com/RabbITCybErSeC/beetle-box/internal/policy"
	"github.com/RabbITCybErSeC/beetle-box/internal/secrets"
	"github.com/RabbITCybErSeC/beetle-box/internal/state"
)

// Connections returns the newest distinct destinations and decisions from retained proxy events.
// The limit applies to grouped rows; a nonpositive limit returns all groups in the bounded tail.
func (s *PolicyService) Connections(ctx context.Context, sandboxID string, limit int) ([]Connection, error) {
	if _, err := s.state.Get(ctx, sandboxID); err != nil {
		return nil, err
	}
	events, err := s.events.Tail(ctx, sandboxID, 10_000)
	if err != nil {
		return nil, err
	}
	type connectionKey struct {
		host     string
		port     int
		decision string
	}
	indexes := make(map[connectionKey]int)
	rows := make([]Connection, 0)
	for _, event := range slices.Backward(events) {
		if event.Source != "proxy" {
			continue
		}
		var decision string
		switch event.Kind {
		case "egress_allowed":
			decision = "allowed"
		case "egress_denied":
			decision = "blocked"
		case "egress_rate_limited":
			decision = "rate-limited"
		default:
			continue
		}
		host, _ := event.Fields["host"].(string)
		var port int
		switch number := event.Fields["port"].(type) {
		case int:
			port = number
		case float64: // Heterogeneous JSON fields decode numbers as float64.
			port = int(number)
			if float64(port) != number {
				continue
			}
		}
		if host == "" || port < 1 || port > 65535 {
			continue
		}
		key := connectionKey{host: host, port: port, decision: decision}
		index, exists := indexes[key]
		if !exists {
			index = len(rows)
			indexes[key] = index
			rows = append(rows, Connection{Host: host, Port: port, Decision: decision})
		}
		row := &rows[index]
		if row.Count == 0 || event.Timestamp.After(row.LastSeen) {
			row.LastSeen = event.Timestamp
			row.Reason, _ = event.Fields["reason"].(string)
			row.MatchedRule, _ = event.Fields["matched_rule"].(string)
		}
		row.Count++
	}
	slices.SortStableFunc(rows, func(left, right Connection) int { return right.LastSeen.Compare(left.LastSeen) })
	if limit > 0 && limit < len(rows) {
		rows = rows[:limit]
	}
	return rows, nil
}

// InspectEffective returns the pinned policy revision and live proxy status for a sandbox.
func (s *PolicyService) InspectEffective(ctx context.Context, sandboxID string) (EffectivePolicy, error) {
	if err := ctx.Err(); err != nil {
		return EffectivePolicy{}, err
	}
	rec, err := s.state.Get(ctx, sandboxID)
	if err != nil {
		return EffectivePolicy{}, err
	}
	profile, err := pinnedProfileFor(ctx, s.config, rec)
	if err != nil {
		return EffectivePolicy{}, err
	}
	rev := policyRevisionFor(profile)
	rules := slices.Clone(rev.Rules)
	for _, host := range rec.NarrowedHosts {
		rules = append(rules, policy.Rule{Action: policy.ActionBlock, Host: host, Comment: "narrowed at runtime"})
	}

	eff := EffectivePolicy{
		SandboxID:       rec.ID,
		Profile:         rec.Profile,
		Revision:        rec.Revision,
		Rules:           rules,
		RateLimitPerMin: rev.RateLimitPerMin,
		Credentials:     slices.Clone(rec.Credentials),
	}
	if len(rec.Credentials) > 0 {
		metadata, err := s.secrets.List(ctx, secrets.NamedCredentialList)
		if err == nil {
			for _, entry := range metadata {
				if isNamedCredential(entry.Ref) && slices.Contains(rec.Credentials, entry.Ref.Name) {
					if provider, ok := providerByID(entry.Ref.Provider); ok {
						eff.GatewayRoutes = append(eff.GatewayRoutes, GatewayRoute{
							Path:       "/" + provider.Route.Kind + "/" + provider.Route.Name,
							Credential: entry.Ref.Name,
						})
					}
				}
			}
		}
	}
	if status, statusErr := s.proxy.Status(ctx, rec.ID); statusErr == nil {
		eff.ProxyStatus = &status
	}
	return eff, nil
}

// Narrow adds extra block hosts to a running sandbox proxy without ever widening policy.
func (policyService *PolicyService) Narrow(ctx context.Context, sandboxID string, extraBlocks []string) error {
	return policyService.state.WithCredentialLock(ctx, func() error { return policyService.narrow(ctx, sandboxID, extraBlocks) })
}

func (s *PolicyService) narrow(ctx context.Context, sandboxID string, extraBlocks []string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if len(extraBlocks) == 0 {
		return &domain.AppError{
			Code:     "INVALID_NARROW_REQUEST",
			Message:  "at least one host to block must be provided",
			ExitCode: domain.ExitUsage,
		}
	}

	rec, err := s.state.Get(ctx, sandboxID)
	if err != nil {
		return err
	}
	if err := s.proxy.NarrowPolicy(ctx, rec.ID, extraBlocks); err != nil {
		return err
	}
	// Persist so Resume and InspectEffective keep the narrowing.
	if err := s.state.WithLock(ctx, rec.ID, func(dst *state.SandboxRecord) error {
		for _, host := range extraBlocks {
			if !slices.Contains(dst.NarrowedHosts, host) {
				dst.NarrowedHosts = append(dst.NarrowedHosts, host)
			}
		}
		dst.UpdatedAt = time.Now().UTC()
		return nil
	}); err != nil {
		return err
	}

	_ = s.events.Append(ctx, state.Event{
		ID:        newID("ev"),
		SandboxID: rec.ID,
		Timestamp: time.Now().UTC(),
		Level:     "info",
		Source:    "app",
		Kind:      "policy.narrowed",
		Message:   fmt.Sprintf("narrowed egress policy with %d blocked host(s)", len(extraBlocks)),
		Fields: map[string]any{
			"blocked_hosts": slices.Clone(extraBlocks),
		},
	})
	return nil
}
