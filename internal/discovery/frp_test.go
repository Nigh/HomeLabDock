package discovery

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestFRPCollectsConfiguredProxyWithoutSecrets(t *testing.T) {
	path := filepath.Join(t.TempDir(), "frpc.toml")
	config := `serverAddr = "frps.example.net"
serverPort = 7000
auth.token = "must-not-leak"

[[proxies]]
name = "nas-web"
type = "tcp"
localIP = "127.0.0.1"
localPort = 8080
remotePort = 18080
`
	if err := os.WriteFile(path, []byte(config), 0600); err != nil {
		t.Fatal(err)
	}
	snapshot, err := NewFRP([]string{path}).Collect(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(snapshot.Services) != 1 {
		t.Fatalf("got %d candidates, want one", len(snapshot.Services))
	}
	service := snapshot.Services[0]
	if service.Runtime != "frp" || service.State != "configured" || service.FRP == nil || service.FRP.Role != "client" || service.FRP.ServerAddress != "frps.example.net" || service.FRP.LocalAddress != "127.0.0.1" || service.FRP.LocalPort != 8080 || service.FRP.RemotePort != 18080 {
		t.Fatalf("unexpected FRP candidate: %#v", service)
	}
	if err = snapshot.Validate(time.Now()); err != nil {
		t.Fatal(err)
	}
	encoded, err := json.Marshal(snapshot)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(encoded), "must-not-leak") || strings.Contains(string(encoded), "auth") {
		t.Fatalf("FRP credential leaked into candidate: %s", encoded)
	}
}

func TestFRPCollectsYAMLProxyAndServerPorts(t *testing.T) {
	dir := t.TempDir()
	clientPath := filepath.Join(dir, "frpc.yaml")
	serverPath := filepath.Join(dir, "frps.yaml")
	if err := os.WriteFile(clientPath, []byte("serverAddr: relay.example.net\nproxies:\n  - name: ssh\n    type: tcp\n    localPort: 22\n    remotePort: 6000\n    customDomains: [ssh.example.net]\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(serverPath, []byte("bindAddr: 0.0.0.0\nbindPort: 7000\nvhostHTTPPort: 80\nvhostHTTPSPort: 443\n"), 0600); err != nil {
		t.Fatal(err)
	}
	snapshot, err := NewFRP([]string{clientPath, serverPath}).Collect(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(snapshot.Services) != 2 {
		t.Fatalf("got %d candidates, want client proxy and server", len(snapshot.Services))
	}
	var server Service
	for _, candidate := range snapshot.Services {
		if candidate.FRP != nil && candidate.FRP.Role == "server" {
			server = candidate
		}
	}
	if server.FRP == nil || server.FRP.Role != "server" || len(server.Ports) != 3 || server.Ports[0] != 80 || server.Ports[1] != 443 || server.Ports[2] != 7000 {
		t.Fatalf("unexpected FRP server candidate: %#v", server)
	}
}

func TestFRPRejectsSymlinkAndUnsupportedFormat(t *testing.T) {
	dir := t.TempDir()
	actual := filepath.Join(dir, "real.toml")
	link := filepath.Join(dir, "frpc.toml")
	if err := os.WriteFile(actual, []byte("serverAddr = 'relay.example.net'"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(actual, link); err != nil {
		t.Skipf("symlink unavailable: %v", err)
	}
	if _, err := NewFRP([]string{link}).Collect(context.Background()); err == nil {
		t.Fatal("symlinked configuration was accepted")
	}
	ini := filepath.Join(dir, "frpc.ini")
	if err := os.WriteFile(ini, []byte("[common]\nserver_addr = relay.example.net\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := NewFRP([]string{ini}).Collect(context.Background()); err == nil {
		t.Fatal("unsupported legacy INI configuration was accepted")
	}
}

func TestFRPServerUsesDocumentedDefaultBindPort(t *testing.T) {
	path := filepath.Join(t.TempDir(), "frps.toml")
	if err := os.WriteFile(path, []byte("bindAddr = '0.0.0.0'\n"), 0600); err != nil {
		t.Fatal(err)
	}
	snapshot, err := NewFRP([]string{path}).Collect(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(snapshot.Services) != 1 || len(snapshot.Services[0].Ports) != 1 || snapshot.Services[0].Ports[0] != 7000 {
		t.Fatalf("unexpected default FRP bind candidate: %#v", snapshot.Services)
	}
}
