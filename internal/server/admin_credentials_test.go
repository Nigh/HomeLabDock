package server

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestAdminTokenRotationPersistsAndRevokesPreviousCredentials(t *testing.T) {
	dataDir := t.TempDir()
	oldToken := strings.Repeat("o", 40)
	app, err := New(dataDir, oldToken, false, nilLogger())
	if err != nil {
		t.Fatal(err)
	}
	origin := httptest.NewServer(app.Handler())
	defer origin.Close()
	login, err := http.Post(origin.URL+"/api/login", "application/json", strings.NewReader(`{"token":"`+oldToken+`"}`))
	if err != nil {
		t.Fatal(err)
	}
	var oldCookie *http.Cookie
	for _, cookie := range login.Cookies() {
		if cookie.Name == "homelabdock_session" {
			oldCookie = cookie
		}
	}
	login.Body.Close()
	if oldCookie == nil {
		t.Fatal("login did not establish a session")
	}
	wrongToken, _ := http.NewRequest(http.MethodPost, origin.URL+"/api/settings/admin-token", strings.NewReader(`{"current_token":"`+strings.Repeat("w", 40)+`"}`))
	wrongToken.Header.Set("Authorization", "Bearer "+oldToken)
	wrongResponse, err := http.DefaultClient.Do(wrongToken)
	if err != nil {
		t.Fatal(err)
	}
	wrongResponse.Body.Close()
	if wrongResponse.StatusCode != http.StatusUnauthorized || app.adminTokenValue() != oldToken {
		t.Fatalf("wrong reauthentication status=%d token_changed=%t", wrongResponse.StatusCode, app.adminTokenValue() != oldToken)
	}

	request, _ := http.NewRequest(http.MethodPost, origin.URL+"/api/settings/admin-token", bytes.NewBufferString(`{"current_token":"`+oldToken+`"}`))
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("Authorization", "Bearer "+oldToken)
	response, err := http.DefaultClient.Do(request)
	if err != nil {
		t.Fatal(err)
	}
	var rotated struct {
		Token string `json:"token"`
	}
	err = json.NewDecoder(response.Body).Decode(&rotated)
	response.Body.Close()
	if response.StatusCode != http.StatusOK || len(rotated.Token) != 64 || response.Header.Get("Cache-Control") != "no-store" {
		t.Fatalf("rotation response status=%d token_length=%d cache=%q err=%v", response.StatusCode, len(rotated.Token), response.Header.Get("Cache-Control"), err)
	}
	newCookie := response.Cookies()
	if len(newCookie) == 0 || newCookie[0].Name != "homelabdock_session" || !newCookie[0].HttpOnly {
		t.Fatal("rotation did not issue a fresh HTTP-only session")
	}

	for _, tc := range []struct {
		label, token string
		cookie       *http.Cookie
		want         int
	}{
		{"old bearer", oldToken, nil, http.StatusUnauthorized},
		{"new bearer", rotated.Token, nil, http.StatusOK},
		{"old session", "", oldCookie, http.StatusUnauthorized},
		{"new session", "", newCookie[0], http.StatusOK},
	} {
		req, _ := http.NewRequest(http.MethodGet, origin.URL+"/api/me", nil)
		if tc.token != "" {
			req.Header.Set("Authorization", "Bearer "+tc.token)
		}
		if tc.cookie != nil {
			req.AddCookie(tc.cookie)
		}
		got, doErr := http.DefaultClient.Do(req)
		if doErr != nil {
			t.Fatal(doErr)
		}
		got.Body.Close()
		if got.StatusCode != tc.want {
			t.Errorf("%s status=%d want=%d", tc.label, got.StatusCode, tc.want)
		}
	}

	if err = app.Shutdown(context.Background()); err != nil {
		t.Fatal(err)
	}
	restored, err := New(dataDir, oldToken, false, nilLogger())
	if err != nil {
		t.Fatal(err)
	}
	defer restored.Shutdown(context.Background())
	if restored.adminTokenValue() != rotated.Token {
		t.Fatal("restart did not use the persisted rotated token")
	}
	info, err := os.Stat(filepath.Join(dataDir, "config", "admin-token.json"))
	if err != nil || info.Mode().Perm() != 0600 {
		t.Fatalf("credential file permissions = %v, err=%v", info, err)
	}
}

func TestAdminTokenFileRejectsInsecureOrMalformedState(t *testing.T) {
	path := filepath.Join(t.TempDir(), "admin-token.json")
	if _, err := loadAdminToken(path, "short"); err == nil {
		t.Fatal("missing token accepted without a valid initial seed")
	}
	if err := os.WriteFile(path, []byte(`{"schema_version":1,"token":"`+strings.Repeat("x", 40)+`"}`), 0644); err != nil {
		t.Fatal(err)
	}
	if _, err := loadAdminToken(path, ""); err == nil {
		t.Fatal("world-readable credential file was accepted")
	}
	if err := os.Chmod(path, 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(`{"schema_version":2,"token":"`+strings.Repeat("x", 40)+`"}`), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := loadAdminToken(path, ""); err == nil {
		t.Fatal("unsupported credential schema was accepted")
	}
	target := filepath.Join(filepath.Dir(path), "target.json")
	if err := os.WriteFile(target, []byte(`{"schema_version":1,"token":"`+strings.Repeat("y", 40)+`"}`), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, path); err != nil {
		t.Fatal(err)
	}
	if _, err := loadAdminToken(path, ""); err == nil {
		t.Fatal("symlinked credential file was accepted")
	}
}

func TestNewRejectsLinkedConfigDirectory(t *testing.T) {
	root := t.TempDir()
	dataDir := filepath.Join(root, "data")
	if err := os.MkdirAll(dataDir, 0700); err != nil {
		t.Fatal(err)
	}
	target := filepath.Join(root, "external")
	if err := os.Mkdir(target, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, filepath.Join(dataDir, "config")); err != nil {
		t.Fatal(err)
	}
	if _, err := New(dataDir, strings.Repeat("s", 40), false, nilLogger()); err == nil {
		t.Fatal("symlinked config directory was accepted")
	}
}
