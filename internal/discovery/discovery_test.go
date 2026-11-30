package discovery

import (
	"context"
	"encoding/json"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestNormalizeUsesStableComposeIdentityAndSeparateObservations(t *testing.T) {
	at := time.Now().UTC()
	one := containerSummary{ID: "first-container-id", Names: []string{"/media-1"}, Image: "example/media:v2", State: "running", Status: "Up 2 minutes (healthy)", Labels: map[string]string{"com.docker.compose.project": "media", "com.docker.compose.service": "server", "com.docker.compose.container-number": "1"}, Ports: []struct {
		PrivatePort uint16 `json:"PrivatePort"`
	}{{8080}, {8080}}}
	two := one
	two.ID = "replacement-container-id"
	first := Normalize([]containerSummary{one}, at)
	second := Normalize([]containerSummary{two}, at)
	if first.Services[0].ID != second.Services[0].ID {
		t.Fatalf("compose identity changed across container replacement: %q != %q", first.Services[0].ID, second.Services[0].ID)
	}
	service := first.Services[0]
	if service.Name != "media-1" || service.ComposeProject != "media" || service.ComposeService != "server" || service.Health != "healthy" || len(service.Ports) != 1 || service.Ports[0] != 8080 {
		t.Fatalf("normalized service: %+v", service)
	}
	if err := first.Validate(at); err != nil {
		t.Fatal(err)
	}
}

func TestSnapshotRejectsDuplicateAndOutOfRangeObservations(t *testing.T) {
	at := time.Now().UTC()
	service := Service{ID: StableID("compose/app/web/1"), Name: "web", Runtime: "docker", RuntimeID: "id", State: "running", ObservedAt: at}
	snapshot := Snapshot{CollectedAt: at, Services: []Service{service, service}}
	if err := snapshot.Validate(at); err == nil {
		t.Fatal("duplicate discovered service accepted")
	}
	service.ID = StableID("compose/app/web/2")
	service.Ports = []int{70000}
	snapshot.Services = []Service{service}
	if err := snapshot.Validate(at); err == nil {
		t.Fatal("invalid container port accepted")
	}
}

func TestDockerCollectorReadsOnlyContainerMetadataFromUnixSocket(t *testing.T) {
	socket := filepath.Join(t.TempDir(), "docker.sock")
	listener, err := net.Listen("unix", socket)
	if err != nil {
		t.Fatal(err)
	}
	server := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1.41/containers/json" || r.URL.Query().Get("all") != "1" {
			http.Error(w, "bad request", 400)
			return
		}
		_ = json.NewEncoder(w).Encode([]containerSummary{{ID: "abc123", Names: []string{"/web-1"}, Image: "nginx:1.27", State: "running", Status: "Up 3 minutes (healthy)", Labels: map[string]string{"com.docker.compose.project": "site", "com.docker.compose.service": "web", "com.docker.compose.container-number": "1"}}})
	})}
	go func() { _ = server.Serve(listener) }()
	defer server.Shutdown(context.Background())
	snapshot, err := NewDocker(socket).Collect(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if snapshot.CollectorStatus != "ok" || len(snapshot.Services) != 1 || snapshot.Services[0].ComposeService != "web" || snapshot.Services[0].State != "running" {
		t.Fatalf("Docker observation: %+v", snapshot)
	}
	if _, err = os.Stat(socket); err != nil {
		t.Fatal(err)
	}
}
