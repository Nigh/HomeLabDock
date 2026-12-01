package inventory

import (
	"errors"
	"fmt"
	"io"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"syscall"

	"go.yaml.in/yaml/v4"
)

type Host struct {
	ID           string   `json:"id" yaml:"id"`
	Name         string   `json:"name" yaml:"name"`
	Hostname     string   `json:"hostname,omitempty" yaml:"hostname,omitempty"`
	Description  string   `json:"description,omitempty" yaml:"description,omitempty"`
	Location     string   `json:"location,omitempty" yaml:"location,omitempty"`
	OS           string   `json:"os,omitempty" yaml:"os,omitempty"`
	Architecture string   `json:"architecture,omitempty" yaml:"architecture,omitempty"`
	Addresses    []string `json:"addresses,omitempty" yaml:"addresses,omitempty"`
	Tags         []string `json:"tags,omitempty" yaml:"tags,omitempty"`
	SSHUser      string   `json:"ssh_user,omitempty" yaml:"ssh_user,omitempty"`
	AccessRoutes []string `json:"access_routes,omitempty" yaml:"access_routes,omitempty"`
	Notes        string   `json:"notes,omitempty" yaml:"notes,omitempty"`
	Maintenance  bool     `json:"maintenance,omitempty" yaml:"maintenance,omitempty"`
}

type Service struct {
	ID          string       `json:"id" yaml:"id"`
	Name        string       `json:"name" yaml:"name"`
	HostID      string       `json:"host_id,omitempty" yaml:"host_id,omitempty"`
	External    bool         `json:"external,omitempty" yaml:"external,omitempty"`
	Type        string       `json:"type" yaml:"type"`
	Runtime     string       `json:"runtime,omitempty" yaml:"runtime,omitempty"`
	RuntimeID   string       `json:"runtime_id,omitempty" yaml:"runtime_id,omitempty"`
	Description string       `json:"description,omitempty" yaml:"description,omitempty"`
	Purpose     string       `json:"purpose,omitempty" yaml:"purpose,omitempty"`
	ConfigFiles []string     `json:"config_files,omitempty" yaml:"config_files,omitempty"`
	Endpoints   []string     `json:"endpoints,omitempty" yaml:"endpoints,omitempty"`
	Ports       []int        `json:"ports,omitempty" yaml:"ports,omitempty"`
	Tags        []string     `json:"tags,omitempty" yaml:"tags,omitempty"`
	Criticality string       `json:"criticality,omitempty" yaml:"criticality,omitempty"`
	Maintenance bool         `json:"maintenance,omitempty" yaml:"maintenance,omitempty"`
	DependsOn   []string     `json:"depends_on,omitempty" yaml:"depends_on,omitempty"`
	HealthCheck *HealthCheck `json:"health_check,omitempty" yaml:"health_check,omitempty"`
}

type HealthCheck struct {
	Type         string   `json:"type" yaml:"type"`
	Target       string   `json:"target" yaml:"target"`
	Command      []string `json:"command,omitempty" yaml:"command,omitempty"`
	ProbeHostID  string   `json:"probe_host_id,omitempty" yaml:"probe_host_id,omitempty"`
	ProbeHostIDs []string `json:"probe_host_ids,omitempty" yaml:"probe_host_ids,omitempty"`
	Timeout      int      `json:"timeout_seconds,omitempty" yaml:"timeout_seconds,omitempty"`
}

func (s Service) HealthProbeHostIDs() []string {
	if s.HealthCheck != nil {
		if len(s.HealthCheck.ProbeHostIDs) != 0 {
			return s.HealthCheck.ProbeHostIDs
		}
		if s.HealthCheck.ProbeHostID != "" {
			return []string{s.HealthCheck.ProbeHostID}
		}
	}
	if s.HostID != "" {
		return []string{s.HostID}
	}
	return nil
}

func (s Service) HealthCheckedFrom(hostID string) bool {
	for _, probeHostID := range s.HealthProbeHostIDs() {
		if probeHostID == hostID {
			return true
		}
	}
	return false
}

type Connection struct {
	ID                      string       `json:"id" yaml:"id"`
	Source                  string       `json:"source" yaml:"source"`
	Destination             string       `json:"destination" yaml:"destination"`
	Direction               string       `json:"direction,omitempty" yaml:"direction,omitempty"`
	Type                    string       `json:"type" yaml:"type"`
	Protocol                string       `json:"protocol,omitempty" yaml:"protocol,omitempty"`
	SourcePort              int          `json:"source_port,omitempty" yaml:"source_port,omitempty"`
	DestPort                int          `json:"destination_port,omitempty" yaml:"destination_port,omitempty"`
	LogicalDependency       bool         `json:"logical_dependency,omitempty" yaml:"logical_dependency,omitempty"`
	UnderlyingTransport     string       `json:"underlying_transport,omitempty" yaml:"underlying_transport,omitempty"`
	IntermediaryConnections []string     `json:"intermediary_connections,omitempty" yaml:"intermediary_connections,omitempty"`
	HealthCheck             *HealthCheck `json:"health_check,omitempty" yaml:"health_check,omitempty"`
	Description             string       `json:"description,omitempty" yaml:"description,omitempty"`
	Criticality             string       `json:"criticality,omitempty" yaml:"criticality,omitempty"`
	Maintenance             bool         `json:"maintenance,omitempty" yaml:"maintenance,omitempty"`
}

func (c Connection) HealthProbeHostIDs(inv Inventory) []string {
	if c.HealthCheck != nil {
		if len(c.HealthCheck.ProbeHostIDs) != 0 {
			return c.HealthCheck.ProbeHostIDs
		}
		if c.HealthCheck.ProbeHostID != "" {
			return []string{c.HealthCheck.ProbeHostID}
		}
	}
	for _, host := range inv.Hosts {
		if host.ID == c.Source {
			return []string{host.ID}
		}
	}
	for _, service := range inv.Services {
		if service.ID == c.Source && !service.External && service.HostID != "" {
			return []string{service.HostID}
		}
	}
	return nil
}

func (c Connection) HealthCheckedFrom(inv Inventory, hostID string) bool {
	for _, id := range c.HealthProbeHostIDs(inv) {
		if id == hostID {
			return true
		}
	}
	return false
}

type Inventory struct {
	SchemaVersion int          `json:"schema_version"`
	Hosts         []Host       `json:"hosts"`
	Services      []Service    `json:"services"`
	Connections   []Connection `json:"connections"`
}

type View struct {
	Inventory Inventory         `json:"inventory"`
	Files     map[string]string `json:"files"`
}

type Workspace struct {
	root string
	mu   sync.Mutex
}

var safeID = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,127}$`)
var safeProcessName = regexp.MustCompile(`^[A-Za-z0-9_.+-]{1,15}$`)
var safeICMPTarget = regexp.MustCompile(`(?i)^(?:[a-z0-9](?:[a-z0-9-]{0,61}[a-z0-9])?)(?:\.(?:[a-z0-9](?:[a-z0-9-]{0,61}[a-z0-9])?))*\.?$`)

func ValidCustomHealthCommand(command []string) bool {
	if len(command) == 0 || len(command) > 32 || command[0] == "" || len(command[0]) > 255 {
		return false
	}
	total := 0
	for _, arg := range command {
		if arg == "" || strings.ContainsRune(arg, '\x00') {
			return false
		}
		total += len(arg)
	}
	return total <= 4096
}

func ValidICMPTarget(target string) bool {
	return net.ParseIP(target) != nil || len(target) <= 253 && safeICMPTarget.MatchString(target)
}

var safeDockerComposeTarget = regexp.MustCompile(`^compose:[A-Za-z0-9][A-Za-z0-9_.-]{0,127}/[A-Za-z0-9][A-Za-z0-9_.-]{0,127}$`)

var defaults = map[string]string{
	"hosts.yaml":       "schema_version: 1\nhosts: []\n",
	"services.yaml":    "schema_version: 1\nservices: []\n",
	"connections.yaml": "schema_version: 1\nconnections: []\n",
}

const defaultAgents = `# HomeLabDock infrastructure workspace

## Layout
- ` + "`inventory/`" + `: declared hosts, services, and connections. These files are the source of truth for intended state.
- ` + "`hosts/`" + `: native per-host configuration and deployment files.
- ` + "`access/`" + `: SSH aliases, known host keys, route preferences, and recovery instructions.
- ` + "`operations/active/`" + `: unresolved issues and temporary workarounds only.
- ` + "`operations/runbooks/`" + ` and ` + "`operations/decisions/`" + `: reusable procedures and durable architecture decisions.
- ` + "`snapshots/`" + `: compact daily last-known state exports; ` + "`runtime/status/`" + ` and ` + "`runtime/audit/`" + `: current generated JSON status and recent audit events, not committed.
- ` + "`secrets/`" + `: commit only SOPS-encrypted data. Keep age identities outside this repository.

## Operating guidance
- Declared inventory describes intent. Runtime status and discovery are observations; never overwrite declarations from incomplete observations.
- Inspect current status and affected dependencies before changing a host or service. Verify changes with the actual service and access route.
- Use SSH aliases from ` + "`access/ssh-config`" + ` when available. Record preferred and fallback routes in ` + "`access/recovery.md`" + `.
- Live status is under ` + "`runtime/status/`" + ` when the Server is available. Historical log queries use the Server UI or ` + "`labctl logs`" + `.
- Recent machine-readable audit events are under ` + "`runtime/audit/events.json`" + `; the Server database retains the bounded audit history.
- Preserve native Compose, PM2, systemd, FRP, proxy, and shell configuration formats. Keep credentials out of plaintext Git files.
- Make reversible changes, update inventory and persistent configuration, then verify the result. Record unresolved issues and temporary workarounds in ` + "`operations/active/`" + `; delete obsolete records after resolution.
- Add a machine-readable ` + "`Affected: host-id, service-id`" + ` line to host- or service-specific issues, runbooks, and decisions, using stable IDs from ` + "`inventory/`" + `. Host and service details link to these records.
- Keep reusable knowledge in runbooks or decisions. Do not duplicate logs, routine shell history, or information already in config files and Git history.
- Run manual Git sequences with ` + "`flock .homelabdock.lock git ...`" + ` while automatic sync is enabled. Synchronize related changes with meaningful commits. Inspect conflicts before resolving; never force-push or discard remote work.
- When HomeLabDock Server is unavailable, use the repository clone, snapshots, and separately documented direct/LAN/FRP routes. Do not assume every host remains reachable.
- Restore encrypted credentials only with the independently backed-up age identity. Back up that identity separately from Git.
`

func New(root string) (*Workspace, error) {
	w := &Workspace{root: root}
	for _, dir := range []string{"inventory", "hosts", "access", "operations/active", "operations/runbooks", "operations/decisions", "snapshots", "secrets", "scripts", "runtime/status", "runtime/logs", "runtime/metrics", "runtime/audit"} {
		if err := os.MkdirAll(filepath.Join(root, dir), 0700); err != nil {
			return nil, err
		}
	}
	for name, content := range defaults {
		path := filepath.Join(root, "inventory", name)
		if _, err := os.Stat(path); errors.Is(err, os.ErrNotExist) {
			if err = atomicWrite(path, []byte(content)); err != nil {
				return nil, err
			}
		} else if err != nil {
			return nil, err
		}
	}
	for name, content := range map[string]string{"AGENTS.md": defaultAgents, ".gitignore": "runtime/\n.env\n*.key\n*.pem\n*.plaintext\n.homelabdock.lock\nsecrets/*\n!secrets/*.sops.yaml\n", "README.md": "# Infrastructure workspace\n\nDeclared inventory is stored in `inventory/`. Host configuration, access routes, operational knowledge, and recovery notes are kept in their native formats. See `AGENTS.md` for the working conventions.\n"} {
		path := filepath.Join(root, name)
		if _, err := os.Stat(path); errors.Is(err, os.ErrNotExist) {
			if err = atomicWrite(path, []byte(content)); err != nil {
				return nil, err
			}
		} else if err != nil {
			return nil, err
		}
	}
	return w, nil
}

func (w *Workspace) Read() (View, error) {
	unlock, err := w.Lock()
	if err != nil {
		return View{}, err
	}
	defer unlock()
	return w.read()
}

func (w *Workspace) read() (View, error) {
	files := map[string]string{}
	for name := range defaults {
		content, err := os.ReadFile(filepath.Join(w.root, "inventory", name))
		if err != nil {
			return View{}, err
		}
		files[name] = string(content)
	}
	inv, err := parseFiles(files)
	if err != nil {
		return View{}, err
	}
	return View{Inventory: inv, Files: files}, nil
}

func ReadDirectory(root string) (View, error) {
	base, err := filepath.Abs(root)
	if err != nil {
		return View{}, err
	}
	info, err := os.Lstat(base)
	if err != nil || !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
		return View{}, errors.New("infrastructure repository path must be a real directory")
	}
	inventoryDir := filepath.Join(base, "inventory")
	info, err = os.Lstat(inventoryDir)
	if err != nil || !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
		return View{}, errors.New("infrastructure repository has no safe inventory directory")
	}
	for name := range defaults {
		info, err = os.Lstat(filepath.Join(inventoryDir, name))
		if err != nil || !info.Mode().IsRegular() || info.Size() > 1<<20 {
			return View{}, fmt.Errorf("inventory file %s is missing, unsafe, or larger than 1 MiB", name)
		}
	}
	lockPath := filepath.Join(base, ".homelabdock.lock")
	if info, err = os.Lstat(lockPath); err == nil && (info.Mode()&os.ModeSymlink != 0 || !info.Mode().IsRegular()) {
		return View{}, errors.New("infrastructure repository lock path is unsafe")
	} else if err != nil && !errors.Is(err, os.ErrNotExist) {
		return View{}, err
	} else if err == nil {
		lock, openErr := os.Open(lockPath)
		if openErr != nil {
			return View{}, openErr
		}
		defer lock.Close()
		if openErr = syscall.Flock(int(lock.Fd()), syscall.LOCK_SH); openErr != nil {
			return View{}, openErr
		}
		defer syscall.Flock(int(lock.Fd()), syscall.LOCK_UN)
	}
	return (&Workspace{root: base}).read()
}

func (w *Workspace) Update(name string, content []byte) error {
	if _, ok := defaults[name]; !ok {
		return errors.New("unsupported inventory file")
	}
	if len(content) > 1<<20 {
		return errors.New("inventory file exceeds 1 MiB")
	}
	unlock, err := w.Lock()
	if err != nil {
		return err
	}
	defer unlock()
	files := map[string]string{}
	for file := range defaults {
		data := content
		if file != name {
			var err error
			data, err = os.ReadFile(filepath.Join(w.root, "inventory", file))
			if err != nil {
				return err
			}
		}
		files[file] = string(data)
	}
	if _, err := parseFiles(files); err != nil {
		return err
	}
	return atomicWrite(filepath.Join(w.root, "inventory", name), content)
}

func (w *Workspace) Lock() (func(), error) {
	w.mu.Lock()
	file, err := os.OpenFile(filepath.Join(w.root, ".homelabdock.lock"), os.O_CREATE|os.O_RDWR, 0600)
	if err != nil {
		w.mu.Unlock()
		return nil, err
	}
	if err = syscall.Flock(int(file.Fd()), syscall.LOCK_EX); err != nil {
		file.Close()
		w.mu.Unlock()
		return nil, err
	}
	return func() {
		_ = syscall.Flock(int(file.Fd()), syscall.LOCK_UN)
		_ = file.Close()
		w.mu.Unlock()
	}, nil
}

func parseFiles(files map[string]string) (Inventory, error) {
	var hosts struct {
		SchemaVersion int    `yaml:"schema_version"`
		Hosts         []Host `yaml:"hosts"`
	}
	var services struct {
		SchemaVersion int       `yaml:"schema_version"`
		Services      []Service `yaml:"services"`
	}
	var connections struct {
		SchemaVersion int          `yaml:"schema_version"`
		Connections   []Connection `yaml:"connections"`
	}
	for name, out := range map[string]any{"hosts.yaml": &hosts, "services.yaml": &services, "connections.yaml": &connections} {
		decoder := yaml.NewDecoder(strings.NewReader(files[name]))
		decoder.KnownFields(true)
		if err := decoder.Decode(out); err != nil && !errors.Is(err, io.EOF) {
			return Inventory{}, fmt.Errorf("%s: %w", name, err)
		}
		var extra any
		if err := decoder.Decode(&extra); !errors.Is(err, io.EOF) {
			if err != nil {
				return Inventory{}, fmt.Errorf("%s: %w", name, err)
			}
			return Inventory{}, fmt.Errorf("%s: multiple YAML documents are not allowed", name)
		}
	}
	inv := Inventory{SchemaVersion: 1, Hosts: hosts.Hosts, Services: services.Services, Connections: connections.Connections}
	if hosts.SchemaVersion != 1 || services.SchemaVersion != 1 || connections.SchemaVersion != 1 {
		return Inventory{}, errors.New("inventory schema_version must be 1 in all files")
	}
	if err := validate(inv); err != nil {
		return Inventory{}, err
	}
	return inv, nil
}

func validate(inv Inventory) error {
	ids, names := map[string]bool{}, map[string]bool{}
	for _, host := range inv.Hosts {
		if !safeID.MatchString(host.ID) || !safeID.MatchString(host.Name) || ids[host.ID] || names[host.Name] {
			return fmt.Errorf("invalid or duplicate host id/name %q", host.ID)
		}
		ids[host.ID], names[host.Name] = true, true
		if len(host.Addresses) > 16 {
			return fmt.Errorf("host %q has more than 16 addresses", host.ID)
		}
		seenAddresses := map[string]bool{}
		for _, address := range host.Addresses {
			ip := net.ParseIP(address)
			if ip == nil || seenAddresses[ip.String()] {
				return fmt.Errorf("host %q has an invalid or duplicate IP address %q", host.ID, address)
			}
			seenAddresses[ip.String()] = true
		}
	}
	serviceIDs := map[string]bool{}
	checksPerHost := map[string]int{}
	for _, service := range inv.Services {
		if !safeID.MatchString(service.ID) || service.Name == "" || serviceIDs[service.ID] {
			return fmt.Errorf("invalid or duplicate service id %q", service.ID)
		}
		if service.External == (service.HostID != "") {
			return fmt.Errorf("service %q must reference a host or be marked external", service.ID)
		}
		if !service.External && !ids[service.HostID] {
			return fmt.Errorf("service %q references unknown host %q", service.ID, service.HostID)
		}
		for _, port := range service.Ports {
			if port < 1 || port > 65535 {
				return fmt.Errorf("service %q has invalid port %d", service.ID, port)
			}
		}
		if check := service.HealthCheck; check != nil {
			if check.Type == "command" {
				if check.Target != "" || !ValidCustomHealthCommand(check.Command) {
					return fmt.Errorf("service %q has invalid custom health check command", service.ID)
				}
			} else if len(check.Command) != 0 {
				return fmt.Errorf("service %q health check cannot combine a target and command", service.ID)
			}
			if check.ProbeHostID != "" && len(check.ProbeHostIDs) > 0 {
				return fmt.Errorf("service %q health check cannot set both probe_host_id and probe_host_ids", service.ID)
			}
			probeHostIDs := service.HealthProbeHostIDs()
			if len(probeHostIDs) == 0 {
				return fmt.Errorf("service %q health check requires a managed probe host", service.ID)
			}
			if len(probeHostIDs) > 20 {
				return fmt.Errorf("service %q health check has more than 20 probe hosts", service.ID)
			}
			seenProbes := map[string]bool{}
			for _, probeHostID := range probeHostIDs {
				if !ids[probeHostID] || seenProbes[probeHostID] {
					return fmt.Errorf("service %q health check references unknown probe host %q", service.ID, probeHostID)
				}
				seenProbes[probeHostID] = true
				checksPerHost[probeHostID]++
				if checksPerHost[probeHostID] > 128 {
					return fmt.Errorf("host %q has more than 128 health checks", probeHostID)
				}
			}
			if check.Timeout < 0 || check.Timeout > 10 {
				return fmt.Errorf("service %q health check timeout must be zero (default) or at most 10 seconds", service.ID)
			}
			if check.Type == "tcp" {
				host, portText, err := net.SplitHostPort(check.Target)
				port, portErr := strconv.Atoi(portText)
				if err != nil || host == "" || portErr != nil || port < 1 || port > 65535 {
					return fmt.Errorf("service %q has invalid TCP health check target", service.ID)
				}
			} else if check.Type == "http" || check.Type == "https" {
				target, err := url.ParseRequestURI(check.Target)
				valid := err == nil && target.Scheme == check.Type && target.Hostname() != "" && target.User == nil && target.Fragment == ""
				if valid {
					portText := target.Port()
					port, portErr := strconv.Atoi(portText)
					valid = portText == "" || portErr == nil && port >= 1 && port <= 65535
				}
				if !valid {
					return fmt.Errorf("service %q has invalid HTTP health check target", service.ID)
				}
			} else if check.Type == "process" {
				if !safeProcessName.MatchString(check.Target) {
					return fmt.Errorf("service %q has invalid process health check target", service.ID)
				}
			} else if check.Type == "icmp" {
				if !ValidICMPTarget(check.Target) {
					return fmt.Errorf("service %q has invalid ICMP health check target", service.ID)
				}
			} else if check.Type == "docker" {
				if service.External || !safeDockerComposeTarget.MatchString(check.Target) {
					return fmt.Errorf("service %q has invalid Docker health check target", service.ID)
				}
				for _, probeHostID := range probeHostIDs {
					if probeHostID != service.HostID {
						return fmt.Errorf("service %q Docker health check must run on its host", service.ID)
					}
				}
			} else if check.Type != "command" {
				return fmt.Errorf("service %q has unsupported health check type", service.ID)
			}
		}
		serviceIDs[service.ID] = true
	}
	for _, service := range inv.Services {
		for _, dependency := range service.DependsOn {
			if !serviceIDs[dependency] {
				return fmt.Errorf("service %q depends on unknown service %q", service.ID, dependency)
			}
		}
	}
	connections := map[string]bool{}
	for _, connection := range inv.Connections {
		if !safeID.MatchString(connection.ID) || connections[connection.ID] || connection.Source == connection.Destination {
			return fmt.Errorf("invalid or duplicate connection id %q", connection.ID)
		}
		if connection.HealthCheck != nil && serviceIDs[connection.ID] {
			return fmt.Errorf("connection health check id %q conflicts with a service id", connection.ID)
		}
		if !ids[connection.Source] && !serviceIDs[connection.Source] || !ids[connection.Destination] && !serviceIDs[connection.Destination] {
			return fmt.Errorf("connection %q references unknown source or destination", connection.ID)
		}
		if connection.SourcePort < 0 || connection.SourcePort > 65535 || connection.DestPort < 0 || connection.DestPort > 65535 {
			return fmt.Errorf("connection %q has invalid port", connection.ID)
		}
		connections[connection.ID] = true
	}
	for _, connection := range inv.Connections {
		seen := map[string]bool{}
		for _, intermediary := range connection.IntermediaryConnections {
			if !connections[intermediary] || intermediary == connection.ID || seen[intermediary] {
				return fmt.Errorf("connection %q references an invalid intermediary connection %q", connection.ID, intermediary)
			}
			seen[intermediary] = true
		}
		if check := connection.HealthCheck; check != nil {
			if check.Type == "command" {
				if check.Target != "" || !ValidCustomHealthCommand(check.Command) {
					return fmt.Errorf("connection %q has invalid custom health check command", connection.ID)
				}
			} else if len(check.Command) != 0 {
				return fmt.Errorf("connection %q health check cannot combine a target and command", connection.ID)
			}
			if check.Type == "docker" || check.Type == "process" {
				return fmt.Errorf("connection %q health check must test a connection", connection.ID)
			}
			probeHostIDs := connection.HealthProbeHostIDs(inv)
			if len(probeHostIDs) == 0 || len(probeHostIDs) > 20 {
				return fmt.Errorf("connection %q health check requires 1 to 20 managed probe hosts", connection.ID)
			}
			if check.ProbeHostID != "" && len(check.ProbeHostIDs) > 0 {
				return fmt.Errorf("connection %q health check cannot set both probe_host_id and probe_host_ids", connection.ID)
			}
			seenProbes := map[string]bool{}
			for _, probeHostID := range probeHostIDs {
				if !ids[probeHostID] || seenProbes[probeHostID] {
					return fmt.Errorf("connection %q health check references unknown probe host %q", connection.ID, probeHostID)
				}
				seenProbes[probeHostID] = true
				checksPerHost[probeHostID]++
				if checksPerHost[probeHostID] > 128 {
					return fmt.Errorf("host %q has more than 128 health checks", probeHostID)
				}
			}
			if check.Timeout < 0 || check.Timeout > 10 {
				return fmt.Errorf("connection %q health check timeout must be zero (default) or at most 10 seconds", connection.ID)
			}
			switch check.Type {
			case "tcp":
				host, portText, err := net.SplitHostPort(check.Target)
				port, portErr := strconv.Atoi(portText)
				if err != nil || host == "" || portErr != nil || port < 1 || port > 65535 {
					return fmt.Errorf("connection %q has invalid TCP health check target", connection.ID)
				}
			case "http", "https":
				target, err := url.ParseRequestURI(check.Target)
				valid := err == nil && target.Scheme == check.Type && target.Hostname() != "" && target.User == nil && target.Fragment == ""
				if valid {
					portText := target.Port()
					port, portErr := strconv.Atoi(portText)
					valid = portText == "" || portErr == nil && port >= 1 && port <= 65535
				}
				if !valid {
					return fmt.Errorf("connection %q has invalid HTTP health check target", connection.ID)
				}
			case "icmp":
				if !ValidICMPTarget(check.Target) {
					return fmt.Errorf("connection %q has invalid ICMP health check target", connection.ID)
				}
			case "command":
			default:
				return fmt.Errorf("connection %q has unsupported health check type", connection.ID)
			}
		}
	}
	return nil
}

func atomicWrite(path string, data []byte) error {
	tmp, err := os.CreateTemp(filepath.Dir(path), ".inventory-*")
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
