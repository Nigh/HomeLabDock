package main

import (
	"strings"
	"testing"
	"time"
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
		DeclaredServices: []statusService{{ID: "web", Name: "Web", HostID: "app-id", Type: "http", HealthCheck: &statusHealthSpec{ProbeHostIDs: []string{"cn-id", "us-id"}}}},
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
	for _, expected := range []string{"service Web (http)", "Web -> db  database (tcp) — application data"} {
		if !strings.Contains(topology, expected) {
			t.Fatalf("topology output missing %q:\n%s", expected, topology)
		}
	}
}
