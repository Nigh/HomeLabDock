package client

import (
	"bufio"
	"bytes"
	"context"
	"crypto/rand"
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
	"time"

	"github.com/gorilla/websocket"
	"github.com/hashicorp/yamux"

	"github.com/Nigh/HomeLabDock/internal/auth"
	"github.com/Nigh/HomeLabDock/internal/discovery"
	"github.com/Nigh/HomeLabDock/internal/healthcheck"
	"github.com/Nigh/HomeLabDock/internal/inventory"
	"github.com/Nigh/HomeLabDock/internal/logs"
	"github.com/Nigh/HomeLabDock/internal/metrics"
	"github.com/Nigh/HomeLabDock/internal/protocol"
	"github.com/Nigh/HomeLabDock/internal/tunnel"
)

const (
	maxStreams         = 32
	maxUploadBatchSize = metrics.MaxBatchSize
)

type Config struct {
	ServerURL, Name, SSH, SSHKnownHosts, SSHIdentity, DataDir, Token, ProcRoot, FilesystemRoot, DockerSocket string
	CaddyAdminURL                                                                                            string
	SystemdDiscovery                                                                                         bool
	SystemdUserDiscovery                                                                                     bool
	DockerLogs                                                                                               bool
	PM2Logs                                                                                                  bool
	SystemdSnapshot, SystemdUserSnapshot                                                                     string
	JournalLogs                                                                                              bool
	NetworkDiscovery                                                                                         bool
	PM2Homes                                                                                                 []string
	PM2Snapshot                                                                                              string
	ProcessNames                                                                                             []string
	FRPConfigs                                                                                               []string
	Plugins                                                                                                  []DiscoveryPlugin
	LogFiles                                                                                                 []string
	MetricsInterval                                                                                          time.Duration
	MaxStreams                                                                                               int
	ReconnectMin, ReconnectMax                                                                               time.Duration
	HeartbeatInterval                                                                                        time.Duration
	OfflineQueueMB                                                                                           int
	UploadBatchSize                                                                                          int
}
type identity struct {
	NodeName     string `json:"node_name"`
	Token        string `json:"token"`
	PendingToken string `json:"pending_token,omitempty"`
}
type Client struct {
	cfg                    Config
	log                    *slog.Logger
	tokenMu                sync.RWMutex
	metricsMu              sync.Mutex
	discoveryMu            sync.Mutex
	healthCheckMu          sync.Mutex
	refreshMu              sync.Mutex
	serviceActionMu        sync.Mutex
	refreshWG              sync.WaitGroup
	token                  string
	pendingToken           string
	discoveryMetricOffset  int
	latestDiscovery        discovery.Snapshot
	actionObservationAfter time.Time
	sem                    chan struct{}
	terminalSlots          chan struct{}
	metrics                *metrics.Collector
	queue                  *metricQueue
	serviceMetrics         *serviceMetricQueue
	logQueue               *logQueue
	fileLogs               *fileCollector
	pm2Logs                *pm2LogCollector
	dockerLogs             *dockerLogCollector
	journalLogs            *journalLogCollector
	docker                 *discovery.Docker
	systemd                *discovery.Systemd
	pm2                    *discovery.PM2
	process                *discovery.Process
	frp                    *discovery.FRP
	network                *discovery.Network
	plugins                *pluginRegistry
	negotiatedFeatures     []string
	http                   *http.Client
}

func New(cfg Config, log *slog.Logger) (*Client, error) {
	if cfg.ServerURL == "" || cfg.Name == "" || cfg.SSH == "" {
		return nil, errors.New("server URL, node name, and SSH target are required")
	}
	u, err := url.Parse(cfg.ServerURL)
	if err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Host == "" {
		return nil, errors.New("server URL must use http or https")
	}
	if _, _, err = net.SplitHostPort(cfg.SSH); err != nil {
		return nil, errors.New("SSH target must be host:port")
	}
	if err := validateTerminalSSHConfig(cfg); err != nil {
		return nil, err
	}
	if cfg.DataDir == "" {
		cfg.DataDir = "./data"
	}
	if cfg.PM2Snapshot != "" && len(cfg.PM2Homes) != 0 {
		return nil, errors.New("configure either PM2 homes or a PM2 snapshot, not both")
	}
	if cfg.PM2Snapshot != "" && (!filepath.IsAbs(cfg.PM2Snapshot) || len(cfg.PM2Snapshot) > 4096) {
		return nil, errors.New("PM2 snapshot path must be an absolute path no longer than 4096 bytes")
	}
	if cfg.SystemdUserSnapshot != "" && (!filepath.IsAbs(cfg.SystemdUserSnapshot) || len(cfg.SystemdUserSnapshot) > 4096) {
		return nil, errors.New("systemd user snapshot path must be an absolute path no longer than 4096 bytes")
	}
	if cfg.SystemdSnapshot != "" && (!filepath.IsAbs(cfg.SystemdSnapshot) || len(cfg.SystemdSnapshot) > 4096) {
		return nil, errors.New("systemd snapshot path must be an absolute path no longer than 4096 bytes")
	}
	saved, err := loadIdentity(cfg.DataDir, cfg.Name)
	if err != nil {
		return nil, err
	}
	var pendingToken string
	if saved.Token != "" {
		cfg.Token, pendingToken = saved.Token, saved.PendingToken
	} else if cfg.Token == "" {
		cfg.Token = os.Getenv("HOMELABDOCK_ENROLLMENT_TOKEN")
	}
	if cfg.Token == "" {
		return nil, errors.New("provide HOMELABDOCK_ENROLLMENT_TOKEN on first start")
	}
	if cfg.MetricsInterval <= 0 {
		cfg.MetricsInterval = 30 * time.Second
	}
	if cfg.MaxStreams == 0 {
		cfg.MaxStreams = maxStreams
	}
	if cfg.MaxStreams < 1 || cfg.MaxStreams > protocol.MaxStreamsPerNode {
		return nil, fmt.Errorf("maximum concurrent streams must be between 1 and %d", protocol.MaxStreamsPerNode)
	}
	if cfg.ReconnectMin == 0 {
		cfg.ReconnectMin = time.Second
	}
	if cfg.ReconnectMax == 0 {
		cfg.ReconnectMax = 30 * time.Second
	}
	if cfg.ReconnectMin < time.Second || cfg.ReconnectMax < cfg.ReconnectMin || cfg.ReconnectMax > 5*time.Minute {
		return nil, errors.New("reconnect delays must be between 1s and 5m, with maximum not below minimum")
	}
	if cfg.HeartbeatInterval == 0 {
		cfg.HeartbeatInterval = 30 * time.Second
	}
	if cfg.HeartbeatInterval < 5*time.Second || cfg.HeartbeatInterval > 2*time.Minute {
		return nil, errors.New("heartbeat interval must be between 5s and 2m")
	}
	if cfg.OfflineQueueMB == 0 {
		cfg.OfflineQueueMB = defaultOfflineQueueLimit >> 20
	}
	if cfg.OfflineQueueMB < 1 || cfg.OfflineQueueMB > 64 {
		return nil, errors.New("offline queue size must be between 1 and 64 MiB per queue")
	}
	if cfg.UploadBatchSize == 0 {
		cfg.UploadBatchSize = maxUploadBatchSize
	}
	if cfg.UploadBatchSize < 1 || cfg.UploadBatchSize > maxUploadBatchSize {
		return nil, fmt.Errorf("upload batch size must be between 1 and %d", maxUploadBatchSize)
	}
	if cfg.ProcRoot == "" {
		cfg.ProcRoot = "/proc"
	}
	if err := discovery.ValidateProcessSelectors(cfg.ProcessNames); err != nil {
		return nil, err
	}
	queueLimit := cfg.OfflineQueueMB << 20
	pm2 := discovery.NewPM2(cfg.PM2Homes)
	if cfg.PM2Snapshot != "" {
		pm2 = discovery.NewPM2Snapshot(cfg.PM2Snapshot)
	}
	docker := discovery.NewDocker(cfg.DockerSocket)
	systemd := discovery.NewSystemdWithSnapshots(cfg.SystemdDiscovery, cfg.SystemdUserDiscovery, cfg.SystemdSnapshot, cfg.SystemdUserSnapshot)
	process := discovery.NewProcess(cfg.ProcRoot, cfg.ProcessNames)
	frp := discovery.NewFRP(cfg.FRPConfigs)
	network := discovery.NewNetwork(cfg.ProcRoot)
	var caddyDiscovery *discovery.Caddy
	if cfg.CaddyAdminURL != "" {
		configured, err := discovery.NewCaddy(cfg.CaddyAdminURL)
		if err != nil {
			return nil, fmt.Errorf("configure Caddy discovery: %w", err)
		}
		caddyDiscovery = configured
	}
	plugins := newPluginRegistry()
	for _, registration := range []struct {
		name      string
		enabled   bool
		collector collector
		actions   []string
	}{
		{name: "docker", enabled: cfg.DockerSocket != "", collector: docker, actions: lifecycleActions(cfg.DockerSocket != "")},
		{name: "pm2", enabled: len(cfg.PM2Homes) != 0 || cfg.PM2Snapshot != "", collector: pm2, actions: lifecycleActions(len(cfg.PM2Homes) != 0)},
		{name: "systemd", enabled: cfg.SystemdDiscovery || cfg.SystemdUserDiscovery || cfg.SystemdSnapshot != "" || cfg.SystemdUserSnapshot != "", collector: systemd},
		{name: "process", enabled: len(cfg.ProcessNames) != 0, collector: process},
		{name: "frp", enabled: len(cfg.FRPConfigs) != 0, collector: frp},
		{name: "network", enabled: cfg.NetworkDiscovery, collector: network},
		{name: "caddy", enabled: caddyDiscovery != nil, collector: caddyDiscovery},
	} {
		if !registration.enabled {
			continue
		}
		plugin, err := newCollectorPlugin(registration.name, registration.collector, registration.actions)
		if err != nil {
			return nil, fmt.Errorf("register built-in discovery plugin: %w", err)
		}
		if err = plugins.register(plugin); err != nil {
			return nil, fmt.Errorf("register built-in discovery plugin: %w", err)
		}
	}
	for _, plugin := range cfg.Plugins {
		if err := plugins.register(plugin); err != nil {
			return nil, fmt.Errorf("register custom discovery plugin: %w", err)
		}
	}
	return &Client{
		cfg: cfg, log: log, token: cfg.Token, pendingToken: pendingToken,
		sem: make(chan struct{}, cfg.MaxStreams), metrics: metrics.NewCollector(cfg.ProcRoot, cfg.FilesystemRoot),
		terminalSlots: make(chan struct{}, maxTerminalSessions),
		queue:         newMetricQueue(cfg.DataDir, queueLimit), serviceMetrics: newServiceMetricQueue(cfg.DataDir, queueLimit),
		logQueue: newLogQueue(cfg.DataDir, queueLimit), fileLogs: newFileCollector(cfg.LogFiles, cfg.DataDir),
		pm2Logs: newPM2LogCollector(pm2, cfg.DataDir), dockerLogs: newDockerLogCollector(cfg.DockerSocket, cfg.DataDir),
		journalLogs: newJournalLogCollector(cfg.DataDir), docker: docker, systemd: systemd, pm2: pm2,
		process: process, frp: frp, network: network, plugins: plugins,
		http: &http.Client{Timeout: 10 * time.Second},
	}, nil
}

func (c *Client) authToken() string {
	c.tokenMu.RLock()
	defer c.tokenMu.RUnlock()
	return c.token
}

func (c *Client) setAuthToken(token string) {
	c.tokenMu.Lock()
	c.token = token
	c.tokenMu.Unlock()
}

func (c *Client) Run(ctx context.Context) error {
	var telemetry sync.WaitGroup
	telemetry.Add(4)
	go func() { defer telemetry.Done(); c.collectMetrics(ctx) }()
	go func() { defer telemetry.Done(); c.collectLogs(ctx) }()
	go func() {
		defer telemetry.Done()
		if c.waitForHTTPAuthorization(ctx) {
			var authorized sync.WaitGroup
			authorized.Add(2)
			go func() { defer authorized.Done(); c.collectDiscoveries(ctx) }()
			go func() { defer authorized.Done(); c.collectHealthChecks(ctx) }()
			authorized.Wait()
		}
	}()
	go func() { defer telemetry.Done(); c.rotateCredentials(ctx) }()
	defer c.refreshWG.Wait()
	defer telemetry.Wait()
	delay := c.cfg.ReconnectMin
	for {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		err := c.connect(ctx)
		if ctx.Err() != nil {
			return ctx.Err()
		}
		c.log.Warn("connection ended", "error", err, "retry_in", delay)
		jitterBytes := make([]byte, 1)
		_, _ = rand.Read(jitterBytes)
		jitter := time.Duration(int(jitterBytes[0])%51) * delay / 200
		t := time.NewTimer(delay + jitter)
		select {
		case <-ctx.Done():
			t.Stop()
			return ctx.Err()
		case <-t.C:
		}
		delay = min(delay*2, c.cfg.ReconnectMax)
	}
}

func (c *Client) waitForHTTPAuthorization(ctx context.Context) bool {
	base, err := url.Parse(c.cfg.ServerURL)
	if err != nil {
		return false
	}
	base.Path = strings.TrimRight(base.Path, "/") + "/api/node/healthchecks"
	ticker := time.NewTicker(time.Second)
	defer ticker.Stop()
	for {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, base.String(), nil)
		if err == nil {
			req.Header.Set("Authorization", "Bearer "+c.authToken())
			setAccessHeaders(req)
			resp, requestErr := c.http.Do(req)
			if requestErr == nil {
				_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 1<<20))
				_ = resp.Body.Close()
				if resp.StatusCode == http.StatusOK {
					return true
				}
			}
		}
		select {
		case <-ctx.Done():
			return false
		case <-ticker.C:
		}
	}
}

func (c *Client) connect(ctx context.Context) error {
	u, _ := url.Parse(c.cfg.ServerURL)
	if u.Scheme == "https" {
		u.Scheme = "wss"
	} else {
		u.Scheme = "ws"
	}
	u.Path = strings.TrimRight(u.Path, "/") + "/api/node/connect"
	h := http.Header{}
	h.Set("Authorization", "Bearer "+c.authToken())
	if id := os.Getenv("HOMELABDOCK_ACCESS_CLIENT_ID"); id != "" {
		h.Set("CF-Access-Client-Id", id)
	}
	if secret := os.Getenv("HOMELABDOCK_ACCESS_CLIENT_SECRET"); secret != "" {
		h.Set("CF-Access-Client-Secret", secret)
	}
	conn, resp, err := websocket.DefaultDialer.DialContext(ctx, u.String(), h)
	if err != nil {
		if resp != nil {
			_ = resp.Body.Close()
		}
		return err
	}
	defer conn.Close()
	finished := make(chan struct{})
	defer close(finished)
	go func() {
		select {
		case <-ctx.Done():
			_ = conn.Close()
		case <-finished:
		}
	}()
	conn.SetReadLimit(4 << 20)
	mux, err := yamux.Client(tunnel.NewWebSocketConn(conn), tunnel.YamuxConfigWithKeepAlive(c.cfg.HeartbeatInterval))
	if err != nil {
		return err
	}
	defer mux.Close()
	control, err := mux.OpenStream()
	if err != nil {
		return err
	}
	defer control.Close()
	_ = control.SetDeadline(time.Now().Add(15 * time.Second))
	offeredFeatures := c.advertisedFeatures()
	hello, _ := json.Marshal(protocol.Hello{Type: "hello", Version: protocol.Version, NodeName: c.cfg.Name, Features: offeredFeatures})
	if _, err = control.Write(append(hello, '\n')); err != nil {
		return err
	}
	line, err := bufio.NewReader(control).ReadString('\n')
	if err != nil {
		return err
	}
	var welcome protocol.Welcome
	if err = json.Unmarshal([]byte(line), &welcome); err != nil || welcome.Type != "welcome" || welcome.Version != protocol.Version {
		return errors.New("server protocol handshake rejected")
	}
	if err = protocol.ValidateFeatures(welcome.Features); err != nil {
		return errors.New("server protocol features rejected")
	}
	for _, feature := range welcome.Features {
		if !protocol.HasFeature(offeredFeatures, feature) {
			return errors.New("server negotiated an unoffered capability")
		}
	}
	c.negotiatedFeatures = append([]string(nil), welcome.Features...)
	if welcome.Token != "" {
		if err = saveIdentity(c.cfg.DataDir, identity{NodeName: c.cfg.Name, Token: welcome.Token}); err != nil {
			return fmt.Errorf("persist node credential: %w", err)
		}
		c.setAuthToken(welcome.Token)
	}
	_ = control.SetDeadline(time.Time{})
	c.log.Info("connected", "node", c.cfg.Name, "node_id", welcome.NodeID)
	var wg sync.WaitGroup
	for {
		stream, err := mux.AcceptStream()
		if err != nil {
			wg.Wait()
			return err
		}
		select {
		case c.sem <- struct{}{}:
		case <-ctx.Done():
			_ = stream.Close()
			wg.Wait()
			return ctx.Err()
		}
		wg.Add(1)
		go func() {
			defer wg.Done()
			defer func() { <-c.sem }()
			if err := c.handleStream(ctx, stream); err != nil && ctx.Err() == nil {
				c.log.Debug("SSH stream closed", "error", err)
			}
		}()
	}
}

func (c *Client) rotateCredentials(ctx context.Context) {
	ticker := time.NewTicker(30 * time.Second)
	defer ticker.Stop()
	for {
		c.rotateCredential(ctx)
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

func (c *Client) rotateCredential(ctx context.Context) {
	base, err := url.Parse(c.cfg.ServerURL)
	if err != nil {
		return
	}
	base.Path = strings.TrimRight(base.Path, "/") + "/api/node/credential-rotation"
	if c.pendingToken == "" {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, base.String(), nil)
		if err != nil {
			return
		}
		req.Header.Set("Authorization", "Bearer "+c.authToken())
		setAccessHeaders(req)
		resp, err := c.http.Do(req)
		if err != nil {
			return
		}
		var state struct {
			Requested bool `json:"requested"`
		}
		err = json.NewDecoder(io.LimitReader(resp.Body, 4096)).Decode(&state)
		_ = resp.Body.Close()
		if err != nil || resp.StatusCode != http.StatusOK || !state.Requested {
			return
		}
		c.pendingToken, err = auth.NewToken()
		if err != nil {
			return
		}
		if err = saveIdentity(c.cfg.DataDir, identity{NodeName: c.cfg.Name, Token: c.authToken(), PendingToken: c.pendingToken}); err != nil {
			c.pendingToken = ""
			c.log.Error("could not persist pending node credential rotation", "error", err)
			return
		}
	}
	body, _ := json.Marshal(struct {
		Token string `json:"token"`
	}{c.pendingToken})
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, base.String(), bytes.NewReader(body))
	if err != nil {
		return
	}
	req.Header.Set("Authorization", "Bearer "+c.authToken())
	req.Header.Set("Content-Type", "application/json")
	setAccessHeaders(req)
	resp, err := c.http.Do(req)
	if err != nil {
		return
	}
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusNoContent {
		return
	}
	if err = saveIdentity(c.cfg.DataDir, identity{NodeName: c.cfg.Name, Token: c.pendingToken}); err != nil {
		c.log.Error("could not persist rotated node credential", "error", err)
		return
	}
	c.setAuthToken(c.pendingToken)
	c.pendingToken = ""
	c.log.Info("node credential rotated")
}

func (c *Client) collectHealthChecks(ctx context.Context) {
	ticker := time.NewTicker(time.Minute)
	defer ticker.Stop()
	for {
		if err := c.runHealthChecks(ctx); err != nil && ctx.Err() == nil {
			c.log.Warn("health check cycle failed", "error", err)
		}
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

func (c *Client) runHealthChecks(ctx context.Context) error {
	c.healthCheckMu.Lock()
	defer c.healthCheckMu.Unlock()
	base, err := url.Parse(c.cfg.ServerURL)
	if err != nil {
		return err
	}
	getURL := *base
	getURL.Path = strings.TrimRight(getURL.Path, "/") + "/api/node/healthchecks"
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, getURL.String(), nil)
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+c.authToken())
	setAccessHeaders(req)
	resp, err := c.http.Do(req)
	if err != nil {
		return err
	}
	var payload struct {
		Checks []struct {
			ServiceID string                `json:"service_id"`
			Check     inventory.HealthCheck `json:"check"`
		} `json:"checks"`
	}
	decodeErr := json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&payload)
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK || decodeErr != nil || len(payload.Checks) > 2048 {
		return fmt.Errorf("health check configuration unavailable (%s)", resp.Status)
	}
	results := make([]healthcheck.Result, len(payload.Checks))
	jobs := make(chan int)
	workers := min(8, len(payload.Checks))
	var wg sync.WaitGroup
	for range workers {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := range jobs {
				item := payload.Checks[i]
				results[i] = healthcheck.Run(ctx, item.ServiceID, c.cfg.Name, item.Check, c.cfg.ProcRoot, c.cfg.DockerSocket)
			}
		}()
	}
	for i := range payload.Checks {
		select {
		case jobs <- i:
		case <-ctx.Done():
			close(jobs)
			wg.Wait()
			return ctx.Err()
		}
	}
	close(jobs)
	wg.Wait()
	for start := 0; start < len(results); start += 128 {
		end := min(start+128, len(results))
		body, marshalErr := json.Marshal(struct {
			Results []healthcheck.Result `json:"results"`
		}{results[start:end]})
		if marshalErr != nil {
			return marshalErr
		}
		postURL := *base
		postURL.Path = strings.TrimRight(postURL.Path, "/") + "/api/node/healthchecks/results"
		post, reqErr := http.NewRequestWithContext(ctx, http.MethodPost, postURL.String(), bytes.NewReader(body))
		if reqErr != nil {
			return reqErr
		}
		post.Header.Set("Authorization", "Bearer "+c.authToken())
		post.Header.Set("Content-Type", "application/json")
		setAccessHeaders(post)
		response, postErr := c.http.Do(post)
		if postErr != nil {
			return postErr
		}
		_ = response.Body.Close()
		if response.StatusCode != http.StatusAccepted {
			return fmt.Errorf("health check upload returned %s", response.Status)
		}
	}
	return nil
}

func setAccessHeaders(req *http.Request) {
	if id := os.Getenv("HOMELABDOCK_ACCESS_CLIENT_ID"); id != "" {
		req.Header.Set("CF-Access-Client-Id", id)
	}
	if secret := os.Getenv("HOMELABDOCK_ACCESS_CLIENT_SECRET"); secret != "" {
		req.Header.Set("CF-Access-Client-Secret", secret)
	}
}

func (c *Client) collectDiscoveries(ctx context.Context) {
	ticker := time.NewTicker(time.Minute)
	defer ticker.Stop()
	for {
		if err := c.collectDiscoveriesOnce(ctx); err != nil && ctx.Err() == nil {
			c.log.Warn("runtime discovery cycle failed", "error", err)
		}
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

func (c *Client) collectDiscoveriesOnce(ctx context.Context) error {
	c.discoveryMu.Lock()
	defer c.discoveryMu.Unlock()
	if c.plugins.empty() {
		snapshot := discovery.Snapshot{CollectedAt: time.Now().UTC(), CollectorStatus: "disabled"}
		c.latestDiscovery = snapshot
		return errors.Join(c.uploadDiscoveries(ctx, snapshot), c.flushServiceMetricQueue(ctx))
	}
	collectedAt := time.Now().UTC()
	results := c.plugins.collect(ctx)
	snapshot, nextMetricOffset := combineDiscoveryResultsAtOffset(collectedAt, c.discoveryMetricOffset, results...)
	c.latestDiscovery = snapshot
	var collectErr error
	if snapshot.CollectorStatus == "error" {
		collectErr = errors.New(snapshot.CollectorError)
	}
	serviceMetrics := snapshot.ServiceMetrics
	var queueErr error
	for _, sample := range serviceMetrics {
		if err := c.serviceMetrics.Enqueue(sample); err != nil {
			queueErr = err
			break
		}
	}
	if queueErr == nil {
		c.discoveryMetricOffset = nextMetricOffset
	}
	discoveryErr := c.uploadDiscoveries(ctx, snapshot)
	return errors.Join(collectErr, queueErr, discoveryErr, c.flushServiceMetricQueue(ctx))
}

func (c *Client) flushServiceMetricQueue(ctx context.Context) error {
	err := c.serviceMetrics.FlushBatch(ctx, c.cfg.UploadBatchSize, c.uploadServiceMetrics)
	if err == nil {
		c.reportDroppedQueue(ctx, "service-metrics", c.serviceMetrics.DroppedCount, c.serviceMetrics.AckDropped)
	}
	return err
}

type discoveryResult struct {
	runtime  string
	snapshot discovery.Snapshot
	err      error
}

func combineDiscoveryResults(at time.Time, results ...discoveryResult) discovery.Snapshot {
	snapshot, _ := combineDiscoveryResultsAtOffset(at, 0, results...)
	return snapshot
}

func combineDiscoveryResultsAtOffset(at time.Time, metricOffset int, results ...discoveryResult) (discovery.Snapshot, int) {
	snapshot := discovery.Snapshot{CollectedAt: at, CollectorStatus: "ok", Collectors: make(map[string]string), Services: make([]discovery.Service, 0), Connections: make([]discovery.NetworkConnection, 0)}
	var failures []string
	var serviceMetrics []discovery.ServiceMetric
	servicesTruncated := false
	for _, result := range results {
		if result.runtime != "" {
			status := "ok"
			if result.err != nil {
				status = "error"
			}
			snapshot.Collectors[result.runtime] = status
		}
		if result.err != nil {
			failures = append(failures, truncateError(result.err.Error(), 256))
		}
		for _, service := range result.snapshot.Services {
			if len(snapshot.Services) == 2048 {
				servicesTruncated = true
				break
			}
			service.ObservedAt = at
			snapshot.Services = append(snapshot.Services, service)
		}
		for _, sample := range result.snapshot.ServiceMetrics {
			sample.CollectedAt = at
			serviceMetrics = append(serviceMetrics, sample)
		}
		snapshot.MetricsTruncated = snapshot.MetricsTruncated || result.snapshot.MetricsTruncated
		snapshot.DetailsTruncated = snapshot.DetailsTruncated || result.snapshot.DetailsTruncated
		snapshot.Connections = append(snapshot.Connections, result.snapshot.Connections...)
		snapshot.NetworkTruncated = snapshot.NetworkTruncated || result.snapshot.NetworkTruncated
	}
	serviceIDs := make(map[string]bool, len(snapshot.Services))
	for _, service := range snapshot.Services {
		serviceIDs[service.ID] = true
	}
	filteredMetrics := serviceMetrics[:0]
	for _, sample := range serviceMetrics {
		if serviceIDs[sample.ServiceID] {
			filteredMetrics = append(filteredMetrics, sample)
		} else {
			snapshot.MetricsTruncated = true
		}
	}
	nextMetricOffset := 0
	if len(filteredMetrics) > 128 {
		snapshot.MetricsTruncated = true
		start := (metricOffset%len(filteredMetrics) + len(filteredMetrics)) % len(filteredMetrics)
		for i := range 128 {
			snapshot.ServiceMetrics = append(snapshot.ServiceMetrics, filteredMetrics[(start+i)%len(filteredMetrics)])
		}
		nextMetricOffset = (start + len(snapshot.ServiceMetrics)) % len(filteredMetrics)
	} else {
		snapshot.ServiceMetrics = filteredMetrics
	}
	if servicesTruncated {
		failures = append(failures, "combined runtime discovery capped at 2048 services")
		for runtime := range snapshot.Collectors {
			snapshot.Collectors[runtime] = "error"
		}
	}
	if len(failures) != 0 {
		snapshot.CollectorStatus = "error"
		snapshot.CollectorError = truncateError(strings.Join(failures, "; "), 256)
	}
	return snapshot, nextMetricOffset
}

func truncateError(message string, max int) string {
	if len(message) <= max {
		return message
	}
	return message[:max]
}

func (c *Client) uploadDiscoveries(ctx context.Context, snapshot discovery.Snapshot) error {
	u, err := url.Parse(c.cfg.ServerURL)
	if err != nil {
		return err
	}
	u.Path = strings.TrimRight(u.Path, "/") + "/api/discoveries"
	body, err := json.Marshal(snapshot)
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, u.String(), bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+c.authToken())
	req.Header.Set("Content-Type", "application/json")
	if id := os.Getenv("HOMELABDOCK_ACCESS_CLIENT_ID"); id != "" {
		req.Header.Set("CF-Access-Client-Id", id)
	}
	if secret := os.Getenv("HOMELABDOCK_ACCESS_CLIENT_SECRET"); secret != "" {
		req.Header.Set("CF-Access-Client-Secret", secret)
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusAccepted {
		return fmt.Errorf("discovery upload returned %s", resp.Status)
	}
	return nil
}

func (c *Client) uploadServiceMetrics(ctx context.Context, samples []discovery.ServiceMetric) error {
	u, err := url.Parse(c.cfg.ServerURL)
	if err != nil {
		return err
	}
	u.Path = strings.TrimRight(u.Path, "/") + "/api/node/service-metrics"
	body, err := json.Marshal(discovery.ServiceMetricBatch{Metrics: samples})
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, u.String(), bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+c.authToken())
	req.Header.Set("Content-Type", "application/json")
	setAccessHeaders(req)
	resp, err := c.http.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusAccepted {
		return fmt.Errorf("service metric upload returned %s", resp.Status)
	}
	return nil
}

func (c *Client) collectLogs(ctx context.Context) {
	if len(c.cfg.LogFiles) == 0 && (!c.cfg.PM2Logs || len(c.cfg.PM2Homes) == 0 && c.cfg.PM2Snapshot == "") && (!c.cfg.DockerLogs || c.cfg.DockerSocket == "") && !c.cfg.JournalLogs {
		return
	}
	ticker := time.NewTicker(15 * time.Second)
	defer ticker.Stop()
	for {
		c.collectLogsOnce(ctx)
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

func (c *Client) collectLogsOnce(ctx context.Context) {
	var records []logs.Record
	fileReady, pm2Ready, dockerReady, journalReady := false, false, false, false
	if len(c.cfg.LogFiles) > 0 {
		fileRecords, err := c.fileLogs.Collect()
		if err != nil {
			c.log.Warn("read configured logs failed", "error", err)
		} else {
			records = append(records, fileRecords...)
			fileReady = true
		}
	}
	if c.cfg.PM2Logs && (len(c.cfg.PM2Homes) > 0 || c.cfg.PM2Snapshot != "") {
		pm2Records, err := c.pm2Logs.Collect(ctx)
		if err != nil {
			c.log.Warn("read PM2 logs failed", "error", err)
		}
		records = append(records, pm2Records...)
		pm2Ready = c.pm2Logs.files.pendingState != nil
	}
	if c.cfg.DockerLogs && c.cfg.DockerSocket != "" {
		dockerRecords, err := c.dockerLogs.Collect(ctx)
		if err != nil {
			c.log.Warn("read Docker logs failed", "error", err)
		}
		records = append(records, dockerRecords...)
		dockerReady = c.dockerLogs.pending != nil
	}
	if c.cfg.JournalLogs {
		journalRecords, err := c.journalLogs.Collect(ctx)
		if err != nil {
			c.log.Warn("read systemd journal failed", "error", err)
		}
		records = append(records, journalRecords...)
		journalReady = c.journalLogs.pending != nil
	}
	if err := c.logQueue.Enqueue(records); err != nil {
		c.log.Error("persist offline logs failed", "error", err)
		return
	}
	if fileReady {
		if err := c.fileLogs.Commit(); err != nil {
			c.log.Error("persist file log cursors failed", "error", err)
		}
	}
	if pm2Ready {
		if err := c.pm2Logs.Commit(); err != nil {
			c.log.Error("persist PM2 log cursors failed", "error", err)
		}
	}
	if dockerReady {
		if err := c.dockerLogs.Commit(); err != nil {
			c.log.Error("persist Docker log cursors failed", "error", err)
		}
	}
	if journalReady {
		if err := c.journalLogs.Commit(); err != nil {
			c.log.Error("persist journal cursor failed", "error", err)
		}
	}
	if err := c.logQueue.FlushBatch(ctx, c.cfg.UploadBatchSize, c.uploadLogs); err != nil && ctx.Err() == nil {
		c.log.Warn("log upload failed", "error", err)
	} else if err == nil {
		c.reportDroppedQueue(ctx, "logs", c.logQueue.DroppedCount, c.logQueue.AckDropped)
	}
}

func (c *Client) collectMetrics(ctx context.Context) {
	ticker := time.NewTicker(c.cfg.MetricsInterval)
	defer ticker.Stop()
	for {
		if err := c.collectMetricsOnce(ctx); err != nil && ctx.Err() == nil {
			c.log.Warn("host metrics upload failed", "error", err)
		}
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

func (c *Client) collectMetricsOnce(ctx context.Context) error {
	c.metricsMu.Lock()
	defer c.metricsMu.Unlock()
	sample, err := c.metrics.Collect()
	var collectErr error
	if err != nil {
		collectErr = fmt.Errorf("host metrics unavailable: %w", err)
	} else if err = c.queue.Enqueue(sample); err != nil {
		collectErr = fmt.Errorf("persist host metrics failed: %w", err)
	}
	flushErr := c.flushMetricQueue(ctx)
	return errors.Join(collectErr, flushErr)
}

func (c *Client) flushMetricQueue(ctx context.Context) error {
	err := c.queue.FlushBatch(ctx, c.cfg.UploadBatchSize, c.uploadMetrics)
	if err == nil {
		c.reportDroppedQueue(ctx, "host-metrics", c.queue.DroppedCount, c.queue.AckDropped)
	}
	return err
}

func (c *Client) refreshObservations(ctx context.Context) error {
	return errors.Join(c.collectMetricsOnce(ctx), c.collectDiscoveriesOnce(ctx), c.runHealthChecks(ctx))
}

func (c *Client) uploadMetrics(ctx context.Context, samples []metrics.Snapshot) error {
	u, err := url.Parse(c.cfg.ServerURL)
	if err != nil {
		return err
	}
	u.Path = strings.TrimRight(u.Path, "/") + "/api/node/metrics"
	body, err := json.Marshal(metrics.SnapshotBatch{Metrics: samples})
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, u.String(), bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+c.authToken())
	req.Header.Set("Content-Type", "application/json")
	setAccessHeaders(req)
	resp, err := c.http.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusAccepted {
		return fmt.Errorf("server returned %s", resp.Status)
	}
	return nil
}

func (c *Client) handleStream(ctx context.Context, stream net.Conn) error {
	defer stream.Close()
	_ = stream.SetDeadline(time.Now().Add(10 * time.Second))
	var request [4096]byte
	requestLength := 0
	for {
		var next [1]byte
		if _, err := io.ReadFull(stream, next[:]); err != nil {
			return err
		}
		if next[0] == '\n' {
			break
		}
		if requestLength == len(request) {
			return errors.New("invalid SSH port request")
		}
		request[requestLength] = next[0]
		requestLength++
	}
	line := string(request[:requestLength])
	var terminalRequest protocol.TerminalOpenRequest
	if json.Unmarshal([]byte(line), &terminalRequest) == nil && terminalRequest.Type == "terminal_open" {
		_ = stream.SetDeadline(time.Time{})
		return c.handleTerminalStream(ctx, stream, terminalRequest)
	}
	if line == protocol.CapabilityRefresh {
		if !protocol.HasFeature(c.negotiatedFeatures, protocol.CapabilityRefresh) {
			return json.NewEncoder(stream).Encode(protocol.ControlResponse{Type: "refresh_rejected", Error: "refresh capability was not negotiated"})
		}
		if !c.refreshMu.TryLock() {
			return json.NewEncoder(stream).Encode(protocol.ControlResponse{Type: "refresh_rejected", Error: "a refresh is already running"})
		}
		if err := json.NewEncoder(stream).Encode(protocol.ControlResponse{Type: "refresh_accepted"}); err != nil {
			c.refreshMu.Unlock()
			return err
		}
		c.refreshWG.Add(1)
		go func() {
			defer c.refreshWG.Done()
			defer c.refreshMu.Unlock()
			refreshCtx, cancel := context.WithTimeout(ctx, 5*time.Minute)
			defer cancel()
			if err := c.refreshObservations(refreshCtx); err != nil && ctx.Err() == nil {
				c.log.Warn("requested observation refresh failed", "error", err)
			}
		}()
		return nil
	}

	var actionRequest protocol.ServiceActionRequest
	if json.Unmarshal([]byte(line), &actionRequest) == nil && actionRequest.Type == "service_action" {
		_ = stream.SetDeadline(time.Time{})
		actionCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
		go func() {
			var extra [1]byte
			_, _ = stream.Read(extra[:])
			cancel()
		}()
		actionErr := c.performServiceAction(actionCtx, actionRequest)
		cancel()
		response := protocol.ControlResponse{Type: "service_action_succeeded"}
		if actionErr != nil {
			response.Type = "service_action_failed"
			response.Error = truncateError(actionErr.Error(), 256)
		} else {
			c.scheduleObservationRefresh(ctx)
		}
		return json.NewEncoder(stream).Encode(response)
	}
	port, err := strconv.ParseUint(line, 10, 16)
	if err != nil || port == 0 {
		return errors.New("invalid SSH port request")
	}
	host, configuredPort, err := net.SplitHostPort(c.cfg.SSH)
	if err != nil {
		return err
	}
	allowed, _ := strconv.ParseUint(configuredPort, 10, 16)
	if port != allowed {
		return fmt.Errorf("port %d is outside the configured SSH target", port)
	}
	_ = stream.SetDeadline(time.Time{})
	dst, err := (&net.Dialer{Timeout: 8 * time.Second, KeepAlive: 30 * time.Second}).DialContext(ctx, "tcp", net.JoinHostPort(host, configuredPort))
	if err != nil {
		return fmt.Errorf("connect configured SSH endpoint: %w", err)
	}
	defer dst.Close()
	return bridge(ctx, tunnel.NewFramedConn(stream), dst)
}

func bridge(ctx context.Context, a, b net.Conn) error {
	done := make(chan error, 2)
	copyHalf := func(dst, src net.Conn) {
		_, err := io.Copy(dst, src)
		if c, ok := dst.(interface{ CloseWrite() error }); ok {
			_ = c.CloseWrite()
		}
		done <- err
	}
	go copyHalf(a, b)
	go copyHalf(b, a)
	completed := 0
	for completed < 2 {
		select {
		case <-ctx.Done():
			_ = a.Close()
			_ = b.Close()
			return ctx.Err()
		case err := <-done:
			completed++
			if err != nil {
				_ = a.Close()
				_ = b.Close()
				return err
			}
		}
	}
	return nil
}

func loadIdentity(dir, name string) (identity, error) {
	b, err := os.ReadFile(filepath.Join(dir, "identity.json"))
	if errors.Is(err, os.ErrNotExist) {
		return identity{}, nil
	}
	if err != nil {
		return identity{}, err
	}
	var id identity
	if err = json.Unmarshal(b, &id); err != nil {
		return identity{}, errors.New("invalid local identity file")
	}
	if id.NodeName != name {
		return identity{}, errors.New("local identity belongs to a different node name")
	}
	return id, nil
}
func saveIdentity(dir string, id identity) error {
	if err := os.MkdirAll(dir, 0700); err != nil {
		return err
	}
	b, err := json.Marshal(id)
	if err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, "identity-*")
	if err != nil {
		return err
	}
	name := tmp.Name()
	defer os.Remove(name)
	if err = tmp.Chmod(0600); err == nil {
		_, err = tmp.Write(append(b, '\n'))
	}
	if err == nil {
		err = tmp.Sync()
	}
	if e := tmp.Close(); err == nil {
		err = e
	}
	if err != nil {
		return err
	}
	return os.Rename(name, filepath.Join(dir, "identity.json"))
}
