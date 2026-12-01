package server

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/Nigh/HomeLabDock/internal/discovery"
	"github.com/Nigh/HomeLabDock/internal/inventory"
	"github.com/Nigh/HomeLabDock/internal/metrics"
	"github.com/Nigh/HomeLabDock/internal/storage"
)

type hostStatus struct {
	ID        string            `json:"id"`
	Name      string            `json:"name"`
	Declared  *inventory.Host   `json:"declared,omitempty"`
	Connected bool              `json:"connected"`
	LastSeen  time.Time         `json:"last_seen"`
	Metrics   *metrics.Snapshot `json:"metrics,omitempty"`
}

type statusBundle struct {
	SchemaVersion         int                         `json:"schema_version"`
	AsOf                  time.Time                   `json:"as_of"`
	Hosts                 []hostStatus                `json:"hosts"`
	DeclaredServices      []inventory.Service         `json:"declared_services"`
	ObservedServices      []storage.ObservedDiscovery `json:"observed_services"`
	HealthChecks          []storage.ObservedHealth    `json:"health_checks"`
	DeclaredConnections   []inventory.Connection      `json:"declared_connections"`
	ManagementConnections []map[string]any            `json:"management_connections"`
}

type observedNetworkStatus struct {
	NodeID           string                        `json:"node_id"`
	Host             string                        `json:"host"`
	CollectedAt      time.Time                     `json:"collected_at"`
	Connections      []discovery.NetworkConnection `json:"connections"`
	NetworkTruncated bool                          `json:"network_truncated,omitempty"`
}

func (s *Server) StartStatusExport(ctx context.Context) {
	if s.statusDone != nil {
		return
	}
	exportCtx, cancel := context.WithCancel(ctx)
	done := make(chan struct{})
	s.statusCancel, s.statusDone = cancel, done
	if err := s.publishStatus(false); err != nil {
		s.log.Warn("initial status export failed", "error", err)
	}
	go func() {
		defer close(done)
		ticker := time.NewTicker(30 * time.Second)
		defer ticker.Stop()
		for {
			select {
			case <-exportCtx.Done():
				return
			case <-ticker.C:
				if err := s.publishStatus(false); err != nil && exportCtx.Err() == nil {
					s.log.Warn("status export failed", "error", err)
				}
			}
		}
	}()
}

func (s *Server) publishStatus(forceSnapshot bool) error {
	bundle, err := s.statusSnapshot()
	if err != nil {
		return err
	}
	runtimeDir, err := ensureWorkspaceDir(s.workspacePath, "runtime", "status")
	if err != nil {
		return err
	}
	services := struct {
		SchemaVersion int                         `json:"schema_version"`
		AsOf          time.Time                   `json:"as_of"`
		Declared      []inventory.Service         `json:"declared"`
		Observed      []storage.ObservedDiscovery `json:"observed"`
		HealthChecks  []storage.ObservedHealth    `json:"health_checks"`
	}{1, bundle.AsOf, bundle.DeclaredServices, bundle.ObservedServices, bundle.HealthChecks}
	connections := struct {
		SchemaVersion int                     `json:"schema_version"`
		AsOf          time.Time               `json:"as_of"`
		Declared      []inventory.Connection  `json:"declared"`
		Management    []map[string]any        `json:"management"`
		Observed      []observedNetworkStatus `json:"observed_sockets,omitempty"`
	}{SchemaVersion: 1, AsOf: bundle.AsOf, Declared: bundle.DeclaredConnections, Management: bundle.ManagementConnections, Observed: observedNetworkSnapshots(bundle.ObservedServices)}
	for name, value := range map[string]any{"hosts.json": struct {
		SchemaVersion int          `json:"schema_version"`
		AsOf          time.Time    `json:"as_of"`
		Hosts         []hostStatus `json:"hosts"`
	}{1, bundle.AsOf, bundle.Hosts}, "services.json": services, "connections.json": connections} {
		data, marshalErr := json.MarshalIndent(value, "", "  ")
		if marshalErr != nil {
			return marshalErr
		}
		if err = writeAtomic(filepath.Join(runtimeDir, name), data); err != nil {
			return err
		}
	}
	audit, err := s.hub.AuditEvents(200)
	if err != nil {
		return err
	}
	auditDir, err := ensureWorkspaceDir(s.workspacePath, "runtime", "audit")
	if err != nil {
		return err
	}
	auditData, err := json.MarshalIndent(struct {
		SchemaVersion int                  `json:"schema_version"`
		AsOf          time.Time            `json:"as_of"`
		Events        []storage.AuditEvent `json:"events"`
	}{1, bundle.AsOf, audit}, "", "  ")
	if err != nil {
		return err
	}
	if err = writeAtomic(filepath.Join(auditDir, "events.json"), auditData); err != nil {
		return err
	}
	unlock, err := s.workspace.Lock()
	if err != nil {
		return err
	}
	defer unlock()
	snapshotDir, err := ensureWorkspaceDir(s.workspacePath, "snapshots")
	if err != nil {
		return err
	}
	name := "state-" + bundle.AsOf.Format("2006-01-02") + ".json"
	path := filepath.Join(snapshotDir, name)
	if !forceSnapshot {
		if _, statErr := os.Lstat(path); statErr == nil {
			return nil
		} else if !errors.Is(statErr, os.ErrNotExist) {
			return statErr
		}
	}
	if s.gitSync.HasRemote() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if !s.gitSync.HasLocalCommit(ctx) {
			return nil
		}
	}
	data, err := json.MarshalIndent(compactDailyStatus(bundle), "", "  ")
	if err != nil {
		return err
	}
	return writeAtomic(path, data)
}

func compactDailyStatus(bundle statusBundle) statusBundle {
	bundle.ObservedServices = append([]storage.ObservedDiscovery(nil), bundle.ObservedServices...)
	for i := range bundle.ObservedServices {
		bundle.ObservedServices[i].Connections = nil
		bundle.ObservedServices[i].NetworkTruncated = false
	}
	return bundle
}

func observedNetworkSnapshots(observations []storage.ObservedDiscovery) []observedNetworkStatus {
	var out []observedNetworkStatus
	for _, observation := range observations {
		if len(observation.Connections) != 0 || observation.NetworkTruncated {
			out = append(out, observedNetworkStatus{NodeID: observation.NodeID, Host: observation.Host, CollectedAt: observation.CollectedAt, Connections: observation.Connections, NetworkTruncated: observation.NetworkTruncated})
		}
	}
	return out
}

func (s *Server) statusSnapshot() (statusBundle, error) {
	view, err := s.workspace.Read()
	if err != nil {
		return statusBundle{}, err
	}
	nodes, err := s.hub.Nodes()
	if err != nil {
		return statusBundle{}, err
	}
	observed, err := s.hub.Discoveries("")
	if err != nil {
		return statusBundle{}, err
	}
	health, err := s.hub.HealthChecks("")
	if err != nil {
		return statusBundle{}, err
	}
	bundle := statusBundle{SchemaVersion: 1, AsOf: time.Now().UTC(), DeclaredServices: view.Inventory.Services, ObservedServices: observed, HealthChecks: health, DeclaredConnections: view.Inventory.Connections, ManagementConnections: []map[string]any{}}
	nodesByName := make(map[string]storage.Node, len(nodes))
	for _, node := range nodes {
		nodesByName[node.Name] = node
	}
	seenNodes := make(map[string]bool, len(nodes))
	for i := range view.Inventory.Hosts {
		declared := view.Inventory.Hosts[i]
		host := hostStatus{Name: declared.Name, Declared: &declared}
		if node, ok := nodesByName[declared.Name]; ok {
			host.ID, host.Connected, host.LastSeen = node.ID, node.Connected, node.LastSeen
			seenNodes[node.Name] = true
			if points, metricErr := s.hub.Metrics(node.ID, 1); metricErr == nil && len(points) > 0 {
				host.Metrics = &points[0]
			}
			state := "unknown"
			if node.Connected {
				state = "connected"
			}
			bundle.ManagementConnections = append(bundle.ManagementConnections, map[string]any{"source": node.Name, "destination": "homelabdock-server", "type": "management", "state": state, "last_observation": node.LastSeen})
		}
		bundle.Hosts = append(bundle.Hosts, host)
	}
	for _, node := range nodes {
		if seenNodes[node.Name] {
			continue
		}
		host := hostStatus{ID: node.ID, Name: node.Name, Connected: node.Connected, LastSeen: node.LastSeen}
		if points, metricErr := s.hub.Metrics(node.ID, 1); metricErr == nil && len(points) > 0 {
			host.Metrics = &points[0]
		}
		bundle.Hosts = append(bundle.Hosts, host)
		state := "unknown"
		if node.Connected {
			state = "connected"
		}
		bundle.ManagementConnections = append(bundle.ManagementConnections, map[string]any{"source": node.Name, "destination": "homelabdock-server", "type": "management", "state": state, "last_observation": node.LastSeen})
	}
	return bundle, nil
}

func ensureWorkspaceDir(root string, parts ...string) (string, error) {
	base, err := filepath.Abs(root)
	if err != nil {
		return "", err
	}
	current := base
	for _, part := range parts {
		if part == "" || part == "." || part == ".." || strings.ContainsAny(part, `/\\`) {
			return "", fmt.Errorf("invalid workspace directory")
		}
		current = filepath.Join(current, part)
		info, statErr := os.Lstat(current)
		if errors.Is(statErr, os.ErrNotExist) {
			if err = os.Mkdir(current, 0700); err != nil && !errors.Is(err, os.ErrExist) {
				return "", err
			}
			info, statErr = os.Lstat(current)
		}
		if statErr != nil {
			return "", statErr
		}
		if !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
			return "", fmt.Errorf("workspace path %q is not a safe directory", current)
		}
	}
	return current, nil
}

func writeAtomic(path string, data []byte) error {
	dir := filepath.Dir(path)
	tmp, err := os.CreateTemp(dir, ".status-*")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	if err = tmp.Chmod(0600); err == nil {
		_, err = tmp.Write(data)
	}
	if err == nil {
		err = tmp.Sync()
	}
	if closeErr := tmp.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		return err
	}
	return os.Rename(tmp.Name(), path)
}
