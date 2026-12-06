package discovery

import (
	"bytes"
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
	"time"
)

const (
	maxCaddyConfigBytes = 4 << 20
	maxCaddyServices    = 100
	maxCaddyRouteDepth  = 64
	maxCaddyDescription = 512
)

var (
	caddyDomainLabel  = regexp.MustCompile(`^[a-z0-9](?:[a-z0-9-]{0,61}[a-z0-9])?$`)
	caddyServiceAlias = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]{0,62}$`)
)

type Caddy struct {
	endpoint string
	client   *http.Client
}

// NewCaddy configures a read-only collector for a Docker Caddy Admin API Unix socket.
func NewCaddy(adminURL string) (*Caddy, error) {
	parsed, err := url.Parse(strings.TrimSpace(adminURL))
	if err != nil {
		return nil, fmt.Errorf("invalid Caddy Admin URL: %w", err)
	}
	if parsed.Scheme != "unix" ||
		parsed.Host != "" ||
		parsed.User != nil ||
		parsed.RawQuery != "" ||
		parsed.ForceQuery ||
		parsed.Fragment != "" ||
		parsed.RawPath != "" ||
		parsed.Opaque != "" ||
		!filepath.IsAbs(parsed.Path) ||
		filepath.Clean(parsed.Path) != parsed.Path ||
		parsed.Path == "/" {
		return nil, errors.New("Caddy Admin URL must be unix:///absolute/socket/path without a host, query, or fragment")
	}
	socketPath := parsed.Path
	transport := &http.Transport{
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			return (&net.Dialer{Timeout: 3 * time.Second}).DialContext(ctx, "unix", socketPath)
		},
	}
	return &Caddy{
		endpoint: "http://localhost:2019/config/",
		client: &http.Client{
			Transport: transport,
			Timeout:   5 * time.Second,
			CheckRedirect: func(*http.Request, []*http.Request) error {
				return http.ErrUseLastResponse
			},
		},
	}, nil
}

// Collect reads the active HTTP server config; it never changes Caddy state.
func (c *Caddy) Collect(ctx context.Context) (Snapshot, error) {
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, c.endpoint, nil)
	if err != nil {
		return Snapshot{}, err
	}
	response, err := c.client.Do(request)
	if err != nil {
		return Snapshot{}, fmt.Errorf("Caddy Admin API unavailable: %w", err)
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		_, _ = io.Copy(io.Discard, io.LimitReader(response.Body, 4096))
		return Snapshot{}, fmt.Errorf("Caddy Admin API returned %s", response.Status)
	}
	data, err := io.ReadAll(io.LimitReader(response.Body, maxCaddyConfigBytes+1))
	if err != nil {
		return Snapshot{}, fmt.Errorf("read Caddy config: %w", err)
	}
	if len(data) > maxCaddyConfigBytes {
		return Snapshot{}, fmt.Errorf("Caddy config exceeds %d MiB", maxCaddyConfigBytes>>20)
	}
	if len(bytes.TrimSpace(data)) == 0 || bytes.TrimSpace(data)[0] != '{' {
		return Snapshot{}, errors.New("Caddy Admin API returned a non-object config")
	}
	var config caddyConfig
	if err := json.Unmarshal(data, &config); err != nil {
		return Snapshot{}, fmt.Errorf("decode Caddy config: %w", err)
	}
	collectedAt := time.Now().UTC()
	services, truncated := caddyRouteServices(config, collectedAt)
	return Snapshot{CollectedAt: collectedAt, Services: services, DetailsTruncated: truncated}, nil
}

type caddyConfig struct {
	Apps struct {
		HTTP struct {
			Servers map[string]caddyServer `json:"servers"`
		} `json:"http"`
	} `json:"apps"`
}

type caddyServer struct {
	Listen []string     `json:"listen"`
	Routes []caddyRoute `json:"routes"`
}

type caddyRoute struct {
	Match  []map[string]json.RawMessage `json:"match"`
	Handle []caddyHandler               `json:"handle"`
	Routes []caddyRoute                 `json:"routes"`
}

type caddyHandler struct {
	Handler          string          `json:"handler"`
	Upstreams        []caddyUpstream `json:"upstreams"`
	DynamicUpstreams json.RawMessage `json:"dynamic_upstreams"`
	Routes           []caddyRoute    `json:"routes"`
}

type caddyUpstream struct {
	Dial string `json:"dial"`
}

func caddyRouteServices(config caddyConfig, observedAt time.Time) ([]Service, bool) {
	serverNames := make([]string, 0, len(config.Apps.HTTP.Servers))
	for name := range config.Apps.HTTP.Servers {
		serverNames = append(serverNames, name)
	}
	sort.Strings(serverNames)

	services := make([]Service, 0)
	seen := make(map[string]struct{})
	truncated := false
	for _, serverName := range serverNames {
		server := config.Apps.HTTP.Servers[serverName]
		ports := caddyListenerPorts(server.Listen)
		var visit func([]caddyRoute, []string, string, int) bool
		visit = func(routes []caddyRoute, inheritedHosts []string, prefix string, depth int) bool {
			if depth > maxCaddyRouteDepth {
				truncated = true
				return true
			}
			for routeIndex, route := range routes {
				routeKey := prefix + "/" + strconv.Itoa(routeIndex)
				hosts := caddyEffectiveHosts(inheritedHosts, caddyRouteHosts(route.Match))
				for handlerIndex, handler := range route.Handle {
					if handler.Handler == "reverse_proxy" && len(hosts) != 0 {
						composeService, description, descriptionTruncated := caddyUpstreamTarget(handler)
						truncated = truncated || descriptionTruncated
						for _, hostname := range hosts {
							identity := strings.Join([]string{serverName, routeKey, strconv.Itoa(handlerIndex), hostname, composeService, description}, "\x00")
							id := stableRuntimeID("caddy", identity)
							if _, exists := seen[id]; exists {
								continue
							}
							if len(services) >= maxCaddyServices {
								truncated = true
								return true
							}
							seen[id] = struct{}{}
							services = append(services, Service{
								ID: id, Name: hostname, Runtime: "caddy", RuntimeID: id,
								State: "configured", Description: description, ComposeService: composeService,
								Ports: append([]int(nil), ports...), ObservedAt: observedAt,
							})
						}
					}
					if len(handler.Routes) != 0 && visit(handler.Routes, hosts, routeKey+"/handle/"+strconv.Itoa(handlerIndex), depth+1) {
						return true
					}
				}
				if len(route.Routes) != 0 && visit(route.Routes, hosts, routeKey+"/routes", depth+1) {
					return true
				}
			}
			return false
		}
		if visit(server.Routes, nil, "routes", 0) {
			return services, true
		}
	}
	return services, truncated
}

func caddyRouteHosts(matches []map[string]json.RawMessage) []string {
	var hosts []string
	for _, match := range matches {
		raw, ok := match["host"]
		if !ok {
			continue
		}
		var candidates []string
		if json.Unmarshal(raw, &candidates) != nil {
			continue
		}
		for _, candidate := range candidates {
			if hostname := normalizeCaddyHostname(candidate); hostname != "" {
				hosts = appendUniqueCaddyHost(hosts, hostname)
			}
		}
	}
	return hosts
}

func caddyEffectiveHosts(inherited, matched []string) []string {
	if len(matched) == 0 {
		return inherited
	}
	if len(inherited) == 0 {
		return matched
	}
	var intersection []string
	for _, parent := range inherited {
		for _, child := range matched {
			switch {
			case parent == child:
				intersection = appendUniqueCaddyHost(intersection, child)
			case caddyWildcardCovers(parent, child):
				intersection = appendUniqueCaddyHost(intersection, child)
			case caddyWildcardCovers(child, parent):
				intersection = appendUniqueCaddyHost(intersection, parent)
			}
		}
	}
	return intersection
}

func caddyWildcardCovers(pattern, hostname string) bool {
	if !strings.HasPrefix(pattern, "*.") || strings.HasPrefix(hostname, "*.") {
		return false
	}
	suffix := pattern[1:]
	if !strings.HasSuffix(hostname, suffix) {
		return false
	}
	prefix := strings.TrimSuffix(hostname, suffix)
	return prefix != "" && !strings.Contains(prefix, ".")
}

func appendUniqueCaddyHost(hosts []string, hostname string) []string {
	for _, existing := range hosts {
		if existing == hostname {
			return hosts
		}
	}
	return append(hosts, hostname)
}

func normalizeCaddyHostname(value string) string {
	hostname := strings.TrimSpace(strings.ToLower(value))
	wildcard := strings.HasPrefix(hostname, "*.")
	if wildcard {
		hostname = hostname[2:]
	}
	hostname = strings.TrimSuffix(hostname, ".")
	if hostname == "" || len(hostname) > 253 || !strings.Contains(hostname, ".") || net.ParseIP(hostname) != nil {
		return ""
	}
	for _, label := range strings.Split(hostname, ".") {
		if len(label) > 63 || !caddyDomainLabel.MatchString(label) {
			return ""
		}
	}
	if wildcard {
		return "*." + hostname
	}
	return hostname
}

func caddyListenerPorts(listeners []string) []int {
	ports := make(map[int]struct{})
	for _, listener := range listeners {
		_, rawPort, err := net.SplitHostPort(listener)
		if err != nil {
			continue
		}
		port, err := strconv.Atoi(rawPort)
		if err == nil && port > 0 && port <= 65535 {
			ports[port] = struct{}{}
		}
	}
	result := make([]int, 0, len(ports))
	for port := range ports {
		result = append(result, port)
	}
	sort.Ints(result)
	return result
}

func caddyUpstreamTarget(handler caddyHandler) (string, string, bool) {
	dynamic := len(bytes.TrimSpace(handler.DynamicUpstreams)) != 0 &&
		!bytes.Equal(bytes.TrimSpace(handler.DynamicUpstreams), []byte("null"))
	if len(handler.Upstreams) == 0 {
		if dynamic {
			return "", "dynamic", false
		}
		return "", "not declared", false
	}
	targets := make([]string, 0, len(handler.Upstreams))
	hosts := make([]string, 0, len(handler.Upstreams))
	allResolved := true
	for _, upstream := range handler.Upstreams {
		target, hostname := normalizeCaddyDial(upstream.Dial)
		if target == "" {
			allResolved = false
			continue
		}
		targets = appendUniqueCaddyHost(targets, target)
		hosts = appendUniqueCaddyHost(hosts, hostname)
	}
	composeService := ""
	if allResolved &&
		len(hosts) == 1 &&
		caddyServiceAlias.MatchString(hosts[0]) &&
		!strings.EqualFold(hosts[0], "localhost") {
		composeService = strings.ToLower(hosts[0])
	}
	description := "unresolved"
	if len(targets) != 0 {
		description = strings.Join(targets, ", ")
	}
	if dynamic {
		description = "dynamic"
		composeService = ""
	}
	if len(description) > maxCaddyDescription {
		return composeService, description[:maxCaddyDescription], true
	}
	return composeService, description, false
}

func normalizeCaddyDial(value string) (string, string) {
	dial := strings.TrimSpace(value)
	if strings.HasPrefix(dial, "unix/") || strings.HasPrefix(dial, "unixgram/") {
		return "unix socket", ""
	}
	host, rawPort, err := net.SplitHostPort(dial)
	if err != nil {
		return "", ""
	}
	port, err := strconv.Atoi(rawPort)
	if err != nil || port < 1 || port > 65535 {
		return "", ""
	}
	host = strings.TrimSpace(strings.ToLower(strings.TrimSuffix(host, ".")))
	if host == "" || strings.ContainsAny(host, "/{}@ \t\r\n") {
		return "", ""
	}
	ipHost := host
	if zone := strings.LastIndexByte(ipHost, '%'); zone >= 0 {
		ipHost = ipHost[:zone]
	}
	if net.ParseIP(ipHost) == nil &&
		!caddyServiceAlias.MatchString(host) &&
		normalizeCaddyHostname(host) == "" {
		return "", ""
	}
	return net.JoinHostPort(host, strconv.Itoa(port)), host
}
