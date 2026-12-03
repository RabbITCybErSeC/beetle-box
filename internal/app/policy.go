package app

import (
	"context"
	"fmt"
	"slices"
	"time"

	"github.com/RabbITCybErSeC/beetle-box/internal/domain"
	"github.com/RabbITCybErSeC/beetle-box/internal/policy"
	"github.com/RabbITCybErSeC/beetle-box/internal/state"
)

// InspectEffective returns the pinned policy revision and live proxy status for a sandbox.
func (s *PolicyService) InspectEffective(ctx context.Context, sandboxID string) (EffectivePolicy, error) {
	if err := ctx.Err(); err != nil {
		return EffectivePolicy{}, err
	}
	rec, err := s.state.Get(ctx, sandboxID)
	if err != nil {
		return EffectivePolicy{}, err
	}
	rev, err := loadPinnedRevision(ctx, s.config, rec)
	if err != nil {
		return EffectivePolicy{}, err
	}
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
	}
	if status, statusErr := s.proxy.Status(ctx, rec.ID); statusErr == nil {
		eff.ProxyStatus = &status
	}
	return eff, nil
}

// Narrow adds extra block hosts to a running sandbox proxy without ever widening policy.
func (s *PolicyService) Narrow(ctx context.Context, sandboxID string, extraBlocks []string) error {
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
