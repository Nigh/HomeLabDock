package operations

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"
)

const MaxFileSize = 1 << 20

var categories = map[string]bool{"active": true, "runbooks": true, "decisions": true}
var markdownName = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,123}\.md$`)

type File struct {
	Path      string    `json:"path"`
	UpdatedAt time.Time `json:"updated_at"`
	Size      int64     `json:"size"`
	Affected  []string  `json:"affected,omitempty"`
}

func List(root string) ([]File, error) {
	if err := safeRoot(root); err != nil {
		return nil, err
	}
	var files []File
	for category := range categories {
		dir := filepath.Join(root, category)
		info, err := os.Lstat(dir)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return nil, err
		}
		if !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
			return nil, fmt.Errorf("unsafe operations category %q", category)
		}
		entries, err := os.ReadDir(dir)
		if err != nil {
			return nil, err
		}
		for _, entry := range entries {
			if !markdownName.MatchString(entry.Name()) || entry.Type()&os.ModeSymlink != 0 || !entry.Type().IsRegular() {
				continue
			}
			info, err := entry.Info()
			if err != nil {
				return nil, err
			}
			file := File{Path: category + "/" + entry.Name(), UpdatedAt: info.ModTime().UTC(), Size: info.Size()}
			if info.Size() <= MaxFileSize {
				content, readErr := Read(root, file.Path)
				if readErr != nil {
					return nil, readErr
				}
				file.Affected = parseAffected(content)
			}
			files = append(files, file)
		}
	}
	sort.Slice(files, func(i, j int) bool { return files[i].Path < files[j].Path })
	return files, nil
}

func parseAffected(content []byte) []string {
	for _, line := range strings.Split(string(content), "\n") {
		line = strings.TrimSpace(line)
		key, value, ok := strings.Cut(line, ":")
		if !ok || !strings.EqualFold(strings.TrimSpace(key), "Affected") {
			continue
		}
		var affected []string
		seen := make(map[string]bool)
		for _, item := range strings.Split(value, ",") {
			item = strings.TrimSpace(item)
			key := strings.ToLower(item)
			if item == "" || len(item) > 128 || len(affected) == 32 || seen[key] {
				continue
			}
			seen[key] = true
			affected = append(affected, item)
		}
		return affected
	}
	return nil
}

func Read(root, name string) ([]byte, error) {
	path, err := filePath(root, name)
	if err != nil {
		return nil, err
	}
	info, err := os.Lstat(path)
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() || info.Mode()&os.ModeSymlink != 0 || info.Size() > MaxFileSize {
		return nil, errors.New("operations file is not a regular Markdown file or exceeds 1 MiB")
	}
	return os.ReadFile(path)
}

func Write(root, name string, data []byte) error {
	if len(data) > MaxFileSize {
		return errors.New("operations file exceeds 1 MiB")
	}
	path, err := filePath(root, name)
	if err != nil {
		return err
	}
	if info, statErr := os.Lstat(path); statErr == nil && (!info.Mode().IsRegular() || info.Mode()&os.ModeSymlink != 0) {
		return errors.New("operations file is not a regular file")
	} else if statErr != nil && !errors.Is(statErr, os.ErrNotExist) {
		return statErr
	}
	tmp, err := os.CreateTemp(filepath.Dir(path), ".operations-*")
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
	return os.Rename(tmp.Name(), path)
}

func Delete(root, name string) error {
	path, err := filePath(root, name)
	if err != nil {
		return err
	}
	info, err := os.Lstat(path)
	if err != nil {
		return err
	}
	if !info.Mode().IsRegular() || info.Mode()&os.ModeSymlink != 0 {
		return errors.New("operations file is not a regular file")
	}
	return os.Remove(path)
}

func filePath(root, name string) (string, error) {
	category, filename, ok := strings.Cut(name, "/")
	if !ok || !categories[category] || strings.Contains(filename, "/") || !markdownName.MatchString(filename) {
		return "", errors.New("operations path must be active, runbooks, or decisions with a Markdown filename")
	}
	if err := safeRoot(root); err != nil {
		return "", err
	}
	dir := filepath.Join(root, category)
	info, err := os.Lstat(dir)
	if err != nil {
		return "", err
	}
	if !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
		return "", errors.New("unsafe operations category")
	}
	return filepath.Join(dir, filename), nil
}

func safeRoot(root string) error {
	info, err := os.Lstat(root)
	if err != nil {
		return err
	}
	if !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
		return errors.New("unsafe operations workspace")
	}
	return nil
}
