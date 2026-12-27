package server

import (
	"context"
	"crypto/rand"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/gorilla/websocket"

	"github.com/Nigh/HomeLabDock/internal/discovery"
	"github.com/Nigh/HomeLabDock/internal/gitsync"
	"github.com/Nigh/HomeLabDock/internal/healthcheck"
	"github.com/Nigh/HomeLabDock/internal/hub"
	"github.com/Nigh/HomeLabDock/internal/inventory"
	"github.com/Nigh/HomeLabDock/internal/logs"
	"github.com/Nigh/HomeLabDock/internal/metrics"
	"github.com/Nigh/HomeLabDock/internal/operations"
	"github.com/Nigh/HomeLabDock/internal/protocol"
	"github.com/Nigh/HomeLabDock/internal/secrets"
	"github.com/Nigh/HomeLabDock/internal/storage"
	"github.com/Nigh/HomeLabDock/internal/tunnel"
	"github.com/Nigh/HomeLabDock/internal/webui"
)

type Server struct {
	dataDir                string
	adminToken             string
	secureCookie           bool
	logQuotaBytes          int64
	logRetention           time.Duration
	metricRetention        time.Duration
	settingsPath           string
	settingsMu             sync.RWMutex
	environmentSettings    runtimeSettings
	activeSettings         runtimeSettings
	pendingSettings        runtimeSettings
	settingsSource         string
	environmentGitSettings gitWorkspaceSettings
	activeGitSettings      gitWorkspaceSettings
	pendingGitSettings     gitWorkspaceSettings
	gitSettingsSource      string
	hub                    *hub.Hub
	workspace              *inventory.Workspace
	workspacePath          string
	statusDone             chan struct{}
	statusCancel           context.CancelFunc
	logMaintenanceDone     chan struct{}
	logMaintenanceCancel   context.CancelFunc
	logMaintenanceEvery    time.Duration
	workspaceSSHCancel     context.CancelFunc
	workspaceSSHDone       chan error
	gitSync                *gitsync.Sync
	gitRunning             atomic.Bool
	gitCtx                 context.Context
	gitCancel              context.CancelFunc
	gitDone                chan struct{}
	gitWG                  sync.WaitGroup
	terminalSlots          chan struct{}
	logTailSlots           chan struct{}
	terminalServerURL      string
	terminalLabctlPath     string
	log                    *slog.Logger
	mu                     sync.RWMutex
	sessions               map[string]time.Time
	loginAttempts          map[string]loginAttemptWindow
}

func New(dataDir, adminToken string, secureCookie bool, log *slog.Logger) (*Server, error) {
	if err := os.MkdirAll(dataDir, 0700); err != nil {
		return nil, err
	}
	configDir := filepath.Join(dataDir, "config")
	if err := os.MkdirAll(configDir, 0700); err != nil {
		return nil, err
	}
	if info, err := os.Lstat(configDir); err != nil || !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
		return nil, errors.New("server config path must be a real directory")
	}
	if err := os.Chmod(configDir, 0700); err != nil {
		return nil, err
	}
	adminToken, err := loadAdminToken(filepath.Join(dataDir, "config", "admin-token.json"), adminToken)
	if err != nil {
		return nil, err
	}
	dbPath := filepath.Join(dataDir, "HomeLabDock.db")
	logQuota := int64(10 << 30)
	if configured := os.Getenv("HOMELABDOCK_LOG_QUOTA_BYTES"); configured != "" {
		parsed, parseErr := strconv.ParseInt(configured, 10, 64)
		if parseErr != nil || parsed < 1<<20 {
			return nil, errors.New("HOMELABDOCK_LOG_QUOTA_BYTES must be an integer of at least 1048576")
		}
		logQuota = parsed
	}
	logRetention, err := retentionDays("HOMELABDOCK_LOG_RETENTION_DAYS", 30)
	if err != nil {
		return nil, err
	}
	metricRetention, err := retentionDays("HOMELABDOCK_METRIC_RETENTION_DAYS", 30)
	if err != nil {
		return nil, err
	}
	logMaintenanceEvery, err := durationSetting("HOMELABDOCK_LOG_MAINTENANCE_INTERVAL", time.Hour, time.Minute, 24*time.Hour)
	if err != nil {
		return nil, err
	}
	environmentSettings := runtimeSettings{SchemaVersion: 1, LogRetentionDays: int(logRetention.Hours() / 24), MetricRetentionDays: int(metricRetention.Hours() / 24), LogQuotaBytes: logQuota, LogMaintenanceSecs: int(logMaintenanceEvery.Seconds())}
	if err = environmentSettings.validate(); err != nil {
		return nil, fmt.Errorf("invalid effective server settings: %w", err)
	}
	activeSettings := environmentSettings
	settingsPath := settingsFilePath(dataDir)
	settingsSource := "environment"
	if saved, exists, loadErr := loadRuntimeSettings(settingsPath); loadErr != nil {
		return nil, fmt.Errorf("load saved server settings: %w", loadErr)
	} else if exists {
		activeSettings = saved
		logRetention = time.Duration(saved.LogRetentionDays) * 24 * time.Hour
		metricRetention = time.Duration(saved.MetricRetentionDays) * 24 * time.Hour
		logQuota = saved.LogQuotaBytes
		logMaintenanceEvery = settingsMaintenanceDuration(saved.LogMaintenanceSecs)
		settingsSource = "saved configuration"
	}
	environmentGitSettings := effectiveGitSettings(os.Getenv("HOMELABDOCK_GIT_REMOTE"), os.Getenv("HOMELABDOCK_GIT_BRANCH"))
	activeGitSettings := environmentGitSettings
	gitSettingsSource := "environment"
	savedGitSettings, hasSavedGitSettings, err := loadGitWorkspaceSettings(gitSettingsPath(dataDir))
	if err != nil {
		return nil, fmt.Errorf("load saved Git settings: %w", err)
	}
	if hasSavedGitSettings {
		activeGitSettings = savedGitSettings
		gitSettingsSource = "saved configuration"
	}
	store, err := storage.OpenWithRetention(dbPath, logQuota, logRetention, metricRetention)
	if err != nil {
		return nil, err
	}
	workspace, err := inventory.New(filepath.Join(dataDir, "workspace"))
	if err != nil {
		store.Close()
		return nil, err
	}
	gitSync, err := gitsync.New(gitsync.Config{
		Workspace: filepath.Join(dataDir, "workspace"), DataDir: dataDir,
		Remote: activeGitSettings.Remote, Branch: activeGitSettings.Branch,
		SSHKey: os.Getenv("HOMELABDOCK_GIT_SSH_KEY"), KnownHosts: os.Getenv("HOMELABDOCK_GIT_KNOWN_HOSTS"),
	})
	if err != nil {
		store.Close()
		return nil, err
	}
	return &Server{dataDir: dataDir, adminToken: adminToken, secureCookie: secureCookie, logQuotaBytes: logQuota, logRetention: logRetention, metricRetention: metricRetention, settingsPath: settingsPath, environmentSettings: environmentSettings, activeSettings: activeSettings, pendingSettings: activeSettings, settingsSource: settingsSource, environmentGitSettings: environmentGitSettings, activeGitSettings: activeGitSettings, pendingGitSettings: activeGitSettings, gitSettingsSource: gitSettingsSource, hub: hub.New(store, log), workspace: workspace, workspacePath: filepath.Join(dataDir, "workspace"), gitSync: gitSync, terminalSlots: make(chan struct{}, 8), logTailSlots: make(chan struct{}, 8), terminalServerURL: terminalServerURL(), terminalLabctlPath: serverEnv("HOMELABEDOCK_LABCTL_PATH", "labctl"), log: log, sessions: map[string]time.Time{}, logMaintenanceEvery: logMaintenanceEvery}, nil
}

func serverEnv(key, fallback string) string {
	if value := os.Getenv(key); value != "" {
		return value
	}
	return fallback
}

func terminalServerURL() string {
	addr := os.Getenv("HOMELABDOCK_ADDR")
	if addr == "" {
		addr = ":8080"
	}
	host, port, err := net.SplitHostPort(addr)
	if err != nil || port == "" {
		host = "127.0.0.1"
		port = "8080"
	}
	if host == "" || host == "0.0.0.0" || host == "::" {
		host = "127.0.0.1"
	}
	return "http://" + net.JoinHostPort(host, port)
}

func retentionDays(name string, defaultDays int) (time.Duration, error) {
	days := defaultDays
	if configured := os.Getenv(name); configured != "" {
		parsed, err := strconv.Atoi(configured)
		if err != nil || parsed < 1 || parsed > 3650 {
			return 0, fmt.Errorf("%s must be an integer from 1 through 3650", name)
		}
		days = parsed
	}
	return time.Duration(days) * 24 * time.Hour, nil
}

func durationSetting(name string, fallback, minimum, maximum time.Duration) (time.Duration, error) {
	if configured := os.Getenv(name); configured != "" {
		parsed, err := time.ParseDuration(configured)
		if err != nil || parsed < minimum || parsed > maximum {
			return 0, fmt.Errorf("%s must be a duration between %s and %s", name, minimum, maximum)
		}
		return parsed, nil
	}
	return fallback, nil
}

func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusNoContent) })
	mux.HandleFunc("GET /api/node/connect", s.hub.ServeNode)
	mux.HandleFunc("POST /api/login", s.login)
	mux.HandleFunc("POST /api/logout", s.logout)
	mux.HandleFunc("GET /api/me", s.me)
	mux.HandleFunc("GET /api/settings", s.settings)
	mux.HandleFunc("PUT /api/settings", s.updateSettings)
	mux.HandleFunc("DELETE /api/settings", s.resetSettings)
	mux.HandleFunc("PUT /api/settings/git", s.updateGitSettings)
	mux.HandleFunc("DELETE /api/settings/git", s.resetGitSettings)
	mux.HandleFunc("POST /api/settings/admin-token", s.rotateAdminToken)
	mux.HandleFunc("GET /api/nodes", s.nodes)
	mux.HandleFunc("POST /api/nodes/{id}/refresh", s.refreshNode)
	mux.HandleFunc("POST /api/nodes/{id}/docker", s.dockerAction)
	mux.HandleFunc("GET /api/status", s.currentStatus)
	mux.HandleFunc("POST /api/enrollment-tokens", s.createEnrollment)
	mux.HandleFunc("POST /api/observations", s.observe)
	mux.HandleFunc("POST /api/node/metrics", s.ingestMetrics)
	mux.HandleFunc("POST /api/discoveries", s.ingestDiscoveries)
	mux.HandleFunc("POST /api/node/service-metrics", s.ingestServiceMetrics)
	mux.HandleFunc("GET /api/discoveries", s.queryDiscoveries)
	mux.HandleFunc("GET /api/discoveries/history", s.queryDiscoveryHistory)
	mux.HandleFunc("GET /api/node/healthchecks", s.nodeHealthChecks)
	mux.HandleFunc("GET /api/node/credential-rotation", s.nodeCredentialRotation)
	mux.HandleFunc("POST /api/node/credential-rotation", s.rotateNodeCredential)
	mux.HandleFunc("POST /api/node/healthchecks/results", s.ingestHealthChecks)
	mux.HandleFunc("GET /api/healthchecks", s.queryHealthChecks)
	mux.HandleFunc("GET /api/operations", s.listOperations)
	mux.HandleFunc("GET /api/operations/{category}/{name}", s.readOperation)
	mux.HandleFunc("PUT /api/operations/{category}/{name}", s.writeOperation)
	mux.HandleFunc("DELETE /api/operations/{category}/{name}", s.deleteOperation)
	mux.HandleFunc("GET /api/metrics", s.metrics)
	mux.HandleFunc("GET /api/service-metrics", s.serviceMetrics)
	mux.HandleFunc("POST /api/logs", s.ingestLogs)
	mux.HandleFunc("GET /api/logs", s.queryLogs)
	mux.HandleFunc("GET /api/logs/tail", s.tailLogs)
	mux.HandleFunc("GET /api/logs/export", s.exportLogs)
	mux.HandleFunc("GET /api/git/status", s.gitStatus)
	mux.HandleFunc("POST /api/git/sync", s.triggerGitSync)
	mux.HandleFunc("GET /api/audit", s.auditEvents)
	mux.HandleFunc("GET /api/inventory", s.getInventory)
	mux.HandleFunc("PUT /api/inventory/{file}", s.updateInventory)
	mux.HandleFunc("DELETE /api/nodes/{id}", s.revokeNode)
	mux.HandleFunc("POST /api/nodes/{id}/credential-rotation", s.requestNodeCredentialRotation)
	mux.HandleFunc("GET /api/dial", s.dial)
	mux.HandleFunc("GET /api/terminal", s.terminal)
	mux.Handle("/", webui.Handler())
	return securityHeaders(mux)
}

func (s *Server) settings(w http.ResponseWriter, r *http.Request) {
	if !s.authed(r) {
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return
	}
	gitStatus, err := s.gitSync.Status(r.Context())
	if err != nil {
		http.Error(w, "settings unavailable", http.StatusInternalServerError)
		return
	}
	secretStatus, secretErr := secrets.Inspect(s.dataDir, s.workspacePath)
	s.settingsMu.RLock()
	pending := s.pendingSettings
	source := s.settingsSource
	activeGit := s.activeGitSettings
	pendingGit := s.pendingGitSettings
	gitSource := s.gitSettingsSource
	s.settingsMu.RUnlock()
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(struct {
		SchemaVersion            int             `json:"schema_version"`
		SecureCookie             bool            `json:"secure_cookie"`
		SessionLifetimeSeconds   int             `json:"session_lifetime_seconds"`
		WorkspacePath            string          `json:"workspace_path"`
		GitRemoteConfigured      bool            `json:"git_remote_configured"`
		GitBranch                string          `json:"git_branch"`
		GitRemote                string          `json:"git_remote"`
		GitSettingsSource        string          `json:"git_settings_source"`
		PendingGitRestart        bool            `json:"pending_git_restart"`
		PendingGitRemote         string          `json:"pending_git_remote"`
		PendingGitBranch         string          `json:"pending_git_branch"`
		LogRetentionDays         int             `json:"log_retention_days"`
		MetricRetentionDays      int             `json:"metric_retention_days"`
		LogQuotaBytes            int64           `json:"log_quota_bytes"`
		LogMaintenanceSeconds    int             `json:"log_maintenance_interval_seconds"`
		SecretsConfigured        bool            `json:"secrets_configured"`
		SecretsStatusUnavailable bool            `json:"secrets_status_unavailable,omitempty"`
		PendingRestart           bool            `json:"pending_restart"`
		PendingSettings          runtimeSettings `json:"pending_settings"`
		SettingsSource           string          `json:"settings_source"`
	}{SchemaVersion: 1, SecureCookie: s.secureCookie, SessionLifetimeSeconds: 86400, WorkspacePath: s.workspacePath, GitRemoteConfigured: gitStatus.Remote != "", GitBranch: gitStatus.Branch, GitRemote: activeGit.Remote, GitSettingsSource: gitSource, PendingGitRestart: !pendingGit.same(activeGit), PendingGitRemote: pendingGit.Remote, PendingGitBranch: pendingGit.Branch, LogRetentionDays: int(s.logRetention.Hours() / 24), MetricRetentionDays: int(s.metricRetention.Hours() / 24), LogQuotaBytes: s.logQuotaBytes, LogMaintenanceSeconds: int(s.logMaintenanceEvery.Seconds()), SecretsConfigured: secretErr == nil && secretStatus.Configured, SecretsStatusUnavailable: secretErr != nil, PendingRestart: !pending.same(s.activeSettings), PendingSettings: pending, SettingsSource: source})
}

func (s *Server) nodeHealthChecks(w http.ResponseWriter, r *http.Request) {
	node, err := s.hub.AuthenticatedNode(hub.ParseBearer(r))
	if err != nil {
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return
	}
	view, err := s.workspace.Read()
	if err != nil {
		http.Error(w, "inventory unavailable", http.StatusInternalServerError)
		return
	}
	var hostID string
	for _, host := range view.Inventory.Hosts {
		if host.Name == node.Name {
			hostID = host.ID
			break
		}
	}
	var checks []struct {
		ServiceID string                `json:"service_id"`
		Check     inventory.HealthCheck `json:"check"`
	}
	if hostID != "" {
		for _, service := range view.Inventory.Services {
			if service.HealthCheck != nil && service.HealthCheckedFrom(hostID) {
				checks = append(checks, struct {
					ServiceID string                `json:"service_id"`
					Check     inventory.HealthCheck `json:"check"`
				}{service.ID, *service.HealthCheck})
			}
		}
		for _, connection := range view.Inventory.Connections {
			if connection.HealthCheck != nil && connection.HealthCheckedFrom(view.Inventory, hostID) {
				checks = append(checks, struct {
					ServiceID string                `json:"service_id"`
					Check     inventory.HealthCheck `json:"check"`
				}{connection.ID, *connection.HealthCheck})
			}
		}
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(struct {
		Schema int `json:"schema_version"`
		Checks any `json:"checks"`
	}{1, checks})
}

func (s *Server) nodeCredentialRotation(w http.ResponseWriter, r *http.Request) {
	requested, err := s.hub.CredentialRotationRequested(hub.ParseBearer(r))
	if err != nil {
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(struct {
		Requested bool `json:"requested"`
	}{requested})
}

func (s *Server) rotateNodeCredential(w http.ResponseWriter, r *http.Request) {
	token := hub.ParseBearer(r)
	node, currentCredential, authErr := s.hub.CredentialRotationNode(token)
	if authErr != nil {
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, 4096)
	var input struct {
		Token string `json:"token"`
	}
	if json.NewDecoder(r.Body).Decode(&input) != nil {
		http.Error(w, "invalid request", http.StatusBadRequest)
		return
	}
	if err := s.hub.RotateCredential(token, input.Token); err != nil {
		http.Error(w, "credential rotation rejected", http.StatusUnauthorized)
		return
	}
	if currentCredential && node.RotationRequested {
		s.recordAudit("node.credential.rotated", node.ID, "success")
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) requestNodeCredentialRotation(w http.ResponseWriter, r *http.Request) {
	if !s.authed(r) {
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return
	}
	if !s.sameOrigin(r) {
		http.Error(w, "origin rejected", http.StatusForbidden)
		return
	}
	id := r.PathValue("id")
	if err := s.hub.RequestCredentialRotation(id); err != nil {
		http.Error(w, "could not request credential rotation", http.StatusNotFound)
		return
	}
	s.recordAudit("node.credential.rotation.requested", id, "success")
	w.WriteHeader(http.StatusAccepted)
}

func (s *Server) ingestHealthChecks(w http.ResponseWriter, r *http.Request) {
	token := hub.ParseBearer(r)
	node, err := s.hub.AuthenticatedNode(token)
	if err != nil {
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, 64<<10)
	var input struct {
		Results []healthcheck.Result `json:"results"`
	}
	decoder := json.NewDecoder(r.Body)
	decoder.DisallowUnknownFields()
	if decoder.Decode(&input) != nil || decoder.Decode(new(any)) != io.EOF || len(input.Results) == 0 || len(input.Results) > 128 {
		http.Error(w, "invalid health check results", http.StatusBadRequest)
		return
	}
	view, err := s.workspace.Read()
	if err != nil {
		http.Error(w, "inventory unavailable", http.StatusInternalServerError)
		return
	}
	var probeHostID string
	for _, host := range view.Inventory.Hosts {
		if host.Name == node.Name {
			probeHostID = host.ID
			break
		}
	}
	checks := map[string]inventory.HealthCheck{}
	for _, service := range view.Inventory.Services {
		if service.HealthCheck != nil && service.HealthCheckedFrom(probeHostID) {
			checks[service.ID] = *service.HealthCheck
		}
	}
	for _, connection := range view.Inventory.Connections {
		if connection.HealthCheck != nil && connection.HealthCheckedFrom(view.Inventory, probeHostID) {
			checks[connection.ID] = *connection.HealthCheck
		}
	}
	now := time.Now().UTC()
	seen := map[string]bool{}
	for _, result := range input.Results {
		_, ok := checks[result.ServiceID]
		age := now.Sub(result.CheckedAt)
		if !ok || seen[result.ServiceID] || (result.State != "healthy" && result.State != "down" && result.State != "unknown") || result.ProbeNode != node.Name || result.CheckedAt.IsZero() || age < -time.Minute || age > 5*time.Minute || result.Duration < 0 || result.Duration > 10000 || len(result.Detail) > 128 {
			http.Error(w, "health check result rejected", http.StatusBadRequest)
			return
		}
		seen[result.ServiceID] = true
	}
	for _, result := range input.Results {
		if err = s.hub.RecordHealthCheck(token, result); err != nil {
			http.Error(w, "health check result rejected", http.StatusUnauthorized)
			return
		}
	}
	w.WriteHeader(http.StatusAccepted)
}

func (s *Server) queryHealthChecks(w http.ResponseWriter, r *http.Request) {
	if !s.authed(r) {
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return
	}
	items, err := s.hub.HealthChecks(r.URL.Query().Get("service_id"))
	if err != nil {
		http.Error(w, "health checks unavailable", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(struct {
		Schema int `json:"schema_version"`
		Checks any `json:"checks"`
	}{1, items})
}

func (s *Server) StartLogMaintenance(ctx context.Context) {
	if s.logMaintenanceDone != nil {
		return
	}
	background, cancel := context.WithCancel(ctx)
	s.logMaintenanceCancel = cancel
	done := make(chan struct{})
	s.logMaintenanceDone = done
	go func() {
		defer close(done)
		ticker := time.NewTicker(s.logMaintenanceEvery)
		defer ticker.Stop()
		for {
			if err := s.hub.MaintainLogs(); err != nil && background.Err() == nil {
				s.log.Warn("log segment maintenance failed", "error", err)
			}
			select {
			case <-background.Done():
				return
			case <-ticker.C:
			}
		}
	}()
}

func (s *Server) listOperations(w http.ResponseWriter, r *http.Request) {
	if !s.authed(r) {
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return
	}
	unlock, err := s.workspace.Lock()
	if err != nil {
		http.Error(w, "workspace unavailable", http.StatusInternalServerError)
		return
	}
	defer unlock()
	files, err := operations.List(filepath.Join(s.workspacePath, "operations"))
	if err != nil {
		http.Error(w, "operations unavailable", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(struct {
		Schema int               `json:"schema_version"`
		Files  []operations.File `json:"files"`
	}{1, files})
}

func (s *Server) readOperation(w http.ResponseWriter, r *http.Request) {
	if !s.authed(r) {
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return
	}
	unlock, err := s.workspace.Lock()
	if err != nil {
		http.Error(w, "workspace unavailable", http.StatusInternalServerError)
		return
	}
	defer unlock()
	name := r.PathValue("category") + "/" + r.PathValue("name")
	content, err := operations.Read(filepath.Join(s.workspacePath, "operations"), name)
	if err != nil {
		status := http.StatusBadRequest
		if errors.Is(err, os.ErrNotExist) {
			status = http.StatusNotFound
		}
		http.Error(w, "operation file unavailable", status)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(struct {
		Path    string `json:"path"`
		Content string `json:"content"`
	}{name, string(content)})
}

func (s *Server) writeOperation(w http.ResponseWriter, r *http.Request) {
	if !s.authed(r) {
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return
	}
	if !s.sameOrigin(r) {
		http.Error(w, "origin rejected", http.StatusForbidden)
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, operations.MaxFileSize)
	content, err := io.ReadAll(r.Body)
	if err != nil {
		http.Error(w, "operation file exceeds 1 MiB", http.StatusRequestEntityTooLarge)
		return
	}
	unlock, err := s.workspace.Lock()
	if err != nil {
		http.Error(w, "workspace unavailable", http.StatusInternalServerError)
		return
	}
	defer unlock()
	name := r.PathValue("category") + "/" + r.PathValue("name")
	if err = operations.Write(filepath.Join(s.workspacePath, "operations"), name, content); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	s.recordAudit("operations.updated", name, "success")
	s.log.Info("operations knowledge updated", "path", name)
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) deleteOperation(w http.ResponseWriter, r *http.Request) {
	if !s.authed(r) {
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return
	}
	if !s.sameOrigin(r) {
		http.Error(w, "origin rejected", http.StatusForbidden)
		return
	}
	unlock, err := s.workspace.Lock()
	if err != nil {
		http.Error(w, "workspace unavailable", http.StatusInternalServerError)
		return
	}
	defer unlock()
	name := r.PathValue("category") + "/" + r.PathValue("name")
	if err = operations.Delete(filepath.Join(s.workspacePath, "operations"), name); err != nil {
		status := http.StatusBadRequest
		if errors.Is(err, os.ErrNotExist) {
			status = http.StatusNotFound
		}
		http.Error(w, "operation file unavailable", status)
		return
	}
	s.recordAudit("operations.deleted", name, "success")
	s.log.Info("operations knowledge removed", "path", name)
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) gitStatus(w http.ResponseWriter, r *http.Request) {
	if !s.authed(r) {
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return
	}
	status, err := s.gitSync.Status(r.Context())
	if err != nil {
		http.Error(w, "Git status unavailable", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(struct {
		gitsync.Status
		Syncing bool `json:"syncing"`
	}{status, s.gitRunning.Load()})
}

func (s *Server) triggerGitSync(w http.ResponseWriter, r *http.Request) {
	if !s.authed(r) {
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return
	}
	if !s.sameOrigin(r) {
		http.Error(w, "origin rejected", http.StatusForbidden)
		return
	}
	if !s.gitRunning.CompareAndSwap(false, true) {
		http.Error(w, "Git synchronization is already running", http.StatusConflict)
		return
	}
	s.recordAudit("git.sync.requested", "workspace", "accepted")
	parent := s.gitCtx
	if parent == nil {
		parent = context.Background()
	}
	ctx, cancel := context.WithTimeout(parent, 2*time.Minute)
	s.gitWG.Add(1)
	go func() {
		defer s.gitWG.Done()
		defer cancel()
		defer s.gitRunning.Store(false)
		if err := s.gitSync.Sync(ctx); err != nil {
			s.log.Error("infrastructure Git synchronization failed", "error", err)
		}
	}()
	w.WriteHeader(http.StatusAccepted)
}

func (s *Server) StartGitSync(ctx context.Context) {
	if s.gitSync == nil || s.gitCancel != nil {
		return
	}
	background, cancel := context.WithCancel(ctx)
	s.gitCtx, s.gitCancel, s.gitDone = background, cancel, make(chan struct{})
	go func() {
		defer close(s.gitDone)
		ticker := time.NewTicker(5 * time.Minute)
		defer ticker.Stop()
		for {
			if s.gitSync.HasRemote() && s.gitRunning.CompareAndSwap(false, true) {
				ctx, cancel := context.WithTimeout(background, 2*time.Minute)
				if err := s.gitSync.Sync(ctx); err != nil && background.Err() == nil {
					s.log.Error("infrastructure Git synchronization failed", "error", err)
				}
				cancel()
				s.gitRunning.Store(false)
			}
			select {
			case <-background.Done():
				return
			case <-ticker.C:
			}
		}
	}()
}

func (s *Server) getInventory(w http.ResponseWriter, r *http.Request) {
	if !s.authed(r) {
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return
	}
	view, err := s.workspace.Read()
	if err != nil {
		http.Error(w, "declared inventory is invalid", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(view)
}

func (s *Server) updateInventory(w http.ResponseWriter, r *http.Request) {
	if !s.authed(r) {
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return
	}
	if !s.sameOrigin(r) {
		http.Error(w, "origin rejected", http.StatusForbidden)
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, 1<<20)
	content, err := io.ReadAll(r.Body)
	if err != nil {
		http.Error(w, "inventory file exceeds 1 MiB", http.StatusRequestEntityTooLarge)
		return
	}
	if err = s.workspace.Update(r.PathValue("file"), content); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	s.recordAudit("inventory.updated", r.PathValue("file"), "success")
	if err = s.publishStatus(true); err != nil {
		s.log.Warn("inventory status snapshot failed", "error", err)
	}
	w.WriteHeader(http.StatusNoContent)
}

func securityHeaders(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("Referrer-Policy", "no-referrer")
		w.Header().Set("X-Frame-Options", "DENY")
		w.Header().Set("Content-Security-Policy", "default-src 'self'; connect-src 'self' ws: wss:; img-src 'self' data:; style-src 'self'; script-src 'self'; base-uri 'none'; frame-ancestors 'none'")
		next.ServeHTTP(w, r)
	})
}

func (s *Server) sameOrigin(r *http.Request) bool {
	origin := r.Header.Get("Origin")
	if origin == "" {
		return true
	}
	u, err := url.Parse(origin)
	return err == nil && strings.EqualFold(u.Host, r.Host) && (u.Scheme == "http" || u.Scheme == "https")
}

func (s *Server) login(w http.ResponseWriter, r *http.Request) {
	if !s.sameOrigin(r) {
		http.Error(w, "origin rejected", http.StatusForbidden)
		return
	}
	peer := loginPeer(r.RemoteAddr)
	if retryAfter, firstLimit := s.admitLogin(peer, time.Now()); retryAfter > 0 {
		w.Header().Set("Retry-After", strconv.Itoa(max(1, int((retryAfter+time.Second-1)/time.Second))))
		if firstLimit {
			s.recordAuditAs("anonymous", "auth.login.rate_limited", "admin", "rejected")
		}
		http.Error(w, "login rate limit exceeded", http.StatusTooManyRequests)
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, 4096)
	var input struct {
		Token string `json:"token"`
	}
	if json.NewDecoder(r.Body).Decode(&input) != nil {
		s.recordAuditAs("anonymous", "auth.login", "admin", "rejected")
		http.Error(w, "invalid credentials", http.StatusUnauthorized)
		return
	}
	s.mu.Lock()
	if subtle.ConstantTimeCompare([]byte(input.Token), []byte(s.adminToken)) != 1 {
		s.mu.Unlock()
		s.recordAuditAs("anonymous", "auth.login", "admin", "rejected")
		http.Error(w, "invalid credentials", http.StatusUnauthorized)
		return
	}
	id := make([]byte, 32)
	if _, err := rand.Read(id); err != nil {
		s.mu.Unlock()
		http.Error(w, "session unavailable", 500)
		return
	}
	sid := hex.EncodeToString(id)
	s.sessions[sid] = time.Now().Add(24 * time.Hour)
	delete(s.loginAttempts, peer)
	s.mu.Unlock()
	http.SetCookie(w, &http.Cookie{Name: "homelabdock_session", Value: sid, Path: "/", HttpOnly: true, Secure: s.secureCookie, SameSite: http.SameSiteStrictMode, MaxAge: 86400})
	s.recordAudit("auth.login", "admin", "success")
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) logout(w http.ResponseWriter, r *http.Request) {
	if !s.sameOrigin(r) {
		http.Error(w, "origin rejected", 403)
		return
	}
	authenticated := s.authed(r)
	if c, err := r.Cookie("homelabdock_session"); err == nil {
		s.mu.Lock()
		delete(s.sessions, c.Value)
		s.mu.Unlock()
	}
	if authenticated {
		s.recordAudit("auth.logout", "admin", "success")
	}
	http.SetCookie(w, &http.Cookie{Name: "homelabdock_session", Value: "", Path: "/", HttpOnly: true, Secure: s.secureCookie, SameSite: http.SameSiteStrictMode, MaxAge: -1})
	w.WriteHeader(http.StatusNoContent)
}
func (s *Server) me(w http.ResponseWriter, r *http.Request) {
	if !s.authed(r) {
		http.Error(w, "unauthorized", 401)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_, _ = w.Write([]byte(`{"authenticated":true}`))
}

func (s *Server) recordAudit(action, target, outcome string) {
	s.recordAuditAs("admin", action, target, outcome)
}

func (s *Server) recordAuditAs(actor, action, target, outcome string) {
	if err := s.hub.RecordAudit(actor, action, target, outcome); err != nil {
		s.log.Warn("audit event could not be stored", "error", err)
	}
}

func (s *Server) auditEvents(w http.ResponseWriter, r *http.Request) {
	if !s.authed(r) {
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return
	}
	limit := 100
	if value := r.URL.Query().Get("limit"); value != "" {
		parsed, err := strconv.Atoi(value)
		if err != nil || parsed < 1 || parsed > 200 {
			http.Error(w, "invalid audit limit", http.StatusBadRequest)
			return
		}
		limit = parsed
	}
	events, err := s.hub.AuditEvents(limit)
	if err != nil {
		http.Error(w, "audit history unavailable", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(struct {
		Schema int                  `json:"schema_version"`
		Events []storage.AuditEvent `json:"events"`
	}{1, events})
}

func (s *Server) nodes(w http.ResponseWriter, r *http.Request) {
	if !s.authed(r) {
		http.Error(w, "unauthorized", 401)
		return
	}
	nodes, err := s.hub.Nodes()
	if err != nil {
		http.Error(w, "inventory unavailable", 500)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(struct {
		Schema int       `json:"schema_version"`
		AsOf   time.Time `json:"as_of"`
		Nodes  any       `json:"nodes"`
	}{1, time.Now().UTC(), nodes})
}

func (s *Server) refreshNode(w http.ResponseWriter, r *http.Request) {
	if !s.authed(r) {
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return
	}
	id := r.PathValue("id")
	if id == "" || len(id) > 128 || strings.ContainsAny(id, "\\/\x00\r\n") {
		http.Error(w, "invalid node id", http.StatusBadRequest)
		return
	}
	if err := s.hub.Refresh(r.Context(), id); err != nil {
		s.recordAudit("observation.refresh.requested", id, "rejected")
		http.Error(w, err.Error(), http.StatusServiceUnavailable)
		return
	}
	s.recordAudit("observation.refresh.requested", id, "accepted")
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusAccepted)
	_ = json.NewEncoder(w).Encode(struct {
		Schema int       `json:"schema_version"`
		NodeID string    `json:"node_id"`
		Status string    `json:"status"`
		At     time.Time `json:"requested_at"`
	}{1, id, "accepted", time.Now().UTC()})
}

func (s *Server) dockerAction(w http.ResponseWriter, r *http.Request) {
	if !s.authed(r) {
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return
	}
	if !s.sameOrigin(r) {
		http.Error(w, "origin rejected", http.StatusForbidden)
		return
	}
	id := r.PathValue("id")
	var nodeID [16]byte
	if len(id) != hex.EncodedLen(len(nodeID)) {
		http.Error(w, "invalid node id", http.StatusBadRequest)
		return
	}
	if _, err := hex.Decode(nodeID[:], []byte(id)); err != nil {
		http.Error(w, "invalid node id", http.StatusBadRequest)
		return
	}
	controller := http.NewResponseController(w)
	_ = controller.SetReadDeadline(time.Now().Add(10 * time.Second))
	action, ok := protocol.ReadDockerAction(http.MaxBytesReader(w, r.Body, protocol.MaxDockerActionBytes))
	_ = controller.SetReadDeadline(time.Time{})
	if !ok {
		s.recordAudit("docker.control", id, "rejected")
		http.Error(w, "expected a full Docker container ID and start, stop or restart", http.StatusBadRequest)
		return
	}
	event, target := "docker."+action.Action, id+"/"+action.ContainerID
	err := s.hub.DockerAction(r.Context(), id, action)
	switch {
	case err == nil:
		s.recordAudit(event, target, "success")
		w.WriteHeader(http.StatusNoContent)
	case errors.Is(err, hub.ErrDockerUnavailable):
		s.recordAudit(event, target, "rejected")
		http.Error(w, hub.ErrDockerUnavailable.Error(), http.StatusServiceUnavailable)
	case errors.Is(err, hub.ErrContainerUnknown):
		s.recordAudit(event, target, "rejected")
		http.Error(w, hub.ErrContainerUnknown.Error(), http.StatusNotFound)
	default:
		s.recordAudit(event, target, "failed")
		http.Error(w, "Docker action not confirmed; refresh the node before retrying", http.StatusBadGateway)
	}
}

func (s *Server) currentStatus(w http.ResponseWriter, r *http.Request) {
	if !s.authed(r) {
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return
	}
	status, err := s.statusSnapshot()
	if err != nil {
		http.Error(w, "status unavailable", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(status)
}

func (s *Server) authed(r *http.Request) bool {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.authedLocked(r)
}

func (s *Server) authedLocked(r *http.Request) bool {
	if token := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer "); token != "" && subtle.ConstantTimeCompare([]byte(token), []byte(s.adminToken)) == 1 {
		return true
	}
	c, err := r.Cookie("homelabdock_session")
	if err != nil {
		return false
	}
	expiry, ok := s.sessions[c.Value]
	return ok && time.Now().Before(expiry)
}

func (s *Server) observe(w http.ResponseWriter, r *http.Request) {
	token := hub.ParseBearer(r)
	if token == "" {
		http.Error(w, "unauthorized", 401)
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, 16<<10)
	decoder := json.NewDecoder(r.Body)
	decoder.DisallowUnknownFields()
	var sample metrics.Snapshot
	if err := decoder.Decode(&sample); err != nil {
		http.Error(w, "invalid observation", 400)
		return
	}
	if err := s.hub.Observe(token, sample); err != nil {
		http.Error(w, "observation rejected", 400)
		return
	}
	w.WriteHeader(http.StatusAccepted)
}

func (s *Server) ingestMetrics(w http.ResponseWriter, r *http.Request) {
	token := hub.ParseBearer(r)
	if token == "" {
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, 128<<10)
	decoder := json.NewDecoder(r.Body)
	decoder.DisallowUnknownFields()
	var batch metrics.SnapshotBatch
	if err := decoder.Decode(&batch); err != nil || decoder.Decode(new(any)) != io.EOF || batch.Validate() != nil {
		http.Error(w, "invalid host metric batch", http.StatusBadRequest)
		return
	}
	if err := s.hub.ObserveBatch(token, batch); err != nil {
		http.Error(w, "host metric batch rejected", http.StatusUnauthorized)
		return
	}
	w.WriteHeader(http.StatusAccepted)
}

func (s *Server) ingestDiscoveries(w http.ResponseWriter, r *http.Request) {
	token := hub.ParseBearer(r)
	if token == "" {
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, 4<<20)
	decoder := json.NewDecoder(r.Body)
	decoder.DisallowUnknownFields()
	var snapshot discovery.Snapshot
	if err := decoder.Decode(&snapshot); err != nil || decoder.Decode(new(any)) != io.EOF || snapshot.Validate(time.Now()) != nil {
		http.Error(w, "invalid runtime discovery snapshot", http.StatusBadRequest)
		return
	}
	if err := s.hub.RecordDiscovery(token, snapshot); err != nil {
		http.Error(w, "discovery rejected", http.StatusUnauthorized)
		return
	}
	w.WriteHeader(http.StatusAccepted)
}

func (s *Server) ingestServiceMetrics(w http.ResponseWriter, r *http.Request) {
	token := hub.ParseBearer(r)
	if token == "" {
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, 64<<10)
	decoder := json.NewDecoder(r.Body)
	decoder.DisallowUnknownFields()
	var batch discovery.ServiceMetricBatch
	if err := decoder.Decode(&batch); err != nil || decoder.Decode(new(any)) != io.EOF || batch.Validate(time.Now()) != nil {
		http.Error(w, "invalid service metric batch", http.StatusBadRequest)
		return
	}
	if err := s.hub.RecordServiceMetrics(token, batch); err != nil {
		http.Error(w, "service metrics rejected", http.StatusUnauthorized)
		return
	}
	w.WriteHeader(http.StatusAccepted)
}

func (s *Server) queryDiscoveries(w http.ResponseWriter, r *http.Request) {
	if !s.authed(r) {
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return
	}
	nodeID := r.URL.Query().Get("node_id")
	if len(nodeID) > 128 {
		http.Error(w, "invalid node id", http.StatusBadRequest)
		return
	}
	items, err := s.hub.Discoveries(nodeID)
	if err != nil {
		http.Error(w, "discoveries unavailable", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(struct {
		Schema      int                         `json:"schema_version"`
		Discoveries []storage.ObservedDiscovery `json:"discoveries"`
	}{1, items})
}

func (s *Server) queryDiscoveryHistory(w http.ResponseWriter, r *http.Request) {
	if !s.authed(r) {
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return
	}
	nodeID := r.URL.Query().Get("node_id")
	if nodeID == "" || len(nodeID) > 128 {
		http.Error(w, "node_id is required", http.StatusBadRequest)
		return
	}
	limit := 100
	if value := r.URL.Query().Get("limit"); value != "" {
		parsed, err := strconv.Atoi(value)
		if err != nil || parsed < 1 || parsed > 500 {
			http.Error(w, "limit must be between 1 and 500", http.StatusBadRequest)
			return
		}
		limit = parsed
	}
	items, err := s.hub.DiscoveryServiceHistory(nodeID, limit)
	if err != nil {
		http.Error(w, "discovery history unavailable", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(struct {
		Schema       int                                   `json:"schema_version"`
		Observations []storage.DiscoveryServiceObservation `json:"observations"`
	}{1, items})
}

func (s *Server) metrics(w http.ResponseWriter, r *http.Request) {
	if !s.authed(r) {
		http.Error(w, "unauthorized", 401)
		return
	}
	nodeID := r.URL.Query().Get("node_id")
	if nodeID == "" {
		http.Error(w, "node_id is required", 400)
		return
	}
	query := r.URL.Query()
	if from := query.Get("from"); from != "" {
		since, err := time.Parse(time.RFC3339Nano, from)
		if err != nil {
			http.Error(w, "invalid metric history start", http.StatusBadRequest)
			return
		}
		until := time.Now().UTC()
		if value := query.Get("until"); value != "" {
			until, err = time.Parse(time.RFC3339Nano, value)
			if err != nil {
				http.Error(w, "invalid metric history end", http.StatusBadRequest)
				return
			}
		}
		maxPoints := 500
		if value := query.Get("max_points"); value != "" {
			maxPoints, err = strconv.Atoi(value)
			if err != nil || maxPoints < 1 || maxPoints > 1000 {
				http.Error(w, "max_points must be between 1 and 1000", http.StatusBadRequest)
				return
			}
		}
		if !since.Before(until) || until.Sub(since) > 3650*24*time.Hour {
			http.Error(w, "metric history range must be positive and at most ten years", http.StatusBadRequest)
			return
		}
		points, err := s.hub.MetricHistory(nodeID, since.UTC(), until.UTC(), maxPoints)
		if err != nil {
			http.Error(w, "metrics unavailable", http.StatusInternalServerError)
			return
		}
		latest, err := s.hub.Metrics(nodeID, 1)
		if err != nil {
			http.Error(w, "metrics unavailable", http.StatusInternalServerError)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(struct {
			Schema int                `json:"schema_version"`
			Points []metrics.Snapshot `json:"points"`
			Latest *metrics.Snapshot  `json:"latest,omitempty"`
		}{1, points, firstMetric(latest)})
		return
	}
	limit, _ := strconv.Atoi(r.URL.Query().Get("limit"))
	points, err := s.hub.Metrics(nodeID, limit)
	if err != nil {
		http.Error(w, "metrics unavailable", 500)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(struct {
		Schema int                `json:"schema_version"`
		Points []metrics.Snapshot `json:"points"`
		Latest *metrics.Snapshot  `json:"latest,omitempty"`
	}{1, points, firstMetric(points)})
}

func (s *Server) serviceMetrics(w http.ResponseWriter, r *http.Request) {
	if !s.authed(r) {
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return
	}
	query := r.URL.Query()
	nodeID, serviceID := query.Get("node_id"), query.Get("service_id")
	if nodeID == "" || len(nodeID) > 128 || serviceID == "" || len(serviceID) > 256 || strings.ContainsAny(serviceID, "\x00\r\n") {
		http.Error(w, "node_id and service_id are required", http.StatusBadRequest)
		return
	}
	since, err := time.Parse(time.RFC3339Nano, query.Get("from"))
	if err != nil {
		http.Error(w, "invalid metric history start", http.StatusBadRequest)
		return
	}
	until := time.Now().UTC()
	if value := query.Get("until"); value != "" {
		until, err = time.Parse(time.RFC3339Nano, value)
		if err != nil {
			http.Error(w, "invalid metric history end", http.StatusBadRequest)
			return
		}
	}
	maxPoints := 500
	if value := query.Get("max_points"); value != "" {
		maxPoints, err = strconv.Atoi(value)
		if err != nil || maxPoints < 1 || maxPoints > 1000 {
			http.Error(w, "max_points must be between 1 and 1000", http.StatusBadRequest)
			return
		}
	}
	if !since.Before(until) || until.Sub(since) > 3650*24*time.Hour {
		http.Error(w, "metric history range must be positive and at most ten years", http.StatusBadRequest)
		return
	}
	points, err := s.hub.ServiceMetricHistory(nodeID, serviceID, since.UTC(), until.UTC(), maxPoints)
	if err != nil {
		http.Error(w, "service metrics unavailable", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(struct {
		Schema int                       `json:"schema_version"`
		Points []discovery.ServiceMetric `json:"points"`
	}{1, points})
}

func firstMetric(points []metrics.Snapshot) *metrics.Snapshot {
	if len(points) == 0 {
		return nil
	}
	return &points[0]
}

func (s *Server) ingestLogs(w http.ResponseWriter, r *http.Request) {
	token := hub.ParseBearer(r)
	if token == "" {
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, 1<<20)
	var input struct {
		Records []logs.Record `json:"records"`
	}
	decoder := json.NewDecoder(r.Body)
	decoder.DisallowUnknownFields()
	if decoder.Decode(&input) != nil || len(input.Records) == 0 || len(input.Records) > 128 {
		http.Error(w, "invalid log batch", http.StatusBadRequest)
		return
	}
	if err := s.hub.IngestLogs(token, input.Records); err != nil {
		if errors.Is(err, storage.ErrLogQuota) {
			http.Error(w, "log storage quota reached", http.StatusInsufficientStorage)
			return
		}
		http.Error(w, "log batch rejected", http.StatusBadRequest)
		return
	}
	w.WriteHeader(http.StatusAccepted)
}

func (s *Server) queryLogs(w http.ResponseWriter, r *http.Request) {
	if !s.authed(r) {
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return
	}
	if len(r.URL.Query().Get("host")) > 128 || len(r.URL.Query().Get("service")) > 256 || len(r.URL.Query().Get("q")) > 512 {
		http.Error(w, "log filter is too long", http.StatusBadRequest)
		return
	}
	limit, offset := 100, 0
	var err error
	if value := r.URL.Query().Get("limit"); value != "" {
		limit, err = strconv.Atoi(value)
		if err != nil || limit < 1 || limit > 500 {
			http.Error(w, "limit must be between 1 and 500", http.StatusBadRequest)
			return
		}
	}
	if value := r.URL.Query().Get("offset"); value != "" {
		offset, err = strconv.Atoi(value)
		if err != nil || offset < 0 || offset > 100000 {
			http.Error(w, "invalid log offset", http.StatusBadRequest)
			return
		}
	}
	since, until, err := parseLogRange(r.URL.Query())
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	entries, err := s.hub.QueryLogsBetween(r.URL.Query().Get("host"), r.URL.Query().Get("service"), r.URL.Query().Get("q"), since, until, limit, offset)
	if err != nil {
		http.Error(w, "logs unavailable", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(struct {
		Schema int          `json:"schema_version"`
		Logs   []logs.Entry `json:"logs"`
	}{1, entries})
}

func (s *Server) tailLogs(w http.ResponseWriter, r *http.Request) {
	if !s.authed(r) {
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return
	}
	filters := r.URL.Query()
	host, service, query := filters.Get("host"), filters.Get("service"), filters.Get("q")
	if len(host) > 128 || len(service) > 256 || len(query) > 512 {
		http.Error(w, "log filter is too long", http.StatusBadRequest)
		return
	}
	if _, ok := w.(http.Flusher); !ok {
		http.Error(w, "streaming is unavailable", http.StatusInternalServerError)
		return
	}
	select {
	case s.logTailSlots <- struct{}{}:
		defer func() { <-s.logTailSlots }()
	default:
		w.Header().Set("Retry-After", "5")
		http.Error(w, "too many live log streams", http.StatusTooManyRequests)
		return
	}
	cursor := int64(0)
	if last := r.Header.Get("Last-Event-ID"); last != "" {
		parsed, err := strconv.ParseInt(last, 10, 64)
		if err != nil || parsed < 0 {
			http.Error(w, "invalid log stream cursor", http.StatusBadRequest)
			return
		}
		cursor = parsed
	} else {
		latest, err := s.hub.LatestLogCursor()
		if err != nil {
			http.Error(w, "logs unavailable", http.StatusInternalServerError)
			return
		}
		cursor = latest
	}
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache, no-transform")
	w.Header().Set("X-Accel-Buffering", "no")
	if err := writeTailFrame(w, ": connected\n\n"); err != nil {
		return
	}
	poll := time.NewTicker(time.Second)
	defer poll.Stop()
	heartbeat := time.NewTicker(15 * time.Second)
	defer heartbeat.Stop()
	for {
		select {
		case <-r.Context().Done():
			return
		case <-heartbeat.C:
			if err := writeTailFrame(w, ": keepalive\n\n"); err != nil {
				return
			}
		case <-poll.C:
			for {
				entries, next, scanned, err := s.hub.TailLogs(cursor, host, service, query)
				if err != nil {
					s.log.Warn("live log query failed", "error", err)
					return
				}
				cursor = next
				if scanned > 0 || len(entries) > 0 {
					if err = writeTailPage(w, entries, scanned, cursor); err != nil {
						return
					}
				}
				if scanned < 500 {
					break
				}
				select {
				case <-r.Context().Done():
					return
				default:
				}
			}
		}
	}
}

func writeTailFrame(w http.ResponseWriter, frame string) error {
	return withTailWriteDeadline(w, func(controller *http.ResponseController) error {
		if _, err := io.WriteString(w, frame); err != nil {
			return err
		}
		return controller.Flush()
	})
}

func writeTailPage(w http.ResponseWriter, entries []storage.TailLog, scanned int, cursor int64) error {
	return withTailWriteDeadline(w, func(controller *http.ResponseController) error {
		for _, item := range entries {
			data, err := json.Marshal(item.Entry)
			if err != nil {
				return err
			}
			if _, err = fmt.Fprintf(w, "id: %d\nevent: log\ndata: %s\n\n", item.Cursor, data); err != nil {
				return err
			}
		}
		if scanned > 0 {
			if _, err := fmt.Fprintf(w, "id: %d\nevent: cursor\ndata: {}\n\n", cursor); err != nil {
				return err
			}
		}
		return controller.Flush()
	})
}

func withTailWriteDeadline(w http.ResponseWriter, write func(*http.ResponseController) error) error {
	controller := http.NewResponseController(w)
	if err := controller.SetWriteDeadline(time.Now().Add(30 * time.Second)); err != nil {
		return err
	}
	writeErr := write(controller)
	clearErr := controller.SetWriteDeadline(time.Time{})
	if writeErr != nil {
		return writeErr
	}
	return clearErr
}

func (s *Server) exportLogs(w http.ResponseWriter, r *http.Request) {
	if !s.authed(r) {
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return
	}
	filters := r.URL.Query()
	if len(filters.Get("host")) > 128 || len(filters.Get("service")) > 256 || len(filters.Get("q")) > 512 {
		http.Error(w, "log filter is too long", http.StatusBadRequest)
		return
	}
	since, until, err := parseLogRange(filters)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	if until.IsZero() {
		until = time.Now().UTC()
	}
	if !since.IsZero() && since.After(until) {
		http.Error(w, "since must not be after until", http.StatusBadRequest)
		return
	}
	w.Header().Set("Content-Type", "application/x-ndjson")
	w.Header().Set("Content-Disposition", `attachment; filename="homelabdock-logs.jsonl"`)
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.WriteHeader(http.StatusOK)
	flusher, canFlush := w.(http.Flusher)
	if canFlush {
		flusher.Flush()
	}
	written := 0
	err = s.hub.StreamLogs(filters.Get("host"), filters.Get("service"), filters.Get("q"), since, until, func(entry logs.Entry) error {
		if err := r.Context().Err(); err != nil {
			return err
		}
		line, err := json.Marshal(entry)
		if err != nil {
			return err
		}
		line = append(line, '\n')
		if _, err = w.Write(line); err != nil {
			return err
		}
		written++
		if canFlush && written%100 == 0 {
			flusher.Flush()
		}
		return nil
	})
	if err != nil && r.Context().Err() == nil {
		s.log.Warn("log export stopped", "error", err)
	}
}

func parseLogRange(values url.Values) (time.Time, time.Time, error) {
	var since, until time.Time
	for _, item := range []struct {
		name   string
		target *time.Time
	}{{"since", &since}, {"until", &until}} {
		if value := values.Get(item.name); value != "" {
			parsed, err := time.Parse(time.RFC3339, value)
			if err != nil {
				return since, until, fmt.Errorf("invalid %s timestamp", item.name)
			}
			*item.target = parsed
		}
	}
	if !since.IsZero() && !until.IsZero() && since.After(until) {
		return since, until, errors.New("since must not be after until")
	}
	return since, until, nil
}

func (s *Server) createEnrollment(w http.ResponseWriter, r *http.Request) {
	if !s.authed(r) {
		http.Error(w, "unauthorized", 401)
		return
	}
	if !s.sameOrigin(r) {
		http.Error(w, "origin rejected", 403)
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, 4096)
	var input struct {
		NodeName string `json:"node_name"`
	}
	if json.NewDecoder(r.Body).Decode(&input) != nil {
		http.Error(w, "invalid request", 400)
		return
	}
	token, err := s.hub.CreateEnrollment(input.NodeName)
	if err != nil {
		http.Error(w, err.Error(), 400)
		return
	}
	s.recordAudit("node.enrollment_token.created", input.NodeName, "success")
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(struct {
		NodeName  string `json:"node_name"`
		Token     string `json:"token"`
		ExpiresIn int    `json:"expires_in_seconds"`
	}{input.NodeName, token, 1800})
}

func (s *Server) revokeNode(w http.ResponseWriter, r *http.Request) {
	if !s.authed(r) {
		http.Error(w, "unauthorized", 401)
		return
	}
	if !s.sameOrigin(r) {
		http.Error(w, "origin rejected", 403)
		return
	}
	if err := s.hub.RevokeNode(r.PathValue("id")); err != nil {
		http.Error(w, "could not revoke node", 500)
		return
	}
	s.recordAudit("node.credential.revoked", r.PathValue("id"), "success")
	w.WriteHeader(http.StatusNoContent)
}

var dialUpgrader = websocket.Upgrader{ReadBufferSize: 32 * 1024, WriteBufferSize: 32 * 1024, CheckOrigin: func(r *http.Request) bool {
	origin := r.Header.Get("Origin")
	return origin == "" || strings.EqualFold(strings.TrimPrefix(strings.TrimPrefix(origin, "https://"), "http://"), r.Host)
}}

func (s *Server) dial(w http.ResponseWriter, r *http.Request) {
	if !s.authed(r) {
		http.Error(w, "unauthorized", 401)
		return
	}
	if !s.sameOrigin(r) {
		http.Error(w, "origin rejected", 403)
		return
	}
	port, err := hub.ParsePort(r.URL.Query().Get("port"))
	if err != nil {
		http.Error(w, "invalid port", 400)
		return
	}
	node := r.URL.Query().Get("node")
	if node == "" || len(node) > 128 {
		http.Error(w, "invalid node", 400)
		return
	}
	conn, err := dialUpgrader.Upgrade(w, r, nil)
	if err != nil {
		return
	}
	stream := tunnel.NewMessageConn(conn)
	defer stream.Close()
	ctx, cancel := context.WithCancel(r.Context())
	defer cancel()
	if err = s.hub.Dial(ctx, node, port, stream); err != nil {
		s.log.Debug("SSH stream closed", "node", node, "error", err)
	}
}

func (s *Server) Shutdown(ctx context.Context) error {
	if s.statusCancel != nil {
		s.statusCancel()
	}
	if s.gitCancel != nil {
		s.gitCancel()
	}
	if s.logMaintenanceCancel != nil {
		s.logMaintenanceCancel()
	}
	if s.workspaceSSHCancel != nil {
		s.workspaceSSHCancel()
	}
	if s.statusDone != nil {
		select {
		case <-s.statusDone:
		case <-ctx.Done():
		}
	}
	if s.logMaintenanceDone != nil {
		select {
		case <-s.logMaintenanceDone:
		case <-ctx.Done():
		}
	}
	if s.workspaceSSHDone != nil {
		select {
		case <-s.workspaceSSHDone:
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	if s.gitDone != nil {
		select {
		case <-s.gitDone:
		case <-ctx.Done():
		}
	}
	finished := make(chan struct{})
	go func() { s.gitWG.Wait(); close(finished) }()
	select {
	case <-finished:
	case <-ctx.Done():
	}

	s.mu.Lock()
	s.sessions = map[string]time.Time{}
	s.mu.Unlock()
	return s.hub.Close()
}
