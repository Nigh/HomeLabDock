package server

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/Nigh/HomeLabDock/internal/hub"
	"github.com/creack/pty"
	"github.com/gorilla/websocket"
)

var terminalNodePattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,127}$`)
var terminalUserPattern = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9._-]{0,31}$`)

type terminalControl struct {
	Type string `json:"type"`
	Cols uint16 `json:"cols"`
	Rows uint16 `json:"rows"`
}

func (s *Server) terminal(w http.ResponseWriter, r *http.Request) {
	if !s.authed(r) {
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return
	}
	if !s.sameOrigin(r) {
		http.Error(w, "origin rejected", http.StatusForbidden)
		return
	}
	node, user := r.URL.Query().Get("node"), r.URL.Query().Get("user")
	port, err := hub.ParsePort(r.URL.Query().Get("port"))
	if !terminalNodePattern.MatchString(node) || !terminalUserPattern.MatchString(user) || err != nil {
		http.Error(w, "invalid terminal target", http.StatusBadRequest)
		return
	}
	knownHosts := os.Getenv("HOMELABDOCK_TERMINAL_KNOWN_HOSTS")
	if knownHosts == "" {
		accessDir := filepath.Join(s.workspacePath, "access")
		accessInfo, accessErr := os.Lstat(accessDir)
		if accessErr != nil || !accessInfo.IsDir() || accessInfo.Mode()&os.ModeSymlink != 0 {
			http.Error(w, "SSH access directory is unavailable", http.StatusServiceUnavailable)
			return
		}
		knownHosts = filepath.Join(s.workspacePath, "access", "known_hosts")
	}
	info, err := os.Lstat(knownHosts)
	if err != nil || !info.Mode().IsRegular() {
		http.Error(w, "SSH known_hosts file is unavailable; add the verified host key under workspace access/known_hosts", http.StatusServiceUnavailable)
		return
	}
	if _, err = exec.LookPath("ssh"); err != nil {
		http.Error(w, "OpenSSH client is unavailable", http.StatusServiceUnavailable)
		return
	}
	labctl, err := exec.LookPath(s.terminalLabctlPath)
	if err != nil {
		http.Error(w, "labctl is unavailable in the Server container", http.StatusServiceUnavailable)
		return
	}
	identity := os.Getenv("HOMELABDOCK_TERMINAL_IDENTITY")
	if identity != "" {
		keyInfo, keyErr := os.Lstat(identity)
		if keyErr != nil || !keyInfo.Mode().IsRegular() || keyInfo.Mode().Perm()&0077 != 0 || keyInfo.Mode().Perm()&0400 == 0 {
			http.Error(w, "configured terminal SSH identity must be a regular file with mode 0600 or stricter", http.StatusServiceUnavailable)
			return
		}
	}
	select {
	case s.terminalSlots <- struct{}{}:
		defer func() { <-s.terminalSlots }()
	default:
		http.Error(w, "terminal session limit reached", http.StatusTooManyRequests)
		return
	}
	conn, err := terminalUpgrader.Upgrade(w, r, nil)
	if err != nil {
		return
	}
	defer conn.Close()
	ctx, cancel := context.WithCancel(r.Context())
	defer cancel()

	proxy := shellQuote(labctl) + " dial " + shellQuote(node) + " %p"
	args := []string{
		"-F", "/dev/null", "-tt", "-p", strconv.Itoa(int(port)),
		"-o", "RequestTTY=force", "-o", "StrictHostKeyChecking=yes",
		"-o", "UserKnownHostsFile=" + knownHosts, "-o", "HostKeyAlias=" + node,
		"-o", "ConnectTimeout=10", "-o", "ServerAliveInterval=30", "-o", "ServerAliveCountMax=3",
		"-o", "ProxyCommand=" + proxy,
	}
	if identity != "" {
		args = append(args, "-i", identity)
	}
	args = append(args, user+"@"+node)
	cmd := exec.CommandContext(ctx, "ssh", args...)
	cmd.Env = withEnv(os.Environ(), "HOMELABDOCK_SERVER", s.terminalServerURL)
	cmd.Env = withEnv(cmd.Env, "HOMELABDOCK_ADMIN_TOKEN", s.adminTokenValue())
	cmd.WaitDelay = 2 * time.Second
	master, err := pty.StartWithSize(cmd, &pty.Winsize{Cols: 80, Rows: 24})
	if err != nil {
		s.log.Error("OpenSSH terminal failed to start", "error", err)
		_ = conn.WriteMessage(websocket.TextMessage, []byte("Could not start OpenSSH: "+err.Error()))
		return
	}
	target := fmt.Sprintf("%s@%s:%d", user, node, port)
	s.recordAudit("ssh.terminal.opened", target, "success")
	defer s.recordAudit("ssh.terminal.closed", target, "closed")

	outputDone := make(chan error, 1)
	inputDone := make(chan error, 1)
	go func() {
		buf := make([]byte, 32<<10)
		for {
			n, readErr := master.Read(buf)
			if n > 0 {
				_ = conn.SetWriteDeadline(time.Now().Add(15 * time.Second))
				if writeErr := conn.WriteMessage(websocket.BinaryMessage, buf[:n]); writeErr != nil {
					outputDone <- writeErr
					return
				}
			}
			if readErr != nil {
				outputDone <- readErr
				return
			}
		}
	}()
	go func() { inputDone <- terminalInput(conn, master) }()
	waitDone := make(chan error, 1)
	go func() { waitDone <- cmd.Wait() }()

	select {
	case <-ctx.Done():
	case <-inputDone:
	case <-outputDone:
	case <-waitDone:
		drain := time.NewTimer(2 * time.Second)
		select {
		case <-outputDone:
		case <-drain.C:
		}
		drain.Stop()
	}
	cancel()
	_ = master.Close()
	_ = conn.WriteControl(websocket.CloseMessage, websocket.FormatCloseMessage(websocket.CloseNormalClosure, "session closed"), time.Now().Add(time.Second))
}

var terminalUpgrader = websocket.Upgrader{ReadBufferSize: 4096, WriteBufferSize: 32 << 10, CheckOrigin: func(r *http.Request) bool {
	origin := r.Header.Get("Origin")
	return origin == "" || strings.EqualFold(strings.TrimPrefix(strings.TrimPrefix(origin, "https://"), "http://"), r.Host)
}}

func terminalInput(conn *websocket.Conn, terminal *os.File) error {
	conn.SetReadLimit(1 << 20)
	for {
		kind, data, err := conn.ReadMessage()
		if err != nil {
			return err
		}
		switch kind {
		case websocket.BinaryMessage:
			if _, err = terminal.Write(data); err != nil {
				return err
			}
		case websocket.TextMessage:
			var control terminalControl
			if json.Unmarshal(data, &control) != nil {
				continue
			}
			if control.Type == "resize" && control.Cols >= 2 && control.Cols <= 500 && control.Rows >= 2 && control.Rows <= 200 {
				if err = pty.Setsize(terminal, &pty.Winsize{Cols: control.Cols, Rows: control.Rows}); err != nil {
					return err
				}
			}
		}
	}
}

func shellQuote(value string) string {
	return "'" + strings.ReplaceAll(value, "'", "'\\''") + "'"
}

func withEnv(env []string, key, value string) []string {
	out := make([]string, 0, len(env)+1)
	prefix := key + "="
	for _, item := range env {
		if !strings.HasPrefix(item, prefix) {
			out = append(out, item)
		}
	}
	return append(out, prefix+value)
}
