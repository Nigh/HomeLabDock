package server

import (
	"context"
	"os"
	"path/filepath"
	"testing"
)

func TestWorkspaceServerURLUsesLocalListener(t *testing.T) {
	for _, tc := range []struct{ address, want string }{
		{":8080", "http://127.0.0.1:8080"},
		{"0.0.0.0:9090", "http://127.0.0.1:9090"},
		{"[::]:8081", "http://[::1]:8081"},
		{"192.168.1.5:8082", "http://192.168.1.5:8082"},
	} {
		t.Setenv("HOMELABDOCK_ADDR", tc.address)
		got, err := workspaceServerURL()
		if err != nil || got != tc.want {
			t.Errorf("workspaceServerURL(%q) = %q, %v; want %q", tc.address, got, err, tc.want)
		}
	}
	t.Setenv("HOMELABDOCK_ADDR", "not-a-listener")
	if _, err := workspaceServerURL(); err == nil {
		t.Fatal("invalid listener address was accepted")
	}
}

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
