package discovery

import (
	"context"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func startCaddyUnixServer(t *testing.T, handler http.Handler) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "caddy-admin.sock")
	listener, err := net.Listen("unix", path)
	if err != nil {
		t.Fatal(err)
	}
	server := &http.Server{Handler: handler}
	go func() { _ = server.Serve(listener) }()
	t.Cleanup(func() { _ = server.Close() })
	return "unix://" + path
}

func TestCaddyCollectsActiveHTTPRoutesAndComposeTargets(t *testing.T) {
	config := `{"apps":{"http":{"servers":{"main":{"listen":[":443","127.0.0.1:80","unix//run/caddy.sock"],"routes":[
		{"match":[{"host":["App.Example.NET.","*.wild.example.net"]}],"handle":[{"handler":"reverse_proxy","upstreams":[{"dial":"web:3000"}]}]},
		{"match":[{"host":["api.example.net"]}],"handle":[{"handler":"subroute","routes":[{"handle":[{"handler":"reverse_proxy","upstreams":[{"dial":"api:8080"}]}]}]}]},
		{"match":[{"host":["status.example.net"]}],"handle":[{"handler":"reverse_proxy","upstreams":[{"dial":"10.0.0.1:9090"},{"dial":"10.0.0.2:9090"}]}]},
		{"match":[{"host":["192.168.1.10","internal"]}],"handle":[{"handler":"reverse_proxy","upstreams":[{"dial":"web:3000"}]}]},
		{"handle":[{"handler":"reverse_proxy","upstreams":[{"dial":"web:3000"}]}]},
		{"match":[{"host":["static.example.net"]}],"handle":[{"handler":"file_server"}]}
	]}}}}}`
	adminURL := startCaddyUnixServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || r.URL.Path != "/config/" || r.Host != "localhost:2019" {
			t.Errorf("request = %s %s Host %q, want GET /config/ Host localhost:2019", r.Method, r.URL.Path, r.Host)
			http.Error(w, "unexpected request", http.StatusBadRequest)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, config)
	}))

	collector, err := NewCaddy(adminURL)
	if err != nil {
		t.Fatal(err)
	}
	first, err := collector.Collect(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(first.Services) != 4 {
		t.Fatalf("discovered %d routes, want 4: %+v", len(first.Services), first.Services)
	}
	if first.DetailsTruncated {
		t.Fatal("unexpected truncation")
	}
	if err := first.Validate(time.Now()); err != nil {
		t.Fatalf("invalid discovery snapshot: %v", err)
	}

	byHost := make(map[string]Service, len(first.Services))
	for _, service := range first.Services {
		byHost[service.Name] = service
		if !reflect.DeepEqual(service.Ports, []int{80, 443}) {
			t.Errorf("%s listener ports = %v, want [80 443]", service.Name, service.Ports)
		}
		if service.Runtime != "caddy" || service.State != "configured" || service.ObservedAt.IsZero() {
			t.Errorf("invalid Caddy service metadata: %+v", service)
		}
	}
	for _, host := range []string{"app.example.net", "*.wild.example.net"} {
		if service := byHost[host]; service.ComposeService != "web" || service.Description != "web:3000" {
			t.Errorf("route for %s = %+v", host, service)
		}
	}
	if service := byHost["api.example.net"]; service.ComposeService != "api" || service.Description != "api:8080" {
		t.Errorf("nested route did not inherit its hostname: %+v", service)
	}
	if service := byHost["status.example.net"]; service.ComposeService != "" || service.Description != "10.0.0.1:9090, 10.0.0.2:9090" {
		t.Errorf("multiple external upstreams were incorrectly mapped: %+v", service)
	}

	second, err := collector.Collect(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	for index := range first.Services {
		if first.Services[index].ID != second.Services[index].ID {
			t.Fatalf("route ID changed between collections: %q != %q", first.Services[index].ID, second.Services[index].ID)
		}
	}
}

func TestNewCaddyValidatesUnixAdminURL(t *testing.T) {
	for _, test := range []struct {
		url   string
		valid bool
	}{
		{url: "unix:///run/caddy-admin.sock", valid: true},
		{url: "unix:///run/caddy-admin.sock?token=x", valid: false},
		{url: "unix:///run/caddy-admin.sock#fragment", valid: false},
		{url: "unix://caddy/run/caddy-admin.sock", valid: false},
		{url: "unix:relative.sock", valid: false},
		{url: "unix:///run/../admin.sock", valid: false},
		{url: "http://127.0.0.1:2019", valid: false},
	} {
		_, err := NewCaddy(test.url)
		if (err == nil) != test.valid {
			t.Errorf("NewCaddy(%q) error = %v, valid = %v", test.url, err, test.valid)
		}
	}
}

func TestCaddyRejectsRedirectsAndOversizedConfig(t *testing.T) {
	t.Run("redirect", func(t *testing.T) {
		var targetCalled atomic.Bool
		target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			targetCalled.Store(true)
			_, _ = io.WriteString(w, `{"apps":{}}`)
		}))
		defer target.Close()
		var redirectCalls atomic.Int32
		adminURL := startCaddyUnixServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			redirectCalls.Add(1)
			http.Redirect(w, r, target.URL+"/config/", http.StatusFound)
		}))
		collector, err := NewCaddy(adminURL)
		if err != nil {
			t.Fatal(err)
		}
		if _, err = collector.Collect(context.Background()); err == nil {
			t.Fatal("redirected Caddy endpoint succeeded")
		}
		if redirectCalls.Load() != 1 || targetCalled.Load() {
			t.Fatalf("redirect calls = %d, target called = %v", redirectCalls.Load(), targetCalled.Load())
		}
	})

	t.Run("oversized", func(t *testing.T) {
		adminURL := startCaddyUnixServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			_, _ = io.WriteString(w, strings.Repeat(" ", maxCaddyConfigBytes+1))
		}))
		collector, err := NewCaddy(adminURL)
		if err != nil {
			t.Fatal(err)
		}
		if _, err = collector.Collect(context.Background()); err == nil {
			t.Fatal("oversized Caddy config succeeded")
		}
	})
}

func TestCaddyCapsRouteCandidatesAndMarksTruncation(t *testing.T) {
	var config strings.Builder
	config.WriteString(`{"apps":{"http":{"servers":{"main":{"listen":[":443"],"routes":[`)
	for index := 0; index <= maxCaddyServices; index++ {
		if index != 0 {
			config.WriteByte(',')
		}
		fmt.Fprintf(&config, `{"match":[{"host":["app-%d.example.net"]}],"handle":[{"handler":"reverse_proxy","upstreams":[{"dial":"web:8080"}]}]}`, index)
	}
	config.WriteString(`]}}}}}`)
	adminURL := startCaddyUnixServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, config.String())
	}))
	collector, err := NewCaddy(adminURL)
	if err != nil {
		t.Fatal(err)
	}
	snapshot, err := collector.Collect(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(snapshot.Services) != maxCaddyServices || !snapshot.DetailsTruncated {
		t.Fatalf("snapshot routes/truncation = %d/%v, want %d/true", len(snapshot.Services), snapshot.DetailsTruncated, maxCaddyServices)
	}
}
