package discovery

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

func TestDockerProxyLabelsAndPublishedPorts(t *testing.T) {
	var container containerSummary
	if err := json.Unmarshal([]byte(`{"Names":["/site"],"State":"running","Ports":[
		{"PrivatePort":80,"PublicPort":8080,"Type":"tcp"},
		{"PrivatePort":80,"PublicPort":8080,"Type":"tcp"},
		{"PrivatePort":443,"PublicPort":8443,"Type":"udp"},
		{"PrivatePort":9000,"Type":"tcp"}]}`), &container); err != nil {
		t.Fatal(err)
	}
	container.Labels = map[string]string{
		"Traefik.http.routers.web-1.rule": `Host("APP.example", "status.example") && !Host("private.example") || ` + "Host(`api.example`)",
		"traefik.http.routers.web.rule":   "Header(`X-Token`, `Host(\"secret.example\")`) || HostRegexp(`secret.example`)",
		"traefik.http.middlewares.auth":   "Host(`secret.example`)",
		"caddy":                           "https://app.example:443, www.example, www.example",
		"caddy_1":                         "http://one.example:8080",
		"caddy_2":                         "https://secret:secret@unsafe.example",
		"caddy_3":                         "unsafe.example/path?token=secret",
		"caddy_4":                         "label.example/path",
		"caddy.header":                    "secret.example",
		"caddy_1.reverse_proxy":           "secret.example",
	}
	at := time.Now().UTC()
	s := Normalize([]containerSummary{container}, at)
	if err := s.Validate(at); err != nil {
		t.Fatal(err)
	}
	service := s.Services[0]
	want := []ProxyDomain{{"api.example", "traefik"}, {"app.example", "caddy"}, {"app.example", "traefik"}, {"one.example", "caddy"}, {"status.example", "traefik"}, {"www.example", "caddy"}}
	if !slices.Equal(service.ProxyDomains, want) || !slices.Equal(service.Ports, []int{80, 443, 9000}) || !slices.Equal(service.PublishedPorts, []int{8080}) {
		t.Fatalf("unexpected normalized metadata: %+v", service)
	}
	container.Labels = map[string]string{"traefik.enable": "false", "traefik.http.routers.web.rule": "Host(`disabled.example`)"}
	if got := Normalize([]containerSummary{container}, at).Services[0].ProxyDomains; len(got) != 0 {
		t.Fatalf("found disabled Traefik hosts: %v", got)
	}
}

func TestDockerProxyCapsKeepServiceReportable(t *testing.T) {
	c := containerSummary{Names: []string{"/web"}, State: "running", Labels: map[string]string{}}
	for i := range maxProxyDomains + 1 {
		c.Labels[fmt.Sprintf("caddy_%d", i)] = fmt.Sprintf("web%d.example", i)
	}
	for i := range maxServicePorts + 1 {
		c.Ports = append(c.Ports, containerPort{PrivatePort: 80, PublicPort: uint16(i + 1), Type: "tcp"})
	}
	at := time.Now().UTC()
	s := Normalize([]containerSummary{c}, at)
	if s.CollectorStatus != "error" || len(s.Services[0].ProxyDomains) != maxProxyDomains || len(s.Services[0].PublishedPorts) != maxServicePorts || s.Validate(at) != nil {
		t.Fatalf("metadata overflow lost the service or went unreported: %+v", s)
	}
}

func writeCaddyfile(t *testing.T, text string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "Caddyfile")
	if err := os.WriteFile(path, []byte(text), 0600); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestCaddyfileStaticSitesAndUpstreams(t *testing.T) {
	path := writeCaddyfile(t, `{
		email ops@example.net
	}
	(unused) { reverse_proxy secret:1234 }
	https://APP.example:443,
	www.example {
		# reverse_proxy secret:1234
		handle_path /api/* {
			reverse_proxy @api http://API_server:3000 {
				header_up Authorization "Bearer secret # }"
			}
		}
		handle {
			route {
				reverse_proxy {
					to localhost:8080 https://secure
				}
			}
		}
		header { reverse_proxy secret:1234 }
	}
	media.example { reverse_proxy /media/* [::1]:8000 127.0.0.1:8081 }
	*.example.org { reverse_proxy http://files }
	`)
	routes, err := ReadCaddyfile(path)
	if err != nil {
		t.Fatal(err)
	}
	want := []ProxyRoute{
		{"app.example", "api_server:3000"}, {"www.example", "api_server:3000"},
		{"app.example", "localhost:8080"}, {"www.example", "localhost:8080"},
		{"app.example", "secure:443"}, {"www.example", "secure:443"},
		{"media.example", "[::1]:8000"}, {"media.example", "127.0.0.1:8081"},
		{"*.example.org", "files:80"},
	}
	if !slices.Equal(routes, want) {
		t.Fatalf("Caddyfile routes: %+v", routes)
	}
	at := time.Now().UTC()
	s := Snapshot{CollectedAt: at, Collectors: map[string]string{"caddy": "ok"}, ProxyRoutes: routes}
	if err = s.Validate(at); err != nil {
		t.Fatal(err)
	}
}

func TestCaddyfileSitePaths(t *testing.T) {
	path := writeCaddyfile(t, `app.example/api { reverse_proxy web:8080 }
	https://APP.example:8443/api/v2/*, other.example/ { reverse_proxy web:8080 }
	"app.example/admin" { reverse_proxy admin:9000 }`)
	routes, err := ReadCaddyfile(path)
	want := []ProxyRoute{{"app.example", "web:8080"}, {"other.example", "web:8080"}, {"app.example", "admin:9000"}}
	if err != nil || !slices.Equal(routes, want) {
		t.Fatalf("routes=%v err=%v", routes, err)
	}
}

func TestCaddyfileRejectsUnsafeSitePaths(t *testing.T) {
	for _, site := range []string{
		"/path", "https://user:secret@site.example/path", "site.example:70000/path",
		"site.example/path?token=secret", "site.example/path#secret", "site.example/{$SECRET}",
	} {
		routes, err := ReadCaddyfile(writeCaddyfile(t, site+" { reverse_proxy web:80 }"))
		if err == nil || len(routes) != 0 || strings.Contains(strings.ToLower(err.Error()), "secret") {
			t.Errorf("%q: routes=%v err=%v", site, routes, err)
		}
	}
}

func TestCaddyfilePartialDoesNotEchoConfig(t *testing.T) {
	for _, line := range []string{
		"import /secret/path", "reverse_proxy {$SECRET}", "reverse_proxy https://user:secret@web:8443",
		"reverse_proxy web:80/path?token=secret", "reverse_proxy unix//secret/socket", "reverse_proxy host:70000",
		"respond <<EOF\nreverse_proxy secret:80\nEOF", "respond \"first line\nreverse_proxy secret:8080\n\"",
		"handle {", "}",
	} {
		path := writeCaddyfile(t, "safe.example\nreverse_proxy localhost:9000\n"+line)
		routes, err := ReadCaddyfile(path)
		if err == nil || strings.Contains(strings.ToLower(err.Error()), "secret") || !slices.Equal(routes, []ProxyRoute{{"safe.example", "localhost:9000"}}) {
			t.Errorf("%q: routes=%v err=%v", line, routes, err)
		}
	}
}

func TestCaddyfileBounds(t *testing.T) {
	file := writeCaddyfile(t, strings.Repeat("a", 1<<20+1))
	if routes, err := ReadCaddyfile(file); err == nil || len(routes) != 0 {
		t.Fatal("accepted oversized Caddyfile")
	}
	file = writeCaddyfile(t, "site.example { reverse_proxy app:80 }")
	link := file + ".link"
	if err := os.Symlink(file, link); err != nil {
		t.Skip(err)
	}
	if routes, err := ReadCaddyfile(link); err == nil || len(routes) != 0 {
		t.Fatal("followed Caddyfile symlink")
	}
	var many strings.Builder
	for i := range maxProxyRoutes + 1 {
		fmt.Fprintf(&many, "site%d.example { reverse_proxy app:80 }\n", i)
	}
	if routes, err := ReadCaddyfile(writeCaddyfile(t, many.String())); err == nil || len(routes) != maxProxyRoutes {
		t.Fatalf("Caddyfile limit: routes=%d err=%v", len(routes), err)
	}
}

func TestSnapshotRejectsUnsafeProxyMetadata(t *testing.T) {
	at := time.Now().UTC()
	for _, route := range []ProxyRoute{
		{"bad.example/path", "web:80"}, {"example.org", "localhost"}, {"example.org", "http://web:80"},
		{"example.org", "user:password@web:80"}, {"example.org", "host:0"}, {"example.org", "web:8080?token"},
	} {
		if (Snapshot{CollectedAt: at, ProxyRoutes: []ProxyRoute{route}}).Validate(at) == nil {
			t.Errorf("accepted invalid proxy route: %+v", route)
		}
	}
	for _, service := range []Service{
		{Runtime: "systemd", PublishedPorts: []int{80}}, {Runtime: "docker", PublishedPorts: []int{65536}},
		{Runtime: "docker", ProxyDomains: []ProxyDomain{{"site.example", "other"}}},
		{Runtime: "docker", ProxyDomains: []ProxyDomain{{"secret@site.example", "caddy"}}},
	} {
		service.ID, service.Name, service.State, service.ObservedAt = "id", "web", "running", at
		if (Snapshot{CollectedAt: at, Services: []Service{service}}).Validate(at) == nil {
			t.Errorf("accepted invalid Docker metadata: %+v", service)
		}
	}
}
