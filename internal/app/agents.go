package app

import (
	"bytes"
	"encoding/json"
	"fmt"
	"slices"
	"strings"

	"github.com/RabbITCybErSeC/beetle-box/internal/domain"
)

const (
	AgentConfigNone     AgentConfigKind = ""
	AgentConfigOpenCode AgentConfigKind = "opencode"
	AgentConfigFactory  AgentConfigKind = "factory"

	CustomAgentID = "custom"

	guestGatewayBaseURL         = "http://127.0.0.1:3129/llm"
	guestAgentConfigDir         = "/run/beetle/agent-config"
	guestOpenCodeConfigPath     = guestAgentConfigDir + "/opencode.json"
	guestFactorySettingsPath    = guestAgentConfigDir + "/factory-settings.json"
	agentConfigHeredocDelimiter = "BEETLE_AGENT_CONFIG_EOF"
)

// agentLaunch is the secret-free launch plan for one agent process inside a
// sandbox. Command is ready to pass to runtime.Exec; Script never contains
// user-supplied arguments, credentials, or the gateway session token.
type agentLaunch struct {
	Binary  string
	Args    []string
	Script  string
	Command []string
}

type openCodeConfig struct {
	Schema   string                      `json:"$schema"`
	Provider map[string]openCodeProvider `json:"provider"`
}

type openCodeProvider struct {
	Options openCodeProviderOptions `json:"options"`
}

type openCodeProviderOptions struct {
	BaseURL string `json:"baseURL"`
	APIKey  string `json:"apiKey"`
}

type factorySettingsConfig struct {
	CustomModels []factoryCustomModel `json:"customModels"`
}

type factoryCustomModel struct {
	ID          string `json:"id"`
	DisplayName string `json:"displayName"`
	Model       string `json:"model"`
	Provider    string `json:"provider"`
	BaseURL     string `json:"baseUrl"`
	APIKey      string `json:"apiKey"`
}

var agentRegistry = []AgentSpec{
	{
		ID: "claude", Name: "Claude Code", Binary: "claude",
		Providers: []string{"anthropic"}, ConfigKind: AgentConfigNone,
		Description: "Anthropic Claude Code CLI",
	},
	{
		ID: "codex", Name: "OpenAI Codex", Binary: "codex",
		Providers: []string{"openai"}, ConfigKind: AgentConfigNone,
		Description: "OpenAI Codex CLI",
	},
	{
		ID: "gemini", Name: "Gemini CLI", Binary: "gemini",
		Providers: []string{"gemini"}, ConfigKind: AgentConfigNone,
		Description: "Google Gemini CLI",
	},
	{
		ID: "droid", Name: "Factory Droid", Binary: "droid",
		Providers: []string{"factory", "anthropic", "openai"}, ConfigKind: AgentConfigFactory,
		Description: "Factory Droid CLI with gateway BYOK profiles",
	},
	{
		ID: "opencode", Name: "OpenCode", Binary: "opencode",
		Providers: []string{"anthropic", "openai", "gemini"}, ConfigKind: AgentConfigOpenCode,
		Description: "OpenCode terminal coding agent",
	},
}

var factoryDefaultModels = map[string]string{
	"anthropic": "claude-sonnet-4-5-20250929",
	"openai":    "gpt-5",
}

// ListAgents returns registered agent presets in deterministic order.
func (agentService *AgentService) ListAgents() []AgentSpec {
	specs := make([]AgentSpec, len(agentRegistry))
	for index, spec := range agentRegistry {
		specs[index] = cloneAgentSpec(spec)
	}
	return specs
}

func agentByID(id string) (AgentSpec, bool) {
	for _, spec := range agentRegistry {
		if spec.ID == id {
			return spec, true
		}
	}
	return AgentSpec{}, false
}

func registeredAgentIDs() []string {
	ids := make([]string, 0, len(agentRegistry))
	for _, spec := range agentRegistry {
		ids = append(ids, spec.ID)
	}
	return ids
}

func cloneAgentSpec(spec AgentSpec) AgentSpec {
	spec.DefaultArgs = slices.Clone(spec.DefaultArgs)
	spec.Providers = slices.Clone(spec.Providers)
	return spec
}

func invalidAgentError(agent string) error {
	return &domain.AppError{
		Code: "INVALID_AGENT",
		Message: fmt.Sprintf("unsupported coding agent %q; available agents: %s (or %q with an explicit command)",
			agent, strings.Join(registeredAgentIDs(), ", "), CustomAgentID),
		ExitCode: domain.ExitUsage,
	}
}

// resolveAgentLaunch resolves a preset or custom command and builds the
// guest-side POSIX shell wrapper that wires granted providers to the gateway.
func resolveAgentLaunch(agentID string, command, extraArgs, grantedProviders []string) (agentLaunch, error) {
	spec, args, err := resolveAgentSelection(agentID, command, extraArgs)
	if err != nil {
		return agentLaunch{}, err
	}
	wired, err := resolveWiredProviders(spec.Providers, grantedProviders)
	if err != nil {
		return agentLaunch{}, err
	}
	script := buildAgentLaunchScript(spec.ConfigKind, wired)
	argv := make([]string, 0, 5+len(args))
	argv = append(argv, "/bin/sh", "-c", script, "--", spec.Binary)
	argv = append(argv, args...)
	return agentLaunch{Binary: spec.Binary, Args: args, Script: script, Command: argv}, nil
}

func resolveAgentSelection(agentID string, command, extraArgs []string) (AgentSpec, []string, error) {
	if agentID == CustomAgentID {
		if len(command) == 0 || strings.TrimSpace(command[0]) == "" {
			return AgentSpec{}, nil, &domain.AppError{
				Code:     "INVALID_AGENT_COMMAND",
				Message:  "custom agent requires a command with an executable as the first element",
				ExitCode: domain.ExitUsage,
			}
		}
		spec := AgentSpec{
			ID:         CustomAgentID,
			Name:       "Custom Command",
			Binary:     command[0],
			Providers:  registeredProviderIDs(),
			ConfigKind: AgentConfigNone,
		}
		args := append(slices.Clone(command[1:]), extraArgs...)
		return spec, args, nil
	}
	spec, ok := agentByID(agentID)
	if !ok {
		return AgentSpec{}, nil, invalidAgentError(agentID)
	}
	args := append(slices.Clone(spec.DefaultArgs), extraArgs...)
	return cloneAgentSpec(spec), args, nil
}

func resolveWiredProviders(supported, granted []string) ([]ProviderSpec, error) {
	grantedSet := make(map[string]bool, len(granted))
	for _, id := range granted {
		if _, ok := providerByID(id); !ok {
			return nil, invalidCredentialProvider(id, domain.ExitUsage)
		}
		grantedSet[id] = true
	}
	supportedSet := make(map[string]bool, len(supported))
	for _, id := range supported {
		supportedSet[id] = true
	}
	wired := make([]ProviderSpec, 0, len(providerRegistry))
	for _, provider := range providerRegistry {
		if grantedSet[provider.ID] && supportedSet[provider.ID] {
			wired = append(wired, provider)
		}
	}
	return wired, nil
}

func buildAgentLaunchScript(configKind AgentConfigKind, wired []ProviderSpec) string {
	var script strings.Builder
	script.WriteString("umask 077\n")
	if len(wired) > 0 {
		for _, provider := range wired {
			if provider.BaseURLEnv == "" {
				continue
			}
			fmt.Fprintf(&script, "export %s=%s\n", provider.BaseURLEnv, shellQuote(gatewayProviderBaseURL(provider)))
		}
		fmt.Fprintf(&script, "if [ -r %s ]; then\n", GuestCredentialTokenPath)
		fmt.Fprintf(&script, "  _beetle_token=$(cat %s)\n", GuestCredentialTokenPath)
		for _, provider := range wired {
			fmt.Fprintf(&script, "  export %s=\"$_beetle_token\"\n", provider.APIKeyEnv)
		}
		script.WriteString("  unset _beetle_token\n")
		script.WriteString("fi\n")
	}

	switch configKind {
	case AgentConfigOpenCode:
		if len(wired) > 0 {
			writeAgentConfigScript(&script, guestOpenCodeConfigPath, openCodeConfigJSON(wired))
			fmt.Fprintf(&script, "export OPENCODE_CONFIG=%s\n", shellQuote(guestOpenCodeConfigPath))
		}
	case AgentConfigFactory:
		byok := factoryBYOKProviders(wired)
		quotedSettings := shellQuote(guestFactorySettingsPath)
		if len(byok) == 0 {
			// Remove an unmodified Beetle-managed file once all BYOK grants are revoked.
			fmt.Fprintf(&script, "if [ -n \"${HOME:-}\" ] && [ ! -L \"$HOME/.factory/settings.json\" ] && [ -f %s ] && cmp -s \"$HOME/.factory/settings.json\" %s; then\n",
				quotedSettings, quotedSettings)
			script.WriteString("  rm -f \"$HOME/.factory/settings.json\"\n")
			script.WriteString("fi\n")
			fmt.Fprintf(&script, "rm -f %s\n", quotedSettings)
		} else {
			// Sync $HOME/.factory/settings.json only when absent or still equal to
			// the previous Beetle-managed file, so grant updates apply without
			// clobbering user edits or symlinks.
			script.WriteString("_beetle_factory_sync=0\n")
			script.WriteString("if [ -n \"${HOME:-}\" ] && [ ! -L \"$HOME/.factory/settings.json\" ]; then\n")
			fmt.Fprintf(&script, "  if [ ! -e \"$HOME/.factory/settings.json\" ] || ( [ -f %s ] && cmp -s \"$HOME/.factory/settings.json\" %s ); then\n",
				quotedSettings, quotedSettings)
			script.WriteString("    _beetle_factory_sync=1\n")
			script.WriteString("  fi\n")
			script.WriteString("fi\n")
			writeAgentConfigScript(&script, guestFactorySettingsPath, factorySettingsJSON(byok))
			script.WriteString("if [ \"$_beetle_factory_sync\" = 1 ]; then\n")
			script.WriteString("  mkdir -p \"$HOME/.factory\"\n")
			fmt.Fprintf(&script, "  cp %s \"$HOME/.factory/settings.json\"\n", quotedSettings)
			script.WriteString("  chmod 600 \"$HOME/.factory/settings.json\"\n")
			script.WriteString("fi\n")
			script.WriteString("unset _beetle_factory_sync\n")
		}
	}
	script.WriteString("cd /workspace && exec \"$@\"\n")
	return script.String()
}

func writeAgentConfigScript(script *strings.Builder, path, content string) {
	fmt.Fprintf(script, "mkdir -p %s\n", shellQuote(guestAgentConfigDir))
	fmt.Fprintf(script, "_beetle_cfg=%s$$\n", shellQuote(path+"."))
	fmt.Fprintf(script, "cat > \"$_beetle_cfg\" <<'%s'\n", agentConfigHeredocDelimiter)
	script.WriteString(content)
	if !strings.HasSuffix(content, "\n") {
		script.WriteByte('\n')
	}
	fmt.Fprintf(script, "%s\n", agentConfigHeredocDelimiter)
	script.WriteString("chmod 600 \"$_beetle_cfg\"\n")
	fmt.Fprintf(script, "mv -f \"$_beetle_cfg\" %s\n", shellQuote(path))
	script.WriteString("unset _beetle_cfg\n")
}

func gatewayProviderBaseURL(provider ProviderSpec) string {
	return guestGatewayBaseURL + "/" + provider.ID + provider.BaseURLPathSuffix
}

func factoryBYOKProviders(wired []ProviderSpec) []ProviderSpec {
	byok := make([]ProviderSpec, 0, len(wired))
	for _, provider := range wired {
		if provider.ID == "anthropic" || provider.ID == "openai" {
			byok = append(byok, provider)
		}
	}
	return byok
}

func openCodeConfigJSON(wired []ProviderSpec) string {
	config := openCodeConfig{
		Schema:   "https://opencode.ai/config.json",
		Provider: make(map[string]openCodeProvider, len(wired)),
	}
	for _, provider := range wired {
		config.Provider[provider.ID] = openCodeProvider{Options: openCodeProviderOptions{
			BaseURL: gatewayProviderBaseURL(provider),
			APIKey:  "{env:" + provider.APIKeyEnv + "}",
		}}
	}
	return marshalAgentConfigJSON(config)
}

func factorySettingsJSON(byok []ProviderSpec) string {
	config := factorySettingsConfig{CustomModels: make([]factoryCustomModel, 0, len(byok))}
	for _, provider := range byok {
		config.CustomModels = append(config.CustomModels, factoryCustomModel{
			ID:          "beetle-" + provider.ID,
			DisplayName: provider.Label + " (Beetle Box)",
			Model:       factoryDefaultModels[provider.ID],
			Provider:    provider.ID,
			BaseURL:     gatewayProviderBaseURL(provider),
			APIKey:      "${" + provider.APIKeyEnv + "}",
		})
	}
	return marshalAgentConfigJSON(config)
}

func marshalAgentConfigJSON(value any) string {
	var buffer bytes.Buffer
	encoder := json.NewEncoder(&buffer)
	encoder.SetIndent("", "  ")
	encoder.SetEscapeHTML(false)
	if err := encoder.Encode(value); err != nil {
		panic(fmt.Sprintf("encode static agent config: %v", err))
	}
	return buffer.String()
}

func shellQuote(value string) string {
	return "'" + strings.ReplaceAll(value, "'", `'"'"'`) + "'"
}
