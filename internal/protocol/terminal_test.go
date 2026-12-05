package protocol

import (
	"bytes"
	"encoding/binary"
	"testing"
)

func TestTerminalFrameRoundTrip(t *testing.T) {
	for _, want := range []TerminalFrame{
		{Type: TerminalFrameInput, Payload: []byte("echo ok\r")},
		{Type: TerminalFrameResize, Payload: []byte{0, 100, 0, 30}},
		{Type: TerminalFrameClose},
		{Type: TerminalFrameExit},
	} {
		var encoded bytes.Buffer
		if err := WriteTerminalFrame(&encoded, want.Type, want.Payload); err != nil {
			t.Fatal(err)
		}
		got, err := ReadTerminalFrame(&encoded)
		if err != nil {
			t.Fatal(err)
		}
		if got.Type != want.Type || !bytes.Equal(got.Payload, want.Payload) {
			t.Fatalf("frame = %+v, want %+v", got, want)
		}
	}
}

func TestTerminalFrameRejectsInvalidAndOversizedFrames(t *testing.T) {
	if err := WriteTerminalFrame(&bytes.Buffer{}, 0, nil); err == nil {
		t.Fatal("invalid frame type accepted")
	}
	if err := WriteTerminalFrame(&bytes.Buffer{}, TerminalFrameInput, make([]byte, MaxTerminalFramePayload+1)); err == nil {
		t.Fatal("oversized outgoing frame accepted")
	}
	var encoded bytes.Buffer
	encoded.WriteByte(TerminalFrameInput)
	var length [4]byte
	binary.BigEndian.PutUint32(length[:], MaxTerminalFramePayload+1)
	encoded.Write(length[:])
	if _, err := ReadTerminalFrame(&encoded); err == nil {
		t.Fatal("oversized incoming frame accepted")
	}
}
