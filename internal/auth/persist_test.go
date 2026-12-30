package auth

import (
	"os"
	"path/filepath"
	"testing"
)

func TestInvalidDatabaseIsNeverReplaced(t *testing.T) {
	for _, body := range []string{"{", "null", "{}", `{"users":{"2":null}}`, `{"groups":null}`} {
		path := filepath.Join(t.TempDir(), "data.json")
		if err := os.WriteFile(path, []byte(body), 0600); err != nil {
			t.Fatal(err)
		}
		if _, err := NewStore(path, 1); err == nil {
			t.Fatal("accepted invalid users")
		}
		if _, err := NewGroupStore(path, 1); err == nil {
			t.Fatal("accepted invalid groups")
		}
		if b, err := os.ReadFile(path); err != nil || string(b) != body {
			t.Fatal("original changed")
		}
	}
}
func TestAccessPersistenceAndRoles(t *testing.T) {
	path := filepath.Join(t.TempDir(), "users.json")
	s, err := NewStore(path, 1)
	if err != nil {
		t.Fatal(err)
	}
	for id, role := range map[int64]Role{2: RoleUser, 3: RoleLearner, 4: RoleAdmin, 5: RoleJobseeker} {
		if err := s.AddUser(id, "test", role); err != nil {
			t.Fatal(err)
		}
	}
	for _, id := range []int64{1, 3, 4, 5, 6} {
		if s.SetImageAccess(1, id, "both") == nil {
			t.Fatal("ineligible recipient")
		}
	}
	if s.SetImageAccess(4, 2, "both") == nil || s.SetImageAccess(1, 2, "bogus") == nil {
		t.Fatal("invalid grant accepted")
	}
	if err = s.SetImageAccess(1, 2, "gemini"); err != nil {
		t.Fatal(err)
	}
	s, err = NewStore(path, 1)
	if err != nil {
		t.Fatal(err)
	}
	if s.ImageAccess(2) != "gemini" || len(s.ListUsers()) != 5 || s.IsAdmin(2) {
		t.Fatal("incorrect state after reload")
	}
	if err = s.AddUser(2, "", RoleLearner); err != nil || s.ImageAccess(2) != "off" {
		t.Fatal("role transition")
	}
}
