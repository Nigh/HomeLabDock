package discovery

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

const dockerAPIVersion = "v1.41"

type Docker struct{ socket string }

func NewDocker(socket string) *Docker { return &Docker{socket: socket} }

type containerSummary struct {
	ID     string            `json:"Id"`
	Names  []string          `json:"Names"`
	Image  string            `json:"Image"`
	State  string            `json:"State"`
	Status string            `json:"Status"`
	Labels map[string]string `json:"Labels"`
	Ports  []struct {
		PrivatePort uint16 `json:"PrivatePort"`
	} `json:"Ports"`
}

func (d *Docker) Collect(ctx context.Context) (Snapshot, error) {
	if d.socket == "" {
		return Snapshot{}, fmt.Errorf("Docker discovery is disabled")
	}
	path, err := filepath.Abs(d.socket)
	if err != nil {
		return Snapshot{}, err
	}
	transport := &http.Transport{DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
		return (&net.Dialer{Timeout: 3 * time.Second}).DialContext(ctx, "unix", path)
	}}
	defer transport.CloseIdleConnections()
	client := &http.Client{Transport: transport, Timeout: 8 * time.Second}
	u := url.URL{Scheme: "http", Host: "docker", Path: "/" + dockerAPIVersion + "/containers/json"}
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
	return Normalize(containers, time.Now().UTC()), nil
}

func Normalize(containers []containerSummary, at time.Time) Snapshot {
	services := make([]Service, 0, len(containers))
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
		for _, port := range container.Ports {
			if port.PrivatePort > 0 {
				ports = append(ports, int(port.PrivatePort))
			}
		}
		sort.Ints(ports)
		ports = uniquePorts(ports)
		services = append(services, Service{ID: StableID(identity), Name: name, Runtime: "docker", RuntimeID: container.ID, State: container.State, Health: health, Image: container.Image, ComposeProject: project, ComposeService: composeService, Ports: ports, ObservedAt: at})
	}
	sort.Slice(services, func(i, j int) bool { return services[i].ID < services[j].ID })
	return Snapshot{CollectedAt: at, CollectorStatus: "ok", Services: services}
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
