package healthcheck

import (
	"context"
	"errors"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/Nigh/HomeLabDock/internal/discovery"
	"github.com/Nigh/HomeLabDock/internal/inventory"
)

type Result struct {
	ServiceID string    `json:"service_id"`
	ProbeNode string    `json:"probe_node"`
	State     string    `json:"state"`
	CheckedAt time.Time `json:"checked_at"`
	Duration  int64     `json:"duration_ms"`
	Detail    string    `json:"detail,omitempty"`
}

func Run(ctx context.Context, serviceID, node string, check inventory.HealthCheck, procRoot, dockerSocket string) Result {
	started := time.Now()
	result := Result{ServiceID: serviceID, ProbeNode: node, CheckedAt: started.UTC(), State: "down"}
	timeout := time.Duration(check.Timeout) * time.Second
	if timeout <= 0 {
		timeout = 5 * time.Second
	}
	probeCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	var err error
	switch check.Type {
	case "tcp":
		var conn net.Conn
		conn, err = (&net.Dialer{}).DialContext(probeCtx, "tcp", check.Target)
		if conn != nil {
			_ = conn.Close()
		}
	case "icmp":
		if !inventory.ValidICMPTarget(check.Target) {
			result.State = "unknown"
			result.Detail = "invalid ICMP target"
			err = errors.New("invalid ICMP target")
			break
		}
		ping, lookupErr := exec.LookPath("ping")
		if lookupErr != nil {
			result.State = "unknown"
			result.Detail = "ICMP utility unavailable"
			err = lookupErr
			break
		}
		seconds := int((timeout + time.Second - 1) / time.Second)
		cmd := exec.CommandContext(probeCtx, ping, "-n", "-c", "1", "-W", strconv.Itoa(seconds), check.Target)
		cmd.Stdout, cmd.Stderr = nil, nil
		if err = cmd.Run(); err != nil {
			var exitErr *exec.ExitError
			if errors.Is(probeCtx.Err(), context.DeadlineExceeded) {
				result.Detail = "timeout"
			} else if !errors.As(err, &exitErr) || exitErr.ExitCode() > 1 {
				result.State = "unknown"
				result.Detail = "ICMP probe unavailable"
			} else {
				result.Detail = "no ICMP reply"
			}
		}
	case "command":
		if !inventory.ValidCustomHealthCommand(check.Command) || check.Target != "" {
			result.State = "unknown"
			result.Detail = "invalid custom health check command"
			err = errors.New("invalid custom health check command")
			break
		}
		executable, lookupErr := exec.LookPath(check.Command[0])
		if lookupErr != nil {
			result.State = "unknown"
			result.Detail = "custom health check unavailable"
			err = lookupErr
			break
		}
		executable, lookupErr = filepath.Abs(executable)
		if lookupErr != nil {
			result.State = "unknown"
			result.Detail = "custom health check unavailable"
			err = lookupErr
			break
		}
		cmd := exec.CommandContext(probeCtx, executable, check.Command[1:]...)
		cmd.Dir = "/"
		cmd.Env = []string{"PATH=/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin", "LANG=C", "LC_ALL=C"}
		cmd.Stdout, cmd.Stderr = nil, nil
		cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
		cmd.Cancel = func() error {
			if cmd.Process == nil {
				return os.ErrProcessDone
			}
			cancelErr := syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
			if errors.Is(cancelErr, syscall.ESRCH) {
				return os.ErrProcessDone
			}
			return cancelErr
		}
		cmd.WaitDelay = time.Second
		if err = cmd.Run(); err != nil {
			var exitErr *exec.ExitError
			if errors.Is(probeCtx.Err(), context.DeadlineExceeded) {
				result.Detail = "timeout"
			} else if errors.As(err, &exitErr) {
				result.Detail = "custom health check failed"
			} else {
				result.State = "unknown"
				result.Detail = "custom health check unavailable"
			}
		}
	case "http", "https":
		var req *http.Request
		req, err = http.NewRequestWithContext(probeCtx, http.MethodGet, check.Target, nil)
		if err == nil {
			client := &http.Client{Timeout: timeout, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
			var resp *http.Response
			resp, err = client.Do(req)
			if resp != nil {
				_ = resp.Body.Close()
				if err == nil && (resp.StatusCode < 200 || resp.StatusCode >= 400) {
					result.Detail = http.StatusText(resp.StatusCode)
					err = errors.New("unhealthy status")
				}
			}
		}
	case "process":
		var present bool
		if err = discovery.ValidateProcessSelectors([]string{check.Target}); err != nil {
			result.State = "unknown"
			result.Detail = "invalid process selector"
		} else {
			present, err = processPresent(probeCtx, procRoot, check.Target)
			if err != nil {
				result.State = "unknown"
				result.Detail = "process scan failed"
			}
		}
		if err == nil && !present {
			result.Detail = "process not running"
			err = errors.New("process not running")
		} else if err != nil && result.Detail == "" {
			result.Detail = "process scan failed"
		}
	case "docker":
		selector := strings.TrimPrefix(check.Target, "compose:")
		project, service, valid := strings.Cut(selector, "/")
		if !strings.HasPrefix(check.Target, "compose:") || !valid || strings.Contains(service, "/") {
			result.State = "unknown"
			result.Detail = "invalid Docker selector"
			err = errors.New("invalid Docker selector")
		} else {
			state, healthErr := discovery.NewDocker(dockerSocket).ComposeHealth(probeCtx, project, service)
			if healthErr != nil || state == "unknown" {
				result.State = "unknown"
				result.Detail = "Docker health unavailable"
				err = errors.New("Docker health unavailable")
			} else if state == "down" {
				result.Detail = "Docker health check failed"
				err = errors.New("Docker health check failed")
			}
		}
	default:
		err = errors.New("unsupported health check")
	}
	result.Duration = time.Since(started).Milliseconds()
	if err == nil {
		result.State = "healthy"
	} else if result.Detail == "" {
		if errors.Is(probeCtx.Err(), context.DeadlineExceeded) {
			result.Detail = "timeout"
		} else {
			result.Detail = "connection failed"
		}
	}
	return result
}

func processPresent(ctx context.Context, procRoot, name string) (bool, error) {
	if procRoot == "" {
		procRoot = "/proc"
	}
	entries, err := os.ReadDir(procRoot)
	if err != nil {
		return false, err
	}
	if len(entries) > 65536 {
		return false, errors.New("procfs PID scan exceeds 65536 entries")
	}
	for _, entry := range entries {
		if err := ctx.Err(); err != nil {
			return false, err
		}
		if _, err := strconv.ParseUint(entry.Name(), 10, 32); err != nil {
			continue
		}
		comm, err := os.ReadFile(filepath.Join(procRoot, entry.Name(), "comm"))
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return false, err
		}
		if strings.TrimSuffix(string(comm), "\n") == name {
			return true, nil
		}
	}
	return false, nil
}
