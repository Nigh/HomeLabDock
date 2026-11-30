package storage

import (
	"path/filepath"
	"testing"
)

func TestEnrollmentIsScopedSingleUseAndRevocable(t *testing.T) {
	path := filepath.Join(t.TempDir(), "state.db")
	s, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = s.CreateEnrollment("../bad\nHost"); err == nil {
		t.Fatal("unsafe SSH alias was accepted")
	}
	enrollment, err := s.CreateEnrollment("edge-vps")
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err = s.EnrollWithToken(enrollment, "other-vps"); err == nil {
		t.Fatal("token enrolled a different node name")
	}
	node, credential, err := s.EnrollWithToken(enrollment, "edge-vps")
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err = s.EnrollWithToken(enrollment, "edge-vps"); err == nil {
		t.Fatal("single-use enrollment token was accepted twice")
	}
	got, err := s.Authenticate(credential)
	if err != nil || got.ID != node.ID {
		t.Fatalf("persistent credential authentication: node=%+v err=%v", got, err)
	}
	if err = s.RevokeNode(node.ID); err != nil {
		t.Fatal(err)
	}
	if _, err = s.Authenticate(credential); err == nil {
		t.Fatal("revoked node credential still authenticates")
	}
	if err = s.Close(); err != nil {
		t.Fatal(err)
	}
	// Opening an existing database verifies that the numbered migrations are idempotent.
	s, err = Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if _, err = s.Nodes(nil); err != nil {
		t.Fatal(err)
	}
}
