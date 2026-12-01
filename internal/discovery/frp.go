package discovery

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/pelletier/go-toml/v2"
	"go.yaml.in/yaml/v4"
	ini "gopkg.in/ini.v1"
)

const maxFRPConfigSize = 1 << 20

type FRPProxy struct {
	Role          string   `json:"role" toml:"-" yaml:"-"`
	ProxyType     string   `json:"proxy_type,omitempty" toml:"-" yaml:"-"`
	ServerAddress string   `json:"server_address,omitempty" toml:"-" yaml:"-"`
	ServerPort    int      `json:"server_port,omitempty" toml:"-" yaml:"-"`
	LocalAddress  string   `json:"local_address,omitempty" toml:"-" yaml:"-"`
	LocalPort     int      `json:"local_port,omitempty" toml:"-" yaml:"-"`
	RemotePort    int      `json:"remote_port,omitempty" toml:"-" yaml:"-"`
	BindAddress   string   `json:"bind_address,omitempty" toml:"-" yaml:"-"`
	Domains       []string `json:"domains,omitempty" toml:"-" yaml:"-"`
}

type FRP struct{ configPaths []string }

func NewFRP(configPaths []string) *FRP {
	return &FRP{configPaths: append([]string(nil), configPaths...)}
}

type frpFile struct {
	ServerAddress  string         `toml:"serverAddr" json:"serverAddr" yaml:"serverAddr"`
	ServerPort     int            `toml:"serverPort" json:"serverPort" yaml:"serverPort"`
	BindAddress    string         `toml:"bindAddr" json:"bindAddr" yaml:"bindAddr"`
	BindPort       int            `toml:"bindPort" json:"bindPort" yaml:"bindPort"`
	VhostHTTPPort  int            `toml:"vhostHTTPPort" json:"vhostHTTPPort" yaml:"vhostHTTPPort"`
	VhostHTTPSPort int            `toml:"vhostHTTPSPort" json:"vhostHTTPSPort" yaml:"vhostHTTPSPort"`
	Proxies        []frpProxyFile `toml:"proxies" json:"proxies" yaml:"proxies"`
}

type frpProxyFile struct {
	Name          string   `toml:"name" json:"name" yaml:"name"`
	Type          string   `toml:"type" json:"type" yaml:"type"`
	LocalAddress  string   `toml:"localIP" json:"localIP" yaml:"localIP"`
	LocalPort     int      `toml:"localPort" json:"localPort" yaml:"localPort"`
	RemotePort    int      `toml:"remotePort" json:"remotePort" yaml:"remotePort"`
	CustomDomains []string `toml:"customDomains" json:"customDomains" yaml:"customDomains"`
	Subdomain     string   `toml:"subdomain" json:"subdomain" yaml:"subdomain"`
}

func (f *FRP) Collect(ctx context.Context) (Snapshot, error) {
	if len(f.configPaths) == 0 {
		return Snapshot{}, errors.New("FRP discovery requires explicit configuration paths")
	}
	if len(f.configPaths) > 16 {
		return Snapshot{}, errors.New("FRP discovery accepts at most 16 configuration files")
	}
	at := time.Now().UTC()
	services := make([]Service, 0)
	seen := make(map[string]struct{})
	for _, path := range f.configPaths {
		if err := ctx.Err(); err != nil {
			return Snapshot{}, err
		}
		absPath, err := filepath.Abs(path)
		if err != nil {
			return Snapshot{}, err
		}
		info, err := os.Lstat(absPath)
		if err != nil {
			return Snapshot{}, fmt.Errorf("inspect FRP config: %w", err)
		}
		if !info.Mode().IsRegular() || info.Mode()&os.ModeSymlink != 0 || info.Size() > maxFRPConfigSize {
			return Snapshot{}, errors.New("FRP config must be a regular file no larger than 1 MiB")
		}
		file, err := os.Open(absPath)
		if err != nil {
			return Snapshot{}, err
		}
		openedInfo, statErr := file.Stat()
		if statErr != nil || !os.SameFile(info, openedInfo) {
			_ = file.Close()
			return Snapshot{}, errors.New("FRP config changed while opening")
		}
		data, readErr := io.ReadAll(io.LimitReader(file, maxFRPConfigSize+1))
		closeErr := file.Close()
		if readErr != nil {
			return Snapshot{}, readErr
		}
		if closeErr != nil {
			return Snapshot{}, closeErr
		}
		if len(data) > maxFRPConfigSize {
			return Snapshot{}, errors.New("FRP config exceeds 1 MiB")
		}
		var config frpFile
		switch strings.ToLower(filepath.Ext(absPath)) {
		case ".ini":
			config, err = parseFRPINI(data)
		case ".toml":
			err = toml.Unmarshal(data, &config)
		case ".yaml", ".yml":
			err = yaml.Unmarshal(data, &config)
		case ".json":
			err = json.Unmarshal(data, &config)
		default:
			return Snapshot{}, fmt.Errorf("unsupported FRP config format %q (use INI, TOML, YAML, or JSON)", filepath.Ext(absPath))
		}
		if err != nil {
			return Snapshot{}, fmt.Errorf("parse FRP config %q: %w", filepath.Base(absPath), err)
		}
		batch, err := normalizeFRP(config, absPath, at)
		if err != nil {
			return Snapshot{}, fmt.Errorf("FRP config %q: %w", filepath.Base(absPath), err)
		}
		for _, service := range batch {
			if _, exists := seen[service.ID]; exists {
				return Snapshot{}, fmt.Errorf("duplicate FRP candidate %q", service.Name)
			}
			seen[service.ID] = struct{}{}
			services = append(services, service)
		}
		if len(services) > 2048 {
			return Snapshot{}, errors.New("FRP configs exceed 2048 candidates")
		}
	}
	sort.Slice(services, func(i, j int) bool { return services[i].ID < services[j].ID })
	snapshot := Snapshot{CollectedAt: at, CollectorStatus: "ok", Services: services}
	if err := snapshot.Validate(at); err != nil {
		return Snapshot{}, err
	}
	return snapshot, nil
}

func parseFRPINI(data []byte) (frpFile, error) {
	parsed, err := ini.LoadSources(ini.LoadOptions{Insensitive: true}, data)
	if err != nil {
		return frpFile{}, err
	}
	common := parsed.Section("common")
	config := frpFile{
		ServerAddress: common.Key("server_addr").String(),
		BindAddress:   common.Key("bind_addr").String(),
	}
	for key, destination := range map[string]*int{
		"server_port":      &config.ServerPort,
		"bind_port":        &config.BindPort,
		"vhost_http_port":  &config.VhostHTTPPort,
		"vhost_https_port": &config.VhostHTTPSPort,
	} {
		if common.HasKey(key) {
			*destination, err = common.Key(key).Int()
			if err != nil {
				return frpFile{}, fmt.Errorf("common.%s: %w", key, err)
			}
		}
	}
	user := strings.TrimSpace(common.Key("user").String())
	for _, section := range parsed.Sections() {
		name := section.Name()
		if strings.EqualFold(name, ini.DefaultSection) || strings.EqualFold(name, "common") {
			continue
		}
		proxy := frpProxyFile{Name: name, Type: section.Key("type").String(), LocalAddress: section.Key("local_ip").String(), Subdomain: section.Key("subdomain").String()}
		if proxy.Type == "" {
			proxy.Type = "tcp"
		}
		for key, destination := range map[string]*int{"local_port": &proxy.LocalPort, "remote_port": &proxy.RemotePort} {
			if section.HasKey(key) {
				*destination, err = section.Key(key).Int()
				if err != nil {
					return frpFile{}, fmt.Errorf("%s.%s: %w", name, key, err)
				}
			}
		}
		proxy.CustomDomains = strings.FieldsFunc(section.Key("custom_domains").String(), func(r rune) bool { return r == ',' })
		for i := range proxy.CustomDomains {
			proxy.CustomDomains[i] = strings.TrimSpace(proxy.CustomDomains[i])
		}
		if user != "" {
			proxy.Name = user + "." + name
		}
		config.Proxies = append(config.Proxies, proxy)
	}
	return config, nil
}

func normalizeFRP(config frpFile, path string, at time.Time) ([]Service, error) {
	services := make([]Service, 0, len(config.Proxies)+1)
	if len(config.Proxies) > 0 && config.ServerAddress == "" {
		return nil, errors.New("frpc proxies require serverAddr")
	}
	if config.ServerPort < 0 || config.ServerPort > 65535 || config.BindPort < 0 || config.BindPort > 65535 || config.VhostHTTPPort < 0 || config.VhostHTTPPort > 65535 || config.VhostHTTPSPort < 0 || config.VhostHTTPSPort > 65535 {
		return nil, errors.New("FRP server port is outside 0–65535")
	}
	if len(config.Proxies) == 0 && (strings.HasPrefix(filepath.Base(path), "frps.") || config.BindPort != 0 || config.VhostHTTPPort != 0 || config.VhostHTTPSPort != 0) {
		ports := make([]int, 0, 3)
		for _, port := range []int{config.BindPort, config.VhostHTTPPort, config.VhostHTTPSPort} {
			if port > 0 {
				ports = append(ports, port)
			}
		}
		sort.Ints(ports)
		ports = uniquePorts(ports)
		name := "frps (" + filepath.Base(path) + ")"
		if config.BindPort == 0 {
			ports = append(ports, 7000)
			sort.Ints(ports)
			ports = uniquePorts(ports)
		}
		services = append(services, Service{ID: stableRuntimeID("frp", path+"/frps"), Name: name, Runtime: "frp", RuntimeID: "frps", State: "configured", Ports: ports, FRP: &FRPProxy{Role: "server", BindAddress: config.BindAddress}, ObservedAt: at})
	}
	seen := make(map[string]struct{}, len(config.Proxies))
	for _, proxy := range config.Proxies {
		name := strings.TrimSpace(proxy.Name)
		kind := strings.ToLower(strings.TrimSpace(proxy.Type))
		if name == "" || len(name) > 128 || strings.ContainsAny(name, "\x00\r\n") || kind == "" || len(kind) > 32 {
			return nil, errors.New("FRP proxy requires a valid name and type")
		}
		if _, exists := seen[name]; exists {
			return nil, fmt.Errorf("duplicate proxy name %q", name)
		}
		seen[name] = struct{}{}
		if proxy.LocalPort < 0 || proxy.LocalPort > 65535 || proxy.RemotePort < 0 || proxy.RemotePort > 65535 {
			return nil, fmt.Errorf("proxy %q has a port outside 0–65535", name)
		}
		if strings.ContainsAny(config.ServerAddress, "\x00\r\n/@\\") || strings.ContainsAny(proxy.LocalAddress, "\x00\r\n/@\\") {
			return nil, fmt.Errorf("proxy %q has an invalid endpoint address", name)
		}
		domains := append([]string(nil), proxy.CustomDomains...)
		if proxy.Subdomain != "" {
			domains = append(domains, proxy.Subdomain)
		}
		if len(domains) > 32 {
			return nil, fmt.Errorf("proxy %q has too many domains", name)
		}
		for _, domain := range domains {
			if len(domain) > 253 || strings.ContainsAny(domain, "\x00\r\n") {
				return nil, fmt.Errorf("proxy %q has an invalid domain", name)
			}
		}
		identity := path + "/" + name
		frp := &FRPProxy{Role: "client", ProxyType: kind, ServerAddress: config.ServerAddress, ServerPort: config.ServerPort, LocalAddress: proxy.LocalAddress, LocalPort: proxy.LocalPort, RemotePort: proxy.RemotePort, Domains: domains}
		if frp.ServerPort == 0 {
			frp.ServerPort = 7000
		}
		if frp.LocalAddress == "" {
			frp.LocalAddress = "127.0.0.1"
		}
		ports := []int{}
		if proxy.LocalPort > 0 {
			ports = append(ports, proxy.LocalPort)
		}
		services = append(services, Service{ID: stableRuntimeID("frp", identity), Name: name, Runtime: "frp", RuntimeID: name, State: "configured", Ports: ports, FRP: frp, ObservedAt: at})
	}
	return services, nil
}
