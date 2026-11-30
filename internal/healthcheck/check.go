package healthcheck

import (
	"context"
	"errors"
	"net"
	"net/http"
	"time"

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

func Run(ctx context.Context, serviceID, node string, check inventory.HealthCheck) Result {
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
