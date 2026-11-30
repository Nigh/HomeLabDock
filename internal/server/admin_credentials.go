package server

import (
	"crypto/subtle"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"time"

	"github.com/Nigh/HomeLabDock/internal/auth"
)

type adminCredential struct {
	SchemaVersion int    `json:"schema_version"`
	Token         string `json:"token"`
}

func loadAdminToken(path, seed string) (string, error) {
	info, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		if len(seed) < 32 {
			return "", errors.New("set HOMELABDOCK_ADMIN_TOKEN to at least 32 characters for initial setup")
		}
		return seed, saveAdminToken(path, seed)
	}
	if err != nil {
		return "", err
	}
	if !info.Mode().IsRegular() || info.Mode().Perm()&0077 != 0 || info.Size() > 4096 {
		return "", errors.New("administrator credential file must be a private regular file no larger than 4096 bytes")
	}
	file, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer file.Close()
	decoder := json.NewDecoder(io.LimitReader(file, 4097))
	decoder.DisallowUnknownFields()
	var saved adminCredential
	if err = decoder.Decode(&saved); err != nil {
		return "", err
	}
	if decoder.Decode(new(any)) != io.EOF || saved.SchemaVersion != 1 || len(saved.Token) < 32 {
		return "", errors.New("invalid administrator credential file")
	}
	return saved.Token, nil
}

func saveAdminToken(path, token string) error {
	if len(token) < 32 {
		return errors.New("administrator token must contain at least 32 characters")
	}
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0700); err != nil {
		return err
	}
	if err := os.Chmod(dir, 0700); err != nil {
		return err
	}
	if info, err := os.Lstat(path); err == nil && !info.Mode().IsRegular() {
		return errors.New("administrator credential path is not a regular file")
	} else if err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	data, err := json.Marshal(adminCredential{SchemaVersion: 1, Token: token})
	if err != nil {
		return err
	}
	data = append(data, '\n')
	if err = writeAtomic(path, data); err != nil {
		return err
	}
	directory, err := os.Open(dir)
	if err != nil {
		return err
	}
	defer directory.Close()
	return directory.Sync()
}

func (s *Server) adminTokenValue() string {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.adminToken
}

func (s *Server) rotateAdminToken(w http.ResponseWriter, r *http.Request) {
	if !s.sameOrigin(r) {
		http.Error(w, "origin rejected", http.StatusForbidden)
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, 4096)
	decoder := json.NewDecoder(r.Body)
	decoder.DisallowUnknownFields()
	var input struct {
		CurrentToken string `json:"current_token"`
	}
	if decoder.Decode(&input) != nil || decoder.Decode(new(any)) != io.EOF || input.CurrentToken == "" {
		http.Error(w, "invalid request", http.StatusBadRequest)
		return
	}
	newToken, err := auth.NewToken()
	if err != nil {
		http.Error(w, "credential rotation unavailable", http.StatusInternalServerError)
		return
	}
	newSID, err := auth.NewToken()
	if err != nil {
		http.Error(w, "credential rotation unavailable", http.StatusInternalServerError)
		return
	}
	s.mu.Lock()
	if !s.authedLocked(r) || subtle.ConstantTimeCompare([]byte(input.CurrentToken), []byte(s.adminToken)) != 1 {
		s.mu.Unlock()
		s.recordAuditAs("anonymous", "auth.admin_token.rotate", "admin", "rejected")
		http.Error(w, "invalid credentials", http.StatusUnauthorized)
		return
	}
	if err = saveAdminToken(filepath.Join(s.dataDir, "config", "admin-token.json"), newToken); err != nil {
		s.mu.Unlock()
		http.Error(w, "credential rotation could not be saved", http.StatusInternalServerError)
		return
	}
	s.adminToken = newToken
	s.sessions = map[string]time.Time{newSID: time.Now().Add(24 * time.Hour)}
	s.mu.Unlock()
	http.SetCookie(w, &http.Cookie{Name: "homelabdock_session", Value: newSID, Path: "/", HttpOnly: true, Secure: s.secureCookie, SameSite: http.SameSiteStrictMode, MaxAge: 86400})
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(struct {
		Token string `json:"token"`
	}{newToken})
	s.recordAudit("auth.admin_token.rotate", "admin", "success")
}
