package proxy

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"net"
	"time"
)

type ControlRequest struct {
	Op    string   `json:"op"`
	Hosts []string `json:"hosts,omitempty"`
}

type ControlResponse struct {
	SandboxID string      `json:"sandbox_id"`
	Status    ProxyStatus `json:"status"`
	Error     string      `json:"error,omitempty"`
}

func ServeControl(listener net.Listener, controller Controller, sandboxID string) error {
	defer listener.Close()
	for {
		conn, err := listener.Accept()
		if errors.Is(err, net.ErrClosed) {
			return nil
		}
		if err != nil {
			return err
		}
		shutdown := handleControl(conn, controller, sandboxID)
		_ = conn.Close()
		if shutdown {
			return nil
		}
	}
}

func handleControl(conn net.Conn, controller Controller, id string) bool {
	deadline := time.Now().Add(time.Second)
	_ = conn.SetDeadline(deadline)
	ctx, cancel := context.WithDeadline(context.Background(), deadline)
	defer cancel()
	response := ControlResponse{SandboxID: id}
	var request ControlRequest
	scanner := bufio.NewScanner(conn)
	shutdown := false
	if !scanner.Scan() || json.Unmarshal(scanner.Bytes(), &request) != nil {
		response.Error = "invalid control request"
	} else {
		switch request.Op {
		case "status":
			status, err := controller.Status(ctx, id)
			if err != nil {
				response.Error = "proxy status unavailable"
			} else {
				response.Status = status
			}
		case "narrow":
			if err := controller.NarrowPolicy(ctx, id, request.Hosts); err != nil {
				response.Error = "proxy policy was not narrowed"
			}
		case "shutdown":
			shutdown = true
		default:
			response.Error = "unknown control operation"
		}
	}
	_ = json.NewEncoder(conn).Encode(response)
	return shutdown
}
