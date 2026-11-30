package server

import (
	"context"
	"os"
	"path/filepath"
	"testing"
)

func TestWorkspaceSSHDisabledWithoutAuthorizedKeys(t *testing.T) {
	app, err := New(t.TempDir(), "01234567890123456789012345678901", false, nilLogger())
	if err != nil {
		t.Fatal(err)
	}
	defer app.Shutdown(context.Background())
	t.Setenv("HOMELABDOCK_ADMIN_SSH_KEYS", filepath.Join(t.TempDir(), "missing_keys"))
	if err = app.StartWorkspaceSSH(context.Background()); err != nil {
		t.Fatalf("missing key file should leave optional SSH disabled: %v", err)
	}
}

func TestWorkspaceSSHRejectsWritableAuthorizedKeys(t *testing.T) {
	app, err := New(t.TempDir(), "01234567890123456789012345678901", false, nilLogger())
	if err != nil {
		t.Fatal(err)
	}
	defer app.Shutdown(context.Background())
	keys := filepath.Join(t.TempDir(), "authorized_keys")
	if err = os.WriteFile(keys, []byte("ssh-ed25519 AAAA test\n"), 0666); err != nil {
		t.Fatal(err)
	}
	if err = os.Chmod(keys, 0666); err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOMELABDOCK_ADMIN_SSH_KEYS", keys)
	if err = app.StartWorkspaceSSH(context.Background()); err == nil {
		t.Fatal("group/world-writable SSH key file was accepted")
	}
}

func TestWorkspaceSSHRejectsInvalidPort(t *testing.T) {
	app, err := New(t.TempDir(), "01234567890123456789012345678901", false, nilLogger())
	if err != nil {
		t.Fatal(err)
	}
	defer app.Shutdown(context.Background())
	keys := filepath.Join(t.TempDir(), "authorized_keys")
	if err = os.WriteFile(keys, []byte("ssh-ed25519 AAAA test\n"), 0600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOMELABDOCK_ADMIN_SSH_KEYS", keys)
	t.Setenv("HOMELABDOCK_ADMIN_SSH_PORT", "22")
	if err = app.StartWorkspaceSSH(context.Background()); err == nil {
		t.Fatal("privileged port was accepted for the unprivileged SSH listener")
	}
}

func TestWorkspaceSSHRejectsInsecureHostKey(t *testing.T) {
	path := filepath.Join(t.TempDir(), "host_key")
	if err := os.WriteFile(path, []byte("private key material"), 0644); err != nil {
		t.Fatal(err)
	}
	if err := validateWorkspaceSSHKey(path); err == nil {
		t.Fatal("group/world-readable host key was accepted")
	}
}
