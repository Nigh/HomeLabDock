package main

import (
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/Nigh/HomeLabDock/internal/inventory"
)

type statusResponse struct {
	SchemaVersion         int                    `json:"schema_version"`
	AsOf                  time.Time              `json:"as_of"`
	OfflineSnapshot       bool                   `json:"offline_snapshot,omitempty"`
	Hosts                 []statusHost           `json:"hosts"`
	DeclaredServices      []statusService        `json:"declared_services"`
	ObservedServices      []statusDiscovery      `json:"observed_services"`
	HealthChecks          []statusHealth         `json:"health_checks"`
	DeclaredConnections   []statusConnection     `json:"declared_connections"`
	ManagementConnections []statusManagementLink `json:"management_connections"`
}

type statusHost struct {
	ID        string            `json:"id"`
	Name      string            `json:"name"`
	Declared  *inventory.Host   `json:"declared,omitempty"`
	Connected bool              `json:"connected"`
	LastSeen  time.Time         `json:"last_seen"`
	Metrics   *statusHostMetric `json:"metrics,omitempty"`
}

type hostListResponse struct {
	SchemaVersion   int          `json:"schema_version"`
	AsOf            time.Time    `json:"as_of,omitempty"`
	OfflineSnapshot bool         `json:"offline_snapshot,omitempty"`
	Nodes           []statusHost `json:"nodes"`
}

type statusHostMetric struct {
	CollectedAt       time.Time `json:"collected_at"`
	CPUPercent        *float64  `json:"cpu_percent,omitempty"`
	MemoryUsedPercent float64   `json:"memory_used_percent"`
	Load1             float64   `json:"load_1"`
	DiskReadBytes     uint64    `json:"disk_read_bytes,omitempty"`
	DiskWriteBytes    uint64    `json:"disk_write_bytes,omitempty"`
}

type statusService struct {
	ID          string            `json:"id"`
	Name        string            `json:"name"`
	HostID      string            `json:"host_id,omitempty"`
	External    bool              `json:"external,omitempty"`
	Type        string            `json:"type"`
	Runtime     string            `json:"runtime,omitempty"`
	Purpose     string            `json:"purpose,omitempty"`
	ConfigFiles []string          `json:"config_files,omitempty"`
	Endpoints   []string          `json:"endpoints,omitempty"`
	Ports       []int             `json:"ports,omitempty"`
	DependsOn   []string          `json:"depends_on,omitempty"`
	Maintenance bool              `json:"maintenance,omitempty"`
	HealthCheck *statusHealthSpec `json:"health_check,omitempty"`
}

type statusHealthSpec struct {
	ProbeHostID  string   `json:"probe_host_id,omitempty"`
	ProbeHostIDs []string `json:"probe_host_ids,omitempty"`
}

type statusDiscovery struct {
	Host             string                 `json:"host"`
	CollectedAt      time.Time              `json:"collected_at"`
	CollectorStatus  string                 `json:"collector_status"`
	CollectorError   string                 `json:"collector_error,omitempty"`
	Services         []statusObservedSvc    `json:"services"`
	Connections      []statusObservedSocket `json:"connections,omitempty"`
	NetworkTruncated bool                   `json:"network_truncated,omitempty"`
}

type statusObservedSvc struct {
	Name    string `json:"name"`
	Runtime string `json:"runtime"`
	State   string `json:"state"`
	Health  string `json:"health,omitempty"`
	Image   string `json:"image,omitempty"`
}

type statusObservedSocket struct {
	Protocol      string `json:"protocol"`
	LocalAddress  string `json:"local_address"`
	LocalPort     int    `json:"local_port"`
	RemoteAddress string `json:"remote_address,omitempty"`
	RemotePort    int    `json:"remote_port,omitempty"`
	State         string `json:"state"`
	Count         int    `json:"count"`
}

type statusHealth struct {
	Host      string    `json:"host"`
	ServiceID string    `json:"service_id"`
	ProbeNode string    `json:"probe_node"`
	State     string    `json:"state"`
	CheckedAt time.Time `json:"checked_at"`
}

type serviceDetails struct {
	SchemaVersion   int                  `json:"schema_version"`
	AsOf            time.Time            `json:"as_of"`
	OfflineSnapshot bool                 `json:"offline_snapshot,omitempty"`
	Service         statusService        `json:"service"`
	Host            string               `json:"host,omitempty"`
	HealthChecks    []statusHealth       `json:"health_checks"`
	Observations    []serviceObservation `json:"observations"`
}

type serviceObservation struct {
	Host            string            `json:"host"`
	CollectedAt     time.Time         `json:"collected_at"`
	CollectorStatus string            `json:"collector_status"`
	Service         statusObservedSvc `json:"service"`
}

type statusConnection struct {
	ID          string `json:"id"`
	Source      string `json:"source"`
	Destination string `json:"destination"`
	Type        string `json:"type"`
	Protocol    string `json:"protocol,omitempty"`
	Description string `json:"description,omitempty"`
	Maintenance bool   `json:"maintenance,omitempty"`
}

type statusManagementLink struct {
	Source          string    `json:"source"`
	Destination     string    `json:"destination"`
	Type            string    `json:"type"`
	State           string    `json:"state"`
	LastObservation time.Time `json:"last_observation"`
}

func operatorStatus(args []string, topology bool) {
	name := "status"
	if topology {
		name = "topology"
	}
	fs := flag.NewFlagSet(name, flag.ExitOnError)
	asJSON := fs.Bool("json", false, "output JSON")
	offline := fs.Bool("offline", false, "read the latest snapshot from an infrastructure repository")
	path := fs.String("path", ".", "infrastructure repository path (with --offline)")
	_ = fs.Parse(args)
	if fs.NArg() != 0 {
		fmt.Fprintln(os.Stderr, "unexpected arguments")
		os.Exit(2)
	}
	status, err := loadOperatorStatus(*offline, *path)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	if *asJSON {
		_ = json.NewEncoder(os.Stdout).Encode(status)
		return
	}
	var output string
	if topology {
		output = formatTopology(status)
	} else {
		output = formatStatus(status)
	}
	if *offline {
		output = "OFFLINE SNAPSHOT — current live state is unavailable\n" + output
	}
	_, _ = io.WriteString(os.Stdout, output)
}

func loadOperatorStatus(offline bool, path string) (statusResponse, error) {
	if offline {
		return readOfflineStatus(path)
	}
	if path != "." {
		return statusResponse{}, errors.New("--path requires --offline")
	}
	return fetchOperatorStatus()
}

func hostListFromStatus(status statusResponse) hostListResponse {
	return hostListResponse{SchemaVersion: status.SchemaVersion, AsOf: status.AsOf, OfflineSnapshot: status.OfflineSnapshot, Nodes: status.Hosts}
}

func formatHostList(result hostListResponse) string {
	var out strings.Builder
	if result.OfflineSnapshot {
		out.WriteString("OFFLINE SNAPSHOT — current live state is unavailable\n")
	}
	for _, host := range result.Nodes {
		fmt.Fprintf(&out, "%-24s %-8s last seen %s", strconv.Quote(host.Name), hostState(host, time.Now()), timeOrUnknown(host.LastSeen))
		if host.Declared != nil && host.Declared.Maintenance {
			out.WriteString(" maintenance")
		}
		out.WriteByte('\n')
	}
	return out.String()
}

func operatorServices(args []string) {
	fs := flag.NewFlagSet("services", flag.ExitOnError)
	hostFilter := fs.String("host", "", "filter by host ID or name")
	asJSON := fs.Bool("json", false, "output JSON")
	offline := fs.Bool("offline", false, "read the latest snapshot without the Server")
	path := fs.String("path", ".", "infrastructure repository path (with --offline)")
	_ = fs.Parse(args)
	if fs.NArg() != 0 {
		fmt.Fprintln(os.Stderr, "usage: labctl services [--host HOST] [--json] [--offline --path DIR]")
		os.Exit(2)
	}
	status, err := loadOperatorStatus(*offline, *path)
	if err == nil && *hostFilter != "" {
		status, err = filterServicesByHost(status, *hostFilter)
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	if *asJSON {
		_ = json.NewEncoder(os.Stdout).Encode(status)
		return
	}
	_, _ = io.WriteString(os.Stdout, formatServices(status))
}

func operatorService(args []string) {
	fs := flag.NewFlagSet("service", flag.ExitOnError)
	asJSON := fs.Bool("json", false, "output JSON")
	offline := fs.Bool("offline", false, "read the latest snapshot without the Server")
	path := fs.String("path", ".", "infrastructure repository path (with --offline)")
	_ = fs.Parse(args)
	if fs.NArg() != 1 {
		fmt.Fprintln(os.Stderr, "usage: labctl service [--json] [--offline --path DIR] <id>")
		os.Exit(2)
	}
	status, err := loadOperatorStatus(*offline, *path)
	if err == nil {
		var details serviceDetails
		details, err = inspectService(status, fs.Arg(0))
		if err == nil {
			if *asJSON {
				_ = json.NewEncoder(os.Stdout).Encode(details)
			} else {
				_, _ = io.WriteString(os.Stdout, formatServiceDetails(details))
			}
			return
		}
	}
	fmt.Fprintln(os.Stderr, err)
	os.Exit(1)
}

func filterServicesByHost(status statusResponse, query string) (statusResponse, error) {
	var host *statusHost
	for i := range status.Hosts {
		if status.Hosts[i].ID == query || inventoryHostID(status.Hosts[i]) == query || status.Hosts[i].Name == query {
			host = &status.Hosts[i]
			break
		}
	}
	if host == nil {
		return statusResponse{}, fmt.Errorf("unknown host %q", query)
	}
	status.Hosts = []statusHost{*host}
	serviceIDs := make(map[string]bool)
	services := status.DeclaredServices[:0]
	for _, service := range status.DeclaredServices {
		if service.HostID == inventoryHostID(*host) {
			services = append(services, service)
			serviceIDs[service.ID] = true
		}
	}
	status.DeclaredServices = services
	health := status.HealthChecks[:0]
	for _, check := range status.HealthChecks {
		if serviceIDs[check.ServiceID] {
			health = append(health, check)
		}
	}
	status.HealthChecks = health
	observed := status.ObservedServices[:0]
	for _, snapshot := range status.ObservedServices {
		if snapshot.Host == host.Name {
			observed = append(observed, snapshot)
		}
	}
	status.ObservedServices = observed
	return status, nil
}

func inspectService(status statusResponse, id string) (serviceDetails, error) {
	for _, service := range status.DeclaredServices {
		if service.ID != id {
			continue
		}
		details := serviceDetails{SchemaVersion: 1, AsOf: status.AsOf, OfflineSnapshot: status.OfflineSnapshot, Service: service, HealthChecks: []statusHealth{}, Observations: []serviceObservation{}}
		for _, host := range status.Hosts {
			if inventoryHostID(host) == service.HostID {
				details.Host = host.Name
				break
			}
		}
		for _, check := range status.HealthChecks {
			if check.ServiceID == service.ID {
				details.HealthChecks = append(details.HealthChecks, check)
			}
		}
		for _, snapshot := range status.ObservedServices {
			if snapshot.Host != details.Host {
				continue
			}
			for _, observation := range snapshot.Services {
				if observation.Name == service.Name && (service.Runtime == "" || observation.Runtime == service.Runtime) {
					details.Observations = append(details.Observations, serviceObservation{Host: snapshot.Host, CollectedAt: snapshot.CollectedAt, CollectorStatus: snapshot.CollectorStatus, Service: observation})
				}
			}
		}
		return details, nil
	}
	return serviceDetails{}, fmt.Errorf("unknown declared service %q", id)
}

func formatServices(status statusResponse) string {
	var out strings.Builder
	if status.OfflineSnapshot {
		out.WriteString("OFFLINE SNAPSHOT — current live state is unavailable\n")
	}
	fmt.Fprintf(&out, "Services as of %s\n", status.AsOf.Format(time.RFC3339))
	hosts := make(map[string]string, len(status.Hosts))
	for _, host := range status.Hosts {
		hosts[inventoryHostID(host)] = host.Name
	}
	for _, service := range status.DeclaredServices {
		location := hosts[service.HostID]
		if service.External {
			location = "external"
		}
		fmt.Fprintf(&out, "declared %-24s id=%q host=%q type=%q", strconv.Quote(service.Name), service.ID, location, service.Type)
		for _, check := range latestServiceHealth(status.HealthChecks, service.ID) {
			state := check.State
			if time.Since(check.CheckedAt) > 3*time.Minute {
				state = "stale"
			}
			fmt.Fprintf(&out, " health[%q]=%q", check.ProbeNode, state)
		}
		if service.HealthCheck != nil && len(latestServiceHealth(status.HealthChecks, service.ID)) == 0 {
			out.WriteString(" health=unknown")
		}
		out.WriteByte('\n')
	}
	for _, snapshot := range status.ObservedServices {
		for _, service := range snapshot.Services {
			state := service.State
			if snapshot.CollectorStatus != "ok" || time.Since(snapshot.CollectedAt) > 3*time.Minute {
				state = "stale/" + state
			}
			fmt.Fprintf(&out, "observed %-24s host=%q runtime=%q state=%q\n", strconv.Quote(service.Name), snapshot.Host, service.Runtime, state)
		}
	}
	return out.String()
}

func formatServiceDetails(details serviceDetails) string {
	service := details.Service
	var out strings.Builder
	if details.OfflineSnapshot {
		out.WriteString("OFFLINE SNAPSHOT — current live state is unavailable\n")
	}
	fmt.Fprintf(&out, "Service %s\nID: %q\nHost: %q\nType: %q\nRuntime: %q\n", strconv.Quote(service.Name), service.ID, details.Host, service.Type, service.Runtime)
	if service.Purpose != "" {
		fmt.Fprintf(&out, "Purpose: %q\n", service.Purpose)
	}
	if len(service.ConfigFiles) > 0 {
		fmt.Fprintf(&out, "Config: %q\n", service.ConfigFiles)
	}
	if len(service.Endpoints) > 0 {
		fmt.Fprintf(&out, "Endpoints: %q\n", service.Endpoints)
	}
	if len(service.DependsOn) > 0 {
		fmt.Fprintf(&out, "Depends on: %q\n", service.DependsOn)
	}
	if service.HealthCheck == nil {
		out.WriteString("Health check: not configured\n")
	} else {
		probes := service.HealthCheck.ProbeHostIDs
		if len(probes) == 0 && service.HealthCheck.ProbeHostID != "" {
			probes = []string{service.HealthCheck.ProbeHostID}
		}
		fmt.Fprintf(&out, "Health check configured for probes %q\n", probes)
		if len(details.HealthChecks) == 0 {
			out.WriteString("Health: unknown (no observations)\n")
		}
	}
	for _, check := range details.HealthChecks {
		state := check.State
		if time.Since(check.CheckedAt) > 3*time.Minute {
			state = "stale"
		}
		fmt.Fprintf(&out, "Health from %q: %q at %s\n", check.ProbeNode, state, check.CheckedAt.Format(time.RFC3339))
	}
	for _, observation := range details.Observations {
		state := observation.Service.State
		if observation.CollectorStatus != "ok" || time.Since(observation.CollectedAt) > 3*time.Minute {
			state = "stale/" + state
		}
		fmt.Fprintf(&out, "Observed %q: %q via %q at %s\n", observation.Service.Runtime, state, observation.Host, observation.CollectedAt.Format(time.RFC3339))
	}
	return out.String()
}

func readOfflineStatus(root string) (statusResponse, error) {
	base, err := filepath.Abs(root)
	if err != nil {
		return statusResponse{}, err
	}
	info, err := os.Lstat(base)
	if err != nil || !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
		return statusResponse{}, errors.New("offline repository path must be a real directory")
	}
	dir := filepath.Join(base, "snapshots")
	info, err = os.Lstat(dir)
	if err != nil || !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
		return statusResponse{}, errors.New("offline repository has no safe snapshots directory")
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return statusResponse{}, err
	}
	var names []string
	for _, entry := range entries {
		if !entry.IsDir() && strings.HasPrefix(entry.Name(), "state-") && strings.HasSuffix(entry.Name(), ".json") {
			names = append(names, entry.Name())
		}
	}
	sort.Sort(sort.Reverse(sort.StringSlice(names)))
	if len(names) == 0 {
		return statusResponse{}, errors.New("offline repository has no exported status snapshot")
	}
	path := filepath.Join(dir, names[0])
	info, err = os.Lstat(path)
	if err != nil || !info.Mode().IsRegular() || info.Size() > 8<<20 {
		return statusResponse{}, errors.New("latest offline status snapshot is unsafe or larger than 8 MiB")
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return statusResponse{}, err
	}
	var status statusResponse
	if err = json.Unmarshal(data, &status); err != nil {
		return statusResponse{}, fmt.Errorf("decode offline status snapshot: %w", err)
	}
	if status.SchemaVersion != 1 || status.AsOf.IsZero() || status.AsOf.After(time.Now().Add(time.Minute)) {
		return statusResponse{}, errors.New("offline status snapshot has an unsupported schema or timestamp")
	}
	status.OfflineSnapshot = true
	return status, nil
}

func fetchOperatorStatus() (statusResponse, error) {
	u, err := url.Parse(serverURL())
	if err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Host == "" {
		return statusResponse{}, errors.New("HOMELABDOCK_SERVER must use http or https")
	}
	u.Path = strings.TrimRight(u.Path, "/") + "/api/status"
	req, err := http.NewRequest(http.MethodGet, u.String(), nil)
	if err != nil {
		return statusResponse{}, err
	}
	req.Header.Set("Authorization", "Bearer "+adminToken())
	accessHeaders(req.Header)
	resp, err := (&http.Client{Timeout: 10 * time.Second}).Do(req)
	if err != nil {
		return statusResponse{}, err
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(io.LimitReader(resp.Body, 8<<20+1))
	if err != nil {
		return statusResponse{}, err
	}
	if len(data) > 8<<20 {
		return statusResponse{}, errors.New("status response exceeds 8 MiB")
	}
	if resp.StatusCode != http.StatusOK {
		return statusResponse{}, fmt.Errorf("server returned %s: %q", resp.Status, strings.TrimSpace(string(data)))
	}
	var status statusResponse
	if err = json.Unmarshal(data, &status); err != nil {
		return statusResponse{}, fmt.Errorf("decode status response: %w", err)
	}
	if status.SchemaVersion != 1 {
		return statusResponse{}, fmt.Errorf("unsupported status schema version %d", status.SchemaVersion)
	}
	return status, nil
}

func formatStatus(status statusResponse) string {
	var out strings.Builder
	hostNames := make(map[string]string, len(status.Hosts))
	for _, host := range status.Hosts {
		hostNames[inventoryHostID(host)] = host.Name
	}
	fmt.Fprintf(&out, "Status as of %s\nHosts: %d  Declared services: %d\n", status.AsOf.Format(time.RFC3339), len(status.Hosts), len(status.DeclaredServices))
	for _, host := range status.Hosts {
		fmt.Fprintf(&out, "\n%s  %s  last seen %s", host.Name, hostState(host, time.Now()), timeOrUnknown(host.LastSeen))
		if host.Declared != nil && host.Declared.Maintenance {
			out.WriteString("  maintenance")
		}
		if host.Metrics != nil {
			if time.Since(host.Metrics.CollectedAt) > 90*time.Second {
				fmt.Fprintf(&out, "  metrics stale (%s)", host.Metrics.CollectedAt.Format(time.RFC3339))
			} else if host.Metrics.CPUPercent == nil {
				fmt.Fprintf(&out, "  CPU unknown  memory %.1f%%  load %.2f", host.Metrics.MemoryUsedPercent, host.Metrics.Load1)
			} else {
				fmt.Fprintf(&out, "  CPU %.1f%%  memory %.1f%%  load %.2f", *host.Metrics.CPUPercent, host.Metrics.MemoryUsedPercent, host.Metrics.Load1)
			}
		}
		out.WriteByte('\n')
	}
	if len(status.DeclaredServices) > 0 {
		out.WriteString("\nDeclared services\n")
		for _, service := range status.DeclaredServices {
			location := service.HostID
			if hostNames[location] != "" {
				location = hostNames[location]
			}
			if service.External {
				location = "external"
			}
			fmt.Fprintf(&out, "  %-24s host=%-18s type=%s", strconv.Quote(service.Name), location, strconv.Quote(service.Type))
			if service.Maintenance {
				out.WriteString(" maintenance")
			}
			for _, result := range latestServiceHealth(status.HealthChecks, service.ID) {
				state := result.State
				if time.Since(result.CheckedAt) > 3*time.Minute {
					state = "stale"
				}
				fmt.Fprintf(&out, "  %s:%s", result.ProbeNode, state)
			}
			if service.HealthCheck != nil && len(latestServiceHealth(status.HealthChecks, service.ID)) == 0 {
				out.WriteString("  health=unknown")
			}
			out.WriteByte('\n')
		}
	}
	for _, snapshot := range status.ObservedServices {
		if snapshot.CollectorStatus == "error" || snapshot.CollectorStatus == "disabled" {
			fmt.Fprintf(&out, "\n%s discovery %s: %q\n", snapshot.Host, snapshot.CollectorStatus, snapshot.CollectorError)
			if len(snapshot.Services) == 0 && len(snapshot.Connections) == 0 {
				continue
			}
		}
		for _, service := range snapshot.Services {
			state := service.State
			if time.Since(snapshot.CollectedAt) > 3*time.Minute {
				state = "stale"
			}
			fmt.Fprintf(&out, "  observed %-20s host=%-18s runtime=%-12s state=%s", strconv.Quote(service.Name), snapshot.Host, strconv.Quote(service.Runtime), state)
			if service.Health != "" {
				fmt.Fprintf(&out, " health=%s", service.Health)
			}
			out.WriteByte('\n')
		}
		for _, socket := range snapshot.Connections {
			state := socket.State
			if snapshot.CollectorStatus == "disabled" || time.Since(snapshot.CollectedAt) > 3*time.Minute {
				state = "stale/" + state
			}
			local := net.JoinHostPort(socket.LocalAddress, strconv.Itoa(socket.LocalPort))
			remote := ""
			if socket.RemoteAddress != "" {
				remote = net.JoinHostPort(socket.RemoteAddress, strconv.Itoa(socket.RemotePort))
			}
			fmt.Fprintf(&out, "  socket %-3s host=%-18s local=%-24s remote=%-24s state=%s count=%d\n", socket.Protocol, snapshot.Host, local, remote, state, socket.Count)
		}
		if snapshot.NetworkTruncated {
			fmt.Fprintf(&out, "  %s socket view was capped at 512 groups\n", snapshot.Host)
		}
	}
	return out.String()
}

func formatTopology(status statusResponse) string {
	var out strings.Builder
	fmt.Fprintf(&out, "Topology as of %s\n", status.AsOf.Format(time.RFC3339))
	hosts := make(map[string]string, len(status.Hosts))
	for _, host := range status.Hosts {
		hosts[host.ID] = host.Name
	}
	for _, host := range status.Hosts {
		state := "unknown"
		state = hostState(host, time.Now())
		fmt.Fprintf(&out, "\n%s [%s]\n", host.Name, state)
		if host.Declared != nil && host.Declared.Maintenance {
			out.WriteString("  host in declared maintenance\n")
		}
		for _, service := range status.DeclaredServices {
			if service.HostID == inventoryHostID(host) {
				maintenance := ""
				if service.Maintenance {
					maintenance = " [maintenance]"
				}
				fmt.Fprintf(&out, "  service %s (%s)%s\n", strconv.Quote(service.Name), strconv.Quote(service.Type), maintenance)
			}
		}
	}
	for _, service := range status.DeclaredServices {
		if service.External {
			fmt.Fprintf(&out, "\n%s [external, %s]\n", strconv.Quote(service.Name), strconv.Quote(service.Type))
		}
	}
	if len(status.DeclaredConnections) > 0 {
		out.WriteString("\nDeclared connections\n")
		for _, connection := range status.DeclaredConnections {
			fmt.Fprintf(&out, "  %s -> %s  %s", strconv.Quote(topologyName(connection.Source, hosts, status.DeclaredServices)), strconv.Quote(topologyName(connection.Destination, hosts, status.DeclaredServices)), strconv.Quote(connection.Type))
			if connection.Protocol != "" {
				fmt.Fprintf(&out, " (%s)", strconv.Quote(connection.Protocol))
			}
			if connection.Description != "" {
				fmt.Fprintf(&out, " — %s", strconv.Quote(connection.Description))
			}
			if connection.Maintenance {
				out.WriteString(" [maintenance]")
			}
			out.WriteByte('\n')
		}
	}
	if len(status.ManagementConnections) > 0 {
		out.WriteString("\nManagement links\n")
		for _, link := range status.ManagementConnections {
			fmt.Fprintf(&out, "  %s -> %s  %s\n", link.Source, link.Destination, link.State)
		}
	}
	return out.String()
}

func latestServiceHealth(items []statusHealth, serviceID string) []statusHealth {
	latest := map[string]statusHealth{}
	for _, item := range items {
		if item.ServiceID != serviceID {
			continue
		}
		if current, ok := latest[item.ProbeNode]; !ok || item.CheckedAt.After(current.CheckedAt) {
			latest[item.ProbeNode] = item
		}
	}
	result := make([]statusHealth, 0, len(latest))
	for _, item := range latest {
		result = append(result, item)
	}
	sort.Slice(result, func(i, j int) bool { return result[i].ProbeNode < result[j].ProbeNode })
	return result
}

func topologyName(id string, hosts map[string]string, services []statusService) string {
	if name := hosts[id]; name != "" {
		return name
	}
	for _, service := range services {
		if service.ID == id {
			return service.Name
		}
	}
	return id
}

func timeOrUnknown(at time.Time) string {
	if at.IsZero() {
		return "unknown"
	}
	return at.Format(time.RFC3339)
}

func inventoryHostID(host statusHost) string {
	if host.Declared != nil {
		return host.Declared.ID
	}
	return host.ID
}

func hostState(host statusHost, now time.Time) string {
	if host.Connected {
		return "online"
	}
	if !host.LastSeen.IsZero() && now.Sub(host.LastSeen) > 90*time.Second {
		return "stale"
	}
	return "unknown"
}
