package discovery

import (
	"context"
	"encoding/json"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func TestDockerServiceActionUsesObservedContainerAndGracefulTimeout(t *testing.T) {
	socket := filepath.Join(t.TempDir(), "docker.sock")
	listener, err := net.Listen("unix", socket)
	if err != nil {
		t.Fatal(err)
	}
	var actionPath, actionQuery string
	server := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet && r.URL.Path == "/version" {
			_ = json.NewEncoder(w).Encode(map[string]string{"ApiVersion": "1.44", "MinAPIVersion": "1.24"})
			return
		}
		actionPath, actionQuery = r.URL.Path, r.URL.RawQuery
		w.WriteHeader(http.StatusNoContent)
	})}
	go func() { _ = server.Serve(listener) }()
	defer server.Close()

	service := Service{ID: StableID("docker/web"), Runtime: "docker", RuntimeID: strings.Repeat("a", 64), State: "running"}
	if err = NewDocker(socket).ServiceAction(context.Background(), service, "restart"); err != nil {
		t.Fatal(err)
	}
	if actionPath != "/v1.44/containers/"+service.RuntimeID+"/restart" || actionQuery != "t=10" {
		t.Fatalf("Docker action request = %q?%s", actionPath, actionQuery)
	}
}

func TestDockerServiceActionRejectsUnobservedTargets(t *testing.T) {
	for _, test := range []struct {
		service Service
		action  string
	}{
		{service: Service{Runtime: "systemd", RuntimeID: strings.Repeat("a", 64), State: "running"}, action: "stop"},
		{service: Service{Runtime: "docker", RuntimeID: "container/name", State: "running"}, action: "stop"},
		{service: Service{Runtime: "docker", RuntimeID: strings.Repeat("a", 64), State: "paused"}, action: "stop"},
		{service: Service{Runtime: "docker", RuntimeID: strings.Repeat("a", 64), State: "running"}, action: "exec"},
	} {
		if err := NewDocker("").ServiceAction(context.Background(), test.service, test.action); err == nil {
			t.Fatalf("unobserved action target accepted: %+v, action=%q", test.service, test.action)
		}
	}
}

func TestPM2ServiceActionUsesFreshProcessIDAndConfiguredHome(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("PM2 action test uses a Linux command shim")
	}
	home := filepath.Join(t.TempDir(), ".pm2")
	bin := t.TempDir()
	record := filepath.Join(t.TempDir(), "action.txt")
	t.Setenv("PM2_ACTION_LOG", record)
	command := "#!/bin/sh\ncase \"$1\" in\n  jlist) printf '%s\\n' '[{\"name\":\"api\",\"pm_id\":7,\"pm2_env\":{\"status\":\"online\"}}]' ;;\n  restart) printf '%s|%s|%s\\n' \"$PM2_HOME\" \"$1\" \"$2\" > \"$PM2_ACTION_LOG\" ;;\n  *) exit 3 ;;\nesac\n"
	if err := os.WriteFile(filepath.Join(bin, "pm2"), []byte(command), 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	collector := NewPM2([]string{home})
	snapshot, err := collector.Collect(context.Background())
	if err != nil || len(snapshot.Services) != 1 {
		t.Fatalf("initial PM2 snapshot = %+v, err=%v", snapshot, err)
	}
	if err = collector.ServiceAction(context.Background(), snapshot.Services[0], "restart"); err != nil {
		t.Fatal(err)
	}
	result, err := os.ReadFile(record)
	if err != nil || string(result) != home+"|restart|7\n" {
		t.Fatalf("PM2 action record = %q, err=%v", result, err)
	}
	if err = NewPM2Snapshot(filepath.Join(t.TempDir(), "snapshot.json")).ServiceAction(context.Background(), snapshot.Services[0], "restart"); err == nil {
		t.Fatal("PM2 snapshot mode allowed an action")
	}
}
