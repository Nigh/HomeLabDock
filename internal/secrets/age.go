package secrets

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"filippo.io/age"
)

type Status struct {
	IdentityPath string `json:"identity_path"`
	Recipient    string `json:"recipient,omitempty"`
	Configured   bool   `json:"configured"`
}

func Init(dataDir, workspace, importPath string) (Status, error) {
	if dataDir == "" || workspace == "" {
		return Status{}, errors.New("data directory and workspace are required")
	}
	identityDir := filepath.Join(dataDir, "credentials")
	identityPath := filepath.Join(identityDir, "age-identity.txt")
	if err := os.MkdirAll(identityDir, 0700); err != nil {
		return Status{}, err
	}
	if err := os.Chmod(identityDir, 0700); err != nil {
		return Status{}, err
	}
	identity, err := readIdentity(importPath)
	if err != nil {
		return Status{}, err
	}
	if identity == "" {
		generated, err := age.GenerateX25519Identity()
		if err != nil {
			return Status{}, err
		}
		identity = generated.String() + "\n"
	}
	identities, err := parseIdentity(identity)
	if err != nil {
		return Status{}, err
	}
	if len(identities) != 1 {
		return Status{}, errors.New("exactly one age identity is required")
	}
	if err := writeExclusive(identityPath, []byte(identity), 0600); err != nil {
		return Status{}, fmt.Errorf("age identity was not changed: %w", err)
	}
	configPath := filepath.Join(workspace, ".sops.yaml")
	config := []byte("creation_rules:\n  - path_regex: secrets/.*\\.sops\\.yaml$\n    age: " + identities[0].Recipient().String() + "\n")
	if err := writeExclusive(configPath, config, 0600); err != nil {
		_ = os.Remove(identityPath)
		return Status{}, fmt.Errorf("SOPS configuration was not changed: %w", err)
	}
	return Status{IdentityPath: identityPath, Recipient: identities[0].Recipient().String(), Configured: true}, nil
}

func Inspect(dataDir, workspace string) (Status, error) {
	identityPath := filepath.Join(dataDir, "credentials", "age-identity.txt")
	status := Status{IdentityPath: identityPath}
	identity, err := os.ReadFile(identityPath)
	if errors.Is(err, os.ErrNotExist) {
		return status, nil
	}
	if err != nil {
		return status, err
	}
	identities, err := parseIdentity(string(identity))
	if err != nil || len(identities) != 1 {
		return status, errors.New("stored age identity is invalid")
	}
	status.Recipient = identities[0].Recipient().String()
	_, err = os.Stat(filepath.Join(workspace, ".sops.yaml"))
	status.Configured = err == nil
	return status, nil
}

func Export(dataDir, workspace, destination string) error {
	if dataDir == "" || workspace == "" || destination == "" {
		return errors.New("data directory, workspace, and export path are required")
	}
	identityPath := filepath.Join(dataDir, "credentials", "age-identity.txt")
	info, err := os.Lstat(identityPath)
	if err != nil {
		return err
	}
	if !info.Mode().IsRegular() || info.Mode().Perm() != 0600 {
		return errors.New("stored age identity must be a regular file with permissions 0600")
	}
	identity, err := os.ReadFile(identityPath)
	if err != nil {
		return err
	}
	identities, err := parseIdentity(string(identity))
	if err != nil || len(identities) != 1 {
		return errors.New("stored age identity is invalid")
	}
	path, err := filepath.Abs(destination)
	if err != nil {
		return err
	}
	parent, err := filepath.EvalSymlinks(filepath.Dir(path))
	if err != nil {
		return fmt.Errorf("export directory must exist: %w", err)
	}
	path = filepath.Join(parent, filepath.Base(path))
	for _, protected := range []string{dataDir, workspace} {
		root, err := filepath.EvalSymlinks(protected)
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(root, path)
		if err != nil {
			return err
		}
		if rel == "." || (rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))) {
			return errors.New("age identity export must be outside the data directory and Git workspace")
		}
	}
	return writeExclusive(path, identity, 0600)
}

func readIdentity(path string) (string, error) {
	if path == "" {
		return "", nil
	}
	info, err := os.Lstat(path)
	if err != nil {
		return "", err
	}
	if !info.Mode().IsRegular() || info.Mode()&0077 != 0 {
		return "", errors.New("imported age identity must be a regular file with permissions 0600 or stricter")
	}
	b, err := os.ReadFile(path)
	return string(b), err
}

func parseIdentity(value string) ([]*age.X25519Identity, error) {
	parsed, err := age.ParseIdentities(strings.NewReader(value))
	if err != nil {
		return nil, err
	}
	var identities []*age.X25519Identity
	for _, identity := range parsed {
		x, ok := identity.(*age.X25519Identity)
		if !ok {
			return nil, errors.New("only age X25519 identities are supported")
		}
		identities = append(identities, x)
	}
	return identities, nil
}

func writeExclusive(path string, data []byte, mode os.FileMode) error {
	file, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, mode)
	if err != nil {
		return err
	}
	if _, err = file.Write(data); err == nil {
		err = file.Sync()
	}
	closeErr := file.Close()
	if err == nil {
		err = closeErr
	}
	if err != nil {
		_ = os.Remove(path)
	}
	return err
}
