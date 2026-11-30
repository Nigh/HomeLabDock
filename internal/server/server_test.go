package server

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/gorilla/websocket"

	hdclient "github.com/Nigh/HomeLabDock/internal/client"
	"github.com/Nigh/HomeLabDock/internal/tunnel"
)

func TestEnrollmentAuthenticatedInventoryAndRestrictedTCPRelay(t *testing.T) {
	admin := strings.Repeat("a", 40)
	app, err := New(t.TempDir(), admin, false, nilLogger())
	if err != nil {
		t.Fatal(err)
	}
	defer app.Shutdown(context.Background())
	origin := httptest.NewServer(app.Handler())
	defer origin.Close()

	resp, err := http.Get(origin.URL + "/api/nodes")
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("unauthenticated inventory status = %d", resp.StatusCode)
	}

	echo, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer echo.Close()
	go func() {
		for {
			c, e := echo.Accept()
			if e != nil {
				return
			}
			go func() { defer c.Close(); _, _ = io.Copy(c, c) }()
		}
	}()
	_, portText, _ := net.SplitHostPort(echo.Addr().String())

	issue, _ := http.NewRequest(http.MethodPost, origin.URL+"/api/enrollment-tokens", strings.NewReader(`{"node_name":"test-node"}`))
	issue.Header.Set("Authorization", "Bearer "+admin)
	issue.Header.Set("Content-Type", "application/json")
	issued, err := http.DefaultClient.Do(issue)
	if err != nil {
		t.Fatal(err)
	}
	var enrollmentResponse struct {
		Token string `json:"token"`
	}
	if err = json.NewDecoder(issued.Body).Decode(&enrollmentResponse); err != nil {
		t.Fatal(err)
	}
	issued.Body.Close()
	if issued.StatusCode != http.StatusOK || enrollmentResponse.Token == "" {
		t.Fatalf("enrollment token response: %d", issued.StatusCode)
	}
	enrollment := enrollmentResponse.Token

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	agent, err := hdclient.New(hdclient.Config{ServerURL: origin.URL, Name: "test-node", SSH: echo.Addr().String(), DataDir: t.TempDir(), Token: enrollment, MetricsInterval: 50 * time.Millisecond}, nilLogger())
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- agent.Run(ctx) }()

	var nodeID string
	waitFor(t, 5*time.Second, func() bool {
		req, _ := http.NewRequest(http.MethodGet, origin.URL+"/api/nodes", nil)
		req.Header.Set("Authorization", "Bearer "+admin)
		r, e := http.DefaultClient.Do(req)
		if e != nil {
			return false
		}
		defer r.Body.Close()
		var payload struct {
			Nodes []struct {
				ID        string `json:"id"`
				Name      string `json:"name"`
				Connected bool   `json:"connected"`
			} `json:"nodes"`
		}
		if json.NewDecoder(r.Body).Decode(&payload) != nil {
			return false
		}
		if len(payload.Nodes) == 1 {
			nodeID = payload.Nodes[0].ID
		}
		return len(payload.Nodes) == 1 && payload.Nodes[0].Name == "test-node" && payload.Nodes[0].Connected
	})
	waitFor(t, 5*time.Second, func() bool {
		req, _ := http.NewRequest(http.MethodGet, origin.URL+"/api/metrics?node_id="+url.QueryEscape(nodeID)+"&limit=1", nil)
		req.Header.Set("Authorization", "Bearer "+admin)
		r, e := http.DefaultClient.Do(req)
		if e != nil {
			return false
		}
		defer r.Body.Close()
		var p struct {
			Points []json.RawMessage `json:"points"`
		}
		if json.NewDecoder(r.Body).Decode(&p) != nil {
			return false
		}
		return len(p.Points) > 0
	})
	if _, resp, err := websocket.DefaultDialer.Dial(wsURL(t, origin.URL+"/api/node/connect"), authHeader(enrollment)); err == nil || resp == nil || resp.StatusCode != http.StatusUnauthorized {
		t.Fatal("consumed enrollment credential was accepted again")
	}

	conn, _, err := websocket.DefaultDialer.Dial(wsURL(t, origin.URL+"/api/dial?node=test-node&port="+portText), authHeader(admin))
	if err != nil {
		t.Fatal(err)
	}
	stream := tunnel.NewMessageConn(conn)
	message := []byte("ssh-stream-roundtrip")
	if _, err = stream.Write(message); err != nil {
		t.Fatal(err)
	}
	if err = stream.CloseWrite(); err != nil {
		t.Fatal(err)
	}
	got := make([]byte, len(message))
	if _, err = io.ReadFull(stream, got); err != nil {
		t.Fatal(err)
	}
	if string(got) != string(message) {
		t.Fatalf("round trip = %q", got)
	}
	if _, err = stream.Read(make([]byte, 1)); err != io.EOF {
		t.Fatalf("half-close read error = %v, want EOF", err)
	}
	_ = stream.Close()

	bad, _, err := websocket.DefaultDialer.Dial(wsURL(t, origin.URL+"/api/dial?node=test-node&port="+strconv.Itoa(mustPort(t, portText)+1)), authHeader(admin))
	if err != nil {
		t.Fatal(err)
	}
	badStream := tunnel.NewMessageConn(bad)
	_ = badStream.SetReadDeadline(time.Now().Add(3 * time.Second))
	if _, err = badStream.Read(make([]byte, 1)); err != io.EOF {
		t.Fatalf("non-configured port read error = %v, want EOF", err)
	}
	_ = badStream.Close()

	cancel()
	select {
	case <-done:
	case <-time.After(3 * time.Second):
		t.Fatal("client did not stop")
	}
	waitFor(t, 3*time.Second, func() bool {
		req, _ := http.NewRequest(http.MethodGet, origin.URL+"/api/nodes", nil)
		req.Header.Set("Authorization", "Bearer "+admin)
		r, e := http.DefaultClient.Do(req)
		if e != nil {
			return false
		}
		defer r.Body.Close()
		var p struct {
			Nodes []struct {
				Connected bool `json:"connected"`
			} `json:"nodes"`
		}
		_ = json.NewDecoder(r.Body).Decode(&p)
		return len(p.Nodes) == 1 && !p.Nodes[0].Connected
	})
}

func TestConfiguredLogBatchUsesNodeCredentialAndIsQueryable(t *testing.T) {
	admin := strings.Repeat("b", 40)
	app, err := New(t.TempDir(), admin, false, nilLogger())
	if err != nil {
		t.Fatal(err)
	}
	defer app.Shutdown(context.Background())
	origin := httptest.NewServer(app.Handler())
	defer origin.Close()
	enrollment, err := app.hub.CreateEnrollment("log-node")
	if err != nil {
		t.Fatal(err)
	}
	dataDir := t.TempDir()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	agent, err := hdclient.New(hdclient.Config{ServerURL: origin.URL, Name: "log-node", SSH: "127.0.0.1:22", DataDir: dataDir, Token: enrollment}, nilLogger())
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- agent.Run(ctx) }()
	waitFor(t, 5*time.Second, func() bool {
		_, err := os.Stat(dataDir + "/identity.json")
		return err == nil
	})
	identity, err := os.ReadFile(dataDir + "/identity.json")
	if err != nil {
		t.Fatal(err)
	}
	var clientIdentity struct {
		Token string `json:"token"`
	}
	if err = json.Unmarshal(identity, &clientIdentity); err != nil || clientIdentity.Token == "" {
		t.Fatalf("missing persistent node credential: %v", err)
	}
	body := `{"records":[{"id":"log-1","timestamp":"` + time.Now().UTC().Format(time.RFC3339Nano) + `","service":"api","source":"/var/log/api.log","stream":"file","severity":"ERROR","message":"upstream timeout"}]}`
	request, _ := http.NewRequest(http.MethodPost, origin.URL+"/api/logs", strings.NewReader(body))
	request.Header.Set("Authorization", "Bearer "+clientIdentity.Token)
	response, err := http.DefaultClient.Do(request)
	if err != nil {
		t.Fatal(err)
	}
	response.Body.Close()
	if response.StatusCode != http.StatusAccepted {
		t.Fatalf("log ingestion status: %d", response.StatusCode)
	}
	request, _ = http.NewRequest(http.MethodGet, origin.URL+"/api/logs?q=timeout", nil)
	request.Header.Set("Authorization", "Bearer "+admin)
	response, err = http.DefaultClient.Do(request)
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()
	var result struct {
		Logs []struct {
			Host    string `json:"host"`
			Message string `json:"message"`
		} `json:"logs"`
	}
	if err = json.NewDecoder(response.Body).Decode(&result); err != nil || response.StatusCode != http.StatusOK || len(result.Logs) != 1 || result.Logs[0].Host != "log-node" {
		t.Fatalf("log query: status=%d results=%+v err=%v", response.StatusCode, result.Logs, err)
	}
	cancel()
	<-done
}

func TestDeclaredInventoryAPIIsAuthenticatedAndValidatesBeforeWrite(t *testing.T) {
	admin := strings.Repeat("c", 40)
	app, err := New(t.TempDir(), admin, false, nilLogger())
	if err != nil {
		t.Fatal(err)
	}
	defer app.Shutdown(context.Background())
	origin := httptest.NewServer(app.Handler())
	defer origin.Close()
	response, err := http.Get(origin.URL + "/api/inventory")
	if err != nil {
		t.Fatal(err)
	}
	response.Body.Close()
	if response.StatusCode != http.StatusUnauthorized {
		t.Fatalf("public inventory status = %d", response.StatusCode)
	}
	request, _ := http.NewRequest(http.MethodPut, origin.URL+"/api/inventory/hosts.yaml", strings.NewReader("schema_version: 1\nhosts:\n  - id: nas-home\n    name: home-nas\n"))
	request.Header.Set("Authorization", "Bearer "+admin)
	response, err = http.DefaultClient.Do(request)
	if err != nil {
		t.Fatal(err)
	}
	response.Body.Close()
	if response.StatusCode != http.StatusNoContent {
		t.Fatalf("valid inventory update status = %d", response.StatusCode)
	}
	request, _ = http.NewRequest(http.MethodGet, origin.URL+"/api/inventory", nil)
	request.Header.Set("Authorization", "Bearer "+admin)
	response, err = http.DefaultClient.Do(request)
	if err != nil {
		t.Fatal(err)
	}
	var result struct {
		Inventory struct {
			Hosts []struct {
				Name string `json:"name"`
			} `json:"hosts"`
		} `json:"inventory"`
	}
	if err = json.NewDecoder(response.Body).Decode(&result); err != nil || response.StatusCode != http.StatusOK || len(result.Inventory.Hosts) != 1 || result.Inventory.Hosts[0].Name != "home-nas" {
		response.Body.Close()
		t.Fatalf("inventory read after update: status=%d result=%+v err=%v", response.StatusCode, result, err)
	}
	response.Body.Close()
	request, _ = http.NewRequest(http.MethodPut, origin.URL+"/api/inventory/hosts.yaml", strings.NewReader("schema_version: 1\nhosts:\n  - id: bad\\nname: alias\n"))
	request.Header.Set("Authorization", "Bearer "+admin)
	response, err = http.DefaultClient.Do(request)
	if err != nil {
		t.Fatal(err)
	}
	response.Body.Close()
	if response.StatusCode != http.StatusBadRequest {
		t.Fatalf("invalid inventory update status = %d", response.StatusCode)
	}
}

func TestLoginSetsHttpOnlySessionAndLogoutRevokesIt(t *testing.T) {
	app, err := New(t.TempDir(), strings.Repeat("a", 40), false, nilLogger())
	if err != nil {
		t.Fatal(err)
	}
	s := httptest.NewServer(app.Handler())
	defer s.Close()
	resp, err := http.Post(s.URL+"/api/login", "application/json", strings.NewReader(fmt.Sprintf(`{"token":%q}`, strings.Repeat("a", 40))))
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusNoContent {
		t.Fatalf("login status = %d", resp.StatusCode)
	}
	var cookie *http.Cookie
	for _, c := range resp.Cookies() {
		if c.Name == "homelabdock_session" {
			cookie = c
		}
	}
	if cookie == nil || !cookie.HttpOnly {
		t.Fatal("login did not set an HTTP-only session cookie")
	}
	client := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	req, _ := http.NewRequest(http.MethodGet, s.URL+"/api/me", nil)
	req.AddCookie(cookie)
	check, err := client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	check.Body.Close()
	if check.StatusCode != http.StatusOK {
		t.Fatalf("session status = %d", check.StatusCode)
	}
	logout, _ := http.NewRequest(http.MethodPost, s.URL+"/api/logout", nil)
	logout.AddCookie(cookie)
	done, err := client.Do(logout)
	if err != nil {
		t.Fatal(err)
	}
	done.Body.Close()
	req, _ = http.NewRequest(http.MethodGet, s.URL+"/api/me", nil)
	req.AddCookie(cookie)
	check, err = client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	check.Body.Close()
	if check.StatusCode != http.StatusUnauthorized {
		t.Fatalf("revoked session status = %d", check.StatusCode)
	}
}

func nilLogger() *slog.Logger { return slog.New(slog.NewTextHandler(io.Discard, nil)) }
func authHeader(token string) http.Header {
	h := http.Header{}
	h.Set("Authorization", "Bearer "+token)
	return h
}
func wsURL(t *testing.T, v string) string {
	t.Helper()
	u, err := url.Parse(v)
	if err != nil {
		t.Fatal(err)
	}
	if u.Scheme == "http" {
		u.Scheme = "ws"
	}
	return u.String()
}
func mustPort(t *testing.T, v string) int {
	t.Helper()
	p, err := strconv.Atoi(v)
	if err != nil {
		t.Fatal(err)
	}
	return p
}
func waitFor(t *testing.T, d time.Duration, fn func() bool) {
	t.Helper()
	until := time.Now().Add(d)
	for time.Now().Before(until) {
		if fn() {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatal("condition not reached before deadline")
}

func TestGitSyncAPIRequiresAuthenticationAndReportsLocalWorkspace(t *testing.T) {
	admin := strings.Repeat("g", 40)
	app, err := New(t.TempDir(), admin, false, nilLogger())
	if err != nil {
		t.Fatal(err)
	}
	defer app.Shutdown(context.Background())
	origin := httptest.NewServer(app.Handler())
	defer origin.Close()
	response, err := http.Get(origin.URL + "/api/git/status")
	if err != nil {
		t.Fatal(err)
	}
	response.Body.Close()
	if response.StatusCode != http.StatusUnauthorized {
		t.Fatalf("unauthenticated Git status = %d", response.StatusCode)
	}
	request, _ := http.NewRequest(http.MethodPost, origin.URL+"/api/git/sync", nil)
	request.Header.Set("Authorization", "Bearer "+admin)
	request.Header.Set("Origin", "https://attacker.invalid")
	response, err = http.DefaultClient.Do(request)
	if err != nil {
		t.Fatal(err)
	}
	response.Body.Close()
	if response.StatusCode != http.StatusForbidden {
		t.Fatalf("cross-origin Git mutation = %d", response.StatusCode)
	}
	request, _ = http.NewRequest(http.MethodPost, origin.URL+"/api/git/sync", nil)
	request.Header.Set("Authorization", "Bearer "+admin)
	response, err = http.DefaultClient.Do(request)
	if err != nil {
		t.Fatal(err)
	}
	response.Body.Close()
	if response.StatusCode != http.StatusAccepted {
		t.Fatalf("sync trigger = %d", response.StatusCode)
	}
	deadline := time.Now().Add(2 * time.Second)
	for app.gitRunning.Load() && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	if app.gitRunning.Load() {
		t.Fatal("local Git sync did not finish")
	}
	request, _ = http.NewRequest(http.MethodGet, origin.URL+"/api/git/status", nil)
	request.Header.Set("Authorization", "Bearer "+admin)
	response, err = http.DefaultClient.Do(request)
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()
	var result struct {
		Local   string `json:"local_revision"`
		Remote  string `json:"remote"`
		Syncing bool   `json:"syncing"`
	}
	if err = json.NewDecoder(response.Body).Decode(&result); err != nil || response.StatusCode != http.StatusOK || result.Local == "" || result.Remote != "" || result.Syncing {
		t.Fatalf("local Git status: %+v err=%v status=%d", result, err, response.StatusCode)
	}
}
