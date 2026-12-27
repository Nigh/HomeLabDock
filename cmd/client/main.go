package main

import (
	"context"
	"errors"
	"log/slog"
	"os"
	"os/signal"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/Nigh/HomeLabDock/internal/client"
	"github.com/Nigh/HomeLabDock/internal/protocol"
)

func main() {
	log := slog.New(slog.NewJSONHandler(os.Stderr, nil))
	c, err := client.New(client.Config{
		ServerURL:            os.Getenv("HOMELABDOCK_SERVER"),
		Name:                 os.Getenv("HOMELABDOCK_NODE_NAME"),
		SSH:                  env("HOMELABDOCK_SSH_TARGET", "127.0.0.1:22"),
		DataDir:              env("HOMELABDOCK_DATA_DIR", "/data"),
		Token:                os.Getenv("HOMELABDOCK_NODE_TOKEN"),
		ProcRoot:             env("HOMELABDOCK_PROC_ROOT", "/proc"),
		FilesystemRoot:       os.Getenv("HOMELABDOCK_FILESYSTEM_ROOT"),
		DockerSocket:         os.Getenv("HOMELABDOCK_DOCKER_SOCKET"),
		DockerControl:        os.Getenv("HOMELABDOCK_DOCKER_CONTROL") == "true",
		DockerLogs:           env("HOMELABDOCK_DOCKER_LOGS", "true") == "true",
		PM2Logs:              env("HOMELABDOCK_PM2_LOGS", "true") == "true",
		Caddyfile:            os.Getenv("HOMELABDOCK_CADDYFILE"),
		SystemdDiscovery:     os.Getenv("HOMELABDOCK_SYSTEMD_DISCOVERY") == "true",
		SystemdUserDiscovery: os.Getenv("HOMELABDOCK_SYSTEMD_USER_DISCOVERY") == "true",
		SystemdSnapshot:      os.Getenv("HOMELABDOCK_SYSTEMD_SNAPSHOT"),
		SystemdUserSnapshot:  os.Getenv("HOMELABDOCK_SYSTEMD_USER_SNAPSHOT"),
		JournalLogs:          os.Getenv("HOMELABDOCK_JOURNAL_LOGS") == "true",
		NetworkDiscovery:     os.Getenv("HOMELABDOCK_NETWORK_DISCOVERY") == "true",
		PM2Homes:             pathList(os.Getenv("HOMELABDOCK_PM2_HOMES")),
		PM2Snapshot:          os.Getenv("HOMELABDOCK_PM2_SNAPSHOT"),
		ProcessNames:         pathList(os.Getenv("HOMELABDOCK_PROCESS_NAMES")),
		FRPConfigs:           pathList(os.Getenv("HOMELABDOCK_FRP_CONFIGS")),
		MetricsInterval:      durationEnv("HOMELABDOCK_METRICS_INTERVAL", 30*time.Second),
		MaxStreams:           intEnv("HOMELABDOCK_MAX_STREAMS", 32, 1, protocol.MaxStreamsPerNode),
		ReconnectMin:         durationEnv("HOMELABDOCK_RECONNECT_MIN", time.Second),
		ReconnectMax:         durationEnv("HOMELABDOCK_RECONNECT_MAX", 30*time.Second),
		HeartbeatInterval:    durationEnv("HOMELABDOCK_HEARTBEAT_INTERVAL", 30*time.Second),
		OfflineQueueMB:       intEnv("HOMELABDOCK_OFFLINE_QUEUE_MB", 8, 1, 64),
		UploadBatchSize:      intEnv("HOMELABDOCK_UPLOAD_BATCH_SIZE", 128, 1, 128),
		LogFiles:             pathList(os.Getenv("HOMELABDOCK_LOG_FILES")),
	}, log)
	if err != nil {
		log.Error("configuration invalid", "error", err)
		os.Exit(2)
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if err = c.Run(ctx); err != nil && !errors.Is(err, context.Canceled) {
		log.Error("client stopped", "error", err)
		os.Exit(1)
	}
}
func durationEnv(k string, def time.Duration) time.Duration {
	if v := os.Getenv(k); v != "" {
		if parsed, err := time.ParseDuration(v); err == nil && parsed >= time.Second {
			return parsed
		}
		slog.Warn("invalid duration; using default", "variable", k)
	}
	return def
}
func intEnv(k string, def, minValue, maxValue int) int {
	if v := os.Getenv(k); v != "" {
		if parsed, err := strconv.Atoi(v); err == nil && parsed >= minValue && parsed <= maxValue {
			return parsed
		}
		slog.Warn("invalid integer; using default", "variable", k)
	}
	return def
}
func env(k, def string) string {
	if v := os.Getenv(k); v != "" {
		return v
	}
	return def
}

func pathList(value string) []string {
	var paths []string
	for _, path := range strings.Split(value, ",") {
		if path = strings.TrimSpace(path); path != "" {
			paths = append(paths, path)
		}
	}
	return paths
}
