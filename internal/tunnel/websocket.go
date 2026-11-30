package tunnel

import (
	"bytes"
	"errors"
	"io"
	"net"
	"sync"
	"time"

	"github.com/gorilla/websocket"
	"github.com/hashicorp/yamux"
)

// WebSocketConn presents binary WebSocket messages as a byte stream for yamux.
type WebSocketConn struct {
	conn    *websocket.Conn
	writeMu sync.Mutex
	reader  io.Reader
}

func NewWebSocketConn(conn *websocket.Conn) *WebSocketConn { return &WebSocketConn{conn: conn} }

func (c *WebSocketConn) Read(p []byte) (int, error) {
	for {
		if c.reader == nil {
			t, b, err := c.conn.ReadMessage()
			if err != nil {
				return 0, err
			}
			if t != websocket.BinaryMessage {
				return 0, errors.New("unexpected non-binary websocket message")
			}
			c.reader = bytes.NewReader(b)
		}
		n, err := c.reader.Read(p)
		if err == io.EOF {
			c.reader = nil
			if n > 0 {
				return n, nil
			}
			continue
		}
		return n, err
	}
}

func (c *WebSocketConn) Write(p []byte) (int, error) {
	c.writeMu.Lock()
	defer c.writeMu.Unlock()
	if err := c.conn.WriteMessage(websocket.BinaryMessage, p); err != nil {
		return 0, err
	}
	return len(p), nil
}

func (c *WebSocketConn) Close() error { return c.conn.Close() }

// net.Conn deadlines are carried by yamux's own keepalive and stream deadlines.
func (c *WebSocketConn) LocalAddr() net.Addr              { return tunnelAddr("websocket") }
func (c *WebSocketConn) RemoteAddr() net.Addr             { return tunnelAddr("websocket") }
func (c *WebSocketConn) SetDeadline(time.Time) error      { return nil }
func (c *WebSocketConn) SetReadDeadline(time.Time) error  { return nil }
func (c *WebSocketConn) SetWriteDeadline(time.Time) error { return nil }

type tunnelAddr string

func (a tunnelAddr) Network() string { return string(a) }
func (a tunnelAddr) String() string  { return string(a) }

func YamuxConfig() *yamux.Config {
	return YamuxConfigWithKeepAlive(30 * time.Second)
}

func YamuxConfigWithKeepAlive(interval time.Duration) *yamux.Config {
	config := yamux.DefaultConfig()
	config.LogOutput = io.Discard
	config.AcceptBacklog = 128
	config.KeepAliveInterval = interval
	return config
}
