package server

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"strings"
	"testing"
	"time"

	hdclient "github.com/Nigh/HomeLabDock/internal/client"
	"github.com/Nigh/HomeLabDock/internal/protocol"
)

func TestAuthenticatedRefreshRunsClientCollectors(t *testing.T) {
	admin := strings.Repeat("r", 40)
	app, err := New(t.TempDir(), admin, false, nilLogger())
	if err != nil {
		t.Fatal(err)
	}
	defer app.Shutdown(context.Background())
	origin := httptest.NewServer(app.Handler())
	defer origin.Close()
	enrollment, err := app.hub.CreateEnrollment("refresh-node")
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	client, err := hdclient.New(hdclient.Config{
		ServerURL: origin.URL, Name: "refresh-node", SSH: "127.0.0.1:22",
		DataDir: t.TempDir(), Token: enrollment, MetricsInterval: 50 * time.Millisecond,
		DockerSocket: filepath.Join(t.TempDir(), "missing.sock"), NetworkDiscovery: true,
	}, nilLogger())
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- client.Run(ctx) }()
	defer func() { cancel(); <-done }()
	var nodeID string
	waitFor(t, 5*time.Second, func() bool {
		nodes, nodeErr := app.hub.Nodes()
		if nodeErr != nil || len(nodes) != 1 || !nodes[0].Connected {
			return false
		}
		nodeID = nodes[0].ID
		observations, observationErr := app.hub.Discoveries(nodeID)
		return observationErr == nil && len(observations) == 1
	})
	capRequest, _ := http.NewRequest(http.MethodGet, origin.URL+"/api/nodes", nil)
	capRequest.Header.Set("Authorization", "Bearer "+admin)
	capResponse, capErr := http.DefaultClient.Do(capRequest)
	if capErr != nil {
		t.Fatal(capErr)
	}
	defer capResponse.Body.Close()
	if capResponse.StatusCode != http.StatusOK {
		t.Fatalf("node capability status = %d", capResponse.StatusCode)
	}
	var nodeList struct {
		Nodes []struct {
			Features []string `json:"features"`
		} `json:"nodes"`
	}
	if err = json.NewDecoder(capResponse.Body).Decode(&nodeList); err != nil {
		t.Fatal(err)
	}
	if len(nodeList.Nodes) != 1 || !protocol.HasFeature(nodeList.Nodes[0].Features, protocol.CapabilityServiceActionDockerStart) {
		t.Fatalf("node capabilities = %+v", nodeList.Nodes)
	}
	observations, err := app.hub.Discoveries(nodeID)
	if err != nil || len(observations) != 1 {
		t.Fatalf("initial discovery unavailable: %v", err)
	}
	before := observations[0].CollectedAt
	endpoint := fmt.Sprintf("%s/api/nodes/%s/refresh", origin.URL, url.PathEscape(nodeID))
	unauthorized, _ := http.NewRequest(http.MethodPost, endpoint, nil)
	unauthorizedResponse, err := http.DefaultClient.Do(unauthorized)
	if err != nil {
		t.Fatal(err)
	}
	unauthorizedResponse.Body.Close()
	if unauthorizedResponse.StatusCode != http.StatusUnauthorized {
		t.Fatalf("unauthenticated refresh status = %d", unauthorizedResponse.StatusCode)
	}
	request, _ := http.NewRequest(http.MethodPost, endpoint, nil)
	request.Header.Set("Authorization", "Bearer "+admin)
	response, err := http.DefaultClient.Do(request)
	if err != nil {
		t.Fatal(err)
	}
	response.Body.Close()
	if response.StatusCode != http.StatusAccepted {
		t.Fatalf("authenticated refresh status = %d", response.StatusCode)
	}
	waitFor(t, 5*time.Second, func() bool {
		updated, observationErr := app.hub.Discoveries(nodeID)
		return observationErr == nil && len(updated) == 1 && updated[0].CollectedAt.After(before)
	})
}
