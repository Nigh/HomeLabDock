package server

import (
	"os"
	"path/filepath"
	"testing"
)

func TestRuntimeSettingsFileIsPrivateValidatedAndRoundTrips(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config", "server-settings.json")
	want := runtimeSettings{SchemaVersion: 1, LogRetentionDays: 45, MetricRetentionDays: 90, LogQuotaBytes: 12 << 30, LogMaintenanceSecs: 1800}
	if err := saveRuntimeSettings(path, want); err != nil {
		t.Fatal(err)
	}
	got, exists, err := loadRuntimeSettings(path)
	if err != nil || !exists || got != want {
		t.Fatalf("loaded settings = %+v, exists=%t, err=%v", got, exists, err)
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0600 {
		t.Fatalf("settings mode = %o, want 600", info.Mode().Perm())
	}
	for _, value := range []runtimeSettings{
		{},
		{SchemaVersion: 2, LogRetentionDays: 1, MetricRetentionDays: 1, LogQuotaBytes: 1 << 20, LogMaintenanceSecs: 60},
		{SchemaVersion: 1, LogRetentionDays: 0, MetricRetentionDays: 1, LogQuotaBytes: 1 << 20, LogMaintenanceSecs: 60},
		{SchemaVersion: 1, LogRetentionDays: 1, MetricRetentionDays: 1, LogQuotaBytes: 1 << 20, LogMaintenanceSecs: 59},
	} {
		if err := saveRuntimeSettings(path, value); err == nil {
			t.Fatalf("invalid settings were saved: %+v", value)
		}
	}
}

func TestRuntimeSettingsRejectSymlinksAndUnknownFields(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "settings.json")
	if err := os.WriteFile(path, []byte(`{"schema_version":1,"log_retention_days":1,"metric_retention_days":1,"log_quota_bytes":1048576,"log_maintenance_interval_seconds":60,"unknown":true}`), 0600); err != nil {
		t.Fatal(err)
	}
	if _, _, err := loadRuntimeSettings(path); err == nil {
		t.Fatal("unknown settings fields were accepted")
	}
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("target", path); err != nil {
		t.Fatal(err)
	}
	if _, _, err := loadRuntimeSettings(path); err == nil {
		t.Fatal("settings symlink was followed")
	}
	if err := saveRuntimeSettings(path, runtimeSettings{SchemaVersion: 1, LogRetentionDays: 30, MetricRetentionDays: 30, LogQuotaBytes: 1 << 30, LogMaintenanceSecs: 3600}); err == nil {
		t.Fatal("settings symlink was overwritten")
	}
}

func TestRuntimeSettingsRejectOversizedFiles(t *testing.T) {
	path := filepath.Join(t.TempDir(), "settings.json")
	data := append([]byte(`{"schema_version":1,"log_retention_days":1,"metric_retention_days":1,"log_quota_bytes":1048576,"log_maintenance_interval_seconds":60}`), make([]byte, 4096)...)
	if err := os.WriteFile(path, data, 0600); err != nil {
		t.Fatal(err)
	}
	if _, _, err := loadRuntimeSettings(path); err == nil {
		t.Fatal("oversized settings file was accepted")
	}
}
