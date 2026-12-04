package gitsync

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestValidateTargetRejectsGitRefComponentsGitCannotUse(t *testing.T) {
	for _, branch := range []string{"topic/.hidden", "release.lock", "main.lock/next"} {
		if err := ValidateTarget("", branch); err == nil {
			t.Errorf("invalid Git branch %q was accepted", branch)
		}
	}
	if err := ValidateTarget("", "feature/ops-2026"); err != nil {
		t.Fatalf("valid nested branch rejected: %v", err)
	}
}

func gitAt(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), "GIT_AUTHOR_NAME=Test", "GIT_AUTHOR_EMAIL=test@example.invalid", "GIT_COMMITTER_NAME=Test", "GIT_COMMITTER_EMAIL=test@example.invalid")
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v: %s", args, err, out)
	}
	return strings.TrimSpace(string(out))
}

func TestSyncPushesAndFastForwardsWithoutDroppingChanges(t *testing.T) {
	root := t.TempDir()
	bare := filepath.Join(root, "remote.git")
	os.Mkdir(bare, 0700)
	gitAt(t, bare, "init", "--bare", "--initial-branch=main")
	workspace := filepath.Join(root, "workspace")
	os.Mkdir(workspace, 0700)
	os.WriteFile(filepath.Join(workspace, "README.md"), []byte("initial\n"), 0600)
	manager, err := New(Config{Workspace: workspace, DataDir: filepath.Join(root, "data"), Remote: "file://" + bare})
	if err != nil {
		t.Fatal(err)
	}
	if manager.HasLocalCommit(context.Background()) {
		t.Fatal("fresh workspace unexpectedly has a local commit")
	}
	if err = manager.Sync(context.Background()); err != nil {
		t.Fatal(err)
	}
	if !manager.HasLocalCommit(context.Background()) {
		t.Fatal("synchronized workspace has no local commit")
	}
	if got := gitAt(t, bare, "log", "--format=%s", "-1"); got != "Update infrastructure workspace" {
		t.Fatalf("remote commit = %q", got)
	}

	clone := filepath.Join(root, "clone")
	gitAt(t, root, "clone", bare, clone)
	os.WriteFile(filepath.Join(clone, "remote.txt"), []byte("remote change\n"), 0600)
	gitAt(t, clone, "add", "remote.txt")
	gitAt(t, clone, "commit", "-m", "remote update")
	gitAt(t, clone, "push")
	if err = manager.Sync(context.Background()); err != nil {
		t.Fatal(err)
	}
	if body, err := os.ReadFile(filepath.Join(workspace, "remote.txt")); err != nil || string(body) != "remote change\n" {
		t.Fatalf("remote change not restored locally: %q %v", body, err)
	}
	status, err := manager.Status(context.Background())
	if err != nil || status.LocalRevision != status.RemoteRevision || status.Pending || status.Conflict {
		t.Fatalf("status after fast-forward: %+v %v", status, err)
	}
}

func TestSyncStopsOnDivergenceAndSecret(t *testing.T) {
	root := t.TempDir()
	bare := filepath.Join(root, "remote.git")
	os.Mkdir(bare, 0700)
	gitAt(t, bare, "init", "--bare", "--initial-branch=main")
	workspace := filepath.Join(root, "workspace")
	os.Mkdir(workspace, 0700)
	os.WriteFile(filepath.Join(workspace, "config.yaml"), []byte("value: one\n"), 0600)
	manager, err := New(Config{Workspace: workspace, DataDir: filepath.Join(root, "data"), Remote: "file://" + bare})
	if err != nil {
		t.Fatal(err)
	}
	if err = manager.Sync(context.Background()); err != nil {
		t.Fatal(err)
	}

	clone := filepath.Join(root, "clone")
	gitAt(t, root, "clone", bare, clone)
	os.WriteFile(filepath.Join(workspace, "config.yaml"), []byte("value: local\n"), 0600)
	os.WriteFile(filepath.Join(clone, "config.yaml"), []byte("value: remote\n"), 0600)
	gitAt(t, clone, "add", "config.yaml")
	gitAt(t, clone, "commit", "-m", "remote conflict")
	gitAt(t, clone, "push")
	if err = manager.Sync(context.Background()); err == nil || !strings.Contains(err.Error(), "diverged") {
		t.Fatalf("expected divergence, got %v", err)
	}
	status, err := manager.Status(context.Background())
	if err != nil || !status.Conflict {
		t.Fatalf("divergence was not reported: %+v %v", status, err)
	}
	local, _ := os.ReadFile(filepath.Join(workspace, "config.yaml"))
	if string(local) != "value: local\n" {
		t.Fatalf("local change was lost: %q", local)
	}

	secret := filepath.Join(workspace, "secret.env")
	os.WriteFile(secret, []byte("API_TOKEN=super-secret-token-value-12345\n"), 0600)
	gitAt(t, workspace, "add", "secret.env")
	if err = os.WriteFile(secret, []byte("API_TOKEN=example-placeholder\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if err = manager.scanStaged(context.Background()); err == nil {
		t.Fatal("secret scanner accepted a common credential")
	}
	gitAt(t, workspace, "rm", "--cached", "-f", "secret.env")
	if err = os.WriteFile(secret, []byte("API_TOKEN=example-placeholder\n"), 0600); err != nil {
		t.Fatal(err)
	}
	gitAt(t, workspace, "add", "secret.env")
	if err = os.WriteFile(secret, []byte("API_TOKEN=super-secret-token-value-12345\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if err = manager.scanStaged(context.Background()); err != nil {
		t.Fatalf("scanner inspected unstaged worktree bytes instead of staged bytes: %v", err)
	}
	gitAt(t, workspace, "rm", "--cached", "-f", "secret.env")
	if err = os.Remove(secret); err != nil {
		t.Fatal(err)
	}
	enc := filepath.Join(workspace, "secrets", "prod.sops.yaml")
	if err = os.MkdirAll(filepath.Dir(enc), 0700); err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(enc, []byte("API_TOKEN: ENC[AES256_GCM,data:abc123,iv:def456,tag:ghi789,type:str]\nsops:\n  version: 3.9.4\n  mac: ENC[AES256_GCM,data:abc,iv:def,tag:ghi,type:str]\n"), 0600); err != nil {
		t.Fatal(err)
	}
	gitAt(t, workspace, "add", "secrets/prod.sops.yaml")
	if err = manager.scanStaged(context.Background()); err != nil {
		t.Fatalf("scanner rejected SOPS ciphertext: %v", err)
	}
	if err = os.WriteFile(enc, []byte("API_TOKEN: super-secret-token-value-12345\nsops:\n  version: 3.9.4\n"), 0600); err != nil {
		t.Fatal(err)
	}
	gitAt(t, workspace, "add", "secrets/prod.sops.yaml")
	if err = manager.scanStaged(context.Background()); err == nil {
		t.Fatal("scanner accepted plaintext inside a SOPS-named file")
	}
	gitAt(t, workspace, "rm", "--cached", "-f", "secrets/prod.sops.yaml")
	jsonSecret := filepath.Join(workspace, "secrets", "credentials.sops.json")
	jsonCiphertext := `{"api_token":"ENC[AES256_GCM,data:abc123,iv:def456,tag:ghi789,type:str]","sops":{"version":"3.9.4","mac":"ENC[AES256_GCM,data:abc,iv:def,tag:ghi,type:str]"}}` + "\n"
	if err = os.WriteFile(jsonSecret, []byte(jsonCiphertext), 0600); err != nil {
		t.Fatal(err)
	}
	gitAt(t, workspace, "add", "secrets/credentials.sops.json")
	if err = manager.scanStaged(context.Background()); err != nil {
		t.Fatalf("scanner rejected SOPS JSON ciphertext: %v", err)
	}
	if err = os.WriteFile(jsonSecret, []byte(`{"api_token":"super-secret-token-value-12345","sops":{"version":"3.9.4","mac":"ENC[AES256_GCM,data:abc,iv:def,tag:ghi,type:str]"}}`), 0600); err != nil {
		t.Fatal(err)
	}
	gitAt(t, workspace, "add", "secrets/credentials.sops.json")
	if err = manager.scanStaged(context.Background()); err == nil {
		t.Fatal("scanner accepted plaintext credentials in an SOPS JSON document")
	}
}

func TestSOPSCiphertextMetadataAcrossFormats(t *testing.T) {
	formats := map[string]string{
		"yaml":   "api_token: ENC[AES256_GCM,data:x,iv:x,tag:x,type:str]\nsops:\n  mac: ENC[AES256_GCM,data:x,iv:x,tag:x,type:str]\n",
		"json":   `{"api_token":"ENC[AES256_GCM,data:x,iv:x,tag:x,type:str]","sops":{"mac":"ENC[AES256_GCM,data:x,iv:x,tag:x,type:str]"}}`,
		"dotenv": "API_TOKEN=ENC[AES256_GCM,data:x,iv:x,tag:x,type:str]\nsops_version=3.9.4\nsops_mac=ENC[AES256_GCM,data:x,iv:x,tag:x,type:str]\n",
		"ini":    "api_token = \"ENC[AES256_GCM,data:x,iv:x,tag:x,type:str]\"\n[sops]\nmac = \"ENC[AES256_GCM,data:x,iv:x,tag:x,type:str]\"\n",
	}
	for format, text := range formats {
		if !isSOPSCiphertext(text) {
			t.Errorf("SOPS %s ciphertext was not recognized", format)
		}
	}
	for name, text := range map[string]string{
		"missing metadata":      `api_token: ENC[AES256_GCM,data:x,iv:x,tag:x,type:str]`,
		"missing encrypted MAC": "api_token: ENC[AES256_GCM,data:x,iv:x,tag:x,type:str]\nsops:\n  version: 3.9.4\n",
	} {
		if isSOPSCiphertext(text) {
			t.Errorf("SOPS-shaped file with %s was trusted", name)
		}
	}
}

func TestSyncImportsExistingRemoteIntoWorkspace(t *testing.T) {
	root := t.TempDir()
	bare := filepath.Join(root, "remote.git")
	os.Mkdir(bare, 0700)
	gitAt(t, bare, "init", "--bare", "--initial-branch=main")
	seed := filepath.Join(root, "seed")
	gitAt(t, root, "clone", bare, seed)
	os.WriteFile(filepath.Join(seed, "README.md"), []byte("remote workspace\n"), 0600)
	gitAt(t, seed, "add", "README.md")
	gitAt(t, seed, "commit", "-m", "seed workspace")
	gitAt(t, seed, "push", "origin", "HEAD:main")
	workspace := filepath.Join(root, "workspace")
	os.Mkdir(workspace, 0700)
	os.WriteFile(filepath.Join(workspace, "README.md"), []byte("remote workspace\n"), 0600)
	os.WriteFile(filepath.Join(workspace, "local-only.txt"), []byte("keep me\n"), 0600)
	manager, err := New(Config{Workspace: workspace, DataDir: filepath.Join(root, "data"), Remote: "file://" + bare})
	if err != nil {
		t.Fatal(err)
	}
	if err = manager.Sync(context.Background()); err != nil {
		t.Fatal(err)
	}
	if body, err := os.ReadFile(filepath.Join(workspace, "README.md")); err != nil || string(body) != "remote workspace\n" {
		t.Fatalf("remote data missing: %q %v", body, err)
	}
	if body, err := os.ReadFile(filepath.Join(workspace, "local-only.txt")); err != nil || string(body) != "keep me\n" {
		t.Fatalf("local untracked file lost: %q %v", body, err)
	}
}

func TestInitialImportPreservesConflictingLocalFile(t *testing.T) {
	root := t.TempDir()
	bare := filepath.Join(root, "remote.git")
	os.Mkdir(bare, 0700)
	gitAt(t, bare, "init", "--bare", "--initial-branch=main")
	seed := filepath.Join(root, "seed")
	gitAt(t, root, "clone", bare, seed)
	os.WriteFile(filepath.Join(seed, "inventory.yaml"), []byte("remote: true\n"), 0600)
	gitAt(t, seed, "add", "inventory.yaml")
	gitAt(t, seed, "commit", "-m", "seed")
	gitAt(t, seed, "push", "origin", "HEAD:main")
	workspace := filepath.Join(root, "workspace")
	os.Mkdir(workspace, 0700)
	localPath := filepath.Join(workspace, "inventory.yaml")
	os.WriteFile(localPath, []byte("local: true\n"), 0600)
	manager, err := New(Config{Workspace: workspace, DataDir: filepath.Join(root, "data"), Remote: "file://" + bare})
	if err != nil {
		t.Fatal(err)
	}
	if err = manager.Sync(context.Background()); err == nil || !strings.Contains(err.Error(), "differs from the Git remote") {
		t.Fatalf("expected preserved import conflict, got %v", err)
	}
	if body, err := os.ReadFile(localPath); err != nil || string(body) != "local: true\n" {
		t.Fatalf("local file lost: %q %v", body, err)
	}
	if got := gitAt(t, bare, "log", "--format=%s", "-1"); got != "seed" {
		t.Fatalf("remote history changed: %q", got)
	}
}
