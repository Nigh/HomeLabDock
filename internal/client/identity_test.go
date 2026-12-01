package client

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"

	"github.com/Nigh/HomeLabDock/internal/hub"
	"github.com/Nigh/HomeLabDock/internal/storage"
)

func TestPendingCredentialSurvivesClientRestart(t *testing.T) {
	dir := t.TempDir()
	want := identity{NodeName: "node-a", Token: "old", PendingToken: "replacement"}
	if err := saveIdentity(dir, want); err != nil {
		t.Fatal(err)
	}
	got, err := loadIdentity(dir, want.NodeName)
	if err != nil {
		t.Fatal(err)
	}
	if got != want {
		t.Fatalf("persisted identity = %+v, want %+v", got, want)
	}
	if got, err = loadIdentity(filepath.Join(dir, "missing"), want.NodeName); err != nil || got.Token != "" {
		t.Fatalf("missing identity = %+v, %v", got, err)
	}
}

func TestCredentialRotationRetriesWhenServerResponseIsLost(t *testing.T) {
	store, err := storage.Open(filepath.Join(t.TempDir(), "server.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	enrollment, err := store.CreateEnrollment("node-a")
	if err != nil {
		t.Fatal(err)
	}
	node, oldToken, err := store.EnrollWithToken(enrollment, "node-a")
	if err != nil {
		t.Fatal(err)
	}
	if err = store.RequestCredentialRotation(node.ID); err != nil {
		t.Fatal(err)
	}
	posts := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		token := hub.ParseBearer(r)
		if r.Method == http.MethodGet {
			requested, authErr := store.CredentialRotationRequested(token)
			if authErr != nil {
				http.Error(w, "unauthorized", 401)
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]bool{"requested": requested})
			return
		}
		var input struct {
			Token string `json:"token"`
		}
		if err := json.NewDecoder(r.Body).Decode(&input); err != nil {
			http.Error(w, "bad request", 400)
			return
		}
		if err := store.RotateCredential(token, input.Token); err != nil {
			http.Error(w, "unauthorized", 401)
			return
		}
		posts++
		if posts == 1 {
			hijacker, _ := w.(http.Hijacker)
			conn, _, _ := hijacker.Hijack()
			_ = conn.Close()
			return
		}
		w.WriteHeader(http.StatusNoContent)
	}))
	defer server.Close()
	dir := t.TempDir()
	c, err := New(Config{ServerURL: server.URL, Name: node.Name, SSH: "127.0.0.1:22", DataDir: dir, Token: oldToken}, slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatal(err)
	}
	c.rotateCredential(context.Background())
	if c.pendingToken == "" || c.authToken() != oldToken {
		t.Fatal("lost response did not preserve the pending credential and old token")
	}
	c.rotateCredential(context.Background())
	if c.pendingToken != "" || c.authToken() == oldToken {
		t.Fatal("retry did not activate the replacement credential")
	}
	if posts != 2 {
		t.Fatalf("rotation posts = %d, want 2", posts)
	}
	if _, err = store.Authenticate(oldToken); err == nil {
		t.Fatal("old token remained authorized after retry")
	}
	if _, err = store.Authenticate(c.authToken()); err != nil {
		t.Fatalf("new token rejected: %v", err)
	}
	saved, err := loadIdentity(dir, node.Name)
	if err != nil || saved.Token != c.authToken() || saved.PendingToken != "" {
		t.Fatalf("persisted identity = %+v, %v", saved, err)
	}
}

func TestPersistedIdentityTakesPrecedenceOverEnvironmentOverride(t *testing.T) {
	dir := t.TempDir()
	if err := saveIdentity(dir, identity{NodeName: "node-a", Token: "rotated"}); err != nil {
		t.Fatal(err)
	}
	c, err := New(Config{ServerURL: "https://ops.example", Name: "node-a", SSH: "127.0.0.1:22", DataDir: dir, Token: "old-env-credential"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if got := c.authToken(); got != "rotated" {
		t.Fatalf("active token = %q, want persisted rotated token", got)
	}
}
