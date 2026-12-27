package server

import (
	"context"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	hdclient "github.com/Nigh/HomeLabDock/internal/client"
)

func TestDockerControl(t *testing.T) {
	admin := strings.Repeat("d", 40)
	app, err := New(t.TempDir(), admin, false, nilLogger())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { app.Shutdown(context.Background()) })
	if err = app.workspace.Update("hosts.yaml", []byte("schema_version: 1\nhosts:\n  - id: nas\n    name: active\n")); err != nil {
		t.Fatal(err)
	}
	handler := app.Handler()
	origin := httptest.NewServer(handler)
	t.Cleanup(origin.Close)
	writes := make(chan string, 8)
	var fail, stale atomic.Bool
	var restarts atomic.Int32
	connect := func(name, containerID string, enabled bool) {
		t.Helper()
		socket := filepath.Join(t.TempDir(), "docker.sock")
		listener, err := net.Listen("unix", socket)
		if err != nil {
			t.Fatal(err)
		}
		engine := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Method == http.MethodPost {
				writes <- name + ":" + r.URL.RequestURI()
				if fail.Load() {
					http.Error(w, "private engine message", http.StatusInternalServerError)
					return
				}
				if strings.HasSuffix(r.URL.Path, "/restart") {
					restarts.Add(1)
				}
				w.WriteHeader(http.StatusNoContent)
				return
			}
			switch r.URL.Path {
			case "/version":
				fmt.Fprint(w, `{"ApiVersion":"1.43"}`)
			case "/v1.43/containers/json":
				fmt.Fprintf(w, `[{"Id":%q,"Names":["/web"],"State":"exited"}]`, containerID)
			case "/v1.43/containers/" + containerID + "/json":
				id := containerID
				if stale.Load() {
					id = strings.Repeat("c", 64)
				}
				fmt.Fprintf(w, `{"Id":%q,"RestartCount":%d}`, id, restarts.Load())
			default:
				http.NotFound(w, r)
			}
		})}
		go engine.Serve(listener)
		t.Cleanup(func() { engine.Close() })
		token, err := app.hub.CreateEnrollment(name)
		if err != nil {
			t.Fatal(err)
		}
		client, err := hdclient.New(hdclient.Config{
			Name: name, Token: token, ServerURL: origin.URL, DataDir: t.TempDir(), SSH: "127.0.0.1:22",
			DockerSocket: socket, DockerControl: enabled,
		}, nilLogger())
		if err != nil {
			t.Fatal(err)
		}
		ctx, cancel := context.WithCancel(context.Background())
		done := make(chan error, 1)
		go func() { done <- client.Run(ctx) }()
		t.Cleanup(func() { cancel(); <-done })
	}
	id, other := strings.Repeat("a", 64), strings.Repeat("b", 64)
	connect("active", id, true)
	connect("passive", other, false)
	waitFor(t, 5*time.Second, func() bool {
		snapshots, err := app.hub.Discoveries("")
		return err == nil && len(snapshots) == 2 && len(snapshots[0].Services) == 1 && len(snapshots[1].Services) == 1
	})
	get := func(path string, out any) {
		t.Helper()
		request := httptest.NewRequest(http.MethodGet, path, nil)
		request.Header = authHeader(admin)
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, request)
		if err := json.NewDecoder(response.Body).Decode(out); err != nil {
			t.Fatalf("%s: %v", path, err)
		}
	}
	var result struct {
		Nodes []struct {
			ID            string `json:"id"`
			DockerControl *bool  `json:"docker_control"`
		} `json:"nodes"`
	}
	get("/api/nodes", &result)
	if len(result.Nodes) != 2 || result.Nodes[0].DockerControl == nil || !*result.Nodes[0].DockerControl || result.Nodes[1].DockerControl == nil || *result.Nodes[1].DockerControl {
		t.Fatalf("wrong negotiated controls: %+v", result)
	}
	active, passive := result.Nodes[0].ID, result.Nodes[1].ID
	if err := app.hub.RequestCredentialRotation(passive); err != nil {
		t.Fatal(err)
	}
	var status statusBundle
	get("/api/status", &status)
	if len(status.Hosts) != 2 || !status.Hosts[0].DockerControl || status.Hosts[1].DockerControl || !status.Hosts[1].RotationRequested {
		t.Fatalf("wrong host capabilities: %+v", status.Hosts)
	}
	post := func(node, token, origin, body string, want int) {
		t.Helper()
		request := httptest.NewRequest(http.MethodPost, "/api/nodes/"+node+"/docker", strings.NewReader(body))
		request.Header = authHeader(token)
		request.Header.Set("Origin", origin)
		request.Header.Set("Content-Type", "application/json")
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, request)
		if response.Code != want || strings.Contains(response.Body.String(), "private engine message") {
			t.Fatalf("want %d, got %d: %s", want, response.Code, response.Body)
		}
	}
	payload := func(containerID, action string) string {
		return fmt.Sprintf(`{"container_id":%q,"action":%q}`, containerID, action)
	}
	start := payload(id, "start")
	post(active, "", "", start, 401)
	post(active, admin, "https://other.example", start, 403)
	post(passive, admin, "", payload(other, "start"), 503)
	post(active, admin, "", payload(other, "start"), 404)
	for _, invalid := range []string{payload(id[:12], "stop"), payload(id, "exec"), payload(id, "stop?signal=9"), start + `{}`, start + strings.Repeat(" ", 1024), start[:len(start)-1] + `,"cmd":"whoami"}`} {
		post(active, admin, "", invalid, 400)
	}
	stale.Store(true)
	post(active, admin, "", start, 502)
	stale.Store(false)
	if len(writes) != 0 {
		t.Fatalf("rejected action reached Engine: %s", <-writes)
	}
	for _, action := range []string{"start", "stop", "restart"} {
		post(active, admin, "", payload(id, action), 204)
		if len(writes) != 1 || <-writes != "active:/v1.43/containers/"+id+"/"+action {
			t.Fatalf("wrong Engine request for %s", action)
		}
	}
	waitFor(t, 5*time.Second, func() bool {
		observations, err := app.hub.Discoveries(active)
		if err != nil || len(observations) != 1 || len(observations[0].Services) != 1 {
			return false
		}
		count := observations[0].Services[0].RestartCount
		return count != nil && *count == 1
	})
	fail.Store(true)
	post(active, admin, "", start, 502)
	events, err := app.hub.AuditEvents(2)
	if err != nil || len(events) != 2 || events[0].Action != "docker.start" || events[0].Outcome != "failed" || events[1].Action != "docker.restart" || events[1].Outcome != "success" || events[1].Target != active+"/"+id {
		t.Fatalf("Docker audit: %+v, error=%v", events, err)
	}
}
