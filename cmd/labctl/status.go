package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"sort"
	"strings"
	"time"
)

type statusResponse struct {
	SchemaVersion         int                    `json:"schema_version"`
	AsOf                  time.Time              `json:"as_of"`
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
	Connected bool              `json:"connected"`
	LastSeen  time.Time         `json:"last_seen"`
	Metrics   *statusHostMetric `json:"metrics,omitempty"`
}

type statusHostMetric struct {
	CollectedAt       time.Time `json:"collected_at"`
	CPUPercent        *float64  `json:"cpu_percent,omitempty"`
	MemoryUsedPercent float64   `json:"memory_used_percent"`
	Load1             float64   `json:"load_1"`
}

type statusService struct {
	ID          string            `json:"id"`
	Name        string            `json:"name"`
	HostID      string            `json:"host_id,omitempty"`
	External    bool              `json:"external,omitempty"`
	Type        string            `json:"type"`
	Runtime     string            `json:"runtime,omitempty"`
	HealthCheck *statusHealthSpec `json:"health_check,omitempty"`
}

type statusHealthSpec struct {
	ProbeHostID  string   `json:"probe_host_id,omitempty"`
	ProbeHostIDs []string `json:"probe_host_ids,omitempty"`
}

type statusDiscovery struct {
	Host            string              `json:"host"`
	CollectedAt     time.Time           `json:"collected_at"`
	CollectorStatus string              `json:"collector_status"`
	CollectorError  string              `json:"collector_error,omitempty"`
	Services        []statusObservedSvc `json:"services"`
}

type statusObservedSvc struct {
	Name    string `json:"name"`
	Runtime string `json:"runtime"`
	State   string `json:"state"`
	Health  string `json:"health,omitempty"`
	Image   string `json:"image,omitempty"`
}

type statusHealth struct {
	Host      string    `json:"host"`
	ServiceID string    `json:"service_id"`
	ProbeNode string    `json:"probe_node"`
	State     string    `json:"state"`
	CheckedAt time.Time `json:"checked_at"`
}

type statusConnection struct {
	ID          string `json:"id"`
	Source      string `json:"source"`
	Destination string `json:"destination"`
	Type        string `json:"type"`
	Protocol    string `json:"protocol,omitempty"`
	Description string `json:"description,omitempty"`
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
	_ = fs.Parse(args)
	if fs.NArg() != 0 {
		fmt.Fprintln(os.Stderr, "unexpected arguments")
		os.Exit(2)
	}
	status, err := fetchOperatorStatus()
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
	_, _ = io.WriteString(os.Stdout, output)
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
		return statusResponse{}, fmt.Errorf("server returned %s: %s", resp.Status, strings.TrimSpace(string(bytes.TrimSpace(data))))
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
		hostNames[host.ID] = host.Name
	}
	fmt.Fprintf(&out, "Status as of %s\nHosts: %d  Declared services: %d\n", status.AsOf.Format(time.RFC3339), len(status.Hosts), len(status.DeclaredServices))
	for _, host := range status.Hosts {
		state := "unknown"
		if host.Connected {
			state = "online"
		} else if !host.LastSeen.IsZero() && time.Since(host.LastSeen) > 90*time.Second {
			state = "stale"
		}
		fmt.Fprintf(&out, "\n%s  %s  last seen %s", host.Name, state, timeOrUnknown(host.LastSeen))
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
			fmt.Fprintf(&out, "  %-24s host=%-18s type=%s", service.Name, location, service.Type)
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
			fmt.Fprintf(&out, "\n%s discovery %s: %s\n", snapshot.Host, snapshot.CollectorStatus, snapshot.CollectorError)
			continue
		}
		for _, service := range snapshot.Services {
			state := service.State
			if time.Since(snapshot.CollectedAt) > 3*time.Minute {
				state = "stale"
			}
			fmt.Fprintf(&out, "  observed %-20s host=%-18s runtime=%-12s state=%s", service.Name, snapshot.Host, service.Runtime, state)
			if service.Health != "" {
				fmt.Fprintf(&out, " health=%s", service.Health)
			}
			out.WriteByte('\n')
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
		if host.Connected {
			state = "connected"
		} else if !host.LastSeen.IsZero() && time.Since(host.LastSeen) > 90*time.Second {
			state = "stale"
		}
		fmt.Fprintf(&out, "\n%s [%s]\n", host.Name, state)
		for _, service := range status.DeclaredServices {
			if service.HostID == host.ID {
				fmt.Fprintf(&out, "  service %s (%s)\n", service.Name, service.Type)
			}
		}
	}
	for _, service := range status.DeclaredServices {
		if service.External {
			fmt.Fprintf(&out, "\n%s [external, %s]\n", service.Name, service.Type)
		}
	}
	if len(status.DeclaredConnections) > 0 {
		out.WriteString("\nDeclared connections\n")
		for _, connection := range status.DeclaredConnections {
			fmt.Fprintf(&out, "  %s -> %s  %s", topologyName(connection.Source, hosts, status.DeclaredServices), topologyName(connection.Destination, hosts, status.DeclaredServices), connection.Type)
			if connection.Protocol != "" {
				fmt.Fprintf(&out, " (%s)", connection.Protocol)
			}
			if connection.Description != "" {
				fmt.Fprintf(&out, " — %s", connection.Description)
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
