package server

import (
	"context"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"strings"
	"testing"
	"time"

	hdclient "github.com/Nigh/HomeLabDock/internal/client"
)

func TestObservedDockerServiceActionUsesClientControl(t *testing.T) {
	admin := strings.Repeat("a", 40)
	app, err := New(t.TempDir(), admin, false, nilLogger())
	if err != nil {
		t.Fatal(err)
	}
	defer app.Shutdown(context.Background())
	origin := httptest.NewServer(app.Handler())
	defer origin.Close()

	const containerID = "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
	actions := make(chan string, 1)
	dockerSocket := filepath.Join(t.TempDir(), "docker.sock")
	listener, err := net.Listen("unix", dockerSocket)
	if err != nil {
		t.Fatal(err)
	}
	docker := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/version":
			_, _ = w.Write([]byte(`{"ApiVersion":"1.44","MinAPIVersion":"1.24"}`))
		case r.Method == http.MethodGet && r.URL.Path == "/v1.44/containers/json":
			_, _ = fmt.Fprintf(w, `[{"Id":%q,"Names":["/test-service"],"Image":"test:latest","State":"exited","Status":"Exited (0)","Labels":{},"Ports":[]}]`, containerID)
		case r.Method == http.MethodGet && r.URL.Path == "/v1.44/containers/"+containerID+"/json":
			_, _ = w.Write([]byte(`{}`))
		case r.Method == http.MethodPost && r.URL.Path == "/v1.44/containers/"+containerID+"/start":
			actions <- r.URL.Path
			w.WriteHeader(http.StatusNoContent)
		default:
			http.NotFound(w, r)
		}
	})}
	go func() { _ = docker.Serve(listener) }()
	defer docker.Close()

	enrollment, err := app.hub.CreateEnrollment("action-node")
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	client, err := hdclient.New(hdclient.Config{
		ServerURL: origin.URL, Name: "action-node", SSH: "127.0.0.1:22",
		DataDir: t.TempDir(), Token: enrollment, DockerSocket: dockerSocket,
	}, nilLogger())
	if err != nil {
		cancel()
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- client.Run(ctx) }()
	defer func() { cancel(); <-done }()

	var nodeID string
	var serviceID string
	waitFor(t, 5*time.Second, func() bool {
		nodes, nodeErr := app.hub.Nodes()
		if nodeErr != nil || len(nodes) != 1 || !nodes[0].Connected {
			return false
		}
		nodeID = nodes[0].ID
		observations, observationErr := app.hub.Discoveries(nodeID)
		if observationErr != nil || len(observations) != 1 || observations[0].Collectors["docker"] != "ok" {
			return false
		}
		for _, service := range observations[0].Services {
			if service.Runtime == "docker" && service.State == "exited" {
				serviceID = service.ID
				return true
			}
		}
		return false
	})

	endpoint := fmt.Sprintf("%s/api/nodes/%s/services/%s/actions", origin.URL, url.PathEscape(nodeID), url.PathEscape(serviceID))
	unauthorized, _ := http.NewRequest(http.MethodPost, endpoint, strings.NewReader(`{"action":"start"}`))
	unauthorizedResponse, err := http.DefaultClient.Do(unauthorized)
	if err != nil {
		t.Fatal(err)
	}
	unauthorizedResponse.Body.Close()
	if unauthorizedResponse.StatusCode != http.StatusUnauthorized {
		t.Fatalf("unauthenticated action status = %d", unauthorizedResponse.StatusCode)
	}

	request, _ := http.NewRequest(http.MethodPost, endpoint, strings.NewReader(`{"action":"stop"}`))
	request.Header.Set("Authorization", "Bearer "+admin)
	request.Header.Set("Origin", origin.URL)
	request.Header.Set("Content-Type", "application/json")
	invalidStateResponse, err := http.DefaultClient.Do(request)
	if err != nil {
		t.Fatal(err)
	}
	invalidStateResponse.Body.Close()
	if invalidStateResponse.StatusCode != http.StatusConflict {
		t.Fatalf("invalid-state action status = %d", invalidStateResponse.StatusCode)
	}

	request, _ = http.NewRequest(http.MethodPost, endpoint, strings.NewReader(`{"action":"start"}`))
	request.Header.Set("Authorization", "Bearer "+admin)
	request.Header.Set("Origin", origin.URL)
	request.Header.Set("Content-Type", "application/json")
	response, err := http.DefaultClient.Do(request)
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		t.Fatalf("observed service action status = %d", response.StatusCode)
	}
	var result struct {
		ServiceID string `json:"service_id"`
		Action    string `json:"action"`
		Status    string `json:"status"`
	}
	if err = json.NewDecoder(response.Body).Decode(&result); err != nil {
		t.Fatal(err)
	}
	if result.ServiceID != serviceID || result.Action != "start" || result.Status != "completed" {
		t.Fatalf("action result = %+v", result)
	}
	select {
	case path := <-actions:
		if path != "/v1.44/containers/"+containerID+"/start" {
			t.Fatalf("Docker action path = %q", path)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("Client did not forward the Docker action")
	}
}
