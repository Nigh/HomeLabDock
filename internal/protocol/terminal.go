package protocol

import (
	"encoding/binary"
	"errors"
	"io"
)

const MaxTerminalFramePayload = 64 << 10

const (
	TerminalFrameInput byte = iota + 1
	TerminalFrameOutput
	TerminalFrameResize
	TerminalFrameClose
	TerminalFrameExit
)

type TerminalFrame struct {
	Type    byte
	Payload []byte
}

type TerminalResize struct {
	Columns uint16
	Rows    uint16
}

type TerminalOpenRequest struct {
	Type    string `json:"type"`
	User    string `json:"user"`
	Columns uint16 `json:"columns"`
	Rows    uint16 `json:"rows"`
}

type TerminalOpenResponse struct {
	Type  string `json:"type"`
	Error string `json:"error,omitempty"`
}

func ReadTerminalFrame(reader io.Reader) (TerminalFrame, error) {
	var header [5]byte
	if _, err := io.ReadFull(reader, header[:]); err != nil {
		return TerminalFrame{}, err
	}
	frameType := header[0]
	if !validTerminalFrameType(frameType) {
		return TerminalFrame{}, errors.New("invalid terminal frame type")
	}
	length := binary.BigEndian.Uint32(header[1:])
	if length > MaxTerminalFramePayload {
		return TerminalFrame{}, errors.New("terminal frame exceeds size limit")
	}
	frame := TerminalFrame{Type: frameType, Payload: make([]byte, int(length))}
	if _, err := io.ReadFull(reader, frame.Payload); err != nil {
		return TerminalFrame{}, err
	}
	return frame, nil
}

func WriteTerminalFrame(writer io.Writer, frameType byte, payload []byte) error {
	if !validTerminalFrameType(frameType) {
		return errors.New("invalid terminal frame type")
	}
	if len(payload) > MaxTerminalFramePayload {
		return errors.New("terminal frame exceeds size limit")
	}
	var header [5]byte
	header[0] = frameType
	binary.BigEndian.PutUint32(header[1:], uint32(len(payload)))
	if err := writeTerminalBytes(writer, header[:]); err != nil {
		return err
	}
	return writeTerminalBytes(writer, payload)
}

func validTerminalFrameType(frameType byte) bool {
	return frameType >= TerminalFrameInput && frameType <= TerminalFrameExit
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
