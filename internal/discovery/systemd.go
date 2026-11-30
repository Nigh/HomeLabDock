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

type Systemd struct{}

func NewSystemd() *Systemd { return &Systemd{} }

func (*Systemd) Collect(ctx context.Context) (Snapshot, error) {
	cmd := exec.CommandContext(ctx, "systemctl", "list-units", "--all", "--type=service", "--no-legend", "--no-pager", "--plain", "--full")
	var stdout, stderr cappedBuffer
	stdout.limit, stderr.limit = maxSystemdOutput, 4096
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	if err := cmd.Run(); err != nil {
		if ctx.Err() != nil {
			return Snapshot{}, ctx.Err()
		}
		return Snapshot{}, fmt.Errorf("systemd service listing failed: %w: %s", err, strings.TrimSpace(stderr.String()))
	}
	return NormalizeSystemd(stdout.Bytes(), time.Now().UTC())
}

func NormalizeSystemd(output []byte, at time.Time) (Snapshot, error) {
	if len(output) > maxSystemdOutput {
		return Snapshot{}, errors.New("systemd service listing exceeds 1 MiB")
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
			return Snapshot{}, errors.New("systemd returned an invalid service row")
		}
		state, ok := systemdState(fields[2])
		if !ok {
			return Snapshot{}, fmt.Errorf("systemd returned unsupported active state %q", fields[2])
		}
		unit := fields[0]
		services = append(services, Service{ID: systemdID(unit), Name: unit, Runtime: "systemd", RuntimeID: unit, State: state, ObservedAt: at})
		if len(services) > 2048 {
			return Snapshot{}, errors.New("systemd host has more than 2048 services")
		}
	}
	return Snapshot{CollectedAt: at, CollectorStatus: "ok", Services: services}, nil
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
	if unit == "" || len(unit) > 256 || strings.Contains(unit, "..") {
		return false
	}
	for _, r := range unit {
		if !(r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || strings.ContainsRune("._@:-", r)) {
			return false
		}
	}
	return true
}

func systemdID(unit string) string { return "systemd-" + StableID(unit)[len("docker-"):] }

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
