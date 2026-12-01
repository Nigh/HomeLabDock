package server

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"
)

func TestLoginRateLimitIsPerPeerBoundedAndExpires(t *testing.T) {
	app, err := New(t.TempDir(), strings.Repeat("a", 40), false, nilLogger())
	if err != nil {
		t.Fatal(err)
	}
	defer app.Shutdown(context.Background())

	now := time.Now()
	for i := 0; i < loginLimit; i++ {
		if retry, _ := app.admitLogin("192.0.2.1", now); retry != 0 {
			t.Fatalf("attempt %d was unexpectedly limited: %v", i+1, retry)
		}
	}
	if retry, first := app.admitLogin("192.0.2.1", now); retry <= 0 || !first {
		t.Fatalf("over-limit attempt = (%v, %t), want positive retry and first limit", retry, first)
	}
	if retry, _ := app.admitLogin("192.0.2.2", now); retry != 0 {
		t.Fatalf("another peer was limited: %v", retry)
	}
	if retry, _ := app.admitLogin("192.0.2.1", now.Add(loginWindow)); retry != 0 {
		t.Fatalf("expired peer window was not reset: %v", retry)
	}
	if got := loginPeer("[2001:db8::1]:2222"); got != "2001:db8::1" {
		t.Fatalf("IPv6 peer = %q", got)
	}
}

func TestLoginPeerTableHasABound(t *testing.T) {
	app, err := New(t.TempDir(), strings.Repeat("a", 40), false, nilLogger())
	if err != nil {
		t.Fatal(err)
	}
	defer app.Shutdown(context.Background())
	now := time.Now()
	for i := 0; i < maxLoginPeers; i++ {
		if retry, _ := app.admitLogin(strconv.Itoa(i), now); retry != 0 {
			t.Fatalf("peer %d was unexpectedly limited: %v", i, retry)
		}
	}
	if retry, _ := app.admitLogin("new-peer", now); retry <= 0 {
		t.Fatalf("new peer exceeded table bound without a retry delay: %v", retry)
	}
	if len(app.loginAttempts) != maxLoginPeers {
		t.Fatalf("retained %d peers, want bound %d", len(app.loginAttempts), maxLoginPeers)
	}
}

func TestLoginHandlerReturnsRetryAfterWhenRateLimited(t *testing.T) {
	app, err := New(t.TempDir(), strings.Repeat("a", 40), false, nilLogger())
	if err != nil {
		t.Fatal(err)
	}
	defer app.Shutdown(context.Background())
	for i := 0; i < loginLimit; i++ {
		req := httptest.NewRequest(http.MethodPost, "/api/login", strings.NewReader(`{"token":"wrong"}`))
		req.RemoteAddr = "192.0.2.3:1234"
		response := httptest.NewRecorder()
		app.login(response, req)
		if response.Code != http.StatusUnauthorized {
			t.Fatalf("failed login %d returned %d", i+1, response.Code)
		}
	}
	req := httptest.NewRequest(http.MethodPost, "/api/login", strings.NewReader(`{"token":"wrong"}`))
	req.RemoteAddr = "192.0.2.3:5678"
	response := httptest.NewRecorder()
	app.login(response, req)
	if response.Code != http.StatusTooManyRequests || response.Header().Get("Retry-After") == "" {
		t.Fatalf("rate-limited login returned %d with Retry-After %q", response.Code, response.Header().Get("Retry-After"))
	}
	valid := httptest.NewRequest(http.MethodPost, "/api/login", strings.NewReader(`{"token":"`+strings.Repeat("a", 40)+`"}`))
	valid.RemoteAddr = "192.0.2.4:1234"
	allowed := httptest.NewRecorder()
	app.login(allowed, valid)
	if allowed.Code != http.StatusNoContent {
		t.Fatalf("different peer's valid login returned %d", allowed.Code)
	}
}
