package app

import (
	"context"
	"slices"
)

// Profiles lists saved profiles with the configured default first.
func (s *ConfigService) Profiles(ctx context.Context) ([]ProfileSummary, error) {
	settings, err := s.config.LoadSettings(ctx)
	if err != nil {
		return nil, err
	}
	profiles, err := s.config.ListProfiles(ctx)
	if err != nil {
		return nil, err
	}
	summaries := make([]ProfileSummary, 0, len(profiles))
	for _, profile := range profiles {
		summary := ProfileSummary{
			Name:      profile.Name,
			RuleCount: len(profile.Policy.Rules),
			Offline:   isOfflinePolicy(profile.Policy),
		}
		if profile.Name == settings.DefaultProfile {
			summaries = slices.Insert(summaries, 0, summary)
		} else {
			summaries = append(summaries, summary)
		}
	}
	return summaries, nil
}
