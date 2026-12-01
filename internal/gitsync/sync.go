package gitsync

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"syscall"
	"time"
)

type Config struct {
	Workspace  string
	DataDir    string
	Remote     string
	Branch     string
	SSHKey     string
	KnownHosts string
}

type Status struct {
	Remote         string    `json:"remote"`
	Branch         string    `json:"branch"`
	LocalRevision  string    `json:"local_revision"`
	RemoteRevision string    `json:"remote_revision"`
	LastFetch      time.Time `json:"last_fetch,omitempty"`
	LastPush       time.Time `json:"last_push,omitempty"`
	Pending        bool      `json:"pending_changes"`
	Conflict       bool      `json:"conflict"`
	Error          string    `json:"error,omitempty"`
}

type Sync struct {
	cfg       Config
	statePath string
	mu        sync.Mutex
}

var branchPattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._/-]{0,127}$`)
var privateKeyPattern = regexp.MustCompile(`-----BEGIN [A-Z ]*PRIVATE KEY-----`)
var knownSecretPattern = regexp.MustCompile(`(?i)(gh[pousr]_[A-Za-z0-9_]{20,}|github_pat_[A-Za-z0-9_]{20,}|AKIA[0-9A-Z]{16})`)
var assignmentPattern = regexp.MustCompile(`(?im)\b[A-Z0-9_-]*(?:password|passwd|secret|token|api[_-]?(?:key|token))[A-Z0-9_-]*\b["']?\s*[:=]\s*["']?([^\s"']{16,})`)
var sopsCiphertextPattern = regexp.MustCompile(`ENC\[AES256_GCM,[^\]\r\n]+\]`)
var sopsMetadataPattern = regexp.MustCompile(`(?im)(?:^\s*(?:sops\s*:|\[sops\]|sops_(?:version|mac|age|kms|gcp_kms|azure_kv|hc_vault|pgp)(?:_[A-Za-z0-9_]+)?\s*=)|"sops"\s*:)`)
var sopsMACPattern = regexp.MustCompile(`(?im)(?:["']?mac["']?\s*[:=]\s*["']?ENC\[AES256_GCM,|sops_mac\s*=\s*["']?ENC\[AES256_GCM,)`)

func isSOPSCiphertext(text string) bool {
	return sopsCiphertextPattern.MatchString(text) && sopsMetadataPattern.MatchString(text) && sopsMACPattern.MatchString(text)
}

func New(cfg Config) (*Sync, error) {
	if cfg.Workspace == "" || cfg.DataDir == "" {
		return nil, errors.New("workspace and data directory are required")
	}
	if cfg.Branch == "" {
		cfg.Branch = "main"
	}
	if err := ValidateTarget(cfg.Remote, cfg.Branch); err != nil {
		return nil, err
	}
	if cfg.SSHKey == "" {
		cfg.SSHKey = filepath.Join(cfg.DataDir, "credentials", "github_deploy_key")
	}
	if cfg.KnownHosts == "" {
		cfg.KnownHosts = filepath.Join(cfg.DataDir, "credentials", "github_known_hosts")
	}
	if cfg.Remote != "" && !strings.HasPrefix(cfg.Remote, "file://") {
		for _, credential := range []string{cfg.SSHKey, cfg.KnownHosts} {
			rel, err := filepath.Rel(cfg.Workspace, credential)
			if err != nil || rel == "." || rel != ".." && !strings.HasPrefix(rel, ".."+string(os.PathSeparator)) {
				return nil, errors.New("Git SSH credentials must remain outside the synchronized workspace")
			}
		}
	}
	if err := os.MkdirAll(cfg.Workspace, 0700); err != nil {
		return nil, err
	}
	s := &Sync{cfg: cfg, statePath: filepath.Join(cfg.DataDir, "config", "git-sync-state.json")}
	if _, err := os.Stat(filepath.Join(cfg.Workspace, ".git")); errors.Is(err, os.ErrNotExist) {
		if _, err = s.git(context.Background(), "init", "--initial-branch", cfg.Branch); err != nil {
			return nil, err
		}
	} else if err != nil {
		return nil, err
	}
	_, _ = s.git(context.Background(), "config", "user.name", "HomeLabDock")
	_, _ = s.git(context.Background(), "config", "user.email", "homelabdock@localhost")
	if cfg.Remote != "" {
		_, _ = s.git(context.Background(), "remote", "remove", "origin")
		if _, err := s.git(context.Background(), "remote", "add", "origin", cfg.Remote); err != nil {
			return nil, err
		}
	}
	return s, nil
}

func ValidateTarget(remote, branch string) error {
	if branch != "" && (!branchPattern.MatchString(branch) || strings.Contains(branch, "..") || strings.HasSuffix(branch, ".") || strings.Contains(branch, "//")) {
		return errors.New("invalid Git branch name")
	}
	for _, component := range strings.Split(branch, "/") {
		if strings.HasPrefix(component, ".") || strings.HasSuffix(component, ".lock") {
			return errors.New("invalid Git branch name")
		}
	}
	if remote != "" && !strings.HasPrefix(remote, "git@") && !strings.HasPrefix(remote, "ssh://") && !strings.HasPrefix(remote, "file://") {
		return errors.New("infrastructure Git remote must use SSH and a repository-scoped deploy key")
	}
	if len(remote) > 512 || strings.ContainsAny(remote, "\r\n\t ") {
		return errors.New("invalid Git remote URL")
	}
	return nil
}

func (s *Sync) HasRemote() bool { return s.cfg.Remote != "" }

func (s *Sync) HasLocalCommit(ctx context.Context) bool {
	_, err := s.git(ctx, "rev-parse", "--verify", "HEAD")
	return err == nil
}

func (s *Sync) Status(ctx context.Context) (Status, error) {
	status := Status{Remote: s.cfg.Remote, Branch: s.cfg.Branch}
	if output, err := s.git(ctx, "rev-parse", "--short", "HEAD"); err == nil {
		status.LocalRevision = strings.TrimSpace(output)
	}
	if output, err := s.git(ctx, "status", "--porcelain"); err == nil {
		status.Pending = strings.TrimSpace(output) != ""
	}
	if s.cfg.Remote != "" {
		if output, err := s.git(ctx, "rev-parse", "--short", "refs/remotes/origin/"+s.cfg.Branch); err == nil {
			status.RemoteRevision = strings.TrimSpace(output)
		}
		if status.LocalRevision != "" && status.RemoteRevision != "" {
			ahead, err := s.isAncestor(ctx, "refs/remotes/origin/"+s.cfg.Branch, "HEAD")
			behind, behindErr := s.isAncestor(ctx, "HEAD", "refs/remotes/origin/"+s.cfg.Branch)
			status.Pending = status.Pending || err == nil && behindErr == nil && ahead != behind
			status.Conflict = err == nil && behindErr == nil && !ahead && !behind
		}
	}
	state, _ := s.loadState()
	status.LastFetch, status.LastPush, status.Error = state.LastFetch, state.LastPush, state.Error
	status.Conflict = status.Conflict || s.hasConflict() || strings.Contains(strings.ToLower(state.Error), "diverged") || strings.Contains(strings.ToLower(state.Error), "conflict") || strings.Contains(strings.ToLower(state.Error), "fetch first")
	return status, nil
}

func (s *Sync) Sync(ctx context.Context) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := os.MkdirAll(filepath.Join(s.cfg.DataDir, "config"), 0700); err != nil {
		return err
	}
	lock, err := os.OpenFile(filepath.Join(s.cfg.Workspace, ".homelabdock.lock"), os.O_CREATE|os.O_RDWR, 0600)
	if err != nil {
		return err
	}
	defer lock.Close()
	if err = syscall.Flock(int(lock.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		return errors.New("another infrastructure Git operation is running")
	}
	defer syscall.Flock(int(lock.Fd()), syscall.LOCK_UN)
	state, _ := s.loadState()
	state.Error = ""
	setError := func(err error) error {
		state.Error = err.Error()
		_ = s.saveState(state)
		return err
	}
	remoteRef := "refs/remotes/origin/" + s.cfg.Branch
	if s.cfg.Remote != "" {
		if !strings.HasPrefix(s.cfg.Remote, "file://") {
			if err = s.validateSSHCredentials(); err != nil {
				return setError(err)
			}
		}
		if _, err = s.git(ctx, "fetch", "--prune", "origin"); err != nil {
			return setError(err)
		}
		state.LastFetch = time.Now().UTC()
		if _, err = s.git(ctx, "show-ref", "--verify", "--quiet", remoteRef); err == nil {
			if _, headErr := s.git(ctx, "rev-parse", "--verify", "HEAD"); headErr != nil {
				if err = s.adoptRemote(ctx, remoteRef); err != nil {
					return setError(err)
				}
			}
		}
	}
	if _, err = s.git(ctx, "add", "--all"); err != nil {
		return setError(err)
	}
	_, err = s.git(ctx, "diff", "--cached", "--quiet")
	if err != nil {
		if !strings.Contains(err.Error(), "exit status 1") {
			return setError(err)
		}
		if err = s.scanStaged(ctx); err != nil {
			return setError(err)
		}
		if _, err = s.git(ctx, "commit", "-m", "Update infrastructure workspace"); err != nil {
			return setError(err)
		}
	}
	if s.cfg.Remote == "" {
		return s.saveState(state)
	}
	if _, err = s.git(ctx, "show-ref", "--verify", "--quiet", remoteRef); err == nil {
		localBehind, err := s.isAncestor(ctx, "HEAD", remoteRef)
		if err != nil {
			return setError(err)
		}
		remoteBehind, err := s.isAncestor(ctx, remoteRef, "HEAD")
		if err != nil {
			return setError(err)
		}
		if !localBehind && !remoteBehind {
			return setError(errors.New("local and remote workspace histories diverged; resolve with Git before syncing again"))
		}
		if localBehind {
			if _, err = s.git(ctx, "merge", "--ff-only", remoteRef); err != nil {
				return setError(err)
			}
		}
	} else if _, err = s.git(ctx, "rev-parse", "--verify", "HEAD"); err != nil {
		return setError(errors.New("infrastructure workspace has no local commit"))
	}
	if _, err = s.git(ctx, "push", "-u", "origin", "HEAD:"+s.cfg.Branch); err != nil {
		return setError(err)
	}
	state.LastPush = time.Now().UTC()
	return s.saveState(state)
}

func (s *Sync) adoptRemote(ctx context.Context, remoteRef string) error {
	listing, err := s.git(ctx, "ls-tree", "-rz", "--full-tree", remoteRef)
	if err != nil {
		return err
	}
	for _, item := range strings.Split(listing, "\x00") {
		if item == "" {
			continue
		}
		parts := strings.SplitN(item, "\t", 2)
		if len(parts) != 2 {
			return errors.New("invalid Git tree entry")
		}
		metadata := strings.Fields(parts[0])
		name := filepath.FromSlash(parts[1])
		clean := filepath.Clean(name)
		if len(metadata) != 3 || metadata[1] != "blob" || filepath.IsAbs(clean) || filepath.ToSlash(clean) != parts[1] || clean == ".." || strings.HasPrefix(clean, ".."+string(os.PathSeparator)) {
			return errors.New("remote Git tree contains an unsupported path")
		}
		path := filepath.Join(s.cfg.Workspace, clean)
		info, statErr := os.Lstat(path)
		if errors.Is(statErr, os.ErrNotExist) {
			continue
		}
		if statErr != nil {
			return statErr
		}
		if !info.Mode().IsRegular() {
			return fmt.Errorf("existing workspace path %q is not a regular file; preserve and reconcile it before initial import", parts[1])
		}
		local, readErr := os.ReadFile(path)
		if readErr != nil {
			return readErr
		}
		remote, showErr := s.git(ctx, "cat-file", "blob", metadata[2])
		if showErr != nil {
			return showErr
		}
		if string(local) != remote && !isGeneratedDefault(clean, local) {
			return fmt.Errorf("existing workspace file %q differs from the Git remote; preserve and reconcile it before initial import", parts[1])
		}
		if err = os.Remove(path); err != nil {
			return err
		}
	}
	_, err = s.git(ctx, "checkout", "-B", s.cfg.Branch, remoteRef)
	return err
}

func isGeneratedDefault(name string, data []byte) bool {
	defaults := map[string]string{
		"inventory/hosts.yaml":       "schema_version: 1\nhosts: []\n",
		"inventory/services.yaml":    "schema_version: 1\nservices: []\n",
		"inventory/connections.yaml": "schema_version: 1\nconnections: []\n",
		"README.md":                  "# Infrastructure workspace\n\nDeclared inventory is stored in `inventory/`. Host configuration, access routes, operational knowledge, and recovery notes are kept in their native formats. See `AGENTS.md` for the working conventions.\n",
	}
	return defaults[filepath.ToSlash(name)] == string(data)
}

func (s *Sync) isAncestor(ctx context.Context, ancestor, descendant string) (bool, error) {
	_, err := s.git(ctx, "merge-base", "--is-ancestor", ancestor, descendant)
	if err == nil {
		return true, nil
	}
	if strings.Contains(err.Error(), "exit status 1") {
		return false, nil
	}
	return false, err
}

func (s *Sync) git(ctx context.Context, args ...string) (string, error) {
	cmd := exec.CommandContext(ctx, "git", args...)
	cmd.Dir = s.cfg.Workspace
	cmd.Env = append(os.Environ(), "GIT_TERMINAL_PROMPT=0")
	if s.cfg.Remote != "" && !strings.HasPrefix(s.cfg.Remote, "file://") {
		cmd.Env = append(cmd.Env, "GIT_SSH_COMMAND=ssh -i "+shellQuote(s.cfg.SSHKey)+" -o IdentitiesOnly=yes -o StrictHostKeyChecking=yes -o GlobalKnownHostsFile=/dev/null -o UserKnownHostsFile="+shellQuote(s.cfg.KnownHosts)+" -o BatchMode=yes")
	}
	output, err := cmd.CombinedOutput()
	if err != nil {
		return string(output), fmt.Errorf("git %s: %w: %s", args[0], err, strings.TrimSpace(string(output)))
	}
	return string(output), nil
}

func (s *Sync) validateSSHCredentials() error {
	for _, path := range []string{s.cfg.SSHKey, s.cfg.KnownHosts} {
		info, err := os.Stat(path)
		if err != nil {
			return fmt.Errorf("Git SSH credential file %q is unavailable", path)
		}
		if info.IsDir() || path == s.cfg.SSHKey && info.Mode().Perm()&0077 != 0 {
			return fmt.Errorf("Git SSH credential file %q has unsafe permissions", path)
		}
	}
	return nil
}

func (s *Sync) scanStaged(ctx context.Context) error {
	files, err := s.git(ctx, "diff", "--cached", "--name-only", "--diff-filter=ACMRT", "-z")
	if err != nil {
		return err
	}
	for _, name := range strings.Split(files, "\x00") {
		if name == "" {
			continue
		}
		clean := filepath.Clean(name)
		if filepath.IsAbs(clean) || clean == ".." || strings.HasPrefix(clean, ".."+string(os.PathSeparator)) {
			return errors.New("staged path escapes the infrastructure workspace")
		}
		data, err := s.git(ctx, "show", ":./"+clean)
		if err != nil {
			return fmt.Errorf("read staged file %q: %w", clean, err)
		}
		if len(data) > 1<<20 {
			return fmt.Errorf("secret scanner blocked staged file %q: files larger than 1 MiB require manual review", clean)
		}
		if strings.IndexByte(data, 0) >= 0 {
			continue
		}
		text := data
		if isSOPSCiphertext(text) {
			text = sopsCiphertextPattern.ReplaceAllString(text, "<encrypted>")
		}
		if privateKeyPattern.MatchString(text) || knownSecretPattern.MatchString(text) || hasSecretAssignment(text) {
			return fmt.Errorf("secret scanner blocked staged file %q; encrypt it with SOPS or remove the credential", clean)
		}
	}
	return nil
}

func hasSecretAssignment(text string) bool {
	for _, match := range assignmentPattern.FindAllStringSubmatch(text, -1) {
		value := strings.ToLower(match[1])
		if strings.HasPrefix(value, "enc[aes256_gcm,") {
			continue
		}
		if value != "" && !strings.Contains(value, "replace") && !strings.Contains(value, "example") && !strings.Contains(value, "changeme") && !strings.Contains(value, "your-") {
			return true
		}
	}
	return false
}

func (s *Sync) hasConflict() bool {
	for _, path := range []string{"MERGE_HEAD", "CHERRY_PICK_HEAD", "REBASE_HEAD"} {
		if _, err := os.Stat(filepath.Join(s.cfg.Workspace, ".git", path)); err == nil {
			return true
		}
	}
	files, err := s.git(context.Background(), "diff", "--name-only", "--diff-filter=U")
	return err == nil && strings.TrimSpace(files) != ""
}

type state struct {
	LastFetch time.Time `json:"last_fetch"`
	LastPush  time.Time `json:"last_push"`
	Error     string    `json:"error"`
}

func (s *Sync) loadState() (state, error) {
	var current state
	data, err := os.ReadFile(s.statePath)
	if err != nil {
		return current, err
	}
	err = json.Unmarshal(data, &current)
	return current, err
}

func (s *Sync) saveState(current state) error {
	if err := os.MkdirAll(filepath.Dir(s.statePath), 0700); err != nil {
		return err
	}
	data, err := json.Marshal(current)
	if err != nil {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(s.statePath), "git-state-*")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	if err = tmp.Chmod(0600); err == nil {
		_, err = tmp.Write(data)
	}
	if err == nil {
		err = tmp.Sync()
	}
	if closeErr := tmp.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		return err
	}
	return os.Rename(tmp.Name(), s.statePath)
}

func shellQuote(value string) string { return "'" + strings.ReplaceAll(value, "'", "'\\''") + "'" }
