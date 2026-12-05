package server

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gorilla/websocket"
)

func TestTerminalRequiresAuthenticationAndValidTarget(t *testing.T) {
	admin := strings.Repeat("t", 40)
	app, err := New(t.TempDir(), admin, false, nilLogger())
	if err != nil {
		t.Fatal(err)
	}
	defer app.Shutdown(context.Background())
	origin := httptest.NewServer(app.Handler())
	defer origin.Close()
	endpoint := wsURL(t, origin.URL+"/api/nodes/valid-node/terminal?user=ops")
	conn, response, err := websocket.DefaultDialer.Dial(endpoint, nil)
	if err == nil {
		conn.Close()
		t.Fatal("unauthenticated terminal connection succeeded")
	}
	if response == nil || response.StatusCode != http.StatusUnauthorized {
		t.Fatalf("unauthenticated response: %v %v", response, err)
	}
	endpoint = wsURL(t, origin.URL+"/api/nodes/valid-node/terminal?user=bad%3Bname")
	conn, response, err = websocket.DefaultDialer.Dial(endpoint, authHeader(admin))
	if err == nil {
		conn.Close()
		t.Fatal("invalid terminal user was accepted")
	}
	if response == nil || response.StatusCode != http.StatusBadRequest {
		t.Fatalf("invalid target response: %v %v", response, err)
	}
}
