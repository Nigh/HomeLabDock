package server

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"
)

func (s *Server) StartWorkspaceSSH(ctx context.Context) error {
	keysPath := serverEnv("HOMELABDOCK_ADMIN_SSH_KEYS", filepath.Join(filepath.Dir(s.workspacePath), "credentials", "admin_authorized_keys"))
	keysPath, err := filepath.Abs(keysPath)
	if err != nil {
		return err
	}
	info, err := os.Lstat(keysPath)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	if !info.Mode().IsRegular() || info.Mode()&os.ModeSymlink != 0 || info.Mode().Perm()&0022 != 0 {
		return errors.New("administrator SSH key file must be regular and not group/world writable")
	}
	if stat, ok := info.Sys().(*syscall.Stat_t); ok && int(stat.Uid) != os.Getuid() {
		return errors.New("administrator SSH key file must be owned by the Server user")
	}
	content, err := os.ReadFile(keysPath)
	if err != nil {
		return err
	}
	if strings.TrimSpace(string(content)) == "" {
		return nil
	}
	port := 2222
	if configured := os.Getenv("HOMELABDOCK_ADMIN_SSH_PORT"); configured != "" {
		port, err = strconv.Atoi(configured)
		if err != nil || port < 1024 || port > 65535 {
			return errors.New("HOMELABDOCK_ADMIN_SSH_PORT must be between 1024 and 65535")
		}
	}
	credentialsDir, err := ensureWorkspaceDir(filepath.Dir(s.workspacePath), "credentials")
	if err != nil {
		return err
	}
	if err = validateWorkspaceSSHDir(credentialsDir); err != nil {
		return err
	}
	workspacePath, err := filepath.Abs(s.workspacePath)
	if err != nil {
		return err
	}
	if !pathOutsideWorkspace(workspacePath, keysPath) {
		return errors.New("administrator SSH keys must remain outside the synchronized workspace")
	}
	hostKey := filepath.Join(credentialsDir, "workspace_ssh_host_ed25519_key")
	if _, err = os.Lstat(hostKey); errors.Is(err, os.ErrNotExist) {
		if output, keyErr := exec.Command("ssh-keygen", "-q", "-t", "ed25519", "-N", "", "-f", hostKey).CombinedOutput(); keyErr != nil {
			return fmt.Errorf("generate workspace SSH host key: %w: %s", keyErr, strings.TrimSpace(string(output)))
		}
	} else if err != nil {
		return err
	}
	if err = validateWorkspaceSSHKey(hostKey); err != nil {
		return err
	}
	serverURL, err := workspaceServerURL()
	if err != nil {
		return err
	}
	tokenFile, err := filepath.Abs(filepath.Join(s.dataDir, "config", "admin-token.json"))
	if err != nil {
		return err
	}
	runtimeDir, err := ensureWorkspaceDir(filepath.Dir(s.workspacePath), "runtime")
	if err != nil {
		return err
	}
	configPath := filepath.Join(credentialsDir, "workspace_sshd_config")
	config := fmt.Sprintf("Port %d\nListenAddress 0.0.0.0\nHostKey %q\nPidFile %q\n", port, hostKey, filepath.Join(runtimeDir, "workspace_sshd.pid")) +
		"PasswordAuthentication no\nKbdInteractiveAuthentication no\nPubkeyAuthentication yes\nPermitRootLogin no\nStrictModes yes\n" +
		"AllowUsers homelabdock\nAuthorizedKeysFile " + strconv.Quote(keysPath) + "\nSetEnv HOMELABDOCK_SERVER=" + strconv.Quote(serverURL) + " HOMELABDOCK_ADMIN_TOKEN_FILE=" + strconv.Quote(tokenFile) + " SOPS_AGE_KEY_FILE=" + strconv.Quote(filepath.Join(credentialsDir, "age-identity.txt")) + "\n" +
		"AllowTcpForwarding no\nAllowAgentForwarding no\nPermitTunnel no\nX11Forwarding no\nSubsystem sftp internal-sftp\n"
	if err = writeAtomic(configPath, []byte(config)); err != nil {
		return err
	}
	if output, checkErr := exec.Command("/usr/sbin/sshd", "-t", "-f", configPath).CombinedOutput(); checkErr != nil {
		return fmt.Errorf("validate workspace SSH configuration: %w: %s", checkErr, strings.TrimSpace(string(output)))
	}
	sshCtx, cancel := context.WithCancel(ctx)
	cmd := exec.CommandContext(sshCtx, "/usr/sbin/sshd", "-D", "-e", "-f", configPath)
	cmd.Env = make([]string, 0, len(os.Environ()))
	for _, value := range os.Environ() {
		if !strings.HasPrefix(value, "HOMELABDOCK_ADMIN_TOKEN=") {
			cmd.Env = append(cmd.Env, value)
		}
	}
	cmd.Stdout, cmd.Stderr = os.Stderr, os.Stderr
	if err = cmd.Start(); err != nil {
		cancel()
		return fmt.Errorf("start workspace SSH service: %w", err)
	}
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	s.workspaceSSHCancel, s.workspaceSSHDone = cancel, done
	deadline := time.NewTimer(5 * time.Second)
	defer deadline.Stop()
	ticker := time.NewTicker(25 * time.Millisecond)
	defer ticker.Stop()
	for {
		conn, dialErr := net.DialTimeout("tcp", net.JoinHostPort("127.0.0.1", strconv.Itoa(port)), 100*time.Millisecond)
		if dialErr == nil {
			_ = conn.Close()
			s.log.Info("administrator workspace SSH listening", "port", port)
			return nil
		}
		select {
		case processErr := <-done:
			cancel()
			if processErr == nil {
				return errors.New("workspace SSH service exited during startup")
			}
			return fmt.Errorf("workspace SSH service exited during startup: %w", processErr)
		case <-deadline.C:
			cancel()
			return errors.New("workspace SSH service did not listen within five seconds")
		case <-ctx.Done():
			cancel()
			return ctx.Err()
		case <-ticker.C:
		}
	}
}

func workspaceServerURL() (string, error) {
	address := serverEnv("HOMELABDOCK_ADDR", ":8080")
	host, port, err := net.SplitHostPort(address)
	if err != nil {
		return "", fmt.Errorf("derive workspace Server URL from HOMELABDOCK_ADDR: %w", err)
	}
	portNumber, err := strconv.Atoi(port)
	if err != nil || portNumber < 1 || portNumber > 65535 {
		return "", errors.New("HOMELABDOCK_ADDR must use a valid TCP port for workspace SSH")
	}
	if host == "" {
		host = "127.0.0.1"
	} else if ip := net.ParseIP(host); ip != nil && ip.IsUnspecified() {
		if ip.To4() == nil {
			host = "::1"
		} else {
			host = "127.0.0.1"
		}
	}
	return (&url.URL{Scheme: "http", Host: net.JoinHostPort(host, port)}).String(), nil
}

func validateWorkspaceSSHDir(path string) error {
	info, err := os.Lstat(path)
	if err != nil {
		return err
	}
	if !info.IsDir() || info.Mode()&os.ModeSymlink != 0 || info.Mode().Perm()&0022 != 0 {
		return errors.New("workspace SSH credentials directory must be a private, non-writable-by-others directory")
	}
	if stat, ok := info.Sys().(*syscall.Stat_t); ok && int(stat.Uid) != os.Getuid() {
		return errors.New("workspace SSH credentials directory must be owned by the Server user")
	}
	return nil
}

func validateWorkspaceSSHKey(path string) error {
	info, err := os.Lstat(path)
	if err != nil {
		return err
	}
	if !info.Mode().IsRegular() || info.Mode()&os.ModeSymlink != 0 || info.Mode().Perm()&0077 != 0 {
		return errors.New("workspace SSH host key must be a private regular file")
	}
	if stat, ok := info.Sys().(*syscall.Stat_t); ok && int(stat.Uid) != os.Getuid() {
		return errors.New("workspace SSH host key must be owned by the Server user")
	}
	return nil
}

func pathOutsideWorkspace(workspace, path string) bool {
	rel, err := filepath.Rel(workspace, path)
	return err == nil && (rel == ".." || strings.HasPrefix(rel, ".."+string(os.PathSeparator)))
}
