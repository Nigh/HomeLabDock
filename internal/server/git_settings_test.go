package server

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestGitWorkspaceSettingsArePrivateValidatedAndRestorable(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config", "git-workspace.json")
	want := gitWorkspaceSettings{SchemaVersion: 1, Remote: "git@github.com:owner/private-infra.git", Branch: "infra/main"}
	if err := saveGitWorkspaceSettings(path, want); err != nil {
		t.Fatal(err)
	}
	got, exists, err := loadGitWorkspaceSettings(path)
	if err != nil || !exists || got != want {
		t.Fatalf("loaded Git settings = %+v exists=%t err=%v", got, exists, err)
	}
	info, err := os.Stat(path)
	if err != nil || info.Mode().Perm() != 0600 {
		t.Fatalf("Git settings permissions = %v err=%v", info, err)
	}
	for _, invalid := range []gitWorkspaceSettings{
		{SchemaVersion: 2, Remote: want.Remote, Branch: "main"},
		{SchemaVersion: 1, Remote: "https://github.com/owner/repo.git", Branch: "main"},
		{SchemaVersion: 1, Remote: "git@github.com:../repo.git", Branch: "main"},
		{SchemaVersion: 1, Remote: want.Remote, Branch: "../main"},
	} {
		if err := invalid.validate(); err == nil {
			t.Fatalf("invalid Git settings accepted: %+v", invalid)
		}
	}
	if err = os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if err = os.Symlink("missing", path); err != nil {
		t.Fatal(err)
	}
	if _, _, err = loadGitWorkspaceSettings(path); err == nil {
		t.Fatal("Git settings symlink was followed")
	}
}

func TestGitSettingsUIChangesApplyAfterRestartAndResetToEnvironment(t *testing.T) {
	t.Setenv("HOMELABDOCK_GIT_REMOTE", "git@github.com:env/infra.git")
	t.Setenv("HOMELABDOCK_GIT_BRANCH", "main")
	dataDir := t.TempDir()
	admin := strings.Repeat("g", 40)
	app, err := New(dataDir, admin, false, nilLogger())
	if err != nil {
		t.Fatal(err)
	}
	server := httptest.NewServer(app.Handler())
	t.Cleanup(func() {
		server.Close()
		_ = app.Shutdown(context.Background())
	})
	defer server.Close()
	getSettings := func() map[string]json.RawMessage {
		t.Helper()
		request, _ := http.NewRequest(http.MethodGet, server.URL+"/api/settings", nil)
		request.Header.Set("Authorization", "Bearer "+admin)
		response, requestErr := http.DefaultClient.Do(request)
		if requestErr != nil {
			t.Fatal(requestErr)
		}
		defer response.Body.Close()
		var fields map[string]json.RawMessage
		if response.StatusCode != http.StatusOK || json.NewDecoder(response.Body).Decode(&fields) != nil {
			t.Fatalf("settings response status = %d", response.StatusCode)
		}
		return fields
	}
	readString := func(fields map[string]json.RawMessage, key string) string {
		t.Helper()
		var value string
		if err := json.Unmarshal(fields[key], &value); err != nil {
			t.Fatalf("decode settings.%s: %v", key, err)
		}
		return value
	}
	put := func(body, origin string, authorized bool) int {
		t.Helper()
		request, _ := http.NewRequest(http.MethodPut, server.URL+"/api/settings/git", strings.NewReader(body))
		request.Header.Set("Content-Type", "application/json")
		if authorized {
			request.Header.Set("Authorization", "Bearer "+admin)
		}
		if origin != "" {
			request.Header.Set("Origin", origin)
		}
		response, requestErr := http.DefaultClient.Do(request)
		if requestErr != nil {
			t.Fatal(requestErr)
		}
		defer response.Body.Close()
		return response.StatusCode
	}
	request, _ := http.NewRequest(http.MethodDelete, server.URL+"/api/settings/git", nil)
	request.Header.Set("Authorization", "Bearer "+admin)
	request.Header.Set("Origin", server.URL)
	response, err := http.DefaultClient.Do(request)
	if err != nil {
		t.Fatal(err)
	}
	response.Body.Close()
	if response.StatusCode != http.StatusNoContent {
		t.Fatalf("reset without saved Git settings returned %d", response.StatusCode)
	}
	if got := put(`{"schema_version":1,"remote":"git@github.com:owner/private-infra.git","branch":"main"}`, "", false); got != http.StatusUnauthorized {
		t.Fatalf("unauthenticated Git settings update returned %d", got)
	}
	if got := put(`{"schema_version":1,"remote":"git@github.com:owner/private-infra.git","branch":"main"}`, "https://attacker.example", true); got != http.StatusForbidden {
		t.Fatalf("cross-origin Git settings update returned %d", got)
	}
	if got := put(`{"schema_version":1,"remote":"https://github.com/owner/repo.git","branch":"main"}`, server.URL, true); got != http.StatusBadRequest {
		t.Fatalf("HTTPS remote settings update returned %d", got)
	}
	if got := put(`{"schema_version":1,"remote":"git@github.com:owner/private-infra.git","branch":"main"}`, server.URL, true); got != http.StatusNoContent {
		t.Fatalf("valid Git settings update returned %d", got)
	}
	fields := getSettings()
	var pending bool
	if err = json.Unmarshal(fields["pending_git_restart"], &pending); err != nil || !pending || readString(fields, "git_remote") != "git@github.com:env/infra.git" || readString(fields, "pending_git_remote") != "git@github.com:owner/private-infra.git" {
		t.Fatalf("Git settings did not distinguish active and pending values: %s", fields["pending_git_restart"])
	}
	if err = app.Shutdown(context.Background()); err != nil {
		t.Fatal(err)
	}
	server.Close()
	app, err = New(dataDir, admin, false, nilLogger())
	if err != nil {
		t.Fatal(err)
	}
	server = httptest.NewServer(app.Handler())
	fields = getSettings()
	if err = json.Unmarshal(fields["pending_git_restart"], &pending); err != nil || pending || readString(fields, "git_remote") != "git@github.com:owner/private-infra.git" {
		t.Fatalf("saved Git settings did not apply after restart: pending=%t remote=%s err=%v", pending, readString(fields, "git_remote"), err)
	}
	request, _ = http.NewRequest(http.MethodDelete, server.URL+"/api/settings/git", nil)
	request.Header.Set("Authorization", "Bearer "+admin)
	request.Header.Set("Origin", server.URL)
	response, err = http.DefaultClient.Do(request)
	if err != nil {
		t.Fatal(err)
	}
	response.Body.Close()
	if response.StatusCode != http.StatusNoContent {
		t.Fatalf("reset Git settings returned %d", response.StatusCode)
	}
	fields = getSettings()
	if err = json.Unmarshal(fields["pending_git_restart"], &pending); err != nil || !pending || readString(fields, "pending_git_remote") != "git@github.com:env/infra.git" {
		t.Fatalf("Git reset did not stage environment settings: pending=%t remote=%s err=%v", pending, readString(fields, "pending_git_remote"), err)
	}
	if _, err = os.Stat(gitSettingsPath(dataDir)); !os.IsNotExist(err) {
		t.Fatalf("Git settings file remains after reset: %v", err)
	}
	if err = app.Shutdown(context.Background()); err != nil {
		t.Fatal(err)
	}
}
