package server

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"time"
)

const maxLogQuotaBytes int64 = 1 << 50

type runtimeSettings struct {
	SchemaVersion       int   `json:"schema_version"`
	LogRetentionDays    int   `json:"log_retention_days"`
	MetricRetentionDays int   `json:"metric_retention_days"`
	LogQuotaBytes       int64 `json:"log_quota_bytes"`
	LogMaintenanceSecs  int   `json:"log_maintenance_interval_seconds"`
}

func (s runtimeSettings) validate() error {
	if s.SchemaVersion != 1 {
		return errors.New("unsupported settings schema version")
	}
	if s.LogRetentionDays < 1 || s.LogRetentionDays > 3650 || s.MetricRetentionDays < 1 || s.MetricRetentionDays > 3650 {
		return errors.New("retention must be from 1 through 3650 days")
	}
	if s.LogQuotaBytes < 1<<20 || s.LogQuotaBytes > maxLogQuotaBytes {
		return errors.New("log quota must be from 1 MiB through 1 PiB")
	}
	if s.LogMaintenanceSecs < 60 || s.LogMaintenanceSecs > 86400 {
		return errors.New("log maintenance interval must be from 60 through 86400 seconds")
	}
	return nil
}

func (s runtimeSettings) same(other runtimeSettings) bool { return s == other }

func loadRuntimeSettings(path string) (runtimeSettings, bool, error) {
	info, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		return runtimeSettings{}, false, nil
	}
	if err != nil {
		return runtimeSettings{}, false, err
	}
	if !info.Mode().IsRegular() || info.Mode().Perm()&0077 != 0 {
		return runtimeSettings{}, false, errors.New("server settings file must be a private regular file")
	}
	if info.Size() > 4096 {
		return runtimeSettings{}, false, errors.New("server settings file exceeds 4096 bytes")
	}
	file, err := os.Open(path)
	if err != nil {
		return runtimeSettings{}, false, err
	}
	defer file.Close()
	decoder := json.NewDecoder(io.LimitReader(file, 4097))
	decoder.DisallowUnknownFields()
	var settings runtimeSettings
	if err := decoder.Decode(&settings); err != nil {
		return runtimeSettings{}, false, fmt.Errorf("decode server settings: %w", err)
	}
	if err := decoder.Decode(new(any)); err != io.EOF {
		return runtimeSettings{}, false, errors.New("server settings file contains trailing data")
	}
	if err := settings.validate(); err != nil {
		return runtimeSettings{}, false, err
	}
	return settings, true, nil
}

func saveRuntimeSettings(path string, settings runtimeSettings) error {
	if err := settings.validate(); err != nil {
		return err
	}
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0700); err != nil {
		return err
	}
	if err := os.Chmod(dir, 0700); err != nil {
		return err
	}
	if info, err := os.Lstat(path); err == nil && !info.Mode().IsRegular() {
		return errors.New("server settings path is not a regular file")
	} else if err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	data, err := json.MarshalIndent(settings, "", "  ")
	if err != nil {
		return err
	}
	data = append(data, '\n')
	if err = writeAtomic(path, data); err != nil {
		return err
	}
	directory, err := os.Open(dir)
	if err != nil {
		return err
	}
	defer directory.Close()
	return directory.Sync()
}

func (s *Server) updateSettings(w http.ResponseWriter, r *http.Request) {
	if !s.authed(r) {
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return
	}
	if !s.sameOrigin(r) {
		http.Error(w, "origin rejected", http.StatusForbidden)
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, 4096)
	decoder := json.NewDecoder(r.Body)
	decoder.DisallowUnknownFields()
	var input struct {
		runtimeSettings
		ConfirmRetentionDecrease bool `json:"confirm_retention_decrease"`
	}
	if err := decoder.Decode(&input); err != nil {
		http.Error(w, "invalid settings", http.StatusBadRequest)
		return
	}
	if err := decoder.Decode(new(any)); err != io.EOF {
		http.Error(w, "invalid settings", http.StatusBadRequest)
		return
	}
	if err := input.runtimeSettings.validate(); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	if (input.LogRetentionDays < int(s.logRetention.Hours()/24) || input.MetricRetentionDays < int(s.metricRetention.Hours()/24)) && !input.ConfirmRetentionDecrease {
		http.Error(w, "confirm the shorter retention period because old data will be deleted", http.StatusConflict)
		return
	}
	s.settingsMu.Lock()
	defer s.settingsMu.Unlock()
	if err := saveRuntimeSettings(s.settingsPath, input.runtimeSettings); err != nil {
		http.Error(w, "settings could not be saved", http.StatusInternalServerError)
		return
	}
	s.pendingSettings = input.runtimeSettings
	s.settingsSource = "saved for restart"
	s.recordAudit("settings.updated", "server retention and log quota", "success")
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) resetSettings(w http.ResponseWriter, r *http.Request) {
	if !s.authed(r) {
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return
	}
	if !s.sameOrigin(r) {
		http.Error(w, "origin rejected", http.StatusForbidden)
		return
	}
	if (s.environmentSettings.LogRetentionDays < int(s.logRetention.Hours()/24) || s.environmentSettings.MetricRetentionDays < int(s.metricRetention.Hours()/24)) && r.URL.Query().Get("confirm_retention_decrease") != "true" {
		http.Error(w, "confirm the shorter environment retention period because old data will be deleted", http.StatusConflict)
		return
	}
	s.settingsMu.Lock()
	defer s.settingsMu.Unlock()
	if err := os.Remove(s.settingsPath); err != nil && !errors.Is(err, os.ErrNotExist) {
		http.Error(w, "saved settings could not be removed", http.StatusInternalServerError)
		return
	}
	if err := syncSettingsDirectory(filepath.Dir(s.settingsPath)); err != nil {
		http.Error(w, "settings reset could not be synchronized", http.StatusInternalServerError)
		return
	}
	s.pendingSettings = s.environmentSettings
	s.settingsSource = "environment on next start"
	s.recordAudit("settings.reset", "server retention and log quota", "success")
	w.WriteHeader(http.StatusNoContent)
}

func syncSettingsDirectory(path string) error {
	directory, err := os.Open(path)
	if err != nil {
		return err
	}
	defer directory.Close()
	return directory.Sync()
}

func settingsFilePath(dataDir string) string {
	return filepath.Join(dataDir, "config", "server-settings.json")
}

func settingsMaintenanceDuration(seconds int) time.Duration {
	return time.Duration(seconds) * time.Second
}
