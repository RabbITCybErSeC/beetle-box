package proxy

import (
	"context"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/RabbITCybErSeC/beetle-box/internal/domain"
	"github.com/RabbITCybErSeC/beetle-box/internal/policy"
	"github.com/RabbITCybErSeC/beetle-box/internal/secrets"
	"github.com/RabbITCybErSeC/beetle-box/internal/secrets/secretstest"
)

// shortSocketDir stays under the macOS 104 byte Unix socket path limit, unlike t.TempDir.
func shortSocketDir(t *testing.T) string {
	t.Helper()
	dir, err := os.MkdirTemp("", "bb-ctl-")
	if err != nil {
		t.Fatalf("MkdirTemp: %v", err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	return dir
}

func TestSocketControllerConcurrentLifecycleStaysConsistent(t *testing.T) {
	ctx := context.Background()
	socketPath := filepath.Join(shortSocketDir(t), "proxy.sock")
	controller := NewSocketController()
	config := StartConfig{SandboxID: "sb-race", Revision: mustPinRevision(t, "default", 0), ProxySocketPath: socketPath}

	for round := range 200 {
		var calls sync.WaitGroup
		calls.Go(func() { _ = controller.Stop(ctx, config.SandboxID) })
		calls.Go(func() { _, _ = controller.Start(ctx, config) })
		calls.Go(func() { _, _ = controller.Status(ctx, config.SandboxID) })
		calls.Wait()

		status, err := controller.Status(ctx, config.SandboxID)
		if err != nil {
			t.Fatalf("Status: %v", err)
		}
		connection, dialErr := net.Dial("unix", socketPath)
		if dialErr == nil {
			_ = connection.Close()
		}
		if status.Running != (dialErr == nil) {
			t.Fatalf("round %d: running = %v but dial error = %v", round, status.Running, dialErr)
		}
	}
	if err := controller.Stop(ctx, config.SandboxID); err != nil {
		t.Fatalf("Stop: %v", err)
	}
	if _, err := os.Lstat(socketPath); !os.IsNotExist(err) {
		t.Fatalf("socket left behind: %v", err)
	}
}

func TestSocketControllerStopClosesIdleUpstreamConnections(t *testing.T) {
	ctx := context.Background()
	closed := make(chan struct{}, 1)
	upstream := httptest.NewUnstartedServer(http.HandlerFunc(func(writer http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(writer, "ok")
	}))
	upstream.Config.ConnState = func(_ net.Conn, state http.ConnState) {
		if state == http.StateClosed {
			closed <- struct{}{}
		}
	}
	upstream.StartTLS()
	defer upstream.Close()
	_, port := tlsUpstreamHostPort(t, upstream)
	_, portText, _ := net.SplitHostPort(upstream.Listener.Addr().String())

	store := secretstest.NewFakeStore()
	ref := secrets.SecretRef{SandboxID: "sb-idle", Name: "gh", Scope: "mcp"}
	if err := store.Set(ctx, ref, domain.NewSecret("sk-idle")); err != nil {
		t.Fatalf("Set: %v", err)
	}
	resolver := &spyResolver{fn: func(context.Context, string, string) ([]netip.Addr, error) {
		return []netip.Addr{netip.MustParseAddr("93.184.216.34")}, nil
	}}
	rawDial := func(ctx context.Context, network, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, network, upstream.Listener.Addr().String())
	}
	controller := NewSocketController(
		WithControllerSecrets(store),
		WithControllerSafeDialerOptions(WithResolver(resolver), WithRawDial(rawDial)),
		WithControllerUpstreamTLSConfig(testUpstreamTLSConfig(upstream)),
	)
	dir := shortSocketDir(t)
	gatewaySocket := filepath.Join(dir, "gateway.sock")
	if _, err := controller.Start(ctx, StartConfig{
		SandboxID: "sb-idle",
		Revision: mustPinRevision(t, "default", 0, policy.Rule{
			ID: "allow-mcp", Action: policy.ActionAllow, Host: "mcp.github.com", Port: port,
		}),
		GatewaySessionToken: domain.NewSecret("sess-idle"),
		ProxySocketPath:     filepath.Join(dir, "proxy.sock"),
		GatewaySocketPath:   gatewaySocket,
		Routes: []UpstreamRoute{{
			Kind: "mcp", Name: "github", TargetURL: "https://mcp.github.com:" + portText,
			SecretRef: ref, AuthHeader: "Authorization", AuthPrefix: "Bearer ",
		}},
	}); err != nil {
		t.Fatalf("Start: %v", err)
	}
	client := &http.Client{Transport: &http.Transport{
		DisableKeepAlives: true,
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			return (&net.Dialer{}).DialContext(ctx, "unix", gatewaySocket)
		},
	}}
	request, _ := http.NewRequest(http.MethodGet, "http://gateway/mcp/github", nil)
	request.Header.Set("Authorization", "Bearer sess-idle")
	response, err := client.Do(request)
	if err != nil {
		t.Fatalf("gateway request: %v", err)
	}
	_, _ = io.Copy(io.Discard, response.Body)
	_ = response.Body.Close()
	if response.StatusCode != http.StatusOK {
		t.Fatalf("status = %d, want 200", response.StatusCode)
	}

	if err := controller.Stop(ctx, "sb-idle"); err != nil {
		t.Fatalf("Stop: %v", err)
	}
	select {
	case <-closed:
	case <-time.After(2 * time.Second):
		t.Fatal("Stop left the pooled upstream connection open")
	}
}

func TestRemoveSocketFileUnlinksOnlySockets(t *testing.T) {
	dir := shortSocketDir(t)
	regular := filepath.Join(dir, "regular")
	if err := os.WriteFile(regular, []byte("keep"), 0o600); err != nil {
		t.Fatal(err)
	}
	socket := filepath.Join(dir, "stale.sock")
	listener, err := net.ListenUnix("unix", &net.UnixAddr{Name: socket, Net: "unix"})
	if err != nil {
		t.Fatal(err)
	}
	listener.SetUnlinkOnClose(false)
	_ = listener.Close()

	for _, path := range []string{regular, socket, filepath.Join(dir, "absent")} {
		if err := removeSocketFile(path); err != nil {
			t.Fatalf("removeSocketFile(%s): %v", filepath.Base(path), err)
		}
	}

	if _, err := os.Lstat(regular); err != nil {
		t.Fatalf("regular file was removed: %v", err)
	}
	if _, err := os.Lstat(socket); !os.IsNotExist(err) {
		t.Fatalf("socket was not removed: %v", err)
	}
}
