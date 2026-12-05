package client

import (
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/Nigh/HomeLabDock/internal/protocol"
	"github.com/creack/pty"
)

const maxTerminalSessions = 4

var terminalUserPattern = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9._-]{0,31}$`)

func validateTerminalSSHConfig(cfg Config) error {
	if cfg.SSHKnownHosts == "" {
		if cfg.SSHIdentity != "" {
			return errors.New("SSH identity requires a configured known_hosts file")
		}
		return nil
	}
	if !filepath.IsAbs(cfg.SSHKnownHosts) || len(cfg.SSHKnownHosts) > 4096 {
		return errors.New("SSH known_hosts path must be absolute and no longer than 4096 bytes")
	}
	info, err := os.Lstat(cfg.SSHKnownHosts)
	if err != nil || !info.Mode().IsRegular() || info.Size() == 0 || info.Mode().Perm()&0022 != 0 {
		return errors.New("SSH known_hosts must be a non-empty regular, non-symlink file that is not group- or world-writable")
	}
	if cfg.SSHIdentity != "" {
		if !filepath.IsAbs(cfg.SSHIdentity) || len(cfg.SSHIdentity) > 4096 {
			return errors.New("SSH identity path must be absolute and no longer than 4096 bytes")
		}
		info, err = os.Lstat(cfg.SSHIdentity)
		if err != nil || !info.Mode().IsRegular() || info.Mode().Perm()&0077 != 0 || info.Mode().Perm()&0400 == 0 {
			return errors.New("SSH identity must be a regular, non-symlink file with mode 0600 or stricter")
		}
	}
	if _, err = exec.LookPath("ssh"); err != nil {
		return errors.New("OpenSSH client is required when terminal host-key verification is configured")
	}
	return nil
}

func terminalSSHArgs(cfg Config, user string) ([]string, error) {
	if !terminalUserPattern.MatchString(user) {
		return nil, errors.New("invalid SSH username")
	}
	if cfg.SSHKnownHosts == "" {
		return nil, errors.New("SSH known_hosts is not configured")
	}
	host, port, err := net.SplitHostPort(cfg.SSH)
	if err != nil || host == "" || strings.ContainsAny(host, " \t\r\n/\\@") {
		return nil, errors.New("invalid configured SSH target")
	}
	if port == "" || strings.Trim(port, "0123456789") != "" {
		return nil, errors.New("configured SSH port is invalid")
	}
	parsedPort, err := strconv.ParseUint(port, 10, 16)
	if err != nil || parsedPort == 0 {
		return nil, errors.New("configured SSH port is invalid")
	}
	if strings.Contains(host, ":") {
		host = "[" + host + "]"
	}
	args := []string{
		"-F", "/dev/null", "-tt", "-p", port, "-l", user,
		"-o", "StrictHostKeyChecking=yes",
		"-o", "UserKnownHostsFile=" + cfg.SSHKnownHosts,
		"-o", "GlobalKnownHostsFile=/dev/null",
		"-o", "BatchMode=no",
		"-o", "ConnectTimeout=10",
		"-o", "ServerAliveInterval=30",
		"-o", "ServerAliveCountMax=3",
		"-o", "ClearAllForwardings=yes",
		"-o", "PermitLocalCommand=no",
		"-o", "ProxyCommand=none",
		"-o", "ProxyJump=none",
		"-o", "CanonicalizeHostname=no",
	}
	if cfg.SSHIdentity != "" {
		args = append(args, "-i", cfg.SSHIdentity, "-o", "IdentitiesOnly=yes")
	}
	return append(args, "--", host), nil
}

func (c *Client) handleTerminalStream(ctx context.Context, stream net.Conn, request protocol.TerminalOpenRequest) error {
	if request.Type != "terminal_open" || !protocol.HasFeature(c.negotiatedFeatures, protocol.CapabilityTerminalPTY) {
		return writeTerminalOpenResponse(stream, "terminal_failed", "terminal capability was not negotiated")
	}
	if request.Columns < 20 || request.Columns > 300 || request.Rows < 5 || request.Rows > 100 {
		return writeTerminalOpenResponse(stream, "terminal_failed", "invalid terminal dimensions")
	}
	args, err := terminalSSHArgs(c.cfg, request.User)
	if err != nil {
		return writeTerminalOpenResponse(stream, "terminal_failed", err.Error())
	}
	select {
	case c.terminalSlots <- struct{}{}:
		defer func() { <-c.terminalSlots }()
	default:
		return writeTerminalOpenResponse(stream, "terminal_failed", "Client terminal session limit reached")
	}
	sessionCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	cmd := exec.CommandContext(sessionCtx, "ssh", args...)
	cmd.Env = terminalSSHEnvironment()
	cmd.WaitDelay = 2 * time.Second
	master, err := pty.StartWithSize(cmd, &pty.Winsize{Cols: request.Columns, Rows: request.Rows})
	if err != nil {
		return writeTerminalOpenResponse(stream, "terminal_failed", err.Error())
	}
	defer master.Close()
	waitDone := make(chan error, 1)
	go func() { waitDone <- cmd.Wait() }()
	if err = json.NewEncoder(stream).Encode(protocol.TerminalOpenResponse{Type: "terminal_ready"}); err != nil {
		cancel()
		_ = master.Close()
		<-waitDone
		return err
	}
	return relayTerminalSession(sessionCtx, cancel, stream, master, waitDone)
}

func writeTerminalOpenResponse(stream net.Conn, responseType, message string) error {
	return json.NewEncoder(stream).Encode(protocol.TerminalOpenResponse{Type: responseType, Error: truncateError(message, 256)})
}

func terminalSSHEnvironment() []string {
	env := []string{"PATH=" + os.Getenv("PATH"), "TERM=xterm-256color"}
	for _, key := range []string{"HOME", "SSH_AUTH_SOCK", "LANG"} {
		if value := os.Getenv(key); value != "" {
			env = append(env, key+"="+value)
		}
	}
	return env
}

func relayTerminalSession(ctx context.Context, cancel context.CancelFunc, stream net.Conn, master *os.File, waitDone <-chan error) error {
	outputDone := make(chan error, 1)
	inputDone := make(chan error, 1)
	go func() { outputDone <- copyTerminalOutput(master, stream) }()
	go func() { inputDone <- readTerminalInput(stream, master) }()
	var outputErr, inputErr, sessionErr error
	outputFinished, inputFinished := false, false
	select {
	case outputErr = <-outputDone:
		outputFinished = true
	case inputErr = <-inputDone:
		inputFinished = true
	case <-ctx.Done():
		sessionErr = ctx.Err()
	}
	cancel()
	_ = stream.Close()
	_ = master.Close()
	if !outputFinished {
		outputErr = <-outputDone
	}
	if !inputFinished {
		inputErr = <-inputDone
	}
	<-waitDone
	if sessionErr != nil {
		return sessionErr
	}
	for _, err := range []error{outputErr, inputErr} {
		if err == nil || errors.Is(err, io.EOF) || errors.Is(err, io.ErrClosedPipe) || errors.Is(err, syscall.EIO) || errors.Is(err, net.ErrClosed) || errors.Is(err, os.ErrClosed) {
			continue
		}
		return err
	}
	return nil
}

func copyTerminalOutput(master *os.File, stream net.Conn) error {
	buffer := make([]byte, 32<<10)
	for {
		count, err := master.Read(buffer)
		if count > 0 {
			if writeErr := protocol.WriteTerminalFrame(stream, protocol.TerminalFrameOutput, buffer[:count]); writeErr != nil {
				return writeErr
			}
		}
		if err != nil {
			if errors.Is(err, io.EOF) || errors.Is(err, syscall.EIO) {
				return protocol.WriteTerminalFrame(stream, protocol.TerminalFrameExit, nil)
			}
			return err
		}
	}
}

func readTerminalInput(stream net.Conn, master *os.File) error {
	for {
		frame, err := protocol.ReadTerminalFrame(stream)
		if err != nil {
			return err
		}
		switch frame.Type {
		case protocol.TerminalFrameInput:
			if err = writeTerminalBytes(master, frame.Payload); err != nil {
				return err
			}
		case protocol.TerminalFrameResize:
			if len(frame.Payload) != 4 {
				return errors.New("invalid terminal resize frame")
			}
			dimensions := protocol.TerminalResize{Columns: binary.BigEndian.Uint16(frame.Payload[:2]), Rows: binary.BigEndian.Uint16(frame.Payload[2:])}
			if dimensions.Columns < 20 || dimensions.Columns > 300 || dimensions.Rows < 5 || dimensions.Rows > 100 {
				return errors.New("terminal resize is outside the allowed dimensions")
			}
			if err = pty.Setsize(master, &pty.Winsize{Cols: dimensions.Columns, Rows: dimensions.Rows}); err != nil {
				return err
			}
		case protocol.TerminalFrameClose:
			if len(frame.Payload) != 0 {
				return errors.New("invalid terminal close frame")
			}
			return nil
		default:
			return fmt.Errorf("unexpected terminal frame type %d", frame.Type)
		}
	}
}

func writeTerminalBytes(writer io.Writer, data []byte) error {
	for len(data) > 0 {
		written, err := writer.Write(data)
		if err != nil {
			return err
		}
		if written == 0 {
			return io.ErrShortWrite
		}
		data = data[written:]
	}
	return nil
}
