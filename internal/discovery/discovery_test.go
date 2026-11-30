package discovery

import (
	"bytes"
	"context"
	"encoding/json"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strings"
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

func TestNormalizeSystemdPreservesUnitIdentityAndState(t *testing.T) {
	at := time.Now().UTC()
	snapshot, err := NormalizeSystemd([]byte("sshd.service loaded active running OpenSSH server\nbackup@daily.service loaded inactive dead Daily backup\nfailed.service loaded failed failed Failed service\n"), at)
	if err != nil {
		t.Fatal(err)
	}
	if len(snapshot.Services) != 3 {
		t.Fatalf("services = %d", len(snapshot.Services))
	}
	want := []string{"running", "exited", "dead"}
	for i, service := range snapshot.Services {
		if service.Runtime != "systemd" || service.RuntimeID != service.Name || service.State != want[i] {
			t.Fatalf("service %d = %+v", i, service)
		}
	}
	if snapshot.Services[0].SubState != "running" || snapshot.Services[0].Description != "OpenSSH server" {
		t.Fatalf("systemd detail metadata = %+v", snapshot.Services[0])
	}
	if err = snapshot.Validate(at); err != nil {
		t.Fatal(err)
	}
}

func TestNormalizeSystemdRejectsMalformedOrUnboundedOutput(t *testing.T) {
	if _, err := NormalizeSystemd([]byte("unit.service loaded weird state description\n"), time.Now()); err == nil {
		t.Fatal("unsupported systemd state accepted")
	}
	if _, err := NormalizeSystemd(bytes.Repeat([]byte{'x'}, maxSystemdOutput+1), time.Now()); err == nil {
		t.Fatal("oversized systemd output accepted")
	}
}

func TestDiscoveryValidationAllowsPartialResultsWhenACollectorFails(t *testing.T) {
	at := time.Now().UTC()
	snapshot := Snapshot{
		CollectedAt:     at,
		CollectorStatus: "error",
		CollectorError:  "PM2 daemon unavailable",
		Services:        []Service{{ID: "systemd-ssh", Name: "ssh.service", Runtime: "systemd", RuntimeID: "ssh.service", State: "running", ObservedAt: at}},
	}
	if err := snapshot.Validate(at); err != nil {
		t.Fatalf("partial successful observation was rejected: %v", err)
	}
}

func TestSystemdCollectorReadsUnitAndUnitFileMetadata(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("systemctl is a Linux collector")
	}
	bin := t.TempDir()
	script := filepath.Join(bin, "systemctl")
	if err := os.WriteFile(script, []byte("#!/bin/sh\ncase $1 in\n  list-units) printf '%s\\n' 'ssh.service loaded active running OpenSSH server';;\n  list-unit-files) printf '%s\\n' 'ssh.service enabled enabled';;\n  *) exit 3;;\nesac\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	snapshot, err := NewSystemd(true, false).Collect(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(snapshot.Services) != 1 || snapshot.Services[0].Name != "ssh.service" || snapshot.Services[0].Description != "OpenSSH server" || snapshot.Services[0].SubState != "running" || snapshot.Services[0].UnitFileState != "enabled" || !strings.HasPrefix(snapshot.Services[0].ID, "systemd-") {
		t.Fatalf("systemd snapshot = %+v", snapshot)
	}
}

func TestNormalizeSystemdUnitFilesRejectsMalformedRows(t *testing.T) {
	states, err := normalizeSystemdUnitFiles([]byte("ssh.service enabled enabled\nbackup.service static -\n"))
	if err != nil || states["ssh.service"] != "enabled" || states["backup.service"] != "static" {
		t.Fatalf("unit-file state map = %v, err=%v", states, err)
	}
	for _, output := range [][]byte{[]byte("bad unit state\n"), bytes.Repeat([]byte{'x'}, maxSystemdOutput+1)} {
		if _, err = normalizeSystemdUnitFiles(output); err == nil {
			t.Fatalf("invalid unit-file output accepted: %q", output[:min(len(output), 40)])
		}
	}
}

func TestSystemdCollectorIncludesUserManagerAndKeepsSystemResultsOnUserBusFailure(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("systemctl is a Linux collector")
	}
	bin := t.TempDir()
	script := filepath.Join(bin, "systemctl")
	if err := os.WriteFile(script, []byte("#!/bin/sh\ncase \"$1:$2\" in\n  --user:list-units) printf '%s\\n' 'app.service loaded active running User application';;\n  --user:list-unit-files) printf '%s\\n' 'app.service enabled-runtime enabled';;\n  list-units:*) printf '%s\\n' 'ssh.service loaded active running OpenSSH';;\n  list-unit-files:*) printf '%s\\n' 'ssh.service enabled enabled';;\n  *) exit 3;;\nesac\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	snapshot, err := NewSystemd(true, true).Collect(context.Background())
	if err != nil || len(snapshot.Services) != 2 || snapshot.Services[0].Name != "ssh.service" || snapshot.Services[1].Name != "user/app.service" || snapshot.Services[0].ID == snapshot.Services[1].ID {
		t.Fatalf("system and user systemd observations = %+v, err=%v", snapshot, err)
	}
	if err = os.WriteFile(script, []byte("#!/bin/sh\n[ \"$1\" = --user ] || exit 5\nif [ \"$2\" = list-units ]; then printf '%s\\n' 'app.service loaded active running User application'; else printf '%s\\n' 'app.service enabled-runtime enabled'; fi\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	snapshot, err = NewSystemd(false, true).Collect(context.Background())
	if err != nil || len(snapshot.Services) != 1 || snapshot.Services[0].Name != "user/app.service" {
		t.Fatalf("user-only systemd observations = %+v, err=%v", snapshot, err)
	}
	if err = os.WriteFile(script, []byte("#!/bin/sh\n[ \"$1\" = --user ] && exit 4\nif [ \"$1\" = list-units ]; then printf '%s\\n' 'ssh.service loaded active running OpenSSH'; else printf '%s\\n' 'ssh.service enabled enabled'; fi\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	snapshot, err = NewSystemd(true, true).Collect(context.Background())
	if err == nil || len(snapshot.Services) != 1 || snapshot.Services[0].Name != "ssh.service" || snapshot.CollectorStatus != "error" {
		t.Fatalf("systemd user-bus failure lost system observations: %+v, err=%v", snapshot, err)
	}
	if err = os.WriteFile(script, []byte("#!/bin/sh\n[ \"$1\" = list-units ] || exit 6\nprintf '%s\\n' 'ssh.service loaded active running OpenSSH'\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	snapshot, err = NewSystemd(true, false).Collect(context.Background())
	if err == nil || len(snapshot.Services) != 1 || snapshot.Services[0].Name != "ssh.service" {
		t.Fatalf("unit-file metadata failure lost service state: %+v, err=%v", snapshot, err)
	}
}

func TestPM2CollectorSupportsMultipleHomesWithoutPersistingEnvironment(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("PM2 collector test uses a Linux command shim")
	}
	bin := t.TempDir()
	script := filepath.Join(bin, "pm2")
	body := "#!/bin/sh\n[ \"$#\" -eq 1 ] && [ \"$1\" = jlist ] && [ -n \"$PM2_HOME\" ] || exit 3\nprintf '%s\\n' '[{\"name\":\"api\",\"pm2_env\":{\"status\":\"online\",\"namespace\":\"prod\",\"env\":{\"DB_PASSWORD\":\"never-store-this\"}}}]'\n"
	if err := os.WriteFile(script, []byte(body), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	snapshot, err := NewPM2([]string{"/home/alice/.pm2", "/home/bob/.pm2"}).Collect(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(snapshot.Services) != 2 || snapshot.Services[0].ID == snapshot.Services[1].ID {
		t.Fatalf("PM2 services do not keep separate home identities: %+v", snapshot.Services)
	}
	if err = snapshot.Validate(snapshot.CollectedAt); err != nil {
		t.Fatal(err)
	}
	serialized, err := json.Marshal(snapshot)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(serialized), "never-store-this") {
		t.Fatal("PM2 environment value leaked into discovery snapshot")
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
