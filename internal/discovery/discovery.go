package discovery

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"time"
)

type Service struct {
	ID             string    `json:"id"`
	Name           string    `json:"name"`
	Runtime        string    `json:"runtime"`
	RuntimeID      string    `json:"runtime_id"`
	State          string    `json:"state"`
	Health         string    `json:"health,omitempty"`
	Image          string    `json:"image,omitempty"`
	ComposeProject string    `json:"compose_project,omitempty"`
	ComposeService string    `json:"compose_service,omitempty"`
	Ports          []int     `json:"ports,omitempty"`
	ObservedAt     time.Time `json:"observed_at"`
}

type Snapshot struct {
	CollectedAt     time.Time `json:"collected_at"`
	CollectorStatus string    `json:"collector_status,omitempty"`
	CollectorError  string    `json:"collector_error,omitempty"`
	Services        []Service `json:"services"`
}

var safeIdentity = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._/-]{0,255}$`)
var allowedStates = map[string]bool{"running": true, "created": true, "restarting": true, "paused": true, "exited": true, "dead": true, "removing": true}

func StableID(identity string) string {
	return stableRuntimeID("docker", identity)
}

func stableRuntimeID(runtime, identity string) string {
	sum := sha256.Sum256([]byte(identity))
	return runtime + "-" + hex.EncodeToString(sum[:12])
}

func (s Snapshot) Validate(now time.Time) error {
	if s.CollectedAt.IsZero() || s.CollectedAt.Before(now.Add(-5*time.Minute)) || s.CollectedAt.After(now.Add(time.Minute)) {
		return errors.New("discovery timestamp is outside the accepted window")
	}
	if s.CollectorStatus != "" && s.CollectorStatus != "ok" && s.CollectorStatus != "error" && s.CollectorStatus != "disabled" {
		return errors.New("invalid discovery collector status")
	}
	if len(s.CollectorError) > 256 {
		return errors.New("discovery collector error is too long")
	}
	if len(s.Services) > 2048 {
		return errors.New("discovery snapshot exceeds 2048 services")
	}
	if (s.CollectorStatus == "error" || s.CollectorStatus == "disabled") && len(s.Services) != 0 {
		return errors.New("failed discovery snapshots cannot contain service observations")
	}
	seen := make(map[string]bool, len(s.Services))
	for i, service := range s.Services {
		if !safeIdentity.MatchString(service.ID) || strings.Contains(service.ID, "..") || seen[service.ID] {
			return fmt.Errorf("invalid or duplicate discovered service id at index %d", i)
		}
		seen[service.ID] = true
		if service.Name == "" || len(service.Name) > 256 || (service.Runtime != "docker" && service.Runtime != "systemd" && service.Runtime != "pm2") || len(service.RuntimeID) > 128 || len(service.Health) > 64 || len(service.Image) > 512 || len(service.ComposeProject) > 256 || len(service.ComposeService) > 256 || !allowedStates[service.State] {
			return fmt.Errorf("invalid discovered service at index %d", i)
		}
		if !service.ObservedAt.Equal(s.CollectedAt) {
			return fmt.Errorf("discovered service %q timestamp does not match snapshot", service.ID)
		}
		if len(service.Ports) > 128 {
			return fmt.Errorf("too many ports for discovered service %q", service.ID)
		}
		for _, port := range service.Ports {
			if port < 1 || port > 65535 {
				return fmt.Errorf("invalid port for discovered service %q", service.ID)
			}
		}
	}
	return nil
}
