package app

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/RabbITCybErSeC/beetle-box/internal/domain"
	"github.com/RabbITCybErSeC/beetle-box/internal/runtime"
)

func TestAgentServiceListAgentsIsDeterministicAndIsolated(t *testing.T) {
	service := newTestHarness(t).svcs.Agents
	if service == nil {
		t.Fatal("Services.Agents is nil")
	}

	got := service.ListAgents()
	want := []AgentSpec{
		{ID: "claude", Name: "Claude Code", Binary: "claude", Providers: []string{"anthropic"}, ConfigKind: AgentConfigNone},
		{ID: "codex", Name: "OpenAI Codex", Binary: "codex", Providers: []string{"openai"}, ConfigKind: AgentConfigNone},
		{ID: "gemini", Name: "Gemini CLI", Binary: "gemini", Providers: []string{"gemini"}, ConfigKind: AgentConfigNone},
		{ID: "droid", Name: "Factory Droid", Binary: "droid", Providers: []string{"factory", "anthropic", "openai"}, ConfigKind: AgentConfigFactory},
		{ID: "opencode", Name: "OpenCode", Binary: "opencode", Providers: []string{"anthropic", "openai", "gemini"}, ConfigKind: AgentConfigOpenCode},
	}
	if len(got) != len(want) {
		t.Fatalf("ListAgents() returned %d agents, want %d: %+v", len(got), len(want), got)
	}
	for i := range want {
		if got[i].ID != want[i].ID || got[i].Name != want[i].Name || got[i].Binary != want[i].Binary ||
			got[i].ConfigKind != want[i].ConfigKind || !slices.Equal(got[i].Providers, want[i].Providers) {
			t.Fatalf("ListAgents()[%d] = %+v, want %+v", i, got[i], want[i])
		}
		if len(got[i].DefaultArgs) != 0 {
			t.Fatalf("ListAgents()[%d].DefaultArgs = %v, want empty", i, got[i].DefaultArgs)
		}
	}

	got[0].ID = "mutated"
	got[0].Providers[0] = "mutated"
	got[0].DefaultArgs = append(got[0].DefaultArgs, "--mutated")
	again := service.ListAgents()
	if again[0].ID != "claude" || !slices.Equal(again[0].Providers, []string{"anthropic"}) || len(again[0].DefaultArgs) != 0 {
		t.Fatalf("ListAgents() exposed mutable registry storage: %+v", again[0])
	}
}

func TestResolveAgentLaunchWiresAllPresetsAndCustomCommands(t *testing.T) {
	for _, tc := range []struct {
		name              string
		agent             string
		command           []string
		extraArgs         []string
		granted           []string
		wantBinary        string
		wantArgs          []string
		wantScriptParts   []string
		notWantScriptPart string
	}{
		{
			name: "claude", agent: "claude", extraArgs: []string{"--continue"}, granted: []string{"anthropic"},
			wantBinary: "claude", wantArgs: []string{"--continue"},
			wantScriptParts: []string{
				"export ANTHROPIC_BASE_URL='http://127.0.0.1:3129/llm/anthropic'",
				"export ANTHROPIC_API_KEY=\"$_beetle_token\"",
				"cat /run/beetle/credentials/session-token",
			},
			notWantScriptPart: "OPENCODE_CONFIG",
		},
		{
			name: "codex", agent: "codex", granted: []string{"openai"},
			wantBinary: "codex",
			wantScriptParts: []string{
				"export OPENAI_BASE_URL='http://127.0.0.1:3129/llm/openai/v1'",
				"export OPENAI_API_KEY=\"$_beetle_token\"",
			},
			notWantScriptPart: "GOOGLE_GEMINI_BASE_URL",
		},
		{
			name: "gemini", agent: "gemini", granted: []string{"gemini"},
			wantBinary: "gemini",
			wantScriptParts: []string{
				"export GOOGLE_GEMINI_BASE_URL='http://127.0.0.1:3129/llm/gemini'",
				"export GEMINI_API_KEY=\"$_beetle_token\"",
			},
			notWantScriptPart: "ANTHROPIC_BASE_URL",
		},
		{
			name: "droid", agent: "droid", granted: []string{"factory", "anthropic", "openai"},
			wantBinary: "droid",
			wantScriptParts: []string{
				"export FACTORY_API_BASE_URL='http://127.0.0.1:3129/llm/factory'",
				"export FACTORY_API_KEY=\"$_beetle_token\"",
				"export ANTHROPIC_BASE_URL='http://127.0.0.1:3129/llm/anthropic'",
				"export OPENAI_BASE_URL='http://127.0.0.1:3129/llm/openai/v1'",
				`"${ANTHROPIC_API_KEY}"`,
				`"${OPENAI_API_KEY}"`,
				"customModels",
			},
			notWantScriptPart: "OPENCODE_CONFIG",
		},
		{
			name: "opencode", agent: "opencode", granted: []string{"anthropic", "openai", "gemini"},
			wantBinary: "opencode",
			wantScriptParts: []string{
				"export ANTHROPIC_BASE_URL='http://127.0.0.1:3129/llm/anthropic'",
				"export OPENAI_BASE_URL='http://127.0.0.1:3129/llm/openai/v1'",
				"export GOOGLE_GEMINI_BASE_URL='http://127.0.0.1:3129/llm/gemini'",
				`"provider": {`,
				`"baseURL": "http://127.0.0.1:3129/llm/openai/v1"`,
				`"{env:ANTHROPIC_API_KEY}"`,
				`"{env:OPENAI_API_KEY}"`,
				`"{env:GEMINI_API_KEY}"`,
				"export OPENCODE_CONFIG='/run/beetle/agent-config/opencode.json'",
			},
			notWantScriptPart: "customModels",
		},
		{
			name: "custom command", agent: "custom",
			command:    []string{"my-agent", "--flag"},
			extraArgs:  []string{"--extra"},
			granted:    []string{"anthropic", "openai", "gemini", "factory"},
			wantBinary: "my-agent", wantArgs: []string{"--flag", "--extra"},
			wantScriptParts: []string{
				"export ANTHROPIC_BASE_URL='http://127.0.0.1:3129/llm/anthropic'",
				"export OPENAI_BASE_URL='http://127.0.0.1:3129/llm/openai/v1'",
				"export GOOGLE_GEMINI_BASE_URL='http://127.0.0.1:3129/llm/gemini'",
				"export FACTORY_API_BASE_URL='http://127.0.0.1:3129/llm/factory'",
				`exec "$@"`,
			},
			notWantScriptPart: "OPENCODE_CONFIG",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			launch, err := resolveAgentLaunch(tc.agent, tc.command, tc.extraArgs, tc.granted)
			if err != nil {
				t.Fatalf("resolveAgentLaunch: %v", err)
			}
			if launch.Binary != tc.wantBinary || !slices.Equal(launch.Args, tc.wantArgs) {
				t.Fatalf("launch binary/args = %q %v, want %q %v", launch.Binary, launch.Args, tc.wantBinary, tc.wantArgs)
			}
			wantCommand := append([]string{"/bin/sh", "-c", launch.Script, "--", tc.wantBinary}, tc.wantArgs...)
			if !slices.Equal(launch.Command, wantCommand) {
				t.Fatalf("launch.Command = %v, want %v", launch.Command, wantCommand)
			}
			for _, part := range tc.wantScriptParts {
				if !strings.Contains(launch.Script, part) {
					t.Errorf("script missing %q:\n%s", part, launch.Script)
				}
			}
			if tc.notWantScriptPart != "" && strings.Contains(launch.Script, tc.notWantScriptPart) {
				t.Errorf("script unexpectedly contains %q:\n%s", tc.notWantScriptPart, launch.Script)
			}
			if strings.Contains(launch.Script, tc.wantBinary) && tc.agent == "custom" {
				t.Errorf("custom binary leaked into script; it must only be passed via positional parameters:\n%s", launch.Script)
			}
			assertPOSIXShellSyntax(t, launch.Script)
		})
	}
}

func TestResolveAgentLaunchRejectsInvalidAgentAndProviders(t *testing.T) {
	if _, err := resolveAgentLaunch("unknown", nil, nil, nil); !hasErrorCode(err, "INVALID_AGENT") || domain.ExitCodeOf(err) != domain.ExitUsage {
		t.Fatalf("unknown agent error = %v, want INVALID_AGENT exit usage", err)
	}
	if _, err := resolveAgentLaunch("custom", nil, nil, []string{"anthropic"}); !hasErrorCode(err, "INVALID_AGENT_COMMAND") || domain.ExitCodeOf(err) != domain.ExitUsage {
		t.Fatalf("empty custom command error = %v, want INVALID_AGENT_COMMAND exit usage", err)
	}
	if _, err := resolveAgentLaunch("claude", nil, nil, []string{"not-a-provider"}); !hasErrorCode(err, "INVALID_CREDENTIAL_PROVIDER") {
		t.Fatalf("unknown granted provider error = %v, want INVALID_CREDENTIAL_PROVIDER", err)
	}
}

func TestResolveAgentLaunchPreventsShellInjectionAndRunsArgsVerbatim(t *testing.T) {
	maliciousArgs := []string{
		"arg; touch /tmp/beetle-injected",
		"$(touch /tmp/beetle-injected)",
		"`touch /tmp/beetle-injected`",
		"two words 'quoted' \"double\"",
	}
	launch, err := resolveAgentLaunch("claude", nil, maliciousArgs, []string{"anthropic"})
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(launch.Args, maliciousArgs) {
		t.Fatalf("launch.Args = %#v, want %#v", launch.Args, maliciousArgs)
	}
	for _, arg := range maliciousArgs {
		if strings.Contains(launch.Script, arg) {
			t.Fatalf("user-supplied argument %q was interpolated into the script:\n%s", arg, launch.Script)
		}
	}
	if !strings.Contains(launch.Script, `cd /workspace && exec "$@"`) {
		t.Fatalf("script must hand off directly via positional parameters:\n%s", launch.Script)
	}

	// Execute the wrapper exactly as the guest would, replacing only the fixed
	// guest paths with a test root, and verify arguments arrive verbatim.
	printfArgs := append([]string{"%s\n"}, maliciousArgs...)
	launch, err = resolveAgentLaunch("custom", append([]string{"/usr/bin/printf"}, printfArgs...), nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	output, _, _ := runGuestScript(t, launch, minimalGuestEnv(t))
	if output != strings.Join(maliciousArgs, "\n")+"\n" {
		t.Fatalf("printf output = %q, want verbatim args %q", output, strings.Join(maliciousArgs, "\n")+"\n")
	}
}

func TestAgentLaunchReadsSessionTokenInsideGuestWithoutLeakingItOnHost(t *testing.T) {
	const token = "ephemeral-session-token-value-123"
	const rawSecret = "raw-keychain-secret-value-456"
	launch, err := resolveAgentLaunch("custom", []string{"/usr/bin/env"}, nil, []string{"anthropic", "openai", "gemini"})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(launch.Script, token) || strings.Contains(strings.Join(launch.Command, "\x00"), token) {
		t.Fatal("session token literal leaked into the host launch argv/script")
	}

	staged, runDir, _ := stageGuestScript(t, launch.Script)
	writeGuestToken(t, runDir, token)
	output := runStagedScript(t, staged, launch, minimalGuestEnv(t))
	guestEnv := parseEnvOutput(output)

	for key, want := range map[string]string{
		"ANTHROPIC_BASE_URL":     "http://127.0.0.1:3129/llm/anthropic",
		"ANTHROPIC_API_KEY":      token,
		"OPENAI_BASE_URL":        "http://127.0.0.1:3129/llm/openai/v1",
		"OPENAI_API_KEY":         token,
		"GOOGLE_GEMINI_BASE_URL": "http://127.0.0.1:3129/llm/gemini",
		"GEMINI_API_KEY":         token,
	} {
		if guestEnv[key] != want {
			t.Errorf("guest env %s = %q, want %q", key, guestEnv[key], want)
		}
	}
	if strings.Contains(output, rawSecret) || strings.Contains(launch.Script, rawSecret) {
		t.Fatal("raw secret leaked into guest env or launch script")
	}
	// The token must be read from the guest file, never embedded in the script.
	if strings.Contains(launch.Script, token) {
		t.Fatal("token literal found in launch script")
	}
	if !strings.Contains(launch.Script, "cat /run/beetle/credentials/session-token") {
		t.Fatal("launch script does not read the guest session token file")
	}
}

func TestAgentLaunchWithoutTokenStillRunsAndOfflineWrapperIsCredentialFree(t *testing.T) {
	offline, err := resolveAgentLaunch("claude", nil, []string{"--version"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, forbidden := range []string{"session-token", "_API_KEY", "_BASE_URL", "agent-config"} {
		if strings.Contains(offline.Script, forbidden) {
			t.Fatalf("zero-credential offline script contains %q:\n%s", forbidden, offline.Script)
		}
	}
	offlineRun, err := resolveAgentLaunch("custom", []string{"/usr/bin/true"}, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	if output, _, _ := runGuestScript(t, offlineRun, minimalGuestEnv(t)); output != "" {
		t.Fatalf("unexpected offline launch output: %q", output)
	}

	// A granted provider whose token file is missing must not fail the wrapper.
	withoutToken, err := resolveAgentLaunch("claude", nil, nil, []string{"anthropic"})
	if err != nil {
		t.Fatal(err)
	}
	withoutTokenRun, err := resolveAgentLaunch("custom", []string{"/usr/bin/env"}, nil, []string{"anthropic"})
	if err != nil {
		t.Fatal(err)
	}
	staged, _, _ := stageGuestScript(t, withoutTokenRun.Script)
	env := parseEnvOutput(runStagedScript(t, staged, withoutTokenRun, minimalGuestEnv(t)))
	if env["ANTHROPIC_BASE_URL"] != "http://127.0.0.1:3129/llm/anthropic" {
		t.Fatalf("missed base URL export: %+v", env)
	}
	if _, exists := env["ANTHROPIC_API_KEY"]; exists {
		t.Fatal("API key was exported even though no session token file exists")
	}
	if !strings.Contains(withoutToken.Script, "export ANTHROPIC_BASE_URL=") {
		t.Fatal("claude wrapper did not export ANTHROPIC_BASE_URL")
	}
	if strings.Contains(withoutToken.Script, "agent-config") {
		t.Fatal("claude wrapper unexpectedly generated agent config")
	}
}

func TestOpenCodeConfigIsNonSecretAndUsesGatewaySchema(t *testing.T) {
	const token = "opencode-session-token-value"
	const rawSecret = "opencode-raw-keychain-secret"
	launch, err := resolveAgentLaunch("opencode", nil, nil, []string{"anthropic", "openai", "gemini", "factory"})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(launch.Script, "export OPENCODE_CONFIG='/run/beetle/agent-config/opencode.json'") {
		t.Fatalf("missing OPENCODE_CONFIG export:\n%s", launch.Script)
	}

	staged, runDir, workspaceDir := stageGuestScript(t, launch.Script)
	writeGuestToken(t, runDir, token)
	output := runStagedCommand(t, staged, "/usr/bin/env", nil, minimalGuestEnv(t))
	guestEnv := parseEnvOutput(output)
	configPath := filepath.Join(runDir, "agent-config", "opencode.json")
	if guestEnv["OPENCODE_CONFIG"] != configPath {
		t.Fatalf("OPENCODE_CONFIG = %q, want %q", guestEnv["OPENCODE_CONFIG"], configPath)
	}
	if strings.HasPrefix(configPath, workspaceDir+string(filepath.Separator)) {
		t.Fatal("opencode config was written inside /workspace")
	}
	info, err := os.Stat(configPath)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0o600 {
		t.Fatalf("opencode.json mode = %o, want 600", info.Mode().Perm())
	}
	data, err := os.ReadFile(configPath)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(data), token) || strings.Contains(string(data), rawSecret) {
		t.Fatal("opencode.json leaked a secret or token")
	}
	if strings.Contains(launch.Script, token) {
		t.Fatal("launch script leaked the session token")
	}

	var document struct {
		Provider map[string]struct {
			Options struct {
				BaseURL string `json:"baseURL"`
				APIKey  string `json:"apiKey"`
			} `json:"options"`
		} `json:"provider"`
	}
	if err := json.Unmarshal(data, &document); err != nil {
		t.Fatalf("opencode.json is not valid JSON: %v\n%s", err, data)
	}
	if len(document.Provider) != 3 {
		t.Fatalf("opencode config providers = %d, want only granted supported providers: %s", len(document.Provider), data)
	}
	for id, wantBase := range map[string]string{
		"anthropic": "http://127.0.0.1:3129/llm/anthropic",
		"openai":    "http://127.0.0.1:3129/llm/openai/v1",
		"gemini":    "http://127.0.0.1:3129/llm/gemini",
	} {
		provider, ok := document.Provider[id]
		if !ok {
			t.Fatalf("opencode config missing provider %q: %s", id, data)
		}
		if provider.Options.BaseURL != wantBase {
			t.Errorf("%s baseURL = %q, want %q", id, provider.Options.BaseURL, wantBase)
		}
		wantKey := "{env:" + map[string]string{
			"anthropic": "ANTHROPIC_API_KEY",
			"openai":    "OPENAI_API_KEY",
			"gemini":    "GEMINI_API_KEY",
		}[id] + "}"
		if provider.Options.APIKey != wantKey {
			t.Errorf("%s apiKey = %q, want %q", id, provider.Options.APIKey, wantKey)
		}
	}
}

func TestDroidBYOKConfigIsNonSecretAndNonDestructive(t *testing.T) {
	const token = "droid-session-token-value"
	launch, err := resolveAgentLaunch("droid", nil, nil, []string{"factory", "anthropic", "openai"})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(launch.Script, `"${ANTHROPIC_API_KEY}"`) || !strings.Contains(launch.Script, `"${OPENAI_API_KEY}"`) {
		t.Fatalf("droid script does not reference BYOK env placeholders:\n%s", launch.Script)
	}
	if strings.Contains(launch.Script, token) {
		t.Fatal("droid launch script leaked the session token")
	}

	staged, runDir, workspaceDir := stageGuestScript(t, launch.Script)
	writeGuestToken(t, runDir, token)
	home := t.TempDir()
	env := []string{"HOME=" + home, "PATH=/usr/bin:/bin"}
	output := runStagedCommand(t, staged, "/usr/bin/env", nil, env)
	guestEnv := parseEnvOutput(output)
	if guestEnv["FACTORY_API_KEY"] != token || guestEnv["ANTHROPIC_API_KEY"] != token || guestEnv["OPENAI_API_KEY"] != token {
		t.Fatalf("droid guest env missing API keys: %+v", guestEnv)
	}

	configPath := filepath.Join(runDir, "agent-config", "factory-settings.json")
	if strings.HasPrefix(configPath, workspaceDir+string(filepath.Separator)) {
		t.Fatal("droid config was written inside /workspace")
	}
	data, err := os.ReadFile(configPath)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(data), token) {
		t.Fatal("droid config leaked the session token")
	}
	var document struct {
		CustomModels []struct {
			Model    string `json:"model"`
			Provider string `json:"provider"`
			BaseURL  string `json:"baseUrl"`
			APIKey   string `json:"apiKey"`
		} `json:"customModels"`
	}
	if err := json.Unmarshal(data, &document); err != nil {
		t.Fatalf("droid config is not valid JSON: %v\n%s", err, data)
	}
	if len(document.CustomModels) != 2 {
		t.Fatalf("droid customModels = %d, want 2 anthropic/openai entries: %s", len(document.CustomModels), data)
	}
	wantModels := map[string]struct{ baseURL, apiKey string }{
		"anthropic": {"http://127.0.0.1:3129/llm/anthropic", "${ANTHROPIC_API_KEY}"},
		"openai":    {"http://127.0.0.1:3129/llm/openai/v1", "${OPENAI_API_KEY}"},
	}
	for _, model := range document.CustomModels {
		want, ok := wantModels[model.Provider]
		if !ok {
			t.Fatalf("unexpected custom model provider %q: %s", model.Provider, data)
		}
		if model.Model == "" {
			t.Errorf("custom model %s is missing a non-empty model name: %+v", model.Provider, model)
		}
		if model.BaseURL != want.baseURL || model.APIKey != want.apiKey {
			t.Errorf("custom model %s = %+v, want baseURL %q apiKey %q", model.Provider, model, want.baseURL, want.apiKey)
		}
	}

	homeSettings := filepath.Join(home, ".factory", "settings.json")
	homeData, err := os.ReadFile(homeSettings)
	if err != nil {
		t.Fatalf("factory settings were not installed into an empty HOME: %v", err)
	}
	if string(homeData) != string(data) {
		t.Fatal("installed HOME factory settings differ from generated config")
	}

	// Re-launching with a newly granted provider refreshes an unmodified
	// Beetle-managed HOME settings file.
	relaunch, err := resolveAgentLaunch("droid", nil, nil, []string{"anthropic"})
	if err != nil {
		t.Fatal(err)
	}
	stagedRelaunch := strings.ReplaceAll(relaunch.Script, "/run/beetle", runDir)
	stagedRelaunch = strings.ReplaceAll(stagedRelaunch, "/workspace", workspaceDir)
	runStagedCommand(t, stagedRelaunch, "/usr/bin/env", nil, env)
	refreshedData, err := os.ReadFile(homeSettings)
	if err != nil {
		t.Fatalf("read refreshed factory settings: %v", err)
	}
	if strings.Contains(string(refreshedData), "openai") || !strings.Contains(string(refreshedData), "anthropic") {
		t.Fatalf("unmodified Beetle-managed factory settings were not refreshed: %s", refreshedData)
	}

	// Revoking all BYOK grants removes an unmodified Beetle-managed HOME file.
	revoked, err := resolveAgentLaunch("droid", nil, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	stagedRevoked := strings.ReplaceAll(revoked.Script, "/run/beetle", runDir)
	stagedRevoked = strings.ReplaceAll(stagedRevoked, "/workspace", workspaceDir)
	runStagedCommand(t, stagedRevoked, "/usr/bin/env", nil, env)
	if _, err := os.Stat(homeSettings); !os.IsNotExist(err) {
		t.Fatalf("revoking BYOK grants left stale HOME factory settings: %v", err)
	}

	// Existing user settings must never be overwritten.
	existingHome := t.TempDir()
	if err := os.MkdirAll(filepath.Join(existingHome, ".factory"), 0o700); err != nil {
		t.Fatal(err)
	}
	existingPath := filepath.Join(existingHome, ".factory", "settings.json")
	if err := os.WriteFile(existingPath, []byte(`{"keep":true}`), 0o600); err != nil {
		t.Fatal(err)
	}
	staged, runDir, _ = stageGuestScript(t, launch.Script)
	writeGuestToken(t, runDir, token)
	runStagedCommand(t, staged, "/usr/bin/env", nil, []string{"HOME=" + existingHome, "PATH=/usr/bin:/bin"})
	after, err := os.ReadFile(existingPath)
	if err != nil || string(after) != `{"keep":true}` {
		t.Fatalf("existing factory settings were modified: %q, %v", after, err)
	}
}

func TestOfflineSandboxAttachesReadOnlyGuestBinaryWithoutSocketsOrProxy(t *testing.T) {
	harness := newTestHarness(t)
	repo := filepath.Join(harness.rootDir, "repo-offline-agent")
	initGitRepo(t, repo, map[string]string{"README.md": "offline\n"})

	created, err := harness.svcs.Sandbox.Create(t.Context(), CreateSandboxRequest{
		Name:     "offline-agent",
		RepoPath: repo,
		Profile:  "offline",
		Agent:    "claude",
	})
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	if created.Sandbox.Agent != "claude" {
		t.Fatalf("created view Agent = %q, want claude", created.Sandbox.Agent)
	}
	record, err := harness.state.Get(t.Context(), created.Sandbox.ID)
	if err != nil || record.Agent != "claude" {
		t.Fatalf("persisted Agent = %q, %v; want claude", record.Agent, err)
	}
	spec, ok := harness.rt.CreatedSpec(created.Sandbox.ContainerID)
	if !ok {
		t.Fatal("created container spec not found")
	}
	wantGuestBinary := filepath.Join(harness.rootDir, "guest")
	if spec.GuestBinaryPath != wantGuestBinary {
		t.Fatalf("offline spec.GuestBinaryPath = %q, want %q", spec.GuestBinaryPath, wantGuestBinary)
	}
	if spec.Network != runtime.NetworkNone || spec.ProxySocket != "" || spec.GatewaySocket != "" {
		t.Fatalf("offline sandbox gained network or sockets: %+v", spec)
	}
	if len(spec.Env) != 0 {
		t.Fatalf("offline sandbox should have no proxy env, got %v", spec.Env)
	}
	if len(harness.proxy.startCalls) != 0 {
		t.Fatalf("offline create started %d proxies, want 0", len(harness.proxy.startCalls))
	}
	for _, call := range harness.rt.ExecCalls() {
		if slices.Equal(call.Request.Command, []string{
			runtime.GuestHelperPath, "forward", "--proxy-sock", runtime.GuestProxySocket, "--gateway-sock", runtime.GuestGatewaySocket,
		}) {
			t.Fatal("offline create started a guest forwarder")
		}
		if slices.Contains(call.Request.Command, GuestCredentialTokenPath) {
			t.Fatal("offline create wrote a credential token")
		}
	}

	// Without a configured executable guest helper, offline creation still succeeds
	// without attaching one.
	harness.svcs.Sandbox.guestBinaryPath = ""
	plain, err := harness.svcs.Sandbox.Create(t.Context(), CreateSandboxRequest{
		Name: "offline-no-helper", RepoPath: repo, Profile: "offline",
	})
	if err != nil {
		t.Fatalf("Create without guest helper: %v", err)
	}
	plainSpec, ok := harness.rt.CreatedSpec(plain.Sandbox.ContainerID)
	if !ok || plainSpec.GuestBinaryPath != "" {
		t.Fatalf("offline sandbox without configured helper attached %q", plainSpec.GuestBinaryPath)
	}
}

func TestValidateCreateValidatesOptionalAgentAndPersistsIt(t *testing.T) {
	harness := newTestHarness(t)
	service := harness.svcs.Sandbox
	service.runtime = runtimeWithoutCreate{harness.rt}
	repo := filepath.Join(harness.rootDir, "repo-agent-validation")
	initGitRepo(t, repo, map[string]string{"README.md": "agent\n"})

	if problems, err := service.ValidateCreate(t.Context(), CreateSandboxRequest{RepoPath: repo, Agent: "claude"}); err != nil || len(problems) != 0 {
		t.Fatalf("ValidateCreate(valid agent) = %v, %v", problems, err)
	}
	problems, err := service.ValidateCreate(t.Context(), CreateSandboxRequest{RepoPath: repo, Agent: "not-an-agent"})
	if err != nil || len(problems) != 1 || !strings.Contains(problems["agent"], "INVALID_AGENT") {
		t.Fatalf("ValidateCreate(invalid agent) = %v, %v; want INVALID_AGENT on agent", problems, err)
	}
	for _, id := range registeredAgentIDs() {
		if !strings.Contains(problems["agent"], id) {
			t.Errorf("invalid agent message %q does not list %q", problems["agent"], id)
		}
	}
	_, err = service.Create(t.Context(), CreateSandboxRequest{RepoPath: repo, Agent: "not-an-agent"})
	if !hasErrorCode(err, "INVALID_AGENT") || domain.ExitCodeOf(err) != domain.ExitUsage {
		t.Fatalf("Create(invalid agent) = %v, want INVALID_AGENT exit usage", err)
	}
}

func TestCreateWithCredentialNeverLeaksSecretOrTokenIntoHostEnvOrArgv(t *testing.T) {
	harness := newTestHarness(t)
	ctx := t.Context()
	const rawSecret = "raw-host-keychain-secret-value"
	if err := harness.svcs.Credentials.Set(ctx, "work", "anthropic", domain.NewSecret(rawSecret)); err != nil {
		t.Fatal(err)
	}
	repo := filepath.Join(harness.rootDir, "repo-leak")
	initGitRepo(t, repo, map[string]string{"README.md": "leak\n"})
	created, err := harness.svcs.Sandbox.Create(ctx, CreateSandboxRequest{
		Name:           "leak-check",
		RepoPath:       repo,
		Profile:        "agent-only",
		ProxySocketDir: filepath.Join(harness.rootDir, "socks-leak"),
		Credentials:    []string{"work"},
		Agent:          "claude",
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(harness.proxy.startCalls) != 1 {
		t.Fatalf("proxy start calls = %d, want 1", len(harness.proxy.startCalls))
	}
	token := harness.proxy.startCalls[0].GatewaySessionToken.Expose()
	if token == "" {
		t.Fatal("test did not capture the gateway session token")
	}
	spec, ok := harness.rt.CreatedSpec(created.Sandbox.ContainerID)
	if !ok {
		t.Fatal("created container spec not found")
	}
	for key, value := range spec.Env {
		if strings.Contains(value, rawSecret) || strings.Contains(value, token) {
			t.Fatalf("ContainerSpec.Env[%s] leaked a secret or session token", key)
		}
	}
	for _, call := range harness.rt.ExecCalls() {
		for key, value := range call.Request.Env {
			if strings.Contains(value, rawSecret) || strings.Contains(value, token) {
				t.Fatalf("ExecRequest.Env[%s] leaked a secret or session token", key)
			}
		}
		for _, arg := range call.Request.Command {
			if strings.Contains(arg, rawSecret) || strings.Contains(arg, token) {
				t.Fatalf("ExecRequest.Command leaked a secret or session token: %q", arg)
			}
		}
	}

	launch, err := resolveAgentLaunch("claude", nil, []string{"--prompt", "hello"}, []string{"anthropic"})
	if err != nil {
		t.Fatal(err)
	}
	hostArgv := strings.Join(launch.Command, "\x00")
	if strings.Contains(hostArgv, rawSecret) || strings.Contains(hostArgv, token) {
		t.Fatal("agent launch argv leaked a secret or session token")
	}
}

func assertPOSIXShellSyntax(t *testing.T, script string) {
	t.Helper()
	cmd := exec.CommandContext(t.Context(), "/bin/sh", "-n", "-c", script)
	if output, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("/bin/sh syntax check failed: %v\n%s\nscript:\n%s", err, output, script)
	}
}

func stageGuestScript(t *testing.T, script string) (staged, runDir, workspaceDir string) {
	t.Helper()
	root := t.TempDir()
	runDir = filepath.Join(root, "run", "beetle")
	workspaceDir = filepath.Join(root, "workspace")
	if err := os.MkdirAll(runDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(workspaceDir, 0o755); err != nil {
		t.Fatal(err)
	}
	staged = strings.ReplaceAll(script, "/run/beetle", runDir)
	staged = strings.ReplaceAll(staged, "/workspace", workspaceDir)
	return staged, runDir, workspaceDir
}

func runGuestScript(t *testing.T, launch agentLaunch, env []string) (output, runDir, workspaceDir string) {
	t.Helper()
	staged, runDir, workspaceDir := stageGuestScript(t, launch.Script)
	output = runStagedScript(t, staged, launch, env)
	return output, runDir, workspaceDir
}

func runStagedScript(t *testing.T, staged string, launch agentLaunch, env []string) string {
	t.Helper()
	return runStagedCommand(t, staged, launch.Binary, launch.Args, env)
}

func runStagedCommand(t *testing.T, staged, binary string, args, env []string) string {
	t.Helper()
	argv := append([]string{"-c", staged, "--", binary}, args...)
	cmd := exec.CommandContext(t.Context(), "/bin/sh", argv...)
	cmd.Env = env
	output, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("staged launch script failed: %v\noutput: %s\nscript:\n%s", err, output, staged)
	}
	return string(output)
}

func writeGuestToken(t *testing.T, runDir, token string) {
	t.Helper()
	dir := filepath.Join(runDir, "credentials")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "session-token"), []byte(token), 0o600); err != nil {
		t.Fatal(err)
	}
}

func minimalGuestEnv(t *testing.T) []string {
	t.Helper()
	return []string{"HOME=" + t.TempDir(), "PATH=/usr/bin:/bin"}
}

func parseEnvOutput(output string) map[string]string {
	env := make(map[string]string)
	for _, line := range strings.Split(output, "\n") {
		key, value, ok := strings.Cut(line, "=")
		if ok {
			env[key] = value
		}
	}
	return env
}
