package hub

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"sync"
	"time"

	"github.com/Nigh/HomeLabDock/internal/protocol"
)

func (h *Hub) OpenTerminal(ctx context.Context, nodeID, user string, columns, rows uint16) (net.Conn, error) {
	if columns < 20 || columns > 300 || rows < 5 || rows > 100 {
		return nil, errors.New("invalid terminal dimensions")
	}
	h.mu.RLock()
	node := h.nodes[nodeID]
	h.mu.RUnlock()
	if node == nil {
		return nil, fmt.Errorf("node %q is offline", nodeID)
	}
	if !protocol.HasFeature(node.features, protocol.CapabilityTerminalPTY) {
		return nil, errors.New("Client did not negotiate terminal_pty_v1")
	}
	select {
	case node.streams <- struct{}{}:
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	release := func() { <-node.streams }
	stream, err := node.mux.OpenStream()
	if err != nil {
		release()
		return nil, fmt.Errorf("open terminal stream: %w", err)
	}
	keepStream := false
	defer func() {
		if !keepStream {
			_ = stream.Close()
			release()
		}
	}()
	watchDone := make(chan struct{})
	defer close(watchDone)
	go func() {
		select {
		case <-ctx.Done():
			_ = stream.Close()
		case <-watchDone:
		}
	}()
	deadline := time.Now().Add(15 * time.Second)
	if contextDeadline, ok := ctx.Deadline(); ok && contextDeadline.Before(deadline) {
		deadline = contextDeadline
	}
	_ = stream.SetDeadline(deadline)
	request := protocol.TerminalOpenRequest{Type: "terminal_open", User: user, Columns: columns, Rows: rows}
	if err = json.NewEncoder(stream).Encode(request); err != nil {
		return nil, err
	}
	responseLine, err := readTerminalOpenLine(stream, 4096)
	if err != nil {
		return nil, fmt.Errorf("read Client terminal response: %w", err)
	}
	var response protocol.TerminalOpenResponse
	if err = json.Unmarshal(responseLine, &response); err != nil || response.Type == "" {
		return nil, errors.New("invalid Client terminal response")
	}
	if response.Type != "terminal_ready" {
		if response.Error != "" {
			return nil, errors.New(response.Error)
		}
		return nil, errors.New("Client rejected the terminal session")
	}
	if err = ctx.Err(); err != nil {
		return nil, err
	}
	_ = stream.SetDeadline(time.Time{})
	keepStream = true
	return &terminalSessionConn{Conn: stream, release: release}, nil
}

func readTerminalOpenLine(reader io.Reader, max int) ([]byte, error) {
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
	return nil, errors.New("Client terminal response exceeds size limit")
}

type terminalSessionConn struct {
	net.Conn
	release  func()
	once     sync.Once
	closeErr error
}

func (c *terminalSessionConn) Close() error {
	c.once.Do(func() {
		c.closeErr = c.Conn.Close()
		c.release()
	})
	return c.closeErr
}
