package client

import (
	"context"
	"encoding/binary"
	"encoding/json"
	"io"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Nigh/HomeLabDock/internal/protocol"
)

func TestHandleTerminalStreamRelaysPTYInputOutputAndResize(t *testing.T) {
	binDir := t.TempDir()
	fakeSSH := filepath.Join(binDir, "ssh")
	script := "#!/bin/sh\nprintf 'PTY_READY\\r\\n'\nIFS= read -r line\nprintf 'PTY_INPUT:%s\\r\\n' \"$line\"\n"
	if err := os.WriteFile(fakeSSH, []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", binDir+string(os.PathListSeparator)+os.Getenv("PATH"))

	client := &Client{
		cfg:                Config{SSH: "127.0.0.1:22", SSHKnownHosts: "/trusted/known_hosts"},
		terminalSlots:      make(chan struct{}, 1),
		negotiatedFeatures: []string{protocol.CapabilityTerminalPTY},
	}
	clientSide, browserSide := net.Pipe()
	defer browserSide.Close()
	defer clientSide.Close()
	if err := browserSide.SetDeadline(time.Now().Add(10 * time.Second)); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() {
		done <- client.handleTerminalStream(context.Background(), clientSide, protocol.TerminalOpenRequest{
			Type: "terminal_open", User: "ops", Columns: 80, Rows: 24,
		})
	}()
	line, err := readTerminalTestLine(browserSide, 4096)
	if err != nil {
		t.Fatal(err)
	}
	var response protocol.TerminalOpenResponse
	if err = json.Unmarshal(line, &response); err != nil || response.Type != "terminal_ready" {
		t.Fatalf("terminal handshake = %q, err = %v", line, err)
	}
	var output strings.Builder
	readOutput := func(want string) {
		t.Helper()
		for !strings.Contains(output.String(), want) {
			frame, readErr := protocol.ReadTerminalFrame(browserSide)
			if readErr != nil {
				t.Fatalf("read terminal frame: %v; output=%q", readErr, output.String())
			}
			if frame.Type != protocol.TerminalFrameOutput {
				t.Fatalf("terminal frame type %d before %q; output=%q", frame.Type, want, output.String())
			}
			_, _ = output.Write(frame.Payload)
		}
	}
	readOutput("PTY_READY")
	var resize [4]byte
	binary.BigEndian.PutUint16(resize[:2], 100)
	binary.BigEndian.PutUint16(resize[2:], 30)
	if err = protocol.WriteTerminalFrame(browserSide, protocol.TerminalFrameResize, resize[:]); err != nil {
		t.Fatal(err)
	}
	if err = protocol.WriteTerminalFrame(browserSide, protocol.TerminalFrameInput, []byte("test-line\n")); err != nil {
		t.Fatal(err)
	}
	readOutput("PTY_INPUT:test-line")
	frame, err := protocol.ReadTerminalFrame(browserSide)
	if err != nil || frame.Type != protocol.TerminalFrameExit {
		t.Fatalf("terminal exit frame = %+v, err = %v", frame, err)
	}
	select {
	case err = <-done:
		if err != nil {
			t.Fatalf("terminal session returned error: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("Client terminal session did not finish")
	}
	if len(client.terminalSlots) != 0 {
		t.Fatal("Client terminal session slot was not released")
	}
}

func readTerminalTestLine(reader io.Reader, max int) ([]byte, error) {
	line := make([]byte, 0, 128)
	var next [1]byte
	for len(line) < max {
		if _, err := io.ReadFull(reader, next[:]); err != nil {
			return nil, err
		}
		if next[0] == '\n' {
			return line, nil
		}
		line = append(line, next[0])
	}
	return nil, io.ErrShortBuffer
}
