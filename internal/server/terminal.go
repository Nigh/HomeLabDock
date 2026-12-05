package server

import (
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"regexp"
	"strings"
	"time"

	"github.com/Nigh/HomeLabDock/internal/protocol"
	"github.com/gorilla/websocket"
)

var terminalNodePattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,127}$`)
var terminalUserPattern = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9._-]{0,31}$`)

type terminalControl struct {
	Type string `json:"type"`
	Cols uint16 `json:"cols"`
	Rows uint16 `json:"rows"`
}

func (s *Server) nodeTerminal(w http.ResponseWriter, r *http.Request) {
	if !s.authed(r) {
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return
	}
	if !s.sameOrigin(r) {
		http.Error(w, "origin rejected", http.StatusForbidden)
		return
	}
	nodeID, user := r.PathValue("id"), r.URL.Query().Get("user")
	if !terminalNodePattern.MatchString(nodeID) || !terminalUserPattern.MatchString(user) {
		http.Error(w, "invalid terminal target", http.StatusBadRequest)
		return
	}
	select {
	case s.terminalSlots <- struct{}{}:
		defer func() { <-s.terminalSlots }()
	default:
		http.Error(w, "terminal session limit reached", http.StatusTooManyRequests)
		return
	}
	ctx, cancel := context.WithCancel(r.Context())
	defer cancel()
	terminal, err := s.hub.OpenTerminal(ctx, nodeID, user, 80, 24)
	if err != nil {
		http.Error(w, "terminal session unavailable: "+err.Error(), http.StatusBadGateway)
		return
	}
	conn, err := terminalUpgrader.Upgrade(w, r, nil)
	if err != nil {
		_ = terminal.Close()
		return
	}
	defer conn.Close()
	defer terminal.Close()
	target := nodeID + "/" + user
	s.recordAudit("ssh.terminal.opened", target, "success")
	defer s.recordAudit("ssh.terminal.closed", target, "closed")

	conn.SetReadLimit(protocol.MaxTerminalFramePayload)
	_ = conn.SetReadDeadline(time.Now().Add(60 * time.Second))
	conn.SetPongHandler(func(string) error {
		return conn.SetReadDeadline(time.Now().Add(60 * time.Second))
	})
	pingStop := make(chan struct{})
	pingDone := make(chan struct{})
	go func() {
		defer close(pingDone)
		ticker := time.NewTicker(25 * time.Second)
		defer ticker.Stop()
		for {
			select {
			case <-pingStop:
				return
			case <-ticker.C:
				if err := conn.WriteControl(websocket.PingMessage, nil, time.Now().Add(5*time.Second)); err != nil {
					return
				}
			}
		}
	}()
	finished := make(chan error, 2)
	go func() { finished <- relayTerminalOutput(conn, terminal) }()
	go func() { finished <- relayTerminalInput(conn, terminal) }()
	received := false
	select {
	case <-ctx.Done():
	case <-finished:
		received = true
	}
	cancel()
	close(pingStop)
	<-pingDone
	_ = conn.Close()
	_ = terminal.Close()
	if !received {
		<-finished
	}
	<-finished
}

var terminalUpgrader = websocket.Upgrader{ReadBufferSize: 4096, WriteBufferSize: 32 << 10, CheckOrigin: func(r *http.Request) bool {
	origin := r.Header.Get("Origin")
	return origin == "" || strings.EqualFold(strings.TrimPrefix(strings.TrimPrefix(origin, "https://"), "http://"), r.Host)
}}

func relayTerminalInput(conn *websocket.Conn, terminal net.Conn) error {
	for {
		kind, data, err := conn.ReadMessage()
		if err != nil {
			return err
		}
		switch kind {
		case websocket.BinaryMessage:
			if err = protocol.WriteTerminalFrame(terminal, protocol.TerminalFrameInput, data); err != nil {
				return err
			}
		case websocket.TextMessage:
			var control terminalControl
			if err = json.Unmarshal(data, &control); err != nil {
				return errors.New("invalid terminal control message")
			}
			switch control.Type {
			case "ping":
				continue
			case "resize":
				if control.Cols < 20 || control.Cols > 300 || control.Rows < 5 || control.Rows > 100 {
					return errors.New("terminal resize is outside the allowed dimensions")
				}
				var payload [4]byte
				binary.BigEndian.PutUint16(payload[:2], control.Cols)
				binary.BigEndian.PutUint16(payload[2:], control.Rows)
				if err = protocol.WriteTerminalFrame(terminal, protocol.TerminalFrameResize, payload[:]); err != nil {
					return err
				}
			default:
				return errors.New("unsupported terminal control message")
			}
		default:
			return errors.New("unsupported terminal WebSocket message type")
		}
	}
}

func relayTerminalOutput(conn *websocket.Conn, terminal net.Conn) error {
	for {
		frame, err := protocol.ReadTerminalFrame(terminal)
		if err != nil {
			return err
		}
		_ = conn.SetWriteDeadline(time.Now().Add(15 * time.Second))
		switch frame.Type {
		case protocol.TerminalFrameOutput:
			if err = conn.WriteMessage(websocket.BinaryMessage, frame.Payload); err != nil {
				return err
			}
		case protocol.TerminalFrameExit:
			if len(frame.Payload) != 0 {
				return errors.New("invalid terminal exit frame")
			}
			return conn.WriteMessage(websocket.TextMessage, []byte(`{"type":"exit"}`))
		default:
			return errors.New("unexpected Client terminal frame")
		}
	}
}
