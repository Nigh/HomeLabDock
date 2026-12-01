package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Nigh/HomeLabDock/internal/inventory"
)

func TestOperatorStatusAndTopologyKeepProbeAndDeclaredStateDistinct(t *testing.T) {
	now := time.Now().UTC()
	status := statusResponse{
		SchemaVersion: 1,
		AsOf:          now,
		Hosts: []statusHost{
			{ID: "app-id", Name: "app", Connected: true, LastSeen: now},
			{ID: "cn-id", Name: "cn-probe", Connected: true, LastSeen: now},
			{ID: "us-id", Name: "us-probe", Connected: true, LastSeen: now},
		},
		DeclaredServices: []statusService{{ID: "web", Name: "Web\x1b[2J", HostID: "app-id", Type: "http", HealthCheck: &statusHealthSpec{ProbeHostIDs: []string{"cn-id", "us-id"}}}},
		HealthChecks: []statusHealth{
			{ServiceID: "web", ProbeNode: "cn-probe", State: "down", CheckedAt: now},
			{ServiceID: "web", ProbeNode: "us-probe", State: "healthy", CheckedAt: now},
		},
		DeclaredConnections: []statusConnection{{ID: "web-db", Source: "web", Destination: "db", Type: "database", Protocol: "tcp", Description: "application data"}},
	}
	text := formatStatus(status)
	for _, expected := range []string{"Web", "cn-probe:down", "us-probe:healthy"} {
		if !strings.Contains(text, expected) {
			t.Fatalf("status output missing %q:\n%s", expected, text)
		}
	}
	topology := formatTopology(status)
	for _, expected := range []string{`service "Web\x1b[2J" ("http")`, `"Web\x1b[2J" -> "db"  "database" ("tcp") — "application data"`} {
		if !strings.Contains(topology, expected) {
			t.Fatalf("topology output missing %q:\n%s", expected, topology)
		}
	}
	if strings.Contains(text+topology, "\x1b") {
		t.Fatal("terminal escape sequence was emitted without quoting")
	}
}

func TestOfflineInventoryTextQuotesUntrustedContent(t *testing.T) {
	output := formatInventory(inventory.Inventory{
		SchemaVersion: 1,
		Hosts:         []inventory.Host{{ID: "app", Name: "app", Location: "lab\x1b[2J"}},
		Services:      []inventory.Service{{ID: "web", Name: "web\nnext", HostID: "app", Type: "web"}},
		Connections:   []inventory.Connection{{ID: "web-db", Source: "web", Destination: "db", Type: "database", Description: "credentials\x1b[2J"}},
	})
	if strings.Contains(output, "\x1b") || strings.Contains(output, "web\nnext") {
		t.Fatal("inventory text emitted control characters without quoting")
	}
}

func TestOfflineStatusReadsSnapshotWithoutServerCredentials(t *testing.T) {
	root := t.TempDir()
	dir := filepath.Join(root, "snapshots")
	if err := os.Mkdir(dir, 0700); err != nil {
		t.Fatal(err)
	}
	want := statusResponse{SchemaVersion: 1, AsOf: time.Now().UTC(), Hosts: []statusHost{{ID: "nas", Name: "home-nas", Connected: false, Metrics: &statusHostMetric{DiskReadBytes: 2048, DiskWriteBytes: 4096}}}, DeclaredServices: []statusService{{ID: "web", Name: "web", HostID: "nas", Type: "http"}}}
	data, err := json.Marshal(want)
	if err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(filepath.Join(dir, "state-2026-11-30.json"), data, 0600); err != nil {
		t.Fatal(err)
	}
	got, err := readOfflineStatus(root)
	if err != nil || len(got.Hosts) != 1 || got.Hosts[0].Name != "home-nas" || !got.OfflineSnapshot {
		t.Fatalf("offline status = %+v, err=%v", got, err)
	}
	if got.Hosts[0].Metrics == nil || got.Hosts[0].Metrics.DiskReadBytes != 2048 || got.Hosts[0].Metrics.DiskWriteBytes != 4096 {
		t.Fatalf("offline host metric counters were dropped: %+v", got.Hosts[0].Metrics)
	}
	offline, err := loadOperatorStatus(true, root)
	if err != nil {
		t.Fatal(err)
	}
	details, err := inspectService(offline, "web")
	if err != nil || !offline.OfflineSnapshot || !details.OfflineSnapshot || details.Service.Name != "web" {
		t.Fatalf("offline service inspection = %+v, err=%v", details, err)
	}
	if !strings.Contains(formatServices(offline), "OFFLINE SNAPSHOT") || !strings.Contains(formatServiceDetails(details), "OFFLINE SNAPSHOT") {
		t.Fatal("offline service views did not identify snapshot data")
	}
	if _, err = loadOperatorStatus(false, root); err == nil {
		t.Fatal("online query accepted an offline repository path")
	}
}

func TestOfflineHostListMarksSnapshotAndQuotesNames(t *testing.T) {
	result := hostListFromStatus(statusResponse{
		SchemaVersion:   1,
		AsOf:            time.Date(2026, 11, 30, 12, 0, 0, 0, time.UTC),
		OfflineSnapshot: true,
		Hosts:           []statusHost{{ID: "nas", Name: "nas\x1b[2J", LastSeen: time.Date(2026, 11, 30, 11, 0, 0, 0, time.UTC)}},
	})
	data, err := json.Marshal(result)
	if err != nil {
		t.Fatal(err)
	}
	if !result.OfflineSnapshot || !strings.Contains(string(data), `"offline_snapshot":true`) {
		t.Fatalf("JSON host list lost its offline marker: %s", data)
	}
	text := formatHostList(result)
	if !strings.Contains(text, "OFFLINE SNAPSHOT") || !strings.Contains(text, `"nas\x1b[2J"`) || strings.Contains(text, "\x1b") {
		t.Fatalf("offline host list is unlabeled or unsafe: %q", text)
	}
}

func TestDeclaredOnlyHostsRemainUnknownAndFilterByStableInventoryID(t *testing.T) {
	now := time.Now().UTC()
	status := statusResponse{
		SchemaVersion:    1,
		AsOf:             now,
		Hosts:            []statusHost{{Name: "home-nas", Declared: &inventory.Host{ID: "nas-id", Name: "home-nas", Maintenance: true}}},
		DeclaredServices: []statusService{{ID: "photos", Name: "Photos", HostID: "nas-id", Type: "web", Maintenance: true}},
	}
	list := formatHostList(hostListFromStatus(status))
	if !strings.Contains(list, `"home-nas"`) || !strings.Contains(list, "unknown") || !strings.Contains(list, "maintenance") || strings.Contains(list, "offline") {
		t.Fatalf("declared-only host state = %q", list)
	}
	filtered, err := filterServicesByHost(status, "nas-id")
	if err != nil || len(filtered.DeclaredServices) != 1 || filtered.DeclaredServices[0].ID != "photos" {
		t.Fatalf("stable inventory ID did not filter host services: %+v err=%v", filtered, err)
	}
	if output := formatTopology(status); !strings.Contains(output, "home-nas [unknown]") || !strings.Contains(output, "host in declared maintenance") || !strings.Contains(output, "[maintenance]") {
		t.Fatalf("offline topology omitted declared state: %q", output)
	}
}

func TestPartialDiscoveryErrorKeepsSuccessfulSocketObservationFresh(t *testing.T) {
	now := time.Now().UTC()
	output := formatStatus(statusResponse{ObservedServices: []statusDiscovery{{
		Host:            "mixed-host",
		CollectedAt:     now,
		CollectorStatus: "error",
		CollectorError:  "PM2 daemon unavailable",
		Connections:     []statusObservedSocket{{Protocol: "tcp", LocalAddress: "127.0.0.1", LocalPort: 8080, RemoteAddress: "192.0.2.2", RemotePort: 50000, State: "established", Count: 1}},
	}}})
	if !strings.Contains(output, "discovery error") || !strings.Contains(output, "state=established") || strings.Contains(output, "state=stale/established") {
		t.Fatalf("partial observations were shown as unavailable:\n%s", output)
	}
}

func TestServiceQueriesFilterByHostAndIncludeHealthAndObservations(t *testing.T) {
	now := time.Now().UTC()
	status := statusResponse{
		SchemaVersion: 1,
		AsOf:          now,
		Hosts:         []statusHost{{ID: "h1", Name: "nas"}, {ID: "h2", Name: "vps"}},
		DeclaredServices: []statusService{
			{ID: "svc-web", Name: "web", HostID: "h1", Type: "web", Runtime: "docker", Purpose: "front end"},
			{ID: "svc-db", Name: "db", HostID: "h2", Type: "database"},
			{ID: "svc-ext", Name: "dns", External: true, Type: "external"},
		},
		HealthChecks: []statusHealth{{Host: "nas", ServiceID: "svc-web", ProbeNode: "vps", State: "healthy", CheckedAt: now}},
		ObservedServices: []statusDiscovery{
			{Host: "nas", CollectedAt: now, CollectorStatus: "ok", Services: []statusObservedSvc{{Name: "web", Runtime: "docker", State: "running"}}},
			{Host: "vps", CollectedAt: now, CollectorStatus: "ok", Services: []statusObservedSvc{{Name: "db", Runtime: "systemd", State: "running"}}},
		},
	}
	filtered, err := filterServicesByHost(status, "nas")
	if err != nil {
		t.Fatal(err)
	}
	if len(filtered.DeclaredServices) != 1 || filtered.DeclaredServices[0].ID != "svc-web" || len(filtered.HealthChecks) != 1 || len(filtered.ObservedServices) != 1 {
		t.Fatalf("host filtered services: %+v", filtered)
	}
	details, err := inspectService(status, "svc-web")
	if err != nil {
		t.Fatal(err)
	}
	if details.Host != "nas" || len(details.HealthChecks) != 1 || len(details.Observations) != 1 || details.Observations[0].Service.State != "running" {
		t.Fatalf("service details: %+v", details)
	}
	if output := formatServiceDetails(details); strings.Contains(output, "\x1b") || !strings.Contains(output, "healthy") || !strings.Contains(output, "running") {
		t.Fatalf("service detail output is unsafe or incomplete: %q", output)
	}
	if _, err = filterServicesByHost(status, "missing"); err == nil {
		t.Fatal("unknown host was accepted")
	}
	if _, err = inspectService(status, "missing"); err == nil {
		t.Fatal("unknown service was accepted")
	}
}
