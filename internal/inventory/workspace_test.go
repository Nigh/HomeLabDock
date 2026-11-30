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
	hosts := "schema_version: 1\nhosts:\n  - id: nas-home\n    name: home-nas\n    ssh_user: ops\n"
	if err = w.Update("hosts.yaml", []byte(hosts)); err != nil {
		t.Fatal(err)
	}
	services := "schema_version: 1\nservices:\n  - id: web-app\n    name: Web app\n    host_id: nas-home\n    type: web\n    ports: [8080]\n    health_check:\n      type: https\n      target: https://photos.example.net/health\n      timeout_seconds: 4\n  - id: public-dns\n    name: Public DNS\n    external: true\n    type: dns\n"
	if err = w.Update("services.yaml", []byte(services)); err != nil {
		t.Fatal(err)
	}
	connections := "schema_version: 1\nconnections:\n  - id: web-to-dns\n    source: web-app\n    destination: public-dns\n    type: service_dependency\n    protocol: udp\n    destination_port: 53\n"
	if err = w.Update("connections.yaml", []byte(connections)); err != nil {
		t.Fatal(err)
	}
	view, err := w.Read()
	if err != nil || len(view.Inventory.Hosts) != 1 || len(view.Inventory.Services) != 2 || len(view.Inventory.Connections) != 1 {
		t.Fatalf("unexpected parsed inventory: %+v err=%v", view.Inventory, err)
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
