package client

import (
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func TestTerminalSSHArgsUseOnlyConfiguredEndpoint(t *testing.T) {
	cfg := Config{SSH: "ssh.example:2222", SSHKnownHosts: "/run/ssh/known_hosts", SSHIdentity: "/run/ssh/id_ed25519"}
	args, err := terminalSSHArgs(cfg, "ops")
	if err != nil {
		t.Fatal(err)
	}
	if got := args[len(args)-2:]; !reflect.DeepEqual(got, []string{"--", "ssh.example"}) {
		t.Fatalf("destination arguments = %q", got)
	}
	joined := strings.Join(args, " ")
	for _, required := range []string{"-p 2222", "-l ops", "StrictHostKeyChecking=yes", "UserKnownHostsFile=/run/ssh/known_hosts", "GlobalKnownHostsFile=/dev/null", "ProxyCommand=none", "ProxyJump=none", "-i /run/ssh/id_ed25519", "IdentitiesOnly=yes"} {
		if !strings.Contains(joined, required) {
			t.Errorf("SSH arguments %q do not include %q", joined, required)
		}
	}
	for _, forbidden := range []string{"ProxyCommand=ssh", "ProxyJump=ssh", "-L ", "-R ", "-D "} {
		if strings.Contains(joined, forbidden) {
			t.Errorf("SSH arguments unexpectedly include %q: %s", forbidden, joined)
		}
	}
}

func TestTerminalSSHArgsRejectUntrustedUserAndTarget(t *testing.T) {
	cfg := Config{SSH: "ssh.example:22", SSHKnownHosts: "/run/ssh/known_hosts"}
	for _, user := range []string{"", "-oProxyCommand=evil", "ops@other-host", "bad user", "ops\nuser", strings.Repeat("a", 33)} {
		if _, err := terminalSSHArgs(cfg, user); err == nil {
			t.Errorf("accepted invalid SSH username %q", user)
		}
	}
	for _, target := range []string{"ssh.example", "ssh.example:0", "ssh.example:65536", "ssh.example:+22", "bad/host:22", "bad@host:22", "ssh.example:abc"} {
		cfg.SSH = target
		if _, err := terminalSSHArgs(cfg, "ops"); err == nil {
			t.Errorf("accepted invalid configured SSH target %q", target)
		}
	}
}

func TestValidateTerminalSSHConfigRequiresTrustedFiles(t *testing.T) {
	if _, err := exec.LookPath("ssh"); err != nil {
		t.Skip("OpenSSH client is unavailable")
	}
	dir := t.TempDir()
	knownHosts := filepath.Join(dir, "known_hosts")
	identity := filepath.Join(dir, "id_ed25519")
	if err := os.WriteFile(knownHosts, []byte("host ssh-ed25519 key\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(identity, []byte("private key"), 0400); err != nil {
		t.Fatal(err)
	}
	cfg := Config{SSHKnownHosts: knownHosts, SSHIdentity: identity}
	if err := validateTerminalSSHConfig(cfg); err != nil {
		t.Fatalf("valid terminal SSH configuration rejected: %v", err)
	}
	if err := os.WriteFile(knownHosts, nil, 0600); err != nil {
		t.Fatal(err)
	}
	if err := validateTerminalSSHConfig(cfg); err == nil {
		t.Fatal("empty known_hosts accepted")
	}
	if err := os.WriteFile(knownHosts, []byte("host ssh-ed25519 key\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(knownHosts, 0620); err != nil {
		t.Fatal(err)
	}
	if err := validateTerminalSSHConfig(cfg); err == nil {
		t.Fatal("group-writable known_hosts accepted")
	}
	if err := os.Chmod(knownHosts, 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(identity, 0640); err != nil {
		t.Fatal(err)
	}
	if err := validateTerminalSSHConfig(cfg); err == nil {
		t.Fatal("group-readable identity accepted")
	}
	if err := os.Chmod(identity, 0400); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(dir, "known_hosts_link")
	if err := os.Symlink(knownHosts, link); err != nil {
		t.Fatal(err)
	}
	cfg.SSHKnownHosts = link
	if err := validateTerminalSSHConfig(cfg); err == nil {
		t.Fatal("symlinked known_hosts accepted")
	}
}
