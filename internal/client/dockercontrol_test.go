package client

import (
	"context"
	"encoding/json"
	"io"
	"net"
	"strings"
	"testing"

	"github.com/Nigh/HomeLabDock/internal/protocol"
)

func TestDockerControlRequiresConfiguredSocket(t *testing.T) {
	cfg := Config{ServerURL: "https://ops.example.com", Name: "node", SSH: "127.0.0.1:22", Token: "token", DataDir: t.TempDir(), DockerControl: true}
	for _, cfg.DockerSocket = range []string{"", "docker.sock", "tcp://docker:2375"} {
		if _, err := New(cfg, nil); err == nil {
			t.Errorf("Docker control accepted socket %q", cfg.DockerSocket)
		}
	}
}

func TestDockerControlRequiresNegotiation(t *testing.T) {
	client := &Client{cfg: Config{DockerSocket: "/run/docker.sock", DockerControl: true}}
	left, right := net.Pipe()
	defer right.Close()
	done := make(chan error, 1)
	go func() { done <- client.handleStream(context.Background(), left, false) }()
	if _, err := io.WriteString(right, protocol.CapabilityDockerControl+"\n"); err != nil {
		t.Fatal(err)
	}
	var response protocol.ControlResponse
	if err := json.NewDecoder(right).Decode(&response); err != io.EOF || <-done == nil {
		t.Fatalf("unnegotiated Docker control response: %+v, %v", response, err)
	}
}

func TestDockerActionRejectsMalformedIDs(t *testing.T) {
	for _, id := range []string{strings.Repeat("A", 64), strings.Repeat("a", 63) + "/", strings.Repeat("a", 65)} {
		if _, valid := protocol.ReadDockerAction(strings.NewReader(`{"container_id":"` + id + `","action":"start"}`)); valid {
			t.Errorf("accepted malformed container ID %q", id)
		}
	}
}
