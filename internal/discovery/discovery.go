package discovery

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"math"
	"net"
	"regexp"
	"strings"
	"time"
	"unicode"
)

type Service struct {
	ID             string        `json:"id"`
	Name           string        `json:"name"`
	Runtime        string        `json:"runtime"`
	RuntimeID      string        `json:"runtime_id"`
	State          string        `json:"state"`
	Description    string        `json:"description,omitempty"`
	SubState       string        `json:"sub_state,omitempty"`
	UnitFileState  string        `json:"unit_file_state,omitempty"`
	Health         string        `json:"health,omitempty"`
	Image          string        `json:"image,omitempty"`
	ComposeProject string        `json:"compose_project,omitempty"`
	ComposeService string        `json:"compose_service,omitempty"`
	RestartCount   *uint64       `json:"restart_count,omitempty"`
	StartedAt      *time.Time    `json:"started_at,omitempty"`
	ExitCode       *int          `json:"exit_code,omitempty"`
	Ports          []int         `json:"ports,omitempty"`
	PublishedPorts []int         `json:"published_ports,omitempty"`
	ProxyDomains   []ProxyDomain `json:"proxy_domains,omitempty"`
	FRP            *FRPProxy     `json:"frp,omitempty"`
	ObservedAt     time.Time     `json:"observed_at"`
}

type Snapshot struct {
	CollectedAt      time.Time           `json:"collected_at"`
	CollectorStatus  string              `json:"collector_status,omitempty"`
	CollectorError   string              `json:"collector_error,omitempty"`
	Collectors       map[string]string   `json:"collectors,omitempty"`
	Services         []Service           `json:"services"`
	ProxyRoutes      []ProxyRoute        `json:"proxy_routes,omitempty"`
	ServiceMetrics   []ServiceMetric     `json:"service_metrics,omitempty"`
	MetricsTruncated bool                `json:"service_metrics_truncated,omitempty"`
	DetailsTruncated bool                `json:"service_details_truncated,omitempty"`
	Connections      []NetworkConnection `json:"connections,omitempty"`
	NetworkTruncated bool                `json:"network_truncated,omitempty"`
}

type ServiceMetric struct {
	ServiceID        string    `json:"service_id"`
	CollectedAt      time.Time `json:"collected_at"`
	CPUPercent       *float64  `json:"cpu_percent,omitempty"`
	MemoryUsedBytes  uint64    `json:"memory_used_bytes"`
	MemoryLimitBytes uint64    `json:"memory_limit_bytes"`
}

type ServiceMetricBatch struct {
	Metrics []ServiceMetric `json:"metrics"`
}

func (b ServiceMetricBatch) Validate(now time.Time) error {
	if len(b.Metrics) == 0 || len(b.Metrics) > 128 {
		return errors.New("service metric batch must contain 1 to 128 samples")
	}
	for i, sample := range b.Metrics {
		at := sample.CollectedAt
		if !safeIdentity.MatchString(sample.ServiceID) || strings.Contains(sample.ServiceID, "..") || at.IsZero() || at.Before(now.Add(-3650*24*time.Hour)) || at.After(now.Add(time.Minute)) {
			return fmt.Errorf("invalid service metric at index %d", i)
		}
		if sample.CPUPercent != nil && (math.IsNaN(*sample.CPUPercent) || math.IsInf(*sample.CPUPercent, 0) || *sample.CPUPercent < 0 || *sample.CPUPercent > 10000) {
			return fmt.Errorf("invalid CPU value at index %d", i)
		}
		if sample.MemoryUsedBytes > 1<<63-1 || sample.MemoryLimitBytes > 1<<63-1 || sample.MemoryLimitBytes > 0 && sample.MemoryUsedBytes > sample.MemoryLimitBytes {
			return fmt.Errorf("invalid memory values at index %d", i)
		}
	}
	return nil
}

var safeIdentity = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._/-]{0,255}$`)
var allowedStates = map[string]bool{"running": true, "created": true, "restarting": true, "paused": true, "exited": true, "dead": true, "removing": true, "configured": true}

func StableID(identity string) string {
	return stableRuntimeID("docker", identity)
}

func stableRuntimeID(runtime, identity string) string {
	sum := sha256.Sum256([]byte(identity))
	return runtime + "-" + hex.EncodeToString(sum[:12])
}

func (s Snapshot) Validate(now time.Time) error {
	if s.CollectedAt.IsZero() || s.CollectedAt.Before(now.Add(-5*time.Minute)) || s.CollectedAt.After(now.Add(time.Minute)) {
		return errors.New("discovery timestamp is outside the accepted window")
	}
	if s.CollectorStatus != "" && s.CollectorStatus != "ok" && s.CollectorStatus != "error" && s.CollectorStatus != "disabled" {
		return errors.New("invalid discovery collector status")
	}
	if len(s.CollectorError) > 256 {
		return errors.New("discovery collector error is too long")
	}
	if len(s.Collectors) > 6 {
		return errors.New("too many runtime collector statuses")
	}
	for runtime, status := range s.Collectors {
		if (runtime != "docker" && runtime != "systemd" && runtime != "pm2" && runtime != "frp" && runtime != "process" && runtime != "caddy") || (status != "ok" && status != "error") {
			return errors.New("invalid runtime collector status")
		}
	}
	if len(s.Services) > 2048 {
		return errors.New("discovery snapshot exceeds 2048 services")
	}
	if len(s.ServiceMetrics) > 128 {
		return errors.New("discovery snapshot exceeds 128 service metric samples")
	}
	if s.CollectorStatus == "disabled" && (len(s.Services) != 0 || len(s.ProxyRoutes) != 0 || len(s.Connections) != 0 || s.NetworkTruncated) {
		return errors.New("disabled discovery snapshots cannot contain observations")
	}
	if len(s.ProxyRoutes) > maxProxyRoutes {
		return errors.New("too many Caddyfile routes")
	}
	for i, route := range s.ProxyRoutes {
		if !validProxyDomain(route.Domain) || route.Upstream == "" || proxyUpstream(route.Upstream) != route.Upstream {
			return fmt.Errorf("invalid Caddyfile route at index %d", i)
		}
	}
	if len(s.Connections) > maxNetRecords {
		return errors.New("discovery snapshot exceeds 512 network connection groups")
	}
	seenConnections := make(map[string]bool, len(s.Connections))
	for i, connection := range s.Connections {
		if !safeIdentity.MatchString(connection.ID) || seenConnections[connection.ID] || (connection.Protocol != "tcp" && connection.Protocol != "udp") || net.ParseIP(connection.LocalAddress) == nil || len(connection.LocalAddress) > 64 || len(connection.RemoteAddress) > 64 || connection.LocalPort < 1 || connection.LocalPort > 65535 || connection.RemotePort < 0 || connection.RemotePort > 65535 || connection.Count < 1 || connection.Count > 4*maxProcNetRows {
			return fmt.Errorf("invalid network connection at index %d", i)
		}
		seenConnections[connection.ID] = true
		if connection.Protocol == "tcp" && !isTCPState(connection.State) {
			return fmt.Errorf("invalid TCP state at index %d", i)
		}
		if connection.Protocol == "udp" && connection.State != "bound" && connection.State != "connected" {
			return fmt.Errorf("invalid UDP state at index %d", i)
		}
		if connection.State == "listen" || connection.State == "bound" {
			if connection.RemoteAddress != "" || connection.RemotePort != 0 {
				return fmt.Errorf("bound network endpoint at index %d has a remote address", i)
			}
		} else if net.ParseIP(connection.RemoteAddress) == nil || connection.RemotePort < 1 {
			return fmt.Errorf("connected network endpoint at index %d has no remote address", i)
		}
		if len(connection.Processes) > maxSocketOwners {
			return fmt.Errorf("network connection at index %d has too many process names", i)
		}
		for _, process := range connection.Processes {
			if process == "" || len(process) > 15 || strings.ContainsFunc(process, unicode.IsControl) {
				return fmt.Errorf("invalid process name on network connection at index %d", i)
			}
		}
	}
	seen := make(map[string]bool, len(s.Services))
	for i, service := range s.Services {
		if !safeIdentity.MatchString(service.ID) || strings.Contains(service.ID, "..") || seen[service.ID] {
			return fmt.Errorf("invalid or duplicate discovered service id at index %d", i)
		}
		seen[service.ID] = true
		if service.Name == "" || len(service.Name) > 256 || (service.Runtime != "docker" && service.Runtime != "systemd" && service.Runtime != "pm2" && service.Runtime != "frp" && service.Runtime != "process") || len(service.RuntimeID) > 256 || len(service.Health) > 64 || len(service.Image) > 512 || len(service.ComposeProject) > 256 || len(service.ComposeService) > 256 || len(service.Description) > 512 || len(service.SubState) > 64 || len(service.UnitFileState) > 32 || !allowedStates[service.State] || service.RestartCount != nil && (service.Runtime != "docker" && service.Runtime != "pm2" && service.Runtime != "systemd" || *service.RestartCount > 1<<63-1) {
			return fmt.Errorf("invalid discovered service at index %d", i)
		}
		if service.StartedAt != nil && ((service.Runtime != "docker" && service.Runtime != "pm2" && service.Runtime != "process") || service.Runtime != "docker" && service.State != "running" || service.StartedAt.IsZero() || service.StartedAt.After(s.CollectedAt.Add(time.Minute))) {
			return fmt.Errorf("invalid service start time at index %d", i)
		}
		if service.ExitCode != nil && (service.Runtime != "docker" || *service.ExitCode < 0 || *service.ExitCode > 255 || service.State != "exited" && service.State != "dead") {
			return fmt.Errorf("invalid service exit code at index %d", i)
		}
		if service.Runtime == "systemd" && (!validSystemdDetail(service.SubState) || !validSystemdDetail(service.UnitFileState)) {
			return fmt.Errorf("invalid systemd metadata at index %d", i)
		}
		if service.Runtime == "process" && (!processSelector.MatchString(service.RuntimeID) || service.Name != service.RuntimeID || service.State != "running" && service.State != "exited") {
			return fmt.Errorf("invalid process candidate at index %d", i)
		}
		if service.Runtime == "frp" {
			if service.State != "configured" || service.FRP == nil || (service.FRP.Role != "client" && service.FRP.Role != "server") || len(service.FRP.ProxyType) > 32 || len(service.FRP.ServerAddress) > 256 || len(service.FRP.LocalAddress) > 256 || len(service.FRP.BindAddress) > 256 || service.FRP.ServerPort < 0 || service.FRP.ServerPort > 65535 || service.FRP.LocalPort < 0 || service.FRP.LocalPort > 65535 || service.FRP.RemotePort < 0 || service.FRP.RemotePort > 65535 || len(service.FRP.Domains) > 32 {
				return fmt.Errorf("invalid FRP candidate at index %d", i)
			}
			if service.FRP.Role == "client" && (service.FRP.ProxyType == "" || service.FRP.ServerAddress == "") || service.FRP.Role == "server" && (service.FRP.ProxyType != "" || service.FRP.ServerAddress != "") {
				return fmt.Errorf("invalid FRP role metadata at index %d", i)
			}
			for _, domain := range service.FRP.Domains {
				if len(domain) > 253 || strings.ContainsAny(domain, "\x00\r\n") {
					return fmt.Errorf("invalid FRP domain at index %d", i)
				}
			}
		} else if service.FRP != nil {
			return fmt.Errorf("non-FRP candidate at index %d contains FRP metadata", i)
		} else if service.State == "configured" {
			return fmt.Errorf("non-FRP candidate at index %d has configured state", i)
		}
		if !service.ObservedAt.Equal(s.CollectedAt) {
			return fmt.Errorf("discovered service %q timestamp does not match snapshot", service.ID)
		}
		if service.Runtime != "docker" && (len(service.PublishedPorts) != 0 || len(service.ProxyDomains) != 0) {
			return fmt.Errorf("unexpected Docker metadata at index %d", i)
		}
		if len(service.ProxyDomains) > maxProxyDomains {
			return fmt.Errorf("too many proxy domains at index %d", i)
		}
		for _, domain := range service.ProxyDomains {
			if (domain.Source != "traefik" && domain.Source != "caddy") || !validProxyDomain(domain.Domain) {
				return fmt.Errorf("invalid proxy domain at index %d", i)
			}
		}
		for _, ports := range [][]int{service.Ports, service.PublishedPorts} {
			if len(ports) > maxServicePorts {
				return fmt.Errorf("too many ports for discovered service %q", service.ID)
			}
			for _, port := range ports {
				if port < 1 || port > 65535 {
					return fmt.Errorf("invalid port for discovered service %q", service.ID)
				}
			}
		}
	}
	serviceIDs := make(map[string]bool, len(s.Services))
	for _, service := range s.Services {
		serviceIDs[service.ID] = true
	}
	seenMetrics := make(map[string]bool, len(s.ServiceMetrics))
	for i, sample := range s.ServiceMetrics {
		if !safeIdentity.MatchString(sample.ServiceID) || strings.Contains(sample.ServiceID, "..") || !serviceIDs[sample.ServiceID] || seenMetrics[sample.ServiceID] || !sample.CollectedAt.Equal(s.CollectedAt) {
			return fmt.Errorf("invalid service metric at index %d", i)
		}
		seenMetrics[sample.ServiceID] = true
		if sample.CPUPercent != nil && (math.IsNaN(*sample.CPUPercent) || math.IsInf(*sample.CPUPercent, 0) || *sample.CPUPercent < 0 || *sample.CPUPercent > 10000) {
			return fmt.Errorf("invalid CPU value for service metric at index %d", i)
		}
		if sample.MemoryUsedBytes > 1<<63-1 || sample.MemoryLimitBytes > 1<<63-1 || sample.MemoryLimitBytes > 0 && sample.MemoryUsedBytes > sample.MemoryLimitBytes {
			return fmt.Errorf("invalid memory values for service metric at index %d", i)
		}
		if err := (ServiceMetricBatch{Metrics: []ServiceMetric{sample}}).Validate(now); err != nil {
			return fmt.Errorf("invalid service metric at index %d: %w", i, err)
		}
	}
	return nil
}

func validSystemdDetail(value string) bool {
	for _, r := range value {
		if !(r >= 'a' && r <= 'z' || r >= '0' && r <= '9' || strings.ContainsRune("-_.:", r)) {
			return false
		}
	}
	return true
}

func isTCPState(state string) bool {
	switch state {
	case "established", "syn_sent", "syn_received", "fin_wait_1", "fin_wait_2", "time_wait", "close_wait", "last_ack", "listen", "closing":
		return true
	default:
		return false
	}
}
