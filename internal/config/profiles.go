package config

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/RabbITCybErSeC/beetle-box/internal/domain"
	"github.com/RabbITCybErSeC/beetle-box/internal/policy"
	"gopkg.in/yaml.v3"
)

var profileNamePattern = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,62}$`)

type profileYAML struct {
	Name            string     `yaml:"name"`
	RateLimitPerMin int        `yaml:"rateLimitPerMin"`
	Rules           []ruleYAML `yaml:"rules"`
}

type ruleYAML struct {
	Action   policy.RuleAction `yaml:"action"`
	Host     string            `yaml:"host"`
	Port     int               `yaml:"port"`
	Comment  string            `yaml:"comment"`
	Disabled bool              `yaml:"disabled,omitempty"`
}

func (fileStore *FileStore) ListProfiles(ctx context.Context) ([]ProfileFile, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	dir, err := fileStore.profilesDir()
	if err != nil {
		return nil, err
	}
	templates := policy.BuiltinTemplates()
	profiles := make([]ProfileFile, 0, len(templates))
	for _, template := range templates {
		profile, err := fileStore.LoadProfile(ctx, template.Name)
		if err != nil {
			return nil, err
		}
		profiles = append(profiles, profile)
	}
	entries, err := os.ReadDir(dir)
	if errors.Is(err, os.ErrNotExist) {
		return profiles, nil
	}
	if err != nil {
		return nil, err
	}
	for _, entry := range entries {
		name, ok := strings.CutSuffix(entry.Name(), ".yaml")
		if !ok || strings.HasPrefix(name, ".") {
			continue
		}
		profile, err := fileStore.LoadProfile(ctx, name)
		if err != nil {
			var problem *domain.AppError
			if !errors.As(err, &problem) || problem.Code != "PROFILE_INVALID" {
				return nil, err
			}
			profile = ProfileFile{Name: name, Source: "user", Path: profile.Path, Problem: problem.Message}
		}
		profiles = append(profiles, profile)
	}
	return profiles, nil
}

func (fileStore *FileStore) LoadProfile(ctx context.Context, name string) (ProfileFile, error) {
	if err := ctx.Err(); err != nil {
		return ProfileFile{}, err
	}
	path, err := fileStore.profilePath(name)
	if err != nil {
		return ProfileFile{}, err
	}
	for _, template := range policy.BuiltinTemplates() {
		if template.Name != name {
			continue
		}
		if _, err := os.Lstat(path); err == nil {
			return ProfileFile{}, readOnlyProfile(name)
		} else if !errors.Is(err, os.ErrNotExist) {
			return ProfileFile{}, err
		}
		return ProfileFile{Name: name, Source: "builtin", Policy: template}, nil
	}
	file := ProfileFile{Name: name, Source: "user", Path: path}
	document, mtime, err := loadYAML(ctx, path, "PROFILE_INVALID")
	if err != nil {
		var problem *domain.AppError
		if errors.As(err, &problem) && problem.Code == "PROFILE_INVALID" {
			return file, err
		}
		return ProfileFile{}, err
	}
	if document == nil {
		return ProfileFile{}, &domain.AppError{
			Code: "PROFILE_NOT_FOUND", Message: fmt.Sprintf("profile %q not found", name),
			NextStep: "use beetle profile ls to find an existing profile", ExitCode: domain.ExitUsage,
		}
	}
	profile, err := parseProfile(name, document)
	file.MtimeUnixNano, file.Policy = mtime, profile
	return file, err
}

func (fileStore *FileStore) SaveProfile(ctx context.Context, file ProfileFile, expectedMtime int64) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	path, err := fileStore.profilePath(file.Name)
	if err != nil {
		return err
	}
	for _, template := range policy.BuiltinTemplates() {
		if template.Name == file.Name {
			return readOnlyProfile(file.Name)
		}
	}
	profile := file.Policy
	if profile.Name == "" {
		profile.Name = file.Name
	}
	if profile.Name != file.Name || file.Image != "" || len(file.Env)+len(file.CredentialNeeds)+len(file.RemoteMCP) != 0 {
		return invalidProfile(file.Name, "name must match the filename; only rule and rate settings are supported")
	}
	if err := validateProfileRules(&profile); err != nil {
		return err
	}
	if err := checkYAMLVersion(ctx, path, expectedMtime); err != nil {
		return err
	}
	document, mtime, err := loadYAML(ctx, path, "PROFILE_INVALID")
	if err != nil {
		return err
	}
	if mtime != expectedMtime || (document != nil && expectedMtime == 0) {
		return yamlConflict(path)
	}
	var old policy.Profile
	if document == nil {
		document = &yaml.Node{Kind: yaml.MappingNode, Tag: "!!map"}
	} else if old, err = parseProfile(file.Name, document); err != nil {
		return err
	}
	writeProfileNodes(document, old, profile)
	return saveYAML(ctx, path, document, expectedMtime)
}

func (fileStore *FileStore) RemoveProfile(ctx context.Context, name string, expectedMtime int64) error {
	profile, err := fileStore.LoadProfile(ctx, name)
	if err != nil {
		return err
	}
	if profile.Source == "builtin" {
		return readOnlyProfile(name)
	}
	if err := checkYAMLVersion(ctx, profile.Path, expectedMtime); err != nil {
		return err
	}
	return os.Remove(profile.Path)
}

func (fileStore *FileStore) profilesDir() (string, error) {
	if err := secureDir(fileStore.configDir); err != nil {
		return "", err
	}
	dir := filepath.Join(fileStore.configDir, "profiles")
	return dir, secureDir(dir)
}

func (fileStore *FileStore) profilePath(name string) (string, error) {
	if !profileNamePattern.MatchString(name) {
		return "", invalidProfile(name, "name must match ^[a-z0-9][a-z0-9-]{0,62}$")
	}
	dir, err := fileStore.profilesDir()
	return filepath.Join(dir, name+".yaml"), err
}

func parseProfile(name string, document *yaml.Node) (policy.Profile, error) {
	if err := validateProfileMapping(document, map[string]string{"name": "!!str", "rateLimitPerMin": "!!int", "rules": "!!seq"}, "profile"); err != nil {
		return policy.Profile{}, invalidProfile(name, err.Error())
	}
	var wire profileYAML
	if rules := mappingValue(document, "rules"); rules != nil {
		for index, rule := range rules.Content {
			if err := validateProfileMapping(rule, map[string]string{
				"action": "!!str", "host": "!!str", "port": "!!int", "comment": "!!str", "disabled": "!!bool",
			}, fmt.Sprintf("rules[%d]", index)); err != nil {
				return policy.Profile{}, invalidProfile(name, err.Error())
			}
		}
	}
	if err := document.Decode(&wire); err != nil {
		return policy.Profile{}, invalidProfile(name, "invalid field type or number out of range")
	}
	if wire.Name != name {
		return policy.Profile{}, invalidProfile(name, "name must match the filename")
	}
	profile := policy.Profile{Name: name, RateLimitPerMin: wire.RateLimitPerMin}
	for _, rule := range wire.Rules {
		profile.Rules = append(profile.Rules, policy.Rule{
			Action: rule.Action, Host: rule.Host, Port: rule.Port, Comment: rule.Comment, Disabled: rule.Disabled,
		})
	}
	if err := validateProfileRules(&profile); err != nil {
		return policy.Profile{}, err
	}
	return profile, nil
}

func validateProfileMapping(node *yaml.Node, fields map[string]string, label string) error {
	if node.Kind != yaml.MappingNode || node.Tag != "!!map" {
		return fmt.Errorf("%s must be a mapping", label)
	}
	seen := make(map[string]bool)
	for index := 0; index < len(node.Content); index += 2 {
		key, value := node.Content[index], node.Content[index+1]
		tag, known := fields[key.Value]
		if key.Tag != "!!str" || !known || seen[key.Value] || value.Tag != tag {
			return fmt.Errorf("%s.%s: unknown, duplicate or wrong field type", label, key.Value)
		}
		seen[key.Value] = true
	}
	return nil
}

func validateProfileRules(profile *policy.Profile) error {
	// Rule IDs aren't in the YAML schema. Stable IDs are derived from rule scope
	// so adding or removing another rule doesn't change the remaining identities.
	profile.Rules = append([]policy.Rule(nil), profile.Rules...)
	for index := range profile.Rules {
		rule := &profile.Rules[index]
		key := fmt.Sprintf("%s:%s:%d", rule.Action, strings.TrimSuffix(strings.ToLower(rule.Host), "."), rule.Port)
		hash := sha256.Sum256([]byte(key))
		rule.ID = fmt.Sprintf("rule-%x", hash[:12])
	}
	var problems []string
	for _, problem := range policy.NewEngine().Validate(*profile) {
		problems = append(problems, problem.Field+": "+problem.Message)
	}
	if len(problems) > 0 {
		return invalidProfile(profile.Name, strings.Join(problems, "; "))
	}
	return nil
}

func writeProfileNodes(document *yaml.Node, old, next policy.Profile) {
	putProfileScalar(document, "name", "!!str", next.Name)
	putProfileScalar(document, "rateLimitPerMin", "!!int", fmt.Sprint(next.RateLimitPerMin))
	rules := mappingValue(document, "rules")
	if rules == nil {
		rules = &yaml.Node{Kind: yaml.SequenceNode, Tag: "!!seq"}
		document.Content = append(document.Content, profileKey("rules"), rules)
	}
	byID := make(map[string]*yaml.Node)
	for index, rule := range old.Rules {
		byID[rule.ID] = rules.Content[index]
	}
	rules.Content = nil
	for _, rule := range next.Rules {
		node := byID[rule.ID]
		if node == nil {
			node = &yaml.Node{Kind: yaml.MappingNode, Tag: "!!map"}
		}
		putProfileScalar(node, "action", "!!str", string(rule.Action))
		putProfileScalar(node, "host", "!!str", rule.Host)
		if rule.Port != 0 || mappingValue(node, "port") != nil {
			putProfileScalar(node, "port", "!!int", fmt.Sprint(rule.Port))
		}
		if rule.Comment != "" || mappingValue(node, "comment") != nil {
			putProfileScalar(node, "comment", "!!str", rule.Comment)
		}
		if rule.Disabled {
			putProfileScalar(node, "disabled", "!!bool", "true")
		} else {
			removeMappingKey(node, "disabled")
		}
		rules.Content = append(rules.Content, node)
	}
}

func putProfileScalar(document *yaml.Node, key, tag, value string) {
	if node := mappingValue(document, key); node != nil {
		node.Value = value
		return
	}
	document.Content = append(document.Content, profileKey(key), &yaml.Node{Kind: yaml.ScalarNode, Tag: tag, Value: value})
}

func removeMappingKey(document *yaml.Node, key string) {
	for index := 0; index+1 < len(document.Content); index += 2 {
		if document.Content[index].Value == key {
			document.Content = append(document.Content[:index], document.Content[index+2:]...)
			return
		}
	}
}

func profileKey(key string) *yaml.Node {
	return &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: key}
}

func invalidProfile(name, problem string) error {
	return &domain.AppError{Code: "PROFILE_INVALID", Message: fmt.Sprintf("profile %q: %s", name, problem), ExitCode: domain.ExitUsage}
}

func readOnlyProfile(name string) error {
	return &domain.AppError{Code: "PROFILE_READ_ONLY", Message: fmt.Sprintf("built-in profile %q is read-only", name),
		NextStep: "copy it first", ExitCode: domain.ExitUsage}
}
