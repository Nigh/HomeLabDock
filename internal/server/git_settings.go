package server

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/Nigh/HomeLabDock/internal/gitsync"
)

type gitWorkspaceSettings struct {
	SchemaVersion int    `json:"schema_version"`
	Remote        string `json:"remote"`
	Branch        string `json:"branch"`
}

func (s gitWorkspaceSettings) same(other gitWorkspaceSettings) bool {
	return s == other
}

var githubGitRemote = regexp.MustCompile(`^(?:git@github\.com:|ssh://git@github\.com/)([A-Za-z0-9_.-]+)/([A-Za-z0-9_.-]+?)(?:\.git)?$`)

func (s gitWorkspaceSettings) validate() error {
	if s.SchemaVersion != 1 || s.Branch == "" {
		return errors.New("unsupported or incomplete Git settings")
	}
	if err := gitsync.ValidateTarget(s.Remote, s.Branch); err != nil {
		return err
	}
	if s.Remote != "" {
		match := githubGitRemote.FindStringSubmatch(s.Remote)
		if match == nil || match[1] == "." || match[1] == ".." || match[2] == "." || match[2] == ".." {
			return errors.New("Git remote must be a GitHub SSH repository URL without embedded credentials")
		}
	}
	return nil
}

func gitSettingsPath(dataDir string) string {
	return filepath.Join(dataDir, "config", "git-workspace.json")
}

func loadGitWorkspaceSettings(path string) (gitWorkspaceSettings, bool, error) {
	info, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		return gitWorkspaceSettings{}, false, nil
	}
	if err != nil {
		return gitWorkspaceSettings{}, false, err
	}
	if !info.Mode().IsRegular() || info.Mode().Perm()&0077 != 0 || info.Size() > 2048 {
		return gitWorkspaceSettings{}, false, errors.New("Git settings must be a private regular file no larger than 2048 bytes")
	}
	file, err := os.Open(path)
	if err != nil {
		return gitWorkspaceSettings{}, false, err
	}
	defer file.Close()
	decoder := json.NewDecoder(io.LimitReader(file, 2049))
	decoder.DisallowUnknownFields()
	var settings gitWorkspaceSettings
	if err = decoder.Decode(&settings); err != nil {
		return gitWorkspaceSettings{}, false, fmt.Errorf("decode Git settings: %w", err)
	}
	if err = decoder.Decode(new(any)); err != io.EOF {
		return gitWorkspaceSettings{}, false, errors.New("Git settings contain trailing data")
	}
	if err = settings.validate(); err != nil {
		return gitWorkspaceSettings{}, false, err
	}
	return settings, true, nil
}

func saveGitWorkspaceSettings(path string, settings gitWorkspaceSettings) error {
	if err := settings.validate(); err != nil {
		return err
	}
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0700); err != nil {
		return err
	}
	if info, err := os.Lstat(dir); err != nil || !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
		return errors.New("Git settings directory must be a real directory")
	}
	if err := os.Chmod(dir, 0700); err != nil {
		return err
	}
	if info, err := os.Lstat(path); err == nil && !info.Mode().IsRegular() {
		return errors.New("Git settings path is not a regular file")
	} else if err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	data, err := json.MarshalIndent(settings, "", "  ")
	if err != nil {
		return err
	}
	data = append(data, '\n')
	if err = writeAtomic(path, data); err != nil {
		return err
	}
	return syncSettingsDirectory(filepath.Dir(path))
}

func (s *Server) updateGitSettings(w http.ResponseWriter, r *http.Request) {
	if !s.authed(r) {
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return
	}
	if !s.sameOrigin(r) {
		http.Error(w, "origin rejected", http.StatusForbidden)
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, 2048)
	decoder := json.NewDecoder(r.Body)
	decoder.DisallowUnknownFields()
	var settings gitWorkspaceSettings
	if err := decoder.Decode(&settings); err != nil || decoder.Decode(new(any)) != io.EOF {
		http.Error(w, "invalid Git settings", http.StatusBadRequest)
		return
	}
	if err := settings.validate(); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	s.settingsMu.Lock()
	defer s.settingsMu.Unlock()
	if err := saveGitWorkspaceSettings(gitSettingsPath(s.dataDir), settings); err != nil {
		http.Error(w, "Git settings could not be saved", http.StatusInternalServerError)
		return
	}
	s.pendingGitSettings = settings
	s.gitSettingsSource = "saved for restart"
	s.recordAudit("settings.git.updated", "Git remote and branch", "success")
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) resetGitSettings(w http.ResponseWriter, r *http.Request) {
	if !s.authed(r) {
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return
	}
	if !s.sameOrigin(r) {
		http.Error(w, "origin rejected", http.StatusForbidden)
		return
	}
	s.settingsMu.Lock()
	defer s.settingsMu.Unlock()
	path := gitSettingsPath(s.dataDir)
	if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
		http.Error(w, "saved Git settings could not be removed", http.StatusInternalServerError)
		return
	} else if err == nil {
		if err := syncSettingsDirectory(filepath.Dir(path)); err != nil {
			http.Error(w, "Git settings reset could not be synchronized", http.StatusInternalServerError)
			return
		}
	}
	s.pendingGitSettings = s.environmentGitSettings
	s.gitSettingsSource = "environment on next start"
	s.recordAudit("settings.git.reset", "Git remote and branch", "success")
	w.WriteHeader(http.StatusNoContent)
}

func effectiveGitSettings(remote, branch string) gitWorkspaceSettings {
	if branch == "" {
		branch = "main"
	}
	return gitWorkspaceSettings{SchemaVersion: 1, Remote: strings.TrimSpace(remote), Branch: strings.TrimSpace(branch)}
}
