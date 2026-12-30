//go:build integration

package gates

import (
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/RabbITCybErSeC/beetle-box/internal/app"
	"github.com/RabbITCybErSeC/beetle-box/internal/config"
	"github.com/RabbITCybErSeC/beetle-box/internal/domain"
	"github.com/RabbITCybErSeC/beetle-box/internal/policy"
	"github.com/RabbITCybErSeC/beetle-box/internal/proxy"
	"github.com/RabbITCybErSeC/beetle-box/internal/runtime"
	"github.com/RabbITCybErSeC/beetle-box/internal/runtime/runtimetest"
	"github.com/RabbITCybErSeC/beetle-box/internal/secrets"
	"github.com/RabbITCybErSeC/beetle-box/internal/secrets/secretstest"
	"github.com/RabbITCybErSeC/beetle-box/internal/state"
	"github.com/RabbITCybErSeC/beetle-box/internal/workspace"
)

const (
	gateAnthropicSecret = "sk-ant-agent-gate-secret-001"
	gateOpenAISecret    = "sk-openai-agent-gate-secret-002"
	gateGeminiSecret    = "gemini-agent-gate-secret-003"
)

var gateProviderSecrets = map[string]string{
	"api.anthropic.com":                 gateAnthropicSecret,
	"api.openai.com":                    gateOpenAISecret,
	"generativelanguage.googleapis.com": gateGeminiSecret,
}

type gateProviderResolver struct{}

func (gateProviderResolver) LookupNetIP(_ context.Context, _, host string) ([]netip.Addr, error) {
	if _, ok := gateProviderSecrets[host]; !ok {
		return nil, fmt.Errorf("agent gate fixture does not resolve %q", host)
	}
	return []netip.Addr{netip.MustParseAddr("93.184.216.34")}, nil
}

type gateUpstreamRequest struct {
	host               string
	path               string
	xAPIKey            string
	authorization      string
	xGoogAPIKey        string
	gatewayTokenHeader string
}

type gateProviderUpstream struct {
	mu               sync.Mutex
	sessionToken     string
	requests         []gateUpstreamRequest
	badAuthResponses int
}

func (fixture *gateProviderUpstream) setSessionToken(token string) {
	fixture.mu.Lock()
	defer fixture.mu.Unlock()
	fixture.sessionToken = token
}

func (fixture *gateProviderUpstream) handler(writer http.ResponseWriter, request *http.Request) {
	host := request.Host
	if stripped, _, err := net.SplitHostPort(host); err == nil {
		host = stripped
	}
	secret, knownHost := gateProviderSecrets[host]

	fixture.mu.Lock()
	fixture.requests = append(fixture.requests, gateUpstreamRequest{
		host:               host,
		path:               request.URL.Path,
		xAPIKey:            request.Header.Get("X-Api-Key"),
		authorization:      request.Header.Get("Authorization"),
		xGoogAPIKey:        request.Header.Get("x-goog-api-key"),
		gatewayTokenHeader: request.Header.Get("X-Beetle-Gateway-Token"),
	})
	sessionToken := fixture.sessionToken
	fixture.mu.Unlock()

	authorized := knownHost
	switch host {
	case "api.anthropic.com":
		authorized = authorized && request.Header.Get("X-Api-Key") == secret &&
			request.Header.Get("Authorization") == "" && request.Header.Get("x-goog-api-key") == ""
	case "api.openai.com":
		authorized = authorized && request.Header.Get("Authorization") == "Bearer "+secret &&
			request.Header.Get("X-Api-Key") == "" && request.Header.Get("x-goog-api-key") == ""
	case "generativelanguage.googleapis.com":
		authorized = authorized && request.Header.Get("x-goog-api-key") == secret &&
			request.Header.Get("X-Api-Key") == "" && request.Header.Get("Authorization") == ""
	}
	if request.Header.Get("X-Beetle-Gateway-Token") != "" {
		authorized = false
	}
	if !authorized {
		fixture.mu.Lock()
		fixture.badAuthResponses++
		fixture.mu.Unlock()
		http.Error(writer, "fixture rejected upstream authentication", http.StatusUnauthorized)
		return
	}

	// Deliberately echo both the provider secret and the gateway session token in
	// headers and body so the gateway's response redaction is exercised end-to-end.
	writer.Header().Set("Content-Type", "text/plain")
	writer.Header().Set("X-Safe", "keep-me")
	writer.Header().Set("X-Echo-Secret", secret+"-echo")
	writer.Header().Set("X-Echo-Session", sessionToken+"-echo")
	_, _ = fmt.Fprintf(writer, "fixture body secret=%s session=%s\n", secret, sessionToken)
}

func (fixture *gateProviderUpstream) snapshot() ([]gateUpstreamRequest, string, int) {
	fixture.mu.Lock()
	defer fixture.mu.Unlock()
	return slices.Clone(fixture.requests), fixture.sessionToken, fixture.badAuthResponses
}

type gateShortRoot struct {
	root       string
	dataDir    string
	configDir  string
	socketRoot string
	guestBin   string
}

func newGateShortRoot(t *testing.T, prefix string) gateShortRoot {
	t.Helper()
	root, err := os.MkdirTemp("", prefix)
	if err != nil {
		t.Fatalf("MkdirTemp: %v", err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(root) })
	fixture := gateShortRoot{
		root:       root,
		dataDir:    filepath.Join(root, "data"),
		configDir:  filepath.Join(root, "config"),
		socketRoot: filepath.Join(root, "sock"),
		guestBin:   filepath.Join(root, "beetle-guest"),
	}
	for _, dir := range []string{fixture.dataDir, fixture.configDir, fixture.socketRoot} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatalf("MkdirAll(%s): %v", dir, err)
		}
	}
	if err := os.WriteFile(fixture.guestBin, nil, 0o700); err != nil {
		t.Fatalf("write guest binary marker: %v", err)
	}
	return fixture
}

func gateContainsAnySecret(text string, secrets []string) string {
	for _, secret := range secrets {
		if secret != "" && strings.Contains(text, secret) {
			return secret
		}
	}
	return ""
}

func TestGateAgentMultiProviderGatewayIsolation(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 60*time.Second)
	defer cancel()

	root := newGateShortRoot(t, "bag")

	upstreamFixture := &gateProviderUpstream{}
	upstream := httptest.NewTLSServer(http.HandlerFunc(upstreamFixture.handler))
	defer upstream.Close()
	roots := x509.NewCertPool()
	roots.AddCert(upstream.Certificate())

	repoDir := initFixtureRepo(t)
	secretStore := secretstest.NewFakeStore()
	for name, provider := range map[string]struct {
		provider string
		secret   string
	}{
		"claude-work": {provider: "anthropic", secret: gateAnthropicSecret},
		"codex-work":  {provider: "openai", secret: gateOpenAISecret},
		"gemini-work": {provider: "gemini", secret: gateGeminiSecret},
	} {
		ref := secrets.SecretRef{Scope: secrets.CredentialScope, Name: name, Provider: provider.provider}
		if err := secretStore.Set(ctx, ref, domain.NewSecret(provider.secret)); err != nil {
			t.Fatalf("store credential %s: %v", name, err)
		}
	}

	eventSink, err := state.NewFileEventSink(root.dataDir)
	if err != nil {
		t.Fatalf("NewFileEventSink: %v", err)
	}
	store, err := state.NewFileStore(root.dataDir)
	if err != nil {
		t.Fatalf("NewFileStore: %v", err)
	}
	controller := proxy.NewSocketController(
		proxy.WithControllerSecrets(secretStore),
		proxy.WithControllerEventSink(eventSink),
		proxy.WithControllerUpstreamTLSConfig(&tls.Config{
			RootCAs:    roots,
			ServerName: upstream.Certificate().DNSNames[0],
		}),
		proxy.WithControllerSafeDialerOptions(
			proxy.WithResolver(gateProviderResolver{}),
			proxy.WithRawDial(func(ctx context.Context, network, _ string) (net.Conn, error) {
				return (&net.Dialer{}).DialContext(ctx, network, upstream.Listener.Addr().String())
			}),
		),
	)

	rt := runtimetest.NewFakeRuntime()
	rt.SetExecHandler(func(_ context.Context, _ string, req runtime.ExecRequest) (int, error) {
		if len(req.Command) >= 3 && req.Command[0] == "/bin/sh" &&
			strings.Contains(req.Command[2], app.GuestCredentialTokenPath) {
			raw, readErr := io.ReadAll(req.Stdin)
			if readErr != nil {
				return 1, readErr
			}
			upstreamFixture.setSessionToken(string(raw))
			return 0, nil
		}
		if req.Stdin != nil {
			_, _ = io.Copy(io.Discard, req.Stdin)
		}
		return 0, nil
	})

	services, err := app.NewServices(app.Dependencies{
		Runtime:         rt,
		Policy:          policy.NewEngine(),
		Proxy:           controller,
		Secrets:         secretStore,
		Workspace:       workspace.NewLocalManager(filepath.Join(root.root, "workspace")),
		Config:          config.NewFileStore(root.configDir),
		State:           store,
		Events:          eventSink,
		ProxySocketRoot: root.socketRoot,
		GuestBinaryPath: root.guestBin,
	})
	if err != nil {
		t.Fatalf("NewServices: %v", err)
	}

	created, err := services.Sandbox.Create(ctx, app.CreateSandboxRequest{
		Name:           "agent-gate-k1",
		RepoPath:       repoDir,
		Profile:        "agent-only",
		ProxySocketDir: root.socketRoot,
		Credentials:    []string{"claude-work", "codex-work", "gemini-work"},
	})
	if err != nil {
		t.Fatalf("Create sandbox: %v", err)
	}
	sandboxID := created.Sandbox.ID
	t.Cleanup(func() {
		_ = controller.Stop(context.Background(), sandboxID)
	})

	reqs, sessionToken, badAuth := upstreamFixture.snapshot()
	if len(reqs) != 0 || badAuth != 0 {
		t.Fatalf("unexpected upstream traffic before gateway requests: %+v", reqs)
	}
	if sessionToken == "" {
		t.Fatal("fake guest did not capture the gateway session token written via stdin")
	}
	allSecrets := []string{gateAnthropicSecret, gateOpenAISecret, gateGeminiSecret, sessionToken}

	spec, ok := rt.CreatedSpec(created.Sandbox.ContainerID)
	if !ok {
		t.Fatalf("created container spec for %q not found", created.Sandbox.ContainerID)
	}
	for key, value := range spec.Env {
		if leaked := gateContainsAnySecret(value, allSecrets); leaked != "" {
			t.Fatalf("ContainerSpec.Env[%s] leaked a raw secret or session token", key)
		}
	}
	for _, arg := range spec.Command {
		if leaked := gateContainsAnySecret(arg, allSecrets); leaked != "" {
			t.Fatalf("ContainerSpec.Command leaked a raw secret or session token: %q", arg)
		}
	}
	tokenWriteSeen := false
	for _, call := range rt.ExecCalls() {
		for key, value := range call.Request.Env {
			if leaked := gateContainsAnySecret(value, allSecrets); leaked != "" {
				t.Fatalf("ExecRequest.Env[%s] leaked a raw secret or session token", key)
			}
		}
		joined := strings.Join(call.Request.Command, "\x00")
		if leaked := gateContainsAnySecret(joined, allSecrets); leaked != "" {
			t.Fatalf("ExecRequest.Command leaked a raw secret or session token: %v", call.Request.Command)
		}
		if len(call.Request.Command) >= 3 && call.Request.Command[0] == "/bin/sh" &&
			strings.Contains(call.Request.Command[2], app.GuestCredentialTokenPath) {
			tokenWriteSeen = true
		}
	}
	if !tokenWriteSeen {
		t.Fatal("gateway token was not installed into the guest through stdin")
	}

	client := &http.Client{Transport: &http.Transport{
		DisableKeepAlives: true,
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			return (&net.Dialer{}).DialContext(ctx, "unix", created.Sandbox.GatewaySocket)
		},
	}}
	providerRequests := []struct {
		name        string
		method      string
		path        string
		headerName  string
		headerValue string
	}{
		{name: "anthropic", method: http.MethodPost, path: "/llm/anthropic/v1/messages",
			headerName: "X-Api-Key", headerValue: sessionToken},
		{name: "openai", method: http.MethodGet, path: "/llm/openai/v1/models",
			headerName: "Authorization", headerValue: "Bearer " + sessionToken},
		{name: "gemini", method: http.MethodGet, path: "/llm/gemini/v1beta/models",
			headerName: "x-goog-api-key", headerValue: sessionToken},
	}
	for _, tc := range providerRequests {
		var body io.Reader
		if tc.method == http.MethodPost {
			body = strings.NewReader("{}")
		}
		request, requestErr := http.NewRequestWithContext(ctx, tc.method, "http://gateway"+tc.path, body)
		if requestErr != nil {
			t.Fatalf("%s request: %v", tc.name, requestErr)
		}
		request.Header.Set(tc.headerName, tc.headerValue)
		response, doErr := client.Do(request)
		if doErr != nil {
			t.Fatalf("%s gateway request: %v", tc.name, doErr)
		}
		responseBody, readErr := io.ReadAll(response.Body)
		_ = response.Body.Close()
		if readErr != nil {
			t.Fatalf("%s read response: %v", tc.name, readErr)
		}
		if response.StatusCode != http.StatusOK {
			t.Fatalf("%s gateway status = %d, want 200 (body=%s)", tc.name, response.StatusCode, responseBody)
		}
		const wantBody = "fixture body secret=[REDACTED] session=[REDACTED]\n"
		if string(responseBody) != wantBody {
			t.Fatalf("%s response body = %q, want %q", tc.name, responseBody, wantBody)
		}
		if leaked := gateContainsAnySecret(string(responseBody), allSecrets); leaked != "" {
			t.Fatalf("%s response body leaked a secret or session token", tc.name)
		}
		for headerName, values := range response.Header {
			joined := strings.Join(values, "\n")
			if leaked := gateContainsAnySecret(headerName+"\n"+joined, allSecrets); leaked != "" {
				t.Fatalf("%s response header %s leaked a secret or session token", tc.name, headerName)
			}
		}
		if response.Header.Get("X-Safe") != "keep-me" {
			t.Fatalf("%s response lost unrelated X-Safe header", tc.name)
		}
	}

	unauthorized, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://gateway/llm/openai/v1/models", nil)
	if err != nil {
		t.Fatal(err)
	}
	unauthorized.Header.Set("Authorization", "Bearer wrong-session-token")
	response, err := client.Do(unauthorized)
	if err != nil {
		t.Fatalf("wrong-token gateway request: %v", err)
	}
	_, _ = io.Copy(io.Discard, response.Body)
	_ = response.Body.Close()
	if response.StatusCode != http.StatusUnauthorized {
		t.Fatalf("wrong session token status = %d, want 401", response.StatusCode)
	}

	reqs, _, badAuth = upstreamFixture.snapshot()
	if badAuth != 0 {
		t.Fatalf("upstream rejected %d gateway-authenticated requests", badAuth)
	}
	if len(reqs) != 3 {
		t.Fatalf("upstream request count = %d, want 3 (wrong-token request must not reach upstream)", len(reqs))
	}
	wantUpstream := []gateUpstreamRequest{
		{
			host: "api.anthropic.com", path: "/v1/messages",
			xAPIKey: gateAnthropicSecret,
		},
		{
			host: "api.openai.com", path: "/v1/models",
			authorization: "Bearer " + gateOpenAISecret,
		},
		{
			host: "generativelanguage.googleapis.com", path: "/v1beta/models",
			xGoogAPIKey: gateGeminiSecret,
		},
	}
	for index, want := range wantUpstream {
		if reqs[index] != want {
			t.Fatalf("upstream request[%d] = %+v, want %+v", index, reqs[index], want)
		}
	}

	activity, err := services.Sandbox.Activity(ctx, sandboxID, 200)
	if err != nil {
		t.Fatalf("Activity: %v", err)
	}
	encodedActivity, err := json.Marshal(activity)
	if err != nil {
		t.Fatalf("marshal activity: %v", err)
	}
	if leaked := gateContainsAnySecret(string(encodedActivity), allSecrets); leaked != "" {
		t.Fatal("sandbox activity events leaked a raw secret or session token")
	}
	allowedEvents, authFailedEvents := 0, 0
	for _, event := range activity {
		switch event.Kind {
		case "egress_allowed":
			allowedEvents++
		case "gateway_auth_failed":
			authFailedEvents++
		}
	}
	if allowedEvents != 3 || authFailedEvents != 1 {
		t.Fatalf("activity events = %d egress_allowed, %d gateway_auth_failed; want 3 and 1", allowedEvents, authFailedEvents)
	}
	eventsJSONL, err := os.ReadFile(filepath.Join(root.dataDir, "sandboxes", sandboxID, "events.jsonl"))
	if err != nil {
		t.Fatalf("read events.jsonl: %v", err)
	}
	if leaked := gateContainsAnySecret(string(eventsJSONL), allSecrets); leaked != "" {
		t.Fatal("events.jsonl leaked a raw secret or session token")
	}

	bundlePath := filepath.Join(root.root, "bundle.json")
	bundle, err := services.Doctor.SupportBundle(ctx, app.BundleRequest{SandboxID: sandboxID, OutputPath: bundlePath})
	if err != nil {
		t.Fatalf("SupportBundle: %v", err)
	}
	if leaked := gateContainsAnySecret(bundle.PayloadJSON, allSecrets); leaked != "" {
		t.Fatal("doctor support bundle payload leaked a raw secret or session token")
	}
	writtenBundle, err := os.ReadFile(bundlePath)
	if err != nil {
		t.Fatalf("read written support bundle: %v", err)
	}
	if leaked := gateContainsAnySecret(string(writtenBundle), allSecrets); leaked != "" {
		t.Fatal("written doctor support bundle leaked a raw secret or session token")
	}

	t.Log("Agent K1 gate: anthropic/openai/gemini upstreams received only their provisioned secrets; responses, guest env, events and support bundle disclosed no raw secret or session token")
}

type gateSessionState struct {
	sock     string
	exitFile string
	phase    string
	exitCode *int
}

type gateAttachAction struct {
	kind     string
	exitCode int
	output   string
}

type gateAgentGuest struct {
	mu              sync.Mutex
	sessions        map[string]*gateSessionState
	preflightAgents []string
	superviseCalls  []runtime.ExecRequest
	attachCalls     []runtime.ExecRequest
	attachActions   []gateAttachAction
	probeCalls      int
}

func (guest *gateAgentGuest) setAttachActions(actions ...gateAttachAction) {
	guest.mu.Lock()
	defer guest.mu.Unlock()
	guest.attachActions = slices.Clone(actions)
}

func (guest *gateAgentGuest) markExited(containerID string, code int) {
	guest.mu.Lock()
	defer guest.mu.Unlock()
	session := guest.sessions[containerID]
	if session == nil {
		panic("agent gate fake session not found")
	}
	session.phase = "exited"
	exitCode := code
	session.exitCode = &exitCode
}

func (guest *gateAgentGuest) counts() (preflight, supervise, attach, probe int) {
	guest.mu.Lock()
	defer guest.mu.Unlock()
	return len(guest.preflightAgents), len(guest.superviseCalls), len(guest.attachCalls), guest.probeCalls
}

func (guest *gateAgentGuest) preflightList() []string {
	guest.mu.Lock()
	defer guest.mu.Unlock()
	return slices.Clone(guest.preflightAgents)
}

func (guest *gateAgentGuest) superviseList() []runtime.ExecRequest {
	guest.mu.Lock()
	defer guest.mu.Unlock()
	return slices.Clone(guest.superviseCalls)
}

func (guest *gateAgentGuest) attachList() []runtime.ExecRequest {
	guest.mu.Lock()
	defer guest.mu.Unlock()
	return slices.Clone(guest.attachCalls)
}

func (guest *gateAgentGuest) handle(_ context.Context, containerID string, req runtime.ExecRequest) (int, error) {
	guest.mu.Lock()
	defer guest.mu.Unlock()
	if len(req.Command) == 0 {
		return 0, nil
	}
	if req.Command[0] == "test" && len(req.Command) == 3 && req.Command[1] == "-x" && req.Command[2] == runtime.GuestHelperPath {
		return 0, nil
	}
	if req.Command[0] == "tar" {
		if req.Stdin != nil {
			_, _ = io.Copy(io.Discard, req.Stdin)
		}
		return 0, nil
	}
	if req.Command[0] == runtime.GuestHelperPath && len(req.Command) >= 2 {
		switch req.Command[1] {
		case "preflight":
			guest.preflightAgents = append(guest.preflightAgents, gateFlagValue(req.Command[2:], "--agent"))
			if req.Stdout != nil {
				_, _ = io.WriteString(req.Stdout, "preflight: ok\n")
			}
			return 0, nil
		case "supervise":
			copied := req
			copied.Command = slices.Clone(req.Command)
			guest.superviseCalls = append(guest.superviseCalls, copied)
			sock := gateFlagValue(req.Command[2:], "--session-sock")
			exitFile := gateFlagValue(req.Command[2:], "--exit-file")
			if sock == "" || exitFile == "" {
				return 2, nil
			}
			guest.sessions[containerID] = &gateSessionState{sock: sock, exitFile: exitFile, phase: "running"}
			return 0, nil
		case "attach":
			copied := req
			copied.Command = slices.Clone(req.Command)
			guest.attachCalls = append(guest.attachCalls, copied)
			sock := gateFlagValue(req.Command[2:], "--session-sock")
			session := guest.sessions[containerID]
			if session == nil || session.sock != sock || len(guest.attachActions) == 0 {
				return 1, nil
			}
			action := guest.attachActions[0]
			guest.attachActions = guest.attachActions[1:]
			if req.Stdout != nil && action.output != "" {
				_, _ = io.WriteString(req.Stdout, action.output)
			}
			if action.kind == "exit" {
				code := action.exitCode
				session.phase = "exited"
				session.exitCode = &code
				return code, nil
			}
			return 0, nil
		}
	}
	if req.Command[0] == "/bin/sh" && len(req.Command) == 3 && strings.Contains(req.Command[2], "echo RUNNING") {
		guest.probeCalls++
		session := guest.sessions[containerID]
		if session == nil || session.phase == "gone" {
			if req.Stdout != nil {
				_, _ = io.WriteString(req.Stdout, "GONE\n")
			}
			return 0, nil
		}
		switch session.phase {
		case "running":
			if req.Stdout != nil {
				_, _ = io.WriteString(req.Stdout, "RUNNING\n")
			}
		case "exited":
			code := 0
			if session.exitCode != nil {
				code = *session.exitCode
			}
			if req.Stdout != nil {
				_, _ = fmt.Fprintf(req.Stdout, `{"pid":123,"command":["claude"],"exit_code":%d}`+"\n", code)
			}
		}
		return 0, nil
	}
	if req.Stdin != nil {
		_, _ = io.Copy(io.Discard, req.Stdin)
	}
	return 0, nil
}

func gateFlagValue(args []string, name string) string {
	for index := 0; index+1 < len(args); index++ {
		if args[index] == name {
			return args[index+1]
		}
	}
	return ""
}

type gateNoopProxyController struct{}

func (gateNoopProxyController) Start(context.Context, proxy.StartConfig) (proxy.Handle, error) {
	return proxy.Handle{}, errors.New("offline agent gate must not start a proxy")
}

func (gateNoopProxyController) Stop(context.Context, string) error { return nil }

func (gateNoopProxyController) Status(context.Context, string) (proxy.ProxyStatus, error) {
	return proxy.ProxyStatus{}, nil
}

func (gateNoopProxyController) NarrowPolicy(context.Context, string, []string) error {
	return errors.New("offline agent gate must not narrow a proxy")
}

func TestGateAgentSupervisedSessionLifecycle(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 60*time.Second)
	defer cancel()

	root := newGateShortRoot(t, "bas")
	repoDir := initFixtureRepo(t)

	rt := runtimetest.NewFakeRuntime()
	guest := &gateAgentGuest{sessions: make(map[string]*gateSessionState)}
	rt.SetExecHandler(guest.handle)
	secretStore := secretstest.NewFakeStore()
	eventSink, err := state.NewFileEventSink(root.dataDir)
	if err != nil {
		t.Fatalf("NewFileEventSink: %v", err)
	}
	store, err := state.NewFileStore(root.dataDir)
	if err != nil {
		t.Fatalf("NewFileStore: %v", err)
	}
	services, err := app.NewServices(app.Dependencies{
		Runtime:         rt,
		Policy:          policy.NewEngine(),
		Proxy:           gateNoopProxyController{},
		Secrets:         secretStore,
		Workspace:       workspace.NewLocalManager(filepath.Join(root.root, "workspace")),
		Config:          config.NewFileStore(root.configDir),
		State:           store,
		Events:          eventSink,
		ProxySocketRoot: root.socketRoot,
		GuestBinaryPath: root.guestBin,
	})
	if err != nil {
		t.Fatalf("NewServices: %v", err)
	}

	created, err := services.Sandbox.Create(ctx, app.CreateSandboxRequest{
		Name: "agent-gate-session", RepoPath: repoDir, Profile: "offline", Agent: "claude",
	})
	if err != nil {
		t.Fatalf("Create sandbox: %v", err)
	}
	sandboxID := created.Sandbox.ID
	containerID := created.Sandbox.ContainerID
	const prompt = "gate prompt that must not appear in events"

	started, err := services.Agents.StartSession(ctx, app.StartAgentRequest{
		SandboxID: sandboxID, Agent: "claude", Args: []string{"--prompt", prompt},
	})
	if err != nil {
		t.Fatalf("StartSession: %v", err)
	}
	if started.Agent != "claude" || !strings.HasPrefix(started.SessionID, "ag-") ||
		started.SessionPhase != "running" || started.SessionExitCode != nil {
		t.Fatalf("StartSession view = %+v", started)
	}
	if want := "/run/beetle/sessions/" + started.SessionID + ".sock"; started.SessionSock != want {
		t.Fatalf("SessionSock = %q, want %q", started.SessionSock, want)
	}
	if want := "/run/beetle/sessions/" + started.SessionID + ".exit"; started.SessionExitFile != want {
		t.Fatalf("SessionExitFile = %q, want %q", started.SessionExitFile, want)
	}

	preflight, supervise, attachCount, _ := guest.counts()
	if preflight != 1 || supervise != 1 || attachCount != 0 {
		t.Fatalf("guest calls after start = preflight %d supervise %d attach %d, want 1/1/0", preflight, supervise, attachCount)
	}
	if got := guest.preflightList(); !slices.Equal(got, []string{"claude"}) {
		t.Fatalf("preflight agents = %v, want [claude]", got)
	}
	superviseCalls := guest.superviseList()
	if len(superviseCalls) != 1 || !superviseCalls[0].Detach {
		t.Fatalf("supervise call = %+v, want one detached call", superviseCalls)
	}
	wantPrefix := []string{
		runtime.GuestHelperPath, "supervise",
		"--session-sock", started.SessionSock,
		"--exit-file", started.SessionExitFile,
		"--pty", "--", "/bin/sh", "-c",
	}
	superviseCommand := superviseCalls[0].Command
	if len(superviseCommand) != len(wantPrefix)+5 ||
		!slices.Equal(superviseCommand[:len(wantPrefix)], wantPrefix) ||
		superviseCommand[len(wantPrefix)+1] != "--" ||
		superviseCommand[len(wantPrefix)+2] != "claude" ||
		superviseCommand[len(wantPrefix)+3] != "--prompt" ||
		superviseCommand[len(wantPrefix)+4] != prompt {
		t.Fatalf("supervise command = %v, want preflight-safe launch wrapper for claude", superviseCommand)
	}

	activities, err := services.Sandbox.Activity(ctx, sandboxID, 100)
	if err != nil {
		t.Fatalf("Activity: %v", err)
	}
	encodedActivity, err := json.Marshal(activities)
	if err != nil {
		t.Fatalf("marshal activity: %v", err)
	}
	if strings.Contains(string(encodedActivity), prompt) {
		t.Fatal("agent.started event leaked user-supplied agent arguments")
	}
	startedEvents := 0
	for _, event := range activities {
		if event.Kind == "agent.started" {
			startedEvents++
		}
	}
	if startedEvents != 1 {
		t.Fatalf("agent.started events = %d, want 1", startedEvents)
	}

	guest.setAttachActions(
		gateAttachAction{kind: "detach", output: "scrollback: initial output\n"},
		gateAttachAction{kind: "exit", exitCode: 7, output: "final output line\n"},
	)

	var detachedOut, detachedErr bytes.Buffer
	detached, err := services.Agents.AttachSession(ctx, app.AttachAgentRequest{
		SandboxID: sandboxID,
		Stdin:     strings.NewReader("user input\n"),
		Stdout:    &detachedOut,
		Stderr:    &detachedErr,
	})
	if err != nil {
		t.Fatalf("first AttachSession(detach): %v", err)
	}
	if detached.SessionPhase != "running" || detached.SessionExitCode != nil {
		t.Fatalf("detach view = %+v, want running", detached)
	}
	if detachedOut.String() != "scrollback: initial output\n" {
		t.Fatalf("detach output = %q", detachedOut.String())
	}
	attachCalls := guest.attachList()
	if len(attachCalls) != 1 {
		t.Fatalf("attach calls after detach = %d, want 1", len(attachCalls))
	}
	firstAttach := attachCalls[0]
	if !firstAttach.TTY || firstAttach.Stdin == nil || firstAttach.Stdout == nil || firstAttach.Stderr == nil {
		t.Fatalf("attach Exec request missing TTY/stdio: %+v", firstAttach)
	}
	if want := []string{runtime.GuestHelperPath, "attach", "--session-sock", started.SessionSock}; !slices.Equal(firstAttach.Command, want) {
		t.Fatalf("attach command = %v, want %v", firstAttach.Command, want)
	}

	var finalOut, finalErr bytes.Buffer
	exited, err := services.Agents.AttachSession(ctx, app.AttachAgentRequest{
		SandboxID: sandboxID,
		Stdout:    &finalOut,
		Stderr:    &finalErr,
	})
	if err != nil {
		t.Fatalf("reattach until exit: %v", err)
	}
	if exited.SessionPhase != "exited" || exited.SessionExitCode == nil || *exited.SessionExitCode != 7 {
		t.Fatalf("reattach view = %+v, want exited code 7", exited)
	}
	if finalOut.String() != "final output line\n" {
		t.Fatalf("reattach output = %q", finalOut.String())
	}
	if attachCalls := guest.attachList(); len(attachCalls) != 2 {
		t.Fatalf("attach calls after reattach = %d, want 2", len(attachCalls))
	}

	_, err = services.Agents.AttachSession(ctx, app.AttachAgentRequest{SandboxID: sandboxID})
	var appErr *domain.AppError
	if !errors.As(err, &appErr) || appErr.Code != "AGENT_SESSION_EXITED" || !strings.Contains(err.Error(), "7") {
		t.Fatalf("AttachSession(exited) = %v, want AGENT_SESSION_EXITED with code 7", err)
	}
	if attachCalls := guest.attachList(); len(attachCalls) != 2 {
		t.Fatalf("attach on exited session invoked attach: %d calls", len(attachCalls))
	}

	beforeProbes := len(rt.ExecCalls())
	inspected, err := services.Sandbox.Inspect(ctx, sandboxID)
	if err != nil || inspected.SessionPhase != "exited" || inspected.SessionExitCode == nil || *inspected.SessionExitCode != 7 {
		t.Fatalf("Inspect(exited) = %+v, %v; want exited code 7", inspected, err)
	}
	listed, err := services.Sandbox.List(ctx)
	if err != nil || len(listed) != 1 || listed[0].SessionPhase != "exited" ||
		listed[0].SessionExitCode == nil || *listed[0].SessionExitCode != 7 {
		t.Fatalf("List(exited) = %+v, %v; want exited code 7", listed, err)
	}
	if got := len(rt.ExecCalls()) - beforeProbes; got != 0 {
		t.Fatalf("Inspect/List of exited session ran %d guest probes, want 0", got)
	}
	status, err := services.Agents.SessionStatus(ctx, sandboxID)
	if err != nil || status.SessionPhase != "exited" || status.SessionExitCode == nil || *status.SessionExitCode != 7 {
		t.Fatalf("SessionStatus(exited) = %+v, %v; want exited code 7", status, err)
	}

	replacement, err := services.Agents.StartSession(ctx, app.StartAgentRequest{SandboxID: sandboxID, Agent: "claude"})
	if err != nil {
		t.Fatalf("StartSession after exit: %v", err)
	}
	if replacement.SessionID == started.SessionID || replacement.SessionPhase != "running" {
		t.Fatalf("replacement session = %+v, want a new running session", replacement)
	}
	guest.markExited(containerID, 42)

	beforeProbes = len(rt.ExecCalls())
	inspected, err = services.Sandbox.Inspect(ctx, sandboxID)
	if err != nil || inspected.SessionPhase != "exited" || inspected.SessionExitCode == nil || *inspected.SessionExitCode != 42 {
		t.Fatalf("Inspect(reconciled exit 42) = %+v, %v", inspected, err)
	}
	if got := len(rt.ExecCalls()) - beforeProbes; got != 1 {
		t.Fatalf("Inspect reconciling exited session ran %d guest probes, want 1", got)
	}
	beforeProbes = len(rt.ExecCalls())
	listed, err = services.Sandbox.List(ctx)
	if err != nil || len(listed) != 1 || listed[0].SessionExitCode == nil || *listed[0].SessionExitCode != 42 {
		t.Fatalf("List(reconciled exit 42) = %+v, %v", listed, err)
	}
	if got := len(rt.ExecCalls()) - beforeProbes; got != 0 {
		t.Fatalf("List after reconciliation ran %d guest probes, want 0", got)
	}

	stopped, err := services.Sandbox.Stop(ctx, sandboxID)
	if err != nil {
		t.Fatalf("Stop: %v", err)
	}
	if stopped.Agent != "claude" || stopped.SessionID != "" || stopped.SessionSock != "" ||
		stopped.SessionExitFile != "" || stopped.SessionPhase != "" || stopped.SessionExitCode != nil {
		t.Fatalf("Stop did not clear active session metadata while preserving agent: %+v", stopped)
	}

	t.Log("Agent session gate: preflight + supervise -> detach -> reattach -> exit code 7 captured; out-of-band exit 42 reconciled with bounded single-probe state updates")
}
