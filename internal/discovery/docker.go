package discovery

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

const (
	dockerAPIVersionMin    = "1.40"
	dockerAPIVersionMax    = "1.44"
	maxDockerMetricSamples = 128
	dockerMetricWorkers    = 8
)

type Docker struct {
	socket       string
	statsStart   int
	detailsStart int
}

func NewDocker(socket string) *Docker { return &Docker{socket: socket} }

// NewDockerAPIClient opens a Docker Unix socket and negotiates a shared Engine API version.
func NewDockerAPIClient(ctx context.Context, socket string) (*http.Client, func(), string, error) {
	if socket == "" {
		return nil, nil, "", fmt.Errorf("Docker discovery is disabled")
	}
	path, err := filepath.Abs(socket)
	if err != nil {
		return nil, nil, "", err
	}
	transport := &http.Transport{DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
		return (&net.Dialer{Timeout: 3 * time.Second}).DialContext(ctx, "unix", path)
	}}
	client := &http.Client{Transport: transport, Timeout: 8 * time.Second}
	version, err := negotiateDockerAPIVersion(ctx, client)
	if err != nil {
		transport.CloseIdleConnections()
		return nil, nil, "", err
	}
	return client, transport.CloseIdleConnections, version, nil
}

func (d *Docker) apiClient(ctx context.Context) (*http.Client, func(), string, error) {
	return NewDockerAPIClient(ctx, d.socket)
}

func negotiateDockerAPIVersion(ctx context.Context, client *http.Client) (string, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://docker/version", nil)
	if err != nil {
		return "", err
	}
	resp, err := client.Do(req)
	if err != nil {
		return "", fmt.Errorf("Docker Engine version unavailable: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
		return "", fmt.Errorf("Docker Engine version returned %s", resp.Status)
	}
	var daemon struct {
		APIVersion string `json:"ApiVersion"`
		MinVersion string `json:"MinAPIVersion"`
	}
	if err = json.NewDecoder(io.LimitReader(resp.Body, 64<<10)).Decode(&daemon); err != nil {
		return "", fmt.Errorf("decode Docker Engine version: %w", err)
	}
	serverMax, err := parseDockerAPIVersion(daemon.APIVersion)
	if err != nil {
		return "", fmt.Errorf("invalid Docker Engine API version: %w", err)
	}
	serverMin := 12
	if daemon.MinVersion != "" {
		serverMin, err = parseDockerAPIVersion(daemon.MinVersion)
		if err != nil {
			return "", fmt.Errorf("invalid Docker Engine minimum API version: %w", err)
		}
	}
	clientMin, _ := parseDockerAPIVersion(dockerAPIVersionMin)
	clientMax, _ := parseDockerAPIVersion(dockerAPIVersionMax)
	selected := min(serverMax, clientMax)
	if selected < max(serverMin, clientMin) {
		return "", fmt.Errorf("Docker Engine API range 1.%02d–1.%02d is unsupported", serverMin, serverMax)
	}
	return fmt.Sprintf("v1.%02d", selected), nil
}

func parseDockerAPIVersion(value string) (int, error) {
	parts := strings.Split(value, ".")
	if len(parts) != 2 || parts[0] != "1" {
		return 0, errors.New("expected major.minor version")
	}
	minor, err := strconv.Atoi(parts[1])
	if err != nil || minor < 0 || minor > 99 {
		return 0, errors.New("invalid minor version")
	}
	return minor, nil
}

type containerSummary struct {
	ID     string            `json:"Id"`
	Names  []string          `json:"Names"`
	Image  string            `json:"Image"`
	State  string            `json:"State"`
	Status string            `json:"Status"`
	Labels map[string]string `json:"Labels"`
	Ports  []containerPort   `json:"Ports"`
}

type containerPort struct {
	PrivatePort uint16 `json:"PrivatePort"`
	PublicPort  uint16 `json:"PublicPort"`
	Type        string `json:"Type"`
}

type dockerServiceDetails struct {
	startedAt    *time.Time
	restartCount *uint64
	exitCode     *int
}

type dockerInspect struct {
	RestartCount *int `json:"RestartCount"`
	State        struct {
		StartedAt  string `json:"StartedAt"`
		FinishedAt string `json:"FinishedAt"`
		ExitCode   *int   `json:"ExitCode"`
	} `json:"State"`
}

func (d *Docker) Collect(ctx context.Context) (Snapshot, error) {
	client, closeClient, apiVersion, err := d.apiClient(ctx)
	if err != nil {
		return Snapshot{}, err
	}
	defer closeClient()
	u := url.URL{Scheme: "http", Host: "docker", Path: "/" + apiVersion + "/containers/json"}
	q := u.Query()
	q.Set("all", "1")
	u.RawQuery = q.Encode()
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, u.String(), nil)
	if err != nil {
		return Snapshot{}, err
	}
	response, err := client.Do(request)
	if err != nil {
		return Snapshot{}, fmt.Errorf("Docker Engine API unavailable: %w", err)
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		_, _ = io.Copy(io.Discard, io.LimitReader(response.Body, 4096))
		return Snapshot{}, fmt.Errorf("Docker Engine API returned %s", response.Status)
	}
	data, err := io.ReadAll(io.LimitReader(response.Body, 4<<20+1))
	if err != nil {
		return Snapshot{}, err
	}
	if len(data) > 4<<20 {
		return Snapshot{}, fmt.Errorf("Docker response exceeds 4 MiB")
	}
	var containers []containerSummary
	if err = json.Unmarshal(data, &containers); err != nil {
		return Snapshot{}, fmt.Errorf("decode Docker container list: %w", err)
	}
	if len(containers) > 2048 {
		return Snapshot{}, fmt.Errorf("Docker host has more than 2048 containers")
	}
	snapshot := Normalize(containers, time.Now().UTC())
	statsCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
	var metrics []ServiceMetric
	var details map[string]dockerServiceDetails
	var truncated, detailsTruncated bool
	var metricErr, detailsErr error
	var wg sync.WaitGroup
	wg.Add(2)
	go func() {
		defer wg.Done()
		metrics, truncated, metricErr = d.collectServiceMetrics(statsCtx, client, apiVersion, containers, snapshot.Services, snapshot.CollectedAt)
	}()
	go func() {
		defer wg.Done()
		details, detailsTruncated, detailsErr = d.collectServiceDetails(statsCtx, client, apiVersion, containers, snapshot.CollectedAt)
	}()
	wg.Wait()
	cancel()
	snapshot.ServiceMetrics = metrics
	snapshot.MetricsTruncated = truncated
	snapshot.DetailsTruncated = detailsTruncated
	for i := range snapshot.Services {
		if detail, ok := details[snapshot.Services[i].RuntimeID]; ok {
			snapshot.Services[i].StartedAt = detail.startedAt
			snapshot.Services[i].RestartCount = detail.restartCount
			if snapshot.Services[i].State == "exited" || snapshot.Services[i].State == "dead" {
				snapshot.Services[i].ExitCode = detail.exitCode
			}
		}
	}
	var metadataErr error
	if snapshot.CollectorError != "" {
		metadataErr = errors.New(snapshot.CollectorError)
	}
	return snapshot, errors.Join(metadataErr, metricErr, detailsErr)
}

// ComposeHealth returns the aggregate Docker health state for one Compose project/service pair.
func (d *Docker) ComposeHealth(ctx context.Context, project, service string) (string, error) {
	if !dockerLabelValue.MatchString(project) || !dockerLabelValue.MatchString(service) {
		return "unknown", fmt.Errorf("invalid Docker Compose health selector")
	}
	client, closeClient, apiVersion, err := d.apiClient(ctx)
	if err != nil {
		return "unknown", err
	}
	defer closeClient()
	u := url.URL{Scheme: "http", Host: "docker", Path: "/" + apiVersion + "/containers/json"}
	filters, _ := json.Marshal(map[string][]string{"label": {
		"com.docker.compose.project=" + project,
		"com.docker.compose.service=" + service,
	}})
	query := u.Query()
	query.Set("all", "1")
	query.Set("filters", string(filters))
	u.RawQuery = query.Encode()
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, u.String(), nil)
	if err != nil {
		return "unknown", err
	}
	response, err := client.Do(request)
	if err != nil {
		return "unknown", err
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		_, _ = io.Copy(io.Discard, io.LimitReader(response.Body, 4096))
		return "unknown", fmt.Errorf("Docker Engine returned %s", response.Status)
	}
	data, err := io.ReadAll(io.LimitReader(response.Body, 4<<20+1))
	if err != nil || len(data) > 4<<20 {
		return "unknown", fmt.Errorf("Docker container list unavailable")
	}
	var containers []containerSummary
	if err = json.Unmarshal(data, &containers); err != nil || len(containers) > 2048 {
		return "unknown", fmt.Errorf("Docker container list unavailable")
	}
	if len(containers) == 0 {
		return "down", nil
	}
	unknown := false
	for _, container := range containers {
		if container.State != "running" {
			return "down", nil
		}
		state, checkErr := readDockerHealth(ctx, client, apiVersion, container.ID)
		if checkErr != nil {
			unknown = true
			continue
		}
		switch state {
		case "healthy":
		case "unhealthy":
			return "down", nil
		default:
			unknown = true
		}
	}
	if unknown {
		return "unknown", nil
	}
	return "healthy", nil
}

var dockerLabelValue = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.-]{0,127}$`)

func readDockerHealth(ctx context.Context, client *http.Client, apiVersion, id string) (string, error) {
	u := url.URL{Scheme: "http", Host: "docker", Path: "/" + apiVersion + "/containers/" + url.PathEscape(id) + "/json"}
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, u.String(), nil)
	if err != nil {
		return "", err
	}
	response, err := client.Do(request)
	if err != nil {
		return "", err
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		_, _ = io.Copy(io.Discard, io.LimitReader(response.Body, 4096))
		return "", fmt.Errorf("Docker Engine returned %s", response.Status)
	}
	var inspection struct {
		State struct {
			Health *struct {
				Status string `json:"Status"`
			} `json:"Health"`
		} `json:"State"`
	}
	if err = json.NewDecoder(io.LimitReader(response.Body, 1<<20)).Decode(&inspection); err != nil {
		return "", err
	}
	if inspection.State.Health == nil {
		return "", nil
	}
	return inspection.State.Health.Status, nil
}

type dockerStats struct {
	CPUStats struct {
		CPUUsage struct {
			TotalUsage uint64   `json:"total_usage"`
			PerCPU     []uint64 `json:"percpu_usage"`
		} `json:"cpu_usage"`
		SystemUsage uint64 `json:"system_cpu_usage"`
		OnlineCPUs  uint32 `json:"online_cpus"`
	} `json:"cpu_stats"`
	PreCPUStats struct {
		CPUUsage struct {
			TotalUsage uint64 `json:"total_usage"`
		} `json:"cpu_usage"`
		SystemUsage uint64 `json:"system_cpu_usage"`
	} `json:"precpu_stats"`
	MemoryStats struct {
		Usage uint64            `json:"usage"`
		Limit uint64            `json:"limit"`
		Stats map[string]uint64 `json:"stats"`
	} `json:"memory_stats"`
}

func (d *Docker) collectServiceDetails(ctx context.Context, client *http.Client, apiVersion string, containers []containerSummary, at time.Time) (map[string]dockerServiceDetails, bool, error) {
	ordered := append([]containerSummary(nil), containers...)
	sort.Slice(ordered, func(i, j int) bool { return ordered[i].ID < ordered[j].ID })
	if len(ordered) == 0 {
		return nil, false, nil
	}
	start := d.detailsStart % len(ordered)
	count := min(len(ordered), maxDockerMetricSamples)
	d.detailsStart = (start + count) % len(ordered)
	selected := make([]containerSummary, count)
	for i := range selected {
		selected[i] = ordered[(start+i)%len(ordered)]
	}
	type result struct {
		id      string
		details dockerServiceDetails
		err     error
	}
	jobs := make(chan containerSummary)
	results := make(chan result, len(selected))
	workers := min(dockerMetricWorkers, len(selected))
	var wg sync.WaitGroup
	for range workers {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for container := range jobs {
				detail, err := readDockerServiceDetails(ctx, client, apiVersion, container.ID, at)
				results <- result{id: container.ID, details: detail, err: err}
			}
		}()
	}
feedJobs:
	for _, container := range selected {
		select {
		case jobs <- container:
		case <-ctx.Done():
			break feedJobs
		}
	}
	close(jobs)
	wg.Wait()
	close(results)
	details := make(map[string]dockerServiceDetails, len(selected))
	failed := 0
	for result := range results {
		if result.err != nil {
			failed++
			continue
		}
		details[result.id] = result.details
	}
	truncated := len(ordered) > maxDockerMetricSamples
	if ctx.Err() != nil {
		return details, truncated, ctx.Err()
	}
	if failed > 0 {
		return details, truncated, fmt.Errorf("Docker metadata unavailable for %d containers", failed)
	}
	return details, truncated, nil
}

func readDockerServiceDetails(ctx context.Context, client *http.Client, apiVersion, containerID string, at time.Time) (dockerServiceDetails, error) {
	u := url.URL{Scheme: "http", Host: "docker", Path: "/" + apiVersion + "/containers/" + url.PathEscape(containerID) + "/json"}
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, u.String(), nil)
	if err != nil {
		return dockerServiceDetails{}, err
	}
	response, err := client.Do(request)
	if err != nil {
		return dockerServiceDetails{}, err
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		_, _ = io.Copy(io.Discard, io.LimitReader(response.Body, 4096))
		return dockerServiceDetails{}, fmt.Errorf("Docker inspect returned %s", response.Status)
	}
	data, err := io.ReadAll(io.LimitReader(response.Body, 1<<20+1))
	if err != nil {
		return dockerServiceDetails{}, err
	}
	if len(data) > 1<<20 {
		return dockerServiceDetails{}, errors.New("Docker inspect response exceeds 1 MiB")
	}
	var inspect dockerInspect
	if err = json.Unmarshal(data, &inspect); err != nil {
		return dockerServiceDetails{}, fmt.Errorf("decode Docker inspect: %w", err)
	}
	detail := dockerServiceDetails{}
	if inspect.RestartCount != nil && *inspect.RestartCount >= 0 {
		restarts := uint64(*inspect.RestartCount)
		detail.restartCount = &restarts
	}
	if started, parseErr := time.Parse(time.RFC3339Nano, inspect.State.StartedAt); parseErr == nil && !started.IsZero() && !started.After(at.Add(time.Minute)) {
		started = started.UTC()
		detail.startedAt = &started
	}
	if finished, parseErr := time.Parse(time.RFC3339Nano, inspect.State.FinishedAt); parseErr == nil && !finished.IsZero() && !finished.After(at.Add(time.Minute)) && inspect.State.ExitCode != nil && *inspect.State.ExitCode >= 0 && *inspect.State.ExitCode <= 255 {
		exitCode := *inspect.State.ExitCode
		detail.exitCode = &exitCode
	}
	return detail, nil
}

func (d *Docker) collectServiceMetrics(ctx context.Context, client *http.Client, apiVersion string, containers []containerSummary, services []Service, at time.Time) ([]ServiceMetric, bool, error) {
	byContainer := make(map[string]string, len(services))
	for _, service := range services {
		if service.State == "running" {
			byContainer[service.RuntimeID] = service.ID
		}
	}
	running := make([]containerSummary, 0, len(byContainer))
	for _, container := range containers {
		if byContainer[container.ID] != "" {
			running = append(running, container)
		}
	}
	sort.Slice(running, func(i, j int) bool { return running[i].ID < running[j].ID })
	if len(running) == 0 {
		return nil, false, nil
	}
	selected, truncated := d.nextStatsBatch(running)
	type result struct {
		metric ServiceMetric
		err    error
	}
	jobs := make(chan containerSummary)
	results := make(chan result, len(selected))
	workers := min(dockerMetricWorkers, len(selected))
	var wg sync.WaitGroup
	for range workers {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for container := range jobs {
				metric, err := readDockerServiceMetric(ctx, client, apiVersion, container.ID, byContainer[container.ID], at)
				results <- result{metric, err}
			}
		}()
	}
	for _, container := range selected {
		select {
		case jobs <- container:
		case <-ctx.Done():
			break
		}
	}
	close(jobs)
	wg.Wait()
	close(results)
	metrics := make([]ServiceMetric, 0, len(selected))
	failed := 0
	for result := range results {
		if result.err != nil {
			failed++
			continue
		}
		metrics = append(metrics, result.metric)
	}
	if ctx.Err() != nil {
		return metrics, truncated, ctx.Err()
	}
	if failed > 0 {
		return metrics, truncated, fmt.Errorf("Docker stats unavailable for %d containers", failed)
	}
	return metrics, truncated, nil
}

func (d *Docker) nextStatsBatch(running []containerSummary) ([]containerSummary, bool) {
	if len(running) == 0 {
		return nil, false
	}
	start := d.statsStart % len(running)
	count := min(len(running), maxDockerMetricSamples)
	d.statsStart = (start + count) % len(running)
	selected := make([]containerSummary, count)
	for i := range selected {
		selected[i] = running[(start+i)%len(running)]
	}
	return selected, len(running) > maxDockerMetricSamples
}

func readDockerServiceMetric(ctx context.Context, client *http.Client, apiVersion, containerID, serviceID string, at time.Time) (ServiceMetric, error) {
	u := url.URL{Scheme: "http", Host: "docker", Path: "/" + apiVersion + "/containers/" + url.PathEscape(containerID) + "/stats"}
	u.RawQuery = "stream=false"
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, u.String(), nil)
	if err != nil {
		return ServiceMetric{}, err
	}
	response, err := client.Do(request)
	if err != nil {
		return ServiceMetric{}, err
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		_, _ = io.Copy(io.Discard, io.LimitReader(response.Body, 4096))
		return ServiceMetric{}, fmt.Errorf("Docker stats returned %s", response.Status)
	}
	data, err := io.ReadAll(io.LimitReader(response.Body, (1<<20)+1))
	if err != nil || len(data) > 1<<20 {
		return ServiceMetric{}, errors.New("Docker stats response exceeds 1 MiB")
	}
	var stats dockerStats
	if err = json.Unmarshal(data, &stats); err != nil {
		return ServiceMetric{}, fmt.Errorf("decode Docker stats: %w", err)
	}
	metric := ServiceMetric{ServiceID: serviceID, CollectedAt: at, MemoryUsedBytes: stats.MemoryStats.Usage, MemoryLimitBytes: stats.MemoryStats.Limit}
	cache := stats.MemoryStats.Stats["total_inactive_file"]
	if cache == 0 {
		cache = stats.MemoryStats.Stats["inactive_file"]
	}
	if cache < metric.MemoryUsedBytes {
		metric.MemoryUsedBytes -= cache
	} else if cache > 0 {
		metric.MemoryUsedBytes = 0
	}
	previous := stats.PreCPUStats.CPUUsage.TotalUsage
	previousSystem := stats.PreCPUStats.SystemUsage
	current := stats.CPUStats.CPUUsage.TotalUsage
	currentSystem := stats.CPUStats.SystemUsage
	if current > previous && currentSystem > previousSystem {
		cpus := stats.CPUStats.OnlineCPUs
		if cpus == 0 {
			cpus = uint32(len(stats.CPUStats.CPUUsage.PerCPU))
		}
		if cpus > 0 {
			percent := float64(current-previous) / float64(currentSystem-previousSystem) * float64(cpus) * 100
			metric.CPUPercent = &percent
		}
	}
	return metric, nil
}

func Normalize(containers []containerSummary, at time.Time) Snapshot {
	services := make([]Service, 0, len(containers))
	snapshot := Snapshot{CollectedAt: at, CollectorStatus: "ok"}
	for _, container := range containers {
		labels := container.Labels
		project := labels["com.docker.compose.project"]
		composeService := labels["com.docker.compose.service"]
		replica := labels["com.docker.compose.container-number"]
		identity := labels["com.homelabdock.service-id"]
		name := ""
		if len(container.Names) > 0 {
			name = strings.TrimPrefix(container.Names[0], "/")
		}
		if identity != "" {
			identity = "custom/" + identity + "/" + replica
		} else if project != "" && composeService != "" {
			identity = "compose/" + project + "/" + composeService + "/" + replica
		} else {
			identity = "docker/" + name
		}
		if name == "" {
			name = composeService
		}
		if name == "" {
			name = container.ID
		}
		health := ""
		for _, state := range []string{"healthy", "unhealthy", "starting"} {
			if strings.Contains(strings.ToLower(container.Status), "("+state+")") {
				health = state
				break
			}
		}
		ports := make([]int, 0, len(container.Ports))
		var published []int
		for _, port := range container.Ports {
			if port.PrivatePort > 0 {
				ports = append(ports, int(port.PrivatePort))
			}
			if port.PublicPort > 0 && port.Type == "tcp" {
				published = append(published, int(port.PublicPort))
			}
		}
		sort.Ints(ports)
		ports = uniquePorts(ports)
		sort.Ints(published)
		published = uniquePorts(published)
		domains, truncated := dockerProxyDomains(labels)
		if truncated || len(ports) > maxServicePorts || len(published) > maxServicePorts {
			snapshot.CollectorStatus = "error"
			snapshot.CollectorError = "Docker port or proxy label discovery capped"
			ports = ports[:min(len(ports), maxServicePorts)]
			published = published[:min(len(published), maxServicePorts)]
		}
		services = append(services, Service{
			ID: StableID(identity), Name: name, Runtime: "docker", RuntimeID: container.ID,
			State: container.State, Health: health, Image: container.Image, ObservedAt: at,
			ComposeProject: project, ComposeService: composeService,
			Ports: ports, PublishedPorts: published, ProxyDomains: domains,
		})
	}
	sort.Slice(services, func(i, j int) bool { return services[i].ID < services[j].ID })
	snapshot.Services = services
	return snapshot
}

func uniquePorts(ports []int) []int {
	if len(ports) < 2 {
		return ports
	}
	out := ports[:1]
	for _, port := range ports[1:] {
		if port != out[len(out)-1] {
			out = append(out, port)
		}
	}
	return out
}
