package discovery

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"
)

const maxPM2Output = 4 << 20

type PM2 struct{ homes []string }

func NewPM2(homes []string) *PM2 { return &PM2{homes: append([]string(nil), homes...)} }

type pm2Entry struct {
	Name   string `json:"name"`
	PM2Env struct {
		Status    string `json:"status"`
		Namespace string `json:"namespace"`
	} `json:"pm2_env"`
}

func (p *PM2) Collect(ctx context.Context) (Snapshot, error) {
	if len(p.homes) == 0 {
		return Snapshot{}, errors.New("PM2 discovery requires at least one PM2_HOME")
	}
	at := time.Now().UTC()
	services := make([]Service, 0)
	for _, home := range p.homes {
		if home == "" || len(home) > 4096 {
			return Snapshot{}, errors.New("invalid PM2_HOME path")
		}
		cmd := exec.CommandContext(ctx, "pm2", "jlist")
		cmd.Env = append(envWithoutPM2Home(os.Environ()), "PM2_HOME="+home)
		var stdout, stderr cappedBuffer
		stdout.limit, stderr.limit = maxPM2Output, 4096
		cmd.Stdout, cmd.Stderr = &stdout, &stderr
		if err := cmd.Run(); err != nil {
			if ctx.Err() != nil {
				return Snapshot{}, ctx.Err()
			}
			return Snapshot{}, fmt.Errorf("PM2 query failed for configured home: %w: %s", err, strings.TrimSpace(stderr.String()))
		}
		batch, err := normalizePM2(stdout.Bytes(), home, at)
		if err != nil {
			return Snapshot{}, err
		}
		services = append(services, batch...)
		if len(services) > 2048 {
			return Snapshot{}, errors.New("PM2 hosts more than 2048 applications")
		}
	}
	return Snapshot{CollectedAt: at, CollectorStatus: "ok", Services: services}, nil
}

func normalizePM2(output []byte, home string, at time.Time) ([]Service, error) {
	if len(output) > maxPM2Output {
		return nil, errors.New("PM2 output exceeds 4 MiB")
	}
	var entries []pm2Entry
	if err := json.Unmarshal(output, &entries); err != nil {
		return nil, fmt.Errorf("decode PM2 process list: %w", err)
	}
	services := make([]Service, 0, len(entries))
	for _, entry := range entries {
		name := strings.TrimSpace(entry.Name)
		if name == "" || len(name) > 256 || strings.ContainsRune(name, '\x00') {
			return nil, errors.New("PM2 returned an invalid application name")
		}
		state, ok := pm2State(entry.PM2Env.Status)
		if !ok {
			return nil, fmt.Errorf("PM2 returned unsupported application state %q", entry.PM2Env.Status)
		}
		namespace := strings.TrimSpace(entry.PM2Env.Namespace)
		if namespace == "" {
			namespace = "default"
		}
		identity := filepath.Clean(home) + "/" + namespace + "/" + name
		services = append(services, Service{ID: stableRuntimeID("pm2", identity), Name: name, Runtime: "pm2", RuntimeID: namespace + "/" + name, State: state, ObservedAt: at})
	}
	return services, nil
}

func pm2State(status string) (string, bool) {
	switch status {
	case "online":
		return "running", true
	case "launching", "stopping", "waiting restart":
		return "restarting", true
	case "stopped":
		return "exited", true
	case "errored":
		return "dead", true
	default:
		return "", false
	}
}

func envWithoutPM2Home(env []string) []string {
	filtered := make([]string, 0, len(env))
	for _, item := range env {
		if !strings.HasPrefix(item, "PM2_HOME=") {
			filtered = append(filtered, item)
		}
	}
	return filtered
}
