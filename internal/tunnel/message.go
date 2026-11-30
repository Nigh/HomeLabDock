package tunnel

import (
	"bytes"
	"errors"
	"io"
	"net"
	"sync"
	"time"

	"github.com/gorilla/websocket"
)

// MessageConn carries byte-stream data plus an explicit half-close marker.
type MessageConn struct {
	conn       *websocket.Conn
	writeMu    sync.Mutex
	reader     io.Reader
	readClosed bool
}

func NewMessageConn(conn *websocket.Conn) *MessageConn { return &MessageConn{conn: conn} }

func (c *MessageConn) Read(p []byte) (int, error) {
	if len(p) == 0 {
		return 0, nil
	}
	for {
		if c.readClosed {
			return 0, io.EOF
		}
		if c.reader == nil {
			t, b, err := c.conn.ReadMessage()
			if err != nil {
				return 0, err
			}
			if t != websocket.BinaryMessage || len(b) == 0 {
				return 0, errors.New("invalid stream message")
			}
			switch b[0] {
			case 0:
				c.reader = bytes.NewReader(b[1:])
			case 1:
				c.readClosed = true
				return 0, io.EOF
			default:
				return 0, errors.New("invalid stream message type")
			}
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

func (c *MessageConn) Write(p []byte) (int, error) {
	if len(p) == 0 {
		return 0, nil
	}
	msg := make([]byte, len(p)+1)
	copy(msg[1:], p)
	c.writeMu.Lock()
	defer c.writeMu.Unlock()
	if err := c.conn.WriteMessage(websocket.BinaryMessage, msg); err != nil {
		return 0, err
	}
	return len(p), nil
}
func (c *MessageConn) CloseWrite() error {
	c.writeMu.Lock()
	defer c.writeMu.Unlock()
	return c.conn.WriteMessage(websocket.BinaryMessage, []byte{1})
}
func (c *MessageConn) Close() error                       { return c.conn.Close() }
func (c *MessageConn) LocalAddr() net.Addr                { return tunnelAddr("websocket") }
func (c *MessageConn) RemoteAddr() net.Addr               { return tunnelAddr("websocket") }
func (c *MessageConn) SetDeadline(time.Time) error        { return nil }
func (c *MessageConn) SetReadDeadline(t time.Time) error  { return c.conn.SetReadDeadline(t) }
func (c *MessageConn) SetWriteDeadline(t time.Time) error { return c.conn.SetWriteDeadline(t) }
