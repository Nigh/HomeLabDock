package operations

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestWorkspaceOperationsFiles(t *testing.T) {
	root := t.TempDir()
	for _, category := range []string{"active", "runbooks", "decisions"} {
		if err := os.Mkdir(filepath.Join(root, category), 0700); err != nil {
			t.Fatal(err)
		}
	}
	if err := Write(root, "active/relay.md", []byte("# Relay\n\nAffected: home-nas, photos-api, HOME-NAS\n")); err != nil {
		t.Fatal(err)
	}
	data, err := Read(root, "active/relay.md")
	if err != nil || string(data) != "# Relay\n\nAffected: home-nas, photos-api, HOME-NAS\n" {
		t.Fatalf("read operation file %q err=%v", data, err)
	}
	files, err := List(root)
	if err != nil || len(files) != 1 || files[0].Path != "active/relay.md" || files[0].Size != int64(len(data)) || len(files[0].Affected) != 2 || files[0].Affected[0] != "home-nas" || files[0].Affected[1] != "photos-api" {
		t.Fatalf("operation file list = %+v err=%v", files, err)
	}
	for _, name := range []string{"../README.md", "active/../README.md", "hosts/private.md", "active/no.txt", "active/.md"} {
		if err = Write(root, name, []byte("no")); err == nil {
			t.Fatalf("accepted unsafe operations path %q", name)
		}
	}
	if err = Write(root, "active/large.md", []byte(strings.Repeat("x", MaxFileSize+1))); err == nil {
		t.Fatal("accepted oversized operations file")
	}
	if err = Delete(root, "active/relay.md"); err != nil {
		t.Fatal(err)
	}
	if _, err = Read(root, "active/relay.md"); !os.IsNotExist(err) {
		t.Fatalf("deleted operation still readable: %v", err)
	}
}

func TestOperationListExtractsAffectedMetadataAcrossCategories(t *testing.T) {
	root := t.TempDir()
	for _, category := range []string{"active", "runbooks", "decisions"} {
		if err := os.Mkdir(filepath.Join(root, category), 0700); err != nil {
			t.Fatal(err)
		}
	}
	for name, content := range map[string]string{
		"runbooks/restore.md":  "Affected: host-home-nas, service-photos\n\nRestore instructions.\n",
		"decisions/storage.md": "# Storage choice\nAffected: host-home-nas\n",
	} {
		if err := Write(root, name, []byte(content)); err != nil {
			t.Fatal(err)
		}
	}
	files, err := List(root)
	if err != nil || len(files) != 2 || files[0].Path != "decisions/storage.md" || len(files[0].Affected) != 1 || files[0].Affected[0] != "host-home-nas" || files[1].Path != "runbooks/restore.md" || strings.Join(files[1].Affected, ",") != "host-home-nas,service-photos" {
		t.Fatalf("affected operational knowledge = %+v, err=%v", files, err)
	}
}

func TestOperationsRejectSymlinks(t *testing.T) {
	root, outside := t.TempDir(), t.TempDir()
	if err := os.Mkdir(filepath.Join(root, "active"), 0700); err != nil {
		t.Fatal(err)
	}
	outsideFile := filepath.Join(outside, "issue.md")
	if err := os.WriteFile(outsideFile, []byte("private"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outsideFile, filepath.Join(root, "active", "issue.md")); err != nil {
		t.Fatal(err)
	}
	if _, err := Read(root, "active/issue.md"); err == nil {
		t.Fatal("followed operations file symlink")
	}
	if err := Delete(root, "active/issue.md"); err == nil {
		t.Fatal("deleted through operations file symlink")
	}
	if err := os.Remove(filepath.Join(root, "active", "issue.md")); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(filepath.Join(root, "active")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(root, "active")); err != nil {
		t.Fatal(err)
	}
	if err := Write(root, "active/new.md", []byte("not outside")); err == nil {
		t.Fatal("wrote through operations category symlink")
	}
	if _, err := os.Stat(filepath.Join(outside, "new.md")); !os.IsNotExist(err) {
		t.Fatalf("wrote outside operations workspace: %v", err)
	}
	rootLink := filepath.Join(t.TempDir(), "operations")
	if err := os.Symlink(outside, rootLink); err != nil {
		t.Fatal(err)
	}
	if _, err := List(rootLink); err == nil {
		t.Fatal("listed files through an operations root symlink")
	}
	if err := Write(rootLink, "active/new.md", []byte("no")); err == nil {
		t.Fatal("wrote through an operations root symlink")
	}
}
