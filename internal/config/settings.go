package config

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"maps"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/RabbITCybErSeC/beetle-box/internal/domain"
	"gopkg.in/yaml.v3"
)

const settingsFilename = "settings.yaml"

var settingDefinitions = []SettingDefinition{
	{"defaults.profile", "new sandboxes", "Default policy profile"},
	{"defaults.image", "new sandboxes", "Default container image"},
	{"tui.theme", "now", "Terminal color theme"},
	{"tui.launchMode", "now", "Open shells here or in an external terminal"},
	{"tui.externalTerminal", "now", "External terminal executable and arguments"},
	{"tui.refreshSeconds", "now", "Seconds between dashboard refreshes"},
}

var imageReference = regexp.MustCompile(`^(?:(?:[A-Za-z0-9.-]+|\[[0-9a-fA-F:]+\])(?::[0-9]+)?/)?` +
	`[a-z0-9]+(?:(?:[._]|__|-+)[a-z0-9]+)*(?:/[a-z0-9]+(?:(?:[._]|__|-+)[a-z0-9]+)*)*` +
	`(?::[A-Za-z0-9_][A-Za-z0-9_.-]{0,127})?(?:@[A-Za-z][A-Za-z0-9_+.-]*:[A-Fa-f0-9]{32,})?$`)

func DefaultSettings() Settings {
	return Settings{
		DefaultProfile: defaultProfileName,
		DefaultImage:   defaultImageName,
		TUI:            TUISettings{Theme: "auto", LaunchMode: "here", RefreshSeconds: 2},
	}
}

func SettingDefinitions() []SettingDefinition {
	return slices.Clone(settingDefinitions)
}

func (settings Settings) Value(key string) string {
	switch key {
	case "defaults.profile":
		return settings.DefaultProfile
	case "defaults.image":
		return settings.DefaultImage
	case "tui.theme":
		return settings.TUI.Theme
	case "tui.launchMode":
		return settings.TUI.LaunchMode
	case "tui.externalTerminal":
		if len(settings.TUI.ExternalTerminal) == 0 {
			return "[]"
		}
		encoded, _ := json.Marshal(settings.TUI.ExternalTerminal)
		return string(encoded)
	case "tui.refreshSeconds":
		return strconv.Itoa(settings.TUI.RefreshSeconds)
	}
	return ""
}

func (settings Settings) IsSet(key string) bool {
	if present, edited := settings.presenceEdits[key]; edited {
		return present
	}
	section, name, _ := strings.Cut(key, ".")
	return mappingValue(mappingValue(settings.document, section), name) != nil
}

func (settings *Settings) Set(key, value string) error {
	return settings.edit(key, value, true)
}

func (settings *Settings) Unset(key string) error {
	return settings.edit(key, DefaultSettings().Value(key), false)
}

func (settings *Settings) edit(key, value string, present bool) error {
	node, err := settingValueNode(key, value)
	if err != nil {
		return err
	}
	if err := settings.apply(key, node); err != nil {
		return err
	}
	edits := maps.Clone(settings.presenceEdits)
	if edits == nil {
		edits = make(map[string]bool)
	}
	edits[key] = present
	settings.presenceEdits = edits
	return nil
}

func (fileStore *FileStore) LoadSettings(ctx context.Context) (Settings, error) {
	if err := secureDir(fileStore.configDir); err != nil {
		return Settings{}, err
	}
	path := filepath.Join(fileStore.configDir, settingsFilename)
	document, mtime, err := loadYAML(ctx, path, "CONFIG_INVALID")
	if err != nil {
		return Settings{}, err
	}
	settings, err := fileStore.parseSettings(document)
	if err != nil {
		return Settings{}, err
	}
	settings.Mtime = mtime
	return settings, nil
}

func (fileStore *FileStore) SaveSettings(ctx context.Context, settings Settings, expectedMtime int64) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := secureDir(fileStore.configDir); err != nil {
		return err
	}
	original, err := fileStore.parseSettings(settings.document)
	if err != nil {
		return err
	}
	document := cloneSettingsMapping(settings.document)
	changed := false
	defaults := DefaultSettings()
	for _, definition := range settingDefinitions {
		key := definition.Key
		value := settings.Value(key)
		isSet := settings.IsSet(key)
		if value == original.Value(key) && isSet == original.IsSet(key) {
			continue
		}
		var node *yaml.Node
		// Direct edits to the typed fields can introduce a non-default override.
		if isSet || value != defaults.Value(key) {
			node, err = settingValueNode(key, value)
			if err != nil {
				return err
			}
		}
		updateSettingNode(document, key, node)
		changed = true
	}
	target, err := fileStore.parseSettings(document)
	if err != nil {
		return err
	}
	// Checked only on save, so a broken default profile can still be inspected and reset.
	if _, err := fileStore.LoadProfile(ctx, target.DefaultProfile); err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return invalidSetting("defaults.profile", "must name an existing profile")
	}

	if !changed {
		document = nil
	}
	return saveYAML(ctx, filepath.Join(fileStore.configDir, settingsFilename), document, expectedMtime)
}

func (fileStore *FileStore) parseSettings(document *yaml.Node) (Settings, error) {
	settings := DefaultSettings()
	settings.ConfigDir = fileStore.configDir
	settings.document = document
	if document == nil {
		return settings, nil
	}
	if document.Kind != yaml.MappingNode || document.Tag != "!!map" {
		return Settings{}, invalidSetting(settingsFilename, "must be a mapping")
	}
	seen := make(map[string]bool)
	for index := 0; index < len(document.Content); index += 2 {
		section := document.Content[index]
		group := document.Content[index+1]
		if section.Tag != "!!str" || (section.Value != "defaults" && section.Value != "tui") {
			return Settings{}, invalidSetting(section.Value, "unknown settings section")
		}
		if seen[section.Value] || group.Kind != yaml.MappingNode || group.Tag != "!!map" {
			return Settings{}, invalidSetting(section.Value, "must be a unique mapping")
		}
		seen[section.Value] = true
		for offset := 0; offset < len(group.Content); offset += 2 {
			name := group.Content[offset]
			key := section.Value + "." + name.Value
			if name.Tag != "!!str" || seen[key] {
				return Settings{}, invalidSetting(key, "must be a unique settings key")
			}
			seen[key] = true
			if err := settings.apply(key, group.Content[offset+1]); err != nil {
				return Settings{}, err
			}
		}
	}
	if settings.TUI.LaunchMode == "external" && len(settings.TUI.ExternalTerminal) == 0 {
		return Settings{}, invalidSetting("tui.launchMode", "set tui.externalTerminal first")
	}
	return settings, nil
}

func (settings *Settings) apply(key string, node *yaml.Node) error {
	switch key {
	case "defaults.profile":
		if node.Kind != yaml.ScalarNode || node.Tag != "!!str" || node.Value == "" {
			return invalidSetting(key, "must name an existing profile")
		}
		settings.DefaultProfile = node.Value
	case "defaults.image":
		if node.Kind != yaml.ScalarNode || node.Tag != "!!str" || !imageReference.MatchString(node.Value) {
			return invalidSetting(key, "must be a container image reference")
		}
		settings.DefaultImage = node.Value
	case "tui.theme":
		if node.Kind != yaml.ScalarNode || node.Tag != "!!str" ||
			!slices.Contains([]string{"auto", "dark", "light"}, node.Value) {
			return invalidSetting(key, "must be auto, dark, or light")
		}
		settings.TUI.Theme = node.Value
	case "tui.launchMode":
		if node.Kind != yaml.ScalarNode || node.Tag != "!!str" ||
			!slices.Contains([]string{"here", "external"}, node.Value) {
			return invalidSetting(key, "must be here or external")
		}
		settings.TUI.LaunchMode = node.Value
	case "tui.externalTerminal":
		if node.Kind != yaml.SequenceNode || node.Tag != "!!seq" {
			return invalidSetting(key, "must be an argv list of strings")
		}
		var argv []string
		for index, argument := range node.Content {
			if argument.Kind != yaml.ScalarNode || argument.Tag != "!!str" || strings.ContainsRune(argument.Value, 0) ||
				(index == 0 && strings.TrimSpace(argument.Value) == "") {
				return invalidSetting(key, "must be an argv list with a non-empty executable and no NUL bytes")
			}
			argv = append(argv, argument.Value)
		}
		settings.TUI.ExternalTerminal = argv
	case "tui.refreshSeconds":
		var seconds int
		if node.Kind != yaml.ScalarNode || node.Tag != "!!int" || node.Decode(&seconds) != nil || seconds < 1 || seconds > 60 {
			return invalidSetting(key, "must be an integer in the range 1–60")
		}
		settings.TUI.RefreshSeconds = seconds
	default:
		return invalidSetting(key, "unknown settings key")
	}
	return nil
}

func settingValueNode(key, value string) (*yaml.Node, error) {
	switch key {
	case "tui.refreshSeconds":
		return &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!int", Value: value}, nil
	case "tui.externalTerminal":
		node, err := decodeDocument(strings.NewReader(value))
		if err != nil || node == nil {
			return nil, invalidSetting(key, "must be an argv list, for example [\"ghostty\", \"-e\"]")
		}
		node.Style |= yaml.FlowStyle
		return node, nil
	default:
		return &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: value}, nil
	}
}

func decodeDocument(reader io.Reader) (*yaml.Node, error) {
	decoder := yaml.NewDecoder(reader)
	var document yaml.Node
	if err := decoder.Decode(&document); err != nil {
		if errors.Is(err, io.EOF) {
			return nil, nil
		}
		return nil, err
	}
	var extra yaml.Node
	if err := decoder.Decode(&extra); !errors.Is(err, io.EOF) {
		return nil, errors.New("expected exactly one YAML document")
	}
	return document.Content[0], nil
}

func mappingValue(mapping *yaml.Node, key string) *yaml.Node {
	if mapping != nil {
		for index := 0; index < len(mapping.Content); index += 2 {
			if mapping.Content[index].Value == key {
				return mapping.Content[index+1]
			}
		}
	}
	return nil
}

func cloneSettingsMapping(node *yaml.Node) *yaml.Node {
	if node == nil {
		return &yaml.Node{Kind: yaml.MappingNode, Tag: "!!map"}
	}
	cloned := *node
	cloned.Content = slices.Clone(node.Content)
	for index := 1; index < len(cloned.Content); index += 2 {
		group := *cloned.Content[index]
		group.Content = slices.Clone(group.Content)
		cloned.Content[index] = &group
	}
	return &cloned
}

func updateSettingNode(document *yaml.Node, key string, value *yaml.Node) {
	section, name, _ := strings.Cut(key, ".")
	group := mappingValue(document, section)
	if group == nil {
		group = &yaml.Node{Kind: yaml.MappingNode, Tag: "!!map"}
		document.Content = append(document.Content, &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: section}, group)
	}
	for index := 0; index < len(group.Content); index += 2 {
		if group.Content[index].Value != name {
			continue
		}
		if value == nil {
			group.Content = slices.Delete(group.Content, index, index+2)
		} else {
			old := group.Content[index+1]
			value.HeadComment, value.LineComment, value.FootComment = old.HeadComment, old.LineComment, old.FootComment
			value.Style = old.Style
			for offset := range min(len(old.Content), len(value.Content)) {
				previous, next := old.Content[offset], value.Content[offset]
				next.HeadComment, next.LineComment, next.FootComment = previous.HeadComment, previous.LineComment, previous.FootComment
				next.Style = previous.Style
			}
			group.Content[index+1] = value
		}
		return
	}
	group.Content = append(group.Content, &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: name}, value)
}

func invalidSetting(key, problem string) error {
	return &domain.AppError{
		Code: "CONFIG_INVALID", Message: key + ": " + problem, ExitCode: domain.ExitUsage,
	}
}
