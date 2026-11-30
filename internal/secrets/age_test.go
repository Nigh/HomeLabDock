package secrets

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"filippo.io/age"
)

func TestInitKeepsIdentityOutsideWorkspaceAndIsIdempotenceSafe(t *testing.T) {
	root := t.TempDir()
	data, workspace := filepath.Join(root, "data"), filepath.Join(root, "workspace")
	if err := os.Mkdir(workspace, 0700); err != nil {
		t.Fatal(err)
	}
	status, err := Init(data, workspace, "")
	if err != nil {
		t.Fatal(err)
	}
	if status.Recipient == "" || !status.Configured {
		t.Fatalf("unexpected status: %+v", status)
	}
	if strings.HasPrefix(status.IdentityPath, workspace) {
		t.Fatal("private identity was written inside Git workspace")
	}
	info, err := os.Stat(status.IdentityPath)
	if err != nil || info.Mode().Perm() != 0600 {
		t.Fatalf("identity permissions: %v %v", info, err)
	}
	config, err := os.ReadFile(filepath.Join(workspace, ".sops.yaml"))
	if err != nil || !strings.Contains(string(config), status.Recipient) {
		t.Fatalf("SOPS config missing recipient: %s %v", config, err)
	}
	if _, err = Init(data, workspace, ""); err == nil {
		t.Fatal("second init replaced existing identity")
	}
	got, err := Inspect(data, workspace)
	if err != nil || got.Recipient != status.Recipient || !got.Configured {
		t.Fatalf("inspect: %+v %v", got, err)
	}
}

func TestImportRejectsLoosePermissionsAndAcceptsPrivateFile(t *testing.T) {
	root := t.TempDir()
	workspace := filepath.Join(root, "workspace")
	if err := os.Mkdir(workspace, 0700); err != nil {
		t.Fatal(err)
	}
	identityFile := filepath.Join(root, "identity")
	identity, err := age.GenerateX25519Identity()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(identityFile, []byte(identity.String()+"\n"), 0644); err != nil {
		t.Fatal(err)
	}
	if _, err := Init(filepath.Join(root, "data"), workspace, identityFile); err == nil {
		t.Fatal("accepted identity with group-readable permissions")
	}
	if err := os.Chmod(identityFile, 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := Init(filepath.Join(root, "data"), workspace, identityFile); err != nil {
		t.Fatalf("valid imported identity rejected: %v", err)
	}
}

func TestExportCreatesPrivateBackupOutsideManagedDirectories(t *testing.T) {
	root := t.TempDir()
	data, workspace := filepath.Join(root, "data"), filepath.Join(root, "workspace")
	if err := os.Mkdir(workspace, 0700); err != nil {
		t.Fatal(err)
	}
	if _, err := Init(data, workspace, ""); err != nil {
		t.Fatal(err)
	}
	destination := filepath.Join(root, "backup", "age-identity.txt")
	if err := os.Mkdir(filepath.Dir(destination), 0700); err != nil {
		t.Fatal(err)
	}
	if err := Export(data, workspace, destination); err != nil {
		t.Fatal(err)
	}
	got, err := os.ReadFile(destination)
	if err != nil {
		t.Fatal(err)
	}
	want, err := os.ReadFile(filepath.Join(data, "credentials", "age-identity.txt"))
	if err != nil || string(got) != string(want) {
		t.Fatalf("export differs from source: %v", err)
	}
	info, err := os.Stat(destination)
	if err != nil || info.Mode().Perm() != 0600 {
		t.Fatalf("export permissions: %v %v", info, err)
	}
	for _, path := range []string{filepath.Join(workspace, "identity.txt"), filepath.Join(data, "identity.txt")} {
		if err := Export(data, workspace, path); err == nil {
			t.Fatalf("allowed export inside protected directory: %s", path)
		}
	}
	if err := Export(data, workspace, destination); err == nil {
		t.Fatal("overwrote existing backup")
	}
}
