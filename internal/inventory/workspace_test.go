package inventory

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestWorkspaceParsesAndAtomicallyValidatesInventory(t *testing.T) {
	root := t.TempDir()
	w, err := New(root)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = os.Stat(filepath.Join(root, "AGENTS.md")); err != nil {
		t.Fatal("workspace did not generate operator guidance:", err)
	}
	hosts := "schema_version: 1\nhosts:\n  - id: nas-home\n    name: home-nas\n    addresses: [192.0.2.10, 2001:db8::10]\n    ssh_user: ops\n    maintenance: true\n"
	if err = w.Update("hosts.yaml", []byte(hosts)); err != nil {
		t.Fatal(err)
	}
	services := "schema_version: 1\nservices:\n  - id: web-app\n    name: Web app\n    host_id: nas-home\n    type: web\n    maintenance: true\n    ports: [8080]\n    health_check:\n      type: https\n      target: https://photos.example.net/health\n      timeout_seconds: 4\n  - id: public-dns\n    name: Public DNS\n    external: true\n    type: dns\n"
	if err = w.Update("services.yaml", []byte(services)); err != nil {
		t.Fatal(err)
	}
	connections := "schema_version: 1\nconnections:\n  - id: web-to-dns\n    source: web-app\n    destination: public-dns\n    direction: outbound\n    type: service_dependency\n    protocol: udp\n    destination_port: 53\n    logical_dependency: true\n    maintenance: true\n    underlying_transport: wireguard\n    intermediary_connections: [dns-relay]\n    health_check:\n      type: https\n      target: https://photos.example.net/health\n  - id: dns-relay\n    source: public-dns\n    destination: nas-home\n    type: reverse_proxy\n"
	if err = w.Update("connections.yaml", []byte(connections)); err != nil {
		t.Fatal(err)
	}
	view, err := w.Read()
	if err != nil || len(view.Inventory.Hosts) != 1 || len(view.Inventory.Services) != 2 || len(view.Inventory.Connections) != 2 {
		t.Fatalf("unexpected parsed inventory: %+v err=%v", view.Inventory, err)
	}
	connection := view.Inventory.Connections[0]
	if !view.Inventory.Hosts[0].Maintenance || !view.Inventory.Services[0].Maintenance || !connection.Maintenance {
		t.Fatalf("maintenance declarations were not parsed: host=%t service=%t connection=%t", view.Inventory.Hosts[0].Maintenance, view.Inventory.Services[0].Maintenance, connection.Maintenance)
	}
	if !connection.LogicalDependency || connection.UnderlyingTransport != "wireguard" || len(connection.IntermediaryConnections) != 1 || connection.IntermediaryConnections[0] != "dns-relay" || len(connection.HealthProbeHostIDs(view.Inventory)) != 1 || connection.HealthProbeHostIDs(view.Inventory)[0] != "nas-home" {
		t.Fatalf("connection metadata or source-host probe resolution = %+v", connection)
	}
	if err = w.Update("connections.yaml", []byte(strings.Replace(connections, "[dns-relay]", "[missing-relay]", 1))); err == nil {
		t.Fatal("unknown intermediary connection was accepted")
	}
	if err = w.Update("connections.yaml", []byte(strings.Replace(connections, "https://photos.example.net/health", "file:///etc/passwd", 1))); err == nil {
		t.Fatal("unsafe connection health-check URL was accepted")
	}
	invalid := strings.Replace(services, "host_id: nas-home", "host_id: missing", 1)
	if err = w.Update("services.yaml", []byte(invalid)); err == nil {
		t.Fatal("unknown host reference was accepted")
	}
	if _, err = os.ReadFile(filepath.Join(root, "inventory", "services.yaml")); err != nil {
		t.Fatal("failed validation removed the previous inventory file:", err)
	}
	if err = w.Update("../AGENTS.md", []byte("owned")); err == nil {
		t.Fatal("path traversal file name was accepted")
	}
	if err = w.Update("hosts.yaml", []byte(strings.Replace(hosts, "192.0.2.10", "example.net", 1))); err == nil {
		t.Fatal("non-IP host address was accepted")
	}
	if err = w.Update("hosts.yaml", []byte(strings.Replace(hosts, "192.0.2.10, 2001:db8::10", "2001:db8::10, 2001:0DB8:0:0:0:0:0:10", 1))); err == nil {
		t.Fatal("duplicate canonical IP addresses were accepted")
	}
	invalidCheck := strings.Replace(services, "https://photos.example.net/health", "file:///etc/passwd", 1)
	if err = w.Update("services.yaml", []byte(invalidCheck)); err == nil {
		t.Fatal("unsupported health check URL scheme was accepted")
	}
	invalidHTTPPort := strings.Replace(services, "https://photos.example.net/health", "https://photos.example.net:99999/health", 1)
	if err = w.Update("services.yaml", []byte(invalidHTTPPort)); err == nil {
		t.Fatal("out-of-range HTTP health check port was accepted")
	}
	invalidTCP := strings.ReplaceAll(strings.Replace(services, "type: https", "type: tcp", 1), "https://photos.example.net/health", "127.0.0.1:bad")
	if err = w.Update("services.yaml", []byte(invalidTCP)); err == nil {
		t.Fatal("non-numeric TCP health check port was accepted")
	}
}

func TestInventoryRejectsUnknownFieldsAndMultipleDocuments(t *testing.T) {
	w, err := New(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if err = w.Update("hosts.yaml", []byte("schema_version: 1\nhosts: []\nignored: true\n")); err == nil {
		t.Fatal("unknown YAML field was accepted")
	}
	if err = w.Update("hosts.yaml", []byte("schema_version: 1\nhosts: []\n---\nschema_version: 1\nhosts: []\n")); err == nil {
		t.Fatal("multiple YAML documents were accepted")
	}
}

func TestHealthCheckCanProbeFromAnotherManagedHostOrExternalService(t *testing.T) {
	w, err := New(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if err = w.Update("hosts.yaml", []byte("schema_version: 1\nhosts:\n  - id: app\n    name: app\n  - id: probe\n    name: probe\n")); err != nil {
		t.Fatal(err)
	}
	services := "schema_version: 1\nservices:\n  - id: internal-app\n    name: Internal app\n    host_id: app\n    type: web\n    health_check:\n      type: tcp\n      target: app.internal:8080\n      probe_host_ids: [probe, app]\n  - id: external-api\n    name: External API\n    external: true\n    type: web\n    health_check:\n      type: https\n      target: https://api.example.net/health\n      probe_host_id: probe\n"
	if err = w.Update("services.yaml", []byte(services)); err != nil {
		t.Fatal(err)
	}
	view, err := w.Read()
	if err != nil || len(view.Inventory.Services) != 2 || len(view.Inventory.Services[0].HealthProbeHostIDs()) != 2 || !view.Inventory.Services[0].HealthCheckedFrom("app") || !view.Inventory.Services[0].HealthCheckedFrom("probe") || !view.Inventory.Services[1].HealthCheckedFrom("probe") {
		t.Fatalf("cross-host health checks = %+v, err=%v", view.Inventory.Services, err)
	}
	if err = w.Update("services.yaml", []byte(strings.Replace(services, "probe_host_id: probe", "probe_host_id: missing", 1))); err == nil {
		t.Fatal("health check referencing an unknown probe host was accepted")
	}
	if err = w.Update("services.yaml", []byte(strings.Replace(services, "probe_host_ids: [probe, app]", "probe_host_ids: [probe, probe]", 1))); err == nil {
		t.Fatal("duplicate health probe host was accepted")
	}
}

func TestConnectionHealthCheckRequiresManagedProbeForExternalSource(t *testing.T) {
	w, err := New(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if err = w.Update("hosts.yaml", []byte("schema_version: 1\nhosts:\n  - id: probe\n    name: probe\n")); err != nil {
		t.Fatal(err)
	}
	if err = w.Update("services.yaml", []byte("schema_version: 1\nservices:\n  - id: external-api\n    name: External API\n    external: true\n    type: api\n")); err != nil {
		t.Fatal(err)
	}
	connection := "schema_version: 1\nconnections:\n  - id: external-path\n    source: external-api\n    destination: probe\n    type: generic_tcp\n    health_check:\n      type: tcp\n      target: api.example.net:443\n"
	if err = w.Update("connections.yaml", []byte(connection)); err == nil {
		t.Fatal("external connection without a managed probe host was accepted")
	}
	connection = strings.Replace(connection, "      type: tcp", "      probe_host_id: probe\n      type: tcp", 1)
	if err = w.Update("connections.yaml", []byte(connection)); err != nil {
		t.Fatalf("connection with an explicit probe host rejected: %v", err)
	}
	collidingID := strings.Replace(connection, "id: external-path", "id: external-api", 1)
	withoutCheck := strings.Split(collidingID, "    health_check:")[0]
	if err = w.Update("connections.yaml", []byte(withoutCheck)); err != nil {
		t.Fatalf("legacy connection ID collision without a probe was rejected: %v", err)
	}
	if err = w.Update("connections.yaml", []byte(collidingID)); err == nil {
		t.Fatal("connection health check with a service ID collision was accepted")
	}
	if err = w.Update("connections.yaml", []byte(strings.Replace(connection, "type: tcp", "type: process", 1))); err == nil {
		t.Fatal("process-presence check was accepted for a connection")
	}
}

func TestProcessHealthCheckUsesExactSafeSelector(t *testing.T) {
	w, err := New(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if err = w.Update("hosts.yaml", []byte("schema_version: 1\nhosts:\n  - id: app\n    name: app\n")); err != nil {
		t.Fatal(err)
	}
	valid := "schema_version: 1\nservices:\n  - id: worker\n    name: Worker\n    host_id: app\n    type: process\n    health_check:\n      type: process\n      target: queue-worker\n"
	if err = w.Update("services.yaml", []byte(valid)); err != nil {
		t.Fatalf("valid process health check rejected: %v", err)
	}
	for _, name := range []string{"worker;id", "a-name-that-is-too-long"} {
		invalid := strings.Replace(valid, "queue-worker", name, 1)
		if err = w.Update("services.yaml", []byte(invalid)); err == nil {
			t.Fatalf("invalid process selector %q was accepted", name)
		}
	}
}

func TestDockerHealthCheckRequiresLocalComposeService(t *testing.T) {
	w, err := New(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if err = w.Update("hosts.yaml", []byte("schema_version: 1\nhosts:\n  - id: app\n    name: app\n  - id: probe\n    name: probe\n")); err != nil {
		t.Fatal(err)
	}
	valid := "schema_version: 1\nservices:\n  - id: api\n    name: API\n    host_id: app\n    runtime: docker-compose\n    health_check:\n      type: docker\n      target: compose:site/api\n"
	if err = w.Update("services.yaml", []byte(valid)); err != nil {
		t.Fatalf("valid Compose health check rejected: %v", err)
	}
	for _, invalid := range []string{
		strings.Replace(valid, "compose:site/api", "compose:site;id/api", 1),
		strings.Replace(valid, "host_id: app", "external: true", 1),
		strings.Replace(valid, "      target: compose:site/api", "      target: compose:site/api\n      probe_host_id: probe", 1),
	} {
		if err = w.Update("services.yaml", []byte(invalid)); err == nil {
			t.Fatalf("invalid Docker health check accepted:\n%s", invalid)
		}
	}
}

func TestICMPHealthCheckTargetsAreHostnamesOrIPAddresses(t *testing.T) {
	for _, target := range []string{"192.0.2.1", "2001:db8::1", "nas.lan", "example.net."} {
		if !ValidICMPTarget(target) {
			t.Errorf("valid ICMP target %q rejected", target)
		}
	}
	for _, target := range []string{"", "-c", "host:22", "host/path", "bad..host", "has space", strings.Repeat("a", 254)} {
		if ValidICMPTarget(target) {
			t.Errorf("invalid ICMP target %q accepted", target)
		}
	}
	w, err := New(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if err = w.Update("hosts.yaml", []byte("schema_version: 1\nhosts:\n  - id: probe\n    name: probe\n")); err != nil {
		t.Fatal(err)
	}
	service := "schema_version: 1\nservices:\n  - id: public-host\n    name: Public host\n    external: true\n    type: host\n    health_check:\n      type: icmp\n      target: example.net\n      probe_host_id: probe\n"
	if err = w.Update("services.yaml", []byte(service)); err != nil {
		t.Fatalf("valid ICMP health check rejected: %v", err)
	}
	if err = w.Update("services.yaml", []byte(strings.Replace(service, "target: example.net", "target: --help", 1))); err == nil {
		t.Fatal("flag-like ICMP target was accepted")
	}
}

func TestCustomHealthCheckCommandValidationAndInventory(t *testing.T) {
	for _, command := range [][]string{{"/usr/bin/test", "-f", "/etc/hosts"}, {"sh", "-c", "exit 0"}} {
		if !ValidCustomHealthCommand(command) {
			t.Errorf("valid custom command rejected: %#v", command)
		}
	}
	for _, command := range [][]string{nil, {""}, {"cmd", ""}, {"cmd", "bad\x00arg"}, {strings.Repeat("x", 256)}, {"cmd", strings.Repeat("x", 4096)}} {
		if ValidCustomHealthCommand(command) {
			t.Errorf("invalid custom command accepted: %#v", command)
		}
	}
	w, err := New(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if err = w.Update("hosts.yaml", []byte("schema_version: 1\nhosts:\n  - id: probe\n    name: probe\n")); err != nil {
		t.Fatal(err)
	}
	service := "schema_version: 1\nservices:\n  - id: external-api\n    name: External API\n    external: true\n    type: web\n    health_check:\n      type: command\n      command: [/usr/bin/test, -f, /etc/hosts]\n      probe_host_id: probe\n      timeout_seconds: 3\n"
	if err = w.Update("services.yaml", []byte(service)); err != nil {
		t.Fatalf("valid custom health check rejected: %v", err)
	}
	if err = w.Update("services.yaml", []byte(strings.Replace(service, "command: [/usr/bin/test, -f, /etc/hosts]", "command: []", 1))); err == nil {
		t.Fatal("empty custom health command was accepted")
	}
}

func TestReadDirectoryInspectsAWorkspaceWithoutWritingToIt(t *testing.T) {
	root := t.TempDir()
	_, err := New(root)
	if err != nil {
		t.Fatal(err)
	}
	lock := filepath.Join(root, ".homelabdock.lock")
	if _, err = ReadDirectory(root); err != nil {
		t.Fatalf("read while workspace lock exists: %v", err)
	}
	if err = os.Remove(lock); err != nil && !os.IsNotExist(err) {
		t.Fatal(err)
	}
	view, err := ReadDirectory(root)
	if err != nil || view.Inventory.SchemaVersion != 1 {
		t.Fatalf("read offline inventory = %+v, err=%v", view.Inventory, err)
	}
	if _, err = os.Stat(lock); !os.IsNotExist(err) {
		t.Fatalf("offline read created a workspace lock: %v", err)
	}
	if err = os.Remove(filepath.Join(root, "inventory", "connections.yaml")); err != nil {
		t.Fatal(err)
	}
	if _, err = ReadDirectory(root); err == nil {
		t.Fatal("missing inventory file was silently initialized")
	}
}
