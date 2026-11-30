package tunnel

import (
	"bytes"
	"encoding/binary"
	"errors"
	"io"
	"net"
	"sync"
	"time"
)

const maxFrameSize = 32 << 10

// FramedConn adds data frames and a directional EOF marker to a multiplexed stream.
type FramedConn struct {
	conn       net.Conn
	writeMu    sync.Mutex
	reader     *bytes.Reader
	readClosed bool
}

func NewFramedConn(conn net.Conn) *FramedConn { return &FramedConn{conn: conn} }

func (c *FramedConn) Read(p []byte) (int, error) {
	if len(p) == 0 {
		return 0, nil
	}
	for {
		if c.readClosed {
			return 0, io.EOF
		}
		if c.reader == nil {
			var header [5]byte
			if _, err := io.ReadFull(c.conn, header[:]); err != nil {
				return 0, err
			}
			size := binary.BigEndian.Uint32(header[1:])
			switch header[0] {
			case 0:
				if size == 0 || size > maxFrameSize {
					return 0, errors.New("invalid stream frame size")
				}
				data := make([]byte, size)
				if _, err := io.ReadFull(c.conn, data); err != nil {
					return 0, err
				}
				c.reader = bytes.NewReader(data)
			case 1:
				if size != 0 {
					return 0, errors.New("invalid stream close frame")
				}
				c.readClosed = true
				return 0, io.EOF
			default:
				return 0, errors.New("invalid stream frame type")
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

func (c *FramedConn) Write(p []byte) (int, error) {
	c.writeMu.Lock()
	defer c.writeMu.Unlock()
	written := 0
	for len(p) > 0 {
		frame := p
		if len(frame) > maxFrameSize {
			frame = frame[:maxFrameSize]
		}
		var header [5]byte
		header[0] = 0
		binary.BigEndian.PutUint32(header[1:], uint32(len(frame)))
		if err := writeAll(c.conn, header[:]); err != nil {
			return written, err
		}
		if err := writeAll(c.conn, frame); err != nil {
			return written, err
		}
		written += len(frame)
		p = p[len(frame):]
	}
	return written, nil
}

func (c *FramedConn) CloseWrite() error {
	c.writeMu.Lock()
	defer c.writeMu.Unlock()
	return writeAll(c.conn, []byte{1, 0, 0, 0, 0})
}

func writeAll(w io.Writer, p []byte) error {
	for len(p) > 0 {
		n, err := w.Write(p)
		if err != nil {
			return err
		}
		if n == 0 {
			return io.ErrShortWrite
		}
		p = p[n:]
	}
	return nil
}

func (c *FramedConn) Close() error                       { return c.conn.Close() }
func (c *FramedConn) LocalAddr() net.Addr                { return c.conn.LocalAddr() }
func (c *FramedConn) RemoteAddr() net.Addr               { return c.conn.RemoteAddr() }
func (c *FramedConn) SetDeadline(t time.Time) error      { return c.conn.SetDeadline(t) }
func (c *FramedConn) SetReadDeadline(t time.Time) error  { return c.conn.SetReadDeadline(t) }
func (c *FramedConn) SetWriteDeadline(t time.Time) error { return c.conn.SetWriteDeadline(t) }
