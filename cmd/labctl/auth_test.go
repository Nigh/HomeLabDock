package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestResolveAdminTokenFromPrivateFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "admin-token.json")
	token := strings.Repeat("t", 40)
	if err := os.WriteFile(path, []byte(`{"schema_version":1,"token":"`+token+`"}`), 0600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOMELABDOCK_ADMIN_TOKEN", "")
	t.Setenv("HOMELABDOCK_ADMIN_TOKEN_FILE", path)
	got, err := resolveAdminToken()
	if err != nil || got != token {
		t.Fatalf("token=%q err=%v", got, err)
	}
	if err = os.Chmod(path, 0644); err != nil {
		t.Fatal(err)
	}
	if _, err = resolveAdminToken(); err == nil {
		t.Fatal("world-readable token file was accepted")
	}
}

func TestAdminTokenFileRejectsSymlinkAndMalformedData(t *testing.T) {
	dir := t.TempDir()
	actual := filepath.Join(dir, "actual.json")
	link := filepath.Join(dir, "link.json")
	if err := os.WriteFile(actual, []byte(`{"schema_version":1,"token":"`+strings.Repeat("t", 40)+`"}`), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(actual, link); err != nil {
		t.Skipf("symlink unavailable: %v", err)
	}
	if _, err := readAdminTokenFile(link); err == nil {
		t.Fatal("symlinked token file was accepted")
	}
	bad := filepath.Join(dir, "bad.json")
	if err := os.WriteFile(bad, []byte(`{"schema_version":2,"token":"`+strings.Repeat("t", 40)+`"}`), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := readAdminTokenFile(bad); err == nil {
		t.Fatal("unsupported token file schema was accepted")
	}
}
