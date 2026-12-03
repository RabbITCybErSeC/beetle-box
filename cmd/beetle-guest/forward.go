package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"net"
	"net/netip"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
)

type forwardTarget struct {
	name       string
	listenAddr string
	sockPath   string
	listener   net.Listener
}

func runForward(ctx context.Context, args []string, stderr io.Writer) int {
	return runForwardWithReady(ctx, args, stderr, nil)
}

func runForwardWithReady(ctx context.Context, args []string, stderr io.Writer, onReady func(name, addr string)) int {
	fs := flag.NewFlagSet("forward", flag.ContinueOnError)
	fs.SetOutput(stderr)

	proxyListen := fs.String("proxy-listen", "127.0.0.1:3128", "loopback TCP listen address for proxy")
	proxySock := fs.String("proxy-sock", "", "target Unix socket path for proxy")
	gatewayListen := fs.String("gateway-listen", "127.0.0.1:3129", "loopback TCP listen address for gateway")
	gatewaySock := fs.String("gateway-sock", "", "target Unix socket path for gateway")

	if err := fs.Parse(args); err != nil {
		return 2
	}

	var targets []forwardTarget
	if *proxySock != "" {
		normalized, err := normalizeLoopbackListen(*proxyListen)
		if err != nil {
			fmt.Fprintf(stderr, "forward: invalid --proxy-listen %q: %v\n", *proxyListen, err)
			return 2
		}
		targets = append(targets, forwardTarget{
			name:       "proxy",
			listenAddr: normalized,
			sockPath:   *proxySock,
		})
	}
	if *gatewaySock != "" {
		normalized, err := normalizeLoopbackListen(*gatewayListen)
		if err != nil {
			fmt.Fprintf(stderr, "forward: invalid --gateway-listen %q: %v\n", *gatewayListen, err)
			return 2
		}
		targets = append(targets, forwardTarget{
			name:       "gateway",
			listenAddr: normalized,
			sockPath:   *gatewaySock,
		})
	}

	if len(targets) == 0 {
		fmt.Fprintln(stderr, "forward: at least one of --proxy-sock or --gateway-sock is required")
		return 2
	}

	for index := range targets {
		listener, err := net.Listen("tcp", targets[index].listenAddr)
		if err != nil {
			for prev := range index {
				_ = targets[prev].listener.Close()
			}
			fmt.Fprintf(stderr, "forward: listen %s: %v\n", targets[index].listenAddr, err)
			return 1
		}
		if tcpAddr, ok := listener.Addr().(*net.TCPAddr); !ok || !tcpAddr.IP.IsLoopback() {
			_ = listener.Close()
			for prev := range index {
				_ = targets[prev].listener.Close()
			}
			fmt.Fprintf(stderr, "forward: refused non-loopback bound address %v\n", listener.Addr())
			return 2
		}
		targets[index].listener = listener
		if onReady != nil {
			onReady(targets[index].name, listener.Addr().String())
		}
	}

	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	var acceptFailed atomic.Bool

	var wg sync.WaitGroup
	stopDone := make(chan struct{})
	go func() {
		select {
		case <-ctx.Done():
			for _, target := range targets {
				_ = target.listener.Close()
			}
		case <-stopDone:
		}
	}()

	for _, target := range targets {
		wg.Add(1)
		go func(current forwardTarget) {
			defer wg.Done()
			if err := acceptForwardLoop(ctx, current, stderr); err != nil {
				acceptFailed.Store(true)
				cancel()
			}
		}(target)
	}

	wg.Wait()
	close(stopDone)
	if acceptFailed.Load() {
		return 1
	}
	return 0
}

func normalizeLoopbackListen(addr string) (string, error) {
	if addrPort, err := netip.ParseAddrPort(addr); err == nil {
		if !addrPort.Addr().IsLoopback() {
			return "", fmt.Errorf("address %s is not loopback", addrPort.Addr())
		}
		return addrPort.String(), nil
	}

	host, portStr, err := net.SplitHostPort(addr)
	if err != nil {
		return "", err
	}
	if !strings.EqualFold(host, "localhost") {
		return "", fmt.Errorf("host %q is not loopback", host)
	}
	port, err := strconv.Atoi(portStr)
	if err != nil || port < 0 || port > 65535 {
		return "", fmt.Errorf("invalid port %q", portStr)
	}
	// Bind explicitly to 127.0.0.1 instead of trusting /etc/hosts for "localhost".
	return net.JoinHostPort("127.0.0.1", portStr), nil
}

// acceptForwardLoop returns nil on shutdown and an error when Accept fails unexpectedly.
func acceptForwardLoop(ctx context.Context, target forwardTarget, stderr io.Writer) error {
	var connWG sync.WaitGroup
	defer connWG.Wait()

	for {
		clientConn, err := target.listener.Accept()
		if err != nil {
			if ctx.Err() != nil || errors.Is(err, net.ErrClosed) {
				return nil
			}
			fmt.Fprintf(stderr, "forward: accept on %s failed: %v\n", target.name, err)
			return err
		}
		connWG.Add(1)
		go func(conn net.Conn) {
			defer connWG.Done()
			relayTCPToUnix(ctx, conn, target.sockPath)
		}(clientConn)
	}
}

func relayTCPToUnix(ctx context.Context, clientConn net.Conn, sockPath string) {
	dialer := net.Dialer{}
	upstreamConn, err := dialer.DialContext(ctx, "unix", sockPath)
	if err != nil {
		_ = clientConn.Close()
		return
	}

	done := make(chan struct{})
	go func() {
		select {
		case <-ctx.Done():
			_ = clientConn.Close()
			_ = upstreamConn.Close()
		case <-done:
		}
	}()

	var copyWG sync.WaitGroup
	copyWG.Add(2)

	go func() {
		defer copyWG.Done()
		_, _ = io.Copy(upstreamConn, clientConn)
		closeWrite(upstreamConn)
	}()

	go func() {
		defer copyWG.Done()
		_, _ = io.Copy(clientConn, upstreamConn)
		closeWrite(clientConn)
	}()

	copyWG.Wait()
	close(done)
	_ = clientConn.Close()
	_ = upstreamConn.Close()
}

func closeWrite(conn net.Conn) {
	if halfCloser, ok := conn.(interface{ CloseWrite() error }); ok {
		_ = halfCloser.CloseWrite()
	}
}
