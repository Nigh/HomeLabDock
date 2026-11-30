package main

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/Nigh/HomeLabDock/internal/server"
)

func main() {
	log := slog.New(slog.NewJSONHandler(os.Stderr, nil))
	addr := env("HOMELABDOCK_ADDR", ":8080")
	dataDir := env("HOMELABDOCK_DATA_DIR", "./data")
	app, err := server.New(dataDir, os.Getenv("HOMELABDOCK_ADMIN_TOKEN"), env("HOMELABDOCK_COOKIE_SECURE", "true") == "true", log)
	if err != nil {
		log.Error("startup failed", "error", err)
		os.Exit(1)
	}
	defer app.Shutdown(context.Background())
	srv := &http.Server{Addr: addr, Handler: app.Handler(), ReadHeaderTimeout: 10 * time.Second, IdleTimeout: 90 * time.Second, MaxHeaderBytes: 1 << 20}
	stop, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer cancel()
	if err = app.StartWorkspaceSSH(stop); err != nil {
		log.Error("workspace SSH startup failed", "error", err)
		os.Exit(1)
	}
	app.StartStatusExport(stop)
	app.StartLogMaintenance(stop)
	app.StartGitSync(stop)
	go func() {
		<-stop.Done()
		ctx, c := context.WithTimeout(context.Background(), 10*time.Second)
		defer c()
		_ = srv.Shutdown(ctx)
	}()
	log.Info("server listening", "addr", addr)
	if err = srv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
		log.Error("server failed", "error", err)
		os.Exit(1)
	}
}
func env(k, def string) string {
	if v := os.Getenv(k); v != "" {
		return v
	}
	return def
}
