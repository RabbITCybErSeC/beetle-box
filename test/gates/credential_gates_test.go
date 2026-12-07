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
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/RabbITCybErSeC/beetle-box/internal/app"
	"github.com/RabbITCybErSeC/beetle-box/internal/config"
	"github.com/RabbITCybErSeC/beetle-box/internal/domain"
	"github.com/RabbITCybErSeC/beetle-box/internal/policy"
	"github.com/RabbITCybErSeC/beetle-box/internal/proxy"
	"github.com/RabbITCybErSeC/beetle-box/internal/runtime"
	"github.com/RabbITCybErSeC/beetle-box/internal/runtime/applecli"
	"github.com/RabbITCybErSeC/beetle-box/internal/secrets/secretstest"
	"github.com/RabbITCybErSeC/beetle-box/internal/state"
	"github.com/RabbITCybErSeC/beetle-box/internal/workspace"
)

type localCredentialResolver struct{}

func (localCredentialResolver) LookupNetIP(_ context.Context, _, host string) ([]netip.Addr, error) {
	if host != "api.openai.com" {
		return nil, errors.New("test resolver permits only the fixture provider")
	}
	return []netip.Addr{netip.MustParseAddr("93.184.216.34")}, nil
}

func TestGateG4CredentialGrantAndLiveRevoke(t *testing.T) {
	env := newGateEnv(t)
	ctx, cancel := context.WithTimeout(t.Context(), 90*time.Second)
	defer cancel()
	dataDir, err := os.MkdirTemp("", "bcg")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dataDir) })
	id := "bbtest-" + strings.TrimPrefix(filepath.Base(dataDir), "bcg")
	runDir := filepath.Join(dataDir, "run", id)
	guestBinary := filepath.Join(filepath.Dir(env.binPath), "beetle-guest-linux-arm64")
	build := exec.CommandContext(ctx, "go", "build", "-o", guestBinary, "./cmd/beetle-guest")
	build.Dir = filepath.Join("..", "..")
	build.Env = append(os.Environ(), "GOOS=linux", "GOARCH=arm64", "CGO_ENABLED=0")
	if output, err := build.CombinedOutput(); err != nil {
		t.Fatalf("build guest fixture: %v, %s", err, output)
	}

	const dummy = "dummy-fake-local-upstream-key"
	var received atomic.Int32
	upstream := httptest.NewTLSServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		if request.Header.Get("Authorization") != "Bearer "+dummy || request.URL.Path != "/v1/models" {
			writer.WriteHeader(http.StatusBadRequest)
			return
		}
		received.Add(1)
		fmt.Fprint(writer, "fixture-response "+dummy)
	}))
	defer upstream.Close()
	roots := x509.NewCertPool()
	roots.AddCert(upstream.Certificate())
	secretStore := secretstest.NewFakeStore()
	eventSink, err := state.NewFileEventSink(dataDir)
	if err != nil {
		t.Fatal(err)
	}
	controller := proxy.NewSocketController(
		proxy.WithControllerSecrets(secretStore),
		proxy.WithControllerEventSink(eventSink),
		proxy.WithControllerUpstreamTLSConfig(&tls.Config{RootCAs: roots, ServerName: upstream.Certificate().DNSNames[0]}),
		proxy.WithControllerSafeDialerOptions(
			proxy.WithResolver(localCredentialResolver{}),
			proxy.WithRawDial(func(ctx context.Context, network, _ string) (net.Conn, error) {
				return (&net.Dialer{}).DialContext(ctx, network, upstream.Listener.Addr().String())
			}),
		),
	)
	t.Cleanup(func() { _ = controller.Stop(context.Background(), id) })
	store, err := state.NewFileStore(dataDir)
	if err != nil {
		t.Fatal(err)
	}
	client := applecli.NewClient(applecli.Options{})
	services, err := app.NewServices(app.Dependencies{
		Runtime: client, Policy: policy.NewEngine(), Proxy: controller, Secrets: secretStore,
		Workspace: workspace.NewLocalManager(filepath.Join(dataDir, "workspace")), Config: config.NewFileStore(env.configDir),
		State: store, Events: eventSink, ProxySocketRoot: filepath.Join(dataDir, "run"), GuestBinaryPath: guestBinary,
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := services.Credentials.Set(ctx, "team-api", "openai", domain.NewSecret(dummy)); err != nil {
		t.Fatal(err)
	}
	profile := policy.OfflineProfile()
	revision := policy.PolicyRevision{Hash: policy.ProfileFingerprint(profile), ProfileName: profile.Name, Version: 1}
	proxySocket := filepath.Join(runDir, "proxy.sock")
	gatewaySocket := filepath.Join(runDir, "gateway.sock")
	if _, err := controller.Start(ctx, proxy.StartConfig{
		SandboxID: id, Revision: revision, ProxySocketPath: proxySocket, GatewaySocketPath: gatewaySocket,
		GatewaySessionToken: domain.NewSecret("dummy-initial-gateway-token"),
	}); err != nil {
		t.Fatal(err)
	}
	image := os.Getenv("BEETLE_PROXY_GATE_IMAGE")
	if image == "" {
		image = "golang:1.27.4-bookworm"
	}
	if _, err := client.Create(ctx, runtime.ContainerSpec{
		ID: id, Image: image, Command: []string{"/bin/sh", "-c", "echo credential-gate-ready; exec sleep 180"}, ProxySocket: proxySocket,
		GatewaySocket: gatewaySocket, GuestBinaryPath: guestBinary, Network: runtime.NetworkNone,
	}); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		cleanup, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		defer cancel()
		if err := client.Remove(cleanup, id, true); err != nil {
			t.Errorf("remove owned VM: %v", err)
		}
	})
	if err := client.Start(ctx, id); err != nil {
		t.Fatal(err)
	}
	if err := store.WithLock(ctx, id, func(record *state.SandboxRecord) error {
		record.ContainerID, record.Profile, record.Revision = id, profile.Name, revision.Hash
		record.ProxySocket, record.GatewaySocket, record.Phase = proxySocket, gatewaySocket, domain.PhaseRunning
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	code, err := client.Exec(ctx, id, runtime.ExecRequest{Detach: true, Command: []string{
		runtime.GuestHelperPath, "forward", "--proxy-sock", runtime.GuestProxySocket, "--gateway-sock", runtime.GuestGatewaySocket,
	}})
	if err != nil || code != 0 {
		t.Fatalf("start live gateway relay: status %d, error %v", code, err)
	}
	if err := services.Credentials.Grant(ctx, id, []string{"team-api"}); err != nil {
		t.Fatal(err)
	}
	request := func() (string, int, error) {
		var output bytes.Buffer
		// The guest-readable token goes to curl on stdin; the provider secret stays on the host.
		const script = `printf 'header = "Authorization: Bearer %s"\n' "$(cat ` + app.GuestCredentialTokenPath + `)" |
curl --config - --max-time 8 --retry 2 --retry-connrefused -sS -w '\n%{http_code}' http://127.0.0.1:3129/llm/openai/v1/models`
		code, err := client.Exec(ctx, id, runtime.ExecRequest{Command: []string{"/bin/sh", "-c", script}, Stdout: &output})
		if strings.Contains(output.String(), dummy) {
			t.Fatal("provider secret reached the guest")
		}
		return output.String(), code, err
	}
	output, code, err := request()
	if err != nil || code != 0 || !strings.Contains(output, "fixture-response [REDACTED]\n200") || received.Load() != 1 {
		t.Fatalf("local upstream did not receive exactly one authorized request: status %d, error %v", code, err)
	}
	var guestState bytes.Buffer
	code, err = client.Exec(ctx, id, runtime.ExecRequest{Command: []string{
		"/bin/sh", "-c", "env; cat " + app.GuestCredentialTokenPath,
	}, Stdout: &guestState})
	if err != nil || code != 0 || bytes.Contains(guestState.Bytes(), []byte(dummy)) {
		t.Fatal("guest environment or token file check failed or disclosed the provider secret")
	}
	var forwardOutput bytes.Buffer
	code, err = client.Exec(ctx, id, runtime.ExecRequest{Command: []string{
		"curl", "--max-time", "5", "--noproxy", "", "-sS", "-w", "%{http_connect}",
		"-x", "http://127.0.0.1:3128", "https://api.openai.com/v1/models",
	}, Stdout: &forwardOutput})
	if err != nil || code == 0 || forwardOutput.String() != "403" || received.Load() != 1 {
		t.Fatal("grant widened the offline profile's forward proxy")
	}
	if err := services.Credentials.Revoke(ctx, id, "team-api"); err != nil {
		t.Fatal(err)
	}
	output, code, err = request()
	if err != nil || code != 0 || !strings.HasSuffix(output, "\n401") || received.Load() != 1 {
		t.Fatalf("revoked route still reachable or gateway listener absent: status %d, error %v", code, err)
	}
	var logs bytes.Buffer
	if err := services.Sandbox.Logs(ctx, app.LogsRequest{SandboxID: id, Tail: 100, Out: &logs}); err != nil ||
		!bytes.Contains(logs.Bytes(), []byte("credential-gate-ready")) || bytes.Contains(logs.Bytes(), []byte(dummy)) {
		t.Fatal("sandbox logs failed or disclosed the provider secret")
	}
	activity, err := services.Sandbox.Activity(ctx, id, 100)
	if err != nil {
		t.Fatal("could not read sandbox activity")
	}
	encoded, err := json.Marshal(activity)
	if err != nil || !bytes.Contains(encoded, []byte("egress_allowed")) || bytes.Contains(encoded, []byte(dummy)) {
		t.Fatal("gateway activity was absent or disclosed the provider secret")
	}
	bundle, err := services.Doctor.SupportBundle(ctx, app.BundleRequest{SandboxID: id})
	if err != nil || strings.Contains(bundle.PayloadJSON, dummy) {
		t.Fatal("support bundle failed or disclosed the provider secret")
	}
	t.Log("G4: the upstream got the dummy key; guest, logs, activity and support bundle did not; live revoke blocked the next request")
}
