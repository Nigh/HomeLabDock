package discovery

import (
	"context"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

func TestParseProcNetworkTables(t *testing.T) {
	data := []byte("sl local_address rem_address   st\n" +
		"0: 0100007F:1F90 08080808:01BB 01 00000000:00000000 00:00000000 00000000 1000 0 11\n" +
		"1: 00000000:0016 00000000:0000 0A 00000000:00000000 00:00000000 00000000 1000 0 12\n" +
		"2: 0100007F:1F90 08080808:01BB 06 00000000:00000000 00:00000000 00000000 1000 0 13\n")
	rows, err := parseProcNet(data, "tcp", false)
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 3 || rows[0].LocalAddress != "127.0.0.1" || rows[0].LocalPort != 8080 || rows[0].RemoteAddress != "8.8.8.8" || rows[0].RemotePort != 443 || rows[0].State != "established" || rows[1].State != "listen" || rows[1].RemoteAddress != "" || rows[2].State != "time_wait" {
		t.Fatalf("unexpected TCP rows: %+v", rows)
	}
	ipv6, port, err := parseProcAddress("00000000000000000000000001000000:0016", true)
	if err != nil || ipv6 != "::1" || port != 22 {
		t.Fatalf("IPv6 endpoint = %s:%d, err=%v", ipv6, port, err)
	}
	udp, err := parseProcNet([]byte("sl local_address rem_address st\n0: 0100007F:0035 00000000:0000 07 00000000:00000000 00:00000000 00000000 1000 0 4\n"), "udp", false)
	if err != nil || len(udp) != 1 || udp[0].State != "bound" || udp[0].LocalPort != 53 || udp[0].RemoteAddress != "" {
		t.Fatalf("unexpected UDP rows: %+v err=%v", udp, err)
	}
}

func TestNetworkCollectorReadsHostProcfs(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("procfs network tables are Linux-specific")
	}
	snapshot, err := NewNetwork("/proc").Collect(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if err = snapshot.Validate(time.Now()); err != nil {
		t.Fatal(err)
	}
}

func TestNetworkCollectorAggregatesAndValidatesSnapshot(t *testing.T) {
	root := filepath.Join(t.TempDir(), "proc")
	if err := os.MkdirAll(filepath.Join(root, "net"), 0700); err != nil {
		t.Fatal(err)
	}
	tcp := "sl local_address rem_address st\n" + strings.Repeat("0: 0100007F:1F90 08080808:01BB 01 00000000:00000000 00:00000000 00000000 1000 0 11\n", 2)
	udp := "sl local_address rem_address st\n0: 0100007F:0035 00000000:0000 07 00000000:00000000 00:00000000 00000000 1000 0 4\n"
	if err := os.WriteFile(filepath.Join(root, "net", "tcp"), []byte(tcp), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "net", "udp"), []byte(udp), 0600); err != nil {
		t.Fatal(err)
	}
	snapshot, err := NewNetwork(root).Collect(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(snapshot.Connections) != 2 || snapshot.NetworkTruncated {
		t.Fatalf("unexpected aggregate: %+v", snapshot)
	}
	var established, bound *NetworkConnection
	for i := range snapshot.Connections {
		switch snapshot.Connections[i].State {
		case "established":
			established = &snapshot.Connections[i]
		case "bound":
			bound = &snapshot.Connections[i]
		}
	}
	if established == nil || established.Count != 2 || bound == nil || bound.Protocol != "udp" {
		t.Fatalf("connections were not aggregated: %+v", snapshot.Connections)
	}
	if err = snapshot.Validate(time.Now()); err != nil {
		t.Fatal(err)
	}
}

func TestNetworkCollectorAttributesSocketOwners(t *testing.T) {
	root := filepath.Join(t.TempDir(), "proc")
	if err := os.MkdirAll(filepath.Join(root, "net"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(root, "123", "fd"), 0700); err != nil {
		t.Fatal(err)
	}
	data := "sl local_address rem_address st\n0: 0100007F:1F90 08080808:01BB 01 00000000:00000000 00:00000000 00000000 1000 0 42\n"
	if err := os.WriteFile(filepath.Join(root, "net", "tcp"), []byte(data), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "123", "comm"), []byte("nginx\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("socket:[42]", filepath.Join(root, "123", "fd", "7")); err != nil {
		t.Fatal(err)
	}
	snapshot, err := NewNetwork(root).Collect(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(snapshot.Connections) != 1 || len(snapshot.Connections[0].Processes) != 1 || snapshot.Connections[0].Processes[0] != "nginx" {
		t.Fatalf("socket owner was not attributed: %+v", snapshot.Connections)
	}
	if err := snapshot.Validate(time.Now()); err != nil {
		t.Fatal(err)
	}
}

func TestNetworkAggregationCapsGroups(t *testing.T) {
	rows := make([]NetworkConnection, maxNetRecords+1)
	for i := range rows {
		rows[i] = NetworkConnection{Protocol: "tcp", LocalAddress: "127.0.0.1", LocalPort: 1000, RemoteAddress: "192.0.2.1", RemotePort: i + 1, State: "established", Count: 1}
	}
	connections, truncated := aggregateNetwork(rows)
	if !truncated || len(connections) != maxNetRecords {
		t.Fatalf("got %d records, truncated=%v", len(connections), truncated)
	}
}
