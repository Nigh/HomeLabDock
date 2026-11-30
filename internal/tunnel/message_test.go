package tunnel

import (
	"bytes"
	"encoding/binary"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/gorilla/websocket"
)

func TestYamuxConfigUsesRequestedKeepAliveInterval(t *testing.T) {
	interval := 12 * time.Second
	config := YamuxConfigWithKeepAlive(interval)
	if config.KeepAliveInterval != interval || !config.EnableKeepAlive {
		t.Fatalf("unexpected keepalive config: enabled=%v interval=%s", config.EnableKeepAlive, config.KeepAliveInterval)
	}
}

func TestMessageConnReadJoinsFramesAndHonorsHalfClose(t *testing.T) {
	upgrader := websocket.Upgrader{}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, err := upgrader.Upgrade(w, r, nil)
		if err != nil {
			return
		}
		defer conn.Close()
		for _, message := range [][]byte{{0, 'f', 'i', 'r', 's', 't'}, {0, 's', 'e', 'c', 'o', 'n', 'd'}, {1}} {
			if err := conn.WriteMessage(websocket.BinaryMessage, message); err != nil {
				return
			}
		}
	}))
	defer server.Close()

	conn, _, err := websocket.DefaultDialer.Dial("ws"+strings.TrimPrefix(server.URL, "http"), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()

	got, err := io.ReadAll(NewMessageConn(conn))
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != "firstsecond" {
		t.Fatalf("ReadAll = %q, want %q", got, "firstsecond")
	}
}

func TestFramedConnPreservesBothDirectionsAfterHalfClose(t *testing.T) {
	leftRaw, rightRaw := net.Pipe()
	left, right := NewFramedConn(leftRaw), NewFramedConn(rightRaw)
	defer left.Close()
	defer right.Close()

	leftDone := make(chan error, 1)
	go func() {
		if _, err := io.WriteString(left, "request"); err != nil {
			leftDone <- err
			return
		}
		if err := left.CloseWrite(); err != nil {
			leftDone <- err
			return
		}
		response, err := io.ReadAll(left)
		if err == nil && string(response) != "response" {
			err = io.ErrUnexpectedEOF
		}
		leftDone <- err
	}()

	request, err := io.ReadAll(right)
	if err != nil || string(request) != "request" {
		t.Fatalf("request = %q, err=%v", request, err)
	}
	if _, err = io.WriteString(right, "response"); err != nil {
		t.Fatal(err)
	}
	if err = right.CloseWrite(); err != nil {
		t.Fatal(err)
	}
	if err = <-leftDone; err != nil {
		t.Fatal(err)
	}
}

func TestFramedConnSplitsLargeWritesAndRejectsInvalidFrames(t *testing.T) {
	leftRaw, rightRaw := net.Pipe()
	left, right := NewFramedConn(leftRaw), NewFramedConn(rightRaw)
	defer left.Close()
	defer right.Close()

	want := bytes.Repeat([]byte("x"), maxFrameSize+17)
	writeDone := make(chan error, 1)
	go func() {
		_, err := left.Write(want)
		if err == nil {
			err = left.CloseWrite()
		}
		writeDone <- err
	}()
	got, err := io.ReadAll(right)
	if err != nil || !bytes.Equal(got, want) {
		t.Fatalf("large payload length=%d err=%v", len(got), err)
	}
	if err = <-writeDone; err != nil {
		t.Fatal(err)
	}

	badLeftRaw, badRightRaw := net.Pipe()
	bad := NewFramedConn(badRightRaw)
	go func() {
		frame := make([]byte, 5)
		frame[0] = 9
		_, _ = badLeftRaw.Write(frame)
		_ = badLeftRaw.Close()
	}()
	if _, err = bad.Read(make([]byte, 1)); err == nil {
		t.Fatal("invalid frame type was accepted")
	}
}

func TestFramedConnWritesBigEndianLength(t *testing.T) {
	leftRaw, rightRaw := net.Pipe()
	left, right := NewFramedConn(leftRaw), NewFramedConn(rightRaw)
	defer left.Close()
	defer right.Close()

	go func() { _, _ = left.Write([]byte("abc")) }()
	var frame [8]byte
	if _, err := io.ReadFull(rightRaw, frame[:]); err != nil {
		t.Fatal(err)
	}
	if frame[0] != 0 || binary.BigEndian.Uint32(frame[1:5]) != 3 || string(frame[5:]) != "abc" {
		t.Fatalf("unexpected frame %v", frame)
	}
}
