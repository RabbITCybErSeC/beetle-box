package app

import (
	"context"
	"fmt"
	"slices"
	"strings"

	"github.com/RabbITCybErSeC/beetle-box/internal/config"
	"github.com/RabbITCybErSeC/beetle-box/internal/domain"
	"github.com/RabbITCybErSeC/beetle-box/internal/policy"
)

func (service *ConfigService) Profiles(ctx context.Context) ([]ProfileSummary, error) {
	profiles, err := service.config.ListProfiles(ctx)
	if err != nil {
		return nil, err
	}
	settings, err := service.config.LoadSettings(ctx)
	if err != nil {
		return nil, err
	}
	uses, err := service.profileUses(ctx)
	if err != nil {
		return nil, err
	}
	summaries := make([]ProfileSummary, 0, len(profiles))
	for _, profile := range profiles {
		summary := summarizeProfile(profile, uses[profile.Name])
		if profile.Name == settings.DefaultProfile {
			summaries = slices.Insert(summaries, 0, summary)
		} else {
			summaries = append(summaries, summary)
		}
	}
	return summaries, nil
}

func (service *ConfigService) Profile(ctx context.Context, name string) (ProfileDetails, error) {
	file, err := service.config.LoadProfile(ctx, name)
	if err != nil {
		return ProfileDetails{}, err
	}
	uses, err := service.profileUses(ctx)
	if err != nil {
		return ProfileDetails{}, err
	}
	return ProfileDetails{
		ProfileSummary: summarizeProfile(file, uses[name]),
		Path:           file.Path, MtimeUnixNano: file.MtimeUnixNano,
		RateLimitPerMin: file.Policy.RateLimitPerMin, Rules: file.Policy.Rules,
	}, nil
}

// ProfileEditorPath also resolves secure user files whose YAML needs repairing.
func (service *ConfigService) ProfileEditorPath(ctx context.Context, name string) (string, error) {
	file, err := service.config.LoadProfile(ctx, name)
	if file.Source == "user" && file.Path != "" {
		return file.Path, nil
	}
	if err == nil {
		err = &domain.AppError{Code: "PROFILE_READ_ONLY", Message: "built-in profiles are read-only", NextStep: "copy it first",
			ExitCode: domain.ExitUsage}
	}
	return "", err
}

func (service *ConfigService) CopyProfile(ctx context.Context, from, to string) error {
	file, err := service.config.LoadProfile(ctx, from)
	if err != nil {
		return err
	}
	file.Policy.Name = to
	return service.config.SaveProfile(ctx, config.ProfileFile{Name: to, Policy: file.Policy}, 0)
}

// CopyProfileWithRule saves the reviewed proposal in one write, without leaving an empty copy on failure.
func (service *ConfigService) CopyProfileWithRule(ctx context.Context, from, to string, revision domain.RevisionHash, rule PolicyRule) error {
	file, err := service.config.LoadProfile(ctx, from)
	if err != nil {
		return err
	}
	if policy.ProfileFingerprint(file.Policy) != revision {
		return &domain.AppError{Code: "CONFIG_CONFLICT", Message: "source profile changed after review",
			NextStep: "review the updated profile and retry", ExitCode: domain.ExitError}
	}
	file.Policy.Name = to
	file.Policy.Rules = append(file.Policy.Rules, rule)
	return service.config.SaveProfile(ctx, config.ProfileFile{Name: to, Policy: file.Policy}, 0)
}

func (service *ConfigService) AddRule(ctx context.Context, name string, rule PolicyRule, expectedMtime int64) error {
	file, err := service.editableProfile(ctx, name, expectedMtime)
	if err != nil {
		return err
	}
	file.Policy.Rules = append(file.Policy.Rules, rule)
	return service.config.SaveProfile(ctx, file, expectedMtime)
}

func (service *ConfigService) RemoveRule(ctx context.Context, name string, ruleIndex int, expectedMtime int64) error {
	file, err := service.editableProfile(ctx, name, expectedMtime)
	if err != nil {
		return err
	}
	if ruleIndex < 0 || ruleIndex >= len(file.Policy.Rules) {
		return &domain.AppError{Code: "PROFILE_INVALID", Message: "rule index is outside the profile", ExitCode: domain.ExitUsage}
	}
	file.Policy.Rules = slices.Delete(file.Policy.Rules, ruleIndex, ruleIndex+1)
	return service.config.SaveProfile(ctx, file, expectedMtime)
}

func (service *ConfigService) ToggleRule(ctx context.Context, name string, ruleIndex int, expectedMtime int64) (bool, error) {
	file, err := service.editableProfile(ctx, name, expectedMtime)
	if err != nil {
		return false, err
	}
	if ruleIndex < 0 || ruleIndex >= len(file.Policy.Rules) {
		return false, &domain.AppError{Code: "PROFILE_INVALID", Message: "rule index is outside the profile", ExitCode: domain.ExitUsage}
	}
	file.Policy.Rules[ruleIndex].Disabled = !file.Policy.Rules[ruleIndex].Disabled
	return file.Policy.Rules[ruleIndex].Disabled, service.config.SaveProfile(ctx, file, expectedMtime)
}

func (service *ConfigService) ValidateProfile(ctx context.Context, name string) error {
	file, err := service.config.LoadProfile(ctx, name)
	if err != nil {
		return err
	}
	var messages []string
	for _, problem := range service.policy.Validate(file.Policy) {
		messages = append(messages, problem.Field+": "+problem.Message)
	}
	if len(messages) == 0 {
		return nil
	}
	return &domain.AppError{Code: "PROFILE_INVALID", Message: strings.Join(messages, "; "), ExitCode: domain.ExitUsage}
}

func (service *ConfigService) RemoveProfile(ctx context.Context, name string, expectedMtime int64) error {
	if _, err := service.editableProfile(ctx, name, expectedMtime); err != nil {
		return err
	}
	uses, err := service.profileUses(ctx)
	if err != nil {
		return err
	}
	settings, err := service.config.LoadSettings(ctx)
	if err != nil {
		return err
	}
	if uses[name] > 0 || settings.DefaultProfile == name {
		return &domain.AppError{
			Code: "PROFILE_IN_USE", Message: fmt.Sprintf("profile %q is selected by a sandbox or the default setting", name),
			NextStep: "change the default or remove sandboxes using the profile first", ExitCode: domain.ExitPolicyDenied,
		}
	}
	return service.config.RemoveProfile(ctx, name, expectedMtime)
}

func (service *ConfigService) editableProfile(ctx context.Context, name string, expectedMtime int64) (config.ProfileFile, error) {
	file, err := service.config.LoadProfile(ctx, name)
	if err != nil {
		return config.ProfileFile{}, err
	}
	if file.Source == "builtin" {
		return config.ProfileFile{}, &domain.AppError{Code: "PROFILE_READ_ONLY", Message: fmt.Sprintf("built-in profile %q is read-only", name),
			NextStep: "copy it first", ExitCode: domain.ExitUsage}
	}
	if file.MtimeUnixNano != expectedMtime {
		return config.ProfileFile{}, &domain.AppError{Code: "CONFIG_CONFLICT", Message: fmt.Sprintf("profile %q changed since it was loaded", name),
			NextStep: "reload the file and retry the edit", ExitCode: domain.ExitError}
	}
	return file, nil
}

func (service *ConfigService) profileUses(ctx context.Context) (map[string]int, error) {
	records, err := service.state.List(ctx)
	if err != nil {
		return nil, err
	}
	uses := make(map[string]int)
	for _, record := range records {
		uses[record.Profile]++
	}
	return uses, nil
}

func summarizeProfile(file config.ProfileFile, uses int) ProfileSummary {
	summary := ProfileSummary{Name: file.Name, Source: file.Source, InUse: uses, Problem: file.Problem}
	if file.Problem == "" {
		summary.RuleCount = len(file.Policy.Rules)
		summary.Offline = isOfflinePolicy(file.Policy)
		summary.Revision = policy.ProfileFingerprint(file.Policy)
	}
	return summary
}
