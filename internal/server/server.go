package server

import (
	"context"
	"crypto/rand"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/gorilla/websocket"

	"github.com/Nigh/HomeLabDock/internal/hub"
	"github.com/Nigh/HomeLabDock/internal/metrics"
	"github.com/Nigh/HomeLabDock/internal/storage"
	"github.com/Nigh/HomeLabDock/internal/tunnel"
	"github.com/Nigh/HomeLabDock/internal/webui"
)

type Server struct {
	adminToken   string
	secureCookie bool
	hub          *hub.Hub
	log          *slog.Logger
	mu           sync.RWMutex
	sessions     map[string]time.Time
}

func New(dataDir, adminToken string, secureCookie bool, log *slog.Logger) (*Server, error) {
	if len(adminToken) < 32 {
		return nil, errors.New("administrator token must contain at least 32 characters")
	}
	if err := os.MkdirAll(dataDir, 0700); err != nil {
		return nil, err
	}
	dbPath := filepath.Join(dataDir, "HomeLabDock.db")
	store, err := storage.Open(dbPath)
	if err != nil {
		return nil, err
	}
	return &Server{adminToken: adminToken, secureCookie: secureCookie, hub: hub.New(store, log), log: log, sessions: map[string]time.Time{}}, nil
}

func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusNoContent) })
	mux.HandleFunc("GET /api/node/connect", s.hub.ServeNode)
	mux.HandleFunc("POST /api/login", s.login)
	mux.HandleFunc("POST /api/logout", s.logout)
	mux.HandleFunc("GET /api/me", s.me)
	mux.HandleFunc("GET /api/nodes", s.nodes)
	mux.HandleFunc("POST /api/enrollment-tokens", s.createEnrollment)
	mux.HandleFunc("POST /api/observations", s.observe)
	mux.HandleFunc("GET /api/metrics", s.metrics)
	mux.HandleFunc("DELETE /api/nodes/{id}", s.revokeNode)
	mux.HandleFunc("GET /api/dial", s.dial)
	mux.Handle("/", webui.Handler())
	return securityHeaders(mux)
}

func securityHeaders(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("Referrer-Policy", "no-referrer")
		w.Header().Set("X-Frame-Options", "DENY")
		w.Header().Set("Content-Security-Policy", "default-src 'self'; connect-src 'self' ws: wss:; img-src 'self' data:; style-src 'self'; script-src 'self'; base-uri 'none'; frame-ancestors 'none'")
		next.ServeHTTP(w, r)
	})
}

func (s *Server) sameOrigin(r *http.Request) bool {
	origin := r.Header.Get("Origin")
	if origin == "" {
		return true
	}
	u, err := url.Parse(origin)
	return err == nil && strings.EqualFold(u.Host, r.Host) && (u.Scheme == "http" || u.Scheme == "https")
}

func (s *Server) login(w http.ResponseWriter, r *http.Request) {
	if !s.sameOrigin(r) {
		http.Error(w, "origin rejected", http.StatusForbidden)
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, 4096)
	var input struct {
		Token string `json:"token"`
	}
	if json.NewDecoder(r.Body).Decode(&input) != nil || subtle.ConstantTimeCompare([]byte(input.Token), []byte(s.adminToken)) != 1 {
		http.Error(w, "invalid credentials", http.StatusUnauthorized)
		return
	}
	id := make([]byte, 32)
	if _, err := rand.Read(id); err != nil {
		http.Error(w, "session unavailable", 500)
		return
	}
	sid := hex.EncodeToString(id)
	s.mu.Lock()
	s.sessions[sid] = time.Now().Add(24 * time.Hour)
	s.mu.Unlock()
	http.SetCookie(w, &http.Cookie{Name: "homelabdock_session", Value: sid, Path: "/", HttpOnly: true, Secure: s.secureCookie, SameSite: http.SameSiteStrictMode, MaxAge: 86400})
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) logout(w http.ResponseWriter, r *http.Request) {
	if !s.sameOrigin(r) {
		http.Error(w, "origin rejected", 403)
		return
	}
	if c, err := r.Cookie("homelabdock_session"); err == nil {
		s.mu.Lock()
		delete(s.sessions, c.Value)
		s.mu.Unlock()
	}
	http.SetCookie(w, &http.Cookie{Name: "homelabdock_session", Value: "", Path: "/", HttpOnly: true, Secure: s.secureCookie, SameSite: http.SameSiteStrictMode, MaxAge: -1})
	w.WriteHeader(http.StatusNoContent)
}
func (s *Server) me(w http.ResponseWriter, r *http.Request) {
	if !s.authed(r) {
		http.Error(w, "unauthorized", 401)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_, _ = w.Write([]byte(`{"authenticated":true}`))
}
func (s *Server) nodes(w http.ResponseWriter, r *http.Request) {
	if !s.authed(r) {
		http.Error(w, "unauthorized", 401)
		return
	}
	nodes, err := s.hub.Nodes()
	if err != nil {
		http.Error(w, "inventory unavailable", 500)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(struct {
		Schema int       `json:"schema_version"`
		AsOf   time.Time `json:"as_of"`
		Nodes  any       `json:"nodes"`
	}{1, time.Now().UTC(), nodes})
}

func (s *Server) authed(r *http.Request) bool {
	if token := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer "); token != "" && subtle.ConstantTimeCompare([]byte(token), []byte(s.adminToken)) == 1 {
		return true
	}
	c, err := r.Cookie("homelabdock_session")
	if err != nil {
		return false
	}
	s.mu.RLock()
	expiry, ok := s.sessions[c.Value]
	s.mu.RUnlock()
	return ok && time.Now().Before(expiry)
}

func (s *Server) observe(w http.ResponseWriter, r *http.Request) {
	token := hub.ParseBearer(r)
	if token == "" {
		http.Error(w, "unauthorized", 401)
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, 16<<10)
	decoder := json.NewDecoder(r.Body)
	decoder.DisallowUnknownFields()
	var sample metrics.Snapshot
	if err := decoder.Decode(&sample); err != nil {
		http.Error(w, "invalid observation", 400)
		return
	}
	if err := s.hub.Observe(token, sample); err != nil {
		http.Error(w, "observation rejected", 400)
		return
	}
	w.WriteHeader(http.StatusAccepted)
}

func (s *Server) metrics(w http.ResponseWriter, r *http.Request) {
	if !s.authed(r) {
		http.Error(w, "unauthorized", 401)
		return
	}
	nodeID := r.URL.Query().Get("node_id")
	if nodeID == "" {
		http.Error(w, "node_id is required", 400)
		return
	}
	limit, _ := strconv.Atoi(r.URL.Query().Get("limit"))
	points, err := s.hub.Metrics(nodeID, limit)
	if err != nil {
		http.Error(w, "metrics unavailable", 500)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(struct {
		Schema int `json:"schema_version"`
		Points any `json:"points"`
	}{1, points})
}

func (s *Server) createEnrollment(w http.ResponseWriter, r *http.Request) {
	if !s.authed(r) {
		http.Error(w, "unauthorized", 401)
		return
	}
	if !s.sameOrigin(r) {
		http.Error(w, "origin rejected", 403)
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, 4096)
	var input struct {
		NodeName string `json:"node_name"`
	}
	if json.NewDecoder(r.Body).Decode(&input) != nil {
		http.Error(w, "invalid request", 400)
		return
	}
	token, err := s.hub.CreateEnrollment(input.NodeName)
	if err != nil {
		http.Error(w, err.Error(), 400)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(struct {
		NodeName  string `json:"node_name"`
		Token     string `json:"token"`
		ExpiresIn int    `json:"expires_in_seconds"`
	}{input.NodeName, token, 1800})
}

func (s *Server) revokeNode(w http.ResponseWriter, r *http.Request) {
	if !s.authed(r) {
		http.Error(w, "unauthorized", 401)
		return
	}
	if !s.sameOrigin(r) {
		http.Error(w, "origin rejected", 403)
		return
	}
	if err := s.hub.RevokeNode(r.PathValue("id")); err != nil {
		http.Error(w, "could not revoke node", 500)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

var dialUpgrader = websocket.Upgrader{ReadBufferSize: 32 * 1024, WriteBufferSize: 32 * 1024, CheckOrigin: func(r *http.Request) bool {
	origin := r.Header.Get("Origin")
	return origin == "" || strings.EqualFold(strings.TrimPrefix(strings.TrimPrefix(origin, "https://"), "http://"), r.Host)
}}

func (s *Server) dial(w http.ResponseWriter, r *http.Request) {
	if !s.authed(r) {
		http.Error(w, "unauthorized", 401)
		return
	}
	if !s.sameOrigin(r) {
		http.Error(w, "origin rejected", 403)
		return
	}
	port, err := hub.ParsePort(r.URL.Query().Get("port"))
	if err != nil {
		http.Error(w, "invalid port", 400)
		return
	}
	node := r.URL.Query().Get("node")
	if node == "" || len(node) > 128 {
		http.Error(w, "invalid node", 400)
		return
	}
	conn, err := dialUpgrader.Upgrade(w, r, nil)
	if err != nil {
		return
	}
	stream := tunnel.NewMessageConn(conn)
	defer stream.Close()
	ctx, cancel := context.WithCancel(r.Context())
	defer cancel()
	if err = s.hub.Dial(ctx, node, port, stream); err != nil {
		s.log.Debug("SSH stream closed", "node", node, "error", err)
	}
}

func (s *Server) Shutdown(ctx context.Context) error {
	s.mu.Lock()
	s.sessions = map[string]time.Time{}
	s.mu.Unlock()
	return s.hub.Close()
}
