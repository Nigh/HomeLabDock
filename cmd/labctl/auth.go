package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
)

func resolveAdminToken() (string, error) {
	if token := os.Getenv("HOMELABDOCK_ADMIN_TOKEN"); token != "" {
		return token, nil
	}
	path := os.Getenv("HOMELABDOCK_ADMIN_TOKEN_FILE")
	if path == "" {
		return "", errors.New("HOMELABDOCK_ADMIN_TOKEN or HOMELABDOCK_ADMIN_TOKEN_FILE is required")
	}
	token, err := readAdminTokenFile(path)
	if err != nil {
		return "", fmt.Errorf("read HOMELABDOCK_ADMIN_TOKEN_FILE: %w", err)
	}
	return token, nil
}

func readAdminTokenFile(path string) (string, error) {
	info, err := os.Lstat(path)
	if err != nil {
		return "", err
	}
	if !info.Mode().IsRegular() || info.Mode()&os.ModeSymlink != 0 || info.Mode().Perm()&0077 != 0 || info.Size() > 4096 {
		return "", errors.New("must be a private regular file no larger than 4096 bytes")
	}
	file, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer file.Close()
	opened, err := file.Stat()
	if err != nil || !os.SameFile(info, opened) {
		return "", errors.New("credential file changed while opening")
	}
	decoder := json.NewDecoder(io.LimitReader(file, 4097))
	decoder.DisallowUnknownFields()
	var credential struct {
		SchemaVersion int    `json:"schema_version"`
		Token         string `json:"token"`
	}
	if err = decoder.Decode(&credential); err != nil {
		return "", err
	}
	if decoder.Decode(new(any)) != io.EOF || credential.SchemaVersion != 1 || len(credential.Token) < 32 {
		return "", errors.New("invalid administrator credential file")
	}
	return credential.Token, nil
}
