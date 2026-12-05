package discovery

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"regexp"
	"strconv"
	"strings"
)

var dockerContainerIDPattern = regexp.MustCompile(`(?i)^[a-f0-9]{12,64}$`)

func ServiceActionAllowed(runtime, state, action string) bool {
	return (runtime == "docker" || runtime == "pm2") && serviceActionStateAllowed(state, action)
}
func serviceActionStateAllowed(state, action string) bool {
	switch action {
	case "start":
		return state == "created" || state == "exited" || state == "dead"
	case "stop", "restart":
		return state == "running"
	default:
		return false
	}
}

func (d *Docker) ServiceAction(ctx context.Context, service Service, action string) error {
	if service.Runtime != "docker" || !dockerContainerIDPattern.MatchString(service.RuntimeID) {
		return errors.New("service is not an observed Docker container")
	}
	if !serviceActionStateAllowed(service.State, action) {
		return fmt.Errorf("Docker action %q is not valid for state %q", action, service.State)
	}
	client, closeClient, apiVersion, err := d.apiClient(ctx)
	if err != nil {
		return err
	}
	defer closeClient()
	u := url.URL{Scheme: "http", Host: "docker", Path: fmt.Sprintf("/%s/containers/%s/%s", apiVersion, service.RuntimeID, action)}
	if action == "stop" || action == "restart" {
		query := u.Query()
		query.Set("t", "10")
		u.RawQuery = query.Encode()
	}
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, u.String(), nil)
	if err != nil {
		return err
	}
	response, err := client.Do(request)
	if err != nil {
		return fmt.Errorf("Docker %s action failed: %w", action, err)
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusNoContent {
		body, _ := io.ReadAll(io.LimitReader(response.Body, 4096))
		if detail := strings.TrimSpace(string(body)); detail != "" {
			return fmt.Errorf("Docker %s action returned %s: %s", action, response.Status, detail)
		}
		return fmt.Errorf("Docker %s action returned %s", action, response.Status)
	}
	return nil
}

func (p *PM2) ServiceAction(ctx context.Context, service Service, action string) error {
	if service.Runtime != "pm2" || p.snapshot != "" || len(p.homes) == 0 {
		return errors.New("service is not managed by a direct PM2 collector")
	}
	if !serviceActionStateAllowed(service.State, action) {
		return fmt.Errorf("PM2 action %q is not valid for state %q", action, service.State)
	}
	snapshot, err := p.Collect(ctx)
	if err != nil {
		return fmt.Errorf("refresh PM2 observation before action: %w", err)
	}
	var target *Service
	for i := range snapshot.Services {
		if snapshot.Services[i].ID != service.ID {
			continue
		}
		if target != nil {
			return errors.New("PM2 service identity is ambiguous")
		}
		target = &snapshot.Services[i]
	}
	if target == nil || target.RuntimeID != service.RuntimeID || !serviceActionStateAllowed(target.State, action) {
		return errors.New("PM2 service is no longer in the requested state")
	}
	if !target.pm2IDValid || target.pm2Home == "" {
		return errors.New("PM2 process identifier is unavailable")
	}
	commandAction := action
	if commandAction == "start" {
		commandAction = "restart"
	}
	cmd := exec.CommandContext(ctx, "pm2", commandAction, strconv.Itoa(target.pm2ID))
	cmd.Env = append(envWithoutPM2Home(os.Environ()), "PM2_HOME="+target.pm2Home)
	cmd.Stdout = io.Discard
	var stderr cappedBuffer
	stderr.limit = 4096
	cmd.Stderr = &stderr
	if err = cmd.Run(); err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return fmt.Errorf("PM2 %s action failed: %w: %s", action, err, strings.TrimSpace(stderr.String()))
	}
	return nil
}
