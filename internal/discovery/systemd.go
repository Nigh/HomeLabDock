package discovery

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os/exec"
	"strings"
	"time"
)

const maxSystemdOutput = 1 << 20

type Systemd struct{ includeSystem, includeUser bool }

func NewSystemd(includeSystem, includeUser bool) *Systemd {
	return &Systemd{includeSystem: includeSystem, includeUser: includeUser}
}

func (s *Systemd) Collect(ctx context.Context) (Snapshot, error) {
	at := time.Now().UTC()
	snapshot := Snapshot{CollectedAt: at, CollectorStatus: "ok", Services: make([]Service, 0)}
	var failures []string
	for _, user := range []bool{false, true} {
		if !user && !s.includeSystem || user && !s.includeUser {
			continue
		}
		services, err := collectSystemdManager(ctx, at, user)
		if err != nil {
			failures = append(failures, err.Error())
			continue
		}
		snapshot.Services = append(snapshot.Services, services...)
	}
	if len(failures) != 0 {
		snapshot.CollectorStatus = "error"
		snapshot.CollectorError = truncateSystemdError(strings.Join(failures, "; "), 256)
		return snapshot, errors.New(snapshot.CollectorError)
	}
	return snapshot, nil
}

func collectSystemdManager(ctx context.Context, at time.Time, user bool) ([]Service, error) {
	args := []string{"list-units", "--all", "--type=service", "--no-legend", "--no-pager", "--plain", "--full"}
	if user {
		args = append([]string{"--user"}, args...)
	}
	cmd := exec.CommandContext(ctx, "systemctl", args...)
	var stdout, stderr cappedBuffer
	stdout.limit, stderr.limit = maxSystemdOutput, 4096
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	if err := cmd.Run(); err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		scope := "system"
		if user {
			scope = "user"
		}
		return nil, fmt.Errorf("systemd %s service listing failed: %w: %s", scope, err, strings.TrimSpace(stderr.String()))
	}
	return normalizeSystemd(stdout.Bytes(), at, user)
}

func NormalizeSystemd(output []byte, at time.Time) (Snapshot, error) {
	services, err := normalizeSystemd(output, at, false)
	if err != nil {
		return Snapshot{}, err
	}
	return Snapshot{CollectedAt: at, CollectorStatus: "ok", Services: services}, nil
}

func normalizeSystemd(output []byte, at time.Time, user bool) ([]Service, error) {
	if len(output) > maxSystemdOutput {
		return nil, errors.New("systemd service listing exceeds 1 MiB")
	}
	services := make([]Service, 0)
	for _, line := range bytes.Split(output, []byte{'\n'}) {
		fields := strings.Fields(string(line))
		if len(fields) == 0 {
			continue
		}
		if strings.HasPrefix(strings.ToLower(fields[0]), "no units listed") || strings.Contains(strings.ToLower(string(line)), "loaded units listed") {
			continue
		}
		if len(fields) < 4 || !safeSystemdUnit(fields[0]) {
			return nil, errors.New("systemd returned an invalid service row")
		}
		state, ok := systemdState(fields[2])
		if !ok {
			return nil, fmt.Errorf("systemd returned unsupported active state %q", fields[2])
		}
		unit := fields[0]
		identity, name := unit, unit
		if user {
			if len(unit) > 123 {
				return nil, errors.New("systemd user unit name exceeds 123 bytes")
			}
			identity, name = "user:"+unit, "user/"+unit
		}
		services = append(services, Service{ID: systemdID(identity), Name: name, Runtime: "systemd", RuntimeID: identity, State: state, ObservedAt: at})
		if len(services) > 2048 {
			return nil, errors.New("systemd host has more than 2048 services")
		}
	}
	return services, nil
}

func truncateSystemdError(message string, limit int) string {
	if len(message) <= limit {
		return message
	}
	return message[:limit]
}

func systemdState(active string) (string, bool) {
	switch active {
	case "active", "reloading":
		return "running", true
	case "inactive":
		return "exited", true
	case "failed", "maintenance":
		return "dead", true
	case "activating":
		return "restarting", true
	case "deactivating":
		return "removing", true
	default:
		return "", false
	}
}

func safeSystemdUnit(unit string) bool {
	if unit == "" || len(unit) > 128 || strings.Contains(unit, "..") {
		return false
	}
	for _, r := range unit {
		if !(r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || strings.ContainsRune("._@:-", r)) {
			return false
		}
	}
	return true
}

func systemdID(unit string) string { return stableRuntimeID("systemd", unit) }

type cappedBuffer struct {
	bytes.Buffer
	limit int
}

func (b *cappedBuffer) Write(p []byte) (int, error) {
	if len(p) > b.limit-b.Len() {
		return 0, errors.New("command output limit exceeded")
	}
	return b.Buffer.Write(p)
}
