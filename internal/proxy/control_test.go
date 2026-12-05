package proxy

import (
	"context"
	"encoding/json"
	"net"
	"strings"
	"testing"
	"time"
)

type testControlProxy struct {
	Controller
	narrowed chan []string
}

func (controller testControlProxy) Status(_ context.Context, id string) (ProxyStatus, error) {
	return ProxyStatus{SandboxID: id, Running: true, AllowedCount: 7}, nil
}

func (controller testControlProxy) NarrowPolicy(_ context.Context, _ string, hosts []string) error {
	controller.narrowed <- hosts
	return nil
}

func TestServeControlDispatchesAndShutsDown(t *testing.T) {
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	controller := testControlProxy{narrowed: make(chan []string, 1)}
	done := make(chan error, 1)
	go func() { done <- ServeControl(listener, controller, "bbtest-control") }()

	for _, test := range []struct {
		name        string
		request     string
		expectError bool
	}{
		{"status", `{"op":"status","session_token":"dummy-token"}`, false},
		{"unknown", `{"op":"dummy-token"}`, true},
		{"narrow", `{"op":"narrow","hosts":["deny.test"]}`, false},
		{"shutdown", `{"op":"shutdown"}`, false},
	} {
		t.Run(test.name, func(t *testing.T) {
			conn, err := net.Dial("tcp", listener.Addr().String())
			if err != nil {
				t.Fatal(err)
			}
			defer conn.Close()
			_ = conn.SetDeadline(time.Now().Add(time.Second))
			if _, err := conn.Write([]byte(test.request + "\n")); err != nil {
				t.Fatal(err)
			}
			var response ControlResponse
			if err := json.NewDecoder(conn).Decode(&response); err != nil {
				t.Fatal(err)
			}
			if response.SandboxID != "bbtest-control" || (response.Error != "") != test.expectError {
				t.Fatalf("unexpected response: %+v", response)
			}
			if strings.Contains(response.Error, "dummy-token") {
				t.Fatal("response echoed private input")
			}
			if test.name == "status" && (!response.Status.Running || response.Status.AllowedCount != 7) {
				t.Fatalf("unexpected status: %+v", response.Status)
			}
		})
	}
	select {
	case hosts := <-controller.narrowed:
		if len(hosts) != 1 || hosts[0] != "deny.test" {
			t.Fatalf("wrong narrow hosts: %v", hosts)
		}
	default:
		t.Fatal("narrow did not reach controller")
	}
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(time.Second):
		t.Fatal("shutdown did not stop the control server")
	}
	if conn, err := net.Dial("tcp", listener.Addr().String()); err == nil {
		conn.Close()
		t.Fatal("shutdown left listener open")
	}
}
