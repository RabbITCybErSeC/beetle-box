package app

import (
	"context"
	"slices"
	"strconv"

	"github.com/RabbITCybErSeC/beetle-box/internal/config"
	"github.com/RabbITCybErSeC/beetle-box/internal/domain"
)

func (service *ConfigService) Settings(ctx context.Context) ([]SettingEntry, error) {
	snapshot, err := service.LoadSettingsSnapshot(ctx)
	return snapshot.Rows, err
}

func (service *ConfigService) LoadSettingsSnapshot(ctx context.Context) (SettingsSnapshot, error) {
	settings, err := service.config.LoadSettings(ctx)
	if err != nil {
		return SettingsSnapshot{}, err
	}
	defaults := config.DefaultSettings()
	definitions := config.SettingDefinitions()
	rows := make([]SettingEntry, 0, len(definitions)+3)
	for _, definition := range definitions {
		row := SettingEntry{
			Key: definition.Key, Value: settings.Value(definition.Key), Default: defaults.Value(definition.Key),
			Source: "default", Applies: definition.Applies, Editable: true, Description: definition.Description,
		}
		if settings.IsSet(row.Key) {
			row.Source = "file"
		}
		if row.Key == "tui.theme" && service.noColor {
			row.Value, row.Source, row.Editable = "none", "env", false
		}
		rows = append(rows, row)
	}
	configPath := service.configPath
	if configPath.Value == "" {
		configPath = SettingPath{Value: settings.ConfigDir, Default: settings.ConfigDir}
	}
	rows = append(rows,
		pathSetting("paths.data", service.dataPath, "Sandbox data directory"),
		pathSetting("paths.config", configPath, "User configuration directory"),
		SettingEntry{
			Key: "NO_COLOR", Value: strconv.FormatBool(service.noColor), Default: "false",
			Source: settingSource(service.noColor), Applies: "now", Description: "Disable terminal colors",
		},
	)
	return SettingsSnapshot{Rows: rows, settings: settings}, nil
}

func (service *ConfigService) SetSetting(ctx context.Context, key, value string) error {
	return service.updateSetting(ctx, nil, key, &value)
}

func (service *ConfigService) UnsetSetting(ctx context.Context, key string) error {
	return service.updateSetting(ctx, nil, key, nil)
}

func (service *ConfigService) SaveSetting(ctx context.Context, snapshot SettingsSnapshot, key string, value *string) error {
	return service.updateSetting(ctx, &snapshot.settings, key, value)
}

func (service *ConfigService) updateSetting(ctx context.Context, original *config.Settings, key string, value *string) error {
	if key == "paths.data" || key == "paths.config" || key == "NO_COLOR" || (key == "tui.theme" && service.noColor) {
		return &domain.AppError{Code: "CONFIG_INVALID", Message: key + " is read-only", ExitCode: domain.ExitUsage}
	}
	var settings config.Settings
	if original != nil {
		settings = *original
	} else {
		var err error
		settings, err = service.config.LoadSettings(ctx)
		if err != nil {
			return err
		}
	}
	var err error
	if value == nil {
		err = settings.Unset(key)
	} else {
		err = settings.Set(key, *value)
	}
	if err != nil {
		return err
	}
	return service.config.SaveSettings(ctx, settings, settings.Mtime)
}

func pathSetting(key string, path SettingPath, description string) SettingEntry {
	return SettingEntry{
		Key: key, Value: path.Value, Default: path.Default, Source: settingSource(path.FromEnv),
		Applies: "restart", Description: description,
	}
}

func settingSource(fromEnv bool) string {
	if fromEnv {
		return "env"
	}
	return "default"
}

// Profiles lists saved profiles with the configured default first.
func (service *ConfigService) Profiles(ctx context.Context) ([]ProfileSummary, error) {
	settings, err := service.config.LoadSettings(ctx)
	if err != nil {
		return nil, err
	}
	profiles, err := service.config.ListProfiles(ctx)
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
